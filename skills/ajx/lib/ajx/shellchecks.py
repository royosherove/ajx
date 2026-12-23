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
    "cat ls head tail tee date env exit return false break continue find du df ps stat . source exec read less wc clear disown jobs").split())
# In a check these only prepare: when one fails, what follows it fails too.
_PREPARES = frozenset("mkdir touch mv cp ln chmod chown sed awk sort tar unzip gunzip".split())
_INSTALLERS = frozenset((
    "npm pnpm yarn bun pip pip3 uv poetry pipx gem bundle brew apt apt-get apk dnf yum composer go cargo docker podman docker-compose git "
    "python python3 corepack playwright").split())
_INSTALLS = frozenset((
    "install ci i add sync restore update venv fetch mod get up down rm stop kill logs pull ps init create start clone checkout "
    "commit config log show enable switch stash branch").split())
_GIT_SAYS = re.compile(r"(?:^| )(?:--exit-code|diff .*(?:--quiet|-q)|--error-unmatch|--check|grep|merge-base|show-ref|cat-file)(?: |$)")
_SILENT_TESTS = ("test", "[", "[[", "cmp", "diff", "grep")  # they answer with their exit code alone
_PASSES_ON = ("tee", "cat", "head", "tail", "sort", "sed", "awk", "tr", "cut", "uniq", "wc", "less", "nl", "column")
_BUILTINS = _SAYS_NOTHING - frozenset("sleep kill pkill rm rmdir cat ls head tail tee date env find du df ps stat less wc clear".split()) | frozenset(
    "test [ [[ command type hash alias eval jobs fg bg getopts false times builtin let popd pushd shopt then else fi do done esac time "
    "for case select function in ! if elif while until mapfile readarray dirs enable caller compgen complete history bind coproc".split())
_LEAVES = ("exit", "return", "false", "break", "continue")
_ENDS_WELL = ("echo", "printf", "true", ":")

_HERE_DOC = re.compile(r"""(?:^|[^<])<<-?[ \t]*['"\\]?([A-Za-z_][A-Za-z0-9_]*)""")
_FUNCTION = re.compile(r"(?:^|[;\n])[ \t]*(?:function[ \t]+([A-Za-z_][A-Za-z0-9_-]*)[ \t]*(?:\([ \t]*\))?|([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\([ \t]*\))[ \t\n]*\{(?:\$\{[^}]*\}|[^}])*\}")
_COMMENT_LINE = re.compile(r"[ \t]*#")
_BRACE_LINE = re.compile(r"([{}])[ \t]*\n")  # the operator takes one space with it, and must leave the new line
_UNREADABLE = re.compile(r"=~|=\(|\(\(|\[\[[^\]]*\(|\beval\b|[<>]\(|;;|[A-Za-z0-9_-][ \t]*\([ \t]*\)[ \t\n]*[{(]|\btrap\b[^\n]*\bERR\b", re.A)
_LONGEST = 20_000  # characters of a command that are read at all
_ASKS_FOR = re.compile(r"\b(?:command[ \t]+-[vV]|which|type|hash)[ \t]+([A-Za-z0-9_.+-]+)", re.A)
_NO_PROGRAM = re.compile(r"'[^']*'(?:\\''[^']*')+|\$\(\([^()]*\)\)")  # it's in quotes, and sums
_LISTS = re.compile(r"=\(|\(\(|\[\[[^\]]*\(")  # arrays, sums, patterns
_ASKS_RESULT = re.compile(r"\$\?|PIPESTATUS")
_INNER_SHELL = re.compile(r"""(\b(?:ba|da|z)?sh((?:[ \t]+(?:-[A-Za-z]+|pipefail|errexit))*)[ \t]+-([A-Za-z]*)c[ \t]+['"])""", re.A)
# a script in quotes, another quoted text, or a comment
_QUOTED = re.compile(r"""(\b(?:(?:ba|da|z)?sh\s+(?:-\S+\s+(?:pipefail\s+)?)*?-[a-z]*c|eval)\s+(?:'[^']*'|"(?:[^"\\]|\\.)*"))|"""
                     r"""'[^']*'(?:\\''[^']*')*|"(?:[^"$`\\]|\\.|\$\((?:[^()"]|"[^"]*"|\([^()]*\))*\)|\$[^("`]|`[^`"]*`)*"|\$\{[^}]*\}|\$\(\([^()]*\)\)|(?:^|\s)#[^\n]*""", re.A | re.M)
_ERREXIT = re.compile(r"(?:^| )-[A-Za-z]*e|(?:^| )-[A-Za-z]*o errexit")
_NO_ERREXIT = re.compile(r"(?:^| )\+[A-Za-z]*e")
_NAME = re.compile(r"[A-Za-z][A-Za-z0-9.+-]*(?:_[A-Za-z0-9.+_-]+)?")


