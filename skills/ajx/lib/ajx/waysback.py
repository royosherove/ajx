"""Starting files that lead back to the person's own folder.

Some starting files hold the full path of the person's own folder, and the copy of such a file still leads there: a
check would judge the person's source in place of the worker's, and a build may write into the person's folder.
owncopy settles what can be settled without guessing (git, Python environments, links). A folder that a build tool set
up for one place, and a module that is named by its full path, only a person can settle: they are named before a start,
and no worker starts while they lead back. The Go CLI does the same (internal/spec/waysback.go)."""

import json
import os
import re
import shlex
import stat
from dataclasses import dataclass

from . import ownvars, spec as specmod
from .owncopy import ABS_LITERAL, is_venv, made_at, site_files, small_text, venv_made_at
from .spec import _inside

# The build tools that write down, in full, where the source is and where the build folder was made: the file in the
# build folder, the two patterns, a [[setup]] command that may set it up again, and the command to name. It removes only
# what the tool wrote: the person can have files of their own there, and the source can be there. Then, in build.ninja,
# the files that must change before a build goes back to the source (None: each build does), and the commands that use
# the full paths in the build folder also when nothing changed.
BUILDS = (
    ("CMakeCache.txt", r"^CMAKE_HOME_DIRECTORY:INTERNAL=(.*?)\r?$", r"^CMAKE_CACHEFILE_DIR:INTERNAL=(.*?)\r?$", r"\bcmake\b",
     "find {build} -name CMakeCache.txt -exec rm -f {{}} + -o -name CMakeFiles -prune -exec rm -rf {{}} + && cmake -S {source} -B {build}", None, None),
    ("meson-info/meson-info.json", r'"source": *"([^"]*)"', r'"build": *"([^"]*)"', r"\bmeson\b",
     "rm -rf {build}/meson-private {build}/meson-info {build}/.ninja_log {build}/.ninja_deps && meson setup {build} {source}",
     r"^build build\.ninja: REGENERATE_BUILD (.*)$",
     r"\bmeson\s+(?:test|install|devenv|dist)\b|\b(?:ninja|samu)\b[^;&|\n]*\s(?:test|install|benchmark|dist)\b"),
    ("config.status", r"^srcdir='?(.*?)'?$", r"^ac_pwd='?(.*?)'?$", r"\bconfigure\b", "cd {build} && {up}/configure && make clean", None, None),
)
# They say where a tool takes source from.
SOURCE_FILES = re.compile(r"(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)\Z")
# A full path that nothing follows: in what people read, in a log, in an editor's settings, in a trial of ajx, and in
# what the build tools above write for themselves.
IDLE_FILES = re.compile(
    r"(?:\.(?:md|markdown|rst|adoc|html?|log|map|ipynb|svg)|(?:^|/)(?:\.vscode|\.idea|\.git[a-z]*|\.hgignore|trial\.toml|compile_commands\.json|"
    r"(?:readme|changelog|license|notes|todo)[^/]*|config\.(?:log|status)|libtool|potfiles)(?:/.*)?)\Z|cache", re.I | re.A)
COMMENTS = re.compile(r"^[ \t]*(?:#|//).*$|[ \t]//.*$", re.M)
# What configure and automake write for themselves in each folder.
WRITTEN = re.compile(r"(?:^|/)(?:(?:GNUm|[Mm])akefile(?:\.in)?|stamp-[^/]*|[^/]*\.(?:la|lo|lai|pc|sh))\Z")
# Before a folder that a package is taken from; elsewhere in a package.json a path is a script's.
SOURCE_LINK = re.compile(r"(?:file|link|portal):/*\Z")
MAX_LOOKED = 256 << 20  # at most this much text is read to look for full paths before a start


def _named(folder):
    return re.compile(r"(?:^|[^\w./-]|:/+|-[A-Za-z])(" + re.escape(folder) + r"(?:/[^\s\"'`,;:()<>]*)?)(?:[^\w.-]|$)", re.M | re.A)


@dataclass
class StartingFile:
    file: str            # as seen from the starting files
    text: str
    stops: bool = False  # no worker starts while the workspace's copy leads there
    cured: bool = False  # a [[setup]] command seems to settle it; the run looks again


