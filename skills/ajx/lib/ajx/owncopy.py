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
from contextlib import contextmanager
from pathlib import Path

from . import ownvars
from .spec import _inside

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


# The folders of a repository in which no link is looked for.
GIT_INNER = ("objects", "refs", "worktrees")


def own_copy(spec, workspace, links=True, rest=True):
    """Gives the workspace a git repository and Python environments of its own wherever the copied ones lead back to
    where they came from, and makes a link from one starting file to another a link inside the workspace. After an
    error the workspace may still lead there: no worker may start in it.
    An environment profile takes no link in its starting folder: there links is False, and a second call with rest=False
    makes them once the environment is prepared."""
    fixture = spec["task"].get("fixture_dir")
    if fixture:
        if rest:
            from . import waysback  # it imports this module
            waysback.take_out(spec, workspace)
        _OwnCopy(os.path.realpath(fixture), os.path.realpath(workspace), os.path.normpath(fixture), links, rest).walk()


class _OwnCopy:
    def __init__(self, fixture, workspace, typed, links, rest):
        self.fixture, self.workspace, self.typed = fixture, workspace, typed  # resolved; the fixture as the trial names it
        self.links, self.rest = links, rest
        self.targets = []  # where each link leads, once per link
        # What links lead to and was not copied at its own place, and the one place in the workspace that keeps a copy
        # of it. None is in another one.
        self.outside = {}
        self.follow()

    def follow(self):
        """Finds what links lead out to. The first link's place, by name, keeps the copy, and relink makes each other
        link lead there: what is one for the person is one in the workspace. Of a folder and one in it, the outer is
        the copy.
        shortcut: files with two names (hard links), a folder mounted at two places and links that differ only in case
        on a Mac are not seen as one."""
        out = set()

        def find(source, _):
            real = os.path.realpath(source)
            self.targets.append(real)
            if _inside(real, self.fixture) and os.path.lexists(self.workspace + real[len(self.fixture):]) or real in out:
                return None
            out.add(real)
            return real
        self.each_link(self.fixture, self.workspace, find)
        for real in sorted(out, key=os.fsencode):   # an outer folder before what is in it
            if not self.around(real):
                self.outside[real] = ""

        def place(source, path):
            real = os.path.realpath(source)
            if self.outside.get(real) != "":
                return None
            step = _link_step(source)
            if (_inside(step, self.fixture) or self.around(step)) and os.path.islink(step) and step != source:
                return None   # a link to another link of the starting files: that one keeps the copy
            self.outside[real] = path
            return real
        self.each_link(self.fixture, self.workspace, place)

    def around(self, path):
        return next((real for real in self.outside if _inside(path, real)), None)

    def each_link(self, src, dst, visit):
        """Calls visit for each link below the resolved folder src that was copied to dst, by name, and goes on in the
        folder that visit returns."""
        try:
            entries = sorted(os.scandir(src), key=lambda e: os.fsencode(e.name))
        except OSError:
            return   # what cannot be read was not copied either
        repository = _is_repository(dst)
        for entry in entries:
            to = os.path.join(dst, entry.name)
            if not os.path.lexists(to) or entry.name == ".git" and not os.path.isdir(to):
                continue   # left out of the copy; git_file
            follow = visit(entry.path, to) if entry.is_symlink() else entry.path
            if follow and os.path.isdir(follow) and not (repository and entry.name in GIT_INNER):
                self.each_link(follow, to, visit)

    def reached(self, src):
        """Whether a link leads to the folder src, or to one that holds it, beside the place of its copy: a program can
        then see it at another place."""
        return sum(_inside(src, target) for target in self.targets) > (0 if _inside(src, self.fixture) else 1)

    def walk(self):
        """Visits every folder of the workspace with the resolved folder it is a copy of. The copy followed
        links: relink puts them back."""
        todo = [(self.fixture, self.workspace)]
        while todo:
            src, dst = todo.pop()
            if self.rest and is_venv(dst):
                try:
                    self.venv(src, dst)
                except (OSError, shutil.Error) as exc:
                    raise RuntimeError(f"the starting files hold a Python environment ({src}) that ajx cannot give "
                                       f"the workspace a copy of its own of: {exc}") from exc
            if _is_repository(dst):
                if not self.rest:
                    continue
                with _unsafe(src):  # a .git folder, a bare repository
                    self.settle_git(src, dst, None, moved=False)
                # Below it: the repositories of submodules, also those not checked out, and worktrees that a tool
                # keeps there.
                for entry in sorted(os.scandir(dst), key=lambda e: e.name):
                    source = f"{src}/{entry.name}"
                    linked = os.path.islink(source) and self.relink(source, entry.path)
                    if not linked and entry.is_dir() and entry.name not in GIT_INNER:
                        todo.append((os.path.realpath(source), entry.path))
                continue
            for entry in sorted(os.scandir(dst), key=lambda e: e.name):
                source = os.path.join(src, entry.name)
                if entry.name == ".git" and not entry.is_dir():
                    if self.rest:
                        with _unsafe(source):
                            self.git_file(src, dst)
                elif os.path.islink(source):
                    if not self.relink(source, entry.path) and entry.is_dir():
                        todo.append((os.path.realpath(source), entry.path))
                elif entry.is_dir(follow_symlinks=False):
                    todo.append((source, entry.path))
                elif self.rest and ownvars.LIST_NAME.search(entry.name):
                    ownvars.own_list(entry.path, (self.fixture, self.typed), self.workspace)

    def counterpart(self, path):
        """The workspace's copy of the resolved path, "" for what was not copied."""
        for root, copied in (*self.outside.items(), (self.fixture, self.workspace)):
            if copied and _inside(path, root):
                return copied + path[len(root):]
        return ""

    def relink(self, source, path):
        """Makes `path`, the copy of what the link `source` leads to, a link again when the workspace has its own copy
        of that. Two copies are not one: a program in node_modules/.bin finds its files only through the link, and a
        package of the same project that is linked into node_modules would stay as it was before the worker's change.
        Where it cannot be one again, no worker may start."""
        text, info = os.readlink(source), os.lstat(path)
        folder = stat.S_ISDIR(info.st_mode)
        if not self.links or stat.S_ISLNK(info.st_mode):
            return False
        # The last place first. One step alone leads into a folder outside the fixture that was copied (npm link).
        step = os.path.normpath(os.path.join(os.path.dirname(source), text))
        for target in (os.path.realpath(source), os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step)), step):
            own = self.counterpart(target)
            if not os.path.exists(target) or not os.path.samefile(source, target):
                continue  # ".." after a link: another place than it reads
            if not own or _inside(path, own) or not (os.path.isdir if folder else os.path.isfile)(own):
                continue  # left out of the copy
            _replace_by_link(path, os.path.relpath(own, os.path.dirname(path)))
            return True
        real = os.path.realpath(source)
        own = self.counterpart(real)
        if own and not _inside(path, own):
            raise RuntimeError(f"{source} in the starting files leads to {real}, and so does another link or folder there. ajx cannot "
                               "make them one in the workspace too: a change through one would not be seen through the other")
        return False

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
                _git_inside(copied, dst)
                return
        common = gitdir
        if os.path.isfile(f"{gitdir}/commondir"):
            common = _resolve_from(gitdir, _read(f"{gitdir}/commondir").strip())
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

    def settle_git(self, src, dst, worktree, moved):
        """Makes the settings of dst, the copy of the repository src, describe the copy: its files and hooks are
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
                if key == "hookspath":
                    if not os.path.isabs(value):
                        return None
                    for place in (os.path.normpath(value), os.path.realpath(value)):  # it, or the way to it, may be a link
                        if _inside(place, src):
                            return dst + place[len(src):]
                        if _inside(place, self.fixture):
                            return self.workspace + place[len(self.fixture):]
                    return None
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
            if not os.path.isabs(path):
                return ""
            if copied := self.counterpart(os.path.realpath(path)):
                return copied
            path = os.path.normpath(path)
            copied = self.workspace + path[len(made):]
            return copied if made and _inside(path, made) and os.path.exists(copied) else ""
        for file in site_files(dst):
            site, code, before = os.path.dirname(file), file.endswith(".py"), _read(file)

            def literal(m):
                copied = own(m[1] or m[2])
                if not copied:
                    return m[0]
                if not code:
                    # shortcut: a line of code in a .pth file does not know its file, so it holds only until the archive.
                    return repr(copied)
                return f"__import__('os').path.realpath(__file__ + {'/../' + os.path.relpath(copied, site)!r})"
            lines = before.split("\n")
            for i, line in enumerate(lines):
                path = line.rstrip(" \t\r")
                if code or line.startswith(("import ", "import\t")):
                    lines[i] = ABS_LITERAL.sub(literal, line)
                elif copied := own(path):
                    to = os.path.relpath(copied, site)
                    if file.endswith(".egg-link"):
                        to = copied   # pip compares it, as text, with the full path of what is installed
                    elif self.reached(src):   # Python would read ".." as seen from the link
                        to = ("import os, sys; sys.path.append(os.path.realpath(os.path.join("
                              f"sys._getframe(1).f_locals['sitedir'], {to!r})))")
                    lines[i] = to + line[len(path):]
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
                roots |= {value for _, value in _VENV_ASSIGN.findall(text) if os.path.isabs(value)}
            m = _VENV_SHEBANG.match(text) or _VENV_EXEC.match(text)
            if m and (os.path.realpath(m[1]) == src or os.path.normpath(m[1]) == own):
                roots.add(m[1])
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


def site_files(venv):
    """The files in an environment's site-packages that say where an editable install has its source: path files, and
    the finders that setuptools, hatch, pdm, meson-python and scikit-build write."""
    lib = os.path.join(venv, "lib")
    for version in sorted(os.listdir(lib)) if os.path.isdir(lib) else ():
        site = os.path.join(lib, version, "site-packages")
        for name in sorted(os.listdir(site)) if version.startswith(("python", "pypy")) and os.path.isdir(site) else ():
            path = os.path.join(site, name)
            if (name.endswith((".pth", ".egg-link")) or name.endswith(".py") and "editable" in name) \
                    and os.path.isfile(path) and not os.path.islink(path):
                yield path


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
    places = (value for _, value in _VENV_ASSIGN.findall(small_text(f"{folder}/bin/activate")) if os.path.isabs(value))
    return next(filter(None, (made_at(place, rel) for place in places)), "")


def lost_copy(spec, workspace):
    """Why a link of the starting files leads nowhere in the workspace while the person's still would, "" for none: the one
    copy of what several links lead to went with the first link's place (`rm -rf a/node_modules`)."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    fixture, workspace = os.path.realpath(fixture), os.path.realpath(workspace)
    for folder, folders, files in os.walk(workspace):
        folders.sort()
        for name in sorted(folders + files):
            path = os.path.join(folder, name)
            if not os.path.islink(path) or os.path.exists(path):
                continue
            rel = os.path.relpath(path, workspace)
            source, first = os.path.join(fixture, rel), _link_step(path)
            # One that led to another starting file, or link, leads nowhere for the person too when that goes.
            if not os.path.islink(source) or not os.path.exists(source) or not _inside(first, workspace) \
                    or _inside(_link_step(source), fixture):
                continue
            at = os.path.relpath(first, workspace)
            return (f"{at} and {rel} are links to one place outside your project ({os.path.realpath(source)}). The workspace has one "
                    f"copy of it, at {at}, and a command there removed that, so {rel} leads nowhere; in your project it still would "
                    "lead there")
    return ""


