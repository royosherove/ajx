"""Where a check's shell command sends its error output. The Go CLI has the same (internal/spec/erroroutput.go).

shortcut: this reads the everyday shapes, not the whole shell grammar. What it does not understand is
neither merged nor hidden. Use a real parser when here-documents, functions or eval must be judged too."""

import re

# Programs that sign in to an account: their hidden errors always matter.
SIGNS_IN = frozenset((
    "aws gcloud gsutil bq az gh glab kubectl helm terraform tofu pulumi cdk sam vercel netlify firebase heroku fly flyctl "
    "wrangler doctl supabase railway").split())
# Everyday local programs, and those that print no words ajx could know.
SIGNS_NOWHERE_IN = frozenset((
    "test [ [[ command type which hash grep egrep fgrep rg ls cat head tail wc stat find diff cmp cd pwd echo printf true false : "
    "rm mkdir touch mv cp ln chmod sort uniq cut tr sed awk jq tee kill pkill pgrep ps sleep wait read date basename dirname "
    "readlink realpath file sha256sum shasum md5sum exit return export set unset local source . lsof curl wget nc sqlite3 docker podman fi done esac "
    "for case").split())
_NEGATES = ("!", "if", "elif", "while", "until")  # its failure does not fail the check
_PREFIX = (*_NEGATES, "then", "else", "do", "time")
_LAUNCHERS = ("env", "sudo", "nohup", "timeout", "command", "xargs", "npx", "pnpx", "bunx", "uvx")
_CLOSES = ("fi", "done", "esac")
_SHOWS = ("tee", "cat", "head", "tail", "sort", "uniq", "sed", "awk")

_QUOTED_SCRIPT = re.compile(r"""\b(?:(?:ba|da|z)?sh\s+(?:-\S+\s+(?:pipefail\s+)?)*?-[a-z]*c|eval)\s+(?:'([^']*)'|"((?:[^"\\]|\\.)*)")""", re.A)
_ESCAPED = re.compile(r'\\(["$\\`])')
_INTERPRETER = re.compile(r"python[0-9.]*|node|ruby|perl|php")
_QUOTED_TEXT = re.compile(r"""'[^']*'|"(?:[^"$`\\]|\\.|\$[^("`])*\"""", re.A)
_VARIABLE = re.compile(r"\$\{[^}]*\}")
_COMMENT = re.compile(r"(^|\s)#.*$", re.A | re.M)
_INPUT = re.compile(r"<<?<?\s*[^\s;|&()<>]+", re.A)
_BOTH = re.compile(r"(?:&>>?\s*|>&\s*)([^\s;|&()<>0-9-][^\s;|&()<>]*)", re.A)
_FD = re.compile(r"([0-9]?)>&\s*([0-9-])", re.A)
_FILE = re.compile(r"([0-9]?)>[>|]?\s*([^\s;|&()<>]+)", re.A)
_OPERATOR = re.compile(r"\$\(|&&|\|\||[;|&()\n`]|(?:^|\s)[{}](?:\s|\Z)", re.A)
_ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
_LAUNCHER_ARG = re.compile(r"(-.*|[0-9.]+[smhd]?)")
_EMPTY_TEST = re.compile(r"-z\s|!=", re.A)


class _Part:
    """One command of the line, with the operators around it."""

    def __init__(self, text, before, after, captured, first):
        self.first = first  # for a group: the first part inside its bracket
        self.before, self.after, self.captured, self.negated = before, after, captured, False
        words, self.redirects = [], []
        for word in text.split():
            if word[0] != "\x01":
                words.append(word)
                continue
            source, is_file, target = word[1:].partition(":")
            if not is_file:
                source, _, target = word[1:].partition("=")
            source = source or "1"
            if not is_file:
                self.redirects.append(f"{source}={target}")
            elif target in ("/dev/stderr", "/dev/stdout"):
                self.redirects.append(source + ("=2" if target == "/dev/stderr" else "=1"))
            elif target != "/dev/tty":
                self.redirects.append(source + ":")
        self.text, launched = " ".join(words), False
        while words:
            word = words[0]
            launches = word in _LAUNCHERS and not (word == "command" and len(words) > 1 and words[1].lower() == "-v")
            if not (launches or word in _PREFIX or _ASSIGNMENT.match(word) or launched and _LAUNCHER_ARG.fullmatch(word)):
                break
            if launched and not launches and word == "-u" and len(words) > 1:  # a user or a variable
                words.pop(0)
            launched = launched or launches
            words.pop(0)
            self.negated = self.negated or word in _NEGATES
        if len(words) > 2 and (words[0] in ("npm", "pnpm", "yarn", "bun") and words[1] in ("dlx", "exec", "x")
                               or words[0] in ("uv", "poetry", "pipx") and words[1] == "run"):
            del words[:2]
            while len(words) > 1 and words[0].startswith("-"):
                words.pop(0)
        if words and words[0].partition("@")[0]:  # vercel@latest
            words[0] = words[0].partition("@")[0]
        if words and words[0].startswith("/"):  # the program, wherever it is installed
            words[0] = words[0].rpartition("/")[2]
        self.words = words
        # only what follows a closing bracket, `fi`, `done` or `esac`
        self.group = (before == ")" and not words) or (len(words) == 1 and words[0] in _CLOSES)


