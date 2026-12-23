"""An attempt whose ajx is gone in the middle of a stage (a kill, a crash, a lost machine): its state still
says "running". The Go CLI has the same rule (internal/runner/abandoned.go)."""

import socket
from pathlib import Path

from . import runner, util, worker_owner


def look(run_dir, state):
    """What became of an attempt whose state says "running": {stage, worker, pid, cleanup}; None when an ajx
    may be at work on it, or when nothing is running. The lock of the output folder is what an ajx at work
    holds, so what became of a dead one's lock does not matter: another command may have replaced or removed
    it since."""
    run_dir = Path(run_dir)
    stage, began = _running(state)
    if not stage or not _left(run_dir.parent.parent, began):
        return None
    try:
        again = util.read_json(run_dir / "state.json", {})
    except (OSError, ValueError):
        return None
    if _running(again) != (stage, began):  # the ajx finished between the two reads
        return None
    status = lambda name: ((state.get("stages") or {}).get(name) or {}).get("status")  # noqa: E731
    worker, pid = _worker(run_dir, state) if status("execute") else ("not_started", 0)
    cleanup = {"done": "ran", "running": "cut", "interrupted": "cut", "error": "cut"}.get(status("teardown"), "not_run")
    return {"stage": stage, "worker": worker, "pid": pid or None, "cleanup": cleanup}


def _worker(run_dir, state):
    if util.worker_settled(state):
        return worker_owner.HAS_ENDED, 0
    record = run_dir / "execute.process.json"
    worker, pid = worker_owner.recorded_worker(record)
    if state["stages"]["execute"].get("status") != "running" and not record.is_file():
        worker = worker_owner.HAS_ENDED  # it came back, and no launch is on record
    try:
        kind = ((util.read_json(run_dir / "environment.json", {}) or {}).get("runner") or {}).get("type")
    except (OSError, ValueError, AttributeError):
        kind = None
    backend = (state.get("environment") or {}).get("backend")
    if worker == worker_owner.HAS_ENDED and (kind == "docker" or backend not in (None, "", "local")):
        return worker_owner.NOT_CERTAIN, 0  # only the client on this side has ended
    return worker, pid


def _running(state):
    stages = (state.get("stages") if isinstance(state, dict) else None) or {}
    for name in runner.STAGES:
        record = stages.get(name) or {}
        if isinstance(record, dict) and record.get("status") == "running":
            return name, record.get("started_at") or record.get("at") or ""
    return "", ""


def _left(out, began):
    """No ajx that could have begun a stage at that time holds the output folder now. A lock of another
    machine proves nothing."""
    path = out / ".lock"
    try:
        if not path.lstat().st_size:
            return True
    except OSError as exc:
        return isinstance(exc, FileNotFoundError)
    lock, host = runner._lock_record(path), socket.gethostname()
    if not host or lock.get("host") != host:
        return False
    try:
        if not lock.get("pid") or not runner._pid_alive(int(lock["pid"])):
            return True
        return util.parse_ts(began) < util.parse_ts(lock.get("at"))
    except (TypeError, ValueError, OverflowError, AttributeError):
        return False


def may_run(found):
    """Its worker, or a program it started, runs or may still run."""
    return bool(found) and found["worker"] not in (worker_owner.HAS_ENDED, "not_started")


def short(found):
    """What became of the worker, for a list."""
    return {"not_started": "its worker never started", worker_owner.RUNS: "its worker still runs",
            worker_owner.CHILD_RUNS: "a program its worker started still runs", worker_owner.HAS_ENDED: "its worker has ended",
            worker_owner.NOT_CERTAIN: "its worker may still run"}[found["worker"]]


def text(found, run_id, trial, cli="ajx"):
    """What the attempt is and what repairs it. trial is the trial's file as it goes on a command line."""
    pid = found["pid"]
    worker = {"not_started": "its worker never started",
              worker_owner.RUNS: f"its worker STILL RUNS (pid {pid}), with no time limit",
              worker_owner.CHILD_RUNS: f"its worker ended, but a program it started STILL RUNS (pid {pid})",
              worker_owner.HAS_ENDED: "its worker has ended",
              worker_owner.NOT_CERTAIN: "ajx cannot tell whether its worker still runs"}[found["worker"]]
    cleanup = {"not_run": "its cleanup did not run", "cut": "its cleanup did not finish", "ran": "its cleanup ran"}[found["cleanup"]]
    return (f"{run_id} was abandoned during {found['stage']}, the ajx that ran it is gone: {worker}; {cleanup}. "
            f"Repair it with: {cli} run {trial} --runs {run_id}")
