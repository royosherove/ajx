"""What of a workspace is not kept with the reports: files the person's git ignores, and the settings of its git
repositories, which can hold a sign-in. An output folder is uploaded, zipped and shared, and a .gitignore stops
none of that. The worker and the checks had these files; only the kept copy lacks them. Go: internal/runner/leftout.go."""

import os
import re
import stat
import subprocess
from pathlib import Path


class GitSilent(Exception):
    """git could not be asked, so it is not known what it ignores."""


def _git(args, folder, data=None):
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}   # a git hook sets these for its own use
    try:
        # The rules are read whoever owns the folder (a CI container often runs as another user); nothing in it runs.
        return subprocess.run(["git", "-c", "core.fsmonitor=false", "-c", "safe.directory=*", *args], cwd=folder,
                              env={**env, "LC_ALL": "C"}, input=data or b"", capture_output=True, timeout=120)
    except (OSError, subprocess.SubprocessError) as exc:
        raise GitSilent(f"git gave no answer ({type(exc).__name__})") from None


class _Repositories:
    """The work tree a folder belongs to, asked once per folder that holds a .git."""

    def __init__(self):
        self.known = {}

    def of(self, folder):
        while not os.path.isdir(folder):   # the worker made it; its rules are those of the folder above
            folder = os.path.dirname(folder)
        seen, top = [], None
        while True:
            if folder in self.known:
                top = self.known[folder]
                break
            seen.append(folder)
            if os.path.lexists(os.path.join(folder, ".git")):
                asked = _git(["rev-parse", "--show-toplevel"], folder)
                if asked.returncode == 0:
                    top = os.fsdecode(asked.stdout.removesuffix(b"\n"))
                    break
                if b"not a git repository" not in asked.stderr and b"must be run in a work tree" not in asked.stderr:
                    raise GitSilent(os.fsdecode(asked.stderr).strip().split("\n")[0])
            if folder == os.path.dirname(folder):
                break
            folder = os.path.dirname(folder)
        self.known.update(dict.fromkeys(seen, top))
        return top


def listing(names):
    return ", ".join(names[:5]) + (f" and {len(names) - 5} more" if len(names) > 5 else "")


def in_repository(folder):
    try:
        return _Repositories().of(os.path.realpath(folder)) is not None
    except GitSilent:
        return True


def ignored(workspace, origins):
    """The paths in the workspace, folders whole, that git ignores where the workspace came from. `origins` maps a
    folder of the workspace ("" for all of it) to the person's folder it is a copy of. Asked by name, so a file the
    worker or a setup command made counts too; a file git tracks does not. The copy followed links, so what a link
    leads to is asked as well. The rules are the person's, not those the worker may have changed in its copy."""
    repositories, found = _Repositories(), []
    level = [(rel, os.path.realpath(origin)) for rel, origin in origins.items() if os.path.isdir(os.path.join(workspace, rel))]
    apart = {rel for rel in origins if rel}
    while level:
        asked, folders, hit = {}, [], set()
        for rel, origin in level:
            for entry in os.scandir(os.path.join(workspace, rel)):
                path = f"{rel}/{entry.name}" if rel else entry.name
                if entry.name == ".git" or path in apart:
                    continue
                if re.fullmatch(r"gha-creds-.*\.json", entry.name):   # Google's sign-in step for GitHub leaves it untracked
                    hit.add(path)
                real = there = os.path.join(origin, entry.name)
                if os.path.islink(there):
                    real = os.path.realpath(there)
                for name in {there, real}:
                    top = repositories.of(os.path.dirname(name))
                    if top and name.startswith(top.rstrip("/") + "/"):
                        asked.setdefault(top, {}).setdefault(os.fsencode(os.path.relpath(name, top)), []).append(path)
                if entry.is_dir(follow_symlinks=False):
                    folders.append((path, real))
        for top, names in asked.items():
            answer = _git(["check-ignore", "-z", "--stdin"], top, b"".join(name + b"\0" for name in names))
            if answer.returncode not in (0, 1):
                raise GitSilent(os.fsdecode(answer.stderr).strip().split("\n")[0])
            for name in answer.stdout.split(b"\0"):
                hit.update(names.get(name, ()))
        found += hit
        level = [folder for folder in folders if folder[0] not in hit]
    return sorted(found)


# What is kept of a git folder: its history and where the work stands. Not hooks, not a credential file.
_KEPT_IN_GIT = {"objects", "refs", "reftable", "packed-refs", "HEAD", "index", "logs", "shallow", "info", "description",
                "modules", "worktrees", "COMMIT_EDITMSG", "MERGE_MSG", "MERGE_MODE", "SQUASH_MSG", "AUTO_MERGE",
                "rebase-merge", "rebase-apply", "sequencer", "BISECT_LOG", "BISECT_START"}
_KEPT_SETTINGS = {"core": {"repositoryformatversion", "filemode", "bare", "ignorecase", "precomposeunicode", "symlinks",
                           "logallrefupdates", "autocrlf", "eol", "safecrlf", "worktree"},
                  "extensions": {"objectformat", "compatobjectformat", "refstorage", "preciousobjects", "noop"}}


def plain_settings(text):
    """A git config with only what git needs to read the repository: no remote, no header, no helper, no name. None
    when it holds nothing else."""
    out, section, more = "", None, False
    for line in re.sub(r"\\\r?\n", " ", text).splitlines():
        line = line.strip()
        if line.startswith("["):
            head = re.match(r"\[\s*([A-Za-z0-9-]+)\s*\]\s*(.*)$", line)
            section, line = (head[1].lower(), head[2]) if head else (None, "")
        pair = re.fullmatch(r"([A-Za-z][A-Za-z0-9-]*)\s*=\s*([A-Za-z0-9_./+-]*)", line)
        if pair and pair[1].lower() in _KEPT_SETTINGS.get(section, ()):
            out += f"[{section}]\n\t{pair[1]} = {pair[2]}\n"
        elif line:
            more = True
    return out if more else None


def git_settings(workspace, remove):
    """Cut every git folder in the workspace down to what is kept of it. Returns whether settings went."""
    cut, folders = False, [str(workspace)]
    while folders:
        folder = folders.pop()
        names = set(os.listdir(folder))
        if os.path.basename(folder) != ".git" and not {"HEAD", "objects", "config"} <= names:
            folders += [p for n in names if stat.S_ISDIR(os.lstat(p := os.path.join(folder, n)).st_mode)]
            continue
        for name in names:
            path = os.path.join(folder, name)
            if name == "config" and stat.S_ISREG(os.lstat(path).st_mode):
                plain = plain_settings(Path(path).read_text(encoding="latin-1"))
                if plain is None:
                    continue
                remove(path)
                Path(path).write_text(plain, encoding="latin-1")
                cut = True
            elif name not in _KEPT_IN_GIT and not name.endswith("_HEAD"):
                remove(path)
        for inner in ("modules", "worktrees"):
            if inner in names and stat.S_ISDIR(os.lstat(path := os.path.join(folder, inner)).st_mode):
                for name in os.listdir(path):
                    if inner == "modules" and os.path.isdir(os.path.join(path, name)):
                        folders.append(os.path.join(path, name))
                    elif inner == "worktrees" and os.path.lexists(own := os.path.join(path, name, "config.worktree")):
                        remove(own)
    return cut
