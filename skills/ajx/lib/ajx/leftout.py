"""What of a workspace is not kept with the reports: what git ignores, copies of such files, and git folders, whose
settings, hooks and history can hold a sign-in. An output folder is uploaded, zipped and shared, and a .gitignore
stops none of that. The worker, the checks and the teardown had these files; only the kept copy lacks them.
Go: internal/runner/leftout.go."""

import hashlib
import os
import re
import shutil
import stat
import subprocess
import tempfile
from fnmatch import fnmatchcase

from . import closed_folder

# What a git hook sets for its own repository, and what changes how names are read. The person's own settings stay.
_NOT_FOR_US = re.compile(r"GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|"
                         r"NAMESPACE|IMPLICIT_WORK_TREE|SHALLOW_FILE|GRAFT_FILE|CEILING_DIRECTORIES|[A-Z]+_PATHSPECS)")
_COPY_SIZES = range(8, 1 << 20)   # a file this long is looked for under another name
# shortcut: an ignored folder with more files (node_modules, a build) is not searched for copies; raise it when a folder
# of keys is larger.
_FEW = 200


class GitSilent(Exception):
    """git could not be asked, so it is not known what it ignores."""


def _git(args, folder, data=b"", **env):
    base = {k: v for k, v in os.environ.items() if not _NOT_FOR_US.fullmatch(k)}
    try:
        # The rules are read whoever owns the folder (a CI container often runs as another user); nothing in it runs.
        return subprocess.run(["git", "-c", "core.fsmonitor=false", "-c", "safe.directory=*", *args],
                              cwd=folder, env={**base, "LC_ALL": "C", **env}, input=data, capture_output=True, timeout=60)
    except FileNotFoundError:
        raise GitSilent("git is not installed") from None
    except (OSError, subprocess.SubprocessError):
        raise GitSilent("git gave no answer") from None


def _said(answer):
    return GitSilent(os.fsdecode(answer.stderr).strip().split("\n")[0] or "git gave no answer")


def _folders_too(names):
    """The names and every folder that leads to one."""
    out = set()
    for name in names:
        while name and name not in out:
            out.add(name)
            name = os.path.dirname(name)
    return out


class _Rules:
    """Asks git about names in one work tree. A file git tracks is not ignored, nor is a folder that holds one."""

    def __init__(self, top, **env):
        self.top, self.env, self.asked = top, env, []
        listed = _git(["ls-files", "-z"], top, **env)
        if listed.returncode != 0:
            raise _said(listed)
        self.tracked = _folders_too(os.fsdecode(n) for n in listed.stdout.split(b"\0"))

    def ignores(self, names):
        names = [n for n in names if n not in self.tracked]
        if not names:
            return set()
        answer = _git(["check-ignore", "--no-index", "-z", "--stdin"], self.top, b"".join(b"./" + os.fsencode(n) + b"\0" for n in names),
                      **self.env)
        if answer.returncode not in (0, 1):
            raise _said(answer)
        return {os.fsdecode(n[2:]) for n in answer.stdout.split(b"\0") if n}   # "./": a name can begin with git's own signs


class _Repositories:
    """The rules of the repository a folder belongs to, read once."""

    def __init__(self):
        self.known, self.rules = {}, {}

    def of(self, folder):
        while not os.path.isdir(folder):   # the worker made it; its rules are those of the folder above
            folder = os.path.dirname(folder)
        seen, found = [], None
        while folder not in self.known:
            seen.append(folder)
            if os.path.lexists(os.path.join(folder, ".git")):
                asked = _git(["rev-parse", "--show-toplevel"], folder)
                if asked.returncode == 0:
                    top = os.fsdecode(asked.stdout.removesuffix(b"\n"))
                    if top not in self.rules:
                        self.rules[top] = _Rules(top)
                    found = self.rules[top]
                    break
                if b"not a git repository" not in asked.stderr and b"must be run in a work tree" not in asked.stderr:
                    raise _said(asked)
            if folder == os.path.dirname(folder):
                break
            folder = os.path.dirname(folder)
        else:
            found = self.known[folder]
        self.known.update(dict.fromkeys(seen, found))
        return found


def _match(part, rule):
    return fnmatchcase(part, rule.replace("[^", "[!"))