class _Group:
    """What stands in brackets, between `if` and `fi`, or between `do` and `done`."""

    def __init__(self, kind="", loop=False, negated=False):
        self.kind, self.loop, self.negated, self.lists, self.condition, self.op = kind, loop, negated, [[]], False, ";"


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
        if _COMMENT_LINE.match(line):
            continue
        lines.append(line)
        ends = _HERE_DOC.findall(line)
    text = _BRACE_LINE.sub(r"\1 \n", "\n".join(lines)).replace("\n{", "\n {").replace("\n}", "\n }")
    return _FUNCTION.sub("\n:", text), [a or b for a, b in _FUNCTION.findall(text)]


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
        if len(stack) < 2 or stack[-1].kind not in kind:
            raise _Unreadable
        stack.pop()

    def begin(kind, loop, negated=False):
        group = _Group(kind, loop, negated)
        attach(group)
        stack.append(group)
        return group

    opened = False
    for part in erroroutput.command_parts(cmd):
        if part.captured:
            continue
        if part.before in ("(", "{"):
            begin(part.before, False, opened)
        elif part.before == ")":
            close(("(", "{"))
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
                close(("if",) if word == "fi" else ("do",))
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
    if key == "verify" and words[0] == "git" and not _GIT_SAYS.search(" ".join(words)):
        return True
    return key == "verify" and (words[0] in _PREPARES or words[0] in _INSTALLERS and (len(words) == 1 or bool(_INSTALLS & set(words[1:4]))))


def _commands(node):
    """The commands in a command or a group."""
    if not isinstance(node, _Group):
        return [node]
    return [c for inside in node.lists for chain, _ in inside for _, pipeline in chain for each in pipeline for c in _commands(each)]


class _Finder:
    """Looks for the first failure that nobody sees. key: the section of the trial. asked: the check looks at the
    output too. functions: the script's own."""

    def __init__(self, key, asked, functions):
        self.key, self.asked, self.functions = key, asked, functions

    def tells(self, node):
        """The failure of this command says something."""
        return (not isinstance(node, _Group) and not _says_nothing(node, self.key) and node.words[0] not in self.functions
                and (not self.asked or node.words[0] in _SILENT_TESTS))

    def condition(self, judged):
        """`[ -f .env ] && . .env`, `grep -q TODO x && { echo no; exit 1; }`: a question, not a test."""
        if len(judged) < 2:
            return False
        head, end = judged[0][1][-1], judged[-1][1][-1]
        if isinstance(end, _Group):
            return any(c.words[:1] and c.words[0] in _LEAVES for c in _commands(end))
        if not end.words or end.words[0] in _LEAVES or end.words[0] in self.functions:
            return True
        return (_says_nothing(end, self.key) and end.words[0] not in _ENDS_WELL
                and not isinstance(head, _Group) and head.words[:1] and head.words[0] in _SILENT_TESTS)

    def find(self, statements, own, stops, pipes, inner):
        """(command, why, the chain it stands in) or None. own: why the last result is lost ("" when it counts). stops: `set -e`
        holds. pipes: `pipefail` does. inner: in brackets or a pipe, where `exit` leaves only these."""
        for i, (chain, background) in enumerate(statements):
            first = chain[0][1][0]
            if not isinstance(first, _Group) and first.words[:1] == ["set"]:
                options = " ".join(first.words[1:])
                stops = (stops or bool(_ERREXIT.search(options))) and not _NO_ERREXIT.search(options)
                pipes = (pipes or "pipefail" in options) and "+o pipefail" not in options
                continue
            if background:
                continue
            lost = own or ("line" if i < len(statements) - 1 else "")
            start = max((j for j, (operator, _) in enumerate(chain) if operator == "||"), default=0)
            condition = self.condition(chain[start:])
            for j, (_, pipeline) in enumerate(chain):
                node, followed = pipeline[-1], j < len(chain) - 1
                why = lost if j >= start and not condition and (not stops or followed or node.negated) else ""
                if why and stops:
                    why = "kept"
                if isinstance(node, _Group):
                    if condition and not followed:
                        continue
                    if (why and not stops and start and j == start and node.kind == "(" and any(c.words[:1] == ["exit"] for c in _commands(node))
                            and any(self.tells(p[-1]) for _, p in chain[:start])):
                        return chain[0][1][-1], "inner", chain
                    own_shell = node.kind == "(" or len(pipeline) > 1
                    for inside in node.lists:
                        found = self.find(inside, "loop" if node.loop else why, stops and not followed and not node.negated, pipes,
                                          (inner or own_shell) and bool(why))
                        if found:
                            return found
                elif why and self.tells(node) and (start == 0 or node.words[0] in _SILENT_TESTS):
                    return node, why, chain
                elif inner and start and j == start and node.words[:1] == ["exit"] and any(self.tells(c) for _, p in chain[:start] for c in p[-1:]):
                    return chain[0][1][-1], "inner", chain
                if len(pipeline) > 1 and not pipes and not self.asked and not isinstance(node, _Group) and node.words[:1] and node.words[0] in _PASSES_ON:
                    for before in (c for each in pipeline[:-1] for c in _commands(each)):
                        if self.tells(before):
                            return before, "pipe", chain
        return None

    def always_passes(self, statements):
        """The one command that tests something, when `|| echo ...` behind it always ends well; else None."""
        telling = [i for i, (chain, _) in enumerate(statements) for _, p in chain for c in _commands(p[-1]) if self.tells(c)]
        chain = statements[-1][0] if statements else []
        if (not telling or set(telling) != {len(statements) - 1} or len(chain) < 2 or chain[-1][0] != "||"
                or isinstance(chain[-1][1][-1], _Group) or chain[-1][1][-1].words[:1] == [] or chain[-1][1][-1].words[0] not in _ENDS_WELL):
            return None
        return next((c for _, p in chain for c in _commands(p[-1]) if self.tells(c)), None)


