"""A workspace that stands alone.

A copied folder can hold the full address of where it came from: the .git file of a git worktree or
submodule, core.worktree in a git config, the scripts of a Python virtual environment. A worker that uses
git or pip in such a copy works on the person's own repository or environment. own_copy makes the workspace
stand alone right after the fixture was copied; it writes in the workspace only. The Go CLI does the same
(internal/spec/owncopy.go)."""

import datetime
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import time
from contextlib import contextmanager, suppress
from pathlib import Path

from . import kept, ownvars, util
from .spec import _inside, bazel_link, fixture_leaves_out, mill_output
from .util import same_process

# The entries of a repository that belong to one worktree (its index, a merge or rebase at work) or list others.
# A worktree's copy takes the rest, also what other tools keep there; git's own list is in its path.c.
GIT_OWN = re.compile(r"(?!HEAD$)(?:[A-Z_]+|index|sharedindex\..*|config\.worktree|worktrees|modules|rebase-.*|sequencer|"
                     r"fsmonitor--daemon.*)")
# The parts of a repository that its worktrees share. Only these are taken from a bare repository's folder: people
# keep worktrees, trials and notes beside them.
GIT_SHARED = ("HEAD", "annex", "branches", "config", "description", "git-crypt", "hooks", "info", "lfs", "logs", "objects",
              "packed-refs", "refs", "reftable", "remotes", "rr-cache", "shallow", "svn")
# The parts below the shared ones that each worktree has for itself.
GIT_PRIVATE = ("info/sparse-checkout", "logs/HEAD", "logs/refs/bisect", "logs/refs/rewritten",
               "logs/refs/worktree", "refs/bisect", "refs/rewritten", "refs/worktree")


def own_copy(spec, workspace, links=True, rest=True):
    """Gives the workspace a git repository and Python environments of its own wherever the copied ones lead back to
    where they came from, and makes a link from one starting file to another a link inside the workspace. After an
    error the workspace may still lead there: no worker may start in it.
    An environment profile takes no link in its starting folder: there links is False, and a second call with rest=False
    makes them once the environment is prepared. Returns the records of the person's running helpers, which it left out."""
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        if rest:
            from . import waysback  # it imports this module
            waysback.take_out(spec, workspace)
        return _OwnCopy(os.path.realpath(fixture), os.path.realpath(workspace), os.path.normpath(fixture), links, rest, fixture_leaves_out(spec)).walk()
    return []


