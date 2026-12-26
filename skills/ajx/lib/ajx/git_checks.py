"""A check that asks git what changed says nothing where git finds no repository: `test -z "$(git status --porcelain
tests)"` passes whatever the worker did. The workspace has none when the starting files are one folder of a larger
repository. What git itself answered counts, not how the check is written: git tells it in its own event log, also when
the check hides the error. Go: internal/spec/gitchecks.go."""
import fnmatch
import json
import os
import re
import shutil
import stat
import tempfile

from .outside_links import _first_of, _same_thing, _stat
from .owncopy import ask_git, is_venv

_GIT_FOR = re.compile(r"(?:^|[^\w.-])git\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*([a-z][a-z-]*)", re.A)
_ELSEWHERE = re.compile(r"--no-index|--git-dir|\bGIT_DIR=|\bgit\s+(?:init|clone)\b", re.A)
_MADE = re.compile(r"\bgit\s+(?:init|clone)\b", re.A)
_GOES_TO = re.compile(r"""(?:\bcd|\s-C)\s+["']?([\w./-]+)""", re.A)
_NO_REPOSITORY = re.compile(r"not a git repository|Could not access '(?:HEAD|@|main|master|origin/|[0-9a-f]{7,40}')", re.I)
_COMPARES = {"status", "diff", "diff-index", "diff-files"}
_ASKS_CHANGE = _COMPARES | {"ls-files", "ls-tree", "grep", "log", "show", "blame"}
_ABOUT_VERSION = {"describe", "rev-parse", "config", "remote", "symbolic-ref"}   # a build asks these, and goes on without an answer
_STOPS_AT_ONCE = re.compile(r"^\s*set\s+-\w*e|\bexit\s+[1-9]|\bfalse\b", re.M | re.A)
# Git's answer decides: it is tested, asked for by an exit code, negated or searched.
_DECIDES = re.compile(r"(?:\btest\s|\[|\bcase\s)[^;\n]*\$\([^;\n)]*\bgit\s|\bgit\s[^;\n|&]*(?:--quiet|--exit-code|--error-unmatch|\s-q\b)|!\s*git\s"
                      r"|\bgit\s+grep\b|\bgit\s[^;\n&|]*\|\s*(?:grep|awk|cmp|diff)\b", re.A)
_KEEPS = re.compile(r"""\b(\w+)=["']?\$\([^;\n)]*\bgit\s""", re.A)
_A_COMMIT = re.compile(r"(?:HEAD|@|main|master|origin/.*|[0-9a-f]{7,40})(?:[~^:.].*)?", re.A)
# A [[setup]] as ajx printed it once, or like it: one that git then sees, and one without what the project ignores.
_CHANGED_ID = re.compile(r"""\bsed\s+(?:-[A-Za-z]+\s+)*(?:-\w*i|--in-place)[^\n]*?project_id[^\n]*?[\s"']((?:[\w.-]+/)*supabase/config\.(?:toml|jsonc?))\b""", re.A)
_SETTLES = re.compile(r"\bgit\s+(?:-[cC]\s+\S+\s+)*(?:commit|update-index)\b", re.A)
_BARE_INIT = re.compile(r"\bgit(?:\s+-c\s+\S+)*\s+init(?:\s+(?:(?:-b|--initial-branch)\s+[^\s-]\S*|-\S+|\.)|\s*[\d&]*>+\s*[^\s;&|<>]+)*\s*(?:&&|;|\n)[\s\S]*?\bgit\s+(?:-[cC]\s+\S+\s+)*add\s", re.A)
_BRINGS_IGNORED = re.compile(r"\.gitignore|info/exclude")
_PLAIN_PATH = re.compile(r"[\w./@ +-]+", re.A)   # fits between the quotes of a printed line
_PLAIN_NAME = re.compile(r"[\w.*?@+\[\]-]+", re.A)
_COMMIT = "git -c core.hooksPath=/dev/null -c user.name=ajx -c user.email=ajx@localhost commit -q --no-verify --no-gpg-sign -m start"
_COMPARE = re.compile(r"\bgit\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*(?:status|diff|diff-index|diff-files|ls-files\s+(?:-\S+\s+)*(?:-[a-z]*[mo]|--modified|--others))\b((?:\([a-z,]+\)|[^|;&()\n`])*)", re.A)
_REDIRECT = re.compile(r"\d*[<>]+\s*\S*", re.A)
_MAGIC = re.compile(r":(?:([!^/]+)|\(([a-z,]+)\))(.*)", re.S)   # of a path that git gets
_LONG_CHECK = 10000   # a longer command is not looked at for what decides it
# Where git's answer is only shown, or may be none.
_ONLY_SHOWN = re.compile(r"""(?:echo|printf)\s+"[^"]*"|[^;&|\n]*\|\s*(?:cat|head|tail|tee)\b[^;&|\n]*|[^;&|\n]*\|\|\s*(?:true|:|echo|printf)(?:\s[^;&\n]*|[;&\n]|\Z)""", re.A)
_TRACE = "GIT_TRACE2_EVENT"


