"""Starting files that lead back to the person's own folder.

Some starting files hold the full path of the person's own folder, and the copy of such a file still leads there: a
check would judge the person's source in place of the worker's, and a build may write into the person's folder.
owncopy settles what can be settled without guessing (git, Python environments, links). What a build tool made for one
place, only a person can make again: ajx names it, and no worker starts while it leads back. A build folder of its own
starts empty in the copy. ajx never says how to build: whatever it said would be wrong for somebody. The Go CLI does the
same (internal/spec/waysback.go)."""

import json
import os
import re
import shlex
import shutil
from dataclasses import dataclass

from . import spec as specmod
from .owncopy import ABS_LITERAL, is_venv, made_at, site_files, small_text, venv_made_at
from .spec import _inside

# Where a tool writes down where it worked: the file, and patterns for its source, for the folder it worked in and for more
# places that it uses. configure writes its folder down always, so that alone says nothing.
RECORDS = (
    ("CMakeCache.txt", r"^CMAKE_HOME_DIRECTORY:\w+=(.*?)\r?$", r"^CMAKE_CACHEFILE_DIR:\w+=(.*?)\r?$", r"^CMAKE_INSTALL_PREFIX:\w+=(.*?)\r?$"),
    ("meson-info/meson-info.json", r'"source": *"([^"]*)"', r'"build": *"([^"]*)"', None),
    ("config.status", r"^srcdir='?(.*?)'?$", r"^ac_pwd='?(.*?)'?$", r'^S\["\w*(?:prefix|dir)"\]="(.*?)"$'),
    (".ninja_deps", None, None, r"(/[^\x00-\x1f]+)"),
    ("build.ninja", None, None, r"""(?:^|[\s=:'"]|-[A-Za-z])(/[^\s:$'"]+)"""),
    ("CMakePresets.json", None, None, r'"(?:binary|install)Dir"\s*:\s*"([^"]*)"'),
    ("CMakeUserPresets.json", None, None, r'"(?:binary|install)Dir"\s*:\s*"([^"]*)"'),
)
BUILD_TOOL = r"\b(?:rm|cmake|configure|meson|ninja|make|cargo)\b"
# What cargo keeps of the project's path: in a program (env!), in a build script's word to the linker, in a CMake build of its source.
CARGO = re.compile(r"^(?:# env-dep:\w+=|cargo::?(?!warning=)[\w-]+=[^/\n]*|CMAKE_HOME_DIRECTORY:INTERNAL=)(/.*?)\r?$", re.M | re.A)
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
    own: str = ""        # a build folder of its own, or a record: the copy starts without what is in it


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


