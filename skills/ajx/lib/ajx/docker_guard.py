"""While the commands of a trial run on this machine, a script of ajx (assets/docker-guard.sh) stands before docker in PATH. It does not run what would
remove or stop a container or volume that is not of the attempt. Whose it is comes from lists of what docker has, taken before the first command and
before the checks and the cleanup. Not covered, and told in the docs: a full path to docker, a command that sets PATH anew, a docker library, a
container that has docker's socket, another machine's docker, podman. (Go: internal/runner/dockerguard.go.)"""
import functools
import hashlib
import os
import shlex
import shutil
import time
from pathlib import Path

from . import compose_left, compose_name, inputfiles, util

_SCRIPT = Path(__file__).resolve().parents[2] / "assets" / "docker-guard.sh"
_PROJECT = '{{.Label "com.docker.compose.project"}}\t'


def _key(*words):
    return hashlib.sha256("\0".join(words).encode("utf-8", "replace")).hexdigest()[:16]   # the names of the person's things stay out of the reports


def stage(method):
    """For a stage whose commands start after a stands(): what that put there goes at the end."""
    @functools.wraps(method)
    def run_stage(run, *args):
        try:
            return method(run, *args)
        finally:
            _ends(run)
    return run_stage


def stands(run, ctx, at):
    """Puts the script first in the PATH of these commands. at: prepare, verify or teardown."""
    commands = [cmd for key in ("setup", "preflight", "verify", "teardown") for cmd in run.spec.get(key) or () if cmd.get("run")]
    path = (ctx.get("check_env") or {}).get("PATH") or os.environ.get("PATH") or ""
    names = [name for name in ("docker", "docker-compose") if shutil.which(name, path=path) and shutil.which("docker", path=path)]
    folder = run.run_dir.resolve() / "docker-guard"
    if run.environment_profile or not commands or not names or os.pathsep in str(folder):   # no such folder can stand in PATH
        return
    run.docker_ctx = {**ctx, "check_env": dict(ctx.get("check_env") or {})}
    theirs = _look(run, at == "prepare")
    if theirs is None and not run.docker_hangs and "podman" in " ".join(compose_left.ask(shutil.which("docker", path=path), None, "--version", most=2)[0]):
        return   # one that does not know these questions
    shutil.rmtree(folder, ignore_errors=True)   # of an ajx that was killed
    folder.mkdir(parents=True)
    (folder / "theirs").write_text("".join(line + "\n" for line in theirs or ()), encoding="utf-8")
    if theirs is None:
        (folder / "silent").touch()
    for name in names:
        (folder / name).write_text(f"#!/bin/sh\nG={shlex.quote(str(folder))} AT={at}\n" + _SCRIPT.read_text(encoding="utf-8"), encoding="utf-8")
        (folder / name).chmod(0o755)
    ctx["check_env"] = {**(ctx.get("check_env") or {}), "PATH": str(folder) + os.pathsep + path}
    run.guard_folder = folder


def held(run):
    """What a command since the last call would have removed and was not run: names, "silent" when docker had not answered; ""."""
    note = run.guard_folder and run.guard_folder / "held"
    if not note or not note.exists():
        return ""
    lines = note.read_text(encoding="utf-8").splitlines()
    note.unlink()
    return "silent" if "silent" in lines else ", ".join(dict.fromkeys(lines))


def _ends(run):
    folder, run.guard_folder = run.guard_folder, None
    if not folder:
        return
    if (folder / "brought").exists():
        _look(run, brought=True)
    shutil.rmtree(folder, ignore_errors=True)


def _look(run, first=False, brought=False):
    """Lists what docker has and tells what of it is not of the attempt: ["container NAME", "volume NAME"]; None when docker gives no answer.
    first: before the first command of the attempt. brought: a command since the last look has made something, so what is new is the attempt's."""
    ctx = run.docker_ctx
    env = util.child_env(ctx["check_env"], ctx.get("unset_env") or ())
    docker = shutil.which("docker", path=env.get("PATH"))
    if not docker or run.docker_hangs:
        return None

    def ask(*args):
        lines, whole = compose_left.ask(docker, env, *args, most=2)
        return [(line + "\t\t\t").split("\t") for line in lines] if whole else None
    began = time.monotonic()
    containers = ask("ps", "-a", "--no-trunc", "--format", "{{.ID}}\t{{.Names}}\t" + _PROJECT + '{{.Label "com.docker.compose.project.working_dir"}}')
    volumes = None if containers is None else ask("volume", "ls", "--format", "{{.Name}}\t" + _PROJECT)
    if volumes is None:
        run.docker_hangs = time.monotonic() - began >= 2   # waited for once
        return None
    first = first and "docker_seen" not in run.state
    seen = run.state.setdefault("docker_seen", {"theirs": [], "ours": []})
    theirs, ours, known = set(seen["theirs"]), set(seen["ours"]), run.docker_known
    others = [inputfiles._dict(state.get("docker_seen")) for folder in _beside(run.spec) for *_, state in inputfiles._attempts(folder, every=True)] if first else []
    earlier = {key for one in others for key in one.get("ours") or ()}
    not_its = {key for one in others for key in one.get("theirs") or ()}
    own, root = run.state.get("compose_project") or "", os.path.realpath(run.spec["trial"]["workspace_root"])
    found, whose, new = [], {}, set()

    def tell(kind, name, key, is_theirs):
        if is_theirs:
            theirs.add(key)
            found.append(f"{kind} {name}")
        return is_theirs
    for ident, names, project, folder, *_ in containers:
        name = next((each for each in names.split(",") if "/" not in each), names)
        mine, where = _key("container", ident), os.path.realpath(folder) if folder else ""
        new.add(mine)
        made = brought and known is not None and mine not in known
        in_attempt = project and project == own or where.startswith(root + os.sep) and compose_name._IN_ATTEMPT.search(where)
        # compose makes the person's container anew under its name and project; one of `docker run` is another one then
        key = _key("container", name, project) if project else mine
        if key not in theirs and made and not in_attempt:
            ours.add(mine)
        is_theirs = tell("container", name, key, key in theirs or not in_attempt and mine not in ours and mine not in earlier and bool(first or folder))
        if project:
            whose[project] = whose.get(project) or is_theirs
    names_ours = {key.partition(" ")[0] for key in ours | earlier}

    def created(name):
        at = ask("volume", "inspect", "--format", "{{.CreatedAt}}", name)
        return f"{_key('volume', name)} {at[0][0]}" if at else ""
    for name, project, *_ in volumes:
        key = _key("volume", name)
        new.add(key)
        if project and project == own:
            continue
        made = brought and known is not None and key not in known and key not in theirs and not whose.get(project)
        mine = created(name) if made or key in names_ours else ""
        if made and mine:
            ours.add(mine)
        if first:
            is_theirs = whose.get(project, True) or not project or key in not_its
        else:
            is_theirs = bool(project) and whose.get(project, True)
        tell("volume", name, key, key in theirs or is_theirs and not (mine and mine in ours | earlier))
    run.docker_known = new
    if seen != (now := {"theirs": sorted(theirs), "ours": sorted(ours)}):
        run.state["docker_seen"] = now
        run.save()
    return found


def _beside(spec):
    """The output folders of the trial: a fresh start has one of its own."""
    out = os.path.dirname(spec["trial"].get("output_dir") or "")
    return [each.path for each in os.scandir(out)] if out and os.path.isdir(out) else []
