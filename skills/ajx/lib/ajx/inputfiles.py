"""The files a check can read. A check runs a command, and ajx cannot know which files that command
opens. So a run records every file of the trial folder and of the starting files, with its content's
digest, in <output>/input-files.json, and a later command compares. A file that was there and is changed
or gone, or a new file in a folder that held files then, means the recorded verdicts are not about today's
files: `ajx run` refuses the folder and the other surfaces say so. Another new file (notes, a saved log), and
a file that was written while the trial's own commands ran, is only mentioned.

Not compared: ajx's own folders (spec._fixture_rule), .git, trial files (the tables of this trial's are
compared by themselves), and any file outside the two folders.

internal/spec/inputfiles.go is the same code; the record is shared."""

import hashlib
import hmac
import json
import os
import re
import secrets
import socket
import stat
import time
import tomllib
import unicodedata
from pathlib import Path

from . import spec as specmod
from .util import now, own_folder, parse_ts, read_json, same_process, seconds_between, write_json

INPUTS_FILE = "input-files.json"
# the most files one folder may hold to be compared, and how much of it is read whole: one file, and all together
MAX_FILES, MAX_WHOLE, MAX_BYTES = 100000, 64 << 20, 1 << 30
CHANGED_SINCE = "Changed since these runs:"
CHANGED_SINCE_HELP = ("The results are from before that change, and the worker or a check may depend on it. "
                      "To check today's files and settings, run in a new output directory.")
_STARTED = time.time()
_MARKS = {}   # (path, read whole) -> (stats, mark): one process reads an unchanged file once


class InputCheck:
    """What a comparison of the record with today's files found."""

    def __init__(self):
        self.fresh = []       # of changed: a new file or an old answer of doctor, written since this command began, as by `| tee doctor.txt`
        self.changed = []     # the verdicts are older than these: "expected.csv (changed)"
        self.unsure = []      # "notes.md (new)", or a file the trial's own commands may have written
        self.unknown = ""     # why (some of) the files cannot be compared
        self.record = None    # the record the attempts were made with
        self.started = False  # the output folder holds attempts
        self.now = {}
        self.ended = {}       # "<folder>/<file>" -> [its mark today, or None when gone; "unsure" or "changed"]
        self.saved = []       # files this command's own output goes to

    def note_end(self, spec):
        """Record what differs now that a run has ended. A file that is put back later must not make the verdicts
        look as if they were about it, and one that a command of the trial wrote stays known as that."""
        path = Path(spec["trial"]["output_dir"]) / INPUTS_FILE
        try:
            record = _read(path)
            if record:
                write_json(path, {**record, "during": {**_dict(record.get("during")), **self.ended},
                                  "ended_at": self.now["recorded_at"]})
        except (OSError, ValueError, TypeError):
            pass   # without the note, one more file is refused or one fewer named

    def unsure_lines(self):
        """The sentences for what ajx cannot tell."""
        lines = []
        if self.unsure:
            lines.append(f"ajx cannot tell whether these files matter to the recorded results: {listing(self.unsure)}.")
        if self.unknown:
            lines.append(f"ajx cannot tell whether everything that a check can read is unchanged: {self.unknown}.")
        return lines

    def save(self, spec):
        """Write the record. With one already there, its files stay what the recorded attempts were made
        with; only ajx's own files are added. The settings are those of today: a changed one was refused
        before."""
        secret = any(_secret_file(name) for files in self.now["files"].values() for name in files or {})
        keyed = _dict(_dict(self.record).get("settings")).get("key")   # by a cell that is out of the plan today
        settings, key = _settings_record(spec, True, secret or bool(keyed))
        record = {**self.now, "settings": settings}
        if self.record is not None:
            record.update({name: self.record.get(name) for name in ("files", "opened", "doctor_said", "recorded_at", "preflights", "during", "ended_at")})
            before = _dict(self.record.get("settings"))
            cells = _dict(before.get("cells"))
            if before.get("key") != settings["key"]:
                # The old key is gone: compared with today's file from now on, and named as that. The settings of a
                # cell that is out of the plan cannot be compared any more.
                today = self.now["files"]
                lost = {f"{label}/{name}": ["", _LOST_KEY] for label, files in record["files"].items() if key
                        for name, mark in _dict(files).items()
                        if str(mark).startswith("keyed") and name in (today.get(label) or {})}
                during = {name: ["keyed", end[1]] if isinstance(end, list) and len(end) == 2
                          and str(end[0]).startswith("keyed") else end for name, end in _dict(record.get("during")).items()}
                if during or lost:
                    record["during"] = {**during, **lost}
                record["files"] = {label: {
                    name: _seal(key, name, today[label][name]) if key and str(mark).startswith("keyed")
                    and name in (today.get(label) or {}) else mark
                    for name, mark in files.items()} if isinstance(files, dict) else files
                    for label, files in record["files"].items()}
                cells = {cell: {name: "set" if tag is not None else None for name, tag in _dict(tags).items()}
                         for cell, tags in cells.items()}
            for cell, tags in settings["cells"].items():
                if tags[VERSION_CMD] is None:   # so can the command
                    tags[VERSION_CMD] = _dict(cells.get(cell)).get(VERSION_CMD)
            settings["cells"] = {**cells, **settings["cells"]}   # a cell that is out of the plan today can come back
        elif secret:
            record["files"] = {label: files and {
                name: mark if not _secret_file(name) else _seal(key, name, mark) if key else "keyed"
                for name, mark in files.items()} for label, files in record["files"].items()}
        write_json(Path(spec["trial"]["output_dir"]) / INPUTS_FILE, record)


