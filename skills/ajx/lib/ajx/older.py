"""Attempts that ajx v1.2.3 or older made. That version did not record the docker runner's container, and its
Python CLI recorded no process of a worker that still ran. What is not on record is not known: it is never read as
ended. The Go CLI has the same (internal/util/older.go)."""
import os
import shlex
import sys
from pathlib import Path

from .util import read_json, read_jsonl, seconds_between, worker_settled

# What to say of a worker whose end the older ajx, or a person, saw.
ENDED = "an older ajx started the worker and kept no launch record; that ajx, or a person, saw it end"
# The same for a worker that was ended in its environment profile's container now.
STOPPED = "an older ajx started the worker and kept no launch record; ajx ended what ran in its container"


def read(path):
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
    return read(_path(run_dir)).get("stopped") is True


def way_out(run_dir):
    """The last step of every way out: say that the worker has ended."""
    return f"then run: echo '{{\"stopped\": true}}' > {shlex.quote(str(_path(run_dir)))}"


def end_unseen(state):
    """No ajx saw how the worker ended. An ajx that did see it wrote another status, or another note."""
    mark = _dict(_dict(state.get("stages")).get("execute"))
    if mark.get("status") != "interrupted":
        return mark.get("status") == "running"
    ex = _dict(state.get("execute"))
    try:
        lived = seconds_between(ex.get("started_at"), ex.get("stopped_at"))
    except (AttributeError, TypeError, ValueError):
        lived = None
    # A Ctrl-C in the moment of the launch could miss the worker: 1 to 2 ms, a second to be sure.
    return str(mark.get("note") or "").startswith("ajx was not running") or lived is not None and lived < 1


def _cut(proc):
    code = proc.get("exit_code")
    return bool(proc.get("timed_out")) or isinstance(code, int) and code < 0


def _container_left(state, run_dir):
    """`docker run --rm` that ended by itself took its container with it. Any other end stopped only the docker
    client: of the worker, or of the agent that was resumed to narrate."""
    ex, narrate, stages = _dict(state.get("execute")), _dict(state.get("narrate")), _dict(state.get("stages"))
    status = _dict(stages.get("execute")).get("status")
    if _dict(state.get("worker_cleanup")).get("status") != "not_started" and (
            status in ("running", "interrupted") or status == "error" and ex.get("process_record")
            or status == "done" and _cut(ex)):
        return True
    if _dict(stages.get("narrate")).get("status") in ("running", "interrupted"):
        return True
    if narrate.get("reconstruction") is True:   # it took the place of the first try's record
        failure = _dict(state.get("narration_failure"))
        if failure.get("stop_reason") is not None:
            # The agent said its last word. It ended by itself when the reconstruction began right after it, not at the
            # time limit.
            try:
                last = [line["at"] for line in read_jsonl(run_dir / "narrate.raw.jsonl") if line.get("at")][-1]
                waited = seconds_between(last, narrate.get("started_at"))
            except (OSError, ValueError, AttributeError, TypeError, IndexError):
                waited = None
            return waited is None or waited > 3
        return failure.get("category") not in ("resume_unsupported", "session_unavailable")
    return _cut(narrate)


def worker(state, run_dir):
    """Why the worker of an attempt that an older ajx made may still run, and how to end it; "" when nothing speaks
    for that. It reads files only. An environment profile's container has a record of its own."""
    run_dir = Path(run_dir)
    ex = _dict(state.get("execute"))
    if not ex.get("started_at") or not _dict(_dict(state.get("stages")).get("execute")).get("status") or ended(run_dir):
        return ""   # every ajx writes started_at before it starts a worker
    if _dict(state.get("environment")).get("backend") not in (None, "", "local"):
        return ""
    paths = _dict(state.get("paths"))
    if "runner_stop" not in ex and _dict(read(run_dir / "environment.json").get("runner")).get("type") == "docker" \
            and not os.path.lexists(run_dir / "runner.container.json") and _container_left(state, run_dir):
        workspace = paths.get("workspace") or str(run_dir / "workspace")
        return ("an older ajx started this worker in a docker container and kept no record of it, so the container may "
                f"still run. Look for it with `docker ps -a --filter volume={shlex.quote(workspace)}` and end it with "
                f"`docker rm -f <id>`; {way_out(run_dir)}")
    if ex.get("process_record") or ex.get("pid") or worker_settled(state) or not end_unseen(state):
        return ""
    workspace = _dict(state.get("archived")).get("workspace") or paths.get("workspace") or str(run_dir / "workspace")
    look = "ls -l /proc/*/cwd 2>/dev/null" if sys.platform == "linux" else "lsof -d cwd"
    return ("an older ajx started this worker and kept no record of its process, so it may still run. Look for a process "
            f"that works in its workspace (`{look} | grep -F {shlex.quote(workspace)}`; "
            f"{_dict(ex.get('requested')).get('harness') or 'the agent'} started at {ex['started_at']}) and end it; "
            f"{way_out(run_dir)}")


