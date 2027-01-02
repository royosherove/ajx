"""While the commands of a trial run on this machine, a script of ajx (assets/docker-guard.sh) stands before docker in PATH. It does not run what would
remove or stop a container or volume that is not of the attempt. Whose it is comes from lists of what docker has, taken before the first command and
before the checks and the cleanup. Not covered, and told in the docs: a full path to docker, a command that sets PATH anew, a docker library, a
container that has docker's socket, another machine's docker, podman. (Go: internal/runner/dockerguard.go.)"""
import contextlib
import functools
import hashlib
import json
import os
import re
import shlex
import shutil
import tempfile
import time
import types
from pathlib import Path

from . import compose_left, compose_name, docker_notes, environments, inputfiles, other_shell, payers, unrun_setup, util

_SCRIPT = Path(__file__).resolve().parents[2] / "assets" / "docker-guard.sh"
_NAME, _WAITS, _QUICK = "docker-guard", 5, 2
_BEGAN = util.now()   # no command of this process began before
_CONTAINER = '{{.ID}}\t{{.Names}}\t{{.Label "com.docker.compose.project"}}\t{{.Label "com.docker.compose.project.working_dir"}}\t{{.CreatedAt}}'
_NETWORK = '{{.ID}}\t{{.Name}}\t{{.Label "com.docker.compose.project"}}\t{{.CreatedAt}}'
_OF_DOCKER = ("bridge", "host", "none", "docker_gwbridge", "ingress")   # networks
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
            docker_notes.forget(run, "switched")   # the worker's switch is another matter
    return run_stage


def attempt(method):
    """For all that a run does with an attempt. The folder stays until then: a setup can keep the path of docker, and a command goes on in the background."""
    @functools.wraps(method)
    def run_attempt(run, *args, **words):
        try:
            return method(run, *args, **words)
        finally:
            after(run)
            if run.done("prepare") and not run.state["stages"].get("teardown"):   # the next ajx goes on from here. A preparation that failed is done anew, with a list of its own
                see(run)
            _drop(run)   # also those of an ajx that was killed
            run.guard_folder = run.guard_also = None
            docker_notes.write(run, over=True)
    return run_attempt


def _drop(run):
    _remove(run.run_dir / _NAME)
    if run.guard_also:
        _remove(run.guard_also)
        docker_notes.tidy()
    made = str(run.state.get("docker_guard") or "")
    if os.path.dirname(made) == os.path.normpath(tempfile.gettempdir()) and os.path.basename(made).startswith(f"ajx-{_NAME}-"):
        _remove(Path(made))


def _remove(folder):
    with contextlib.suppress(OSError):   # a command can have closed it, or put something else there
        if folder.is_symlink() or folder.is_file():
            folder.unlink()
        folder.chmod(0o700)
    shutil.rmtree(folder, ignore_errors=True)