def own_record(value):
    """Whether value is a record ajx wrote."""
    return (isinstance(value.get("recorded_at"), str) and value["recorded_at"] != ""
            and value.get("files") is not None and value.get("ajx_files") is not None)


def _read(path):
    """The record; empty when there is none that ajx wrote."""
    try:
        record = _dict(read_json(path, {}))
    except (OSError, ValueError, RecursionError):
        return {}
    return record if own_record(record) else {}


def _dict(value):
    return value if isinstance(value, dict) else {}


def _key(name):
    """A file name that JSON can hold in both CLIs."""
    return os.fsencode(name).decode("utf-8", "backslashreplace")


def _hash_file(path, limit=None):
    h, read = hashlib.sha256(), 0
    with open(path, "rb") as fh:
        while limit is None or read < limit:
            block = fh.read(1 << 20 if limit is None else min(1 << 20, limit - read))
            if not block:
                break
            h.update(block)
            read += len(block)
    return h.hexdigest(), read


def _changed_at(info):
    """When the file's content, name or mode last changed: a copy or an unpacked archive can carry an old
    modification time."""
    return max(info.st_mtime, info.st_ctime)


def _hash_ends(path, size):
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        for at in (0, max(0, size - (1 << 20))):
            fh.seek(at)
            h.update(fh.read(1 << 20))
    return h.hexdigest()


def _mark(path, info, whole):
    """What is recorded of a file: its content's sha256 and size, and whether it can be executed. Of a file
    too big to read each time it is "part", the sha256 of its two ends, the size and the modification time."""
    executable = " x" if info.st_mode & 0o111 else ""
    stats = (info.st_size, info.st_mtime_ns, info.st_ctime_ns)
    old = _MARKS.get((path, whole))
    if not old or old[0] != stats:
        try:
            if whole:
                digest, size = _hash_file(path)
                text = f"{digest} {size}"
            else:
                text = f"part {_hash_ends(path, info.st_size)} {info.st_size} {info.st_mtime_ns}"
        except OSError:
            return "unreadable"
        old = _MARKS[path, whole] = (stats, text)
    return old[1] + executable


def _log_file(name):
    """A saved log of a run, by its name."""
    return name.endswith(".log") or name == "nohup.out"


def _never_input(name):
    """Files of tools and editors, which no person means as an input."""
    return (name in (".git", ".DS_Store", ".pytest_cache", ".idea", ".vscode")
            or name in (".lock", "matrix-plan.json.tmp")   # another trial's output folder, just being made
            or name.endswith((".swp", "~"))
            or name.startswith(".") and name.endswith(".tmp"))   # the console's, while it saves


def _tree(spec, root, skip):
    """(files, seen) below root: {relative path: mark} and {relative path: (real path, stat)}, links followed
    as the fixture copy follows them; (None, {}) when root holds too much to compare."""
    ignore = specmod._fixture_rule(spec, root)[1]
    files, seen, open_folders, total = {}, {}, set(), 0

    def walk(folder, real, rel):
        nonlocal total
        try:
            names = sorted(os.listdir(folder), key=os.fsencode)
        except OSError:
            return True
        open_folders.add(real)
        try:
            for name in names:
                if _never_input(name):
                    continue
                path, target, key = os.path.join(folder, name), os.path.join(real, name), rel + _key(name)
                try:
                    info = os.lstat(path)
                except OSError:
                    continue
                link = stat.S_ISLNK(info.st_mode)
                if (link or stat.S_ISDIR(info.st_mode)) and ignore(folder, [name]):
                    continue
                if link:
                    try:
                        info, target = os.stat(path), os.path.realpath(path, strict=True)
                    except OSError:
                        continue   # it leads nowhere; what it leads to later is new then
                if skip(target, info):
                    continue
                if stat.S_ISDIR(info.st_mode):
                    if target not in open_folders and not walk(path, target, key + "/"):
                        return False
                    continue
                if not stat.S_ISREG(info.st_mode):
                    continue
                if len(files) >= MAX_FILES:
                    return False
                whole = info.st_size <= MAX_WHOLE and total + info.st_size <= MAX_BYTES
                total += info.st_size if whole else 0
                files[key] = _mark(target, info, whole)
                seen[key] = (target, info)
            return True
        finally:
            open_folders.discard(real)

    return (files, seen) if walk(root, root, "") else (None, {})


# the settings compared per cell, with the words a person reads
SETTINGS = (("env", "the [env] values"), ("worker", "the worker's command ([adapters])"), ("runner", "[runner]"))
# the cell keys that matrix-plan.json holds as they are written (runner.cells_contract), and the names of a cell
CONTRACT_KEYS = ("harness", "model", "effort", "config", "auth", "args", "runner", "environment", "agent_configuration",
                 "shell_startup", "permission_mode", "permission_args")
