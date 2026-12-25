"""A check that asks git what changed says nothing where git finds no repository: `test -z "$(git status --porcelain
tests)"` passes whatever the worker did. The workspace has none when the starting files are one folder of a larger
repository. What git itself answered counts, not how the check is written: git tells it in its own event log, also when
the check hides the error. Go: internal/spec/gitchecks.go."""
import json
import os
import re
import shutil
import tempfile

from .outside_links import _first_of
from .owncopy import ask_git

_GIT_FOR = re.compile(r"(?:^|[^\w.-])git\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*([a-z][a-z-]*)", re.A)
_ELSEWHERE = re.compile(r"--no-index|--git-dir|\bGIT_DIR=|\bgit\s+(?:init|clone)\b", re.A)
_MADE = re.compile(r"\bgit\s+(?:init|clone)\b", re.A)
_GOES_TO = re.compile(r"""(?:\bcd|\s-C)\s+["']?([\w./-]+)""", re.A)
_NO_REPOSITORY = re.compile(r"not a git repository|Could not access '(?:HEAD|@|main|master|origin/|[0-9a-f]{7,40}')", re.I)
_COMPARES = {"status", "diff", "diff-index", "diff-files"}
_ASKS_CHANGE = _COMPARES | {"ls-files"}
_ABOUT_VERSION = {"describe", "rev-parse", "config", "remote", "symbolic-ref"}   # a build asks these, and goes on without an answer
_STOPS_AT_ONCE = re.compile(r"^\s*set\s+-\w*e", re.M | re.A)
_TRACE = "GIT_TRACE2_EVENT"


def _asks_change(spec):
    """The shell checks whose own text asks git what changed in the workspace."""
    return [c for c in spec["verify"] if c["type"] == "shell" and _ASKS_CHANGE & set(_GIT_FOR.findall(c["run"])) and not _ELSEWHERE.search(c["run"])]


def _repository_above(spec):
    """(the top of the repository that the starting files are a part of, whether they have their own): "" for none."""
    fixture = folder = os.path.realpath(spec["task"].get("fixture_dir") or ".")
    while True:
        if os.path.lexists(os.path.join(folder, ".git")):
            own = folder == fixture
            return "" if own or folder in ("/", os.path.realpath(os.path.expanduser("~"))) else folder, own   # of dotfiles: no project
        if folder == os.path.dirname(folder):
            return "", False
        folder = os.path.dirname(folder)


def _cure(spec):
    """Why there is none, and the way out."""
    above, own = _repository_above(spec)
    if own:
        return "the starting files have one, so it was removed or damaged since"
    why, other = "the starting files (task.fixture_dir) have none of their own", ""
    if above:
        why += f", they are a part of the one in {above}"
        other = (f", or set task.fixture_dir to {above} and let the task and the checks work in "
                 + os.path.relpath(os.path.realpath(spec["task"]["fixture_dir"]), above))
    return (f"{why}. Make one before the worker starts, with [[setup]] run = 'git init -q && git add -A && git -c user.name=ajx -c user.email=ajx@localhost "
            f"commit -q --no-verify --no-gpg-sign -m start'{other}")