def stands(run, ctx, at):
    """Makes the script stand before docker for these commands. at: prepare, verify or teardown. util.guarded puts it into the PATH of each command."""
    here = not run.environment_profile or run.environment_profile["backend"] == "local"
    commands = [cmd for key in ("setup", "preflight", "verify", "teardown") for cmd in run.spec.get(key) or () if cmd.get("run") and (here or cmd.get("location") == "host")]
    run.guard_asked, run.guard_missing = True, None
    if here:
        commands += _of_ajx(run.spec)
    docker, _, path = _here(run, ctx)
    if not commands or not docker:
        return
    run.docker_ctx = {**ctx, "check_env": dict(ctx.get("check_env") or {})}
    if at == "teardown":   # one that was only slow before is asked once more: without an answer nothing is removed
        run.docker_hangs = False
    run.docker_is = ""
    _is_right(run)
    run.docker_from, run.prepared_here = run.docker_from or time.time(), run.prepared_here or at == "prepare"
    theirs = _look(run, first=at == "prepare")
    if theirs is None and not run.docker_hangs and "podman" in " ".join(compose_left.ask(docker, None, "--version", most=2)[0]):   # it does not know these questions
        if at == "prepare" and compose_left.trial_says(run, compose_left.SAYS_DOCKER, "setup", "preflight", "verify", "teardown"):
            run.log(f"[{run.run_id}] NOTE docker is podman here, and ajx does not stand before podman: a command that removes your own container or volume is not stopped")
        return
    if not run.guard_folder:
        _drop(run)   # of an ajx that was killed
        run.guard_folder = run.run_dir.resolve() / _NAME
    since = ""
    if run.environment_profile and not run.state.get("docker_seen"):   # its commands cannot be given another docker: they name it themselves, and ajx asked the usual one, in vain
        prepare = run.state["stages"].get("prepare") or {}
        since = min(prepare.get("started_at") or prepare.get("at") or _BEGAN, _BEGAN)   # of this run: its attempts can share a stack
    server = (run.state.get("docker_seen") or {}).get("server") or ""
    moved = server and run.docker_is and run.docker_is != server
    stands_as = "teardown" if moved else at
    if moved:   # the age of each thing tells there, and a check removes nothing older either
        since = _begins(run)
        if at != "teardown" and uses(run):
            run.log(f"[{run.run_id}] WARNING {_moved(run, run.docker_is)}. The commands of this stage reach that one")
    if at != "teardown" and (moved or run.docker_hangs):   # there the script holds each command that names no docker itself
        server = ""
    elif server and run.docker_hangs:   # the script would wait for it too
        server = "slow"
    script = f" ajx_at={stands_as} ajx_own={shlex.quote(run.state.get('compose_project') or '?')} ajx_since={shlex.quote(since)} ajx_began={shlex.quote(_begins(run))} ajx_server={shlex.quote(server)} ajx_usual={shlex.quote(_usual(run))}\n" + _SCRIPT.read_text(encoding="utf-8")
    run.guard_files = {"theirs": "".join(line + "\n" for line in theirs or ()), "silent": "" if theirs is None else None,
                       **{name: script for name in ("docker", "docker-compose") if shutil.which(name, path=path)}}
    if at == "prepare" and run.docker_noted and (off := docker_notes.fail(run)):   # before the first worker
        run.log(f"[{run.run_id}] WARNING {off}. Until that is right the cleanup holds each docker container, volume and network that a worker makes under a fixed name, and you remove it yourself")
    problem = _make(run)
    alone = not problem and run.guard_alone   # the one in the reports can be deleted while the cleanup works
    if not problem and not run.environment_profile:   # for a plugin of the trial that starts its own
        ctx["check_env"] = {**(ctx.get("check_env") or {}), "PATH": docker_notes.path(run) + os.pathsep + path}
    if problem and at == "teardown" and moved:
        run.guard_missing = held_elsewhere(run)
    elif (problem or alone) and at == "teardown" and (theirs is None or theirs):   # the one place where a docker command can take what is not the attempt's: the person looks first
        what = "docker gave ajx no whole answer" if theirs is None else f"docker has what this attempt did not make: {', '.join(theirs[:3])}" + (f" and {len(theirs) - 3} more" if len(theirs) > 3 else "")
        run.guard_missing = {"why": f"ajx cannot stand before docker ({problem or alone}), and {what}. So the cleanup could remove your own containers or volumes",
                             "step": f"Look what the cleanup would remove. If that is only the attempt's own, type `{unrun_setup.STAYS} {shlex.quote(str(ctx['workspace']))}`"}
    elif problem:
        _tell(run, problem)


def _of_ajx(spec):
    """The commands of the trial that ajx starts by itself, where the worker runs."""
    return [*filter(None, (spec["trial"].get("product_version_cmd"), spec["task"].get("identity_cmd")))]


