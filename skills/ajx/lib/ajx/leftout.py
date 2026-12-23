"""What of a workspace is not kept with the reports: what git ignores, copies of such files, and git folders, whose
settings, hooks and history can hold a sign-in. An output folder is uploaded, zipped and shared, and a .gitignore
stops none of that. The worker, the checks and the teardown had these files; only the kept copy lacks them.
Go: internal/runner/leftout.go."""

import hashlib
import os
import re
import shutil
import subprocess
import tempfile
from fnmatch import fnmatchcase

# What a git hook sets for its own repository, and what changes how names are read. The person's own settings stay.
_NOT_FOR_US = re.compile(r"GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|"
                         r"NAMESPACE|IMPLICIT_WORK_TREE|SHALLOW_FILE|GRAFT_FILE|CEILING_DIRECTORIES|[A-Z]+_PATHSPECS)")
_COPY_SIZES = range(8, 1 << 20)   # a file this long is looked for under another name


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


def _rules_by_name(top, below):
    """The rules of the repository at `top` that name files wherever they lie, for a folder `below` it that git ignores as
    a whole: `.env`, not `/trials/` and not the rule that hides the folder itself."""
    parts, texts = below.split("/"), []
    for file in [os.path.join(top, *parts[:n], ".gitignore") for n in range(len(parts))] + [os.path.join(top, ".git/info/exclude")]:
        try:
            with open(file, encoding="utf-8", errors="surrogateescape") as fh:
                texts += fh.read().splitlines()
        except OSError:
            continue
    out = []
    for line in texts:
        rule = line.strip().rstrip("/")
        if rule and rule[0] not in "#!" and "/" not in rule and not any(fnmatchcase(part, rule) for part in parts):
            out.append(line)
    return "\n".join(out) + "\n"


def _look(tree, origins, scratch):
    """The paths in `tree`, folders whole, that are not kept."""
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
            more += _rules_by_name(rules.top, name)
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
                if path in apart:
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
            for name in rules.ignores(names):
                hit.update(names.get(name, ()))
        found |= hit
        level = [f for f in folders if f[0] not in hit and os.path.dirname(f[0]) not in hit]
    return found, own.tracked | tracked


def _digest(path):
    with open(path, "rb") as fh:
        return hashlib.file_digest(fh, "sha256").digest()


def _plain_file(path):
    return os.path.isfile(path) and not os.path.islink(path)


def left_out(workspace, origins):
    """The paths of the workspace, folders whole, that are not kept with the reports. `origins` maps a folder of the
    workspace ("" for all of it) to the person's folder it is a copy of."""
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
        found, tracked = _look(workspace, origins, scratch_git)
        # A copy, or a moved file: the worker can have given it another name.
        secret = {}
        for rel, origin in origins.items():
            for path in _look(origin, {"": origin}, scratch_git)[0]:
                path = os.path.join(origin, path)
                if _plain_file(path) and os.path.getsize(path) in _COPY_SIZES:
                    secret.setdefault(os.path.getsize(path), set()).add(_digest(path))
        for folder, folders, files in os.walk(workspace) if secret else ():
            rel = os.path.relpath(folder, workspace)
            at = "" if rel == "." else rel + "/"
            folders[:] = [f for f in folders if at + f not in found]
            for name in files:
                path = os.path.join(folder, name)
                if at + name not in found and at + name not in tracked and _plain_file(path) \
                        and os.path.getsize(path) in secret and _digest(path) in secret[os.path.getsize(path)]:
                    found.add(at + name)
        return sorted(found)
    finally:
        shutil.rmtree(scratch, ignore_errors=True)


def listing(names):
    return ", ".join(names[:5]) + (f" and {len(names) - 5} more" if len(names) > 5 else "")