def starting_files(spec):
    """The starting files that lead back to the person's own folder, before anything is copied."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return []
    look = _WaysBack(fixture, os.path.realpath(fixture), False, specmod.fixture_leaves_out(spec), spec)
    look.walk()
    look.tell()
    look.variables(spec)
    for name in ("VIRTUAL_ENV", "CONDA_PREFIX"):
        venv = os.environ.get(name) or ""
        if not os.path.isabs(venv) or _inside(os.path.realpath(venv), look.fixture) or _inside(os.path.normpath(venv), look.typed):
            continue  # the workspace uses its own copy (owncopy.own_env)
        place = next((p for p in _editable_places(os.path.realpath(venv)) if _inside(os.path.realpath(p), look.fixture)), None)
        if place:
            look.found.append(StartingFile(venv, (
                f"the active Python environment {venv} has an editable install that leads to {place}: a worker or a check "
                "that uses it imports your source, not the workspace's. Deactivate it before you start ajx, or keep the "
                "environment among the starting files (the workspace then gets its own)")))
    return look.found


def starting_file_warnings(spec):
    """The texts that validate and a run print as warnings."""
    return [f.text for f in starting_files(spec) if not f.cured]


def leads_back(spec, workspace):
    """Why no worker may start in the prepared workspace, and why no check can judge it after the worker, "" for none:
    what leads to the person's own folder."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    look = _WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), spec)
    look.walk()
    return "; ".join(f.text for f in look.found if f.stops)


