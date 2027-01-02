"""An attempt whose ajx is gone in the middle of a stage (a kill, a crash, a lost machine): its state still
says "running". The Go CLI has the same rule (internal/runner/abandoned.go)."""

import os
import socket
import time
from pathlib import Path

from . import compose_name, held_sign_in, inputfiles, left_worker, older, render, runner, util, worker_owner


ELSEWHERE = "elsewhere"  # the worker of a copy belongs to the folder it was copied from


def look(run_dir, state):
    """What became of an attempt whose state says "running": {stage, worker, left, cleanup}; None when an ajx
    may be at work on it, or when nothing is running. The lock of the output folder is what an ajx at work
    holds, so what became of a dead one's lock does not matter: another command may have replaced or removed
    it since."""
    run_dir = Path(run_dir)
    stage, began = _running(state)
    if not stage:
        return None
    copied = runner.copied_attempt(run_dir, state)
    if not copied and not _left(run_dir.parent.parent, began):
        return None
    try:
        again = util.read_json(run_dir / "state.json", {})
    except (OSError, ValueError):
        return None
    if _running(again) != (stage, began):  # the ajx finished between the two reads
        return None
    status = lambda name: ((state.get("stages") or {}).get(name) or {}).get("status")  # noqa: E731
    cleanup = {"done": "ran", "running": "cut", "interrupted": "cut", "error": "cut"}.get(status("teardown"), "not_run")
    if cleanup == "ran" and (state.get("teardown") or {}).get("status") in render.TEARDOWN_PROBLEMS:  # it ended, and not well
        cleanup = "cut"
    # a call of its reporting agent is on record, and nobody saw its end
    call = bool(left_worker.container_left(run_dir)) or any(p.name != "execute.process.json" for p in run_dir.glob("*.process.json"))
    made = state.get("environment") if isinstance(state.get("environment"), dict) else {}
    box = made.get("backend") == "container" and (state.get("environment_cleanup") or {}).get("confirmed") is not True   # not confirmed removed
    if copied:  # nobody here is to be stopped or cleaned up after
        return {"stage": stage, "worker": ELSEWHERE, "left": [], "cleanup": cleanup, "held": "", "older": "", "no_retry": False, "call": call, "box": box, "copied": copied}
    worker, left = _worker(run_dir, state, stage) if status("execute") else ("not_started", [])
    return {"stage": stage, "worker": worker, "left": left, "cleanup": cleanup, "call": call, "box": box,
            "held": held_sign_in.note_of(run_dir), "older": older.worker(state, run_dir), "no_retry": stage == "prepare" and bool(state.get("setup_started")) and not state.get("preflight_made")}


def _worker(run_dir, state, stage):
    # a container on record is the worker's, or later that of the agent that tells the journey
    boxed = stage not in ("narrate", "extract") and (run_dir / "runner.container.json").is_file()
    if not boxed and isinstance(state.get("worker_cleanup"), (dict, type(None))) and (util.worker_settled(state) or (state.get("worker_cleanup") or {}).get("later_stage")) or older.ended(run_dir):
        return worker_owner.HAS_ENDED, []
    record = run_dir / "execute.process.json"
    worker, left = worker_owner.recorded_worker(record), worker_owner.worker_left(record)
    if worker == worker_owner.CHILD_RUNS and not left:  # the last of it can have ended just now
        time.sleep(0.3)
        worker, left = worker_owner.recorded_worker(record), worker_owner.worker_left(record)
    if worker not in (worker_owner.RUNS, worker_owner.CHILD_RUNS):
        left = []  # whose they are is not proven
    was = (state.get("execute") or {}).get("process_record")
    if was and not boxed and not os.path.lexists(record) and not left_worker.look(Path(str(was)).parent.parent.parent):
        return worker_owner.HAS_ENDED, []   # the record went with the reports, and its other copy names no worker any more
    if state["stages"]["execute"].get("status") != "running" and not record.is_file():
        worker = worker_owner.HAS_ENDED  # it came back, and no launch is on record
    if worker == worker_owner.HAS_ENDED and boxed:   # what ended is only its docker client: docker is asked
        box = left_worker.container_left(run_dir)
        return (worker_owner.HAS_ENDED if not box else worker_owner.RUNS if box[0] else worker_owner.NOT_CERTAIN), []
    if worker == worker_owner.HAS_ENDED and contained(run_dir, state):
        return worker_owner.NOT_CERTAIN, []  # only the client on this side has ended
    return worker, left


def contained(run_dir, state):
    """The worker is in a container, and the process on record is its docker client."""
    try:
        kind = ((util.read_json(run_dir / "environment.json", {}) or {}).get("runner") or {}).get("type")
    except (OSError, ValueError, AttributeError):
        kind = None
    return kind == "docker" or (state.get("environment") or {}).get("backend") not in (None, "", "local")


def _running(state):
    stages = (state.get("stages") if isinstance(state, dict) else None) or {}
    for name in runner.STAGES:
        record = stages.get(name) or {}
        if isinstance(record, dict) and record.get("status") == "running":
            return name, record.get("at") or record.get("started_at") or ""  # a repeated stage keeps its first started_at
    return "", ""


