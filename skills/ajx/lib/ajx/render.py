"""Deterministic rendering: run.json, asks.md, report.html, matrix.json/md/index.html."""

import html
import json
import os
import re
import shlex
import stat
import statistics
import time
from contextlib import contextmanager, suppress
from pathlib import Path
from urllib.parse import quote

try:
    import fcntl
except ImportError:  # no kernel file lock on this platform
    fcntl = None

from . import __version__, envcheck, evidence, given, inputfiles, kept_reports, known_values, mdlite, older, plugins, report_ui, spec as specmod
from .base import auth_redactor
from .evidence import FINAL_MESSAGE_FILE, final_message
from .spec import SpecError, takes
from .util import (SKILL_ROOT, now, own_folder, own_output, read_json, sha256_bytes, sha256_file, skill_fingerprint, edited_page, keep_page, marked, page_marked, write_json,
                   write_page, write_text)

page = report_ui.page


def _fmt(v, unit=""):
    if v is None:
        return "n/a"
    if isinstance(v, float):
        v = round(v, 1)
    return f"{v}{unit}"


def _short_text(text, limit):
    return text if len(text) <= limit else text[: limit - 1] + "…"


def _cell(value, limit=None):
    """Markdown table cell: no pipes or newlines, optional truncation."""
    text = re.sub(r"\s+", " ", str(value if value is not None else "")).replace("|", "\\|").strip()
    return _short_text(text, limit) if limit else text


def _run_sort_key(path):
    cell, _, rep = path.name.rpartition("-r")
    return (cell, int(rep) if rep.isdigit() else 0)


def _strip_prefix(version, name):
    if version and name and version.lower().startswith(name.lower()):
        return version[len(name):].strip()
    return version


def _mm(seconds):
    if seconds is None:
        return "n/a"
    return f"{int(seconds // 60)}m {int(seconds % 60):02d}s"


# ----------------------------------------------------------------------------- run.json

# These are report records, not launch contexts. Reports still require review
# before sharing: dropping private fields does not sanitize arbitrary output.
_PRIVATE_PROFILE_FIELDS = {
    "env", "environment_variables", "environment_values", "settings", "settings_json",
    "config_values", "launch", "launch_details", "launch_controls", "runtime", "private",
    "credentials", "credential", "secret", "secrets", "password", "token", "api_key",
    "authorization", "headers", "argv", "args",
}


def _public_profile(value):
    if isinstance(value, dict):
        return {key: _public_profile(item) for key, item in value.items()
                if not str(key).startswith("_")
                and str(key).lower().replace("-", "_") not in _PRIVATE_PROFILE_FIELDS
                and not str(key).lower().endswith(("_env", "_token", "_secret", "_password", "_api_key"))}
    if isinstance(value, list):
        return [_public_profile(item) for item in value]
    return value


def _profile_id(value):
    if isinstance(value, dict):
        return value.get("profile_id") or value.get("id") or value.get("name")
    return value


def profile_records(run_dir, state, cell=None, existing=None):
    """Keep actual reports separate from durable intent; old runs need neither.

    execution_environment retains the capability report, with a separate plan and
    declared_profile_id. agent_configuration retains the sanitized manifest.
    Absent records and usage states are never converted to negative observations.
    """
    run_dir, cell, existing = Path(run_dir), cell or {}, existing or {}
    snapshot = read_json(run_dir / "environment.json", {}) or {}
    actual = snapshot.get("execution_environment")
    source = "environment.json"
    if not isinstance(actual, dict):
        actual, source = state.get("environment_report"), "state.environment_report"
    recorded = actual if isinstance(actual, dict) else existing.get("execution_environment")
    environment = _public_profile(recorded) if isinstance(recorded, dict) else {}
    plan = state.get("environment")
    if isinstance(plan, dict):
        # A durable handle may also contain private connection/bootstrap settings.
        environment["plan"] = _public_profile({key: plan[key] for key in (
            "id", "profile_id", "name", "backend", "ownership", "owner", "status", "resource_id",
            "environment_id", "container_id", "profile_sha256", "created_at", "expires_at",
            "limitations") if key in plan})
    previous_environment = existing.get("execution_environment")
    previous_environment = previous_environment if isinstance(previous_environment, dict) else {}
    declared = _profile_id(cell.get("environment", previous_environment.get("declared_profile_id")))
    if declared is not None:
        environment["declared_profile_id"] = declared
    if isinstance(actual, dict):
        environment["report_source"] = source
    manifest = state.get("agent_configuration")
    if not isinstance(manifest, dict):
        manifest = read_json(run_dir / "agent-configuration.json", None)
    if not isinstance(manifest, dict):
        manifest = existing.get("agent_configuration")
    configuration = _public_profile(manifest) if isinstance(manifest, dict) else {}
    previous_configuration = existing.get("agent_configuration")
    previous_configuration = previous_configuration if isinstance(previous_configuration, dict) else {}
    declared = _profile_id(cell.get("agent_configuration", previous_configuration.get("declared_profile_id")))
    if declared is not None:
        configuration["declared_profile_id"] = declared
    cleanup = state.get("environment_cleanup", snapshot.get("environment_cleanup", existing.get("environment_cleanup")))
    return {"execution_environment": environment or None,
            "agent_configuration": configuration or None,
            "environment_cleanup": _public_profile(cleanup)}


def profile_artifacts(run_dir):
    return {key: filename for key, filename in (
        ("environment", "environment.json"), ("agent_configuration", "agent-configuration.json"))
        if (Path(run_dir) / filename).is_file()}


# What each built-in agent is started with when the cell limits nothing.
FULL_APPROVAL = ("bypassPermissions", "--dangerously-bypass-approvals-and-sandbox", "--trust-all-tools", "--yolo", "--force",
                 "--allow-all-tools")


def authorized_operations(cell, auth, argv):
    """What the worker was allowed to do, as the cell says it. The recorded command decides: an older ajx could
    leave the cell's keys out."""
    given = cell.get("permission_args") or []
    if any(a in FULL_APPROVAL and a not in given for a in argv or []):
        return "all tool calls auto-approved in an unnamed workspace"
    if cell.get("permission_args") is not None:
        return f"tool permissions set by the cell's permission_args: {json.dumps(list(map(auth_redactor(auth), cell['permission_args'])), ensure_ascii=False)}"
    if cell.get("permission_mode") not in (None, "", "bypassPermissions"):
        return f"tool permissions set by the cell's permission_mode: {cell['permission_mode']}"
    return "all tool calls auto-approved in an unnamed workspace"


def declare(run, run_dir, tel):
    """The agent's last words on the run's record, and the whole of them in a file of their own."""
    shown, whole, before = final_message(tel)
    if "final_text" not in tel:   # no telemetry any more: the record stays
        return
    run["task_outcome_declared"] = shown or None
    run.pop("final_message", None)
    text = whole + "\n" if whole else ""
    kept_reports.write_plain(Path(run_dir) / FINAL_MESSAGE_FILE, text, None)
    run["final_message_sha256"] = sha256_bytes(text.encode())
    if shown != whole or before:
        run["final_message"] = {"characters": len(whole), "file": FINAL_MESSAGE_FILE if shown != whole else None,
                                "earlier_lines": before}