def leads_back(spec, workspace, before=False):
    """Why no worker may start in the prepared workspace, and why no check can judge it after the worker, "" for none:
    what leads to the person's own folder. before: and what take_out emptied and nobody set up again."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    look = _WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), [])
    look.walk()
    out = [f.text for f in look.found if f.stops]
    for f in starting_files(spec) if before else ():
        folder = os.path.join(look.root, f.own)
        if f.own and os.path.isdir(folder) and not os.listdir(folder):
            out.append(f"{f.own} in the workspace is empty: {f.text.removeprefix('starting files: ')}")
    return "; ".join(out)


def take_out(spec, workspace):
    """Empties the workspace's copy of each build folder that leads back: no command there can then use or change the person's."""
    for f in starting_files(spec):
        at = os.path.join(workspace, f.own)
        if f.own and os.path.exists(at):
            os.chmod(os.path.dirname(at), 0o755)
            for folder, _, _ in os.walk(at):   # one that nobody may write in, as a module cache has them
                os.chmod(folder, 0o755)
            if os.path.isdir(at):
                shutil.rmtree(at)
                os.mkdir(at)
            else:
                os.remove(at)


class _WaysBack:
    def __init__(self, fixture, root, copied, leave_out, setup):
        self.fixture, self.typed = os.path.realpath(fixture), os.path.normpath(fixture)  # the person's folder
        self.root = root  # the folder looked at: the same, or a workspace
        self.copied, self.leave_out, self.setup = copied, leave_out, setup
        self.built, self.found = [], []

    def walk(self):
        self.visit(self.root, ".")

    def visit(self, path, rel, linked=False):
        """linked: a link in the starting files leads there. The copy has what is there as its own."""
        if is_venv(path):
            if not self.copied and not linked:
                self.environment(path, rel)
            return
        if self.build(path, rel):
            return
        try:
            entries = sorted(os.scandir(path), key=lambda e: os.fsencode(e.name))
        except OSError:
            return  # the copy reports what it cannot read
        for entry in entries:
            name = entry.name if rel == "." else f"{rel}/{entry.name}"
            if entry.is_dir(follow_symlinks=False):
                if entry.name not in (".git", "node_modules") and not self.leave_out(path, [entry.name]):
                    self.visit(entry.path, name, linked)
            elif not self.copied and not linked and entry.is_symlink() and entry.is_dir() and not self.leave_out(path, [entry.name]):
                if not _inside(to := os.path.realpath(entry.path), self.fixture) and not _inside(self.fixture, to):
                    self.visit(entry.path, name, True)
            elif not linked and entry.is_file(follow_symlinks=False) and (SOURCE_FILES.search(name) or not self.copied and SETTING_FILES.search(name)):
                self.names(entry.path, name)

    def persons(self, place, made, rel):
        """Whether place is in the person's own folder. made: the folder the starting files were in when the tool ran, when
        they were copied by hand since. rel: where it says so, which can lie behind a link."""
        real = os.path.realpath(place)
        if not os.path.isabs(place) or self.copied and _inside(real, self.root):
            return False
        return any(_inside(real, os.path.realpath(root)) for root in (self.fixture, os.path.join(self.fixture, rel), made) if root and os.path.exists(root))

    def build(self, folder, rel):
        """Names what a build tool made in folder, or wrote down there, when it leads back. True: look no further in it."""
        if "created by cargo" in small_text(f"{folder}/CACHEDIR.TAG"):
            for path, _, files in os.walk(folder):
                for name in files:
                    for place in CARGO.findall(small_text(f"{path}/{name}")) if name.endswith(".d") or name in ("output", "stdout", "CMakeCache.txt") else ():
                        made = _made_with(place, f"{rel}/CACHEDIR.TAG")
                        if self.persons(place, made, ".") and not any(_inside(os.path.realpath(place), os.path.realpath(f"{root}/{rel}")) for root in (self.fixture, made)):
                            self.own(rel, rel, place, folder)
                            return True
            return True
        if os.path.isfile(f"{folder}/config.gypi") and not self.copied:
            for place in re.findall(r"\$\(srcdir\)/((?:\.\./)+\S+)", small_text(f"{folder}/Makefile")):
                if not _inside(real := os.path.realpath(f"{folder}/../{place}"), self.fixture) and os.path.exists(real):
                    self.own(rel, f"{rel}/Makefile", place, folder)
                    return True
        for file, source, made, more in RECORDS:
            text = re.sub("[\udc80-\udcff]+", "\n", small_text(f"{folder}/{file}"))   # ninja puts a number behind each path
            for name in re.findall(r'"([^"]*)"', "".join(re.findall(r'"include"\s*:\s*\[([^]]*)', text))) if file.endswith("Presets.json") else ():
                text += small_text(f"{folder}/{name}") if _inside(os.path.realpath(f"{folder}/{name}"), self.root) else ""
            source, at, more = ([_plain(m, file) for m in re.findall(p, text, re.M | re.A)] if p and text else [] for p in (source, made, more))
            made = made_at(at[0], rel) if at else next(filter(None, (_made_with(p, f"{rel}/{file}") for p in more)), "")
            place = next((p for p in source + (at if file != "config.status" else []) + more if self.persons(p, made, rel)), "")
            if not place:
                continue
            file = os.path.normpath(f"{rel}/{file}")
            if file.endswith(".ninja_deps"):
                self.own(file, file, place, "")
                continue
            if not file.endswith("Presets.json") and any(above in (".", rel) or rel.startswith(above + "/") for above in self.built):
                continue  # a part of a build that is named already
            if file.endswith(("Presets.json", "build.ninja")):
                self.add(file, re.escape(os.path.basename(file)), f"or a file that it includes names {place} in full: what is built or installed with it uses your folder",
                         "Write the path as seen from the project (${sourceDir}/... in a preset), or change it in the copy with [[setup]]")
                continue
            source = os.path.normpath(os.path.join(self.fixture, rel, source[0])) if source else ""
            start = next((os.path.relpath(source, root) for root in (self.fixture, self.typed, made) if root and _inside(source, root)), None)
            if rel != "." and start is not None and not _inside(os.path.normpath(f"/{start}"), f"/{rel}"):
                self.own(rel, file, place, folder)
                return True
            self.built.append(rel)
            clone = f" (git clone {shlex.quote(self.typed)} <new folder> makes one, of what is committed)" if os.path.exists(f"{self.typed}/.git") else ""
            self.add(file, BUILD_TOOL, f"leads to {place}: {LEADS}",
                     f"What belongs to this build lies among your source, or its source is not in the project, so ajx cannot take it out. Set task.fixture_dir to a clean copy of the project{clone}, or clean the project first. "
                     "A plain cp -r is not clean: it takes the old build along, and that still leads there")
        return False

    def own(self, thing, file, place, folder):
        """The build folder or record thing leads to place. The copy starts without what is in it."""
        said = "".join(small_text(f"{folder}/{name}") for name in ("Makefile", "build.ninja", "CMakeFiles/Makefile.cmake")) if folder else ""
        mine = []
        for name in sorted(os.listdir(folder), key=os.fsencode) if said else ():
            text = small_text(f"{folder}/{name}")
            if text and not name.startswith(".") and name not in said and "\0" not in text and self.fixture not in text:
                mine.append(name)
        self.add(file, BUILD_TOOL, f"leads to {place}: {LEADS}",
                 f"The copy starts without what is in {thing}{', so also without ' + ', '.join(mine[:8]) + ' (if one is yours, keep it elsewhere in the project)' if mine else ''}. "
                 f"Add a [[setup]] with run = {json.dumps('rm -rf ' + _shell_path(thing), ensure_ascii=False)}, then set it up the way you do it yourself, in the same [[setup]] or in the check")
        self.found[-1].own = thing

    def names(self, path, rel):
        """A file that names the person's folder by its full path."""
        folder = os.path.dirname(path)
        while os.path.basename(rel).lower() in ("makefile", "build.ninja") and _inside(folder, self.root):
            if any(os.path.isfile(f"{folder}/{f}") for f in ("CMakeCache.txt", "config.status")):
                return  # written by the build tool, which is looked at for itself
            folder = os.path.dirname(folder)
        text = "" if any(f.file == rel for f in self.found) else small_text(path)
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


LEADS = "a build, a test or an install in a copy would use or change files there, not the worker's"


def _made_with(place, record):
    """The folder at or above place that holds this record too: where the starting files were copied from by hand, with the record."""
    while os.path.isabs(place) and place != "/":
        if os.path.isfile(os.path.normpath(f"{place}/{record}")):
            return place
        place = os.path.dirname(place)
    return ""


def _plain(text, file):
    """The path in text, which Meson and CMake write as JSON in a file .json."""
    try:
        return json.loads(f'"{text}"') if file.endswith(".json") else text
    except ValueError:
        return text


def _shell_path(rel):
    """A relative path as a command takes it: not as an option, and quoted."""
    return shlex.quote(f"./{rel}" if rel.startswith("-") else rel)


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
