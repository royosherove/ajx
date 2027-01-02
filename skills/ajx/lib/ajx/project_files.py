"""What stood in the project's folder before an attempt and after it.

No list of ways can name each one that leads a command back to the person's own folder (waysback.py), but what changed there
can be seen. ajx looks before the first command of an attempt and after its last one, and says what changed. The bytes are
kept by kept.py. The Go CLI does the same (internal/spec/project.go, internal/runner/project.go), and each reads what the other wrote."""

import base64
import hashlib
import glob
import json
import os
import re
import shlex
import stat
import time
import unicodedata
from contextlib import contextmanager, suppress
from pathlib import Path
from types import SimpleNamespace

from . import cut_again, inputfiles, kept, kept_reports, known_values
from . import spec as specmod
from .owncopy import small_text
from .spec import _inside
from .util import ignore_marked, now, read_json

# Written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
QUIET = re.compile(
    r"(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|\.(?:cache|parcel-cache|ccls-cache|turbo|gradle|hypothesis|direnv|nyc_output|ipynb_checkpoints|history)|"
    r"\.(?:nx|angular)/cache|node_modules/\.(?:cache|vite[\w-]*)|\.idea/shelf|\.tox|\.nox|htmlcov|\.next/cache|\.aider\.tags[^/]*|\.vscode/ipch)(?:/|\Z)|"
    r"^tags\Z|(?:^|/)(?:\.(?:eslint|stylelint)cache|\.coverage(?:\.[^/]*)?|[^/]*\.tsbuildinfo|\.aider\.(?:chat|input|llm)\.history[^/]*|\.idea/(?:workspace|usage\.statistics)\.xml|"
    r"\.vscode/browse\.vc\.db[^/]*|[^/]*\.sublime-workspace|\.DS_Store|\._[^/]*|Thumbs\.db|TAGS|GTAGS|GRTAGS|GPATH|cscope\.out|desktop\.ini|\.directory|\.netrwhist|4913|"
    r"\.#[^/]*|#[^/]*#|~\$[^/]*|[^/]*~|\.[^/]*\.sw[a-z]|\.[^/]*\.kate-swp|\.goutputstream-[^/]*|\.~lock\.[^/]*#)\Z", re.A)
# Holds the first look until the second one. It outlives a stop, and the next ajx goes on with it.
FILE = "project-files"
PLACE = "place.json"   # beside the copies of the reports of an output folder: which folder that was
COMMAND_STAGES = ("prepare", "execute", "verify", "teardown")   # their commands can change the project
STOPPED = "it was stopped before it looked again"
MAX_NAMES = 100

# What ajx writes in an output folder beside the attempts; of these a run makes some again or brings them back (kept_reports.py); and
# what comes and goes while ajx works.
MATRIX_FILE = re.compile(r"index\.html|matrix\.(?:md|json)|matrix-plan\.json|input-files\.json|task-prompt\.md|synthesis|ci-(?:result\.json|summary\.md|doctor\.txt)|junit\.xml")
OF_SYNTHESIS = re.compile(r"synthesize\.(?:raw\.jsonl|stderr\.txt|response\.txt|(?:process|schema)\.json|reporter)(?:\..*)?|clusters\.json\..*tmp|\.process-.*", re.S)
MADE_ANEW = ("index", "matrix", "input-files", "task-prompt")
PASSING = re.compile(r"\.lock|\.report\.lock|\.ajx-room|\.ajx-console|\.ajx-workspaces|__pycache__|\.?(?:index|matrix|input-files|task-prompt|ci-|junit).*\.tmp|\.task-prompt-.*", re.S)
WORKSPACE = re.compile(r"[0-9a-f]{10}")
BEGINS = re.compile(r"state\.json\..*tmp", re.S)   # all that the folder of an attempt holds before its state
TAKES_AWAY = re.compile(r"\.ajx-room|docker-guard|no-shell-startup|environment-(?:[0-9a-f]+\.json|docker-.*)", re.S)   # ajx, when an attempt ends, also another one at work
# ajx makes these there too, and nobody misses them; one that is not in this list is only named when it is gone
NO_NOTE = re.compile(r"(?:\.ajx-room|\.gitignore|docker-guard|no-shell-startup|prompt-input\.txt|SIGN-IN-MOVED\.txt|(?:auth|older-worker|agent-configuration|runner\..*|environment-[0-9a-f]+|[a-z]+\.schema)\.json|[a-z]+\.response\.txt)(?:/|\Z)")
MANY_MORE = 5000   # files that one look takes beside the reports themselves; of the rest there is no copy, and its loss is told


class Look:
    """What each path of the project was."""

    def __init__(self, folder, at, marks, missing=()):
        self.folder, self.at, self.marks, self.missing = folder, at, marks, list(missing)
        self.dev = self.ino = ""   # its number on the disk: another folder can come to that path, and it can get another path
        self.real = {}   # where each link that leads out leads to
        self.copies = {}   # the kept bytes, by name and state
        self.repos = {}   # each repository: its files, to be kept; since says nothing of them
        self.lost = []   # what since found changed or gone
        self.refs = {}   # of repositories: {a branch, tag or stash: (its commit, the text of a stash, the folder of the files)}
        self.quiet_gone = []   # and folders of tools that say nothing
        self.beside, self.lacks = {}, []   # what is gone from below a repository, and those that miss commits (kept.py)
        self.own = []   # folders of ajx's own, of this trial or of another one in the project
        self.outs = []   # and those that hold the person's files too: what comes there says nothing
        self.reports = {}   # what ajx wrote for other trials and runs, to be kept; only that it is gone is said
        self.more = 0   # of these, how many are no reports: a workspace
        self.notes = 0   # and how many ajx only names

    def quiet(self, name):
        return bool(QUIET.search(name))

    def plain(self, name):
        return _plain(name)


def _of_matrix(path):
    """Whether ajx wrote this file of the matrix, by what is in it: a person has a junit.xml or an index.html, too. The name decides
    of the prompt, the plan and the record, which nobody else writes there, and of another file that is too big to be read."""
    if os.path.islink(path) or not os.path.isfile(path):
        return False
    base = os.path.basename(path)
    if base == "junit.xml" and os.path.getsize(path) > 8 << 20:   # tests can print much, and ajx's own begins with its mark
        try:
            with open(path, "rb") as fh:
                return specmod._AJX_MARKS[base].encode() in fh.read(1 << 16)
        except OSError:
            return True
    return base in kept_reports.OUT_FILES or os.path.getsize(path) > 8 << 20 or specmod._ajx_file(path)


def not_by_ajx(spec, root, empty=None):
    """The files in root, a folder that ajx writes to, that ajx did not write. empty: gets the empty folders of theirs."""
    return look(spec, only=root, empty=empty)


