"""Links of the starting files that lead out of the project (Go: internal/spec/outsidelinks.go).

The workspace has a copy at the place of each such link. Two links to one place are two copies there: what is changed
through one is not seen through the other. ajx says so before a worker starts, and at the checks when the copies differ.
"""
import os
import re
import stat
import subprocess

from . import spec as specmod
from .owncopy import is_venv
from .spec import _inside
from .waysback import PAST_FILES

_PROGRAMS = ("bin", "Scripts", "include")   # of a Python environment: links to its Python
_CACHES = re.compile(r"(?:^|/)(?:\.vite|\.parcel-cache|\.coverage)\Z")   # more than PAST_FILES
_NAMED = 3   # so many are named, the rest is counted


class _LinksOut:
    """found: (name, path, real), each has a copy of a place outside. full: with a full path, wherever it leads."""
    def __init__(self, spec):
        self.found, self.full, self.open = [], [], set()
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
            if entry == ".git" or env and entry in _PROGRAMS or self.leave_out(folder, [entry]):
                continue
            if not os.path.islink(path):
                if os.path.isdir(path):
                    self.look(path, name, linked)
                continue
            if not os.path.isdir(path) and not os.path.isfile(path):
                continue
            to, step = os.path.realpath(path), os.readlink(path)
            if os.path.isabs(step):
                self.full.append((name, path, to))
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

    def repository_of(self, folder):
        """The folder of the repository that the workspace's copy of folder is in, "" for none: one around the project, or
        around what a link leads to, was not copied."""
        while _inside(folder, self.fixture):
            if os.path.lexists(os.path.join(folder, ".git")):
                return folder
            if os.path.islink(folder):
                break
            folder = os.path.dirname(folder)
        return ""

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
    links, shared, tracked, asked = _LinksOut(spec), [], [], {}
    for first, *others in links.together():
        group = [first, *others]
        # A link to a Python environment is a copy in any case, and a program can need what lies beside it.
        cure = "" if any(is_venv(path) or os.path.isfile(path) and os.stat(path).st_mode & 0o111 for _, path, _ in group) else " To have one, put that place in the project and let the links lead to it there."
        shared.append(f"starting files: links lead to one place outside your project ({first[2]}): {', '.join(_first_of([link[0] for link in group]))}. "
                      f"Each gets its own copy in the workspace: what is changed through one is not seen through the other.{cure}")
    for name, path, _ in links.full:
        top = links.repository_of(os.path.dirname(path))
        if not top or not os.access(path, os.W_OK):   # the worker cannot change it either
            continue
        if top not in asked:
            asked[top] = _links_in_git(top)
        if os.path.relpath(path, top) not in asked[top]:
            continue
        tracked.append(f"starting files: git tracks the link {name} with a full path ({os.readlink(path)}). In the workspace it leads to a copy, but after `git reset --hard` or `git checkout .` in it "
                       "the link leads to your own files, and the worker can change them. Make it a relative link and commit that, or take it out of git.")
    return [text if i < _NAMED else f"starting files: {text} of these links" for kind in (shared, tracked) for i, text in enumerate(_first_of(kind))]


def _links_in_git(top):
    """The links that git tracks in the repository at top, by their names there."""
    env = {k: v for k, v in os.environ.items() if not re.fullmatch("GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)", k)}   # a hook's
    try:
        listed = subprocess.run(["git", "-c", "core.fsmonitor=false", "ls-files", "-s", "-z"], cwd=top, env=env,
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=20).stdout
    except (OSError, subprocess.SubprocessError):
        return set()
    lines = (os.fsdecode(line).partition("\t") for line in listed.split(b"\0"))
    return {name for about, _, name in lines if about.startswith("120000 ")}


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
    if not stat.S_ISREG(sa.st_mode) or sa.st_mtime_ns == sb.st_mtime_ns and max(sa.st_ctime, sb.st_ctime) < since - 1:   # the disk's clock is a little behind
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