def write_run_json(spec, cell, rep, run_dir, state, harness, auth, runner):
    run_dir = Path(run_dir)
    env = read_json(run_dir / "environment.json", {})
    verify = read_json(run_dir / "verify.json", {})
    tel = read_json(run_dir / "telemetry.execute.json", {})
    meas = read_json(run_dir / "measurements.json", {})
    ex = state.get("execute", {})
    limitations = list(tel.get("limitations") or [])
    if env.get("auth", {}).get("problems"):
        limitations += [f"auth: {p}" for p in env["auth"]["problems"]]
    if not harness.clean_supported and cell["config"] == "clean" and not state.get("agent_configuration"):
        limitations.append(f"{harness.name} cannot disable user config; 'clean' here means only no AJX material was supplied")
    limitations += [f"{key} was set for this cell, and {harness.name} does not take it: the worker ran without it"
                    for key in ("model", "effort") if cell.get(key) and not takes(spec, cell, key, harness)]
    if (state.get("extract") or {}).get("journey_cut"):
        limitations.append("the journey is very long: the asks were extracted from its beginning and its end only")
    if tel.get("isolation_flags"):
        limitations.append(f"isolation flags on {len(tel['isolation_flags'])} tool call(s); see telemetry.execute.json")
    hr = tel.get("harness_reported") or {}
    ajx_visible = bool(hr.get("ajx_skills_visible") or hr.get("ajx_slash_commands_visible"))
    if ajx_visible:
        limitations.append("AJX extensions were listed in the harness session inventory; "
                           "listing does not establish their origin, activation, or exposure to evaluation instructions")
    inventory = {key: hr[key] for key in ("skills_visible", "skills_inventory", "slash_commands_visible",
                                        "ajx_skills_visible", "ajx_slash_commands_visible") if key in hr}
    verify = {} if envcheck.no_verdict(state) else verify
    if ex.get("docker_note"):
        limitations.append(ex["docker_note"])
    cleanup = "teardown,release,render,archive" if state.get("environment") else "teardown,render"
    limitations += (specmod.name_output(spec, text) for text in credential_limitations(env, {} if envcheck.was_cut(state) else verify, state.get("teardown"),
                                          _first_the_note(run_dir) + specmod.name_output(spec, f"redo with ajx run trial.toml --runs {cell['id']}-r{rep} --stages {cleanup}{by_hand(state)}")))
    profiles = profile_records(run_dir, state, cell)
    limitations += report_ui.profile_limitations(profiles)
    if report_ui.cleanup_problem(profiles.get("environment_cleanup")):
        limitations.append("environment cleanup not confirmed; owned resources may still exist (see run.json)")
    # A worker behind ssh or sudo loads what its own side has.
    unknown_config = ((env.get("env_checks") or {}).get("configuration") or {}).get("known_where_worker_runs") is False
    if unknown_config:
        limitations.append("the worker ran behind runner.prefix: ajx cannot know which harness configuration it "
                           "loaded there, nor whether that was clean")
    if profiles.get("agent_configuration"):
        prior_context = ("fresh session; pinned agent profile in isolated directories; "
                         "managed/built-in discovery and observed use are recorded separately")
    elif profiles.get("execution_environment"):
        prior_context = ("fresh session and per-attempt environment; harness discovery controls depend on its "
                         "adapter; no explicit agent configuration profile selected")
    else:
        prior_context = "fresh session; no AJX material; unnamed workspace; " + (
            "harness config of the worker's own side, not known to ajx" if unknown_config else
            "isolated harness config" if ex.get("config_isolated") else "harness user config loaded")
    run = {
        "schema_version": 1,
        "ajx_version": __version__,
        "run_id": f"{cell['id']}-r{rep}",
        "mode": "ci" if spec["task"].get("human") == "unavailable" else "human",
        "task_prompt": {"path": spec["task"]["prompt_path"], "sha256": spec["task"]["prompt_sha256"]},
        "task_amendments": [],
        "evaluation_wrapper_sha256": spec["sha256"],
        "ajx_skill_revision": skill_fingerprint(),
        "invocation_timing": "before_task",
        "report_instructions_visible_during_task": None,
        "reported_extension_inventory": inventory,
        "product": {"name": spec["trial"]["product"], "version": env.get("product_version_before"),
                    "version_after": env.get("product_version_after")},
        "agent": {
            "model_id": ",".join(tel.get("model_ids") or []) or None,
            "model_requested": (ex.get("requested") or {}).get("model", cell.get("model")) if takes(spec, cell, "model", harness) else None, "model_version": None,
            "harness_name": harness.name, "harness_version": env.get("harness", {}).get("version_before"),
            "harness_version_after": env.get("harness_version_after"),
            "settings": {k: v for k, v in {"effort": cell.get("effort") if takes(spec, cell, "effort", harness) else None,
                                           "config": "clean asked for, not known" if unknown_config and cell["config"] == "clean"
                                                     else cell["config"],
                                           "permission_mode": tel.get("harness_reported", {}).get("permission_mode"),
                                           "args": cell.get("args")}.items() if v},
        },
        "auth": {k: v for k, v in env.get("auth", {}).items() if k != "identity"} | {"identity_recorded": bool(env.get("auth", {}).get("identity"))},
        "task_identity": {"checked": bool(env.get("task_identity")),
                          "ok": (env.get("task_identity") or {}).get("ok")},   # output stays in environment.json
        "teardown": teardown_record(state, spec),
        **profiles,
        "runner": env.get("runner"),
        "starting_conditions": {
            "workspace_revision": None, "os": env.get("probes", {}).get("os"),
            "tools_and_versions": [f"{k}: {v}" for k, v in env.get("probes", {}).items() if k != "os" and v],
            "capabilities": ["shell", "file edits"] + (["web"] if harness.name != "copilot-cli" else []),
            "prior_context": prior_context,
            "preinstalled_setup": [s["cmd"] for s in read_json(run_dir / "setup.json", [])],
            "cache_state": env.get("cache_state"),
            "credential_scope_description": f"auth profile {env.get('auth', {}).get('profile')} ({env.get('auth', {}).get('type')}); env var names only recorded",
            "customer_materials": spec["task"].get("materials"),
        },
        "constraints": {"human_available": spec["task"].get("human") != "unavailable",
                        "time_limit_seconds": spec["trial"]["timeout_seconds"],
                        "spending_limit": spec["trial"].get("max_budget_usd"),
                        "authorized_operations": [authorized_operations(cell, auth, ex.get("argv"))]},
        "task_started_at": ex.get("started_at"), "task_stopped_at": ex.get("stopped_at"),
        "task_stop_reason": ex.get("stop_reason"), "task_outcome_declared": None,
        "task_outcome_verified": envcheck.task_outcome(verify.get("outcome"), state),
        "verification_scope": _checks_gone(spec, verify, state) or _verification_scope(verify, state),
        **({"checks_with_auth_errors": _auth_error_checks(verify, state)} if _auth_error_checks(verify, state) else {}),
        **({"checks_without_program": _checks_without_program(verify, state)} if _checks_without_program(verify, state) else {}),
        **({"check_notes": verify["check_notes"]} if verify.get("check_notes") and not envcheck.was_cut(state) else {}),
        "journey_provenance": state.get("journey_provenance"),
        "narration_failure": state.get("narration_failure"),
        "reporter": {k: spec["reporter"].get(k) for k in ("harness", "model", "effort")},
        "review_status": review_status(run_dir, state),
        "evidence": {
            "transcript_path": tel.get("transcript_path") or str(run_dir / "execute.raw.jsonl"),
            "timestamp_coverage": tel.get("timestamp_source") if tel.get("events") else "process window only",
            "usage_coverage": tel.get("usage_status", "unavailable"),
            "tool_call_coverage": tel.get("tool_status", "unavailable"),
        },
        "stages": {k: v.get("status") for k, v in state.get("stages", {}).items()},
        "artifacts": {"journey": "journey.md", "pretty_journey": "pretty-journey.html", "asks": "asks.md", "report": "report.html",
                      "measurements": "measurements.json" if meas else None, "digest": "digest.md",
                      "events": "events.jsonl", "verify": "verify.json" if verify else None,
                      **profile_artifacts(run_dir)},
        "limitations": limitations,
        **({"project_folder": state["project_folder"]} if state.get("project_folder") else {}),
    }
    declare(run, run_dir, tel)
    write_json(run_dir / "run.json", run)
    return run


TEARDOWN_PROBLEMS = {
    "auth_errors": "teardown printed credential or permission errors",
    "failed": "a teardown command failed or timed out, or a command that ajx stopped still runs",
    "skipped": "teardown did not run (the workspace was missing, or the worker was not confirmed stopped)",
    "unfinished": "teardown was interrupted before it finished",
}


def _first_the_note(run_dir):
    from .held_sign_in import note_of
    note = note_of(run_dir)
    return f"first do what {note} says, then " if note else ""


def repair_command(stages, run_id, named):
    """The command that makes again what is missing of one attempt's report, and starts nothing for another attempt:
    the named stages when what they are made from is there, else what is left of a report that was stopped. "" when
    the attempt's task never ran. `stages` maps each stage to its status."""
    if stages.get("narrate" if named.startswith("extract") else "measure") == "done":
        return f"ajx run <trial> --runs {run_id} --stages {named}"
    return f"ajx run <trial> --runs {run_id}" if stages.get("execute") in ("done", "error", "interrupted") else ""


_CONTAINER_GONE = "its container is removed, so the commands that ran in it cannot be repeated; remove what is left yourself, then type `ajx run <trial> --runs <attempt> --stages teardown,release,render,archive --cleaned-by-hand`"


def teardown_gone(record):
    """The container was removed before its teardown was ok (in state.json and in environment.json)."""
    return ((record or {}).get("environment_cleanup") or {}).get("teardown_repeatable") is False


def client_cut(state):
    """No repeated cleanup confirms this attempt by itself, only the person does. A docker client was cut, and ajx cannot tell
    whether its container, or the command in it, still runs (Run._strays)."""
    return any(not stray["pid"] and (not stray.get("of") or stray["of"].startswith("exec")) for stray in state.get("still_running") or ())


def held(state):
    """Why ajx started no [[teardown]] command, and the step that comes first (Run._protect); empty when it did."""
    record = (state.get("teardown") or {}).get("held_back")
    return (record.get("why") or "", record.get("step") or "") if isinstance(record, dict) else ("", "")


def not_begun(state):
    """held's why when no [[teardown]] command was started at all: the script before docker holds one docker command only (docker_guard)."""
    return "" if held(state)[0] and state["teardown"]["held_back"].get("part") else held(state)[0]


def after_step(state):
    """Stands behind a line whose command cleans up, when a step comes before it."""
    return ", after the first step that the line about its cleanup names" if held(state)[0] else ""


def steps(state):
    """The way on for this cleanup is more than its command."""
    return bool(held(state)[0]) or client_cut(state)


def by_hand(state):
    """" --cleaned-by-hand" when only the person's word is missing after client_cut. Not while the teardown itself failed, was
    cut or never ran: with the flag it would not run again. (One that had ended well before can fail when it is repeated: what
    it removes is gone.) Else ""."""
    record = state.get("teardown") or {}
    still_open = record.get("status") not in ("failed", "ok") or record.get("failed") or record.get("auth_errors")
    still_open = still_open and record.get("each_ended_well") is not True or record.get("owed") or record.get("left_behind")
    return " --cleaned-by-hand" if client_cut(state) and not still_open else ""


def other_console():
    """That a page of another ajx would run a cleanup that is held back; bin/ajx sets it for its trial."""
    return ""


def cleanup_way(state, command):
    """The way on for a cleanup that is not confirmed, in the order that works: command repeats it."""
    hand = f"`{_by_hand_only(command)} --cleaned-by-hand`"
    if teardown_gone(state):
        return f"Remove what is left yourself, then type {hand}: no teardown runs then"
    why, step = held(state)
    if why:
        first, others = held_steps(state, command)
        if "own" in state["teardown"]["held_back"]:
            first[2] += f", then `{command}`. When a command fails there because it is gone, add --cleaned-by-hand"
            return ". ".join(first)
        return f"{step}, then `{command}`. {'. '.join(others + first[1:])}"
    if by_hand(state):
        if state["teardown"].get("failed") or state["teardown"].get("auth_errors"):
            return f"A teardown command had ended well before and failed when it was repeated: look whether what it removes is gone. When all of it is: {hand}"
        return f"When that is gone, and nothing that it used is left: {hand}"
    if client_cut(state):
        return (f"First end what may still run (a container that only stopped still holds its network and volumes: remove it). Then `{command}` runs the teardown again and names the last step. Only if it cannot end well, remove what "
                f"is left yourself and type {hand}: no teardown runs then, and what you did not remove stays")
    return f"`{command}`"


