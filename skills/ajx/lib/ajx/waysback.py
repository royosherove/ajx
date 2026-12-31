"""Starting files that lead back to the person's own folder.

Some starting files hold the full path of the person's own folder, and the copy of such a file still leads there: a
check would judge the person's source in place of the worker's, and a build may write into the person's folder.
owncopy settles what can be settled without guessing (git, Python environments, links). What a build tool made for one
place, only a person can make again: ajx names it, and no worker starts while it leads back. A build folder of its own
starts empty in the copy. What is written to (a place to install in, a preset's build folder) stops the start before
[[setup]], which would write there already. ajx never says how to build: whatever it said would be wrong for somebody. The
Go CLI does the same (internal/spec/waysback.go)."""

import collections
import io
import itertools
import json
import os
import re
import shlex
import shutil
import struct
import urllib.parse
from dataclasses import dataclass

from . import asks, doctor_compose, spec as specmod
from .owncopy import ABS_LITERAL, GIT_OWN, ask_git, helper_of, imported, in_git, is_venv, kernel_env, link_target, paths_in, same_venv, server_of, servers_in, site_entries, site_files, site_links, small_text, tracked, venv_made_at, working_in
from .spec import _inside, gradle_cache

# Where a tool writes down where it worked: the file, and patterns for its source, for the folder it worked in and for more
# places that it uses. configure writes its folder down always, so that alone says nothing.
PRESET = r'"(?:binaryDir|installDir|CMAKE_INSTALL_PREFIX)"\s*:\s*(?:\{[^{}]*"value"\s*:\s*)?"([^"]*)"'
RECORDS = (
    ("CMakeCache.txt", r"^CMAKE_HOME_DIRECTORY:\w+=(.*?)\r?$", r"^CMAKE_CACHEFILE_DIR:\w+=(.*?)\r?$", r"^CMAKE_INSTALL_PREFIX:\w+=(.*?)\r?$"),
    ("meson-info/meson-info.json", r'"source": *"([^"]*)"', r'"build": *"([^"]*)"', None),
    ("config.status", r"^srcdir='?(.*?)'?$", r"^ac_pwd='?(.*?)'?$", r'^S\["\w*(?:prefix|dir)"\]="(.*?)"$'),
    (".ninja_deps", None, None, r"(/[^\x00-\x1f]+?)(?:[\x00-\x1f]|[\udc80-\udcff]{3}|\Z)"),
    ("build.ninja", None, None, r"""(?:^|[\s=:'"]|-[A-Za-z])(/[^\s:$'"]+)"""),
    ("CMakePresets.json", None, None, PRESET),
    ("CMakeUserPresets.json", None, None, PRESET),
)
# A package of Yarn's Plug'n'Play in a cache outside the project, and the commands that look all of them up anew.
PNP_PLACE = re.compile(r'"packageLocation": *"((?:\.\./)+(?:[^"/]+/)*?)[^"/]*\.zip/')
PNP_CURE = re.compile(r"""\byarn(?:pkg|-berry|[@-]?[\d.]+|@\w+)?(?:\.c?js)?(?:[ \t]+(?:--cwd[ \t]+[^\s-]\S*|-\S+|workspaces|workspace[ \t]+[^\s-]\S*))*[ \t]+(?:install|add|up|remove|rebuild|dedupe|focus)(?:[\s;&|)}>'"]|$)|(?:^|[;&({]|\|\||[ \t]-\w*c[ \t]+['"]|\b(?:corepack|npx(?:[ \t]+-y)?|then|do|else|env|exec|command|sudo|nohup|time|node)[ \t])[ \t]*(?:\w+=\S*[ \t]+)*(?:[\w./-]*/)?yarn(?:pkg|-berry|[@-]?[\d.]+|@\w+)?(?:\.c?js)?(?:[ \t]+(?:--cwd[ \t]+[^\s-]\S*|--[a-gi-uw-z]\S*))*[ \t]*(?:$|[;&|)}#>'"\r]|\d>)""", re.M | re.A)
OTHER_FOLDER = re.compile(r"""(?m)^(?:.*[\s;&|()\\"'`])?(?:cd|pushd)(?:[ \t;&|)<>\\$].*)?$""", re.A)   # a command, not a name: ci-cd/a
_STOPS_SERVERS = re.compile(r"(?:^|[;&|(])[ \t]*(?:(?:sudo|exec|xargs|if|then|else|do|source|\.|(?:ba|z)?sh|g?make|just|task|(?:npm|pnpm|yarn|bun)(?:[ \t]+run)?)[ \t]+(?:-\S+[ \t]+)*)?(?:[\w./-]*/)?(?:(?:p|fuser[ \t]+-)?kill|[\w-]*stop[\w-]*(?:\.\w+)?)(?:[\s;&|)]|$)", re.A)   # ./stop.sh, sh bin/stop, make stop
CONFIG_FILES = re.compile(r'^config_files="([^"]*)"', re.M)
PATH_FLAG = re.compile(r"""(?:^|[\s"'=])-(?:L|(?:I|isystem|iquote|idirafter|include)\s*)["']?(?:\$[({](\w+)[)}]|(/[^\s"'\\]+))""", re.A)
NO_COMPILER = re.compile(r"^\s*#|(?:^|[\s=/])perl\s|\bPERL\b|\bTEST_LOG_DRIVER\b", re.A)
SUB_CONFIGS = re.compile(r'^S\["subdirs"\]="(.*)"$', re.M)
PATH_NAME = re.compile(r"""^(\w+)[ \t]*[:?]?=[ \t]*["']?(?:\$[({](\w+)[)}]|(/[^\s"'\\]+))\S*[ \t]*(?:#.*)?$""", re.M | re.A)
BUILD_TOOL = r"\b(?:rm|cmake|configure|meson|cargo)\b"
# What a cargo target keeps of the project's path: in a program (env!), in a build script's word to the linker, as the source
# of a build that a build script made.
CARGO = re.compile(r"^(?:# env-dep:(CARGO_BIN_EXE_)?\w+=|cargo::?(?!warning=)[\w-]+=[^/\n]*|CMAKE_HOME_DIRECTORY:INTERNAL=|srcdir='?"
                   r'|.*?"source": *")(/[^\'"\r\n]*)', re.M | re.A)
# They say where a tool takes source from.
SOURCE_FILES = re.compile(r"(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)\Z")
# They only tell what was, or are ajx's or git's own (owncopy): nothing works with a path in them.
PAST_FILES = re.compile(
    r"(?:^|/)(?:__pycache__|\.(?:pytest|mypy|ruff)_cache|\.cache|\.hypothesis|\.next|\.nuxt|\.nx/(?:workspace-data|cache/terminalOutputs)|\.pdm-build|\.nyc_output|\.idea|htmlcov|lcov-report|test-results|[\w.-]+\.egg-info|\.gocache|\.zig-cache|bootsnap|storage/framework/views)/|"
    r"(?:\.(?:log(?:\.\d+)?|map|tsbuildinfo|lcov|sarif|prof)|(?:^|/)(?:CMakeConfigureLog\.yaml|nohup\.out|terminalOutput|\.git|\.pdm-python|trial\.toml|\.\w+_history|\.[\w.]+cache|tags|TAGS|clover\.xml|l?cov(?:erage)?(?:[._-][\w.-]*)?\.(?:json|xml|info|out)|(?:TEST-|junit)[^/]*\.xml))\Z", re.A)
# What a Next.js build runs. Each one has the full names of its sources for itself; what a program looks up beside them has file:// before it, and a folder can stand there as the settings give it.
NEXT_SERVER = re.compile(r"((?:.*?/)?\.next)/(?:.*/)?server/.*\.js\Z")
TURBO_PACK = re.compile(r"(?:^|/)[0-9a-f]{16}\.tar\.zst\Z")
PATHLIB = re.compile(b"pathlib")   # far faster than `in`
RUST_SOURCE = re.compile(r"/rustc/[0-9a-f]{40}/|/\.cargo/registry/|[^/]library/(?:std|core|alloc)/")
TAKES_FOLDER = re.compile(r'\.Dir\(|path\.Split\(|"/?\.\.["/]')
CALLS_ITSELF = re.compile(r"^(?:[^/\n]|/[^/\n])*\bruntime\.Caller\(0\)", re.M | re.A)   # not in a comment
MAKES = re.compile(r"\.(?:c|cc|cpp|cxx|mm?|s|asm|f\d*|go|pyx|swift|hs|ml|zig|ll|nim|cr|pas|odin|l?o)\Z", re.I | re.A)
LIBRARY = re.compile(r"(lib)?([^.]+).*\.(?:so|a|dylib)(?:\.[\d.]+)?\Z", re.A)
BUILD_FILES = re.compile(r"(?:(?:gnu)?makefile.*|.*\.(?:mk|gyp|gemspec|cabal|pro|sh|zig|nimble)|justfile|go\.mod|taskfile.*|rakefile|extconf\.rb|setup\.(?:py|cfg)|pyproject\.toml|(?:cargo|package|dune)[^/]*|build(?:\..*)?|meson\.build|cmakelists\.txt|sconstruct|\.?tup.*|wscript|.*_build\.py)\Z", re.I | re.A)
# A folder that a tool makes anew, and so is target beside a MADE_BY. A folder that is only called cache can hold source.
KNOWN_CACHE = re.compile(r"(?:^|/)(?:\.(?:cp|parcel-|sass-|babel-|webpack-|rpt2_|phpunit\.|php-cs-fixer\.)cache|(?:var|bootstrap|framework)/cache|target)\Z", re.A)
MADE_BY = ("dbt_project.yml", "pom.xml", "build.sbt", "project.clj", "Cargo.toml")
HIVE_PLACE = re.compile(rb'(Default Hive database[\s\S]{1,8}?)?file:(/[^\x00-\x1f"]{1,1000}?) ?(?:[\x00-\x1f]|\Z)')
# A command that only takes things out of the workspace, or a cure that ajx prints beside those. And one of a [[preflight]] that only looks.
_ONLY_REMOVES = re.compile(r"(?:rm|sed -i\S*|git ls-files|git update-index)[ \t](?:[^\x60$]|\$[^(])*|find[ \t].* -delete", re.A)
_ONLY_LOOKS = re.compile(r"(?:command -v|which|test|\[)[ \t][^\x60(]*|[\w./-]+ --version|(?:java|javac) -version|(?:docker|podman|go) (?:info|version)|true", re.A)
KEEPS_IT = (".gitignore", ".gitkeep", ".keep")   # so that git has the empty folder
# Databases of tools that only read a path in them.
QUIET_STORES = re.compile(r"(?:^|/)(?:\.coverage(?:\.[^/]*)?|\.testmondata|\.(?:dvc|vs|vscode)/.*)\Z", re.A)
COVERAGE_DATA = re.compile(r"(?:^|/)\.coverage(?:\.[^/]+)?\Z", re.A)   # .coverage.<machine>.<process>.<random>
# A cache of Gradle outside the project that keeps the full paths of the project.
GRADLE_PLACE = re.compile(r"^[ \t]*(?:systemProp\.)?org\.gradle\.projectcachedir[ \t]*[=:][ \t]*(/.*?)[ \t\r]*$", re.M)
# Binary files that nobody works with a path from: pictures, documents, packed files, records to look at, what a debugger reads.
QUIET_BINARIES = re.compile(
    r"\.(?:png|jpe?g|gif|webp|ico|bmp|tiff?|psd|heic|mp[34]|mov|wav|webm|avi|mkv|ogg|flac|ttf|otf|woff2?|eot|pdf|docx?|xlsx?|pptx?|od[tsp]|zip|t?gz|bz2|xz|zst|7z|rar|tar|jar|war|whl|egg|gem|nupkg|deb|rpm|dmg|iso"
    r"|pyc|pyo|elc|class|beam|hprof|heapsnapshot|trace|sw[op]|pdb|dwo|dwp|gcno|gcda|dll|exe|wasm|wandb|doctree)\Z|-(?:wal|shm|journal)\Z|(?:^|/)(?:labels\.cache|(?:\.?doctrees|\.gradle|\.kotlin)/.*|events\.out\.tfevents\.[^/]*|perf\.data[^/]*|core(?:\.\d+)?)\Z", re.I | re.A)
# The name of a source file: assert() and the traces of an error have it in what they build or keep. shortcut: one that a program writes is not seen.
COMPILED_FROM = rb"[chsdmlSCH]|cc|cpp|cxx|c\+\+|hh|hpp|hxx|inl|inc|ipp|tcc|mm|asm|f\d*|rs|go|pyx|pxd|swift|hs|mli?|zig|y|yy|ll|cu|nim|cr|ad[bs]|pas|odin"
SOURCE_NAME, COMPILED_NAME = (re.compile(rb"(/[^\x00-\x20\x7f\"'`:;,()<>]*?\.(?:" + kinds + rb"))(?:[^\w./-]|\Z)", re.A) for kinds in (
    COMPILED_FROM + rb"|pyi?|java|kts?|scala|clj|rb|php|exs?|[eh]rl|cs|fs|vb|jl|lua|[cm]?jsx?|[cm]?tsx?|vue|svelte", COMPILED_FROM))   # a program can start the script that it names
