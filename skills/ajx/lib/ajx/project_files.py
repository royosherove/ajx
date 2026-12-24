"""What stood in the project's folder before an attempt and after it.

No list of ways can name each one that leads a command back to the person's own folder (waysback.py), but what changed there
can be seen. ajx looks before the first command of an attempt and after its last one, and says what changed. It keeps no
content. The Go CLI does the same (internal/spec/project.go, internal/runner/project.go), and each reads what the other wrote."""

import base64
import hashlib
import json
import os
import re
import stat
import unicodedata
from pathlib import Path

from . import inputfiles, known_values
from . import spec as specmod
from .owncopy import small_text
from .spec import _inside
from .util import now

# Written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
QUIET = re.compile(
    r"(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|\.(?:cache|parcel-cache|ccls-cache|turbo|gradle|hypothesis|direnv|nyc_output|ipynb_checkpoints|history)|"
    r"\.(?:nx|angular)/cache|node_modules/\.(?:cache|vite[\w-]*)|\.idea/shelf|\.tox|\.nox|htmlcov|\.next/cache|\.aider\.tags[^/]*|\.vscode/ipch)(?:/|\Z)|"
    r"^tags\Z|(?:^|/)(?:\.(?:eslint|stylelint)cache|\.coverage(?:\.[^/]*)?|[^/]*\.tsbuildinfo|\.aider\.(?:chat|input|llm)\.history[^/]*|\.idea/(?:workspace|usage\.statistics)\.xml|"
    r"\.vscode/browse\.vc\.db[^/]*|[^/]*\.sublime-workspace|\.DS_Store|\._[^/]*|Thumbs\.db|TAGS|GTAGS|GRTAGS|GPATH|cscope\.out|desktop\.ini|\.directory|\.netrwhist|4913|"
    r"\.#[^/]*|#[^/]*#|~\$[^/]*|[^/]*~|\.[^/]*\.sw[a-z]|\.[^/]*\.kate-swp|\.goutputstream-[^/]*|\.~lock\.[^/]*#)\Z", re.A)
# Holds the first look until the second one. It outlives a stop, and the next ajx goes on with it.
FILE = "project-files"
COMMAND_STAGES = ("prepare", "execute", "verify", "teardown")   # their commands can change the project
STOPPED = "it was stopped before it looked again"
MAX_NAMES = 100


class Look:
    """What each path of the project was."""

    def __init__(self, folder, at, marks, missing=()):
        self.folder, self.at, self.marks, self.missing = folder, at, marks, list(missing)
        self.own = []   # folders of ajx's own, of this trial or of another one in the project


def look(spec):
    """What the copy of the starting files takes, and what can make git start a command."""
    folder = os.path.realpath(spec["task"]["fixture_dir"])
    if not os.path.isdir(folder):
        raise ValueError(f"{folder} is not there")
    leave_out, seen, found = specmod.fixture_leaves_out(spec), {folder}, Look(folder, now(), {})
    marks = found.marks

    def walk(place, rel, whole):
        try:
            names = sorted(os.listdir(place), key=os.fsencode)   # each look goes the same way: a folder behind two links is seen once
        except FileNotFoundError:
            return
        except OSError:
            found.missing.append(rel.rstrip("/") or ".")
            return
        for name in names:
            visit(f"{place}/{name}", rel + name, whole)

    def git(place, name):
        """Of a repository only what can make git start a command, and whether it is whole: each commit changes the rest."""
        for part in ("info/attributes", "hooks"):
            visit(f"{place}/{part}", f"{name}/{part}", True)
        for part in ("config", "config.worktree"):
            if os.path.isfile(f"{place}/{part}"):
                marks[f"{name}/{part}"] = _git_config_state(small_text(f"{place}/{part}"))
        for part in ("HEAD", "objects", "refs"):
            if os.path.lexists(f"{place}/{part}"):
                marks[f"{name}/{part}"] = "x"
        for path, folders, _ in os.walk(f"{place}/modules"):   # submodules
            if os.path.isfile(f"{path}/config") or os.path.isfile(f"{path}/HEAD"):
                folders.clear()
                git(path, name + path[len(place):])

    def leaves(path, name):
        """The copy takes no folder of ajx's own. What another trial in the project has in its workspaces is known by its reports."""
        if not leave_out(os.path.dirname(path), [os.path.basename(path)]):
            return False
        found.own.append(name)
        for state in [*Path(path).glob("runs/*/state.json"), *Path(path).glob("*/*/runs/*/state.json")]:   # of one trial, or of all beside it
            try:
                paths = (json.loads(state.read_text(encoding="utf-8")).get("paths") or {}).values()
            except (OSError, ValueError, AttributeError):
                continue
            for at in paths:
                if isinstance(at, str) and at != folder and _inside(at, folder):   # ajx writes a .gitignore beside them
                    found.own += [os.path.relpath(at, folder), os.path.relpath(f"{os.path.dirname(at)}/.gitignore", folder)]
        return True

    def visit(path, name, whole):
        try:
            info = os.lstat(path)
        except OSError:
            return   # gone since
        base = os.path.basename(path)
        if stat.S_ISREG(info.st_mode):
            marks[name] = _state(info)
        elif stat.S_ISLNK(info.st_mode):
            marks[name] = "l "
            try:
                marks[name] += os.readlink(path)
                real = os.path.realpath(path, strict=True)
                there = os.stat(real)
            except OSError:
                return
            if _inside(real, folder) or not stat.S_ISDIR(there.st_mode) and not stat.S_ISREG(there.st_mode):
                return
            marks[name] += " " + _state(there)
            if base == ".git":
                git(real, name)
            elif stat.S_ISDIR(there.st_mode) and real not in seen and (whole or not leaves(path, name)):
                seen.add(real)
                walk(path, name + "/", whole)
        elif not stat.S_ISDIR(info.st_mode):
            marks[name] = "o"
        elif base == ".git":
            git(path, name)
        elif base == ".hg":
            visit(f"{path}/hgrc", f"{name}/hgrc", True)
        elif base not in (".svn", ".jj") and (whole or not leaves(path, name)):
            marks[name] = _state(info)
            walk(path, name + "/", whole)

    marks["."] = _state(os.stat(folder))
    walk(folder, "", False)
    return found


