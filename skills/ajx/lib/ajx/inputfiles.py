"""The files a check can read. A check runs a command, and ajx cannot know which files that command
opens. So a run records every file of the trial folder and of the starting files, with its content's
digest, in <output>/input-files.json, and a later command compares. A file that was there and is changed
or gone, or a new file in a folder that held files then, means the recorded verdicts are not about today's
files: `ajx run` refuses the folder and the other surfaces say so. (An attempt that began is finished after a change of
starting files only: runner.finishes.) Another new file (notes, a saved log), and
a file that was written while the trial's own commands ran, is only mentioned.

A person saves what ajx prints beside the trial (`| tee logs/run.txt`, `>> NOTES.md`). What ajx printed counts as
nothing there: a file is compared by what is left of it without that, and one with nothing left counts as not
there (printed.py). Whatever else is in the file is the person's, and so is every byte of a folder that holds
starting files only.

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
import sys
import time
import tomllib
import unicodedata
from contextlib import suppress
from pathlib import Path

from . import plugins, printed, spec as specmod
from .util import IGNORE_ALL, child_env, ignore_marked, now, own_folder, parse_ts, read_json, same_process, seconds_between, write_json

INPUTS_FILE = "input-files.json"
# the most files one folder may hold to be compared, and how much of it is read whole: one file, and all together
MAX_FILES, MAX_WHOLE, MAX_BYTES = 100000, 64 << 20, 1 << 30
CHANGED_SINCE = "Changed since these runs:"
NOT_KNOWN = "It is not known whether"   # begins the text for attempts of an older ajx (InputCheck.since)
CHANGED_SINCE_HELP = ("A result from before that change is not about today's files, and the worker or a check may depend on it. "
                      "To check today's files and settings, run in a new output directory.")
_STARTED = time.time()
_MARKS = {}   # (path, read whole) -> (stats, mark): one process reads an unchanged file once


class InputCheck:
    """What a comparison of the record with today's files found."""

    def __init__(self):
        self.changed = []     # the verdicts are older than these: "expected.csv (changed)"
        self.unsure = []      # "notes.md (new)", or a file the trial's own commands may have written
        self.doubt = []       # of unsure: attempts of an older ajx are there, and these changed since it was first seen
        self.older = False    # attempts of an older ajx are there: what changed is not known
        self.unknown = ""     # why (some of) the files cannot be compared
        self.record = None    # the record the attempts were made with
        self.started = False  # the output folder holds attempts
        self.earlier = []     # those that began before record was made
        self.now = {}
        self.out = None       # the output folder
        self.notes = None     # attempt -> its starting_files, read once
        self.back = False     # a file that was noted as changed is as recorded again
        self.starting = []    # the paths of those of changed that are only starting files: the trial folder does not hold them
        self.ended = {}       # "<folder>/<file>" -> [its mark today, or None when gone; "unsure" or "changed"]
        self.outside = []     # the checks that name a place which is not compared
        self.differ = {}      # the same for each file that a check can read: see trial_files

    def trial_files(self):
        """How the files of the trial folder differ now from the record of the output folder, for an attempt whose commands read
        them now: a file and [what it is today (None: gone), "changed", or "unsure" when a command may have written it, for a new
        file beside the trial and for a log that grew]. Empty: they are as recorded. None: that cannot be known. shortcut: of new
        files that commands wrote the first 200 are noted; note a digest of the rest when a trial compares with more."""
        if self.record is None or self.record.get("adopted_at") is not None or self.now["files"].get("trial") is None \
                or not isinstance(_dict(self.record.get("files")).get("trial"), dict):
            return None
        was, here = self.record["files"]["trial"], {key: now for key, now in sorted(self.differ.items()) if key.startswith("trial/")}
        made = [key for key, now in here.items() if now[1] == "unsure" and key.removeprefix("trial/") not in was]
        return {key: now for key, now in here.items() if key not in made[200:]}

    def started_from(self, spec):
        """How today's starting files differ from the record of the output folder, for an attempt that copies them now: a file and
        what it is today (None: gone). Empty: they are as recorded. None: that cannot be known."""
        if self.record is None or self.record.get("adopted_at") is not None:
            return None
        base = os.path.dirname(str(Path(spec["path"]).resolve()))
        fixture, other = str(Path(spec["task"]["fixture_dir"]).resolve()), {}
        key = settings_key(os.path.join(base, "x"), False)
        if not key or _dict(self.record.get("settings")).get("key") != keyed_digest(key, "key"):
            key = ""
        for label, files in self.now["files"].items():
            was = _dict(self.record.get("files")).get(label)
            if files is None or not isinstance(was, dict):
                return None
            for name in {**was, **files}:
                path = os.path.join(base if label == "trial" else fixture, name)
                if not specmod._inside(path, fixture) or name not in was and _other_trial(path) and not _only_starting(path, base, fixture):   # the record leaves another trial's file out
                    continue
                mark = files.get(name)
                if mark is not None and _secret_file(name):
                    mark = _seal(key, name, mark) if key else "keyed"
                if mark != was.get(name):
                    other[f"{label}/{name}"] = mark
        return other

    def who_began(self, key, today):
        """The attempts that began before a starting file was what it is today, and after; "" when none began after."""
        before, after, unknown = [], [], []
        if self.notes is None:
            self.notes = {path.parent.name: _dict(read_json(path, {})).get("starting_files") for path in sorted(self.out.glob("runs/*/state.json"))}
        for name, got in self.notes.items():
            if not isinstance(got, dict) or today == "keyed":   # without its key a secret file cannot be compared
                unknown.append(name)
            else:
                (after if key in got and got[key] == today else before).append(name)
        if not after:
            return ""
        return (f"; {', '.join(after)} began after that" + (f", {', '.join(before)} before" if before else "")
                + (f", not known of {', '.join(unknown)}" if unknown else ""))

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

    def refused(self):
        """What a new run refuses: what changed since the attempts, and in the folder of an older ajx what changed since
        this one first saw it."""
        return self.changed + self.doubt

    def only_starting(self):
        """Something is refused, and all of it is starting files. An attempt that has its copy of them is not made with
        these; the trial folder, where the checks lie, and the settings are as they were."""
        return 0 < len(self.starting) == len(self.refused())

    def starting_read_by(self, spec, table):
        """An open command of this table of the trial ("verify") may read a changed starting file where it lies, not in the
        workspace: `diff out.csv $AJX_TRIAL_DIR/../want.csv`. Then its answer hangs on the change. Only what is known not to is
        none: each path in the command, in the [env] values that it uses and in the files of the trial folder that it names
        leads elsewhere, and nothing there looks further up.
        shortcut: what such a file starts or reads in turn is not looked at; the run says so before it goes on."""
        from .owncopy import small_text
        typed, fixture = os.path.dirname(spec["path"]), str(Path(spec["task"]["fixture_dir"]).resolve())
        trial, home = str(Path(typed).resolve()), os.environ.get("HOME", "")
        rel = os.path.relpath(fixture, trial)
        below, in_home = rel != "." and not rel.startswith(".."), home and specmod._inside(fixture, os.path.realpath(home))
        plain = re.compile("|".join([r"[\\\"']", r"\$\{AJX_TRIAL_DIR\}", re.escape(typed), re.escape(trial)]))
        values = [item for env in (spec.get("env"), *(cell.get("env") for cell in spec["cells"])) for item in (env or {}).items()]
        seen = set()

        def reads(text, file):
            text = plain.sub(lambda m: "" if m[0] in "\\\"'" else "$AJX_TRIAL_DIR", text)
            for named in _TRIAL_PATH.findall(text):
                real = os.path.realpath(trial + named)
                if not os.path.isfile(real) or ".." in named or not specmod._inside(real, trial) or _only_starting(real, trial, fixture) or real in self.starting:
                    return True
                if real not in seen:
                    seen.add(real)
                    if os.path.getsize(real) > 8 << 20 or reads(small_text(real), True):
                        return True
            text = _TRIAL_PATH.sub("", text)
            if "AJX_TRIAL_DIR" in text or fixture in text or file and (
                    _LOOKS_FURTHER.search(text) or text.count("dirname") > 1 or below and rel in text):
                return True
            for name, value in values:
                if name in text and (name, str(value)) not in seen:
                    seen.add((name, str(value)))
                    if reads(str(value), False):
                        return True
            text = re.sub(r"\$\{HOME\}/|\$HOME/|~/", lambda _: home + "/", text)
            if in_home and _TO_HOME.search(text):
                return True
            for path in _FULL_PATH.findall(text):
                at = os.path.realpath(os.path.normpath(path))
                if at.strip("/") and (specmod._inside(at, fixture) or specmod._inside(fixture, at)):
                    return True
            return False
        return any(reads(str(value), False) for command in spec[table] for value in command.values())

    def _put_back(self, key, ended):
        """The person's change is undone: what a command of the trial writes there from now on is no change of theirs."""
        self.back, self.ended[key] = True, [ended[0], "put back"]

    def note_start(self, spec):
        """note_end before a run goes on, when the notes would mislead otherwise: one more save of a changed file while the
        checks run does not make it a change of theirs."""
        if self.back or self.refused():
            self.note_end(spec)

    def since(self):
        """The text for the pages and for `ajx report` and `ajx export`: what changed since the attempts, or that
        this is not known. "" for nothing."""
        if not self.older or self.changed:
            return listing(self.changed)
        return (f"{NOT_KNOWN} these results are about today's files and settings: an older ajx made attempts here and recorded "
                "none of them." + (f" Other than when this ajx first ran here: {listing(self.doubt)}." if self.doubt else "")
                + " To be sure, run in a new output directory.")

    def unsure_lines(self):
        """The sentences for what ajx cannot tell."""
        lines = []
        if self.unsure:
            lines.append(f"ajx cannot tell whether these files matter to the recorded results: {listing(self.unsure)}.")
        if self.unknown:
            lines.append(f"ajx cannot tell whether everything that a check can read is unchanged: {self.unknown}.")
        if self.earlier:
            lines.append(f"ajx cannot tell from which files these attempts were made: {listing(self.earlier)}. They are older than its record of the files here, so something put them there.")
        if self.outside:
            lines.append(f"Not compared: files outside the trial folder that a check can read (checks: {listing(self.outside)}). "
                         "When one of them changed since these runs, the results are not about today's files: use a new output folder.")
        return lines

    def save(self, spec):
        """Write the record. With one already there, its files stay what the recorded attempts were made
        with; only ajx's own files are added. The settings are those of today: a changed one was refused
        before."""
        secret = any(_secret_file(name) for files in self.now["files"].values() for name in files or {})
        keyed = _dict(_dict(self.record).get("settings")).get("key")   # by a cell that is out of the plan today
        settings, key = _settings_record(spec, True, secret or bool(keyed))
        record = {**self.now, "settings": settings}
        if self.record is None and self.started:
            record["adopted_at"] = record["recorded_at"]
        if self.record is not None:
            if self.record.get("adopted_at") is not None:
                record["adopted_at"] = self.record["adopted_at"]
            record.update({name: self.record.get(name) for name in ("files", "opened", "saved", "doctor_said", "recorded_at", "preflights", "during", "ended_at", "reports_by")})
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
        printed.keep(Path(spec["path"]).resolve().parent / ".ajx-console")


