"""A worker that a killed ajx left at work, and whose reports are gone since: removed, moved or replaced. The copy of its
launch record in /tmp still names it (worker_owner.LEFT_DIR). The Go CLI has the same rules (internal/runner/leftworker.go)."""

import json
import os
import re
import subprocess
import time
from pathlib import Path

from . import runner, worker_owner


CONTAINER_UP = "container"   # its docker client has ended, its container has not


def look(out, named=None, every=False):
    """[{path, state, run, stage, pid, at, output, trial, container}] of what may still run for this output folder and is on
    no record there; with `every` also what is on record. [] while an ajx is at work in it: that one looks after its own."""
    files = {}
    for name in runner._output_names(out, named):
        for path in worker_owner.left_files(name):
            record = _read(path)
            if record:
                files.setdefault(record["token"], (path, record))
    if not files or runner.live_record(out, named):
        return []
    known, found = _on_record(out), []
    for token, (path, record) in sorted(files.items(), key=lambda item: str(item[1][1].get("at"))):
        if token in known and not every:
            continue   # `ajx run` ends that one, and `ajx status` tells of it
        state = _state(path, record)
        if state == worker_owner.HAS_ENDED:
            worker_owner.forget_left(token)
        else:
            found.append({"path": str(path), "state": state, "on_record": known.get(token, ""), "pid": record["pid"], "container": _container(record),
                          "copies": str(path.with_name("*-" + path.name.rpartition("-")[2])),
                          **{key: str(record.get(key) or "").encode("utf-8", "replace").decode() for key in ("run", "stage", "at", "output", "trial")}})
    return found


def _read(path):
    """The launch record in a file that is surely this user's."""
    fd = runner._open_beside(path, os.O_RDONLY)
    if fd is None:
        return None
    os.close(fd)
    try:
        return worker_owner._read_record(path)
    except (worker_owner.WorkerStopError, RecursionError):
        return None


def _on_record(out):
    """{token: record} of the launches that an attempt in the output folder itself tells of. (Those of a copy too: a run
    refuses it and says how to take it over.) A folder without its state.json is no attempt any more."""
    tokens = {}
    for path in [*Path(out).glob("runs/*/*.process.json"), *Path(out).glob("synthesis/*.process.json")]:
        if path.parent.name != "synthesis" and not path.with_name("state.json").is_file():
            continue
        try:
            token = json.loads(path.read_text(encoding="utf-8"))["token"]
            if token not in tokens or not worker_owner.copied(path):   # not that of a copy beside it (`cp -r runs/a-r1 runs/a-r1-old`)
                tokens[token] = str(path)
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            continue
    return tokens


def _container(record):
    found = record.get("container")
    return found["id"] if isinstance(found, dict) and re.fullmatch("[0-9a-f]{64}", str(found.get("id"))) else ""


def _docker(record, *args):
    """One docker command about the recorded container: (what it printed, why it failed)."""
    env = record["container"].get("env")
    env = {key: str(value) for key, value in (env if isinstance(env, dict) else {}).items() if key in ("DOCKER_HOST", "DOCKER_CONTEXT")}
    try:
        done = subprocess.run(["docker", *args, _container(record)], env={**os.environ, **env}, stdin=subprocess.DEVNULL,
                              capture_output=True, text=True, errors="replace", timeout=10, start_new_session=True)
    except (OSError, subprocess.SubprocessError) as exc:
        return "", type(exc).__name__
    return done.stdout.strip(), done.stderr.strip()[-300:] or "no answer" if done.returncode else ""


def _state(path, record):
    state, began = worker_owner.recorded_worker(path), time.monotonic()
    # An owner that nobody asks looks once a second whether the last of it has ended, and gives no answer while it ends.
    limits = {worker_owner.CHILD_RUNS: 3, worker_owner.NOT_CERTAIN: 0.5}
    while time.monotonic() < began + limits.get(state, 0) and not worker_owner.worker_left(path):
        time.sleep(0.1)
        state = worker_owner.recorded_worker(path)
    if state != worker_owner.HAS_ENDED or not _container(record):
        return state
    # Only the client on this side has ended. The id is Docker's own: it is never given twice.
    said, problem = _docker(record, "container", "inspect", "--format", "{{.State.Running}}")
    if said == "false" or "no such container" in problem.lower():
        return worker_owner.HAS_ENDED
    return CONTAINER_UP if said == "true" else worker_owner.NOT_CERTAIN


