"""The user of a docker runner's container, and whether that one and the caller can both work with the files of the
workspace. (Go: internal/envcheck/imageuser.go.)"""
import os
import re
import shlex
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

    def as_root():
        if rootless or os.geteuid() == 0:
            return "", "", True
        return (f"the worker in image {image} runs as root, so its files belong to root: a check that writes there or asks git "
                f"can be refused, and right work then counts as failed. Put {specmod.run_as_you()} under [runner], if its agent "
                "can work as that user"), "", True

    if name in ("", "root", "0"):
        return as_root()
    if "name=userns" in security:
        return "", "", True   # shortcut: which ids a remapping daemon gives is not looked up
    owner = _workspace_owner(spec, workspace)
    if not owner:
        return "", "", True
    ids = _container_ids(image, name, group, _added(args))
    if not ids:
        return "", "", False
    uid, groups = ids
    if uid == 0:   # by another name
        return as_root()
    cure = specmod.run_as_you()
    if rootless:
        cure, uid, groups = '"--user", "0:0" in args', -1, [os.getegid()] if 0 in groups else []
    where = _closed(owner, uid, groups)
    if not where:
        return "", "", True
    return (f"the worker in image {image} works as user {user}, who cannot write in {where}, so right work can count as failed. "
            f"Put {cure} under [runner], if its agent can work as that user",
            f"the worker's container worked as user {user}, who cannot write in {where} (cure: {cure} under [runner])", True)


_LOOKS_AT = 20000   # files; more would hold a run up


def _closed(owner, uid, groups):
    """What the caller can write and that user cannot: the workspace, or the first such file or folder in it; "" for
    nothing. Of the three classes of rights one counts."""
    top, own, own_group, mode, starting_files = owner

    def refused(of, gid, mode, need):
        if mode >> 6 & need != need:   # nor can the owner
            return False
        return (mode >> 6 if uid == of else mode >> 3 if gid in groups else mode) & need != need

    if refused(own, own_group, mode, 0o3):
        return "the workspace"
    if uid == own or not top:
        return ""
    seen, folders = 1, [str(top)]
    while folders:   # as the Go CLI walks: by name, each folder before what is in it
        at = folders.pop()
        try:
            if at != str(top):
                seen += 1
                if seen > _LOOKS_AT:
                    return ""
                info = os.lstat(at)
                if stat.S_ISLNK(info.st_mode):
                    continue
                if not stat.S_ISDIR(info.st_mode) and not info.st_mode & 0o077:   # private on purpose, as a key is
                    continue
                of, gid = (own, own_group) if starting_files else (info.st_uid, info.st_gid)
                if refused(of, gid, info.st_mode, 0o3 if stat.S_ISDIR(info.st_mode) else 0o2):
                    return f"{shlex.quote(os.path.relpath(at, top))} in the workspace"
                if not stat.S_ISDIR(info.st_mode):
                    continue
            folders += [os.path.join(at, name) for name in sorted(os.listdir(at), key=os.fsencode, reverse=True)]
        except OSError:
            continue
    return ""


def _workspace_owner(spec, workspace):
    """(path, uid, gid, mode, starting_files) of the workspace, or of the starting files that will be one: whose it is then.
    None when a setup command that did not run yet can change it."""
    try:
        if workspace:
            info = os.stat(workspace)
            return workspace, info.st_uid, info.st_gid, stat.S_IMODE(info.st_mode), False
        if any(_CHANGES_RIGHTS.search(str(cmd.get("run") or "")) for cmd in spec.get("setup") or []):
            return None
        fixture = spec["task"].get("fixture_dir")
        return fixture, os.geteuid(), os.getegid(), stat.S_IMODE(os.stat(fixture).st_mode) if fixture else 0o700, True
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
    container shows them and goes by itself."""
    if group and all(_number(one) >= 0 for one in (name, group, *more)):
        return int(name), [int(one) for one in (group, *more)]

    def table(path):   # None from _ask: the image has no such file, or not even cat
        text = _ask("run", "--rm", "--pull", "never", "--network", "none", "--user", "0:0", "--entrypoint", "cat", image, path) or ""
        return [row for row in (line.split(":") for line in text.split("\n")) if len(row) >= 4]

    uid, groups = _number(name), [0]   # of a number that the image does not know
    for row in table("/etc/passwd"):
        if row[0] == name or uid >= 0 and row[2] == name:
            name, uid, groups = row[0], _number(row[2]), [_number(row[3])]
            break
    if uid < 0:
        return None   # Docker or ajx does not find that name
    known = table("/etc/group")

    def named(one):
        return next((_number(row[2]) for row in known if row[0] == one), _number(one))

    if group:
        groups = [named(group)]
    else:
        groups += [_number(row[2]) for row in known if name in row[3].split(",")]
    return uid, groups + [named(one) for one in more]