def look(spec, repos=False, only="", empty=None):
    """What the copy of the starting files takes, and what can make git start a command. repos: also
    all files of the repositories in it."""
    folder = only or os.path.realpath(spec["task"]["fixture_dir"])
    if not os.path.isdir(folder):
        raise ValueError(f"{folder} is not there")
    leave_out, seen, found = only or specmod.fixture_leaves_out(spec), {folder}, Look(folder, now(), {})
    gitdirs = {}   # of files here, for repositories that lie elsewhere
    marks, (found.dev, found.ino) = found.marks, kept.number_of(folder)

    output, reports, _, workspaces, temp = specmod._own_folders(spec)

    def listed(place, rel):
        try:
            return sorted(os.listdir(place), key=os.fsencode)   # each look goes the same way: a folder behind two links is seen once
        except FileNotFoundError:
            return []
        except OSError:
            found.missing.append(rel.rstrip("/") or ".")
            return []

    def walk(place, rel, whole):
        for name in listed(place, rel):
            visit(f"{place}/{name}", rel + name, whole)

    def whole_repo(place, name, kind):
        for part in kept.REPO_PARTS[kind]:
            if os.path.lexists(f"{place}/{part}"):
                marks[f"{name}/{part}"] = "x"

    def git(place, name):
        """Of a repository only what can make git start a command, and whether it is whole: each commit changes the rest."""
        for part in ("info/attributes", "hooks"):
            visit(f"{place}/{part}", f"{name}/{part}", True)
        for part in ("config", "config.worktree"):
            if os.path.isfile(f"{place}/{part}"):
                marks[f"{name}/{part}"] = _git_config_state(small_text(f"{place}/{part}"))
        whole_repo(place, name, ".git")
        for path, folders, _ in os.walk(f"{place}/modules"):   # submodules
            if os.path.isfile(f"{path}/config") or os.path.isfile(f"{path}/HEAD"):
                folders.clear()
                git(path, name + path[len(place):])

    def leaves(path, name):
        """The copy takes no folder of ajx's own. What another trial in the project has in its workspaces is known by its reports."""
        real, runs = os.path.realpath(path), kept.store(output).linked_runs()   # the attempts can be seen by another way
        if real != temp and (real in (output, reports, workspaces) or specmod._output_of_trial_in(real, folder) or os.path.dirname(real) != runs and specmod.is_attempt(real)):
            among(path, name)
        elif leave_out(os.path.dirname(path), [os.path.basename(path)]):
            ways = [f"/{one}" for one in listed(path, name)] if runs and real == runs else [""] if runs and os.path.dirname(real) == runs else []
            for way in ways:
                if (state := kept_reports.attempt_in(path + way)) is not None:
                    attempt(path + way, name + way, state, True)
            found.own += [] if ways else [name]
        else:
            return False
        return True

    def attempt(at, name, state, mine):
        """Leaves out what ajx wrote in the folder of an attempt, and keeps it. mine: of this trial, kept_reports.py does that."""
        paths = state.get("paths")
        for one in paths.values() if isinstance(paths, dict) else ():
            if isinstance(one, str) and one != folder and _inside(one, folder):   # ajx writes a .gitignore beside them
                found.own += [os.path.relpath(one, folder), os.path.relpath(f"{os.path.dirname(one)}/.gitignore", folder)]
        done = kept_reports._archived(at)
        if repos and not mine:   # of this trial kept_reports.py keeps them
            report(at, name, done)
        if repos and not done and not kept_reports._cut_off(at):   # the rest has no copy, for a sign-in can lie there; while a stage runs, ajx takes files away itself
            found.more, found.notes = found.notes, found.more
            for file, one in below_attempt(at, name):
                if not NO_NOTE.match(file[len(at) + 1:]):
                    found.reports[one] = kept.NO_COPY
            found.more, found.notes = found.notes, found.more

    def among(place, rel):
        """The folders that ajx writes to can be the person's: a shared reports/ was there before the trial. So what ajx wrote there is left out, not the folder."""
        real = os.path.realpath(place)
        linked = kept.store(output).linked_runs()
        out = real == output or os.path.isfile(f"{place}/matrix-plan.json") or next(Path(place).glob("runs/*/state.json"), None) is not None
        if out or real == workspaces:
            found.outs.append(rel)

        def other(path, name):
            if os.path.islink(path) or not os.path.isdir(path) or os.path.basename(path) in kept.REPO_PARTS:
                visit(path, name, False)   # a link can lead to what ajx wrote
                return
            outs = len(found.outs)
            among(path, name)
            if len(found.outs) == outs:   # else ajx made it, for what is in it
                with suppress(OSError):
                    marks[name] = kept.state_of(os.lstat(path))

        for base in listed(place, rel):
            path, name = f"{place}/{base}", f"{rel}/{base}"
            folder_too = os.path.isdir(path) and not os.path.islink(path)
            if base == ".gitignore" and ignore_marked(place):   # without it git would take in the reports that come back
                if repos and real != output:
                    report(path, name, True)
                continue
            if (base == "auth.json" or kept_reports.HOLDS_SIGN_INS.fullmatch(base)) and os.path.basename(os.path.dirname(place)) == "runs" and (os.path.isfile(f"{place}/execute.process.json") or os.path.isfile(f"{place}/setup-left.json")):
                if repos:   # an attempt that lost its state: a sign-in can lie there, so no copy of that
                    found.reports[name] = kept.NO_COPY
                continue
            if PASSING.fullmatch(base) or real == workspaces and folder_too and WORKSPACE.fullmatch(base):
                continue
            if out and base == "synthesis" and folder_too:
                among(path, name)
            elif out and base == "runs" and folder_too or f"{real}/{base}" == linked:
                for run in listed(path, name):
                    at = f"{path}/{run}"
                    state = kept_reports.attempt_in(at) if not os.path.islink(at) else None
                    if state is None and os.path.isdir(at) and not os.path.islink(at) and all(BEGINS.fullmatch(one) or one == ".gitignore" and ignore_marked(at) for one in listed(at, f"{name}/{run}")):
                        continue
                    if state is None:
                        other(at, f"{name}/{run}")
                        continue
                    attempt(at, f"{name}/{run}", state, real == output or f"{real}/{base}" == linked)
            elif out and MATRIX_FILE.fullmatch(base) and _of_matrix(path) or os.path.basename(place) == "synthesis" and (OF_SYNTHESIS.fullmatch(base) or specmod._ajx_file(path)):
                if repos and (real != output or not base.startswith(MADE_ANEW)) and not kept_reports.HOLDS_SIGN_INS.fullmatch(base) and not base.endswith(".process.json"):
                    report(path, name, True)
            else:
                other(path, name)

    def report(path, name, whole):
        """What ajx wrote. whole: else a sign-in can lie there, and only the files that ajx itself writes count."""
        def take(at):
            with suppress(OSError):
                info = os.lstat(at)
                if stat.S_ISREG(info.st_mode):
                    found.reports[name + at[len(path):]] = kept.state_of(info)
        take(path)
        for file in kept_reports.OWN_FILES:
            if file != "project-files":   # ajx takes that away
                take(f"{path}/{file}")
        for at, _ in below_attempt(path, name) if whole and os.path.isdir(path) else ():
            take(at)

    def below_attempt(path, name):
        """The files in the folder of an attempt that are not of OWN_FILES."""
        for top in listed(path, name):   # the workspace, for one
            if top in kept_reports.OWN_FILES or kept_reports.HOLDS_SIGN_INS.fullmatch(top) or top.endswith(".process.json") or TAKES_AWAY.fullmatch(top):   # the third says what runs now
                continue
            below = ((at, names) for at, _, names in os.walk(f"{path}/{top}")) if os.path.isdir(f"{path}/{top}") and not os.path.islink(f"{path}/{top}") else [(path, [top])]
            for at in (f"{at}/{one}" for at, names in below for one in names):
                if found.more > MANY_MORE:   # all of it or nothing
                    found.reports = {one: state for one, state in found.reports.items() if not _inside(one, f"{name}/{top}")}
                    found.reports[f"{name}/{top}"] = kept.NO_COPY
                    break
                found.more += 1
                yield at, name + at[len(path):]

    def visit(path, name, whole):
        try:
            info = os.lstat(path)
        except OSError:
            return   # gone since
        base = os.path.basename(path)
        if stat.S_ISREG(info.st_mode):
            marks[name] = kept.state_of(info)
            if base == ".git" and kept.is_repo(repo := kept.repository_named(path)) and not _inside(repo, folder):   # a worktree, or a submodule: ajx keeps no copy of that
                found.repos[name] = {repo: kept.NO_COPY}
                gitdirs[repo] = os.path.dirname(path)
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
            marks[name] += " " + kept.state_of(there)
            found.real[name] = real
            if base == ".git":
                git(real, name)
                gitdirs[real] = os.path.dirname(path)
            elif stat.S_ISDIR(there.st_mode) and real not in seen and (whole or not leaves(path, name)):
                seen.add(real)
                walk(path, name + "/", whole)
        elif not stat.S_ISDIR(info.st_mode):
            marks[name] = "o"
        elif base in kept.REPO_PARTS:
            if base == ".git":
                git(path, name)
            else:
                whole_repo(path, name, base)
                visit(f"{path}/hgrc", f"{name}/hgrc", True)
            files = found.repos[name] = {name: kept.state_of(info)}
            for at, below, names in os.walk(path) if repos else ():
                for one in below + names:
                    with suppress(OSError):
                        info = os.lstat(f"{at}/{one}")
                        if stat.S_ISDIR(info.st_mode) or stat.S_ISREG(info.st_mode) and not one.endswith(".lock"):
                            files[name + at[len(path):] + "/" + one] = kept.state_of(info)
                        elif stat.S_ISLNK(info.st_mode):
                            files[name + at[len(path):] + "/" + one] = "l " + os.readlink(f"{at}/{one}")
        elif whole or not leaves(path, name):
            marks[name] = kept.state_of(info)
            walk(path, name + "/", whole)

    if only:   # see not_by_ajx
        theirs = set()
        def visit(path, name, whole): theirs.add(name[1:])
        among(only, "")
        for name in marks if empty is not None else ():
            with suppress(OSError):
                if not os.listdir(only + name):
                    empty.append(name[1:])
        return theirs
    marks["."] = kept.state_of(os.stat(folder))
    walk(folder, "", False)
    if repos:
        top = os.path.dirname(folder)
        while top != os.path.dirname(top) and not os.path.lexists(f"{folder}/.git"):   # the project is a part of a repository
            at = kept.repository_named(f"{top}/.git") if os.path.isfile(f"{top}/.git") else os.path.realpath(f"{top}/.git")
            if kept.is_repo(at):
                gitdirs[at] = top
                break
            top = os.path.dirname(top)
        found.refs = kept.refs_of_folder(folder, {at: top for at, top in gitdirs.items() if kept.is_repo(at)})
        for name in found.repos:   # git keeps its branches in tables
            if os.path.isdir(f"{folder}/{name}/reftable"):
                found.refs[name] = {ref: (*one, os.path.dirname(f"{folder}/{name}")) for ref, one in kept._refs_at(f"{folder}/{name}").items()}
    return found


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


def save(found, path):
    """Writes the look down. 2: with the files of the repositories, which an older ajx would take for new ones. 3: with branches. 4: with reports."""
    pairs = [*found.marks.items(), *((name, "t " + real) for name, real in found.real.items()), *((name, "r " + state) for files in found.repos.values() for name, state in files.items())]
    refs = [(repo, "c " + json.dumps([ref, *one])) for repo, of in found.refs.items() for ref, one in of.items()]
    reports = [(name, "k " + state) for name, state in found.reports.items()]
    pairs += refs + reports
    head = [4 if reports else 3 if refs else 2 if len(pairs) > len(found.marks) else 1, base64.b64encode(os.fsencode(found.folder)).decode(), found.at, len(pairs)]
    kept.write_records(path, head, pairs)


def read(path):
    """What save wrote, in either CLI."""
    try:
        (version, folder, at, _), pairs = kept.read_records(path)
        if version in (1, 2, 3, 4):
            found = Look(os.fsdecode(base64.b64decode(folder)), at, {name: mark for name, mark in pairs if mark[:2] not in ("c ", "k ", "r ", "t ")})
            for repo, (ref, *one) in ((name, json.loads(mark[2:])) for name, mark in pairs if mark[:2] == "c "):
                found.refs.setdefault(repo, {})[ref] = tuple(one)
            found.repos = {"": {name: mark[2:] for name, mark in pairs if mark[:2] == "r "}}
            found.reports = {name: mark[2:] for name, mark in pairs if mark[:2] == "k "}
            found.real = {name: mark[2:] for name, mark in pairs if mark[:2] == "t "}
            return found
    except (ValueError, TypeError):
        pass
    raise ValueError("what ajx wrote down of it before is damaged")


