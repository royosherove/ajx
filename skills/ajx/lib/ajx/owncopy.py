"""A workspace that stands alone.

A copied folder can hold the full address of where it came from: the .git file of a git worktree or
submodule, core.worktree in a git config, the scripts of a Python virtual environment. A worker that uses
git or pip in such a copy works on the person's own repository or environment. own_copy makes the workspace
stand alone right after the fixture was copied; it writes in the workspace only. The Go CLI does the same
(internal/spec/owncopy.go)."""

import os
import re
import shutil
import stat
from pathlib import Path

from .spec import _inside

# The parts of a repository that all its worktrees share (git's own list, in its path.c), without
# "worktrees": the copy has one worktree.
GIT_SHARED = ("HEAD", "annex", "branches", "config", "description", "hooks", "info", "lfs", "logs", "objects",
              "packed-refs", "refs", "reftable", "remotes", "rr-cache", "shallow", "svn")
# The parts below those that each worktree has for itself.
GIT_PRIVATE = ("info/sparse-checkout", "logs/HEAD", "logs/refs/bisect", "logs/refs/rewritten",
               "logs/refs/worktree", "refs/bisect", "refs/rewritten", "refs/worktree")


def own_copy(spec, workspace):
    """Gives the workspace a git repository and Python environments of its own wherever the copied ones lead
    back to where they came from. After an error the workspace may still lead there: no worker may start in it."""
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        _OwnCopy(os.path.realpath(fixture), os.path.realpath(workspace)).walk()