def _asks_change(spec):
    """The shell checks whose own text asks git about the files in the workspace."""
    return [c for c in spec["verify"] if c["type"] == "shell" and _ASKS_CHANGE & set(_GIT_FOR.findall(c["run"])) and not _ELSEWHERE.search(c["run"])]


def _hangs_on_git(run):
    """(the check passes or fails by what git answers, git's own exit code can also be the check's)."""
    if len(os.fsencode(run)) > _LONG_CHECK:
        return False, False
    rest = _ONLY_SHOWN.sub(" ", run)
    if not _ASKS_CHANGE & set(_GIT_FOR.findall(rest)):
        return False, False
    last, stops = re.split(r"[;\n]", rest.strip())[-1], bool(_STOPS_AT_ONCE.search(rest))
    hangs = bool(_DECIDES.search(last) or stops and _DECIDES.search(rest)
                 or any(re.search(rf"(?:\btest\s|\[|\bcase\s)[^;\n]*\$\{{?{name}\b", rest, re.A) for name in _KEEPS.findall(rest)))
    return hangs, stops or bool(_ASKS_CHANGE & set(_GIT_FOR.findall(last)))


def _repository_above(spec):
    """(the top of the repository that the starting files are a part of, whether they have their own): "" for none."""
    if not spec["task"].get("fixture_dir"):
        return "", False
    fixture = folder = os.path.realpath(spec["task"]["fixture_dir"])
    while True:
        if os.path.lexists(os.path.join(folder, ".git")):
            own = folder == fixture
            return "" if own or folder in ("/", os.path.realpath(os.path.expanduser("~"))) else folder, own   # of dotfiles: no project
        if folder == os.path.dirname(folder):
            return "", False
        folder = os.path.dirname(folder)


def where_run(spec):
    """How the inside of a printed [[setup]] begins. A container may have no git, and does not have the person's folders."""
    return ('location = "host", ' if any(p.get("backend") == "container" for p in spec["environments"].values()) else "") + "run = "


def counts(spec, path):
    """The first check in whose answer git counts a change of the file at path that the worker did not make, or None."""
    for check in _asks_change(spec):
        run = re.sub("\\\\\n|[\\\\\"']", "", check["run"])
        folder = found[1] if (found := _GOES_TO.search(run)) else ""
        for asked in _COMPARE.findall(run):
            left = named = whole = False
            for word in _REDIRECT.sub(" ", asked.partition(" #")[0]).split():
                magic = _MAGIC.match(word)
                kind, name = ((magic[1] or "") + (magic[2] or ""), magic[3]) if magic else ("", word)
                there = os.path.normpath(os.path.join("" if "/" in kind or "top" in kind else folder, name))
                if "!" in kind or "^" in kind or "exclude" in kind:
                    left = left or f"{path}/".startswith(there + "/") or there.endswith("*") and path.startswith(there.rstrip("*"))
                    continue
                for name in (there, os.path.normpath(name)):   # a `cd` before it may not hold there
                    start = re.split(r"[*?\[]", name)[0]
                    if start != name or os.path.lexists(os.path.join(spec["task"].get("fixture_dir") or "/", name)):
                        named, whole = True, whole or name == "." or f"{path}/".startswith(name + "/") or start != name and path.startswith(start)
            if not left and (whole or not named):
                return check
    return None