def since(before, found):
    """What was added, changed or gone, sorted; how many more there are that say nothing; folders that may hold more."""
    own, outs = [*before.own, *found.own], [*before.outs, *found.outs]
    unread, files, quiet = list(dict.fromkeys([*before.missing, *found.missing])), [], 0

    def hidden(name):
        return any(place == "." or name != place and _inside(name, place) for place in unread) \
            or any(_inside(name, place) or _inside(place, name) for place in own) \
            or any(_inside(place, name) or _inside(name, place) and PASSING.fullmatch(os.path.basename(name)) for place in outs)   # ajx's own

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
                if kept.linked_only(before.marks[name], found.marks[name]):
                    quiet += 1
                    found.lost += [] if QUIET.search(name) else [name]   # or it was written over, and its time put back: the bytes tell
                else:
                    say(name, _what_changed(before.marks[name], found.marks[name]))
                    found.lost += [] if QUIET.search(name) else [name]
            continue
        if found.marks and os.path.lexists(f"{found.folder}/{name}") or hidden(name):   # no marks: another folder is in its place
            continue   # what the copy leaves out now, or cannot be seen
        if name not in under:
            say(name, "gone")
        if not QUIET.search(name):
            found.lost.append(name)
        elif before.marks[name][0] == "d" and not QUIET.search(os.path.dirname(name)):
            found.quiet_gone.append(name)
        while name := os.path.dirname(name):
            under.add(name)
    fresh = [name for name in found.marks if name not in before.marks]
    links = {name for name in fresh if found.marks[name].startswith("l ")}
    for name in fresh:
        mark = found.marks[name]
        if hidden(name) or any(_inside(name, place) for place in outs) or any(name[:i] in links for i, c in enumerate(name) if c == "/"):   # a new link is one new thing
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


def _repos_as_one(files, count):
    """Names a repository that is gone as one thing, after the person's own files: its many files say nothing."""
    gone, own, repos = {item[:-7] for item in files if item.endswith(" (gone)")}, [], []

    def whole(name):
        """The outermost one that the name lies in and that is gone; what it is, its parts tell."""
        for i in range(len(name)):
            if name[i] == "/" and kept.repo_of(name[:i]) and all(f"{name[:i]}/{part}" in gone for part in kept.REPO_PARTS.get(os.path.basename(name[:i]), kept.REPO_PARTS[".git"])):
                return name[:i]
        return ""
    for item in files:
        repo = whole(item[:-7]) if item.endswith(" (gone)") else ""
        if not repo:
            own.append(item)
        elif f"{repo} (gone)" not in repos:
            repos.append(f"{repo} (gone)")
    return own + repos, count - len(files) + len(own) + len(repos)


def note(record, several=False):
    """What a person is told of an attempt's record (state.json, project_folder); "" for nothing. several: for more attempts
    that say the same. A record that is still open says that ajx did not look, when no ajx works on it."""
    if not isinstance(record, dict):
        return ""
    during, out = "these attempts" if several else "this attempt", []
    files, count = _repos_as_one(record.get("files") or [], record.get("count") or 0)
    if count > 0:
        more = count - len(files[:5])
        out.append(f"Your project's folder changed while {during} ran: {', '.join(files[:5])}{f' and {more} more' if more > 0 else ''}. "
                   "If that was not you or a program of yours, a command of the trial worked in your folder and not in the workspace."
                   + (" ajx was stopped in between, so this counts what changed in the pause too." if record.get("paused") else ""))
    if record.get("not_looked"):
        out.append(f"ajx could not see whether your project's folder changed while {during} ran: {record['not_looked']}."
                   + (" The next `ajx run` of this trial looks, and names what changed and how to put it back."
                      if record["not_looked"] == STOPPED else ""))
    return " ".join(out)


def lines(spec, attempts):
    """What a person is told of what happened to their own folder: not_back in lines."""
    return [line(part) for part in not_back(spec, attempts)]


def line(part):
    """One of the parts of not_back in one line."""
    return f"{part['who']}: " + " ".join(filter(None, (part["note"], part["kept"], part["earlier"] and part["end"])))


def not_back(spec, attempts, asked=None):
    """What changed in the project's folder during these attempts, and what ajx keeps of it that is not back now: also what
    other attempts on this project took, of another output folder or without reports. All places that tell of it print this
    answer. spec: None asks for these attempts only. attempts: name, state and whether an ajx works on it now, and so looks
    again. Each part: who, note (what changed), kept (how to bring it back, "" when all is), things (the same, one for each
    thing to do), command (the one in the first of them), end (how the person says that it is well as it is), files, unseen
    (an ajx was killed before it looked), earlier. asked: for questions that are asked at once (kept.Asked)."""
    from . import runner   # it imports this module
    attempts, asked = list(attempts), asked or kept.Asked(((spec or {}).get("task") or {}).get("fixture_dir") or "")
    said, places = _parts_of(attempts, asked)
    said += gone_reports(spec["trial"]["output_dir"]) + apart_parts(spec["trial"]["output_dir"]) + undone_parts(spec["trial"]["output_dir"]) + _owed_elsewhere(spec) if spec else []
    for text in held_there(spec, spec["trial"]["output_dir"]) if spec else ():
        now = kept.Now()
        now.lines = [text]
        said.append(_part("NOTE", "", now, [], False, False))
    project = ((spec or {}).get("task") or {}).get("fixture_dir")
    if not project:
        return said
    told = {folder for _, state, _ in attempts for folder in _record(state).get("kept") or []}
    outs = kept.of_project(project)
    now = kept.not_back([folder for folder in outs if folder not in told], places, asked)
    if now.left or now.away:
        said.append(_part(_earlier([f"{os.path.basename(folder)[:-9]} in {outs[folder]}" for folder in now.left + now.away]), "", now, [], False, True))
    for path, out in _looks_owed(project):
        away, gone = kept.away_at(out, _record(kept_reports._record(path.parent / "state.json")).get("ino"), project), not str(path).startswith(f"{out}/")
        if away and (os.path.isdir(f"{out}/runs") if gone else os.path.realpath(spec["trial"]["output_dir"]) != out):
            now = kept.Now()
            now.lines = [away]
            said.append(_part(_earlier([f"{path.parent.name} in {out}"]), "ajx was stopped before it looked again.", now, [], False, True))
            continue
        if os.path.realpath(spec["trial"]["output_dir"]) == out or runner.at_work(out) or not str(path).startswith(f"{out}/") and not os.path.isdir(f"{out}/runs"):   # the last is an orphan, below
            continue
        with suppress(OSError, ValueError):
            record = _record(json.loads((path.parent / "state.json").read_text()))
            if record.get("not_looked") == STOPPED:
                said.append(_part(_earlier([f"{path.parent.name} in {out}"]), note(record), kept.Now(), [], True, True))
    for store, out, places, away in kept.orphans(project):
        if not runner.at_work(out):
            now = kept.Now()
            now.left = [] if kept_reports.left(out) or kept_reports.apart_of(out) or os.path.realpath(out) != out and any(glob.glob(f"{glob.escape(store)}/{them}/*") for them in ("reports/runs", "apart")) else [store]   # nobody may delete these reports; `ajx status` of that trial asks, or, with a link at the old path, a line of its own tells
            lie = f" Your files as they were before lie in {', '.join(places)}."
            if away:
                now.left, now.lines, lie = [], [away], ""
            said.append(_part(_earlier([f"in {out}"]), f"ajx was stopped before it looked again, and its reports are not there any more.{lie}", now, [], True, True))
    return said


def state_folder(out, name):
    """The folder of an attempt, or the one that ajx still has while others stand in the place of what it wrote last: at work it puts that back, and
    after a kill it asks. Of an attempt that is not there nothing counts."""
    folder, copy = Path(out) / "runs" / name, Path(kept_reports.place(out)) / "runs" / name
    return copy if (copy / "state.json").is_file() and os.path.lexists(folder / "state.json") and kept_reports.other_reports(folder, copy) else folder


def gone_reports(out):
    """Parts of not_back for attempts whose reports went while ajx ran, or before it was killed."""
    from . import runner   # it imports this module
    said = []

    def tell(who, text):
        now = kept.Now()
        now.lines = [text]
        said.append(_part(who, "", now, [], False, False) | {"reports": True})
    order = (read_json(Path(out) / "matrix-plan.json", {}) or {}).get("order")
    for path in sorted(Path(out).glob("runs/*/state.json")):
        if order and path.parent.name not in order:   # the trial does not plan it any more
            continue
        with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
            state, folder = read_json(path), path.parent
            cleaned = state["stages"].get("archive", {}).get("status") == "done" and (state.get("teardown") or {}).get("status") == "ok"   # else a cleanup needs the folder
            way = f"For a fresh attempt, which is paid again, use a new output_dir{f', or delete `{folder}` and run again' * cleaned}."
            if state.get("output_gone") is True:
                tell(folder.name, f"what its worker printed is gone from `{folder}`: something removed it while `ajx run` was at work, and ajx has no copy. Its checks were made; its report has a hole. {way}")
    return said if runner.at_work(out) else said + _asks(out)   # an ajx at work looks itself