def own_record(value):
    """Whether value is a record ajx wrote."""
    return (isinstance(value.get("recorded_at"), str) and value["recorded_at"] != ""
            and value.get("files") is not None and value.get("ajx_files") is not None)


def _read(path):
    """The record; empty when there is none that ajx wrote."""
    from . import kept   # they import this module
    from .kept_reports import other
    store = kept.store(Path(path).parent)
    copy = f"{store.dir}/reports/{INPUTS_FILE}"
    try:
        # an older one can stand in its place
        record = _dict(read_json(copy if (store.begun or store.holds_attempts()) and os.path.isfile(copy) and other(INPUTS_FILE, path, copy) else path, {}))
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
    """When the file's content, name or mode last changed, in nanoseconds: a copy or an unpacked archive can carry an
    old modification time."""
    return max(info.st_mtime_ns, info.st_ctime_ns)


def _ns(text):
    """A recorded time in nanoseconds: as a float, a file's time at the very edge of a window falls on either side."""
    return round(parse_ts(text).timestamp() * 1_000_000) * 1000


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
            or name in (".lock", "matrix-plan.json.tmp", "input-files.json.tmp") or name.startswith("state.json.") and name.endswith("tmp")   # another trial's output folder, just being made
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
                if ignore(folder, [name]) and not specmod.git_lock(path):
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


