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

from . import ownvars, spec as specmod
from .owncopy import ABS_LITERAL, is_venv, made_at, site_files, small_text, venv_made_at
from .spec import _inside

# The build tools that write down, in full, where the source is and where the build folder was made: the file in the
# build folder, the two patterns, a [[setup]] command that may set it up again, and the command to name ("": see
# cmake_again). It removes only what the tool wrote: the person can have files of their own there, and the source can be
# there. Then, in build.ninja, the files that must change before a build goes back to the source (None: each build does),
# the commands that use the full paths in the build folder @ also when nothing changed, and what the command removes.
ONLY_TOOLS = "It removes only what the tool wrote"
MAKE_CLEAN = "It removes only what a build writes there; `make clean` takes each .o file"
BUILDS = (
    ("CMakeCache.txt", r"^CMAKE_HOME_DIRECTORY:INTERNAL=(.*?)\r?$", r"^CMAKE_CACHEFILE_DIR:INTERNAL=(.*?)\r?$", r"\bcmake\b", "", None, None, ONLY_TOOLS),
    # Without the cache, what CMake wrote for make and ninja still leads to the source.
    ("Makefile", r'\A# CMAKE generated file(?s:.*?)^CMAKE_SOURCE_DIR = "?(.*?)"?\r?$', r'\A# CMAKE generated file(?s:.*?)^CMAKE_BINARY_DIR = "?(.*?)"?\r?$', r"\bcmake\b", "", None, None, ONLY_TOOLS),
    # shortcut: not for a folder with a space in its name, which ninja's file quotes.
    ("build.ninja", r"--regenerate-during-build -S(\S+) -B", r"--regenerate-during-build -S\S+ -B(\S+)", r"\bcmake\b", "", None, None, ONLY_TOOLS),
    ("meson-info/meson-info.json", r'"source": *"([^"]*)"', r'"build": *"([^"]*)"', r"\bmeson\b",
     "rm -rf {build}/meson-private {build}/meson-info {build}/.ninja_log {build}/.ninja_deps && meson setup {build} {source}",
     r"^build build\.ninja: REGENERATE_BUILD (.*)$",
     # "ninja -C build test", "meson test -C build", "cd build && ninja test", "meson configure build -Dx=y": as commands, not in a comment or a text.
     r"""(?:^|[;&|(])[ \t]*(?:(?:env|time|exec|if|then|!|\w+=\S*)[ \t]+)*meson[ \t]+(?:test|install|devenv|dist)[ \t](?:[^;&|\n]*[ \t])?-C[ \t]*@"""
     r"""|(?:^|[;&|(])[ \t]*(?:(?:env|time|exec|if|then|!|\w+=\S*)[ \t]+)*meson[ \t]+configure[ \t](?:[^;&|\n]*[ \t])?@(?:[^;&|\n]*[ \t])?-D"""
     r"""|(?:^|[;&|(])[ \t]*(?:(?:env|time|exec|if|then|!|\w+=\S*)[ \t]+)*meson[ \t]+configure[ \t](?:[^;&|\n]*[ \t])?-D[^;&|\n]*[ \t]@"""
     r"""|(?:^|[;&|(])[ \t]*(?:(?:env|time|exec|if|then|!|\w+=\S*)[ \t]+)*(?:ninja|samu)[ \t](?:[^;&|\n]*[ \t])?-C[ \t]*@(?:[^;&|\n]*[ \t])?(?:test|install|benchmark|dist|reconfigure)(?:$|[\s;&|)"'])"""
     r"""|(?:^|[;&|(])[ \t]*(?:(?:env|time|exec|if|then|!|\w+=\S*)[ \t]+)*cd[ \t]+@[ \t]*(?:&&|;|\n)\s*(?:meson[ \t]+(?:test|install|devenv|dist)(?:$|[\s;&|)"'])|meson[ \t]+configure[ \t](?:[^;&|\n]*[ \t])?-D|(?:ninja|samu)[ \t](?:[^;&|\n]*[ \t])?(?:test|install|benchmark|dist|reconfigure)(?:$|[\s;&|)"']))""", ONLY_TOOLS),
    ("config.status", r"^srcdir='?(.*?)'?$", r"^ac_pwd='?(.*?)'?$", r"\bconfigure\b", "cd {build} && {up}/configure && make clean", None, None, MAKE_CLEAN),
)
CMAKE_GENERATOR = re.compile(r"^CMAKE_GENERATOR:INTERNAL=(.*?)\r?$", re.M)
CMAKE_PARTS = re.compile(r"_deps(?:/|\Z)")   # FetchContent makes it, and makes it again with the build
# Makefiles of configure name their folder in full (abs_builddir = ...); this is a use of that name.
FULL_IN_MAKE = re.compile(r"^[^#\n]*\$[({]abs_(?:top_)?(?:builddir|srcdir)[)}]", re.M)
FULL_IN_NINJA = re.compile(r" (?:COMMAND|ARGS|LINK_ARGS) = (.*)")
MESONS_OWN = re.compile(r" --internal (\w+) ")
MESON_SETUP = re.compile(r"\bmeson\s+setup\b")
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
# What rustc writes for env!("CARGO_MANIFEST_DIR"): the value that is in the program.
RUST_DEP = re.compile(r"# env-dep:\w+=(/.*?)\r?\Z", re.A)
RUST_SCRIPT = re.compile(r"cargo::?(?!warning=)[\w-]+=[^/]*(/.*?)\r?\Z", re.A)   # a build script's word to cargo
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
    look.commands_on_path()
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
    look = _look_back(spec, workspace)
    return "; ".join(f.text for f in look.found if f.stops) if look else ""