CONTROL = re.compile(r"[\x00-\x08\x0e-\x1a]")   # of a small binary file with no zero in it
JOURNAL = re.compile(r"(?:^|/)\d{6}\.log\Z", re.A)   # of a database of the kind of LevelDB, not a log for people
NEXTFLOW = re.compile(r"((?:.*/)?(?:\.nextflow(?=/)|[^/]+(?=/[0-9a-f]{2}/[0-9a-f]{30}/\.command\.)))", re.A)
NEXTFLOW_MAKES = re.compile("[0-9a-f]{2}|stage-.*|tmp|collect-file|conda|singularity")
SQLITE = "SQLite format 3\0"   # what such a database begins with
# What CMake and configure write among the source when they build there.
MADE_FILES = re.compile(
    r"(?:^|/)(?:CMakeFiles|_deps|[\w.-]+-prefix|\.deps|\.libs)/|(?:\.(?:l?a|lo|pc|ninja)|(?:^|/)(?:GNUm|[Mm])akefile(?:\.in)?|(?:^|/)(?:libtool|configmake\.h|config\.status|CMakeCache\.txt|"
    r"compile_commands\.json|install_manifest\.txt|DartConfiguration\.tcl|(?:cmake_install|CTestTestfile|CPack\w*Config)\.cmake))\Z", re.A)
# Read by people, who do not follow a "cd ~/work/app" in it; an agent follows one in its instructions.
PROSE_FILES = re.compile(
    r"(?:\.(?:md|mdx|markdown|rst|adoc|asciidoc|org|rdoc|html?)|(?:^|/)(?:README|[Rr]eadme|CHANGE[A-Z]*|HISTORY|NEWS|LICEN[CS]E|COPYING|CONTRIBUTING|AUTHORS|INSTALL|TODO|NOTES|HACKING)(?:\.txt)?)\Z")
AGENT_FILES = re.compile(r"(?:^|/)(?:(?:AGENTS?|CLAUDE|GEMINI|SKILL|copilot-instructions)(?:[.-]\w+)*\.md\Z|\.(?:agents|claude|codex|cursor|gemini|kiro)/)", re.I | re.A)
FROM_HOME = ("~", "$HOME", "${HOME}", "$(HOME)", '~"', '$HOME"', '${HOME}"', '$(HOME)"')   # "$HOME"/work/app
ALIAS_FILES = re.compile(r"(?:\.(?:[cm]?[jt]sx?|vue|svelte|astro|css|s[ac]ss|less)|(?:^|/)[jt]sconfig[^/]*\.json)\Z")   # there "~/server/db" is the source folder of the project (Nuxt, Remix)
PNPM_PROGRAM = re.compile(r"""\$basedir\w*"?/'?([^"'\n]+)""", re.A)
MADE_TEXT = re.compile(r"generated (?:automatically )?(?:by|from)[^\n]*(?:config|cmake|\.in\b)", re.I | re.A)


@dataclass
class StartingFile:
    file: str            # as seen from the starting files
    text: str
    stops: bool = False  # no worker starts while the workspace's copy leads there
    cured: bool = False  # a [[setup]] command seems to settle it; the run looks again
    early: bool = False  # no [[setup]] starts either: it would write there already
    calm: bool = False   # to know: a NOTE, no warning
    own: str = ""        # a build folder of its own, or a record: the copy starts without what is in it
    note: str = ""       # the one file that is left in it, which says so


def starting_files(spec, texts=True):
    """The starting files that lead back to the person's own folder, before anything is copied. texts: also the files that
    only name the folder, for which each file is read, and the Python environments outside."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return []
    look = _WaysBack(fixture, os.path.realpath(fixture), False, specmod.fixture_leaves_out(spec), "".join(f"{c.get('run') or ''}\n" for c in spec["setup"]), texts, spec=spec)
    look.walk()
    look.asked_where()
    look.say_names()
    look.say_configured()
    look.say_running()
    if texts:
        look.say_coverage()
        look.old_build(spec)
        look.pythons(spec)
    return look.found


def starting_file_words(spec):
    """The texts that validate and a run print as warnings, and as notes."""
    found = starting_files(spec)
    return [f.text for f in found if not f.cured and not f.calm], [f.text for f in found if f.calm]


def starting_file_warnings(spec):
    return starting_file_words(spec)[0]


def leads_back(spec, workspace, next, was=""):
    """Why nothing may start in the prepared workspace, "" for none: what leads to the person's own folder. next: "setup":
    only what a command there would write to; "worker": and what take_out emptied and nobody set up again; "check"; "teardown":
    not where a tool only takes source from. was: where the workspace was before it was archived."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    look = _WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), "", was=was and os.path.realpath(was))
    look.walk()
    out = [f.text for f in look.found if f.early or f.stops and next != "setup" and (next != "teardown" or not SOURCE_FILES.search(f.file))]
    for f in starting_files(spec, False) if next == "worker" else ():
        if f.note and small_text(os.path.join(look.root, f.note)).startswith(NOTE):
            out.append(f"{f.own} in the workspace is empty: {f.text.removeprefix('starting files: ')}")
    return "; ".join(out)


def take_out(spec, workspace):
    """Empties the workspace's copy of each build folder that leads back: no command there can then use or change the person's."""
    for f in starting_files(spec, False):
        at = os.path.join(workspace, f.own)
        if f.own and os.path.exists(at):
            os.chmod(os.path.dirname(at), 0o755)
            for folder, _, _ in os.walk(at):   # one that nobody may write in, as a module cache has them
                os.chmod(folder, 0o755)
            shutil.rmtree(at) if os.path.isdir(at) else os.remove(at)
            if os.path.basename(f.own) != ".ninja_deps":
                os.mkdir(at)
            if f.note:   # with the name that a [[setup]] may want to remove; the tools take it for an empty one
                os.makedirs(os.path.dirname(os.path.join(workspace, f.note)), exist_ok=True)
                with open(os.path.join(workspace, f.note), "w", encoding="utf-8", errors="surrogateescape") as handle:
                    handle.write(f"{NOTE} {f.own}: it leads to your own folder. Set it up again.\n")


def _underscored(name):
    return name.replace("-", "_")   # the package fast-math makes fast_math.so


def _glued(person, name):
    """name, which stands behind the folder person, is no source file but the name of another one and the next text right behind it, as Rust puts them: data.txt and src/main.rs."""
    return not os.path.lexists(person + name) and bool(RUST_SOURCE.search(name) or any(
        "/" not in name[i - 1:i + 1] and os.path.isfile(f"{person}{name[:at]}/{name[i:]}")
        for at in range(len(name)) if os.path.isdir(person + name[:at]) for i in range(at + 1, len(name))))   # Rust names a source as seen from the folder of its package


def _opened(path):
    try:
        return open(path if os.path.isfile(path) else os.devnull, "rb")
    except OSError:
        return io.BytesIO()


def _length(handle):
    return handle.seek(0, os.SEEK_END)


def _pieces(handle, parts):
    """All of the parts of a file, 4 MB at a time, with 2 bytes before it and some after it, and where what is new in it begins and ends."""
    size = 4 << 20
    for start, length in parts:
        for at in range(0, length, size):
            before = min(at, 2)
            handle.seek(start + at - before)
            try:
                data = handle.read(min(before + size + 4096, length - at + before))
            except OSError:
                break
            yield data, before, before + size


def _has(handle, parts, word):
    return any(word in data for data, _, _ in _pieces(handle, parts))


def _compiled(handle, lines=False):
    """Where a compiled program, library or object of this machine has what is in memory when it runs, None for another file. lines: with Go's line table.
    shortcut: 64 bits, as all machines have that ajx runs on; what else is compiled says nothing."""
    try:
        return _loaded(handle, 0, _length(handle), True, lines)
    except (OSError, struct.error, ValueError):
        return []


def _loaded(handle, start, size, alone, lines):
    def read(at, length):
        handle.seek(start + at)
        return handle.read(max(0, min(length, size - at)))
    head, out = read(0, 64), []
    if alone and head.startswith(b"!<arch>\n"):
        at = 8
        while re.fullmatch(rb"[0-9]+ *`\n", (member := read(at, 60))[48:]):
            length, name = int(member[48:58]), int(member[3:16]) if member.startswith(b"#1/") else 0   # on a Mac the name stands before the file
            out += _loaded(handle, start + at + 60 + name, length - name, False, lines) or []
            at += 60 + length + length % 2
        return out
    if head.startswith(b"\x7fELF"):
        if head[4:6] != b"\2\1" or head[16] == 4:   # 4: what a crash left
            return out
        table, each, count, names = *struct.unpack_from("<Q", head, 40), *struct.unpack_from("<HHH", head, 58)
        sections = [struct.unpack_from("<IIQQQQ", read(table + each * i, each)) for i in range(count)]
        called = read(*sections[names][4:6]) if names < count else b""
        left = (b".stab",) if lines else (b".gopclntab\0", b".stab")
        return [(start + at, min(length, size - at)) for name, kind, flags, _, at, length in sections if flags & 6 == 2 and kind != 8 and not called.startswith(left, name)]   # 2: it is in memory, 4: as code; 8: it is empty
    if head.startswith(b"\xcf\xfa\xed\xfe"):   # on a Mac
        count, length = struct.unpack_from("<II", head, 16)
        commands, at = read(32, length), 0
        for _ in range(count):
            kind, length = struct.unpack_from("<II", commands, at)
            if kind == 0x19:
                for i in range(struct.unpack_from("<I", commands, at + 64)[0]):
                    name, segment, _, size_, place = struct.unpack_from("<16s16sQQI", commands, at + 72 + 80 * i)
                    if place and not segment.startswith(b"__DWARF") and (lines or not name.startswith(b"__gopclntab")):
                        out.append((start + place, min(size_, size - place)))
            at += max(length, 8)
        return [(start + 32, len(commands)), *out]   # the commands name the folders of its libraries
    return None


