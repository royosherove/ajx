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
import secrets
import stat
import tempfile
import time
import tomllib
from pathlib import Path

from . import spec as specmod
from .util import parse_ts, read_json, write_json

INPUTS_FILE = "input-files.json"
MAX_FILES, MAX_BYTES = 100000, 1 << 30   # the most one folder may hold to be compared
CHANGED_SINCE = "Changed since these runs:"
CHANGED_SINCE_HELP = ("The results are from before that change, and the worker or a check may depend on it. "
                      "To check today's files and settings, run in a new output directory.")
_STARTED = time.time()
_MARKS = {}   # path -> (size, mtime, mark): one process reads an unchanged file once


class InputCheck:
    """What a comparison of the record with today's files found."""

    def __init__(self):
        self.changed = []     # the verdicts are older than these: "expected.csv (changed)"
        self.unsure = []      # "notes.md (new)", or a file the trial's own commands may have written
        self.unknown = ""     # why (some of) the files cannot be compared
        self.record = None    # the record the attempts were made with
        self.started = False  # the output folder holds attempts
        self.now = {}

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
        record = {**self.now, "settings": _settings_record(spec, True)}
        if self.record is not None:
            record["files"] = self.record["files"]
        write_json(Path(spec["trial"]["output_dir"]) / INPUTS_FILE, record)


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


def _mark(path, info):
    """What is recorded of a file: its content's sha256 and size, and whether it can be executed."""
    executable = " x" if info.st_mode & 0o111 else ""
    old = _MARKS.get(path)
    if not old or old[:2] != (info.st_size, info.st_mtime_ns):
        try:
            digest, size = _hash_file(path)
        except OSError:
            return "unreadable"
        old = _MARKS[path] = (info.st_size, info.st_mtime_ns, f"{digest} {size}")
    return old[2] + executable


def _log_file(name):
    """A saved log of a run, by its name."""
    return name.endswith(".log") or name == "nohup.out"