CELL_NAMES = ("id", "group", "env")
# compared like them; without it the version is not known any more, which runner.refuse_version says, and the run goes on
VERSION_CMD = "trial product_version_cmd"
# the keys of an [auth.NAME] table that ajx itself only asks or warns with
AUTH_CHECKS = ("identity_cmd", "model_env")


def _sign_in(spec, cell):
    """(name, table) of the sign-in a cell or the reporter uses; the table is {} when it is a built-in type."""
    ref = cell.get("auth") or specmod.harness_for(spec, cell["harness"]).default_auth
    return ref, (spec.get("auth") or {}).get(ref) or {}


def _sign_in_settings(spec, cell):
    """"auth": the mark that the table is recorded, key by key. A value that says nothing is no value."""
    table = _sign_in(spec, cell)[1]
    return {"auth": None, **{f"auth {k}": v for k, v in table.items() if k not in AUTH_CHECKS and v not in ({}, [], "")}}


def _settings(spec):
    """The values, per cell, that decide what a worker and a check do and that no other record in the output
    folder holds. None: not set."""
    out = {}
    for cell in spec["cells"]:
        env = {**spec["env"], **{k: str(v) for k, v in (cell.get("env") or {}).items()}}
        conf = cell.get("runner") or spec.get("runner")
        out[cell["id"]] = {"env": env or None, "worker": spec["adapters"].get(cell["harness"]) or None,
                           "runner": conf if conf and conf not in ("local", {"type": "local"}) else None,
                           **_sign_in_settings(spec, cell), VERSION_CMD: spec["trial"].get("product_version_cmd") or None,
                           # a plugin can read any key of its cell
                           **{f"cell {k}": v for k, v in cell.items() if k not in (*CONTRACT_KEYS, *CELL_NAMES)}}
    return out


def _attempts(out, every=False):
    """[(cell id, run folder, state)] of the attempts that keep something of what they were made with. One whose
    start failed or was cut (a preflight, the setup) has no worker's result; every: those too."""
    found = []
    for path in sorted((Path(out) / "runs").glob("*/state.json")):
        try:
            state = _dict(read_json(path, {}))
        except (OSError, ValueError, RecursionError):
            state = {}   # damaged: it counts
        stages = _dict(state.get("stages"))
        if every or _dict(stages.get("prepare")).get("status") not in ("error", "interrupted", "running") or "execute" in stages:
            found.append((path.parent.name.rpartition("-r")[0], path.parent, state))
    return found


def used_cells(out):
    """The cells whose settings the recorded attempts depend on."""
    return {cell for cell, _, _ in _attempts(out)}


def reporter_used(out):
    """Whether something in the output folder was written by the reporter: a register of asks, a journey in the agent's
    place, a synthesis. A reporter that could not sign in wrote nothing: its sign-in can be put right, and another
    reporter can take over. A damaged record cannot say no."""
    if (Path(out) / "synthesis" / "clusters.json").exists():
        return True
    for path in (Path(out) / "runs").glob("*/state.json"):
        try:
            state, asks = read_json(path, {}), read_json(path.parent / "asks.json", {})
            done = state.get("extract")
            if (state.get("narrate") or {}).get("reconstruction") or asks.get("extraction_status") == "ok" \
                    or done and not done.get("is_error"):
                return True
        except (OSError, ValueError, AttributeError, RecursionError):
            return True
    return False


def settings_key(trial_file, create):
    """The secret the settings' digests are made with. An output folder is shared (a CI artifact, a report),
    and a plain digest of a short password can be guessed there. So the key stays beside the trial file, which
    holds the values themselves; nothing in the output folder can be tested without it. "" when there is none
    and none may or can be made."""
    folder = Path(trial_file).parent / ".ajx-console"
    path = folder / "settings.key"

    def read():
        try:
            key = path.read_text(encoding="ascii").strip()
        except (OSError, ValueError):
            return ""
        return key if len(key) == 64 else ""

    if read() or not create:
        return read()
    try:
        own_folder(folder, ours=True, mode=0o700)   # the key must not be committed beside the digests
        try:
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        except FileExistsError:
            for _ in range(10):   # another run is writing it now
                time.sleep(0.02)
                if read():
                    return read()
            fd = os.open(path, os.O_WRONLY | os.O_TRUNC)   # damaged: no digest can be tested with it
        with os.fdopen(fd, "w", encoding="ascii") as fh:
            fh.write(secrets.token_hex(32) + "\n")
    except OSError:
        return ""
    return read()


def keyed_digest(key, text):
    return hmac.new(key.encode(), text.encode("utf-8", "surrogatepass"), "sha256").hexdigest()


def _settings_record(spec, create, used=False):
    """(what is kept of the settings: that one is set, and its keyed digest; the key). used: something else
    needs a key."""
    settings, reporter = _settings(spec), _sign_in_settings(spec, spec["reporter"])
    used = used or any(v is not None for values in (*settings.values(), reporter) for v in values.values())
    key = settings_key(Path(spec["path"]).resolve(), create) if used else ""

    def tag(name, value):
        if value is None:
            return None
        text = json.dumps(value, ensure_ascii=False, sort_keys=True, default=str)
        return keyed_digest(key, f"{name}\0{text}") if key else "set"

    def tags(values):
        return {name: tag(name, v) for name, v in values.items()}

    return {"key": keyed_digest(key, "key") if key else None, "trial_sha256": spec["sha256"],
            "cells": {cell: tags(values) for cell, values in settings.items()}, "reporter": tags(reporter)}, key


