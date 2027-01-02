"""A worker that a killed ajx left at work, and whose reports are gone since: removed, moved or replaced. The copy of its
launch record in /tmp still names it (worker_owner.LEFT_DIR). Or the model call that compares the attempts, which no attempt
tells of (_comparison). The Go CLI has the same rules (internal/runner/leftworker.go)."""

import fcntl
import json
import os
import re
import shlex
import socket
import subprocess
import time
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path

from . import abandoned, cut_docker, kept, leftover, older, reporter, runner, util, worker_owner


COMPARISON = "the model call that compares the attempts"
CONTAINER_UP = "container"   # its docker client has ended, its container has not


def look(out, named=None, every=False, holds=False):
    """[{path, state, run, stage, pid, at, output, trial, container}] of what may still run for this output folder and that no
    attempt there tells of; with `every` also what one tells of. While an ajx is at work in it, that one looks after its own.
    `holds`: this process has the lock of the report, so no other report is at work."""
    files, trial, known = {}, str(named or "").partition("\0")[2], _on_record(out)
    paths = [path for name in runner._output_names(out, named) for path in worker_owner.left_files(name)]
    if every and trial:   # the folder can have had another name when they were started
        paths += _left_before(out, trial)
        paths += [path for token, own in known.items() if token and (_made_here(own) or not worker_owner.copied(own)) for path in worker_owner.left_files(token=str(token))]
    for path in paths:
        record = _read(path)
        if record:
            files.setdefault(record["token"], (path, record))
    _add_comparisons(out, files)
    if not files:
        return []
    at_work = (runner.live_record(out, named) or {"pid": os.getpid()})["pid"] != os.getpid()
    there = (runner.live_record(out, named) or {}).get("trial_folder") if at_work and trial else None
    if isinstance(there, dict):   # the second lock goes by the path: that ajx can be at work in a folder that had it before
        at_work = there.get("ino") == (runner.number_of(trial) or {}).get("ino")
    found, reports = [], not holds and _report_at_work(out)
    for token, (path, record) in sorted(files.items(), key=lambda item: str(item[1][1].get("at"))):
        # `ajx report` holds no lock on the folder. Its own lock goes with the folder when that is moved, and its number says
        # nothing in another container.
        if _started_by_a_living(record) or (reports if _comparison(record) else at_work):
            continue
        if token in known and not _comparison(record) and not every:
            continue   # `ajx run` ends that one, and `ajx status` tells of it
        if token in known and (_read(Path(known[token])) or {}).get("stopped") is True:   # a person can have written that
            worker_owner.forget_left(token)
            continue
        state = _state(path, record)
        if state != worker_owner.HAS_ENDED and (_read(path) or {}).get("token") != token:
            continue   # it ended just now, and its ajx took the record away
        if state == worker_owner.NOT_CERTAIN and str(path) == known.get(token) and record.get("host") != socket.gethostname():
            continue   # the folder came from another machine
        if state == worker_owner.HAS_ENDED:
            worker_owner.forget_left(token)
        else:
            found.append(_one(path, record, state, known.get(token, "")))
    return found


def _one(path, record, state, on_record=""):
    return {"path": str(path), "state": state, "token": record["token"], "on_record": on_record, "pid": record["pid"], "container": _container(record),
            "copies": str(path.with_name("*-" + path.name.rpartition("-")[2])), "trial_folder": record.get("trial_folder"),
            **{key: str(record.get(key) or "").encode("utf-8", "replace").decode() for key in ("run", "stage", "at", "output", "trial")}}


def _left_before(out, trial):
    """The records of workers that were started for this output folder before the folder of the trial got another name."""
    found = []
    for path in worker_owner.left_files():
        record = _read(path) or {}
        was = str(record.get("trial") or "")
        if record.get("trial_folder") and was != trial and os.path.basename(was) == os.path.basename(trial) \
                and kept.moved(was, trial, str(record.get("output"))) == os.path.realpath(out) and _started_by({**record, "path": str(path), "on_record": ""}, trial)[0]:
            found.append(path)
    return found