def _is_repository(folder):
    return os.path.isfile(f"{folder}/HEAD") and os.path.isdir(f"{folder}/objects") and os.path.isdir(f"{folder}/refs")


def _link_step(link):
    """Where one step of the link leads, its folder resolved."""
    step = os.path.normpath(os.path.join(os.path.dirname(link), os.readlink(link)))
    return os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step))


def _replace_by_link(path, link):
    """Puts a link in the place of path, also where the copied folders are read-only."""
    parent = os.path.dirname(path)
    mode = stat.S_IMODE(os.stat(parent).st_mode)
    os.chmod(parent, mode | 0o700)
    try:
        if os.path.isdir(path):
            for folder, _, _ in os.walk(path):
                os.chmod(folder, 0o700)
            shutil.rmtree(path)
        else:
            os.remove(path)
        os.symlink(link, path)
    finally:
        os.chmod(parent, mode)


def is_venv(folder):
    return os.path.isfile(f"{folder}/pyvenv.cfg") or os.path.isdir(f"{folder}/conda-meta")


_SECTION = re.compile(r"^\ufeff?[ \t]*\[([^\]\n]*)\]", re.M)
_CORE = re.compile(r"^(\ufeff?[ \t]*(?:\[[^\]\n]*\][ \t]*)?)(worktree|bare|hooksPath)[ \t]*(?:=((?:\\\r?\n|\\.|[^\\\n])*))?$",
                   re.I | re.M | re.A)


def _settle_core(text, change):
    """Gives core.worktree, core.bare and core.hooksPath in the text of a git config the values that change(key, value)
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
    return os.path.realpath(os.path.join(folder, path))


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
        return shutil.copy2(source, target)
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