class _OwnCopy:
    def __init__(self, fixture, workspace):
        self.fixture, self.workspace = fixture, workspace  # resolved

    def walk(self):
        """Visits every folder of the workspace with the resolved folder it is a copy of. The copy follows
        links, so the workspace holds none."""
        todo = [(self.fixture, self.workspace)]
        while todo:
            src, dst = todo.pop()
            if os.path.isfile(f"{dst}/pyvenv.cfg") or os.path.isdir(f"{dst}/conda-meta"):
                try:
                    self.venv(src, dst)
                except (OSError, shutil.Error) as exc:
                    raise RuntimeError(f"the starting files hold a Python environment ({src}) that ajx cannot give "
                                       f"the workspace a copy of its own of: {exc}") from exc
                continue
            for entry in sorted(os.scandir(dst), key=lambda e: e.name):
                source = os.path.join(src, entry.name)
                if entry.name == ".git":
                    try:
                        if entry.is_dir():
                            self.settle_git(os.path.realpath(source), entry.path, "..", moved=False)
                        else:
                            self.git_file(src, dst)
                    except (OSError, shutil.Error) as exc:
                        raise RuntimeError(f"the starting files hold a git repository ({source}) that ajx cannot give "
                                           "the workspace a copy of its own of; without one the worker's git commands "
                                           f"would change yours: {exc}") from exc
                elif entry.is_dir():
                    todo.append((os.path.realpath(source) if os.path.islink(source) else source, entry.path))

    # ------------------------------------------------------------------ git

    def git_file(self, src, dst):
        """Replaces dst/.git, a file that names a repository elsewhere, by a copy of that repository: what
        the copy of a normal clone has."""
        file = os.path.join(dst, ".git")
        text = _read(file)
        if not text.startswith("gitdir:"):
            return
        gitdir = _resolve_from(src, text[len("gitdir:"):].strip())
        if not os.path.isdir(gitdir):
            # Broken for the person too. Written in full: seen from the workspace a relative path may lead to
            # another repository.
            _rewrite(file, f"gitdir: {gitdir}\n")
            return
        if _inside(gitdir, self.fixture):
            copied = self.workspace + gitdir[len(self.fixture):]
            if os.path.isdir(copied):
                self.git_inside(gitdir, copied, dst)
                return
        common = gitdir
        if os.path.isfile(f"{gitdir}/commondir"):
            common = _resolve_from(gitdir, _read(f"{gitdir}/commondir").strip())
        os.remove(file)
        if common == gitdir:  # a submodule, or `git init --separate-git-dir`
            _copy_into(gitdir, file, lambda rel: rel == "worktrees")
            self.settle_git(gitdir, file, "..", moved=True)
            return
        base, worktree = file, ".."
        if os.path.isdir(f"{common}/reftable"):
            # Branches and each worktree's HEAD are in binary tables that cannot be merged: keep both, as git does.
            base, worktree = os.path.join(file, "common"), "../.."
        _copy_into(common, base, lambda rel: rel.split("/")[0] not in GIT_SHARED or rel in GIT_PRIVATE)
        # A submodule of the worktree is copied where it is checked out.
        _copy_into(gitdir, file, lambda rel: rel in ("commondir", "gitdir", "locked", "modules"))
        if base != file:
            Path(file, "commondir").write_text("common\n")
            self.settle_git(gitdir, file, "..", moved=True)  # its own config.worktree
        self.settle_git(common, base, worktree, moved=True)

    def git_inside(self, gitdir, copied, dst):
        """Points dst/.git at copied, the workspace's own copy of the repository gitdir."""
        file = os.path.join(dst, ".git")
        _rewrite(file, f"gitdir: {os.path.relpath(copied, dst)}\n")
        if os.path.isfile(f"{copied}/gitdir"):  # a worktree: git keeps the way back too
            _rewrite(f"{copied}/gitdir", file + "\n")
        else:
            self.settle_git(gitdir, copied, os.path.relpath(dst, copied), moved=False)

    def settle_git(self, src, dst, worktree, moved):
        """Makes the settings of dst, the copy of the repository src, describe the copy: its files are in the
        folder worktree (seen from dst), and an object store it borrows from is still found. moved: dst has
        another place in the workspace than src has in the fixture. Where no setting leads elsewhere, as in a
        normal clone, nothing is written."""
        for name in ("config", "config.worktree"):
            path = os.path.join(dst, name)
            if not os.path.exists(path):
                continue
            text, add = _read(path), ""
            for value in _WORKTREE_KEY.findall(text):
                value = value.strip().strip('"')
                place = os.path.normpath(os.path.join(dst, value))
                if (place != os.path.normpath(os.path.join(dst, worktree)) and (moved or not _inside(place, self.workspace))
                        or any(c in value for c in '\\"#;')):
                    add = f"\tworktree = {worktree}\n"
            if moved and any(value.strip().lower() != "false" for value in _BARE_KEY.findall(text)):
                add += "\tbare = false\n"
            if add:  # the last value of a setting counts
                _rewrite(path, f"{text}\n[core]\n{add}")
        path = os.path.join(dst, "objects", "info", "alternates")
        if os.path.exists(path):
            text = _read(path)
            lines = text.split("\n")
            for i, line in enumerate(lines):
                if line and line[0] not in '/#"' and (moved or not os.path.isdir(os.path.join(dst, "objects", line))):
                    lines[i] = os.path.normpath(os.path.join(src, "objects", line))
            if "\n".join(lines) != text:
                _rewrite(path, "\n".join(lines))

    # ------------------------------------------------------------------ Python environments

    def venv(self, src, dst):
        """Makes the programs and activate scripts in dst/bin use dst: they hold the full path of the
        environment they were made for. A program finds its Python beside itself and activate looks for the
        environment, so both still work where the workspace is archived or mounted."""
        folder = os.path.join(dst, "bin")
        if not os.path.isdir(folder):
            return
        rel = os.path.relpath(dst, self.workspace)
        roots = {src, os.path.join(self.fixture, rel)}  # the names the scripts have for the environment they were made for
        texts = {}
        for name in sorted(os.listdir(folder)):
            path, source = os.path.join(folder, name), os.path.join(src, "bin", name)
            if name.startswith("python") and os.path.islink(source):
                # The interpreter as a link again, as the environment has it: a copied one does not always find
                # its library.
                link = os.readlink(source)
                if os.path.basename(link) != link:
                    link = os.path.join(_resolve_from(f"{src}/bin", os.path.dirname(link)), os.path.basename(link))
                    if _inside(link, self.fixture):
                        link = self.workspace + link[len(self.fixture):]
                os.remove(path)
                os.symlink(link, path)
                continue
            info = os.lstat(path)
            if not stat.S_ISREG(info.st_mode) or info.st_size > 1 << 20:
                continue  # a compiled program
            old = text = _read(path)
            if "\0" in text:
                continue
            made_for = {value for _, value in _VENV_ASSIGN.findall(text) if os.path.isabs(value)}
            if name == "activate" and made_for:
                roots |= made_for
                text = ("# Written by ajx: this copy does not lead to the environment it was copied from.\n"
                        f"_ajx_venv={_quoted(dst)}; _ajx_dir=$PWD\n"
                        'while [ ! -f "$_ajx_venv/bin/activate" ] && [ -n "$_ajx_dir" ]; do '
                        f"_ajx_venv=$_ajx_dir/{_quoted(rel)}; _ajx_dir=${{_ajx_dir%/*}}; done\n"
                        + _VENV_ASSIGN.sub(lambda m: m[1] + '"$_ajx_venv"', text))
            m, rest = _VENV_SHEBANG.match(text), ' "$0" "$@"\n\' \'\'\'\n'
            if not m:
                m, rest = _VENV_EXEC.match(text), "\n"
            if m and (os.path.isfile(f"{m[1]}/pyvenv.cfg") or os.path.isdir(f"{m[1]}/conda-meta")):
                roots.add(m[1])
                python = m[2] if os.path.isfile(os.path.join(folder, m[2])) else "python"
                text = _VENV_BESIDE + python + m[3] + rest + text[m.end():]
            texts[path] = (old, text)
        names = re.compile("(?:" + "|".join(re.escape(r) for r in sorted(roots, key=len, reverse=True)) + r")(?=[^\w.-]|\Z)",
                           re.ASCII)
        for path, (old, text) in texts.items():
            # What is left (activate.csh, activate.fish) is named in full: these cannot look for themselves.
            text = names.sub(lambda _: dst, text)
            if text != old:
                _rewrite(path, text)


