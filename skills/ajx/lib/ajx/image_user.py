"""The user of a docker runner's container, and whether that one and the caller can both work with the files of the
workspace. (Go: internal/envcheck/imageuser.go.)"""
import os
import re
import stat
import subprocess
import sys

from . import spec as specmod

_CHANGES_RIGHTS = re.compile(r"\b(chmod|chown|chgrp|setfacl|install)\b", re.A)


def _ask(*args):
    try:
        res = subprocess.run(["docker", *args], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                             timeout=10, start_new_session=True)
    except (OSError, subprocess.SubprocessError):
        return None
    return res.stdout.decode("utf-8", "replace").strip() if res.returncode == 0 else None


def problem(spec, cell, workspace):
    """Before the run: (warning, beside, known). beside is what must stand with a failed verdict: the worker itself cannot
    write.

    On Linux the files of root belong to root, and a check, which runs as the caller, can be refused them. Another user can
    often write nothing. workspace is the folder as the worker gets it, "" before there is one. known is false when Docker
    does not say. On macOS all files belong to the caller."""
    conf = cell.get("runner") or spec.get("runner")
    if not sys.platform.startswith("linux") or specmod.environment_for(spec, cell) or not isinstance(conf, dict) or conf.get("type") != "docker":
        return "", "", True
    image, args = str(conf.get("image") or ""), [str(arg) for arg in conf.get("args") or []]
    user = specmod.docker_user(args)
    if not user:
        user = _ask("image", "inspect", "--format", "{{.Config.User}}", image)
        if user is None:
            return "", "", False  # not here yet, or no Docker: others say that
    security = _ask("info", "--format", "{{.SecurityOptions}}") or ""
    rootless = "rootless" in security   # root in there is the caller out here, and nobody else is
    name, _, group = user.partition(":")
    if name in ("", "root", "0"):
        if rootless or os.geteuid() == 0:
            return "", "", True
        return (f"the worker in image {image} runs as root, so its files belong to root: a check that writes there or asks git "
                f"can be refused, and right work then counts as failed. Put {specmod.run_as_you()} under [runner], if its agent "
                "can work as that user"), "", True
    if "name=userns" in security:
        return "", "", True   # shortcut: which ids a remapping daemon gives is not looked up
    owner = _workspace_owner(spec, workspace)
    if not owner:
        return "", "", True
    ids = _container_ids(image, name, group, _added(args))
    if not ids:
        return "", "", False
    uid, groups = ids
    cure = specmod.run_as_you()
    if rootless:
        cure, uid, groups = '"--user", "0:0" in args', -1, [os.getegid()] if 0 in groups else []
    if _may_write(owner, uid, groups):
        return "", "", True
    return (f"the worker in image {image} works as user {user}, who cannot write in the workspace, so right work counts as failed. "
            f"Put {cure} under [runner], if its agent can work as that user",
            f"the worker's container worked as user {user}, who cannot write in the workspace (cure: {cure} under [runner])", True)


def _may_write(owner, uid, groups):
    """The one class of rights that counts lets the user make files there."""
    own, gid, mode = owner
    bits = mode >> 6 if uid == own else mode >> 3 if gid in groups else mode
    return bits & 0o3 == 0o3


def _workspace_owner(spec, workspace):
    """(uid, gid, mode) of the workspace. None when a setup command that did not run yet can change it.
    shortcut: only the folder itself is looked at, not each file in it."""
    try:
        if workspace:
            info = os.stat(workspace)
            return info.st_uid, info.st_gid, stat.S_IMODE(info.st_mode)
        if any(_CHANGES_RIGHTS.search(str(cmd.get("run") or "")) for cmd in spec.get("setup") or []):
            return None
        fixture = spec["task"].get("fixture_dir")
        return os.geteuid(), os.getegid(), stat.S_IMODE(os.stat(fixture).st_mode) if fixture else 0o700
    except OSError:
        return None


def _added(args):
    """The values of --group-add."""
    return [args[i + 1] if arg == "--group-add" else arg.partition("=")[2] for i, arg in enumerate(args)
            if arg.startswith("--group-add=") or arg == "--group-add" and i + 1 < len(args)]


def _number(text):
    return int(text) if re.fullmatch(r"[0-9]+", text, re.A) else -1


def _container_ids(image, name, group, more):
    """(uid, groups) of a user, which can be known only inside the image, as Docker reads them from its two files. A
    container is made for that, never started, and removed."""
    if group and all(_number(one) >= 0 for one in (name, group, *more)):
        return int(name), [int(one) for one in (group, *more)]
    made = _ask("create", "--pull", "never", "--network", "none", image, "true")
    if not made:
        return None
    made = made.splitlines()[-1]   # after what Docker may warn of

    def table(path):   # in a tar: a head with zeros stands before the first line
        text = _ask("cp", "-L", f"{made}:{path}", "-") or ""
        rows = [line.rpartition("\0")[2].split(":") for line in text.split("\n")]
        return [row for row in rows if len(row) >= 4]

    try:
        uid, groups = _number(name), [0]   # of a number that the image does not know
        for row in table("/etc/passwd"):
            if row[0] == name or uid >= 0 and row[2] == name:
                name, uid, groups = row[0], _number(row[2]), [_number(row[3])]
                break
        if uid < 0:
            return None   # Docker refuses that user itself
        known = table("/etc/group")
    finally:
        _ask("rm", "-f", "-v", made)

    def named(one):
        return next((_number(row[2]) for row in known if row[0] == one), _number(one))

    if group:
        groups = [named(group)]
    else:
        groups += [_number(row[2]) for row in known if name in row[3].split(",")]
    return uid, groups + [named(one) for one in more]