def _hides(rule, path):
    """Whether a rule with a slash names the folder `path` or one above it."""
    if not rule:
        return True
    if not path:
        return False
    if rule[0] == "**":
        return rule == ["**"] or _hides(rule[1:], path) or _hides(rule, path[1:])
    return _match(path[0], rule[0]) and _hides(rule[1:], path[1:])


def _below(rule, path):
    """What a rule with a slash says about the names below `path`; both are lists of the parts of a name."""
    if not path:
        return [rule]
    if not rule:
        return []
    if rule[0] == "**":
        return _below(rule[1:], path) + _below(rule, path[1:])
    return _below(rule[1:], path[1:]) if _match(path[0], rule[0]) else []


def _rules_from_above(top, below):
    """The rules of the repository at `top` for a folder `below` it that git ignores as a whole, as that folder's own
    rules: `.env`, `**/.env` and `/trials/x/keys/`, but not the rule that hides the folder itself."""
    parts, out = below.split("/"), []
    named = _git(["rev-parse", "--git-path", "info/exclude"], top)
    files = [(0, os.path.join(top, os.fsdecode(named.stdout.removesuffix(b"\n"))))]   # the weakest rules first, as git reads them
    for n, file in files + [(n, os.path.join(top, *parts[:n], ".gitignore")) for n in range(len(parts))]:
        try:
            with open(file, encoding="utf-8", errors="surrogateescape") as fh:
                lines = fh.read().splitlines()
        except OSError:
            continue
        for line in lines:
            rule = line.strip()
            if not rule or rule[0] == "#":
                continue
            sign, rule = ("!", rule[1:]) if rule[0] == "!" else ("", rule)
            rule, folder = rule.rstrip("/"), "/" if rule.endswith("/") else ""
            if "/" not in rule:
                if not any(_match(part, rule) for part in parts[n:]):
                    out.append(sign + rule + folder)
                continue
            rule = rule.lstrip("/").split("/")
            for rest in [] if _hides(rule, parts[n:]) else _below(rule, parts[n:]):
                out.append(sign + ("" if rest[0] == "**" else "/") + "/".join(rest) + folder)
    return "\n".join(out) + "\n"


def _look(tree, origins, scratch, skip=lambda folder, name: False):
    """The paths in `tree`, folders whole, that are not kept, and those the person's git tracks."""
    repositories, found, more, whole, tracked = _Repositories(), set(), "", [], set()
    level = []
    for rel, origin in origins.items():
        origin = os.path.realpath(origin)
        rules = repositories.of(origin)
        name = os.path.relpath(origin, rules.top) if rules else ""
        if rules is None:
            whole.append(origin)
        elif name != "." and rules.ignores([name]):
            whole.append(origin)   # a folder of the person's choice; the rule that hides it says nothing about its files
            more += _rules_from_above(rules.top, name)
        if os.path.isdir(os.path.join(tree, rel)):
            level.append((rel, origin))
    if not any(rel == "" for rel, _ in level):
        level.append(("", None))
    # The rules in the tree itself: a repository that a command cloned there, a folder the worker renamed. Its own git
    # settings are the worker's to write, so they are not read.
    with open(os.path.join(scratch, "info", "exclude"), "w", encoding="utf-8", errors="surrogateescape") as fh:
        fh.write(more)
    env = {"GIT_DIR": scratch, "GIT_WORK_TREE": str(tree)}
    index = os.path.join(tree, ".git", "index")
    try:
        own = _Rules(tree, **env, **({"GIT_INDEX_FILE": index} if os.path.isfile(index) else {}))
    except GitSilent:   # an index that cannot be read tracks nothing
        own = _Rules(tree, **env)
    whole = {origin: _Rules(origin, GIT_DIR=scratch, GIT_WORK_TREE=origin) for origin in whole if os.path.isdir(origin)}
    apart = {rel for rel in origins if rel}
    while level:
        asked, folders, hit = {}, [], set()
        for rel, origin in level:
            entries = {entry.name: entry for entry in os.scandir(os.path.join(tree, rel))}
            for name, entry in entries.items():
                path = f"{rel}/{name}" if rel else name
                folder = entry.is_dir(follow_symlinks=False)
                if path in apart or skip(os.path.join(tree, rel), name):
                    continue
                if name == ".git" or re.fullmatch(r"gha-creds-.*\.json", name):   # Google's sign-in step for GitHub
                    hit.add(path)
                    continue
                if any(place == path or place.startswith(path + "/") for place in apart):
                    folders.append((path, None))
                    continue
                asked.setdefault(own, {}).setdefault(path, []).append(path)
                real = None
                if origin:
                    real = there = os.path.join(origin, name)
                    if os.path.islink(there):   # the copy followed it
                        real = os.path.realpath(there)
                    for at in {there, real}:
                        rules = repositories.of(os.path.dirname(at))
                        for outer, inner in whole.items():   # by the rules inside that folder alone
                            if at.startswith(outer + "/"):
                                asked.setdefault(inner, {}).setdefault(os.path.relpath(at, outer), []).append(path)
                                if rules and not (rules.top + "/").startswith(outer + "/"):
                                    rules = None
                        if rules and at.startswith(rules.top.rstrip("/") + "/"):
                            known = os.path.relpath(at, rules.top)
                            asked.setdefault(rules, {}).setdefault(known, []).append(path)
                            if known in rules.tracked:
                                tracked.add(path)
                if folder:
                    folders.append((path, real))
            if rel and {"HEAD", "objects", "refs"} <= entries.keys():
                hit.add(rel)   # a repository without a work tree
        for rules, names in asked.items():
            for name in rules.ignores(names):   # what the person's git tracks is kept, whatever the rules in the tree say
                hit.update(p for p in names.get(name, ()) if rules is not own or p not in tracked)
        found |= hit
        level = [f for f in folders if f[0] not in hit and os.path.dirname(f[0]) not in hit]
    return found, tracked


