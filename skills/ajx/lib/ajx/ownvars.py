"""Variables and lists that lead a command in the workspace to its own files.

The person's shell can hold full paths into the starting files: PYTHONPATH or NODE_PATH, the project's bin on the PATH,
an option in CFLAGS or NODE_OPTIONS (direnv and Makefiles set them). A command in the workspace that inherits them works
with the person's files. No name of a variable matters here: a path into the starting files becomes the same path in the
workspace. The Go CLI does the same (internal/spec/ownvars.go)."""

import os
import re
import stat

from . import spec as specmod
from .spec import _inside
from .util import GIT_ELSEWHERE, env_name_matches

# Not touched: ajx's own, the shell's own, where a person's home and sign-in are, and what other parts
# of ajx settle.
KEPT_VARS = re.compile(r"(?:AJX_.*|_|PWD|OLDPWD|SHELL|HOME|SSH_.*|GPG_.*|AWS_.*|GOOGLE_.*|AZURE_.*|CLAUDE.*|"
                       r"ANTHROPIC.*|CODEX.*|OPENAI.*|KIRO.*|COPILOT.*|GEMINI.*|CURSOR.*|GH_.*|GITHUB_.*|GIT_.*)", re.S)
PATH_END = re.compile(r"[^\w.-]|\Z", re.A)
PATH_REST = re.compile(r"(?:/[^\s\"'`,;:|()<>]*)?")
PATH_START = re.compile(r"(?:^|[^\w./-]|:/+|^/+|(?:^|[^\w./-])--?[A-Za-z][\w-]*)\Z", re.A)
# A full path in a text, and what stands before it.
FULL_PATH = re.compile(r"(^|[^\w./:-]|(?:^|[^\w./-])--?[A-Za-z][\w-]*)(/[^/\s\"'`,;:|()<>][^\s\"'`,;:|()<>]*)", re.A)


def kept(name):
    """GITHUB_WORKSPACE is the checkout itself, the other names of an Action are not."""
    return bool(KEPT_VARS.fullmatch(name)) and name != "GITHUB_WORKSPACE"


def besides(folders):
    """The files and folders beside each folder whose name starts with its name: "/p/app tools" beside /p/app."""
    out = []
    for folder in dict.fromkeys(folders):
        parent, base = os.path.split(folder)
        try:
            names = os.listdir(parent)
        except OSError:
            continue  # what cannot be listed is not known
        paths = [os.path.join(parent, name) for name in names if name != base and name.startswith(base)]
        out += [*paths, *(path.replace(" ", "\\ ") for path in paths)]
    return out


def other_path(text, at, beside):
    """Whether a path beside the starting files stands at this place of the text, not one into them."""
    return any(text.startswith(path, at) and PATH_END.match(text, at + len(path)) for path in beside)


class PathMap:
    def __init__(self, fixture, workspace, leave_out):
        # The starting files' folder: resolved, and as the trial names it.
        self.folders = list(dict.fromkeys((os.path.realpath(fixture), os.path.normpath(fixture))))
        self.besides = besides(self.folders)
        self.workspace, self.leave_out = str(workspace), leave_out
        self.temp = os.path.realpath(os.environ.get("TMPDIR") or "/tmp")   # not copied, but the workspace has its own

    def below(self, path):
        """What follows the starting files' folder in path, None for a path that is not in it."""
        if not os.path.isabs(path) or "\0" in path:
            return None
        clean = _clean(path)
        # As it is written, then by way of the links in it, and of the last part too.
        for place in (clean, os.path.join(os.path.realpath(os.path.dirname(clean)), os.path.basename(clean)), os.path.realpath(clean)):
            if _inside(place, self.workspace):
                return None  # the copy itself, when the workspace is inside the starting files
            for folder in self.folders:
                if folder != "/" and _inside(place, folder):
                    return place[len(folder):].rstrip("/")
        return None

    def copied(self, path):
        """The workspace's place for path, "" when it is not among what is copied."""
        rel = self.below(path)
        if rel is None:
            return ""
        at = rel   # every folder on the way: what ajx leaves out, it leaves out whole
        while at not in ("", "/"):
            real = os.path.realpath(self.folders[0] + at)
            if self.leave_out(self.folders[0] + os.path.dirname(at), [os.path.basename(at)]) and not _inside(self.temp, real) and not _inside(real, self.temp):
                return ""
            at = os.path.dirname(at)
        return self.workspace + rel + ("/" if path.endswith("/") else "")

    def value(self, text):
        """The text of a variable with each path into the starting files as the workspace's own."""
        if "/" not in text:
            return text
        parts = text.split(":")
        for i, part in enumerate(parts):
            own = "" if part.startswith("//") or self.several(part) else self.copied(part)
            parts[i] = own or self.within(part, i > 0)
        return ":".join(parts)

    def several(self, part):
        """The part is more than one path (LUA_PATH="/p/?.lua;/p/lib/?.lua"), unless a file has that name."""
        return not os.path.lexists(part) and len(FULL_PATH.findall(part)) > 1

    def within(self, text, later):
        """Maps the paths inside one text: -I/home/me/project/include. later: a ":" stands before the text."""
        for folder in self.folders:
            if folder == "/":
                continue
            out, last, at = "", 0, 0
            while (i := text.find(folder, at)) >= 0:
                end = at = i + len(folder)
                before = text[:i]
                if not PATH_END.match(text, end) or not PATH_START.search(before) or before.startswith("/") and not before.strip("/") and not later or other_path(text, i, self.besides):
                    continue
                if self.copied(folder + PATH_REST.match(text, end)[0]):
                    out, last = out + text[last:i] + self.workspace, end
            text = out + text[last:]
        # By way of a link: another name of the same folder.
        return FULL_PATH.sub(lambda m: m[0] if any(m[2].startswith(f) and PATH_END.match(m[2], len(f)) for f in self.folders) else m[1] + (self.copied(m[2]) or m[2]), text)