def _here(run, ctx):
    """The docker that the commands on this machine find, None for none, what it gets, and all their places for programs."""
    given = ctx.get("check_env") or {}
    if run.environment_profile:   # its commands have one of two PATHs, and nothing of the person's that leads to another docker (environments.host_env)
        keys = ("teardown", "setup", "preflight", *(() if _of_ajx(run.spec) else ("verify",)))
        first = next((cmds[0] for key in keys if (cmds := run.spec.get(key))), {})   # when the two have another docker each, that of the cleanup is asked
        ways = [given.get("PATH") or environments._PATH, os.environ.get("PATH")]
        if first.get("location") == "host" or run.environment_profile["backend"] != "local":
            ways.reverse()
        path = os.pathsep.join(filter(None, (*ways, environments._PATH)))
        return shutil.which("docker", path=path), {"PATH": path, "HOME": "/nonexistent"}, path
    env = util.child_env(given, payers.commands_unset(ctx))
    path = env.setdefault("PATH", util.SHELL_PATH)
    return path and shutil.which("docker", path=path), env, path


def now(run, ctx):
    """The folders for the command that starts now, None when it needs none. An earlier one can have removed the reports, and the folder in them."""
    if not run.guard_asked:   # no stage has asked: a version command after a cleanup that was held
        stands(run, ctx, "verify")
    if any(not (each / name).exists() for each in docker_notes.places(run) for name in ("docker", "theirs")) and (problem := _make(run)):
        _tell(run, problem)
    return docker_notes.path(run) or None


def _make(run):
    """Writes the folder: in the reports, or in a folder of its own where that one cannot serve. Without any the commands run as ever: the caller says the problem."""
    problem = _write(run, run.guard_folder, run.guard_also)
    if problem:
        with contextlib.suppress(OSError):
            made = tempfile.mkdtemp(prefix=f"ajx-{_NAME}-")
            run.state["docker_guard"], run.guard_folder = made, Path(made)
            os.chmod(made, 0o755)
            with contextlib.suppress(OSError):   # as in _look
                run.save()
            problem = _write(run, run.guard_folder, run.guard_also)
    if problem:
        _drop(run)
        run.guard_folder = run.guard_also = None
    elif not run.guard_also or _write(run, run.guard_also, run.guard_folder):
        run.guard_alone = docker_notes.make_also(run, _write, f"ajx-{_NAME}-")
        if not run.guard_alone:
            problem = _write(run, run.guard_folder, run.guard_also)   # each knows the other
    return problem


def _tell(run, problem):
    if not run.guard_told:
        run.guard_told = True
        run.log(f"[{run.run_id}] WARNING ajx cannot stand before docker in this attempt, so a command that removes your own container or volume is not stopped: {problem}")


def _write(run, folder, also):
    if os.pathsep in str(folder):
        return f"no folder with a : in its name can stand in PATH: {folder}"
    try:
        if folder.is_symlink():   # never into another folder
            folder.unlink()
        folder.mkdir(parents=True, exist_ok=True)
        for name, text in run.guard_files.items():
            if text is None:
                (folder / name).unlink(missing_ok=True)
                continue
            if name.startswith("docker"):
                text = f"#!/bin/sh\nset +eu\najx_dir={shlex.quote(str(folder))} ajx_also={shlex.quote(str(also or ''))}{text}"
            (folder / "new").write_text(text, encoding="utf-8")
            (folder / "new").chmod(0o755)
            os.replace(folder / "new", folder / name)   # a command in the background can ask now
    except OSError as exc:
        return str(exc)
    # a disk mounted with noexec: a shell goes on to the next docker
    return "" if os.access(folder / "docker", os.X_OK) else f"no program can be started from {folder}"


def held(run):
    """What a command since the last call would have removed and was not run: names, "silent" when docker had not answered, "elsewhere" when it was another one; ""."""
    end, places = time.monotonic() + 2, docker_notes.places(run)
    while time.monotonic() < end and any(next(each.glob("[0-9]*"), None) for each in places):   # one in the background still asks docker
        time.sleep(0.02)
    lines = [line for each in places if (each / "held").exists() for line in (each / "held").read_text(encoding="utf-8").splitlines()]
    if not lines and docker_notes.did(run, "held"):   # no room on the disk
        lines = [LOST]
    docker_notes.forget(run, "held")
    return next((line for line in lines if line in ("silent", LOST, ELSEWHERE)), None) or ", ".join(dict.fromkeys(lines))