def own_of(left, trial="", named=None):
    """(those of this trial file, those of another folder). A path is no proof: after two folders changed names, or with a clone at
    the old path, it leads to the worker of the other one, which nobody here may end."""
    trial = trial or str(named or "").partition("\0")[2]
    mine, others = [], []
    for one in left:
        is_own, proven = _started_by(one, trial)
        (mine if is_own else others).append({**one, "unproven": not proven})
    return mine, others


def _started_by(one, trial):
    """This trial file lies in the very folder that the worker was started from, whatever path it has now. trial: "" when nobody
    named one: then the folder has to be still at its path, or nothing is there. Returns (whether, whether that is proven)."""
    on_record = bool(one["on_record"]) and _made_here(one["on_record"])
    if not trial:
        trial = one["trial"]
        if on_record or not os.path.lexists(os.path.dirname(trial)):
            return True, True
    folder, was = os.path.dirname(trial), one.get("trial_folder") if isinstance(one.get("trial_folder"), dict) else {}
    if was and util.file_id(folder) != (was.get("dev"), was.get("ino")):
        # A person says so (see Run.refuse_place), or only the trial's folder was made anew: what lies in the output folder is at its place, and a run ends it.
        return on_record and (older.read(Path(one["on_record"]).with_name("state.json")).get("place") == "here"
                              or trial == one["trial"] and os.path.realpath(one["on_record"]).startswith(one["output"] + "/")), True
    if not was or not kept._born(folder):   # of an older ajx; or the disk does not tell when a folder was made, and a number is given again after a delete
        return on_record, on_record
    return kept.same_folder(was, folder, one["path"]), True


def _made_here(record):
    """The launch record lies in the very folder of its attempt, not in a copy, and not in ajx's own."""
    at = Path(record).parent
    if runner._ajxs_copy(at):
        return False
    state = older.read(at / "state.json")
    if not (isinstance(state.get("place"), dict) and state["place"].get("ino")):   # the call of a report, or an older ajx
        return not worker_owner.copied(record)
    return not runner.made_elsewhere(at, state)


def leave(others):
    """What to say of workers that are not surely of this folder, which ajx leaves alone."""
    said = []
    for one in others:
        (name,), unsure = _names([one])
        hand = ", ".join(not unsure and worker_owner.worker_left(one["path"]) or []) or "it"
        said.append(f"{name} {'MAY STILL RUN' if unsure else 'STILL RUNS'}, for {one['output']}. ajx has no proof that it was started from this folder (two folders can have changed names, "
                    "this one can be a new copy or on another disk, or an older ajx started it), so ajx does not end it from here. If its folder has another name now, type "
                    f"`ajx run <its trial file> --end-left-worker` there. If it is of this folder, or its own was deleted, end {hand} by hand.{''.join(unsure)}")
    return " ".join(said)


def then(of, trial, workers, only=False):
    """What to say of the workers that were left for the output folder `of`, where the folder of this trial can have been then: of its own ones
    (only: of these), and of those of `workers` also when they are of another folder."""
    mine, others = own_of(look(of), trial)
    return " ".join(filter(None, (text([one for one in mine if (one["token"] in workers if only else not _comparison(one))], trial, False),
                                  leave([one for one in others if one["token"] in workers]))))


def of_another(path, trial):
    """leave() for the worker whose launch record lies at path, when it may still run and is of another folder than this trial; else ""."""
    token = (_read(path) or {}).get("token")
    for copy in worker_owner.left_files(token=token) if token else ():
        if record := _read(copy):
            one = _one(copy, record, _state(copy, record))
            if one["state"] != worker_owner.HAS_ENDED and not _started_by(one, trial)[0]:
                return leave([one])
    return ""


def _comparison(one):
    """The call of a report, not of an attempt. It blocks no start: a run and a report end it first (end_comparison)."""
    return one.get("run") == "synthesis"


def _started_by_a_living(record):
    return isinstance(record.get("by"), dict) and util.same_process(record["by"])