def settings_key(trial_file, create, had=""):
    """The secret the settings' digests are made with. An output folder is shared (a CI artifact, a report),
    and a plain digest of a short password can be guessed there. So the key stays beside the trial file, which
    holds the values themselves; nothing in the output folder can be tested without it. "" when there is none
    and none may or can be made. had: the one that a command of the trial deleted comes back."""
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
            fh.write((had or secrets.token_hex(32)) + "\n")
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
OLDER_RAN = "may have changed since this attempt read it, and an older ajx did not record the [env] and [auth] values of this attempt"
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


def _made_past(record, state):
    """An older ajx made this attempt after the folder's record, so the record says nothing about it."""
    if not record.get("recorded_at") or state.get("command_values") or state.get("cell_contract"):
        return False
    if not record.get("adopted_at"):
        return True
    try:
        return seconds_between(record["adopted_at"], state["stages"]["prepare"]["at"]) > 0
    except (ValueError, TypeError, KeyError, AttributeError):
        return False


def _older_plan_lies(spec, planned, run_dir, counts):
    """The plan was written after the attempt was made, so its hash can be of another trial file, unless that file is
    older than all attempts: one can have waited with values that its ajx had read before."""
    try:
        made = [(state["stages"]["prepare"]["at"], counts(state)) for _, _, state in _attempts(Path(run_dir).parent.parent, every=True)
                if (_dict(state.get("stages")).get("prepare") or {}).get("at")]
        first = min((at for at, _ in made), key=parse_ts)
        if seconds_between(min((at for at, counted in made if counted), key=parse_ts), planned) <= 0:
            return False
    except (OSError, ValueError, TypeError, KeyError, AttributeError):
        return False
    try:
        return _changed_at(os.stat(spec["path"])) > _ns(first)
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
        record = _read(out / INPUTS_FILE)
        saved = _dict(record.get("settings"))
        kept = {**saved, "values": _dict(saved.get("cells")).get(cell["id"])}
        try:
            plan = _dict(read_json(out / "matrix-plan.json", {}))
        except (OSError, ValueError):
            plan = {}
        try:
            state = _dict(read_json(Path(run_dir) / "state.json", {}))
        except (OSError, ValueError):
            state = {}
        if _made_past(record, state):
            kept = {"trial_sha256": plan.get("trial_sha256")}
            lies = _older_plan_lies(spec, plan.get("planned_at"), run_dir, lambda other: _made_past(record, other))
        elif plan.get(OLDER_TRIAL) or kept["values"] is None:
            kept = {"trial_sha256": plan.get(OLDER_TRIAL) or plan.get("trial_sha256")}
            lies = _older_plan_lies(spec, plan.get(OLDER_PLAN) or plan.get("planned_at"), run_dir, lambda _: True)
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


def _only_printed(notes, path, info, mark):
    """Whether all that is in the file (its mark today: mark) was printed by ajx."""
    return not mark.startswith("part") and notes.only(path, 0, info.st_size)


def _printed_after(notes, path, info, was, mark):
    """Whether the file is the one of mark was, with nothing but ajx's outputs added."""
    parts = was.split()
    if len(parts) < 2 or not parts[1].isdecimal() or mark.startswith("part") or was.endswith(" x") != mark.endswith(" x"):
        return False
    return notes.only(path, int(parts[1]), info.st_size) and _grown(was, path)


def prepared_at(state):
    """When this attempt was begun."""
    prepare = (state.get("stages") or {}).get("prepare") or {}
    return prepare.get("started_at") or prepare.get("at") or ""