class _OwnCopy:
    def __init__(self, fixture, workspace, typed, links, rest, leaves_out):
        self.fixture, self.workspace, self.typed = fixture, workspace, typed  # resolved; the fixture as the trial names it
        self.links, self.rest, self.leaves_out = links, rest, leaves_out
        self.made, self.repos = [], []   # (link, the text of the one it is a copy of); (folder, its copy), with a .git
        self.left = []   # see own_copy

    def walk(self):
        """Visits every folder of the workspace with the resolved folder it is a copy of. The copy followed
        links: relink puts them back."""
        # The third: a folder outside the fixture that a link leads to, and its copy.
        todo = [(self.fixture, self.workspace, None)]
        while todo:
            src, dst, self.linked = todo.pop()
            if self.rest and is_venv(dst):
                try:
                    self.venv(src, dst)
                except (OSError, shutil.Error) as exc:
                    raise RuntimeError(f"the starting files hold a Python environment ({src}) that ajx cannot give "
                                       f"the workspace a copy of its own of: {exc}") from exc
            if os.path.isfile(f"{dst}/HEAD") and os.path.isdir(f"{dst}/objects") and os.path.isdir(f"{dst}/refs"):
                parts = [entry for entry in os.scandir(dst) if entry.name not in ("objects", "refs", "worktrees")]
                # .git/hooks -> ../.githooks. Files and info stay copies: ajx writes in config and info/exclude, and not in a file
                # of the project.
                parts = [entry for entry in parts if not (entry.is_dir() and entry.name != "info" and os.path.islink(f"{src}/{entry.name}") and self.relink(f"{src}/{entry.name}", entry.path))]
                if self.rest:
                    with _unsafe(src):  # a .git folder, a bare repository
                        self.settle_git(src, dst, None, moved=False)
                        self.own_hooks(src, dst, os.path.dirname(dst))
                # Below it: single hooks, the repositories of submodules, also those not checked out, and worktrees that
                # a tool keeps there.
                todo += [(os.path.realpath(f"{src}/{entry.name}"), entry.path, self.linked) for entry in parts
                         if entry.is_dir(follow_symlinks=False)]
                continue
            # record: when that of a process of the person's was written, in this folder.
            record, entries = None, sorted(os.scandir(dst), key=lambda e: os.fsencode(e.name))
            for entry in entries:
                source = os.path.join(src, entry.name)
                if entry.name == ".git":
                    self.repos.append((src, dst))
                if entry.name == ".git" and not entry.is_dir():
                    if self.rest:
                        with _unsafe(source):
                            gitdir = git_dir_of(src)
                            self.git_file(src, dst)
                            self.own_hooks(gitdir, git_dir_of(dst), dst)
                elif os.path.islink(source):
                    if not self.relink(source, entry.path) and entry.is_dir():
                        target = os.path.realpath(source)
                        todo.append((target, entry.path, self.linked if _inside(target, self.fixture) else (target, entry.path)))
                elif entry.is_dir(follow_symlinks=False):
                    todo.append((source, entry.path, self.linked))
                elif self.rest and ownvars.LIST_NAME.search(entry.name):
                    ownvars.own_list(entry.path, (self.fixture, self.typed), self.workspace)
                if self.rest and entry.name == ".pdm-python" and not os.path.islink(entry.path):
                    self.pdm_python(src, dst, entry.path)
                plain = self.rest and not os.path.islink(entry.path) and entry.is_file()
                if self.rest and not entry.is_dir() and (f"{dst}/{entry.name}".endswith("/project/target/active.json") or entry.name == ".nrepl-port" and not tracked(source)):
                    self.leave(dst, entry.path)   # sbt's client, and what talks to a Clojure REPL, goes to the server that it names
                elif plain and entry.name == "kernel.json":
                    self.kernel(src, dst, entry.path)
                elif plain and helper_of(entry.path) and not tracked(source):
                    record = os.path.getmtime(entry.path)
                    self.leave(dst, entry.path)
                elif plain and server_of(entry.path) and not in_git(source):
                    record = os.path.getmtime(entry.path)
                    _rewrite(entry.path, f"{'pid: ' * (entry.name == 'puma.state')}{NO_PROCESS}\n")   # there still, for a [[setup]] that removes it
            for entry in entries if record is not None and dst != self.workspace else ():
                if PORT_NAME.search(entry.name) and os.path.isfile(entry.path) and not os.path.islink(entry.path) and abs(os.path.getmtime(entry.path) - record) < 60 \
                        and HELPER_PORT.fullmatch(small_text(entry.path)) and not tracked(os.path.join(src, entry.name)):
                    self.leave(dst, entry.path)
        self.settled()
        return sorted(self.left)

    def leave(self, folder, path):
        """Removes path, a file in a folder that may be read-only, and notes it."""
        self.left.append(os.path.relpath(path, self.workspace))
        mode = stat.S_IMODE(os.stat(folder).st_mode)
        os.chmod(folder, mode | 0o700)
        os.remove(path)
        os.chmod(folder, mode)

    def kernel(self, src, dst, path):
        """Points a Jupyter kernel that was made from the project's environment at the workspace's: a notebook would run the
        person's source. shortcut: such a kernel stops working when the workspace is archived."""
        text = small_text(path)
        paths, old, own = ownvars.PathMap(self.typed, self.workspace, lambda folder, names: ()), kernel_env(text), ""
        if not old or tracked(f"{src}/kernel.json"):
            return
        if paths.below(old) is None:   # the place that a link leads to, or one from before a copy by hand
            own = self.counterpart(os.path.realpath(old))
            while not own and dst != self.workspace and not (self.linked and src == self.linked[0]):
                src, dst = os.path.dirname(src), os.path.dirname(dst)
                if (name := same_venv(src, old)) and is_venv(f"{dst}/{name}"):
                    own = f"{dst}/{name}"

        def settled(m):
            try:
                said = json.loads(m[0])
            except ValueError:
                return m[0]
            now = paths.value(said)
            if own and _inside(now, old):
                now = own + now[len(old):]
            return m[0] if now == said else json.dumps(now)
        _rewrite(path, re.sub(r'"(?:[^"\\\n]|\\.)*"', settled, text))

    def settled(self):
        """Done when every link is in its place. A link gets the text it has in the starting files where that leads to the
        same thing, and git's index the times of the copied files: else git calls untouched files changed."""
        for path, text in self.made:
            there = os.path.dirname(path) + "/" + text
            if not os.path.isabs(text) and os.path.exists(path) and os.path.exists(there) and os.path.samefile(path, there):
                self.replace_by_link(path, text)
        for source, top in self.repos if self.links else ():
            if os.path.isfile(f"{source}/.git"):
                self.linked_hooks(source, top)
        if self.rest:
            for source, top in self.repos:
                self.tracked_caches(source, top)
            self.keep_times()   # before git notes them
        for _, top in self.repos if self.links else ():
            # No program of the project starts for this. shortcut: files with a filter (Git LFS) still look changed to `git diff-index`.
            named = ask_git(top, None, "", "config", "-z", "--name-only", "--get-regexp", r"^filter\..*\.(clean|process|required)$")[0].split("\0")
            off = [arg for name in named if name for arg in ("-c", name + ("=false" if name.endswith(".required") else "="))]
            lock = ask_git(top, None, "", "rev-parse", "--git-path", "index.lock")[0].strip()
            lock = lock and _resolve_from(top, lock)
            index = lock.removesuffix(".lock")
            times = [(path, os.stat(path)) for path in (index, os.path.dirname(index))] if os.path.exists(index) else ()
            ask_git(top, None, "", "-c", f"core.hooksPath={os.devnull}", *off, "update-index", "-q", "--refresh")
            if lock:   # it took too long
                with suppress(OSError):
                    os.remove(lock)
            for path, info in times:
                _set_time(path, info)

    def keep_times(self):
        """Gives what ajx wrote, removed or linked in the workspace the time that it has in the starting files, as a plain copy
        has it: make and the like compare times, also those of folders. What is newer in the starting files was changed there since."""
        todo = [self.workspace]
        while todo:
            path = todo.pop()
            with suppress(OSError):   # gone there, or not made of them
                info, link = os.lstat(path), os.path.islink(path)
                if stat.S_ISDIR(info.st_mode):
                    todo += paths_in(path)
                was = os.stat(self.fixture + path[len(self.workspace):], follow_symlinks=not link)   # the copy followed links
                if was.st_mtime_ns < info.st_mtime_ns:
                    _set_time(path, was)

    def tracked_caches(self, source, top):
        """Brings the files in __pycache__ that git tracks: the copy leaves those folders out, and git would call them
        deleted. What cannot be brought is said by git_checks.changed_by_the_copy."""
        for name in filter(None, ask_git(top, None, "", "ls-files", "-d", "-z")[0].split("\0")):
            folder, path, cache, other = os.path.dirname(name), f"{source}/{name}", False, False
            while folder:   # on the way to it: a folder of that name, another one that the copy leaves out
                if os.path.basename(folder) == "__pycache__":
                    cache = True
                elif self.leaves_out(os.path.dirname(f"{source}/{folder}"), [os.path.basename(folder)]):
                    other = True
                folder = os.path.dirname(folder)
            if cache and not other and os.path.isfile(path) and not os.path.islink(path):
                with suppress(OSError):
                    os.makedirs(os.path.dirname(f"{top}/{name}"), exist_ok=True)
                    shutil.copy2(path, f"{top}/{name}")

    def pdm_python(self, src, dst, path):
        """Points the Python that each pdm command works with at the workspace's environment: also when the file names
        that by the place that a link leads to, or by the one where it was before somebody copied the project."""
        python = os.path.normpath(small_text(path).strip())
        if not os.path.isabs(python) or "\0" in python:
            return
        rel = ownvars.PathMap(self.typed, self.workspace, None).below(python)
        own, env = "" if rel is None else self.workspace + rel, os.path.dirname(os.path.dirname(python))
        while not own:
            if is_venv(f"{dst}/{(name := same_venv(src, env))}") and name:
                own = f"{dst}/{name}/bin/{os.path.basename(python)}"
            if dst == self.workspace or self.linked and src == self.linked[0]:
                break
            src, dst = os.path.dirname(src), os.path.dirname(dst)
        if own:
            _rewrite(path, own)

    def counterpart(self, path):
        """The workspace's copy of the resolved path, "" for what was not copied."""
        for root, copied in (self.linked or (self.fixture, self.workspace), (self.fixture, self.workspace)):
            if _inside(path, root):
                return copied + path[len(root):]
        return ""

    def relink(self, source, path):
        """Makes `path`, the copy of what the link `source` leads to, a link again when the workspace has its own copy
        of that. Two copies are not one: a program in node_modules/.bin finds its files only through the link, and a
        package of the same project that is linked into node_modules would stay as it was before the worker's change.
        A link to a Python environment stays a copy: Python takes the paths in it as seen from the link."""
        text, info = os.readlink(source), os.lstat(path)
        folder = stat.S_ISDIR(info.st_mode)
        if not self.links or stat.S_ISLNK(info.st_mode) or is_venv(path):
            return False
        # The last place first. One step alone leads into a folder outside the fixture that was copied (npm link).
        step = os.path.normpath(os.path.join(os.path.dirname(source), text))
        at = step
        while at != self.fixture and _inside(at, self.fixture):
            if bazel_link(at) or mill_output(at):   # dist -> bazel-bin/dist: it leads nowhere until the tool builds here
                self.replace_by_link(path, os.path.relpath(step, os.path.dirname(source)))
                return True
            at = os.path.dirname(at)
        for target in (os.path.realpath(source), os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step)), step):
            own = self.counterpart(target)
            if not os.path.exists(target) or not os.path.samefile(source, target):
                continue  # ".." after a link: another place than it reads
            if not own or _inside(path, own) or not (os.path.isdir if folder else os.path.isfile)(own):
                continue  # left out of the copy
            self.made.append((path, text))
            self.replace_by_link(path, os.path.relpath(own, os.path.dirname(path)))
            return True
        return False

    def replace_by_link(self, path, link):
        """Puts a link in the place of path, also where the copied folders are read-only. The link has the time of the one that
        it is a copy of, and its folder keeps its own."""
        parent = os.path.dirname(path)
        info = os.stat(parent)
        mode = stat.S_IMODE(info.st_mode)
        os.chmod(parent, mode | 0o700)
        try:
            if os.path.isdir(path) and not os.path.islink(path):
                for folder, _, _ in os.walk(path):
                    os.chmod(folder, 0o700)
                shutil.rmtree(path)
            else:
                os.remove(path)
            os.symlink(link, path)
        finally:
            os.chmod(parent, mode)
        with suppress(OSError):
            _set_time(path, os.lstat(self.fixture + path[len(self.workspace):]))
        _set_time(parent, info)

    # ------------------------------------------------------------------ git

    def git_file(self, src, dst):
        """Replaces dst/.git, a file that names a repository elsewhere, by a copy of that repository: what
        the copy of a normal clone has."""
        file = os.path.join(dst, ".git")
        text = _read(file)
        if not text.startswith("gitdir:"):
            return
        gitdir = _resolve_from(src, text[len("gitdir:"):].strip())
        if not kept.is_repo(gitdir):   # `gitdir: /` would bring the whole disk
            # Broken for the person too. Written in full: seen from the workspace a relative path may lead to
            # another repository.
            _rewrite(file, f"gitdir: {gitdir}\n")
            return
        if _inside(gitdir, self.fixture):
            copied = self.workspace + gitdir[len(self.fixture):]
            if os.path.isdir(copied):
                _git_inside(copied, dst)
                return
        common = _git_common(gitdir)
        os.remove(file)
        if common == gitdir:  # a submodule, or `git init --separate-git-dir`
            # Submodules are copied where they are checked out.
            _copy_repo(gitdir, None, file, file, lambda rel: rel in ("worktrees", "modules"))
            self.settle_git(gitdir, file, "..", moved=True)
            return
        base, worktree = file, ".."
        if os.path.isdir(f"{common}/reftable"):
            # Branches and each worktree's HEAD are in binary tables that cannot be merged: keep both, as git does.
            base, worktree = os.path.join(file, "common"), "../.."
        only = None if os.path.basename(common).startswith(".") else GIT_SHARED
        _copy_repo(common, gitdir, base, file, lambda rel: GIT_OWN.fullmatch(rel) or rel in GIT_PRIVATE
                   or only and rel.split("/")[0] not in only)
        if base != file:
            Path(file, "commondir").write_text("common\n")
            self.settle_git(gitdir, file, "..", moved=True)  # its own config.worktree
        self.settle_git(common, base, worktree, moved=True)

    def own_hooks(self, gitdir, dst, top):
        """Makes core.hooksPath in dst, the copy of the repository gitdir with its files in top, lead to the workspace's own
        folder. Git says what the setting is: it can stand in any file. A hooks folder that is elsewhere stays
        (outside_links.warnings)."""
        place, origin = hooks_path(dst)
        what, rel = hooks_in(place, gitdir, self.fixture) if place else ("", "")
        if not what or origin == IN_SHELL or _inside(os.path.realpath(place), self.workspace):
            return
        common, real = _git_common(dst), os.path.realpath(dst)
        problem = ask_git(dst, time.monotonic() + 20, "", f"--git-dir={dst}", "rev-parse", "--git-dir")[1]
        if problem or not _inside(real, self.workspace) or not _inside(common, self.workspace):
            return   # git takes it for no repository, or a file in it (commondir) names one of the person's: nothing is written there
        own = {"git": common, "fixture": self.workspace, "checkout": top}[what] + rel
        if not _inside(os.path.realpath(own), self.workspace):   # a bare repository has no files around it
            own = os.path.join(common, "hooks")
        elif what == "checkout" and not os.path.isdir(own) and os.path.isdir(place):
            # Not in this checkout: the hooks still run, from a copy that git does not list.
            _hooks_folder(place, own, rel, os.path.join(common, "info", "exclude"))
        if not _inside(os.path.realpath(origin), common) and not _inside(os.path.realpath(origin), real):
            # The person's own file, or one of the project: a setting that comes after it.
            origin = os.path.join(common, "config")
            Path(origin).touch()
            _rewrite(origin, _read(origin) + "\n[core]\n\thooksPath = x\n")
        with suppress(FileNotFoundError):
            os.remove(origin + ".lock")   # of a git that was at work in the starting files
        ask_git(dst, time.monotonic() + 20, "", "config", "-f", origin, "--replace-all", "core.hooksPath", own)

    def linked_hooks(self, src, top):
        """For a worktree or submodule src whose repository, elsewhere, has its hooks folder or a hook as a link to a folder that
        the repository has its files in (.git/hooks -> ../.githooks). In top, its copy, the link leads to the workspace's own: a hook
        finds its scripts from there. It stays a copy where a hook would no longer run, for the workspace's own is not there or not
        executable, and as what is elsewhere does. walk has done this for a repository inside the starting files."""
        gitdir, copied = git_dir_of(src), git_dir_of(top)
        if not gitdir or not copied or _inside(_git_common(gitdir), self.fixture) or not _inside(_git_common(copied), self.workspace):
            return
        hooks = [os.path.basename(path) for path in paths_in(f"{_git_common(gitdir)}/hooks")]
        for name in ("hooks", *(f"hooks/{hook}" for hook in hooks)):
            source, path = f"{_git_common(gitdir)}/{name}", f"{_git_common(copied)}/{name}"
            if not os.path.islink(source) or not os.path.lexists(path):
                continue
            what, rel = hooks_in(os.path.realpath(source), gitdir, self.fixture)
            folder = {"fixture": self.workspace, "checkout": top}.get(what)
            own, whole = f"{folder}{rel}", os.path.isdir(path) and not os.path.islink(path)
            if not folder or not os.path.exists(own) or os.path.isdir(own) != whole or not _inside(os.path.realpath(own), self.workspace) \
                    or not all(_runs(source + part, own + part) for part in ([f"/{hook}" for hook in hooks] if whole else [""])):
                continue
            self.replace_by_link(path, os.path.relpath(own, os.path.dirname(path)))
            if whole:
                return

    def settle_git(self, src, dst, worktree, moved):
        """Makes the settings of dst, the copy of the repository src, describe the copy: its files are
        in the workspace, and an object store it borrows from is still found. moved: dst has another place in the
        workspace than src has in the fixture, and its files are in worktree (seen from dst). Where no setting
        leads elsewhere, as in a normal clone, nothing is written."""
        for name in ("config", "config.worktree"):
            path = os.path.join(dst, name)
            if not os.path.exists(path):
                continue
            text = _read(path)
            def change(key, value):
                if key == "bare":
                    return "false" if moved and value.lower() != "false" else None
                value = value.strip('"')
                place, to = os.path.normpath(os.path.join(dst, value)), worktree
                if not moved:
                    to = (os.path.relpath(self.workspace + place[len(self.fixture):], dst)
                          if os.path.isabs(value) and _inside(place, self.fixture) else "..")
                odd = any(c in value for c in '\\"#;')
                if not moved and not odd and not os.path.exists(place):
                    return None  # git cannot work there either: a repository kept as test data stays as it is
                if (place != os.path.normpath(os.path.join(dst, to)) and (moved or not _inside(place, self.workspace))
                        or odd):
                    return to
                return None
            settled = _settle_core(text, change)
            if settled != text:
                _rewrite(path, settled)
        # A worktree that is not in the workspace is the person's: `git worktree repair` would take it over.
        trees = os.path.join(dst, "worktrees")
        for name in os.listdir(trees) if os.path.isdir(trees) else ():
            if not os.path.isdir(f"{trees}/{name}"):
                continue
            back = os.path.join(src, "worktrees", name, "gitdir")
            if os.path.isfile(back):
                back = _read(back).strip()
                place = os.path.dirname(_resolve_from(os.path.join(src, "worktrees", name), back))
                if _inside(place, self.fixture) and os.path.isfile(self.workspace + place[len(self.fixture):] + "/.git"):
                    continue
                if not os.path.isdir(place):
                    continue  # of nobody: a repository kept as test data stays as it is
            shutil.rmtree(f"{trees}/{name}")
        path = os.path.join(dst, "objects", "info", "alternates")
        if os.path.exists(path):
            text = _read(path)
            lines = text.split("\n")
            for i, line in enumerate(lines):
                if line and line[0] not in '/#"' and (moved or not os.path.isdir(os.path.join(dst, "objects", line))):
                    full = os.path.normpath(os.path.join(src, "objects", line))
                    lines[i] = full if os.path.isdir(full) else line
            if "\n".join(lines) != text:
                _rewrite(path, "\n".join(lines))

    # ------------------------------------------------------------------ Python environments

    def venv(self, src, dst):
        """Makes the programs and activate scripts in dst/bin use dst: they hold the full path of the
        environment they were made for. A program finds its Python beside itself and activate looks for the
        environment, so both still work where the workspace is archived or mounted."""
        self.editable(src, dst)
        folder = os.path.join(dst, "bin")
        if not os.path.isdir(folder):
            return
        mode = stat.S_IMODE(os.stat(folder).st_mode)
        os.chmod(folder, mode | 0o700)
        try:
            self.venv_bin(src, dst, folder)
        finally:
            os.chmod(folder, mode)

    def editable(self, src, dst):
        """Makes a package that was installed to be edited (`pip install -e .`, `uv sync`) come from the workspace. Such
        an install is the full path of the project's source in site-packages: a check would import the person's own
        code and never the worker's. The path is written as seen from the file, so it holds where the workspace is
        archived."""
        # An environment that was copied by hand into the starting files names the project it was made in.
        made = venv_made_at(src, os.path.relpath(dst, self.workspace))

        def own(path):
            if not os.path.isabs(path) or "\0" in path:   # of a damaged file
                return ""
            if copied := self.counterpart(os.path.realpath(path)):
                return copied
            path = os.path.normpath(path)
            copied = self.workspace + path[len(made):]
            return copied if made and _inside(path, made) and (os.path.exists(copied) or imported(copied)) else ""
        for file in site_files(dst):
            site, code, before = os.path.dirname(file), file.endswith(".py"), _read(file)

            def literal(m):
                copied = own(m[1] or m[2])
                if not copied:
                    return m[0]
                if not code:
                    # shortcut: a line of code in a .pth file does not know its file, so it holds only until the archive.
                    return repr(copied)
                return f"__import__('os').path.abspath(__file__ + {'/../' + os.path.relpath(copied, site)!r})"
            lines = before.split("\n")
            for i, line in enumerate(lines):
                path = line.rstrip(" \t\r")
                if code or line.startswith(("import ", "import\t")):
                    lines[i] = ABS_LITERAL.sub(literal, line)
                elif copied := own(path):
                    # An egg-link in full: pip compares it, as text, with the full path of what is installed.
                    lines[i] = (copied if file.endswith(".egg-link") else os.path.relpath(copied, site)) + line[len(path):]
            if "\n".join(lines) != before:
                _rewrite(file, "\n".join(lines))

    def venv_bin(self, src, dst, folder):
        rel = os.path.relpath(dst, self.workspace)
        mark = "# ajx: the environment of workspace " + os.path.basename(self.workspace)
        own = os.path.join(self.fixture, rel) if rel != "." else self.fixture
        roots = {src, own}  # the names the scripts have for the environment they were made for
        texts = {}
        for name in sorted(os.listdir(folder)):
            path, source = os.path.join(folder, name), os.path.join(src, "bin", name)
            if name.startswith("python") and os.path.islink(source) and not os.path.isdir(path):
                # The interpreter as a link again, as the environment has it: a copied one does not always find
                # its library.
                link = os.readlink(source)
                if os.path.basename(link) != link:
                    link = os.path.join(_resolve_from(f"{src}/bin", os.path.dirname(link)), os.path.basename(link))
                    if _inside(link, self.fixture):
                        link = os.path.relpath(self.workspace + link[len(self.fixture):], folder)
                os.remove(path)
                os.symlink(link, path)
                continue
            info = os.lstat(path)
            if not stat.S_ISREG(info.st_mode) or info.st_size > 1 << 20:
                continue  # a compiled program
            text = _read(path)
            if "\0" in text:
                continue
            texts[path] = text
            if name == "activate":
                roots |= {name for _, value in _VENV_ASSIGN.findall(text) if os.path.isabs(value) for name in (value, value.replace("'\"'\"'", "'"))}
            m = _VENV_SHEBANG.match(text) or _VENV_EXEC.match(text)
            if m and (os.path.realpath(m[1]) == src or os.path.normpath(m[1]) == own):
                roots.add(m[1])
        roots |= {root.replace("'", "'\"'\"'") for root in roots}   # as a shell takes it between '
        longest = "|".join(re.escape(root) for root in sorted(roots, key=len, reverse=True))
        old = re.compile(rf"(?:{longest})(?=[^\w.-]|\Z)", re.ASCII)

        def named(text):
            return old.sub(lambda _: dst, text)
        for path, before in texts.items():
            # What is only named (activate.csh, activate.fish) is named in full: these cannot look for themselves.
            text = named(before)
            if os.path.basename(path) == "activate" and text != before:
                text = (mark + r"""
if [ -n "${BASH_SOURCE:-}" ]; then _ajx_venv=$(CDPATH= cd -- "$(dirname -- "$BASH_SOURCE")/.." && pwd)
elif [ -n "${ZSH_VERSION:-}" ]; then eval '_ajx_venv=${(%):-%x}'; _ajx_venv=$(CDPATH= cd -- "$(dirname -- "$_ajx_venv")/.." && pwd)
else
    _ajx_venv=""" + _quoted(dst) + """; _ajx_dir=$PWD
    while ! grep -qsF """ + _quoted(mark) + """ "$_ajx_venv/bin/activate"; do
        if [ -z "$_ajx_dir" ]; then echo "activate: change to the workspace of this environment first" >&2; return 1; fi
        _ajx_venv=$_ajx_dir/""" + _quoted(rel) + """; _ajx_dir=${_ajx_dir%/*}
    done
fi
""" + _VENV_ASSIGN.sub(lambda m: m[1] + '"$_ajx_venv"', text))
            m = _VENV_SHEBANG.match(before)
            again = None if m else _VENV_EXEC.match(before)  # the second kind has its own ending
            m = m or again
            if m and is_venv(m[1]):
                made = os.path.realpath(m[1])
                if made == src or os.path.normpath(m[1]) == own:
                    made = own
                if _inside(made, self.fixture):  # else a program of an environment elsewhere, as pipx makes
                    theirs = self.workspace + made[len(self.fixture):] + "/bin/"
                    python = theirs + (m[2] if os.path.isfile(theirs + m[2]) else "python")
                    body = before[m.end():]
                    if (not again and _VENV_TEXT_FIRST.match(body) and " " not in python
                            and len(os.fsencode(python)) < 250):
                        # shortcut: such a program stops working when the workspace is archived.
                        text = f"#!{python}{m[3]}\n" + named(body)
                    else:
                        rest = m[3] if again else m[3] + ' "$0" "$@"\n\' \'\'\''
                        text = _VENV_BESIDE + os.path.relpath(python, folder) + rest + "\n" + named(body)
            if text != before:
                _rewrite(path, text)