def _clean(path):
    return re.sub(r"\A/+", "/", os.path.normpath(path))


def own_vars(spec, fixture, workspace, env, drop):
    """Points the variables that a command inherits at the workspace. drop: those that it does not get."""
    paths = PathMap(fixture, workspace, specmod.fixture_leaves_out(spec))
    for name, value in os.environ.items():
        if name in env or kept(name) or env_name_matches(name, (*drop, *GIT_ELSEWHERE)):
            continue
        if (own := paths.value(value)) != value:
            env[name] = own
            if (temp := paths.below(paths.temp)) is not None and os.path.isdir(workspace):   # who makes a workspace also closes it
                os.makedirs(paths.workspace + temp, exist_ok=True)   # a tool fails without it, and says so


def shell_leads_back(spec, workspace, env):
    """The variables of env that hold a path into the starting files."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return []
    paths = PathMap(fixture, workspace, specmod.fixture_leaves_out(spec))
    return [name for name in sorted(env) if not kept(name) and paths.value(env[name]) != env[name]]


# ---------------------------------------------------------------- dependency lists

# A compiler writes down which files an object was made from (gcc -MMD), and make reads it: with full paths, make in the
# workspace looks at the person's headers and says "up to date" after the worker changed one.
LIST_NAME = re.compile(r"(?:\.(?:d|dd|dep|deps|depend|P|Po|Plo|Tpo)|\A\.?dep(?:s|end(?:s|encies)?)(?:\.mk)?)\Z")
LIST_RULE = re.compile(r"[^\s:=#][^:=]*:(?:[ \t][^=]*)?")


def dependency_list(text):
    """Whether text holds rules without commands only, as compilers write them."""
    lines = [line.rstrip(" \t\r") for line in re.sub(r"\\\r?\n", " ", text).split("\n")]
    lines = [line for line in lines if line and not line.startswith("#")]
    return bool(lines) and all(LIST_RULE.fullmatch(line) for line in lines)


def own_list(path, folders, workspace):
    """Points a copied dependency list at the workspace and keeps its time, which make compares."""
    info = os.lstat(path)
    if not os.path.isfile(path) or os.path.islink(path) or info.st_size > 4 << 20:
        return
    with open(path, encoding="utf-8", errors="surrogateescape", newline="") as handle:
        own = text = handle.read()

    def escaped(name):
        return name.replace("$", "$$").replace(" ", "\\ ").replace("#", "\\#")
    for folder in dict.fromkeys(folders):
        if folder != "/":
            own = re.sub(r"(^|[ \t\n\r:])" + re.escape(escaped(folder)) + r"(?=[/ \t\n\r:]|\Z)", lambda m: m[1] + escaped(workspace), own, flags=re.A)
    if own != text and dependency_list(text):
        try:
            os.remove(path)   # a new file: there can be thousands, and XFS waits for the disk when one is emptied and written again
        except PermissionError:   # in a folder that nobody may write in
            os.chmod(path, 0o600)
        with open(path, "w", encoding="utf-8", errors="surrogateescape", newline="") as handle:
            handle.write(own)
        os.chmod(path, stat.S_IMODE(info.st_mode))
        os.utime(path, ns=(info.st_mtime_ns, info.st_mtime_ns))