class _WaysBack:
    def __init__(self, fixture, root, copied, leave_out, setup, texts=False, was="", spec=None):
        self.fixture, self.typed = os.path.realpath(fixture), os.path.normpath(fixture)  # the person's folder
        self.root = root  # the folder looked at: the same, or a workspace
        self.copied, self.leave_out, self.setup = copied, leave_out, setup
        self.texts = texts  # see starting_files
        self.was = was  # see leads_back
        self.links = []     # the folders outside the project that the links on the way here lead to
        self.told = []      # what a preset that is named includes
        self.called = {}    # see project_names
        self.notebook = ""   # the first Jupyter notebook
        self.running = ([], [])   # the files with the number of a process of the person's that runs: left out of the copy, and as they are
        self.working = working_in(self.fixture) if texts else None
        self.process = {}   # the number in each of those
        self.naming = []    # the files that name the person's folder, and the path they name
        homes = [home for home in (os.path.normpath(os.environ.get("HOME") or "/"), os.path.realpath(os.environ.get("HOME") or "/")) if texts and os.path.isabs(home) and home.strip("/")]
        self.from_home = dict.fromkeys(name + person[len(home):] for person in (self.fixture, self.typed) for home in homes if person != home and _inside(person, home) for name in FROM_HOME)
        self.built, self.found = [], []
        self.configured = set()   # the folders where autoconf's configure worked
        self.healthy = []         # of those where nothing leads back for sure: the folder in the project, its place then, and the rest as seen from there
        self.spec = spec
        self.early = _first_commands(spec) if spec else []
        # The person's folder as a tool can write it (a\\/b in JSON, a%20b in an address), and as it is.
        self.spelled = {name: person for person in (self.fixture, self.typed) if texts and person != "/" for plain in [json.dumps(person)[1:-1] if person.isprintable() and max(person) < "\U00010000" else person]
                        for name in (person, plain, person.replace("/", "\\/"), plain.replace("/", "\\/"), urllib.parse.quote(os.fsencode(person), safe="/$&+,:;=@~"), person.replace("%", "%25").replace(" ", "%20"))}
        self.caches = {}   # see cache_of
        self.stems = set()  # the names of the sources and objects that are there
        self.packs = {}     # the folders where Turborepo keeps what it built, and one of its packs
        self.folders = set()   # those with a Go source that takes the folder of a path
        self.asking = set()   # the Go sources that ask where they lie
        self.unnamed = []   # compiled files that name no folder so far: see asked_where
        self.keys = {max(re.findall("[A-Za-z0-9]*", os.path.basename(person)), key=len) for person in (self.fixture, self.typed)}   # each way to write the folder has it
        self.binary = {}    # of the files that name the person's folder, the binary ones, and what to remove in the workspace: see way_out
        self.counted = []   # the data that coverage.py left
        self.seen = lambda path, rel: None  # gets each file, for real_things
        self.inner = None   # with copied: also what a link in the workspace leads to in it, by the link's name, where this says so

    def walk(self):
        self.visit(self.root, ".")

    def visit(self, path, rel):
        """The copy has what is behind a link as its own."""
        if self.texts and rel != "." and gradle_cache(path):
            self.tracked_gradle(rel)
            return
        if is_venv(path) and not (self.inner and not is_venv(os.path.join(self.fixture, rel))):   # `python3 -m venv .` in a folder of the project
            if not self.copied and not self.links:
                self.environment(path, rel)
            return
        if not self.inner and self.build(path, rel):
            return
        try:
            entries = sorted(os.scandir(path), key=lambda e: os.fsencode(e.name))
        except OSError:
            return  # the copy reports what it cannot read
        for entry in entries:
            name = entry.name if rel == "." else f"{rel}/{entry.name}"
            if entry.is_dir(follow_symlinks=False):
                if entry.name not in (".git", "node_modules") and not self.leave_out(path, [entry.name]):
                    self.visit(entry.path, name)
                elif entry.name == "node_modules" and self.texts and not self.leave_out(path, [entry.name]):
                    self.packages(entry.path, name)
            elif entry.is_file(follow_symlinks=False):
                if self.copied or not self.leave_out(path, [entry.name]):
                    self.names(entry.path, name)
            elif self.inner and entry.is_symlink() and _inside(to := os.path.realpath(entry.path), self.root) and not _inside(entry.path, to) and len(self.links) < 3 and self.inner(name):
                if entry.is_dir():
                    self.links.append(to)
                    self.visit(entry.path, name)
                    self.links.pop()
                elif entry.is_file():
                    self.seen(entry.path, name)
            elif not self.copied and entry.is_symlink() and not self.leave_out(path, [entry.name]):
                if self.texts and gradle_cache(entry.path):
                    self.tracked_gradle(name)
                to = os.path.realpath(entry.path)
                if any(_inside(to, folder) or _inside(folder, to) for folder in (self.fixture, *self.links)):
                    continue
                if entry.is_dir():
                    self.links.append(to)
                    self.visit(entry.path, name)
                    self.links.pop()
                else:
                    self.names(entry.path, name)

    def tracked_gradle(self, rel):
        """git rm runs in the folder that holds the cache, for that can lie in a repository of its own."""
        self.found.append(StartingFile(rel, asks.first(
            f"starting files: git tracks {rel}, where Gradle keeps the full paths of your project, so each workspace has it too."
            " A build there that has your Gradle home too (with cache = \"shared\", or a script or login shell that sets GRADLE_USER_HOME) works in your folder: it overwrites and deletes files there. "
            f"Take it out of git and commit that (in your project folder: `git -C {shlex.quote(os.path.dirname(rel) or '.')} rm -r -f --cached -- {shlex.quote(os.path.basename(rel))}`): a copy then starts without it")))

    def packages(self, folder, rel):
        """Names each link in node_modules (npm link) to a folder outside the project that holds a build. Only a word: most
        packages are used as they are."""
        inner = lambda path: sorted(os.scandir(path), key=lambda e: os.fsencode(e.name)) if os.access(path, os.R_OK | os.X_OK) else []  # noqa: E731
        scopes = [e.path for e in inner(folder) if e.name.startswith("@") and e.is_dir(follow_symlinks=False)]
        for place in (folder, *scopes):
            for link in (e.path for e in inner(place)):
                to = os.path.realpath(link)
                if not os.path.islink(link) or not os.path.isdir(link) or _inside(to, self.fixture) or _inside(self.fixture, to):
                    continue
                there, name = _WaysBack(self.typed, self.root, False, self.leave_out, ""), rel + link[len(folder):]
                there.links = [to]
                there.visit(link, name)
                build = next((f.file for f in there.found if not f.file.endswith("/Makefile")), "")   # node-gyp's works as it is
                if build:
                    self.found.append(StartingFile(name, asks.first(
                        f"starting files: the link {name} leads to {to}, outside your project, and a build is there ({build}): what builds, tests or "
                        "installs through the link can work in that folder, not in a copy")))

    def told_place(self, place, *folders):
        """The place for a sentence: it ends where a file's name seldom goes on, for a password can stand behind it
        (/home/me/app/shop.db?key=...). What is there stays whole, and so does the name of the person's own folder."""
        if os.path.exists(place):
            return place
        own = max((folder for folder in (self.fixture, self.typed, *folders) if place.startswith(folder)), key=len, default="")
        return own + re.match(r"[^\x00-*,:-?\[-^`{-\x7f]*", place[len(own):])[0]

    def persons(self, place, made):
        """Whether place is in the person's own folder. made: the folder that the build was in when the tool ran: another
        one when a link leads there, or when it was copied by hand since."""
        real = _real(place)
        if not os.path.isabs(place) or self.its_own(real):
            return False
        return any(_inside(real, os.path.realpath(root)) for root in (self.fixture, made, *self.links) if root and os.path.exists(root))

    def its_own(self, real):
        """The place is in this workspace, or where it was before it was archived."""
        return self.copied and (_inside(real, self.root) or bool(self.was) and _inside(real, self.was))

    def build(self, folder, rel):
        """Names what a build tool made in folder, or wrote down there, when it leads back. True: look no further in it."""
        if self.texts and os.path.isfile(f"{folder}/service.properties") and os.path.isdir(f"{folder}/seg0"):
            if self.derby(folder, rel):
                return True
        if "created by cargo" in small_text(f"{folder}/CACHEDIR.TAG") or any(os.path.isfile(f"{folder}/{p}/.cargo-lock") for p in ("debug", "release")):
            # No tag in a folder that was there before cargo.
            had = len(self.naming)
            for path, folders, files in os.walk(folder):
                folders.sort(key=os.fsencode)
                for name in sorted(files, key=os.fsencode):
                    if "/out/" in f"{path}/"[len(folder):] and not name.endswith(".d") and not os.path.islink(f"{path}/{name}"):   # the source that a build script wrote
                        self.names(f"{path}/{name}", f"{rel}{path[len(folder):]}/{name}", folder)
                    text = small_text(file := f"{path}/{name}")
                    for program, place in CARGO.findall(text) if name.endswith(".d") or name in ("output", "stdout", "CMakeCache.txt", "config.status", "meson-info.json") else ():
                        made = _made_with(place, f"{rel}/{os.path.relpath(file, folder)}", text, set())
                        if self.persons(place, made) and (program or not any(_inside(_real(place), os.path.realpath(f"{root}/{rel}")) for root in (self.fixture, made))):
                            del self.naming[had:]
                            self.own(rel, rel, self.told_place(place) + LEADS, folder)
                            return True
            return True
        if os.path.isfile(f"{folder}/config.gypi") and not self.copied:
            for place in re.findall(r"\$\(srcdir\)/((?:\.\./)+\S+)", small_text(f"{folder}/Makefile")):
                if not _inside(real := _real(f"{folder}/../{place}"), self.fixture) and os.path.exists(real):
                    self.own(rel, f"{rel}/Makefile", f"Node's files by counting folders up from your project ({place}): in a copy that leads nowhere, so a build there fails", folder, f"{rel}/Makefile")
                    return True
        if self.texts and not self.links and not PNP_CURE.search(LINE_COMMENT.sub(r"\1", self.setup.replace("\\\n", " "))):
            self.pnp(folder, rel)
        for file, source, made, more in RECORDS:
            part = any(above in (".", rel) or rel.startswith(above + "/") for above in self.built)
            if not (raw := small_text(f"{folder}/{file}")) or file == "build.ninja" and part:   # of a build that is named already
                continue
            text = raw.replace('"\\\n"', "")   # configure cuts long lines
            included = []
            for name in re.findall(r'"([^"]*)"', "".join(re.findall(r'"include"\s*:\s*\[([^]]*)', text))) if file.endswith("Presets.json") else ():
                if _inside(_real(f"{folder}/{name}"), self.root):
                    text += small_text(f"{folder}/{name}")
                    included.append(os.path.normpath(f"{rel}/{name}"))
            source, at, more = (list(dict.fromkeys(_plain(m, file).rstrip(ODD) for m in re.findall(p, text, re.M | re.A))) if p else [] for p in (source, made, more))
            seen = set()
            made, here = _made_at(at[0], rel) if at else (next(filter(None, (_made_with(p, f"{rel}/{file}", raw, seen) for p in more)), ""), ".")
            place = next((p for p in more + source + (at if file != "config.status" else []) if self.persons(p, at[0] if here != "." and p in more else made)), "")   # beside a library lies what is not its own
            if not place and file == "config.status" and at and (place := self.used_in_flags(folder, text, at[0], made)):
                more = []
            if self.texts and file == "config.status" and (at or "CONFIG_FILES" in text):   # an autoconf of before 2006 does not write its place
                self.configured.add(folder)
                worked, there, status = (*at, os.path.normpath(folder))[0], rel, "./config.status"
                for root in (self.fixture, self.typed):
                    top = os.path.normpath(f"{self.root}/{os.path.relpath(worked, root)}")
                    if _inside(folder, top) and not any(map(os.path.isfile, (f"{top}/{file}", f"{folder}/Makefile"))):   # CONFIG_STATUS=auto/config.status, not a build that was copied to here
                        there, status = os.path.relpath(worked, root), "./" + os.path.relpath(f"{root}/{rel}/{file}", worked)
                options = f" $({status} --config)" if "--config " in text else ""
                build = " && make clean && make" if os.path.isfile(f"{self.root}/{there}/Makefile") else ""
                parts = [os.path.normpath(f"/{there}/{name}") for names in SUB_CONFIGS.findall(text) for name in names.split()]   # the folders that this configure sets up too
                nested = any(_inside(os.path.normpath(f"/{there}"), part) for above in self.healthy for part in above[-1])
                if not place and not part and not nested and self.persons(worked, made) and (at or os.path.normpath(folder) in small_text(f"{folder}/Makefile")):
                    self.healthy.append((there, worked, (*source, ".")[0], status, options, build, parts))
            if not place:
                continue
            file = os.path.normpath(f"{rel}/{file}")
            if file.endswith(".ninja_deps"):
                self.own(file, file, self.told_place(place) + LEADS, "")
                continue
            if file.endswith(("Presets.json", "build.ninja")):
                self.told += included
                self.add(file, None, f"{'or a file that it includes ' if file.endswith('.json') else ''}names {self.told_place(place)} in full: what is built or installed with it uses your folder",
                         f"Write the path as seen from the project{' (${sourceDir}/...)' if file.endswith('.json') else ', or remove the file first if a tool makes it'}")
                continue
            source = os.path.normpath(os.path.join(self.fixture, rel, source[0])) if source else ""
            start = next((os.path.normpath(f"/{at}/{os.path.relpath(source, root)}") for root, at in ((self.fixture, "."), (self.typed, "."), (made, here)) if root and _inside(source, root)), "")
            linked = here != "." and made != self.fixture   # a library behind a link
            cures = None if place in more or not start or linked else BUILD_TOOL   # a place to install in, or a source that is not in the project
            if rel != "." and start and not _inside(start, f"/{rel}"):
                # Where the tool writes anew when somebody sets it up from nothing.
                self.own(rel, file, place + LEADS, folder, file.replace("meson-info/meson-info.json", "meson-private/cmd_line.txt"))
                return True
            if part and (cures or any(f.early for f in self.found)):
                continue  # of a build that is named already
            self.built.append(rel)
            if linked:
                self.add(file, cures, f"leads to {place}{LEADS}", f"Remove what the build made in {at[0]} first ({DISTCLEAN})")
                continue
            top = source if _inside(self.fixture, source) else self.typed   # a source above the project
            self.add(file, cures, f"leads to {place}{LEADS}",
                     f"What belongs to this build lies among your source, or its source is not in the project, so ajx cannot take it out. Set task.fixture_dir to a clean copy of {top}, "
                     f"or to your folder in one{_clone_of(top)}, or remove what the build made first ({DISTCLEAN}). "
                     "A plain cp -r is not clean: it takes the old build along, and that still leads there")
        return False

    def say_configured(self):
        """How a Makefile or a test hands on the path that configure gave it, ajx does not try to know: each project has a way of its own."""
        wrapped = any(os.path.isdir(os.path.join(self.root, os.path.dirname(rel), ".libs")) for rel, _ in self.naming)   # libtool's: that is a warning already
        commands = [" ".join((c.get("run") or "").split()) for key in ("setup", "preflight") for c in (self.spec or {}).get(key) or []]
        files, places, runs, how = [], [], [], "with your own options"
        for rel, place, source, status, options, build, _ in self.healthy:
            run = f'eval "{source}/configure{options}"{build}'
            if not options:
                run, how = f"{source}/configure{build}", f"once you add the options that `{status} --version` tells"
            run = run if rel == "." else f"(cd {_shell_path(rel)} && {run})"
            # Only a command that begins with this one: nothing else is read out of a setup, for each reading of a shell's text can be fooled.
            begins = [i for i, command in enumerate(commands) if command.startswith(" ".join(run.split()))]
            for i in begins:   # the rest: the one for the next folder
                commands[i] = commands[i][len(" ".join(run.split())):].removeprefix(" && ")
            if not begins:
                files, places, runs = [*files, os.path.normpath(f"{rel}/{status}")], [*places, place], [*runs, run]
        if not files or wrapped:
            return
        self.found.append(StartingFile(files[0], (
            f"starting files: configure worked in {', '.join(places)} ({_some_of(files)}), and what it wrote there knows that path. In the copy a check can then run or read what is built there, "
            f"not what the worker built: right work can fail, and broken work can pass. To end that, add a [[setup]] with run = {json.dumps(' && '.join(runs), ensure_ascii=False)}: it configures the copy {how}. "
            f"Or set task.fixture_dir to a clean copy of {self.fixture}{_clone_of(self.fixture)}, and configure and build it in a [[setup]]. If your [[setup]] configures this folder anew in the copy already, this is cured"), calm=True))

    def pnp(self, folder, rel):
        """Yarn's Plug'n'Play counts folders up from the project to its cache: only a word, for Yarn alone knows its cache."""
        for name in (".pnp.cjs", ".pnp.data.json"):
            place = next((p for p in PNP_PLACE.findall(small_text(f"{folder}/{name}")) if not _inside(_real(f"{folder}/{p}"), self.fixture)), "")
            if place:
                run = f"cd {_shell_path(rel)} && " * (rel != ".") + "yarn install --immutable"
                self.found.append(StartingFile(os.path.normpath(f"{rel}/{name}"), (
                    f"starting files: {os.path.normpath(f'{rel}/{name}')} looks up packages outside your project, by counting folders up from it ({place}). A copy lies in another place, and from there "
                    f"that can lead nowhere: yarn then fails, and right work reads as failed. Add a [[setup]] with run = {json.dumps(run, ensure_ascii=False)}")))
                return

    def used_in_flags(self, folder, status, at, made):
        """The full path that a Makefile of an otherwise healthy configure gives to the compiler: one that it only defines, as
        each does, leads nowhere."""
        for file in dict.fromkeys(["Makefile", *" ".join(CONFIG_FILES.findall(status)).split()]):
            name = file.split(":")[0]
            text = small_text(f"{folder}/{name}") if name.lower().endswith("makefile") else ""
            places = dict.fromkeys(("abs_srcdir", "abs_top_srcdir", "abs_builddir", "abs_top_builddir"), at)
            for _ in range(4):   # one can be made of another one
                for variable, other, place in PATH_NAME.findall(text):
                    if place := place or places.get(other):
                        places.setdefault(variable, place)
            for line in text.split("\n"):
                for variable, place in PATH_FLAG.findall(line):
                    place = place or places.get(variable, "")
                    if place and not NO_COMPILER.search(line) and self.persons(place, made):
                        return place
        return ""

    def own(self, thing, file, place, folder, note=""):
        """The build folder or record thing leads to place, and why that matters. The copy starts without what is in it."""
        said = "".join(small_text(f"{folder}/{name}") for name in ("Makefile", "build.ninja", "CMakeFiles/Makefile.cmake")) if folder else ""
        mine = []
        for name in sorted(os.listdir(folder), key=os.fsencode) if said else ():
            text = small_text(f"{folder}/{name}")
            if text and not name.startswith(".") and not name.endswith((".TAG", "Makefile")) and name not in said and "\0" not in text and self.fixture not in text:
                mine.append(name)
        # Who removes it all before anything else misses nothing; to anybody else it is said.
        self.add(file, r"""\A\s*rm[ \t]+-\w*[rR][^;&|\n]*[ \t]["']?(?:\./)?""" + re.escape(thing) + r"""/?["']?(?:\s|[;&|]|$)""", f"leads to {place}",
                 f"The copy starts without what is in {thing}{', so also without ' + ', '.join(mine[:8]) + ' (if one is yours, keep it elsewhere in the project)' if mine else ''}. "
                 f"Add a [[setup]] with run = {json.dumps('rm -rf ' + _shell_path(thing), ensure_ascii=False)}, then {'set it up the way you do it yourself, in the same [[setup]] or in the check. If your source lies in there too, set task.fixture_dir to a clean copy of the project instead' if note else 'the tool makes it again by itself'}")
        self.found[-1].own, self.found[-1].note = thing, note

    def names(self, path, rel, own=""):
        """A file that names the person's folder by its full path, or from the home folder. own: a folder whose own paths say nothing."""
        self.seen(path, rel)
        if self.texts and TURBO_PACK.search(rel) and os.path.isfile(f"{path.removesuffix('.tar.zst')}-meta.json"):
            self.packs[os.path.dirname(rel)] = rel
        if self.texts and MAKES.search(rel):
            self.stems.add(_underscored(os.path.basename(rel).partition(".")[0]))
        if self.texts and COVERAGE_DATA.search(rel) and not PAST_FILES.search(rel):
            self.counted.append(rel)
        source, next_ = SOURCE_FILES.search(rel) and not self.links, NEXT_SERVER.match(rel) and not rel.endswith("manifest.js")
        if not source and (not self.texts or PAST_FILES.search(JOURNAL.sub("/", rel)) and not next_) or rel in self.told or any(f.file == rel for f in self.found):
            return
        helper = helper_of(path)
        if server_of(path) and not in_git(path) or (helper or rel.endswith("/kernel.json") and kernel_env(small_text(path))) and not tracked(path):
            self.runs(0, path, rel, helper)
            self.database(path, rel)
            return   # owncopy settles it
        pid = servers_in(path, rel, self.working)
        if pid and not in_git(path):   # the last commit has most numbers that are none of a process
            self.runs(1, path, rel, pid)
        text = small_text(path)
        if not text or text.startswith(SQLITE):
            if stored := _database_head(path):
                self.stored(path, rel, stored)
                return
        m = GRADLE_PLACE.search(text) if os.path.basename(rel) == "gradle.properties" else None
        if m and os.path.isfile(f"{m[1]}/configuration-cache/configuration-cache.lock"):
            self.found.append(StartingFile(rel, asks.first(
                f"starting files: {rel} puts Gradle's project cache in {m[1]} by the full path, so a workspace uses yours."
                " A build there that has your Gradle home too (with cache = \"shared\", or a script or login shell that sets GRADLE_USER_HOME) works in your folder: it overwrites and deletes files there. "
                "Take org.gradle.projectcachedir out of the file, or give a path as seen from the project")))
            return
        if not self.notebook and (rel.endswith(".ipynb") and ".ipynb_checkpoints/" not in rel or re.search(r"\.(?:q?md|Rmd|py)\Z", rel) and TEXT_NOTEBOOK.match(text)):
            self.notebook = rel
        if not text or "\0" in text or CONTROL.search(text) and any(key in text for key in self.keys):
            if self.texts and not own:   # nobody can write another path into it
                self.binaries(path, rel, text)
            return
        if self.texts and rel.endswith(".go") and "/vendor/" not in f"/{rel}":
            self.asking |= {rel} if CALLS_ITSELF.search(text) else set()
            self.folders |= {os.path.dirname(rel)} if TAKES_FOLDER.search(text) else set()   # a log takes the name alone
        for name, person in () if source else self.spelled.items():
            text = text.replace(name, person)
        text = text.replace("$ ", " ") if rel.endswith(".ninja") else text   # as ninja writes a space in a name
        prose = PROSE_FILES.search(rel) and not AGENT_FILES.search(rel)
        for person in (*dict.fromkeys((self.fixture, self.typed)), *(() if own or prose else self.from_home)):
            if person == "/" or person not in text:
                continue
            # shortcut: only a path that is written out in the file; one put together from variables is not seen.
            for m in re.finditer(r"(?:^|[^\w./-]|:///?|\\[nrt]|(-[A-Za-z]+))(" + re.escape(person) + r"(?:/[^\s\"'`,;:()<>]*)?)(?:[^\w.-]|$)", text, re.M | re.A):
                if self.its_own(os.path.realpath(m[2])) or own and _inside(os.path.realpath(m[2]), os.path.realpath(own)) \
                        or person[0] == "~" and m[0][0] in "\"'`" and ALIAS_FILES.search(rel) \
                        or next_ and (m[0][0] != ":" and not (m[0][-1] == m[0][0] and os.path.isdir(m[2])) or "/node_modules/" in m[2]):
                    continue
                if source and not m[1] and os.path.isabs(person):
                    self.add(rel, re.escape(os.path.basename(rel)),
                             f"names {self.told_place(m[2], person)} in full: the tool takes its source from there, so a check would judge your source, not the worker's",
                             f"Write the path as seen from {rel}, or change it in the copy with [[setup]]")
                elif self.texts and not self.tool_made(path, rel, text):
                    self.naming.append((rel, self.told_place(m[2], person).replace('"', "")))
                return

    def runs(self, how, path, rel, pid):
        folder = os.path.dirname(path)
        if os.path.isfile(f"{folder}/HEAD") and os.path.isdir(f"{folder}/objects") and os.path.isdir(f"{folder}/refs"):
            how = 1   # the copy leaves what lies in a bare repository as it is
        if pid and (how == 0 or not self.removed(rel)):
            self.running[how].append(rel)
            self.process[rel] = pid

    def say_running(self):
        """Says it once for all the files that the copy starts without, for one of them can be the person's own, and once for the others."""
        left, kept = (sorted(files, key=os.fsencode) for files in self.running)

        def say(files, then):
            self.found.append(StartingFile(files[0], (
                f"starting files: the number of a process of yours that runs now is in {_some_of(files)} ({self.process[files[0]]}{' in the first' * (len(files) > 1)}). {then}")))
        if left:
            say(left, "The copy starts without that, so that a stop in a workspace does not end yours. If you need such a file as it is, stop what runs before you start ajx, or commit it (`git add -f` when git ignores it): then a stop script that reads it in a workspace ends yours")
        if kept:
            say(kept, asks.first("The copy has it too. If that is a note of your servers, a stop script that reads it in a workspace ends them: add a first [[setup]] of its own with run = "
                f"{json.dumps(' '.join(['rm -f', *map(_shell_path, kept)]), ensure_ascii=False)}, or stop them before you start ajx"))

    def removed(self, rel, commands=None):
        """A [[setup]] removes the file, by its name, with a folder that it is in, or with all that is in that (`dir/*`, `dir/*.php`). `cd sub && rm mlflow.db` removes another one."""
        from .real_things import _settled  # it imports this module
        if commands is None:
            commands = ""
            for line in self.setup.split("\n"):
                if OTHER_FOLDER.search(line):
                    continue
                for part in re.split("[;&|]", line):
                    if _STOPS_SERVERS.search(part):   # it reads the note, if that is not gone by now
                        return self.removed(rel, commands)
                    commands += f"{part}\n"
        setup = OTHER_FOLDER.sub("", commands)
        at = rel
        while "/" in at:
            folder, name = at.rsplit("/", 1)
            if _empty_folder(folder) in setup:
                return True
            end, flag = (f"(?:{re.escape(os.path.splitext(rel)[1])})?", "") if at == rel else ("", r"(?:-\w*[rR]|--recursive)(?:[^;&|\n]*[ \t])?")   # else a folder in it stays
            if "*" in setup and not name.startswith(".") and re.search(r"(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?" + flag + r"[\"']?(?:\./)?" + re.escape(folder) + r"[\"']?/\*" + end + r"(?:[\s;&|]|$)", setup):
                return True   # * leaves a hidden one
            at = folder
        return ("rm" in setup or "backend" in setup) and _settled(setup, rel)

    def cured(self, path):
        """The removal of path stands before everything else."""
        return all(self.removed(path, first) for first in self.early)

    def first(self, command):
        """The command as the inside of a [[setup]]."""
        return json.dumps(command, ensure_ascii=False) + " and begin your first [[preflight]] with the same command, for that runs earlier" * (len(self.early) > 1)

    def removal(self, how, *paths):
        """The inside of the [[setup]] that takes these out of the workspace. What git tracks there it marks first: then git does not count that as work."""
        from .git_checks import where_run  # it imports this module
        names, first, where = " ".join(map(_shell_path, paths)), "", "run = "
        if self.tracks(*paths):
            first, where = f"git ls-files -z -- {names} | git update-index -z --skip-worktree --stdin && ", where_run(self.spec)
        return where + self.first(f"{first}rm {how} {names}")

    def tracks(self, *paths):
        """The project's own repository tracks one of these. shortcut: a repository in a folder of the project is not asked."""
        return bool(ask_git(self.fixture, None, "", "--literal-pathspecs", "ls-files", "--", *paths)[0])

    def gone(self, how, *paths):
        """A [[setup]] removes them all. When git counts that as work and a check asks git what changed, that is said."""
        from . import git_checks  # it imports this module
        if not all(map(self.cured, paths)):
            return False
        for path in paths:
            check = git_checks.counts(self.spec, path)
            if check and not git_checks._SETTLES.search(self.setup) and self.tracks(path):
                cure = f"run = {self.first(self.caches[path])}" if self.caches.get(path) else self.removal(how, *paths)
                self.found.append(StartingFile(path, (
                    f"starting files: a [[setup]] removes {path}, and the check {check['name']!r} asks git what changed: git counts that as work, so right work can fail, and no work can pass. "
                    f"Write it as a first [[setup]] of its own with {cure}")))
                break
        return True

    def binaries(self, path, rel, text):
        """A binary or a large file. Of a compiled one only what its program works with counts: debug information names the folder in each."""
        cache, had = bool(self.cache_of(rel)[1]), len(self.naming)
        if not os.path.isfile(path) or not cache and (QUIET_BINARIES.search(rel) or QUIET_STORES.search(rel) or text and not any(key in text for key in self.keys)):
            return
        with _opened(path) as handle:
            parts = None if cache else _compiled(handle)
            compiled = parts is not None
            if compiled and self.built:   # that build is named, and nothing starts with it
                return
            parts = parts if compiled else [(0, _length(handle))]
            odd = text and "\0" not in text   # a text with an odd character: what it names, it can start
            self.holds(rel, handle, parts, True, COMPILED_NAME if compiled else None if cache or odd else SOURCE_NAME, compiled)
            if len(self.naming) == had:
                self.unnamed += [(path, rel)] * compiled
            elif self.tool_made(path, rel, text) and not (compiled and _has(handle, parts, b".gcda\0")):
                del self.naming[had:]
            else:
                self.binary[rel] = self.way_out(rel, handle, parts, compiled)

    def asked_where(self):
        """Names the Go programs that look for something beside one of their sources. Each has the full names of all its sources, so that alone says nothing."""
        source = re.compile(b"(?:" + b"|".join({re.escape(os.fsencode(person)) for person in (self.fixture, self.typed)}) + rb")/([^\0]*)(?=\0)")
        for path, rel in self.unnamed if self.asking else ():
            with _opened(path) as handle:
                parts = _compiled(handle, True) or []
                if any(name in self.asking and os.path.dirname(name) in self.folders for data, _, _ in _pieces(handle, parts) for name in map(os.fsdecode, source.findall(data))):
                    self.naming.append((rel, self.fixture))
                    self.binary[rel] = self.way_out(rel, handle, parts, True)

    def way_out(self, rel, handle, parts, compiled):
        """The first [[setup]] that takes a binary file out of the way, "" when only a person can tell."""
        if compiled:
            return f"rm -f {_shell_path(rel)}"
        elif not compiled and os.path.isdir(f"{self.fixture}/{rel}.files") and _has(handle, parts, b"ducklake_") and not self.tracks(f"{rel}.files"):
            return f"rm -rf {_shell_path(rel)} {_shell_path(rel + '.files')}"
        elif os.path.basename(rel) == "registry.db" and any(os.path.isfile(os.path.normpath(f"{self.fixture}/{rel}/{at}/feature_store.yaml")) for at in ("..", "../..", "../../..")):
            return f"rm -f {_shell_path(rel)}"
        return ""

    def way(self, rel):
        """The first [[setup]] that takes a file that names the person's folder out of the way, "" for none, and what goes with it."""
        folder, remove = self.cache_of(rel)
        if folder:
            return remove, folder
        if m := NEXT_SERVER.match(rel):
            if m[1] not in self.caches:
                self.caches[m[1]] = "" if self.tracks(m[1]) else f"rm -rf {_shell_path(m[1])}"
            return self.caches[m[1]], m[1]
        if m := NEXTFLOW.match(rel):
            if m[1] not in self.caches:
                own = m[1].endswith(".nextflow") or all(map(NEXTFLOW_MAKES.fullmatch, os.listdir(f"{self.fixture}/{m[1]}")))   # with -w it can be any folder
                self.caches[m[1]] = f"rm -rf {_shell_path(m[1])}" if own and not self.tracks(m[1]) else ""
            return self.caches[m[1]], m[1]
        return self.binary.get(rel, ""), rel

    def made(self, rel):
        """A build of the project makes this library: a source or an object of that name is there, or a build file on the way to it has the name."""
        at, file = os.path.split(rel)
        m = LIBRARY.match(_underscored(file))
        if not m or m[2] in self.stems or (m[1] or "") + m[2] in self.stems:
            return True
        while True:
            if any(BUILD_FILES.match(name) and (m[1] or "") + m[2] in _underscored(small_text(os.path.join(self.fixture, at, name))) for name in os.listdir(os.path.join(self.fixture, at))):
                return True
            if not at:
                return False
            at = os.path.dirname(at)

    def cache_of(self, rel):
        """The outermost folder on the way to the file that a tool makes anew, "" for none, and the command that empties it, "" when git, that of
        a repository inside the project too, tracks more in it than what keeps the folder."""
        top, at = "", os.path.dirname(rel)
        while at:
            if KNOWN_CACHE.search(at) and (os.path.basename(at) != "target" or any(os.path.isfile(os.path.join(self.fixture, os.path.dirname(at), name)) for name in MADE_BY)):
                top = at
            at = os.path.dirname(at)
        if top and top not in self.caches:
            said, problem = ask_git("/", None, "", "-C", f"{self.fixture}/{top}", "ls-files", "-z")
            names = [os.path.basename(name) for name in said.split("\0") if name] + [name for name in KEEPS_IT if os.path.isfile(f"{self.fixture}/{top}/{name}")]
            lost = problem not in ("", "none") or any(name not in KEEPS_IT for name in names)
            self.caches[top] = "" if lost else _empty_folder(top) if names else f"rm -rf {_shell_path(top)}"
        return top, self.caches.get(top, "")

    def holds(self, rel, handle, parts, strict, sources=None, compiled=False):
        """A file with these parts names the person's folder. strict: a longer path that ends so (com/app is not /app) is another one,
        but one byte can be the length of the path; SQLite puts two texts together with nothing between. sources: such a name of a source file says nothing. compiled: Rust puts two texts together too, as the folder and data/x; a longer name of a folder goes on with 2 or -old mostly."""
        pickled = None
        for data, start, end in _pieces(handle, parts):
            pickled = pickled or PATHLIB.search(data)
            for name, person in self.spelled.items():
                name, at = os.fsencode(name), start - 1
                while 0 <= (at := data.find(name, at + 1)) < end:
                    after = data[at + len(name):at + len(name) + 1000]
                    longer = re.match(rb"[\w.-]+(/?)", after)   # app2/x is another folder; in app and a letter that can be the next thing in the file
                    if longer and (os.path.lexists(os.fsencode(person) + longer[0]) or longer[1] and not (compiled and re.match(rb"[A-Za-z]", longer[0]))) or sources and ((m := sources.match(after)) and not os.path.isdir(os.fsencode(person) + m[1]) and not (compiled and _glued(person, os.fsdecode(m[1]))) or data[max(0, at - 2):at] in (b"-I", b"-L")) or strict and person.count("/") < 3 and re.search(rb"[\w./-][\w.-]\Z", data[max(0, at - 2):at]):
                        continue
                    self.naming.append((rel, person))
                    return
            for person in self.spelled.values() if pickled else ():   # a pickle has a Path in parts. shortcut: a part that stands there a second time is only a number then
                if person.count("/") > 2 and re.search(rb"[\s\S]{1,9}".join(map(re.escape, os.fsencode(person)[1:].split(b"/"))) + rb"(?:[^\w.-]|q|\Z)", data):
                    self.naming.append((rel, person))
                    return

    def derby(self, folder, rel):
        """This database of Derby is the metastore of Spark or Hive, not one of a program. It has the full path of each table, in binary files."""
        home, places, hive = "", {}, False
        for path in (path for part in ("log", "seg0") for path in paths_in(f"{folder}/{part}")):
            with _opened(path) as handle:
                for data, _, end in _pieces(handle, [(0, _length(handle))]):
                    hive = hive or b"Default Hive database" in data
                    for m in HIVE_PLACE.finditer(data, 0, end + 1100):
                        if m.start() < end:
                            place = b"/" + os.path.normpath(m[2]).lstrip(b"/")   # normpath leaves // at the start
                            places[place] = None
                            if m[1]:   # of the default database, where each table without a place of its own lies
                                home = os.fsdecode(place)
        inner = (os.path.realpath(place) for place in map(os.fsdecode, sorted(places)) if not (home and _inside(place, home)) and os.path.isdir(place))
        other = next((place[len(self.fixture) + 1:] for place in inner if place != self.fixture and _inside(place, self.fixture)), "")
        own = next((home[len(name) + 1:] for name in self.spelled if f"{home}/".startswith(f"{name}/")), None)   # Spark makes the folder my%20app beside "my app"
        there, mine = bool(home) and os.path.isdir(home), own is not None   # "": the warehouse is the project folder itself
        paths = [rel, os.path.normpath(own)] if own and os.path.normpath(own) != "." and os.path.isdir(f"{self.fixture}/{own}") else [rel]
        if not hive or not (mine or there or other) or (mine or not there) and self.gone("-rf", *paths):
            return hive
        cure = "That lies outside your project, so no removal helps: let the task use another spark.sql.warehouse.dir with a new metastore (ajx says this all the same)"
        if mine or not there:
            cure = f"Add a first [[setup]] of its own with {self.removal('-rf', *paths)}: Spark then makes new ones in the workspace, without your tables. If the task needs those, load them again in a [[setup]] after it"
            if other:
                home = home or f"{self.fixture}/{other}"
                cure += f". {other} has a place of its own: remove it there too if Spark made it, else a new table of that name fails"
        self.found.append(StartingFile(rel, asks.first(
            f"starting files: {rel}, a metastore of Spark or Hive, has its tables in {home} by the full path, and so does each copy: a worker or a check that writes a table works in your folder and may change it there "
            f"(an overwrite and `drop table` delete your files), so right work can fail and broken work can pass. {cure}")))
        return hive

    def stored(self, path, rel, data):
        """An SQLite database that names the person's folder, or a store of MLflow that keeps the files of its runs in one of the
        person's: a run that goes on in the copy overwrites them there."""
        if not self.texts or QUIET_STORES.search(rel):
            return
        if os.path.isfile(f"{path}-wal"):
            data += os.fsencode(small_text(f"{path}-wal"))
        if b"artifact_location" in data and b"artifact_uri" in data:
            if (place := self.artifacts(data)) and not self.gone("-f", rel):
                self.found.append(StartingFile(rel, asks.first(
                    f"starting files: {rel}, a store of MLflow, keeps the files of its runs in {place} by the full path, and so does each copy: a worker or a check that goes on with one of these runs "
                    "overwrites your files, `mlflow gc` deletes them, and a new run adds its own there. Add a first [[setup]] of its own with "
                    f"{self.removal('-f', rel)}: MLflow then makes a new store in the workspace. "
                    "If the task needs the old runs, change the paths in the copy with [[setup]] instead (ajx says this all the same)")))
            return
        for name in (path, f"{path}-wal"):
            with _opened(name) as handle:
                if not any(rel == named for named, _ in self.naming):
                    self.holds(rel, handle, [(0, _length(handle))], False)

    def artifacts(self, data):
        """The folder of the person's that an experiment in MLflow's store has its files in, "" for none. A row has the name of
        the experiment, that place and the word active or deleted one after the other, with nothing between them. After it comes the end of the row, or of its value: a path can have the word too."""
        asked = set()
        for m in re.finditer(rb"(?s:(?:active|deleted)(?:default|.?[\x00-\x1f]|.?\Z))", data):
            row = re.split(rb"[\x00-\x1f]", data[max(0, m.start() - 2000):m.start()])[-1]
            if row in asked or b"/" not in row:
                continue
            asked.add(row)
            if b"file://" in row:
                row = urllib.parse.unquote_to_bytes(row.rpartition(b"file://")[2])
            elif b":/" in row:   # s3://, mlflow-artifacts:/
                continue
            for i in (i for i, byte in enumerate(row) if byte == ord("/")):   # the name can hold a slash too
                place = os.fsdecode(row[i:])
                there, root = "\0" not in place and os.path.isdir(place), re.sub(r"/[0-9]+\Z", "", place)
                if root and root != place:   # its folder is made with its first run
                    place, there = root, there or os.path.isdir(root)
                if len(place) > 1 and (there or _inside(os.path.normpath(place), self.fixture)):
                    return place
        return ""

    def database(self, path, rel):
        """A copy of the files that a database writes to is no good one."""
        from .real_things import _settled  # it imports this module
        folder = os.path.dirname(rel) or "."
        pid = server_of(path, wrote=True)
        if pid and (os.path.basename(path) in ("postmaster.pid", "mongod.lock") or os.path.isfile(os.path.join(os.path.dirname(path), "ibdata1"))) and (folder == "." or not _settled(self.setup, folder)):
            self.found.append(StartingFile(rel, (
                f"starting files: a database works in {folder} right now (process {pid}). A copy that is made while it writes can be broken: then it does not start in the workspace, and right work reads as failed. "
                f"Stop it before you start ajx, or let a [[setup]] remove {folder} and make a new one. In the copy {rel} names no process, so a stop there does not end yours")))

    def tool_made(self, path, rel, text):
        """A build tool wrote it, which is looked at for itself."""
        made, folder = MADE_FILES.search(rel) or MADE_TEXT.search(text[:2000]), path
        while folder not in (self.root, "/"):
            folder = os.path.dirname(folder)
            top = path[len(folder):].lstrip("/").split("/")[0]
            if (top == "config" or GIT_OWN.fullmatch(top)) and os.path.isfile(f"{folder}/HEAD") and os.path.isdir(f"{folder}/objects"):
                return True   # owncopy settles it
            if made and (os.path.isfile(f"{folder}/CMakeCache.txt") or folder in self.configured):   # another tool's config.status is looked at by nobody
                return True
        return False

    def say_names(self):
        """Says it once for all the files that name the person's folder."""
        self.naming.sort(key=lambda n: os.fsencode(n[0]))
        if self.binary and self.tracks(*sorted(self.binary, key=os.fsencode)[:1000]):
            self.binary = dict.fromkeys(self.binary, "")   # git would count that as work
        self.binary = {rel: "" if way.startswith("rm -f ") and os.path.basename(rel) != "registry.db" and not self.made(rel) else way for rel, way in self.binary.items()}
        gone = {}
        for rel, _ in self.naming if self.setup else ():
            thing = self.way(rel)[1]
            for part in (thing, rel):
                if part not in gone and not gone.get(thing):
                    gone[part] = self.gone("-rf", part)
        packed = [_shell_path(folder) + "/*.zst" for folder in sorted(self.packs, key=os.fsencode) if folder and not self.cured(self.packs[folder]) and not self.tracks(folder)]

        def packed_again(rel):
            """Turborepo keeps what a build made, and puts it back; that is not in git."""
            return not self.tracks(rel)
        self.naming = [n for n in self.naming if not gone.get(self.way(n[0])[1]) and not gone.get(n[0]) or packed and packed_again(n[0])]
        if not self.naming:
            return
        files = [rel for rel, _ in self.naming]
        named = list(dict.fromkeys(self.way(rel)[1] if NEXTFLOW.match(rel) else rel for rel in files))
        who = f"{_some_of(named)} name{'s' * (len(named) < 2)} {self.naming[0][1] if len(files) < 2 else self.fixture}"
        files_only = [rel for rel in files if self.way(rel)[0].startswith("rm -f ")]
        if len(files_only) > 40:   # nobody would type so many
            self.binary |= dict.fromkeys(files_only, "")
        ways = [way for rel in files if (way := self.way(rel)[0])]
        left, others = packed and any(map(packed_again, files)), len(ways) < len(files)
        ways += [f"rm -f {' '.join(packed)}"] * bool(left)   # else the build puts the same files back
        cure = f"Add a first [[setup]] of its own with run = {self.first(_one_command(ways))}: the tool then makes that anew (build or load again what the task needs of it)" if ways else ""
        if others:
            other = [rel for rel in files if not self.way(rel)[0]]
            cure += ". For the other files: " if ways else ""
            word = "let a first [[setup]] of its own remove there what can be made anew, and make again what the task needs of it" if all(rel in self.binary for rel in other) else \
                "write the path as seen from the project, change it in the copy with [[setup]] (this line then stays), or remove there what a tool makes anew"
            cure += word if ways else word[0].upper() + word[1:]
            if model := next((at for rel in other if rel.endswith(".pt") for at in [os.path.dirname(os.path.dirname(rel))] if os.path.isfile(f"{self.fixture}/{at}/args.yaml")), ""):
                cure += f". A YOLO training that goes on from the weights in {model} writes in the workspace with save_dir={_shell_path(model)} in its command"
        if any(rel.endswith(".metadata.json") for rel in files):
            cure += ". The *.avro files of an Iceberg table have the path too, packed, so a changed path in the other files is not enough. Remove the table in the copy and load it again"
        self.found.append(StartingFile(files[0], asks.first(
            f"starting files: {who} {'in full' if all(os.path.isabs(place) for _, place in self.naming) else 'as a fixed place'}, and so does each copy: what uses that path works in your folder, not in the workspace, and may "
            f"change or delete files there. Right work can then fail, and broken work can pass. {cure}")))

    def say_coverage(self):
        """coverage.py adds what it left before to what it measures: with parallel = true or -p at `coverage combine`, else with -a."""
        runs = self.setup + "".join(f"{command.get('run') or ''}\n" for command in self.spec.get("verify") or [])
        texts, erase = [re.sub(r"(?m)^[ \t]*#.*$", "", runs.replace("\\\n", " "))], r"\bcoverage[ \t]+erase\b"
        for at in dict.fromkeys(["", *map(os.path.dirname, self.counted)]):
            for i, name in enumerate(("Makefile", "justfile", "noxfile.py", ".coveragerc", "pyproject.toml", "setup.cfg", "tox.ini", "pytest.ini")):
                text = small_text(os.path.join(self.fixture, at, name)).replace("\\\n", " ")
                if i < 3:   # each task by itself
                    texts += re.findall(r"(?m)^\S[^\n]*(?:\n+[ \t][^\n]*)*", text, re.A)
                else:   # tox runs its environments one after the other
                    texts.append("coverage erase\n" * bool(re.search(erase, text)) + text)
        every, files, remove = "\n".join(texts), [], {}
        parallel, combines = re.search(r"(?mi)^[ \t]*parallel[ \t]*=[ \t]*(?:true|1|yes|on)\b", every), r"\bcoverage[ \t]+combine\b|--cov-append\b"

        def first(text, cure):
            """Before it measures."""
            at, start = re.search(cure, text), re.search(r"\bcoverage[ \t]+(?:run|combine)\b|--cov\b", text)
            return at and (not start or at.start() < start.start())
        for rel in self.counted:
            own, folder = os.path.basename(rel) == ".coverage", rel[:-len(os.path.basename(rel))]
            how = r"--cov-append\b|\bcoverage[ \t]+(?:run|combine)[ \t](?:[^\n;&|]*[ \t])?(?:-a|--append)\b" if own else combines
            there = r"(?:\./)?" + re.escape(folder) + r"\.coverage"
            gone = r"(?m)(?:^|[;&|(])[ \t]*rm[ \t](?:[^\n;&|]*[ \t])?(?:[\"']" + there + r"[\"']|" + there + ")" + (r"(?:\*|[\s;&|)]|$)" if own else r"\.?\*")
            alone = not own and parallel and "--cov" not in every and not re.search(combines, every)   # pytest-cov erases it first
            adds = alone or any(re.search(how, text) and not ((own or parallel) and first(text, erase)) for text in texts)
            if adds and not ((own or parallel) and first(texts[0], erase)) and not first(OTHER_FOLDER.sub("", texts[0]), gone):
                files.append(rel)
                remove[_shell_path(folder + ".coverage") + ".*" * (not own)] = None
        if not files:
            return
        remove = "rm -f " + " ".join(remove)
        self.found.append(StartingFile(files[0], (
            f"starting files: your own test runs left {_some_of(files)}, and coverage.py adds that to what it measures in the workspace: "
            f"right work can miss the bar, and code without a test can pass it. Add a [[setup]] with run = {json.dumps(remove, ensure_ascii=False)} (`coverage erase` does the same where your settings say parallel = true)")))

    def environment(self, folder, rel):
        """A Python environment whose editable install leads out of the starting files. One that leads into them,
        owncopy settles."""
        made, links = venv_made_at(folder, rel), site_links(folder)
        for place in _editable_places(folder):
            real, clean = os.path.realpath(place), os.path.normpath(place)
            if made and _inside(clean, made) and os.path.basename(clean).startswith("__editable__"):   # setuptools' editable_mode=strict: a folder of links
                inner = (f"{path}/{name}" for path, folders, files in os.walk(self.fixture + clean[len(made):]) for name in folders + files)
                links += [link_target(path) for path in sorted(inner, key=lambda p: os.fsencode(p).split(b"/")) if os.path.islink(path)]
            if _inside(real, self.fixture) or _inside(real, folder) \
                    or made and _inside(clean, made) and (os.path.exists(own := self.fixture + clean[len(made):]) or imported(own)):
                continue
            cure = "Put it among the starting files if the task is about it"
            if any(_inside(real, os.path.realpath(root)) and self.copy_of(name, root) for name, root in _installs(folder)):   # copied by hand, and the environment does not name its place
                cure = "If it is another copy of your project, install your project again in this folder"
            self.found.append(StartingFile(rel, asks.first(
                f"starting files: the Python environment {rel} has an editable install that leads to {imported(place)}, which is not among "
                f"the starting files: worker and checks use that folder itself, not a copy. {cure}")))
        to = next((to for to in links if made and _inside(to, made) and not self.among(to)), "")
        if to:
            self.found.append(StartingFile(rel, (
                f"starting files: the Python environment {rel} was copied from another folder, and its editable install is links to there ({to}): the "
                "workspace gets a copy of what they lead to, so a check would not see the worker's change. Install your project again in this folder")))

    def pythons(self, spec):
        """Names the Python environments outside the starting files that a worker or a check can use and that import the
        person's source: the active one, those with a program on the PATH, those that a command of the trial or a file that it
        runs names by a path. Then in one line those where tools keep them, however a command calls them. Files alone tell: no Python, no conda and no shim is asked."""
        # The workspace has its own copy of an environment behind a link (owncopy.own_env).
        had, linked = set(), {os.path.realpath(path) for path in paths_in(self.fixture) if os.path.islink(path)}

        def within(folder):
            return _inside(os.path.realpath(folder), self.fixture) or _inside(os.path.normpath(folder), self.typed)

        def own(venv):
            return within(venv) or os.path.realpath(venv) in linked

        def leads(venv):
            """Where its editable install of the project leads, "" for none, and the name of another copy."""
            if (real := os.path.realpath(venv)) == "/" or real in had:   # "/" where /bin is a link: that is /usr
                return "", ""
            had.add(real)
            made = _installs(venv)
            at = imported(next(filter(self.among, _editable_places(venv) + site_links(venv) + [root for _, root in made]), ""))
            return (at, "") if at else next(((root, name) for name, root in made if self.copy_of(name, root)), ("", ""))

        def look(venv, who, cure):
            at, copied = leads(venv)
            at, whose = (f"{at}, another copy of your project {copied} or one of the same name", "that one") if copied else (at, "your source")
            if at:
                self.found.append(StartingFile(venv, (
                    f"the {who.format(venv)} has an editable install that leads to {at}: a worker or a check "
                    f"that uses it can import {whose}, not the workspace's. {cure}")))
        checks, cells = spec.get("verify") or [], spec.get("cells") or []
        profiles = [specmod.environment_for(spec, cell) or {} for cell in cells] or [{}]
        contained = all(profile.get("backend") == "container" for profile in profiles)
        # What the worker's and the checks' shells have: with an environment profile the worker has only what the trial
        # declares, and a check on this machine the PATH that ajx has. The second: whether what pip installed for the user counts.
        shells = []
        for cell, profile in zip(cells or [{}], profiles):
            declared = {**(spec.get("env") or {}), **(cell.get("env") or {})}
            if not profile:
                shells.append(({**os.environ, **declared}, True))
                continue
            if profile.get("backend") != "container":
                shells.append((declared, False))
            if any((check.get("location") or "host") == "host" for check in checks):
                shells.append((os.environ, False))
        # Each Python that is named, or lies in an environment of the project.
        named = [f"{venv}/bin/python3" for venv in paths_in(self.fixture) if is_venv(venv)]
        python = os.path.normpath(small_text(f"{self.fixture}/.pdm-python").strip())
        env = os.path.dirname(os.path.dirname(python))
        if shells and os.path.isabs(python) and "\0" not in python and not own(env) and not same_venv(self.fixture, env) and not re.search(r"\.pdm-python|\bpdm (?:use|venv)\b", self.setup, re.A):
            look(env, "Python environment {}, which .pdm-python names for each pdm command,", "Give the project an environment of its own inside its folder (.venv) and install it there with pdm: the workspace then gets its own")
        used, later = set(), []   # later: after the active ones and those on the PATH, which every command has

        cure = "Install your project in an environment among the starting files (the workspace then gets its own), and write its path as seen from the project"

        def use(text, by):
            """What a command, or a file that it runs, names, with the values of variables in its text."""
            if (by, text) not in used:
                used.add((by, text))
                venvs, pythons, by = *_named_pythons(text), re.sub("[{}]", r"\g<0>\g<0>", by)
                named.extend(pythons)
                # A file that names the project itself has a warning of its own; a variable leads into the workspace there.
                later.extend((venv, f"Python environment {{}}, which {by},", cure) for venv in venvs if not within(venv))
        asked = shells or [(os.environ, False)] * any(command.get("location") == "host" for command in spec["setup"])   # beside a container
        for commands, by_default in ((spec["setup"], "environment"), (checks, "host")):
            for command in commands:
                if contained and (command.get("location") or by_default) != "host":
                    continue   # what it names is in the container
                run, done = str(command.get("run") or ""), []
                venvs, pythons = _named_pythons(run)
                named += pythons
                for venv in venvs:
                    look(venv, "Python environment {}, which a command of the trial names in full,", cure)
                for shell, _ in asked:
                    env = {name: str(value) for name, value in shell.items() if name not in OTHER_VARS}
                    env["AJX_TRIAL_DIR"] = os.path.dirname(spec["path"])
                    if env in done:   # most cells have the same variables
                        continue
                    done.append(env)
                    text, own_vars = _with_values(LINE_COMMENT.sub(r"\1", run), False, env, {})
                    use(text, "a command of the trial names with a variable")
                    for file in _files_run(self.fixture, text):
                        raw = LINE_COMMENT.sub(r"\1", small_text(file))
                        if len(raw) <= 1 << 18 and "\0" not in raw and not is_venv(os.path.dirname(os.path.dirname(file))):   # an environment's own programs name it
                            use(_with_values(raw, MAKE_NAME.search(file), env, own_vars)[0], f"{file.removeprefix(self.fixture + '/')}, which a command of the trial runs, names")
        # With the person's own variables, which a command can have beside the declared ones.
        shown = {str([env.get(name) for name in ("CONDA_EXE", "HOME", "MAMBA_EXE", "PATH", "PYENV_ROOT", "WORKON_HOME")]): env for env, _ in asked + [(os.environ, False)] * bool(asked)}
        places = sorted({venv for env in shown.values() for venv in _known_places(self.fixture, env)}, key=os.fsencode)
        named += [f"{venv}/bin/python3" for venv in places if os.path.isdir(f"{venv}/conda-meta") and os.path.isfile(f"{venv}/bin/python3")]   # it looks where pip installs for the user, too
        instead = ". If the task needs your project installed, install it in an environment among the starting files and use that one (the workspace then gets its own)"
        read, programs = set(), []
        for env, users in shells:
            for name in ("VIRTUAL_ENV", "CONDA_PREFIX"):
                if os.path.isabs(venv := str(env.get(name, ""))) and not own(venv):
                    look(venv, "active Python environment {}", "Deactivate it before you start ajx" + instead)
            if os.path.isabs(venv := str(env.get("UV_PROJECT_ENVIRONMENT", ""))) and not own(venv):
                look(venv, "Python environment {}, which UV_PROJECT_ENVIRONMENT names,", "Unset that variable before you start ajx" + instead)
            runs = "".join(str(command.get("run") or "").replace("\\\n", " ") + "\n" for command in [*spec["setup"], *checks])
            for name, file, venv in _user_kernels(env):
                # The environment's own goes before the one in the home folder, for a jupyter that is in the environment too.
                settled = ((os.path.isfile(f"{venv}/share/jupyter/kernels/{name}/kernel.json") or _makes_kernel(runs, name))
                           and (os.path.isfile(f"{venv}/bin/jupyter") or "JUPYTER_PATH=" in runs or f"{self.name_of(venv)}/bin/jupyter" in runs))
                if not self.notebook and not USES_NOTEBOOKS.search(runs) or file in read or not own(venv) or settled:
                    continue
                read.add(file)
                place = self.name_of(venv)
                install = f"{_shell_path(place + '/bin/python')} -m ipykernel install --sys-prefix --name {_shell_path(name)}"
                self.found.append(StartingFile(file, asks.first(
                    f"the Jupyter kernel {name} ({file}) runs the Python of your project's own environment ({venv}). A notebook that asks for it runs your files in the workspace too, not the worker's: "
                    f"right work can fail and broken work can pass, and a %pip install changes your environment. Add a [[setup]] with run = {json.dumps(install, ensure_ascii=False)}. "
                    f"A jupyter that is not in {place} finds that kernel with JUPYTER_PATH={_shell_path(place + '/share/jupyter')} before its command")))
            folders = [folder for folder in str(env.get("PATH", "")).split(":") if os.path.isabs(folder)]
            first = [p for folder in folders for p in (f"{folder}/python3", f"{folder}/python") if os.path.isfile(p)][:1]
            for python in named + first if users and os.path.isabs(home := str(env.get("HOME", ""))) and not str(env.get("PYTHONNOUSERSITE", "")) else ():
                for venv in _user_pythons(home, python):
                    look(venv, "folder {}, where pip installs for your user,", "Uninstall your project there before you start ajx (python3 -m pip uninstall)" + instead)
            for folder in folders:
                if within(folder) or folder in read:
                    continue
                read.add(folder)
                if (real := (os.path.realpath(folder),)) not in read:   # on the PATH under two names
                    read.add(real)
                    programs += self.programs(folder)
                above, *behind = _pythons_of(folder)   # behind a link in it lies the person's own, also when the workspace has a copy
                for venv in ([] if own(above) else [above]) + behind:
                    look(venv, "Python environment {}, whose programs are on your PATH,", "Take it off the PATH, or uninstall your project from it, before you start ajx" + instead)
        for call in later:
            look(*call)
        if programs:
            more = f", {len(programs) - 3} more" if len(programs) > 3 else ""
            self.found.append(StartingFile(programs[0][0], asks.first(
                f"programs on your PATH lead into your own project: {', '.join(f'{path} (to {to})' for path, to in programs[:3])}{more}. "
                "A worker, a check or a script of the project that calls one by its name runs your files, not the workspace's, and can change them. "
                f"Call it by its path as seen from the project ({_shell_path('./' + programs[0][1])}), in the project's scripts too. If nothing calls it by its name, all is well")))
        known = []
        for venv in places:
            at, copied = leads(venv)
            if copied and _inside(os.path.realpath(os.path.dirname(venv)), os.path.realpath(at)):
                had.discard(os.path.realpath(venv))   # an attempt made it in its own copy; a link can still give it a name
            elif at and not within(venv):
                known.append(venv)
        if known:
            more = f" and {len(known) - 5} more" if len(known) > 5 else ""
            self.found.append(StartingFile(known[0], (
                "your project (or another copy of it, or one of the same name) is installed in editable mode (pip install -e) in Python environments "
                f"outside it: {', '.join(known[:5])}{more}. A worker or a check that uses one, by its name too, tests the files that it leads to, not the workspace's. "
                "If none is used, all is well. Else install your project in an environment inside the project folder and give its path "
                "(.venv/bin/pytest, conda run -p ./env pytest): each workspace then gets its own")))

    def old_build(self, spec):
        """Names a command that uses what Bazel or Mill built before, when no command of the trial builds: the copy is without it."""
        runs = "".join(str(command.get("run") or "") + "\n" for command in [*spec["setup"], *(spec.get("verify") or [])])
        for used, folder in OLD_OUTPUT.findall(runs) if not BUILDS.search(runs) else ():
            if specmod.bazel_link(at := f"{self.fixture}/{folder}") or specmod.mill_output(at):
                self.found.append(StartingFile(folder, (
                    f"starting files: a command of the trial uses {used}, which Bazel or Mill built in your folder. The workspace starts without {folder}, for an old build would hide what the worker changed. "
                    "If the worker does not build it, the command fails: add a [[setup]] that builds it")))
                return

    def name_of(self, venv):
        """The environment, one of the project, as seen from there."""
        for path, root in ((os.path.normpath(venv), os.path.normpath(self.typed)), (os.path.realpath(venv), self.fixture)):
            if _inside(path, root):
                return os.path.relpath(path, root)
        return same_venv(self.fixture, venv)   # behind a link

    def programs(self, folder):
        """The programs in a folder of the PATH that lead into the starting files, and where: links (npm link, yarn link, a
        link by hand), and the scripts that pnpm writes in their place. Those of an environment are looked at with it."""
        out, pnpm = [], any(os.path.isdir(f"{folder}/{place}") for place in ("global", "../global"))
        for path in paths_in(os.path.normpath(folder)):
            places = [path] if os.path.islink(path) else [os.path.join(os.path.realpath(folder), to) for to in PNPM_PROGRAM.findall(small_text(path))] if pnpm else []
            out += [(path, to[len(self.fixture) + 1:]) for to in map(_real, places) if _inside(to, self.fixture) and os.path.isfile(to) and os.access(path, os.X_OK) and not is_venv(os.path.dirname(os.path.dirname(to)))][:1]
        return out

    def among(self, path):
        """Whether path is one of the starting files, also when it is a link that leads on: the workspace has a copy of it."""
        return any(_inside(real, self.fixture) for real in (os.path.realpath(path), os.path.join(os.path.realpath(os.path.dirname(path)), os.path.basename(path))))

    def copy_of(self, name, root):
        """Whether an editable install is one of another copy of the project (a git worktree, a copy by hand), or of a part of
        it: the project file at the same place among the starting files has the name that the installer wrote down."""
        parts = os.path.realpath(root).strip("/").split("/")
        return any(_plain_name(name) in self.project_names("/".join(parts[i:])) for i in range(len(parts), -1, -1))

    def project_names(self, rel):
        """The names that the Python project in the folder rel of the starting files gives itself."""
        if rel in self.called:
            return self.called[rel]
        names = self.called[rel] = set()
        for file in ("pyproject.toml", "setup.cfg"):
            table, below = "", False
            for line in small_text(os.path.join(self.fixture, rel, file)).removeprefix("\ufeff").split("\n"):
                value = ""
                if found := TABLE_LINE.match(line):
                    table, below = found[1].strip(" \t\"'"), False
                elif (found := NAME_LINE.match(line)) and f"{table}.{found[1]}".removeprefix(".") in OWN_NAME:
                    value = found[2]
                    below = not value.strip()
                elif below:   # setup.cfg can have it on the line below
                    value, below = line, not line.strip()
                if found := NAME_VALUE.match(value):
                    names.add(_plain_name(found[1]))
        text = small_text(os.path.join(self.fixture, rel, "setup.py"))
        found = [(name, variable) for other, name, variable in NAME_ARGUMENT.findall(text) if not other]   # Extension(name=...) names another thing
        names.update(_plain_name(name) for name, _ in found if name)
        for variable in {variable for _, variable in found if variable}:
            names.update(map(_plain_name, re.findall(rf"""^[ \t]*{variable}\b[^=\n]*=[ \t]*\(?[ \t\r\n]*[ur]?["']([\w.-]+)""", text, re.M | re.A)))
        return names

    def add(self, file, cures, why, cure):
        """cures: the commands that may settle it; None: none may start."""
        if self.copied:
            self.found.append(StartingFile(file, f"{file} in the workspace {why}. {cure}", stops=True, early=not cures))
            return
        then = ("ajx starts no worker with it" if not self.setup else "ajx starts no worker with it, and no [[setup]], which could write there" if not cures
                else "ajx looks again after [[setup]], and stops before the worker starts if it still leads there")
        self.found.append(StartingFile(file, f"starting files: {file} {why}. {then}. {cure}", True,
                                       bool(cures and re.search(cures, self.setup)), not cures))