def _left(out, began):
    """No ajx that could have begun a stage at that time holds the output folder now, by its .lock or by the
    second lock of a run whose folder was removed. A lock of another machine proves nothing."""
    try:
        lock = runner.lock_record(out)
    except (FileNotFoundError, ValueError):
        lock = runner.beside_record(out)
    except OSError:  # who is at work is not known
        return False
    if runner.no_record(lock):
        return True
    host = socket.gethostname()
    if not host or lock.get("host") != host:
        return False
    try:
        if not lock.get("pid") or not runner._record_runs(lock):
            return True
        return util.parse_ts(began) < util.parse_ts(lock.get("at"))
    except (TypeError, ValueError, OverflowError, AttributeError):
        return False


def may_run(found):
    """Its worker, or a program it started, runs or may still run."""
    return bool(found) and found["worker"] not in (worker_owner.HAS_ENDED, "not_started", ELSEWHERE)


def _command(found):
    """A dead ajx leaves more than the worker. What a setup, check, cleanup or reporter command does now is on
    no record, so it is only named."""
    if found["stage"] in ("prepare", "verify", "teardown"):
        return "; a command of that stage may still run"
    return "; a call of its reporting agent may still run" if found["stage"] in ("narrate", "extract") and found["call"] else ""


def short(found):
    """What became of the worker, for a list."""
    if found["worker"] == ELSEWHERE:
        return "a copy of an attempt in another folder"
    return {"not_started": "its worker never started", worker_owner.RUNS: "its worker still runs",
            worker_owner.CHILD_RUNS: "a program its worker started still runs", worker_owner.HAS_ENDED: "its worker has ended",
            worker_owner.NOT_CERTAIN: "its worker may still run"}[found["worker"]] + _command(found)


# These do for an attempt that a dead ajx left what a stop does for a live one: they end its worker, with the
# proof of its launch record, run the task cleanup, release the environment and archive the evidence. No model call.
STOP_STAGES = "teardown,release,archive"


def repair(found, spec, trial, out, run_id, own, refused="", cli="ajx"):
    """How to finish this attempt, with the command. trial and out are paths; own says that out is the output
    folder the trial file names: any other has to be named.
    An attempt that the trial spec no longer plans, or that a run would refuse because the trial or the image changed since
    (refused: "The trial", "": it would not), can only be cleaned up. Beside the worker of an older ajx no command helps before a person has
    looked for it."""
    if found["older"]:
        return "A" + found["older"].removeprefix("a")
    quoted = lambda path: "'" + str(path).replace("'", "'\"'\"'") + "'"  # noqa: E731
    if found["held"]:
        return f"First do what {found['held']} says, then ask again with: {cli} status {quoted(out)}"
    does, again = "Repair it with: ", ""
    if found["no_retry"]:
        does = "Its setup had begun, so its worker never starts; finish its cleanup with: "
    if not trial:
        return f"{does}{cli} run <trial> --output {quoted(out)} --runs {run_id}"   # whether it names out is not known: without it a run there is a new attempt
    if spec is None:  # which folder is its own is not known then
        return f"The trial file cannot be used now: repair it, then ask again with: {cli} status {quoted(out)}"
    cell = next((c for c, r in (runner.unplanned(spec, out)) if f"{c['id']}-r{r}" == run_id), None)
    if refused:
        again = f"{refused} changed since, so it cannot be finished: "
    elif runner._ajxs_copy(f"{out}/runs/{run_id}"):   # a report made there would go with it
        again = "This is ajx's copy, for its cleanup only: "
    elif cell:
        again = "The trial file no longer plans it: "
    if cell and "harness" not in cell:
        again += "put back the cell or model that made it, then "
    command = f"{cli} run {quoted(trial)}{'' if own else ' --output ' + quoted(out)} --runs {run_id}"
    if found["cleanup"] != "ran":
        state = next((state for _, folder, state in inputfiles._attempts(out, every=True) if folder.name == run_id), {})
        deletes = compose_name.cleanup_deletes(spec, inputfiles._dict(state.get("paths")).get("workspace") or "")
        if found["worker"] != "not_started":
            deletes += compose_name.counts_as_workers(spec)
        does, again = deletes + does, again and deletes + again
    if again and found["cleanup"] == "ran" and (found["box"] or found["call"] and found["stage"] in ("narrate", "extract")):   # no teardown: it ended well
        return f"{again}end what may still run of it with: {command} --stages release,archive"
    if again and found["cleanup"] == "ran" and not may_run(found):
        return again + "nothing of it is left to clean up"
    return f"{again}end its worker and clean up with: {command} --stages {STOP_STAGES}" if again else does + command


def text(found, run_id, how):
    """What the attempt is; how is what repair() says."""
    if found["worker"] == ELSEWHERE:
        return found["copied"]
    left = f": {inputfiles.listing(found['left'])}" if found["left"] else ""
    worker = {"not_started": "its worker never started",
              worker_owner.RUNS: f"its worker STILL RUNS, with no time limit{left}",
              worker_owner.CHILD_RUNS: f"its worker ended, but what it started STILL RUNS{left}",
              worker_owner.HAS_ENDED: "its worker has ended",
              worker_owner.NOT_CERTAIN: "ajx cannot tell whether its worker still runs"}[found["worker"]]
    cleanup = {"not_run": "its cleanup did not run", "cut": "its cleanup did not finish", "ran": "its cleanup ran"}[found["cleanup"]]
    return f"{run_id} was abandoned during {found['stage']}, the ajx that ran it is gone: {worker}{_command(found)}; {cleanup}. {how}"