def check(spec):
    """Compare today's files with the record in the trial's output folder. Writes nothing there."""
    for stream in (sys.stdout, sys.stderr):   # what is said so far may go into one of the files
        with suppress(OSError, ValueError, AttributeError):
            stream.flush()
    out = Path(spec["trial"]["output_dir"])
    c = InputCheck()
    c.out = out
    record = _read(out / INPUTS_FILE)
    c.started = any((out / "runs").glob("*/state.json"))
    if c.started and _dict(record.get("files")):
        c.record = record
    trial_file = str(Path(spec["path"]).resolve())
    base = os.path.dirname(trial_file)
    own = {os.path.realpath(os.path.join(base, p)) for p in _texts(record.get("ajx_files"))}   # files ajx wrote
    outputs = _saved_outputs()
    state = os.path.join(base, ".ajx-console")
    if c.record is not None:
        printed.keep(state)

    def skip_but(folder):
        def skip(real, info):
            return real in (folder, trial_file) or real in own
        return skip

    roots = [("trial", base, None)]
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        fixture = str(Path(fixture).resolve())
        if not specmod._inside(fixture, base):
            roots.append(("fixture", fixture, base))
    files, opened, saved, times, began = {}, [], [], None, now()
    said = []   # files that hold an answer of doctor
    for label, root, other in roots:
        files[label], seen = _tree(spec, root, skip_but(other))
        notes = printed.Printed(state)   # after the files were looked at: what ajx had printed into them by then is noted
        if c.record is not None:
            _still_there(c, spec, label, root, files[label], seen, fixture, own)
            times = times or _CommandTimes(out, c.record)
            _compare_files(c, spec, label, root, files[label], seen, base, fixture, own, times, outputs, notes)
            continue
        for key, (path, info) in sorted(seen.items()):
            if _other_trial(path) and not _only_starting(path, base, fixture):
                del files[label][key]   # never compared, and its digest could be of an [env] value
                continue
            if label == "trial" and not (fixture and specmod._inside(path, fixture)) and _doctor_said(path, info):
                said.append(key)   # the next answer has other words: see _compare_files
            size = info.st_size
            if _since_start(info):   # this command's output may go there already: what was there before counts
                size = printed.without_own_output(path, size)
                if size < info.st_size:
                    digest, _ = _hash_file(path, size)
                    files[label][key] = f"{digest} {size}{' x' if info.st_mode & 0o111 else ''}"
            if _only_starting(os.path.join(root, key), base, fixture):
                continue
            if not size and (info.st_size or any(os.path.samestat(o, info) for o in outputs) or _just_made(info)):
                opened.append(f"{label}/{key}")   # made for this command's output (`| tee logs/run.txt`)
            elif _only_printed(notes, path, info, files[label][key]):
                saved.append(f"{label}/{key}")   # an earlier command's output
    if c.record is not None:
        _compare_settings(c, spec)
        _adopted(c)
        for path in sorted((out / "runs").glob("*/state.json")) if not c.older else ():
            with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
                if parse_ts(prepared_at(read_json(path))) < parse_ts(record["recorded_at"]):
                    c.earlier.append(path.parent.name)
    elif c.started:
        c.older, c.unknown = True, _OLDER_ATTEMPTS
    if c.started:
        _compare_agent_folders(c, spec)
        c.outside = checks_outside(spec, base, fixture)
    c.now = {"schema_version": 1, "recorded_at": began, "files": files, "opened": opened, "saved": saved, "doctor_said": said, "reports_by": "content",
             "ajx_files": sorted(_key(os.path.relpath(p, base)) for p in own)}
    return c


_OLDER_ATTEMPTS = ("an older ajx made the attempts in this output folder and recorded none of their files, [env] values "
                   "or worker commands; to be sure, run in a new output folder")


def _adopted(c):
    """The attempts are older than their record, which was made by the first later run. Whether a file is still what
    they had is not known, and stays so: a change since then may have put back what they had, or not. A run refuses it,
    with these words."""
    if not isinstance(c.record.get("adopted_at"), str):
        return
    c.older = True
    c.doubt = [f"{name.removesuffix(')')} since ajx first recorded this folder)" for name in c.changed]
    c.unsure += c.doubt
    c.changed, c.ended = [], {}
    c.unknown = (f"{c.unknown}; " if c.unknown else "") + _OLDER_ATTEMPTS


# A skill or a memory file in the person's own agent folder (~/.kiro/skills) belongs to no trial, but the worker may
# load it. An attempt records one digest per such folder as its worker starts, never a name or a text from it, and a
# change is named later.
# (path, the variable that sets the folder in place of the first part of path, only read with config = "user")
_AGENT_FOLDERS = {
    "codex": (("~/.agents/skills", "", False), ("~/.codex/skills", "CODEX_HOME", True), ("~/.codex/prompts", "CODEX_HOME", True),
              ("~/.codex/AGENTS.md", "CODEX_HOME", True)),
    "claude-code": (("~/.claude/skills", "CLAUDE_CONFIG_DIR", True), ("~/.claude/commands", "CLAUDE_CONFIG_DIR", True),
                    ("~/.claude/agents", "CLAUDE_CONFIG_DIR", True), ("~/.claude/CLAUDE.md", "CLAUDE_CONFIG_DIR", True)),
    "kiro-cli": (("~/.kiro/skills", "KIRO_HOME", False), ("~/.kiro/agents", "KIRO_HOME", False),
                 ("~/.kiro/steering", "KIRO_HOME", False)),
}