USES_NOTEBOOKS = re.compile(r"\b(?:jupyter|jupytext|nbconvert|nbmake|nbval|papermill|quarto)\b", re.A)
OLD_OUTPUT = re.compile(r"""(?:^|[\s"'=;&|(]|\./)((bazel-(?:bin|out|testlogs)|out)/[^\s"';&|)]*)""", re.A)
BUILDS = re.compile(r"(?i:build\b)|\b(?i:bazel|bazelisk|mill|millw|make|just|task|rm)(?:[\s;]|\Z)|\.(?i:sh)\b|[$!>]", re.A)   # or may do so, or takes it away
TEXT_NOTEBOOK = re.compile(r"(?:# )?---\r?\n(?:[^\n]*\n){0,30}?(?:# )?[ \t]*(?:kernelspec|jupyter):")   # as jupytext and Quarto keep one


def _makes_kernel(command, name):
    """Whether the command makes that kernel in the environment that it runs."""
    return any("prefix" in install and re.search(r"""--name[ \t=]+["']?""" + re.escape(name) + r"""(?:["'\s)]|\Z)""", install, re.A | re.I)
               for install in re.findall(r"\b(?:ipykernel|ipython[ \t]+kernel)[ \t]+install[^\n;&|]*", command, re.A))


def _user_kernels(env):
    """The Jupyter kernels outside the project that name a Python environment, as a shell with these variables finds them:
    the name, the file and the environment."""
    home, own = str(env.get("HOME", "")), str(env.get("JUPYTER_DATA_DIR", ""))
    folders = [*str(env.get("JUPYTER_PATH", "")).split(":"), own]
    if not own:
        folders += [home + "/Library/Jupyter", (str(env.get("XDG_DATA_HOME", "")) or home + "/.local/share") + "/jupyter"]
    had = set()
    for folder in filter(os.path.isabs, [*folders, "/usr/local/share/jupyter", "/usr/share/jupyter"]):
        for path in paths_in(f"{os.path.normpath(folder)}/kernels"):
            name, file = os.path.basename(path), f"{path}/kernel.json"
            if os.path.isfile(file) and name not in had:
                had.add(name)
                if venv := kernel_env(small_text(file)):
                    yield name, file, venv