def _asks(out):
    """The questions after a kill, or when ajx could not put back: something of what it wrote last is gone, or something else stands there. Nobody knows
    who did that, so nothing starts, counts or is handed out until a person chose."""
    said, store = [], kept_reports.place(out)

    def ask(who, how, owed):
        now, copy = kept.Now(), shlex.quote(f"{store}/{who}")
        now.lines = [f"{how} An ajx was killed, or could not put it back, and still has its own. If you do not need that: {owed or f'`rm -r {copy}`.'} This puts back all that you did not "
                     f"remove, and moves what stands in the place to `replaced/`: `ajx put-back {shlex.quote(store)}`. Until then nothing is started, counted or handed out."]
        said.append(_part(os.path.basename(who), "", now, [], False, False) | {"reports": True})
    for name in kept_reports.left(out):
        there, copy = f"{out}/runs/{name}", f"{store}/runs/{name}"
        how, here = f"reports of it are gone from `{out}`: {inputfiles.listing(kept_reports.missing(copy, there))}.", os.path.lexists(f"{there}/state.json")
        if kept_reports.other_reports(there, copy):
            here = False
            how = f"another attempt stands in its place in `{there}`, of {_made_at(there)}; the one of ajx is of {_made_at(copy)}."
        # The folder names the cleanup of an attempt that it holds itself. Else who deletes the copy now would lose that.
        if owed := "" if here else cleanup_owed(_trial_file(store), store, name, Path(copy)):
            owed += " Until then the cleanup waits, and after it this question says how to delete the copy."
        ask(f"runs/{name}", how, owed)
    for file in kept_reports.older_beside(out):
        ask(file, f"it is gone from `{out}`, or an older one stands there.", "")
    return said + _asks_elsewhere(out)


def _made_at(folder):
    """When the attempt in this folder was begun."""
    return inputfiles.prepared_at(kept_reports._record(f"{folder}/state.json")) or "an unknown time"


def _trial_file(folder):
    return str(kept_reports._record(f"{folder}/matrix-plan.json").get("trial_file") or "")


def question(out, mine=False):
    """That for a command that would start, count or hand out something. mine: this process has the lock."""
    from . import runner   # it imports this module
    if (mine or not runner.at_work(out)) and (said := _asks(out)):
        raise specmod.SpecError("\n".join(map(line, said)))


def in_question(out):
    """The attempts that question asks about. They have no verdict until a person chose."""
    from . import runner   # it imports this module
    return [] if runner.at_work(out) else kept_reports.left(out)


def undone_parts(out, hands_on=False):
    """They tell of the files that a person changed while ajx worked, and that ajx put back (cut_again.text). None, or one."""
    now = kept.Now()
    now.lines = [text for text in [cut_again.text(out, hands_on)] if text]
    return [_part("What was taken out can be back", "", now, [], False, False) | {"owed": True, "reports": True}] if now.lines else []


def say_undone(out, log, hands_on=False):
    """For a command that makes pages or a file of these reports: before it does."""
    for part in undone_parts(out, hands_on):
        log(f"NOTE {line(part)}")


def apart_parts(out):
    """Parts of not_back for the attempts of out that have a copy apart. owed: their cleanup is."""
    said = []
    for copy in kept_reports.apart_of(out):
        name, folder = os.path.basename(copy), os.path.dirname(os.path.dirname(copy))
        owed = cleanup_owed(_trial_file(folder), folder, name, Path(copy))
        said.append(_part(f"The attempt {name} of {_made_at(copy)}, which is not in `{out}` any more", f"ajx keeps its reports in `{folder}` for 90 days. They count nowhere.",
                          kept.Now(), [], False, False) | {"owed": bool(owed)} | (_in_console(f"{owed} When that is confirmed, this copy goes, and its reports with it.") if owed else {}))
    return said


def unsettled(out):
    """Something of that waits for a person."""
    return bool(gone_reports(out)) or any(part["owed"] for part in apart_parts(out))


def put_back_reports(folder):
    """`ajx put-back` for what _asks names: (what is said, "" when folder is not that; what went wrong)."""
    from . import left_worker, runner   # they import this module
    folder, said = os.path.realpath(folder), []
    out = kept_reports.apart_from(folder)
    if not out or folder != kept_reports.place(out):
        return "", ""
    if kept_reports.another_trials(out):
        return "", f"the reports in `{folder}` are of another trial than the one that its trial file names now. Put trial.id and trial.product back as they were, and repeat this command"
    os.makedirs(out, exist_ok=True)
    lock = runner.acquire_lock(Path(out))
    try:
        # a run ends the worker of what is put back
        if others := [one for one in left_worker.own_of(left_worker.look(out, every=True))[1]
                      if kept_reports._record(f"{folder}/runs/{one['run']}/execute.process.json").get("token") == one["token"]]:
            return "", f"nothing was put back: {left_worker.leave(others)}"
        back, gone = kept_reports.Reports(out, said.append).put_back()
        for one in left_worker.own_of(left_worker.look(out))[0]:   # its launch record came after the last second name: with it the worker can be ended
            path = Path(out) / "runs" / one["run"] / f"{one['stage']}.process.json"
            if one["run"] in back and not os.path.lexists(path):
                with suppress(OSError, ValueError):
                    runner.write_record(path, read_json(one["path"]))
    finally:
        runner.release_lock(lock)
    if gone:
        return "\n".join([*said, "Not all is back."]), (f"{inputfiles.listing(sorted(gone, key=os.fsencode))} cannot be put back: something else stands in the place, the disk is full, "
                                                        f"or the trial was moved. ajx still has it in `{folder}`")
    return "\n".join([*said, f"All that ajx had is back in `{out}`, as it was then. If you took a secret out of it since, do it again."]), ""


@contextmanager
def cleans_up(out):
    """Around a command that can clean up in out. When all is said: a copy apart that owed a cleanup is not needed when that is confirmed in out now.
    No other command deletes a copy apart, whatever it looks at, and one that owes nothing stays."""
    from . import runner   # it imports this module
    owed = {kept_reports.token_of(copy) for _, copy in kept_reports.all_apart() if owes_in(os.path.dirname(os.path.dirname(copy)), os.path.basename(copy), Path(copy))}
    try:
        yield
    finally:
        for name, folder in attempts_of(out):
            if (token := kept_reports.token_of(folder)) in owed and not owes_in(out, name, folder) and not runner.made_elsewhere(folder, kept_reports._record(f"{folder}/state.json")):   # a copy that a person made says nothing of that
                kept_reports.drop_apart(token)


def trial_on_record(out):
    """Stands for the trial of an output folder whose trial file is gone, as far as not_back asks for it."""
    project = ""
    with suppress(OSError, ValueError, AttributeError, TypeError, KeyError, RecursionError):
        plan = read_json(Path(out) / "matrix-plan.json", {})
        if project := plan["task_inputs"].get("fixture_dir") or "":
            project = os.path.normpath(os.path.join(os.path.dirname(plan["trial_file"]), project))
            today = kept.moved(plan["output_dir"], os.path.realpath(out), project)
            project = today if os.path.isdir(today) else project   # renamed together
    return {"task": {"fixture_dir": project}, "trial": {"output_dir": str(out)}}


def _record(state):
    record = state.get("project_folder") if isinstance(state, dict) else None
    return record if isinstance(record, dict) else {}


def _looks_owed(project):
    """The first looks at this project of attempts that an ajx was killed in: [(the file, the output folder)]."""
    found = []
    for _, out in kept._outputs() if project else ():   # no starting files is not the current folder
        for path in kept.store_at(out).looks():
            with suppress(OSError, ValueError, RecursionError):
                was, state, project = read(path).folder, kept_reports._record(path.parent / "state.json"), os.path.realpath(project)
                if was == project:
                    found.append((path, out))
                elif kept.same_folder(state.get("project_folder"), project, path):
                    today = kept.moved(was, project, out)
                    there = Path(today) / "runs" / path.parent.name
                    if (token := kept_reports.token_of(there)) and token == state.get("run_token") and os.path.lexists(there / FILE):
                        found.append((there / FILE, today))   # the reports went along. Else orphans tells: a look at the copy here would make it newer than the reports that a person puts back
    return sorted(found)


def killed_elsewhere(trial, here):
    """The other output folders of this trial in which an ajx was killed: nobody may go back to them. Each by the path that it has now,
    when the project was renamed since."""
    from . import runner   # it imports this module
    found = []
    for store, of in kept._outputs() if trial else ():
        for place in (*sorted(glob.glob(f"{glob.escape(store)}/apart/*")), f"{store}/reports"):
            with suppress(OSError, ValueError, AttributeError, RecursionError):
                made = _trial_file(place)
                out = made and (of if made == str(trial) else moved_to(place, made, trial, of))
                if out and out != os.path.realpath(here) and out not in found and not runner.at_work(of) and not runner.at_work(out):
                    found.append(out)
    return found


def trial_place(spec):
    """The folder of the trial file, by its number on the disk: from there the output folder is found, whatever path it all has."""
    folder = os.path.realpath(os.path.dirname(spec["path"]))
    dev, ino = kept.number_of(folder)
    place = {"path": folder, "dev": dev, "ino": ino}
    return place | {"changed": _change_times(spec["path"], spec["task"].get("prompt_path"))}


def moved_to(place, was, now, path):
    """Where path lies now, when what stood at was stands at now, renamed together with the trial of the copies in place. "" when that is not so: then it is a
    copy, another folder, or nothing was renamed."""
    then, was, now = kept_reports._record(f"{place}/{PLACE}").get("trial"), os.path.realpath(was), os.path.realpath(now)
    trial = str(then.get("path") or "") if isinstance(then, dict) else ""
    today = kept.moved(was, now, trial)
    if not trial or today == trial or not kept.same_folder(then, today, f"{place}/{PLACE}"):   # a later look writes to the states, never to this file
        return ""
    return kept.moved(was, now, path)