def command_parts(cmd):
    s = _QUOTED_SCRIPT.sub(lambda m: "( " + (m[1] or "") + _ESCAPED.sub(r"\1", m[2] or "") + " )", cmd.replace("\\\n", " "))
    s = _QUOTED_TEXT.sub("_", s).replace('"', " ")  # what is left in quotes has a command inside
    s = _INPUT.sub(" ", _COMMENT.sub(" ", _VARIABLE.sub("_", s))).replace("|&", " 2>&1 |")
    s = _FD.sub(" \x01\\1=\\2 ", s)
    s = _BOTH.sub(" \x01b:\\1 ", s)
    s = _FILE.sub(" \x01\\1:\\2 ", s)
    # brackets: is their output captured, and the part each one began with
    parts, brackets, before, resumes, at, closed = [], [], "", False, 0, 0
    for start, end in [*(m.span() for m in _OPERATOR.finditer(s)), (len(s), len(s))]:
        operator = s[start:end].strip()
        if not resumes:  # what follows $( ) belongs to the command around it
            parts.append(_Part(s[at:start], before, operator, any(c for c, _ in brackets), closed if before == ")" else 0))
        resumes, at, before = False, end, operator
        if operator == "$(":
            brackets.append((True, len(parts)))
        elif operator in ("(", "{"):
            brackets.append((False, len(parts)))
        elif operator == "`":
            if brackets and brackets[-1][0]:
                resumes, _ = brackets.pop()
            else:
                brackets.append((True, len(parts)))
        elif operator in (")", "}"):
            before = ")"
            resumes, closed = brackets.pop() if brackets else (False, closed)
    return parts


def signs_in(cmd):
    """The command runs a program that signs in to an account."""
    return any(p.words and p.words[0] in SIGNS_IN and not _stays_local(p.words) for p in command_parts(cmd))


def _pipe_shows(rest):
    """What goes into this pipe comes out of the check."""
    for part in rest:
        if not part.words or part.words[0] not in _SHOWS or {"1:", "b:"} & set(part.redirects):
            return False
        if part.after != "|":
            return True
    return False


def _stays_local(words):
    """This call of a program that can sign in, or run anything, does not."""
    second = ""
    for i, second in enumerate(words[1:]):
        option = words[i]
        if (i and not second.startswith("-") and option.startswith("-") and "=" not in option
                and (words[0] != "git" or option in ("-C", "-c"))):
            continue  # its value, or that of a flag that takes none: then a warning too many
        if second in ("--version", "--help", "-h") or not second.startswith("-"):
            break
    if words[0] in SIGNS_NOWHERE_IN:
        return True
    if words[0] in SIGNS_IN:
        return second in ("--version", "--help", "-h", "version", "help", "fmt", "validate", "lint", "template", "completion",
                          "synth", "build", "local", "bicep") or "-backend=false" in words
    if words[0] == "git":
        return second not in ("ls-remote", "fetch", "pull", "push", "clone")
    return bool(_INTERPRETER.fullmatch(words[0])) and len(words) > 1 and words[1].startswith("-")  # a one-line test


def _decides(parts, i, start, failure_wanted):
    """A failed sign-in in this command can decide the check unseen."""
    part = parts[i]
    if not part.words or _stays_local(part.words):
        return False
    if part.words[0] in SIGNS_IN or failure_wanted or part.negated or parts[start].negated:
        return True
    while parts[i].after == "|" and i + 1 < len(parts):
        i += 1
    return (parts[i].after == "||" and i + 1 < len(parts) and bool(parts[i + 1].words)
            and parts[i + 1].words[0] not in ("exit", "return", "false"))


def error_output(cmd, expects_failure=False):
    """(merged, hidden). merged: some error output comes out as standard output (`2>&1`), so ajx looks for
    credential errors there too. hidden: the command whose error output nobody sees (`2>/dev/null`, a pipe
    into `grep -q`) although a failed sign-in in it would decide the check."""
    parts, merged, hidden, start = command_parts(cmd), False, "", 0
    # an echo or printf whose text comes out: it can be that of a captured command
    shows_text = any(p.words and p.words[0] in ("echo", "printf") and not p.captured and (p.after != "|" or _pipe_shows(parts[i + 1:]))
                     for i, p in enumerate(parts))
    for i, part in enumerate(parts):
        if part.before != "|":
            start = i  # where the pipeline of this part begins
        out, err = "shown", "error"
        if part.captured and not shows_text or part.after == "|" and not _pipe_shows(parts[i + 1:]):
            out = "gone"
        for redirect in part.redirects:
            if redirect == "2=1":
                err = out
            elif redirect == "1=2":
                out = err
            elif redirect == "1:":
                out = "gone"
            elif redirect == "2:":
                err = "gone"
            elif redirect == "b:":
                out = err = "gone"
        merged = merged or (err == "shown" and bool(part.words or part.group))
        if err != "gone" or hidden:
            continue
        # a redirect behind a bracket, `fi` or `done` is that of the commands before it
        # and one of a bare `exec` that of everything after it
        for j in range(part.first, i) if part.group else range(i + 1, len(parts)) if part.words == ["exec"] else (i,):
            wanted = expects_failure or (j == i and part.captured and bool(_EMPTY_TEST.search(cmd)))
            if _decides(parts, j, start if j == i else j, wanted):
                hidden = parts[j].text
                break
    return merged, hidden


def hidden_errors_warning(name, command):
    """The warning for a check whose command hides its errors."""
    return (f"the check {name!r} throws away the error output of {command!r}, so ajx cannot see when it had no valid sign-in, "
            "and the check can pass or fail for that reason alone: let it print its errors (drop 2>/dev/null, &>/dev/null, or "
            "2>&1 before a pipe), or set allow_auth_errors = true when a refused sign-in is what it checks")