def _by_hand_only(command):
    """After a cleanup by hand no check is asked any more."""
    return command.replace("--stages verify,", "--stages ", 1)


def held_steps(state, command):
    """What a person does before a held cleanup is repeated, in this order, and the other ways out of it."""
    why, step = held(state)
    if not why or teardown_gone(state):
        return [], []
    other, own = (state["teardown"]["held_back"].get(key) for key in ("or", "own"))
    first = [text for text in (step, other_console().removeprefix(". ")) if text]
    if own is not None:   # the way that leaves the person's own there comes first
        mine = f" ({own} removes what has the attempt's own name)" if own else ""
        return [first[0], f"If it is yours, leave it there: remove only what the attempt made{mine}, and type `{_by_hand_only(command)} --cleaned-by-hand`: no teardown runs then",
                f"Only if nothing in it is yours, {other}", *first[1:]], []
    return first, [*([other] if other else []), "Or remove yourself what the attempt made, and "
                                                                        f"type `{_by_hand_only(command)} --cleaned-by-hand`: no teardown runs then"]


def follows(words, way):
    """Puts a cleanup_way behind a sentence: the bare command after words, else a sentence of its own."""
    return (words if way.startswith("`") else ". ") + way


def _teardown_words(status, teardown):
    more = []
    if left := teardown.get("still_running"):
        more.append(f"a command that ajx stopped may still run and can still make things: {', '.join(left)}"
                    + ("" if all("cannot tell whether" in name for name in left) else "; end it, then run the teardown again"))   # else it says so itself
    if teardown.get("left_behind"):
        more.append(teardown["left_behind"])
    alone = more and status == "failed" and not teardown.get("failed")
    why, none = held({"teardown": teardown})[0], not_begun({"teardown": teardown})
    return "; ".join(more if alone else [f"ajx started no [[teardown]] command: {why}" if none else why or TEARDOWN_PROBLEMS[status], *more])


def teardown_owed(state):
    """Names the cleanup commands that an unconfirmed cleanup still waits for and that the trial file no longer has;
    "" when there is none."""
    owed = (state.get("teardown") or {}).get("owed") or []
    if not owed:
        return ""
    return ("; still owed, as it was when the attempt ran, and no longer in the trial file: `" + "`, `".join(owed)
            + "`. Put it back into [[teardown]] and retry, or clean up by hand and then retry with --cleaned-by-hand")


def teardown_problem(status, state):
    words = _teardown_words(status, state.get("teardown") or {})
    if client_cut(state):   # also a text of an older ajx, and one beside it
        words = words.replace("; end it, then run the teardown again", "; end it", 1)
    return words + (f"; {_CONTAINER_GONE}" if teardown_gone(state) else teardown_owed(state))


def _kept_container(name, environment, run_id, state):
    """Its [[teardown]] is not done, and only that container can run it again. "" once its lifetime is over."""
    expires = environment.get("expires_at")
    if environment.get("backend") != "container" or expires and time.time() >= expires:
        return ""
    until = f" It ends by itself at {time.strftime('%Y-%m-%d %H:%M', time.gmtime(expires))} UTC." if expires else ""
    why = ("its [[teardown]] did not succeed, and only this container can run it again. After fixing the cause: "
           f"`ajx run <trial> --runs {run_id} --stages teardown,release,render,archive`")
    if client_cut(state):   # the line about the cleanup has the way on
        why = "its cleanup is not confirmed yet"
    return (f"container {name} was left running on purpose: {why}. To end the container without that cleanup: "
            f"`ajx run <trial> --runs {run_id} --stages release,render,archive`.{until}")


def left_container(state, run_id):
    """Names the container a run could not confirm removed, or keeps for its cleanup, and the one command that
    ends it. "" when there is none."""
    environment, cleanup = state.get("environment") or {}, state.get("environment_cleanup") or {}
    name = environment.get("name")
    if not name or not cleanup or cleanup.get("confirmed") is True:
        return ""
    if cleanup.get("status") == "deferred_teardown":
        return _kept_container(name, environment, run_id, state)
    if "ownership labels do not match" in (cleanup.get("error") or ""):
        return f"container {name} does not carry this run's labels, so ajx did not touch it; look at it before you remove it"
    host = environment.get("docker_host")
    docker = "docker" if host in (None, "", "unix:///var/run/docker.sock") else f"docker --host {shlex.quote(host)}"
    # A teardown that never ran comes first.
    again = " --stages " + ("teardown,release,render,archive" if
                            ((state.get("stages") or {}).get("teardown") or {}).get("status") == "error" else "release,archive")
    return (f"container {name} is not confirmed removed and may still run: remove it with `{docker} rm -f {name}`, "
            f"or let ajx try again: `ajx run <trial> --runs {run_id}{again}`")


def _not_run_count(teardown):
    """not_run without the text of the commands, which can hold a secret: reports are shared."""
    left = teardown.get("not_run")
    return len(left) if isinstance(left, list) else left


def teardown_record(state, spec):
    summary = state.get("teardown")
    # A cleanup that is not confirmed stays so when its command has left the trial file.
    if not spec["teardown"] and (summary or {}).get("status") not in TEARDOWN_PROBLEMS and not (summary or {}).get("not_run"):
        return {"status": "none defined"}
    if not summary:  # never ran, or ran before ajx recorded a teardown summary
        stage = (state.get("stages", {}).get("teardown") or {}).get("status")
        # "interrupted": cut by an ajx that did not record "unfinished" yet
        return {"status": "unchecked" if stage == "done" else "unfinished" if stage == "interrupted" else "not run"}
    return ({k: summary.get(k) for k in ("status", "commands", "failed")}
            | {"auth_error_lines": len(summary.get("auth_errors") or [])}
            | {k: summary[k] for k in ("owed", "by_hand", "still_running", "left_behind") if summary.get(k)}
            | ({"held_back": {"why": held(state)[0]}} if held(state)[0] else {})   # without the step: it can have a command
            | ({"not_run": _not_run_count(summary)} if summary.get("not_run") else {}))


def credential_limitations(env, verify, teardown, redo):
    """Limitations for anything that makes the recorded environment, verification or cleanup untrustworthy."""
    out = []
    if (teardown or {}).get("status") in TEARDOWN_PROBLEMS:
        problem = _teardown_words(teardown["status"], teardown)
        redo = _CONTAINER_GONE if teardown_gone(env) else redo + teardown_owed({"teardown": teardown})
        out.append(f"cleanup: {problem}; resources the task created outside the workspace may still exist "
                   f"(see teardown.json; {redo})")
    elif note := envcheck.not_run({"not_run": _not_run_count(teardown or {})}):
        out.append(f"cleanup: {note}")
    if text := _verify_limitation(verify):
        out.append(text)
    out += [f"verify: {note}" for note in verify.get("check_notes") or []]
    out += [f"env: {note}" for note in envcheck.recorded_notes(env)]
    ident = env.get("task_identity")
    if ident and not ident.get("ok"):
        out.append(f"task identity check ({ident.get('cmd')}) failed in the worker's tool shell before the task started")
    return out


_VERIFY_LIMITATION_END = "their pass/fail reflects ajx's verification credentials, not only the agent's work"


def _verify_limitation(verify):
    names = verify.get("checks_with_auth_errors") or []
    return (f"verify: {len(names)} check(s) printed credential or permission errors ({'; '.join(names)}); "
            + _VERIFY_LIMITATION_END) if names else ""


def _auth_error_checks(verify, state):
    """The checks whose result measured ajx's access. When a later check was cut, no earlier result counts, nor
    what it met."""
    return [] if envcheck.was_cut(state) else verify.get("checks_with_auth_errors") or []


def _checks_without_program(verify, state):
    """The checks that did not find a program they need."""
    return [] if envcheck.was_cut(state) else envcheck.without_program(verify)


def _checks_gone(spec, verify, state):
    """The trial has checks and there is no verify.json, so nothing here knows how they ended."""
    if verify or not spec.get("verify") or envcheck.no_verdict(state):
        return ""
    done = ((state.get("stages") or {}).get("verify") or {}).get("status") == "done"
    return "the results of its checks are gone: something deleted them" if done else "its checks were not asked yet"


def _verification_scope(verify, state):
    """What the outcome of a run rests on, with every doubt first: the report, asks.md and run.json show it
    beside the outcome."""
    if why := envcheck.no_verdict(state):
        return why
    if not verify.get("checks"):
        return "its checks were not asked yet" if (state or {}).get("no_verdict") else "no checks defined"
    doubts = [envcheck.CHECK_CUT] if envcheck.was_cut(state) else [
        envcheck.worker_problem(state), verify.get("outcome") in ("failed", "partial") and state.get("image_user_problem"),
        envcheck.verdict_doubt(None, verify.get("checks_with_auth_errors"), state, verify)]
    left = f", {len(verify['checks_not_made'])} could not be made" if verify.get("checks_not_made") and not envcheck.was_cut(state) else ""
    return "; ".join([*filter(None, doubts), f"{verify.get('passed', 0)}/{verify.get('total', 0)} ajx checks passed{left}",
                      *filter(None, [envcheck.check_side(verify, state)]),
                      "; ".join(c["name"] for c in verify["checks"])])


def review_status(run_dir, state):
    """ready = both primary artifacts are usable; a stub journey or a failed extraction is not."""
    run_dir = Path(run_dir)
    asks = read_json(run_dir / "asks.json", {}) or {}
    journey_ok = (run_dir / "journey.md").exists() and state.get("journey_provenance") not in (None, "unavailable")
    # later_extraction: a later try brought nothing, so these asks are those of before
    asks_ok = asks.get("extraction_status") == "ok" and not asks.get("later_extraction")
    return "ready" if journey_ok and asks_ok else "incomplete"


# ----------------------------------------------------------------------------- asks.md