@contextmanager
def _unsafe(repository):
    try:
        yield
    except (OSError, shutil.Error) as exc:
        raise RuntimeError(f"the starting files hold a git repository ({repository}) that ajx cannot give the workspace "
                           "a copy of its own of; without one the worker's git commands would change yours: "
                           f"{exc}") from exc


def _git_inside(copied, dst):
    """Points dst/.git at copied, the workspace's own copy of the repository it named."""
    file = os.path.join(dst, ".git")
    if os.path.isfile(f"{copied}/gitdir"):  # a worktree: git keeps the way back too
        _rewrite(f"{copied}/gitdir", file + "\n")
    _rewrite(file, f"gitdir: {os.path.relpath(copied, dst)}\n")


ABS_LITERAL = re.compile(r"""'(/[^'\\\n]*)'|"(/[^"\\\n]*)\"""")  # a full path as Python writes it into a program


def site_entries(venv):
    """The paths of what is in an environment's site-packages."""
    for version in paths_in(os.path.join(venv, "lib")):
        for site in ("site-packages", "dist-packages") if os.path.basename(version).startswith(("python", "pypy")) else ():   # the second is Debian's
            yield from paths_in(os.path.join(version, site))


def paths_in(folder):
    """The paths of what is in a folder, none for one that cannot be read."""
    try:
        return [os.path.join(folder, name) for name in sorted(os.listdir(folder), key=os.fsencode)]
    except (OSError, ValueError):   # a NUL in the name
        return []


