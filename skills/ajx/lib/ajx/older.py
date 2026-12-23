"""Attempts that ajx v1.2.3 or older made. That version did not record the docker runner's container, and its
Python CLI recorded no process of a worker that still ran. What is not on record is not known: it is never read as
ended. The Go CLI has the same (internal/util/older.go)."""
import os
import shlex
from pathlib import Path

from .util import read_json, worker_settled

# What to say of a worker whose end the older ajx, or a person, saw.
ENDED = "an older ajx started the worker and kept no launch record; that ajx, or a person, saw it end"
# The same for a worker that was ended in its environment profile's container now.
STOPPED = "an older ajx started the worker and kept no launch record; ajx ended what ran in its container"


def _read(path):
    try:
        value = read_json(path, {})
    except (OSError, ValueError, RecursionError):
        value = {}
    return value if isinstance(value, dict) else {}


def _dict(value):
    return value if isinstance(value, dict) else {}


def _path(run_dir):
    return Path(run_dir) / "older-worker.json"


def ended(run_dir):
    """A person looked and wrote down that the worker has ended."""
    return _read(_path(run_dir)).get("stopped") is True


def way_out(run_dir):
    """The last step of every way out: say that the worker has ended."""
    return f"then run: echo '{{\"stopped\": true}}' > {shlex.quote(str(_path(run_dir)))}"


def end_unseen(state):
    """No ajx saw how the worker ended. An ajx that did see it wrote another status, or another note."""
    mark = _dict(_dict(state.get("stages")).get("execute"))
    return mark.get("status") == "running" or (mark.get("status") == "interrupted"
                                               and str(mark.get("note") or "").startswith("ajx was not running"))


def worker(state, run_dir):
    """Why the worker of an attempt that an older ajx made may still run, and how to end it; "" when nothing speaks
    for that. It reads files only. An environment profile's container has a record of its own."""
    run_dir = Path(run_dir)
    ex, status = _dict(state.get("execute")), _dict(_dict(state.get("stages")).get("execute")).get("status")
    if not ex or not status or ended(run_dir) or _dict(state.get("environment")).get("backend") not in (None, "", "local"):
        return ""
    workspace = _dict(state.get("paths")).get("workspace") or str(run_dir / "workspace")
    launched = bool(ex.get("process_record"))
    if "runner_stop" not in ex and _dict(_read(run_dir / "environment.json").get("runner")).get("type") == "docker":
        # `docker run --rm` that ended by itself took its container with it.
        code = ex.get("exit_code")
        left = (status in ("running", "interrupted") or status == "error" and launched
                or status == "done" and (ex.get("timed_out") or isinstance(code, int) and code < 0))
        if left and not os.path.lexists(run_dir / "runner.container.json") \
                and _dict(state.get("worker_cleanup")).get("status") != "not_started":
            return ("an older ajx started this worker in a docker container and kept no record of it, so the container may "
                    f"still run. Look for it with `docker ps -a --filter volume={shlex.quote(workspace)}` and end it with "
                    f"`docker rm -f <id>`; {way_out(run_dir)}")
    if launched or ex.get("pid") or worker_settled(state) or not end_unseen(state):
        return ""
    return ("an older ajx started this worker and kept no record of its process, so it may still run. Look for a process "
            f"of {_dict(ex.get('requested')).get('harness') or 'the agent'} that started at "
            f"{ex.get('started_at') or 'an unknown time'} and works in {workspace} (`ps -eo pid,lstart,args`) and end it; "
            f"{way_out(run_dir)}")


def note(state, run_dir):
    """Make a state that was read to be shown say what is not known: the older ajx wrote "stopped" and "cleanup ok"
    beside a worker that may still run. Returns the reason, "" when the state is left as it is."""
    if _dict(_dict(state.get("stages")).get("execute")).get("status") == "running":
        return ""   # perhaps under an older ajx that still works
    reason = worker(state, run_dir)
    if reason:
        state["worker_cleanup"] = {"status": "unconfirmed", "confirmed": False, "reason": reason}
        if state.get("teardown"):
            state["teardown"] = {"status": "skipped", "reason": "worker termination is unconfirmed"}
    return reason