TABLE_LINE = re.compile(r"[ \t]*\[+([^\],]*)\]+[ \t\r]*(?:#.*)?\Z")
NAME_LINE = re.compile(r"""[ \t]*["']?([\w.-]*(?:name|module))["']?[ \t]*[=:](.*)""", re.A)
NAME_VALUE = re.compile(r"""[ \t]*["']?([\w.-]+)["']?[ \t\r]*(?:[#;].*)?\Z""", re.A)
NAME_ARGUMENT = re.compile(r"""(\b\w*Extension[ \t\r\n]*\([ \t\r\n]*)?(?:\bname[ \t\r\n]*=|["']name["'][ \t\r\n]*:)[ \t\r\n]*(?:\(?[ \t\r\n]*[ur]?["']([\w.-]+)|([A-Za-z_]\w*))""", re.A)
OWN_NAME = ("project.name", "tool.poetry.name", "tool.flit.metadata.module", "tool.flit.metadata.dist-name", "metadata.name")
ODD = "".join(map(chr, range(0xdc80, 0xdd00)))   # ninja puts a number behind each path
NOTE = "# ajx took out what was in"
LEADS = ": a build, a test or an install in a copy would use or change files there, not the worker's"
DISTCLEAN = "as make distclean does; make clean is not enough"