class _WaysBack:
    def __init__(self, fixture, root, copied, leave_out, spec):
        self.fixture, self.typed = os.path.realpath(fixture), os.path.normpath(fixture)  # the person's folder
        self.root = root  # the folder looked at: the same, or a workspace
        self.copied, self.leave_out = copied, leave_out
        self.setup = [c.get("run") or "" for c in spec.get("setup") or ()]
        # Every command of the trial, and the task.
        self.commands = [spec["task"].get("prompt_text") or "", *(c.get("run") or "" for key in ("setup", "preflight", "verify") for c in spec.get(key) or ())]
        self.built, self.found = [], []
        self.generated = {}   # what a config.status writes: it is looked at for itself
        self.naming, self.named, self.looked = [], "", 0   # files that name the folder in full, and what the first one names

    def walk(self):
        self.visit(self.root, ".")

    def tell(self):
        """Says once which files name the folder in full: whether a tool follows such a path, ajx cannot know."""
        if self.naming:
            shown = ", ".join(self.naming[:5]) + (f" and {len(self.naming) - 5} more" if len(self.naming) > 5 else "")
            self.found.append(StartingFile(self.naming[0], (
                f"starting files: {shown} {'name' if len(self.naming) > 1 else 'names'} {self.named} in full, and so does each copy: what uses it works "
                "in your folder, not in the workspace, and may change it there. Write the path as seen from the project, or change it in the copy with [[setup]]")))

    def variables(self, spec):
        """Names the variables of the trial that hold a path into the starting files. They stay as the trial says; those
        of the person's shell lead to the workspace (ownvars)."""
        paths, seen = ownvars.PathMap(self.typed, "/workspace", self.leave_out), set()
        for table in (spec.get("env") or {}, *(cell.get("env") or {} for cell in spec.get("cells") or ())):
            for name, value in sorted(table.items()):
                if (name, value) in seen or not isinstance(value, str) or ownvars.KEPT_VARS.fullmatch(name) or paths.value(value) == value:
                    continue
                seen.add((name, value))
                self.found.append(StartingFile(name, (
                    f"the trial sets {name} to a path in your own folder of starting files: worker and checks use that folder, not the workspace. "
                    "Write the path as seen from the workspace")))

    def visit(self, path, rel):
        if os.path.isfile(f"{path}/HEAD") and os.path.isdir(f"{path}/objects") and os.path.isdir(f"{path}/refs"):
            return  # a repository: owncopy settles it
        if is_venv(path):
            if not self.copied:
                self.environment(path, rel)
            return
        self.build(path, rel)
        try:
            entries = sorted(os.scandir(path), key=lambda e: os.fsencode(e.name))
        except OSError:
            return  # the copy reports what it cannot read
        for entry in entries:
            name = entry.name if rel == "." else f"{rel}/{entry.name}"
            if entry.is_dir(follow_symlinks=False):
                if entry.name not in (".git", "node_modules") and not self.leave_out(path, [entry.name]):
                    self.visit(entry.path, name)
            elif entry.is_file(follow_symlinks=False) and (
                    SOURCE_FILES.search(name) or not self.copied and not IDLE_FILES.search(name)
                    and not ownvars.LIST_NAME.search(entry.name) and not self.settled(path, name)):
                self.names(entry.path, name)

    def persons(self, place, made):
        """Whether place is in the person's own folder. made: the folder the starting files were in when the tool ran,
        when they were copied by hand since."""
        if not os.path.isabs(place):
            return False
        real = os.path.realpath(place)
        if not os.path.exists(real) or self.copied and _inside(real, self.root):
            return False
        return _inside(real, self.fixture) or bool(made) and _inside(real, os.path.realpath(made))

    def build(self, folder, rel):
        if any(above == "." or rel.startswith(above + "/") for above in self.built):
            return  # a part of a build folder that is named already
        for file, source, made, setup, again, later, full in BUILDS:
            text = small_text(os.path.join(folder, file))
            source, at = re.search(source, text, re.M), re.search(made, text, re.M)
            if not source or not at:
                continue
            first = at[1]
            if self.copied:   # where the person's was made: the copy may be set up again since
                theirs = re.search(made, small_text(os.path.join(self.fixture, rel, file)), re.M)
                first = theirs[1] if theirs else first
            made, source = made_at(first, rel), source[1]
            if not self.persons(source, made):
                continue
            self.built.append(rel)
            waits = later and at[1] == first and not _newer_than_build(folder, later) and not any(re.search(full, text) for text in self.commands)
            if waits and self.copied:
                return
            real = os.path.realpath(source)
            start = os.path.relpath(real, self.fixture if _inside(real, self.fixture) else os.path.realpath(made))
            command = again.format(build=_shell_path(rel), source=_shell_path(start), up=_shell_path(os.path.relpath(start, rel)))
            file = os.path.normpath(f"{rel}/{file}")
            cure = (f"with the options you use: add a [[setup]] with run = {json.dumps(command, ensure_ascii=False)}. It removes only what the tool wrote. "
                    "Or build in a folder outside the starting files")
            if waits:
                self.found.append(StartingFile(file, (
                    f"starting files: {file} was made for {source}: a plain build in the copy is right until meson.build or an option changes, "
                    "but `meson test` and `meson install` use the programs in that folder, not the worker's. ajx looks after the worker and after each check, and "
                    "says \"could not check\" in place of a verdict when your folder was used. To be safe, set it up again in the copy, " + cure), cured=self.cures(setup)))
                return
            self.add(file, setup, f"was made for {source}: a build or test there uses that folder and may write into it, so a check would judge "
                     "your source, not the worker's", "Set it up again in the copy, " + cure)
            return

    def settled(self, folder, rel):
        """The file belongs to a build folder that is named already, to a folder that a tool made for itself (it has a
        CACHEDIR.TAG, or a .gitignore that leaves everything out), or is written by a config.status that is looked at for itself."""
        if any(above == "." or rel.startswith(above + "/") for above in self.built):
            return True
        while _inside(folder, self.root):
            if folder not in self.generated:
                if folder != self.root and (os.path.isfile(f"{folder}/CACHEDIR.TAG") or COMMENTS.sub("", small_text(f"{folder}/.gitignore")).strip() == "*"):
                    self.built.append(os.path.relpath(folder, self.root))
                    return True
                self.generated[folder] = os.path.isfile(f"{folder}/config.status")
            if self.generated[folder] and WRITTEN.search(rel):
                return True
            folder = os.path.dirname(folder)
        return False

    def names(self, path, rel):
        """A file that names the person's folder by its full path."""
        try:
            size = os.path.getsize(path)
            if size > 1 << 20 and not SOURCE_FILES.search(rel) or self.looked > MAX_LOOKED:
                return
            self.looked += size
            with open(path, "rb") as handle:
                data = handle.read()
        except OSError:
            return
        folders = [f for f in dict.fromkeys((self.fixture, self.typed)) if f != "/"]
        if b"\0" in data[:8000] or not any(os.fsencode(f) in data for f in folders):
            return  # object code names its source for a debugger
        text = COMMENTS.sub("", data.decode("utf-8", "surrogateescape"))
        for person in folders:
            if person not in text:
                continue
            # shortcut: only a path that is written out in the file; one put together from variables is not seen.
            for m in _named(person).finditer(text):
                if self.copied and _inside(os.path.realpath(m[1]), self.root):
                    continue
                if SOURCE_FILES.search(rel) and (not rel.endswith("package.json") or SOURCE_LINK.search(text, 0, m.start(1))):
                    self.add(rel, re.escape(os.path.basename(rel)),
                             f"names {m[1]} in full: the tool takes its source from there, so a check would judge your source, not the worker's",
                             f"Write the path as seen from {rel}, or change it in the copy with [[setup]]")
                    return
                if not self.copied and rel not in self.naming:
                    self.naming.append(rel)
                    self.named = self.named or m[1]

    def environment(self, folder, rel):
        """A Python environment whose editable install leads out of the starting files. One that leads into them,
        owncopy settles."""
        made = venv_made_at(folder, rel)
        for place in _editable_places(folder):
            real, clean = os.path.realpath(place), os.path.normpath(place)
            if _inside(real, self.fixture) or _inside(real, folder) \
                    or made and _inside(clean, made) and os.path.exists(self.fixture + clean[len(made):]):
                continue
            self.found.append(StartingFile(rel, (
                f"starting files: the Python environment {rel} has an editable install that leads to {place}, which is not among "
                "the starting files: worker and checks use that folder itself, not a copy. Put it among the starting files if the task is about it")))

    def add(self, file, cures, why, cure):
        if self.copied:
            self.found.append(StartingFile(file, f"{file} in the workspace {why}. {cure}", stops=True))
            return
        then = ("ajx looks again after [[setup]], and stops before the worker starts if it still leads there" if self.setup
                else "ajx starts no worker with it")
        self.found.append(StartingFile(file, f"starting files: {file} {why}. {then}. {cure}", True,
                                       self.cures(cures)))

    def cures(self, command):
        return any(re.search(command, run) for run in self.setup)