def after(run):
    """After a command of a setup or a check: what it brought is the attempt's, and what was not run is told, also when the command hid it."""
    if (names := held(run)) == ELSEWHERE:
        run.log(f"[{run.run_id}] WARNING a docker command was not run: docker leads to another server than before, so it can reach what is yours there")
    elif names:
        run.log(f"[{run.run_id}] WARNING {run._held_docker(names)['why'].replace(' of the cleanup', '')}")
    _setup_switched(run)
    if (seen := run.state.get("docker_seen")) and not seen.get("named") and docker_notes.did(run, "named"):
        seen["named"] = True   # commands of the trial say themselves which docker: nothing is asked before them
        with contextlib.suppress(OSError):
            run.save()
    if docker_notes.did(run, "brought"):
        _look(run)


def see(run):
    """Looks where no command of a stage does: before a worker, and at the end. A trial without docker is asked nothing."""
    seen = run.state.get("docker_seen") or {}
    if seen.get("server"):
        run.docker_ctx = run.docker_ctx or run.ctx()
        _look(run)


def _look(run, first=False):
    """Lists what docker has and tells what of it is not of the attempt: ["container NAME", "volume NAME", "network NAME"]; None when docker gives no answer.
    first: before the first command of the attempt. What came after the last look of the ajx before this one, while none worked on the attempt, is not of it either. When a command since the last look has made something ("brought"), what is new is the attempt's."""
    ctx = run.docker_ctx
    docker, env, _ = _here(run, ctx)
    if not docker or run.docker_hangs:
        return None

    def ask(*args):
        lines, whole = compose_left.ask(docker, env, *args, most=_WAITS)
        return [(line + "\t\t\t\t").split("\t") for line in lines] if whole else None
    began = time.monotonic()
    unknown = []
    containers = ask("ps", "-a", "--no-trunc", "--format", _CONTAINER)
    volumes = None if containers is None else ask("volume", "ls", "-q")
    if volumes:   # one can be gone by now: the answer has the others
        names = [name for name, *_ in volumes]
        volumes = [(line + "\t\t").split("\t") for line in compose_left.ask(docker, env, "volume", "inspect", "--format", _VOLUME, *names, most=_WAITS)[0]] or None
        unknown = [f"volume {name}" for name in names if name not in {row[0] for row in volumes or ()}]   # whose it is nobody knows
    networks = None if volumes is None else ask("network", "ls", "--no-trunc", "--format", _NETWORK)
    if networks is None and volumes is not None and time.monotonic() - began < _WAITS:   # a proxy before docker can keep them away, and then nobody removes one
        networks = []
    if networks is None:
        run.docker_hangs = time.monotonic() - began >= _WAITS   # not waited for at each stage
        return None
    if was := (run.state.get("docker_seen") or {}).get("server"):
        run.docker_is = _which(run)
        if run.docker_is != was:   # the lists of the first one say nothing here
            return None
    brought = docker_notes.did(run, "brought")
    last, known = (run.state.get("docker_seen") or {}).get("last"), run.docker_known
    again = known is None and (last is not None or not run.prepared_here)   # the first look of this ajx at an attempt of the one before. That one can have got no list: docker was off
    seen = run.state.setdefault("docker_seen", {"trial": docker_notes.trial_key(run), "theirs": [], "ours": [], **({} if first else {"late": True})})   # late: no list from before the first command: docker was off then, so only the age of a thing tells
    prepare = run.state["stages"].get("prepare") or {}
    begins = compose_name._seconds(prepare.get("started_at") or prepare.get("at")) if seen.get("late") else None

    def old(made):
        return begins is not None and made is not None and made + 1 < begins

    execute = inputfiles._dict(run.state.get("execute"))
    start, stop = (compose_name._seconds(execute.get(key)) for key in ("started_at", "stopped_at"))   # the end is not known when ajx was killed and the worker did not end by itself: what came then can be the person's

    def by_worker(made):   # docker tells whole seconds
        return None not in (start, stop, made) and start < made + 1 and made <= stop

    def fresh(key, made):
        if again:   # docker can have been off before the commands of this ajx
            return brought and made is not None and made + 1 > run.docker_from
        return brought and (key not in known if known is not None else begins is not None and made is not None and not old(made))
    met = set(seen.get("met") or ())   # in the stack of another attempt: not this one's, but its note says nothing against that one
    theirs, ours = set(seen["theirs"]), set(seen["ours"])
    before = {*(last or ()), *theirs, *ours}
    docker_notes.write(run)   # a disk that is full by now shows only so
    run.notes_off = blind = seen.get("notes") or docker_notes.fail(run)   # then only what is surely the attempt's is not held. What was missed meanwhile stays unknown when it is right again
    notes = docker_notes.of_all(run, first or again or bool(blind))   # of all attempts, also of other trials
    left = {key for each in notes.values() for key in each.get("ours") or ()}
    earlier = {key for each in notes.values() if each.get("same") for key in each.get("ours") or ()}   # what those of this trial made
    not_its = {key for name, each in notes.items() if name != run.state.get("compose_project") for key in each.get("theirs") or ()}   # what was there before another one
    own, root = run.state.get("compose_project") or "", os.path.realpath(run.spec["trial"]["workspace_root"])
    homes = {own, *(os.path.basename(str(each)).lower() for each in run.state.get("earlier_workspaces") or ())}   # the names of its workspaces
    found, whose, new, used = unknown, {}, set(), brought   # used: something of the attempt is there
    killed = set()   # the attempt that has it did not come to its end: whose a thing in it is nobody can say for it
    mine, busy = set(), set()   # compose projects in which this attempt has a container, or another one that is at work now

    def named(name):
        return any(each and each in name for each in (*homes, run.state.get("run_token")))

    def gap(name, key, made):   # it came while no ajx worked on the attempt
        since = again and key not in before and not fresh(key, made) and not by_worker(made) and not named(name)
        run.docker_gap = run.docker_gap or since
        return since

    def tell(kind, name, key, is_theirs):
        if is_theirs:
            theirs.add(key)
            found.append(f"{kind} {name}")
        return is_theirs
    for ident, names, project, folder, at, *_ in containers:
        name = next((each for each in names.split(",") if "/" not in each), names)
        ident, where = _key("container", ident), os.path.realpath(folder) if folder else ""
        new.add(ident)
        made = compose_name._seconds(" ".join(at.split()[:3]), "%Y-%m-%d %H:%M:%S %z")
        inside = where.startswith(root + os.sep) and compose_name._IN_ATTEMPT.search(where)
        parts = where[len(root) + 1:].lower().split("/") if inside else ()
        its = bool(project) and project == own or not homes.isdisjoint(parts)
        note = next((notes[part] for part in parts if part in notes), None)   # of the attempt that started it
        in_attempt = its or bool(inside)
        used = used or in_attempt
        # compose makes the person's container anew under its name and project; one of `docker run` is another one then
        key = _key("container", name, project) if project else ident
        if key not in theirs and fresh(ident, made) and not in_attempt:
            ours.add(ident)
        is_theirs = gap(name, ident, made) or first or folder or old(made) or blind and not named(name)
        if in_attempt:   # compose makes a container anew: under this name the person had one when that attempt began, or nobody knows
            is_theirs = not its and (note is None or note.get("late") or key in (note.get("theirs") or ()))
        is_theirs = tell("container", name, key, key in theirs or bool(is_theirs) and ident not in ours and ident not in earlier)
        if project:
            whose[project] = whose.get(project) or is_theirs
            if its:
                mine.add(project)
            elif docker_notes.at_work(note):
                busy.add(project)
            elif not (note or {}).get("over"):
                killed.add(project)

    def look(kind, name, project, key, made):
        nonlocal used
        new.add(key)
        if project and project == own:
            used = True
            return
        others = whose.get(project)
        if others is not False or project in killed:
            met.discard(key)
        # fresh: also when another attempt saw it first, half made: its next look sees whose it is. mine: the worker can have made it
        if key not in theirs and not others and fresh(key, made):
            ours.add(key)
        since = gap(name, key, made)
        if project in mine and not others and key not in theirs | not_its | ours and not first and not since and not blind and not old(made):
            return   # the worker can have made it, or the person: only this attempt takes it for its own
        if (by_worker(made) or blind and key not in not_its) and key not in theirs and not others and named(name):
            return   # its worker named it after its workspace or run token: another attempt that began meanwhile can have met it
        # An attempt made it. A volume that was there without a container the person can have used since.
        if key in ours or key in earlier or not blind and key in left - not_its and (kind == "network" or others is False and key not in theirs):
            theirs.discard(key)
            return
        is_theirs = first or since or old(made)
        if project and others is not None:   # a container of an attempt says nothing about data that was there before it
            is_theirs = is_theirs or others or project not in busy
            if (first or since) and not others and project not in killed and key not in theirs:
                met.add(key)
        elif project:
            is_theirs = first or not by_worker(made)
        tell(kind, name, key, bool(key in theirs or is_theirs or key in not_its or blind))   # more than one attempt met it, and ajx did not see this one make it
    for name, project, at, *_ in volumes:
        look("volume", name, project, _key("volume", name, at), compose_name._seconds(at))   # one that was removed and made again is another one
    for ident, name, project, at, *_ in networks:
        if name not in _OF_DOCKER:
            look("network", name, project, _key("network", name, ident), compose_name._seconds(re.sub(r"\.\d+", "", " ".join(at.split()[:3])), "%Y-%m-%d %H:%M:%S %z"))
    if brought and (known is None or {_key("container", one[0]) for one in containers} - known or not docker_notes.did(run, "later")):   # an `up` in the background can have made no container yet
        docker_notes.forget(run, "brought", "later")
    run.docker_known = new
    now = {**seen, "theirs": sorted(theirs), "ours": sorted(ours), **({"used": True} if used else {}), **({"notes": blind} if blind else {}), "met": sorted(met), "last": sorted(new - theirs - ours)}   # last: what is on record else is not in it
    run.docker_noted = run.docker_noted or used or first and compose_name.speaks_of_docker(run.spec)
    if "server" not in seen and not run.environment_profile and (used or first and run.docker_noted):   # a trial without docker is asked nothing
        began = time.monotonic()
        run.docker_is = _which(run)
        if time.monotonic() - began > _QUICK:   # it would be waited for again and again
            run.docker_is, run.docker_hangs = "", False
        now.update(server=run.docker_is, at=_where(run, run.docker_is))
    if seen != now:
        run.state["docker_seen"] = now
        with contextlib.suppress(OSError):   # the reports can have been removed meanwhile: the next record of the stage tells it
            run.save()
    docker_notes.write(run)
    return found