def _made_at(place, rel):
    """The folder that a build was in, when it was at place and is at rel now: what is left without the names that both end
    in. And that folder as seen from the starting files."""
    here = os.path.normpath(rel).split("/") if rel != "." else []
    there = re.sub("^/+", "/", os.path.normpath(place)).split("/")
    while here and len(there) > 1 and here[-1] == there[-1]:
        here.pop(), there.pop()
    return "/".join(there), "/".join(here) or "."   # "" for the root: of a container, say


def _real(path):
    """os.path.realpath, "" for what can be no path, as with a NUL in it."""
    try:
        return os.path.realpath(path)
    except ValueError:
        return ""


def _made_with(place, record, text, seen):
    """The folder at or above place that holds this same record: where the starting files were copied from by hand. A
    neighbour's own build has another one. seen: the folders that were asked already."""
    while os.path.isabs(place) and place.strip("/") and place not in seen:   # "//" is its own dirname
        seen.add(place)
        if small_text(os.path.normpath(f"{place}/{record}")) == text:
            return place
        place = os.path.dirname(place)
    return ""


def _plain(text, file):
    """The path in text, which Meson and CMake write as JSON in a file .json."""
    try:
        return json.loads(f'"{text}"') if file.endswith(".json") else text
    except ValueError:
        return text