def _rank(asks, key, label, lower_is_worse=False):
    vals = [(a["id"], a["measured"].get(key)) for a in asks]
    ranked = sorted([v for v in vals if v[1] is not None], key=lambda x: x[1], reverse=not lower_is_worse)
    missing = [v[0] for v in vals if v[1] is None]
    line = ", ".join(f"{i} ({v})" for i, v in ranked) or "none measurable"
    if missing:
        line += f"; unranked (no data): {', '.join(missing)}"
    return f"- **{label}** (measured, incurred): {line}"


def _profile_md(value):
    """Literal profile evidence in Markdown, including inside pipe tables."""
    text = re.sub(r"\s+", " ", str(value if value is not None else "unknown")).strip()
    return "".join(f"&#{ord(char)};" if char in "\\`*[]_|" else html.escape(char, quote=True) for char in text)


def _comparability_md(value):
    """Readable list values, retaining Markdown and HTML safety."""
    if isinstance(value, (list, tuple)):
        return ", ".join(_comparability_md(item) for item in value) or "none"
    if isinstance(value, bool):
        return "yes" if value else "no"
    text = re.sub(r"\s+", " ", str(value if value is not None else "unknown")).strip()
    return re.sub(r"([\\`*[\]_|])", r"\\\1", html.escape(text, quote=False))


def configuration_markdown(run):
    lines = ["## Execution environment and agent configuration", ""]
    lines += [f"- **{label}:** {_profile_md(value)}" for label, value in report_ui.configuration_values(run)]
    lines += ["", "Declared settings express intent; enforced controls and observed checks or activity are separate evidence. "
              "A private HOME or isolated harness configuration is not a filesystem sandbox. "
              "Enabled skills do not prove use; missing loaded/invoked telemetry remains unknown, not false.", "",
              f"Capability coverage: {_profile_md(report_ui.profile_coverage(run))}.", ""]
    states = report_ui.extension_state_rows(run.get("agent_configuration") or {})
    if states:
        lines += ["| " + " | ".join(report_ui.EXTENSION_HEADINGS) + " |",
                  "|" + "---|" * len(report_ui.EXTENSION_HEADINGS)]
        lines += ["| " + " | ".join(_profile_md(value) for value in row) + " |" for row in states]
        lines.append("")
    else:
        lines += ["No extension entries recorded. Loaded / invoked telemetry is unknown.", ""]
    lines += [f"- {_profile_md(note)}" for note in report_ui.profile_limitations(run)]
    if run.get("environment_cleanup") is not None:
        lines += ["", f"Environment cleanup record: {_profile_md(json.dumps(run['environment_cleanup'], ensure_ascii=False))}.",
                  "Environment release is separate from task teardown and task verification.", ""]
    if report_ui.cleanup_problem(run.get("environment_cleanup")):
        lines += ["**Environment cleanup not confirmed.** Owned resources may still exist; inspect `run.json`.", ""]
    artifacts = run.get("artifacts") or {}
    lines += [f"- [{label}]({filename})" for key, filename, label in (
        ("environment", "environment.json", "Environment evidence"),
        ("agent_configuration", "agent-configuration.json", "Agent configuration manifest"))
        if artifacts.get(key) == filename]
    return lines + [""]


def asks_markdown(run, asks_data, tel):
    asks = asks_data.get("asks") or []
    lines = [f"# Asks: {run['product']['name']} ({run['run_id']})", "",
             f"Harness {run['agent']['harness_name']} {run['agent']['harness_version'] or ''}, model {run['agent']['model_id'] or run['agent']['model_requested'] or 'default'}, "
             f"product version {run['product']['version'] or 'unknown'}. Task outcome declared by the agent is recorded in run.json; "
             f"verified outcome: **{run['task_outcome_verified']}** ({run['verification_scope']}).", "",
             "Every ask below was extracted from `journey.md` and checked against `events.jsonl`. Measured costs are "
             "sums over the referenced events, computed by ajx, per ask; events shared between asks are listed so the "
             "overlap is visible (run-level totals in measurements.json count each event once). Priorities are "
             "rationales, not scores.", ""]
    status, stages = asks_data.get("extraction_status", "unknown"), run.get("stages") or {}
    again = (f"Extract them again with `ajx run <trial> --runs {run['run_id']} --stages extract,measure,render`: one reporter "
             "model call for this attempt, and one more to group the asks when two or more attempts have some.")
    if stages.get("narrate") not in (None, "done") and not (status == "ok" and not asks_data.get("later_extraction")):
        again = (f"Try the journey and the asks again with `ajx run <trial> --runs {run['run_id']}`: up to three model calls for "
                 "this attempt, and one more to group the asks when two or more attempts have some.")
    elif str(status).startswith("skipped"):
        again = "There is no journey to extract them from, so a rerun makes none."
    if status == "ok" and asks_data.get("later_extraction"):
        lines += ["## The last extraction did not end well", "", f"The asks below are those of an earlier extraction. {again}", ""]
    elif status != "ok":
        lines += ["## Extraction did not complete", "", f"Status: **{status}**. No asks were extracted; this is a reporting "
                  f"failure, not evidence of a clean run. {again}", ""]
    elif asks_data.get("no_obstacles_observed") and not asks:
        lines += ["## No obstacles observed", "", "The journey and telemetry show no supported ask. This is a legitimate result.", ""]
    elif not asks:
        lines += ["## No asks extracted", "", "The extraction pass returned an empty register without declaring "
                  "`no_obstacles_observed`; treat as needs review.", ""]
    if asks:
        lines += ["## Prioritized register", "",
                  "| ID | Ask | Status | Labels | Events | Tool calls (failed) | Span | Tokens | Priority rationale |",
                  "|---|---|---|---|---|---|---|---|---|"]
        for a in asks:
            m = a["measured"]
            lines.append(f"| {a['id']} | {_cell(a['title'])} | {a['evidence_status']} | {_cell(', '.join(a.get('labels') or []))} | "
                         f"{_cell(', '.join(a.get('event_refs') or []) or (', '.join(a.get('journey_anchors') or []) or 'none'))} | "
                         f"{m['tool_calls']} ({m['failed_tool_calls']}) | {_fmt(m['span_seconds'], ' s')} | {_fmt(m['output_tokens'])} | "
                         f"{_cell(a['priority_rationale'])} |")
        lines += ["", "Default order: as prioritized by the extraction pass using task impact and supported cost. Alternative rankings:", "",
                  _rank(asks, "span_seconds", "Time span"), _rank(asks, "output_tokens", "Output tokens"),
                  _rank(asks, "tool_calls", "Tool calls"), _rank(asks, "failed_tool_calls", "Failed calls"), ""]
        gates = asks_data.get("gates") or []
        lines.append(f"- **Human intervention**: {len(gates)} gate(s) recorded" + (": " + "; ".join(g['trigger'] for g in gates) if gates else ""))
        lines += ["", "## Detail", ""]
        for a in asks:
            m = a["measured"]
            lines += [f"### {a['id']}: {a['title']}", "",
                      f"- **Requested behavior:** {a['requested_behavior']}",
                      f"- **Status:** {a['evidence_status']}; product version {run['product']['version'] or 'unknown'}",
                      f"- **How observed:** {a['how_observed']}",
                      f"- **Consequence:** {a['consequence']}",
                      f"- **Evidence:** events {', '.join(a.get('event_refs') or []) or 'none'}; journey anchors {', '.join(a.get('journey_anchors') or []) or 'none'}"
                      + (f"; invalid refs dropped: {', '.join(a['invalid_refs'])}" if a.get("invalid_refs") else ""),
                      f"- **Measured cost:** {m['tool_calls']} tool call(s), {m['failed_tool_calls']} failed, tool time {_fmt(m['tool_seconds'], ' s')}, "
                      f"span {_fmt(m['span_seconds'], ' s')}, output tokens {_fmt(m['output_tokens'])}"
                      + (f"; shared events: {', '.join(m['shared_events'])}" if m.get("shared_events") else "")
                      + f". Basis: {m['basis']}.",
                      f"- **Modeled value:** " + (f"{a['modeled_saving']['claim']} (comparator: {a['modeled_saving']['comparator']}; assumption: {a['modeled_saving']['assumption']}; uncertainty: {a['modeled_saving']['uncertainty']})" if a.get("modeled_saving") else "not modeled"),
                      f"- **Workaround:** {a.get('workaround') or 'none recorded'}",
                      f"- **Priority:** {a['priority_rationale']}",
                      f"- **Verification:** {a['verification']}", ""]
    if asks_data.get("strengths"):
        lines += ["## Strengths observed", ""]
        lines += [f"- **{s['title']}**: {s['how_observed']} ({', '.join(s.get('event_refs') or []) or 'no anchor'})" for s in asks_data["strengths"]]
        lines.append("")
    if asks_data.get("gates"):
        lines += ["## Gates", ""]
        lines += [f"- {g['trigger']} ; agent: {g['agent_action']} ; resolved: {g['resolved']} ({', '.join(g.get('event_refs') or [])})" for g in asks_data["gates"]]
        lines.append("")
    if asks_data.get("journey_errata"):
        lines += ["## Journey corrections from the evidence check", ""]
        lines += [f"- Journey said: {e['journey_claim']} ; evidence: {e['evidence']} ({', '.join(e.get('event_refs') or [])})" for e in asks_data["journey_errata"]]
        lines.append("")
    lines += configuration_markdown(run)
    lines += ["## Method and limits", "",
              f"- Journey provenance: {run.get('journey_provenance')}",
              f"- Extraction: {status}; fresh reporter session ({inputfiles._dict(asks_data.get('extractor')).get('model_ids')}), structured output validated against schema; event references validated against the run's events.",
              f"- Telemetry coverage: usage {run['evidence']['usage_coverage']}, tool calls {run['evidence']['tool_call_coverage']}, timestamps {run['evidence']['timestamp_coverage']}.",
              "- Limitations:"] + [f"  - {_profile_md(l)}" for l in run.get("limitations") or []] or ["  - none"]
    return "\n".join(lines) + "\n"