def _agent_folder_marks(spec, cell, seen):
    """The digests of today for one cell: "none" where nothing is, None for a folder with too many files. None for a
    cell whose worker reads folders that ajx does not know: another agent, a container, a machine behind ssh, another HOME."""
    if cell.get("agent_configuration", spec["trial"].get("agent_configuration")):
        return {}   # a profile names its skills, and the run copies them
    environment = specmod.environment_for(spec, cell)
    conf = cell.get("runner") or spec.get("runner") or "local"
    kind = conf.get("type") or "local" if isinstance(conf, dict) else conf
    folders = _AGENT_FOLDERS.get(cell["harness"])
    if environment:   # a local one has a home folder of its own
        return {} if environment.get("backend") == "local" else None
    if kind not in ("local", "wrapper") or folders is None:
        return None
    try:
        if kind == "wrapper":   # ssh, sudo: on another machine or as another user are other folders
            made = specmod.runner_for(spec, cell)
            if isinstance(made, plugins.get("runner", "wrapper")) and (not made.prefix().reach()[2] or made.prefix().sets_home()):
                return None
        auth = specmod.auth_for(spec, cell)
        env = child_env(specmod.worker_env(spec, cell, auth), auth.unset())
    except (specmod.SpecError, KeyError, ValueError):
        return None
    out = {}
    for path, variable, user in folders:
        if user and cell.get("config") != "user":
            continue
        if env.get(variable):
            real = os.path.join(env[variable], os.path.basename(path))
        elif env.get("HOME"):
            real = os.path.join(env["HOME"], path[2:])
        else:
            return None
        if real not in seen:
            seen[real] = _folder_mark(spec, real)
        out[path] = seen[real]
    return out


def agent_folders(spec, cell):
    """The marks for an attempt whose worker starts now; the runner keeps them in its state.json. None: not looked at."""
    return _agent_folder_marks(spec, cell, {})


def _folder_mark(spec, path):
    try:
        info = os.stat(path)
    except OSError:
        return "none"
    path = os.path.realpath(path)
    if not stat.S_ISDIR(info.st_mode):
        return hashlib.sha256(_mark(path, info, info.st_size <= MAX_WHOLE).encode()).hexdigest()
    files = _tree(spec, path, lambda real, info: False)[0]
    if files is None:
        return None
    text = "".join(f"{name}\0{files[name]}\n" for name in sorted(files, key=lambda name: name.encode("utf-8", "surrogatepass")))
    return hashlib.sha256(text.encode("utf-8", "surrogatepass")).hexdigest() if files else "none"


def _compare_agent_folders(c, spec):
    """Names the folders that hold something else now than when the worker of an attempt started."""
    named, seen = set(), {}
    for cell, rep in specmod.run_plan(spec):
        try:
            state = _dict(read_json(Path(spec["trial"]["output_dir"]) / "runs" / f"{cell['id']}-r{rep}" / "state.json", {}))
        except (OSError, ValueError, RecursionError):
            continue
        was = _dict(state.get("agent_folders"))
        now = was and _agent_folder_marks(spec, cell, seen) or {}
        named |= {folder for folder, mark in was.items() if mark is not None and now.get(folder) not in (None, mark)}
    c.unsure += [f"your own {folder} (changed)" for folder in sorted(named)]


def _since_start(info):
    return info.st_mtime > _STARTED


def _just_made(info):
    """An empty file from the moment this command began. `| tee logs/run.txt` makes one."""
    return not info.st_size and info.st_mtime > _STARTED - 2 and time.time() - info.st_mtime < 60


_OWN_IGNORE = f"{hashlib.sha256(IGNORE_ALL.encode()).hexdigest()} {len(IGNORE_ALL.encode())}"


def _still_there(c, spec, label, root, today, seen, fixture, own):
    """Looks at the disk for each file of the record that the rule leaves out today: its folder can have become the output folder of
    another trial. The .gitignore that ajx was just making there was never a starting file, so the record forgets it."""
    was = c.record["files"].get(label)
    if not isinstance(was, dict) or today is None:
        return
    for key in [key for key in was if key not in today]:
        path, old = os.path.join(root, key), was[key]
        real = os.path.realpath(path)
        if os.path.basename(key) == ".gitignore" and (old == _OWN_IGNORE or ignore_marked(os.path.dirname(path))):   # the first also when that folder is gone by now
            del was[key]
            _dict(c.record.get("during")).pop(f"{label}/{key}", None)
        elif os.path.isfile(path) and real not in own and not (fixture and specmod._inside(path, fixture)):   # no workspace has it: a check reads it where it lies
            info = os.stat(path)
            today[key], seen[key] = _mark(real, info, not str(old).startswith("part")), (real, info)


_AJX_PRINTS = re.compile(rf"-r[0-9]+\] stage | trial_sha256=|(?m:^)ci: decision |{_BANNER.decode()}")


def ajx_said(path, notes):
    """Whether this log is what a command of ajx printed (`ajx run | tee reports/run.log`), or this one prints there now."""
    from .owncopy import small_text   # it imports this module
    try:
        info = os.stat(path)
    except OSError:
        return True
    return not info.st_size or _since_start(info) or _only_printed(notes, path, info, "") or _AJX_PRINTS.search(small_text(path)) is not None


