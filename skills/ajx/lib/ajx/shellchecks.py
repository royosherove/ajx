"""What a [[verify]], [[setup]], [[preflight]] or [[teardown]] command cannot tell: a failure that the shell passes
over, and a program that is not there. The Go CLI has the same (internal/spec/shellchecks.go).

shortcut: this reads the everyday shapes, not the whole shell grammar. What it does not understand (`case`, `$?`, a
quoted text with a command inside) gets no warning. Use a real parser when those must be judged too."""

import os
import re
import shutil

from . import erroroutput

# Their failure says nothing about the work: they show, wait, set or tidy up.
_SAYS_NOTHING = frozenset((
    "echo printf cd pwd export set unset local readonly declare typeset trap ulimit umask shift : true sleep wait kill pkill rm rmdir "
    "cat ls head tail tee date env exit return break continue find du df ps stat . source exec read less wc clear").split())
# In a check these only prepare: when one fails, what follows it fails too.
_PREPARES = frozenset("mkdir touch mv cp ln chmod chown sed awk sort tar unzip gunzip".split())
_INSTALLERS = frozenset((
    "npm pnpm yarn bun pip pip3 uv poetry pipx gem bundle brew apt apt-get apk dnf yum composer go cargo docker podman docker-compose git "
    "python python3 corepack playwright").split())
_INSTALLS = frozenset((
    "install ci i add sync restore update venv fetch mod get up down rm stop kill logs pull ps init create start clone checkout "
    "commit config log show enable switch stash branch").split())
_GIT_SAYS = re.compile(r"(?:^| )(?:--exit-code|--quiet|-q|--error-unmatch|--check|grep|merge-base|show-ref|cat-file)(?: |$)")
_SILENT_TESTS = ("test", "[", "[[", "cmp", "diff", "grep")  # they answer with their exit code alone
_PASSES_ON = ("tee", "cat", "head", "tail", "sort", "sed", "awk", "tr", "cut", "uniq", "wc", "less", "nl", "column")
_BUILTINS = _SAYS_NOTHING - frozenset("sleep kill pkill rm rmdir cat ls head tail tee date env find du df ps stat less wc clear".split()) | frozenset(
    "test [ [[ command type hash alias eval jobs fg bg getopts false times builtin let popd pushd shopt then else fi do done esac time "
    "for case select function in ! if elif while until".split())

_HERE_DOC = re.compile(r"""(?:^|[^<])<<-?[ \t]*['"\\]?([A-Za-z_][A-Za-z0-9_]*)""")
_FUNCTION = re.compile(r"(?:^|[;\n])[ \t]*(?:function[ \t]+)?([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\([ \t]*\)[ \t\n]*\{[^}]*\}")
_UNREADABLE = re.compile(r"\$\?|PIPESTATUS|;;|[A-Za-z0-9_-][ \t]*\([ \t]*\)[ \t\n]*[{(]|\btrap\b[^\n]*\bERR\b", re.A)
_INNER_SHELL = re.compile(r"""(\b(?:ba|da|z)?sh((?:[ \t]+(?:-[A-Za-z]+|pipefail|errexit))*)[ \t]+-([A-Za-z]*)c[ \t]+['"])""", re.A)
_ERREXIT = re.compile(r"(?:^| )-[a-z]*e|(?:^| )-[a-z]*o errexit")
_NO_ERREXIT = re.compile(r"(?:^| )\+[a-z]*e")
_NAME = re.compile(r"[A-Za-z][A-Za-z0-9.+-]*(?:_[A-Za-z0-9.+_-]+)?")


class _Group:
    """What stands in brackets, between `if` and `fi`, or between `do` and `done`."""

    def __init__(self, loop=False, negated=False):
        self.loop, self.negated, self.lists, self.condition, self.op = loop, negated, [[]], False, ";"


class _Unreadable(Exception):
    pass


def _without_texts(cmd):
    """The command without here-documents and functions, and the names of those functions."""
    lines, ends = [], []
    for line in cmd.replace("\\\n", " ").split("\n"):
        if ends:
            if line.strip("\t") == ends[0]:
                ends.pop(0)
            continue
        lines.append(line)
        ends = _HERE_DOC.findall(line)
    text = "\n".join(lines)
    return _FUNCTION.sub("\n:", text), _FUNCTION.findall(text)