def end_left_before(out):
    """Ends the workers that a killed ajx left for this very output folder when it had another path: those that ajx's copies name by their token, for another
    folder can have come to that path."""
    from . import left_worker   # it imports this module
    tokens = {}
    for copy, of in kept_reports.elsewhere(out):
        if (token := kept_reports._record(f"{copy}/execute.process.json").get("token")) and moved_to(os.path.dirname(os.path.dirname(copy)), of, out, of):
            tokens.setdefault(of, []).append(token)
    for of, mine in tokens.items():
        left_worker._end([one for one in left_worker.look(of, None) if one["token"] in mine], lambda line: None)


def _asks_elsewhere(out, asks=True):
    """Questions about attempts that were made in this folder under another path, or in the one that it is a copy of: ajx knows its copies by the path, and
    has one, or an owed cleanup, of an attempt that neither folder holds. It cannot take it over, for a copy (`cp -r`) whose original is away looks the same.
    left: what a killed ajx left at work there. asks: false for who works in another output folder and is only told."""
    from . import left_worker, runner   # they import this module
    plan, waits, said, plans, taken = kept_reports._record(f"{out}/matrix-plan.json"), {}, [], {}, set()
    made = kept_reports.run_tokens(plan)
    for copy, of in kept_reports.elsewhere(out):
        place, name, token = os.path.dirname(os.path.dirname(copy)), os.path.basename(copy), kept_reports.token_of(copy)
        apart, owed, then = os.path.basename(place) != "reports", owes_in(place, name, Path(copy)), kept_reports._record(f"{place}/{PLACE}")
        if not token or token not in made and (apart and not owed or not moved_to(place, of, out, of)):
            continue
        if token not in made and not (kept.same_folder(then, out, f"{place}/{PLACE}") and kept.holds_older(out, f"{place}/{PLACE}")) and os.path.lexists(f"{kept.store(out).at(name)}/state.json"):
            continue   # a whole folder was put there, and nothing in it would be paid again
        plan = plan or kept_reports._record(f"{place}/matrix-plan.json")   # it went with the folder
        (here, whole, own), (there, every, theirs) = _holds(out, copy), _holds(of, copy)
        if there == token and runner.at_work(of) or every and theirs and not runner._copy_of(then, of):
            continue   # an ajx works on it, or the first folder has it: that very folder, and none that `ajx put-back` or a clone made there since
        if here == token and (whole or not own or apart) or not owed and here not in ("", token) and not kept_reports.last_time(kept.store(out).at(name)) < kept_reports.last_time(copy):
            continue   # it is here, or was made anew; an older one was put there by git, or by a person
        # no `rm`: the first folder stands and can have it back, or with that look ajx still finds the person's own files
        plans[of] = kept_reports._record(f"{place}/matrix-plan.json")
        taken |= {of} if _others(place, of, out) else set()
        waits.setdefault(of, []).append((name, owed, "" if owed or not runner._copy_of(then, of) or os.path.exists(f"{copy}/{FILE}") else copy, os.path.isdir(of) and _stands(then, of, out, place), kept_reports._record(f"{copy}/execute.process.json").get("token")))
    listed = lambda found: inputfiles.listing(sorted({one[0] for one in found}, key=os.fsencode))  # noqa: E731
    for of, found in sorted(waits.items(), key=lambda one: os.fsencode(one[0])):
        now, trial, has, settle, folder = kept.Now(), str(plan.get("trial_file") or ""), "its reports", "Settle it there", os.path.realpath(out)
        if trial and plan.get("output_dir") and os.path.isfile(at := os.path.normpath(os.path.join(folder, os.path.relpath(trial, str(plan["output_dir"]))))):
            trial = at   # it moved along
        there = any(one[3] for one in found)
        left = left_worker.then(of, trial, [worker for *_, worker in found])
        if owes := [one for one in found if one[1]]:
            has += f", and the cleanup of {listed(owes)} is not confirmed"
        drop = sorted((f"`rm -r {shlex.quote(copy)}`" for _, _, copy, *_ in found if copy), key=os.fsencode)
        if drop and not left:
            has, settle = f"{has}. When you do not need them, this deletes them for good, and a run pays for new ones: {' and '.join(drop)}", "Settle the rest there" if owes else "Else settle it there"
        lacks, starts, anew = f"`{os.path.realpath(out)}` does not have all of it.", "", " To go on with it, set output_dir to that folder again."
        if asks:
            lacks, starts = "this folder does not have all of it, so nothing is started or handed out here.", ", and then ajx starts here again"
            anew = " If this folder is a copy, you can also set a new output_dir, where all attempts are paid again."
        now.lines = [f"made in `{of}`, and {lacks} ajx still has {has}. What ajx has lies in `{kept.store_at(of).dir}`. More than one folder was renamed or moved since, or its old place is gone, "
                     f"so ajx cannot name one move that brings all back.{anew} {left}".strip()]
        folder, was = _way_back(plans[of], of, out, trial)
        if of in taken:
            now.lines = [f"made in `{of}`, and {lacks} ajx still has {has}. What ajx has lies in `{kept.store_at(of).dir}`. {OTHERS_FIRST}{anew} {left}".strip()]
        elif folder:
            now.lines = [f"made in `{of}`, and {lacks} ajx still has {has}. "
                         f"{settle}: if `{was}` was renamed, moved or deleted since, first move `{folder}` to that path{_taken(was, ' (before that, what stands there now aside)')}. Then type `ajx status {shlex.quote(of)}`, do what it says of {listed(found)}, and move the folder here again.{anew} {left}".strip()]
        if there:
            now.lines = [f"made in `{of}`, and {lacks} That folder still stands, and ajx has the only copy of {has}. "
                         f"Type `ajx status {shlex.quote(of)}` and do what it says of {listed(found)}: `ajx put-back` brings the reports back there{starts}.{anew} {left}".strip()]
        said.append(_part(listed(found), "", now, [], False, False) | {"reports": True, "left": left, "trial": trial})
    return said


def held_there(spec, out, starts=True):
    """A line for each attempt of this trial that ajx holds from another place, when this folder can be the one that it was made in: its cleanup is owed, or
    (starts) a start here would pay for it a second time. It looks at all copies, whatever was renamed since, and asks nothing: where it is sure,
    _asks_elsewhere refuses."""
    from . import left_worker, runner   # they import this module
    if _asks_elsewhere(out):
        return []
    plan, mine, said = kept_reports._record(f"{out}/matrix-plan.json"), spec["trial"], []
    trial, project = str(spec.get("path") or plan.get("trial_file") or ""), spec["task"].get("fixture_dir") or ""
    told = [(line(part), "left" in part) for part in _owed_elsewhere(spec)]
    apart = [(copy, os.path.realpath(out)) for copy in glob.glob(f"{glob.escape(kept.store(out).dir)}/apart/*/runs/*")]   # another trial worked here in between
    for copy, of in sorted(kept_reports.elsewhere(out) + apart):
        name, place, folder = os.path.basename(copy), os.path.dirname(os.path.dirname(copy)), kept.store(out).at(os.path.basename(copy))
        here, there, made = kept_reports._record(f"{folder}/state.json"), kept_reports._record(f"{place}/{PLACE}"), kept_reports._record(f"{place}/matrix-plan.json")
        token, owed, file = kept_reports.token_of(copy), owes_in(place, name, Path(copy)), str(made.get("trial_file") or "")
        apart, same = os.path.basename(place) != "reports", there.get("trial") if isinstance(there.get("trial"), dict) else {}
        very = {"dev": kept.number_of(os.path.dirname(trial))[0], "ino": same.get("ino")}   # a disk can get another number
        pays = starts and (not apart or kept.same_folder(very, os.path.dirname(trial), f"{place}/{PLACE}")) and _worker_status(kept_reports._record(f"{copy}/state.json")) and _same_task(made, spec) and _worker_status(here) not in runner.TERMINAL and specmod.in_plan(Path(out), spec if "cells" in spec else None, name)
        sure = apart and pays   # this is the very folder of its trial, whoever works at the old path now
        if not token or token == here.get("run_token") or not pays and (not owed or of == os.path.realpath(out)) or not sure and os.path.realpath(of) != os.path.realpath(out) and runner.at_work(of) or any((f"{name} in " in text or f"{name}," in text) and of in text and (asked or not pays) for text, asked in told):
            continue   # the cleanup alone is told, or also that ajx has the reports
        if (made.get("trial_id"), made.get("product")) != (mine.get("id") or plan.get("trial_id"), mine.get("product") or plan.get("product")):
            continue
        other = os.path.basename(file) != os.path.basename(trial) and _beside(f"{os.path.dirname(trial)}/{os.path.basename(file)}", made, sure)
        if not sure and _stands(there, of, out, place) and not (pays and trial == file) or trial != file and (_stands(same, os.path.dirname(file), os.path.dirname(trial), place) or other) or kept_reports.token_of(kept.store(kept.moved(file, trial, of)).at(name)) == token:
            continue   # the folder or the trial that it is of stands, or holds it
        written = f"{place}/{PLACE}"
        if not (sure or kept.same_folder(same, os.path.dirname(trial), written) or kept.same_folder(there, out, written) or project and kept.same_folder(kept_reports._record(f"{copy}/state.json").get("project_folder"), project, written)
                or same.get("dev") != kept.number_of(os.path.dirname(trial))[0] and {*_change_times(trial, spec["task"].get("prompt_path"))} & {at for at in (same.get("changed") if isinstance(same.get("changed"), list) else ()) if isinstance(at, str)} or owed and plan.get("output_dir") == of and not os.path.lexists(of)):
            continue
        when, what, way, comes = "", "its cleanup is not confirmed", "Else there is nothing to do here.", owed or not apart   # no command brings back what was set apart
        if os.path.exists(f"{folder}/state.json"):
            when = "later " if kept_reports.last_time(folder) < kept_reports.last_time(copy) else "earlier "
        if pays:
            what = "ajx still has its reports: a start here pays for it a second time" + (f", and {what}" if owed else "")
        if os.path.exists(f"{copy}/{FILE}") and (files := sorted(glob.glob(f"{glob.escape(os.path.dirname(place))}/all-*/f"))):
            way += f" ajx was stopped before it looked at your project again. Your files as they were before that attempt lie in `{'`, `'.join(files)}`."
        folder, was = _way_back(made, of, out, trial)
        if comes and _others(place, of, out):
            way = f"{OTHERS_FIRST} {way}"
        elif comes and folder and (trial != file or kept.same_folder(there, out, written)):
            if (now := kept.moved(file, trial, of)) not in (of, os.path.realpath(out)):
                way = f"To go on with it, set output_dir to `{now}` again. {way}"
            aside = _taken(was, f"move what stands at `{was}` now aside, then ")
            way = (f"If this folder is the one that stood there, let no ajx work here, {aside}move `{folder}` back to `{was}`, type `ajx status {shlex.quote(of)}`, "
                   f"do what it says of {name}, and move the folder here again. {way}")
        elif comes and trial == file and of != os.path.realpath(out) and os.path.isdir(os.path.dirname(of)):
            way = f"To go on with it, type `ajx status {shlex.quote(of)}`, do what it says of {name}, and set output_dir to that folder again. {way}"
        else:
            way = f"If this folder is not the one that stood there, there{way.removeprefix('Else there')}"
        worker = kept_reports._record(f"{copy}/execute.process.json").get("token")
        left = left_worker.then(of, trial, [worker], only=True)
        said.append(f"{name} was made {when}in `{of}`, and {what}. What ajx has of it lies in `{copy}`. {way} {left}".strip())
    return said