def site_files(venv):
    """The files in an environment's site-packages that say where an editable install has its source: path files, and
    the finders that setuptools, hatch, pdm, meson-python and scikit-build write."""
    for path in site_entries(venv):
        name = os.path.basename(path)
        if (name.endswith((".pth", ".egg-link")) or name.endswith(".py") and "editable" in name) and os.path.isfile(path) and not os.path.islink(path):
            yield path


def site_links(venv):
    """Where links in an environment's site-packages lead (`flit install --symlink`)."""
    return [to for to in (link_target(path) for path in site_entries(venv) if os.path.islink(path)) if imported(to)]


def link_target(path):
    """Where a link leads, one step."""
    return os.path.normpath(os.path.join(os.path.realpath(os.path.dirname(path)), os.readlink(path)))


def imported(path):
    """What Python imports from path: a folder, a file .py or .so, or the module that a finder of setuptools names without its
    ending. "" for nothing."""
    if os.path.isdir(path) or path.endswith((".py", ".so")) and os.path.exists(path):
        return path
    if os.path.isfile(path + ".py"):
        return path + ".py"
    return next((p for p in paths_in(os.path.dirname(path)) if p.startswith(path + ".") and (p.endswith(".so") or p == path + ".pyc")), "")


def small_text(path):
    try:
        if os.path.isfile(path) and os.path.getsize(path) <= 8 << 20:
            return _read(path)
    except OSError:
        pass
    return ""