# Which docker: `docker context use` leads the same words to another server, and a cleanup there misses what the attempt made and can remove the
# person's own. The attempt keeps the id that docker gives itself. No variable or context decides, they are only named. (Go: whichdocker.go.)
ELSEWHERE, LOST = "elsewhere", "lost"


def _asks(run, *args):
    docker, env, _ = _here(run, run.docker_ctx or run.ctx())
    return compose_left.ask(docker, env, *args, most=_WAITS)[0]


def _which(run):
    """The server that the commands reach, "" when docker does not say, or says another one each time (podman behind docker's client)."""
    ident = ""
    for _ in range(0 if run.docker_hangs else 2):
        began, before = time.monotonic(), ident
        ident = re.sub("[^A-Za-z0-9]+", "", "".join(_asks(run, "info", "--format", "{{.ID}}")))
        run.docker_hangs = run.docker_hangs or time.monotonic() - began >= _WAITS
        if run.docker_hangs or not ident or before and ident != before:
            return ""
        was = (run.state.get("docker_seen") or {}).get("server")
        if ident == was or was is None and time.monotonic() - began > _QUICK:   # a slow one is not kept: no second question
            break
    return ident


def _where(run, ident):
    """Names it for the person: context (address, server)."""
    lines = _asks(run, "context", "inspect", "--format", "{{.Name}}\t{{.Endpoints.docker.Host}}")
    name, _, address = lines[0].partition("\t") if len(lines) == 1 else ("default", "", "address unknown")
    address = re.sub(r"(?s)^(\w+://[^/?#]+)[/?#].+", r"\1/...", util.without_password(address))   # what follows the host can be a secret. A socket has no host
    return f"{name} ({address}, server {ident[:8]})"