def held_elsewhere(spec):
    """All that a start would say of what ajx holds from another place, for who only looks."""
    return [line(part) for part in _owed_elsewhere(spec)] + held_there(spec, spec["trial"]["output_dir"])


def _beside(first, made, strict):
    """The first trial file stands there. strict: it is that trial still."""
    if not strict:
        return os.path.exists(first)
    with suppress(specmod.SpecError, OSError, ValueError):
        return specmod.load(first, cleanup_only=True)["trial"].get("id") == made.get("trial_id")
    return False


def _worker_status(state):
    """None also for a damaged record: one of another project stops no command."""
    with suppress(KeyError, TypeError, AttributeError):
        return state["stages"]["execute"].get("status")


def _same_task(made, spec):
    """The same prompt and settings, so a new attempt would be that one a second time."""
    from . import runner   # it imports this module
    prompt = spec["task"].get("prompt_sha256")
    try:
        return (not prompt or made.get("task_prompt_sha256") == prompt) and ("cells" not in spec or not runner.contract_changes(made.get("cells_contract") or {}, runner.cells_contract(spec)))
    except (AttributeError, TypeError):   # a damaged record, maybe of another project, stops no command
        return False


def _younger(path, written):
    """The folder was made after that file. Where the disk tells no time of birth, this is not known, and the number alone counts."""
    with suppress(OSError):
        return (kept._born(path) or 0) > os.stat(written).st_mtime_ns
    return False


def _stands(folder, path, mine, place):
    """At that path is still the very folder that a record in place names, not another one that got its number, no link to one, and not mine under a second path."""
    number = kept.number_of(path)
    return bool(number[1]) and number != kept.number_of(mine) and os.path.realpath(path) == path and (folder.get("ino") is None or folder["ino"] == number[1] and not _younger(path, f"{place}/{PLACE}"))


OTHERS_FIRST = "Another folder stands at that path now, and ajx still has attempts of that one. When those are settled there, this line says how to bring this one back."


def _others(place, of, mine):
    """What ajx has for that path is by now of another trial's folder, which stands there. So each command for that path is about the attempts of that one. The
    output folder does not tell: it can be deleted, and then its number on the disk goes to a new one."""
    now = f"{kept.store_at(of).dir}/reports"
    stands, first = (trial if isinstance(trial := kept_reports._record(f"{at}/{PLACE}").get("trial"), dict) else {} for at in (now, place))
    return now != place and bool(glob.glob(f"{glob.escape(now)}/runs/*")) and stands.get("ino") != first.get("ino") and _stands(stands, str(stands.get("path") or ""), mine, now)


def _change_times(*files):
    """Those of the trial file and its prompt. A move to another disk keeps them, and so does `cp -a`: they count only on another disk than then. One of whole
    seconds can come from an archive of a commit, that many folders are made from."""
    times = []
    for file in files:
        with suppress(OSError, TypeError):
            times += [str(at)] if (at := os.stat(file).st_mtime_ns) % 10**9 else []
    return times


def _way_back(plan, of, out, trial):
    """(The folder to move, its path then), when that one move brings the output folder, the trial file and the starting files back to where they were when this
    plan was made. ("", "") when no single move does."""
    then, inputs = str(plan.get("trial_file") or ""), plan.get("task_inputs")
    files = str(inputs.get("fixture_dir") or "") if isinstance(inputs, dict) else ""
    folder, was = os.path.realpath(out), of
    if (now := kept.moved(then, trial, of)) != of:   # it went along with the trial, whatever the trial names now
        folder = now
    while then and os.path.isfile(trial):
        def back(path):
            path = os.path.normpath(path)
            return was + path[len(folder):] if f"{path}/".startswith(f"{folder}/") else path   # noqa: B023 - called in this turn only
        apart = not f"{folder}/".startswith(f"{was}/") and not f"{was}/".startswith(f"{folder}/")
        above = os.path.dirname(was)   # behind a link the old path is this very folder
        if os.path.lexists(folder) and os.path.isdir(above) and os.path.realpath(above) == above and apart and back(trial) == then and (not files or back(f"{os.path.dirname(trial)}/{files}") == os.path.normpath(f"{os.path.dirname(then)}/{files}")):
            return folder, was
        if os.path.basename(folder) != os.path.basename(was) or "/" in (folder, was):
            break
        folder, was = os.path.dirname(folder), os.path.dirname(was)
    return "", ""


def _taken(path, words):
    """The words for when something stands at the path that a folder is to go back to: `mv` would put it INTO that."""
    return words if os.path.lexists(path) else ""


def left_elsewhere(out, named, ended):
    """What a killed ajx left at work for this folder under another path, "" for nothing. named: as spec.output_name says. At this path another trial's folder can
    stand now, and nobody here is told how to end its worker: when nothing was ended, for it can be of this trial under another name, only that it runs."""
    mine = named.partition("\0")[2]
    left = []
    for part in _asks_elsewhere(out):
        before, cut, _ = part["left"].partition(" End it with: ")
        if not part["trial"] or os.path.realpath(part["trial"]) == mine:
            left.append(part["left"])
        elif not ended:
            left.append(before + (" It can be the worker of another folder, so look whose it is before you end it." if cut else ""))
    return "\n".join(left).strip()


def _holds(out, copy):
    """(The token of the attempt in out that has the name of this copy, whether that is the copied one with all its files, whether it was made there.)"""
    from . import runner   # it imports this module
    folder = kept.store(out).at(os.path.basename(copy))
    token = kept_reports.token_of(folder)
    return token, bool(token) and token == kept_reports.token_of(copy) and not kept_reports.miss(copy, folder), not runner.made_elsewhere(folder, kept_reports._record(f"{folder}/state.json"))


def settles(out):
    """Drops the copies for other paths of attempts that this folder holds: it was renamed, and goes on with them."""
    for copy, _ in kept_reports.elsewhere(out):
        if os.path.basename(os.path.dirname(os.path.dirname(copy))) == "reports" and all(_holds(out, copy)[1:]):
            kept_reports.settle(copy)


def attempts_of(out):
    """The attempts in out: [(name, folder)]."""
    return [(path.name, state_folder(out, path.name)) for path in sorted(Path(out).glob("runs/*")) if path.is_dir()]


def cleanup_left_in(out, folder, state):
    """leftover.left_cleanup for one of them."""
    from . import leftover   # it imports this module
    return leftover.left_cleanup(state, folder)


def owes(out, name):
    """The cleanup of this attempt in out is not confirmed. A run asks it at its end too, also when it was refused or stopped: then it is no
    longer to come."""
    return owes_in(out, name, state_folder(out, name))


def owes_in(out, name, folder):
    from . import leftover, runner   # they import this module
    if cleanup_owed("", out, name, folder):
        return True
    with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
        state = read_json(folder / "state.json", {})
        return not runner.copied_attempt(folder, state) and bool(leftover.not_cleaned(folder, state))
    return False


def cleanup_owed(trial, out, name, folder):
    """What the cleanup of an attempt owes, with the command; "" for nothing."""
    with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
        why, again = cleanup_left_in(out, folder, read_json(folder / "state.json", {}))
        if why:
            why += f". This goes on with it: `{again}`" if again else ""
            text = specmod.name_output({"trial": {"output_dir": out}, "_own_output_dir": "?"}, why).replace("<trial>", shlex.quote(trial))
            return f"its cleanup is not confirmed: {text}."
    return ""


def _in_console(owed):
    """For a part that names this owed cleanup, when nothing else in the console does."""
    return {"note": "", "kept": owed, "things": [owed], "owed": True, "reports": True}