def made_at(place, rel):
    """The project's folder at the time when its part rel was at place."""
    place = os.path.normpath(place)
    if rel == ".":
        return place
    return place[:-len(rel) - 1] if os.path.isabs(place) and place.endswith("/" + rel) else ""


def venv_made_at(folder, rel):
    """made_at for a Python environment, which names its place in its activate script."""
    places = (value.replace("'\"'\"'", "'") for _, value in _VENV_ASSIGN.findall(small_text(f"{folder}/bin/activate")) if os.path.isabs(value))
    return next(filter(None, (made_at(place, rel) for place in places)), "")


# A server that runs keeps its process id in such a file: a start in the copy would say that it runs already, and a stop
# there would end the person's.
PID_FILE = re.compile(r"(?:(?:\A|\.)(?i:pid)(?:\.oldbin|\.\d+)?|\Amongod\.lock|\Apuma\.state|\ARUNNING_PID)\Z", re.A)
NO_PROCESS = 999999999   # no system gives such a number


def server_of(path, wrote=False):
    """The living process that the file names, 0 for none. wrote: only one that began before the file was written."""
    # shortcut: a number of the person's own in such a file counts too, when a process has it by chance.
    m = re.match(r"(?:(?:---\n)?pid:)?[ \t]*([0-9]{1,9})[ \t\r]*(?:\n|\Z)", small_text(path), re.A) if PID_FILE.search(os.path.basename(path)) else None
    with suppress(OSError):
        at = wrote and datetime.datetime.fromtimestamp(int(os.path.getmtime(path)), datetime.timezone.utc).isoformat()
        return int(m[1]) if m and int(m[1]) > 1 and same_process({"pid": m[1], "at": at}) else 0
    return 0


