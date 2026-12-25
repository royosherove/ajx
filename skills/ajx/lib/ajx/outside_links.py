"""Links of the starting files that lead out of the project (Go: internal/spec/outsidelinks.go).

The workspace has a copy at the place of each such link. Two links to one place are two copies there: what is changed
through one is not seen through the other. ajx says so before a worker starts, and at the checks when the copies differ.
"""
import os
import re
import stat
import subprocess
import time

from . import spec as specmod
from .owncopy import is_venv
from .spec import _inside
from .waysback import PAST_FILES

_PROGRAMS = ("bin", "Scripts", "include")   # of a Python environment: links to its Python
_CACHES = re.compile(r"(?:^|/)(?:\.vite|\.parcel-cache|\.coverage)\Z")   # more than PAST_FILES
_PYTHON = re.compile(r"(?:^|/)(?:bin|Scripts)/python[0-9.]*\Z")
_IN_GIT = re.compile(r"120000 (?:blob )?([0-9a-f]+)[^\t]*\t(.+)\Z", re.S)   # of ls-files and ls-tree
_NAMED = 3   # so many are named, the rest is counted
_BRANCHES = 200   # the newest, of the local ones and of the remote ones: under 1 s where each has 300 files of its own


class _LinksOut:
    """found: (name, path, real), each has a copy of a place outside. repos: (name, path) of the folders
    with a repository that the workspace has a copy of."""
    def __init__(self, spec):
        self.found, self.repos, self.open = [], [], set()
        if fixture := spec["task"].get("fixture_dir"):
            self.fixture, self.leave_out = os.path.realpath(fixture), specmod.fixture_leaves_out(spec)
            self.look(self.fixture, "", "")

    def look(self, folder, rel, linked):
        """Walks folder as the copy does. linked: the folder outside that a link on the way here leads to."""
        real = os.path.realpath(folder)
        if real in self.open:
            return
        self.open.add(real)
        env = is_venv(folder)
        for entry in _entries(folder):   # the copy reports what it cannot read
            name = os.path.join(rel, entry)
            path = os.path.join(folder, entry)
            if entry == ".git" and not self.leave_out(folder, [entry]):
                self.repos.append((rel, folder))
            if entry == ".git" or env and entry in _PROGRAMS or self.leave_out(folder, [entry]):
                continue
            if not os.path.islink(path):
                if os.path.isdir(path):
                    self.look(path, name, linked)
                continue
            if not os.path.isdir(path) and not os.path.isfile(path):
                continue
            to, step = os.path.realpath(path), os.readlink(path)
            if self.stays(path, to, os.path.normpath(os.path.join(real, step)), linked):
                continue
            self.found.append((name, path, to))
            if os.path.isdir(path):
                self.look(path, name, to)
        self.open.discard(real)

    def stays(self, path, to, step, linked):
        """The workspace has a link there too (owncopy), by which it reaches a copy that has another place."""
        within = lambda place: _inside(place, self.fixture) or bool(linked) and _inside(place, linked)  # noqa: E731
        near = os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step))
        return within(to) or not is_venv(path) and any(within(p) and os.path.exists(p) and os.path.samefile(p, path) for p in (near, step))

    def together(self):
        """The links that lead to one place, or into it, the outermost first."""
        groups = {}
        for link in sorted(self.found, key=lambda link: (len(os.fsencode(link[2])), os.fsencode(link[0]))):
            at = link[2]
            while at not in groups and at != os.path.dirname(at):
                at = os.path.dirname(at)
            groups.setdefault(at if at in groups else link[2], []).append(link)
        return sorted((g for g in groups.values() if len(g) > 1), key=lambda g: os.fsencode(g[0][0]))


def _entries(folder):
    try:
        return sorted(os.listdir(folder), key=os.fsencode)
    except OSError:
        return []


def _same_as(first, link):
    """Where the first link of a group has what link leads to."""
    return os.path.normpath(os.path.join(first[0], os.path.relpath(link[2], first[2])))


def _first_of(items):
    return items[:_NAMED] + ([f"{len(items) - _NAMED} more"] if len(items) > _NAMED else [])