def _digest(path):
    with open(path, "rb") as fh:
        return hashlib.file_digest(fh, "sha256").digest()


def _raise(problem):
    raise problem


def _files_in(path):
    """A file, or the files of a folder with no more than _FEW of them."""
    if not os.path.isdir(path):
        return [path]
    out = []
    for folder, _, files in os.walk(path, onerror=_raise):
        out += [os.path.join(folder, name) for name in files]
        if len(out) > _FEW:
            return []
    return out


def _copies(workspace, found, theirs, public):
    """The files of the workspace with the content of one of `theirs`, the person's files that git ignores: the worker
    can have copied or moved one. What one of `public`, the files git tracks, says too is no secret."""
    sizes = {}
    for folder, folders, files in os.walk(workspace):
        at = os.path.relpath(folder, workspace) + "/"
        at = "" if at == "./" else at
        folders[:] = [f for f in folders if at + f not in found]
        for name in files:
            path = os.path.join(folder, name)
            if at + name not in found and os.path.isfile(path) and not os.path.islink(path) \
                    and os.path.getsize(path) in _COPY_SIZES:
                sizes.setdefault(os.path.getsize(path), []).append(at + name)
    secret = {_digest(path) for path in theirs if os.path.isfile(path) and os.path.getsize(path) in sizes}
    if secret:
        secret -= {_digest(path) for path in public if os.path.isfile(path) and os.path.getsize(path) in sizes}
    return {name for names in sizes.values() for name in names if _digest(os.path.join(workspace, name)) in secret} if secret else set()


def left_out(workspace, origins, skip):
    """The paths of the workspace, folders whole, that are not kept with the reports. `origins` maps a folder of the
    workspace ("" for all of it) to the person's folder it is a copy of; `skip` tells what of that was not copied."""
    if not origins and not os.listdir(workspace):
        return []
    for origin in origins.values():
        if not os.path.isdir(origin):
            raise GitSilent(f"{origin} is gone, and with it what git says about its files")
    scratch = tempfile.mkdtemp(prefix="ajx-git-")
    try:
        made = _git(["init", "-q", "--template=", scratch], scratch)
        if made.returncode != 0:
            raise _said(made)
        scratch_git = os.path.join(scratch, ".git")
        os.makedirs(os.path.join(scratch_git, "info"), exist_ok=True)
        found, _ = _look(workspace, origins, scratch_git)
        theirs, public = [], []
        for origin in origins.values():
            hidden, tracked = _look(origin, {"": origin}, scratch_git, skip)
            theirs += [file for path in hidden if os.path.basename(path) != ".git" for file in _files_in(os.path.join(origin, path))]
            public += [os.path.join(origin, path) for path in tracked - hidden]
        return sorted(found | _copies(workspace, found, theirs, public))
    finally:
        shutil.rmtree(scratch, ignore_errors=True)