def _statements(cmd):
    """The command as statements: each [chain, in the background], a chain is [operator, pipeline], a pipeline holds
    commands and groups."""
    top = _Group()
    stack = [top]

    def attach(node):
        frame = stack[-1]
        if frame.condition:
            return
        statements = frame.lists[-1]
        if frame.op == "|" and statements:
            statements[-1][0][-1][1].append(node)
        elif frame.op in ("&&", "||") and statements:
            statements[-1][0].append([frame.op, [node]])
        else:
            statements.append([[["", [node]]], False])
        frame.op = ";"

    def close(kind):
        if len(stack) < 2 or getattr(stack[-1], "kind", "") != kind:
            raise _Unreadable
        stack.pop()

    def begin(kind, loop, negated=False):
        group = _Group(loop, negated)
        group.kind = kind
        attach(group)
        stack.append(group)
        return group

    opened = False
    for part in erroroutput.command_parts(cmd):
        if part.captured:
            continue
        if part.before in ("(", "{"):
            begin("(", False, opened)
        elif part.before == ")":
            close("(")
            continue
        elif part.before in ("|", "&&", "||"):
            stack[-1].op = part.before
        elif part.before or stack[-1].op == ";":  # "" is a new line
            if part.before == "&" and stack[-1].lists[-1]:
                stack[-1].lists[-1][-1][1] = True
            stack[-1].op = ";"
        words, opened, ends = part.text.split(), False, False
        while words and not ends:
            word = words[0]
            if word in ("if", "while", "until"):
                begin("if" if word == "if" else "do", word != "if").condition = True
            elif word in ("for", "select"):
                begin("do", True).condition = True
                ends = True
            elif word in ("then", "do", "else", "elif"):
                stack[-1].condition, stack[-1].op = word == "elif", ";"
                stack[-1].lists.append([])
            elif word in ("fi", "done"):
                close("if" if word == "fi" else "do")
                ends = True
            elif word == "!":
                opened = True
            elif word != "time":
                break
            words.pop(0)
        if words and not ends:
            attach(part)
    if len(stack) > 1:
        raise _Unreadable
    return top.lists[0]


def _says_nothing(node, key):
    words = node.words
    if not words or words[0] in _SAYS_NOTHING:
        return True
    if words[0] == "git" and not _GIT_SAYS.search(" ".join(words)):
        return True
    return key == "verify" and (words[0] in _PREPARES or words[0] in _INSTALLERS and (len(words) == 1 or bool(_INSTALLS & set(words[1:4]))))


def _find(statements, own, stops, pipes, key, asked):
    """(command, why) of the first failure that nobody sees, or None. own: why the last result is lost ("" when it
    counts). stops: `set -e` holds. pipes: `pipefail` does. asked: the check looks at the output too."""
    def tells(node):
        return not isinstance(node, _Group) and not _says_nothing(node, key) and (not asked or node.words[0] in _SILENT_TESTS)

    for i, (chain, background) in enumerate(statements):
        first = chain[0][1][0]
        if not isinstance(first, _Group) and first.words[:1] == ["set"]:
            options = " ".join(first.words[1:])
            stops = (stops or bool(_ERREXIT.search(options))) and not _NO_ERREXIT.search(options)
            pipes = pipes or "pipefail" in options
            continue
        if background:
            continue
        lost = own or ("line" if i < len(statements) - 1 else "")
        start = max((j for j, (operator, _) in enumerate(chain) if operator == "||"), default=0)
        judged, end = chain[start:], chain[-1][1][-1]
        # `[ -f .env ] && . .env`: a condition, not a test
        condition = (len(judged) > 1 and not isinstance(end, _Group) and end.words[:1] not in (["echo"], ["printf"])
                     and _says_nothing(end, key))
        for j, (_, pipeline) in enumerate(chain):
            node, followed = pipeline[-1], j < len(chain) - 1
            why = lost if j >= start and not condition and (not stops or followed or node.negated) else ""
            if why and stops:
                why = "kept"
            if isinstance(node, _Group):
                for inside in node.lists:
                    found = _find(inside, "loop" if node.loop else why, stops and not followed and not node.negated, pipes, key, asked)
                    if found:
                        return found
            elif why and tells(node) and (start == 0 or node.words[0] in _SILENT_TESTS):
                return node, why
            if len(pipeline) > 1 and not pipes and not asked and not isinstance(node, _Group) and node.words[:1] and node.words[0] in _PASSES_ON:
                for before in pipeline[:-1]:
                    if tells(before):
                        return before, "pipe"
    return None


def lost_failure(cmd, key="verify", asked=False):
    """(command, why) of a command whose failure the whole `cmd` passes over, or None. why: "line" (others follow it),
    "loop" (only the last round counts), "pipe" (only the pipe's last program does) or "kept" (`set -e` does not stop there)."""
    text, _ = _without_texts(cmd)
    if _UNREADABLE.search(text):
        return None

    def options(m):
        given = (m[2] or "") + " -" + m[3]
        return m[1] + ("set -e; " if _ERREXIT.search(given) else "") + ("set -o pipefail; " if "pipefail" in given else "")

    try:
        found = _find(_statements(_INNER_SHELL.sub(options, text)), "", False, False, key, asked)
    except _Unreadable:
        return None
    if not found:
        return None
    for line in text.split("\n"):  # as it was typed
        if any(" ".join(p.text.split()) == found[0].text for p in erroroutput.command_parts(line)):
            line = line.strip()
            return (line if len(line) <= 120 else line[:117] + "..."), found[1]
    return found[0].text, found[1]