def leave_out(path):
    return (f"Leave that file out of each such check: `git diff --exit-code -- . ':!/{path}*'`, `git status --porcelain -- . ':!/{path}*'`. "
            "They then do not see what the worker changes in it: test that by the text of the file")


def holds_until(spec, path, project):
    """What brings the person's own project_id back into the file at path after a [[setup]] changed it, and what does not; "" where git never saw it."""
    setup = "\n".join(c["run"] for c in spec["setup"])
    changed = _CHANGED_ID.search(setup)
    folders = path.split("/")[:-1]   # a repository can also begin in a folder on the way to the file
    if any(os.path.lexists(os.path.join(spec["task"].get("fixture_dir") or "/nowhere", *folders[:i], ".git")) for i in range(len(folders) + 1)):
        way = "take as task.fixture_dir a copy of the project without any .git in it and with another project_id in that file"
    elif changed and _MADE.search(setup, 0, changed.start()):
        way = "write that [[setup]] before the one with `git init`"
    else:
        return ""
    return (f"the new name in {path} holds only until something takes the file back from git (`git checkout`, `git restore`, `git stash`, `git reset --hard`, another branch). "
            "After that a `supabase db reset` empties your own local database, also a stopped one that a `supabase start` there has started again. "
            f"To be sure, {way}. If you go on without that, copy the docker volume supabase_db_{project} first")


def _ignored_above(spec, above):
    """The .gitignore files between the top of the repository and the starting files: [(file, the folders from there)]."""
    out, folder, parts = [], above, os.path.relpath(os.path.realpath(spec["task"]["fixture_dir"]), above).split(os.sep) if above else []
    for i, part in enumerate(parts):
        if os.path.isfile(os.path.join(folder, ".gitignore")):
            out.append((os.path.join(folder, ".gitignore"), parts[i:]))
        folder = os.path.join(folder, part)
    return out


def _names_of(path, i, folder):
    """What a line of the .gitignore file at path can call this folder with, i folders down: its name, * and the like of a* and [Aa]pi."""
    names = [folder, "*"]
    try:
        with open(path, encoding="utf-8", errors="replace") as fh:
            lines = fh.read(1 << 20).splitlines()
    except OSError:
        lines = []
    for line in lines:
        part = (line.removeprefix("!").removeprefix("/").split("/") + [""] * (i + 1))[i]
        if re.search(r"[*?\[]", part) and "**" not in part and _PLAIN_NAME.fullmatch(part) and fnmatch.fnmatchcase(folder, part) and part not in names:
            names.append(part)
    return names


def _make_one(spec, above):
    """(the command that makes a repository of the workspace, what to know about it)."""
    files, fixture, brings, more = _ignored_above(spec, above), os.path.realpath(spec["task"].get("fixture_dir") or "/"), "", ""
    if files and _PLAIN_PATH.fullmatch(fixture) and len(files[0][1]) < 8:   # sed counts to nine
        reads = []
        trial = os.path.dirname(os.path.realpath(spec["path"]))
        moves = (trial + "/").startswith(above + "/")   # a trial in the same repository, which another person has elsewhere
        at = lambda path: "$AJX_TRIAL_DIR/" + os.path.relpath(path, trial) if moves else path  # noqa: E731
        for path, parts in files:   # a line without a path means every folder; one with a path means this one, or goes
            here, deep, last = "", "", ""
            for i in reversed(range(len(parts))):
                name = "(" + "|".join(re.sub(r"[.+*?\[]", lambda m: f"[{m[0]}]", one) for one in _names_of(path, i, parts[i])) + ")/"
                here, deep = name + here, f"({name}{deep})?"
            for part in parts:
                last = (f"({last})?" if last else "") + re.sub(r"[.+]", lambda m: f"[{m[0]}]", part) + "/"
            reads.append(rf'''sed -E -e "s,^(!?)/?\*\*/{last}([^[:space:]]),\1/\{len(parts) + 1}," -e t -e "s,^(!?)/?{here}([^[:space:]]),\1/\{len(parts) + 2}," -e t -e "s,^(!?)/?{deep}\*\*,\1**," -e t -e "/\/[^[:space:]]/d" "{at(path)}"''')
        # What is ignored and tracked all the same stays tracked.
        brings = (f"mkdir -p .git/info && {{ {' && echo && '.join(reads)}; }} > .git/info/exclude && "
                  f'git -C "{at(fixture)}" -c core.fsmonitor=false ls-files -z | git check-ignore -z --stdin | git update-index --add --remove -z --stdin && ')
    elif files:
        more = f" Before its `git add`, write what {', '.join(path for path, _ in files)} ignores there into .git/info/exclude: else git counts what the tests leave as work."
    elif not os.path.isfile(os.path.join(fixture, ".gitignore")):
        more = " Nothing is ignored there: name what the tests leave (`__pycache__`, `coverage`) in a .gitignore, else git counts it as work."
    return (f"git init -q && {brings}git add -A && {_COMMIT}",
            f" It holds one commit: a check against another one (`git diff origin/main`) finds none there, so ask for HEAD.{more}")