def _moved(run, ident):
    return f"docker led to another server than when this attempt began: {_where(run, ident)}, and not {util.without_password(run.state['docker_seen'].get('at') or '')}"   # an older ajx kept it


def _usual(run):
    """What leads a command to its docker, as the script writes it."""
    env = _here(run, run.docker_ctx)[1]
    return f"{util.without_password(env.get('DOCKER_HOST', ''))} {env.get('DOCKER_CONTEXT', '')} {env.get('DOCKER_CONFIG') or env.get('HOME', '') + '/.docker'}"


def _right(run, ident):
    """The file that says yes to this docker, for each attempt of the trial that began before it."""
    return other_shell.yes_file(run, f"right-docker-{ident}")


def _begins(run):
    """When the attempt began. A kill in the preparation leaves it only in cut."""
    prepare, cut = run.state["stages"].get("prepare") or {}, run.state.get("cut")
    return prepare.get("started_at") or (cut[0][0] if isinstance(cut, list) and cut and isinstance(cut[0], list) and cut[0] else "") or prepare.get("at") or _BEGAN


def _said_yes(run, ident):
    began = compose_name._seconds(_begins(run))
    with contextlib.suppress(OSError):
        return began is not None and _right(run, ident).stat().st_mtime >= int(began)
    return False