# A helper that a tool keeps running for the project (mypy's daemon, eslint_d, shadow-cljs, Mill) writes down how it is reached. With a
# copy of that record the tool in the workspace asks the person's helper, which works in the person's folder: broken work passes there. No
# tool needs a name here: the record holds the number of a process that lived when it was written and lives still.
HELPER_KEY = re.compile(r'"(?:(?:\w*(?:_p|P)|p)(?:id|ID)|PID|(?:\w*_)?[pP]rocess_?[iI]d|\w+ProcessId)"\s*:\s*"?([0-9]{1,9})"?\s*[,}]', re.A)
# Where it is reached; an object with a pid alone is a record too, other JSON with a pid can be the person's own notes.
HELPER_PLACE = re.compile(r'[_"](?:port|sock|socket|socketPath|socket_path|address|connection|connection_\w+|endpoint|pipe)"\s*:|[a-z](?:Port|Socket|Address|Endpoint)"\s*:|\A\{[^,]*\}\Z', re.A)
HELPER_NAME = re.compile(r"(?i:pid|process|daemon|server|lock)", re.A)
PORT_NAME = re.compile(r"(?:\A|[^A-Za-z])(?i:port)\Z|[a-z]Port\Z", re.A)
HELPER_PORT = re.compile(r"(?:\S*:)?(?:[1-9][0-9]{3}|[1-5][0-9]{4}|6[0-5][0-9]{3})\s*", re.A)   # all that a file beside it holds


def helper_of(path):
    """The process whose record the file at path is, 0 for none: one small JSON object that names its id, or a line of at most four
    words with a port among them or in a file whose name tells, its id among them, from the time when it began: another number is that of a living process by chance too.
    shortcut: a record of another form, one written anew later, or with a port alone, is not seen; add its file name beside .nrepl-port
    when a tool has one."""
    if not os.path.isfile(path) or os.path.islink(path) or not 0 < os.path.getsize(path) <= 4096:
        return 0
    text = small_text(path).strip(" \t\r\n")
    if text.startswith("{"):
        if not HELPER_PLACE.search(text):
            return 0
        with suppress(ValueError, RecursionError):
            return next((int(pid) for pid in HELPER_KEY.findall(text) if _began_with(int(pid), path) and json.loads(text, parse_constant=int)), 0)   # int: NaN is no JSON
        return 0
    words = re.findall(r"[^ \t]+", text)
    named = HELPER_NAME.search(os.path.basename(path))
    if len(words) > 4 or "\n" in text or PID_FILE.search(os.path.basename(path)) or not named and (len(words) < 3 or not any(map(HELPER_PORT.fullmatch, words))):
        return 0   # a number alone can be anything
    return next((int(word) for word in words if re.fullmatch("[0-9]{3,18}", word) and int(word) > 100 and _began_with(int(word), path)), 0)   # in a container each small number is a process


# A start script of the person's own notes its servers in a form of its own: .pids with a line for each, run/api with a bare number,
# api_PID=123, {"api": 123, "web": 456}. Its stop script in the copy would end them. Only a process that works in the project tells
# such a number from any other. shortcut: the copy keeps such a note as it is, for small numbers are those of processes by chance too; starting_files names it.
_SAID_PID = re.compile(r"(?:(?:\A|[^A-Za-z])pids?|[a-z]P(?:id|ID)s?|PID[sS]?|[pP]rocess_?[iI]ds?)[^\w\n]{1,5}(?:[0-9]+[^\w\n]{1,5})*\Z", re.A)   # before the number
_NAMES_PIDS = re.compile(r"(?:\A|[^a-z])pids?(?:\.(?:txt|json|ya?ml|toml|env|list))?\Z", re.A | re.I)


def working_in(folder):
    """The numbers of the processes that work in folder, the project, and of their groups (`kill -- -123`), each with one such process.
    shortcut: a server that works outside the project, or that left it (a daemon in "/"), is not seen."""
    from .worker_owner import process_start
    pids, groups = [pid for pid in _processes_in(folder) if pid > 1 and pid != os.getpid()], {}
    for pid in pids:
        with suppress(OSError):
            group = os.getpgid(pid)
            if group > 1 and group != os.getpgrp() and not same_process({"pid": group}):   # who began it has ended
                groups[group] = min(groups.get(group, pid), pid, key=lambda one: process_start(one)[1])   # a server starts its children anew
    return groups | {pid: pid for pid in pids}


def _processes_in(folder):
    if sys.platform == "darwin":
        import ctypes
        from . import worker_owner
        info = ctypes.create_string_buffer(2352)   # struct proc_vnodepathinfo, pvi_cdir
        for pid in worker_owner._all_pids() or ():
            if worker_owner._calls().proc_pidinfo(pid, 9, 0, info, 2352) == 2352 and _inside(os.fsdecode(info.raw[152:1176].split(b"\0")[0]), folder):
                yield pid
        return
    with suppress(OSError):
        for name in filter(str.isdigit, os.listdir("/proc")):
            with suppress(OSError):
                if _inside(os.readlink(f"/proc/{name}/cwd"), folder):
                    yield int(name)


def servers_in(path, rel, working):
    """The first number of a process that works in the project in the small file rel at path, 0 for none. The file must call one a pid,
    hold nothing but such numbers, or few with one that is too large for a port or whose process had just begun."""
    from .waysback import PAST_FILES  # it imports this module
    if not working or not os.path.isfile(path) or os.path.getsize(path) > 4096 or PAST_FILES.search(rel) or "/node_modules/" in f"/{rel}":
        return 0
    text, at = small_text(path), datetime.datetime.fromtimestamp(int(os.path.getmtime(path)), datetime.timezone.utc).isoformat()
    numbers = list(re.finditer("[0-9]+", text))
    if not any(int(m[0][:19]) in working for m in numbers):   # most files: the rest is slow
        return 0
    first, sure, every = 0, False, True
    for m in numbers:
        if re.match(r"[\w.]", text[:m.start()][-1:], re.A) or re.match(r"\.?\w|-", text[m.end():m.end() + 2], re.A):
            continue
        pid, said = int(m[0][:19]), bool(_NAMES_PIDS.search(os.path.basename(path)) or _SAID_PID.search(text[text.rfind("\n", 0, m.start()) + 1:m.start()]))
        if pid not in working or m[0][0] == "0" or pid <= 100 and not said or not same_process({"pid": working[pid], "at": at}):
            every = False   # in a container each small number is a process
            continue
        first = first or pid
        sure = sure or said or len(numbers) <= 40 and (pid > 65535 or _began_with(working[pid], path))
    return first if (sure or every) and "\0" not in text else 0


def _began_with(pid, path):
    """Whether the file is from the first minutes of the process, which still runs and which the person may end: none of the system,
    whose numbers are low, and not ajx itself."""
    from .worker_owner import process_start
    wrote = os.path.getmtime(path)
    at = datetime.datetime.fromtimestamp(int(wrote), datetime.timezone.utc).isoformat()
    if pid < 2 or pid >= 1 << 31 or pid == os.getpid() or not same_process({"pid": pid, "at": at}):
        return False
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    began, since = process_start(pid)
    return bool(began) and since - 2 < wrote < since + 300


def kernel_env(text):
    """The Python environment that the text of a kernel.json names, "" for none."""
    try:
        for word in json.loads(text)["argv"]:
            if "\0" in word:   # of a damaged file
                continue
            if os.path.isabs(word) and re.search(r"/(?:bin|Scripts)/python[0-9.]*\Z", word):
                return os.path.dirname(os.path.dirname(os.path.normpath(word)))
            m = re.search(r"""(/[^\s"'`;]*?)/bin/(?:python[0-9.]*|activate)(?:[\s"'`;]|\Z)""", word, re.A)   # in a command
            if m and is_venv(m[1]):
                return os.path.normpath(m[1])
        return ""
    except (ValueError, TypeError, KeyError, RecursionError):
        return ""