def _compare_settings(c, spec):
    """Adds the settings that changed."""
    saved = _dict(c.record.get("settings"))
    if saved.get("trial_sha256") == spec["sha256"]:
        return   # the trial file is, byte for byte, the one the last run read
    today, unknown = _settings_record(spec, False)[0], False
    comparable = saved.get("key") is not None and saved["key"] == today["key"]
    cells, used = _dict(saved.get("cells")), used_cells(spec["trial"]["output_dir"])
    pairs = [(cell["id"], cell, _dict(cells[cell["id"]]), today["cells"][cell["id"]])
             for cell in sorted(spec["cells"], key=lambda cell: cell["id"]) if cell["id"] in cells and cell["id"] in used]
    if isinstance(saved.get("reporter"), dict) and reporter_used(spec["trial"]["output_dir"]):
        pairs.append(("the reporter", spec["reporter"], saved["reporter"], today["reporter"]))
    older = _settings_record(spec["_older"], False)[0]["cells"] if comparable and spec.get("_older") else {}
    words = dict(SETTINGS)
    for name in [*words, *sorted({name for _, _, was, is_ in pairs for name in (*was, *is_)} - words.keys())]:
        changed = {}
        for who, cell, before, after in pairs:
            was, is_ = before.get(name), after.get(name)
            if was is None and is_ is None or name == VERSION_CMD and is_ is None or name not in words and "auth" not in before:   # an older ajx made the attempts
                continue
            if was is None or is_ is None or comparable and was not in (is_, (older.get(who) or {}).get(name)):
                kind, _, key = name.partition(" ")
                what = (words.get(name) or (f"[auth.{_sign_in(spec, cell)[0]}] {key}" if kind == "auth" else key if kind == "trial" else f"the cell key {key}"))
                changed.setdefault(what, []).append(who)
            elif not comparable:
                unknown = True
        c.changed += [f"{what} of {'+'.join(who)} (changed)" for what, who in changed.items()]
    if unknown:
        c.changed.append(f"{Path(spec['path']).name} (changed, and the key to compare its [env], [adapters], [runner] and "
                         "[auth] with is gone from .ajx-console)")


def command_values(spec, cell):
    """What an attempt keeps of the variables that the trial file gives its commands: keyed digests, never a value."""
    now = _settings_record(spec, False)[0]
    return {"trial_sha256": spec["sha256"], "key": now["key"],
            "values": {name: tag for name, tag in _dict(now["cells"].get(cell["id"])).items()
                       if name in ("env", "auth") or name.startswith("auth ")},
            "chosen": _chosen_values(spec, cell)}


def _chosen_values(spec, cell):
    """The settings that make ajx set variables of its own, over those of the trial: the cache folders, ZDOTDIR, and
    those of a sign-in."""
    ref, table = _sign_in(spec, cell)
    return {"cache": spec["trial"].get("cache"), "sign_in": table.get("type") or ref,
            **({} if specmod.environment_for(spec, cell) else {"shell_startup": cell.get("shell_startup")})}


def _recorded_choice(run_dir):
    """What an older ajx recorded of them for the attempt in run_dir."""
    try:
        record = _dict(read_json(Path(run_dir) / "environment.json", {}))
    except (OSError, ValueError):
        return {}
    cache = str(record.get("cache_state") or "").partition(" ")[0]
    return {"cache": cache and ("isolated" if cache == "isolated" else "shared"), "sign_in": _dict(record.get("auth")).get("type"),
            "shell_startup": _dict(_dict(record.get("env_checks")).get("shell_startup")).get("requested_mode")}


# What matrix-plan.json keeps of the trial file that attempts of an older ajx were made with: its own trial_sha256 is
# written anew by each run.
OLDER_TRIAL = "older_trial_sha256"
OLDER_PLAN = "older_planned_at"   # when that plan was written
OLDER_RAN = "is newer than this attempt, so it may have changed, and an older ajx ran since without a record of the first [env] and [auth] values"
CANNOT_TELL = "ajx cannot tell whether its commands would get the same values: "


def _gives_values(run_dir):
    """The trial gave the worker of this attempt variables, as far as an older ajx recorded that; a name that ajx
    itself set counts when it is not known here."""
    from .spec import CACHE_VARS
    try:
        record = _dict(read_json(Path(run_dir) / "environment.json", {}))
    except (OSError, ValueError):
        record = {}
    names = record.get("worker_env_names")
    # Only what ajx set itself, over any value of the trial.
    own = {"AJX_RUN_TOKEN", "AJX_TRIAL_DIR"}
    if _dict(record.get("auth")).get("type") == "claude-bedrock":
        own.add("CLAUDE_CODE_USE_BEDROCK")
    if str(record.get("cache_state") or "").startswith("isolated"):
        own.update(CACHE_VARS)
    if _dict(_dict(record.get("env_checks")).get("shell_startup")).get("requested_mode") == "skip":
        own.add("ZDOTDIR")
    return not isinstance(names, list) or any(n not in own for n in names)