def listing(names):
    return ", ".join(names[:5]) + (f" and {len(names) - 5} more" if len(names) > 5 else "")


# What the person changes in a workspace that waits between two commands, and that the reports leave out (a mended .env, a
# commit), is not deleted at the archive: it goes into changed_folder(). So at the end of each command ajx notes how these
# files look, and the next one compares before it runs anything: what a cleanup command changes is not taken for the
# person's. Without a note (an older ajx, a kill) all of it counts as changed, but what is the same in the starting files.

def changed_folder(workspace):
    """Where that goes, beside the workspace: the first name that is free, or that is a folder of the person's own, closed to
    others. In a shared workspace_root another user can have made one of that name."""
    at, n = f"{workspace}-changed", 1
    while os.path.lexists(at) and not _own_closed(at):
        at, n = f"{workspace}-changed-{n}", n + 1
    return at


def _own_closed(folder):
    return closed_folder.own(folder) and not os.lstat(folder).st_mode & 0o077


def _noted_folders(state):
    noted = state.get("workspace_changed_in")
    return [at for at in noted if isinstance(at, str)] if isinstance(noted, list) else []


def changed_folders(state):
    """The folders that hold what was changed in this attempt."""
    used = _noted_folders(state)
    if not used:   # an older ajx did not note it, and used any folder of that name
        at = f"{(state.get('paths') or {}).get('workspace')}-changed"
        used = [at] if state.get("workspace_changed") or closed_folder.own(at) else []
    return [at for at in used if os.path.isdir(at)]


def make_changed_folder(workspace, state):
    """Make the folder, or take the one of an earlier cleanup, and note it in `state`."""
    at = changed_folder(workspace)
    try:
        os.mkdir(at, 0o700)
    except FileExistsError:
        if not _own_closed(at):
            raise
    used, first = _noted_folders(state), f"{workspace}-changed"
    if not used and first != at and os.path.isdir(first) and not os.path.islink(first) \
            and os.access(first, os.R_OK) and os.listdir(first):
        used = [first]   # an older ajx that was killed can have begun there, whoever owns it
    if at not in used:
        state["workspace_changed_in"] = [*used, at]
    return at


def move_out(source, target):
    """Rename, also from a folder, or a folder, that nobody may write in (a package cache)."""
    try:
        os.rename(source, target)
        return
    except PermissionError:
        parent = os.path.dirname(source)
        above, info = stat.S_IMODE(os.stat(parent).st_mode), os.lstat(source)
        os.chmod(parent, above | 0o300)
    try:
        if not stat.S_ISDIR(info.st_mode):
            os.rename(source, target)
            return
        os.chmod(source, stat.S_IMODE(info.st_mode) | 0o300)
        at = source
        try:
            os.rename(source, target)
            at = target
        finally:
            os.chmod(at, stat.S_IMODE(info.st_mode))
    finally:
        os.chmod(parent, above)


# Finishes an attempt whose container is gone before its teardown ended well.
BY_HAND = "teardown,release,render,archive --cleaned-by-hand"


def in_state(name):
    """A file name as state.json holds it, which takes no broken text."""
    return os.fsencode(name).decode("utf-8", "replace")


def look(workspace, name):
    """Tells one state of a file or folder from another by names, sizes and times. The content is not read: that is slow,
    and a digest of a short secret gives it away. What only looking at a folder changes (git's index, .DS_Store) does not
    count."""
    lines, waiting = [], [name]
    while waiting:
        rel = waiting.pop()
        path, base = os.path.join(workspace, rel), os.path.basename(rel)
        try:
            info = os.lstat(path)
            folder = stat.S_ISDIR(info.st_mode)
            if base == ".DS_Store" or base == "index" and "/.git/" in f"/{rel}":
                continue
            if folder:
                lines.append(f"{rel}\0d")
                waiting += [f"{rel}/{child}" for child in os.listdir(path)]
            elif stat.S_ISLNK(info.st_mode):
                lines.append(f"{rel}\0l{os.readlink(path)}")
            else:
                lines.append(f"{rel}\0f{info.st_size} {info.st_mtime_ns}")
        except OSError:
            lines.append(f"{rel}\0?")
    return hashlib.sha256(b"\0\n".join(sorted(map(os.fsencode, lines)))).hexdigest()