def lost_failure(cmd, key="verify", asked=False):
    """(command, why) of a command whose failure the whole `cmd` passes over, or None. why: "line" (others follow it),
    "loop" (only the last round counts), "pipe" (only the pipe's last program does), "kept" (`set -e` does not stop
    there), "inner" (`exit` leaves only the brackets or the pipe) or "answer" (`|| echo` always ends well)."""
    if len(cmd) > _LONGEST:
        return None
    text, functions = _without_texts(cmd)
    texts = []
    if _ASKS_RESULT.search(text):
        return None

    def keep(m):  # a quoted text can hold anything; a script for another shell is read, a comment is not
        if m[0].lstrip().startswith("#"):
            return m[0][:m[0].index("#")]
        if m[1]:
            return m[0]
        texts.append(m[0])
        return f"_q{len(texts) - 1}q_"

    text = _QUOTED.sub(keep, text)
    if _UNREADABLE.search(text):
        return None

    def options(m):
        given = (m[2] or "") + " -" + m[3]
        return m[1] + ("set -e; " if _ERREXIT.search(given) else "set +e; ") + ("set -o pipefail; " if "pipefail" in given else "set +o pipefail; ")

    finder = _Finder(key, asked, functions)
    try:
        statements = _statements(_INNER_SHELL.sub(options, text))
        found = finder.find(statements, "", False, False, False)
    except (_Unreadable, RecursionError):
        return None
    if not found:
        node = finder.always_passes(statements) if key == "verify" and not asked else None
        if not node:
            return None
        found = node, "answer", statements[-1][0]
    _, why, chain = found
    shown = " ".join(filter(None, (word for operator, pipeline in chain for word in (operator, " | ".join(map(_typed, pipeline))))))
    return _shown(_KEPT.sub(lambda m: texts[int(m[1])] if int(m[1]) < len(texts) else m[0], shown)), why


def _typed(node):
    """The command as it was typed, without its redirects; a group in short."""
    if isinstance(node, _Group):
        return {"(": "( ... )", "{": "{ ... }", "if": "if ... fi"}.get(node.kind, "the loop")
    return _KEYWORD.sub("", node.text)


_KEPT = re.compile(r"_q([0-9]+)q_", re.A)
_KEYWORD = re.compile(r"^(?:(?:then|do|else) )+")
_PASSWORD = re.compile(r"""://[^/\s'"]+@""", re.A)


def _shown(line):
    line = _PASSWORD.sub("://***@", line)
    return line if len(line) <= 120 else line[:117] + "..."


_WHY = {
    "line": "the shell goes on after it, and only the last command's result counts",
    "loop": "a loop goes on after it, and only the last round's result counts",
    "pipe": "a pipe has the result of its last program only",
    "kept": "`set -e` does not stop at `!` or at what stands before `&&`",
    "inner": "`exit` leaves only the brackets or the pipe that it stands in, and the shell goes on after them",
    "answer": "what stands behind `||` always ends well",
}
_CURE = {
    "line": "If its failure should count, put `|| exit 1` behind it",
    "loop": "If its failure should count, put `|| exit 1` behind it, in the loop",
    "pipe": "If its failure should count, write its output to a file first (`... > out.log || exit 1`), and read that file after it",
    "kept": "If its failure should count, put `|| exit 1` behind it",
    "inner": "Put `|| exit 1` behind the brackets or the pipe too",
    "answer": "Leave that out, or end it with `exit 1`: `|| { echo ...; exit 1; }`",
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
    if len(cmd) > _LONGEST:
        return []
    text, functions = _without_texts(cmd)
    asked = set(_ASKS_FOR.findall(text))
    if re.search(r"\bPATH=|(?:^|[;&|\n(])[ \t]*(?:\.|source)[ \t]|\balias\b|;;", text, re.A):
        return []
    text = _NO_PROGRAM.sub("_", text)
    if _LISTS.search(text):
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
                    and name not in asked):
                out.append(name)
    return out