def note(state, run_dir, live=False):
    """Make a state that was read to be shown say what is not known: the older ajx wrote "stopped" and "cleanup ok"
    beside a worker that may still run. Returns the reason, "" when the state is left as it is.
    `live`: an ajx is at work in this folder, so a stage that runs is no loose end."""
    stages = _dict(state.get("stages"))
    if live and "running" in (_dict(stages.get(stage)).get("status") for stage in ("execute", "narrate")):
        return ""
    drop_teardown(state, run_dir)
    reason = worker(state, run_dir)
    if reason:
        state["worker_cleanup"] = {"status": "unconfirmed", "confirmed": False, "reason": reason}
        if state.get("teardown"):
            state["teardown"] = {"status": "skipped", "reason": "worker termination is unconfirmed"}
    note_cut(state, run_dir)
    return reason


def note_cut(state, run_dir):
    """Give a [[teardown]] that a signal cut under v1.2.3 the result that this ajx records then: that one marked the stage
    only. Beside a worker that may still run nothing is added: what is said of it comes first."""
    if _dict(_dict(state.get("stages")).get("teardown")).get("status") != "interrupted" or state.get("teardown") or worker(state, run_dir):
        return
    commands = _dict(read(Path(run_dir).parent.parent / "matrix-plan.json").get("task_inputs")).get("teardown")
    if commands and isinstance(commands, list):
        state["teardown"] = {"status": "unfinished", "commands": 0, "failed": [], "auth_errors": []}


def key_known(state, key):
    """This ajx wrote `key` about the attempt as it is prepared now. The older ajx carries keys it does not know over
    to a new prepare, which gives the attempt a new run_token."""
    return key in state and state.get("prepare_token") in (None, "", state.get("run_token"))


def drop_teardown(state, run_dir):
    """Forget a teardown that ended before the setup it would answer for: v1.2.3 kept its result when it prepared the
    attempt once more."""
    stages = _dict(state.get("stages"))
    prepare = _dict(stages.get("prepare"))
    if prepare.get("status") == "done":
        return
    try:
        began = prepare.get("at")
        if prepare.get("status") == "error":   # else setup.json can be of an earlier try: it is written after a command
            began = read_json(Path(run_dir) / "setup.json", None)[0]["started_at"]
        later = seconds_between(_dict(stages.get("teardown")).get("at"), began)
    except (OSError, ValueError, RecursionError, KeyError, IndexError, TypeError, AttributeError):
        return
    if later is not None and later > 0:
        stages.pop("teardown", None)
        state.pop("teardown", None)


def copied(archive_error, src, run_dir):
    """The older ajx had copied the folder src into the run folder and failed when it removed the original. Its error
    names the original alone; an error of the copy itself names both, or the file it could not read."""
    text = str(archive_error or "")
    return bool(src) and src in text and str(run_dir) not in text and ("unlinkat " in text or "[Errno " in text)


def setup_began(state, spec, run_dir):
    """The Python CLI of v1.2.3 did not record that [[setup]] had begun, so a failed or cut attempt looked as if
    nothing had to be torn down. Its files say it. Every ajx since writes setup_started when prepare begins."""
    status = _dict(_dict(state.get("stages")).get("prepare")).get("status")
    if key_known(state, "setup_started") or not spec.get("setup") or status in (None, "", "done"):
        return False
    try:
        if read_json(Path(run_dir) / "setup.json", None):   # the commands that ended
            return True
    except (OSError, ValueError, RecursionError):
        pass
    if status == "error" or state.get("owned_paths") is None:
        return False   # a command that fails is in setup.json
    # Cut: it was in its first command, or before it. preflight.json comes just before.
    try:
        preflight = [_dict(check) for check in read_json(Path(run_dir) / "preflight.json", []) or []]
    except (OSError, ValueError, RecursionError, TypeError):
        preflight = []
    if not preflight:
        return not spec.get("preflight")
    return all(check.get("passed") is True for check in preflight)   # else it is of a try that did not come to setup