def warnings(spec):
    """For validate, doctor and a run before its worker starts."""
    links, shared, tracked = _LinksOut(spec), [], []
    for first, *others in links.together():
        group = [first, *others]
        # A link to a Python environment is a copy in any case, and a program can need what lies beside it.
        cure = "" if any(is_venv(path) or os.path.isfile(path) and os.stat(path).st_mode & 0o111 for _, path, _ in group) else " To have one, put that place in the project and let the links lead to it there."
        shared.append(f"starting files: links lead to one place outside your project ({first[2]}): {', '.join(_first_of([link[0] for link in group]))}. "
                      f"Each gets its own copy in the workspace: what is changed through one is not seen through the other.{cure}")
    for rel, top in links.repos:
        told = set()
        for name, text, branch in _full_links_in_git(top):
            if name in told or not (os.path.isdir(text) or os.path.isfile(text)) or not os.access(text, os.W_OK):
                continue   # not W_OK: the worker cannot change it either
            path = os.path.join(top, name)
            env, programs = os.path.split(os.path.dirname(path))
            if programs in _PROGRAMS and is_venv(env) or branch and _PYTHON.search(name):
                continue
            told.add(name)
            when = "In the workspace it leads to a copy, but after `git reset --hard` or `git checkout .` in it"
            if branch:
                when = f"It is on the branch {branch}: after `git checkout` or `git merge` of that branch in the workspace"
            elif not os.path.islink(path) or os.readlink(path) != text:
                when = "Your folder does not have it now, but after `git reset --hard` or `git checkout .` in the workspace"
            tracked.append(f"starting files: git tracks the link {os.path.join(rel, name)} with a full path ({text}). {when} the link leads to your own files, "
                           "and the worker can change them. Make it a relative link and commit that, or take it out of git.")
    return [text if i < _NAMED else f"starting files: {text} of these links" for kind in (shared, tracked) for i, text in enumerate(_first_of(kind))]


def _full_links_in_git(top):
    """The links with a full path that the index of the repository at top or its HEAD holds, then those of its branches:
    (name, text, branch). Tags, the stash and older commits are not looked at, nor what a partial clone has not fetched."""
    found, branches, pairs, last, until = [], {}, [], "", time.monotonic() + 20   # found: with the object that holds the text

    def add(listed, branch):
        found.extend((m[2], m[1], branch) for m in map(_IN_GIT.match, listed.split("\0")) if m)
    add(_ask_git(top, until, "", "ls-files", "-s", "-z"), "")
    add(_ask_git(top, until, "", "ls-tree", "-r", "-z", "HEAD"), "")
    for kind in (["--branches"], ["--exclude=*/HEAD", "--remotes"]):
        for line in _ask_git(top, until, "", "-c", "log.showSignature=false", "-c", "i18n.logOutputEncoding=UTF-8", "log", "--ignore-missing", "--no-walk", f"--max-count={_BRANCHES}",
                             "--format=%T %S", *kind).split("\n"):
            tree, known, name = line.partition(" ")
            if not known or tree in branches:
                continue
            branches[tree] = name.removeprefix("refs/heads/").removeprefix("refs/remotes/")
            if last:
                pairs.append(f"{last} {tree}\n")
            else:
                add(_ask_git(top, until, "", "ls-tree", "-r", "-z", tree), branches[tree])
            last = tree
    for at in range(0, len(pairs), 10):   # what each has that the one before it has not, ten at a time: it can be much
        parts, name = _ask_git(top, until, "".join(pairs[at:at + 10]), "diff-tree", "--stdin", "-r", "-z", "--no-renames").split("\0"), ""
        for start, path in zip(parts[::2], parts[1::2]):
            *begun, about = start.split("\n")   # the pairs that begin here, and what changed
            if begun:
                name = branches.get(begun[-1].partition(" ")[2], "")
            about = about.split()
            if len(about) == 5 and about[1] == "120000":
                add(f"120000 {about[3]}\t{path}", name)
    if not found:
        return []
    texts, out = os.fsencode(_ask_git(top, time.monotonic() + 20, "".join(f"{link[1]}\n" for link in found), "cat-file", "--batch")), []
    at = 0
    for name, text, branch in found:
        end = texts.find(b"\n", at) + 1 or len(texts)
        about, at = texts[at:end].split(), end
        if len(about) == 3 and about[0] == text.encode():
            if (stop := at + int(about[2])) < len(texts):
                text, at = os.fsdecode(texts[at:stop]), stop + 1
        elif not branch and os.path.islink(os.path.join(top, name)):   # git does not have it here, the folder has
            text = os.readlink(os.path.join(top, name))
        if os.path.isabs(text):
            out.append((name, text, branch))
    return out