def _newer_than_build(folder, later):
    """Whether ninja would first make build.ninja again: a file that its own rule needs is newer. later finds these files."""
    build = os.path.join(folder, "build.ninja")
    needs = re.search(later, small_text(build), re.M)
    if not needs:
        return False
    made = os.stat(build).st_mtime_ns
    names = [os.path.join(folder, name.replace("\0", " ")) for name in needs[1].replace("$ ", "\0").split()]
    return any(os.path.exists(name) and os.stat(name).st_mtime_ns > made for name in names)


def _editable_places(venv):
    """The folders outside it that a Python environment imports from."""
    out = {}
    for file in site_files(venv):
        for line in small_text(file).split("\n"):
            if file.endswith(".py") or line.startswith(("import ", "import\t")):
                paths = [m[1] or m[2] for m in ABS_LITERAL.finditer(line)]
            else:
                paths = [line.rstrip(" \t\r")]
            out.update({p: None for p in paths if os.path.isabs(p) and p != "/" and (os.path.isdir(p) or p.endswith(".py") and os.path.exists(p))})
    return list(out)


def _shell_path(rel):
    """A relative path as a command takes it: not as an option, and quoted."""
    return shlex.quote(f"./{rel}" if rel.startswith("-") else rel)


def used_persons(spec, workspace, since):
    """Says that a check used the person's folder, "" when nothing shows it: since then (nanoseconds) the check wrote a
    file into the workspace that names that folder, as the test log of a build tool does. No tool's name matters here."""
    fixture = os.path.realpath(spec["task"].get("fixture_dir") or "/")
    if fixture == "/":
        return ""
    since -= 20_000_000   # a file's time is that of the last tick of the clock
    root, trial, named = os.path.realpath(workspace), os.path.realpath(os.path.dirname(spec["path"])), _named(fixture)
    for folder, folders, files in os.walk(root):
        if folder != root and is_venv(folder):
            folders[:] = []
            continue
        folders[:] = sorted((f for f in folders if f not in (".git", "node_modules")), key=os.fsencode)
        for name in sorted(files, key=os.fsencode):
            path = os.path.join(folder, name)
            rel = os.path.relpath(path, root)
            try:
                info = os.lstat(path)
            except OSError:
                continue
            if not stat.S_ISREG(info.st_mode) or info.st_size > 4 << 20 or info.st_ctime_ns < since or IDLE_FILES.search(rel):
                continue
            text = small_text(path)
            if fixture not in text or "\0" in text or text == small_text(os.path.join(fixture, rel)):
                continue
            for m in named.finditer(text):
                place = os.path.realpath(m[1])
                if not _inside(place, root) and not (trial != fixture and _inside(place, trial)):
                    return f"{rel}, which the check wrote, names {m[1]}: it used your folder, not the workspace"
    return ""