def held_elsewhere(run):
    ident = _which(run) or "unknown"
    then = util.without_password(run.state["docker_seen"].get("at") or "")
    name, back = then.partition(" (")[0], "Lead docker back to that server"
    if name and not _where(run, ident).startswith(name + " ("):
        back += f" (`docker context use {shlex.quote(name)}`)"
    return {"why": f"{_moved(run, ident)}. So the cleanup would miss what this attempt made there, and could remove your own things here", "step": back,
            "or": f"If it is right as it is today, first type `touch {shlex.quote(str(_right(run, ident)))}`: the cleanup works here then, and what this attempt made there stays"}


def uses(run):
    """Something of the attempt was in docker, or a command of the trial names it. Else no question."""
    seen = run.state.get("docker_seen") or {}
    return not seen.get("named") and (seen.get("used") or compose_left.trial_says(run, compose_left.SAYS_DOCKER, "setup", "preflight", "verify", "teardown"))


def asks(run):
    """other_shell.asks for the docker of an attempt that uses one."""
    global _hung
    _setup_switched(run)   # and was killed
    was = (run.state.get("docker_seen") or {}).get("server")
    if not was or not uses(run) or not os.path.isdir(other_shell.where(run)) or not _here(run, run.ctx())[0] or _hung:   # waited for once
        return ""
    now = _which(run)
    _hung = run.docker_hangs
    if now in ("", was) or _said_yes(run, now):
        return ""
    held = held_elsewhere(run)
    return f"{held['why']}. The attempt stays as it is. {held['step']} and repeat this command. {held['or']}"


def _is_right(run):
    """After a yes today's docker is that of the attempt, and nothing that the first one had says what is the person's here."""
    _setup_switched(run)
    was = (run.state.get("docker_seen") or {}).get("server")
    if not was or not next(_right(run, "").parent.glob("right-docker-*"), None):
        return
    now = _which(run) or "unknown"
    if now != was and _said_yes(run, now):
        run.log(f"[{run.run_id}] WARNING {_moved(run, now)}. You said that this is right: what this attempt made there stays, remove it yourself")
        _take(run, now.removesuffix("unknown"))
        run.save()