_WORKTREE_KEY = re.compile(r"^[^#;\n]*\bworktree[ \t]*=([^\n]*)$", re.I | re.M | re.A)
_BARE_KEY = re.compile(r"^[^#;\n]*\bbare\b[ \t]*(?:=([^\n]*))?$", re.I | re.M | re.A)
# The two first lines pip and uv write into a program in bin/; the second kind is for a long path.
_VENV_SHEBANG = re.compile(r"#!(/[^\n]*?)/bin/(python[\w.]*)([^\n]*)\n", re.A)
_VENV_EXEC = re.compile(r"#!/bin/sh\n'''exec' \"?(/[^\n\"]*?)/bin/(python[\w.]*)\"?([^\n]*)\n", re.A)
_VENV_BESIDE = "#!/bin/sh\n'''exec' \"$(dirname -- \"$(realpath -- \"$0\")\")\"/"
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
    return os.path.realpath(os.path.join(folder, path))


def _copy_into(src, dst, leave_out):
    """Adds the files of src to dst. leave_out takes a path below src. A socket or a pipe (git's file monitor
    keeps one) is not copied."""
    def ignore(folder, names):
        rel = os.path.relpath(folder, src)
        out = []
        for name in names:
            mode = os.stat(os.path.join(folder, name)).st_mode
            if leave_out(name if rel == "." else f"{rel}/{name}") or not (stat.S_ISREG(mode) or stat.S_ISDIR(mode)):
                out.append(name)
        return out

    def copy(source, target):
        if os.path.lexists(target):
            os.remove(target)  # the shared HEAD, when the worktree's own follows
        return shutil.copy2(source, target)
    shutil.copytree(src, dst, dirs_exist_ok=True, ignore=ignore, copy_function=copy)


# ------------------------------------------------------------------ the worker's variables

def own_env(spec, workspace, env, inherits):
    """Adds to env, the variables of a command that works in workspace, what keeps git and pip there. Git does
    not look for a repository above the workspace: with a workspace_root inside a repository it would take the
    person's. A Python environment that is active for the person and was copied along is the copy; `inherits`
    says that the command gets the person's variables."""
    def value(name):
        return env.get(name, os.environ.get(name, "") if inherits else "")
    workspace = str(workspace)
    above = os.path.dirname(workspace)
    more = value("GIT_CEILING_DIRECTORIES")
    env["GIT_CEILING_DIRECTORIES"] = ":".join([above, os.path.dirname(above), *([more] if more else [])])
    fixture, venv = spec["task"].get("fixture_dir"), value("VIRTUAL_ENV")
    if not fixture or not os.path.isabs(venv) or "VIRTUAL_ENV" in env:
        return
    # The environment itself may be a link: the copy follows it.
    venv = os.path.normpath(venv)
    place = os.path.join(os.path.realpath(os.path.dirname(venv)), os.path.basename(venv))
    fixture = os.path.realpath(fixture)
    copied = workspace + place[len(fixture):]
    if not _inside(place, fixture) or not os.path.isfile(f"{copied}/pyvenv.cfg"):
        return
    folder = os.path.realpath(f"{venv}/bin")
    env["PATH"] = ":".join(f"{copied}/bin" if d and os.path.realpath(d) == folder else d for d in value("PATH").split(":"))
    env["VIRTUAL_ENV"] = copied