def renamed_from(out):
    """The path at which the attempts in out were made, when the folder got another one since; "" when not."""
    was = str(kept_reports._record(f"{out}/matrix-plan.json").get("output_dir") or "")
    return was if was and os.path.realpath(was) != os.path.realpath(out) and not kept_reports.apart_from(out) else ""


def _owed_after_rename(trial, out, name, folder, was):
    """What the cleanup of an attempt owes that was made at was. No command works in out before the folder is back."""
    why, again = cleanup_left_in(out, folder, read_json(folder / "state.json", {}))
    today, old = _way_back(kept_reports._record(f"{out}/matrix-plan.json"), was, out, trial)
    owed = f"its cleanup is not confirmed: {why}. It was made in `{was}`, and ajx cannot name one move that brings all back. Its reports lie in `{folder}`."
    if today:
        aside = _taken(old, f"Move what stands at `{old}` now aside. ")
        owed = (f"its cleanup is not confirmed: {why}. It was made in `{was}`. {aside}Move `{today}` back to `{old}`, "
                f"type `{again or f'ajx status {shlex.quote(was)}'}`, and give the folder its new name again.")
    return specmod.name_output({"trial": {"output_dir": was}, "_own_output_dir": "?"}, owed).replace("<trial>", shlex.quote(kept.moved(os.path.realpath(out), was, trial)))


def _owed_elsewhere(spec):
    """Parts of not_back for the cleanups that they owe."""
    trial, said = str(spec.get("path") or ""), []
    for out in killed_elsewhere(trial, spec["trial"]["output_dir"]):
        was, store, here = renamed_from(out), kept_reports.place(out), os.path.dirname(trial)
        then = kept_reports._record(f"{kept.store_at(out).dir}/reports/{PLACE}").get("trial")
        if isinstance(then, dict) and then.get("path") == here and kept.is_another(then.get("ino"), here):   # no command of this trial reaches into the attempt of that one
            found = [(name, str(out)) for name, _ in attempts_of(out)] + [(name, store) for name in kept_reports.left(out)] + [(os.path.basename(copy), os.path.dirname(os.path.dirname(copy))) for copy in kept_reports.apart_of(out)]
            for name, base in found:
                if cleanup_owed(trial, base, name, state_folder(out, name) if base == str(out) else Path(base) / "runs" / name):
                    owed = (f"its cleanup is not confirmed, and another folder than this one stood at `{here}` then. If that one was renamed, `ajx status` of its trial says how to go on. "
                            f"If it is gone, what ajx has of the attempt lies in `{base}`.")
                    said.append(_part(_earlier([f"{name} in {out}"]), owed, kept.Now(), [], False, True))
            continue
        for name, folder in attempts_of(out):
            if owed := cleanup_owed(trial, out, name, folder):
                owed = _owed_after_rename(trial, out, name, folder, was) if was else owed
                said.append(_part(_earlier([f"{name} in {out}"]), owed, kept.Now(), [], False, True) | (_in_console(owed) if was else {}))
        # those in question there
        said += [_part(_earlier([f"{name} in {out}"]), "", kept.Now(), [], False, True) | _in_console(owed) for name in kept_reports.left(out) if (owed := cleanup_owed(trial, store, name, Path(store) / "runs" / name))]
        said += [part | {"who": _earlier([f"{part['who']} in {out}"]), "owed": True, "earlier": True} for part in _asks_elsewhere(out, False)]
        said += [part for part in apart_parts(out) if part["owed"]]
    return said


def _earlier(names):
    many = len(names) > 1
    return f"{'Earlier attempts' if many else 'An earlier attempt'} on this project, {_plain(inputfiles.listing(names))}"


def _part(who, text, now, files, unseen, earlier):
    return {"who": who, "note": text, "kept": " ".join(now.lines), "things": now.lines, "command": now.command, "end": now.end(),
            "files": files, "unseen": unseen, "earlier": earlier}


def _parts_of(attempts, asked):
    """(The parts for these attempts, the places that they tell of.)"""
    who, places = {}, set()
    for name, state, live in attempts:
        record = state.get("project_folder")
        if live and isinstance(record, dict) and record.get("not_looked") == STOPPED:
            record = {**record, "not_looked": None}
        if (text := note(record)) or kept.words([record], asked):
            who.setdefault(text, []).append((name, record))
    said = []

    def part(text, same):
        records = [record for _, record in same]
        unseen = any(record.get("not_looked") == STOPPED for record in records)
        now = kept.now_of(records, asked)
        places.update(now.told)
        return _part(inputfiles.listing([name for name, _ in same]), text, now, [name for record in records for name in record.get("files") or []], unseen, False)

    changed = [(name, state["project_folder"]) for name, state, _ in attempts if ((state.get("project_folder") or {}).get("count") or 0) > 0]
    # of those with other words, how many took what is not back
    left = sum(text.startswith("Your project") and bool(kept.words([record for _, record in same], asked)) for text, same in who.items()) if len(who) > 1 else 0
    # said once: a watcher writes other files each time, and of what is not back the steps are one set. Each attempt's own list is on its record.
    if len(who) > 2 and len(changed) > 2 or left > 1:
        files = joined(record["files"] for _, record in changed)
        count = len(files) + sum(record["count"] - len(record["files"]) for _, record in changed)   # more than are kept by name
        said.append(part(note({"count": count, "files": files}, True), changed))
        who = {text: same for text, same in who.items() if not text.startswith("Your project") or "ajx could not see" in text}
    said += [part(note(same[0][1], True) if len(same) > 1 else text, same) for text, same in who.items()]
    return said, places


def looks_again(spec, out, log):
    """Takes the second look of attempts on this project that an ajx was killed before, in every output folder. Their own stages
    would do it, but may be over, or be refused because of the very change, or nobody goes back to them. The caller holds the
    lock of out."""
    from . import abandoned, runner   # it imports this module
    owed, made_in = dict(_looks_owed(spec["task"].get("fixture_dir") or "")), {}
    for path in Path(out).glob(f"runs/*/{FILE}"):   # of a folder that was renamed since
        state = kept_reports._record(path.parent / "state.json")
        made, copied = runner._locate(path.parent, state, spec)
        if (made := runner.was_in(path.parent, state, made)) and not copied:   # once for each attempt
            owed = {one: of for one, of in owed.items() if not state.get("run_token") or kept_reports.token_of(one.parent) != state["run_token"]}
            owed[path], made_in[path] = os.path.realpath(out), made
    for path, of in sorted(owed.items()):
        folder, of, lock = path.parent, Path(of), None
        if path not in made_in and path.is_relative_to(of):
            state = kept_reports._record(folder / "state.json")
            made_in[path] = runner.was_in(folder, state, runner._locate(folder, state, spec)[0])
        stored = not path.is_relative_to(of)   # the reports are gone, and the look is made with what ajx has of them
        try:
            if stored and not of.is_dir():
                if runner.at_work(of):   # the lock itself would make the folder again
                    continue
            elif str(of) not in (os.path.realpath(out), kept_reports.apart_from(out)):   # of a copy: run_matrix has both
                lock = runner.acquire_lock(of)
            state = json.loads((folder / "state.json").read_text())
            place = {"place": state.pop("place")} if stored and "place" in state else {}   # it is no copy that a person made
            record = state["project_folder"]
            if (stored or str(of) != os.path.realpath(out)) and kept.is_another(record.get("ino"), spec["task"]["fixture_dir"]):
                continue   # that attempt began in another folder: what it lost is not lost here
            if abandoned.may_run(abandoned.look(folder, state)) or runner.left_running(state, folder) or runner.copied_attempt(folder, state) or not stored and folder.name in kept_reports.left(of):
                continue   # its worker may be at work, or a person is still to say whose reports these are
            state.update(place)
            if record.get("not_looked") == STOPPED:
                record["paused"] = True
            run = SimpleNamespace(spec={**spec, "trial": {**spec["trial"], "output_dir": str(of)}}, run_id=folder.name, out_dir=of, run_dir=folder, state=state, made_in=made_in.get(path, ""), copied=stored, looks=True,
                                  log=log, save=lambda path=folder / "state.json", state=state: runner.write_record(path, state))
            held = kept_reports.Reports(of, lambda text: None)
            if not stored and held.still_has(folder.name, "state.json") and not kept_reports.other_reports(str(folder), f"{held.kept.dir}/reports/runs/{folder.name}"):   # else the state from before this look could come back; that of a folder that had this path before has no second copy
                run.save = lambda path=folder / "state.json", state=state, held=held, name=folder.name: (runner.write_record(path, state), held.keep_output(name, True))
            watch = Watch(run)
            watch.open = True
            watch.closes(False)
            kept.store(of).finish()   # the copy of all has done its work, unless another one still has to look
        except (OSError, ValueError, KeyError, TypeError, AttributeError, runner.LockedError):
            continue   # an ajx is at work there, or its record is damaged
        finally:
            if lock:
                runner.release_lock(lock)
    for path in Path(out).glob("runs/*/state.json"):
        with suppress(OSError, ValueError, AttributeError, TypeError, RecursionError):
            state = read_json(path, {})
            record = _record(state)
            if record.get("not_looked") == STOPPED and not (path.parent / FILE).exists():
                record["not_looked"] = "it was stopped before it looked again, and what it had written down of the folder is gone"
                runner.write_record(path, state)


def project_gone(trial):
    """A trial does not load without the folder of its starting files. When a command of an attempt took that folder, this
    says what ajx has of it; "" for nothing."""
    from . import runner
    try:
        spec = specmod.load(trial, cleanup_only=True)
        if not (project := spec["task"].get("fixture_dir")) or os.path.exists(project):
            return ""
        with suppress(OSError, runner.LockedError):
            lock = runner.acquire_lock(Path(spec["trial"]["output_dir"]))
            try:
                looks_again(spec, spec["trial"]["output_dir"], lambda text: None)
            finally:
                runner.release_lock(lock)
        return " ".join(lines(spec, []))
    except (OSError, ValueError, KeyError, specmod.SpecError):
        return ""