# ----------------------------------------------------------------------------- run report

def _refresh_verdict(run_dir, run, verify, state):
    """Give a saved run the verdict that verify.json and the worker's end have now; True when the run said
    something else. The checks can run again without the pages (`--stages verify`), and an older ajx saved
    "succeeded" for a worker that did not end well."""
    keys = ("task_outcome_verified", "verification_scope", "checks_with_auth_errors")
    before = [run.get(key) for key in keys]
    if not verify or run.get("example"):  # the example report counts "fictional checks"
        run["task_outcome_verified"] = envcheck.task_outcome(before[0], state)
        if run["task_outcome_verified"] == before[0]:
            return False
        why = envcheck.CHECK_CUT if envcheck.was_cut(state) else envcheck.worker_problem(state)
        run["verification_scope"] = specmod.name_output_of(Path(run_dir).parent.parent, f"{why}; {before[1]}")
        return True
    run["task_outcome_verified"] = envcheck.task_outcome(verify.get("outcome"), state)
    run["verification_scope"] = specmod.name_output_of(Path(run_dir).parent.parent, _verification_scope(verify, state))
    run.pop("checks_with_auth_errors", None)
    if _auth_error_checks(verify, state):
        run["checks_with_auth_errors"] = _auth_error_checks(verify, state)
    run.pop("checks_without_program", None)
    run.pop("check_notes", None)
    if verify.get("check_notes") and not envcheck.was_cut(state):
        run["check_notes"] = verify["check_notes"]
    if _checks_without_program(verify, state):
        run["checks_without_program"] = _checks_without_program(verify, state)
    limitations, now_text = [], _verify_limitation({} if envcheck.was_cut(state) else verify)
    for item in run.get("limitations") or []:
        if not (isinstance(item, str) and item.startswith("verify: ") and item.endswith(_VERIFY_LIMITATION_END)):
            limitations.append(item)
        elif now_text:  # in its old place
            limitations.append(now_text)
            now_text = ""
    run["limitations"] = limitations + ([now_text] if now_text else [])
    return before != [run.get(key) for key in keys]


def _note_older_worker(run, state, run_dir):
    """A report does not call an attempt clean beside a worker of an older ajx that may still run, and takes that
    back once a person said that it has ended."""
    if older.note(state, run_dir):
        run["teardown"] = {"status": (state.get("teardown") or {}).get("status"), "older_worker": True}
    elif (run.get("teardown") or {}).get("older_worker") is True:
        run["teardown"] = teardown_record(state, {"teardown": True})


def refresh_outcome(run_dir):
    """Render the pages of a run again when they show another verdict than verify.json: the matrix links to
    them and an export copies them. Any other run is left as it is."""
    try:
        run, state, verify = (read_json(Path(run_dir) / name, None) for name in ("run.json", "state.json", "verify.json"))
    except (OSError, ValueError):
        return  # a file that cannot be read is named by its own reader
    if not run or not isinstance(run, dict) or not isinstance(state, dict):
        return
    try:
        if _refresh_verdict(run_dir, run, verify if isinstance(verify, dict) else {}, state):
            run_report(run_dir, run.get("changed_since_this_run") or "")
    except Exception as exc:  # noqa: BLE001 - whatever the saved files hold
        raise RefreshError("the pages of this run show another verdict than its checks, and could not be "
                           f"rendered again: {exc}") from exc


def as_on_disk(run_dir, changed):
    """Which pages of a run are not as ajx wrote them, and what they do not say for that reason: an export copies them all as they are. "": none.
    With another verdict on them than the checks have now they cannot be handed on: that is a RefreshError."""
    names = [name for name in ("report.html", "pretty-journey.html", "asks.md")
             if edited_page(run_dir / name)[0] or not page_marked(run_dir / name)]
    if not names:
        return ""
    why = f"{', '.join(names)}: changed after ajx wrote it, or written by an older ajx"
    said = f"{why}. So the pages were copied as they are in {run_dir}, and not made anew"
    records = []
    for name in ("run.json", "verify.json", "state.json"):
        try:
            found = read_json(run_dir / name, {})
        except (OSError, ValueError):
            found = {}   # a file that cannot be read is named by its own reader
        records.append(found if isinstance(found, dict) else {})
    run = records[0]
    if (run.get("changed_since_this_run") or "") != changed:
        said += ". They do not say what changed in the trial since"
    shown, other = run.get("task_outcome_verified"), False
    if not all(os.path.lexists(run_dir / name) for name in ("report.html", "pretty-journey.html", "asks.md")):
        return said   # a page that is missing is named by the export itself
    with suppress(Exception):   # whatever the saved files hold: the pages are copied all the same
        other = _refresh_verdict(run_dir, *records)
    if run.get("task_outcome_verified") not in (None, shown):
        verdict = f"an older verdict ({shown})" if shown is not None else "a verdict that is not on record in run.json"
        again = specmod.name_output_of(run_dir.parent.parent, f"`ajx run <trial> --runs {run_dir.name} --stages render --no-synthesis`")
        raise RefreshError(f"the pages in {run_dir} show {verdict}, and the checks say {run.get('task_outcome_verified')} now. Nothing was written. ajx did "
                           f"not make them anew by itself, for they are not as it wrote them ({why}), and what you took out could be in them again. {again} makes "
                           "those of this attempt anew, without a model call, and keeps yours beside them. Look at the new ones, then export")
    return said + (". The checks have other results now than these pages can show" if other else "")


class RefreshError(Exception):
    """The pages of a run still show another verdict than its checks."""


class NotReportedError(Exception):
    """The saved files of one run could not be made into a report; the message names the run."""


@contextmanager
def naming_run(run_dir):
    """Say which run a failed report is about: the error itself may be no more than the name of a key."""
    try:
        yield
    except SpecError:
        raise
    except Exception as exc:  # noqa: BLE001 - whatever the saved files hold
        raise NotReportedError(f"run {run_dir.name} could not be reported: {known_values.message(exc)} "
                               f"(its saved files are in {run_dir})") from exc


def run_report(run_dir, changed_since=""):
    """changed_since names files that changed after the run (inputfiles.listing)."""
    run_dir = Path(run_dir)
    run = read_json(run_dir / "run.json", {})
    asks_data = read_json(run_dir / "asks.json", {"asks": []}) or {}
    tel = read_json(run_dir / "telemetry.execute.json", {"events": []})
    meas = read_json(run_dir / "measurements.json", {}) or {}
    state = read_json(run_dir / "state.json", {}) or {}
    verify = read_json(run_dir / "verify.json", {}) or {}
    _refresh_verdict(run_dir, run, verify, state)
    _note_older_worker(run, state, run_dir)
    run.update(profile_records(run_dir, state, existing=run))
    declare(run, run_dir, tel)
    run.pop("changed_since_this_run", None)
    if changed_since:
        run["changed_since_this_run"] = changed_since
    artifacts = run.setdefault("artifacts", {})
    for key in ("environment", "agent_configuration"):
        artifacts.pop(key, None)
    artifacts.update(profile_artifacts(run_dir))
    write_page(run_dir / "asks.md", specmod.name_output_of(run_dir.parent.parent, asks_markdown(run, asks_data, tel)))
    run["review_status"] = review_status(run_dir, {"journey_provenance": run.get("journey_provenance")})
    run.setdefault("artifacts", {})["pretty_journey"] = "pretty-journey.html"
    journey_path = run_dir / "journey.md"
    journey = journey_path.read_text(encoding="utf-8") if journey_path.exists() else ""
    digest_path = run_dir / "digest.md"
    digest = digest_path.read_bytes().decode("utf-8") if digest_path.exists() else ""   # with the line ends that an editor gave it
    fresh, pages = evidence.with_verification(digest, verify, state), state.get("pages") or {}
    if fresh != digest and not run.get("example"):
        digest = fresh
        if not kept_reports.verdict_known(digest_path, pages.get("digest.md") or []):   # words elsewhere in it stay where they are
            keep_page(digest_path, kept_reports.why_kept(str(digest_path), pages) or "was changed after ajx wrote it")
        write_text(digest_path, digest)
    if checks := kept_reports.page_sums(digest_path)[2:]:
        if not run.get("example") and kept_reports.verdict_known(digest_path, pages.get("digest.md") or []):
            run["digest_checks"] = checks[0]
    summary = meas.get("task_summary") or {}
    agent = run.get("agent") or {}
    product = run.get("product") or {}
    subtitle = (f"{product.get('version') or 'Unknown product version'} / {agent.get('harness_name')} / "
                f"{agent.get('model_id') or agent.get('model_requested') or 'default model'} / {run.get('run_id')}")
    example = bool(run.get("example"))
    body = report_ui.run_body(run, asks_data, summary, digest, bool(journey))
    write_page(run_dir / "report.html", page(f"{product.get('name')}: product asks", body, subtitle,
                                             view="report", example=example))
    body = report_ui.journey_body(run, asks_data, tel, summary, journey)
    write_page(run_dir / "pretty-journey.html", page(f"{product.get('name')}: agent journey", body, subtitle,
                                                     view="journey", example=example))
    write_json(run_dir / "run.json", run)  # last: refresh_outcome reads here whether the pages still need it


# ----------------------------------------------------------------------------- matrix