def tracked(path):
    """Whether git has the file, changed or not, or cannot tell."""
    return listed(os.path.realpath(path))


def listed(path):
    """tracked for a link itself."""
    folder, name = os.path.split(path)
    said, problem = ask_git("/", None, "", "-C", folder, "--literal-pathspecs", "ls-files", "--", name)
    return bool(said) or problem in ("owner", "time")


def in_git(path):
    """Whether the last commit has the file just as it is: the index can hide a change. From "/", for ask_git looks for no repository above its folder."""
    folder, name = os.path.split(os.path.realpath(path))
    return ask_git("/", None, "", "-C", folder, "cat-file", "blob", f"HEAD:./{name}")[0] == small_text(path)


def same_venv(folder, env):
    """The name in folder of the Python environment env, or of the copy of env that was made with the folder by hand; "" for none."""
    for path in [os.path.join(folder, os.path.basename(env)), *filter(os.path.islink, paths_in(folder))]:
        name = os.path.basename(path)
        if name and is_venv(path) and (os.path.realpath(env) == os.path.realpath(path) or name == os.path.basename(env) and venv_made_at(path, name) == os.path.dirname(env)):
            return name
    return ""


def _runs(persons, own):
    """Whether git runs the hook own wherever it runs the person's: it skips one that is not executable."""
    return os.path.exists(own) and (not os.path.exists(persons) or not os.stat(persons).st_mode & 0o111 or bool(os.stat(own).st_mode & 0o111))


def _set_time(path, info):
    """Gives path, a link itself too, the time of info."""
    with suppress(OSError):
        os.utime(path, ns=(info.st_mtime_ns, info.st_mtime_ns), follow_symlinks=False)


def is_venv(folder):
    return os.path.isfile(f"{folder}/pyvenv.cfg") or os.path.isdir(f"{folder}/conda-meta")


_SECTION = re.compile(r"^\ufeff?[ \t]*\[([^\]\n]*)\]", re.M)
_CORE = re.compile(r"^(\ufeff?[ \t]*(?:\[[^\]\n]*\][ \t]*)?)(worktree|bare)[ \t]*(?:=((?:\\\r?\n|\\.|[^\\\n])*))?$",
                   re.I | re.M | re.A)


def _hooks_folder(place, own, name, exclude):
    """Copies the hooks folder place to own and names it (name, in the repository) in exclude. Without what the person cannot
    read, and without a link to a folder around it. What fails here stops no attempt: a hook does not run then."""
    def leave_out(rel):
        path = os.path.join(place, rel)
        return _inside(os.path.realpath(place), os.path.realpath(path)) or not os.access(path, os.R_OK)
    with suppress(OSError):
        _copy_into(place, own, leave_out)
    with suppress(OSError):
        os.makedirs(os.path.dirname(exclude), exist_ok=True)
        Path(exclude).touch()
        _rewrite(exclude, _read(exclude) + f"\n{name}/\n")


def _git_common(gitdir):
    """The repository that the worktree's own folder gitdir belongs to; any other is its own."""
    return _resolve_from(gitdir, _read(f"{gitdir}/commondir").strip()) if os.path.isfile(f"{gitdir}/commondir") else gitdir


def git_dir_of(top):
    """The folder of the repository that has its files in top, "" for none."""
    repo = os.path.join(top, ".git")
    if os.path.isfile(repo) and os.access(repo, os.R_OK):
        text = _read(repo)
        repo = _resolve_from(top, text.removeprefix("gitdir:").strip()) if text.startswith("gitdir:") else ""
    return os.path.realpath(repo) if os.path.isdir(repo) else ""


def ask_git(top, until, given, *args):
    """What a git command prints in the repository at top, given up at `until` (None: in 20 seconds), and what kept it from its end: "" for nothing, "none" for no
    repository, "owner", "time" or "unread". In the person's repository it only reads. It fetches nothing for a partial clone. Before the
    command can stand GIT_INDEX_FILE=<another index>."""
    env = {k: v for k, v in os.environ.items() if not re.fullmatch("GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)", k)}   # a hook's
    env |= {"GIT_NO_LAZY_FETCH": "1", "GIT_OPTIONAL_LOCKS": "0", "GIT_ALLOW_PROTOCOL": "none", "GIT_CEILING_DIRECTORIES": os.path.dirname(top), "LC_ALL": "C"}
    if args[0].startswith("GIT_INDEX_FILE="):
        env["GIT_INDEX_FILE"], args = args[0].partition("=")[2], args[1:]
    try:
        done = subprocess.run(["git", "-c", "core.fsmonitor=false", *args], cwd=top, env=env, input=given if isinstance(given, bytes) else given.encode(), capture_output=True,
                              timeout=20 if until is None else max(0, until - time.monotonic()))
    except subprocess.TimeoutExpired as slow:
        return os.fsdecode(slow.stdout or b""), "time"
    except OSError:
        return "", "unread"
    foreign = b"dubious ownership" in done.stderr or b"unsafe repository" in done.stderr
    return os.fsdecode(done.stdout), "owner" if foreign else "none" if b"not a git repository" in done.stderr or b"invalid gitfile" in done.stderr else "unread" if done.returncode or b"error: Could not read" in done.stderr else ""   # diff-tree goes on without a tree that is not here


IN_SHELL = "command line:"   # the origin of a setting in GIT_CONFIG_COUNT: it wins over each file


def hooks_path(gitdir):
    """The full path that git takes core.hooksPath for in the repository gitdir, "" for none, and the file that sets it."""
    if not gitdir:
        return "", ""
    said, _ = ask_git(gitdir, time.monotonic() + 20, "", f"--git-dir={gitdir}", "config", "--show-origin", "-z", "--path", "--get", "core.hooksPath")
    origin, _, place = said.removesuffix("\0").partition("\0")
    return (os.path.normpath(place), origin.removeprefix("file:")) if os.path.isabs(place) else ("", "")


def hooks_in(place, gitdir, fixture):
    """In what the hooks folder place of the repository gitdir lies that the workspace has a copy of: "git", the repository;
    "fixture"; "checkout", a folder that the repository has its files in, a worktree's too. And the path in it."""
    common = _git_common(gitdir)
    for path in (place, os.path.realpath(place)):   # the folder, or the way to it, may be a link
        for what, folder in (("git", common), ("fixture", fixture)):
            if _inside(path, folder):
                return what, path[len(folder):]
        top = path
        while top != os.path.dirname(top) and not git_dir_of(top):
            top = os.path.dirname(top)
        if (repo := git_dir_of(top)) and _git_common(repo) == common:
            return "checkout", path[len(top):]
    return "", ""