def _older_plan_lies(spec, plan, run_dir):
    """The plan was written after the attempt was made, so its hash can be of another trial file, unless that file is
    older than the attempt."""
    try:
        # of the folder's first attempt: a later one can have waited with values that were read before
        made = min((state["stages"]["prepare"]["at"] for _, _, state in _attempts(Path(run_dir).parent.parent, every=True)
                    if (_dict(state.get("stages")).get("prepare") or {}).get("at")), key=parse_ts)
        if seconds_between(made, plan.get(OLDER_PLAN) or plan.get("planned_at")) <= 0:
            return False
    except (OSError, ValueError, TypeError, KeyError, AttributeError):
        return False
    try:
        return _changed_at(os.stat(spec["path"])) > parse_ts(made).timestamp()
    except OSError:
        return True


def values_change(spec, cell, kept, run_dir):
    """Why the variables that a command of the trial gets today may not be those that the attempt with these
    command_values ran with; "" when they are the same. An older ajx kept none (None): then the records of the output
    folder and of the attempt in run_dir say it. What the shell itself sets is on no record. The native CLI's ValuesChange is the same."""
    file, lies = Path(spec["path"]).name, False
    if isinstance(kept, dict):
        chosen = _dict(kept.get("chosen"))
    else:
        chosen = _recorded_choice(run_dir)
        out = Path(spec["trial"]["output_dir"])
        saved = _dict(_read(out / INPUTS_FILE).get("settings"))
        kept = {**saved, "values": _dict(saved.get("cells")).get(cell["id"])}
        try:
            plan = _dict(read_json(out / "matrix-plan.json", {}))
        except (OSError, ValueError):
            plan = {}
        if plan.get(OLDER_TRIAL) or kept["values"] is None:
            kept = {"trial_sha256": plan.get(OLDER_TRIAL) or plan.get("trial_sha256")}
            lies = _older_plan_lies(spec, plan, run_dir)
    if kept.get("trial_sha256") is None or kept["trial_sha256"] == spec["sha256"] and not lies:   # nothing says that the file changed
        return ""
    now, before = command_values(spec, cell), _dict(kept.get("values"))
    for name, what in (("cache", "trial.cache"), ("shell_startup", f"the shell_startup of {cell['id']}"), ("sign_in", f"the sign-in of {cell['id']}")):
        if chosen.get(name) and now["chosen"].get(name) and chosen[name] != now["chosen"][name]:
            return f"{what} changed since"
    if not before:
        today = now["values"]
        if _gives_values(run_dir) or today.get("env") is not None or len(today) > 2:   # more than "env" and "auth"
            if lies:
                return f"{CANNOT_TELL}{file} {OLDER_RAN}"
            return f"{CANNOT_TELL}{file} changed since, and an older ajx did not record its [env] and [auth] values"
        return ""
    old = command_values(spec["_older"], cell)["values"] if spec.get("_older") else {}
    comparable, unknown = kept.get("key") is not None and kept["key"] == now["key"], ""
    for name in sorted({*before, *now["values"]}):
        was, is_ = before.get(name), now["values"].get(name)
        if name != "env" and not name.startswith("auth") or was is None and is_ is None:
            continue
        if name != "env" and "auth" not in before:
            continue   # nor did that one, but the folder's other records are compared without it too
        if was is None or is_ is None or comparable and was not in (is_, old.get(name)):
            return (f"the [env] values of {cell['id']} changed since" if name == "env"
                    else f"the [auth] table of {cell['id']} changed since")
        if not comparable:
            unknown = f"{CANNOT_TELL}{file} changed since, and the key to compare its [env] and [auth] values with is gone from .ajx-console"
    return unknown


def unrecorded(c, spec):
    """Whether attempts of a cell of the plan were made by an ajx that did not record their permissions and sign-in."""
    cells, used = _dict(_dict(_dict(c.record).get("settings")).get("cells")), used_cells(spec["trial"]["output_dir"])
    return any("auth" not in _dict(cells.get(cell["id"])) for cell in spec["cells"] if cell["id"] in used)


def _saved_outputs():
    """`ajx run trial.toml > out.txt` writes a file of its own beside the trial."""
    out = []
    for fd in (1, 2):
        try:
            info = os.fstat(fd)
        except OSError:
            continue
        if stat.S_ISREG(info.st_mode):
            out.append(info)
    return out


_BANNER = "   ░███        ░█████ ░██    ░██".encode()
_VERDICT = re.compile(rb"(READY: |NOT READY|NOT FULLY CHECKED: |CONFIG OK, SIGN-IN NOT CHECKED: )")


def _doctor_said(path, info):
    """Whether a file holds the whole answer of one `ajx doctor`, from the banner to the verdict, or its --json
    document. The name proves nothing, and a file with anything after the answer is the person's."""
    if not 100 <= info.st_size <= 4 << 20:
        return False
    try:
        with open(path, "rb") as fh:
            head = fh.read(len(_BANNER))
            if head[:1] != b"{" and head != _BANNER:
                return False
            rest = fh.read()
        if head[:1] == b"{":
            said = json.loads(head + rest)
            return said.get("command") == "doctor" and None not in (said.get("schema_version"), said.get("exit_code"))
    except (OSError, ValueError, RecursionError):
        return False
    return bool(_VERDICT.match(rest.rstrip(b"\n").rpartition(b"\n")[2]))