def _cell_row(run_dir):
    run = read_json(run_dir / "run.json", {})
    meas = read_json(run_dir / "measurements.json", {}) or {}
    asks = read_json(run_dir / "asks.json", {"asks": []}) or {}
    state = read_json(run_dir / "state.json", {"stages": {}}) or {}
    _note_older_worker(run, state, run_dir)
    record = inputfiles._dict   # a damaged file can hold null in the place of a record: one run must not cost the whole report
    agent, stages = record(run.get("agent")), {k: record(v) for k, v in record(state.get("stages")).items()}
    s = record(meas.get("task_summary"))
    hr = s.get("harness_reported") or {}
    verified = envcheck.task_outcome(run.get("task_outcome_verified"), state)
    verify = read_json(run_dir / "verify.json", {})
    # Without a register nobody knows what the run asked for: that is not 0 asks.
    execute = state.get("execute") if isinstance(state.get("execute"), dict) else {}
    unread = not asks.get("asks") and asks.get("extraction_status") != "ok"
    auth_errors = _auth_error_checks(verify, state)
    from . import leftover   # it imports this module
    cleanup = run.get("teardown") or {}
    teardown = cleanup.get("status")
    if not teardown and stages.get("teardown", {}).get("status") in ("done", "interrupted"):
        cleanup = record(state.get("teardown"))
        teardown = cleanup.get("status")   # stopped before its run.json: its state has it
    return {
        "run_id": run.get("run_id") or run_dir.name, "dir": run_dir.name,
        "harness": agent.get("harness_name"),
        "harness_version": _strip_prefix(agent.get("harness_version"), agent.get("harness_name")),
        "model_requested": agent.get("model_requested"), "model_id": agent.get("model_id"),
        "config": record(agent.get("settings")).get("config"), "auth": record(run.get("auth")).get("type"),
        "runner": run.get("runner"),
        "product_version": record(run.get("product")).get("version"),
        "declared": _short_text(run.get("task_outcome_declared") or "", 160), "verified": verified,
        "verified_doubt": envcheck.verdict_doubt(verified, auth_errors, state, verify) or None,
        "worker_problem": envcheck.worker_problem(state) if verified in ("worker_failed", "failed", "partial") else None,
        "check_side": envcheck.check_side(verify, state),
        "stop_reason": run.get("task_stop_reason") or execute.get("stop_reason"),
        "elapsed_seconds": s.get("elapsed_seconds"),
        "tool_calls": s.get("tool_calls"), "tool_status": s.get("tool_status"), "failed_tool_calls": s.get("failed_tool_calls"),
        "retries": s.get("retries_after_error"), "output_tokens": s.get("output_tokens"), "usage_status": s.get("usage_status"),
        "cost_estimate_usd": hr.get("cost_estimate_usd"), "credits": hr.get("credits"),
        "asks": None if unread else len(asks.get("asks") or []), "gates": None if unread else len(asks.get("gates") or []),
        "ask_register": asks.get("asks") or [],
        "no_obstacles_observed": asks.get("no_obstacles_observed", False),
        "defects": None if unread else sum(1 for a in asks.get("asks") or [] if a.get("evidence_status") == "verified_defect"),
        "journey_provenance": "self" if (run.get("journey_provenance") or "").startswith("self") else
                              ("unavailable" if run.get("journey_provenance") == "unavailable" else
                               ("reconstruction" if run.get("journey_provenance") else None)),
        "extraction_status": asks.get("extraction_status"),
        "review_status": run.get("review_status"), "stages": {k: v.get("status") for k, v in stages.items()},
        "errors": [f"{k}: {v.get('error')}" for k, v in stages.items() if v.get("status") == "error"],
        "teardown": teardown, "teardown_not_run": _not_run_count(cleanup),
        "cleanup_not_confirmed": _teardown_words(teardown, cleanup) if teardown in TEARDOWN_PROBLEMS else leftover.cleanup_left(run_dir, state) or None,
        **profile_records(run_dir, state, existing=run),
        "artifacts": profile_artifacts(run_dir),
        "attempts_at_once": execute.get("attempts_at_once"),
        "verify_auth_errors": len(auth_errors), "verify_without_program": len(_checks_without_program(verify, state)),
        "check_notes": envcheck.check_notes(verify, state),
        "limitations": len(run.get("limitations") or []),
    }


def _asks_md(row):
    """The "Asks (defects)" and "Gates" cells of a run in matrix.md."""
    return "no register | not known" if row["asks"] is None else f"{row['asks']} ({row['defects']}) | {row['gates']}"


def _variance(rows, key):
    if key == "output_tokens":  # partial subtotals are not totals; only reconciled counts aggregate
        rows = [r for r in rows if r.get("usage_status") == "complete"]
    vals = [r[key] for r in rows if r.get(key) is not None]
    if not vals:
        return None
    return {"n": len(vals), "min": min(vals), "median": statistics.median(vals), "max": max(vals)}


def _profile_variants(rows, key):
    """Retain differing manifests within repetitions, including missing evidence."""
    unique = {}
    for row in rows:
        value = row.get(key)
        unique.setdefault(json.dumps(value, sort_keys=True), value)
    return list(unique.values())


# An output folder can hold files ajx did not write: a CI job's reports/ folder has another tool's
# index.html. ajx replaces a file there only when the file's own content shows that ajx wrote it; the name
# proves nothing. Every released version (v1.0.0 on) and both CLIs write these marks.

class ForeignFileError(SpecError):
    """Refuses to replace files that ajx did not write."""

    def __init__(self, paths):
        it = "it" if len(paths) == 1 else "them"
        super().__init__(f"ajx did not write {', '.join(map(str, paths))} and will not replace {it}: "
                         f"use another output folder or file path, or move {it} away")


def _foreign(path, own):
    """Whether path holds something ajx did not write: a file without the marks own looks for, one that cannot
    be read, or anything but a regular file (ajx makes no link). A missing or empty file is free to use."""
    try:
        if not stat.S_ISREG(path.lstat().st_mode):
            return True
        data = path.read_bytes()
    except (FileNotFoundError, NotADirectoryError):
        return False
    except OSError:
        return True
    return bool(data.strip()) and not own(data)


def _json_map(data):
    try:
        value = json.loads(data)
    except (ValueError, RecursionError):
        return {}
    return value if isinstance(value, dict) else {}


def _own_index(data):
    """A person can have changed this and the next one anywhere, and an editor or a formatter their line ends and blanks. ajx's mark tells
    (util.mark_page); a page of an older ajx has none, and is known by its own words."""
    return marked(data) or b'<aclass="brand"href="index.html">AJX<small>AgentJourneyExperience</small></a>' in b"".join(data.split())


def _own_matrix_md(data):
    text = b"".join(data.split())
    return marked(data) or bool(re.search("Taskpromptsha256`[0-9a-f]{16}…`;[0-9]+run\\(s\\)across".encode(), text)) and b"|Run|Harness|" in text


def _foreign_page(path, own):
    """As _foreign, but a link to such a page is not foreign. write_page moves the link itself aside, and writes nothing through it."""
    return _foreign(path.resolve() if path.is_file() else path, own)


def _own_matrix_json(data):
    value = _json_map(data)
    consistency = value.get("consistency")
    return (value.get("schema_version") is not None and isinstance(value.get("trial"), dict)
            and isinstance(consistency, dict) and consistency.get("configuration_note") is not None)


def _own_plan(data):
    value = _json_map(data)
    return all(isinstance(value.get(key), str) and value[key] for key in ("trial_file", "trial_sha256", "task_prompt_sha256"))


def _own_clusters(data):
    value = _json_map(data)
    return isinstance(value.get("clusters"), list) and isinstance(value.get("reporter"), dict)


def _own_capture(data):
    """A harness call's output as ajx saves it: each line with its arrival time."""
    value = _json_map(data.strip().split(b"\n", 1)[0])
    return len(value) == 2 and isinstance(value.get("line"), str) and isinstance(value.get("at"), str) and value["at"] != ""


def _foreign_synthesis(out):
    """What the reporter call for the synthesis would write over or through in out, and ajx did not make."""
    folder = out / "synthesis"
    for path in (folder, folder / "synthesize.reporter"):
        if path.is_symlink() or (path.exists() and not path.is_dir()):
            return [path]   # a link leads out of the output folder
    found, capture = [], folder / "synthesize.raw.jsonl"
    if _foreign(folder / "clusters.json", _own_clusters):
        found.append(folder / "clusters.json")
    own = os.path.lexists(capture) and not _foreign(capture, _own_capture)
    if os.path.lexists(capture) and not own:
        found.append(capture)
    # The error text has no mark of its own: it is ajx's when the capture beside it is, or, when that is
    # gone, when the output folder is ajx's.
    if not os.path.lexists(capture) and (out / "matrix-plan.json").is_file():
        own = not _foreign(out / "matrix-plan.json", _own_plan)
    if _foreign(folder / "synthesize.stderr.txt", lambda data: own):
        found.append(folder / "synthesize.stderr.txt")
    return found


def _foreign_reports(out):
    """What a matrix report would replace in out and ajx did not write."""
    return _foreign_pages(out) + _foreign_synthesis(out)


def _foreign_pages(out):
    return [out / name for name, own, foreign in (("index.html", _own_index, _foreign_page), ("matrix.md", _own_matrix_md, _foreign_page),
                                                  ("matrix.json", _own_matrix_json, _foreign))
            if foreign(out / name, own)]


def foreign_files(out, prompt_sha):
    """The files in out that a run would replace and ajx did not write. The saved copy of the task prompt has no
    mark of its own: it is ajx's when the plan beside it records one, also when it was changed since: the run keeps that
    version; a file equal to the prompt loses nothing either. A folder under that name has its own refusal."""
    found, plan, saved = _foreign_reports(out), out / "matrix-plan.json", None
    if _foreign(plan, _own_plan):
        found.append(plan)
    elif plan.exists():
        saved = _json_map(plan.read_bytes()).get("task_prompt_sha256")
    if _foreign(out / inputfiles.INPUTS_FILE, lambda data: inputfiles.own_record(_json_map(data))):
        found.append(out / inputfiles.INPUTS_FILE)
    prompt = out / "task-prompt.md"
    if (prompt.is_symlink() or not prompt.is_dir()) and _foreign(prompt, lambda data: bool(saved) or sha256_bytes(data) == prompt_sha):
        found.append(prompt)
    return found


