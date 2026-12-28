"""What an attempt that did not get to its end still owes, and whether a run can go on with it: one answer for
`ajx run`, status, doctor and the pages. The Go CLI has the same rules (internal/runner/leftover.go)."""

import os
import socket
from pathlib import Path

from . import abandoned, cut_docker, first_place, held_sign_in, inputfiles, left_worker, older, render, runner, spec as specmod, util


def cleanup_owed(run_dir, state):
    """What a run that did not get to its end may have left: the trial has [[teardown]] commands with no recorded end,
    or the attempt has a container, or that of an agent is still on record. "" when none. A pause (--stages prepare,execute) is no such run."""
    status = {name: (mark or {}).get("status") for name, mark in (state.get("stages") or {}).items()}
    # `wanted`: what the last run of this attempt set out to do; an older ajx did not say
    due = ("teardown", "release") if _in_trouble(state) else state.get("wanted") or ()
    try:
        commands = (util.read_json(Path(run_dir).parent.parent / "matrix-plan.json", {}).get("task_inputs") or {}).get("teardown")
    except (OSError, ValueError, AttributeError):
        commands = None
    owed, teardown = [], status.get("teardown")
    finished = teardown in ("done", "interrupted") or inputfiles._dict(state.get("teardown")).get("status") == "ok"
    if commands and not finished and "teardown" in due and (teardown or status.get("prepare") == "done" or state.get("setup_started")):
        owed.append("no finished teardown is on record")
    if not finished or not state.get("teardown"):   # a container (Run._note_stray), else the ended cleanup names it
        owed += [f"{stray['name']} may still run" for stray in state.get("still_running") or () if not stray["pid"]]
    if not util.worker_settled(state):   # a stop that no run made told only the launch record
        owed += [text for one in cut_docker.on_record(Path(run_dir) / "execute.process.json") if (text := f"{one['name']} may still run") not in owed]
    if inputfiles._dict(state.get("environment")).get("name") and not state.get("environment_cleanup") and "release" in due:
        owed.append(f"its container {state['environment']['name']} may still run")
    if box := left_worker.container_left(run_dir):
        owed.append(box[1])
    return ", and ".join(owed)


def _mark(state, stage):
    return inputfiles._dict(inputfiles._dict(state.get("stages")).get(stage)).get("status")


def _in_trouble(state):
    return bool({"running", "interrupted", "error"} & {(mark or {}).get("status") for mark in (state.get("stages") or {}).values()})


def cleanup_left(run_dir, state):
    """What the pages say of the cleanup of an attempt that no ajx will finish by itself, beside the result of a teardown
    that ended; "" for nothing. What a copy names belongs to the folder it was copied from."""
    run_dir = Path(run_dir)
    out, left = run_dir.parent.parent, abandoned.look(run_dir, state)
    if runner.copied_attempt(run_dir, state) or not left and not _left_alone(out, run_dir, state):
        return ""
    return not_cleaned(run_dir, state, left)


def not_cleaned(run_dir, state, left=None):
    """That by what is on record alone, whoever works on the attempt."""
    if reason := older.worker(state, run_dir):
        return reason
    if older.setup_began(state, inputfiles._dict(older.read(run_dir.parent.parent / "matrix-plan.json").get("task_inputs")), run_dir):
        state["setup_started"] = True
    return "; ".join(filter(None, (cleanup_owed(run_dir, state), abandoned.short(left) if abandoned.may_run(left) else "")))


_TEARDOWN_FIRST = ". Its own teardown commands did not end well: repeat them first"