def _never_input(name):
    """Files of tools and editors, which no person means as an input."""
    return (name in (".git", ".DS_Store", ".pytest_cache") or name.endswith((".swp", "~"))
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
                total += info.st_size
                if total > MAX_BYTES or len(files) >= MAX_FILES:
                    return False
                files[key] = _mark(target, info)
                seen[key] = (target, info)
            return True
        finally:
            open_folders.discard(real)

    return (files, seen) if walk(root, root, "") else (None, {})


# the settings compared per cell, with the words a person reads
SETTINGS = (("env", "the [env] values"), ("worker", "the worker's command ([adapters])"), ("runner", "[runner]"))


def _settings(spec):
    """The values, per cell, that decide what a worker and a check do and that no other record in the output
    folder holds. None: not set."""
    out = {}
    for cell in spec["cells"]:
        env = {**spec["env"], **{k: str(v) for k, v in (cell.get("env") or {}).items()}}
        conf = cell.get("runner") or spec.get("runner")
        out[cell["id"]] = {"env": env or None, "worker": spec["adapters"].get(cell["harness"]) or None,
                           "runner": conf if conf and conf not in ("local", {"type": "local"}) else None}
    return out


def _settings_key(trial_file, create):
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
    tmp = None
    try:
        folder.mkdir(mode=0o700, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=folder, prefix=".settings.", suffix=".tmp")   # readable by its owner only
        with os.fdopen(fd, "w", encoding="ascii") as fh:
            fh.write(secrets.token_hex(32) + "\n")
        os.link(tmp, path)
    except OSError:
        pass   # another run was first: its key is read below
    finally:
        if tmp:
            Path(tmp).unlink(missing_ok=True)
    return read()


def _keyed_digest(key, text):
    return hmac.new(key.encode(), text.encode("utf-8", "surrogatepass"), "sha256").hexdigest()


def _settings_record(spec, create):
    """What is kept of the settings: that one is set, and its keyed digest."""
    settings = _settings(spec)
    used = any(v is not None for values in settings.values() for v in values.values())
    key = _settings_key(Path(spec["path"]).resolve(), create) if used else ""

    def tag(name, value):
        if value is None:
            return None
        text = json.dumps(value, ensure_ascii=False, sort_keys=True, default=str)
        return _keyed_digest(key, f"{name}\0{text}") if key else "set"

    return {"key": _keyed_digest(key, "key") if key else None,
            "cells": {cell: {name: tag(name, v) for name, v in values.items()} for cell, values in settings.items()}}


def _compare_settings(c, spec, same_file):
    """Adds the settings that changed. same_file: trial.toml is, byte for byte, the one the last run read."""
    if same_file:
        return
    saved, now = _dict(c.record.get("settings")), _settings_record(spec, False)
    comparable = saved.get("key") is not None and saved["key"] == now["key"]
    cells = _dict(saved.get("cells"))
    for name, words in SETTINGS:
        changed = []
        for cell in sorted(cells):
            if cell not in now["cells"]:
                continue
            was, is_ = _dict(cells[cell]).get(name), now["cells"][cell][name]
            if was is None and is_ is None:
                continue
            if was is None or is_ is None or comparable and was != is_:
                changed.append(cell)
            elif not comparable:
                c.unknown = (f"the key that {words} are compared with is gone from .ajx-console, and the trial file "
                             "changed")
        if changed:
            c.changed.append(f"{words} of {'+'.join(changed)} (changed)")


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


def check(spec):
    """Compare today's files with the record in the trial's output folder. Writes nothing."""
    out = Path(spec["trial"]["output_dir"])
    c = InputCheck()
    try:
        record = _dict(read_json(out / INPUTS_FILE, {}))
    except (OSError, ValueError):
        record = {}
    c.started = any((out / "runs").glob("*/state.json"))
    if c.started and _dict(record.get("files")):
        c.record = record
    trial_file = str(Path(spec["path"]).resolve())
    base = os.path.dirname(trial_file)
    own = {os.path.realpath(os.path.join(base, p)) for p in record.get("ajx_files") or [] if isinstance(p, str)}
    outputs = _saved_outputs()

    def skip_but(folder):
        def skip(real, info):
            if real in (folder, trial_file) or real in own:
                return True
            if any(os.path.samestat(o, info) for o in outputs):
                own.add(real)
                return True
            return False
        return skip

    roots = [("trial", base, None)]
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        fixture = str(Path(fixture).resolve())
        if not specmod._inside(fixture, base):
            roots.append(("fixture", fixture, base))
    files, windows = {}, None
    for label, root, other in roots:
        now, seen = _tree(spec, root, skip_but(other))
        if now is not None and c.record is None:
            for key, (path, info) in seen.items():
                # A log that was opened for this very run (`ajx run | tee run.log`) is not an input.
                if info.st_mtime > _STARTED - 2 and (_log_file(os.path.basename(path)) or not info.st_size):
                    del now[key]
        files[label] = now
        if c.record is None:
            continue
        where = _key(os.path.relpath(root, base))
        was = c.record["files"].get(label)
        if not isinstance(was, dict):
            c.unknown = (f"ajx compares a folder of up to 100000 files and 1 GB, and {root} held more when these "
                         "attempts were made")
            continue
        if now is None:
            c.changed.append(f"{where} (holds more files than ajx can compare)")
            continue

        def written(key):   # while a check or another command of the trial ran
            nonlocal windows
            if windows is None:
                windows = _command_times(out)
            return key in seen and any(a <= seen[key][1].st_mtime <= b for a, b in windows)

        held = set()   # the folders that held files
        for key in was:
            folder = os.path.dirname(key)
            while folder and folder not in held:
                held.add(folder)
                folder = os.path.dirname(folder)
        for key in sorted(was.keys() | now.keys()):
            name = os.path.normpath(os.path.join(where, key))
            log = _log_file(os.path.basename(key))
            if key not in now:
                c.changed.append(f"{name} (gone)")
            elif key in was:
                if was[key] == now[key] or _other_trial(key, seen):
                    continue
                if log and key in seen and _grown(was[key], seen[key][0]):
                    c.unsure.append(f"{name} (longer)")
                elif was[key].removesuffix(" x") != now[key].removesuffix(" x") and written(key):
                    c.unsure.append(f"{name} (changed while the trial's commands ran)")
                else:
                    c.changed.append(f"{name} (changed)")
            elif not log and not _other_trial(key, seen):
                if written(key):
                    continue   # a check or another command of the trial wrote it
                starting = (fixture and specmod._inside(os.path.join(root, key), fixture)
                            and not specmod._inside(base, fixture))   # a starting file
                if starting or _in_held_folder(key, held):
                    c.changed.append(f"{name} (new)")
                else:
                    c.unsure.append(f"{name} (new)")
    if c.record is not None:
        try:
            plan = _dict(read_json(out / "matrix-plan.json", {}))
        except (OSError, ValueError):
            plan = {}
        _compare_settings(c, spec, plan.get("trial_sha256") == spec["sha256"])
    c.now = {"schema_version": 1, "files": files,
             "ajx_files": sorted(_key(os.path.relpath(p, base)) for p in own)}
    return c


def note_own_files(spec, paths):
    """Record files ajx wrote for a person outside its output folder (`ajx export --dest`), so that they
    never look like the person's own."""
    path = Path(spec["trial"]["output_dir"]) / INPUTS_FILE
    try:
        record = _dict(read_json(path, {}))
        if record:
            base = Path(spec["path"]).resolve().parent
            own = [_key(os.path.relpath(os.path.realpath(p), base)) for p in paths]
            write_json(path, {**record, "ajx_files": sorted({*(record.get("ajx_files") or []), *own})})
    except (OSError, ValueError, TypeError):
        pass   # a missing note only means one more file is named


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


def _other_trial(key, seen):
    """Whether the file is the trial file of another trial: the person, or ajx itself for one more attempt,
    edits it for that trial."""
    if not key.endswith(".toml") or key not in seen:
        return False
    try:
        raw = tomllib.loads(Path(seen[key][0]).read_text(encoding="utf-8"))
    except (OSError, ValueError, RecursionError):
        return False
    return isinstance(raw.get("trial"), dict) and bool(raw.get("cells"))


def _grown(mark, path):
    """Whether the file still starts with the content of mark."""
    try:
        digest, size = str(mark).split()[:2]
        return _hash_file(path, int(size)) == (digest, int(size))
    except (OSError, ValueError):
        return False


def _command_times(out):
    """The times in which the recorded attempts ran the trial's own commands and checks. A file's time can lag
    the clock by a kernel tick or two, and the recorded times are cut to the millisecond."""
    times = []

    def load(path):
        try:
            return read_json(path, None)
        except (OSError, ValueError):
            return None

    def add(start, end):
        try:
            times.append((parse_ts(start).timestamp() - 0.025, parse_ts(end).timestamp() + 0.001))
        except (AttributeError, TypeError, ValueError, OverflowError):
            pass

    for run in (out / "runs").glob("*"):
        window = _dict(_dict(load(run / "verify.json")).get("window"))
        add(window.get("start"), window.get("end"))
        for name in ("preflight.json", "setup.json", "teardown.json"):
            for res in load(run / name) or []:
                add(_dict(res).get("started_at"), _dict(res).get("stopped_at"))
    return times


def listing(names):
    """Names for one line: the first five, then how many more."""
    text = ", ".join(names[:5])
    return ("".join("?" if ord(ch) < 32 or 127 <= ord(ch) < 160 else ch for ch in text)
            + (f" and {len(names) - 5} more" if len(names) > 5 else ""))