@contextmanager
def report_lock(out, log):
    """One report at a time writes the pages and makes the synthesis, so a second one started meanwhile
    reads the kept synthesis instead of paying for its own. Not to be taken twice. The kernel drops the lock when
    the process ends. A file system that cannot lock gives no lock: the report is still right, and may
    then cost a second call. The same file as LockReport in internal/render/synthesis.go."""
    fd, holds = None, False
    if fcntl and (out / "runs").is_dir():  # no runs, no synthesis: leave no file in a folder that may be another tool's
        try:
            fd = os.open(out / ".report.lock", os.O_RDONLY | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o644)
        except OSError:
            pass
    try:
        if fd is not None:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                holds = True
            except BlockingIOError:
                log("another ajx is making this matrix report; waiting for it")
                fcntl.flock(fd, fcntl.LOCK_EX)
                holds = True
            except OSError:
                pass
        from . import left_worker   # it imports the runner, which imports this module
        left_worker.end_comparison(out, None, log, holds)   # what a killed report left
        yield
    finally:
        if fd is not None:
            os.close(fd)


def matrix_report(spec, synthesize=True, log=print, fresh=False, changed_since="", kept_only=False):
    """Write matrix.json, matrix.md and index.html. `fresh` makes a new synthesis even when the kept one is current;
    `kept_only` shows the kept one when it is current and never calls the model."""
    with report_lock(Path(spec["trial"]["output_dir"]), log):
        return _matrix_report(spec, synthesize, log, fresh, changed_since, kept_only)


def _beside(doubt):
    return f" ({doubt})" if doubt else ""


def _matrix_report(spec, synthesize, log, fresh, changed_since, kept_only):
    out = Path(spec["trial"]["output_dir"])
    found = _foreign_reports(out)
    if found:
        raise ForeignFileError(found)
    runs_dir = out / "runs"
    attempts = specmod.attempts_in(out, spec) if runs_dir.exists() else []
    for d in attempts:
        if (d / "state.json").exists():
            try:
                refresh_outcome(d)
            except RefreshError as exc:
                log(f"{d.name}: {exc}")
    rows = []
    for d in sorted(attempts, key=_run_sort_key):
        if (d / "state.json").exists():
            with naming_run(d):
                rows.append(_cell_row(d))
    plan = read_json(out / "matrix-plan.json", {})
    by_cell = {}
    for r in rows:
        by_cell.setdefault(r["run_id"].rsplit("-r", 1)[0], []).append(r)
    cells = []
    for cid, cr in by_cell.items():
        cells.append({"cell": cid, "runs": len(cr), "harness": cr[0]["harness"], "model_requested": cr[0]["model_requested"],
                      "model_ids": sorted({r["model_id"] for r in cr if r["model_id"]}), "config": cr[0]["config"],
                      "execution_environments": _profile_variants(cr, "execution_environment"),
                      "agent_configurations": _profile_variants(cr, "agent_configuration"),
                      "verified": [r["verified"] for r in cr],
                      "verified_doubts": [r["verified_doubt"] for r in cr],
                      "elapsed_seconds": _variance(cr, "elapsed_seconds"), "tool_calls": _variance(cr, "tool_calls"),
                      "failed_tool_calls": _variance(cr, "failed_tool_calls"), "output_tokens": _variance(cr, "output_tokens"),
                      "asks": _variance(cr, "asks")})
    at_once, comparable = report_ui.at_once(rows)
    consistency = {
        "prompt_sha256": spec["task"]["prompt_sha256"],
        "product_versions": sorted({report_ui.plain(r["product_version"]) for r in rows}),
        "harness_versions": sorted({f"{report_ui.plain(r['harness'])} {report_ui.plain(r['harness_version'])}" for r in rows}),
        "environment_profiles": sorted({report_ui.configuration_values(r)[0][1] for r in rows}),
        "environment_backends": sorted({report_ui.configuration_values(r)[1][1] for r in rows}),
        "agent_configuration_profiles": sorted({report_ui.configuration_values(r)[2][1] for r in rows}),
        "wall_clock_comparable": comparable,
        "attempts_at_once": at_once,
        "configuration_note": "Compare resolved environments, capabilities, extension modes, content hashes, and states. "
                              "A shared profile name does not establish identical configuration. Enabled extensions do not prove use; "
                              "missing telemetry remains unknown. Configuration differences do not establish a measured improvement.",
        "token_note": "output tokens use each model's tokenizer; compare across models as resource usage, not reasoning; "
                      "per-cell token variance includes only runs with complete (reconciled) usage",
        "cost_note": "cost_estimate_usd (Claude Code) and credits (Kiro) are harness estimates in different units; never summed or sorted across harnesses",
    }
    if changed_since:
        consistency["changed_since_these_runs"] = changed_since
    agents = [r["harness"] for r in rows]
    if any(given.version_in_part(r["harness_version"]) and agents.count(r["harness"]) > 1 for r in rows):
        consistency["harness_versions_note"] = ("For some run only a part of the harness version is on record, as ajx holds back what could be a key or password. "
                                                "ajx cannot tell whether runs with the same number, or one without a number, had the same version.")
    sharing = {c["id"] for c in spec.get("cells") or [] if specmod.shares_home(spec, c)}
    if sum(r["run_id"].rpartition("-r")[0] in sharing for r in rows) > 1:
        consistency["shared_home"] = specmod.SHARED_HOME_RESULT
    clusters = None
    if synthesize and (len(rows) > 1 or fresh):
        try:
            clusters = synthesize_clusters(spec, out, rows, log, fresh, kept_only)
        except Exception as exc:  # noqa: BLE001
            log(f"synthesis skipped: {known_values.message(exc)}")
    matrix = {"schema_version": 1, "trial": {k: spec["trial"][k] for k in ("id", "product", "repetitions", "parallel", "order_seed")},
              "plan": plan, "consistency": consistency, "runs": rows, "cells": cells, "clusters": clusters, "generated_at": now()}
    # Asked again: the reporter call takes a while, and another step may have written here meanwhile.
    found = _foreign_pages(out)
    if found:
        raise ForeignFileError(found)
    if note := own_output(out):   # `ajx report` before the first run makes the folder
        log(note)
    write_json(out / "matrix.json", matrix)

    md = [f"# AJX matrix: {spec['trial']['product']} / {spec['trial']['id']}", "",
          f"Task prompt sha256 `{consistency['prompt_sha256'][:16]}…`; {len(rows)} run(s) across {len(cells)} cell(s); "
          f"order seed {spec['trial']['order_seed']}; attempts at once: {_profile_md(at_once)}"
          + {True: "", False: " (**concurrent runs: wall clock not comparable**)",
             None: " (**wall clock may not be comparable**)" if report_ui.timed(rows) > 1 else ""}[comparable] + ".", "",
          *([f"**{_profile_md(changed_since)}**", ""] if changed_since.startswith(inputfiles.NOT_KNOWN) else
            [f"**{inputfiles.CHANGED_SINCE}** {_profile_md(changed_since)}. {inputfiles.CHANGED_SINCE_HELP}", ""]
            if changed_since else []),
          *([f"**Same home folder.** {consistency['shared_home']}", ""] if "shared_home" in consistency else []),
          "## Runs", "",
          "| Run | Harness | Model (observed) | Config | Environment / backend | Agent profile / skills / plugins / hooks (declared) | Environment cleanup | Verified | Declared (excerpt) | Stop | Wall clock | Tool calls | Failed | Retries | Output tokens | Asks (defects) | Gates | Journey | Report |",
          "|" + "---|" * 19]
    for r in rows:
        profiles = [value for _, value in report_ui.configuration_values(r)]
        md.append(f"| {_cell(r['run_id'])} | {_cell(r['harness'])} {_cell(r['harness_version'])} | {_cell(r['model_id'] or r['model_requested'] or 'default')} | {r['config']} | "
                  f"{_profile_md(' / '.join(profiles[:2]))} | {_profile_md(' / '.join(profiles[2:6]))} | {_profile_md(profiles[6])} | "
                  f"**{r['verified']}**{_beside(r['verified_doubt'])}{_beside(r['check_side'])} | {_cell(r['declared'], 90)} | {r['stop_reason']} | {_mm(r['elapsed_seconds'])} | "
                  f"{_fmt(r['tool_calls'])} ({r['tool_status']}) | {_fmt(r['failed_tool_calls'])} | {_fmt(r['retries'])} | {_fmt(r['output_tokens'])} ({r['usage_status']}) | "
                  f"{_asks_md(r)} | {r['journey_provenance'] or 'missing'} | [report](runs/{quote(r['dir'], safe='')}/report.html) |")
    if any(r["errors"] for r in rows):
        md += ["", "Stage errors:", ""] + [f"- {r['run_id']}: {'; '.join(r['errors'])}" for r in rows if r["errors"]]
    unread = [r for r in rows if r["asks"] is None]
    if unread:
        md += ["", "No register of asks (what these runs asked for is not known; that is not the same as no asks):", ""]
        md += [f"- {_profile_md(r['run_id'])}: {_profile_md(r['extraction_status'] or 'asks.json is missing or does not say that the reporter wrote it')}" for r in unread]
    cleanup = [r for r in rows if r["cleanup_not_confirmed"]]
    if cleanup:
        md += ["", "Cleanup not confirmed (resources the task created may still exist; see each run's teardown.json, and `ajx status` for what is left now):", ""]
        md += [f"- {r['run_id']}: {_profile_md(r['cleanup_not_confirmed'])}" for r in cleanup]
    environment_cleanup = [r for r in rows if report_ui.cleanup_problem(r.get("environment_cleanup"))]
    if environment_cleanup:
        md += ["", "Environment cleanup not confirmed (owned resources may still exist; see each run's run.json):", ""]
        md += [f"- {_profile_md(r['run_id'])}: {_profile_md(report_ui.cleanup_status(r['environment_cleanup']))}"
               for r in environment_cleanup]
    creds = [r for r in rows if r["verify_auth_errors"]]
    if creds:
        md += ["", "Verify checks that hit credential errors (their result reflects ajx's credentials, not the agent's work):", ""]
        md += [f"- {r['run_id']}: {r['verify_auth_errors']} check(s); see verify.json" for r in creds]
    dead = [r for r in rows if r["worker_problem"] and r["verified"] == "worker_failed"]
    if dead:
        md += ["", "Not verified (the checks passed, but they do not show that the worker did the task):", ""]
        md += [f"- {r['run_id']}: {r['worker_problem']}" for r in dead]
    late = [r for r in rows if r["worker_problem"] and r not in dead]
    if late:
        md += ["", "Failed checks after a worker that did not end well (they judged only what it left behind):", ""]
        md += [f"- {r['run_id']}: {r['worker_problem']}" for r in late]
    if int(spec["trial"]["repetitions"]) > 1:
        md += ["", "## Per-cell variance (min / median / max)", "",
               "| Cell | Runs | Verified outcomes | Wall clock s | Tool calls | Failed | Output tokens | Asks |", "|---|---|---|---|---|---|---|---|"]
        for c in cells:
            def v(x, runs=c["runs"]):
                return (f"{_fmt(x['min'])} / {_fmt(x['median'])} / {_fmt(x['max'])}"
                        + (f" ({x['n']} of {runs} runs)" if x["n"] != runs else "")) if x else "n/a"
            md.append(f"| {c['cell']} | {c['runs']} | {', '.join(f'{o}{_beside(d)}' for o, d in zip(c['verified'], c['verified_doubts']))} | {v(c['elapsed_seconds'])} | {v(c['tool_calls'])} | "
                      f"{v(c['failed_tool_calls'])} | {v(c['output_tokens'])} | {v(c['asks'])} |")
    md += ["", "## Configuration evidence", ""]
    for r in rows:
        prefix = f"runs/{quote(r['dir'], safe='')}/"
        md += [f"### {_profile_md(r['run_id'])}", "",
               f"Capability coverage: {_profile_md(report_ui.profile_coverage(r))}.",
               "Enabled extensions do not prove use; missing loaded/invoked telemetry remains unknown.", ""]
        md += [f"- {_profile_md(note)}" for note in report_ui.profile_limitations(r)]
        states = report_ui.extension_state_rows(r.get("agent_configuration") or {})
        if states:
            md += ["", "| " + " | ".join(report_ui.EXTENSION_HEADINGS) + " |",
                   "|" + "---|" * len(report_ui.EXTENSION_HEADINGS)]
            md += ["| " + " | ".join(_profile_md(value) for value in row) + " |" for row in states]
        md += ["", f"[Complete run evidence]({prefix}run.json)"]
        md += [f"[{filename}]({prefix}{filename})" for filename in r["artifacts"].values()]
        md.append("")
    md += ["", "## Comparability", ""] + [f"- {k}: {_comparability_md(v)}" for k, v in consistency.items()]
    if clusters:
        md += ["", "## Asks across runs (clustered; clustering is inferred by the reporter model)", ""]
        if unread:
            md += ["Counted over the runs that have a register of asks. No register: "
                   f"{_profile_md(', '.join(str(r['run_id']) for r in unread))}.", ""]
        md += ["| Cluster | Ask | Status | Observed in | Members |", "|---|---|---|---|---|"]
        for c in clusters:
            md.append(f"| {c['id']} | {c['title']} | {c['evidence_status']} | {c['observed_in']}/{len(rows) - len(unread)} runs | "
                      + ", ".join(f"[{m['run_id']}/{m['ask_id']}](runs/{m['run_id']}/asks.md)" for m in c["members"]) + " |")
        md += ["", "Representative observations:", ""]
        md += [f"- **{c['id']} {c['title']}** ({c['representative_observation']['run_id']}): {c['representative_observation']['text']}" for c in clusters]
    else:
        md += ["", "## Asks per run", ""]
        for r in rows:
            a = read_json(runs_dir / r["dir"] / "asks.json", {"asks": []}) or {}
            listing = "; ".join(f"{x['id']} {x['title']}" for x in a.get("asks") or []) or "none"
            tag = "" if a.get("extraction_status") == "ok" else f" [extraction {a.get('extraction_status', 'missing')}]"
            if r["asks"] is None:
                md.append(f"- **{r['run_id']}**{tag}: not known")
                continue
            md.append(f"- **{r['run_id']}** ({len(a.get('asks') or [])}){tag}: {listing}")
    write_page(out / "matrix.md", "\n".join(md) + "\n")

    registers = {r["dir"]: read_json(runs_dir / r["dir"] / "asks.json", {"asks": []}) or {} for r in rows}
    body = report_ui.matrix_body(spec, rows, cells, consistency, registers, "\n".join(md), clusters)
    write_page(out / "index.html", page(report_ui.overview_title(spec["trial"]["product"], len(rows)), body,
                                        report_ui.overview_subtitle(spec["trial"]["id"], len(rows), len(cells)),
                                        view="matrix", example=bool(spec["trial"].get("example"))))
    return matrix


