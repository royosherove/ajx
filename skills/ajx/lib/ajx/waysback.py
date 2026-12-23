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
from dataclasses import dataclass

from . import spec as specmod
from .owncopy import ABS_LITERAL, VENV_ASSIGN, is_venv, site_files
from .spec import _inside

# The build tools that write down, in full, where the source is and where the build folder was made: the file in the
# build folder, the two patterns, a [[setup]] command that may set it up again, and the command to name: for a build
# folder of its own, and for one that is the source folder too.
BUILDS = (
    ("CMakeCache.txt", r"^CMAKE_HOME_DIRECTORY:INTERNAL=(.*?)\r?$", r"^CMAKE_CACHEFILE_DIR:INTERNAL=(.*?)\r?$", r"\bcmake\b",
     "rm -rf {build} && cmake -S {source} -B {build}", "rm -rf CMakeCache.txt CMakeFiles && cmake ."),
    ("meson-info/meson-info.json", r'"source": *"([^"]*)"', r'"build": *"([^"]*)"', r"\bmeson\b",
     "rm -rf {build} && meson setup {build} {source}", ""),
    ("config.status", r"^srcdir='?(.*?)'?$", r"^ac_pwd='?(.*?)'?$", r"\bconfigure\b",
     "rm -rf {build} && mkdir {build} && cd {build} && {up}/configure", "./configure"),
)
# They say where a tool takes source from.
SOURCE_FILES = re.compile(r"(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)\Z")
# They can name a folder for a tool, a service or a test.
SETTING_FILES = re.compile(
    r"(?:^|/)(?:\.env(?:\.[\w.-]+)?|\.envrc|(?:GNUm|[Mm])akefile|(?:docker-)?compose[\w.-]*\.ya?ml|requirements[\w.-]*\.txt|"
    r"pyproject\.toml|setup\.cfg|tox\.ini|pytest\.ini|CMakeLists\.txt|CMake(?:User)?Presets\.json|(?:build|settings)\.gradle(?:\.kts)?|"
    r"pom\.xml|tsconfig\.json|\.npmrc)\Z", re.A)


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
    look = _WaysBack(fixture, os.path.realpath(fixture), False, specmod.fixture_leaves_out(spec), [c.get("run") or "" for c in spec["setup"]])
    look.walk()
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
    """Why no worker may start in the prepared workspace, "" for none: what still leads to the person's own folder
    after [[setup]]."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    look = _WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), [])
    look.walk()
    return "; ".join(f.text for f in look.found if f.stops)


class _WaysBack:
    def __init__(self, fixture, root, copied, leave_out, setup):
        self.fixture, self.typed = os.path.realpath(fixture), os.path.normpath(fixture)  # the person's folder
        self.root = root  # the folder looked at: the same, or a workspace
        self.copied, self.leave_out, self.setup = copied, leave_out, setup
        self.built, self.found = [], []

    def walk(self):
        self.visit(self.root, ".")

    def visit(self, path, rel):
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
            elif entry.is_file(follow_symlinks=False) and (SOURCE_FILES.search(name) or not self.copied and SETTING_FILES.search(name)):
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
        for file, source, made, setup, again, again_here in BUILDS:
            text = _small_text(os.path.join(folder, file))
            source, at = re.search(source, text, re.M), re.search(made, text, re.M)
            if not source or not at:
                continue
            made, source = _made_at(at[1], rel), source[1]
            if not self.persons(source, made):
                continue
            self.built.append(rel)
            real = os.path.realpath(source)
            start = os.path.relpath(real, self.fixture if _inside(real, self.fixture) else os.path.realpath(made))
            command, drop = again_here, f"what {file} belongs to"
            if rel != ".":
                command, drop = again.format(build=shlex.quote(rel), source=shlex.quote(start), up=shlex.quote(os.path.relpath(start, rel))), rel
            self.add(os.path.normpath(f"{rel}/{file}"), setup,
                     f"was made for {source}: a build there takes its source from that folder and may write into it, so a check "
                     "would judge your source, not the worker's",
                     f"Set it up again in the copy, with the options you use: [[setup]] run = {json.dumps(command, ensure_ascii=False)}. "
                     f"Or remove {drop} from the starting files")
            return

    def names(self, path, rel):
        """A file that names the person's folder by its full path."""
        folder = os.path.dirname(path)
        while os.path.basename(rel).lower() == "makefile" and _inside(folder, self.root):
            if any(os.path.isfile(f"{folder}/{f}") for f in ("CMakeCache.txt", "config.status")):
                return  # written by the build tool, which is looked at for itself
            folder = os.path.dirname(folder)
        text = _small_text(path)
        for person in dict.fromkeys((self.fixture, self.typed)):
            if person == "/" or person not in text:
                continue
            # shortcut: only a path that is written out in the file; one put together from variables is not seen.
            for m in re.finditer(r"(?:^|[^\w./-]|://)(" + re.escape(person) + r"(?:/[^\s\"'`,;:()<>]*)?)(?:[^\w.-]|$)", text, re.M | re.A):
                if self.copied and _inside(os.path.realpath(m[1]), self.root):
                    continue
                if SOURCE_FILES.search(rel):
                    self.add(rel, re.escape(os.path.basename(rel)),
                             f"names {m[1]} in full: the tool takes its source from there, so a check would judge your source, not the worker's",
                             f"Write the path as seen from {rel}, or change it in the copy with [[setup]]")
                else:
                    self.found.append(StartingFile(rel, (
                        f"starting files: {rel} names {m[1]} in full, and so does each copy: what uses it works in your folder, not in "
                        "the workspace, and may change it there. Write the path as seen from the project, or change it in the copy with [[setup]]")))
                return

    def environment(self, folder, rel):
        """A Python environment whose editable install leads out of the starting files. One that leads into them,
        owncopy settles."""
        m = VENV_ASSIGN.search(_small_text(f"{folder}/bin/activate"))
        made = _made_at(m[2], rel) if m else ""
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
                else "ajx stops each attempt before its worker starts")
        self.found.append(StartingFile(file, f"starting files: {file} {why}. {then}. {cure}", True,
                                       any(re.search(cures, run) for run in self.setup)))


def _made_at(place, rel):
    """The project's folder at the time when its part rel was at place."""
    place = os.path.normpath(place)
    if rel == ".":
        return place
    return place[:-len(rel) - 1] if os.path.isabs(place) and place.endswith("/" + rel) else ""


def _small_text(path):
    try:
        if os.path.isfile(path) and os.path.getsize(path) <= 8 << 20:
            with open(path, encoding="utf-8", errors="surrogateescape", newline="") as handle:
                return handle.read()
    except OSError:
        pass
    return ""


def _editable_places(venv):
    """The folders outside it that a Python environment imports from."""
    out = {}
    for file in site_files(venv):
        for line in _small_text(file).split("\n"):
            if file.endswith(".py") or line.startswith(("import ", "import\t")):
                paths = [m[1] or m[2] for m in ABS_LITERAL.finditer(line)]
            else:
                paths = [line.rstrip(" \t\r")]
            out.update({p: None for p in paths if os.path.isabs(p) and (os.path.isdir(p) or p.endswith(".py") and os.path.exists(p))})
    return list(out)