def on_path(name, path):
    """The program is in a folder of `path`; also True when a folder there cannot be looked at now."""
    for folder in path.split(os.pathsep):
        if not os.path.isabs(folder):
            return True
    return bool(shutil.which(name, path=path))


_SETS_UP = re.compile(r"\b(?:install|i|ci|sync|add|setup|bootstrap|provision|deps|bundle|enable|use|make|curl|wget|docker)\b|\.sh\b", re.A)


def missing_program_warnings(spec, paths):
    """The programs of the checks on this machine that are not here now. paths: the PATH of each planned cell's checks."""
    setup = "\n".join(str(c.get("run") or "") for key in ("setup", "preflight") for c in spec.get(key) or [])
    if _SETS_UP.search(setup):
        return []  # it may bring them
    out = []
    for check in spec["verify"]:
        if check["type"] != "shell" or check.get("location") == "environment" or check.get("expect_exit") in (126, 127):
            continue
        for name in programs(check["run"]):
            if name not in setup and not all(on_path(name, path) for path in paths):
                out.append(f"the check {check['name']!r} starts {name}, and that program is not on this machine's PATH now. Unless the worker "
                           "is asked to install it there, that part of the check cannot run: install it, or name its full path")
    return out


# where: what the message begins with, name: what was not there, words: the shell's reason
_NOT_THERE = re.compile(
    r"(?:(?P<where>[^\s:]+): (?P<line>(?:line )?[0-9]+: )?(?P<name>[^:]+): (?:command )?"
    r"(?P<words>not found|No such file or directory|Permission denied|cannot execute.*|Exec format error|Is a directory)"
    r"|\S*python[0-9.]*: No module named (?P<module>\S+))", re.A)
_OUR_SHELLS = ("/bin/sh", "sh", "bash", "/bin/bash", "dash", "zsh")


def _answered(run, name):
    """What stands behind `||` answered for the program, as in `rg x || grep x`."""
    parts = erroroutput.command_parts(run)
    for i, part in enumerate(parts):
        if name in part.text.split():
            while parts[i].after == "|" and i + 1 < len(parts):
                i += 1
            if parts[i].after == "||" and i + 1 < len(parts) and parts[i + 1].words[:1] and parts[i + 1].words[0] not in _LEAVES:
                return True
    return False


def program_missing(check, res):
    """What to say beside a check's verdict when a program that it needs was not there, else ""."""
    code = res.get("exit_code")
    if check["type"] != "shell" or res.get("timed_out") or code is None:
        return ""
    run, passed, could_not = str(check["run"]), bool(res.get("passed")), code in (126, 127)
    if passed and could_not:
        return ""  # that is what it asks for
    text = str(res.get("stderr") or "")
    if erroroutput.error_output(run, bool(check.get("expect_exit")))[0]:
        text += "\n" + str(res.get("stdout") or "")
    said = name = ""
    for line in text.split("\n"):
        line = line.strip()
        m = _NOT_THERE.fullmatch(line)
        if not m:
            continue
        name = m["name"] or m["module"]
        # only the check's own shell or script, and what the check itself names: a product can print such lines too
        ours = m["module"] or m["words"] == "not found" and (m["where"] in _OUR_SHELLS and name in run or m["where"] not in _OUR_SHELLS and m["line"] and m["where"] in run)
        if could_not or ours:
            said = line if name in run else line.replace(name, "...", 1)  # not in the trial's words: it can be a secret's value
            break
    if not said and not could_not or passed and _answered(run, name):
        return ""
    made = "/" in name if said else False
    said = _PASSWORD.sub("://***@", said)[:200] or f"exit {code}"
    what = "was there but could not be started" if code == 126 else "was not found"
    if passed:
        return f"a program it needs {what} ({said}). The check passed without it, and may not have judged the work: put it there and make a new attempt"
    return (f"a program it needs {what} ({said}). If the worker was to {'make' if made else 'install'} it, that is its failure. "
            "If not, the check may not have judged the work: put it there and make a new attempt")