def check(spec, doctor=False):
    """Compare today's files with the record in the trial's output folder. Writes nothing.
    `doctor`: a file that the attempts knew and that the command's own output goes to is a changed one
    (`ajx doctor t.toml > expected.csv`), never ajx's."""
    out = Path(spec["trial"]["output_dir"])
    c = InputCheck()
    record = _read(out / INPUTS_FILE)
    c.started = any((out / "runs").glob("*/state.json"))
    if c.started and _dict(record.get("files")):
        c.record = record
    trial_file = str(Path(spec["path"]).resolve())
    base = os.path.dirname(trial_file)
    own = {os.path.realpath(os.path.join(base, p)) for p in _texts(record.get("ajx_files"))}   # files ajx wrote
    outputs = _saved_outputs()

    def skip_but(folder):
        def skip(real, info):
            if real in (folder, trial_file) or real in own:
                return True
            if not doctor and any(os.path.samestat(o, info) for o in outputs):   # doctor's: see _compare_files
                own.add(real)
                c.saved.append(real)
                return True
            return False
        return skip

    roots = [("trial", base, None)]
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        fixture = str(Path(fixture).resolve())
        if not specmod._inside(fixture, base):
            roots.append(("fixture", fixture, base))
    files, opened, times, began = {}, [], None, now()
    said = []   # files that hold an answer of doctor
    for label, root, other in roots:
        files[label], seen = _tree(spec, root, skip_but(other))
        if c.record is not None:
            times = times or _CommandTimes(out, c.record)
            _compare_files(c, label, root, files[label], seen, base, fixture, own, times, outputs, doctor)
            continue
        for key, (path, info) in sorted(seen.items()):
            if _other_trial(path) and not _only_starting(path, base, fixture):
                del files[label][key]   # never compared, and its digest could be of an [env] value
            elif label == "trial" and not (fixture and specmod._inside(path, fixture)) and _doctor_said(path, info):
                said.append(key)   # the next answer has other words: see _compare_files
            # Written since this command began, or made for it (`ajx run | tee run.txt`): the output of this very
            # command, or of the one before it in a pipe.
            elif label == "trial" and "/" not in key and _since_start(info):
                opened.append(key)
    if c.record is not None:
        _compare_settings(c, spec)
    c.now = {"schema_version": 1, "recorded_at": began, "files": files, "opened": opened, "doctor_said": said,
             "ajx_files": sorted(_key(os.path.relpath(p, base)) for p in own)}
    return c


def _since_start(info):
    return info.st_mtime > _STARTED or not info.st_size and info.st_mtime > _STARTED - 2


def _compare_files(c, label, root, today, seen, base, fixture, own, times, outputs, doctor):
    where = _key(os.path.relpath(root, base))
    was = c.record["files"].get(label)
    if not isinstance(was, dict):
        c.unknown = (f"ajx compares a folder of up to {MAX_FILES} files, and {root} held more when these attempts "
                     "were made")
        return
    if today is None:
        c.changed.append(f"{where} (holds more files than ajx can compare)")
        return
    held = set()   # the folders that held files
    for key in was:
        folder = os.path.dirname(key)
        while folder and folder not in held:
            held.add(folder)
            folder = os.path.dirname(folder)
    secret = settings_key(os.path.join(base, "x"), False)
    if not secret or _dict(c.record.get("settings")).get("key") != keyed_digest(secret, "key"):
        secret = ""
    opened, said = set(_texts(c.record.get("opened"))), set(_texts(c.record.get("doctor_said")))
    during = _dict(c.record.get("during"))
    other = {key.removeprefix(f"{label}/") for key in during if key.startswith(f"{label}/")}
    known = set()   # a file has more names when links lead to it: known or refused by one is no file of doctor's
    for key in sorted(was.keys() | today.keys() | other):
        then, there = key in was, key in today
        old, mark = str(was.get(key) or ""), today.get(key, "")
        name = os.path.normpath(os.path.join(where, key))
        if then and there and any(os.path.samestat(o, seen[key][1]) for o in outputs):
            known.add(seen[key][0])
        if there and old.startswith("keyed"):
            if not secret or old == "keyed":
                c.unsure.append(f"{name} (its key is gone from .ajx-console)")
                continue
            mark = _seal(secret, key, mark)
        # What the file was when a run ended: its time moves on, by a copy or a neighbour's change.
        ended = during.get(f"{label}/{key}")
        ended = ended if isinstance(ended, list) and len(ended) == 2 else None
        if not then and not there:
            if ended and ended[0] is not None:
                c.unsure.append(f"{name} (was there when a run ended)")
            continue
        if then and there and mark == old:
            if ended and ended[1] == _LOST_KEY:
                c.unsure.append(f"{name} (not compared when its key was lost)")
            elif ended and ended[0] != mark:
                c.unsure.append(f"{name} (was different when a run ended)")
            continue
        path = os.path.join(root, key)
        starting = bool(fixture) and specmod._inside(path, fixture)
        only = _only_starting(path, base, fixture)
        real, info = seen.get(key, (path, None))
        if not there and os.path.realpath(path) in own or there and not only and _other_trial(real):
            continue   # ajx writes there now, or it belongs to another trial
        # Where doctor's answer may lie: beside the trial, not in a starting file, also not behind a link.
        beside = there and not starting and label == "trial" and not (fixture and specmod._inside(real, fixture))
        answer = then and key in said   # it held one when the attempts were made
        new = not then and not ended   # a command of the attempts did not write it either
        to_it = there and any(os.path.samestat(o, info) for o in outputs)
        if beside and ((new or answer) and _doctor_said(real, info) or answer and doctor and to_it):
            continue
        if beside and new and to_it:
            c.saved.append(real)   # new, and no starting file: only what this command says
            continue
        at = _changed_at(info) if there else _folder_time(path)
        content = not then or not there or old.removesuffix(" x") != mark.removesuffix(" x")
        by_command = content and times.during(at)
        before_checks = content and not starting and label == "trial" and times.before_checks(at)
        log = _log_file(os.path.basename(key)) and not only
        what = "new" if not then else "changed" if there else "gone"
        end = [mark if there else None]
        if there and _secret_file(key) and not mark.startswith("keyed"):
            end = [_seal(secret, key, mark) if secret else "keyed"]
        as_it_ended = bool(ended) and ended[1] == "unsure" and (
            ended[0] == end[0] or there and str(ended[0]).startswith("keyed") and (not secret or ended[0] == "keyed"))
        if then and there and key in opened:
            c.unsure.append(f"{name} (written while a run began)")
        elif then and there and log and _grown(old, real):
            c.unsure.append(f"{name} (longer)")
        elif then and there and _same_ends(old, mark):
            c.unsure.append(f"{name} (too big to compare whole; its time changed)")
        elif by_command or before_checks or as_it_ended:
            c.ended[f"{label}/{key}"] = [*end, "unsure"]
            c.unsure.append(f"{name} ({what} while the attempts ran)")
        elif then or only or not log and _in_held_folder(key, held):
            c.ended[f"{label}/{key}"] = [*end, "changed"]
            c.changed.append(f"{name} ({what})")
            if to_it:
                known.add(real)   # refused under this name: not doctor's under another
            if beside and (new or answer) and _since_start(info):
                c.fresh.append(f"{name} ({what})")
        else:
            c.unsure.append(f"{name} ({what})")
    c.saved = [real for real in c.saved if real not in known]