def _clone_of(top):
    return f" (git clone {shlex.quote(top)} <new folder> makes one, of what is committed. Its origin is your repository, so a push from there goes to it: git -C <new folder> remote remove origin cuts that)" if os.path.exists(f"{top}/.git") else ""


def _some_of(files):
    """Names the first files."""
    first, last = (files[:3], f" and {len(files) - 3} more files") if len(files) > 3 else (files[:-1], f" and {files[-1]}") if len(files) > 1 else (files, "")
    return ", ".join(first) + last


def _database_head(path):
    """The first 8 MB of an SQLite database, b"" for another file. MLflow's paths are among the first that it writes.
    shortcut: a path that stands only further on is not seen."""
    try:
        with open(path if os.path.isfile(path) else os.devnull, "rb") as handle:
            head = handle.read(len(SQLITE))
            return head + handle.read(8 << 20) if head == SQLITE.encode() else b""
    except OSError:
        return b""


def _one_command(ways):
    """Those that remove files as one, after the others."""
    files = [way.removeprefix("rm -f ") for way in ways if way.startswith("rm -f ")]
    return " && ".join(sorted({way for way in ways if not way.startswith("rm -f ")}, key=os.fsencode) + ["rm -f " + " ".join(files)] * bool(files))


def _shell_path(rel):
    """A relative path as a command takes it: not as an option, and quoted."""
    return shlex.quote(f"./{rel}" if rel.startswith("-") else rel)


def _first_commands(spec):
    """Those that only remove, above every other one in [[setup]]: after another one it can be too late. And those of [[preflight]], which
    runs before, when one there does more than look. A removal counts only when it stands in each."""
    texts = []
    for stage in ("setup", "preflight"):
        runs = (re.sub(r"(?m)^[ \t]*#.*$", "", cmd.get("run") or "") for cmd in spec.get(stage) or ())
        parts = [part.strip() for run in runs for part in re.split(r"[;&|\n]+", run) if part.strip()]
        if stage == "setup" or not all(map(_ONLY_LOOKS.fullmatch, parts)):
            texts.append("".join(f"{part}\n" for part in itertools.takewhile(_ONLY_REMOVES.fullmatch, parts)))
    return texts


def _empty_folder(folder):
    """The command that leaves the folders, and what git keeps them with."""
    return f"find {_shell_path(folder)} ! -type d ! -name .gitignore ! -name .gitkeep ! -name .keep -delete"


def _plain_name(name):
    """The name of a Python project as installers compare it."""
    return re.sub("[-_.]+", "-", name).lower()


def _installs(venv):
    """The editable installs of an environment: the name of each project as the installer wrote it down, and its folder."""
    out = []
    for path in site_entries(venv):
        if path.endswith(".egg-link"):   # setup.py develop
            out.append((os.path.basename(path)[:-len(".egg-link")], small_text(path).split("\n")[0].strip()))
        elif path.endswith(".dist-info"):
            try:
                url = json.loads(small_text(f"{path}/direct_url.json"))
                place = urllib.parse.urlsplit(url["url"]) if url["dir_info"]["editable"] is True else None
            except (ValueError, KeyError, TypeError, AttributeError, RecursionError):
                continue
            name = re.search(r"^Name:[ \t]*([\w.-]+)", small_text(f"{path}/METADATA"), re.M | re.A)
            if name and place and place.scheme == "file":
                out.append((name[1], urllib.parse.unquote(place.path, errors="surrogateescape")))
    return [(name, root) for name, root in out if os.path.isabs(root) and os.path.isdir(root)]