def _compare_files(c, spec, label, root, today, seen, base, fixture, own, times, outputs, notes):
    where = _key(os.path.relpath(root, base))
    was = c.record["files"].get(label)
    if not isinstance(was, dict):
        c.unknown = (f"ajx compares a folder of up to {MAX_FILES} files, and {root} held more when these attempts "
                     "were made")
        return
    if today is None:
        c.changed.append(f"{where} (holds more files than ajx can compare)")
        if label == "fixture":
            c.starting.append(root)
        return
    # Files that held ajx's output only when the attempts were made. They count as not there.
    opened = _keys_of(c.record.get("opened"), label)
    # Files with an earlier output of ajx. A check may read that: another output there is named, anything else is a change.
    saved = _keys_of(c.record.get("saved"), label)
    held = set()   # the folders that held files
    for key in was:
        folder = os.path.dirname(key)
        while folder and folder not in held:
            held.add(folder)
            folder = os.path.dirname(folder)
    secret = settings_key(os.path.join(base, "x"), False)
    if not secret or _dict(c.record.get("settings")).get("key") != keyed_digest(secret, "key"):
        secret = ""
    said, older = set(_texts(c.record.get("doctor_said"))), specmod.older_rule(spec, root)
    during = _dict(c.record.get("during"))
    other = {key.removeprefix(f"{label}/") for key in during if key.startswith(f"{label}/")}
    for key in sorted(was.keys() | today.keys() | other):
        then, there = key in was, key in today
        old, mark = str(was.get(key) or ""), today.get(key, "")
        name = os.path.normpath(os.path.join(where, key))
        # What the file was when a run ended: its time moves on, by a copy or a neighbour's change.
        ended = during.get(f"{label}/{key}")
        ended = ended if isinstance(ended, list) and len(ended) == 2 else None
        if not then and not there:
            if ended and ended[0] is not None:
                c.unsure.append(f"{name} (was there when a run ended)")
            if ended and ended[1] == "changed":
                c._put_back(f"{label}/{key}", ended)
            continue
        path = os.path.join(root, key)
        real, info = seen.get(key, (path, None))
        only = _only_starting(path, base, fixture)
        to_it = there and any(os.path.samestat(o, info) for o in outputs)
        answer = then and key in said   # it held an answer of doctor when the attempts were made
        new = not then and not ended   # a command of the attempts did not write it either
        # It was empty when a run ended: a command of the trial made it, or ajx's output came later (`| tail > out.txt`).
        waited = not then and bool(ended) and ended[1] == "unsure" and _empty_mark(ended[0], secret, key)
        if there and not only and mark != old:
            if new or waited or answer or key in opened:
                if not info.st_size and to_it:
                    printed.note_empty(real)
                    continue
                if not info.st_size and (key in opened or answer and _just_made(info) or notes.empty(real)) or _only_printed(notes, real, info, mark):
                    continue
            if key in saved and (not info.st_size or _only_printed(notes, real, info, mark)):
                c.unsure.append(f"{name} (another output of ajx)")
                continue
            for before in (old, str(ended[0]) if ended else ""):
                if _printed_after(notes, real, info, before, mark):
                    mark = before
                    if before == old:
                        c.unsure.append(f"{name} (ajx's output was added)")
                    break
        if there and mark != old and old.startswith("keyed"):
            if not secret or old == "keyed":
                c.differ[f"{label}/{key}"] = ["keyed", "unsure"]
                c.unsure.append(f"{name} (its key is gone from .ajx-console)")
                continue
            mark = _seal(secret, key, mark)
        if then and there and mark == old:
            if ended and ended[1] == _LOST_KEY:
                c.unsure.append(f"{name} (not compared when its key was lost)")
            elif ended and ended[0] != mark:
                c.unsure.append(f"{name} (was different when a run ended)")
            if ended and ended[1] == "changed":
                c._put_back(f"{label}/{key}", ended)
            continue
        starting = bool(fixture) and specmod._inside(path, fixture)
        if not there and os.path.realpath(path) in own or there and not only and _other_trial(real):
            continue   # ajx writes there now, or it belongs to another trial
        if c.record.get("reports_by") is None and (not there or not then and _changed_at(info) < (times.recorded or 0)) and older(path, there):
            continue
        # Where doctor's answer may lie: beside the trial, not in a starting file, also not behind a link.
        beside = there and not starting and label == "trial" and not (fixture and specmod._inside(real, fixture))
        if beside and (new or waited or answer) and _doctor_said(real, info):
            continue
        at = _changed_at(info) if there else _folder_time(path)
        content = not then or not there or old.removesuffix(" x") != mark.removesuffix(" x")
        by_command = content and times.during(at)
        before_checks = content and not starting and label == "trial" and times.before_checks(at)
        log = _log_file(os.path.basename(key)) and not only
        what = "new" if not then else "changed" if there else "gone"
        if what == "gone":
            try:
                if stat.S_ISREG(os.stat(path).st_mode):
                    what = "still there, but the workspace gets it no more"
            except PermissionError:
                what = "cannot be read"
            except OSError:
                pass
        end = [mark if there else None]
        if there and _secret_file(key) and not mark.startswith("keyed"):
            end = [_seal(secret, key, mark) if secret else "keyed"]
        as_it_ended = bool(ended) and ended[1] == "unsure" and (
            ended[0] == end[0] or there and str(ended[0]).startswith("keyed") and (not secret or ended[0] == "keyed"))
        placed, by_hand = then or only or not log and _in_held_folder(key, held), not by_command and not as_it_ended
        if not (not there and (key in opened or key in saved) or new and there and not only and _just_made(info)):
            c.differ[f"{label}/{key}"] = [*end, "changed" if placed and by_hand and not (then and there and log and _grown(old, real)) else "unsure"]
        if not there and (key in opened or key in saved):
            c.unsure.append(f"{name} ({what})")
        elif then and there and log and _grown(old, real):
            c.unsure.append(f"{name} (longer)")
        elif then and there and _same_ends(old, mark):
            c.unsure.append(f"{name} (too big to compare whole; its time changed)")
        elif (by_command or before_checks or as_it_ended) and not (ended and ended[1] == "changed"):   # what was changed before a run went on stays so
            c.ended[f"{label}/{key}"] = [*end, "unsure"]
            c.unsure.append(f"{name} ({what} while the attempts ran)")
        elif new and there and not only and _just_made(info):   # for `| tee logs/run.txt`, or by the person just now
            c.unsure.append(f"{name} ({what})")
        elif placed:
            c.ended[f"{label}/{key}"] = [*end, "changed"]
            c.changed.append(f"{name} ({what}{c.who_began(f'{label}/{key}', end[0]) if starting else ''})")
            if only or label == "fixture":
                c.starting.append(path)
        else:
            c.unsure.append(f"{name} ({what})")