def command(left, trial="", own=None, cli="ajx"):
    """The command that ends them. own: the folder is the one that the trial file names; None: not known."""
    quoted = lambda path: "'" + str(path).replace("'", "'\"'\"'") + "'"  # noqa: E731
    trial = trial or left[0]["trial"]
    return (f"{cli} run {quoted(trial) if trial else '<trial>'} --end-left-worker"
            + ("" if own else f" --output {quoted(left[0]['output'])}"))


def text(left, trial="", own=None, cli="ajx"):
    """What a person has to hear before a start; "" when nothing is left."""
    if not left:
        return ""
    names, unsure = [], []
    for one in left:
        what = "the worker" if one["stage"] == "execute" else f"a model call ({one['stage']})"
        what = {worker_owner.CHILD_RUNS: "a program that was started by ", CONTAINER_UP: "the container of "}.get(one["state"], "") + what
        names.append(f"{what} of {one['run']}, started {one['at']} (pid {one['pid']}"
                     + (f", container {one['container'][:12]}" if one["container"] else "") + ")")
        if one["state"] == worker_owner.NOT_CERTAIN:
            unsure.append(f" ajx cannot reach pid {one['pid']}, so this is not certain. If that is another program now (a restart, a "
                          f"new container), delete {one['copies']} and go on.")
    runs = "MAY STILL RUN" if len(unsure) == len(left) else "STILL RUNS" if len(left) == 1 else "STILL RUN"
    return (f"{', '.join(names)} {runs}, with no time limit. The ajx that started it is gone, and its reports in {left[0]['output']} were "
            f"removed, moved or replaced since. A start now would be a second one beside it. End it with: "
            f"{command(left, trial, own, cli)} (or put the moved folder back: `ajx run` then ends it and finishes that attempt).{''.join(unsure)}")


def refuse(spec, cli="ajx"):
    """Raise when a start in the spec's output folder would run beside such a worker."""
    problem = problem_of(spec, cli)
    if problem:
        raise runner.LockedError(problem)


def problem_of(spec, cli="ajx"):
    out = spec["trial"]["output_dir"]
    return text(look(out, spec.get("_output_name")), spec["path"], spec.get("_own_output_dir") in (None, "", out), cli)


def end(out, named, log, every=True):
    """End them, each through its owner, which proves itself with the record's token: no process is signalled by its number.
    `every`: also what is on record. Returns (how many ended, how many may still run)."""
    ended = failed = 0
    for one in look(out, named, every):
        path, record, name = one["path"], _read(Path(one["path"])), f"{one['stage']} of {one['run']} (pid {one['pid']})"
        if not record:
            continue   # it went just now
        if one["on_record"] and not worker_owner.copied(one["on_record"]):
            path = one["on_record"]   # the attempt keeps the proof of its end
        try:
            if one["container"]:   # first: the record keeps its id until it is gone
                problem = _docker(record, "rm", "-f", "-v")[1]
                if problem and "no such container" not in problem.lower():
                    raise RuntimeError(f"docker did not remove its container {one['container'][:12]}: {problem}")
            proven = worker_owner.stop_recorded(path)
        except (OSError, RuntimeError) as exc:
            failed += 1
            log(f"{name} is not confirmed ended: {exc}")
            continue
        ended += 1
        log(f"ended {name}" + ("" if proven else f": {worker_owner.unproven_reason(path)}")
            + (". Its reports are there: `ajx status` names the command that finishes it, but no cleanup can run in its container, which is removed"
               if one["on_record"] and one["container"] else ". Its reports are there: `ajx status` names the command that runs its cleanup" if one["on_record"]
               else ". Its cleanup did not run: look by hand for what it made" if one["stage"] == "execute" else ""))
        worker_owner.forget_left(record["token"])
    return ended, failed