def _pythons_of(folder):
    """The folders that a program in folder can have its Python packages in: the one above it, those above the programs that
    links in it lead to (pipx, uv tool), and behind pyenv's, asdf's and mise's shims each version."""
    above = os.path.dirname(os.path.normpath(folder))
    if is_venv(above):
        return [above]
    out = [above]
    for link in filter(os.path.islink, paths_in(folder)):
        out += [os.path.dirname(os.path.dirname(to)) for to in (link_target(link), os.path.realpath(link))]
    out.append(os.path.dirname(os.path.realpath(folder)))
    if os.path.basename(os.path.normpath(folder)) == "shims":
        out += [*paths_in(f"{above}/versions"), *paths_in(f"{above}/installs/python")]
    return list(dict.fromkeys(out))


def _user_pythons(home, python):
    """The folders where pip installs for the user (`pip install --user`) that this Python looks in."""
    if os.path.isfile(file := os.path.join(os.path.dirname(os.path.dirname(os.path.normpath(python))), "pyvenv.cfg")):   # only with --system-site-packages: as the Python that it was made with
        cfg = small_text(file)
        base = re.search(r"^home[ \t]*=[ \t]*(/.*?)[ \t\r]*$", cfg, re.M)
        if not base or not re.search(r"^include-system-site-packages[ \t]*=[ \t]*true", cfg, re.M | re.I):
            return []
        python = os.path.join(base[1], os.path.basename(python))
    local, mac = os.path.join(home, ".local"), os.path.join(home, "Library/Python")
    version = re.fullmatch(r"python(\d+\.\d+)", os.path.basename(os.path.realpath(python)), re.A)
    if version:
        return [os.path.join(mac, version[1]), *([local] if os.path.isdir(f"{local}/lib/python{version[1]}") else [])]
    return [local, *paths_in(mac)]


def _named_pythons(command):
    """The folders above each program in a folder bin that a command names by a full path, or as seen from the home folder,
    and above what a link there leads to; environments that it names; and each such program that is a Python."""
    out, pythons = [], []
    command = re.sub(r"""(^|[^\w./-])(?:~|\$HOME|\$\{HOME\})"?/""", lambda m: f"{m[1]}{os.environ.get('HOME', '')}/", command, flags=re.A)
    for program in re.finditer(r"""/bin(?:["']?/([\w.+-]*)|[^\w.-]|$)""", command, re.A):
        line = command[max(command.rfind("\n", 0, program.start()) + 1, program.start() - 4096):program.start()]   # no path is longer
        for start in list(re.finditer(r"(?:^|[^\w./-])(/)", line, re.A))[-8:]:   # a name can hold a blank, so each of the last is tried
            venv = re.sub(r"""[\\"']""", "", line[start.start(1):])
            if not os.path.isdir(f"{venv}/bin"):
                continue
            out.append(venv)
            link = f"{venv}/bin/{program[1] or ''}"
            if (program[1] or "").startswith("python"):
                pythons.append(link)
            if not is_venv(venv) and os.path.islink(link):
                out += [os.path.dirname(os.path.dirname(to)) for to in (link_target(link), os.path.realpath(link))]
    out += filter(is_venv, re.findall(r"""(?:^|[^\w./-])(/[^\s"'`;:&|()<>$]+)""", command, re.A))   # cd /x/env && bin/pytest; V=/x/env
    return out, pythons


# Not looked up: ajx looks at some by itself, and some are another folder in the workspace.
OTHER_VARS = ("PATH", "VIRTUAL_ENV", "CONDA_PREFIX", "CONDA_DEFAULT_ENV", "UV_PROJECT_ENVIRONMENT", "PWD", "OLDPWD")
VAR_USE = re.compile(r"\$?\$(?:([A-Za-z_]\w*)|\{(\w+)(?::?-([^{}]*))?\}|\((\w+)\))", re.A)
VAR_SET = re.compile(r"""(?:^|[\s;&("'])([A-Za-z_]\w*)[ \t]*([?:]*)=[ \t]*((?:"[^"\n]*"|'[^'\n]*')?(?:\$\([^()\n]*\)|`[^`\n]*`|\$\{[^{}\n]*\}|\\.|[^\s"'\\;&|()#])*)""", re.A | re.M)
MAKE_SET = re.compile(r" *(?:(?:export|override)[ \t]+)?([A-Za-z_]\w*)[ \t]*([?:]*)=[ \t]*(.*)$", re.A)
MAKE_NAME = re.compile(r"(?:makefile|\.mk|\.make)$", re.I)
LINE_COMMENT = re.compile(r"""^[ \t]*#(?:[^!\n].*)?$|[ \t]#[# \t].*$|\$\((?:info|warning|error)[ \t][^)\n]*\)|(^|[;&|{]|\b(?:then|else|do)[ \t])[ \t@2-]*(?:echo|printf|e?grep)[ \t]+(?:"[^"\n]*"|'[^'\n]*'|[^\n;&|"'])*""", re.M | re.A)
WORD = re.compile(r"""(?:"[^"\n]*"|'[^'\n]*')(?:\\.|[^\s"'\\;&|()<>`])*|(?:\\.|[^\s"'\\;&|()<>`])+|[;&|()\n]""", re.A)
RUNS_FILE = re.compile(r"(?:\.|source|(?:ba|da|k|z)?sh|python[\d.]*)\Z", re.A)
MAKE_OPTION = re.compile(r"^(-[a-eg-zBRS]*C|-f|--directory|--file|--makefile)[=\n]*(.+)$", re.M)


def _unquoted(text):
    return re.sub(r"""[\\"']""", "", text)


def _with_values(text, makefile, env, fixed):
    """The text with each variable as its value: one that the text sets, else what env says; fixed: what the command that
    runs this file sets. A text that sets one more than once (for another system, for another target) comes once with
    the first values, once with the second, up to the fourth. Then the first values that the text sets itself."""
    own, room = {}, 1 << 20   # a value can hold others many times over

    def value(use):
        nonlocal room
        name = use[1] or use[2] or use[4]
        found = fixed.get(name) or own.get(name) or env.get(name) or use[3] or ""
        room -= len(os.fsencode(found))
        return use[0] if not found or room < 0 or use[0] in found else found
    text = text.replace("\\\n", " ")
    out, first = [], None
    for n in range(4):   # with the value n of each name, or its last
        own, times, more = {}, collections.Counter(), False
        for line in text.split("\n"):
            whole = MAKE_SET.match(line) if makefile else None   # the whole line, with its blanks
            for name, how, given in [whole.groups()] if whole else VAR_SET.findall(line):
                if not given or name in OTHER_VARS or "?" in how and (times[name] or env.get(name)):
                    continue
                if times[name] <= n:
                    own[name] = VAR_USE.sub(value, VAR_USE.sub(value, _unquoted(given)))
                more = more or times[name] > n
                times[name] += 1
        # A path that a variable gets counts where it is used.
        filled = VAR_SET.sub(lambda m: m[0] if m[1] in OTHER_VARS or _unquoted(m[3])[:1] not in tuple("/~$") or " " in m[3] else "\n", text)
        for _ in range(3):
            filled = VAR_USE.sub(value, filled)
        out.append(re.sub(r"""(^|[^\w./-])(?:~|\$HOME|\$\{HOME\})"?/""", lambda m: f"{m[1]}{os.environ.get('HOME', '')}/", filled, flags=re.A))
        first = own if first is None else first
        if not more:
            break
    return "\n".join(out), first


def uses_run_token(spec, command, workspace):
    """A command of the trial, or a file that it runs in this workspace, names $AJX_RUN_TOKEN. A path counts whatever
    variable, folder or program stands before it. shortcut: what that file runs in turn is not read, nor a program without
    its path, nor a path that the command puts together itself (a loop, a $(...))."""
    if "AJX_RUN_TOKEN" in command:
        return True
    if doctor_compose.LOOKS.fullmatch(command):
        return False   # it runs none of the files that it names
    trial, folder = str(spec["path"]), os.path.dirname(str(spec["path"]))
    seen = {trial}

    def names(file):
        file = os.path.normpath(file)
        if file in seen or not os.path.isabs(file):
            return False
        seen.add(file)
        return "AJX_RUN_TOKEN" in small_text(file)

    def within(text):   # each path in it, as seen from each folder in it
        words = re.findall(r"[\w./@%+-]+", text, re.ASCII)
        folders = [folder, str(workspace)]
        for word in words:   # cd tools && ...
            for place in [word, *(os.path.normpath(os.path.join(above, word.lstrip("/"))) for above in folders)]:
                if len(folders) < 64 and os.path.isabs(place) and place != "/" and place not in folders and os.path.isdir(place):
                    folders.append(place)
        return any(names(word) or any(names(os.path.join(above, word.lstrip("/"))) for above in folders) for word in words)
    if within(re.sub(r"""["']|\$\{?\w+\}?""", "", command, flags=re.A)):
        return True
    alone, texts = re.sub(r"(^|\s)~(\s|[;&|)]|$)", r"\1$HOME\2", command), set()
    for cell in (*(spec.get("cells") or []), {}):   # each cell can have other variables
        env = {name: str(value) for name, value in {**os.environ, **(spec.get("env") or {}), **(cell.get("env") or {})}.items() if name not in OTHER_VARS}
        text = _with_values(alone, False, {**env, "AJX_TRIAL_DIR": folder}, {})[0]
        if text not in texts:
            texts.add(text)
            if "AJX_RUN_TOKEN" in text or within(_unquoted(text)) or any(map(names, _files_run(str(workspace), text))):
                return True
    return False


def _files_run(root, command):
    """The files that a command runs, one step down: the makefile of make, what a shell or Python is given, and programs
    named by their path."""
    out, words, here = [], [], root

    def split(text):
        for word in WORD.findall(text):
            words.append(_unquoted(word))
            if word[0] in "\"'" and " " in word:   # bash -c 'make test'
                split(_unquoted(word))
    split(command)

    def at(path):
        return os.path.normpath(os.path.join(here, path))
    for i, word in enumerate(words):
        rest = list(itertools.takewhile(lambda w: w[:1] not in tuple(";&|()\n"), words[i + 1:]))
        name = os.path.basename(word)
        if word == ")":
            here = root
        elif word in ("cd", "pushd") and rest:
            here = at(rest[0])
        elif name in ("make", "gmake"):
            before, files = here, ("GNUmakefile", "Makefile", "makefile")   # a Mac finds the last under both names
            for option, given in MAKE_OPTION.findall("\n".join(rest)):
                if option.endswith("file") or option == "-f":
                    files = (given,)
                else:
                    here = at(given)
            out += [at(file) for file in files if os.path.isfile(at(file))][:1]
            here = before
        elif RUNS_FILE.match(name):
            for file in rest:
                if file.startswith("-") and file[-1] in "cm":
                    break   # a text or a module, not a file
                if not file.startswith("-") and os.path.isfile(at(file)):
                    out.append(at(file))
                    break
        elif "/" in word and os.path.isfile(at(word)) and os.stat(at(word)).st_mode & 0o111:
            out.append(at(word))
    return out


def _known_places(project, env):
    """The folders where people and their tools keep Python environments: conda, virtualenvwrapper, pyenv, mise, asdf, and
    folders of the usual names in the home folder and beside the project. Not every one is an environment. poetry, pipenv and
    hatch make another environment for each project folder, so a workspace does not get the person's: theirs are not here."""
    home, programs, roots = env.get("HOME") or "", [env.get("CONDA_EXE"), env.get("MAMBA_EXE")], []   # roots can have more environments in envs

    def above(path):
        return os.path.dirname(os.path.dirname(os.path.normpath(path)))
    for venv in (line.strip(" \t\r") for line in small_text(f"{home}/.conda/environments.txt").split("\n")):
        roots += [venv, above(venv)]
    programs += [f"{folder}/{name}" for folder in str(env.get("PATH", "")).split(":") for name in ("conda", "mamba", "micromamba")]
    for program in filter(os.path.isfile, map(str, filter(None, programs))):
        roots += [above(program), above(os.path.realpath(program))]
    for versions in (f"{env.get('PYENV_ROOT') or f'{home}/.pyenv'}/versions", f"{home}/.local/share/mise/installs/python", f"{home}/.asdf/installs/python"):
        roots += paths_in(versions)
    out = [venv for root in dict.fromkeys(roots) for venv in (root, *paths_in(f"{root}/envs"))] + paths_in(str(env.get("WORKON_HOME") or ""))
    for folder in (home, os.path.dirname(project)):
        for name in ("env", "envs", "venv", "venvs", ".venv", ".venvs", "virtualenvs", ".virtualenvs"):
            out += [f"{folder}/{name}", *paths_in(f"{folder}/{name}")]
    return [os.path.normpath(f"/{venv.lstrip('/')}") for venv in out if os.path.isabs(venv) and "\0" not in venv]


def _editable_places(venv):
    """The places outside it that a Python environment imports from, as they are written there."""
    out = {}
    for file in site_files(venv):
        for line in small_text(file).split("\n"):
            if file.endswith(".py") or line.startswith(("import ", "import\t")):
                paths = [m[1] or m[2] for m in ABS_LITERAL.finditer(line)]
            else:
                paths = [line.rstrip(" \t\r")]
            out.update({p: None for p in paths if os.path.isabs(p) and p != "/" and imported(p)})
    return list(out)