def warnings(spec):
    """For validate, doctor and a run before its worker starts."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture or _repository_above(spec)[1] or _MADE.search(spec["task"].get("prompt_text") or "") or any(_MADE.search(c["run"]) for c in spec["setup"]):
        return []
    for check in _asks_change(spec):
        if not any(os.path.lexists(os.path.join(fixture, to, ".git")) for to in _GOES_TO.findall(check["run"])):   # one in a folder of the starting files
            return [f"the check {check['name']!r} asks git what changed, but the workspace has no git repository, so its answer says nothing about the work: {_cure(spec)}"]
    return []


class GitLog:
    """Has git write down what it answers to a check."""

    folder = None

    def env(self, env):
        """The variable for that, unless the person has set it: env is that of the checks."""
        if not os.environ.get(_TRACE) and not env.get(_TRACE):
            try:
                self.folder = tempfile.mkdtemp(prefix="ajx-git-")
                return {_TRACE: os.path.join(self.folder, "log")}
            except OSError:
                pass
        return {}

    def read(self):
        """What is new in it."""
        try:
            with open(os.path.join(self.folder or "/nowhere", "log"), "rb") as fh:
                text = fh.read()
            os.remove(os.path.join(self.folder, "log"))
            return text.decode("utf-8", "replace")
        except OSError:
            return ""

    def __enter__(self):
        return self

    def __exit__(self, *_):
        if self.folder:
            shutil.rmtree(self.folder, ignore_errors=True)


def found_no_repository(log, run, stderr):
    """The git commands that found no repository, by git's event log, or where it wrote none by the check's text and error
    output."""
    calls = {}
    for line in log.split("\n"):
        try:
            event = json.loads(line)
        except ValueError:
            continue
        call = calls.setdefault(event.get("sid"), {"name": "", "found": False, "none": False})
        if event.get("event") == "start":
            if name := _GIT_FOR.match("git " + " ".join(event.get("argv", [])[1:])):
                call["name"] = name[1]
        elif event.get("event") == "def_repo":
            call["found"] = True
        elif event.get("event") == "error":
            call["none"] = call["none"] or bool(_NO_REPOSITORY.search(event.get("msg") or ""))
    if not calls and _NO_REPOSITORY.search(stderr):
        return _GIT_FOR.findall(run)
    return [call["name"] for call in calls.values() if call["none"] and not call["found"]]


def judge(spec, run, passed, names):
    """What it means for a check that the git commands `names` found no repository: (note, void). void: the check hangs on
    such an answer, so it means nothing that it passed or failed."""
    if not names:
        return "", False
    own, void = set(_GIT_FOR.findall(run)), False
    if _ASKS_CHANGE & set(names) and _ASKS_CHANGE & own and "||" not in run:   # else another command can have answered
        # The work can have been to make one: then a failure is one.
        was_asked = not _repository_above(spec)[0] or _MADE.search(spec["task"].get("prompt_text") or "") or not _COMPARES & set(names)
        last = re.split(r"[;\n]", run.strip())[-1]
        void = (passed or not was_asked) and bool(_ASKS_CHANGE & set(_GIT_FOR.findall(last)) or _STOPS_AT_ONCE.search(run))
    if void or passed and (own or set(names) - _ABOUT_VERSION):
        return f"git found no repository in the workspace, and this check asked it (git {names[0]}): {_cure(spec)}", void
    return "", False


def changed_by_the_copy(spec, workspace):
    """The files that git calls changed in a new workspace and not in the starting files."""
    if not _repository_above(spec)[1] or not _asks_change(spec):
        return []

    def ask(top):
        return ask_git(top, "", "diff", "--name-only", "--no-ext-diff", "--no-textconv", "--no-renames", "-z").split("\0")
    before = ask(os.path.realpath(spec["task"]["fixture_dir"]))
    return [name for name in ask(str(workspace)) if name and name not in before]


def changed_says(names):
    """The line before the worker, and the note on a check that asks git."""
    return (f"git calls {', '.join(_first_of(names))} changed in the workspace before the worker starts: in a copy it cannot stay as it is (a link with a full path or "
            "one that leads out of the project, a folder that ajx leaves out). A check that asks git what changed sees that too. Commit a relative link to a place in "
            f"the project instead, or leave it out of the check (`git diff --exit-code -- . ':!{names[0]}'`)")


def note(run, check, res, log):
    """The note on a check that asked git, which found no repository, or calls files changed that the worker did not touch.
    Where that voids the check, res says so."""
    if check["type"] != "shell":
        return ""
    if names := found_no_repository(log, check["run"], res.get("stderr") or ""):
        if os.path.isfile(os.path.join(run.ctx()["workspace"], ".git", "HEAD")):
            return ""   # it asked about another folder
        text, void = judge(run.spec, check["run"], res["passed"], names)
        if void:
            res.update(passed=False, not_made=True, detail=f"could not check: {text}")
            run.log(f"[{run.run_id}] could not check {check['name']!r}: {text}")
        return text
    names = run.state.get("changed_by_the_copy")
    return changed_says(names) if names and any(c["name"] == check["name"] for c in _asks_change(run.spec)) else ""
