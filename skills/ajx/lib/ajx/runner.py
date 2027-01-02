"""Cell lifecycle orchestration. Each (cell, repetition) is one ordinary AJX run.

Stages (resumable; each writes a marker in state.json):
  prepare -> execute -> verify -> teardown -> normalize -> narrate -> release -> extract -> measure -> render -> archive

Rules:
- A stage runs once its prerequisites reached a terminal status (done, error, or interrupted);
  later stages degrade gracefully so the two primary artifacts exist even for a failed task.
- `execute` is never retried implicitly: a run whose worker crashed or was interrupted keeps
  its evidence and is marked `interrupted`; redoing the task means a new repetition.
- No worker starts unless every [[preflight]] passed in that run's prepare stage.
- Teardown runs once execute has started, including on a later invocation after a crash. Its
  stage status says it ran; state["teardown"]["status"] says whether it could have cleaned up.
  An interrupted teardown stays "unfinished" and is never repeated implicitly: its commands
  may be half done, so the person redoes it with --stages teardown,render. One that ran in
  a container cannot be redone: the interruption removes the container.
- Archival moves evidence under the run dir after confirmed environment release.
  Failed release preserves the original directories for cleanup; --keep-workspace retains them too.
"""

import copy
import errno
import functools
import itertools
try:
    import fcntl
except ImportError:  # a platform with no kernel file lock: acquire_lock refuses to run there
    fcntl = None
import json
import os
import platform
import re
import secrets
import shlex
import shutil
import signal
import socket
import stat
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from concurrent.futures import wait as wait_futures
from contextlib import ExitStack, contextmanager, nullcontext, suppress
from datetime import date, time as clock
from pathlib import Path
from types import SimpleNamespace

from . import kept, kept_reports, other_shell, owner, project_files
from . import agent_configuration, cargo_folder, closed_folder, compose_left, compose_name, cut_docker, docker_guard, docker_notes, envcheck, environments, first_place, git_checks, image_user, inputfiles, older, outside_links, own_server, owncopy, ownvars, plugins, root_inside, unrun_setup, waysback, reporter, render, spec as specmod
from .auth_lines import SEEN, auth_errors_of
from .evidence import assign_ids, build_digest, isolation_scan, measure_run
from . import check_truth, given, held_sign_in, known_values, leftout, leftover, payers, shellchecks, taken_out, util, worker_owner
from .base import TEXT_EVENT_MAX, end_call, probe_command, resolve
from .builtin.generic import IMAGE_RECORD, DockerRunner, image_id
from .util import (check_stop, child_env, clean, clear_stop, context_shell, noted_stops, now, read_json, request_stop,
                   run_shell, seconds_between, sha256_bytes, skill_fingerprint, stop_requested, stop_waits, stray_runs, write_json,
                   write_record, write_text, wrote_it)

STAGES = ("prepare", "execute", "verify", "teardown", "normalize", "narrate", "release", "extract",
          "measure", "render", "archive")
CLEANUP_STAGES = frozenset(("teardown", "release", "render", "archive"))
PREREQS = {"execute": ("prepare",), "verify": ("execute",), "teardown": ("prepare",),
           "normalize": ("execute",), "narrate": ("normalize",), "extract": ("narrate",),
           "release": ("prepare",), "measure": ("normalize",), "render": ("measure",), "archive": ("teardown",)}
TERMINAL = ("done", "error", "interrupted")
NOT_REDOABLE = ("prepare", "execute")
# NEED_ROOM do not start on a full disk: they would fail half way, a report call after it was paid. The others are
# owed and need little room.
# Post-processing that an interruption left half done; a resume redoes it (never prepare/execute/cleanup).
NEED_ROOM = ("prepare", "normalize", "narrate", "extract", "measure", "render")
REDO_WHEN_INTERRUPTED = ("verify", "normalize", "narrate", "extract", "measure", "render")
NOT_REDOABLE_AFTER_ARCHIVE = ("narrate",)   # resume needs the original cwd and harness config
CREDENTIAL_FILES = ("auth.json", ".credentials.json", "credentials.json", "credentials", "token.json", "tokens.json",
                    ".npmrc", ".netrc", ".pypirc", ".git-credentials")


TASK_INPUT_KEYS = ("materials", "fixture_dir", "human", "identity_cmd")


def _no_verdict(check):
    """A recorded check that could not sign in, or could not be made. It says nothing about the worker's result."""
    return bool(check.get("auth_errors") or check.get("not_made"))


CLEANED_UP_FIRST = "this attempt was cleaned up before its worker started, so nothing is prepared for it any more"
PREFLIGHT_OPEN = "an earlier run stopped after a [[preflight]] that uses $AJX_RUN_TOKEN had begun, and what that made is cleaned up first"


def _older_preflight_owes(state, spec, run_dir):
    """v1.2.3 prepared an attempt again after a failed or cut [[preflight]] and forgot the token under which that had made
    something. Until the next prepare the token is still on record, so its cleanup is owed (see Run._preflight_owes)."""
    marks = inputfiles._dict(state.get("stages"))
    prepare = inputfiles._dict(marks.get("prepare"))
    status = prepare.get("status")
    if older.key_known(state, "setup_started") or status in (None, "", "done") or not state.get("run_token") \
            or not spec["teardown"] or status == "interrupted" and spec["setup"]:   # see Run._cleanup_counts
        return False
    if inputfiles._dict(state.get("teardown")).get("status") == "ok":
        try:
            if seconds_between(prepare.get("at"), inputfiles._dict(marks.get("teardown")).get("at")) >= 0:
                return False
        except (TypeError, ValueError, AttributeError):
            pass
    commands = [cmd["run"] for cmd in spec["preflight"]]
    if status == "error":   # what ran is on record, also when the trial file has another command by now
        try:
            # It can be of a try before, whose token is still the one on record when the last try stopped early. ajx cannot tell, so it is owed.
            commands = [str(inputfiles._dict(cmd).get("cmd") or "") for cmd in read_json(Path(run_dir) / "preflight.json", []) or []]
        except (OSError, ValueError, RecursionError, TypeError):
            commands = []
    elif state.get("owned_paths") is None:
        return False
    return any(waysback.uses_run_token(spec, cmd, Path(run_dir) / "workspace") for cmd in commands)


def _preflight_gone(state):
    """What a [[preflight]] made is cleaned up, and no [[setup]] ran (see Run._preflight_owes). An older ajx keeps the mark
    and runs [[setup]]."""
    return bool(state.get("preflight_made")) and older.key_known(state, "preflight_made") and (state.get("teardown") or {}).get("status") == "ok"


def setup_may_have_run(spec, state):
    """A [[setup]] command of this attempt was started. An ajx that did not record that cannot say; then a trial
    with [[setup]] may have run it. Such an attempt is never prepared again."""
    if older.key_known(state, "setup_started"):
        return bool(state["setup_started"]) and not _preflight_gone(state)
    return bool((spec or {}).get("setup"))


def check_still_owed(spec, cell, rep):
    """A check of this attempt was cut, and a plain rerun asks it again. It reads only."""
    try:
        run = Run(spec, cell, rep, None, read_only=True)
        return run.status("verify") in ("interrupted", "running") and not run._checks_refused()
    except specmod.SpecError:
        return False


def left_running(state, run_dir):
    """That something the worker of an attempt started still runs, until its teardown; "" when nothing does."""
    def status(stage):
        return ((state.get("stages") or {}).get(stage) or {}).get("status")

    if status("execute") != "done" or status("teardown") in TERMINAL or state.get("worker_cleanup") is not None:
        return ""
    left = worker_owner.worker_left(Path(run_dir) / "execute.process.json")
    if not left:
        return ""
    if held := held_sign_in.note_of(run_dir):
        return ("its worker has ended, but what it started still runs until the teardown: "
                f"{inputfiles.listing(left)}. First do what {held} says: the teardown can delete files in the workspace")
    again = f"`ajx run <trial> --runs {Path(run_dir).name}"
    return ("its worker has ended, but what it started still runs until the teardown: "
            f"{inputfiles.listing(left)}. {again}` checks, ends it and finishes the report; {again} --stages "
            "teardown` only checks and ends it")


_NEGATED = re.compile(r"(^|[;&|({\n]|\b(if|while|until|then|do|else)\b)\s*!\s|\btest\s+-z\s|\[\s+-z\s", re.A)


def _answers_for_nothing(check, res, cleaned):
    """In a changed world a failed check does not show that the worker failed, and one that wants something gone does
    not show that the worker left it so. A file is what it was, unless a cleanup command was started.
    shortcut: that is a "!" before a command, or any "!" once a cleanup command was started (test ! -e x); read the
    command as a shell does if that marks too many checks."""
    if check["type"] == "file_exists" and not cleaned or res.get("not_made"):
        return False
    run = str(check.get("run") or "")
    return not res["passed"] or bool(_NEGATED.search(run)) or cleaned and "!" in run or int(check.get("expect_exit") or 0) != 0


def _narration_failure_summary(message):
    """Bound the comment summary; the structured failure retains its full message."""
    limit = 320
    truncated = "… [truncated; see narration_failure.message]"
    reason = " ".join(message.split()).replace("--", "—")
    return reason[:limit - len(truncated)] + truncated if len(reason) > limit else reason


def task_inputs(spec):
    """The checks, lifecycle commands and task conditions attempts were made with. Recorded in
    matrix-plan.json: `ajx run` and the console refuse to add to a folder whose attempts were made
    with other ones, so old evidence is never read as the answer to a changed plan. The fixture
    folder is relative to the trial folder, so moving both keeps it equal; values JSON cannot hold
    (TOML dates) are recorded as text."""
    task = spec["task"]
    # signs_in only tells doctor about a step: writing it later changes nothing an attempt did.
    setup, preflight = ([{k: v for k, v in cmd.items() if k != "signs_in"} for cmd in spec[key]] for key in ("setup", "preflight"))
    out = {"verify": spec["verify"], "setup": setup, "preflight": preflight,
           "teardown": spec["teardown"], **{k: task.get(k) for k in TASK_INPUT_KEYS}}
    if out.get("fixture_dir"):
        out["fixture_dir"] = os.path.relpath(out["fixture_dir"], Path(spec["path"]).parent)
    return json.loads(json.dumps(out, default=str))


def same_inputs(saved, current):
    """== for JSON values, as the Go CLI compares them: 1 equals 1.0, true does not equal 1."""
    if isinstance(saved, bool) or isinstance(current, bool):
        return isinstance(saved, bool) and isinstance(current, bool) and saved == current
    if isinstance(saved, dict) and isinstance(current, dict):
        return saved.keys() == current.keys() and all(same_inputs(v, current[k]) for k, v in saved.items())
    if isinstance(saved, list) and isinstance(current, list):
        return len(saved) == len(current) and all(map(same_inputs, saved, current))
    return saved == current


def _same_check(then, now, check):
    """A date has no JSON form of its own: the Go CLI of v1.2.3 wrote another one. A check plugin of the person's own
    could write into its definition and give the result another name, before ajx took the definition first."""
    dates = {k for k, v in check.items() if isinstance(v, (date, clock))}
    if not plugins.is_builtin("check", check["type"]):
        then = {k: v for k, v in then.items() if k in now} | {"name": now["name"]}
    return same_inputs({k: v for k, v in then.items() if k not in dates}, {k: v for k, v in now.items() if k not in dates})


def checked_otherwise(spec):
    """The attempts that were checked with other checks than the trial has now. Each keeps the full definition of
    its checks in verify.json, so this holds also where matrix-plan.json was written anew: the Python CLI of v1.2.3
    did that after a changed check."""
    found, checks, now = [], spec["verify"], task_inputs(spec)["verify"] or []
    for path in sorted(Path(spec["trial"]["output_dir"]).glob("runs/*/verify.json")):
        try:
            saved = read_json(path, {})["checks"]
            then = specmod.as_today(spec, [{**check["definition"], "name": check["name"]} for check in saved])
        except (OSError, ValueError, RecursionError, KeyError, TypeError):
            continue  # damaged, or without definitions: nothing to compare
        if len(then) != len(now) or not all(map(_same_check, then, now, checks)):
            found.append(path.parent.name)
    return found


def changed_conditions(spec, meta, out, skills=True):
    """[(what, for a person; the words with which a run refuses to go on)] of what the trial says otherwise now than when
    the attempts of its output folder were made (meta: its record), apart from the files, which inputfiles.check
    compares. A run refuses for the first; what starts nothing names them all: the two cannot disagree."""
    found, commands = [], f"the checks, commands or task inputs in {Path(spec['path']).name} (changed)"
    if "task_inputs" not in meta:
        found.append((_NO_INPUTS, "the existing attempts have no recorded task-input contract; "
                      "use a new output directory, or request only cleanup stages"))
    elif not same_inputs(specmod.as_today(spec, meta["task_inputs"]), task_inputs(spec)):
        found.append((commands, "verification, setup, preflight, teardown or task inputs changed; "
                      "use a new output directory, or request only cleanup stages to recover the original attempts"))
    if others := checked_otherwise(spec):
        found.append((commands, f"verification changed: {inputfiles.listing(others)} had other checks (see verify.json "
                      "there), so the recorded results do not answer today's checks; use a new output "
                      "directory, or request only cleanup stages to recover the original attempts"))
    if meta.get("normalized_profiles"):
        found += [(what, "matrix profiles or task changed; use a new trial output directory "
                   "or request only cleanup stages to recover the original attempts")
                  for what in _changed_profiles(specmod.as_today(spec, meta["normalized_profiles"]), specmod.today(spec, skills),
                                                meta.get("task_prompt_sha256"), Path(spec["path"]).parent)]
    if other := other_trial(out, meta, spec):
        found.append((f"the trial folder: {other!r} -> {os.path.dirname(spec['path'])!r}",
                      f"this output folder holds the attempts of another trial ({other}); give each trial its own trial.output_dir"))
    changes = contract_changes(saved_contract(out, meta, spec), cells_contract(spec))
    refusal = ("this output folder holds attempts made with other settings (" + "; ".join(changes[:6]) + "); use a new trial "
               "output directory so the attempts stay comparable, or request only cleanup stages")
    return found + [(change, refusal) for change in changes]


_NO_INPUTS = "the checks, commands and task inputs (matrix-plan.json has no record of them)"


def _changed_profiles(saved, now, prompt, base):
    """Names the task prompt and each named profile that is another one now."""
    found = []
    if (now["prompt_sha256"] or "") != (prompt or ""):
        word = "changed" if now["prompt_sha256"] else "gone, or cannot be read"
        found.append(f"the task prompt{' ' + os.path.relpath(now['prompt'], base) if now['prompt'] else ''} ({word})")
    for key in ("environments", "agent_configurations"):
        if problem := now.get(f"{key}_problem"):
            found.append(f"[{key}] (cannot be used now: {problem})")
            continue
        if key not in now:
            continue   # not asked
        then, today = inputfiles._dict(saved.get(key)), now[key]
        for name in sorted({*then, *today}):
            contract = lambda profiles: _profile_contract({"environments": {}, "agent_configurations": {}, key: {name: profiles[name]}})  # noqa: B023, E731
            word = "new" if name not in then else "gone" if name not in today else "changed" if contract(then) != contract(today) else ""
            if word:
                found.append(f"[{key}.{name}] ({word})")
    return found


def inputs_since(spec, skills=True):
    """Compares the files a check can read, and what the trial file says about checks and conditions, with
    those the recorded attempts were made with (InputCheck). A run that only cleans up asks without skills
    (specmod.today)."""
    c = inputfiles.check(spec)
    if not c.started:
        return c
    out = spec["trial"]["output_dir"]
    first, rest, files = [], [], tuple(c.changed)
    for what, _ in changed_conditions(spec, read_json(Path(out) / "matrix-plan.json", {}) or {}, out, skills):
        prompt = what.removeprefix("the task prompt ")
        if prompt != what and " (" in prompt and any(name.startswith(prompt[:prompt.rindex(" (") + 2]) for name in files):
            continue   # the comparison of the files names it
        if what == _NO_INPUTS and c.record is None:
            continue   # an older ajx: `older` says that nothing is known
        (first if what.startswith("the checks, commands") else rest).append(what)
    c.changed = [*dict.fromkeys(first), *files, *rest]
    return c


def other_trial(out, meta, spec):
    """The trial folder that uses this output folder already, when it is another one that is still there; else "".
    A trial that was moved, or copied together with its reports, is no other trial."""
    before = str(meta.get("trial_file") or "")
    # an older ajx did not record the folder, but the attempts know where they were archived
    here = (meta["output_dir"] == str(out) if meta.get("output_dir") else
            any(str(path).startswith(f"{out}{os.sep}") for _, _, state in inputfiles._attempts(out)
                for path in inputfiles._dict(state.get("archived")).values()))
    if not before or not here or not os.path.exists(before):
        return ""
    folder = os.path.dirname(before)
    return "" if specmod._same_file(folder, os.path.dirname(spec["path"])) else folder


def _record_inputs(c, spec, log):
    """Keeps what the attempts are made with for later comparisons, and says once what cannot be compared."""
    if c.started:
        if c.record is None:
            log("This output folder has no record of the files and settings its attempts were made with (an older ajx "
                "made it), so ajx cannot tell whether a file, an [env] value, the worker's command, its permissions or its "
                "sign-in changed since. The commands go on saying so; changes from now on are named.")
        elif inputfiles.unrecorded(c, spec):
            log("This output folder has no record of the permissions, the [auth] tables and the product version command its "
                "attempts were made with (an older ajx made it), so ajx cannot tell whether one of them changed since. "
                "From now on it can.")
    c.save(spec)


def product_version(spec, run, create=False):
    """(the version that product_version_cmd prints, for a record; its line with nothing hidden, for same_version alone). run runs the
    command and hides nothing. When a part of the line is a value that ajx hides, a commit say, a mark tells two versions apart: made with
    the settings' key, so that nobody can test guesses against it. `create`: make that key."""
    try:
        res = run()
    except (RuntimeError, ValueError) as exc:
        return f"unavailable ({type(exc).__name__})", ""
    line = lambda text: re.split(r"[\r\n]", text.strip())[0]  # noqa: E731
    text = res["stdout"] or res["stderr"]
    shown = line(known_values.hide_tail(text, 8000))
    end = shown.rfind(known_values.REDACTED, 0, 159 + len(known_values.REDACTED)) + len(known_values.REDACTED)
    shown = shown[:max(160, end)]   # no mark for a hidden part is cut
    if res["exit_code"] != 0 or not shown:
        return f"unavailable (exit {res['exit_code']})", ""
    if known_values.REDACTED in shown:
        shown += f" [hidden part {'-'.join(_version_mark(spec, line(text), create)) or 'unknown'}]"
    return shown, line(text)


def _version_mark(spec, line, create=False):
    """What stands for a version's line, and for the key; () without a key."""
    key = inputfiles.settings_key(Path(spec["path"]).resolve(), create)
    return (inputfiles.keyed_digest(key, f"version\0{line}")[:12], inputfiles.keyed_digest(key, "key")[:4]) if key else ()


def same_version(spec, recorded, line):
    """Is `recorded` the version whose line product_version_cmd prints today? None: a part of it is hidden, and it has no mark that can
    be compared here (an older ajx, another checkout)."""
    if known_values.REDACTED not in recorded:
        return recorded == line[:160]
    m = _HIDDEN_PART.search(recorded)
    mark = _version_mark(spec, line)
    if m and mark and m[2] == mark[1]:
        return m[1] == mark[0]
    seen = recorded[:m.start()] if m else recorded
    first, *parts = seen.split(known_values.REDACTED)
    at = len(first)
    if not line.startswith(first) or len(seen) < 160 and (not line.endswith(parts[-1]) or at + sum(map(len, parts)) > len(line)):
        return False
    for part in parts if len(seen) >= 160 else parts[:-1]:
        if (at := line.find(part, at) + len(part)) < len(part):
            return False
    return None if len(seen) >= 160 or at <= len(line) - len(parts[-1]) else False


def cleanup_only(stages):
    return bool(stages) and set(stages) <= CLEANUP_STAGES


def cells_contract(spec):
    """What every attempt in one output folder must share: cell definitions, the fixed reporter and
    the limits. New cells and repetitions may be added; changing these means a new output folder."""
    trial = spec["trial"]
    return {
        "cells": {c["id"]: {k: c.get(k) for k in inputfiles.CONTRACT_KEYS} | {"env": sorted(c.get("env") or {})}
                  | {"permission_mode": c.get("permission_mode") or None}
                  # [] takes the full approval away, where the agent has such options
                  | ({} if c.get("permission_args") or specmod.takes(spec, c, "permission_args") else {"permission_args": None})
                  | ({"mounts": "beside trial.toml"} if specmod.mounts_beside(spec, c) else {}) for c in spec["cells"]},
        "trial": {"id": trial.get("id"), "product": trial.get("product")},
        "reporter": {k: spec["reporter"].get(k) for k in ("harness", "model", "effort", "auth")},
        "limits": {k: trial.get(k) for k in ("timeout_seconds", "narrate_timeout_seconds", "max_budget_usd", "cache",
                                             "shell_startup")},
    }


def made_with(state, planned):
    """The cell that an attempt was made with. An older ajx kept only the model and a few more with the attempt; planned
    is the plan's record of the cell."""
    table = inputfiles._dict
    return table(table(state).get("cell_contract")) or {**table(planned), **table(table(table(state).get("execute")).get("requested"))}


def _planned_cell(out, cid):
    table = inputfiles._dict
    try:
        return table(table(table(read_json(Path(out) / "matrix-plan.json", {})).get("cells_contract")).get("cells")).get(cid)
    except (OSError, ValueError):
        return None


def _end_only_worker(spec, run_dir):
    """The way that needs nothing of the trial; "" when it knows of no worker of this attempt: it has ended, or an older
    ajx kept no note of it."""
    try:
        token = inputfiles._dict(read_json(run_dir / "execute.process.json", {})).get("token")
    except (OSError, ValueError):
        token = None
    if not isinstance(token, str) or not token or not worker_owner.left_files(token=token):
        return ""
    out, own = spec["trial"]["output_dir"], spec.get("_own_output_dir")
    return (" To end only its worker: `ajx run <trial> --end-left-worker" + (f" --output {shlex.quote(str(out))}" if own and own != out else "") + "`")


def as_ran(spec, cell, run_dir, state):
    """(spec, cell) for the cleanup of a recorded attempt: the cell is the one it ran with, by its own record (an older ajx:
    by the plan's). What the trial says of the cell today is only compared, also when the cell is gone. What cannot be made
    any more, a sign-in, an adapter or a plugin that is gone, stays today's. With other values no cleanup command runs
    (refuse_values), and no check (Run._changed)."""
    made = specmod.as_today(spec, made_with(state, _planned_cell(spec["trial"]["output_dir"], cell["id"])))
    if not made.get("harness") or any(not isinstance(made.get(k), (str, type(None))) for k in ("harness", "auth", "environment", "agent_configuration")):
        # nothing is on record, or a damaged one
        return spec, cell
    ran = dict(cell)
    for k in inputfiles.CONTRACT_KEYS:
        if made.get(k) is None and k.startswith("permission_"):   # these two are only there when they are written
            if k in made:
                ran.pop(k, None)
        elif k in made:
            ran[k] = made[k]
    others = [c for c in spec["cells"] if c["id"] != cell["id"]]
    name = inputfiles._dict(state.get("environment")).get("id")
    if not ran.get("environment") and not ran.get("agent_configuration") and isinstance(name, str) and name in spec["environments"]:
        ran["environment"] = name   # the plan of an older ajx has lost the cell
    for make, keys in ((specmod.auth_for, ("harness", "auth")), (specmod.runner_for, ("runner",))):
        try:
            make(spec, ran)
        except Exception as exc:  # noqa: BLE001 - a plugin that is gone, or a damaged record
            if len(others) == len(spec["cells"]):   # the cell is gone
                raise specmod.SpecError(f"{run_dir.name}: the trial file has neither its cell nor what that ran with any more ({exc.args[0] if exc.args else exc}), "
                                        f"so nothing was cleaned up. Put them back as they were, and repeat this command.{_end_only_worker(spec, run_dir)}") from None
            ran.update({k: cell.get(k) for k in keys})
    try:   # the trial's own [runner] table is not in the cell; only the docker runner finds its container
        did = inputfiles._dict(inputfiles._dict(read_json(run_dir / "environment.json", {})).get("runner"))
    except (OSError, ValueError):
        did = {}
    if did.get("type") != "docker" and (run_dir / "runner.container.json").exists():
        did = {"type": "docker"}
    if did.get("type") == "docker" and not specmod.environment_for(spec, ran) and specmod.runner_type(spec, ran) != "docker":
        ran["runner"] = did
    return {**spec, "cells": [*others, ran]}, ran


def saved_contract(out, meta, spec):
    """The recorded cells_contract, or {}. Its cells are what the attempts themselves were made with: each keeps that in
    its state (an older ajx: the model and a few more), because the plan's own record is written by every run. Without
    the cells that no attempt was made with, and without a reporter that wrote nothing: nothing depends on them."""
    saved = meta.get("cells_contract") or {}
    if not saved:
        return {}
    table, planned, cells = inputfiles._dict, inputfiles._dict(saved.get("cells")), {}
    for cid, _, state in inputfiles._attempts(out):
        own = made_with(state, planned.get(cid))
        if cid not in cells or not same_inputs(own, planned.get(cid)):
            cells[cid] = own
    if not inputfiles.reporter_used(out):
        saved = {k: v for k, v in saved.items() if k != "reporter"}
    return specmod.as_today(spec, {**saved, "cells": cells,
            # an older ajx recorded these two only, and beside the contract
            "trial": table(saved.get("trial")) or {k: meta[name] for k, name in (("id", "trial_id"), ("product", "product")) if meta.get(name)}})


def contract_changes(saved, current):
    """Readable differences that would mix configurations in one output folder (added cells are fine)."""
    out = []
    for cid, before in (saved.get("cells") or {}).items():
        after = (current.get("cells") or {}).get(cid)
        if after is None:
            continue
        if after.get("mounts") and not before.get("mounts"):
            out.append(f"cell {cid} mounts: an older ajx did not give docker the folders of ./ and ../, this one does")
        out += [f"cell {cid} {k}: {before.get(k)!r} -> {after.get(k)!r}" for k in before
                if not same_inputs(before.get(k), after.get(k))]
    for part in ("reporter", "limits", "trial"):
        before, after = saved.get(part) or {}, current.get(part) or {}
        out += [f"{part} {k}: {before.get(k)!r} -> {after.get(k)!r}" for k in before
                if not same_inputs(before.get(k), after.get(k))
                # 0, from before it was refused, was no cap too
                and not (k == "max_budget_usd" and not before.get(k) and not after.get(k))]
    return out


def recorded_versions(spec):
    """{cell id: {attempt id: {"before", "after", "outside"}}}: the product's version before the worker, after it, and
    as asked outside the attempt at that time (version_outside), of the attempts of the plan that recorded one."""
    out, cells = {}, {c["id"] for c in spec["cells"]}
    for cell, run, _ in inputfiles._attempts(spec["trial"]["output_dir"]):
        try:
            record = read_json(run / "environment.json", {}) or {}
            versions = {k: record.get(f"product_version_{k}") for k in ("before", "after", "outside")}
        except (OSError, ValueError, AttributeError):
            continue
        versions = {k: v if v and isinstance(v, str) else None for k, v in versions.items()}
        if cell in cells and versions["before"] is not None:
            out.setdefault(cell, {})[run.name] = versions
    return out


def _changed_the_machine(state):
    """Whether an attempt ran something that can install a product or build an image."""
    return bool(state.get("setup_started")) and not state.get("preflight_made") or "execute" in inputfiles._dict(state.get("stages"))


def met(spec):
    """What attempts of the folder met or may have left on the machine, also those that are out of the plan or whose run
    folder was deleted since (matrix-plan.json keeps it): "versions" of the product; "images", [name, id], in which
    workers ran; and the attempts that were cut or failed before ajx asked for them, "cut_versions" and "cut_images"; and "given" (given.marks_to_keep)."""
    out = Path(spec["trial"]["output_dir"])
    try:
        saved = inputfiles._dict(inputfiles._dict(read_json(out / "matrix-plan.json", {})).get("met"))
    except (OSError, ValueError):
        saved = {}
    versions, docker = set(inputfiles._texts(saved.get("versions"))), _docker_cells(spec)
    pairs = saved.get("images") if isinstance(saved.get("images"), list) else []
    images = {tuple(pair) for pair in pairs if isinstance(pair, list) and len(pair) == 2 and inputfiles._texts(pair) == pair}
    gone = lambda key: {r for r in inputfiles._texts(saved.get(key)) if not os.path.exists(out / "runs" / r / "state.json")}  # noqa: E731
    cut_versions, cut_images = gone("cut_versions"), gone("cut_images")
    for cid, run, state in inputfiles._attempts(out, every=True):
        found = []
        for name in ("environment.json", IMAGE_RECORD):
            try:
                found.append(inputfiles._dict(read_json(run / name, {})))
            except (OSError, ValueError):
                found.append({})
        record, image = found
        met_here = [v if v and isinstance(v, str) else None for v in (record.get(f"product_version_{k}") for k in ("before", "outside", "after"))]
        versions.update(v for v in met_here if v)
        if _changed_the_machine(state) and not met_here[2]:
            cut_versions.add(run.name)
        status = lambda stage: inputfiles._dict(inputfiles._dict(state.get("stages")).get(stage)).get("status")  # noqa: E731
        if image.get("id") and isinstance(image["id"], str):
            images.add((str(image.get("image")), image["id"]))
        elif state.get("setup_started") and not state.get("preflight_made") and (status("prepare") != "done" or cid in docker and status("execute") != "done"):
            cut_images.add(run.name)
    return {"versions": sorted(versions), "images": sorted(map(list, images)), "cut_versions": sorted(cut_versions),
            "cut_images": sorted(cut_images), "given": given.marks_to_keep(spec, out)}


@functools.lru_cache(maxsize=None)
def _tell_once(text):
    """The version command is asked once for each cell."""
    print(f"ajx: {text}", file=sys.stderr)


def version_outside(spec, cell):
    """What product_version_cmd prints for a cell outside an attempt, in a scratch copy of the starting files (the
    command may be one of them); None for a cell in a container, and when no such copy can be made (an environment
    refuses some temp folders). With its line, as product_version."""
    auth, place, profile = specmod.auth_for(spec, cell), specmod.runner_for(spec, cell), specmod.environment_for(spec, cell)
    if profile and profile.get("backend") != "local":
        return None, ""
    cmd = spec["trial"]["product_version_cmd"]
    try:
        with tempfile.TemporaryDirectory(prefix="ajx-version-", ignore_cleanup_errors=True) as tmp, docker_guard.Outside(tmp, _tell_once) as docker:
            envcheck.scratch_workspace(spec, tmp)
            ctx = (envcheck.environment_ctx if profile else envcheck.placeholder_ctx)(spec, cell, auth, place, tmp)
            ctx["docker_guard"] = docker.guard
            return product_version(
                spec, lambda: run_shell(cmd, ctx["workspace"], timeout=60, env=util.guarded(ctx, place.child_env(ctx["check_env"], payers.commands_unset(ctx))), raw=True)
                if profile else context_shell(cmd, ctx, timeout=60, raw=True))
    except (OSError, RuntimeError, ValueError, shutil.Error):
        return None, ""


NO_VERSION = "unavailable ("
_HIDDEN_PART = re.compile(r" \[hidden part (?:([0-9a-f]{12})-([0-9a-f]{4})|unknown)\]$")
REUSE = "The attempts that are in this output folder already are used as they are."


def version_line(spec):
    """What a command that starts nothing says about the product's version; "" when none is recorded."""
    versions = {v["before"] for attempts in recorded_versions(spec).values() for v in attempts.values()}
    versions = sorted(v for v in versions if not v.startswith(NO_VERSION))
    return f"Product version when these attempts ran: {inputfiles.listing(versions)}. `ajx run` compares it with today's." if versions else ""


def _raw_versions(spec):
    """A version recorded by ajx 1.2.3 or before can hold a value of a sign-in that is another one today: nothing
    here knows it then."""
    for _, run, _ in inputfiles._attempts(spec["trial"]["output_dir"]) if spec.get("auth") else ():
        try:
            record = inputfiles._dict(read_json(run / "environment.json", {}))
        except (OSError, ValueError):
            continue
        if record and "product_version_outside" not in record:
            return True
    return False


def refuse_version(spec, log):
    """Raise when product_version_cmd prints another version today than when the recorded attempts were made: they
    are no answer about today's product. What cannot be compared is said through log. A command that prints
    something new each time says nothing about the product, so it refuses nothing."""
    recorded, cmd = recorded_versions(spec), spec["trial"].get("product_version_cmd")
    if not recorded:
        return
    raw = _raw_versions(spec)
    if not cmd:
        versions = [known_values.REDACTED] if raw else sorted({v["before"] for attempts in recorded.values() for v in attempts.values()})
        log(f"ajx cannot tell whether the product is still the version of the recorded attempts ({known_values.hide(inputfiles.listing(versions))}): "
            f"product_version_cmd is gone from {Path(spec['path']).name}. {REUSE}")
        return
    marks = given.Outside(spec, log)
    known, unsure, changed = {}, {}, []   # known: environment -> version, so that equal cells ask once

    def ask(cell, again=False):
        auth = specmod.auth_for(spec, cell)
        key = json.dumps([cell.get("environment"), cell.get("agent_configuration"), specmod.worker_env(spec, cell, auth), auth.unset()],
                         default=str)
        if again or key not in known:
            known[key] = version_outside(spec, cell)
        return known[key]

    def doubt(why, run_id):
        unsure.setdefault(why, []).append(run_id)

    folder = met(spec)
    for cell in spec["cells"]:
        for rid, was in recorded.get(cell["id"], {}).items():
            before, after, outside = was["before"], was["after"], was["outside"]
            today, line = ask(cell)
            same = today is None or same_version(spec, before, line)
            today = before if today and same else today
            then, gone = known_values.hide(before), known_values.hide(after or "")   # an older ajx recorded what is hidden now
            if raw or known_values.REDACTED in (today or "") and known_values.REDACTED not in then:
                then = gone = known_values.REDACTED
            shown = given.version(marks, today, line, before, create=False)
            if today is None:
                doubt("ajx cannot ask for it outside an attempt (a container, or an environment that refuses the temp folder)", rid)
            elif before.startswith(NO_VERSION):
                doubt("it gave no version when they were made", rid)
            elif today.startswith(NO_VERSION):
                doubt(f"product_version_cmd gives no version here: {today}", rid)
            elif same is None:
                doubt("a part of it is hidden, and ajx cannot compare it (an older ajx made the attempts, this is another checkout, or .ajx-console/settings.key beside the trial file cannot be written; a job that keeps this folder has to keep that file too)", rid)
            elif outside is not None and outside != before:
                doubt("the command prints something else outside an attempt (it may read what the setup makes)", rid)
            elif today == before and after in (before, None):
                continue
            elif today == before:
                doubt(f"it was {gone!r} after the worker, and is {then!r} again", rid)
            elif outside is None:
                doubt(f"it was {then!r} then, product_version_cmd prints {shown!r} now, and what was recorded is not enough to compare them (an older ajx)", rid)
            elif today in folder["versions"] or any(same_version(spec, v, line) for v in folder["versions"]):
                doubt(f"it was {then!r} then and is {shown!r} now, and attempts in this folder met both: the trial itself may install them", rid)
            elif folder["cut_versions"] or after != before:
                doubt(f"it was {then!r} then and is {shown!r} now, and an attempt in this folder that was cut, failed or had a worker that changes it may be why", rid)
            elif ask(cell, again=True)[0] != today:
                doubt("product_version_cmd prints something new each time", rid)
            else:
                changed.append(f"{rid}: {known_values.hide(before)!r} -> {shown!r}")
    if changed:
        raise specmod.SpecError(
            f"the attempts in this output folder were made with another version of the product ({inputfiles.listing(changed)}), so "
            "they are no answer about today's, and nothing was run or checked again; use a new output directory. If "
            "product_version_cmd prints more than the version, take it out of the trial file and run again: ajx then "
            "says that it cannot compare")
    for why, runs in unsure.items():
        log(f"ajx cannot tell whether the product is still the version of {inputfiles.listing(runs)}: {why}. {REUSE}")


def refuse_today(spec, log):
    """Raise when the product or the docker runner's image is another one today than when the recorded attempts ran."""
    try:
        refuse_version(spec, log)
        refuse_image(spec, log)
    except specmod.SpecError as exc:
        owed = leftover.owed_cleanups(spec["trial"]["output_dir"])
        if not owed:
            raise
        # an old image is no reason to leave it
        raise specmod.SpecError(specmod.name_output(spec, f"{exc}. The cleanup that is still owed here works: `ajx run <trial> --runs "
                                                    f"{','.join(owed)} --stages {abandoned_stages()}`")) from None


def abandoned_stages():
    from . import abandoned   # it imports this module
    return abandoned.STOP_STAGES


def image_refused(spec):
    """A run would refuse the folder because of the docker runner's image. What a person is told to type asks it, too. It
    starts nothing."""
    try:
        refuse_image(spec, lambda line: None, wait=3)   # a Docker that is silent holds no answer up
    except specmod.SpecError:
        return True
    return False


def _docker_cells(spec):
    return {c["id"]: c for c in spec["cells"] if not specmod.environment_for(spec, c)
            and isinstance(specmod.runner_for(spec, c), DockerRunner)}


def recorded_images(spec):
    """[(cell, attempt id, {"image", "id"})] of the workers that ran in the docker runner; the id is None when it is
    not known."""
    out, cells = [], _docker_cells(spec)
    for cid, run, state in inputfiles._attempts(spec["trial"]["output_dir"]):
        if cid not in cells or "execute" not in inputfiles._dict(state.get("stages")):
            continue
        try:
            record = inputfiles._dict(read_json(run / IMAGE_RECORD, {}))
        except (OSError, ValueError):
            record = {}
        out.append((cells[cid], run.name, {k: record.get(k) if isinstance(record.get(k), str) else None for k in ("image", "id")}))
    return out


def image_line(spec):
    """What a command that starts nothing says about the docker runner's image; "" when no id is recorded."""
    images = sorted({f"{r['image']} ({r['id']})" for _, _, r in recorded_images(spec) if r["id"]})
    return f"Image when these attempts ran: {inputfiles.listing(images)}. `ajx run` compares it with today's." if images else ""


def refuse_image(spec, log, wait=10):
    """Raise when the docker runner's image name leads to another image today than when the recorded attempts ran. What
    cannot be compared is said through log."""
    known, unsure, changed, recorded = {}, {}, [], recorded_images(spec)
    folder = met(spec)
    for cell, rid, was in recorded:
        auth, image = specmod.auth_for(spec, cell), str(specmod.runner_for(spec, cell).conf["image"])
        env = child_env(specmod.worker_env(spec, cell, auth), auth.unset())
        key = json.dumps([image, specmod.worker_env(spec, cell, auth), auth.unset()], default=str)
        if not was["id"]:
            unsure.setdefault("its id was not recorded (an older ajx, or docker did not name it)", []).append(rid)
            continue
        if key not in known:
            known[key] = image_id(env, image, wait)
        today, why = known[key]
        if not today:
            unsure.setdefault(f"docker does not name it now: {' '.join(why.split())}", []).append(rid)
        elif today != was["id"] and folder["cut_images"]:
            unsure.setdefault(f"{image} was {was['id'][:19]} then and is {today[:19]} now, and an attempt in this folder that was cut or "
                              "failed after its setup began may be why", []).append(rid)
        elif today != was["id"] and [image, today] in folder["images"]:
            unsure.setdefault(f"{image} was {was['id'][:19]} then and is {today[:19]} now, and attempts in this folder ran in both: "
                              "the trial itself may build them", []).append(rid)
        elif today != was["id"]:
            changed.append(f"{rid}: {image} {was['id'][:19]} -> {today[:19]}")
    if changed:
        raise specmod.SpecError(
            f"the attempts in this output folder ran in another image ({inputfiles.listing(changed)}), so they are no answer about "
            "today's, and nothing was run or checked again; use a new output directory, or give the name back to the old image")
    for why, runs in unsure.items():
        log(f"ajx cannot tell whether the image is still the one in which {inputfiles.listing(runs)} ran: {why}. {REUSE}")


def _profile_contract(profiles):
    """Ignore volatile source identities when comparing the matrix's saved inputs."""
    return json.dumps({
        "environments": profiles["environments"],
        "agent_configurations": {
            name: agent_configuration.resume_contract(profile)
            for name, profile in profiles["agent_configurations"].items()
        },
    }, sort_keys=True)


# Git's own words when it does not read a repository, and a command that hides them. (`git diff --no-index` and
# `git clone` do not read this one.)
_GIT_REFUSED = re.compile(r"dubious ownership|fatal: .*[Pp]ermission denied|[Nn]ot a git repository|--find-renames\[")
# One git command that hides them, alone or as `test -z "$(git ...)"`.
_HIDES_ERROR = re.compile(r"""^\s*(?:!\s*|(?:test|\[)\s+-z\s+"?\$\()?git\s+(?:status|diff|log|ls-files|diff-index)\b[^|;&()]*(?:2>|&>)[^|;()]*\)?"?\s*\]?\s*\Z""",
                          re.A)
_READS_GIT = re.compile(r"(?:^|[^\w.-])git\s+(?:status|diff|log|show|ls-files|diff-index|diff-files|rev-parse|branch|describe)\b", re.A)
_OTHER_REPO = re.compile(r"safe\.directory|--no-index|\bGIT_DIR=")
_NOT_USABLE = re.compile(r"permission denied|dubious ownership|operation not permitted|EACCES", re.I)


def contract_mark(contract, key):
    """What state.json keeps of the conditions an attempt was made with. The output folder is shared and holds
    all of them but the values of the cell's `env`, so with a plain digest a short password could be guessed.
    With such values the digest is made with the key of input-files.json ("keyed <the key's own digest> <digest>
    <digest without the values>"); without a key ("names <digest without the values>") only the names count."""
    text, cell = json.dumps(contract, sort_keys=True), contract["cell"]
    if not cell.get("env"):
        return sha256_bytes(text.encode())
    names = sha256_bytes(json.dumps({**contract, "cell": {**cell, "env": sorted(cell["env"])}}, sort_keys=True).encode())
    if not key:
        return f"names {names}"
    return " ".join(("keyed", inputfiles.keyed_digest(key, "key"), inputfiles.keyed_digest(key, "contract\0" + text), names))


def contract_matches(saved, contract, key):
    """Whether an attempt was made with these conditions. When the key is another one, the values cannot be
    compared here; refuse_output refuses then, through input-files.json, when the trial file changed."""
    if not str(saved).startswith(("keyed ", "names ")):   # an older ajx
        return saved == sha256_bytes(json.dumps(contract, sort_keys=True).encode())
    then, today = saved.split(), contract_mark(contract, key).split()
    if then[-1] != today[-1]:
        return False
    return then[:2] != today[:2] or then == today


class LockedError(RuntimeError):
    pass


def never_raising(log):
    """`log`, for a caller whose output can be gone: a line that cannot be said must not end a stage or a clean-up."""
    def said(*args, **kwargs):
        try:
            log(*args, **kwargs)
        except (OSError, ValueError):  # ValueError: a closed file
            pass
    return said


class WaitsForVariable(specmod.SpecError):
    """Nothing changed since the attempt: it goes on when the variable that its sign-in names is there (Run._refuse_missing)."""


class ProcessRecoveryError(RuntimeError):
    """The attempt stays as it is: its worker is not confirmed stopped, so nothing may verify or archive it."""

    def __init__(self, run_id, reason):
        super().__init__(f"{run_id}: worker cleanup is not confirmed: {reason}; preserving the original workspace "
                         "and evidence")


def _pid_alive(pid):
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def acquire_lock(out_dir, named=None):
    """One ajx per matrix directory: a second run would mark live workers interrupted and
    archive workspaces still in use. The same steps as AcquireMatrixLock in internal/runner/lock.go:
    a kernel lock is held on .lock until release, a stale record is replaced in place, and the
    file is never removed while acquiring, so no coordinator can remove another one's lock.
    named: spec.output_name. A link on the path as written can be removed or changed during the run, and a start of
    the same trial that finds another folder there must still be refused."""
    path = Path(out_dir) / ".lock"
    names = _output_names(out_dir, named)
    if fcntl is None:
        raise LockedError(f"could not take {path}: this platform has no kernel file lock")
    for _ in range(5):
        try:
            fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o644)
        except OSError as problem:  # another user's lock, or a link: still a refusal, not a crash
            info = _lock_record(path)
            if info.get("pid"):
                raise LockedError(f"another ajx (pid {info['pid']}) is running this matrix since {info.get('at')}; "
                                  f"stop it or wait. Remove {path} only if that process is gone.") from None
            raise LockedError(f"could not take {path}: {problem}") from None
        written = False
        try:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                info = _lock_record(path)
                if info.get("pid"):
                    raise LockedError(f"another ajx (pid {info['pid']}) is running this matrix since {info.get('at')}; "
                                      f"stop it or wait. Remove {path} only if that process is gone.") from None
                raise LockedError("another ajx is running this matrix; stop it or wait") from None
            except OSError as problem:  # a file system that cannot lock
                raise LockedError(f"could not take {path}: {problem}") from None
            pinned = os.fstat(fd)
            try:
                if not os.path.samestat(pinned, os.stat(path)):
                    continue  # the holder removed the name while we waited for its file: take the new one
            except FileNotFoundError:
                continue
            if pinned.st_size > 0:
                held = _held_by(path, locked=True)
                if held:
                    raise LockedError(held)
            data = json.dumps({**_record_of_this(), "place": _place_of(path.parent)}, indent=2) + "\n"
            os.ftruncate(fd, 0)  # stale: its process is gone. A longer old record must not show through.
            written = True
            with os.fdopen(fd, "w", encoding="utf-8", closefd=False) as fh:
                fh.write(data)
            try:
                if not os.path.samestat(pinned, os.stat(path)):
                    continue  # a holder with no kernel lock (an older ajx) removed the name meanwhile
            except FileNotFoundError:
                continue
            _LOCK_FDS[str(path)] = fd
            fd = None
            note_launches(path.parent, named)
            try:
                _lock_beside(path, names)
            except LockedError:
                release_lock(path)
                raise
            start, trial = _trial_path(named)
            if start:   # one file for each folder: two runs of a trial can be at work at once
                with suppress(LockedError):
                    _lock_beside_as(path, _trial_folder(start, path.parent), trial)
            return path
        finally:
            if fd is not None:
                if written:  # not taken after all: leave no record that names this live process
                    try:
                        os.ftruncate(fd, 0)
                    except OSError:
                        pass
                os.close(fd)
    raise LockedError(f"could not take {path}; another ajx may be starting")


def note_launches(out, named=None):
    """Have each agent that this process starts for the output folder noted outside of it (worker_owner.OUTPUTS)."""
    trial = str(named or "").partition("\0")[2]
    worker_owner.OUTPUTS[str(Path(out))] = {"names": _output_names(out, named), "output": os.path.realpath(out), "trial": trial,
                                            "trial_folder": number_of(trial)}


def number_of(trial):
    """The folder of a trial file by its number on the disk, or None."""
    here = owner.folder(os.path.dirname(trial)) if trial else {}
    return {key: here[key] for key in ("dev", "ino", "born") if key in here} if here.get("ino") else None


def from_another_folder(lock, trial):
    """The run with this lock was started when another folder stood where that of the trial file stands now."""
    was = lock.get("trial_folder")
    return isinstance(was, dict) and was.get("ino") != (number_of(trial) or {}).get("ino")


_LOCK_FDS = {}  # lock path -> the open handle that carries the kernel lock


def lock_copied(path, info):
    """The lock file came along in a copy of a folder whose run went on. Its record names that run, which is
    not at work here. Another machine can see other numbers for the same folder: its lock always counts."""
    place = info.get("place")
    return isinstance(place, dict) and info.get("host") == socket.gethostname() and _copy_of(place, Path(path).parent)


# A second lock on the same output folder, kept outside of it. The .lock goes when someone removes the folder
# during a run (`git clean -fdx`, `rm -rf ajx-reports`), and a second run in the new folder would then end the first
# one's worker. /tmp, not TMPDIR: every start must look in one place. The same file as in internal/runner/lock.go.
# One file for the folder and one for the trial and its output path as written: when a link that led there is removed or
# changed, a start comes to another folder, with a free .lock.
# shortcut: per user and per /tmp, and none where /tmp cannot be written.
_BESIDE_DIR = "/tmp"


def _beside_path(name):
    return Path(_BESIDE_DIR) / f".ajx-lock-{os.geteuid()}-{sha256_bytes(os.fsencode(name))[:16]}"


def _output_names(out, named=None):
    """The names of an output folder's second lock: the folder itself and `named`. Sorted: two starts take them in one
    order, so that one of them wins."""
    return sorted({os.path.realpath(out), named or os.path.realpath(out)}, key=os.fsencode)


def beside_record(out, named=None):
    """The run that goes on although its output folder, and the .lock in it, were removed or replaced, or a link
    that led there was; "output" in it is the folder that run works in. Or None."""
    return next(filter(None, (_beside_record(_beside_path(name)) for name in _output_names(out, named))), None)


def _beside_record(path):
    fd = _open_beside(path, os.O_RDONLY)
    if fd is None:
        return None
    try:
        fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        return None  # nobody holds it: a killed run left the file
    except BlockingIOError:
        try:
            info = json.loads(os.read(fd, 1 << 16))
        except (OSError, ValueError):
            info = None
        return info if isinstance(info, dict) else None
    except OSError:
        return None
    finally:
        os.close(fd)


def _trial_path(named):
    """(how the names of the second locks of all runs of one trial file begin, that file), whatever output folder each works
    in; ("", ""): named (spec.output_name) names no trial."""
    trial = str(named or "").partition("\0")[2]
    return (f"{_beside_path(chr(0) + trial)}-", trial) if trial else ("", "")


def _trial_folder(start, out):
    return Path(start + sha256_bytes(os.fsencode(os.path.realpath(out)))[:16])


def trial_holds(out, named=None):
    """The run at work in out is one of this trial file, not of another one that names the same folder."""
    start = _trial_path(named)[0]
    return bool(start and _beside_record(_trial_folder(start, out)))


def trial_runs(out, named=None):
    """The records of the other runs of the same trial file that are at work now in another folder than out:
    trial.output_dir was changed since they began, or `ajx ci --output` named the folder."""
    start = _trial_path(named)[0]
    records = [_beside_record(path) for path in sorted(Path(_BESIDE_DIR).glob(Path(start).name + "*"))] if start else []
    return [one for one in records if one and one.get("output") and one["output"] != os.path.realpath(out)
            and (one.get("pid"), one.get("host")) != (os.getpid(), socket.gethostname())]


def trial_run_text(info):
    """Names a run of trial_runs."""
    return f"another ajx (pid {info.get('pid')}) is at work on this trial since {info.get('at')}, in {info['output']}"


def trial_run_ways(info, trial):
    """How to stop that run, and how to have a second one beside it on purpose."""
    where = f"with `kill {info.get('pid')}`" if info.get("host") == socket.gethostname() else f"on {info.get('host')}"
    base, ext = os.path.splitext(trial)
    second = next(name for n in itertools.count(2) if not os.path.lexists(name := f"{base}-{n}{ext}"))
    return (f"Stop it {where}, or wait. For a second run beside it, on purpose: "
            f"`cp {shlex.quote(trial)} {shlex.quote(second)}`, and start the copy")


def second_run(out, named=None):
    """What a start that can begin a worker hears of the other runs of its trial file: refuses when the reports of one were
    removed or moved while it works, for nothing in its folder tells of it and the start is most likely meant to take its
    place. Else the notes: that folder is whole, and two runs in two folders are allowed."""
    notes = []
    for info in trial_runs(out, named):
        held = _lock_record(Path(info["output"]) / ".lock")
        if held.get("pid") is None or (held.get("pid"), held.get("started")) != (info.get("pid"), info.get("started")):
            if info.get("pid") not in [now_["pid"] for now_ in trial_runs(out, named)]:
                continue   # it ended just now, and took its .lock with it
            raise LockedError(f"{trial_run_text(info)}. The reports in that folder were removed or moved while it ran. {trial_run_ways(info, _trial_path(named)[1])}")
        notes.append(f"NOTE {trial_run_text(info)}. This is a second run beside it")
    return notes


def _open_beside(path, flags):
    """A file that is surely this user's, or None: anybody can put something under a name in /tmp, also a pipe
    that nobody writes to."""
    try:
        fd = os.open(path, flags | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    except OSError:
        return None
    info = os.fstat(fd)
    if stat.S_ISREG(info.st_mode) and info.st_uid == os.geteuid() and info.st_nlink < 2:
        return fd
    os.close(fd)
    return None


def live_record(out, named=None):
    """The record of the ajx that runs this output folder now, or None."""
    try:
        info = lock_record(out, named=named)
    except (OSError, ValueError):  # no .lock that can be read
        info = beside_record(out, named)
    return info if not no_record(info) and _record_runs(info) else None


def no_record(info):
    """What a .lock holds is no record of a run. A full disk, a crash or a lost machine can leave the file empty or
    cut. It proves no ajx at work; the second lock is still asked."""
    return not isinstance(info, dict) or info.get("host") is None and info.get("pid") is None


def _no_record_text(path):
    return (f"{path} is no record of a run (a full disk or a crash can leave such a file), and a run is refused while it is "
            "there. Remove it if no ajx is at work in this folder")


def lock_unusable(out):
    """What to say of a .lock that can be read and is no record of a run; "": there is none. An empty one stops nobody."""
    path = Path(out) / ".lock"
    try:
        return _no_record_text(path) if path.read_bytes() and no_record(_lock_record(path)) else ""
    except OSError:
        return ""


def lock_unread(out):
    """What to say of a .lock that cannot be read; "" when it can, or there is none."""
    try:
        (Path(out) / ".lock").read_bytes()
    except FileNotFoundError:
        pass
    except OSError as problem:
        return f"The lock file cannot be read, so it is not known whether an ajx is at work here: {problem}"
    return ""


def at_work(out):
    """An ajx is at work in the output folder, or one of another machine may be."""
    return bool(beside_record(out)) or not lock_unusable(out) and bool(lock_problem(out))


def lock_record(out, read=read_json, named=None):
    """The record of the run that holds `out`: that of its .lock, or, when the folder, or a link that led to it, was
    removed or replaced under a run that goes on, that of the second lock. None: neither. A .lock that is no record
    is given as it is."""
    path = Path(out) / ".lock"
    info = read(path, None)
    if isinstance(info, dict) and lock_copied(path, info):
        info = None
    if no_record(info) or not _held_by(path):
        return beside_record(out, named) or info
    return info


def _beside_held(out, info):
    if not info:  # it ended just now, or is only looked at
        return "another ajx is running this matrix or has just ended; try again"
    return (f"another ajx (pid {info.get('pid')}) is still running this matrix{beside_why(out, info)} while it ran; "
            "stop it or wait")


def beside_why(out, info):
    """Where the run of a second lock's record works, and what happened to `out`."""
    at = info.get("output")
    if at and at != os.path.realpath(out):
        return f" in {at}: a link that led there was removed or changed"
    return ": its output folder was removed or replaced"


def _lock_beside(lock, names):
    """Take the second lock under each of the names. A caller that is refused releases what was taken."""
    _BESIDE[str(lock)] = []
    trial = next(filter(None, (name.partition("\0")[2] for name in names)), "")   # one of them names it, see spec.output_name
    for name in names:
        _lock_beside_as(lock, _beside_path(name), trial)


def _lock_beside_as(lock, path, trial=""):
    for attempt in range(10):
        fd = _open_beside(path, os.O_RDWR | os.O_CREAT)
        if fd is None:
            return
        kept = False
        try:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                if attempt < 5:
                    time.sleep(0.02)  # status or a page can be looking at it
                    continue
                raise LockedError(_beside_held(lock.parent, _beside_record(path))) from None
            if not os.path.samestat(os.fstat(fd), os.stat(path)):
                continue  # its holder removed the name when it ended
            # The record only words a refusal: the kernel lock decides.
            os.ftruncate(fd, 0)
            os.write(fd, (json.dumps({**_record_of_this(), "output": os.path.realpath(lock.parent), "trial_folder": number_of(trial)}) + "\n").encode())
            kept = True
        except FileNotFoundError:
            continue
        except OSError:  # a file system that cannot lock, a full disk
            return
        finally:
            if kept:
                _BESIDE[str(lock)].append((path, fd))
            else:
                os.close(fd)
        return


_BESIDE = {}  # lock path -> [(path, open handle)] of its second lock, one for each name


def _release_beside(lock):
    for path, fd in _BESIDE.pop(str(lock), ()):
        try:
            if os.path.samestat(os.fstat(fd), os.stat(path)):
                path.unlink()
        except OSError:
            pass
        finally:
            os.close(fd)


def _record_of_this():
    """Who holds a lock: this process, and since when it runs."""
    return {"pid": os.getpid(), "started": worker_owner.process_start(os.getpid())[0], "host": socket.gethostname(),
            "at": now()}


def _record_runs(info):
    """Whether the ajx that made this lock record still runs on this machine. The number alone does not show it."""
    return info.get("host") == socket.gethostname() and util.same_process(info)


def _held_by(path, locked=False):
    """Why the record in the lock file refuses a run; "" when it is stale.

    locked: the caller has the kernel's lock on the file. Then no ajx that takes that lock is at work here, whatever
    the record says. Only an older Python ajx takes none; its record has neither a token nor a start."""
    info = _lock_record(path)
    if no_record(info):
        return _no_record_text(path)
    if info.get("host") != socket.gethostname():
        return f"lock held by {info.get('host')} (pid {info.get('pid')}); remove {path} if stale"
    if lock_copied(path, info) or locked and ("owner_token" in info or "started" in info):
        return ""
    if _record_runs(info) and int(info["pid"]) != os.getpid():
        return (f"another ajx (pid {info['pid']}) is running this matrix since {info.get('at')}; "
                f"stop it or wait. Remove {path} only if that process is gone.")
    return ""


def lock_problem(out_dir, named=None):
    """Why a run would refuse out_dir now because another ajx is at work there; "" when it would not. It only
    reads the lock's record."""
    path = Path(out_dir) / ".lock"
    try:
        held = path.lstat().st_size and not lock_copied(path, _lock_record(path)) and _held_by(path)
        if held:
            return held
    except OSError:
        pass
    info = beside_record(out_dir, named)
    return _beside_held(out_dir, info) if info else ""


def _lock_record(path):
    """The record in .lock, or {} when it is missing, empty or not a JSON object."""
    try:
        info = read_json(path, {})
    except (OSError, ValueError):
        return {}
    return info if isinstance(info, dict) else {}


def release_lock(path):
    """Remove .lock only while the name still points at the file this process locked."""
    _release_beside(path)  # first: who finds .lock free must not be refused by this one
    worker_owner.OUTPUTS.pop(str(Path(path).parent), None)
    fd = _LOCK_FDS.pop(str(path), None)
    if fd is None:
        return
    try:
        if os.path.samestat(os.fstat(fd), os.stat(path)):
            Path(path).unlink()
    except FileNotFoundError:
        pass
    finally:
        os.close(fd)  # the kernel lock ends here, after the unlink

DEFAULT_PROBES = {"python": ["python3", "--version"], "node": ["node", "--version"],
                  "npm": ["npm", "--version"], "uv": ["uv", "--version"], "git": ["git", "--version"],
                  "docker": ["docker", "--version"]}

SENSITIVE_NAME_HINTS = ("KEY", "TOKEN", "SECRET", "PASSWORD", "AWS_", "GOOGLE_", "ANTHROPIC_",
                        "OPENAI_", "AZURE_", "GEMINI_", "CURSOR_", "COPILOT_", "GH_", "CLAUDE_CODE_USE")

JOURNEY_UNAVAILABLE = "unavailable"
JOURNEY_HEADING = re.compile(r"^# Journey\b", re.M)
_CUT_TEXT = re.compile(r"\.\.\. \[\d+ more chars\]\Z")   # base.excerpt, as a text event holds it
NARRATION_REJECTED = {
    "safety_stop": "self-narration was stopped by the model's safeguards",
    "no_journey_heading": "self-narration did not include the # Journey account",
    "empty_or_short": "self-narration empty or short",
    "cut_short": "self-narration was cut by its adapter, so its end is missing",
}


def report_calls(harness, state, run_dir, to_start):
    """How many model calls a plain start makes at most for the report of this attempt: the worker's own account, one by
    the reporter when that is no journey, and the asks. The rules are those of Run._skip, stage_narrate and stage_extract."""
    own_account = int(bool(harness.can_resume))
    if to_start:
        return own_account + 2
    status = lambda stage: ((state.get("stages") or {}).get(stage) or {}).get("status")  # noqa: E731
    if status("execute") not in ("running", "done", "interrupted"):
        return 0   # no worker ran, so there is nothing to tell
    told, calls = state.get("journey_provenance") or "", 0
    has = told not in ("", JOURNEY_UNAVAILABLE) and (Path(run_dir) / "journey.md").is_file()
    narrate = status("narrate") != "done" or told == JOURNEY_UNAVAILABLE \
        and (status("normalize") != "done" or (Path(run_dir) / "telemetry.execute.json").is_file())   # it is made again first
    if narrate:
        own = has and told.startswith("self-narrated")
        if not own:
            calls = 1 + (own_account if (state.get("execute") or {}).get("session_id") or status("execute") == "running" else 0)
        elif not state.get("archived") and not state.get("environment_cleanup"):
            calls = own_account
    if calls or has and (status("extract") != "done" or _asks_failed(run_dir)):
        calls += 1
    return calls


def _asks_failed(run_dir):
    try:
        status = str(read_json(Path(run_dir) / "asks.json", {}).get("extraction_status") or "")
    except (OSError, ValueError, AttributeError, RecursionError):
        return False
    return status.startswith(("failed", "skipped"))


def narration_rejection(text, ntel):
    """Why a self-narration cannot stand as the journey, or None. A safeguard stop can leave a refusal in
    place of the account, and an answer without the requested `# Journey` document is not one. Nor is a text
    made of text events, which hold only the beginning of a long message."""
    if (ntel.get("harness_reported") or {}).get("safety_stops"):
        return "safety_stop"
    account = journey_text(text)
    if any((m := _CUT_TEXT.search(t)) and m.start() == TEXT_EVENT_MAX and t[-100:] in account for t in
           (e.get("text") or "" for e in ntel.get("events") or [] if e.get("kind") == "text")):
        return "cut_short"
    if not JOURNEY_HEADING.search(text):
        return "no_journey_heading" if len(text) >= 200 else "empty_or_short"
    return "empty_or_short" if len(account) < 200 else None


def journey_text(text):
    """The account from its `# Journey` heading on, without any preamble before it."""
    match = JOURNEY_HEADING.search(text)
    return text[match.start():] if match else text


def _probe(argv):
    if not argv or not shutil.which(argv[0]):
        return None
    try:
        text = probe_command(argv, 20)["output"]
        return text.splitlines()[0][:160] if text else None
    except Exception:  # noqa: BLE001
        return None


def _rand():
    return secrets.token_hex(5)


def _open_directory_nofollow(path):
    """Open every component relative to its pinned parent; never resolve a symlink."""
    path = Path(path)
    if not path.is_absolute() or ".." in path.parts:
        raise RuntimeError("credential roots must be absolute owned paths without parent traversal")
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_NONBLOCK
    fd = os.open(path.anchor, flags)
    try:
        for part in path.parts[1:]:
            child = os.open(part, flags, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def _own_again(fd, act):
    """act(), once more with the folder opened to its owner when the worker had made it read-only."""
    try:
        return act()
    except PermissionError:
        os.fchmod(fd, 0o700)
        return act()


def _open_own_folder(name, flags, fd):
    try:
        return os.open(name, flags, dir_fd=fd)
    except PermissionError:  # the worker's own, closed to itself (fails for another user's)
        if not stat.S_ISDIR(os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode):
            raise
        os.chmod(name, 0o700, dir_fd=fd)
        return os.open(name, flags, dir_fd=fd)


# What the checks of ended attempts may have left while another attempt was at work, and could be using it.
_OWED_CHECK_SERVERS = []


def end_owed_check_servers():
    while _OWED_CHECK_SERVERS:
        _OWED_CHECK_SERVERS.pop()()


def _files_in(folders):
    return sum(len(names) for folder in folders for _, _, names in os.walk(folder))


def _purge_credential_tree(fd):
    """Unlink known names only inside pinned directories, including a symlink entry itself. What cannot be
    opened or removed does not keep the rest; the first such error is raised at the end. The person's own
    sign-in is never touched, whatever moved it in here."""
    if util.original_folder(os.fstat(fd)):
        return
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_NONBLOCK
    failed = None
    for name in _own_again(fd, lambda: os.listdir(fd)):
        try:
            try:
                child = _open_own_folder(name, flags, fd)
            except OSError as exc:
                if exc.errno not in (errno.ENOTDIR, errno.ELOOP, errno.ENOENT):
                    raise
                if name in CREDENTIAL_FILES and not util.originals_last_name(os.stat(name, dir_fd=fd, follow_symlinks=False)):
                    _own_again(fd, lambda: os.unlink(name, dir_fd=fd))
            else:
                try:
                    _purge_credential_tree(child)
                finally:
                    os.close(child)
        except FileNotFoundError:
            continue
        except OSError as exc:
            failed = failed or exc
    if failed:
        raise failed


def _prune_tree(fd, keep, at=""):
    """Remove all below a pinned directory but the regular files in `keep` (paths below the first one) and the folders
    that lead to them. Follows no link. What cannot be removed does not keep the rest; the first such error is raised
    at the end. The person's own sign-in, which an agent can move in here, stays and is such an error. Returns
    whether something was kept."""
    if util.original_folder(os.fstat(fd)):
        raise PermissionError(errno.EPERM, "your own sign-in lies there; move it back", at or ".")
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_NONBLOCK
    if os.fstat(fd).st_mode & 0o700 != 0o700:   # a package cache makes its folders read-only
        os.fchmod(fd, 0o700)
    kept, failed = False, None
    for name in os.listdir(fd):
        path = at + name
        try:
            info = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if stat.S_ISDIR(info.st_mode):
                if not info.st_mode & stat.S_IRUSR:
                    os.chmod(name, 0o700, dir_fd=fd)
                child = os.open(name, flags, dir_fd=fd)
                try:
                    inside = _prune_tree(child, keep, path + "/")
                finally:
                    os.close(child)
                if inside:
                    kept = True
                else:
                    os.rmdir(name, dir_fd=fd)
            elif path in keep and stat.S_ISREG(info.st_mode):
                kept = True
            elif util.originals_last_name(info):
                raise PermissionError(errno.EPERM, "your own sign-in lies there; move it back", path)
            else:
                os.unlink(name, dir_fd=fd)
        except FileNotFoundError:
            continue
        except OSError as exc:
            failed = failed or exc
    if failed:
        raise failed
    return kept


def _drop(path):
    """Remove a file or a folder the kept copy does not hold, by the rules of _prune_tree."""
    parent = os.path.dirname(path)
    mode = stat.S_IMODE(os.stat(parent).st_mode)
    if mode & 0o300 != 0o300:
        os.chmod(parent, 0o700)
    try:
        info = os.lstat(path)
        if stat.S_ISDIR(info.st_mode):
            if info.st_mode & 0o500 != 0o500:
                os.chmod(path, 0o700)
            fd = _open_directory_nofollow(path)
            try:
                _prune_tree(fd, ())
            finally:
                os.close(fd)
            os.rmdir(path)
        elif util.originals_last_name(info):
            raise PermissionError(errno.EPERM, "your own sign-in lies there; move it back", path)
        else:
            os.unlink(path)
    finally:
        if mode & 0o300 != 0o300:
            os.chmod(parent, mode)


def _reporter_folders(folder):
    """The folders ajx makes for its report calls, by its own names only."""
    return [folder / f"{stage}.reporter" for stage in ("extract", "reconstruct", "synthesize")]


def _note_reporter_renewal(spec, config):
    """Codex may have renewed the copy that a killed ajx left there."""
    try:
        auth = specmod.auth_for(spec, {"id": "reporter", "harness": spec["reporter"]["harness"],
                                       "auth": spec["reporter"].get("auth")})
    except (KeyError, specmod.SpecError):
        return
    util.note_renewal(auth, config)


def purge_left_reporter_folders(spec, scratch, log=lambda line: None):
    """Remove the private folders that a killed ajx left of the report call whose own folder is scratch."""
    if held_sign_in.hold_left_call(spec, scratch):
        return
    for left in util.ReporterFolder.left(spec, scratch):
        _note_reporter_renewal(spec, left.path)
        _purge_reporter_copy(left.path, log)
        left.remove_left()


def _purge_reporter_copy(scratch, log):
    """A link in its place is not ajx's folder: what it leads to can be the person's own sign-in."""
    if os.path.islink(scratch) or not os.path.isdir(scratch):
        return
    try:
        fd = _open_directory_nofollow(Path(scratch).parent.resolve() / Path(scratch).name)
        try:
            _purge_credential_tree(fd)
        finally:
            os.close(fd)
    except (OSError, RuntimeError) as exc:
        log(f"a copy of the sign-in may still be in {scratch}; delete it there: {exc}")


def _purge_old_synthesis_copy(spec, out, log):
    """A killed ajx can leave the reporter's sign-in copy in <out>/synthesis. `ajx report` holds no lock on the
    output folder, so of the copies in it only one older than any call may last is taken away."""
    if (out / "synthesis").is_symlink():
        return   # it leads to a person's folder; the run refuses it next
    limit = int(spec["trial"].get("narrate_timeout_seconds") or 900) + 60
    held_sign_in.tell_held_calls(out / "synthesis")
    for scratch in _reporter_folders(out / "synthesis"):
        if held_sign_in.hold_left_call(spec, scratch):
            continue
        purge_left_reporter_folders(spec, scratch, log)
        try:   # up to version 1.2.3 the copy lay in the output folder
            made = (scratch / "config").stat().st_mtime  # the copy's own time is that of the original
        except OSError:
            continue
        if time.time() - made > limit:
            _note_reporter_renewal(spec, scratch / "config")
            _purge_reporter_copy(scratch, log)


def _holds_nothing(path):
    """A socket or a named pipe is only a place where programs meet. A copy leaves it out."""
    try:
        mode = os.lstat(path).st_mode
    except OSError:
        return False
    return stat.S_ISSOCK(mode) or stat.S_ISFIFO(mode)


def _unlock_tree(root):
    """Let the caller read what is theirs in the tree and was closed to them too. Whether it changed something."""
    changed = False
    if os.path.islink(root):  # os.walk would follow it, perhaps to the person's own files
        return changed

    def unlock(path):
        nonlocal changed
        try:
            info = os.lstat(path)
            mode = info.st_mode  # a file with a second name can be the person's file elsewhere
            need = 0o700 if stat.S_ISDIR(mode) else 0o400 if stat.S_ISREG(mode) and info.st_nlink < 2 else 0
            if mode & need != need:
                os.chmod(path, stat.S_IMODE(mode) | need)
                changed = True
        except OSError:
            pass

    unlock(root)
    for folder, dirs, files in os.walk(root):  # a folder must be readable before the walk lists it
        for name in dirs + files:
            unlock(os.path.join(folder, name))
    return changed


def _move_tree(src, dst, closed=False):
    """Move src to dst, which must not exist. A rename is tried first. When that is refused (another
    filesystem, a folder that may not change its parent) the tree is copied through dst + ".partial",
    so dst only ever appears complete. True means src is still there, for the caller to remove.
    closed: a copy is closed to other users from its first file on."""
    try:
        os.rename(src, dst)
        return False
    except OSError:
        pass
    partial = f"{dst}.partial"
    _remove_own_tree(partial)
    inner = partial
    try:
        if os.path.islink(src):
            os.symlink(os.readlink(src), partial)
        elif os.path.isdir(src):
            if closed:   # copytree gives a folder the mode of src only at the end, and of an open one before
                os.mkdir(partial, 0o700)
                inner = os.path.join(partial, "copy")
            shutil.copytree(src, inner, symlinks=True, ignore=lambda folder, names: [
                name for name in names if _holds_nothing(os.path.join(folder, name))])
            if closed:
                os.chmod(inner, stat.S_IMODE(os.lstat(inner).st_mode) & 0o700)
        else:
            shutil.copy2(src, partial)
    except BaseException:
        _remove_own_tree(partial)
        raise
    try:
        _rename_own_tree(inner, dst)
        if inner != partial:
            os.rmdir(partial)
    except OSError:
        _remove_own_tree(partial)  # the original is whole; leave no stray copy
        raise
    return True


def _rename_own_tree(src, dst):
    """Rename a tree ajx itself put in the run folder. macOS refuses to rename a folder its owner
    may not write, also inside one parent, and a copy has the original's mode: rename it writable,
    then put the mode back."""
    mode = os.lstat(src).st_mode
    locked = stat.S_ISDIR(mode) and not mode & stat.S_IWUSR
    if locked:
        os.chmod(src, 0o700)
    try:
        os.rename(src, dst)
    except OSError:
        if locked:
            os.chmod(src, stat.S_IMODE(mode))
        raise
    if locked:
        try:
            os.chmod(dst, stat.S_IMODE(mode))
        except OSError:
            pass  # the tree is in place; a mode that cannot be put back is not a failed move


def _remove_own_tree(path):
    """Remove a tree ajx itself put in the run folder, read-only folders included (a copy keeps
    the modes of what it copied)."""
    if os.path.islink(path) or not os.path.isdir(path):
        if os.path.lexists(path):
            os.unlink(path)
        return
    def unlock(folder):
        try:
            os.chmod(folder, 0o700)
        except OSError:
            pass

    unlock(path)
    for folder, dirs, _files in os.walk(path):  # a folder must be readable before the walk lists it
        for name in dirs:
            if not os.path.islink(os.path.join(folder, name)):
                unlock(os.path.join(folder, name))
    shutil.rmtree(path)


# In the cache folder, the workspace of a named environment until all starting files are in it. A kill leaves it there.
_COPY_BEGUN = ".ajx-starting-files"


def _holds_files(at):
    """A folder that is not empty, or that cannot be read."""
    try:
        return os.path.isdir(at) and bool(os.listdir(at))
    except OSError:
        return True


def _tree_covers(src, old, same=False):
    """Whether every name under old is also under src as the same kind of thing (file, folder,
    link), so that putting src in old's place drops nothing: a file must also hold the same bytes and a
    link old's target. With same, src is known to be a copy of old, and a file's size and modification
    second stand for its bytes. What cannot be read is not covered."""
    try:
        was = os.lstat(old)
        if same and not os.path.lexists(src) and _holds_nothing(old):
            return True
        now_ = os.lstat(src)
        kind = stat.S_IFMT(was.st_mode)
        if stat.S_IFMT(now_.st_mode) != kind:  # a link to a file or folder holds nothing itself
            return False
        if not stat.S_ISDIR(kind):
            if stat.S_ISLNK(kind):
                return os.readlink(src) == os.readlink(old)
            if not same:
                return now_.st_size == was.st_size and stat.S_ISREG(kind) and _same_bytes(src, old)
            return now_.st_size == was.st_size and int(now_.st_mtime) == int(was.st_mtime)
        names = os.listdir(old)
    except OSError:
        return False
    return all(_tree_covers(os.path.join(src, name), os.path.join(old, name), same) for name in names)


def _same_bytes(a, b):
    with open(a, "rb") as one, open(b, "rb") as other:
        while True:
            part = one.read(1 << 16)
            if part != other.read(1 << 16):
                return False
            if not part:
                return True


def _free_name(prefix):
    """prefix plus the first number no file has yet."""
    n = 1
    while os.path.lexists(f"{prefix}{n}"):
        n += 1
    return f"{prefix}{n}"


def _archive_left_message(run_id, left, differs, unpruned=(), older_tried=False):
    """What a finished copy left behind (Go runner.archiveLeftMessage)."""
    parts = []
    if unpruned:
        parts.append(
            "ajx keeps nothing of the agent's own home and config folder but the transcript a report is made from, and could "
            f"not remove the rest: {', '.join(unpruned)}. It stays there, outside the reports, and can hold a sign-in. "
            "Take out what is yours; then remove it, or make it removable (files made by another user, such as root in a "
            f"container, need that user) and run `ajx run <trial> --runs {run_id} --stages archive`.")
    if left:
        has = (f"a complete copy is in the run folder, but the original could not be removed: {', '.join(left)}. "
               "Nothing is lost.")
        if older_tried:
            has = ("the copy in the run folder holds all that is left of the original, which could not be removed: "
                   f"{', '.join(left)}. An older ajx tried to archive it before: if it tried more than once, files may be "
                   "missing in both.")
        parts.append(
            f"{has} To finish, make the original removable (`chmod -R u+w` for "
            "read-only folders; files made by another user, such as root in a container, need that user) and run "
            f"`ajx run <trial> --runs {run_id} --stages archive`: ajx compares the original with the copy first and removes it only "
            "when the copy holds all of it. That run is always safe to repeat.")
    if differs:
        parts.append(
            "the original differs from its copy in the run folder (a name is missing in the copy, or "
            f"a file's size, time or link target is not the same), so ajx removed neither: {', '.join(differs)}"
            ". Something wrote to one of them during or after the copy, or the copy could not keep a file's time. "
            "Compare the two and keep what you need before you remove the original; ajx will not remove it while it differs.")
    return " Also: ".join(parts)


NO_VERDICT = "A check has nothing to look at, so none is recorded as failed and the attempt gets no verdict"


def broken_link(spec):
    """A link among the starting files that leads nowhere; None for none. The copy follows links, so no attempt
    can start with it."""
    fixture = spec["task"]["fixture_dir"]
    if not fixture:
        return None
    leave_out = specmod.fixture_filter(spec, os.path.join(spec["trial"]["workspace_root"], "attempt"))
    seen = set()  # linked folders, so a link that leads back ends

    def look(folder):
        real = os.path.realpath(folder)
        if real in seen:
            return None
        seen.add(real)
        try:
            names = sorted(os.listdir(folder))
        except OSError:
            return None
        for name in names:
            path = os.path.join(folder, name)
            if leave_out(folder, [name]):
                continue
            if os.path.islink(path) and not os.path.exists(path):
                return os.path.relpath(path, fixture)
            if os.path.isdir(path) and (found := look(path)):
                return found
        return None
    return look(fixture)


def environment_fixture(spec, workspace):
    """Refuse starting files that cannot go into an environment: a special file, or a link. A link to a file
    inside the starting files is fine: the copy holds that file, as it does without an environment profile."""
    fixture = spec["task"]["fixture_dir"]
    if not fixture:
        return
    leave_out, root = specmod.fixture_filter(spec, workspace), os.path.realpath(fixture)
    for folder, names, files in os.walk(fixture):
        # A link is looked at even when the copy would leave it out, as in the Go CLI.
        names[:] = [n for n in names if os.path.islink(os.path.join(folder, n)) or not leave_out(folder, [n])]
        for source in (os.path.join(folder, n) for n in sorted(names + files)):
            mode = os.lstat(source).st_mode
            if stat.S_ISREG(mode) or stat.S_ISDIR(mode):
                continue
            target = os.path.realpath(source)
            if stat.S_ISLNK(mode) and target.startswith(root + os.sep) and os.path.isfile(target):
                continue
            raise RuntimeError("environment fixtures must contain only regular files and directories; "
                               "symlinks must lead to a file among them, and special files are not copied: "
                               + os.path.relpath(source, fixture))


def _place_of(folder):
    """The place record of a folder. (realpath: before Python 3.13, resolve() raises on a link that leads to itself.)"""
    here = owner.folder(folder)
    return {"run_dir": here.pop("path"), **here}


def _copy_of(place, folder):
    """`folder` is a copy of the one that `place` was written in, not that folder."""
    return not owner.same_folder(place, folder)


def was_in(run_dir, state, made):
    """The run folder in which the first look at the project was taken, "" when it is this one: since then a folder was renamed. made: as _locate says."""
    place = state.get("place")
    place = place if isinstance(place, dict) else {}
    was = str(place.get("was") or made or place.get("run_dir") or "")   # on record without links: one can stand there now
    return was if was != os.path.realpath(run_dir) and not _ajxs_copy(run_dir) else ""


def _made_in(run_dir, state, spec=None):
    """The run folder an attempt's state was made in, for a state without a place record (an older ajx); ""
    when it does not say."""
    record = (state.get("execute") or {}).get("process_record")
    if record:
        return os.path.realpath(Path(record).parent)
    for key in ("workspace", "config_dir", "home_dir"):
        moved = (state.get("archived") or {}).get(key)
        if moved:
            return os.path.realpath(Path(moved).parent)
    # Prepared only. The plan names the trial file; an output folder inside the trial folder came along with it.
    try:
        plan = read_json(Path(run_dir).parent.parent / "matrix-plan.json", {})
    except (OSError, ValueError):
        plan = {}
    was, here = (plan if isinstance(plan, dict) else {}).get("trial_file"), Path(os.path.realpath(run_dir))
    if not state.get("paths") or not was or not spec or not here.is_relative_to(Path(spec["path"]).parent):
        return ""
    return os.path.realpath(Path(was).parent / here.relative_to(Path(spec["path"]).parent))


def _ajxs_copy(run_dir):
    """It lies where ajx keeps its own, so no person made it."""
    return bool(kept.home()) and os.path.realpath(run_dir).startswith(f"{kept.home()}/")


def _locate(run_dir, state, spec=None):
    """Compare a run folder with the one its state was made in: (that folder, "" when it is this one; whether
    this is a copy of it and not the folder itself, renamed or moved)."""
    place = state.get("place") if isinstance(state.get("place"), dict) else {}
    if _ajxs_copy(run_dir):
        return "", False
    made = place.get("run_dir") or _made_in(run_dir, state, spec)
    same = not made or os.path.realpath(made) == os.path.realpath(run_dir)
    copied = not same and state.get("place") != "here"  # a person says so: see refuse_place
    if place.get("ino"):
        copied = _copy_of(place, run_dir)
    return ("" if same and not copied else made), copied


def made_elsewhere(run_dir, state):
    """The attempt in run_dir is a copy: its worker, workspace and resources belong to another folder."""
    return _locate(run_dir, state)[1]


def copied_attempt(run_dir, state):
    """What to say of an unfinished attempt that came along in a copy (`cp -r`) of its folder; "": it was made here.
    Its records name the worker of the other folder, which may be healthy: nobody may be told to end that."""
    made, copied = _locate(run_dir, state)
    place = state.get("place")
    if not copied or not (isinstance(place, dict) and place.get("ino")):
        return ""  # an older ajx kept only the path, which does not tell a copy from a folder that was renamed
    here, where = os.path.realpath(run_dir), made
    mine = "Its worker and what its setup made belong to that folder, so there is nothing to stop or clean up here."
    next_ = "How it goes there: ajx status '" + str(Path(made).parent.parent).replace("'", "'\"'\"'") + "'"
    if not made or os.path.realpath(made) == here:
        where = "another folder that was at this path"
    if where != made or not os.path.lexists(made):
        mine = "That folder is not there now, and its worker may still run."
        next_ = ('Only if this folder took its place: set "place" to "here" in '
                 f"{os.path.join(here, 'state.json')} and ask again; status then says what is left")
    return (f"{Path(run_dir).name} is a copy: the attempt was made in {where} and was not finished when it was copied. "
            f"{mine} {next_}")


class Run(held_sign_in.Holder):
    _check_leftovers = ()  # what the checks left running (util.Leftover)
    _gone = ()             # those of _cut that docker said do not run
    _cut, _told = (), None  # the containers that commands stopped by this process may have left; those of an earlier cleanup's record
    _checks_ran = False    # checks of this attempt ran since their processes were last ended
    _told_open = False     # that others can read the workspace now: see _open_home
    _compared = False      # with the note of the last command: see _compare_workspace
    _copied_here = False   # this process copied the starting files: nobody else was in the copy
    _kept_named = False    # _keeps has said where the workspace of an earlier run stays
    _keeping = False       # the folders stay where they are in this run: see _keeps
    docker_took = 0        # seconds of compose_left.containers
    docker_silent = False  # docker gave no answer about a check
    waits, waiting = "", {}  # what a plain run must leave to the person: see first_place.use
    first_place = ""  # where the person put an archived workspace back: see first_place.use
    _wanted = STAGES  # the stages of this call
    cleaned_by_hand = False  # see run_matrix
    not_begun = False   # a stop came before the first command of the stage
    began_here = False  # this process prepared the attempt or ran its worker, so this cleanup is not one that was owed
    held_back = None  # see _protect
    _left = None  # what setup-left.json has, when this process wrote it
    guard_folder = guard_also = guard_files = docker_known = docker_ctx = docker_is = docker_from = prepared_here = docker_gap = None   # see docker_guard.py
    guard_asked, guard_told, guard_missing, guard_alone, docker_noted, note_lost, notes_off = False, False, None, "", False, False, ""
    docker_hangs = False
    cell_gone = False  # the trial file has its cell no more; it is the one on record
    _owed_inside = False  # a cleanup command that is still owed runs in the attempt's environment
    _had_room = False  # disk space was set aside; when it is gone, the disk was full
    token = ""  # the run_token that it is to get
    _unsaved = False  # state.json is older than self.state: the last write of it failed
    _changed = ""  # recovery: what changed since the attempt, so its checks cannot be asked
    _pages = staticmethod(lambda run: None)  # makes the report pages again, offline
    worker_ran = False  # by this process
    extracted = False  # this call got asks from the reporter
    retold = False  # this call wrote a journey
    _older_owes = False  # an older ajx left the mark `preflight_made` to this one
    remade = False  # this call did narrate or extract again

    ends_only = False        # go() only ends what a killed ajx left at work: see _end_cut
    _settings_key = ""   # of the marks that this process made

    def __init__(self, spec, cell, rep, log, read_only=False):
        """`read_only` checks what is recorded and writes nothing."""
        said = never_raising(log)
        self.spec, self.cell, self.rep, self.log = spec, cell, rep, lambda line: said(self._complete(line))
        self.run_id = f"{cell['id']}-r{rep}"
        self._gate = SimpleNamespace(open=True)  # see go()
        self.crowd = None  # the attempts of this call; None: this one runs outside run_matrix
        self.reports = None  # keeps the reports of this call
        self.had_output = False  # what the worker printed was there
        self._auth_cleaned = False  # the auth plugin's own cleanup was called: once per copy
        self._beside_before = None  # what lay in a closed workspace_root before this attempt; None: not known
        self._git_asked = False     # whether git leaves the run folder out is settled
        self._ignored = []          # the folders of the reports with a .gitignore of ajx
        self.out_dir = Path(spec["trial"]["output_dir"])
        self.run_dir = self.out_dir / "runs" / self.run_id
        self.state_path = self.run_dir / "state.json"
        self.process_record = self.run_dir / "execute.process.json"
        self._refuse_missing_state()
        if not read_only:
            self.run_dir.mkdir(parents=True, exist_ok=True)
        try:
            self.state = read_json(self.state_path, {"stages": {}})
        except (ValueError, RecursionError):
            self.state = None
        except OSError as exc:
            raise specmod.SpecError(f"cannot read {self.state_path}: {exc.strerror or exc}") from None
        if not isinstance(self.state, dict):
            raise specmod.SpecError(f"{self.run_id}: state.json contains no run state; preserve the evidence and use a "
                                    "new output directory")
        if self.state.get("setup_started") is False and not older.key_known(self.state, "setup_started"):
            del self.state["setup_started"]   # of a try before an older ajx prepared the attempt again: that one wrote none
            older.drop_teardown(self.state, self.run_dir)
        if older.setup_began(self.state, spec, self.run_dir):
            self.state["setup_started"] = self.state["setup_by_older"] = True
            older.drop_teardown(self.state, self.run_dir)
        elif not specmod.environment_for(spec, cell) and _older_preflight_owes(self.state, spec, self.run_dir):   # a named environment has its own way
            self.state.pop("teardown", None)   # of an earlier prepare, or one that did not end well
            self.state["stages"].pop("teardown", None)
            self.state["setup_started"] = self.state["preflight_made"] = self._older_owes = True
        older.note_cut(self.state, self.run_dir)
        marks = self.state.get("stages")
        if not isinstance(marks, dict):
            raise specmod.SpecError(f"{self.run_id}: state.json has no valid stages object; refusing to treat it as an "
                                    "unstarted attempt")
        self._settle_place()
        if read_only:   # a cleanup takes what is there
            self._refuse_bad_history(marks)
        if spec.get("_cleanup_only") and self.state.get("paths"):
            self.cell_gone = cell["id"] not in {c["id"] for c in spec["cells"]}
            spec, cell = self.spec, self.cell = as_ran(spec, cell, self.run_dir, self.state)
        self.harness = specmod.harness_for(spec, cell["harness"])
        self.auth = specmod.auth_for(spec, cell)
        self.runner = specmod.runner_for(spec, cell)
        self.environment_profile = specmod.environment_for(spec, cell)
        self.configuration_profile = specmod.agent_configuration_for(spec, cell)

        def contract_of(spec, cell):
            configuration = specmod.agent_configuration_for(spec, cell)
            return {"environment": specmod.environment_for(spec, cell),
                    "agent_configuration": agent_configuration.resume_contract(configuration),
                    "cell": cell, "prompt_sha256": spec["task"]["prompt_sha256"]}
        contract = contract_of(spec, cell)
        saved = self.state.get("environment_contract_sha256")
        key = inputfiles.settings_key(Path(spec["path"]).resolve(), not read_only) \
            if cell.get("env") and (saved or self.environment_profile) else ""
        self.contract_sha256 = contract_mark(contract, key)
        if saved:
            if saved != self.contract_sha256:
                # Upgrade old fingerprints only when every original field still matches.
                older_read = [contract_of(spec["_older"], c) for c in (spec.get("_older") or {}).get("cells", [])
                              if c["id"] == cell["id"]]
                if not any(contract_matches(saved, c, key) for c in
                           (contract, {**contract, "agent_configuration": self.configuration_profile}, *older_read)):
                    if spec.get("_cleanup_only"):
                        self._refuse_other_environment()   # it starts nothing; refuse_values asks about the values
                        return
                    raise specmod.SpecError(f"{self.run_id}: environment, agent configuration, or task changed; "
                                            "use a new trial output directory for a new comparison")
                if not read_only and not self.contract_sha256.startswith("names "):
                    self.state["environment_contract_sha256"] = self.contract_sha256
                    self.save()
        elif self.environment_profile and self.state.get("paths"):
            raise specmod.SpecError(f"{self.run_id}: cannot add environment profiles to an existing attempt; "
                                    "use a new trial output directory")

    def _refuse_other_environment(self):
        """Raise when the cleanup would work with another environment profile than the attempt ran in, because neither the plan
        nor the trial has that one."""
        made = inputfiles._dict(self.state.get("environment"))
        if not made or self.environment_profile and made.get("profile_sha256") in (self.runner._profile_hash(), self.runner._profile_hash(self.runner.older)):
            return
        name = made.get("id")
        raise specmod.SpecError(specmod.name_output(
            self.spec, f"{self.run_id} ran in the environment profile {name!r}, and that one is neither saved in {self.out_dir / 'matrix-plan.json'} nor "
            f"in {Path(self.spec['path']).name} as it was, so nothing was cleaned up. Put [environments.{name}] and the cell's line "
            f"`environment = \"{name}\"` back as they were, and repeat this command.{_end_only_worker(self.spec, self.run_dir)}"))

    def _complete(self, line):
        """A line for the person, with commands that work."""
        line = specmod.name_output(self.spec, line)
        if held := held_sign_in.note_of(self.run_dir):   # no command comes before that
            line = line.replace("`ajx run <trial>", f"(first do what {held} says) `ajx run <trial>")
        return line

    # ------------------------------------------------------------------ state

    def _refuse_missing_state(self):
        try:
            missing = not kept_reports.nothing_began(self.run_dir) and not self.state_path.exists()
        except FileNotFoundError:
            return
        except OSError as exc:
            raise specmod.SpecError(f"cannot read {self.run_dir}: {exc.strerror or exc}") from None
        if missing:
            raise specmod.SpecError(f"{self.run_id}: state.json is missing from a nonempty run directory; {specmod.no_state(self.run_dir)}")

    def _refuse_bad_history(self, marks):
        for name, mark in marks.items():
            if not isinstance(mark, dict) or mark.get("status") not in (*TERMINAL, "running"):
                raise specmod.SpecError(f"{self.run_id}: state.json has an invalid {name} stage record; preserve the "
                                        "original attempt")
        if self.state.get("execute") and "execute" not in marks or self.state.get("paths") and "prepare" not in marks:
            raise specmod.SpecError(f"{self.run_id}: state.json is missing stage history for an existing attempt; "
                                    "refusing to replay it")

    # Whose attempt this is (Go internal/runner/place.go). The state names folders, a worker and resources by full
    # paths and tokens. A copy of the trial folder (cp -r, a clone) holds the same state, but they stay with the
    # folder the attempt was made in. So the state also says which folder that is: state["place"] = {run_dir, dev,
    # ino}. A rename keeps dev and ino, a copy does not.

    def _settle_place(self):
        """Find out whose attempt this is, and let the archived paths lead into this run folder: the archive
        is always inside it. A workspace that is not kept with the reports lies elsewhere, under its own name."""
        self.project = project_files.Watch(self)
        self._look_owed = None   # the look after a [[setup]] that ended well was stopped: that look, and the number of the [[setup]]
        self.made_in, self.copied = _locate(self.run_dir, self.state, self.spec)
        if self.copied and not isinstance(self.state.get("place"), dict):
            self.state["place"] = {"run_dir": self.made_in}
        if isinstance(self.state.get("archived"), dict):
            self.state["archived"] = {key: str(self.run_dir / Path(str(path)).name) if key != "workspace"
                                      or Path(str(path)).name == key else path
                                      for key, path in self.state["archived"].items()}

    def refuse_place(self, stages):
        """Raise when these stages (none: a plain run) must not run on an attempt that was made in another
        folder, or whose folder was moved."""
        from . import left_worker   # it imports this module
        self._tied_elsewhere(stages)
        if words := left_worker.of_another(self.process_record, self.spec["path"]):   # what goes on here ends its worker first
            raise specmod.SpecError(f"nothing was run: {words}")

    def _tied_elsewhere(self, stages):
        if of := kept_reports.apart_from(self.out_dir):   # its cleanup runs commands of this trial, for a folder that has to be this one, at the path of then
            if not str(self.run_dir).startswith(f"{kept.store(of).dir}/"):
                raise specmod.SpecError(f"nothing was run: ajx made this copy of {self.run_id} in another folder than the one of `{self.spec['path']}`")
            was = (self.state["place"] if isinstance(self.state.get("place"), dict) else {}).get("run_dir")
            self.made_in = self.made_in or (was if was and was != f"{of}/runs/{self.run_id}" else "")
        if not self.made_in:
            return
        stays = bool(self.state.get("paths")) and not self.done("archive")
        environment = bool(self.state.get("environment")) \
            and (self.state.get("environment_cleanup") or {}).get("confirmed") is not True
        ended = self.status("execute") in TERMINAL
        if self.copied:
            if stays or environment or self._teardown_runs(stages) or "release" in (stages or ()):
                same = os.path.realpath(self.made_in) == os.path.realpath(self.run_dir)
                gone = "Only if that folder is gone and this one took its place"
                if not os.path.lexists(self.made_in):
                    gone = "That folder is not there now. If this is it, only renamed or moved, move it back, or"
                raise specmod.SpecError(
                    f"{self.run_id} was made {'in another folder that was at this path' if same else f'in {self.made_in}'}. "
                    "Its workspace, its worker and what its setup made belong to that folder, so nothing was run here. "
                    "Finish or clean up the attempt there; for attempts of this folder's own, set a new output_dir. "
                    f'{gone}: set "place" to "here" in {self.state_path} and run again')
        elif environment or stays and self._workspace_moved():
            advice = "Move the folder back, finish the attempt there, then move it"
            if os.path.lexists(self.made_in):
                advice = ("There is a new folder at the old path: a run that goes on while its folder is renamed finishes "
                          "there, so look there first. If it is not finished there, put this folder back in its place")
            raise specmod.SpecError(
                f"{self.run_id} was made in {self.made_in}. The folder was renamed or moved before the attempt was "
                f"finished, and what it still needs is tied to the old path, so nothing was run. {advice}")
        checks = "verify" in stages if stages else (
            ended and not self.done("verify") and (self.status("verify") != "interrupted" or not self._checks_refused()))
        files = (self.state.get("archived") or {}).get("workspace")
        if checks and files and not os.path.exists(files):
            raise specmod.SpecError(
                f"{self.run_id} was made in {self.made_in}, and the files its worker left there are not in this folder, "
                f"so its checks cannot run here. Copy them to {files}, or set a new output_dir for new attempts")

    def _teardown_runs(self, stages):
        """These stages (none: a plain run) start the [[teardown]] commands of this attempt, named or owed."""
        return ("teardown" in (stages or ())
                or (self.status("execute") in TERMINAL or "execute" not in (stages or ())) and self._adds_teardown(stages or ()) and self.status("teardown") != "interrupted"
                or self._setup_cut() and (self.state.get("teardown") or {}).get("status") != "ok"
                or not stages and bool(self.environment_profile) and self.status("prepare") == "error" and not self._skip("teardown"))   # it is never prepared again

    def _checks_run(self, stages):
        """These stages (none: a plain run) ask the checks of an attempt whose worker ended, named or before the cleanup (_in_order)."""
        return "verify" in (stages or ()) or self.status("execute") in TERMINAL and not self._skip("verify") and (
            not stages or "teardown" in stages or self._adds_teardown(stages))

    def _other_values(self):
        why = inputfiles.values_change(self.spec, self.cell, self.state.get("command_values"), self.run_dir)
        if why and self.cell_gone and not why.startswith(inputfiles.CANNOT_TELL):   # not which value it is: that of its own env went with it
            return f"its cell is gone from {Path(self.spec['path']).name}, and without it its variables are not the same"
        return why

    def _runs_now(self, stages):
        """(they run its [[teardown]], the [[verify]] checks that they ask): what these stages (none: a plain run) do with an attempt that began.
        The question about another shell and the line that names the commands before the first one are both made from it."""
        ran = self.status("execute") in TERMINAL
        if self.done("prepare") and ran and {"prepare", "execute"} & set(stages or ()):
            return False, []   # such stages pass over an attempt that ran
        cleans = (self.status("prepare") in TERMINAL or bool(self.state.get("setup_started"))) and self._teardown_runs(stages) and not (self.cleaned_by_hand or self._teardown_settled() or self._nothing_started())
        first, refusal = self._check_again()
        if not ran or refusal or not self._checks_run(stages) or cleanup_only(stages) and changed_since(self.spec):   # the cleanup goes on without them
            return cleans, []
        return cleans, first_place.still_asked(self, first)

    def _can_start(self, stages):
        """Its worker can still start with these stages. After a [[setup]] or an environment that did not end well only the cleanup is owed."""
        return self.status("execute") not in TERMINAL and (not stages or bool({"prepare", "execute"} & set(stages))) and not (
            self.status("prepare") in TERMINAL and (self._setup_cut() or bool(self.environment_profile) and not self.done("prepare")))

    def _made_nothing(self):
        """No [[setup]], no [[preflight]] and no environment of this attempt was started yet."""
        return not self.done("prepare") and not self.state.get("setup_started") and self.state.get("commands_started") is not True

    def _refuse_missing(self, stages):
        """Raise while a variable that the sign-in names for the checks and the cleanup has no value here, or one of the
        shell is not as it was when the attempt began (other_shell): they could act on something else. Nothing of the attempt changes, so the same command goes on when it is back."""
        if self.cleaned_by_hand or self._made_nothing():
            return
        cleans, due = self._runs_now(stages)
        cleans = cleans and first_place.cleans_with_command(self)
        commands = any(first_place.starts_command(self, check) for check in due)
        checks = commands or bool(other_shell.address_names(due))
        if not cleans and not checks and (not self.done("prepare") or self.status("execute") in TERMINAL or stages and "execute" not in stages):
            return
        if (cleans or checks and commands) and (missing := ", ".join(payers.commands_miss(self.auth, specmod.worker_env(self.spec, self.cell, self.auth)))):
            why = f"auth {self.auth.profile} has no value for {missing}, so the commands could act in another account. The attempt stays as it is. Set {missing} and repeat this command"
        elif cleans and other_shell.marks_lost(self) and self._other_values():
            return   # refuse_values says it: the lost key is needed for more
        else:
            goes_on = not cleans and not checks   # to the worker, and then to all of them
            due = [check for check in (self.spec["verify"] if goes_on else due if checks else ()) if other_shell.can_reach(check)]
            why = other_shell.asks(self, cleans or goes_on and bool(self.spec["teardown"]), due) or docker_guard.asks(self)
            if not why:
                return
        what = "checks and its cleanup were" if cleans and checks else "cleanup was" if cleans else "checks were" if checks else "worker was"
        again = "teardown,release,render,archive" if self.state.get("environment") else "teardown,render"
        hand = f". Or remove what it made yourself, and say so: `ajx run <trial> --runs {self.run_id} --stages {again} --cleaned-by-hand`{' (its checks are not asked then)' * checks}"
        if not cleans or self.status("execute") not in TERMINAL and self.done("prepare"):   # one whose worker can still start has nothing to confirm
            hand = ""
        raise WaitsForVariable(specmod.name_output(self.spec, f"{self.run_id}: its {what} not run: {why}{hand}"))

    def refuse_values(self, stages):
        """Raise when the cleanup's commands would get other variables than the attempt ran with: they could remove
        something else, and leave what the attempt made. The values themselves are kept nowhere: they can be secret."""
        self._refuse_missing(stages)
        if self._made_nothing():
            return   # it is prepared with today's values
        if self.cleaned_by_hand or not self.spec["teardown"] or not self._teardown_runs(stages) or self._teardown_settled():
            return
        why = self._other_values()
        put = "the values back as they were"
        if why:
            note = held_sign_in.note_of(self.run_dir)
            if why.startswith(inputfiles.CANNOT_TELL):
                put = f"{Path(self.spec['path']).name} back exactly as it was"
            elif self.cell_gone:
                put = "it back as it was"
            put = f"Put {put} when the attempt ran, and repeat this command; then change them again. Or remove"
            if why.endswith(inputfiles.OLDER_RAN):   # the old trial file would not help
                put = "Remove"
            first = f"First do what {note} says. " if note else ""
            again = "teardown,release,render,archive" if self.state.get("environment") else "teardown,render"
            raise specmod.SpecError(specmod.name_output(
                self.spec, f"{self.run_id}: its cleanup was not run: {why}, so its commands could remove something else and "
                f"leave what this attempt made. {first}{put} what it made yourself, and say so: `ajx run <trial> --runs "
                f"{self.run_id} --stages {again} --cleaned-by-hand`"))

    def _ends_all(self):
        """Note, before everything in the attempt's container is ended (a check at its time limit, a stop), that the
        checks still to come miss what the worker left."""
        if self.done("execute") and not self.done("verify") and self.state.get("container_left") is not False:
            self.state["worker_left_running"] = True
            with suppress(OSError):
                self.save()

    def _note_worker_left(self):
        """Record what the worker left running for the checks, so that a later ajx can tell whether it was ended."""
        self.state["worker_left"] = worker_owner.worker_left(self.process_record)
        if self._in_container():
            self.state["container_began"] = self.runner.began(self.ctx())
            self.state["container_left"] = self.runner.workers_left(self.ctx())

    def _began_again(self):
        began = self.state.get("container_began")
        now_began = self.runner.began(self.ctx()) if began else ""
        return bool(now_began) and now_began != began

    def _misses_world(self):
        """Note, for checks that another ajx left unasked, that what they look at is not there as the worker left it:
        ajx ended it as it gave up waiting, or the machine or the container was started again meanwhile."""
        if self.worker_ran:
            self._note_worker_left()  # what ended by itself meanwhile is no loss
            with suppress(OSError):
                self.save()
        elif self.done("execute") and not self._cleanup_began():
            if (worker_owner.lost_since(self.process_record, self.state.get("worker_left"))
                    or self._in_container() and (self._began_again()   # its /tmp is empty then, too
                                                  or self.state.get("container_left") is not False and self.runner.ended(self.ctx()))):
                self.state["worker_left_running"] = True

    def _workspace_moved(self):
        """The live workspace lay inside the folder that was renamed, so its recorded path leads nowhere, or into
        a copy that took the old name."""
        workspace = Path(self.state["paths"].get("workspace") or "/nowhere")
        was, here = Path(self.made_in), Path(os.path.realpath(self.run_dir))
        while was.name and was.name == here.name:
            was, here = was.parent, here.parent
        if workspace.is_relative_to(was) and os.path.lexists(here / workspace.relative_to(was)):
            return True
        return not workspace.exists()

    def save(self):
        self._unsaved = True
        self._ours_back()
        if not self.copied:
            self.run_dir.mkdir(parents=True, exist_ok=True)
            if not _ajxs_copy(self.run_dir):   # it can go back to its place
                was = was_in(self.run_dir, self.state, self.made_in)
                # the second look at the project is still to come, and the first was not taken here
                self.state["place"] = _place_of(self.run_dir) | ({"was": was} if was and not self.project.before and (self.run_dir / project_files.FILE).exists() else {})
        if self.reports:
            self.reports.own(self.run_id)   # before it is written over
        write_record(self.state_path, self.state)
        self._unsaved = False
        if self.reports and self.status("archive") != "done":
            self.reports.keep_output(self.run_id, True)   # before the next command: an old state would do a stage again
        if not self._git_asked:   # after the state: a folder with another file and no state is a damaged attempt
            self._git_asked = True
            util.own_folder(self.run_dir, ours=True, top=self.out_dir, siblings=True)
            self._ignored = [folder for folder in (Path(self.out_dir), self.run_dir) if util.ignore_marked(folder)]

    def _ours_back(self):
        """A command that ran can have deleted the key of the marks, and the reports: their .gitignore comes back before ajx writes anything there."""
        if self._settings_key and os.path.isfile(self.spec["path"]):
            inputfiles.settings_key(Path(self.spec["path"]).resolve(), True, self._settings_key)
        if self.reports:
            self.reports.out_of_git(self.run_id)
        for folder in self._ignored:
            if not os.path.lexists(folder / ".gitignore"):   # no second name of it, as in a home that nobody can write
                with suppress(OSError):
                    util.own_folder(folder, ours=True, siblings=True)

    def status(self, stage):
        return self.state["stages"].get(stage, {}).get("status")

    def done(self, stage):
        return self.status(stage) == "done"

    def mark(self, stage, status, **extra):
        if status == "running" and self.crowd:
            self.crowd.starts(self, stage)
        before = self.state["stages"].get(stage) or {}
        started = {"started_at": before.get("at")} if before.get("status") == "running" else {}
        self.state["stages"][stage] = {"status": status, "at": now(), **started, **extra}
        self.save()
        try:
            self.log(f"[{self.run_id}] stage {stage}: {status}")
        except OSError:
            # Diagnostic output must not turn a saved transition into a failure
            # or prevent cleanup when the output pipe has gone away.
            pass

    def _begin(self, stage):
        """Mark a stage as running (Go Run.begin)."""
        self.began_here = self.began_here or stage in ("prepare", "execute")
        try:
            if stage in project_files.COMMAND_STAGES:
                was = self.state["stages"].get(stage)
                try:
                    self.project.opens(lambda: self.mark(stage, "running"))
                except KeyboardInterrupt:   # no command ran: as if the stage had never begun
                    self.not_begun = True
                    self.state["stages"].pop(stage, None)
                    self.state["stages"].update({stage: was} if was else {})
                    with suppress(OSError):   # _last_save tries again
                        self.save()
                    self.log(f"[{self.run_id}] stopped while ajx kept a copy of your files, before any command of {stage}: the next `ajx run` begins it anew")
                    raise
            else:
                self._project_closes()
                self.mark(stage, "running")
        except OSError as exc:
            if stage == "teardown":
                self._teardown_not_run(exc)
            raise
        if stage != "execute":
            self.keep_output()
        elif self.docker_known is None:   # the ajx before this one prepared the attempt
            docker_guard.see(self)
        try:
            self._has_room()
        except RuntimeError:
            if stage in NEED_ROOM:
                raise

    def keep_output(self, begins=False):
        """What a paid call printed cannot be made again. A command that ran can have deleted it, so it comes back before a stage
        reads it, and has a second name again before the next command runs (kept_reports)."""
        if self.reports and self.status("prepare") and self.status("archive") != "done":
            self.reports.keep_output(self.run_id, begins)
            self.output_there()

    def output_there(self):
        """Notes that the worker's output is gone for good. project_files.gone_reports tells it."""
        there = os.path.lexists(self.run_dir / "execute.raw.jsonl")
        gone = self.had_output and not there and not self.reports.still_has(self.run_id, "execute.raw.jsonl")
        if gone and self.state_path.exists() or there and self.state.get("output_gone"):
            self.state.pop("output_gone", None)
            if gone:
                self.state["output_gone"] = True
            with suppress(OSError):
                self.save()
        self.had_output = there

    def _project_closes(self):
        self.project.closes(bool(self.left_running()))

    def left_running(self):
        return left_running(self.state, self.run_dir)

    def _mark_anyway(self, stage, status, **extra):
        """Mark how a stage ended. A record that cannot be written must not end what is still owed:
        _last_save tries again and says so."""
        try:
            self.mark(stage, status, **extra)
        except OSError:
            pass

    def _has_room(self):
        """Set disk space aside for the records of the clean-up."""
        self._room_in(self.run_dir)
        self._had_room = True

    def _room_in(self, folder):
        try:
            worker_owner.keep_room(folder, self._had_room)
        except OSError:
            raise RuntimeError(f"not started: the disk that holds {folder} is full. Make room there, then run the same "
                               "command again") from None

    def _last_save(self):
        """Write the state once more when an earlier write of it failed; give back the room kept for that."""
        try:
            if self._unsaved:
                self.save()
        except OSError as exc:
            self.log(f"[{self.run_id}] the end of this run is not on record: {exc}. Once it can be written again, "
                     "run the same command")
            raise
        finally:
            worker_owner.drop_room(self.run_dir)

    def _teardown_not_run(self, exc):
        """Say it aloud when the [[teardown]] commands cannot be run because nothing can be recorded: started
        anyway, a rerun would check the result after what it needs was removed."""
        if self.spec["teardown"]:
            self.log(f"[{self.run_id}] TEARDOWN WAS NOT RUN: {self.run_dir} cannot be written ({exc}). Resources the task "
                     "created may still exist. Once it can be written again, run the same command: it goes on where "
                     "this run stopped, teardown included")

    def _files_gone(self, ctx, so):
        """Raise when the worker's files are lost."""
        if self._lost(ctx["workspace"]):
            raise RuntimeError(f"the worker's files are gone: {ctx['workspace']} did not exist any more (a temporary "
                               f"folder that was emptied, a restart, or a command that removed it). {so}. For a new "
                               "attempt at the task, use a new output_dir")

    def _lost(self, workspace):
        """The worker's folder is not there, or was not once: an empty folder made in its place, for the teardown,
        does not bring the files back. A folder that comes back with something in it does (a disk that was not
        mounted), unless a teardown ran in it since."""
        try:
            filled = bool(os.listdir(workspace))
        except FileNotFoundError:
            self.state.setdefault("files_gone", "away")
        except OSError:
            pass
        else:
            if filled and self.state.get("files_gone") == "away":
                del self.state["files_gone"]
                if not (self.state.get("archived") or {}).get("workspace"):
                    self.state["stages"].pop("archive", None)  # it had nothing to keep then
        return "files_gone" in self.state

    def _swept(self, workspace):
        """The worker's folder is gone and so is its neighbour, which no worker knows of: something emptied the place
        they are in."""
        beside = (self.state.get("paths") or {}).get("cache_dir")
        return not Path(workspace).exists() and bool(beside) and not Path(beside).exists()

    def _files_left(self):
        """Name the workspace that an archive did not get to."""
        src = (self.state.get("paths") or {}).get("workspace")
        if held_sign_in.note_of(self.run_dir):
            return   # that note names it, and comes first
        if src and self.status("execute") and not self.done("archive") and Path(src).exists() and not self.state.get("files_gone") \
                and src != (self.state.get("archived") or {}).get("workspace") and not first_place.their_folder(self.state):
            self.log(f"[{self.run_id}] the worker's files are still in {src}; run the same command again to move them into "
                     "the run folder")

    def _sync_run_record(self):
        # Update derived metadata after stage/cleanup work so a failed write
        # cannot prevent teardown or archival.
        path = self.run_dir / "run.json"
        if path.exists():
            record = read_json(path)
            if not isinstance(record, dict):
                raise RuntimeError("cannot update invalid run.json")
            record["stages"] = {name: item["status"] for name, item in self.state["stages"].items()}
            # The cleanup result can change after the last render (a redo that was cut, a redo
            # without render): `ajx report` and the pages it rebuilds read it from here.
            record["teardown"] = render.teardown_record(self.state, self.spec)
            if self.state.get("project_folder"):
                record["project_folder"] = self.state["project_folder"]
            try:
                ready = render.review_status(self.run_dir, self.state) == "ready"
            except (OSError, ValueError, TypeError, AttributeError, RecursionError):   # a damaged asks.json
                ready = False
            if not ready:   # only a report that is written again makes it ready
                record["review_status"] = "incomplete"
            write_record(path, record)

    def ctx(self):
        paths = self.state.get("paths", {})
        archived = self.state.get("archived", {})
        env = specmod.worker_env(self.spec, self.cell, self.auth)
        compose_name.own(self.spec, self.cell, env, paths.get("workspace"))
        if self.state.get("run_token"):  # what the worker tags with it, a teardown finds by it
            env[envcheck.RUN_TOKEN_VAR] = self.state["run_token"]
        unset = list(self.auth.unset())
        if not self.environment_profile and self.cell.get("shell_startup") == "skip":
            quiet = self.run_dir / "no-shell-startup"
            quiet.mkdir(parents=True, exist_ok=True)
            env.update(specmod.SHELL_STARTUP_SKIP_ENV, ZDOTDIR=str(quiet))
            unset += list(specmod.SHELL_STARTUP_DROP)
        if self.spec["trial"]["cache"] == "isolated" and paths.get("cache_dir"):
            env.update({v: str(Path(paths["cache_dir"]) / v.lower()) for v in specmod.CACHE_VARS})
        workspace = self.first_place or archived.get("workspace") or paths.get("workspace") or str(self.run_dir / "workspace")
        drop = (*unset, *self.harness.strip_env)
        owncopy.own_env(self.spec, workspace, env, not self.environment_profile and self.runner.name != "docker", drop)
        config_dir = archived.get("config_dir") or paths.get("config_dir", "")
        if config_dir and hasattr(self.auth, "sign_in_source"):   # ajx's copy, which a stopped run can have left
            known_values.sign_in(os.path.join(config_dir, "auth.json"))
        ctx = {
            "spec": self.spec, "cell": self.cell, "run_dir": self.run_dir, "workspace": Path(workspace),
            "config_dir": config_dir, "cache_dir": paths.get("cache_dir", ""),
            "home_dir": archived.get("home_dir") or paths.get("home_dir", ""),
            "run_token": self.state.get("run_token", ""),
            "timeout": int(self.spec["trial"]["timeout_seconds"]),
            "narrate_timeout": int(self.spec["trial"]["narrate_timeout_seconds"]),
            "prompt_text": self.spec["task"]["prompt_text"], "state": self.state, "env": env,
            "unset_env": unset, "runner": self.runner, "auth": self.auth,
            "check_env": {**env, **envcheck.check_vars(self.spec, self.state.get("run_token", ""))},
            "environment_profile": self.environment_profile, "log": lambda text: self.log(f"[{self.run_id}] {text}"),
            "agent_configuration_profile": self.configuration_profile, "stray": self._note_stray, "pulled": self._image_pulled, "ends_all": self._ends_all,
        }
        ctx["docker_guard"] = lambda env: docker_guard.now(self, ctx)
        if not self.environment_profile:  # with the docker runner these run on the host
            owncopy.own_env(self.spec, workspace, ctx["check_env"], True, drop)
        if self.environment_profile and ctx["home_dir"] and not archived:
            declared_path = env.get("PATH")
            env.update(self.runner.environment_env(ctx))
            if declared_path is not None:
                env["PATH"] = declared_path
            ctx["check_env"] = {**env, **envcheck.check_vars(self.spec, self.state.get("run_token", ""))}
        return ctx

    def _shell_env(self, ctx):
        if self.environment_profile:
            return self.runner.child_env(ctx["check_env"], payers.commands_unset(ctx))
        return envcheck.command_env(ctx["env"], payers.commands_unset(ctx), ctx["run_token"], ctx["spec"])

    def _command(self, command, ctx, default_location="environment"):
        specmod.note_workspace(ctx["spec"], ctx["workspace"])
        given.add(self)
        res = context_shell(command["run"], ctx, timeout=command["timeout"],
                            location=command.get("location", default_location))
        self._ours_back()
        return res

    # ------------------------------------------------------------------ stages

    @docker_guard.stage
    def stage_prepare(self):
        if self.spec.get("_cleanup_only"):
            raise specmod.SpecError("saved cleanup profiles cannot prepare a new attempt; reload the trial normally")
        if not self.environment_profile and self.runner.name == "local" and not self.harness.available():
            raise RuntimeError(f"harness binary {self.harness.binary!r} not found on PATH")
        if inside := specmod.root_problem(self.spec, [(self.cell, 1)]):   # it can have come while other attempts ran
            raise specmod.SpecError(inside)
        root = Path(self.spec["trial"]["workspace_root"])
        util.agent_folders(root, [])
        if self.state.get("paths"):  # ajx was killed in an earlier prepare: its folders are about to be forgotten
            self._refuse_when_held()
            self._leave_no_sign_in()
            self._close_home()
        self._watch_sign_ins()
        if "setup_started" not in self.state:
            self.state["commands_started"] = False  # its absence marks an older ajx
        self.state.setdefault("setup_started", False)  # on record: until it is true, this attempt can be prepared again
        # Unnamed random dirs: nothing in the path reveals an evaluation, a cell, or a sibling run.
        # The two folders that a copy of the sign-in can lie in have a root of their own.
        sign_in_root = util.sign_in_root(self.spec) if envcheck.stages_sign_in(self.auth) else root
        paths = {"config_dir": str((sign_in_root / _rand()).resolve()),
                 "cache_dir": str((root / _rand()).resolve())}
        workspace = str((root / _rand()).resolve())
        if not self._lies_directly(root):
            paths = {"workspace_parent": workspace, **paths}
            workspace = os.path.join(workspace, _rand())
        paths["workspace"] = workspace
        if self.environment_profile:
            paths["home_dir"] = str((sign_in_root / _rand()).resolve())
            self.state["environment_contract_sha256"] = self.contract_sha256
        self.state["host_dir"] = str((sign_in_root / _rand()).resolve())   # made when a host command first needs it
        util.agent_folders(root, [path for key, path in paths.items() if not key.startswith("workspace")] + [self.state["host_dir"]])
        gone = (self.state.get("paths") or {}).get("workspace")
        cleaned = self.state.get("teardown") or {}
        if cleaned.get("status") == "ok" and not cleaned.get("of_earlier"):
            self.state.pop("earlier_workspaces", None)
            cleaned["of_earlier"] = True   # it does not answer for what a preflight makes from now on
        elif gone and self.spec["preflight"]:   # what that made is still the attempt's: see compose_left.left
            self.state["earlier_workspaces"] = [*(self.state.get("earlier_workspaces") or []), gone]
        if gone and _holds_files(gone) and (self.state.get("archived") or {}).get("workspace") in (None, gone) \
                and not self.copied and not self._kept_named:   # else _keeps names it
            self.log(f"[{self.run_id}] this attempt is prepared again, in a new folder. The one of the try before stays at {gone}, with "
                     "all that you changed there. It can hold secrets; keep what you need of it, then delete it")
        self.state["paths"] = paths
        self.state["cell_contract"] = cells_contract(self.spec)["cells"].get(self.cell["id"])
        self.state["command_values"] = inputfiles.command_values(self.spec, self.cell)  # see refuse_values
        self.made_in, self.copied = "", False  # a new attempt, made here
        self.state["owned_paths"] = []
        self.save()
        for key, p in paths.items():
            Path(p).mkdir(mode=0o700, parents=True, exist_ok=False)
            if key == "workspace_parent":
                self._make_workspace_parent()
            self.state["owned_paths"].append(p)
            self.save()
        # A retry after a failed prepare (say, a preflight) must not reuse the first attempt's archive:
        # ctx() prefers archived paths (this worker would land inside the report dir), and a done
        # archive stage would leave these new dirs, and any copied credentials, in workspace_root.
        self.state.pop("archived", None)
        for key in ("first_place", "first_place_mode", "workspace_left"):
            self.state.pop(key, None)
        self.first_place = ""
        self.state["root_asked"] = root_inside.starts_here(self.spec, self.environment_profile)   # nobody asks for a container
        self.state.pop("workspace_mode", None)
        self.state.pop("home_closed", None)
        for key in ("workspace_seen", "workspace_changed", "workspace_promised"):
            self.state.pop(key, None)
        self.state.pop("files_gone", None)
        self.state["stages"].pop("archive", None)
        self.state["archive_tried"] = False
        self.state.setdefault("setup_started", False)   # its absence marks an older ajx (older.setup_began)
        if given.gone(self):   # given to the [[preflight]] of a try before; its marks are made with that token
            self.state["given_before"] = {key: self.state[key] for key in ("run_token", "given", "given_before") if key in self.state}
        self.state["run_token"] = self.state["prepare_token"] = self.token or _rand()   # see older.key_known
        self.token, self.state["given"] = "", {}
        self.state["compose_project"] = os.path.basename(str(paths["workspace"])).lower()   # its absence marks an older ajx (compose_left.older)
        self._note_ports()
        self.save()
        if self.spec["task"]["fixture_dir"]:
            # ajx's own folders inside the fixture (reports, earlier workspaces) are not the person's files.
            leave_out = specmod.fixture_filter(self.spec, paths["workspace"])
            if self.environment_profile:
                environment_fixture(self.spec, paths["workspace"])
            into = paths["workspace"]
            if self.environment_profile:   # it is closed itself then, and never open before that
                into = os.path.join(paths["cache_dir"], _COPY_BEGUN)
                os.mkdir(into, 0o700)
            self._copied_here = True
            before = inputfiles.check(self.spec).started_from(self.spec)
            util.say_when_slow()(shutil.copytree)(self.spec["task"]["fixture_dir"], into, dirs_exist_ok=True, ignore=leave_out, copy_function=util.copy_file)
            self.state.pop("starting_files", None)
            if before is not None and inputfiles.check(self.spec).started_from(self.spec) == before:   # else one changed while it was copied: not known
                self.state["starting_files"] = before
            if into != paths["workspace"]:
                os.chmod(into, 0o700)
                os.rename(into, paths["workspace"])
            self.state.pop("helpers_left_out", None)
            if left := util.say_when_slow()(owncopy.own_copy)(self.spec, paths["workspace"], links=not self.environment_profile):
                self.state["helpers_left_out"] = left   # only for who wonders where they are
            self.state["fixture_in_git"] = util.in_repository(self.spec["task"]["fixture_dir"])
            self.state["link_copies"] = outside_links.link_copies(self.spec)
            if not self.environment_profile:   # else its links come later
                self._links_changed(paths["workspace"])
        fixture = self.spec["task"].get("fixture_dir") or ""
        self.state["setups"] = {"ended": 0, "of": len(self.spec["setup"])}   # see _protect
        self.state.pop("trial_files", None)
        if self.spec["setup"]:
            self._note_trial_files("before_setup", inputfiles.check(self.spec).trial_files())
        self._asks_again(paths["workspace"])
        if why := util.say_when_slow()(waysback.leads_back)(self.spec, paths["workspace"], "setup"):
            raise RuntimeError(f"{why}; no [[setup]] and no worker was started")
        ctx = self.ctx()
        problems = known_values.plugin_text(self.auth.problems())
        if problems and self.environment_profile:
            raise RuntimeError(f"environment authentication configuration is not ready: {'; '.join(problems)}")
        other_shell.record(self)
        given.add(self)
        if self.environment_profile:
            self.state["environment"], self.state["commands_started"] = self.runner.plan(ctx), True
            self.save()  # Durable ownership intent precedes any backend side effect.
            ctx = self.ctx()
            self.state["environment_report"] = self.runner.prepare(ctx)
            for tool in (self.state["environment_report"].get("inventory") or {}).get("tools") or ():
                tool.update({key: given.program_version(self, tool[key]) for key in ("stdout", "stderr") if tool.get(key)})
            owncopy.own_copy(self.spec, paths["workspace"], rest=False)
            self._links_changed(paths["workspace"])
            write_record(self.run_dir / "environment.json",
                       {"execution_environment": self.state["environment_report"],
                        "agent_configuration": self.state.get("agent_configuration")})
            self.save()
        if self.configuration_profile:
            manifest = agent_configuration.prepare(self.configuration_profile, ctx, self.harness)
            self.state["agent_configuration"] = manifest
            write_record(self.run_dir / "agent-configuration.json", manifest)
            self.save()
            ctx = self.ctx()
        self._auth_cleaned = False
        self.state.pop("sign_in_copied", None)  # unknown until it is done
        self.save()
        folders = [ctx[key] for key in ("config_dir", "home_dir") if ctx.get(key)]
        before = _files_in(folders)
        self._prepare_auth(ctx)
        self.state["sign_in_copied"] = _files_in(folders) > before
        if hasattr(self.auth, "sign_in_source") and os.path.lexists(os.path.join(paths["config_dir"], "auth.json")):
            self.state["sign_in_copy_of"] = str(self.auth.sign_in_source())
            self.state["sign_in_copy_mark"] = held_sign_in.file_mark(os.path.join(paths["config_dir"], "auth.json"))
        if self.environment_profile:
            self.runner.restore_worker_ownership(ctx)
        self.state["shell_led"] = True   # this ajx points variables into the starting files at the workspace: see _note_older_shell
        ctx["check_env"] = {**(ctx.get("check_env") or {}), check_truth.CHECK_MARK: check_truth.SETUP_MARK}
        docker_guard.stands(self, ctx, "prepare")
        if self.spec["preflight"]:  # same shell and env as verify/teardown: a run that cannot clean up never starts
            self.state["commands_started"] = True
            self.save()
            preflight = envcheck.run_preflight(self.spec["preflight"], ctx["workspace"], self._shell_env(ctx),
                                               stop_on_failure=True,
                                               executor=lambda cmd: (check_stop(), self._preflight_owes(cmd, ctx), self._command(cmd, ctx), docker_guard.after(self))[2])   # after: on record before the next one
            for rec in preflight:
                kept, rec["auth_errors"] = given.keep_back(self, rec, rec["auth_errors"])
                rec.update(stdout=kept["stdout"], stderr=kept["stderr"])
            write_record(self.run_dir / "preflight.json", preflight)
            failed = [c for c in preflight if not c["passed"]]
            if failed:
                raise RuntimeError(f"preflight {failed[0]['name']!r} failed ({envcheck.preflight_failure(failed[0])}); "
                                   "the worker was not started")
        if self.state.pop("teardown", None):
            # A teardown asked for after an earlier failed prepare does not answer for what this attempt makes now.
            self.state["stages"].pop("teardown", None)
            self.save()
        setup_results = []
        left = util.say_when_slow()(unrun_setup.Left)(str(ctx["workspace"]), fixture, self.state["run_token"], self._salt(True)[0]) if self.spec["teardown"] or any(
            unrun_setup.check_reaches(self.spec, self.cell, str(ctx["workspace"]), check) for check in self.spec["verify"]) else None
        try:
            with self._trial_commands():
                for i, cmd in enumerate(self.spec["setup"], 1):
                    check_stop()  # a parallel run was stopped: start no further command
                    if not self.state.get("setup_started") or self.state.pop("preflight_made", None):   # now it is never prepared again
                        self.state["setup_started"] = self.state["commands_started"] = True  # on disk first: a command can make something and then fail
                        self.save()
                    res = self._command(cmd, ctx)
                    if left and res["exit_code"] == 0:
                        self._look_owed = left, i   # a stop leaves the look after this [[setup]] to the cleanup, see _protect
                    docker_guard.after(self)
                    res, _ = given.keep_back(self, res, [])
                    setup_results.append({k: res[k] for k in ("cmd", "exit_code", "timed_out", "started_at",
                                                               "stopped_at", "stdout", "stderr", "location")})
                    write_record(self.run_dir / "setup.json", setup_results)
                    if res["exit_code"] != 0:
                        led = waysback.leads_back(self.spec, ctx["workspace"], "worker")   # it may have asked for what was taken out
                        raise RuntimeError(f"setup command failed: {cmd['run']!r} exit={res['exit_code']}{led and '; ' + led}")
                    if left:
                        util.say_when_slow()(left.after)()
                        self._look_owed = None
                    self.state["setups"]["ended"] = i
                    self.save()
                    if self.environment_profile and cmd["location"] == "host":
                        self.runner.restore_worker_ownership(ctx)
        finally:   # also when one fails
            places, missing = held_sign_in.watch(self.spec)
            if not missing:
                self._note_sign_ins(places)
        write_record(self.run_dir / "setup.json", setup_results)
        if left:
            self._note_left(left)
            if said := unrun_setup.own_settings_left(self.spec, self.cell, left, str(ctx["workspace"]), fixture):
                self.log(f"[{self.run_id}] WARNING {said}")
        if why := waysback.leads_back(self.spec, ctx["workspace"], "worker"):
            raise RuntimeError(f"{why}; the worker was not started")
        if self.environment_profile:
            report = self.state.get("environment_report") or {}
            actual_platform = report.get("platform") or {}
            probes = {"os": " ".join(str(actual_platform.get(key) or "")
                                     for key in ("system", "release", "machine")).strip()}
            for tool in (report.get("inventory") or {}).get("tools", []):
                if tool.get("status") == "observed":
                    probes[tool["name"]] = (tool.get("stdout") or tool.get("stderr") or "").strip()[:160]
            harness_facts = self._harness_facts(ctx)
            if not harness_facts["available"]:
                raise RuntimeError(f"harness {self.harness.binary!r} is unavailable in the selected environment")
        else:
            probes = {k: _probe(v) for k, v in DEFAULT_PROBES.items()}
            probes["os"] = f"{platform.system()} {platform.release()} {platform.machine()}"
            harness_facts = {"version_before": given.program_version(self, self.harness.version()), "available": self.harness.available()}
        specmod.note_workspace(self.spec, ctx["workspace"])   # a [[setup]] can have brought it
        checks, view = envcheck.inspect_cell(self.spec, self.cell, self.harness, self.auth, self.runner,
                                             ctx["workspace"], ctx, identities=True)
        default_identity = envcheck.default_identity_warning(checks, lambda text: given.answer(self, text))
        checks.update({key: given.identity(self, checks[key]) for key in ("task_identity", "default_aws_identity")}, auth_identity=given.answer(self, checks["auth_identity"]))
        snapshot = {
            "taken_at": now(), "probes": probes,
            "harness": {"name": self.harness.name, **harness_facts, "verified_live": self.harness.verified_live,
                        "clean_supported": self.harness.clean_supported, "can_resume": self.harness.can_resume,
                        "telemetry": self.harness.telemetry},
            "product_version_before": (version := given.version(self, *self._product_version(ctx))),
            # asked again as a later run will ask it: only the two answers outside an attempt can be compared
            "product_version_outside": given.version(self, *version_outside(self.spec, self.cell)) if version and not version.startswith(NO_VERSION) else None,
            "auth": {**self.auth.describe(), "profile": self.auth.profile, "problems": problems,
                     "identity": checks["auth_identity"],
                     **({"provider_hint": self.auth.provider_hint(view["effective"])}
                        if hasattr(self.auth, "provider_hint") else {})},
            "task_identity": checks["task_identity"],
            "default_aws_identity": checks["default_aws_identity"],
            "env_checks": envcheck.record(checks),
            "runner": self.runner.describe(),
            "worker_env_names": sorted(ctx["env"]),
            "caller_env_names": sorted(k for k in os.environ if any(h in k for h in SENSITIVE_NAME_HINTS)),
            "cache_state": "isolated empty per-run package caches" if self.spec["trial"]["cache"] == "isolated"
                           else "shared caller caches (may be warm)",
            "config": self.cell["config"],
            "execution_environment": self.state.get("environment_report"),
            "agent_configuration": self.state.get("agent_configuration"),
        }
        write_record(self.run_dir / "environment.json", snapshot)
        if problems:
            self.log(f"[{self.run_id}] auth warnings: {problems}")
        for warning in envcheck.warnings(checks, self.auth, view) + [default_identity,
                                                                     self._image_user(ctx)]:
            if warning:
                self.log(f"[{self.run_id}] env warning: {warning}")
        if checks["task_identity"] and not checks["task_identity"]["ok"]:
            self.log(f"[{self.run_id}] task identity check failed in the worker's tool shell: "
                     f"{checks['task_identity']['output']}")
        try:
            self._has_room()  # the paid worker's transcript would be lost
        except RuntimeError:
            if self.state.get("setup_started") and not self.state.get("preflight_made") or self.environment_profile:
                raise RuntimeError(f"the worker was not started: the disk that holds {self.run_dir} is full. This attempt "
                                   "cannot be prepared again: make room there, then use a new output_dir") from None
            raise

    def _image_user(self, ctx):
        """Record whether the user of the docker runner's image can work in the workspace, and give the words for it. Before
        the first pull of the image nobody can tell: then it is asked again after the pull (_image_pulled)."""
        if self.environment_profile or self.runner.name != "docker":
            return ""
        warning, beside, known = image_user.problem(self.spec, self.cell, str(ctx["workspace"]))
        self.state.pop("image_user_problem", None)
        if known:
            self.state["image_user_problem"] = beside
        return warning

    def _image_pulled(self):
        # not when it tells its journey
        if "image_user_problem" not in self.state and self.status("execute") == "running" and (warning := self._image_user(self.ctx())):
            self.log(f"[{self.run_id}] env warning: {warning}")

    def _prepare_auth(self, ctx):
        """Note the files that the auth profile puts into the attempt's folders: its own cleanup can fail."""
        self.state.pop("auth_files", None)
        self.state.pop("auth_cleanup", None)
        if not envcheck.stages_sign_in(self.auth):
            return self.auth.prepare(ctx)
        folders = {key: ctx[key] for key in ("workspace", "config_dir", "home_dir") if ctx[key]}
        before = {key: util.files_in(folder) for key, folder in folders.items()}
        try:
            self.auth.prepare(ctx)
        finally:   # one that failed half-way can have made some
            made = {key: util.files_made(folder, before[key]) for key, folder in folders.items()}
            self.state["auth_files"] = {key: names for key, names in made.items() if names}
            self.save()

    def _auth_cleanup_failed(self, exc, roots):
        """The auth plugin's own cleanup raised: ajx removes what its prepare() had made, and says so."""
        removed, stay = [], []
        for key, names in (self.state.get("auth_files") or {}).items():
            root = roots.get(key) or (self.state.get("paths") or {}).get(key)
            gone, left = util.remove_files(root, names)
            removed += [f"{key}/{name}" for name in gone]
            stay += [os.path.join(root, name) for name in left]
        self.state["auth_cleanup"] = {"status": "failed", "error": known_values.error(exc), "removed": removed, "left": stay}
        self.save()
        self.log(f"[{self.run_id}] auth cleanup failed: {known_values.message(exc)}"
                 + (f"; ajx removed what prepare() had made: {', '.join(removed)}" if removed else ""))
        return stay

    def _product_version(self, ctx):
        cmd = self.spec["trial"].get("product_version_cmd")
        if not cmd:
            return None, ""
        given.add(self)

        def ask():
            res = context_shell(cmd, ctx, timeout=60, location="environment", raw=True)
            self._ours_back()
            return res
        return product_version(self.spec, ask, create=True)

    def _harness_facts(self, ctx, refresh=False):
        manifest = self.state.get("agent_configuration")
        if manifest and not refresh:
            return {"available": True, "version_before": manifest.get("capabilities", {}).get("version"),
                    "checked_in": "agent environment during profile capability checks"}
        binary = manifest.get("capabilities", {}).get("binary") if manifest else self.harness.binary
        if not binary:
            return {"available": False, "version_before": None}
        available = context_shell(f"command -v {shlex.quote(binary)}", ctx, timeout=20, location="environment")
        version = None
        if available["exit_code"] == 0 and self.harness.version_argv:
            # The worker's own program is asked where it was found. Another one is run as it is written, outside
            # the workspace: never the worker's program with its arguments, which it could take for a task.
            argv = self.harness.version_argv
            command = (shlex.join([binary, *argv[1:]]) if argv[0] == self.harness.binary
                       else "cd / && " + shlex.join(argv))
            result = context_shell(command, ctx, timeout=20, location="environment")
            text = (result["stdout"] or result["stderr"]).strip()
            version = given.program_version(self, text.splitlines()[0][:160]) if result["exit_code"] == 0 and text else None
        return {"available": available["exit_code"] == 0, "version_before": version,
                "checked_in": "agent environment"}

    def stage_execute(self):
        self._open_home()
        ctx = self.ctx()
        try:
            self._files_gone(ctx, "The worker was not started")
        except RuntimeError:
            self.state["worker_cleanup"] = {"status": "not_started", "confirmed": True,
                                            "reason": "the workspace was gone before the worker started"}
            raise
        self._asks_again(ctx["workspace"])
        self.log(f"[{self.run_id}] executing task with {self.harness.name} model={self.cell.get('model') or 'harness default'}")
        # Record what we can before launching so a crash mid-run still leaves a findable session.
        planned = self.harness.plan(ctx) or {}
        self.worker_ran = True
        requested = {k: self.cell.get(k) for k in ("harness", "model", "effort", "config", "auth")}
        self.state["execute"] = {**planned, "requested": requested, "started_at": now(), "stopped_at": None,
                                 "stop_reason": "running", "process_record": str(self.process_record),
                                 **({"attempts_at_once": self.crowd.limit} if self.crowd else {}),  # until the task ends
                                 # tells an ajx that records a runner's container from an older one (older.worker)
                                 "runner_stop": None, "output_note": self.harness.says_in_pieces}   # its words are in util.stream_note
        self.state["own_compose_worker"] = True   # so its checks have the name too, also when an older ajx prepared the attempt
        self.state["agent_folders"] = inputfiles.agent_folders(self.spec, self.cell)
        self.state["link_copies_before"] = outside_links.differ(ctx["workspace"], self.state.get("link_copies"), time.time())
        self.save()
        given.add(self)
        problems = specmod.setting_problems(self.spec, self.cell)
        try:
            if problems:   # refuse_start let the attempt in, to clean up what it began
                raise RuntimeError("; ".join(problems))
            for name in ("runner.printed.execute.json", "execute.raw.jsonl", "execute.stderr.txt") if self.reports else ():   # a second name from the first line on: the worker can delete them
                with suppress(OSError):
                    (self.run_dir / name).touch()
                    util.wrote(self.run_dir / name, grows=True)
            self.keep_output(begins=True)
            proc = self.harness.execute({**self.ctx(), "process_record": self.process_record})
        except BaseException as exc:
            if getattr(exc, "output_lost", None):
                self.state["execute"]["output_lost"] = exc.output_lost
                self.log(f"[{self.run_id}] {envcheck.output_lost(self.state)}")
            if not worker_owner.launched(self.process_record):
                self._no_worker_started()
            if self.state["execute"].get("runner_problem"):
                self.log(f"[{self.run_id}] this attempt has no end of the worker, so its checks are not made. For a new "
                         "attempt raise repetitions, or use a new output_dir")
            raise
        finally:
            printed = util.STREAMS.get((str(raw := self.run_dir / "execute.raw.jsonl"), 0))   # not what lies there: a person can have changed it
            self.state.setdefault("pages", {})[raw.name] = [printed] if printed else kept_reports.page_sums(raw)
            if not printed:   # a plugin, or no start
                self.state["execute"].pop("output_note", None)
        stop = "timeout" if proc["timed_out"] else ("exit" if proc["exit_code"] == 0 else f"exit_{proc['exit_code']}")
        self.state["execute"] = {**self.state["execute"], **proc, "stop_reason": stop,
                                 **({"attempts_at_once": self.crowd.task_ended(self)} if self.crowd else {})}
        if proc["exit_code"] and not proc["timed_out"]:
            self.state["execute"]["error_text"] = given.worker_error(self, self.harness, None)
        if proc.get("argument_problem"):
            self.log(f"[{self.run_id}] {envcheck.worker_problem(self.state)}")
        if not worker_owner.launched(self.process_record):
            self._no_worker_started()
        if not Path(ctx["workspace"]).exists() and not self._swept(ctx["workspace"]):
            self.state["execute"]["removed_workspace"] = True  # by the worker itself: nothing of its work holds
        self._note_worker_left()
        if lost := envcheck.output_lost(self.state):
            self.log(f"[{self.run_id}] {lost}")
        self.save()

    def _no_worker_started(self):
        """The launch record is written before any process starts: without it ajx started none."""
        self.state["execute"].pop("process_record", None)
        if not self.state["execute"].get("pid"):  # a plugin can name a process of its own
            self.state["worker_cleanup"] = {"status": "not_started", "confirmed": True,
                                            "reason": "harness returned without launching a tracked process"}
        self.save()

    def _stop_check_leftovers(self):
        """End what the checks left running: a later check or a teardown command may still need it, nothing else."""
        leftovers, self._check_leftovers = self._check_leftovers, []
        try:
            for left in leftovers:
                for stray in left.stop():
                    self._note_stray(stray)
        except BaseException:  # another Ctrl-C: no more waiting, but none stays
            for left in leftovers:
                for stray in left.kill():
                    self._note_stray(stray)
            raise
        finally:
            if self._checks_ran:
                self._checks_ran = False
                self._end_check_servers()

    def _end_check_servers(self):
        """End the servers that checks left in a session of their own, and name what else of theirs still runs. While
        another attempt is at work that waits, for its checks can be using such a server."""
        ports = [port for check in self.spec["verify"] for port in self._asked_ports(check)]
        token = self.state.get("run_token")

        def end():
            if left := check_truth.end_marked(token, ports):
                self.log(f"[{self.run_id}] a [[verify]] command left programs running that ajx does not end: "
                         f"{', '.join(left)}. End them yourself if you do not need them: one that holds a port can "
                         "answer the next attempt's checks")
            for port in ports:
                check_truth.forget_servers(port)

        if check_truth.other_worker_lives(self.run_dir):
            _OWED_CHECK_SERVERS.append(end)
        else:
            end()
            end_owed_check_servers()

    def _note_stray(self, stray):
        """Keep what a stopped command left running, for the teardown's answer."""
        if not stray["pid"] and any(known["name"] == stray["name"] for known in self.state.get("still_running") or ()):
            return
        self.state.setdefault("still_running", []).append(stray)
        if not stray["pid"]:   # cut_docker.named
            self._cut = [*self._cut, stray["name"]]
            self.log(f"[{self.run_id}] a command was stopped, but this may still run: {stray['name']}. End it yourself")
            if record := self.state.get("teardown"):   # a stop that cuts the cleanup writes no other record
                record["still_running"] = [*(record.get("still_running") or ()), stray["name"]]
                if record.get("status") == "ok":   # a check that ran again after it
                    record["status"] = "failed"
            self.save()
            return
        self.log(f"[{self.run_id}] a command was stopped, but ajx could not end this process of it: {stray['name']}. "
                 "End it yourself")

    def _strays(self):
        """The names of those of them that run now; the others are forgotten. Nobody can ask about the container of a `docker
        run`, nor about a command inside a container, and a cleanup that ended well says nothing about them: only the person does
        (--cleaned-by-hand), or docker where it can tell. Of docker compose it can: what it never showed is forgotten when an
        earlier cleanup named it."""
        if self._told is None:
            before = self.state.get("teardown") or {}   # one that was cut itself has told nobody: this one does
            self._told = [name for name in before.get("still_running") or () if name not in self._cut and before.get("status") != "unfinished"]
        kept, lines = [], ""   # not asked yet
        for stray in self.state.get("still_running") or ():   # it stays there while docker is asked: a stop can come
            runs = stray["pid"] and stray_runs(stray)
            if not stray["pid"]:
                of = stray.get("of") or ""
                still_open = not of or of.startswith("exec")
                if of not in ("", "exec ", "looks"):   # docker can be asked. Only what it showed once can be gone: else it is elsewhere
                    lines = compose_left.containers(self) if lines == "" else lines
                    seen = stray.get("seen") or ""
                    there = compose_left.in_docker(self, lines, of, seen)
                    if lines is not None and seen and not there:
                        self._gone = [*self._gone, stray["name"]]
                        continue
                    if there:
                        stray["seen"] = there
                    still_open = still_open or bool(there) or lines is None
                runs = stray["name"] not in self._told or still_open
                if self.cleaned_by_hand:   # what this very call cut, the person does not know yet
                    runs = stray["name"] in self._cut
            if runs:
                kept.append(stray)
        self.state["still_running"] = kept
        if not kept:
            del self.state["still_running"]
        return [stray["name"] for stray in kept]

    def _note_trial_files(self, when, files):
        """How the files of the trial folder were at one moment, for `ajx compare`; None: not known."""
        notes = {key: value for key, value in (self.state.get("trial_files") or {}).items() if key != when}
        self.state["trial_files"] = notes if files is None else {**notes, when: files}

    def stage_verify(self):
        follows = True  # an interruption runs the teardown itself
        try:
            with self._archived_open():
                self._run_checks()
            follows = "teardown" in self._wanted
        finally:
            if not follows or self._skip("teardown"):  # what a server writes as it ends belongs to this stage
                self._stop_check_leftovers()

    def _run_checks(self):
        run_json = self.run_dir / "run.json"
        if run_json.is_file() and (read_json(self.run_dir / "verify.json", {}) or {}).get("outcome"):
            self._pages(self)  # from here on no page shows the older verdict, also when these checks are cut
        first_place.never_in_reports(self, first_place.asks_command(self, self._check_again()[0]) and first_place.saved_there(self))
        with first_place.for_checks(self), first_place.noted(self), git_checks.GitLog() as git_log:
            self._ask_checks(git_log)

    @docker_guard.stage
    def _ask_checks(self, git_log):
        self._check_leftovers = []
        ctx = {**self.ctx(), "left_running": self._check_leftovers}
        ctx["check_env"] = {**(ctx.get("check_env") or {}), check_truth.CHECK_MARK: self.state.get("run_token") or "", **git_log.env(ctx.get("check_env") or {})}
        if compose_left.older(self, ctx) and not self.state.get("own_compose_worker"):   # what the worker of an older ajx started has the other name
            ctx["check_env"].pop(compose_name.NAME, None)
        self._checks_ran = True
        docker_guard.stands(self, ctx, "verify")
        if self.environment_profile:  # the worker was there, and git would start what it left in its repository
            try:
                env = self.runner.host_env(ctx, ctx["check_env"], payers.commands_unset(ctx))
            except Exception:  # noqa: BLE001  (each check meets it again and says it)
                env = {}
            ctx["git"] = check_truth.GitRules(env, ctx["workspace"], self.spec["task"].get("fixture_dir"))
        self._misses_world()
        results = []
        started = now()
        first, refusal = self._check_again()
        if refusal:
            raise RuntimeError(refusal)
        leads_back = waysback.leads_back(self.spec, ctx["workspace"], "check")
        if self.state.get("link_copies") and self.state.get("link_copies_before") is not None and self.state.get("link_copies_note") is None and os.path.exists(ctx["workspace"]):
            # Once, before the first check: a check can change files, and the reports leave some out.
            began = util.parse_ts(self.state["execute"]["started_at"]).timestamp() if (self.state.get("execute") or {}).get("started_at") else 0
            self.state["link_copies_note"] = outside_links.note(self.state.get("link_copies_before"), outside_links.differ(ctx["workspace"], self.state["link_copies"], began))
            self.save()
        read, settled_one = inputfiles.check(self.spec).trial_files(), False
        self.state.pop("checks_wait", None)
        waits = None   # one look before the first: a check can change files
        for i, check in enumerate(self.spec["verify"]):
            settled = first and not _no_verdict(first[i])
            settled_one = settled_one or bool(settled)
            if settled and not first[i].get("left_running"):
                results.append(first[i])  # it judged the world the worker left; that is gone
                continue
            check_stop()
            before, asked, note = {}, False, ""
            changed, cleaned = self._world_changed()  # before it is asked: its own time limit can end the rest
            plugin, servers = plugins.get("check", check["type"])(), len(self._check_leftovers)
            unknown = (self.state.get("execute") or {}).get("runner_problem")  # no end of the worker: nothing to judge
            unknown = unknown or leads_back
            removed = not unknown and (self.state.get("execute") or {}).get("removed_workspace")
            if not unknown and not removed and self._needs_released(check):
                unknown = "the attempt's environment is released"
            if not unknown and not removed and unrun_setup.check_reaches(self.spec, self.cell, str(ctx["workspace"]), check):
                waits = self._checks_wait(ctx) if waits is None else waits
                if waits:
                    unknown = waits
                    self.log(f"[{self.run_id}] could not check {check['name']!r}: {waits}")
            definition = json.loads(json.dumps(check, default=str))  # as task_inputs, and before the plugin could change it
            name = definition.pop("name")
            if unknown:
                res = {"passed": False, "not_made": True, "detail": f"could not check: {unknown}"}
            elif removed:
                res = {"passed": False, "detail": "not run: the worker removed its workspace"}
            else:
                self._files_gone(ctx, NO_VERDICT)
                before, asked = self._ports(check), True
                own = own_server.before(self, check)
                git_log.read()
                try:
                    specmod.note_workspace(self.spec, ctx["workspace"])
                    given.add(self)
                    res = plugin.run(check, ctx)
                except Exception as exc:  # noqa: BLE001
                    res = {"passed": False, "detail": f"check crashed: {known_values.error(exc)}"}
                    if self.environment_profile and isinstance(exc, (environments.EnvironmentError, ValueError)):
                        res["error"] = known_values.message(exc)  # the environment did not start the command
                self._ours_back()
                res = given.found(self, check, res)
                unstarted = res.get("exit_code") is None and not res.get("timed_out")
                if not res["passed"] and (unstarted or self._swept(ctx["workspace"])):
                    self._files_gone(ctx, NO_VERDICT)  # they went before it could start, or while it ran
            if asked:
                docker_guard.after(self)
                res = dict(res)
                note = "; ".join(filter(None, (said := self._judge(check, res, before, ctx), own_server.note(self, check, res, own, said), self.state.get("link_copies_note"), self._beside_note(), git_checks.note(self, check, res, git_log.read()))))
                check_stop()
            if settled:  # asked only for the server it starts, which a later check may need
                results.append(first[i])
                continue
            if len(self._check_leftovers) > servers:
                res = {**res, "left_running": True}
            why = self._could_not_check(check, res, ctx)
            if why and not res.get("not_made"):
                res = {**res, "passed": False, "not_made": True, "detail": f"could not check: {why}"}
                self.log(f"[{self.run_id}] could not check {check['name']!r}: {why}")
            missing = shellchecks.program_missing(check, res) if asked and not res.get("not_made") else ""
            if missing:
                res = {**res, "detail": f"{res.get('detail', '')}; {missing}", "no_program": missing}
                self.log(f"[{self.run_id}] check {check['name']}: {known_values.hide_all(missing)}")
            if note and not res.get("not_made"):
                res = {**res, "detail": f"{res.get('detail', '')}; {note}", "note": note}
                self.log(f"[{self.run_id}] check {check['name']}: {note}")
            # A check that could not authenticate says nothing about the agent's work, pass or fail
            # (`! aws ... | grep -q i-` passes when aws has no credentials). stdout is often the product's
            # own output (a 401 page, CloudTrail records, lint codes): it counts only where the command sends
            # its errors there.
            errors = [] if check.get("allow_auth_errors") else envcheck.check_auth_errors(check, res)
            res.pop(SEEN, None)
            if asked and not res["passed"] and not res.get("not_made") and not errors and (keys := other_shell.keys_missing(self, ctx, check)):
                last = self.spec["teardown"] and (not self._wanted or "teardown" in self._wanted)
                way = "The cleanup comes next, so this check cannot be asked again: for a verdict make a new attempt" if last else (
                    f"{', '.join(keys)} is missing. Set it, then `ajx run <trial> --runs {self.run_id} --stages verify,render`")
                res = {**res, "not_made": True, "detail": f"could not check: {', '.join(keys)} was missing, and the attempt began with it ({res['detail']}). {way}"}
                self.log(f"[{self.run_id}] check {check['name']}: {res['detail']}")
                if not last:
                    self.state["checks_wait"] = way
            if changed and not removed and not errors and _answers_for_nothing(check, res, cleaned):
                res = {**res, "passed": False, "not_made": True, "detail":
                       "could not check: before it was asked, what the worker or its setup left had been ended or cleaned up (by ajx, or by a restart), "
                       f"so it means nothing that it {'passed' if res['passed'] else 'failed'} ({res['detail']})"}
            if asked and not res.get("not_made") and not errors and (
                    not res["passed"] and compose_left.docker_doubt(self, check, ctx)
                    or _answers_for_nothing(check, res, False) and compose_left.keeps_gone_folder(self, check, ctx)):
                res = {**res, "passed": False, "not_made": True, "detail":
                       f"could not check: it was asked after the files went into the reports, and a container can miss them there, so it means nothing that it {'passed' if res['passed'] else 'failed'} ({res['detail']})"}
            if asked:
                res, errors = given.keep_back(self, res, errors)
            results.append({"name": name, "type": check["type"], "scope": check.get("scope"), "definition": definition,
                            **known_values.hide_all(res), "name": name, "definition": definition,
                            **({"auth_errors": errors} if errors else {})})
        if not settled_one:   # else the note of those that judged first stays
            self._note_trial_files("before_checks", read)
        self._note_trial_files("after_checks", inputfiles.check(self.spec).trial_files())
        passed = sum(1 for r in results if r["passed"])
        total = len(results)
        not_made = [r["name"] for r in results if r.get("not_made")]
        # "not_run" also when no check failed and not every one could be made
        outcome = "not_run" if total == 0 or not_made and passed + len(not_made) == total else "succeeded" if passed == total else "partial" if passed else "failed"
        write_record(self.run_dir / "verify.json", {
            "window": {"start": started, "end": now()}, "passed": passed, "total": total,
            "outcome": envcheck.checked_outcome(outcome, self.state), "worker_problem": envcheck.worker_problem(self.state),
            "note": "ajx reporter verification, run after the task agent stopped; not part of the task",
            "checks_with_auth_errors": [r["name"] for r in results if r.get("auth_errors")],
            "checks_not_made": not_made,
            "check_notes": [f"{r['name']}: {r[key]}" for r in results for key in ("no_program", "note") if r.get(key)],
            "checks_without_program": [r["name"] for r in results if r.get("no_program")],
            "checks": results})

    def _asked_ports(self, check):
        """The ports of this machine that a check on it names."""
        if check["type"] == "http":
            return specmod.local_ports(resolve(check["url"]))
        if check["type"] == "shell" and check.get("location") != "environment":
            return specmod.local_ports(check["run"])
        return []

    def _ports(self, check):
        if check["type"] != "shell":
            return {}  # an http check looks while it is connected
        return {port: check_truth.server_owner(self.run_dir, None, port) for port in self._asked_ports(check)}

    def _note_ports(self):
        """Keep which servers held the checks' ports before the attempt began: before its worker, [[setup]] and [[preflight]]."""
        ports = {port for check in self.spec["verify"] for port in self._asked_ports(check)}
        self.state["ports_held_before"] = {str(port): marks for port in sorted(ports) if (marks := check_truth.server_marks(None, port))}

    def _meant(self, port):
        """A [[setup]] or [[preflight]] command looks for what answers on the port, so what is there before the worker comes is
        there on purpose."""
        return any(specmod.asks_port(command["run"], port) for command in [*self.spec["setup"], *self.spec["preflight"]])

    def _was_there(self, ip, port):
        """What to say of a server that held the port before the attempt began and still does, or "". `ip` is the address that
        a check reached; None when only the port is known, and then one old server on any address can have answered."""
        before, now_ = set((self.state.get("ports_held_before") or {}).get(str(port)) or ()), set(check_truth.server_marks(ip, port))
        if not now_ & before or ip and now_ - before:
            return ""
        return (f"port {port} was in use before this attempt began, by {check_truth.server_names(port, now_ & before)}: that program can have "
                "answered, and not what the worker made. If it is your own service, look for it in a [[preflight]] "
                f"command (`curl -s http://localhost:{port}/ || true` is enough), and ajx does not say this again")

    def _judge(self, check, res, before, ctx):
        """Look at a check's answer again; the note to it, or "". `before` is what listened on its ports when it began.
        It turns a verdict only on certain evidence, and starts no program."""
        trial = self.spec["trial"]
        # What an earlier attempt left can answer too: a container, a server of its own user.
        together = (int(trial.get("parallel") or 1) > 1 and len(self.spec["cells"]) * int(trial.get("repetitions") or 1) > 1
                    or check_truth.other_attempt_ran(self.run_dir))

        def others(port, owner):
            res["passed"] = False
            return f"port {port} belongs to the server of {owner}, so this says nothing about this attempt"

        def perhaps_others(port, owner):
            return f"the server of {owner} held port {port} while this check ran: what it saw can be that one's"

        def cannot_tell(port):
            return (f"ajx cannot tell whose server answered on port {port}, and other attempts worked on this machine "
                    "too: it can be one of theirs")

        if check["type"] == "http" and isinstance(server := res.get("server"), dict) and "sure" in server and not server["mine"]:
            if server["owner"] and server["sure"]:
                return others(server["port"], server["owner"])
            if server["owner"]:
                return perhaps_others(server["port"], server["owner"])
            if server["unknown"] and not self._meant(server["port"]):
                if note := self._was_there(server.get("address"), server["port"]):
                    return note
                if res["passed"] and together:
                    return cannot_tell(server["port"])
        after = self._ports(check) if check["type"] == "shell" else {}
        for port in after:
            was, now_ = before[port], after[port]
            if not together:  # else it can be another attempt's that came up meanwhile
                check_truth.note_servers(self.run_dir, port, was.pids, now_.pids)
            if was.mine or now_.mine:
                continue
            # A command's text does not prove what it asked, but for the plainest one.
            if was.sure and now_.sure and (was.owner, was.pids) == (now_.owner, now_.pids) and specmod.only_asks(check["run"], port):
                return others(port, was.owner)
            if owner := was.owner or now_.owner:
                return perhaps_others(port, owner)
            if (was.listening or now_.listening) and not self._meant(port):
                if note := self._was_there(specmod.port_address(check["run"], port) or None, port):
                    return note
                if res["passed"] and together:
                    return cannot_tell(port)
        run = check["run"] if check["type"] == "shell" else ""
        if run and check.get("location") != "environment" and ctx.get("git") and (note := ctx["git"].note(run, res["passed"])):
            return note
        if self.environment_profile or self.runner.name == "local" or os.geteuid() == 0:
            return ""
        owned, stderr = self._foreign_files(ctx["workspace"]), res.get("stderr") or ""
        if not owned:
            return ""
        refused, perhaps, git = False, False, os.path.join(ctx["workspace"], ".git")
        if _READS_GIT.search(run) and not _OTHER_REPO.search(run) and os.path.lexists(git):
            perhaps = bool(_GIT_REFUSED.search(stderr))
            if perhaps:
                refused = "||" not in run and not re.search(r"[;\n]", run.strip())  # else another command can have answered
            elif ">" in run and check_truth.foreign_owner(git) is not None:
                # Git refuses such a repository, unless the person's settings allow it.
                perhaps = not check_truth.git_allows_foreign(ctx["workspace"])
                refused = perhaps and bool(_HIDES_ERROR.search(run))
        if refused:
            res["passed"] = False
            return f"git refused to read the repository in the workspace, so this check saw nothing of it: {owned}"
        if perhaps:
            return f"git refuses to read the repository in the workspace, so what this check saw of it can be nothing: {owned}"
        if _NOT_USABLE.search(stderr):
            return f"the check was refused a file: {owned}"
        if not res["passed"]:
            return f"this can be a refused file and not the work: {owned}"
        return ""

    def _foreign_files(self, folder):
        """Who else owns something in folder, and the way out; "" when nobody does."""
        uid = check_truth.first_foreign(folder)
        if uid is None:
            return ""
        who = f"uid {uid}" if uid else "root"
        return (f"the worker ran as {who}, so its files belong to {who} and not to you"
                + (f"; {specmod.run_as_you()} under [runner] prevents it" if self.runner.name == "docker" else ""))

    def _take_back(self, *paths):
        """The command that lets the caller change and remove these folders."""
        quoted = [shlex.quote(str(path)) for path in paths]
        if all(check_truth.first_foreign(path) is None for path in paths):
            return "chmod -R u+rwX " + " ".join(quoted)
        if self.runner.name == "docker":  # whoever can use Docker can do this without sudo
            conf = self.cell.get("runner") or self.spec.get("runner")
            mounts = "".join(f" -v {path}:{path}" for path in quoted)
            return (f"docker run --rm --user 0 --entrypoint chown{mounts} {shlex.quote(str(conf['image']))} "
                    f"-R {os.getuid()}:{os.getgid()} {' '.join(quoted)}")
        return f"sudo chown -R {os.getuid()} {' '.join(quoted)}"

    def _cleanup_began(self):
        return bool(self.status("teardown") or self.state.get("teardown"))

    def _make_workspace_parent(self):
        """Make the folder that keeps other users of the machine out of the workspace. (There is none where
        nobody else can get to workspace_root, with an environment profile, which closes the workspace itself, and in an
        attempt of an older ajx.)"""
        parent = self.state["paths"].get("workspace_parent")
        if not parent:
            os.makedirs(os.path.dirname(self.state["paths"]["workspace"]), exist_ok=True)
            return
        root = os.path.dirname(parent)
        os.makedirs(root, exist_ok=True)
        other = closed_folder.other_user(self.spec, self.cell, self.environment_profile)[0]
        closed_folder.make(parent, *closed_folder.mode_in(root, bool(other)))

    def _close_home(self):
        """Close a workspace that stays at its first place without a closed folder around it: the folders above are closed
        now, and a person can open them later. What runs there again opens it. A folder that was put back gets the mode back
        that it had."""
        paths = self.state.get("paths") or {}
        home = paths.get("workspace")
        if not home or os.path.islink(home) or not os.path.isdir(home) or self.copied:
            return
        with suppress(OSError):
            if "first_place_mode" in self.state:
                os.chmod(home, self.state["first_place_mode"])
                del self.state["first_place_mode"]
                self.save()
                return
            if self.environment_profile or paths.get("workspace_parent") or not self.status("prepare") or self._live_root("workspace") != home or util.worker_may_run(self.state):
                return
            now_open = stat.S_IMODE(os.stat(home).st_mode)
            mode, group = closed_folder.mode_in(os.path.dirname(home), False)
            if self.state.get("home_closed") == now_open & 0o777:
                return
            self.state.pop("home_closed", None)
            self.state["workspace_mode"] = now_open
            too_open, mode = now_open & 0o077 & ~mode, mode & now_open
            if too_open:
                self.state["home_closed"] = mode
            with suppress(OSError):   # no room: it is closed all the same
                self.save()   # first: a cut in between must not lose it
            if not too_open:
                return
            try:
                closed_folder.make(home, mode, group)
                self.state["home_closed"] = os.lstat(home).st_mode & 0o777   # less than asked for with a group that the caller is not in
            except OSError:
                del self.state["home_closed"]
                self.log(f"[{self.run_id}] {home} belongs to another user, so ajx cannot close it: who can get to the folder above it can read it. "
                         f"To close it: `{self._take_back(home)}`, then `chmod 700 {shlex.quote(home)}`")
            self.save()

    def _links_changed(self, workspace):
        """Say which links could not stay as they are in the copy."""
        self.state["changed_by_the_copy"] = changed = git_checks.changed_by_the_copy(self.spec, workspace)
        if changed:
            self.log(f"[{self.run_id}] WARNING {git_checks.changed_says(changed)}")

    def _lies_directly(self, root):
        """This attempt's workspace is made in root itself. What a worker makes beside its workspace (`git worktree add
        ../feature`) must not meet another attempt: that one could pass by it, or fail. So each workspace lies in a folder of
        its own, but where the person keeps files in a workspace_root that nobody else can enter: `../x` leads to these.
        There attempts do share that folder: closed_folder.deeper says so before the start, and a check carries a note when
        something lies there that another attempt can have left. (Go: internal/runner/beside.go.)"""
        self._beside_before = None
        self.state.pop("met_beside", None)
        if self.environment_profile:
            return True   # it closes the workspace itself
        if closed_folder.admits(root)[1] or closed_folder.temporary(root):
            return False
        left = set()   # what came there while attempts ran
        for path in self.run_dir.parent.glob("*/state.json"):
            try:
                state = read_json(path)
            except (OSError, ValueError, RecursionError):
                continue
            left.update((state.get("left_beside") if isinstance(state, dict) else None) or ())
        self._beside_before = closed_folder.beside(self.spec)
        met = [name for name in self._beside_before if name in left]
        if len(met) == len(self._beside_before):
            return False
        self.state["met_beside"] = met
        return True

    def _beside_new(self):
        """What came into workspace_root since this attempt was prepared.
        shortcut: another ajx process that goes on with the attempt does not know; keep the names on record when that
        matters (they can be private)."""
        return [name for name in closed_folder.beside(self.spec) if name not in self._beside_before] if self._beside_before is not None else []

    def _beside_note(self):
        """Something lies beside the workspace that another attempt can have left."""
        trial = self.spec["trial"]
        if self.environment_profile or (self.state.get("paths") or {}).get("workspace_parent"):
            return ""
        names = list(self.state.get("met_beside") or ())
        if int(trial.get("parallel") or 1) > 1 and len(self.spec["cells"]) * int(trial.get("repetitions") or 1) > 1:
            names += self._beside_new()
        return names and (f"{', '.join(names)} came into trial.workspace_root while another attempt ran, and this workspace lies beside it: what this check saw of it "
                          "can be that attempt's work")

    def _drop_workspace_parent(self):
        """Remove that folder once nothing is in it."""
        parent = (self.state.get("paths") or {}).get("workspace_parent")
        if parent and parent in self.state.get("owned_paths", [parent]):
            with suppress(OSError):
                os.rmdir(parent)

    def _close_workspace(self, path):
        """Close the folder of a workspace that goes into the reports, also where a folder above is closed now: a person can
        open or copy that later. _open_workspace gives it its mode back."""
        with suppress(OSError):
            info = os.lstat(path)
            if not stat.S_ISDIR(info.st_mode) or not info.st_mode & 0o077:
                return
            home = path == (self.state.get("paths") or {}).get("workspace")
            known = home and self.state.get("home_closed") == info.st_mode & 0o777 or path == (self.state.get("archived") or {}).get("workspace")
            if not known or not self.state.get("workspace_mode"):   # else ajx gave it this mode, or a command did since the archive
                self.state["workspace_mode"] = stat.S_IMODE(info.st_mode)
            if home:   # see _open_home
                self.state["home_closed"] = info.st_mode & 0o700
            with suppress(OSError):   # no room: it is closed all the same
                self.save()   # first: a cut in between must not lose it
            try:
                os.chmod(path, info.st_mode & 0o7700)
            except OSError:
                if path.startswith(str(self.run_dir)):
                    self.log(f"[{self.run_id}] {path} belongs to another user, so ajx cannot close it to other users of this machine. "
                             f"To close it: `{self._take_back(path)}`, then `chmod 700 {shlex.quote(path)}`")

    def _open_workspace(self, path):
        if mode := self.state.get("workspace_mode"):
            with suppress(OSError):
                os.chmod(path, mode)

    def _open_home(self):
        """Open a workspace at its first place again that _close_home closed (or an archive that was cut),
        before the worker or a command runs there: it can work as another user, and would fail for that alone. Another mode
        than ajx gave it is the person's or the worker's."""
        paths = self.state.get("paths") or {}
        home = paths.get("workspace") or ""
        if os.path.islink(home) or not os.path.isdir(home) or self.copied or first_place.saved_apart(self):
            return
        if "home_closed" in self.state:
            if os.lstat(home).st_mode & 0o777 == self.state["home_closed"]:
                self._open_workspace(home)
            del self.state["home_closed"]   # after the change: cut in between, _close_home finds the mode that it has
            with suppress(OSError):
                self.save()
        above = os.path.dirname(home)
        if self._told_open or paths.get("workspace_parent") or not closed_folder.admits(above)[1] or not os.lstat(home).st_mode & 0o077:
            return
        self._told_open = True
        how = f". To keep them out: `chmod o-rwx,g-rwx {shlex.quote(above)}`" if closed_folder.own(above) else ""
        self.log(f"[{self.run_id}] WARNING other users of this machine can read {home} until this command ends: {above} is open to them, and what the "
                 f"trial runs there can need it open (a container of another user){how}")

    def _checks_owed(self):
        """This attempt goes into the reports before its checks were made, and a later command makes them in the saved
        folder. (A cut cleanup is repeated only when somebody asks for it by name, perhaps never.)"""
        return "verify" in self._still_needed()

    def _hold_run_dir(self):
        """Close the run folder before an attempt with owed checks goes into it, until they are made. So nobody else can
        get hold of the saved workspace before _archived_open opens it: who holds a closed folder can read it as soon as
        it is open."""
        if not self.environment_profile and not closed_folder.other_user(self.spec, self.cell, self.environment_profile)[0] \
                and self._checks_owed():
            with suppress(OSError):
                self._close_run_dir()
                if closed_folder.admits(self.run_dir.parent)[1] or closed_folder.chosen_group(self.run_dir.parent) not in (-1, os.geteuid()):   # else they cannot now either
                    self.log(f"[{self.run_id}] other users of this machine cannot open {self.run_dir} until the checks of this attempt are made")

    def _close_run_dir(self):
        """Close the run folder to other users; _close_archived gives it its mode back."""
        mode = stat.S_IMODE(os.stat(self.run_dir).st_mode)
        if "run_dir_mode" not in self.state:
            self.state["run_dir_mode"] = mode
            try:
                self.save()   # first: a cut in between must not lose it
            except OSError:
                del self.state["run_dir_mode"]
                raise
        os.chmod(self.run_dir, mode & 0o7700)

    @contextmanager
    def _archived_open(self):
        """Give the workspace the modes of the starting files again while checks or a cleanup that are still owed
        run: no command runs in it, but a container of another user can still hold it, and one that a script or the worker
        started is in no text that ajx reads. The run folder is closed meanwhile, but not for a user that the trial plainly works as. Only when a command
        names a container program or the run folder was closed all along (_hold_run_dir), or nobody else gets to the
        reports: else another user can hold the folder already."""
        saved = (self.state.get("archived") or {}).get("workspace") or ""
        if saved in ("", (self.state.get("paths") or {}).get("workspace")):   # it is still where it was: see _close_home, or an ajx was killed while it moved it
            self._open_home()
        elif self.state.get("workspace_mode") and saved.startswith(str(self.run_dir)) and os.path.isdir(saved):
            other = closed_folder.other_user(self.spec, self.cell, self.environment_profile)[0]
            if other or "run_dir_mode" in self.state or not closed_folder.admits(self.run_dir.parent)[1] or any(compose_left.ASKS_CONTAINER.search(str(cmd.get("run") or "")) for cmd in [*self.spec["verify"], *self.spec["teardown"]]):
                with suppress(OSError):
                    if not other:
                        self._close_run_dir()
                    self._open_workspace(saved)
        owed = True
        try:
            yield
            owed = False
        finally:
            self._close_archived(owed)

    def _close_archived(self, owed=False):
        """End _archived_open, also that of an ajx that was killed. A command can have opened the workspace itself
        (chmod -R a+rX .). owed: the run folder stays closed."""
        saved = (self.state.get("archived") or {}).get("workspace") or ""
        if self.state.get("workspace_mode") and saved.startswith(str(self.run_dir)):
            self._close_workspace(saved)
        if not owed and (mode := self.state.get("run_dir_mode")):
            with suppress(OSError):
                os.chmod(self.run_dir, mode)
                del self.state["run_dir_mode"]
                self.save()

    def _drop_workspace_link(self):
        home = (self.state.get("paths") or {}).get("workspace")
        moved = (self.state.get("archived") or {}).get("workspace")
        if home and moved and os.path.islink(home) and os.readlink(home) == moved \
                and home in self.state.get("owned_paths", [home]):
            os.unlink(home)
            self._drop_workspace_parent()

    def _not_started(self, cmd):
        """This [[teardown]] command waits for the person, and none was started in an earlier cleanup.
        Without the mark (an older ajx began the cleanup) nobody knows."""
        return self.state.get("cleanup_ran") is False and cmd.get("exit_code") is None and str(cmd.get("stderr") or "").startswith("ajx did not run this command")

    def _world_changed(self):
        """(changed, cleaned): whether ajx may have ended or removed something since the worker stopped, that a check
        asked now would look for, and whether a [[teardown]] command was started."""
        left, began = self.state.get("worker_left_running"), self._cleanup_began()
        try:
            cleaned = began and (self.state.get("cleanup_ran") is True or not all(map(self._not_started, read_json(self.run_dir / "teardown.json", []) or [])))
        except (OSError, ValueError, AttributeError):
            cleaned = False
        return bool(cleaned or left or began and (self.state.get("environment_cleanup") and self.environment_profile["backend"] != "local"
                    or left is None and self.done("execute")
                    and (self.state.get("worker_cleanup") or {}).get("status") != "not_started")), cleaned

    def _needs_released(self, check):
        """The check runs inside an environment that is gone."""
        return bool(self.environment_profile and check.get("location") == "environment"
                    and self.state.get("environment_cleanup"))

    def _check_again(self):
        """Whether the checks of this attempt can still be asked. They judge the world the worker left, and the
        cleanup takes that away: servers end, [[teardown]] removes what was made, the environment is released. So
        once the cleanup began, only a check that gave no verdict may be repeated, and only when no cleanup
        command can have done its work.

        Returns (first, refusal). `first` is then the recorded checks: those with a verdict stay as they are.
        Without a first record (None) every check is asked. `refusal` is why nothing can be asked, with the way
        on. The native CLI's Run.checkAgain is the same rule."""
        def refuse(why):
            return None, (f"the checks are not run: {why}; they would now judge a world that ajx has cleaned up, "
                          "not the worker's result. What is recorded stays. For another verdict make a new attempt: "
                          "raise repetitions, or use a new output directory")

        teardown = self.state.get("teardown")
        by_hand = self.cleaned_by_hand or bool((teardown or {}).get("by_hand"))
        if not self._cleanup_began() and not by_hand:
            return None, ""
        try:
            ran = read_json(self.run_dir / "teardown.json", []) or []
        except (OSError, ValueError):
            ran = None
        if not isinstance(ran, list) or not all(isinstance(cmd, dict) for cmd in ran) \
                or (teardown or {}).get("status") == "unfinished":
            return refuse("its [[teardown]] began")
        if not ran and self.state.get("cleanup_ran"):   # its record is lost
            return refuse("its [[teardown]] ran")
        for cmd in ran:
            if self._not_started(cmd):
                continue   # the cleanup waits for the person
            errors = "\n".join([*(cmd.get("auth_errors") or []), *(cmd.get("allowed_auth_errors") or [])])
            if not any(re.search(pattern, errors) for pattern in envcheck.CREDENTIAL_PATTERNS):
                return refuse("its [[teardown]] ran")
        try:
            first = (read_json(self.run_dir / "verify.json", {}) or {}).get("checks") or []
        except (OSError, ValueError, AttributeError):
            return refuse("verify.json cannot be read, and the cleanup began")
        checks = self.spec["verify"]
        if first and len(first) != len(checks):
            return refuse("verify.json holds other checks")
        if not checks:
            return None, ""
        still = [check for i, check in enumerate(checks) if not first or _no_verdict(first[i])]
        if not still:
            return refuse("each has its verdict from before the cleanup")
        if all(map(self._needs_released, still)):
            return refuse("they run inside the attempt's environment, and that is released")
        if by_hand and (first_place.asks_command(self, first) or other_shell.address_changed(self)):   # a file is what it was
            return refuse("you cleaned up by hand")
        return first or None, ""

    def _could_not_check(self, check, res, ctx):
        """Why a check inside a managed environment was not made at all, or was cut by the end of the container;
        "" for a check that gave an answer. That is no failure of the worker's result."""
        if not self.environment_profile or check.get("location") != "environment":
            return ""
        if res.get("error"):
            return res["error"]
        if res.get("exit_code") == 0 or res.get("timed_out"):
            return ""
        ended = getattr(self.runner, "ended", None)
        return ended(ctx) if ended else ""

    def _container_back(self, launch):
        """The record of the container of a launch, the worker's or that of its journey call, went with the reports. The note of the launch
        beside them has it too, until an ajx has ended the docker client; without it that end would count as the end of the agent."""
        from . import left_worker   # it imports this module
        path = self.run_dir / "runner.container.json"
        if not hasattr(self.runner, "stop_worker") or os.path.lexists(path):
            return
        for note in left_worker.launch_notes(launch):
            record = left_worker._read(note)
            if record and left_worker._container(record):
                write_json(path, record["container"])
                return

    def _stop_runner_worker(self):
        """A runner that keeps its worker elsewhere (the docker runner's container) ends it. Raises
        when the worker is not confirmed gone: cleanup must not be reported as clean."""
        if self.copied:
            return  # it is the worker of the folder this one is a copy of
        stop = getattr(self.runner, "stop_worker", None)
        stopped = stop(self.ctx()) if stop else None
        if not stopped:
            return
        if self.state.get("execute"):
            self.state["execute"]["runner_stop"] = stopped
            self.save()
        if not stopped["confirmed"]:
            self.log(f"[{self.run_id}] {stopped['reason']}")
            raise RuntimeError(stopped["reason"])

    def _worker_stopped(self, proven, reason):
        """`confirmed` only when the system itself says that no process of the worker is left."""
        if proven:
            self.state["worker_cleanup"] = {"status": "stopped", "confirmed": True, "reason": reason}
        else:
            self.state["worker_cleanup"] = {"status": util.UNPROVEN, "confirmed": False, "reason": reason}
            self.log(f"[{self.run_id}] worker stopped, not confirmed: {reason}")
        if self.state.get("execute"):
            self.state["execute"]["reaped"] = True
        self.save()

    def _worker_unconfirmed(self, reason):
        self.state["worker_cleanup"] = {"status": "unconfirmed", "confirmed": False, "reason": reason}
        if self.state.get("execute"):
            self.state["execute"]["reaped"] = False
        # An earlier cleanup result alone cannot confirm that the worker ended.
        self.state["teardown"] = {"status": "skipped", "reason": "worker termination is unconfirmed"}
        self.save()
        raise ProcessRecoveryError(self.run_id, reason)

    def _ensure_worker_stopped(self):
        self._end_worker()
        self._stop_runner_worker()

    def _end_worker(self, recovery=False):
        """End the worker and every process it started, through its owner (Go ensureWorkerStopped). Raises
        ProcessRecoveryError when it may still run. No process is signalled by a number read from disk.
        `recovery`: ajx was gone while the worker ran, so a container worker is stopped too."""
        if not self.copied and not util.worker_settled(self.state):  # a copy's records lead to another folder's worker
            ex = self.state.get("execute") or {}
            if ex.get("process_record") and not worker_owner.launched(self.process_record):
                self._worker_stopped(False, "there is no launch record, and ajx writes it before it starts a worker; "
                                            "no signal sent")
            elif ex.get("process_record"):
                self._container_back(self.process_record)
                if self.done("execute") and worker_owner.worker_left(self.process_record):
                    self.state["worker_left_running"] = True  # a check that is asked later may miss it
                    self.save()
                cut = cut_docker.of_record(self.process_record)   # by a repair, else the stop of the run told it
                try:  # the run may have moved; the record lies beside its state
                    proven = worker_owner.stop_recorded(self.process_record)
                except worker_owner.WorkerStopError as exc:
                    self._worker_unconfirmed(str(exc))
                for one in cut:
                    self._note_stray(one)
                if recovery:
                    self._stop_environment_worker(ex)
                if (self.run_dir / "runner.container.json").exists():
                    try:   # its docker client ended; the worker in the container has when docker says so
                        self._stop_runner_worker()
                    except RuntimeError as exc:
                        self._worker_unconfirmed(str(exc))
                if proven:
                    self.state.setdefault("worker_left_running", False)
                self._worker_stopped(proven, util.ENDED if proven else
                                     worker_owner.unproven_reason(self.process_record))
            elif ex:
                self._end_older_worker(ex)

    def _end_older_worker(self, ex):
        """An older ajx kept no launch record: its worker is never signalled."""
        reason = older.worker(self.state, self.run_dir)
        if reason:   # the run refused before it came here
            self._worker_unconfirmed(reason)
        if ex.get("pid") and not ex.get("reaped") and not older.ended(self.run_dir):
            pid = ex["pid"]
            try:
                active = worker_owner.group_active(int(pid))
            except (worker_owner.WorkerStopError, ValueError, TypeError):
                active = True
            if active:
                self._worker_unconfirmed(
                    "launch identity is missing; the original worker cannot be safely identified, and process group "
                    f"{pid} still runs. End it if it is the worker (`ps -o pid,lstart,args -g {pid}`); if it is another "
                    f"program, {older.way_out(self.run_dir)}")
            self._worker_stopped(False, "the group of an attempt without a launch record has no live members; "
                                        "no signal sent")
            return
        if not self._released():
            self._stop_environment_worker(ex)
        stopped = (ex.get("environment_abort") or {}).get("confirmed") is True
        self._worker_stopped(False, older.STOPPED if stopped else older.ENDED)

    def _stop_environment_worker(self, ex):
        """The docker client ended; the process inside an environment profile's container did not."""
        if self.environment_profile and self.environment_profile["backend"] != "local":
            ex["environment_abort"] = self.runner.abort(self.ctx())
            if ex["environment_abort"].get("confirmed") is not True:
                self._worker_unconfirmed("the environment did not confirm that its workers stopped")

    def _owed_teardown(self):
        """Compare a cleanup that is not confirmed with the commands the trial names now. The attempt's own commands, as
        recorded when it was made, count: owed are those that did not end well yet and that the trial no longer has.
        Also returned: what teardown.json holds about its commands that do not run now."""
        status = (self.state.get("teardown") or {}).get("status")
        if (not status and self.done("teardown")) or self._own_cleanup_done():
            return [], []
        # without an environment profile every command runs on this machine, whatever it says
        key = lambda run, location: (specmod.as_today(self.spec, run), location if self.environment_profile else None)  # noqa: E731
        runs = {key(c["run"], c.get("location")) for c in self.spec["teardown"]}
        try:
            saved = read_json(self.run_dir / "teardown.json", []) or []
        except (OSError, ValueError):
            saved = []
        saved = [r for r in saved if isinstance(r, dict)]
        plan = read_json(self.out_dir / "matrix-plan.json", {}) or {}
        # without task_inputs an older ajx made the attempt
        wrote = ((plan["task_inputs"] or {}).get("teardown") or [] if "task_inputs" in plan
                 else [{"run": r.get("cmd"), "location": r.get("location")} for r in saved])
        # What ended well beside a stopped command that still ran proves nothing: that one could go on making things.
        before = self.state.get("teardown") or {}
        unsure, owes = before.get("still_running") or self.state.get("still_running"), before.get("owed") or []
        carry, owed = [], []
        for cmd in wrote:
            k = key(cmd["run"], cmd.get("location"))
            if k in runs:
                continue
            runs.add(k)  # the same command twice counts once
            same = [r for r in saved if key(r.get("cmd"), r.get("location")) == k][-1:]
            carry += same
            last = same[0] if same else {}
            if unsure or cmd["run"] in owes or last.get("exit_code") != 0 or last.get("timed_out") or last.get("auth_errors"):
                owed.append(cmd)
        self._owed_inside = any(c.get("location") == "environment" for c in owed)
        return carry, [c["run"] for c in owed]

    def _own_cleanup_done(self):
        """The attempt's own commands had ended well once, or the person said so. What later runs of other commands do is
        told, but nothing is owed."""
        state = self.state.get("teardown") or {}
        return state.get("status") == "ok" or bool(state.get("own_done"))

    def _shell_names(self, commands):
        """The variables that the text of these commands names and does not set. An environment profile says
        itself which ones they get. shortcut: a name that only a script behind the command reads is not seen."""
        names = set(other_shell.address_names(commands))
        for cmd in () if self.environment_profile else [cmd for cmd in commands if cmd.get("run")]:
            used = re.compile(r"\\.|\$\{?!?([A-Za-z_][A-Za-z0-9_]*)")
            sets = set()
            for name, value, *others in re.findall(
                    r"(?:^|[\s;&|({])(?:([A-Za-z_][A-Za-z0-9_]*)=([^\s;&|)]*)|for\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\s"
                    r"|read\s+(?:-\w+\s+)*([A-Za-z_][A-Za-z0-9_]*))", cmd["run"]):
                if not name or name not in used.findall(value):   # NAME=${NAME:-x} is the person's, too
                    sets |= {name, *others}
            names |= {name for name in used.findall(cmd["run"]) if name
                      and name not in ("PATH", "PWD", "OLDPWD", "SHLVL", "_", "VIRTUAL_ENV", "GIT_CEILING_DIRECTORIES", *sets)}
        return sorted(names)

    def _note_older_shell(self):
        """Mark an attempt that an older ajx began and whose cleanup is owed, when this shell holds a variable with a path into
        the starting files: the older one gave it to the attempt's commands as it is, this one points it at the workspace. What
        they made can then be where the cleanup does not look. The mark stays until --cleaned-by-hand."""
        if self.state.get("shell_led") or self.copied or self.environment_profile or not self.state.get("paths") \
                or not self.spec["teardown"] or (self.state.get("teardown") or {}).get("status") == "ok" \
                or not self.status("execute") and not self.spec["setup"] and not self.spec["preflight"]:   # nothing of the trial's ran
            return
        ctx, names = self.ctx(), list(self.state.get("older_shell") or ())
        given, workspace = ctx.get("check_env") or {}, str(ctx["workspace"])
        led = [name for name in ownvars.shell_leads_back(self.spec, workspace, util.child_env(None, payers.commands_unset(ctx)))
               if workspace in (given.get(name) or "") and name not in names]   # else the trial sets it
        if led:
            self.state["older_shell"] = names + led
            self.save()

    def _left_behind(self, ctx):
        """Why a cleanup whose commands ended well is not confirmed: what docker still has, and the mark of _note_older_shell.
        Returns (left, answered); answered: docker did."""
        left, answered = compose_left.left(self, ctx)
        if names := ", ".join(self.state.get("older_shell") or ()):
            left += (". Also, " if left else "") + (
                f"an older ajx began this attempt; {names} led its commands to your project's folder then, and leads to the workspace now: "
                "look whether what it made is gone, then repeat this with --cleaned-by-hand")
        return left, answered

    def _asks_again(self, workspace):
        """What runs in the workspace now ends what the person said of it (see _protect)."""
        self.state.pop("teardown_may_run", None)
        self.state.pop("files_right", None)
        unrun_setup.asks_again(workspace)

    def _salt(self, create):
        """What the marks of setup-left.json are made with, and a sign of the key: the folder is shared, and a weak password could be guessed from a mark."""
        key, token = self._settings_key or inputfiles.settings_key(Path(self.spec["path"]).resolve(), create), self.state.get("run_token") or ""
        if create:   # the marks of this process are read with their key, also when its file goes meanwhile
            self._settings_key = key
        if not key:
            return token, ""
        given.keys[sign := inputfiles.keyed_digest(key, "key")] = key
        return inputfiles.keyed_digest(key, token), sign

    def _note_left(self, left):
        self._left = {**left.record(), "key": self._salt(True)[1]}
        write_record(self.run_dir / "setup-left.json", self._left)

    def _protect(self, ctx):
        """Why no [[teardown]] command may run, "" when they may. It works on whatever the workspace leads to. That is as the trial wants it
        only when every [[setup]] ended well and what they left there is there still. ajx runs no [[setup]] in a cleanup."""
        workspace, token, setups = str(ctx["workspace"]), ctx["run_token"] or "", self.state.get("setups")
        if self._look_owed:   # a stop came after this [[setup]] had ended well. Only this process knows: until a later one, the workspace can change
            look, at = self._look_owed
            look.after()
            setups["ended"] = at
            if at == setups["of"]:
                self._note_left(look)
            self._look_owed = None
        if unrun_setup.stays(workspace):
            self.state["teardown_may_run"] = True   # its own commands can write in the folder
        waits = self._check_waits()
        if self.state.get("teardown_may_run") or not waits and unrun_setup.only_its_own(self.spec, self.cell, workspace):
            return ""
        told, left = self._told_changed(workspace, token)
        touch = f"`{unrun_setup.STAYS} {shlex.quote(workspace)}`"
        look = f"Look what the cleanup would reach from {workspace}. If that is only the attempt's own, type {touch}"
        if setups and setups["ended"] < setups["of"]:
            self.held_back = {"why": f"[[setup]] {setups['ended'] + 1} of {setups['of']} did not end well, so the workspace can still lead to your own databases or servers", "step": look}
        elif told is not None:
            fixture = self.spec["task"].get("fixture_dir")
            if not told and (not self.state.get("interruption_cleanup") or (self.state.get("execute") or {}).get("started_at") or not fixture or not unrun_setup.still_own(left["files"], workspace, fixture)):
                return ""
            since, step = self._since_setup(told, workspace)
            if waits:
                self.held_back = {"why": f"{since}, so the workspace can lead to your own databases or servers now, and a check waits for that too", "step": self._look_first(step, workspace)}
                return f"ajx did not run this command: {self.held_back['why']}. {self.held_back['step']}"
            self.held_back = {"why": "the worker never started, and ajx sees no [[setup]] that leads away from your project's own settings, so the cleanup can work on what they lead to", "step": look} if not told else {
                "why": f"{since}, so the workspace can lead to your own databases or servers now", "step": step, "or": f"If the change is right and the cleanup may use the workspace as it is, type {touch} in place of the first step"}
        elif setups and not setups["of"] and not self.status("execute"):   # it ended before the worker
            return ""
        elif self.state.get("files_right"):   # the notes cannot be compared, and the person looked
            return ""
        else:
            self.held_back = {"why": "ajx has no notes of how the [[setup]] commands left the workspace (an older ajx made this attempt, or they are lost), so it can lead to your own databases or servers", "step": look}
        return f"ajx did not run this command: {self.held_back['why']}. {self.held_back['step']}"

    def _no_check_waits(self):
        """No waiting check can be made any more, so nothing may name the way to it."""
        if self.state.pop("checks_wait", None) and self.state.get("workspace_waits"):
            self.state["workspace_waits"] = [stage for stage in self.state["workspace_waits"] if stage != "verify"]

    def _check_waits(self):
        """A check of this attempt waits for the person. Who then asks for the cleanup alone gave its verdict up."""
        return bool(self.state.get("checks_wait")) and "verify" in (self._wanted or ())

    def _told_changed(self, workspace, token):
        """(what is not as the [[setup]] commands left it, the notes). None: they are lost, or an older ajx made the attempt."""
        told = left = None
        try:
            left = self._left or read_json(self.run_dir / "setup-left.json", None)   # a command of the trial can remove the file
            # Notes made without a key stay readable when there is one now.
            if unrun_setup.has_notes(left) and left.get("key") == (keyed := (self.state.get("run_token") or "", "") if left.get("key") == "" else self._salt(False))[1]:
                told = unrun_setup.changed(left, workspace, self.spec["task"].get("fixture_dir") or "", token, keyed[0])
        except (OSError, ValueError, TypeError, AttributeError, LookupError):
            pass
        return told, left

    def _since_setup(self, told, workspace):
        """The words for what is not as it was, and the first way on."""
        of = (self.state.get("setups") or {}).get("of")
        words = "; ".join(told[:3] + [f"{len(told) - 3} more files differ"] * (len(told) > 3))
        return (f"since the {'last [[setup]]' if of else 'start'}, {words}",
                ("Put back what the [[setup]] commands had there" if of else "Take out what was put there again") + f", in {workspace}")

    def _checks_wait(self, ctx):
        """Why a check that can reach more than the attempt's own is not started, "" when it is: the workspace is not as the [[setup]] commands
        left it, so it can lead to the person's own. Without whole notes (an older ajx) the checks are asked as ever."""
        workspace = str(ctx["workspace"])
        if unrun_setup.stays(workspace):
            self.state["teardown_may_run"] = True
        told, left = ([], None) if self.state.get("teardown_may_run") else self._told_changed(workspace, ctx.get("run_token") or "")
        lost = told is None and unrun_setup.has_notes(left) and left.get("key") and left["key"] != self._salt(False)[1] and not self.state.get("files_right")
        if not told and not lost:
            return ""
        since, step = self._since_setup(told or [], workspace)
        stages = first_place.cleanup_stages({**self.state, "checks_wait": True}) if self.spec["teardown"] else "verify,render"
        if lost:
            since = f"{other_shell.KEY_LOST}changed in {workspace}"
        look = f"Look where it leads. If that is only the attempt's own, type `{unrun_setup.STAYS} {shlex.quote(workspace)}`" if lost else self._look_first(step, workspace)
        self.state["checks_wait"] = (f"{since}, so this check could reach your own databases or servers. {look}, "
                                     f"then `ajx run <trial> --runs {self.run_id} --stages {stages}`")
        return self.state["checks_wait"]

    def _look_first(self, step, workspace):
        """While a check waits: who puts the setup's text back in right work makes it wrong."""
        return (f"Look at that change. Either type `{unrun_setup.STAYS} {shlex.quote(workspace)}` (it is the worker's right work and leads to nothing of yours), "
                f"or {step[0].lower()}{step[1:]}")

    def _held_docker(self, names):
        """Why a cleanup is not confirmed when docker, or the script before it, holds what this attempt may not have made."""
        if names == docker_guard.ELSEWHERE:
            return docker_guard.held_elsewhere(self)
        if names == "silent":
            return {"why": "docker gave ajx no whole answer, so ajx cannot tell whether the cleanup would delete your own containers or volumes", "step": "Wait until docker answers"}
        if names == docker_guard.LOST:
            return {"why": "the list of what docker had before this attempt was gone while the cleanup ran, or the disk was full, so ajx cannot tell whether the cleanup would delete your own containers or volumes",
                    "step": "Look at what is left with `docker ps -a` and `docker volume ls`"}
        own = self.state.get("compose_project")
        held = [each.partition(" ")[::2] for each in names.split(", ")]
        look, containers, rest = "", "".join(f" {name}" for kind, name in held if kind == "container"), ""
        for of in ("volume", "network"):   # docker removes none that a container uses
            if named := [name for kind, name in held if kind == of]:
                uses = "".join(f" --filter {of}={name}" for name in named)
                look += f"look with `docker ps -a{uses}` what uses it, then "
                containers, rest = f"{containers} $(docker ps -aq{uses})", f"{rest}; docker {of} rm {' '.join(named)}"
        if docker_notes.did(self, "named"):
            look = "give each docker command here the `--context`, `-H` or variable that the cleanup command which names this runs with, if any, " + look
        off = f". It may be the attempt's: {self.notes_off}, so ajx holds all that has neither its run token nor its workspace's name" if self.notes_off else ""
        return {"why": f"a docker command of the cleanup was not run, because it would remove or stop what this attempt did not make: {names}{off}",
                "step": "Look at it with `docker ps -a`, `docker volume ls` and `docker network ls`: it can be yours, or left by `ajx doctor`, by the worker of an earlier attempt of this trial, or by this one itself (in an earlier try, before ajx was killed, or by work in the background)",
                "own": f"`docker compose -p {own} down -v`" if own else "", "or": f"{look}remove it with `docker rm -f{containers}{rest}`"}

    def _others_stack(self, ctx):
        """Why no [[teardown]] command of an owed cleanup may run, "" when they may: docker has something that they name
        and that this attempt may not have made. The person can have started it since. The script before docker holds that
        too (docker_guard), but it does not see `sudo docker` or a full path: there only these words tell."""
        if self.began_here and not self.docker_gap and (self.prepared_here or self.docker_known is not None or not docker_guard.uses(self)) or not root_inside.starts_here(self.spec, specmod.environment_for(self.spec, self.cell)):
            return ""
        cut = [each[0] for each in self.state["cut"] if isinstance(each, list) and each] if isinstance(self.state.get("cut"), list) else []
        began = compose_name._seconds(self.state["stages"].get("prepare", {}).get("started_at") or (cut or [None])[0]) or 0   # a kill in the preparation leaves its start only in cut
        found, silent = compose_name.not_the_attempts(self.spec, self.cell, ctx["workspace"], began)
        if not found and not silent:
            return ""
        self.held_back = self._held_docker("silent" if silent else "") | ({} if silent else {
            "why": f"docker has what this attempt may not have made, and the cleanup can delete it: {', '.join(f'{what} ({file})' for what, file, _ in found)}",
            "or": f"remove it with {' and '.join(f'`{remove}`' for *_, remove in found)}"})
        return f"ajx did not run this command: {self.held_back['why']}. {self.held_back['step']}"

    def _teardown_commands(self, ctx, results):
        """Run each [[teardown]] command. False: no workspace."""
        ran = Path(ctx["workspace"]).exists()
        if self._lost(ctx["workspace"]) and ran:
            self.state["files_gone"] = "for good"  # what is in the folder from now on is not the worker's
        if ran:
            # the record of an earlier attempt is replaced only once this one really starts
            write_record(self.run_dir / "teardown.json", results)
            stays = self._protect(ctx) or self._others_stack(ctx)
            if not stays:
                docker_guard.stands(self, ctx, "teardown")
                if self.guard_missing and not self.state.get("teardown_may_run"):
                    self.held_back = self.guard_missing
                    stays = f"ajx did not run this command: {self.held_back['why']}. {self.held_back['step']}"
            if not stays:
                if self.spec["teardown"]:
                    self._no_check_waits()   # the cleanup begins: no check is asked after it, also when a later one is held
                    self.state["cleanup_ran"] = True
                self.save()
            for cmd in self.spec["teardown"]:
                try:
                    if not ctx["run_token"] and envcheck.RUN_TOKEN_VAR in cmd["run"]:
                        why = "ajx did not run this command: the attempt has no run token on record, so it could only delete by a wrong tag"
                    else:
                        why = stays
                    if why:
                        at = now()
                        res = {"cmd": cmd["run"], "exit_code": None, "timed_out": False, "started_at": at, "stopped_at": at,
                               "stdout": "", "stderr": why, "location": cmd["location"]}
                    else:
                        res = self._command(cmd, ctx)
                        if names := docker_guard.held(self):   # also when the command hid it
                            res = {**res, "exit_code": res["exit_code"] or 1}
                            self.held_back = {**self._held_docker(names), "part": True}
                except (ValueError, environments.EnvironmentError) as exc:
                    # The environment refuses the attempt's paths, as once it is archived, or its container is gone.
                    gone = getattr(self.runner, "gone", None)
                    if not isinstance(exc, ValueError) and not (gone and gone(ctx)):
                        raise
                    at = now()
                    res = {"cmd": cmd["run"], "exit_code": None, "timed_out": False, "started_at": at, "stopped_at": at,
                           "stdout": "", "stderr": known_values.error(exc), "location": "environment"}
                errors = auth_errors_of(res, "stdout", "stderr")
                if not why:
                    res, errors = given.keep_back(self, res, errors)
                allowed = cmd.get("allow_auth_errors") and errors  # without the permission this cleanup is not settled
                results.append({**{k: res[k] for k in ("cmd", "exit_code", "timed_out", "started_at", "stopped_at",
                                                        "stdout", "stderr", "location")},
                                "auth_errors": [] if allowed else errors,
                                **({"allowed_auth_errors": errors} if allowed else {})})
                try:
                    write_record(self.run_dir / "teardown.json", results)  # each finished command is on record
                except OSError:  # it does not hold up the rest: the write after the last command decides
                    pass
        return ran

    def _teardown_settled(self):
        """Every [[teardown]] command the trial has now ran and passed, and the environment it ran in is released
        (such an attempt is prepared only once). It cannot be repeated, and trying would turn a confirmed cleanup
        into a failed one. A command added or changed since is not settled; host commands can be repeated."""
        if (not self.environment_profile or (self.state.get("teardown") or {}).get("status") != "ok"
                or (self.state.get("environment_cleanup") or {}).get("confirmed") is not True
                or util.worker_may_run(self.state)):
            return False
        if self.state["teardown"].get("by_hand"):
            return True
        commands = self.spec["teardown"]
        try:
            ran = read_json(self.run_dir / "teardown.json", []) or []
        except (OSError, ValueError):
            return False
        if not isinstance(ran, list):
            return False
        for cmd in commands:  # the record can also hold commands that the trial no longer has
            saved = [r for r in ran if isinstance(r, dict)
                     and (specmod.as_today(self.spec, r.get("cmd")), r.get("location")) == (cmd["run"], cmd.get("location"))]
            if not saved or not cmd.get("allow_auth_errors") and any(
                    r.get("allowed_auth_errors") or auth_errors_of(r, "stdout", "stderr") for r in saved):
                return False
        return not commands or any(cmd.get("location") == "environment" for cmd in commands)

    def _asks_docker_only(self):
        """All commands of a cleanup ended well, and only what docker still had kept it from being confirmed. (Not after a
        cleanup beside a silent docker: what it was to remove can be there still.)"""
        before = self.state.get("teardown") or {}
        known = before.get("left_behind") or ""
        if not known or known.startswith("docker did not answer") or any(before.get(key) for key in ("failed", "auth_errors", "still_running", "owed")):
            return False
        return self._all_ran()

    def _all_ran(self, commands=None):
        """Each [[teardown]] command that the trial has now (or each of commands) is on record."""
        by_hand = [specmod.as_today(self.spec, text) for text in (self.state.get("teardown") or {}).get("by_hand_for") or ()]
        ran = [specmod.as_today(self.spec, rec.get("cmd")) for rec in self._teardown_records()]
        return all(cmd["run"] in (*ran, *by_hand) for cmd in (self.spec["teardown"] if commands is None else commands))

    def _teardown_records(self):
        try:
            return [rec for rec in read_json(self.run_dir / "teardown.json", []) or [] if isinstance(rec, dict)]
        except (OSError, ValueError):
            return []

    def _ended_well_once(self):
        """The commands that ended well at some run of this cleanup: a removal that is repeated can fail because it had worked."""
        before = self.state.get("teardown") or {}
        if before.get("status") == "ok":   # the next one is about something else
            return []
        well, bad = set(), set()
        prepare = self.state["stages"].get("prepare") or {}
        for rec in self._teardown_records():
            if (rec.get("started_at") or "") < (prepare.get("started_at") or prepare.get("at") or ""):
                continue   # of an earlier prepare: a preflight has made something since
            good = rec.get("exit_code") == 0 and not rec.get("timed_out") and not rec.get("auth_errors")
            (well if good else bad).add(specmod.as_today(self.spec, rec.get("cmd")))
        return sorted(well - bad | set(before.get("ended_well") or ()))

    def _not_ended_well(self, owed=()):
        """The commands of a cleanup that never ended well, or never ran."""
        if self._nothing_started():
            return []
        before, well = self.state.get("teardown") or {}, self._ended_well_once()
        still_open = {*(before.get("not_run") or ()), *owed}
        for cmd in self.spec["teardown"]:
            if not self._all_ran([cmd]) if before.get("status") == "ok" else cmd["run"] not in well:
                still_open.add(cmd["run"])
        return sorted(still_open)

    def _asked_again(self, ctx):
        """Docker is asked again, and no command is repeated."""
        if not self._asks_docker_only():
            return False
        before = self.state["teardown"]
        known = before["left_behind"]
        self._ensure_worker_stopped()
        left, answered = self._left_behind(ctx)
        if not answered:
            self.log(f"[{self.run_id}] cleanup is not confirmed: docker does not answer now. Before, {known}")
        elif left:
            before["left_behind"] = left
            self.log(f"[{self.run_id}] cleanup is not confirmed: {left}")
        else:
            before["status"] = "ok"
            del before["left_behind"]
            self.log(f"[{self.run_id}] cleanup is confirmed: docker has nothing of it any more. No command ran")
        self.save()
        return True

    def stage_teardown(self):
        try:
            with self._archived_open():
                self._run_teardown()
        finally:
            self._stop_check_leftovers()  # also when it was cut: the archive moves the workspace next

    def _run_teardown(self):
        if self._teardown_settled():
            self.log(f"[{self.run_id}] teardown is confirmed and its environment is released; nothing is repeated")
            return
        ctx = self.ctx()
        if not self.cleaned_by_hand:
            if self._asked_again(ctx):
                return
            if not self.first_place and (first_place.saved_apart(self) or first_place.in_project(self)) and first_place.confirmed(self):
                self.log(f"[{self.run_id}] teardown is confirmed: no command ran again")
                return
            first_place.never_in_reports(self, first_place.cleans_with_command(self))
            if compose_left.older(self, ctx) and compose_left.trial_says(self, compose_left.SAYS_COMPOSE, "teardown"):
                self.log(f"[{self.run_id}] WARNING an older ajx began this attempt without a docker compose project of its own. This cleanup uses its own, so "
                         "what was made can be left under the name that your files or your shell give: look with `docker compose ls -a` and `docker volume ls`")
            with first_place.noted(self):
                self._clean_up_now(ctx)
        else:
            self._clean_up_now(ctx)

    def _nothing_started(self):
        """No command of the trial was started, so a cleanup has nothing to do."""
        return bool(self.spec["teardown"] and self.state.get("commands_started") is False and self.status("prepare") == "error"
                    and not self.state.get("setup_started") and not (self.run_dir / "preflight.json").exists())   # by an older ajx since

    @docker_guard.stage
    def _clean_up_now(self, ctx):
        results, owed = self._owed_teardown()
        extra = {**({"owed": owed} if owed else {}), **({"own_done": True} if self._own_cleanup_done() else {})}

        def again():
            return render.cleanup_way(self.state, f"ajx run <trial> --runs {self.run_id} --stages {first_place.cleanup_stages(self.state)}")
        if self.cleaned_by_hand:
            still_open = self._not_ended_well(owed)
            if self.done("prepare") and self.status("execute") not in TERMINAL and not first_place.in_project(self):   # there no worker starts any more
                raise RuntimeError("the worker of this attempt has not run yet, so there is nothing to confirm")
            self._ensure_worker_stopped()
            if left := self._strays():
                record = self.state.get("teardown") or {}
                if record.get("status") in (None, "ok", "skipped"):
                    never = record.get("status") != "ok" and self.spec["teardown"]   # its commands never ran
                    record = {"status": "skipped" if never else "failed", "commands": 0, "failed": [], "auth_errors": []}
                self.state["teardown"] = {**record, "still_running": left}
                self.log(f"[{self.run_id}] cleanup is not confirmed: {', '.join(left)} may still run, of a command that ajx stopped, "
                         "and can still make things. End it, look again at what it made, then repeat this")
                self.save()
                return
            self.state["teardown"] = {"status": "ok", "commands": 0, "failed": [], "auth_errors": [], "by_hand": now(),
                                      "by_hand_for": [cmd["run"] for cmd in self.spec["teardown"]]}
            self.state.pop("older_shell", None)
            self._no_check_waits()
            self.log(f"[{self.run_id}] cleanup is confirmed by hand (--cleaned-by-hand): no command ran")
            if still_open:
                self.state["teardown"]["not_run"] = still_open
                self.log(f"[{self.run_id}] {envcheck.not_run(self.state['teardown'])}")
            self.save()
            return
        if self._nothing_started():
            self.state["teardown"] = {"status": "ok", "commands": 0, "failed": [], "auth_errors": []}
            self.log(f"[{self.run_id}] no command of this attempt was started, so there is nothing to clean up: no [[teardown]] command ran")
            self.save()
            return
        rerun = "repeats" if self._setup_cut() else "does not repeat"
        earlier = self.state.get("teardown")
        beside = self._strays()  # the stopped commands that run beside this cleanup
        if self.spec["teardown"]:
            well = self._ended_well_once()
            if earlier is None or self.state.get("cleanup_ran") is None and not (self.run_dir / "teardown.json").exists():
                self.state["cleanup_ran"] = False   # the first cleanup of this prepare
            # Until every command has finished, the cleanup is unfinished. A stop that cuts it
            # (a second Ctrl-C, a signal) leaves this record, so nothing reads it as confirmed:
            # a rerun does not repeat a cleanup that a signal interrupted. (After a kill of ajx
            # the stage is still "running", and a rerun does repeat it.)
            self.state["teardown"] = {"status": "unfinished", "commands": 0, "failed": [], "auth_errors": [], **extra, **({"ended_well": well} if well else {}),
                                      **({"still_running": list(beside)} if beside else {})}
            try:
                if not (self.run_dir / "teardown.json").exists():  # the notices link to it
                    write_record(self.run_dir / "teardown.json", results)
                self.save()
            except OSError as exc:
                self._teardown_not_run(exc)
                raise
        in_container = self._in_container() and self._teardown_in_environment()
        try:
            # A stop cuts a teardown in a container also in a parallel run: its container is removed next.
            # One that came before the teardown began does not cut it.
            with nullcontext() if in_container and not stop_requested() else stop_waits():
                try:
                    self._ensure_worker_stopped()  # servers the agent left were kept alive for verification
                except ProcessRecoveryError:
                    raise
                except RuntimeError:
                    # No command was started: keep what an earlier cleanup recorded, else say it did not run.
                    self.state["teardown"] = earlier or {"status": "skipped",
                                                         "reason": "worker termination is unconfirmed"}
                    self.save()
                    raise
                if len(self.state.get("still_running") or ()) > len(beside):   # told just now by a repair: docker is asked before the commands too
                    self._strays()
                if self.spec["teardown"]:
                    with suppress(held_sign_in.SignInHeldError):   # before these commands: what they change is no agent's doing
                        self._refuse_when_held()
                # The cleanup that belongs to a run goes on as ever: nobody is there to ask.
                if self.spec["teardown"] and cleanup_only(self._wanted) and os.path.exists(ctx["workspace"]) and (why := waysback.leads_back(self.spec, ctx["workspace"], "teardown", (self.state.get("paths") or {}).get("workspace") or "")):
                    raise RuntimeError(f"{why}; no [[teardown]] command was started, and what the task created may still exist. Set that right in "
                                       f"{ctx['workspace']}, then `ajx run <trial> --runs {self.run_id} --stages {first_place.cleanup_stages(self.state)}`. Or remove yourself what was "
                                       "made, and add --cleaned-by-hand to that command")
                with self._trial_commands():
                    ran = self._teardown_commands(ctx, results)
        except OSError as exc:
            if not results:  # the record comes first: no command was started
                self._teardown_not_run(exc)
            raise
        except KeyboardInterrupt:
            if in_container:
                self.log(f"[{self.run_id}] teardown unfinished: it was interrupted. ajx now removes its container, so "
                         "the commands that ran in it cannot be repeated; resources the task created outside the "
                         "container may still exist: see teardown.json")
            elif self.spec["teardown"]:
                self.log(f"[{self.run_id}] teardown unfinished: it was interrupted and a rerun {rerun} "
                         f"it; resources the task created may still exist{render.follows('; finish it with ', again())}")
            raise
        summary = envcheck.teardown_summary(results, len(self.spec["teardown"]), ran)
        if owed and summary["status"] == "ok":
            summary["status"] = (earlier or {}).get("status") or "skipped"
        if ran and self.spec["teardown"] and "own_done" not in extra:
            left, answered = self._left_behind(ctx)
            if not answered:
                left = left or (earlier or {}).get("left_behind")   # no answer is no "gone"
            if left:
                summary.update(left_behind=left, status="failed" if summary["status"] == "ok" else summary["status"])
                self.log(f"[{self.run_id}] cleanup is not confirmed: {left}")
        if summary["status"] != "ok":
            if self.held_back:
                summary["held_back"] = self.held_back   # its way on is in the workspace: that stays
            summary.update(ended_well=self._ended_well_once(), each_ended_well=bool(self.spec["teardown"]) and not self._not_ended_well())
        self.state["teardown"] = summary

        def still_runs():  # it can still make what the teardown was to remove, and so could one that ended meanwhile
            more = self._strays()
            beside[:] = [name for name in beside if name not in self._gone]
            more = [name for name in more if name not in beside]
            beside.extend(more)
            if beside:
                summary["still_running"] = beside
                if summary["status"] == "ok":
                    summary["status"] = "failed"
            if summary["status"] != "ok":
                summary.update(extra)
            return more

        still_runs()
        try:
            write_record(self.run_dir / "teardown.json", results)
            self.save()  # before the wait below: a stop in it does not undo what has passed
        except OSError as exc:
            raise RuntimeError(f"{len(results)} of {len(self.spec['teardown'])} teardown command(s) ran, but that could not "
                               f"be recorded (a rerun runs them again): {exc}") from exc
        cut = None
        try:
            self._stop_check_leftovers()
        except BaseException as exc:  # noqa: BLE001 - raised below, once the answer is said
            cut = exc
        if still_runs():
            try:
                self.save()
            except OSError as exc:
                cut = cut or RuntimeError(f"the cleanup's answer could not be recorded: {exc}")
        if self.state["teardown"]["status"] == "skipped" and not ran and self.environment_profile:
            self.log(f"[{self.run_id}] teardown skipped: its commands run in {ctx['workspace']}, and that folder is gone, so "
                     "they cannot be run any more. Resources the task created may still exist: look for them and remove "
                     f"them yourself. Then `ajx run <trial> --runs {self.run_id} --stages release,render,archive` gives up "
                     "the environment")
        elif self.state["teardown"]["status"] == "skipped" and not ran:
            folder = shlex.quote(str(ctx["workspace"]))
            self.log(f"[{self.run_id}] teardown skipped: its commands run in {ctx['workspace']}, and that folder is gone. "
                     f"Resources the task created may still exist. If the files can come back (a disk that is not mounted), bring "
                     f"them back first. Else make the folder again (`mkdir -p {folder}`), then `ajx "
                     f"run <trial> --runs {self.run_id} --stages {first_place.cleanup_stages(self.state)}`"
                     + render.teardown_owed(self.state))
        elif held := render.held(self.state)[0]:
            self.log(f"[{self.run_id}] WARNING {'no [[teardown]] command was started: ' if render.not_begun(self.state) else ''}{held}. {again()}{render.teardown_owed(self.state)}")
        elif self.state["teardown"]["status"] != "ok":
            self.log(f"[{self.run_id}] teardown {self.state['teardown']['status']}: resources the task created may "
                     f"still exist; see teardown.json{render.follows(', then ', again())}"
                     + render.teardown_owed(self.state))
        if cut:
            raise cut
        self.keep_output()   # else a cleanup that deleted the file leaves one with only these versions
        env = read_json(self.run_dir / "environment.json", {})
        if self.environment_profile:
            try:
                env["harness_version_after"] = self._harness_facts(ctx, refresh=True)["version_before"]
            except (RuntimeError, ValueError):
                env["harness_version_after"] = None
        else:
            env["harness_version_after"] = given.program_version(self, self.harness.version(), (env.get("harness") or {}).get("version_before"))
        if self.worker_ran:   # a cleanup that comes later says nothing about the product the worker had
            env["product_version_after"] = given.version(self, *self._product_version(ctx), env.get("product_version_before")) if Path(ctx["workspace"]).exists() else None
        try:
            write_record(self.run_dir / "environment.json", env)
        except OSError as exc:
            if not worker_owner.disk_full(exc):
                raise
            # the teardown itself is done and on record
            self.log(f"[{self.run_id}] the versions after the run are not on record: {exc}")

    def stage_normalize(self):
        ctx = self.ctx()
        tel = clean(self.harness.normalize(ctx, "execute"))   # a plugin can parse by itself
        if lost := envcheck.output_lost(self.state):
            tel["limitations"].append(lost)
            for count in ("tool_status", "usage_status"):
                if tel.get(count) == "complete":
                    tel[count] = "partial"
        assign_ids(tel)
        tel["isolation_flags"] = isolation_scan(tel, self.spec, self.state)
        if self.status("execute") != "done":
            tel["limitations"].append(f"execute stage status {self.status('execute')}: evidence may be partial")
        write_json(self.run_dir / "telemetry.execute.json", tel)
        still = self._can_have_it("This stage did not make {} anew: they can still have what was taken out", "journey.md", "asks.json", "asks.md", "final-message.txt", "report.html", "pretty-journey.html")
        if tel.get("left_out"):
            still = (f", and {tel['left_out']} texts of the agent's own log were left out. That log still has them, and ajx does not clean it. To delete it: "
                     f"`rm {shlex.quote(str(tel.get('transcript_path') or ''))}`. Keep telemetry.execute.json, events.jsonl and the digests then: without that log ajx cannot make them whole again{still}")
        if still and (file := taken_out.output_changed(self.run_dir, self.state)):
            self.log(f"[{self.run_id}] NOTE {file}{taken_out.WAS_CHANGED}. So the events and the digest have only what stands there now{still}")
            self._goes("journey.md", "asks.json")
        ex = self.state.get("execute") or {}
        if ex.get("exit_code") and not ex.get("timed_out") and ("error_text" not in ex or not given.withheld(self)):
            ex["error_text"] = given.worker_error(self, self.harness, tel)
        write_text(self.run_dir / "events.jsonl", "".join(
            json.dumps({k: v for k, v in ev.items() if k != "input_raw"}, ensure_ascii=False) + "\n" for ev in tel["events"]))
        verify = read_json(self.run_dir / "verify.json", {})
        environment = read_json(self.run_dir / "environment.json", {})
        self._write_plain("digest.md", build_digest(self.spec, self.cell, self.state, tel, verify, environment))
        self._write_plain("digest.narrator.md", build_digest(self.spec, self.cell, self.state, tel, verify, environment, include_verification=False))

    def _can_have_it(self, said, *names):
        """Of these files, those that are there can have what a person took out of the recorded output. ajx does not look for it."""
        if not (names := [name for name in names if os.path.lexists(self.run_dir / name)]):
            return ""
        render = specmod.name_output(self.spec, f"`ajx run <trial> --runs {self.run_id} --stages render --no-synthesis`")
        places = shlex.quote(str(self.out_dir)) + (" " + shlex.quote(f"{self.out_dir}/runs/") if (self.out_dir / "runs").is_symlink() else "")   # grep passes by a link in it
        return (f". {said.format(', '.join(names))}, and so can an export. `grep -rlF 'part-of-it' {places}` (a part of it in the place of `part-of-it`) names each file "
                f"of these reports that has it. Take it out there first, then {render} makes the pages anew")

    def _goes(self, *names):
        """And they stay on record (cut_again)."""
        if self.reports:
            self.reports.goes(self.run_id, *names)

    def _write_plain(self, name, text):
        """Writes a page without a mark. What a person wrote in the one of before is kept beside it."""
        kept_reports.write_plain(self.run_dir / name, text, self.state.get("pages"))
        self._wrote_page(name)

    def _wrote_page(self, name):
        """Notes in the state how ajx wrote this page: the person can write in it later."""
        with suppress(OSError):
            if wrote_it(os.lstat(self.run_dir / name)):
                self.state.setdefault("pages", {})[name] = kept_reports.page_sums(self.run_dir / name)

    def _write_journey(self, text, provenance):
        header = f"<!-- provenance: {provenance} -->\n"
        self._write_plain("journey.md", header + text.strip() + "\n")
        self.state["journey_provenance"], self.retold = provenance, True
        self.save()

    def stage_narrate(self):
        self._open_home()
        self.remade = True
        ctx = self.ctx()
        tel = read_json(self.run_dir / "telemetry.execute.json")
        if self.status("execute") not in ("done", "interrupted") or tel is None:
            if self._has_journey():
                raise RuntimeError("telemetry.execute.json is missing; the journey of before is kept")
            self._write_journey(
                f"# Journey unavailable\n\nThe task never ran to a recordable stopping point (execute stage status: "
                f"{self.status('execute')}). There is no agent experience to narrate; see state.json and digest.md.",
                JOURNEY_UNAVAILABLE)
            return
        # A good journey is replaced only by a better or an equal one: the worker's own account only by a new own account.
        own = self._has_journey() and str(self.state["journey_provenance"]).startswith("self-narrated")
        if own and (self.state.get("archived") or self.state.get("environment_cleanup")):
            self.log(f"[{self.run_id}] the worker's session is gone, so its own account of before is kept; no model call")
            return
        earlier, earlier_tel = self.state.get("narrate"), read_json(self.run_dir / "telemetry.narrate.json")

        def kept(why):
            self.state["narrate"] = earlier
            if earlier_tel is not None:
                write_json(self.run_dir / "telemetry.narrate.json", earlier_tel)
            self.save()
            return RuntimeError(f"{why}; the journey of before is kept")

        narrator_digest = self.run_dir / "digest.narrator.md"
        digest = (narrator_digest if narrator_digest.exists() else self.run_dir / "digest.md").read_text(encoding="utf-8")
        prompt = reporter.narrate_prompt(self.spec, self.cell, self.run_id, digest)
        self._write_plain("narrate.prompt.md", prompt)
        self.save()   # a kill can come in the call
        proc, text, ntel = None, "", {}
        self.state.pop("narration_failure", None)
        failure = {"category": "resume_unsupported", "message": "the harness does not support session resumption"}
        if self.harness.can_resume:
            failure = {"category": "session_unavailable", "message": "the execution has no resumable session identifier"}
        resumes = self.harness.can_resume and (self.state.get("execute") or {}).get("session_id")
        pages, taken = self.state.get("pages") or {}, ""
        if resumes and (file := taken_out.output_changed(self.run_dir, self.state)):
            taken = file + taken_out.WAS_CHANGED
        elif pages.get("digest.narrator.md") and kept_reports.why_kept(str(narrator_digest), pages):
            taken = "digest.narrator.md was changed after ajx wrote it"
        if resumes and taken:
            resumes = None
            failure["message"] = f"{taken}, and the agent's own session can still have what was taken out"
            self.log(f"[{self.run_id}] the worker is not asked for its journey: {failure['message']}")
        if resumes:
            failure = {"category": "resume_no_result", "message": "the resumed harness returned no narration result"}
            try:
                given.add(self)
                proc = self.harness.narrate(ctx, prompt)
            except Exception as exc:  # noqa: BLE001
                self.log(f"[{self.run_id}] self-narration failed: {known_values.message(exc)}")
                failure = {"category": "resume_error", "message": known_values.error(exc)}
                proc = None
            if proc:
                self.state["narrate"] = proc
                self.save()
                ntel = clean(self.harness.normalize(ctx, "narrate", exclude_message_ids=tel.get("message_ids") or []))
                write_json(self.run_dir / "telemetry.narrate.json", ntel)
                text = (ntel.get("final_text") or "").strip()
                if file := taken_out.output_changed(self.run_dir, self.state):
                    self.log(f"[{self.run_id}] NOTE {file} was changed while the agent told its journey, and its session still had all of it"
                             + self._can_have_it("The journey, the pages made from it, and {} can have what was taken out", "narrate.raw.jsonl", "telemetry.narrate.json"))
                    self._goes("narrate.raw.jsonl", "telemetry.narrate.json")
        rejected = narration_rejection(text, ntel) if proc else None
        if proc and not rejected:
            restriction = proc.get("tools_disabled")
            restriction = "tools disabled" if restriction is True else restriction or "tool restrictions unrecorded"
            self._write_journey(journey_text(text),
                                f"self-narrated: the original task agent, resumed after the task; {restriction}")
            return
        if own:
            why = NARRATION_REJECTED[rejected] if rejected else failure["message"]
            raise kept(f"the worker could not tell its journey again ({why}), and no reporter was asked")
        if proc:
            self.log(f"[{self.run_id}] {NARRATION_REJECTED[rejected]}; falling back to a labeled reconstruction")
            failure = {"category": rejected, "message": NARRATION_REJECTED[rejected]}
            if ntel.get("stop_reason") is not None:
                failure["stop_reason"] = ntel["stop_reason"]
        self.state["narration_failure"] = failure
        self.save()
        try:
            result = reporter.reconstruct(self.spec, self.run_dir)
        except Exception as exc:  # noqa: BLE001
            if self._has_journey():
                raise kept(f"the reporter could not tell the journey again ({known_values.error(exc)})") from exc
            self._write_journey(f"# Journey unavailable\n\nSelf-narration was not possible and the reporter "
                                f"reconstruction failed: {known_values.error(exc)}. The evidence digest is in digest.md.",
                                JOURNEY_UNAVAILABLE)
            raise
        if not result["text"].strip() and self._has_journey():
            raise kept("the reporter returned no text")
        self.state["narrate"] = {**result["proc"], "reconstruction": True,
                                 **({"self_narration_rejected": rejected} if rejected else {})}
        if result["text"].strip():
            reason = _narration_failure_summary(failure["message"])
            self._write_journey(result["text"],
                                "EDITORIAL RECONSTRUCTION by the reporter agent from recorded evidence; the original "
                                f"agent could not narrate ({failure['category']}: {reason}). No recollection is claimed.")
        else:
            self._write_journey("# Journey unavailable\n\nThe reporter returned no text.", JOURNEY_UNAVAILABLE)
            raise RuntimeError("the reporter returned no text")

    def stage_extract(self):
        self.remade = True
        if self.state.get("journey_provenance") == JOURNEY_UNAVAILABLE:
            return reporter.skip_asks(self.run_dir, "no journey to extract from")
        missing = [n for n in ("journey.md", "digest.md") if not (self.run_dir / n).is_file()]
        if missing:
            return reporter.skip_asks(self.run_dir, f"{' and '.join(missing)} missing (narration did not finish)")
        told = not kept_reports.why_kept(str(self.run_dir / "journey.md"), self.state.get("pages"))

        def wrote():
            self._wrote_page("extract.prompt.md")
            self.save()   # a kill can come in the call
        try:
            result = reporter.extract(self.spec, self.run_dir, wrote)
        except KeyboardInterrupt:
            if read_json(self.run_dir / "asks.json", {}).get("later_extraction"):
                self.log(f"[{self.run_id}] the extraction was stopped; the asks of the earlier one are kept")
            raise
        finally:
            if told:   # it can have corrections now
                self._wrote_page("journey.md")
        self.state["extract"] = result["proc"]
        self.save()
        if result.get("failed"):
            raise RuntimeError(result["failed"])
        self.extracted = True

    def _teardown_needs_environment(self):
        """A teardown retry repeats every command, including previously successful environment steps."""
        if not self.environment_profile or not (self.done("prepare") or self.state.get("setup_started")) \
                or self.status("teardown") not in TERMINAL:
            return False
        if not self._teardown_in_environment():
            return False
        return (self.status("teardown") != "done"
                or (self.state.get("teardown") or {}).get("status") != "ok")

    def _teardown_in_environment(self):
        return self._owed_inside or any(cmd.get("location") == "environment" for cmd in self.spec["teardown"])

    def _in_container(self):
        return bool(self.environment_profile) and self.environment_profile["backend"] == "container"

    def _released(self):
        return (self.state.get("environment_cleanup") or {}).get("confirmed") is True

    def _teardown_cut(self):
        """A signal cut a teardown that ran in a container. It is not repeated: the container is removed, or
        was not confirmed removed."""
        return self._in_container() and self._teardown_in_environment() and self.status("teardown") == "interrupted"

    def _stays_cut(self):
        """A cut teardown is not repeated. The exception is an attempt whose setup did not finish: its reruns
        repeat it, unless its container goes."""
        return self.status("teardown") == "interrupted" and (self.done("prepare") or self._teardown_cut())

    def _container_owed(self):
        """An interrupted run could not confirm that its container is gone, and nothing else is left to
        clean up. A teardown that never ran or was killed with ajx comes first. A container that is kept on
        purpose, for a teardown that failed by itself, is not owed."""
        return (self._in_container() and self.state.get("environment") and not self._released()
                and self.state.get("interruption_cleanup")
                and (self.status("teardown") == "interrupted"
                     or self.done("teardown") and not self._teardown_needs_environment()))

    def _log_container(self):
        """Say what became of the container after an interruption."""
        if not self._in_container() or not self.state.get("environment"):
            return
        cleanup = self.state.get("environment_cleanup") or {}
        if not cleanup or cleanup.get("status") == "deferred_teardown" and not self.done("teardown"):
            # A further signal came before the removal began. Without a record nothing would name the container.
            self.state["environment_cleanup"] = {
                "status": "interrupted", "confirmed": False, "backend": "container",
                "name": self.state["environment"].get("name"), "error": "stopped before the container was removed"}
            try:
                self.save()
            except OSError:  # the line below names it all the same
                pass
        if self._released():
            self.log(f"[{self.run_id}] container {self.state['environment'].get('name')} is removed")
        elif left := render.left_container(self.state, self.run_id):
            self.log(f"[{self.run_id}] {left}")

    def stage_release(self):
        """Release the worker after narration; reporting consumes exported evidence."""
        if not self.environment_profile or not self.state.get("environment"):
            return
        if (self.state.get("environment_cleanup") or {}).get("confirmed") is True:
            return
        needed = self._teardown_needs_environment()
        # Someone stopped the teardown: a container kept for a retry would only idle until its lifetime ends.
        cut = self._in_container() and self.status("teardown") == "interrupted"
        with noted_stops():  # a further signal does not cut the removal; it is raised once the result is saved
            gone = getattr(self.runner, "gone", None)  # nothing to keep then
            if needed and not cut and not getattr(self, "_explicit_release", False) and not (gone and gone(self.ctx())):
                result = {
                    "status": "deferred_teardown", "confirmed": False, "backend": self.environment_profile["backend"],
                    "reason": "Task teardown needs its original environment. Retry teardown,release,render,archive; "
                              "explicit release,render,archive discards the environment without confirming task cleanup.",
                    "expires_at": self.state["environment"].get("expires_at"),
                    **({"name": self.state["environment"].get("name")} if self._in_container() else {}),
                }
            else:
                result = self.runner.release(self.ctx())
                if self._in_container() and result.get("confirmed") is not True:
                    result.setdefault("name", self.state["environment"].get("name"))
                elif self._in_container() and needed:
                    result["teardown_repeatable"] = False
            self.state["environment_cleanup"] = result
            self.save()
            environment = read_json(self.run_dir / "environment.json", {})
            environment["environment_cleanup"] = result
            write_record(self.run_dir / "environment.json", environment)
        if result.get("confirmed") is not True:
            raise RuntimeError(f"environment cleanup was not confirmed: {result.get('status', 'unknown')}")

    def stage_measure(self):
        measure_run(self.spec, self.cell, self.run_dir, self.state)

    def stage_render(self):
        render.write_run_json(self.spec, self.cell, self.rep, self.run_dir, self.state, self.harness, self.auth,
                              self.runner)
        for name in ("execute.raw.jsonl", "runner.printed.execute.json"):
            with suppress(OSError):
                if os.lstat(self.run_dir / name).st_mtime_ns > os.lstat(self.run_dir / "events.jsonl").st_mtime_ns and taken_out.output_changed(self.run_dir, self.state) == name:
                    self.log(f"[{self.run_id}] NOTE {name}{taken_out.WAS_CHANGED}, after the events were made from it" + self._can_have_it(
                        "report.html and pretty-journey.html, which are made now, and {} can have what was taken out", "events.jsonl", "digest.md", "journey.md", "asks.json"))
                    self._goes("events.jsonl", "journey.md", "asks.json")
        render.run_report(self.run_dir)

    def _purge_credentials(self, again=False):
        """Purge known files through owned directory fds; defer hooks until confirmed release.
        `again`: do not call the auth plugin's own cleanup a second time."""
        self._refuse_when_held()
        self._look_for_copies()
        paths = self.state.get("paths", {})
        archived = self.state.get("archived") or {}
        owned = self.state.get("owned_paths")
        confirmed = (not self.environment_profile or not self.state.get("environment")
                     or (self.state.get("environment_cleanup") or {}).get("confirmed") is True)
        confirmed = confirmed and not util.worker_may_run(self.state)
        with ExitStack() as descriptors:
            roots, errors, blocked = {}, [], []
            for key in ("config_dir", "home_dir"):
                original = paths.get(key)
                if not original or (owned is not None and original not in owned):
                    continue
                root = archived.get(key) or original
                try:
                    fd = _open_directory_nofollow(root)
                except FileNotFoundError:
                    continue
                except OSError as exc:
                    errors.append(f"{key}: {type(exc).__name__}")
                    if isinstance(exc, PermissionError):
                        blocked.append(root)
                else:
                    descriptors.callback(os.close, fd)
                    roots[key] = (root, fd)
            try:
                if "config_dir" in roots:
                    self._note_renewal(roots["config_dir"][0])
                    if isinstance(self.state.get("given"), dict):   # the last look at the copy: a renewal is known to a later ajx
                        given.add(self)
                # Hooks take filesystem paths, not fds. Never give a still-active worker
                # the opportunity to redirect those paths during unconfirmed release.
                if confirmed and "config_dir" in roots and not errors and not again:
                    self._auth_cleaned = True
                    try:
                        ctx = self.ctx()   # asks the plugin's env(), which can fail too
                        ctx["config_dir"] = roots["config_dir"][0]
                        ctx["home_dir"] = roots["home_dir"][0] if "home_dir" in roots else ""
                        self.auth.cleanup(ctx)
                    except BaseException as exc:
                        errors += [f"{path} may still hold a sign-in; delete it there" for path in
                                   self._auth_cleanup_failed(exc, {key: root for key, (root, _) in roots.items()})]
                        if not isinstance(exc, Exception):
                            raise
            finally:
                # Also runs if an auth hook is interrupted; descriptors stay pinned if a
                # worker replaces a root, ancestor, or descendant with a symlink.
                for key, (root, fd) in roots.items():
                    try:
                        _purge_credential_tree(fd)
                    except OSError as exc:
                        errors.append(f"{key}: {type(exc).__name__}")
                        if isinstance(exc, PermissionError):
                            blocked.append(root)
            if blocked:
                more = [error for error in errors if not error.endswith(": PermissionError")]
                raise RuntimeError(
                    "ajx looks for sign-in files in the worker's folders before it stores them, and is refused in "
                    f"{', '.join(blocked)} (permission denied). To finish: `{self._take_back(*blocked)}`, then run the trial again "
                    "(what the agent wrote there is read again with `--stages normalize,measure,render,archive`)"
                    + (f". Also: {'; '.join(more)}" if more else ""))
            if errors:
                raise RuntimeError(f"credential purge could not safely complete: {'; '.join(errors)}")

    def _note_renewal(self, config_dir):
        """Say it at once when Codex renewed the sign-in in the worker's copy."""
        note = util.note_renewal(self.auth, config_dir)
        if note:
            self.log(f"[{self.run_id}] SIGN-IN: {note}")

    def _leave_no_sign_in(self):
        """The last act of a run, however it ends: also after an error of ajx's own, a failed archive, or with
        --keep-workspace. The stages remove the copy in good order; this is for all the ways past them."""
        held = False
        try:
            self._purge_credentials(again=self._auth_cleaned or bool(self.state.get("archived")))
        except held_sign_in.SignInHeldError:
            held = True
        except Exception as exc:  # noqa: BLE001
            if self.state.get("sign_in_copied") is not False:
                self.log(f"[{self.run_id}] a copy of the sign-in may still be in "
                         f"{(self.state.get('paths') or {}).get('config_dir')}; delete it there: {known_values.message(exc)}")
            elif self.status("archive") != "error":  # that one has said it
                self.log(f"[{self.run_id}] ajx copied no sign-in, but could not look for one that the worker may have left: {known_values.message(exc)}")
        if not held and ((self.state.get("teardown") or {}).get("status") == "ok" or self.done("teardown") and not self._cleans_up()):
            try:
                self._remove_host_context()  # with --keep-workspace no archive does it; a failed teardown needs it again
            except (OSError, RuntimeError) as exc:
                self.log(f"[{self.run_id}] a sign-in made by a host command may still be in "
                         f"{self.state.get('host_dir') or self.run_dir / 'host-environment'}; delete it there: {exc}")
        held_sign_in.tell_held_calls(self.run_dir)
        for scratch in _reporter_folders(self.run_dir):  # a killed ajx left it; this run holds the lock
            def log(line):
                self.log(f"[{self.run_id}] {line}")
            if held_sign_in.hold_left_call(self.spec, scratch):
                continue
            _note_reporter_renewal(self.spec, scratch / "config")
            _purge_reporter_copy(scratch, log)
            purge_left_reporter_folders(self.spec, scratch, log)

    def _remove_host_context(self):
        """The home and config folders of the commands that ran on the host (environments.host_env)."""
        for host_context in (self.run_dir / "host-environment",
                             Path(not self.copied and self.state.get("host_dir") or self.run_dir / "none")):
            if self.environment_profile and host_context.exists():   # the first is that of an older ajx
                if host_context.is_symlink():
                    raise RuntimeError("host check context was replaced by a symlink; refusing to archive it")
                try:
                    _remove_own_tree(host_context)
                except OSError as exc:
                    raise RuntimeError(f"could not remove {host_context}, the private home of your checks: {exc}. Everything else "
                                       f"is in place. To finish: `{self._take_back(host_context)}`, then run the trial again") from exc

    def _cleans_up(self):
        """The trial has a [[teardown]], or it had one when the attempt ran, and that is not confirmed."""
        return bool(self.spec["teardown"] or any(self._owed_teardown()))

    def _still_needed(self):
        """What has not finished yet and runs in the workspace: it can need what is not kept with the reports."""
        waits = []
        if self.spec["verify"] and self.status("execute") in TERMINAL and self.status("verify") != "done" \
                and not self._checks_refused():  # one that is not asked again, because its cleanup ran, needs nothing
            waits.append("verify")
        if (self.state.get("setup_started") or self.status("execute") in TERMINAL) \
                and (self.state.get("teardown") or {}).get("status") != "ok" and self._cleans_up() \
                and (not render.teardown_gone(self.state) or self.state.get("workspace_promised") is True):
            waits.append("teardown")
        return waits

    def _not_kept(self, workspace):
        """The paths of the workspace that leftout.left_out finds for this attempt."""
        origins = {f".ajx-mounts/{i}": mount["source"]
                   for i, mount in enumerate((self.state.get("environment") or {}).get("mounts") or [])
                   if mount.get("access") == "write"}
        fixture = self.spec["task"]["fixture_dir"]
        if fixture and (os.path.isdir(fixture) or self.state.get("fixture_in_git") is not False):   # gone, it had no git to ask
            origins[""] = fixture
        leaves_out = specmod.fixture_leaves_out(self.spec) if "" in origins else lambda folder, names: ()
        os.scandir(os.path.join(workspace, ".")).close()  # one that is closed: git would only give no answer
        return leftout.left_out(workspace, origins, lambda folder, name: bool(leaves_out(folder, [name])))

    def _waits_at(self):
        """The workspace when it is still at its first place and an archive can take it."""
        home, saved = self._live_root("workspace"), (self.state.get("archived") or {}).get("workspace")
        if not home or not os.path.isdir(home) or os.path.islink(home) or self.copied or saved and saved != home:
            return ""
        return home

    def _compare_workspace(self, stages):
        """Find what the person changed since the last command: see leftout.changed_folder."""
        if (self.state.get("environment_cleanup") or {}).get("status") == "deferred_teardown":
            self.state["workspace_promised"] = True   # ajx said that it stays until the teardown ended well: also when a retry finds the container gone
        if stages and "teardown" not in stages and ("archive" in stages or "release" in stages):   # the person gives that teardown up
            self.state.pop("workspace_promised", None)
        if changed := self._changed_since(self.state.get("workspace_seen")):
            self.state["workspace_changed"] = changed
        self.state.pop("workspace_seen", None)
        self._compared = True   # only now: a stop before this leaves the last note as it was
        if changed:
            with suppress(OSError):   # _last_save tries again
                self.save()

    def _changed_since(self, seen):
        """The names that the person changed since `seen` was noted, with those of earlier commands; True: ajx cannot tell."""
        home, changed = self._waits_at(), self.state.get("workspace_changed") or []
        if not home or changed is True:
            return changed
        if seen is None:
            return True
        had = set(changed)
        try:
            return [*changed, *(key for name in self._not_kept(home) if os.path.basename(name) != ".DS_Store"
                                and (key := leftout.in_state(name)) not in had and seen.get(key) != leftout.look(home, name))]
        except (leftout.GitSilent, OSError):
            return True

    def _note_workspace(self):
        """Write down how what is not kept looks when a command ends."""
        home = self._waits_at()
        if not self._compared or not home or not self.status("prepare") or self.state.get("workspace_changed") is True:
            return
        with suppress(leftout.GitSilent, OSError):
            self.state["workspace_seen"] = {leftout.in_state(name): leftout.look(home, name) for name in self._not_kept(home)}
            self.save()

    def _move_changed(self, workspace, names, copies):
        """Take what the person changed out of the workspace before the rest of `names` goes, which is returned. Not with the
        copies of a sign-in that the worker made there: they go first."""
        changed = self.state.get("workspace_changed")
        if not changed:
            return names
        for name in copies:
            if os.path.lexists(os.path.join(workspace, name)):
                _drop(os.path.join(workspace, name))
        copies, changed = set(copies), changed if changed is True else set(changed)
        moved = [name for name in names if name not in copies and (changed is True or leftout.in_state(name) in changed)]
        if moved:
            to = leftout.make_changed_folder(workspace, self.state)
            self.save()   # before anything is in it: a stop can come at any time
        for name in moved:
            at = os.path.join(to, name)
            if os.path.lexists(at) and not (name == ".gitignore" and owncopy.small_text(at) == util.IGNORE_ALL):
                raise OSError(errno.EEXIST, "is there already", at)
            os.makedirs(os.path.dirname(at), 0o700, exist_ok=True)
            try:
                leftout.move_out(os.path.join(workspace, name), at)
            except OSError:
                with suppress(OSError):
                    os.rmdir(to)   # when nothing is in it
                raise
            util.own_folder(to, ours=True)   # git leaves it out: a .env can be in it
        if moved:
            why = "ajx cannot tell whether you changed it" if changed is True else "you or a program changed it there since ajx last worked in it"
            self.log(f"[{self.run_id}] not deleted, as {why}: {leftout.listing(moved)}. It is now in {to} and can hold secrets; "
                     "keep what you need of it, then delete that folder")
        gone = copies.union(moved)
        return [name for name in names if name not in gone]

    def _leave_out(self, copies=(), alike=(), unread=()):
        """Take out of the workspace what is not kept with the reports (leftout.py), and say so once. True: that
        could not be done, so the whole workspace stays where it is, outside the reports."""
        paths = self.state.get("paths") or {}
        workspace = paths.get("workspace")
        self.state.pop("workspace_waits", None)
        if not self._live_root("workspace") or not os.path.isdir(workspace) or os.path.islink(workspace):
            return False
        problem, then = "take out what your git ignores", ""
        try:
            try:
                names = self._not_kept(workspace)
            except OSError as exc:  # perhaps a file the worker itself closed to everybody
                if not isinstance(exc, PermissionError) or not _unlock_tree(workspace):
                    raise
                names = self._not_kept(workspace)

            def goes(path):
                return any(path == name or path.startswith(name.rstrip("/") + "/") for name in names)
            names = [*names, *(path for path in copies if not goes(path))]
            waits = self._still_needed() if names or (self.state.get("teardown") or {}).get("held_back") else []
            if self._check_waits() and "verify" not in waits:
                waits = ["verify", *waits]
            if waits:
                self.state["workspace_waits"] = waits
                self.save()
                if self._check_waits():
                    raise RuntimeError(f"the workspace stays at {workspace} until the waiting check is made: {self.state['checks_wait']}")
                if not names:
                    raise RuntimeError(f"the workspace stays at {workspace} until its teardown ended well")
                if render.teardown_gone(self.state):
                    raise RuntimeError(
                        f"{' and '.join(waits)} did not finish well, and the container is gone, so it cannot be repeated. The workspace stays at "
                        f"{workspace}, with the files that are not kept with the reports ({leftout.listing(names)}). Remove yourself what the attempt "
                        f"made, then run `ajx run <trial> --runs {self.run_id} --stages {leftout.BY_HAND}`. These files are deleted then, but "
                        f"those that you change or add first go to {leftout.changed_folder(workspace)}")
                raise RuntimeError(
                    f"{' and '.join(waits)} did not finish well and may need files that are not kept with the reports "
                    f"({leftout.listing(names)}), so the workspace stays at {workspace} until then. Run "
                    f"`ajx run <trial> --runs {self.run_id} --stages {','.join(waits)},render`. These files are deleted then, but "
                    f"those that you change or add first go to {leftout.changed_folder(workspace)}")
            self._no_check_waits()   # the workspace goes
            if alike or unread:   # also what git ignores: it would be deleted
                why = f"{leftout.listing(alike)} looks like one that ajx does not know" if alike else f"{leftout.listing(unread)} cannot be read"
                problem = "rule out that a Codex sign-in is in it"
                if not alike:
                    raise PermissionError(errno.EACCES, why, workspace)
                foreign = check_truth.first_foreign(workspace) is not None  # the person cannot move a file out of root's folder
                first = f" run `{self._take_back(workspace)}`," if foreign else ""
                then = f". To keep the rest,{first} take that out and run `ajx run <trial> --runs {self.run_id} --stages archive,render`"
                raise OSError(0, why, workspace)
            for name in self._move_changed(workspace, names, copies):
                _drop(os.path.join(workspace, name))
        except (leftout.GitSilent, OSError) as exc:
            reason = f"{exc.filename}: {exc.strerror}" if isinstance(exc, OSError) else exc
            if isinstance(exc, PermissionError):
                then = (f". To keep it after all: `{self._take_back(workspace)}`, then run "
                        f"`ajx run <trial> --runs {self.run_id} --stages archive,render`")
            self.log(f"[{self.run_id}] the workspace is not kept with the reports, because ajx could not {problem} ({reason}). "
                     f"It stays at {workspace} and can hold secrets; delete it when you do not need it{then}")
            return True
        if names:
            self.state["left_out"] = sorted({*(self.state.get("left_out") or []), *map(leftout.in_state, names)})
            self.save()
            self.log(f"[{self.run_id}] not kept with the reports, as it can hold secrets: {leftout.listing(names)}. The worker "
                     "and the checks had all of it; --keep-workspace keeps it, outside the reports")
        return False

    def _kept_files(self):
        """The files of the agent's home and config folder that a report is made from, per folder and relative to it."""
        named = [str(path) for path in self.harness.transcripts(self.ctx())]
        for name in ("telemetry.execute.json", "telemetry.narrate.json"):
            named.append(str((read_json(self.run_dir / name) or {}).get("transcript_path") or ""))
        kept = {}
        for key in ("config_dir", "home_dir"):
            roots = [r for r in ((self.state.get(k) or {}).get(key) for k in ("paths", "archived")) if r]
            kept[key] = {path[len(root) + 1:] for path in named for root in roots if path.startswith(root + "/")}
        return kept

    def stage_archive(self):
        """Move the workspace, and what a report is made from of the agent's home and config folder, under the
        run dir so later workers cannot discover them; remove the rest of both, which can hold any sign-in;
        drop package caches; repoint evidence paths."""
        self._stop_check_leftovers()  # a stop can come before the teardown began
        self._drop_workspace_link()  # left by an ajx that was killed while it asked checks again
        if self._setup_cut() and (self.state.get("teardown") or {}).get("status") != "ok" \
                and not render.teardown_gone(self.state):
            self._purge_credentials()
            raise RuntimeError("setup may have changed resources and teardown is not confirmed; "
                               "retaining original paths for cleanup")
        paths = self.state.get("paths", {})
        moved = dict(self.state.get("archived") or {})
        # A confirmed release is durable; archiving no longer needs the backend to be available.
        cleanup = self.state.get("environment_cleanup") or {}
        try:
            if self.environment_profile and self.state.get("environment") and cleanup.get("confirmed") is not True:
                self.stage_release()
        except BaseException as exc:
            # Keep the original ownership and paths for retry, but never retain known
            # staged credentials just because the backend cannot confirm release.
            try:
                self._purge_credentials()
            except BaseException as cleanup_exc:
                exc.add_note(f"Credential purge also failed: {type(cleanup_exc).__name__}")
            raise
        copied = held_sign_in.content(os.path.join(self._live_root("config_dir"), "auth.json"))   # Codex can have renewed it
        self._found = None
        self._purge_credentials()
        self.state["workspace_kept"] = False   # see _keeps
        older_tried = self.state.setdefault("archive_tried", False)   # see _take_over_older

        def holds(target, src):
            """The older ajx copied first and then removed the original piece by piece."""
            return older_tried and _tree_covers(target, src, same=True)

        left, differs, unpruned = [], [], []
        kept_files = self._kept_files()
        old_copy = str(self.run_dir / "workspace")   # stays as it is; what changed in the original since is told, not taken out
        stays = not (moved.get("workspace") == old_copy and os.path.isdir(old_copy) and not os.path.islink(old_copy)) \
            and not holds(old_copy, paths.get("workspace") or "") and self._leave_out(*(self._found or self._sign_in_copies(copied)))
        for key, dest in (("workspace", "workspace"), ("config_dir", "harness-config"), ("home_dir", "agent-home")):
            src = paths.get(key)
            if key == "workspace" and (first_place.their_folder(self.state) or _holds_files(src or "") and not self._live_root(key)):   # or killed before it was noted as ajx's
                self.log(f"[{self.run_id}] archive: {src} stays as it is. It is not the folder that ajx took into the reports, or ajx cannot "
                         "tell, so it is yours. Keep what you need of it, then delete it")
            if key == "workspace" and src and not moved.get(key) and not os.path.lexists(self.run_dir / dest) and self._lost(src):
                self.log(f"[{self.run_id}] archive: the worker's files are gone, nothing was kept: {src} did not exist any more")
            if not src or not self._live_root(key):
                continue
            target = str(self.run_dir / dest)
            if not Path(src).exists():
                if older_tried and not moved.get(key) and os.path.isdir(target) and not os.path.islink(target) \
                        and older.copied(self.state.get("archive_error"), src, self.run_dir):
                    moved[key] = target   # the person removed what the older ajx could not
                    self.log(f"[{self.run_id}] archive: {src} is gone; the copy that an older ajx made of it is in {target}")
                continue
            if key == "workspace" and stays:
                moved[key] = src
                continue
            if key in kept_files:
                try:
                    fd = _open_directory_nofollow(src)
                    try:
                        kept = _prune_tree(fd, kept_files[key])
                    finally:
                        os.close(fd)
                    if not kept:
                        os.rmdir(src)
                        continue
                except OSError as exc:
                    unpruned.append(f"{src} ({f'{exc.filename}: ' if exc.filename else ''}{exc.strerror or exc})")
                    continue
            # A recorded copy is complete: an earlier archive made it and then could not
            # remove the original. What is left of that original must never replace it.
            # (prepare clears the record, so it always belongs to these originals.)
            copied = bool(moved.get(key)) and os.path.isdir(target) and not os.path.islink(target)
            if key == "workspace" and not copied:   # before it is there: from now on it lies in the open folder of the reports
                self._hold_run_dir()
                self._close_workspace(src)
            if not copied and holds(target, src):
                copied = True
                self.log(f"[{self.run_id}] archive: {target} holds all that is left in {src}; kept it")
            if not copied:
                if os.path.lexists(target):
                    # A copy the state does not know. Remove it only when nothing is in it
                    # that the folder coming in lacks (a retried prepare); else keep it. A name
                    # is not enough: it can be the result of another worker.
                    if _tree_covers(src, target):
                        _remove_own_tree(target)
                    else:
                        aside = _free_name(f"{target}.previous-")
                        _rename_own_tree(target, aside)
                        self.state["archive_kept"] = [*(self.state.get("archive_kept") or []), aside]
                        self.save()
                        self.log(f"[{self.run_id}] archive: an earlier copy holds files the folder coming in lacks "
                                 f"or has otherwise; kept it as {aside}")
                try:
                    try:
                        copied = _move_tree(src, target, closed=key == "workspace")
                    except OSError:  # perhaps a file the worker itself closed to everybody
                        if not _unlock_tree(src):
                            raise
                        copied = _move_tree(src, target, closed=key == "workspace")
                except OSError as exc:  # shutil.Error is an OSError
                    if key == "workspace":
                        self._open_workspace(src)
                    message = f"could not move {src} into the run folder: {exc}. That folder is untouched."
                    if isinstance(exc, PermissionError) or "Permission denied" in str(exc):
                        message += f" To finish: `{self._take_back(src)}`, then run the trial again."
                    if left or differs or unpruned:
                        message += " Also: " + _archive_left_message(self.run_id, left, differs, unpruned, older_tried)
                    raise RuntimeError(message) from exc
            if key == "workspace":   # a copy of one that belongs to another user now, who alone could close it
                self._close_workspace(target)
            if moved.get(key) != target:
                moved[key] = target
                self.state["archived"] = dict(moved)
                if key == "workspace" and copied:   # see first_place.their_folder
                    self.state["workspace_left"] = first_place._mark(src)
                self.save()  # Keep moved evidence findable even if a later cleanup step fails.
            if copied and not _tree_covers(target, src, same=True):
                differs.append(f"{src} (copy: {target})")
            elif copied:
                try:
                    if os.path.islink(src):
                        os.unlink(src)
                    else:
                        shutil.rmtree(src)
                except OSError as exc:
                    reason = "permission denied" if isinstance(exc, PermissionError) else str(exc)
                    left.append(f"{src} ({reason}; copy: {target})")
        if paths.get("cache_dir") and Path(paths["cache_dir"]).exists() \
                and (self.state.get("owned_paths") is None or paths["cache_dir"] in self.state["owned_paths"]):
            half = os.path.join(paths["cache_dir"], _COPY_BEGUN)
            if not os.path.isdir(half) and self.status("prepare") == "interrupted":
                half = os.path.join(paths["cache_dir"], "workspace")   # as an older ajx named it
            if _holds_files(half) and not self._copied_here:
                self.log(f"[{self.run_id}] ajx did not finish the copy of your starting files. What it had copied stays at {half}, with "
                         "all that you changed there. It can hold secrets; keep what you need of it, then delete it")
            else:
                with suppress(OSError):
                    _remove_own_tree(paths["cache_dir"])  # a Go module cache is read-only
        self._drop_workspace_parent()
        self._remove_host_context()
        if not os.path.lexists(paths.get("workspace") or ""):   # what comes there now is the person's
            self.state.pop("workspace_left", None)
        self.state["archived"] = moved
        self.save()
        # evidence pointers recorded before the move
        for name in ("telemetry.execute.json", "telemetry.narrate.json", "run.json"):
            data = read_json(self.run_dir / name)
            if not data:
                continue
            changed = False
            for holder, key in ((data, "transcript_path"), (data.get("evidence") or {}, "transcript_path")):
                old = holder.get(key)
                for root in ("config_dir", "home_dir"):
                    if old and paths.get(root) and old.startswith(paths[root]) and moved.get(root):
                        holder[key] = moved[root] + old[len(paths[root]):]
                        changed = True
            if changed:
                write_record(self.run_dir / name, data)
        if left or differs or unpruned:
            raise RuntimeError(_archive_left_message(self.run_id, left, differs, unpruned, older_tried))

    # ------------------------------------------------------------------ driver

    def _cleanup_interrupted(self, stage, keep_workspace, prepared=False):
        """Try each cleanup step once; keep failed release recoverable and the interruption intact.
        `prepared`: prepare had finished when the stop came before the worker started, so teardown runs.
        It runs too once a [[setup]] command was started: what setup made must be torn down."""
        cleanup = self.state["interruption_cleanup"] = {"stage": stage, "at": now(), "steps": {}}

        def attempt(name, action):
            tracked = name in STAGES and name != stage
            try:
                if tracked:
                    self._begin(name)
                self._gate.open = name != "release"  # nothing cuts the removal
                action()
                self._gate.open = False
            except BaseException as exc:
                self._gate.open = False
                result = {"status": "error" if isinstance(exc, Exception) else "interrupted",
                          "error": known_values.error(exc)}
                if name == "release" and self._released():
                    result = {"status": "done"}  # the signal did not cut the removal
            else:
                result = {"status": "done"}
            cleanup["steps"][name] = result
            if name == "teardown" and result["status"] == "error":
                self.log(f"[{self.run_id}] teardown failed: {result['error'].partition(': ')[2]}")
            try:
                if tracked:
                    self.mark(name, **result)
                else:
                    self.save()
            except OSError:  # the next step is owed all the same; _last_save tries again and says so
                pass

        def released():
            return (not self.environment_profile or not self.state.get("environment")
                    or (self.state.get("environment_cleanup") or {}).get("confirmed") is True)

        try:
            # Harness.run reaps an interrupted launch and cancels container workers.
            # A completed execution can still have descendants retained for verification.
            attempt("stop_processes", self._ensure_worker_stopped)
            if (prepared or self.state.get("setup_started") or self.done("prepare") and self.status("execute") in TERMINAL) \
                    and not self.done("teardown") and not self._stays_cut() and stage != "teardown":
                attempt("teardown", self.stage_teardown)
            # A removal that just failed is not tried twice: with a silent Docker that doubles the wait.
            just_failed = stage == "release" and (self.state.get("environment_cleanup") or {}).get("status") == "failed"
            if not released() and not just_failed:
                attempt("release", self.stage_release)
            if not keep_workspace and self.state.get("paths"):
                # A teardown that is done has ended the worker first, also when a signal cut the step before it.
                if "done" not in (cleanup["steps"]["stop_processes"]["status"],
                                  (cleanup["steps"].get("teardown") or {}).get("status")):
                    self.mark("archive", "error", error="the worker is not confirmed stopped; keeping the "
                              "workspace where it is")
                elif released():
                    attempt("archive", self.stage_archive)
                elif stage != "archive":
                    self.mark("archive", "error", error="environment release was not confirmed; "
                              "retaining original owned paths for cleanup retry")
        finally:
            if not self.done("archive"):
                # Failed release and --keep-workspace retain evidence roots, never copied auth.
                attempt("credentials", self._purge_credentials)
            if not keep_workspace:
                self._files_left()
            self._preflight_cleaned()

    def _take_over_older(self):
        """From here on this ajx records the containers of an attempt that an older one began."""
        ex = self.state.get("execute")
        if isinstance(ex, dict) and ex and not older.worker(self.state, self.run_dir):
            ex.setdefault("runner_stop", None)
        # Every ajx since v1.2.3 writes archive_tried when it begins to archive. An archive that failed without it was
        # the older ajx's: what is left of the original can be less than its copy.
        # An older one that prepared again after this ajx kept its keys, but made a new run_token.
        if not older.key_known(self.state, "archive_tried") and self.status("archive") not in (None, "done"):
            self.state["archive_tried"] = True
            self.state["archive_error"] = self.state["stages"]["archive"].get("error")
        if not self._older_owes and not older.key_known(self.state, "preflight_made"):
            self.state.pop("preflight_made", None)   # it may have run [[setup]] since
        if self.state.get("run_token"):
            self.state["prepare_token"] = self.state["run_token"]

    def _detect_interrupted(self):
        # A stage that still runs was cut by a kill: since when, and when that was found. A command of the trial may
        # have written a file in that time (inputfiles._CommandTimes), whatever becomes of the stage's mark.
        self._take_over_older()
        for record in [] if self.copied else self.run_dir.glob("*.process.json"):
            if record != self.process_record:   # a model call that a killed ajx left at work: this one would run beside it
                for one in cut_docker.of_record(record):
                    self._note_stray(one)
                self._container_back(record)
                end_call(record, self.ctx())
        before = self.state["cut"] if isinstance(self.state.get("cut"), list) else []
        known = [c[0] for c in before if isinstance(c, list) and len(c) == 2]   # a cleanup leaves a cut verify as it was
        cut = [[self.state["stages"][stage].get("at"), now()] for stage in ("prepare", "verify", "teardown")
               if self.status(stage) == "running" and self.state["stages"][stage].get("at") not in known]
        if cut:
            self.state["cut"] = [*before, *cut]
            self.save()
        if (self.environment_profile or self.state.get("setup_started")) and self.status("prepare") == "running":
            self.mark("prepare", "interrupted", note="ajx stopped during preparation; keeping the original "
                                                     "owned paths and environment for cleanup without replay",
                      started_at=None)   # when it was cut is not known: see "cut"
            self.log(f"[{self.run_id}] prepare was interrupted; cleaning up the recorded attempt")
        if self.status("teardown") == "running" and (self.state.get("teardown") or {}).get("status") == "ok":
            self.mark("teardown", "done")  # every command had passed; only the mark of its end is missing
        killed = "running" in map(self.status, ("execute", "verify", "teardown"))
        if self.status("execute") == "running":
            self._end_worker(recovery=True)
            self._end_recorded_container()
            ex = self.state.get("execute") or {}
            # When the task ended is not known: this is only when somebody looked. Its owner saw it, but of a container only
            # the docker client.
            from . import abandoned   # it imports this module
            task = {} if ex.get("stopped_at") or abandoned.contained(self.run_dir, self.state) else worker_owner.recorded_task(self.process_record)
            self.state["execute"] = {**ex, **task, "stop_reason": "interrupted", "interrupted": True}
            self.mark("execute", "interrupted", note="ajx was not running when this run was resumed; the worker "
                                                     "may have been killed or finished unobserved")
            self.log(f"[{self.run_id}] execute was interrupted; keeping its evidence, not re-running the task")
        elif self.status("execute") == "done" and self.status("teardown") not in TERMINAL and not self.state.get("worker_cleanup"):
            # The worker ended by itself in an earlier run (--stages prepare,execute). What it left stays
            # up for the checks, as in one run; teardown ends it. (Not when teardown was cut: a rerun does not
            # repeat that one.)
            pass
        elif self.status("execute") in TERMINAL and (not util.worker_settled(self.state) or (self.run_dir / "runner.container.json").exists()):
            self._end_worker()  # ajx was killed before teardown, or could not confirm the stop
            self._end_recorded_container()
        if killed and (said := compose_name.counts_as_workers(self.spec)):   # the cleanup comes next, and not each person asked for the status
            self.log(f"[{self.run_id}] {said.strip()}")

    def worker_left(self):
        """_detect_interrupted has a worker of this attempt to end, or its container."""
        execute, cleanup = self.status("execute"), self.state.get("worker_cleanup")
        if self.copied or execute == "done" and self.status("teardown") not in TERMINAL and not cleanup:   # what it left stays up for the checks
            return False
        return execute == "running" or execute in TERMINAL and (not util.worker_settled(self.state) or (self.run_dir / "runner.container.json").exists())

    def _end_recorded_container(self):
        """A container that is still on record, also when no stage is left to run or the cleanup is refused."""
        try:
            self._stop_runner_worker()
        except RuntimeError as exc:
            raise ProcessRecoveryError(self.run_id, exc) from None

    def _ready(self, stage):
        if stage == "execute":
            return self.done("prepare")
        return all(self.status(p) in TERMINAL for p in PREREQS.get(stage, ()))

    def _skip(self, stage):
        st = self.status(stage)
        if stage == "prepare" and self.environment_profile and st in TERMINAL:
            return True  # A failed owned attempt is evidence, not permission to allocate a replacement.
        if stage == "prepare" and st == "interrupted":
            return setup_may_have_run(self.spec, self.state)  # cut before any setup: as after a kill, it is prepared again
        if st == "interrupted" and (stage in REDO_WHEN_INTERRUPTED or stage == "archive"):  # archive can always be repeated
            return False  # e.g. Stop during reporting: finish the report instead of leaving it half written
        if stage == "extract" and self._asks_owed() or stage == "narrate" and self._journey_owed():
            return False
        return st in ("done", "interrupted") or (stage == "execute" and st == "error")

    def _left_to_do(self):
        """The stages that a plain rerun of this attempt, which began, still does."""
        ran, left = self.status("execute"), []
        for stage in STAGES:
            if self._skip(stage) or not ran and stage not in ("teardown", "archive"):   # no worker comes any more, only the cleanup
                continue
            if stage == "verify" and self._checks_refused():
                continue
            if stage == "archive" and not self.status(stage) and self.state.get("workspace_kept") is not False:   # --keep-workspace
                continue
            left.append(stage)
        return left

    def _asks_owed(self):
        """The extract stage reads done, but it holds no answer and there is a journey to ask about. An older ajx
        called a failed extraction done, also when only the journey was told again later."""
        return _asks_failed(self.run_dir) and self._has_journey()

    def _journey_owed(self):
        """Narrate reads done, but the reporter had returned no text. An older ajx called that done."""
        return self.status("execute") in ("done", "interrupted") and (self.run_dir / "telemetry.execute.json").is_file() \
            and self.state.get("journey_provenance") == JOURNEY_UNAVAILABLE

    def _has_journey(self):
        """A journey is told, by the worker or by the reporter."""
        return self.state.get("journey_provenance") not in (None, "", JOURNEY_UNAVAILABLE) \
            and (self.run_dir / "journey.md").is_file()

    @docker_guard.attempt
    def go(self, stages=None, keep_workspace=False):
        """A stop is raised where it lands while the gate is open. Who catches it closes the gate with the first
        statement, a plain assignment: Python runs no signal handler between the two. While ajx answers the
        stop, a further one cuts only a clean-up step that runs, never the removal of the container
        (_cleanup_interrupted opens the gate for a step). Elsewhere it is only noted: it must not end the clean-up.
        The raise itself does not close the gate: Python can drop it, in a __del__ for one."""
        if not self.status("execute"):  # before anything is marked: the attempt can still start
            try:
                if self.done("prepare") and (not stages or "execute" in stages):
                    self._has_room()
                elif self.status("prepare") not in TERMINAL and (not stages or "prepare" in stages):
                    # In the folder above: a run folder that holds something and no state is refused.
                    try:
                        self._room_in(self.out_dir)
                    finally:
                        worker_owner.drop_room(self.out_dir)
            except RuntimeError as exc:
                raise OSError(str(exc)) from None
        self._gate.open = True
        try:
            with noted_stops(self._gate):
                return self._go_recorded(stages, keep_workspace)
        finally:
            if self.crowd:
                self.crowd.leaves(self)

    def _go_recorded(self, stages, keep_workspace):
        ended = False
        self._take_up_sign_ins()
        try:
            try:
                try:
                    state = self._go(stages, keep_workspace)
                finally:
                    self._note_workspace()
                    self._close_home()
                    if (names := self._beside_new()) or self.state.get("left_beside") and self._beside_before is not None:
                        self.state["left_beside"] = names
                        with suppress(OSError):
                            self.save()
                    if "run_dir_mode" in self.state and not self._checks_owed():   # given up, or refused: nothing runs in the saved folder any more
                        self._close_archived()
                ended = True
            except BaseException:
                try:
                    self._project_closes()
                    self._sync_run_record()
                except Exception as exc:  # preserve the original interruption/failure
                    self.log(f"[{self.run_id}] final run.json update failed: {known_values.message(exc)}")
                try:
                    self._last_save()
                except OSError:
                    pass
                raise
            self._project_closes()
            self._sync_run_record()
            self._last_save()
            return state
        finally:
            try:
                self._stop_check_leftovers()  # when no teardown followed the checks
            finally:
                with noted_stops():  # a stop waits until the copy is gone
                    # Who runs stage by stage needs the sign-in once more: narrate resumes the agent's session.
                    if self.ends_only:
                        pass   # this process goes on with the attempt, or _end_cut does it
                    elif not (ended and stages and "archive" not in stages and self.done("prepare")
                              and self.status("narrate") not in TERMINAL):
                        self._leave_no_sign_in()
                    elif not self.state.get("archived"):   # the process of the next stages would not know it
                        self._note_renewal((self.state.get("paths") or {}).get("config_dir") or "")
                    if not self.ends_only:
                        self._sign_ins_checked()

    def _go(self, stages=None, keep_workspace=False):
        if self.spec.get("_cleanup_only") and not cleanup_only(stages):
            raise specmod.SpecError("saved cleanup profiles allow only teardown, release, render and archive")
        # A release-only request explicitly disposes of the environment. A teardown retry
        # that also names release must still retain the environment if that retry fails.
        self._explicit_release = bool(stages and "release" in stages and "teardown" not in stages)
        self._note_older_shell()   # before anything changes the attempt
        self._detect_interrupted()
        if "run_dir_mode" in self.state:   # left by an ajx that was killed
            self._close_archived(self._checks_owed())
        if self.ends_only:
            return self.state
        self._checks_ran = bool(self.status("verify"))  # a killed ajx could not end what its checks started
        if stages:
            unknown = [s for s in stages if s not in STAGES]
            if unknown:
                raise ValueError(f"unknown stage(s) {unknown}; stages are {list(STAGES)}")
        self.refuse_values(stages)
        other_shell.accept(self)
        self._close_home()   # left open by an ajx that was killed
        if "workspace_left" in self.state and not os.path.lexists(self.state["paths"]["workspace"]):   # the person removed the original: what comes there now is theirs
            del self.state["workspace_left"]
            self.save()
        first_place.use(self, stages)
        self._compare_workspace(stages)
        self._keeping = keep_workspace = self._keeps(stages, keep_workspace)
        self._cleanup_counts(stages, keep_workspace)
        if self.status("prepare") in TERMINAL and self._setup_cut():
            if stages and "teardown" in stages:
                self.state["stages"].pop("teardown", None)  # asked for by name: repeat it, also when a signal cut it
            if self.waiting.get("teardown"):   # the folder stays until the person said that the cleanup is done
                self._purge_credentials()
                self.log(self.waits)
                return self.state
            # Setup never runs twice in one attempt: only what is left of its cleanup is done.
            self._clean_up_unprepared(keep_workspace)
            if self._setup_cut() and not cleanup_only(stages):
                self.log(f"[{self.run_id}] the worker was not started: {self.why_not_started()}. {self.fresh_attempt()}")
            return self.state
        if self.environment_profile and self.status("prepare") == "interrupted":
            if self.cleaned_by_hand and self.state.get("still_running"):   # what a cut preflight left; the rest is as ever
                self._safe_or_stop("teardown", keep_workspace)
            # As with failed preparation, release before archiving and purging credentials.
            # Retry unconfirmed cleanup against the same paths, even with --stages prepare.
            if not self.done("archive"):
                if keep_workspace:
                    self._cleanup_interrupted("prepare", keep_workspace=True)
                else:
                    self._safe("archive")
            if not cleanup_only(stages):
                self.log(f"[{self.run_id}] the worker was not started: {self.why_not_started()}. {self.fresh_attempt()}")
            return self.state
        if not stages and self._container_owed():
            self._remove_owed_container(keep_workspace)
            return self.state
        if stages:
            blocked = [s for s in stages if s in NOT_REDOABLE and self.status(s) in TERMINAL]
            if blocked:
                self.log(f"[{self.run_id}] refusing to redo {blocked}: a task runs once per repetition; add a "
                         f"repetition or delete {self.run_dir}")
                return self.state
            refusal = self._check_again()[1] if "verify" in stages else ""
            if refusal:
                raise specmod.SpecError(f"{self.run_id}: {refusal}")
            if keep_workspace:  # archive is not done, so its mark stays
                stages = [s for s in stages if s != "archive"]
            if self.state.get("archived"):
                if self.state.get("left_out") and "teardown" in stages and (self.state.get("teardown") or {}).get("status") == "ok":
                    self.log(f"[{self.run_id}] teardown is confirmed and the kept workspace lacks files it may need; nothing is repeated")
                    stages = [s for s in stages if s != "teardown"]
                    if not stages:
                        return self.state
                if self.state.get("left_out") and "verify" in stages:
                    self.log(f"[{self.run_id}] refusing to redo ['verify'] after archive: the kept workspace lacks "
                             f"{leftout.listing(self.state['left_out'])}, so a check could give another answer now; the "
                             "existing results are kept. Add a repetition to check again")
                    stages = [s for s in stages if s != "verify"]
                    if not stages:
                        return self.state
                late = [s for s in stages if s in NOT_REDOABLE_AFTER_ARCHIVE]
                if late:
                    self.log(f"[{self.run_id}] refusing to redo {late} after archive: the session can no longer be "
                             f"resumed from its original workspace; the existing journey is kept")
                    stages = [s for s in stages if s not in late]
            elif self.state.get("environment_cleanup") and "narrate" in stages:
                self.log(f"[{self.run_id}] refusing to resume narration after environment release; "
                         "keeping the existing journey")
                stages = [s for s in stages if s != "narrate"]
            if not stages:  # every named stage was refused; an empty list below means all stages
                return self.state
            for s in stages:  # explicitly requested post-processing stages are redone
                self.state["stages"].pop(s, None)
            self.save()
        wanted = [s for s in STAGES if not stages or s in stages or s == "archive" and self.state.get("workspace_waits")]
        if keep_workspace and "archive" in wanted:
            wanted.remove("archive")
        self._wanted = wanted = self._in_order(wanted)
        self.state["wanted"] = list(wanted)  # saved with the next mark: `ajx status` tells a pause from an end without a word
        redo = ()  # checks that were asked again: the report was made with the older ones
        # A plain rerun that tells the journey or extracts the asks again (they had failed) also does again
        # what is made from them: finished asks or a finished report would still show the failure.
        def stale(stage):
            return not stages and (stage == "extract" and self.retold or stage in ("measure", "render") and self.remade)

        for stage in STAGES:
            if (stage not in wanted or self._skip(stage) and not stale(stage)) and stage not in redo:
                continue
            if stage == "archive" and not self.state.get("paths"):
                continue
            if not self._ready(stage):
                self.log(f"[{self.run_id}] skip {stage}: prerequisites {PREREQS.get(stage)} not reached")
                continue
            if self.waiting.get(stage):
                if stage == "verify":
                    if self.status(stage) == "running":   # cut by a kill, and not asked again
                        self.mark(stage, "interrupted")
                    self.state["no_verdict"] = True   # the digest and the pages are made again once there is one
                continue
            if stage == "verify" and (refusal := self._checks_refused()):
                self.log(f"[{self.run_id}] {refusal}")  # the checks were cut or broke, and the cleanup ran since
                if self.status(stage) == "running":   # cut by a kill, and never asked again
                    self.mark(stage, "interrupted")
                continue
            self._gate.open = True  # no stop is being answered here
            unstopped = None
            try:
                # Inside the try: an interruption while marking still takes the handled cleanup below.
                if stage not in CLEANUP_STAGES:
                    check_stop()  # a parallel run was stopped: start nothing more, clean up
                self._begin(stage)
                # Never check, release or move files under a worker that may be live. The checks still see
                # the servers it left; everything it started ends before the files move.
                if stage == "verify":
                    self._stop_runner_worker()
                elif stage in ("release", "archive"):
                    self._ensure_worker_stopped()
                try:
                    getattr(self, f"stage_{stage}")()
                except Exception:
                    if stage == "execute":  # here, so that a stop during this wait takes the interruption path
                        try:
                            self._end_worker()
                        except ProcessRecoveryError as problem:
                            if not getattr(self.runner, "_unstopped", None):   # else each later stage asks docker again, or refuses
                                unstopped = problem
                    raise
                if stage == "verify" and self.state.pop("no_verdict", None):  # so say the digest and the pages
                    for late in ("normalize", "measure", "render"):
                        if self.state["stages"].pop(late, None):
                            wanted.append(late)
                self.mark(stage, "done")
                if stage == "verify" and (self.run_dir / "run.json").is_file():
                    redo = ("measure", "render")
            except Exception as exc:  # noqa: BLE001
                if stage == "verify":
                    self.state["no_verdict"] = True
                self._mark_anyway(stage, "error", error=known_values.error(exc), trace=known_values.trace(exc)[-3000:])
                self.log(f"[{self.run_id}] {stage} failed: {known_values.message(exc)}")
                if unstopped:
                    # A lost owner is not a normal task failure: do not verify beside a worker that may run.
                    self._log_container()
                    raise unstopped from exc
                if stage == "release":
                    self._log_container()
                if stage == "prepare":
                    self._clean_up_unprepared(keep_workspace)
                    break
            except BaseException as exc:
                self._gate.open = False
                if not self.not_begun:
                    self._answer_stop(exc, stage, keep_workspace)
                raise
        if self.waits:
            self.log(self.waits)
            self._close_archived()   # the reports are done, and nobody knows when the person comes back
        return self.state

    def _keeps(self, stages, asked):
        """Whether the folders of this attempt stay where they are. Once asked for (--keep-workspace) that holds for every
        later run: the person may have worked in them. Only an archive that is named without a cleanup takes them, and ends
        the wish when it begins; the commands that ajx prints for an owed cleanup name one too. An older ajx did not note
        the wish: then they stay as well."""
        noted, stages = self.state.get("workspace_kept"), stages or ()
        known, why = isinstance(noted, bool), "an earlier run was asked to keep it (--keep-workspace)"
        if not known:
            killed = self.status("prepare") == "interrupted" and not self.state.get("interruption_cleanup")   # nobody worked there
            noted = bool(self.status("prepare")) and not killed and not self.status("archive")
            why = "an older ajx did not note whether you asked to keep it"
        if self.status("archive") == "running":   # a kill cut it as it began: it was ordered, or nobody had the wish
            noted = False
        ordered = "archive" in stages and "teardown" not in stages and "release" not in stages
        if known or asked or ordered or not noted:   # an order can be refused, and then leaves a mark at the archive
            self.state["workspace_kept"] = asked or noted
        keep = asked or noted and not ordered
        tried = keep and self.status("archive") not in (None, "done") and not (self.state.get("archived") or {}).get("workspace")
        if tried:   # refused or cut: nobody waits for it any more, so it is no failure
            del self.state["stages"]["archive"]
        if tried or asked and not noted and self.status("prepare"):
            with suppress(OSError):   # _last_save tries again
                self.save()   # perhaps no stage is left whose mark would do it
        if asked or not keep:
            return keep
        held = held_sign_in.note_of(self.run_dir)
        at = (self.state.get("paths") or {}).get("workspace")
        if at and os.path.exists(at) and not first_place.their_folder(self.state) and (not stages or "archive" in stages):
            way = ("To move it into the reports, without what git ignores and without .git, which are then deleted (what you change or add of "
                   f"them goes to {leftout.changed_folder(at)}): "
                   f"`ajx run <trial> --runs {self.run_id} --stages archive,render`")
            if not stages and not self._skip("prepare") and not self._setup_cut():
                way = "The attempt is prepared again, in a new folder"
            elif held:
                way = f"First do what {held} says"
            self._kept_named = True
            self.log(f"[{self.run_id}] {at} stays as it is: {why}. {way}")
        return True

    # The order inside one attempt, however its stages are named and in however many commands: setup, worker,
    # checks, cleanup. The native CLI's internal/runner/order.go is the same rule.

    def _checks_refused(self):
        """Why the checks of this attempt cannot be asked now, or again; "" when they can."""
        refusal = self._check_again()[1]
        if not refusal and self.state.get("left_out") and self.state.get("archived"):
            refusal = (f"the checks are not run: the kept workspace lacks {leftout.listing(self.state['left_out'])}, so a check "
                       "could give another answer now. For a verdict make a new attempt: raise repetitions, or use a new output directory")
        return refusal

    def _cleanup_counts(self, stages, keep_workspace):
        """Drop the mark of a teardown that ran before the worker: it does not speak for what the worker made. An
        attempt that was cleaned up and whose worker is wanted only now is closed: what [[setup]] made is gone."""
        if self.copied and self.status("execute"):
            return  # what its worker made belongs to the folder this one is a copy of
        try:
            began = (self.state.get("execute") or {}).get("started_at")
            early = seconds_between((self.state["stages"].get("teardown") or {}).get("at"), began)
        except (TypeError, ValueError, AttributeError):
            early = None
        if (early is not None and early > 0 and not self.state.get("environment_cleanup")
                and (self.state.get("worker_cleanup") or {}).get("status") != "not_started"):
            self._forget_teardown()  # an older ajx started the worker after it
            return
        if self.status("execute") or stages and "execute" not in stages:
            return
        if (self.status("prepare") == "interrupted" and "setup_started" not in self.state and not self.environment_profile
                and setup_may_have_run(self.spec, self.state)):
            self.state["setup_started"] = True  # by an older ajx: what it may have set up is cleaned up, and the way on is named
        if not self.done("prepare"):
            return
        self._preflight_cleaned()
        moved = self.state.get("archived") or self.state.get("environment_cleanup")
        if not moved and (not self._cleanup_began() or self.done("teardown") and not self.spec["teardown"]):
            self._forget_teardown()  # it had no command: nothing was taken away
            return
        if setup_may_have_run(self.spec, self.state) or self.environment_profile:  # an environment is made only once, too
            self.state["setup_started"] = True
        elif stages:
            self.log(f"[{self.run_id}] the worker was not started: {CLEANED_UP_FIRST}. `ajx run <trial> --runs "
                     f"{self.run_id}` without --stages prepares it again")
            self.mark("prepare", "error", error=CLEANED_UP_FIRST)
            return
        self.mark("prepare", "error", error=CLEANED_UP_FIRST)
        if self.state.get("setup_started"):
            self.refuse_place(stages)  # a copy cleans up nothing
        else:
            self.log(f"[{self.run_id}] this attempt was cleaned up before its worker started, so it is prepared again")
            self._clean_up_unprepared(keep_workspace)

    def _forget_teardown(self):
        if self._cleanup_began():
            self.state.pop("teardown", None)
            self.state["stages"].pop("teardown", None)
            self.save()

    def _in_order(self, wanted):
        """Add to the wanted stages those that must come before them: the checks before anything that takes away what
        they look at, and the teardown before the environment it runs in goes."""
        if "teardown" not in wanted and self._adds_teardown(wanted):
            wanted = [*wanted, "teardown"]
        if self.status("execute") not in TERMINAL and "execute" not in wanted:
            return wanted
        if "teardown" not in wanted or "verify" in wanted or self._skip("verify") or self._checks_refused():
            return wanted
        if self._changed:
            self.log(f"[{self.run_id}] cleaned up without its checks, so it gets no verdict: {self._changed}")
            return wanted
        self.log(f"[{self.run_id}] the checks come first: the cleanup takes away what they look at")
        return [*wanted, "verify"]

    def _adds_teardown(self, stages):
        """These stages, which do not name it, bring the teardown with them. A crash between execute and teardown must still tear down."""
        return self.status("execute") in TERMINAL and not self.done("teardown") or "release" in stages and self.status("teardown") not in TERMINAL and (
            "execute" in stages or bool(self.environment_profile) and self.done("prepare"))

    def _answer_stop(self, stop, stage, keep_workspace):
        """A stop came during `stage`: record it and clean up. The caller raises `stop`."""
        try:
            if self._in_container():
                self.runner.hurry()  # someone waits for this run to end
            # A parallel run stopped while this attempt prepared: the worker never started. Close
            # prepare as interrupted, as a stop during prepare does (a rerun then runs no check
            # and no report for a task that never ran), and tear down what setup made.
            unstarted = stage == "execute" and self.status("execute") != "running"
            if unstarted:
                stage = "prepare"
            if stage == "execute":
                execution = self.state.get("execute") or {}
                self.state["execute"] = {**execution, "stop_reason": "interrupted", "interrupted": True,
                                         "stopped_at": execution.get("stopped_at") or now()}
            try:
                self.mark(stage, "interrupted", note="stopped before the worker started; the task did not run"
                          if unstarted else "execution interrupted; keeping captured evidence")
            finally:
                self._cleanup_interrupted(stage, keep_workspace, prepared=unstarted)
        except BaseException as cleanup_exc:
            stop.add_note(f"AJX interruption cleanup also failed: {type(cleanup_exc).__name__}")
        self._log_container()

    def why_not_started(self):
        """Why `ajx run` never starts the worker of this attempt, which has none yet; "" when it does. The same rule that
        _go follows: [[setup]] and an environment are made only once in one attempt, and what a cleanup took away is
        not made again."""
        prepare, began = self.status("prepare"), bool(self.state.get("setup_started"))
        if not prepare:
            return ""
        if prepare == "done":
            moved = self.state.get("archived") or self.state.get("environment_cleanup")
            if (not moved and (not self._cleanup_began() or self.done("teardown") and not self.spec["teardown"])
                    or not setup_may_have_run(self.spec, self.state) and not self.environment_profile):
                return ""
            return PREFLIGHT_OPEN if self.state.get("preflight_made") and not self.environment_profile else CLEANED_UP_FIRST
        if began and self.state.get("preflight_made"):
            if not self.environment_profile:
                return PREFLIGHT_OPEN
            began = False
        if self.state["stages"]["prepare"].get("error") == CLEANED_UP_FIRST and (began or self.environment_profile):
            return CLEANED_UP_FIRST
        if began or prepare == "interrupted" and not self.environment_profile and setup_may_have_run(self.spec, self.state):
            return "an earlier run stopped after [[setup]] had begun, and ajx never runs setup twice in one attempt"
        if self.environment_profile and prepare == "error":
            return "the environment of an earlier run could not be prepared, and ajx makes it only once in one attempt"
        if self.environment_profile:
            return "an earlier run was stopped while it prepared the environment, and ajx makes it only once in one attempt"
        return ""

    def fresh_attempt(self):
        """The way on. The run folder is what a cleanup is retried from: deleting it is no advice before that is done."""
        return ("For a fresh attempt, use a new output_dir"
                + (f" or delete {self.run_dir}" if self.done("archive") and self.cleaned_up() else "")
                + (". An older ajx may have run setup more than once here; what its earlier tries made is not on "
                   "record: look for it by hand" if self.state.get("setup_by_older") else ""))

    def teardown_open(self):
        """A [[teardown]] was begun and has no end on record. One that a signal cut has one: a plain run does not repeat
        it here."""
        return self.status("teardown") in ("running", "error")

    def cleaned_up(self):
        """No cleanup of this attempt is open. A plain run still tries the [[teardown]] of an environment that could not be
        prepared."""
        untried = self.environment_profile and self.status("prepare") == "error" and not self.status("teardown") and self.spec["teardown"]
        return (not untried and not leftover.cleanup_owed(self.run_dir, self.state)
                and inputfiles._dict(self.state.get("teardown")).get("status") not in render.TEARDOWN_PROBLEMS
                and (not self.state.get("environment") or inputfiles._dict(self.state.get("environment_cleanup")).get("confirmed") is True))

    def _setup_cut(self):
        """A [[setup]] command was started and prepare did not finish."""
        return bool(self.state.get("setup_started")) and not self.done("prepare")

    def _preflight_owes(self, cmd, ctx):
        """A [[preflight]] that uses the run token can make what only the [[teardown]] of this attempt finds, and a new
        prepare gives it another token. So its cleanup is owed before it starts, as for [[setup]]. One that only looks
        owes nothing."""
        if self.state.get("setup_started") or not self.spec["teardown"] \
                or not waysback.uses_run_token(self.spec, cmd["run"], ctx["workspace"]):
            return
        self.state.pop("teardown", None)   # of an earlier prepare
        self.state["stages"].pop("teardown", None)
        self.state["setup_started"] = self.state["preflight_made"] = True
        self.save()

    def _preflight_cleaned(self):
        """What such a [[preflight]] made is gone, and no [[setup]] ran: the attempt can be prepared again. (Not one with a
        named environment, which is made only once.)"""
        if self.environment_profile or not _preflight_gone(self.state) or self.status("execute"):
            return
        self.state["setup_started"] = False
        self.state.pop("preflight_made")
        if not self.done("prepare"):
            self.log(f"[{self.run_id}] the cleanup after its [[preflight]] is confirmed; the next `ajx run` prepares this attempt again")
        self.save()

    def _clean_up_unprepared(self, keep_workspace=False):
        """Close an attempt whose prepare did not finish; a rerun repeats what is not confirmed yet."""
        steps = []
        if self._setup_cut() and (self.state.get("teardown") or {}).get("status") != "ok":
            if self.cleaned_by_hand or not render.teardown_gone(self.state) and not self._teardown_cut():  # else they have nowhere to run
                steps.append("teardown")
        elif self._setup_cut() and not self.done("teardown"):
            self.mark("teardown", "done")  # every command had passed; only what follows them was cut
        if self._setup_cut() and self.environment_profile and self.state.get("environment") \
                and (self.state.get("environment_cleanup") or {}).get("confirmed") is not True:
            steps.append("release")  # keeps the environment when the teardown still needs it
        if not keep_workspace and not self.done("archive"):
            steps.append("archive")
        for stage in steps:
            self._safe_or_stop(stage, keep_workspace)
        if keep_workspace and not self.done("archive"):
            try:
                self._purge_credentials()  # a kept workspace never keeps copied credentials
            except RuntimeError as exc:
                self.log(f"[{self.run_id}] {known_values.message(exc)}")
        self._preflight_cleaned()

    def _safe_or_stop(self, stage, keep_workspace):
        """_safe, and a signal takes the cleanup path of any other stage."""
        try:
            self._safe(stage)
        except BaseException:
            self._gate.open = False
            try:
                if self._in_container():
                    self.runner.hurry()
                try:
                    self.mark(stage, "interrupted", note="cleanup interrupted; a rerun repeats it")
                finally:
                    self._cleanup_interrupted(stage, keep_workspace)
            finally:
                self._log_container()
            raise

    def _remove_owed_container(self, keep_workspace):
        """All a plain rerun does for an attempt whose container an interrupted run left behind: no
        worker, no narration, no report."""
        self.log(f"[{self.run_id}] an interrupted run did not confirm that its container is gone; this run only cleans up")
        self._safe_or_stop("release", keep_workspace)
        if not keep_workspace and self._released() and not self.done("archive"):
            self._safe_or_stop("archive", keep_workspace)
        self._log_container()
        if self._released():
            self.log(f"[{self.run_id}] to finish its report, run the same command again")

    def _safe(self, stage):
        try:
            self._begin(stage)
            getattr(self, f"stage_{stage}")()
            self.mark(stage, "done")
        except Exception as exc:  # noqa: BLE001
            self._mark_anyway(stage, "error", error=known_values.message(exc))


class _Crowd:
    """Counts the attempts of one call that are at work at the same time. An attempt is at work from its first stage
    in the call until it is through: its checks, its report and its clean-up slow the task of another one down too.
    The same as crowd in internal/runner/crowd.go."""

    def __init__(self, limit):
        self.limit = max(1, limit)  # no more than this many can be at work
        # One at a time runs in the main thread, where a stop is raised: Python 3.14 can raise it with the lock just
        # taken, and nobody would ever give it back. Alone, it needs none.
        self._lock = threading.Lock() if self.limit > 1 else nullcontext()
        self._working = set()
        self._tasks = {}  # running tasks, each with the most attempts at work since it started

    def starts(self, run, stage):
        with self._lock:
            self._working.add(run)
            if stage == "execute":
                self._tasks[run] = 0
            for task, most in self._tasks.items():
                self._tasks[task] = max(most, len(self._working))

    def task_ended(self, run):
        """The most attempts that were at work while run did its task."""
        with self._lock:
            return max(1, self._tasks.pop(run, 0))

    def leaves(self, run):
        with self._lock:
            self._working.discard(run)
            self._tasks.pop(run, None)


def _goes(run, stages, keep_workspace):
    """run.go, and keeps the reports then: a command of a later attempt can delete them."""
    archived = run.status("archive") == "done"

    def printed():   # a paid call did, and ajx reads it next
        if archived:
            run.reports.own(run.run_id)
        else:
            run.reports.keep_output(run.run_id, True)

    try:
        if run.reports:
            run.reports.starts(run.run_id, bool(run.state["stages"]))
            util.OUTPUTS[str(run.run_dir)] = printed
        return run.go(stages, keep_workspace)
    finally:
        util.OUTPUTS.pop(str(run.run_dir), None)
        run.keep_output()
        if run.reports and run.status("archive") == "done":
            if not archived or not os.path.lexists(run.state_path):
                with suppress(OSError, ValueError):
                    run.save()   # a command of another attempt can have deleted it just now, or brought an older one
            run.reports.keep(run.run_id)


def _go_parallel(runs, parallel, stages, keep_workspace):
    """Run the attempts in pool threads. A signal reaches the main thread only, so a stop is passed
    on: every running attempt takes the interruption path of a single one (worker and its group
    stopped, teardown, archive), an attempt that waits its turn never starts, and this returns, so
    the lock is released, only when every pool thread has ended. While the pool runs, the signal
    handlers of `ajx run` only note the stop, so no signal, however many or however close together,
    can raise out of here beside a live worker."""
    stops = []

    def passing_on(handler):
        def noted(signum, frame):
            try:
                handler(signum, frame)  # what `ajx run` does on this signal, short of raising here
            except KeyboardInterrupt as signalled:
                stops.append(signalled)
                request_stop()
        return noted

    def attempt(run):
        return None if stop_requested() else _goes(run, stages, keep_workspace)

    clear_stop()
    replaced = {}
    pool = ThreadPoolExecutor(max_workers=parallel)
    try:
        if threading.current_thread() is threading.main_thread():
            for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                handler = signal.getsignal(sig)
                if callable(handler):  # one that raises KeyboardInterrupt; a default or ignored signal is left
                    replaced[sig] = handler
                    signal.signal(sig, passing_on(handler))
        futures = [pool.submit(attempt, run) for run in runs]
        while wait_futures(futures, timeout=0.2).not_done:
            if stops:
                for future in futures:
                    future.cancel()
        pool.shutdown()
    finally:
        for sig, handler in replaced.items():
            signal.signal(sig, handler)
        clear_stop()
    if stops:
        raise stops[0]
    for future in futures:
        future.result()


def _has_begun(spec, state, prepare, execute):
    """The worker, the setup or the environment profile of the attempt began. One that was cut before that is prepared
    again, in a new folder (Run._skip)."""
    return execute in (*TERMINAL, "running") or prepare == "interrupted" and setup_may_have_run(spec, state) or prepare != "done" and bool(
        state.get("setup_started") or state.get("environment_contract_sha256"))


def _stages_of(spec, run_id):
    """The saved state of an attempt, with the [[setup]] that an older ajx did not note, and how far its stages prepare,
    execute and archive are."""
    folder = Path(spec["trial"]["output_dir"]) / "runs" / run_id
    try:
        state = read_json(folder / "state.json", {}) or {}
        if older.setup_began(state, spec, folder):
            state["setup_started"] = True
        return state, *((state.get("stages") or {}).get(name, {}).get("status") for name in ("prepare", "execute", "archive"))
    except (OSError, ValueError, TypeError, AttributeError):   # a damaged record is refused by itself
        return {}, None, None, None


def _prepared_inside(spec, plan):
    """root_inside.prepared_inside for each attempt of the plan whose worker would start for the first time in a folder that
    is there already: (what stops, the warnings)."""
    stops, warnings = [], []
    for cell, rep in plan:
        run_id = f"{cell['id']}-r{rep}"
        state, prepare, execute, _ = _stages_of(spec, run_id)
        if state and "compose_project" not in state:
            with suppress(ValueError, TypeError, AttributeError):   # a damaged record is refused by itself
                warnings += filter(None, [compose_left.older_checks(Run(spec, cell, rep, None, read_only=True))])
        if prepare == "done" and not _has_begun(spec, state, prepare, execute):
            text, stop = root_inside.prepared_inside(spec, specmod.environment_for(spec, cell), run_id,
                                                     str((state.get("paths") or {}).get("workspace") or ""), state.get("root_asked") is True)
            if text:
                (stops if stop else warnings).append(text)
    return stops, warnings


def prepared_inside(spec, plan):
    """Its warnings; root_problem names the others."""
    return _prepared_inside(spec, plan)[1]


def root_problem(spec, plan):
    """Why no new attempt of the plan may start in trial.workspace_root (root_inside), nor in one of its
    folders that is there already. It also says what has to be ended first: a refused run looks for no worker that was left."""
    fresh, open_, running = [], [], ""
    for cell, rep in plan:
        run_id = f"{cell['id']}-r{rep}"
        state, prepare, execute, archive = _stages_of(spec, run_id)
        if not _has_begun(spec, state, prepare, execute):
            if prepare != "done":
                fresh.append((cell, rep))
        elif archive != "done" and (state.get("teardown") or {}).get("status") != "ok" and not (   # else its folder was kept
                prepare == "done" and ((state.get("stages") or {}).get("teardown") or {}).get("status") == "done"):   # repeated by name only
            open_.append(run_id)
            running = "; a worker may still run" if execute == "running" else running
    inside = "; ".join(text for text in (specmod.root_problem(spec, fresh), *_prepared_inside(spec, plan)[0]) if text)
    if inside and open_:
        inside += (f". First, before you change the trial file, finish what was begun ({', '.join(open_)}{running}): "
                   + specmod.name_output(spec, f"ajx run <trial> --runs {','.join(open_)}").replace("<trial>", shlex.quote(spec["path"]), 1))
    if inside:
        from . import left_worker
        inside += "".join(f". Also: {left}" for left in left_worker.problems_of(spec) if left)
    return inside


def refuse_start(spec, only_cells=None, only_runs=None, stages=None, dry_run=False):
    """Raise when an attempt that would start has a cell that asks for something ajx would drop, that lacks the key
    that it names, or that mounts a folder that is not there, or whose starting files lead back to the person's folder, or a new one
    whose folder would lie in the person's project. An attempt whose worker, setup or environment profile
    began is not asked: a rerun only cleans it up. One whose worker would still start is. A folder that [[setup]] or [[preflight]]
    may still make is asked for right before the worker starts."""
    if spec.get("_cleanup_only") or stages and not {"prepare", "execute"} & set(stages):
        return
    found, began, begins = [], [], False
    for cell, rep in specmod.run_plan(spec, only_cells):
        attempt = f"{cell['id']}-r{rep}"
        state, prepare, execute, archive = _stages_of(spec, attempt)
        if only_runs is not None and attempt not in only_runs:
            continue
        if _has_begun(spec, state, prepare, execute):
            began += [attempt] if archive not in TERMINAL else []
            continue
        begins = True
        problems = specmod.setting_problems(spec, cell) + ([] if dry_run else specmod.missing_keys(spec, cell, stages))
        if prepare == "done" or not spec["setup"] and not spec["preflight"]:
            problems += specmod.missing_mounts(spec, cell)
        if problems:
            found.append(f"cell {cell['id']}: {'; '.join(problems)}")
    if begins:   # without early: asked again after [[setup]], in prepare
        found += [why for why in [specmod.reporter_key_problem(spec, stages)[0]] if why]
        found += [f.text for f in waysback.starting_files(spec) if f.early or f.stops and not spec["setup"]]
    plan = [(c, r) for c, r in specmod.run_plan(spec, only_cells) if only_runs is None or f"{c['id']}-r{r}" in only_runs]
    inside = [text for text in [root_problem(spec, plan)] if text]
    if inside or found:
        cleanup = [f"to clean up what began, run with --runs {','.join(began)}"] if began and not inside else []
        raise specmod.SpecError("; ".join(inside + sorted(set(found)) + cleanup))


def _how_back(spec, out):
    """Points at the way back when ajx kept files of the person that are not as before."""
    from . import left_worker
    paths = sorted((out / "runs").glob("*/state.json"))
    states = [older.read(path) for path in paths]   # {} for a damaged one
    for path, state in zip(paths, states):
        was = os.path.dirname(os.path.dirname(was_in(path.parent, state, _locate(path.parent, state, spec)[0]) or path.parent))
        if project_files._record(state).get("not_looked") == project_files.STOPPED and (left := left_worker.texts(was, None, str(spec.get("path") or ""), False)[0]) \
                and any(os.path.isdir(f"{kept.store(out).dir}/{name}/f") for name in kept._alls(kept.store(out).dir)):
            return (f". ajx has a copy of your project from before {path.parent.name}, and can look what is gone only when nothing of that attempt runs any more: {left} "
                    "Then type this command again")
    if not any(part["kept"] and not part.get("reports") for part in project_files.not_back(spec, [("", state, False) for state in states])):
        return ""
    return f". ajx kept files of yours that a command of the trial may have changed: `ajx status {shlex.quote(str(out))}` says how to bring them back"


def finishes(spec, c, plan, stages=None):
    """Only starting files changed since (c), and these attempts are finished without them. Each began, so it has its copy and
    no worker starts; one of them at least has something left to do. A finished one is refused as ever: who changes a file and
    runs again wants to hear about today's."""
    if not c.only_starting():
        return False
    some = False
    for cell, rep in plan:
        state, prepare, execute, _ = _stages_of(spec, f"{cell['id']}-r{rep}")
        if not _has_begun(spec, state, prepare, execute):
            if not stages or {"prepare", "execute"} & set(stages):
                return False
            continue
        try:
            run = Run(spec, cell, rep, None, read_only=True)
            left, (_, asks, cleans) = run._left_to_do(), first_place.put_back(run, None)   # these wait for the person: no command runs now
        except (specmod.SpecError, OSError, ValueError, TypeError, AttributeError, KeyError):   # a damaged record is refused by itself
            return False
        if any(stage in left and not waits and c.starting_read_by(spec, stage) for stage, waits in (("verify", asks), ("teardown", cleans))):
            return False
        some = some or bool(left)
    return some


def finishes_attempt(spec, c, run_id):
    """finishes for one attempt of the trial, by its name."""
    plan = [(cell, rep) for cell, rep in specmod.run_plan(spec) if f"{cell['id']}-r{rep}" == run_id]
    return bool(plan) and finishes(spec, c, plan)


def finished_as_begun(c):
    """Says it before that is done."""
    return (f"Starting files changed since: {inputfiles.listing(c.refused())}. No worker starts: each attempt is finished with the copy that it "
            "began with. Only a program of a check or a cleanup that looks for your own folder by itself gets today's.")


def can_finish(spec, c, plan):
    """Names the attempts of a refused plan that are finished without the changed starting files, and the command."""
    names = ",".join(f"{cell['id']}-r{rep}" for cell, rep in plan if finishes(spec, c, [(cell, rep)]))
    return names and (". What has begun has its own copy of the starting files and can be finished as it is: `"
                      + specmod.name_output(spec, f"ajx run <trial> --runs {names}").replace("<trial>", shlex.quote(spec["path"]), 1) + "`")


def refuse_output(spec, plan=None, stages=None):
    """Raise when `ajx run` would refuse the output folder for what it holds, in the run's own words. It is the
    run's own inspection and writes nothing; doctor and the console ask it for the whole trial before a start.
    Whether another ajx is at work there is lock_problem's answer. Returns the InputCheck."""
    out = Path(spec["trial"]["output_dir"])
    if dead := specmod.dead_output(spec):
        raise specmod.SpecError(dead)
    found = render.foreign_files(out, spec["task"]["prompt_sha256"])
    if found:
        raise render.ForeignFileError(found)
    if (out / "task-prompt.md").is_dir():
        raise specmod.SpecError(f"cannot save a copy of the task prompt as {out / 'task-prompt.md'}: a folder has that "
                                "name; use another output folder, or move it away")
    if any((out / "runs").glob("*/state.json")):
        # Old evidence must not answer for other checks, commands or task conditions.
        if changed := changed_conditions(spec, read_json(out / "matrix-plan.json", {}) or {}, out):
            raise specmod.SpecError(changed[0][1] + _how_back(spec, out))
    inputs = inputfiles.check(spec)
    plan = specmod.run_plan(spec) if plan is None else plan
    finished = finishes(spec, inputs, plan, stages)
    if inputs.changed and not finished:
        raise specmod.SpecError(
            f"the attempts in this output folder are older than these changes: {inputfiles.listing(inputs.changed)}. "
            "A check, a command or the worker may depend on them, so the recorded results are not today's, and nothing "
            "was run or checked again; use a new output directory, undo the changes (put a changed or missing "
            "file back, move a new file or a saved output away), or request only cleanup stages to recover the original attempts"
            + can_finish(spec, inputs, plan) + _how_back(spec, out))
    if inputs.doubt and not finished:
        raise specmod.SpecError(
            "it is not known whether the attempts in this output folder are about today's files: an older ajx made them "
            f"and recorded none, and now this is other: {inputfiles.listing(inputs.doubt)}. Nothing was run or checked again; "
            "use a new output directory, put back what was there when this ajx first ran here, or request only cleanup "
            "stages to recover the original attempts" + can_finish(spec, inputs, plan))
    for cell, rep in plan:
        run = Run(spec, cell, rep, None, read_only=True)
        run.refuse_place(stages)
        if run.status("execute") != "running":   # else its worker is ended first
            try:
                run.refuse_values(stages)
            except WaitsForVariable as exc:   # this comes before the end of the workers that others left
                left = {f"{c['id']}-r{n}": _end_only_worker(spec, out / "runs" / f"{c['id']}-r{n}") for c, n in plan
                        if Run(spec, c, n, None, read_only=True).status("execute") == "running"}   # else it is a server that the checks still need
                left = {name: way for name, way in left.items() if way}
                raise WaitsForVariable(f"{exc}" + (f". The worker of {', '.join(left)} still runs.{list(left.values())[-1]}" if left else "")) from None
    refuse_older_workers(spec, plan)
    refuse_in_reports([Run(spec, c, r, None, read_only=True) for c, r in plan], stages)
    return inputs


def _refuse_recovery(spec, plan, stages, cleaned_by_hand, log):
    runs = [Run(spec, c, r, log) for c, r in plan]   # not to look at only: a cleanup takes a damaged record
    for run in runs:
        run.cleaned_by_hand = cleaned_by_hand
        run.refuse_place(stages)
        if run.status("execute") != "running":   # else its worker is ended first
            run.refuse_values(stages)
    refuse_older_workers(spec, plan)   # after the place: a copy's worker belongs to another folder
    refuse_in_reports(runs, stages)


def _end_cut(spec, plan, stages, keep_workspace, cleaned_by_hand, log, looks, reports):
    """End what a killed ajx left at work in these attempts, and look at all again. Until then nobody can ask about their checks and their
    cleanup, and a worker that does not end refuses the call: both come before anything of the call starts."""
    cut = [run for run in (Run(spec, c, r, log) for c, r in plan) if run.worker_left()]
    if not cut:
        return None
    for run in cut:
        run.ends_only, run.cleaned_by_hand, run.reports = True, cleaned_by_hand, reports   # else what comes back later says that it still runs
    try:
        _go_parallel(cut, int(spec["trial"]["parallel"]), stages, keep_workspace)   # a stop waits there until they are ended
        return looks()
    except BaseException:
        with noted_stops():
            for run in cut:
                run._leave_no_sign_in()
                run._sign_ins_checked()
        reports.end()   # the killed ajx's copy has done its work: who deletes the reports now begins anew, but for what is owed
        kept.store(Path(spec["trial"]["output_dir"])).finish()
        project_files.stopped_says(spec, cut, log)
        raise


def changed_since(spec, note=False):
    """Why the checks of a recorded attempt cannot judge it any more; "" when they can."""
    since = inputs_since(spec, skills=False)
    if note:   # a look writes nothing
        since.note_start(spec)
    changed = inputfiles.listing(since.refused())
    if not changed or since.only_starting() and not since.starting_read_by(spec, "verify"):   # the checks look at the copy
        return ""
    return f"these changed since the attempt was made: {changed}"


def refuse_in_reports(runs, stages):
    """No command of a trial runs in the reports. All at once, so that one look and one paste do. (A plain run does the rest
    and says it.)"""
    if back := [why for run in runs if run.status("execute") != "running" and (why := first_place.must_put_back(run, stages))]:
        raise specmod.SpecError("\n".join(back))


def refuse_older_workers(spec, plan=None):
    """A worker that may still run is asked about before anything is written or started."""
    found = {}
    for cell, rep in specmod.run_plan(spec) if plan is None else plan:
        run_dir = Path(spec["trial"]["output_dir"]) / "runs" / f"{cell['id']}-r{rep}"
        state = older.read(run_dir / "state.json")
        if (reason := older.worker(state, run_dir)) and not _locate(run_dir, state, spec)[1]:   # a copy's worker is not its own
            found[run_dir.name] = reason
    if found:
        first, *rest = found
        raise ProcessRecoveryError(first, "\n".join([found[first], *(f"{name}: {found[name]}" for name in rest)]))


def place_problem(spec):
    """Why a plain run of the trial would refuse an attempt because of the folder it was made in; "" when it would
    not. It writes nothing."""
    for cell, rep in specmod.run_plan(spec):
        try:
            run = Run(spec, cell, rep, None, read_only=True)
        except Exception:  # noqa: BLE001 - another problem, told elsewhere
            continue
        try:
            run.refuse_place(None)
        except specmod.SpecError as exc:
            return str(exc)
    return ""


def _profiles(spec):
    return {"schema_version": 1, "environments": spec.get("environments", {}),
            "agent_configurations": spec.get("agent_configurations", {})}


def unplanned(spec, out):
    """The recorded attempts that the trial file no longer plans: `repetitions` was lowered, or the cell is
    gone. Then it is the one on record, without the values of its env; with nothing on record it has only its id."""
    planned = {f"{c['id']}-r{r}" for c, r in specmod.run_plan(spec)}
    cells, found = {c["id"]: c for c in spec["cells"]}, []
    for folder in sorted((Path(out) / "runs").iterdir()) if (Path(out) / "runs").is_dir() else []:
        named = re.fullmatch(r"(.+)-r([1-9][0-9]*)", folder.name)
        if named and folder.name not in planned and (folder / "state.json").is_file():
            cell = cells.get(named[1])
            if not cell:
                try:
                    made = made_with(read_json(folder / "state.json", {}), _planned_cell(out, named[1]))
                except (OSError, ValueError, RecursionError):
                    made = {}
                cell = {**made, "env": {}, "id": named[1]} if made.get("harness") else {"id": named[1]}
            found.append((cell, int(named[2])))
    return found


def _named_now(spec, plan, runs, stages):
    """The trial with only the commands that this call can still run, and the attempts that run one."""
    left, items = {**spec, "setup": [], "preflight": [], "teardown": [], "verify": []}, []
    for item, run in zip(plan, runs):
        cleans, checks = run._runs_now(stages)
        if run._can_start(stages):
            cleans, checks = True, spec["verify"]
            if not run.done("prepare"):
                left["setup"], left["preflight"] = spec["setup"], spec["preflight"]
        if cleans:
            left["teardown"] = spec["teardown"]
        left["verify"] = [*left["verify"], *checks]
        if cleans or checks:
            items.append(item)
    return left, items


def run_matrix(spec, only_cells=None, stages=None, keep_workspace=False, log=print, dry_run=False, synthesize=True,
               only_runs=None, cleaned_by_hand=False):
    """`cleaned_by_hand`: the person says the named attempts are cleaned up; teardown runs no command."""
    log = never_raising(log)
    recovery = bool(spec.get("_cleanup_only"))
    if recovery and not cleanup_only(stages):
        raise specmod.SpecError("saved cleanup profiles allow only teardown, release, render and archive")
    out = Path(spec["trial"]["output_dir"])
    if dead := specmod.dead_output(spec):   # before anything makes that folder
        from . import left_worker
        left_worker.refuse(spec)
        if problem := lock_problem(out, spec.get("_output_name")):
            raise LockedError(problem)
        raise specmod.SpecError(dead)
    if recovery and not out.is_dir():
        project_files.question(out)
        raise specmod.SpecError("cleanup requires an existing matrix output directory")
    if not recovery and not cleanup_only(stages):
        specmod.fixture_filter(spec)  # refuse a fixture that cannot be copied before anything is made
        util.say_when_slow()(refuse_start)(spec, only_cells, only_runs, stages, dry_run)
    named = spec.get("_output_name")
    # Asked before the folder is made, which would stand in the way of the link that a person puts back.
    live = beside_record(out, named) or {}
    if live.get("output", os.path.realpath(out)) != os.path.realpath(out):
        raise LockedError(_beside_held(out, live))
    from . import left_worker
    if not dry_run and (not stages or {"prepare", "execute"} & set(stages)):   # it can start a worker
        left_worker.refuse(spec)
        for note in second_run(out, named):
            log(note)
    note = util.own_output(out)
    if note:
        log(note)
    unknown = [s for s in (stages or []) if s not in STAGES]
    if unknown:
        raise specmod.SpecError(f"unknown stage(s) {unknown}; stages are {list(STAGES)}")
    plan = specmod.run_plan(spec, only_cells)
    if only_runs is not None:
        # Only the named attempts. A name that is not an attempt of the plan refuses the whole request.
        if recovery:  # an attempt that is no longer planned can still owe its cleanup
            plan += [(c, r) for c, r in unplanned(spec, out) if "harness" in c and (not only_cells or c["id"] in only_cells)]
        known = [f"{c['id']}-r{r}" for c, r in plan]
        unknown = [r for r in only_runs if r not in known]
        if not only_runs:
            raise specmod.SpecError(f"no attempt id was given; attempts are {known}")
        if unknown:
            raise specmod.SpecError(f"unknown attempt id(s) {unknown}; attempts are {known}")
        plan = [(c, r) for c, r in plan if f"{c['id']}-r{r}" in only_runs]
    parallel = int(spec["trial"]["parallel"])
    lock, look, of, newer = acquire_lock(out, named), None, None, kept_reports.apart_from(out)
    try:
        if newer and os.path.isdir(newer):   # the cleanup of an attempt that is gone there: it can reach what a newer one works with
            of = acquire_lock(Path(newer))
            for name, _ in project_files.attempts_of(out):
                there = Path(newer) / "runs" / name
                if (only_runs is None or name in only_runs) and kept_reports.token_of(there) != kept_reports.token_of(out / "runs" / name) and project_files.owes_in(newer, name, there):
                    raise specmod.SpecError(f"a newer {name} stands in `{newer}`, and its own cleanup is not confirmed. Finish that first: `ajx status {shlex.quote(newer)}`")
        util.note_originals(spec)
        specmod.note_secrets(spec)
        left_worker.clear_reports(out, named, log, lambda: _purge_old_synthesis_copy(spec, out, log))
        if not dry_run:
            owner.follow(kept.store(out), at_work)
            for line in project_files.held_there(spec, out, not recovery):
                log(f"NOTE {line}")
            reports = kept_reports.Reports(out, log)
            reports.owed = lambda name: project_files.owes(out, name)
            another = kept_reports.another_trials(out)
            try:
                project_files.question(out, mine=True)
            except specmod.SpecError:   # what still works has no time limit, whatever the answer is
                left_worker._end([one for one in left_worker.own_of(left_worker.look(out, named, every=True), spec["path"])[0] if one["on_record"] and not left_worker._comparison(one) and (only_runs is None or one["run"] in only_runs) and (not only_cells or one["run"].rpartition("-r")[0] in only_cells)
                                  and kept_reports._record(out / "runs" / one["run"] / "state.json").get("stages", {}).get("execute", {}).get("status") == "running"], log)
                raise
            if not another:
                project_files.looks_again(spec, out, log)
        # Cleanup of recorded attempts is not held up by a report file or a change.
        def looks():
            return _refuse_recovery(spec, plan, stages, cleaned_by_hand, log) if recovery else util.say_when_slow()(refuse_output)(spec, plan, stages=stages)

        inputs = None if recovery else looks()
        if not recovery and not dry_run:
            refuse_today(spec, log)
        if inputs and inputs.refused():
            log(f"NOTE {finished_as_begun(inputs)}{_how_back(spec, out).removeprefix('.')}")
        meta, profiles = read_json(out / "matrix-plan.json", {}) or {}, _profiles(spec)
        if recovery:
            # Unstarted repetitions own nothing; never create new attempts during recovery.
            plan = [(c, r) for c, r in plan
                    if (out / "runs" / f"{c['id']}-r{r}" / "state.json").is_file()]
            if not plan:
                raise specmod.SpecError("no recorded attempts were found for cleanup")
            looks()
            log("Recovering original attempts with cleanup and offline rendering only.")
        if not dry_run:
            inputs = _end_cut(spec, plan, stages, keep_workspace, cleaned_by_hand, log, looks, reports) or inputs
        if not dry_run and another:   # not before: a refusal leaves all as it was
            project_files.looks_again(spec, out, log)
            reports.leaves(lambda name: True)
        runs = [] if dry_run else [Run(spec, c, r, log) for c, r in plan]
        for run in runs:
            if not os.path.lexists(run.run_dir / "state.json") and reports.still_has(run.run_id, "state.json"):   # else its worker would start again
                raise specmod.SpecError(f"the reports of {run.run_id} were deleted while ajx got ready. Nothing new was started. ajx still has them: the next `ajx run` says how they come back")
            run.cleaned_by_hand = cleaned_by_hand
        for run in runs if "verify" in (stages or ()) else ():  # before anything is done for the others
            replay = any(s in NOT_REDOABLE and run.status(s) in TERMINAL for s in stages)  # passes over this attempt
            refusal = "" if replay else run._check_again()[1]
            if refusal:
                raise specmod.SpecError(f"{run.run_id}: {refusal}" + (". Nothing was done for the other attempts: name "
                                        "those you mean with --runs" if len(runs) > 1 else ""))
        pages_lock = threading.Lock()

        def pages(run):
            with pages_lock:
                try:
                    render.matrix_report(spec, log=lambda *_: None, kept_only=True)
                except Exception as exc:  # noqa: BLE001 - the checks matter more
                    log(f"[{run.run_id}] the pages still show the verdict from before these checks: {exc}")

        changed = changed_since(spec, note=True) if recovery else ""
        for run in runs:
            run._pages, run._changed = pages, changed
            if recovery and not changed and run.cell_gone:   # no change above, but the values of its env are on no record
                run._changed = run._other_values()
            if recovery and not run._changed and (problems := run.auth.problems()):
                run._changed = f"its sign-in is not ready here: {'; '.join(problems)}"
        if not stages or "execute" in stages or "verify" in stages:   # said before a worker starts, as in validate and doctor
            starts = [item for item, run in zip(plan, runs) if run.status("execute") not in TERMINAL]
            with util.say_when_slow():
                said, calm = waysback.starting_file_words(spec) if starts else ([], [])
                warnings = specmod.runner_warnings(spec, starts) + (said + outside_links.warnings(spec) + git_checks.warnings(spec) + own_server.warnings(spec, starts) + cargo_folder.warnings(spec, starts) if starts else [])
                warnings += prepared_inside(spec, plan) if not dry_run else []
            for warning in warnings:
                log(f"WARNING {warning}")
            for note in calm + specmod.check_place_notes(spec, starts) + (specmod.left_out_notes(spec) + specmod.file_check_notes(spec) if starts else []) if not dry_run else ():
                log(f"NOTE {note}")
            for part in project_files.not_back(spec, [(run.run_id, run.state, True) for run in runs]) if starts and not dry_run else ():
                if part["earlier"] or part.get("owed"):   # the worker gets the folder, and what still runs, as it is now
                    log(f"NOTE {project_files.line(part)}")
        reported = []   # the attempts whose report calls are still to be made
        if not dry_run:
            due = _named_now(spec, plan, runs, stages)
            older = {run.run_id for run in runs if run.done("prepare") and payers.older_commands(run.state)}
            reported = [item for item, run in zip(plan, runs) if (not stages or {"narrate", "extract"} & {*stages}) and report_calls(run.harness, run.state, run.run_dir, run._can_start(stages))]
            for note in unrun_setup.own_notes(*due) + unrun_setup.payer_notes(due[0], [(c, r) for c, r in due[1] if f"{c['id']}-r{r}" not in older], reported):
                log(f"NOTE {note}")
            if any(run._can_start(stages) and not run.done("prepare") for run in runs) and (why := other_shell.no_marks(spec)):
                log(f"WARNING {why}")
            if why := given.marks_lost(spec):
                log(f"WARNING {why}")
        if not recovery:
            meta_before = meta.get("trial_sha256"), meta.get("planned_at"), meta.get("task_prompt_sha256")
            made_in = {key: meta[key] for key in ("trial_file", "output_dir") if dry_run and meta.get(key) is not None}   # a look does not say that a renamed folder was made here
            here = met(spec)
            if dry_run:   # it says nothing of marks that it would drop
                here["given"] = inputfiles._dict(meta.get("met")).get("given") or []
            contract = cells_contract(spec)   # a cell that is out of the plan today can come back
            before = inputfiles._dict(meta.get("cells_contract"))
            contract["cells"] = {**inputfiles._dict(before.get("cells")), **contract["cells"]}
            meta.update({
                "trial_id": spec["trial"]["id"], "product": spec["trial"]["product"], "trial_file": spec["path"],
                "output_dir": str(out),
                "trial_sha256": spec["sha256"], "task_prompt_sha256": spec["task"]["prompt_sha256"],
                "skill_revision": skill_fingerprint(), "order_seed": spec["trial"]["order_seed"],
                # a request for named attempts is not a new plan: it keeps the order an earlier run recorded
                "order": (only_runs is not None and isinstance(meta.get("order"), list) and meta["order"])
                         or [f"{c['id']}-r{r}" for c, r in plan],
                "parallel": parallel,
                "met": here, "cells_contract": contract, "task_inputs": task_inputs(spec),
                "planned_at": now(),
                "normalized_profiles": profiles,
                "configurations": [{
                    "cell": c["id"], "environment": c.get("environment"),
                    "agent_configuration": c.get("agent_configuration"),
                    "environment_profile_sha256": sha256_bytes(json.dumps(
                        specmod.environment_for(spec, c), sort_keys=True).encode())
                        if specmod.environment_for(spec, c) else None,
                    "agent_configuration_sha256": sha256_bytes(json.dumps(
                        specmod.agent_configuration_for(spec, c), sort_keys=True).encode())
                        if specmod.agent_configuration_for(spec, c) else None,
                } for c in spec["cells"]],
            })
            if inputs.started and not inputs.record and meta_before[0]:
                meta.setdefault(inputfiles.OLDER_TRIAL, meta_before[0])
                meta.setdefault(inputfiles.OLDER_PLAN, meta_before[1])
            if not dry_run:   # of all attempts made here, for project_files._asks_elsewhere: a rename or a copy takes them along
                settled = {*kept_reports.run_tokens(meta)}   # but for what an owed cleanup holds
                made = [kept_reports.token_of(copy) for _, copy in kept_reports.all_apart() if kept_reports.token_of(copy) in settled and project_files.owes_in(os.path.dirname(os.path.dirname(copy)), os.path.basename(copy), Path(copy))] + [kept_reports.token_of(folder) for _, folder in project_files.attempts_of(out)]
                for run in runs:
                    if run._can_start(stages) and not run.done("prepare"):
                        run.token = _rand()
                        made.append(run.token)
                meta["run_tokens"] = [token for token in dict.fromkeys(made) if token]
            meta.pop("wall_clock_comparable", None)  # an older ajx's word for the whole folder; each attempt keeps its own
            write_json(out / "matrix-plan.json", {**meta, **made_in})
            if not dry_run:
                _record_inputs(inputs, spec, log)
                inputs.note_start(spec)
            # The saved copy is replaced, never written through: a link or a hard link left under its
            # name must not lead the copy onto another file.
            saved, tmp = out / "task-prompt.md", None
            old = saved.read_bytes() if saved.is_file() else b""
            if old.strip() and sha256_bytes(old) not in (meta_before[2], spec["task"]["prompt_sha256"]):
                util.keep_page(saved, "was changed after ajx wrote it")
            try:
                handle, tmp = tempfile.mkstemp(dir=out, prefix=".task-prompt-")
                # The text the worker gets and the plan's hash names, not what the file may hold by now.
                with os.fdopen(handle, "wb") as copy:
                    copy.write(spec["task"]["prompt_text"].encode("utf-8"))
                shutil.copymode(spec["task"]["prompt_path"], tmp)   # as open to others as the prompt itself
                os.replace(tmp, saved)
            except OSError as exc:
                if tmp:
                    Path(tmp).unlink(missing_ok=True)
                raise specmod.SpecError(f"cannot save a copy of the task prompt as {saved}: "
                                        f"{exc.strerror or exc}") from None
        if dry_run:
            return meta
        together = _Crowd(min(parallel, len(runs)))
        for run in runs:
            run.crowd, run.reports, run.had_output = together, reports, os.path.lexists(run.run_dir / "execute.raw.jsonl")

        def look(last=False):
            if reports.ended:
                return
            reports.ended = last
            back, lost = reports.end() if last else reports.look()
            if back:
                log(f"NOTE reports of {inputfiles.listing(back)} were gone: something deleted them while ajx was at work, maybe a command of a later attempt. "
                    "ajx put back the files that it knew. What a person or a command wrote there meanwhile can be lost: look at your own notes and changes. If you took a secret out of them meanwhile, do it again.")
            for run in runs:
                run.output_there()
            for name in sorted(lost, key=os.fsencode) if last else ():
                if not lost[name]:
                    log(f"NOTE the reports of {name} are gone: something removed them while ajx was at work, and ajx has no copy. The next `ajx run` makes the attempt anew, and that is paid again. "
                        "What its [[setup]] or its worker had made can still be there: look for that by hand.")

        def reports_end():
            if not reports.looked:
                reports.looked = True
                for run in runs:   # a stop can come before the turn of some
                    reports.starts(run.run_id, bool(run.state["stages"]))
                look()

        reports.begin()
        owner.note_owner(out, changed=project_files._change_times(spec["path"], spec["task"].get("prompt_path")))
        project_files.settles(out)
        try:
            if parallel == 1:
                for run in runs:
                    _goes(run, stages, keep_workspace)
            else:
                _go_parallel(runs, parallel, stages, keep_workspace)
        except BaseException as stop:   # after a run that ended, its status says it
            reports_end()
            for run in runs:
                setups = run.state.get("setups") or {}
                if isinstance(stop, KeyboardInterrupt) and run.held_back and setups and setups["ended"] < setups["of"]:
                    run.log(f"[{run.run_id}] what its [[setup]] commands had started can still be there, for no [[teardown]] command ran. "
                        f"{render.cleanup_way(run.state, leftover.cleanup_command(run.state, run.run_id))}")
                if left := left_running(run.state, run.run_dir):
                    run.log(f"[{run.run_id}] {left}")
            project_files.stopped_says(spec, runs, log)
            raise
        finally:
            reports_end()
            kept.store(out).finish()
            end_owed_check_servers()
            util.OUTPUTS[str(out)] = reports.hold   # the report of all attempts can take a paid call, and another project come here
            since = inputs_since(spec, skills=not recovery)
            if not recovery or any("verify" in run._wanted for run in runs):   # cleanup makes no verdict
                since.note_end(spec)
                try:   # a person can delete a failed attempt's folder before the next run
                    meta["met"] = met(spec)
                    write_json(out / "matrix-plan.json", meta)
                except OSError:
                    pass
            elif meta:   # a cleanup can have been given another key
                meta["met"] = {**inputfiles._dict(meta.get("met")), "given": given.marks_to_keep(spec, out)}
                with suppress(OSError):
                    write_json(out / "matrix-plan.json", meta)
            reports.hold()
        # Named stages start what they name: the asks are grouped again only when one of them extracted asks.
        kept_only = bool(stages) and not any(run.extracted for run in runs)
        try:
            def calls(message):
                if message.startswith("synthesis: one reporter model call") and (said := unrun_setup.report_payer(spec, plan)) and not unrun_setup.report_payer(spec, reported):
                    log(f"NOTE {said}")
                log(message)
            how = {"synthesize": synthesize and not recovery, "log": calls, "changed_since": since.since()}
            try:
                render.matrix_report(spec, kept_only=kept_only, **how)
            finally:
                look(True)
                if reports.again:
                    render.matrix_report(spec, kept_only=True, **how)   # no model call, and after Ctrl-C too
        except BaseException:
            project_files.stopped_says(spec, runs, log)
            raise
    finally:
        util.OUTPUTS.pop(str(out), None)
        try:
            if look:   # what ajx wrote last holds until it has read all of it: the report of all attempts can take a paid call
                look(True)
        finally:
            release_lock(lock)
            if of:
                release_lock(of)
    return meta