def _state(info):
    """It moves with each change of a file, also one that puts its size and time back. The time of a folder moves with each
    temporary file in it, so only its mode counts."""
    if stat.S_ISDIR(info.st_mode):
        return f"d {info.st_mode & 0o7777:o}"
    return f"f {info.st_mode & 0o7777:o} {info.st_size} {info.st_mtime_ns} {info.st_ctime_ns} {info.st_nlink}"


def _git_config_state(text):
    """Without which branch follows which: git and editors write that all day."""
    kept, branch = [], False
    for line in text.split("\n"):
        line = line.strip(" \t\r\v\f")
        if line.startswith("["):
            branch = line.lower().startswith("[branch")
        if line and not branch:
            kept.append(line)
    return f"g {hashlib.sha256(os.fsencode(chr(10).join(kept))).hexdigest()}"


def _what_changed(was, now_is):
    """Only the attributes when size and time are as before: another mode, or someone put the time back."""
    a, b = was.split(" "), now_is.split(" ")
    return "attributes changed" if a[0] == b[0] == "d" or a[0] == b[0] == "f" and a[2:4] == b[2:4] else "changed"


def _linked_only(was, now_is):
    """Another name was made for the file, or taken away: package managers do it with every install (uv, pnpm)."""
    a, b = was.split(" "), now_is.split(" ")
    return len(a) == len(b) == 6 and a[:4] == b[:4] and (a[5] != "1" or b[5] != "1")


