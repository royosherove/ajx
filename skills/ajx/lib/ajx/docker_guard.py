"""While the commands of a trial run on this machine, a script of ajx (assets/docker-guard.sh) stands before docker in PATH. It does not run what would
remove or stop a container or volume that is not of the attempt. Whose it is comes from lists of what docker has, taken before the first command and
before the checks and the cleanup. Not covered, and told in the docs: a full path to docker, a command that sets PATH anew, a docker library, a
container that has docker's socket, another machine's docker, podman. (Go: internal/runner/dockerguard.go.)"""
import contextlib
import functools
import hashlib
import os
import shlex
import shutil
import time
from pathlib import Path

from . import compose_left, compose_name, inputfiles, util

_SCRIPT = Path(__file__).resolve().parents[2] / "assets" / "docker-guard.sh"
_CONTAINER = '{{.ID}}\t{{.Names}}\t{{.Label "com.docker.compose.project"}}\t{{.Label "com.docker.compose.project.working_dir"}}\t{{.CreatedAt}}'
_VOLUME = '{{.Name}}\t{{index .Labels "com.docker.compose.project"}}\t{{.CreatedAt}}'


def _key(*words):
    return hashlib.sha256("\0".join(words).encode("utf-8", "replace")).hexdigest()[:16]   # the names of the person's things stay out of the reports


def stage(method):
    """For a stage whose commands start after a stands()."""
    @functools.wraps(method)
    def run_stage(run, *args):
        try:
            return method(run, *args)
        finally:
            after(run)
    return run_stage


def attempt(method):
    """For all that a run does with an attempt. The folder stays until then: a setup can keep the path of docker, and a command goes on in the background."""
    @functools.wraps(method)
    def run_attempt(run, *args, **words):
        try:
            return method(run, *args, **words)
        finally:
            after(run)
            run.guard_folder = None
            _remove(run.run_dir / "docker-guard")   # also that of an ajx that was killed
    return run_attempt


def _remove(folder):
    with contextlib.suppress(OSError):   # a command can have closed it, or put something else there
        if folder.is_symlink() or folder.is_file():
            folder.unlink()
        folder.chmod(0o700)
    shutil.rmtree(folder, ignore_errors=True)


def stands(run, ctx, at):
    """Puts the script first in the PATH of these commands. at: prepare, verify or teardown."""
    commands = [cmd for key in ("setup", "preflight", "verify", "teardown") for cmd in run.spec.get(key) or () if cmd.get("run")]
    path = (ctx.get("check_env") or {}).get("PATH") or os.environ.get("PATH") or ""
    names = [name for name in ("docker", "docker-compose") if shutil.which(name, path=path) and shutil.which("docker", path=path)]
    folder = run.run_dir.resolve() / "docker-guard"
    if run.environment_profile or not commands or not names or os.pathsep in str(folder):   # no such folder can stand in PATH
        return
    run.docker_ctx = {**ctx, "check_env": dict(ctx.get("check_env") or {})}
    if at == "teardown":   # one that was only slow before is asked once more, and longer: without an answer nothing is removed
        run.docker_hangs, run.docker_waits = False, 5
    theirs = _look(run, first=at == "prepare")
    if theirs is None and not run.docker_hangs and "podman" in " ".join(compose_left.ask(shutil.which("docker", path=path), None, "--version", most=2)[0]):
        return   # one that does not know these questions
    if not run.guard_folder:
        _remove(folder)   # of an ajx that was killed
    run.guard_folder = folder
    script = f"#!/bin/sh\nG={shlex.quote(str(folder))} AT={at} OWN={shlex.quote(run.state.get('compose_project') or '?')}\n" + _SCRIPT.read_text(encoding="utf-8")
    run.guard_files = {"theirs": "".join(line + "\n" for line in theirs or ()), "silent": "" if theirs is None else None, **{name: script for name in names}}
    if _make(run):
        ctx["check_env"] = {**(ctx.get("check_env") or {}), "PATH": str(folder) + os.pathsep + path}


def _make(run):
    """Writes the folder. Where that cannot be done the commands run as ever: what this ajx knows without it decides."""
    folder = run.guard_folder
    try:
        if folder.is_symlink():   # never into another folder
            folder.unlink()
        folder.mkdir(parents=True, exist_ok=True)
        for name, text in run.guard_files.items():
            if text is None:
                (folder / name).unlink(missing_ok=True)
                continue
            (folder / "new").write_text(text, encoding="utf-8")
            (folder / "new").chmod(0o755)
            os.replace(folder / "new", folder / name)   # a command in the background can ask now
        return True
    except OSError as exc:
        run.log(f"[{run.run_id}] WARNING ajx cannot stand before docker in this attempt, so a command that removes your own container or volume is not stopped: {exc}")
        run.guard_folder = None
        return False


def before(run):
    """Before a command: an earlier one can have removed the reports, and the folder in them."""
    if run and run.guard_folder and not (run.guard_folder / "docker").exists():   # none: a command without an attempt
        _make(run)


