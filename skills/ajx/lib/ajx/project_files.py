"""What stood in the project's folder before an attempt and after it.

No list of ways can name each one that leads a command back to the person's own folder (waysback.py), but what changed there
can be seen. ajx looks before the first command of an attempt and after its last one, and says what changed. It keeps no
content. The Go CLI does the same (internal/spec/project.go, internal/runner/project.go), and each reads what the other wrote."""

import base64
import json
import os
import re
import stat
import unicodedata
from pathlib import Path

from . import inputfiles, known_values
from . import spec as specmod
from .spec import _inside
from .util import now

# Written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
QUIET = re.compile(
    r"(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|node_modules/\.cache)(?:/|\Z)|(?:^|/)(?:\.eslintcache|\.DS_Store|Thumbs\.db|4913|\.#[^/]*|"
    r"#[^/]*#|[^/]*~|\.[^/]*\.sw[a-z]|\.goutputstream-[^/]*|\.~lock\.[^/]*#)\Z")
# Holds the first look until the second one. It outlives a stop, and the next ajx goes on with it.
FILE = "project-files"
COMMAND_STAGES = ("prepare", "execute", "verify", "teardown")   # their commands can change the project
STOPPED = "it was stopped before it looked again"
MAX_NAMES = 100


class Look:
    """What each path of the project was."""

    def __init__(self, folder, at, marks, missing=()):
        self.folder, self.at, self.marks, self.missing = folder, at, marks, list(missing)


def look(spec):
    """What the copy of the starting files takes, and what can make git start a command."""
    folder = os.path.realpath(spec["task"]["fixture_dir"])
    if not os.path.isdir(folder):
        raise ValueError(f"{folder} is not there")
    leave_out, seen, found = specmod.fixture_leaves_out(spec), {folder}, Look(folder, now(), {})
    marks = found.marks

    def walk(place, rel, whole):
        try:
            entries = list(os.scandir(place))
        except FileNotFoundError:
            return
        except OSError:
            found.missing.append(rel.rstrip("/") or ".")
            return
        for entry in entries:
            path, name = entry.path, rel + entry.name
            try:
                info = entry.stat(follow_symlinks=False)
            except OSError:
                continue   # gone since
            if stat.S_ISREG(info.st_mode):
                marks[name] = _state(info)
            elif stat.S_ISLNK(info.st_mode):
                try:
                    marks[name] = "l " + os.readlink(path)
                    real = os.path.realpath(path, strict=True)
                    there = os.stat(real)
                except OSError:
                    marks.setdefault(name, "l ")
                    continue
                if _inside(real, folder):
                    continue
                if stat.S_ISREG(there.st_mode):
                    marks[name] += " " + _state(there)
                elif stat.S_ISDIR(there.st_mode) and real not in seen and (whole or not leave_out(place, [entry.name])):
                    seen.add(real)
                    walk(path, name + "/", whole)
            elif not stat.S_ISDIR(info.st_mode):
                marks[name] = "o"
            elif entry.name == ".git":   # each commit changes the rest of it
                try:
                    config = os.lstat(f"{path}/config")
                    if stat.S_ISREG(config.st_mode):
                        marks[name + "/config"] = _state(config)
                except OSError:
                    pass
                if os.path.isdir(f"{path}/hooks"):
                    walk(f"{path}/hooks", name + "/hooks/", True)
            elif entry.name not in (".hg", ".svn", ".jj") and (whole or not leave_out(place, [entry.name])):
                marks[name] = f"d {info.st_mode & 0o777:o}"
                walk(path, name + "/", whole)

    walk(folder, "", False)
    return found


def _state(info):
    """It moves with each change of a file, also one that puts its size and time back."""
    return f"f {info.st_mode & 0o777:o} {info.st_size} {info.st_mtime_ns} {info.st_ctime_ns}"