def save(found, path):
    """Writes the look down, with NUL between the records: a name can hold anything else."""
    head = json.dumps([1, base64.b64encode(os.fsencode(found.folder)).decode(), found.at, len(found.marks)])
    text = "\0".join([head, *(part for name, mark in found.marks.items() for part in (mark, name)), ""])
    try:
        with open(os.open(f"{path}.tmp", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "wb") as handle:
            handle.write(os.fsencode(text))
        os.replace(f"{path}.tmp", path)
    except BaseException:
        Path(f"{path}.tmp").unlink(missing_ok=True)   # the attempt needs that room
        raise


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
    own = [*before.own, *found.own]
    unread, files, quiet = list(dict.fromkeys([*before.missing, *found.missing])), [], 0

    def hidden(name):
        return any(place == "." or name != place and _inside(name, place) for place in unread) \
            or any(_inside(name, place) or _inside(place, name) for place in own)   # ajx's own

    def say(name, what):
        nonlocal quiet
        name = "the folder itself" if name == "." else name
        if QUIET.search(name):
            quiet += 1
        else:
            files.append(f"{name} ({what})")

    under = set()   # folders that hold a path that is gone: that says it
    for name in sorted(before.marks, key=os.fsencode, reverse=True):
        if name in found.marks:
            if any(_inside(name, place) for place in own):
                continue   # another trial's workspace
            if found.marks[name] != before.marks[name]:
                if _linked_only(before.marks[name], found.marks[name]):
                    quiet += 1
                else:
                    say(name, _what_changed(before.marks[name], found.marks[name]))
            continue
        if os.path.lexists(f"{found.folder}/{name}") or hidden(name):
            continue   # what the copy leaves out now, or cannot be seen
        if name not in under:
            say(name, "gone")
        while name := os.path.dirname(name):
            under.add(name)
    fresh = [name for name in found.marks if name not in before.marks]
    links = {name for name in fresh if found.marks[name].startswith("l ")}
    for name in fresh:
        mark = found.marks[name]
        if hidden(name) or any(name[:i] in links for i, c in enumerate(name) if c == "/"):   # a new link is one new thing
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
    text = re.sub("[\udc80-\udcff]", "\ufffd", name)
    return "".join("?" if unicodedata.category(c) in ("Cc", "Cf") else c for c in text)


def merged(before, after):
    """What two looks one after the other come to: a file that was made and is gone again is no change."""
    found = {}
    for item in [*before, *after]:
        name, _, what = item.rpartition(" (")
        was, what = found.get(name), what.rstrip(")")
        if was == "new" and what == "gone":
            del found[name]
        elif was != "new" and (was != "changed" or what == "gone"):
            found[name] = "changed" if was == "gone" and what == "new" else what
    return sorted((f"{name} ({what})" for name, what in found.items()), key=os.fsencode)


def joined(lists):
    """The changes of several attempts together, each name once."""
    found = {}
    for item in (item for changes in lists for item in changes):
        name, _, what = item.rpartition(" (")
        found[name] = "changed)" if found.get(name, what) != what else what
    return sorted((f"{name} ({what}" for name, what in found.items()), key=os.fsencode)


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
                   "If that was not you or a program of yours, a command of the trial worked in your folder and not in the workspace."
                   + (" ajx was stopped in between, so this counts what changed in the pause too." if record.get("paused") else ""))
    if record.get("not_looked"):
        out.append(f"ajx could not see whether your project's folder changed while {during} ran: {record['not_looked']}.")
    return " ".join(out)


def lines(attempts):
    """What a person is told of several attempts, the same words once. attempts: name, state and whether an ajx works on it
    now, and so looks again."""
    who, attempts = {}, list(attempts)
    for name, state, live in attempts:
        record = state.get("project_folder")
        if live and isinstance(record, dict) and record.get("not_looked") == STOPPED:
            record = {**record, "not_looked": None}
        if text := note(record):
            who.setdefault(text, []).append((name, record))
    said = []
    changed = [(name, state["project_folder"]) for name, state, _ in attempts if ((state.get("project_folder") or {}).get("count") or 0) > 0]
    if len(who) > 2 and len(changed) > 2:   # a watcher writes other files each time: said once, and each attempt's own list is on its record
        files = joined(record["files"] for _, record in changed)
        count = len(files) + sum(record["count"] - len(record["files"]) for _, record in changed)   # more than are kept by name
        said.append(f"{inputfiles.listing([name for name, _ in changed])}: {note({'count': count, 'files': files}, True)}")
        who = {text: same for text, same in who.items() if not text.startswith("Your project") or "ajx could not see" in text}
    return said + [f"{inputfiles.listing([name for name, _ in same])}: {note(same[0][1], True) if len(same) > 1 else text}" for text, same in who.items()]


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
            if was and was.get("not_looked") == STOPPED:
                was["paused"] = True
            return mark()
        record = {"since": now(), "count": 0, "files": [], "not_looked": STOPPED}
        if was:   # an earlier command of the person ran a part of this attempt
            record["earlier"] = {key: was.get(key) for key in ("count", "files", "not_looked", "paused")}
            record.update({key: was.get(key) for key in ("since", "count", "files")})
        elif any(self.run.status(stage) for stage in COMMAND_STAGES):
            record["earlier"] = {"not_looked": "an older ajx ran a part of it"}
        state["project_folder"] = record
        mark()   # the state is on disk before any other file
        try:
            save(look(self.run.spec), self.path)
        except (OSError, ValueError, RecursionError) as exc:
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
        except (OSError, ValueError, RecursionError) as exc:
            why = known_values.message(exc)
        if left:
            why = "something that its worker started still runs, so ajx looks again at the next `ajx run` of this attempt"
        earlier = record.get("earlier") or {}
        kept = earlier.get("files") or []
        files = merged(kept, files)
        count = len(files) + max(0, (earlier.get("count") or 0) - len(kept))   # more than it kept the names of
        files = files[:MAX_NAMES]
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