def _settle_core(text, change):
    """Gives core.worktree and core.bare in the text of a git config the values that change(key, value)
    returns; None leaves one as it is."""
    def settle(m):
        sections = _SECTION.findall(text[:m.end(1)])
        key = m[2].lower()
        value = change(key, (m[3] or "").strip()) if sections and sections[-1].strip().lower() == "core" else None
        return m[0] if value is None else f"{m[1]}{key} = {value}"
    return _CORE.sub(settle, text)


# The two first lines pip and uv write into a program in bin/; the second kind is for a long path.
_VENV_SHEBANG = re.compile(r"#!(/[^\n]*?)/bin/(python[\w.]*)([^\n]*)\n", re.A)
_VENV_EXEC = re.compile(r"#!/bin/sh\n'''exec' \"?(/[^\n\"]*?)/bin/(python[\w.]*)\"?([^\n]*)\n", re.A)
_VENV_BESIDE = "#!/bin/sh\n'''exec' \"$(dirname -- \"$(realpath -- \"$0\")\")\"/"
# A program that needs its first line or its docstring where it is: _VENV_BESIDE is a text to Python.
_VENV_TEXT_FIRST = re.compile(r"""(?:[ \t\f]*#[^\n]*coding[:=]|(?:[ \t\f]*(?:#[^\n]*)?\r?\n)*[rRuU]?["'])""")
# VIRTUAL_ENV in the activate script of venv, virtualenv and uv.
_VENV_ASSIGN = re.compile(r"""^([ \t]*(?:export[ \t]+)?VIRTUAL_ENV=)["']?(.*?)["']?[ \t]*$""", re.M)


def _quoted(text):
    return "'" + text.replace("'", "'\\''") + "'"


def _read(path):
    # Byte for byte: a config or script may hold any encoding and line end.
    with open(path, encoding="utf-8", errors="surrogateescape", newline="") as handle:
        return handle.read()


def _rewrite(path, text):
    """Replaces the text of a copied file, which may be read-only, and keeps its mode."""
    mode = stat.S_IMODE(os.stat(path).st_mode)
    os.chmod(path, mode | 0o200)
    with open(path, "w", encoding="utf-8", errors="surrogateescape", newline="") as handle:
        handle.write(text)
    os.chmod(path, mode)


def _resolve_from(folder, path):
    path = os.path.join(folder, path)
    return os.path.normpath(path) if "\0" in path else os.path.realpath(path)   # of a damaged file


def _copy_repo(common, gitdir, base, file, leave_out):
    """Copies the repository common to base and, for a worktree, its own part gitdir to file. The person may
    commit meanwhile, so what names objects is copied before the objects, and a file that went away (a
    repack) means one more try."""
    def passing(rel):  # files of a git command that is at work
        name = rel.split("/")[-1]
        return name.startswith("tmp_obj_") or name.endswith(".lock")
    for left in (2, 1, 0):
        try:
            # A folder with a .git of its own is one more worktree, put there by a tool.
            _copy_into(common, base, lambda rel: rel == "objects" or os.path.lexists(f"{common}/{rel}/.git")
                       or passing(rel) or leave_out(rel))
            if gitdir:  # a submodule of the worktree is copied where it is checked out
                _copy_into(gitdir, file, lambda rel: rel in ("commondir", "gitdir", "locked", "modules") or passing(rel))
            _copy_into(f"{common}/objects", f"{base}/objects", passing)
            return
        except (OSError, shutil.Error):
            if not left:
                raise


def _copy_into(src, dst, leave_out):
    """Adds the files of src to dst. leave_out takes a path below src. A socket or a pipe (git's file monitor
    keeps one) is not copied."""
    def ignore(folder, names):
        rel = os.path.relpath(folder, src)
        out = []
        for name in names:
            if leave_out(name if rel == "." else f"{rel}/{name}"):
                out.append(name)
                continue
            if os.path.islink(os.path.join(folder, name)) and not os.path.exists(os.path.join(folder, name)):
                out.append(name)  # a link that leads nowhere, for example to a hook that is gone
                continue
            mode = os.stat(os.path.join(folder, name)).st_mode
            if not (stat.S_ISREG(mode) or stat.S_ISDIR(mode)):
                out.append(name)
        return out

    def copy(source, target):
        if os.path.lexists(target):
            os.remove(target)  # the shared HEAD, when the worktree's own follows
        return util.copy_file(source, target)
    shutil.copytree(src, dst, dirs_exist_ok=True, ignore=ignore, copy_function=copy)


# ------------------------------------------------------------------ the worker's variables

def own_env(spec, workspace, env, inherits, drop=()):
    """Adds to env, the variables of a command that works in workspace, what keeps git and pip there. Git does
    not look for a repository above the workspace: with a workspace_root inside a repository it would take the
    person's. A Python environment on the PATH that was copied along is the copy; `inherits` says that the
    command gets the person's variables, but for those in `drop`: what they name in the starting files is the copy too
    (ownvars)."""
    def value(name):
        return env.get(name, os.environ.get(name, "") if inherits else "")
    workspace = str(workspace)
    above = os.path.dirname(workspace)
    ceilings, more = f"{above}:{os.path.dirname(above)}", value("GIT_CEILING_DIRECTORIES")
    env["GIT_CEILING_DIRECTORIES"] = ceilings if more in ("", ceilings) else f"{ceilings}:{more}"
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return
    if inherits:
        ownvars.own_vars(spec, fixture, workspace, env, drop)
    fixture = os.path.realpath(fixture)

    def copied(venv, made=False):
        """The workspace's copy of an environment in the fixture, None for any other folder. The environment
        itself may be a link: the copy follows it. made: uv makes the environment there when there is none."""
        if not os.path.isabs(venv):
            return None
        venv = os.path.normpath(venv)
        place = os.path.join(os.path.realpath(os.path.dirname(venv)), os.path.basename(venv)).rstrip("/")
        if _inside(place, workspace):
            return None  # the copy itself, when the workspace is inside the fixture
        if not _inside(place, fixture):
            # activate gives the real place of an environment that is a link in the fixture.
            # shortcut: only links directly in the fixture are looked at; walk it when deeper ones matter.
            real = os.path.realpath(venv)
            links = (entry.path for entry in os.scandir(fixture) if entry.is_symlink()) if os.path.isdir(fixture) else ()
            place = next((link for link in sorted(links) if os.path.realpath(link) == real), place)
        own = workspace + place[len(fixture):]
        # The worker may have removed the copy: that is no way back to the person's.
        return own if _inside(place, fixture) and (made or is_venv(own) or is_venv(place)) else None
    for name in ("VIRTUAL_ENV", "CONDA_PREFIX", "UV_PROJECT_ENVIRONMENT"):
        if own := copied(value(name), name == "UV_PROJECT_ENVIRONMENT"):
            env[name] = own
    dirs = value("PATH").split(":")
    own = [copied(d.rstrip("/")[:-4]) if d.rstrip("/").endswith("/bin") else None for d in dirs]
    if any(own):
        env["PATH"] = ":".join(f"{to}/bin" if to else d for d, to in zip(dirs, own))