def _texts(value):
    return [v for v in value if isinstance(v, str) and "\0" not in v] if isinstance(value, list) else []


def _only_starting(path, base, fixture):
    """path is in a folder of starting files and nothing else."""
    return bool(fixture) and specmod._inside(path, fixture) and not specmod._inside(base, fixture)


def _folder_time(path):
    """When the folder that held path last changed."""
    folder = os.path.dirname(path)
    while True:
        try:
            return os.stat(folder).st_mtime
        except OSError:
            if folder == os.path.dirname(folder):
                return 0
            folder = os.path.dirname(folder)


def _same_ends(a, b):
    """One of the marks is of a file read in part, and as far as they can be compared they agree."""
    x, y = a.split(), b.split()
    if len(x) < 2 or len(y) < 2 or "part" not in (x[0], y[0]):
        return False
    if x[0] == y[0]:
        return len(x) >= 4 and len(y) >= 4 and x[1:3] == y[1:3] and x[3] != y[3]
    if x[0] == "part":
        x, y = y, x
    return len(y) >= 4 and x[1] == y[2]


_SECRET_NAME = re.compile(r"(secrets?|tokens?|credentials?|api[_-]?keys?|passwords?|passwd|passphrase|pgpass|netrc|npmrc|pypirc"
                          r"|envrc|id_rsa|id_ed25519)([^a-z]|\Z)|\.(key|pem|env)(\.|\Z)|^pass\.|^auth\.json\Z")
_LOST_KEY = "key lost"   # the file's digest was made again with a new key, without a comparison


def _secret_file(key):
    """By its name a file that may hold a password or token. A plain digest of a short one could be guessed,
    so its digest is keyed like a setting's."""
    return bool(_SECRET_NAME.search(key[key.rfind("/") + 1:].lower()))


def _seal(secret, name, mark):
    return "keyed " + keyed_digest(secret, f"file\0{name}\0{mark}")


def note_own_files(spec, paths):
    """Record files ajx wrote for a person outside its output folder (`ajx export --dest`), so that they
    never look like the person's own."""
    path = Path(spec["trial"]["output_dir"]) / INPUTS_FILE
    try:
        record = _read(path)
        if record:
            base = Path(spec["path"]).resolve().parent
            own = [_key(os.path.relpath(os.path.realpath(p), base)) for p in paths]
            write_json(path, {**record, "ajx_files": sorted({*_texts(record.get("ajx_files")), *own})})
    except (OSError, ValueError, TypeError):
        pass   # a missing note only means one more file is named


def note_preflights(spec, start, end):
    """Record when `ajx doctor` ran the trial's preflight commands: they can write files, as they do in a run."""
    path = Path(spec["trial"]["output_dir"]) / INPUTS_FILE
    try:
        record = _read(path)
        if record and spec["preflight"]:
            known = record.get("preflights")
            record["preflights"] = [*(known if isinstance(known, list) else []), [start, end]][-50:]
            write_json(path, record)
    except (OSError, ValueError, TypeError):
        pass


def _in_held_folder(key, held):
    """A new file where files were before (cases/new.json) can be one a check picks up. Tools put theirs in
    folders whose name starts with a dot."""
    if key.startswith(".") or "/." in key:
        return False
    folder = os.path.dirname(key)
    while folder:
        if folder in held:
            return True
        folder = os.path.dirname(folder)
    return False