def _cure(spec):
    """Why there is none, and the way out."""
    above, own = _repository_above(spec)
    if own:
        return "the starting files have one, so it was removed or damaged since"
    why, other, make = "the starting files (task.fixture_dir) have none of their own", "", "Unless the work is to make one, make it"
    if not spec["task"].get("fixture_dir"):
        why = "the trial has no starting files (task.fixture_dir)"
    if above:
        why, make = f"{why}, they are a part of the one in {above}", "Make one"
        other = (f", or set task.fixture_dir to {above} and let the task and the checks work in "
                 + os.path.relpath(os.path.realpath(spec["task"]["fixture_dir"]), above))
    command, know = _make_one(spec, above)
    return f"{why}. {make} before the worker starts, with [[setup]] {where_run(spec)}'{command}'{other}.{know}"


def warnings(spec):
    """For validate, doctor and a run before its worker starts."""
    fixture, (above, own), checks, setup = spec["task"].get("fixture_dir"), _repository_above(spec), _asks_change(spec), "\n".join(c["run"] for c in spec["setup"])
    if not fixture or not checks:
        return []
    out = []
    for changed in _CHANGED_ID.finditer(setup):
        if (own or _MADE.search(setup, 0, changed.start())) and not _SETTLES.search(setup, changed.start()) and (check := counts(spec, changed[1])):
            out.append(f"the check {check['name']!r} asks git what changed, and git counts what a [[setup]] changes in {changed[1]} as work: right work can fail, and no work can pass. {leave_out(changed[1])}")
    if above and _BARE_INIT.search(setup) and not _BRINGS_IGNORED.search(setup) and (files := _ignored_above(spec, above)):
        command, know = _make_one(spec, above)
        out.append(f"the check {checks[0]['name']!r} asks git about the files, and the [[setup]] that makes a repository does not know {', '.join(path for path, _ in files)}: what the tests leave and what you have built count as work, "
                   f"so right work can fail, and no work can pass. Write it as [[setup]] {where_run(spec)}'{command}'.{know}")
    if own or _MADE.search(spec["task"].get("prompt_text") or "") or _MADE.search(setup):
        return out
    for check in checks:
        if not any(os.path.lexists(os.path.join(fixture, to, ".git")) for to in _GOES_TO.findall(check["run"])):   # one in a folder of the starting files
            return [f"the check {check['name']!r} asks git about the files, but the workspace has no git repository, so its answer says nothing about the work: {_cure(spec)}"]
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
        if not isinstance(event, dict):
            continue
        call = calls.setdefault(event.get("sid"), {"name": "", "found": False, "failed": False, "none": False, "commit": False, "code": 0})
        if event.get("event") == "start":
            if name := _GIT_FOR.match("git " + " ".join(event.get("argv", [])[1:])):
                call["name"] = name[1]
            call["commit"] = any(map(_A_COMMIT.fullmatch, event.get("argv", [])))
        elif event.get("event") == "def_repo":
            call["found"] = True
        elif event.get("event") == "error":
            call["failed"] = True
            call["none"] = call["none"] or bool(_NO_REPOSITORY.search(event.get("msg") or ""))
        elif event.get("event") == "exit":
            call["code"] = event.get("code") or 0
    for call in calls.values():   # git says it in the person's language: how it ended counts too. (`git diff a b` compares two files anywhere.)
        if call["failed"] and call["name"] in _ASKS_CHANGE | {"describe", "rev-parse"} and (call["code"] >= 128 or call["commit"]):
            call["none"] = True
    if not calls and _NO_REPOSITORY.search(stderr):
        return _GIT_FOR.findall(run)
    return [call["name"] for call in calls.values() if call["none"] and not call["found"]]