def left_cleanup(state, run_dir):
    """Why the cleanup of an attempt that nobody works on is not confirmed, and the command that goes on with it: none
    when these words have it, or when they name a step that comes first. ("", "") for a cleanup that is confirmed."""
    if runner.copied_attempt(run_dir, state):   # that is the first folder's
        return "", ""
    older.note_cut(state, run_dir)
    status, again = inputfiles._dict(state.get("teardown")).get("status"), ""
    if status in render.TEARDOWN_PROBLEMS and _mark(state, "teardown") in ("done", "interrupted"):
        why = render.teardown_problem(status, state)
        if not render.teardown_gone(state) and not util.worker_may_run(state):
            command, hand = cleanup_command(state, run_dir.name), render.by_hand(state)
            again = command + hand
            if render.steps(state) and not held_sign_in.note_of(run_dir) and (not hand or state["teardown"].get("failed") or state["teardown"].get("auth_errors")):   # more than one step
                why += f". {render.cleanup_way(state, command)}"
    elif status in render.TEARDOWN_PROBLEMS and _mark(state, "teardown") == "running" and not abandoned.look(run_dir, state):
        return f"its cleanup is running now, says the lock {run_dir.parent.parent / '.lock'}", ""
    elif (why := cleanup_left(run_dir, state)) and not older.worker(state, run_dir):
        again = f"ajx run <trial> --runs {run_dir.name} --stages {abandoned.STOP_STAGES}"
        why += _TEARDOWN_FIRST if render.client_cut(state) else ""
    if box := render.left_container(state, run_dir.name):
        why = f"{why}. Its {box}" if why else box
        again = again if render.steps(state) else ""   # else those words have the command
    if why and (note := held_sign_in.note_of(run_dir)):
        return f"{why}. First do what {note} says", ""
    return why, again


def container_left(run_dir, state):
    """The words of left_worker.container_left, or of an environment's container that is not confirmed removed, once no ajx is at
    work on the attempt; "" for nothing, for a copy, and for a container that is kept on purpose."""
    kept = (state.get("environment_cleanup") or {}).get("status") == "deferred_teardown"
    box = "" if kept else render.left_container(state, run_dir.name)
    if not box and not (run_dir / "runner.container.json").is_file() or runner.copied_attempt(run_dir, state) \
            or not abandoned.look(run_dir, state) and not _left_alone(run_dir.parent.parent, run_dir, state):
        return ""
    return (left_worker.container_left(run_dir) or ("", box))[1]


def _left_alone(out, run_dir, state):
    """No ajx is at work on this attempt. A run marks what it works on, so an attempt whose marks are all older than its
    lock is not touched by it. Of those that the run which asks here works on, only one whose teardown was tried and did
    not end is left: for the others it is still to come."""
    try:
        if ((util.read_json(run_dir / "state.json", {}) or {}).get("stages") or {}) != (state.get("stages") or {}):
            return False   # it goes on
    except (OSError, ValueError, AttributeError):
        return False
    try:
        lock = runner.lock_record(out)
    except (FileNotFoundError, ValueError):
        lock = runner.beside_record(out)
    except OSError:   # who is at work is not known
        return False
    if runner.no_record(lock):
        return True
    host = socket.gethostname()
    if not host or lock.get("host") != host:
        return False
    try:
        if not lock.get("pid") or not runner._record_runs(lock) or lock["pid"] == os.getpid() and _mark(state, "teardown") == "error":
            return True
        taken = util.parse_ts(lock.get("at"))
        return all(util.parse_ts((mark or {}).get("at")) < taken for mark in (state.get("stages") or {}).values())
    except (TypeError, ValueError, OverflowError, AttributeError):
        return False


def owed_cleanups(out):
    """The attempts here whose cleanup never ended, or whose worker may still run."""
    return [run.name for _, run, state in inputfiles._attempts(out, every=True)
            if isinstance(state, dict) and cleanup_left(run, state) and not older.worker(state, run)]