_WHY = {
    "line": "the shell goes on after it, and only the last command's result counts",
    "loop": "a loop goes on after it, and only the last round's result counts",
    "pipe": "a pipe has the result of its last program only",
    "kept": "`set -e` does not stop at `!` or at what stands before `&&`",
}
_CURE = {
    "line": "Begin with `set -e`, or join the commands with `&&`",
    "loop": "End the command in the loop with `|| exit 1`",
    "pipe": "Leave the pipe out: ajx keeps the output",
    "kept": "End that line with `|| exit 1`",
}


def lost_failure_warnings(spec):
    """A warning for each command of the trial that counts as passed or done although a part of it failed."""
    out = []
    for key in ("setup", "preflight", "verify", "teardown"):
        for i, cmd in enumerate(spec.get(key) or [], 1):
            if cmd.get("type", "shell") != "shell" or not cmd.get("run") or cmd.get("expect_exit"):
                continue
            found = lost_failure(str(cmd["run"]), key, bool(cmd.get("expect_stdout")))
            if not found:
                continue
            command, why = found
            if key == "verify":
                out.append(f"the check {cmd['name']!r} can pass when {command!r} fails: {_WHY[why]}. {_CURE[why]}")
            else:
                cure = "Give each command a [[teardown]] of its own" if key == "teardown" and why in ("line", "kept") else _CURE[why]
                what = "and what it should remove can stay" if key == "teardown" else "and the worker starts all the same"
                out.append(f"[[{key}]] {i} counts as done when {command!r} fails, {what}: {_WHY[why]}. {cure}")
    return out


def programs(cmd):
    """The programs that `cmd` starts by name. Empty when it finds them in a place of its own."""
    text, functions = _without_texts(cmd)
    if re.search(r"\bPATH=|(?:^|[;&|\n(])[ \t]*(?:\.|source)[ \t]|\balias\b|;;", text, re.A):
        return []
    out = []
    for part in erroroutput.command_parts(text):
        words = part.text.split()
        if part.before == ")" or part.after == "||" or words[:1] in (["if"], ["elif"], ["while"], ["until"], ["for"], ["select"]):
            continue
        while words and (words[0] in ("!", "then", "else", "do", "time") or re.match(r"[A-Za-z_][A-Za-z0-9_]*=", words[0])):
            words.pop(0)
        names = words[:1]
        if names and names[0] in ("timeout", "nohup", "env") and part.words and part.words[0] in words:
            names.append(part.words[0])
        for name in names:
            if (name not in out and name not in _BUILTINS and name not in functions and _NAME.fullmatch(name)
                    and not re.search(r"\b(?:command[ \t]+-[vV]|which|type|hash)[ \t]+" + re.escape(name) + r"(?:[^\w.+-]|$)", text, re.A)):
                out.append(name)
    return out


def on_path(name, path):
    """The program is in a folder of `path`; also True when a folder there cannot be looked at now."""
    for folder in path.split(os.pathsep):
        if not os.path.isabs(folder):
            return True
    return bool(shutil.which(name, path=path))


_SETS_UP = re.compile(r"\b(?:install|ci|sync|add|setup|bootstrap|provision)\b", re.A)


def missing_program_warnings(spec, paths):
    """The programs of the checks on this machine that are not here now. paths: the PATH of each planned cell's checks."""
    setup = "\n".join(str(c.get("run") or "") for c in spec["setup"])
    if _SETS_UP.search(setup):
        return []  # it may bring them
    out = []
    for check in spec["verify"]:
        if check["type"] != "shell" or check.get("location") == "environment" or check.get("expect_exit") in (126, 127):
            continue
        for name in programs(check["run"]):
            if name not in setup and not all(on_path(name, path) for path in paths):
                out.append(f"the check {check['name']!r} starts {name}, and that program is not on this machine's PATH now. Unless the worker "
                           "is asked to install it there, the check fails without a look at the work: install it, or name its full path")
    return out


_NOT_FOUND = re.compile(
    r"(?:(?:/\S*/)?(?:ba|da|a|z)?sh: (?:line )?(?:[0-9]+: )?.+: (?:command )?not found|\S*python[0-9.]*: No module named \S+)", re.A)


def program_missing(check, res):
    """What to say beside a check's verdict when a program that it needs was not there, else ""."""
    code = res.get("exit_code")
    if check["type"] != "shell" or res.get("timed_out") or code is None:
        return ""
    lines = [line.strip() for line in str(res.get("stderr") or "").split("\n") if line.strip()]
    if erroroutput.error_output(check["run"], bool(check.get("expect_exit")))[0]:
        lines += [line.strip() for line in str(res.get("stdout") or "").split("\n") if line.strip()]
    said = next((line for line in lines if _NOT_FOUND.fullmatch(line)), "")
    could_not = code in (126, 127) and not res.get("passed")
    if not said and not could_not:
        return ""
    said = said or (lines[-1] if lines else "")
    what = "was there but could not be started" if code == 126 and could_not else "was not found"
    return (f"a program that this check needs {what} (exit {code}" + (f"; {said[:200]}" if said else "") + "), so the verdict may say "
            "nothing about the work. If the worker was not asked to install it, install it and make a new attempt")