def judge(spec, run, passed, names):
    """What it means for a check that the git commands `names` found no repository: (note, void). void: the check hangs on
    such an answer, so it means nothing that it passed or failed."""
    if not names:
        return "", False
    own, void, (hangs, ends) = set(_GIT_FOR.findall(run)), False, _hangs_on_git(run)
    if _ASKS_CHANGE & set(names) and (hangs or ends):   # else another command can have answered
        # The work can have been to make one: then a failure is one.
        was_asked = not _repository_above(spec)[0] or _MADE.search(spec["task"].get("prompt_text") or "") or not _COMPARES & set(names)
        void = hangs if passed else not was_asked
    if void or not passed and _COMPARES & set(names) & own or passed and (own or set(names) - _ABOUT_VERSION):
        return f"git found no repository in the workspace, and this check asked it (git {names[0]}): {_cure(spec)}", void
    return "", False


def changed_by_the_copy(spec, workspace):
    """The files and folders that git calls changed in a new workspace: they could not stay as they are, or the copy leaves
    them out. Git only lists what it tracks: a command that compares writes the index of a repository, and starts its filters."""
    if not _repository_above(spec)[1] or not _asks_change(spec):
        return []
    return _changed_in(os.path.realpath(spec["task"]["fixture_dir"]), str(workspace))


def _changed_in(fixture, workspace):
    out = []
    for listed in filter(None, ask_git(workspace, None, "", "ls-files", "-s", "-t", "-z")[0].split("\0")):
        about, _, name = listed.partition("\t")
        state, _, about = about.partition(" ")
        a, b = os.path.join(fixture, name), os.path.join(workspace, name)
        was, now = _stat(a, name), _stat(b, name)
        if was is None or state == "S":   # git does not look for it
            continue
        if about.startswith("160000"):   # a submodule
            if not os.path.lexists(f"{b}/.git") or not _changed_in(a, b):
                continue
        elif now and (stat.S_ISREG(was.st_mode) and stat.S_ISREG(now.st_mode) and (was.st_size, was.st_mtime_ns) == (now.st_size, now.st_mtime_ns)
                      or _same_thing(a, b, was, now, 0)):
            continue
        folder = os.path.dirname(name)   # one name for a folder that is not there, or a Python environment
        while folder:
            if not os.path.lexists(f"{workspace}/{folder}") or is_venv(f"{workspace}/{folder}"):
                name = folder
            folder = os.path.dirname(folder)
        if name not in out:
            out.append(name)
    return out


def changed_says(names):
    """The line before the worker, and the note on a check that asks git."""
    leave = "".join(f" ':!{name}'" for name in names[:3]) + (" ..." if len(names) > 3 else "")
    return (f"git calls {', '.join(_first_of(names))} changed in the workspace before the worker starts: a link with a full path, or one that "
            "leads out of the project, cannot stay as it is in a copy, a Python environment gets the paths of the workspace, and reports of ajx and what leads "
            "a tool to your own folder are left out. A check that asks git what changed sees that too. Commit a relative link to a place in "
            f"the project instead, take the rest out of git (`git rm -r --cached`), or leave it out of the check (`git diff --exit-code -- .{leave}`)")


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