def _look_back(spec, workspace, after=False):
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return None
    look = _WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), spec, after)
    look.walk()
    return look


class _WaysBack:
    def __init__(self, fixture, root, copied, leave_out, spec, after=False):
        self.fixture, self.typed = os.path.realpath(fixture), os.path.normpath(fixture)  # the person's folder
        self.root = root  # the folder looked at: the same, or a workspace
        self.copied, self.leave_out = copied, leave_out
        self.setup = [c.get("run") or "" for c in spec.get("setup") or ()]
        self.commands = [c.get("run") or "" for key in ("setup", "preflight", "verify") for c in spec.get(key) or ()]   # every command of the trial
        self.besides = ownvars.besides((self.fixture, self.typed))
        self.built, self.found = [], []
        self.quiet, self.relative = [], {}   # folders that a tool made for itself; those of a configure that are named already, and the source of each
        self.apart = []     # builds inside one of built that are named for themselves
        self.after = after  # a check ran: a build that would go back is no use of the person's folder yet
        self.waiting = []   # Meson build folders of a workspace that are right until something changes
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
                if (name, value) in seen or not isinstance(value, str) or ownvars.kept(name) or paths.value(value) == value:
                    continue
                seen.add((name, value))
                self.found.append(StartingFile(name, (
                    f"the trial sets {name} to a path in your own folder of starting files: worker and checks use that folder, not the workspace. "
                    "Write the path as seen from the workspace")))

    def commands_on_path(self):
        """Names the commands on the person's PATH that are links into the starting files, as `npm link` makes them."""
        found = {}
        for folder in dict.fromkeys((os.environ.get("PATH") or "").split(os.pathsep)):
            if not os.path.isabs(folder) or _inside(os.path.realpath(folder), self.fixture):
                continue  # the workspace uses its own (ownvars)
            try:
                entries = sorted(os.scandir(folder), key=lambda e: os.fsencode(e.name))
            except OSError:
                continue
            for entry in entries:
                if entry.is_symlink() and _inside(os.path.realpath(entry.path), self.fixture):
                    found.setdefault(entry.name, entry.path)
        if found:
            name, path = next(iter(found.items()))
            self.found.append(StartingFile(path, (
                f"the command {name} on your PATH{f' (and {len(found) - 1} more)' if len(found) > 1 else ''} is a link into your own folder of starting files: a worker or "
                "a check that calls it by name runs your file, not the workspace's. Call it by its path in the project")))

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
        for above in self.built:
            if (above == "." or rel.startswith(above + "/")) and not any(
                    (above == "." or other.startswith(above + "/")) and (rel + "/").startswith(other + "/") for other in self.apart):
                return  # a part of a build folder that is named already
        for file, source, made, setup, again, later, full, removes in BUILDS:
            text = small_text(os.path.join(folder, file))
            source, at = re.search(source, text, re.M), re.search(made, text, re.M)
            if not source or not at:
                continue
            source, at = source[1], at[1]
            if not again:
                source, at = source.replace("\\ ", " "), at.replace("\\ ", " ")
            first = at
            if self.copied:   # where the person's was made: the copy may be set up again since
                theirs = re.search(made, small_text(os.path.join(self.fixture, rel, file)), re.M)
                first = (theirs[1] if again else theirs[1].replace("\\ ", " ")) if theirs else first
            made = made_at(first, rel)
            if file == "config.status" and not os.path.isabs(source):
                self.configured(folder, rel, source, at, setup)
                continue
            if not self.persons(source, made) or file in ("Makefile", "build.ninja") and (not made or os.path.isfile(f"{folder}/CMakeCache.txt")):
                continue  # CMake writes a Makefile in each folder: the topmost one is looked at, and what is there beside a cache of its own is not used
            self.built.append(rel)
            waits = later and at == first and (self.after or not _newer_than_build(folder, later)) and not self.runs(full, rel) \
                and not self.full_paths(folder, made)
            if waits and self.copied:
                self.waiting.append(rel)
                return
            real = os.path.realpath(source)
            start = os.path.relpath(real, self.fixture if _inside(real, self.fixture) else os.path.realpath(made))
            command = again.format(build=_shell_path(rel), source=_shell_path(start), up=_shell_path(os.path.relpath(start, rel))) if again \
                else self.cmake_again(folder, rel, start, text)
            file = os.path.normpath(f"{rel}/{file}")
            cure = (f"with the options you use: add a [[setup]] with run = {json.dumps(command, ensure_ascii=False)}. {removes}. "
                    "Or build in a folder outside the starting files")
            if waits:
                self.found.append(StartingFile(file, (
                    f"starting files: {file} was made for {source}: a plain build in the copy is right until meson.build or an option changes, "
                    "but `meson test`, `meson install` and a run_target use the files in that folder, not the worker's. ajx looks after the worker and after each check, and "
                    "says \"could not check\" in place of a verdict when one of these ran. To be safe, set it up again in the copy, " + cure), cured=self.cures(setup)))
                return
            self.add(file, setup, f"was made for {source}: a build or test there uses that folder and may write into it, so a check would judge "
                     "your source, not the worker's", "Set it up again in the copy, " + cure)
            return

    def runs(self, command, rel):
        """A command of the trial names the build folder rel and uses what it holds. One that sets a build folder up first
        may be right: ajx looks after it."""
        uses = re.compile("(?m)" + command.replace("@", r"""["']?(?:\./)?""" + re.escape(rel).replace("@", "[@]") + r"""/?["']?(?:$|[ \t;&|)])"""))
        return any(uses.search(text) and not MESON_SETUP.search(text) for text in self.commands)

    def full_paths(self, folder, made):
        """A Meson build runs something with the full path of the folder it was made for, as a custom_target with files()
        does. What a run_target runs counts when a command of the trial has its name. Meson's own helpers do not count, but
        for exe, which runs the project's."""
        counts = True
        for line in small_text(os.path.join(folder, "build.ninja")).split("\n") if made else ():
            if line.startswith("build "):
                target = line.removeprefix("build meson-internal__").partition(":")[0]
                counts = not line.startswith("build meson-internal__") or any(
                    re.search(r"""(?:^|\s)""" + re.escape(target) + r"""(?:\Z|[\s;&|)"'])""", text) for text in self.commands)
            found = FULL_IN_NINJA.match(line)
            if found and counts and made.replace(" ", "$ ") in found[1]:
                own = MESONS_OWN.search(found[1])
                if not own or own[1] == "exe":
                    return True
        return False

    def cmake_again(self, folder, rel, start, text):
        """The command that sets the CMake build folder rel up again for the source start. What CMake keeps of the parts it
        fetched goes too. It passes by what is not of this build: a file of the person with the same name, and another build
        inside (build/ in a source folder that is built too, an ExternalProject), which this one does not set up again: it is
        named for itself."""
        generator, found = "", CMAKE_GENERATOR.search(text)
        if found and found[1] != "Unix Makefiles":
            generator = f"-G {shlex.quote(found[1])} "
        elif not found and "ninja_required_version" in text:
            generator = "-G Ninja "
        by, others = [], []

        def look(path):
            for entry in sorted(os.scandir(path), key=lambda e: os.fsencode(e.name)):
                part = os.path.relpath(entry.path, folder)
                if entry.name == "CMakeFiles" and entry.is_dir(follow_symlinks=False):
                    made = os.listdir(entry.path)
                    if not any(name.endswith(".dir") or name in ("CMakeDirectoryInformation.cmake", "TargetDirectories.txt", "cmake.check_cache") for name in made):
                        by.append(part)
                elif entry.is_dir(follow_symlinks=False):
                    look(entry.path)
                elif entry.name == "CMakeCache.txt" and path != folder:
                    found = re.search(BUILDS[0][1], small_text(entry.path), re.M)
                    if not found:
                        by.append(part)
                    elif not CMAKE_PARTS.match(part):
                        by.append(os.path.dirname(part))
                        others.append(by[-1])
        look(folder)
        by = [part for part in by if not any(part.startswith(other + "/") for other in others)]   # not a part of another build
        self.apart += [os.path.normpath(os.path.join(rel, part)) for part in by if part in others]
        top = _as_path(rel)
        passed = " -o".join(f" -path {shlex.quote(_glob_text(f'{top}/{part}'))} -prune" for part in by)
        return (f"find {_shell_path(rel)}{passed}{' -o' if by else ''} -name CMakeCache.txt -exec rm -f {{}} + -o -name CMakeFiles -prune -exec rm -rf {{}} + && "
                f"cmake {generator}-S {_shell_path(start)} -B {_shell_path(rel)}")

    def configured(self, folder, rel, source, at, setup):
        """configure was started by a path as seen from the build folder, and its Makefiles still name that folder in full.
        That matters when one of them uses that name, as a test that starts $(abs_builddir)/program does."""
        if self.copied or not self.persons(at, made_at(at, rel)):
            return
        start = os.path.realpath(os.path.join(folder, source))
        if any(start == os.path.normpath(os.path.join(its, os.path.relpath(rel, above))) for above, its in self.relative.items()):
            return  # a part of the source with its own configure: the one above sets it up again too
        for path, folders, files in os.walk(folder):
            folders.sort(key=os.fsencode)
            used = os.path.join(path, "Makefile")
            if "Makefile" in files and not os.path.islink(used) and FULL_IN_MAKE.search(small_text(used)):
                break
        else:
            return
        self.relative[rel] = start
        program = os.path.normpath(f"{source}/configure")
        command = _shell_path(program if program.startswith("..") else f"./{program}") + " && make clean"
        if rel != ".":
            command = f"cd {_shell_path(rel)} && {command}"
        file = os.path.relpath(used, self.root)
        self.found.append(StartingFile(file, (
            f"starting files: {file} was made by configure in {at} and uses that folder by its full path ($(abs_builddir) or the like): a test there "
            "can run your program, not the worker's. Set it up again in the copy, with the options you use: add a [[setup]] with run = "
            f"{json.dumps(command, ensure_ascii=False)}. {MAKE_CLEAN}"), cured=self.cures(setup)))

    def settled(self, folder, rel):
        """The file belongs to a build folder that is named already, to a folder that a tool made for itself (it has a
        CACHEDIR.TAG, or a .gitignore that leaves everything out), or is written by a config.status that is looked at for itself."""
        if any(above == "." or rel.startswith(above + "/") for above in (*self.quiet, *self.built)):
            return True
        while _inside(folder, self.root):
            if folder not in self.generated:
                if folder != self.root and (os.path.isfile(f"{folder}/CACHEDIR.TAG") or COMMENTS.sub("", small_text(f"{folder}/.gitignore")).strip() == "*"):
                    self.rust(folder)
                    self.quiet.append(os.path.relpath(folder, self.root))
                    return True
                self.generated[folder] = os.path.isfile(f"{folder}/config.status")
            if self.generated[folder] and WRITTEN.search(rel):
                return True
            folder = os.path.dirname(folder)
        return False

    def rust(self, folder):
        """Names cargo's folder when a program in it holds the path of the person's folder, or a build script told cargo to
        link from there: cargo takes both as they are in the copy."""
        if self.copied or "created by cargo" not in small_text(f"{folder}/CACHEDIR.TAG"):
            return
        for path, folders, files in os.walk(folder):
            folders[:] = sorted((f for f in folders if f != "incremental"), key=os.fsencode)
            for name in sorted(files, key=os.fsencode):
                script = name in ("output", "stdout")   # what a build script said: its place differs between versions of cargo
                if not script and not name.endswith(".d") or os.path.islink(f"{path}/{name}"):
                    continue
                for line in small_text(f"{path}/{name}").split("\n"):
                    found = RUST_DEP.match(line) or script and RUST_SCRIPT.match(line)
                    place = os.path.realpath(found[1]) if found else ""
                    if not found or not _inside(place, self.fixture) or _inside(place, folder):
                        continue
                    rel = os.path.relpath(folder, self.root)
                    self.found.append(StartingFile(rel, (
                        f"starting files: {rel} was built in your folder, and a program or a build script there holds {found[1]}: cargo does not build it again in "
                        "the copy, so a test can read your files in place of the worker's. Let cargo build it again in the copy: add a [[setup]] with "
                        'run = "cargo clean"'), cured=self.cures(r"\bcargo\s+clean\b")))
                    return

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
        text = COMMENTS.sub("", _lines_with(data, [os.fsencode(f) for f in folders], None if SOURCE_FILES.search(rel) else 50).decode("utf-8", "surrogateescape"))
        for person in folders:
            if person not in text:
                continue
            # shortcut: only a path that is written out in the file; one put together from variables is not seen.
            for m in _named(person).finditer(text):
                if self.copied and _inside(os.path.realpath(m[1]), self.root) or ownvars.other_path(text, m.start(1), self.besides):
                    continue
                if SOURCE_FILES.search(rel) and (not rel.endswith("package.json") or SOURCE_LINK.search(text, 0, m.start(1))):
                    self.add(rel, re.escape(os.path.basename(rel)),
                             f"names {m[1]} in full: the tool takes its source from there, so a check would judge your source, not the worker's",
                             f"Write the path as seen from {rel}, or change it in the copy with [[setup]]")
                    return
                if not self.copied and rel not in self.naming:
                    self.naming.append(rel)
                    self.named = self.named or m[1]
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