def why_not_started(spec, cell, rep, changed=False):
    """What a command that starts nothing says of an attempt whose worker `ajx run` never starts, with the way on; ""
    when a run can start it, or when it began already. It changes nothing. changed: a run refuses this folder."""
    try:
        run = runner.Run(spec, cell, rep, None, read_only=True)
    except Exception:  # noqa: BLE001 - another problem, told elsewhere
        return ""
    if run.copied or run.status("execute"):
        return ""
    why = run.why_not_started()
    if not why:
        return ""
    way = "For a fresh attempt, use a new output_dir" if changed else run.fresh_attempt()
    # Nothing is promised of a [[teardown]] whose environment and folder are put away: it can fail.
    # A [[teardown]] that ended and failed is repeated by its named stages only, and only before a plain run puts its folder away.
    unprepared = (run.environment_profile and run.status("prepare") == "error" and not run.state.get("setup_started")
                  and not run.teardown_open())
    idle = (unprepared and inputfiles._dict(run.state.get("teardown")).get("status") in render.TEARDOWN_PROBLEMS
            or run.environment_profile and run.done("archive") and (render.teardown_gone(run.state) or unprepared)
            and (not run.state.get("environment") or (run.state.get("environment_cleanup") or {}).get("confirmed") is True))
    if render.client_cut(run.state) and not changed and not render.teardown_gone(run.state):
        way = f"Its cleanup is yours to confirm. {render.cleanup_way(run.state, cleanup_command(run.state, run.run_id))}. " + (f"Then `ajx run <trial> --runs {run.run_id}` starts it" if why == runner.PREFLIGHT_OPEN else way)
        never = "does not start yet" if why == runner.PREFLIGHT_OPEN else "never starts"
        return f"{run.run_id}: its worker {never}: {why}. {specmod.name_output(spec, way)}"
    if why == runner.PREFLIGHT_OPEN and not changed and not first_place.in_project(run):
        way = f"`ajx run <trial> --runs {run.run_id}` finishes its cleanup, or names the step that comes first; once that is confirmed, the same command starts it. If it cannot end well, remove yourself what was made under the token {run.state.get('run_token') or ''}, then type {first_place.by_hand_way(run)}"
        return f"{run.run_id}: its worker does not start yet: {why}. {specmod.name_output(spec, way)}"
    if not changed and not idle and not run.cleaned_up():
        if first_place.in_project(run) and first_place.cleans_with_command(run):
            way = (f"Its cleanup is yours, for its folder lies inside {first_place.in_project(run)}: remove what the task made, then type "
                   f"{first_place.by_hand_way(run)}. {way}")
        else:
            way = f"`ajx run <trial> --runs {run.run_id}` only finishes its cleanup{render.after_step(run.state)}. {way}"
    return f"{run.run_id}: its worker never starts: {why}. {specmod.name_output(spec, way)}"


def left_to_person(spec, run_id):
    """first_place.left_to_person for an attempt of the plan."""
    return _asked_of(spec, specmod.run_plan(spec) if spec else (), run_id, first_place.left_to_person)


def cleanup_command(state, run_id):
    return f"ajx run <trial> --runs {run_id} --stages {first_place.cleanup_stages(state)}"


def before_cleanup(spec, run_id):
    """first_place.before_cleanup for an attempt on record, also one that the trial file no longer plans."""
    plan = [*specmod.run_plan(spec), *runner.unplanned(spec, spec["trial"]["output_dir"])] if spec else ()
    return _asked_of(spec, plan, run_id, first_place.before_cleanup)


def waits_for_variable(spec, run_id):
    """What Run._refuse_missing says of an attempt that nobody works on, for a plain run now."""
    def ask(run):
        try:
            run._refuse_missing(None)
        except runner.WaitsForVariable as exc:
            return str(exc).replace(" was not run: ", " waits: ").replace(" were not run: ", " wait: ").replace("repeat this command", "type `ajx run <trial>` again")
        return ""
    return _asked_of(spec, specmod.run_plan(spec) if spec else (), run_id, ask)


def _asked_of(spec, plan, run_id, ask):
    for cell, rep in plan:
        if f"{cell['id']}-r{rep}" == run_id:
            try:
                return ask(runner.Run(spec, cell, rep, None, read_only=True))
            except Exception:  # noqa: BLE001 - another problem, told elsewhere
                return ""
    return ""


def not_started(spec):
    """why_not_started of the attempts of the plan, and how many others a run can start or is not done with."""
    never, others = [], 0
    for cell, rep in specmod.run_plan(spec):
        if text := why_not_started(spec, cell, rep):
            never.append(text)
            continue
        state = older.read(Path(spec["trial"]["output_dir"]) / "runs" / f"{cell['id']}-r{rep}" / "state.json")
        others += ((state.get("stages") or {}).get("render") or {}).get("status") != "done"
    return never, others