def _add_comparisons(out, files):
    """The calls that compare the attempts and whose record is in the output folder: the copy in /tmp can be missing, or have
    another name."""
    for path in Path(out).glob("synthesis/*.process.json"):
        record = _read(path)
        if not record or record["token"] in files or worker_owner.copied(path):
            continue
        try:
            at = datetime.fromtimestamp(path.stat().st_mtime, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
        except OSError:
            at = ""
        try:
            trial = json.loads((Path(out) / "matrix-plan.json").read_text(encoding="utf-8")).get("trial_file")
        except (OSError, ValueError, AttributeError):
            trial = ""
        files[record["token"]] = (path, {**record, "output": os.path.realpath(out), "run": "synthesis", "at": at, "trial": trial,
                                         "stage": path.name.removesuffix(".process.json")})


def _report_at_work(out):
    """Somebody holds the lock of the report (render.report_lock)."""
    with _report_lock_now(out, fcntl.LOCK_SH) as free:
        return not free


@contextmanager
def _report_lock_now(out, how):
    """Take that lock if nobody has it: False when somebody has. There is none before the first report."""
    try:
        fd = os.open(Path(out) / ".report.lock", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError:
        yield True
        return
    try:
        try:
            fcntl.flock(fd, how | fcntl.LOCK_NB)
            free = True
        except BlockingIOError:
            free = False
        except OSError:
            free = True
        yield free
    finally:
        os.close(fd)


def clear_reports(out, named, log, purge):
    """Take away what killed reports left in the output folder (purge does the rest). Two at once would meet: a new call has the
    same record. So it waits for a report that writes its pages or ends the old call, and leaves the rest to one that makes a
    call: that one has cleared the place for it."""
    began, said = time.monotonic(), False
    while time.monotonic() < began + 30:
        if not said and time.monotonic() > began + 1:
            said = True
            log("another ajx is making this matrix report; waiting for it")
        with _report_lock_now(out, fcntl.LOCK_EX) as free:
            if free:
                end_comparison(out, named, log, holds=True)
                purge()
                return
        for scratch in runner._reporter_folders(Path(out) / "synthesis"):
            lock = reporter.lock_call(scratch)
            if lock is None:
                return
            lock.close()
        time.sleep(0.02)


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


def _docker(record, *args, wait=10):
    """One docker command about the recorded container: (what it printed, why it failed)."""
    env = util.docker_place(record["container"].get("env"))[0]
    here = {key: value for key, value in os.environ.items() if not env or key not in ("DOCKER_HOST", "DOCKER_CONTEXT")}
    try:
        done = subprocess.run(["docker", *args, _container(record)], env={**here, **env}, stdin=subprocess.DEVNULL,
                              capture_output=True, text=True, errors="replace", timeout=wait, start_new_session=True)
    except (OSError, subprocess.SubprocessError) as exc:
        return "", type(exc).__name__
    return done.stdout.strip(), util.without_password(done.stderr.strip())[-300:] or "no answer" if done.returncode else ""


_SAID = {}   # container, or a docker that gave no answer -> (until when that counts, what it said, the problem)
_SPENT = {}   # docker -> how long its answers took, together


def launch_notes(launch):
    """The notes beside the reports of the launch with this record."""
    try:
        token = json.loads(Path(launch).read_text(encoding="utf-8"))["token"]
    except (OSError, ValueError, KeyError, TypeError, RecursionError):
        token = None
    return worker_owner.left_files(token=token) if isinstance(token, str) and token else []


def container_left(run_dir):
    """(whether it runs: True, or None when docker does not say; the words) of the docker runner's container that an attempt still
    has on record; None: there is none, or docker says that it has ended. ajx takes that record away only when docker says that the
    container is gone, so no answer is no end, whatever else the attempt's state says. It only looks."""
    path = Path(os.path.abspath(run_dir)) / "runner.container.json"
    if not path.is_file():
        return None
    notes = [note for launch in sorted(path.parent.glob("*.process.json")) for note in launch_notes(launch)]   # else Run._container_back has it again from there
    forget = f"`rm {' '.join(shlex.quote(str(name)) for name in (path, *notes))}`"
    try:
        record = {"container": json.loads(path.read_text(encoding="utf-8"))}
    except (OSError, ValueError, RecursionError):
        record = {}
    cid = _container(record)
    if not cid:
        return None, f"its container record cannot be read, so its container may still run: look for it with `docker ps -a`, remove it, then type {forget}"
    where, docker = util.docker_place(record["container"].get("env"))
    known = [answer for key in (docker, cid) if (answer := _SAID.get(key)) and time.monotonic() < answer[0]]
    if known:   # the page asks every second, and a docker that hangs takes long
        _, said, problem = known[-1]
    else:
        began = time.monotonic()
        said, problem = _docker(record, "container", "inspect", "--format", "{{.State.Running}}", wait=3)
        took, answered = time.monotonic() - began, said or "no such container" in problem.lower()
        if answered:
            _SAID[cid] = (began + 10 * took, said, problem)
        _SPENT[docker] = _SPENT.get(docker, 0) + (took if took > 1 else 0)   # quick answers add up on a page that stays open
        if not answered or _SPENT[docker] > 5:   # the other attempts do not wait for it as long again, each
            _SPENT[docker] = 0
            _SAID[docker] = (began + 6 * took, "", "")
    missing, end = "no such container" in problem.lower(), f"`{docker} rm -f {cid[:12]}`"
    if said == "true":
        return True, f"its container {cid[:12]} still runs: end it with {end}"
    if said == "false" or missing and where:
        return None
    if missing:   # of an older ajx
        return None, (f"its container {cid[:12]} is not in the docker that this shell names, and which docker made it is not on record: "
                      f"if it was this one, type {forget}")
    return None, (f"its container {cid[:12]} may still run, for docker does not say that it ended: end it with {end} once docker answers, "
                  f"or, if that docker is gone for good, type {forget}")


def _state(path, record):
    state, began = worker_owner.recorded_worker(path), time.monotonic()
    # An owner that nobody asks looks once a second whether the last of it has ended, and gives no answer while it ends.
    limits = {worker_owner.CHILD_RUNS: 3, worker_owner.NOT_CERTAIN: 0.5}
    while time.monotonic() < began + limits.get(state, 0) and not worker_owner.worker_left(path):
        if state == worker_owner.CHILD_RUNS:   # it answered, so no answer after that is its end
            limits[worker_owner.NOT_CERTAIN] = 3.5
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
    names, unsure = _names(left)
    runs = "MAY STILL RUN" if len(unsure) == len(left) else "STILL RUNS" if len(left) == 1 else "STILL RUN"
    if _comparison(left[0]):
        return (f"{', '.join(names)} {runs}, with no time limit. The ajx that started it is gone, and nothing uses its "
                f"answer. End it with: {command(left, trial, own, cli)}"
                + (" (`ajx run` and `ajx report` end it too, before they go on)." if own and len(unsure) < len(left) else ".") + "".join(unsure))
    return (f"{', '.join(names)} {runs}, with no time limit. The ajx that started it is gone, and its reports in {left[0]['output']} were "
            f"removed, moved or replaced since. A start now would be a second one beside it. End it with: "
            f"{command(left, trial, own, cli)} (or put the moved folder back: `ajx run` then ends it and finishes that attempt).{''.join(unsure)}")


def _names(left):
    """The name of each of them, and for those that ajx cannot reach what to do when that is another program."""
    names, unsure = [], []
    for one in left:
        what = COMPARISON if _comparison(one) else f"the worker of {one['run']}" if one["stage"] == "execute" \
            else f"a model call ({one['stage']}) of {one['run']}"
        what = {worker_owner.CHILD_RUNS: "a program that was started by ", CONTAINER_UP: "the container of "}.get(one["state"], "") + what
        names.append(f"{what}, started {one['at']} (pid {one['pid']}"
                     + (f", container {one['container'][:12]}" if one["container"] else "") + ")")
        if one["state"] == worker_owner.NOT_CERTAIN:
            files = ([] if one["path"] == one["on_record"] else [one["copies"]]) + ([one["on_record"]] if _comparison(one) and one["on_record"] else [])
            unsure.append(f" ajx cannot reach pid {one['pid']}, so this is not certain. If that is another program now (a restart, a "
                          f"new container), delete {' and '.join(files)} and go on.")
    return names, unsure


def refuse(spec, cli="ajx"):
    """Raise when a start in the spec's output folder would run beside such a worker."""
    problem = problems_of(spec, cli)[0]
    if problem:
        raise runner.LockedError(problem)


def texts(out, named=None, trial="", own=None, cli="ajx"):
    """text() for an output folder: why a start would be refused, and what else is left there and blocks none (_comparison, or surely
    of another folder)."""
    left, others = own_of(look(out, named), trial, named)
    calls = [one for one in left if _comparison(one)]
    doubt = [one for one in others if one["unproven"] and not _comparison(one)]
    return (" ".join(filter(None, (text([one for one in left if one not in calls], trial, own, cli), leave(doubt)))),
            " ".join(filter(None, (text(calls, trial, own, cli), leave([one for one in others if one not in doubt])))))


def problems_of(spec, cli="ajx"):
    """texts() for the output folder of a loaded trial."""
    out = spec["trial"]["output_dir"]
    return texts(out, spec.get("_output_name"), spec["path"], spec.get("_own_output_dir") in (None, "", out), cli)


def end(out, named, log, every=True):
    """End them, each through its owner, which proves itself with the record's token: no process is signalled by its number.
    `every`: also what an attempt tells of. Returns (how many ended, how many may still run)."""
    mine, others = own_of(look(out, named, every), named=named)
    ended, failed = _end(mine, log)
    if every and others:
        log(leave(others))
        failed += not ended
    for path in sorted(Path(out).glob("runs/*/state.json")) if every else ():   # the copy in /tmp went with its docker client
        run_dir, state = path.parent, older.read(path)
        words = leftover.container_left(run_dir, state)
        if not words and abandoned.contained(run_dir, state) and not runner.copied_attempt(run_dir, state):
            words = older.worker(state, run_dir)
            if not words and (state.get("environment") or {}).get("backend") == "container" and util.worker_may_run(state):
                words = "the end of its worker is not confirmed: `ajx status` names the command that ends it"
        if words:
            failed += 1
            log(f"{run_dir.name}: {words}")
    return ended, failed


def end_comparison(out, named, log, holds=False):
    """End the call of a killed report before another report or run goes on. One that gives no answer is left to end(), which
    waits for it."""
    _end([one for one in own_of(look(out, named, holds=holds), named=named)[0] if _comparison(one) and one["state"] != worker_owner.NOT_CERTAIN], log)


def end_lost_comparison(spec, log):
    """That for a call whose record went with the reports. (The others end under the lock of the report: a new call has the
    same record.)"""
    _end([one for one in own_of(look(spec["trial"]["output_dir"], spec.get("_output_name"), every=True), spec["path"])[0]
          if _comparison(one) and not one["on_record"] and one["state"] != worker_owner.NOT_CERTAIN], log)


def _end(left, log):
    ended = failed = 0
    for one in left:
        path, record, name = one["path"], _read(Path(one["path"])), f"{COMPARISON if _comparison(one) else one['stage'] + ' of ' + one['run']} (pid {one['pid']})"
        if not record or record["token"] != one["token"]:
            continue   # it went just now, or another report took its place
        if one["on_record"] and not worker_owner.copied(one["on_record"]):
            now = _read(Path(one["on_record"]))
            if not now or now["token"] == record["token"]:   # else another report took its place just now
                path = one["on_record"]   # the attempt keeps the proof of its end
        try:
            if one["container"]:   # first: the record keeps its id until it is gone
                problem = _docker(record, "rm", "-f", "-v")[1]
                if problem and "no such container" not in problem.lower():
                    raise RuntimeError(f"docker did not remove its container {one['container'][:12]}: {problem}")
            cut_docker.of_record(path)
            proven = worker_owner.stop_recorded(path)
        except (OSError, RuntimeError) as exc:
            failed += 1
            log(f"{name} is not confirmed ended: {exc}")
            continue
        ended += 1
        log(f"ended {name}" + ("" if proven else f": {worker_owner.unproven_reason(path)}")
            + "".join(f". {one['name']} may still run: end it yourself" for one in cut_docker.on_record(path))
            + (". The ajx that started it is gone, and nothing used its answer" if _comparison(one)
               else ". Its reports are there: `ajx status` names the command that finishes it, but no cleanup can run in its container, which is removed"
               if one["on_record"] and one["container"] else ". Its reports are there: `ajx status` names the command that runs its cleanup" if one["on_record"]
               else ". Its cleanup did not run: look by hand for what it made" if one["stage"] == "execute" else ""))
        worker_owner.forget_left(record["token"])
    return ended, failed