def save(found, path):
    """Writes the look down, with NUL between the records: a name can hold anything else."""
    head = json.dumps([1, base64.b64encode(os.fsencode(found.folder)).decode(), found.at, len(found.marks)])
    text = "\0".join([head, *(part for name, mark in found.marks.items() for part in (mark, name)), ""])
    with open(os.open(f"{path}.tmp", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "wb") as handle:
        handle.write(os.fsencode(text))
    os.replace(f"{path}.tmp", path)


def read(path):
    """What save wrote, in either CLI."""
    parts = os.fsdecode(Path(path).read_bytes()).split("\0")
    try:
        version, folder, at, count = json.loads(parts[0])
        if version == 1 and len(parts) == 2 * count + 2:
            return Look(os.fsdecode(base64.b64decode(folder)), at, dict(zip(parts[2::2], parts[1::2])))
    except (ValueError, TypeError):
        pass
    raise ValueError("what ajx wrote down of it before is damaged")


def since(before, found):
    """What was added, changed or gone, sorted; how many more there are that say nothing; folders that may hold more."""
    unread, files, quiet = list(dict.fromkeys([*before.missing, *found.missing])), [], 0

    def hidden(name):
        return any(place == "." or name != place and _inside(name, place) for place in unread)

    def say(name, what):
        nonlocal quiet
        if QUIET.search(name):
            quiet += 1
        else:
            files.append(f"{name} ({what})")

    under = set()   # folders that hold a path that is gone: that says it
    for name in sorted(before.marks, key=os.fsencode, reverse=True):
        if name in found.marks:
            if found.marks[name] != before.marks[name]:
                say(name, "changed")
            continue
        if os.path.lexists(f"{found.folder}/{name}") or hidden(name):
            continue   # what the copy leaves out now, or cannot be seen
        if name not in under:
            say(name, "gone")
        while name := os.path.dirname(name):
            under.add(name)
    for name, mark in found.marks.items():
        if name in before.marks or hidden(name):
            continue
        if mark.startswith("d "):
            try:
                if os.listdir(f"{found.folder}/{name}"):
                    continue   # what is in it is named, or is ajx's own
            except OSError:
                continue
        say(name, "new")
    files = [_plain(name) for name in sorted(files, key=os.fsencode)]
    return files, quiet, unread


def _plain(name):
    """A name that any screen and any JSON reader takes, the same in both CLIs."""
    text = os.fsencode(name).decode("utf-8", "replace")
    return "".join("?" if unicodedata.category(c) in ("Cc", "Cf") else c for c in text)


def note(record, several=False):
    """What a person is told of an attempt's record (state.json, project_folder); "" for nothing. several: for more attempts
    that say the same. A record that is still open says that ajx did not look, when no ajx works on it."""
    if not isinstance(record, dict):
        return ""
    during, out = "these attempts" if several else "this attempt", []
    files, count = record.get("files") or [], record.get("count") or 0
    if count > 0:
        more = count - len(files[:5])
        out.append(f"Your project's folder changed while {during} ran: {', '.join(files[:5])}{f' and {more} more' if more > 0 else ''}. "
                   "If that was not you, a command of the trial worked in your folder and not in the workspace."
                   + (" ajx was stopped in between, so this counts what changed in the pause too." if record.get("paused") else ""))
    if record.get("not_looked"):
        out.append(f"ajx could not see whether your project's folder changed while {during} ran: {record['not_looked']}.")
    return " ".join(out)


def lines(attempts):
    """What a person is told of several attempts, the same words once. attempts: name, state and whether an ajx works on it
    now, and so looks again."""
    who = {}
    for name, state, live in attempts:
        record = state.get("project_folder")
        if live and isinstance(record, dict) and record.get("not_looked") == STOPPED:
            record = {**record, "not_looked": None}
        if text := note(record):
            who.setdefault(text, []).append((name, record))
    return [f"{inputfiles.listing([name for name, _ in same])}: {note(same[0][1], True) if len(same) > 1 else text}" for text, same in who.items()]


class Watch:
    """The two looks of one attempt; run is a runner.Run."""

    def __init__(self, run):
        self.run, self.open, self.path = run, False, run.run_dir / FILE

    def opens(self, mark):
        """The first look; mark is what begins the stage meanwhile. Nothing that goes wrong here stops an attempt: it is said."""
        state = self.run.state
        if self.open or not self.run.spec["task"].get("fixture_dir"):
            return mark()
        self.open, was = True, state.get("project_folder")
        if self.path.exists():   # an ajx that was stopped
            if was:
                was["paused"] = True
            return mark()
        record = {"since": now(), "count": 0, "files": [], "not_looked": STOPPED}
        if was:   # an earlier command of the person ran a part of this attempt
            record["earlier"] = {key: was.get(key) for key in ("count", "files", "not_looked", "paused")}
            record.update({key: was.get(key) for key in ("since", "count", "files")})
        state["project_folder"] = record
        mark()   # the state is on disk before any other file
        try:
            save(look(self.run.spec), self.path)
        except (OSError, ValueError) as exc:
            record["not_looked"] = known_values.message(exc)
            self.run.save()

    def closes(self, left):
        """The second look. left: something that the worker started still runs."""
        record = self.run.state.get("project_folder")
        if not self.open or not record:
            return
        if not self.path.exists():   # the first look failed, and the record says why
            self.open = False
            return
        files, quiet, why = [], 0, ""
        try:
            before = read(self.path)
            if before.folder != os.path.realpath(self.run.spec["task"]["fixture_dir"]):
                raise ValueError(f"the first look was at {before.folder}")
            files, quiet, unread = since(before, look(self.run.spec))
            if unread:
                why = f"ajx may not read {inputfiles.listing([_plain(name) for name in unread])}"
        except (OSError, ValueError) as exc:
            why = known_values.message(exc)
        if left:
            why = "something that its worker started still runs, so ajx looks again when it is ended"
        earlier = record.get("earlier") or {}
        kept = earlier.get("files") or []
        count = len(files) + len([name for name in kept if name not in files])
        if len(kept) == MAX_NAMES:   # more than it kept the names of
            count += max(0, (earlier.get("count") or 0) - MAX_NAMES)
        files = sorted({*files, *kept}, key=os.fsencode)[:MAX_NAMES]
        why = why or earlier.get("not_looked") or ""
        paused = bool(record.get("paused") or earlier.get("paused"))
        record.update(count=count, files=files, quiet=quiet, until=now())
        for key, value in (("paused", paused), ("not_looked", why)):
            record.pop(key, None)
            if value:
                record[key] = value
        if not left:
            record.pop("earlier", None)
        try:
            self.run.save()   # on record first
            if not left:
                self.path.unlink(missing_ok=True)
        except OSError:
            pass   # a run saves its state once more at its end
        self.open = False   # not before: a stop that came meanwhile looks again