def _keys_of(keys, label):
    """The names in a list of the record that belong to one of the compared folders."""
    return {key.removeprefix(f"{label}/") for key in _texts(keys)
            if key.startswith(f"{label}/") or label == "trial" and "/" not in key}   # written before they held their folder


def _texts(value):
    return [v for v in value if isinstance(v, str) and "\0" not in v] if isinstance(value, list) else []


def _empty_mark(mark, secret, name):
    """Whether mark, sealed with secret or not, is the one of an empty file."""
    empty = [f"{hashlib.sha256().hexdigest()} 0{executable}" for executable in ("", " x")]
    return mark in empty or bool(secret) and mark in [_seal(secret, name, text) for text in empty]


_TRIAL_PATH = re.compile(r"\$AJX_TRIAL_DIR((?:/[\w.@%+-]+)+)", re.ASCII)
_LOOKS_FURTHER = re.compile(r"(^|[^.])\.\.($|[^.])|parent|rev-parse")
_TO_HOME = re.compile(r"HOME|(^|[\s=:(])~(\w|\s*($|[;&|)]))|\bcd\s*($|[;&|)])", re.ASCII)
_FULL_PATH = re.compile(r"(?:^|[^\w.@%+/-])(/[\w.@%+/-]*)", re.ASCII)


_SYSTEM = ("/bin", "/sbin", "/lib", "/lib64", "/usr", "/etc", "/dev", "/proc", "/sys", "/run", "/opt", "/nix", "/tmp", "/var/tmp", "/var/run", "/var/folders", "/private", "/System",
           "/Library", "/Applications")
_PATH_OR_HOME = re.compile(r"(?:^|[^\w.@%+/-])/*(\$HOME)?(/[\w.@%+/\x80-\U0010ffff-]*)", re.ASCII)
_REMARK = re.compile(r"(?m)^[ \t]*(?:#|//|/?\*).*$")
_GIT_TOP = re.compile(r"--show-toplevel")
_WRITTEN = re.compile(r"(^|[^=-])>+\s*[^\s;&|()]+", re.ASCII)   # a check does not read what it writes
_ABOVE_TRIAL = re.compile(r"dirname\W{1,4}(?:\w+\W){0,4}\$?AJX_TRIAL_DIR(?:$|[^/\w])|\$\{AJX_TRIAL_DIR%|AJX_TRIAL_DIR[\])]*\.parent", re.ASCII)
_GOES_HOME = re.compile(r"\bcd\s+(?:~|\$HOME|\$\{HOME\})(?:$|[\s;&|)])", re.ASCII)
_INTO_TRIAL = re.compile(r"(?:\bcd|\bpushd|\s-C|\s--directory|\s--chdir)[\s=]+(?:--\s+)?\$AJX_TRIAL_DIR((?:/[\w.@%+-]+)*)", re.ASCII)
_WORD = re.compile(r"[\w.@%+-][\w.@%+/-]*", re.ASCII)
_KNOWS_PLACE = re.compile(r"AJX_TRIAL_DIR|\$0|\$\{0|BASH_SOURCE|__file__|__FILE__|__dir|import\.meta|\b(?:from|import|require|require_relative)[\s(]+\.{1,2}/", re.ASCII)
_STEP_UP = re.compile(r"\bdirname(?:[^\w\s,}]|\s+[^\s,}]|\s*$)|\.parent\b|%/\*", re.ASCII)
_ITSELF = re.compile(r"\$\{?0|BASH_SOURCE|__file__|__FILE__|import\.meta")
_TO_ITSELF = re.compile(r"\bdirname[^\w\n;&|]{1,4}(?:\w+[^\w\n;&|]+){0,5}?(?:\$\{?0|\$\{?BASH_SOURCE|__file__|__FILE__|import\.meta)|(?:__file__)[^\n;]{0,40}\.parents?\b|\$\{(?:0|BASH_SOURCE[^}%]{0,5})%", re.ASCII)   # the first step up leads to its own folder
_PARENTS = re.compile(r"\.parents\[(\d)\]", re.ASCII)
_FOLDER = re.compile(r"\b(?:cd|pushd)[ \t]+[^\s;&|)]+|\)", re.ASCII)
_GOES_UP = re.compile(r"(?:^|[^.\w])\.\.(?:[/,\s]+\.\.)*(?:$|[^.\w])", re.ASCII)