def _setup_switched(run):
    """A setup typed `docker context use`. That server is the attempt's, by the script's note of it, also after a kill."""
    ident, was = "", (run.state.get("docker_seen") or {}).get("server")
    for folder in (*docker_notes.places(run), run.run_dir / _NAME):
        with contextlib.suppress(OSError):
            ident = (folder / "switched").read_text(encoding="utf-8").strip()
            break
    if ident and was and ident != was:
        _take(run, ident)


def _take(run, ident):
    run.state["docker_seen"], run.docker_known = {"trial": docker_notes.trial_key(run), "late": True, "server": ident, "at": _where(run, ident), "used": True, "theirs": [], "ours": []}, None


_hung = False


class Outside:
    """Stands before docker for the commands that a trial starts outside an attempt: those of doctor, and the version command. No attempt made anything
    there, so all that docker has before the first of them is the person's. tmp: a folder that the caller removes. say: tells the person, before the
    command, that it cannot stand."""

    def __init__(self, tmp, say):
        self.tmp, self.say, self.runs, self.since = Path(os.path.abspath(tmp)), say, {}, ""   # since: the first command

    def __enter__(self):
        return self

    def __exit__(self, *_):
        for run in self.runs.values():
            _drop(run)

    def guard(self, env):
        """For ctx["docker_guard"]."""
        global _hung
        self.since = self.since or util.now()
        key = env.get("DOCKER_HOST")   # which docker answers: two homes without docker's settings lead to one
        if not key:
            context = env.get("DOCKER_CONTEXT")
            with contextlib.suppress(OSError, ValueError, AttributeError):
                context = context or json.loads((Path(env.get("DOCKER_CONFIG") or Path(env.get("HOME") or "/") / ".docker") / "config.json").read_text(encoding="utf-8")).get("currentContext")
            key = f"context {context or 'default'}"
        if key not in self.runs:
            docker, theirs, answered = shutil.which("docker", path=env["PATH"]), [], not _hung   # once is enough for a process
            if not docker:
                return None
            for words in (("ps", "-a", "--format", "container {{.Names}}"), ("volume", "ls", "--format", "volume {{.Name}}"), ("network", "ls", "--format", "network {{.Name}}"), ("--version",)):
                if answered:
                    began = time.monotonic()
                    lines, whole = compose_left.ask(docker, env, *words, most=10)
                    _hung = _hung or time.monotonic() - began >= 10
                    if words[0] != "--version":
                        theirs, answered = theirs + [line for line in lines if line.removeprefix("network ") not in _OF_DOCKER], whole
                    elif "podman" in " ".join(lines):
                        return None
            run_dir = self.tmp / f"docker{len(self.runs)}"
            script = f" ajx_at=prepare ajx_own='?' ajx_since={shlex.quote(self.since)}\n" + _SCRIPT.read_text(encoding="utf-8")
            run = self.runs[key] = types.SimpleNamespace(run_dir=run_dir, state={}, save=lambda: None, guard_also=None, guard_alone="", guard_folder=run_dir / _NAME, guard_files={
                "theirs": "".join(f"{line}\n" for line in theirs), "silent": None if answered else "", "docker": script, "docker-compose": script})
            if (problem := _make(run)) and theirs:
                self.say(f"WARNING ajx cannot stand before docker here, so a command that removes your own container or volume is not stopped: {problem}")
        return docker_notes.path(self.runs[key]) or None

    def held(self):
        """What commands since the last call would have removed; ""."""
        names = next(filter(None, map(held, self.runs.values())), "")
        if names == "silent":
            return "a docker command was not run: docker gave ajx no whole answer before it, so ajx cannot tell what is yours"
        if names == LOST:
            return "a docker command was not run: the list of what docker had before is gone, so ajx cannot tell what is yours"
        return names and f"a docker command was not run, because it would remove or stop what was there before: {names}. An earlier doctor or attempt can have left it: look, and remove it yourself if so"