def _ask_git(top, until, given, *args):
    """What a git command that only reads prints in the repository at top. It fetches nothing for a partial clone."""
    env = {k: v for k, v in os.environ.items() if not re.fullmatch("GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)", k)}   # a hook's
    env |= {"GIT_NO_LAZY_FETCH": "1", "GIT_ALLOW_PROTOCOL": "none", "GIT_CEILING_DIRECTORIES": os.path.dirname(top)}
    try:
        return os.fsdecode(subprocess.run(["git", "-c", "core.fsmonitor=false", *args], cwd=top, env=env, input=given.encode(), capture_output=True,
                                          timeout=max(0, until - time.monotonic())).stdout)
    except subprocess.TimeoutExpired as slow:
        return os.fsdecode(slow.stdout or b"")
    except OSError:
        return ""


def link_copies(spec):
    """The pairs of places in a workspace that are copies of one place: each with its two names."""
    return [[_same_as(first, link), link[0]] for first, *others in _LinksOut(spec).together() for link in others]


def differ(workspace, pairs, since):
    """Where they differ, by the pair and the name below it: what both have there. The worker is no cause of what was so
    before it. since: a file changed before is the same as one of the same size and time; later, two can be written in one
    tick of the clock."""
    out = {}
    for one, other in pairs or ():
        _differ(os.path.join(workspace, one), os.path.join(workspace, other), "", f"{one} and {other}", since, out)
    return out


def _differ(a, b, rel, pair, since, out):
    if rel and (os.path.basename(rel) == ".git" or PAST_FILES.search(rel) or PAST_FILES.search(rel + "/") or _CACHES.search(rel)):
        return   # what git and tools keep for themselves
    sa, sb = _stat(a, rel), _stat(b, rel)
    if sa is None and sb is None or sa and sb and os.path.samestat(sa, sb):
        return
    if sa and sb and stat.S_ISDIR(sa.st_mode) and stat.S_ISDIR(sb.st_mode):
        for name in {*_entries(a), *_entries(b)}:
            _differ(os.path.join(a, name), os.path.join(b, name), os.path.join(rel, name), pair, since, out)
    elif not (sa and sb and _same_thing(a, b, sa, sb, since)):
        out[f"{pair} in {rel}" if rel else pair] = f"{_stamp(sa)} {_stamp(sb)}"


def _stat(path, rel):
    """The place itself can be a link by now."""
    try:
        return os.lstat(path) if rel else os.stat(path)
    except OSError:
        return None


def _stamp(st):
    if st and stat.S_ISDIR(st.st_mode):
        return "folder"   # a cache in it changes its time
    return f"{st.st_size}:{st.st_mtime_ns}" if st else "-"


def _same_thing(a, b, sa, sb, since):
    if (stat.S_IFMT(sa.st_mode), sa.st_mode & 0o111, sa.st_size) != (stat.S_IFMT(sb.st_mode), sb.st_mode & 0o111, sb.st_size):
        return False
    if stat.S_ISLNK(sa.st_mode):
        return os.readlink(a) == os.readlink(b)
    if not stat.S_ISREG(sa.st_mode) or sa.st_mtime_ns == sb.st_mtime_ns and max(sa.st_mtime, sa.st_ctime, sb.st_ctime) < since - 1:   # the disk's clock is a little behind
        return True
    try:
        with open(a, "rb") as x, open(b, "rb") as y:
            while (part := x.read(1 << 16)) == y.read(1 << 16):
                if not part:
                    return True
            return False
    except OSError:
        return True   # nothing is known


def note(before, after):
    """For each check, "" when the worker changed no such copy. before: `differ` as it began."""
    where = [name for name in sorted(after, key=os.fsencode) if after[name] != (before or {}).get(name)]
    if not where:
        return ""
    return (f"links to one place outside the project are copies in the workspace, and they differ after the worker ({'; '.join(_first_of(where))}): "
            "the check can have judged the copy that the worker did not change")