def _newer_than_build(folder, later):
    """Whether ninja would first make build.ninja again: a file that its own rule needs is newer. later finds these files."""
    build = os.path.join(folder, "build.ninja")
    needs = re.search(later, small_text(build), re.M)
    if not needs:
        return False
    made = os.stat(build).st_mtime_ns
    names = [os.path.join(folder, name.replace("\0", " ")) for name in needs[1].replace("$ ", "\0").split()]
    return any(os.path.exists(name) and os.stat(name).st_mtime_ns > made for name in names)


def _lines_with(data, folders, most):
    """The lines of data that hold one of the folders, at most that many; None: all."""
    out, start = [], 0
    while most is None or len(out) < most:
        found = [at for at in (data.find(folder, start) for folder in folders) if at >= 0]
        if not found:
            break
        end = data.find(b"\n", min(found)) + 1 or len(data)
        out.append(data[data.rfind(b"\n", 0, min(found)) + 1:end])
        start = end
    return b"".join(out)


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


def _glob_text(path):
    return re.sub(r"([\\*?\[])", r"\\\1", path)


def _shell_path(rel):
    """A relative path as a command takes it: not as an option, and quoted."""
    return shlex.quote(_as_path(rel))


def _as_path(rel):
    return f"./{rel}" if rel.startswith("-") else rel


def used_persons(spec, workspace, since):
    """Says that a check used the person's folder, "" when nothing shows it: since then (nanoseconds) it wrote a log of
    tests or of an install (meson-log.txt is that of the setup) in a Meson build folder that was made for the person's folder. `meson test` and `meson install` take the
    programs from there. Or a file leads back since a check: Meson set its build up again for the person's source."""
    look = _look_back(spec, workspace, True)
    for f in look.found if look else ():   # nothing did before the checks
        if f.stops:
            return f"a check changed it: {f.text}"
    for folder in look.waiting if look else ():
        logs = os.path.join(look.root, folder, "meson-logs")
        for name in sorted(os.listdir(logs)) if os.path.isdir(logs) else ():
            # A file's time is that of the last tick of the clock.
            if name.endswith(".txt") and name != "meson-log.txt" and os.lstat(f"{logs}/{name}").st_ctime_ns >= since - 20_000_000:
                return (f"the check ran `meson test` or `meson install` in {folder}, which was made for your folder: it used the programs there, "
                        "not the workspace's")
    return ""