def held(run):
    """What a command since the last call would have removed and was not run: names, "silent" when docker had not answered; ""."""
    note = run.guard_folder and run.guard_folder / "held"
    end = time.monotonic() + 2
    while note and time.monotonic() < end and next(run.guard_folder.glob("[0-9]*"), None):   # one in the background still asks docker
        time.sleep(0.02)
    if not note or not note.exists():
        return ""
    lines = note.read_text(encoding="utf-8").splitlines()
    note.unlink(missing_ok=True)
    return "silent" if "silent" in lines else ", ".join(dict.fromkeys(lines))


def after(run):
    """After a command of a setup or a check: what it brought is the attempt's, and what was not run is told, also when the command hid it."""
    folder = run.guard_folder
    if names := held(run):
        run.log(f"[{run.run_id}] WARNING {run._held_docker(names)['why'].replace(' of the cleanup', '')}")
    if folder and (folder / "brought").exists():
        _look(run)


def _look(run, first=False):
    """Lists what docker has and tells what of it is not of the attempt: ["container NAME", "volume NAME"]; None when docker gives no answer.
    first: before the first command of the attempt. When a command since the last look has made something ("brought"), what is new is the attempt's."""
    ctx = run.docker_ctx
    env = util.child_env(ctx["check_env"], ctx.get("unset_env") or ())
    docker = shutil.which("docker", path=env.get("PATH"))
    if not docker or run.docker_hangs:
        return None

    def ask(*args):
        lines, whole = compose_left.ask(docker, env, *args, most=run.docker_waits)
        return [(line + "\t\t\t\t").split("\t") for line in lines] if whole else None
    began = time.monotonic()
    containers = ask("ps", "-a", "--no-trunc", "--format", _CONTAINER)
    volumes = None if containers is None else ask("volume", "ls", "-q")
    if volumes:   # one can be gone by now: the answer has the others
        volumes = [(line + "\t\t").split("\t") for line in compose_left.ask(docker, env, "volume", "inspect", "--format", _VOLUME, *(name for name, *_ in volumes), most=run.docker_waits)[0]] or None
    if volumes is None:
        run.docker_hangs = time.monotonic() - began >= run.docker_waits   # not waited for at each stage
        return None
    note = run.guard_folder and run.guard_folder / "brought"
    brought = bool(note) and note.exists()
    first = first and "docker_seen" not in run.state
    seen = run.state.setdefault("docker_seen", {"theirs": [], "ours": [], **({} if first else {"late": True})})   # late: no list from before the first command
    prepare = run.state["stages"].get("prepare") or {}
    begins = compose_name._seconds(prepare.get("started_at") or prepare.get("at")) if seen.get("late") else None

    def old(made):
        return begins is not None and made is not None and made + 1 < begins

    def fresh(key, made):
        return brought and (key not in known if known is not None else begins is not None and made is not None and not old(made))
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
    for ident, names, project, folder, at, *_ in containers:
        name = next((each for each in names.split(",") if "/" not in each), names)
        mine, where = _key("container", ident), os.path.realpath(folder) if folder else ""
        new.add(mine)
        made = compose_name._seconds(" ".join(at.split()[:3]), "%Y-%m-%d %H:%M:%S %z")
        in_attempt = project and project == own or where.startswith(root + os.sep) and compose_name._IN_ATTEMPT.search(where)
        # compose makes the person's container anew under its name and project; one of `docker run` is another one then
        key = _key("container", name, project) if project else mine
        if key not in theirs and fresh(mine, made) and not in_attempt:
            ours.add(mine)
        is_theirs = tell("container", name, key, key in theirs or not in_attempt and mine not in ours and mine not in earlier and bool(first or folder or old(made)))
        if project:
            whose[project] = whose.get(project) or is_theirs
    execute = inputfiles._dict(run.state.get("execute"))
    start, stop = (compose_name._seconds(execute.get(key)) for key in ("started_at", "stopped_at"))
    for name, project, at, *_ in volumes:
        key, made = _key("volume", name, at), compose_name._seconds(at)   # one that was removed and made again is another one
        new.add(key)
        if project and project == own:
            continue
        if key not in theirs and not whose.get(project) and fresh(key, made):
            ours.add(key)
        by_worker = project not in whose and None not in (start, stop, made) and start < made + 1 and made <= stop   # docker tells whole seconds
        is_theirs = whose.get(project, True) or not project or key in not_its if first else whose.get(project, not by_worker) if project else old(made)
        tell("volume", name, key, key in theirs or is_theirs and key not in ours and key not in earlier)
    if brought and (known is None or {_key("container", one[0]) for one in containers} - known or not note.with_name("later").exists()):   # an `up` in the background can have made no container yet
        note.unlink(missing_ok=True)
        note.with_name("later").unlink(missing_ok=True)
    run.docker_known = new
    if seen != (now := {**seen, "theirs": sorted(theirs), "ours": sorted(ours)}):
        run.state["docker_seen"] = now
        with contextlib.suppress(OSError):   # the reports can have been removed meanwhile: the next record of the stage tells it
            run.save()
    return found


def _beside(spec):
    """The output folders of the trial: a fresh start has one of its own."""
    out = os.path.dirname(spec["trial"].get("output_dir") or "")
    return [each.path for each in os.scandir(out)] if out and os.path.isdir(out) else []