def stopped_says(spec, runs, log):
    """The summary that would tell what changed does not come."""
    from . import runner   # it imports this module
    said = lines(spec, ((run.run_id, run.state, False) for run in runs))
    said += [line(one) for one in _asks(spec["trial"]["output_dir"])] if runner.at_work(spec["trial"]["output_dir"]) else []
    for text in said:
        log(text)
    if said:
        gone = "" if os.path.exists(spec["path"]) else f" {spec['path']} is gone too: `ajx run` goes on only when it is back."
        log(f"`ajx status {shlex.quote(str(spec['trial']['output_dir']))}` says this again.{gone}")


def commits_gone(before, found):
    """The repositories that miss a commit which a branch, a tag or the stash named before. A branch that a person deletes
    keeps its commits until git cleans up."""
    gone, all_files = [], {name: state for part in before.repos.values() for name, state in part.items()}
    for repo in sorted(kept.git_repos(all_files), key=os.fsencode):
        place, files = f"{found.folder}/{repo}", [name for name, state in all_files.items() if name.startswith(repo + "/") and state[0] != "d"]
        if all(os.path.lexists(f"{found.folder}/{name}") for name in files) or not kept.is_repo(place):
            continue   # nothing is gone, or it is told as a whole
        refs = [before.copies.get((name, all_files[name]), f"{found.folder}/{name}") for name in files if kept.REFS.match(name[len(repo):])]
        if kept.lacks_commits(place, [path for path in refs if os.path.isfile(path)]):
            gone.append(repo)
    return gone


class Watch:
    """The two looks of one attempt; run is a runner.Run."""

    def __init__(self, run):
        self.run, self.open, self.path, self.kept, self.before = run, False, run.run_dir / FILE, kept.store(run.out_dir), None

    def opens(self, mark):
        """The first look; mark is what begins the stage meanwhile. Nothing that goes wrong here stops an attempt: it is said."""
        state = self.run.state
        if self.open or not self.run.spec["task"].get("fixture_dir"):
            return mark()
        was, why, stopped = state.get("project_folder"), "", self.path.exists()
        older = not was and not stopped and bool(state.get("paths")) and any(self.run.status(stage) for stage in COMMAND_STAGES)
        mark()   # the state is on disk before any other file
        if stopped:   # an ajx that was: what changed until now is told apart, and the look is taken anew, with what the person did since
            was = state.setdefault("project_folder", was or {"since": now(), "count": 0, "files": [], "not_looked": STOPPED})
            if was.get("not_looked") == STOPPED:
                was["paused"] = True
            self.kept.open.add(self.run.run_id)
            self.before, self.open = None, True
            self.closes(bool(self.run.left_running()))
            if self.path.exists():   # its worker still runs
                self.open = True
                return
        try:
            self.before = look(self.run.spec, True)
            self.kept.keep(self.before, self.run.log, self.run.run_id)
            save(self.before, self.path)
        except (OSError, ValueError, RecursionError) as exc:
            why = known_values.message(exc)
        except BaseException:
            self.kept.open.discard(self.run.run_id)
            raise
        self.open = True   # a stop until here came before any command
        record = {"since": now(), "count": 0, "files": [], "not_looked": why or STOPPED} | ({} if why else {"dev": self.before.dev, "ino": self.before.ino, "store": self.kept.dir})
        if was:   # an earlier command of the person ran a part of this attempt
            record["earlier"] = {key: was.get(key) for key in ("count", "files", "not_looked", "paused")} | {key: was[key] for key in ("kept", "no_copy", "stays") if key in was}
            record.update({key: was[key] for key in ("since", "count", "files", "kept", "no_copy", "stays") if key in was})
        elif older:
            record["earlier"] = {"not_looked": "an older ajx ran a part of it"}
        state["project_folder"] = record
        self.run.save()

    def _was(self):
        """(Where the project of an attempt lay when it was made, the store of its output folder then): since then a folder was renamed. None when none was.
        In ajx's copy of the reports it is the store that this copy lies in, and no place."""
        from . import runner   # it imports this module
        if of := kept_reports.apart_from(self.run.out_dir):
            return "", kept.store(of)
        made = runner.was_in(self.run.run_dir, self.run.state, getattr(self.run, "made_in", ""))
        if not made or self.run.copied:
            return "", None
        project = os.path.realpath(self.run.spec["task"]["fixture_dir"])
        was, folder = kept.apart_at(made, os.path.realpath(self.run.run_dir))
        if project == folder or project.startswith(f"{folder}/"):
            project = was + project[len(folder):]
        return project, kept.store_at(os.path.dirname(os.path.dirname(made)))

    def closes(self, left):
        """The second look. left: something that the worker started still runs."""
        record, before = self.run.state.get("project_folder"), self.before
        if not self.open or not record:
            return
        if not before and not self.path.exists():   # the first look failed, and the record says why
            self.open = False
            return
        files, quiet, why, copies, no_copy, stays, former, own, made, aside = [], 0, "", "", [], "", None, self.kept, "", []
        try:
            fresh, before = before, before or read(self.path)
            before.dev, before.ino = before.dev or record.get("dev") or "", before.ino or record.get("ino") or ""
            was, there = self._was()
            today = os.path.realpath(self.run.spec["task"]["fixture_dir"])
            if there and before.folder in (was, today) and not fresh:   # the copies lie in the store of the old path
                before.folder, self.kept, former = today, there, there
            if getattr(self.run, "looks", False) and before.folder != today and kept.same_folder(record, today, self.path):
                before.folder = today   # that very project has another path now
            if os.path.realpath(before.folder) != before.folder or not os.path.isdir(before.folder):   # a link is in its place, or nothing
                why, found = f"{before.folder} is not there", Look(before.folder, now(), {})
            elif before.folder != os.path.realpath(self.run.spec["task"]["fixture_dir"]):
                raise ValueError(f"the first look was at {before.folder}")
            else:
                found = look(self.run.spec)
            files, quiet, unread = since(before, found)
            if unread:
                why = f"ajx may not read {inputfiles.listing([_plain(name) for name in unread])}"
                stays = "" if set(unread) <= set(before.missing) else why
            try:
                copies, no_copy = self.kept.lost(before, found, self.run.run_id)
            except OSError as exc:   # the disk is full, for one
                stays = exc.strerror or str(exc)
            aside, no_copy = self.kept.set_aside(self.run.run_id, before.folder, no_copy)
            if no_copy and record.get("store") != self.kept.dir:   # of a copied folder, or with another HOME
                made = record.get("store")
            files = sorted({*files, *(f"{_plain(name)} ({what})" for name, what in found.beside.items())}, key=os.fsencode)
            if found.lacks:
                stays = f"Commits, or files in them, are gone from {inputfiles.listing([_plain(name) for name in found.lacks])}"
        except (OSError, ValueError, RecursionError) as exc:
            why = stays = known_values.message(exc)
        stays = stays and not left and self.kept.hold() and {"why": stays, "in": self.kept.dir}
        if left:
            why = "something that its worker started still runs, so ajx looks again when it goes on with this attempt"
        earlier = record.get("earlier") or {}
        had = earlier.get("files") or []
        files = merged(had, files)
        count = len(files) + max(0, (earlier.get("count") or 0) - len(had))   # more than it kept the names of
        files = files[:MAX_NAMES]
        why = why or earlier.get("not_looked") or ""
        was, all_kept = earlier.get("no_copy") or {}, [*(earlier.get("kept") or []), *([copies] if copies else [])]
        all_kept += [folder for folder in aside if folder not in all_kept]
        names = list(dict.fromkeys([*(was.get("files") or []), *(_plain(name) for name in no_copy)]))
        more = max(0, (was.get("count") or 0) - len(was.get("files") or []))
        old = [folder for folder in record.pop("kept", []) if folder not in all_kept]   # of a look that was not the last one
        if stays and not copies:   # and that came to its end
            all_kept, old = all_kept + old, []
        paused = bool(record.get("paused") or earlier.get("paused"))
        record.update(count=count, files=files, quiet=quiet, until=now())
        for key, value in (("paused", paused), ("not_looked", why), ("kept", all_kept), ("stays", stays or earlier.get("stays")),
                           ("no_copy", names and {"count": len(names) + more, "files": names[:MAX_NAMES]} | ({"in": made} if (made := made or was.get("in")) else {}))):
            record.pop(key, None)
            if value:
                record[key] = value
        if not left:
            record.pop("earlier", None)
            record.pop("store", None)
        try:
            self.run.save()   # on record first
            for folder in old:
                self.kept.drop_run(folder)
            if not left:
                self.kept.closes(self.run.run_id)
                self.path.unlink(missing_ok=True)
                if former:
                    if kept_reports.token_of(f"{own.dir}/reports/runs/{self.run.run_id}") in ("", self.run.state.get("run_token")):   # else that look is of another folder, which had this path before, and its copies would go
                        own.closes(self.run.run_id)
                    if not os.path.exists((copy := f"{former.dir}/reports/runs/{self.run.run_id}") + "/state.json"):   # kept_reports.settle left it for this look
                        kept_reports.drop_copy(copy)
                    former.finish()
            elif before and not self.path.exists():
                save(before, self.path)   # a command of the trial removed it
        except OSError:
            pass   # a run saves its state once more at its end
        self.kept = own
        self.open = False   # not before: a stop that came meanwhile looks again