def checks_outside(spec, base, fixture):
    """The checks that lead out of the folders that are compared: by a path in the command, in an [env] value that it uses, or in
    a file of the trial folder that it names.
    shortcut: what such a file starts in turn, a variable of the caller's shell and a program of the system are not looked at;
    name them too when a run records what its commands opened."""
    from .owncopy import small_text
    inside, home, seen = specmod._inside, os.environ.get("HOME", "") + "/", set()
    home_name = re.sub(r"""[\\"']""", "", home).rstrip("/")
    workspaces = os.path.realpath(spec["trial"]["workspace_root"])
    ours = [folder for folder in (base, fixture, workspaces if not inside(base, workspaces) else None) if folder]
    values = [item for env in (spec.get("env"), *(cell.get("env") for cell in spec["cells"])) for item in (env or {}).items()]

    def outside(path):
        return not any(inside(path, folder) for folder in ours)

    def reads(at, here):
        if at in seen or not os.path.isfile(at) or os.path.getsize(at) > 1 << 18:   # no script is that big
            return False
        seen.add(at)
        script = small_text(at)
        return "\0" not in script and leads(script, os.path.dirname(at), here)

    def leads(text, folder, here):
        """folder is that of the script that text is, "" for a command; here: it starts there, not in the workspace."""
        text = re.sub(r"""[\\"']""", "", _REMARK.sub("", text)).replace("${AJX_TRIAL_DIR}", "$AJX_TRIAL_DIR").replace("os.pardir", " .. ")
        text = text.replace("${HOME}/", "$HOME/").replace("~/", "$HOME/")
        if home_name:   # it can hold a blank, at which a path in a text ends
            text = re.sub(r"((?:^|[^\w.@%+/-])/*)" + re.escape(home_name) + r"(?:/|([^\w.@%+/\x80-\U0010ffff-]|$))", r"\1$HOME/\2", text, flags=re.ASCII)
        text = _WRITTEN.sub(r"\1", _GIT_TOP.sub(" .. ", text))   # the workspace's own top is named too: which one it is cannot be told
        for named in _TRIAL_PATH.findall(text):
            at = os.path.normpath(base + named)
            if outside(at) or reads(at, False):
                return True
        if outside(os.path.dirname(base)) and _ABOVE_TRIAL.search(text) or _GOES_HOME.search(text) and outside(os.path.realpath(home)):
            return True
        to, rest = _INTO_TRIAL.search(text), _TRIAL_PATH.sub("", text)
        if not folder and to:
            folder, here = os.path.normpath(base + to[1]), True
            if any(reads(os.path.normpath(f"{folder}/{word}"), True) for word in [*_WORD.findall(rest), "Makefile", "makefile"]
                   if word.lower() != "makefile" or "make" in rest):
                return True
        elif not folder and "AJX_TRIAL_DIR" in rest:
            folder, here = base, True
        if folder and (here or _KNOWS_PLACE.search(text)):
            own = max(bool(_ITSELF.search(rest)), len(_TO_ITSELF.findall(rest)))
            ups, below = [len(_STEP_UP.findall(rest)) - own + sum(int(n) + 1 for n in _PARENTS.findall(rest))], 0

            def comes_back(cd):   # `cd app && npm test; cd ..`
                nonlocal below
                to = (cd[0] + " /").split()[1]
                n = ("/" + to).count("/..")
                if to[0] in "/$-":
                    below = 0
                elif not n:
                    below += to.strip("/").count("/") + 1
                elif n <= below:
                    below -= n
                    return ""
                return cd[0]
            back = _FOLDER.sub(comes_back, rest)
            at = folder
            for _ in range(max([*ups, *(up.count("..") for up in _GOES_UP.findall(back))])):
                at = os.path.dirname(at)
            if outside(at):
                return True
        for name, value in values:
            if (name, str(value)) not in seen and re.search(rf"(?:^|\W){re.escape(name)}(?:\W|$)", text, re.ASCII):
                seen.add((name, str(value)))
                if leads(str(value), "", False):
                    return True
        for at_home, path in _PATH_OR_HOME.findall(rest):
            if len(path) > 4096:   # a picture in base64
                continue
            at = os.path.realpath(os.path.normpath(home + path if at_home else path))
            above = os.path.dirname(at)
            if outside(at) and at.strip("/") and (os.path.exists(at) or os.path.dirname(above) != "/" and os.path.isdir(above)) \
                    and not any(inside(at, folder) and not inside(base, folder) for folder in _SYSTEM):   # else it is no path here
                return True
        return False

    names = []
    for check in spec.get("verify") or []:
        seen.clear()
        if any(leads(str(value), "", False) for key, value in check.items() if key != "name"):
            names.append(str(check["name"]))
    return names


def _only_starting(path, base, fixture):
    """path is in a folder of starting files and nothing else."""
    return bool(fixture) and specmod._inside(path, fixture) and not specmod._inside(base, fixture)


def _folder_time(path):
    """When the folder that held path last changed."""
    folder = os.path.dirname(path)
    while True:
        try:
            return os.stat(folder).st_mtime_ns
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
        raw = specmod.parse_toml(Path(path).read_text(encoding="utf-8"))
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
            return _ns(text)
        except (AttributeError, TypeError, ValueError, OverflowError):
            return None

    def _add(self, start, end):
        start, end = self._time(start), self._time(end)
        if start is None or end is None:
            return
        self.ran.append((start, end))
        if end > self.ended:
            self.windows.append((start - 25_000_000, end + 1_000_000))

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
            if at < since - 25_000_000:
                continue
            # not a command of the cleanup that came later
            longest = max((b - a for a, b in self.ran if a < found), default=0)
            if self.first_verify is None or at < self.first_verify or at < since + 2 * longest + 5_000_000_000:
                return True
        return any(a <= at <= b for a, b in self.windows)

    def before_checks(self, at):
        """at is after the record was made and before any check that gave a verdict: every verdict is about the
        file as it was after that. A change that was not there when a run with a verdict ended is later, whatever
        its time says."""
        if self.first_verify is not None and self.first_verify < self.ended:
            return False
        return (self.recorded is not None and at >= self.recorded - 25_000_000
                and (self.first_verify is None or at < self.first_verify))


def listing(names):
    """Names for one line: the first five, then how many more."""
    text = ", ".join(names[:5])
    return ("".join("?" if unicodedata.category(ch) in ("Cc", "Cf", "Cs") else ch for ch in text)
            + (f" and {len(names) - 5} more" if len(names) > 5 else ""))