def _other_trial(path):
    """Whether the file is the trial file of another trial: the person, or ajx itself for one more attempt,
    edits it for that trial."""
    if not path.endswith(".toml"):
        return False
    try:
        raw = tomllib.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError, RecursionError):
        return False
    return isinstance(raw.get("trial"), dict) and "cells" in raw


def _grown(mark, path):
    """Whether the file still starts with the content of mark."""
    try:
        digest, size = str(mark).split()[:2]
        return _hash_file(path, int(size)) == (digest, int(size))
    except (OSError, ValueError):
        return False


class _CommandTimes:
    """The times in which the recorded attempts ran the trial's own commands and checks, and the time from the
    record to the first check. A file's time can lag the clock by a kernel tick or two, and the recorded times
    are cut to the millisecond."""

    def __init__(self, out, record):
        self.windows, self.first_verify = [], None   # None: no attempt has a verdict
        self.ran = []   # the windows, with those of runs that have ended: how long a command takes
        self.cuts = []   # since when an ajx that is gone left a command unfinished, and when a later one found that
        live = self._other_runner(out)
        self.recorded = self._time(record.get("recorded_at"))
        # What a command wrote before a run ended is noted ("during"). Any other change is later, even when the
        # clock of the disk lags behind, so only what ran after that is asked for its time.
        self.ended = self._time(record.get("ended_at")) or 0
        preflights = _read(out / INPUTS_FILE).get("preflights")
        for window in preflights if isinstance(preflights, list) else []:
            if isinstance(window, list) and len(window) == 2:
                self._add(*window)
        for run in (out / "runs").glob("*"):
            if (run / "verify.json").exists():
                window = _dict(_dict(self._load(run / "verify.json")).get("window"))
                self._add(window.get("start"), window.get("end"))
                start = self._time(window.get("start")) or 0
                self.first_verify = start if self.first_verify is None else min(start, self.first_verify)
            # A stage that was cut short has no such file; its marks say when it ran.
            state = _dict(self._load(run / "state.json"))
            for cut in state["cut"] if isinstance(state.get("cut"), list) else []:
                if isinstance(cut, list) and len(cut) == 2:
                    self._add_cut(*cut)
            stages = _dict(state.get("stages"))
            for name in ("prepare", "verify", "teardown"):
                stage = _dict(stages.get(name))
                if stage.get("status") == "running" and live:
                    self._add(stage.get("at"), "9999-01-01T00:00:00Z")
                elif stage.get("status") == "running":
                    self._add_cut(stage.get("at"), "9999-01-01T00:00:00Z")
                else:
                    self._add(stage.get("started_at"), stage.get("at"))
            for name in ("preflight.json", "setup.json", "teardown.json"):
                results = self._load(run / name)
                for res in results if isinstance(results, list) else []:
                    self._add(_dict(res).get("started_at"), _dict(res).get("stopped_at"))

    @staticmethod
    def _load(path):
        try:
            return read_json(path, None)
        except (OSError, ValueError, RecursionError):
            return None

    @staticmethod
    def _time(text):
        try:
            return parse_ts(text).timestamp()
        except (AttributeError, TypeError, ValueError, OverflowError):
            return None

    def _add(self, start, end):
        start, end = self._time(start), self._time(end)
        if start is None or end is None:
            return
        self.ran.append((start, end))
        if end > self.ended:
            self.windows.append((start - 0.025, end + 0.001))

    def _add_cut(self, since, found):
        since, found = self._time(since), self._time(found)
        if since is not None and found is not None and since >= self.ended \
                and since not in [cut[0] for cut in self.cuts]:
            self.cuts.append((since, found))

    def _other_runner(self, out):
        """Whether another ajx process runs this output folder now."""
        lock = _dict(self._load(out / ".lock"))
        pid = lock.get("pid")
        if not isinstance(pid, int) or pid <= 0 or pid == os.getpid() or lock.get("host") != socket.gethostname():
            return False
        return same_process(lock)

    def during(self, at):
        # How long a killed command went on is not known: while no attempt has a verdict from before, a change since
        # then can do no harm. Else it gets twice the time of the longest command, and 5 s.
        for since, found in self.cuts:
            if at < since - 0.025:
                continue
            # not a command of the cleanup that came later
            longest = max((b - a for a, b in self.ran if a < found), default=0)
            if self.first_verify is None or at < self.first_verify or at < since + 2 * longest + 5:
                return True
        return any(a <= at <= b for a, b in self.windows)

    def before_checks(self, at):
        """at is after the record was made and before any check that gave a verdict: every verdict is about the
        file as it was after that. A change that was not there when a run with a verdict ended is later, whatever
        its time says."""
        if self.first_verify is not None and self.first_verify < self.ended:
            return False
        return (self.recorded is not None and at >= self.recorded - 0.025
                and (self.first_verify is None or at < self.first_verify))


def listing(names):
    """Names for one line: the first five, then how many more."""
    text = ", ".join(names[:5])
    return ("".join("?" if unicodedata.category(ch) in ("Cc", "Cf", "Cs") else ch for ch in text)
            + (f" and {len(names) - 5} more" if len(names) > 5 else ""))