def _synthesis_inputs(spec, prompt, schema):
    """One hash over everything the synthesis answer depends on that ajx can see: the whole text sent
    to the reporter (runs, asks, prompt, schema) and the reporter's settings. The Go CLI computes the
    same value, except for a reporter that is a Python plugin, which only this CLI can run.
    shortcut: a default model or an environment variable that changes outside the trial file is not
    seen; `ajx report --new-synthesis` is for that."""
    from . import reporter
    from .spec import harness_for
    rep = spec["reporter"]
    auth = rep.get("auth") or harness_for(spec, rep["harness"]).default_auth
    source = Path(plugins.source("harness", rep["harness"]) or "")
    own = source.is_file() and SKILL_ROOT / "lib" not in source.resolve().parents
    settings = {**{k: rep.get(k) for k in ("harness", "model", "effort")}, "auth": auth,
                "auth_profile": (spec.get("auth") or {}).get(auth), "plugin_sha256": sha256_file(source) if own else None}
    text = reporter.full_prompt(prompt, schema) + "\0" + json.dumps(settings, sort_keys=True, default=str)
    return sha256_bytes(text.encode("utf-8", "surrogatepass"))


def _kept_clusters(path, inputs, schema, known):
    """The synthesis an earlier report saved, or None when there is none, it was made from other inputs,
    or the file is damaged."""
    from . import reporter
    try:
        saved = read_json(path) if path.is_file() else None
        if saved["inputs_sha256"] != inputs:
            return None
        # ajx adds these two to the reporter's answer
        data = {"clusters": [{k: v for k, v in c.items() if k not in ("id", "observed_in")} for c in saved["clusters"]]}
        return _number_clusters(data, known) if reporter.schema_valid(data, schema) else None
    except (OSError, ValueError, TypeError, KeyError, AttributeError, RecursionError):
        return None


def _number_clusters(data, known):
    """Check the reporter's answer against the known asks and add ids and counts."""
    clusters = []
    for i, c in enumerate(data.get("clusters") or [], 1):
        if any((m["run_id"], m["ask_id"]) not in known for m in c["members"]):
            raise ValueError("cluster references an unknown run or ask")
        runs_seen = {m["run_id"] for m in c["members"]}
        if c["representative_observation"]["run_id"] not in runs_seen:
            raise ValueError("cluster observation is not from a member run")
        clusters.append({"id": f"AJX-{i:03d}", **c, "observed_in": len(runs_seen)})
    return clusters


def synthesize_clusters(spec, out, rows, log, fresh=False, kept_only=False):
    """Group related asks across runs. The synthesis an earlier report kept is used when nothing it was
    made from has changed; otherwise, or with `fresh`, the reporter is asked (one model call) and a
    good answer is kept. With `kept_only` it is never asked. None when fewer than two runs have asks to compare."""
    from . import reporter
    registers, known = [], set()
    for r in rows:
        a = read_json(out / "runs" / r["dir"] / "asks.json", {"asks": []}) or {}
        if not a.get("asks"):
            continue
        known |= {(r["run_id"], x["id"]) for x in a["asks"]}
        registers.append(f"## Run {r['run_id']} ({r['harness']} / {r['model_id'] or r['model_requested']})\n\n" + "\n".join(
            f"- {x['id']}: {x['title']} [{x['evidence_status']}] requested: {x['requested_behavior']} observed: {x['how_observed'][:400]}"
            for x in a["asks"]))
    if len(registers) < 2:
        if fresh:
            log("synthesis: fewer than two runs have asks, so there is nothing to group; no model call")
        return None  # clustering needs at least two registers to compare
    schema = json.loads((SKILL_ROOT / "schemas" / "clusters.schema.json").read_text(encoding="utf-8"))
    prompt = reporter._prompt("synthesize.md", product=spec["trial"]["product"], registers="\n\n".join(registers))
    syn_dir = out / "synthesis"
    inputs = _synthesis_inputs(spec, prompt, schema)
    kept = _kept_clusters(syn_dir / "clusters.json", inputs, schema, known)
    if kept is not None and not fresh:
        log("synthesis: nothing it was made from has changed; the kept one is used, no model call")
        return kept
    if kept_only:
        log("synthesis: not made, the named stages make no model call for it; `ajx report <trial>` makes it with one")
        return None
    log("synthesis: one reporter model call to group the asks across runs")
    try:
        own_folder(syn_dir, ours=(syn_dir / "clusters.json").is_file(), top=out, siblings=True)
        res = reporter._reporter_call(spec, syn_dir, "synthesize", prompt, schema)
        if res["proc"].get("is_error"):
            raise ValueError("reporter returned an invalid clustering response")
        clusters = _number_clusters(res["structured"] or {}, known)
        try:
            if _foreign(syn_dir / "clusters.json", _own_clusters):   # written there during the call
                raise OSError(f"ajx did not write {syn_dir / 'clusters.json'}")
            write_json(syn_dir / "clusters.json", {"clusters": clusters, "reporter": res["proc"], "inputs_sha256": inputs})
        except OSError as exc:
            log(f"synthesis: the new answer is shown but could not be kept: {exc}")
    except Exception as exc:  # noqa: BLE001
        if kept is None:
            raise
        log(f"synthesis: the new call failed ({known_values.message(exc)}); the kept one is used")
        return kept
    return clusters
