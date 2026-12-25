"""How `[runner] type = "wrapper"` puts the worker's command behind its prefix (Go: internal/builtin/wrapper.go).

Some programs keep their arguments apart (sudo, docker exec): they get the worker's words as they are.
ssh joins its arguments with spaces and hands the line to a shell on the other side: it gets one quoted
line, so nothing in the task text, an argument or a path is read as a command there. sudo -i and sudo -s make a
line of the words again and spoil some: see _packed.
"""
import os
import re
import shlex
import shutil
import stat

from .util import _PLACEHOLDER

SSH = {"ssh", "slogin", "autossh", "rsh", "remsh", "dbclient", "plink"}
JOINS = SSH | {"watch", "eval"}
SHELLS = {"sh", "bash", "rbash", "dash", "zsh", "ksh", "mksh", "yash", "ash", "csh", "tcsh", "fish", "nu", "xonsh", "elvish",
          "pwsh", "su", "runuser", "script"}
# shortcut: only the first program is looked up. A program further on (`sudo ./my-script`) is trusted to
# keep its arguments apart too; read each program's own options when that must be told apart.
APART = {"sudo", "doas", "env", "nice", "ionice", "nohup", "setsid", "stdbuf", "timeout", "gtimeout", "time",
         "docker", "podman", "nerdctl", "kubectl", "oc", "devcontainer", "firejail", "bwrap", "sandbox-exec",
         "chroot", "unshare", "nsenter", "chrt", "taskset", "numactl", "systemd-run", "caffeinate", "arch",
         "strace", "xvfb-run"}
RIGHT = 'prefix = ["ssh", "user@host", "cd {workspace} &&"]'
SCRIPT = 'prefix = ["sh", "-c", "cd {workspace} && exec \\"$@\\"", "sh"]'
POSIX = {"sh", "bash", "rbash", "dash", "zsh", "ksh", "mksh", "yash", "ash"}
USER_SHELLS = {"su", "runuser", "script"}   # these take a user or a file before -c
_OPTIONS = r"(?: [-+]\w*[oO] \w+| [-+]\S*)*"
_COMMAND = r"-(?:\w*(?:c\w*[oO]|[oO]\w*c)\w* \w+|[A-Za-z]*c[A-Za-z]*)"
# what follows the last shell's name: it waits for its command (`-lc`, `-c --`), or reads commands from its input (`-s`)
_AWAITS = re.compile(f"{_OPTIONS} {_COMMAND}{_OPTIONS}", re.A)
_USER_AWAITS = re.compile(f".* {_COMMAND}{_OPTIONS}", re.A)
_READS = re.compile(f"{_OPTIONS} (?:-[A-Za-z]*s[A-Za-z]*|/dev/stdin)(?: .*)?", re.A)
_RCFILE = re.compile(r" --(?:rcfile|init-file) \S+", re.A)
_FLAG_C = re.compile("-[A-Za-z]*c|--command(?:=.*)?")
_SUDO = re.compile(r"(?: -[A-Za-z]*[ugpCDhRrtT] [^-\s]\S*| -\S+)*", re.A)
_SUDO_SHELL = re.compile(" (?:-[A-Za-z]*[is]|--login|--shell)")
CONTAINERS = {"docker", "podman", "nerdctl", "kubectl", "oc", "apptainer", "singularity", "distrobox", "toolbox"}
# a step that starts with one of these runs the program behind its options; a container program does so after exec, run or enter
LAUNCHERS = APART - CONTAINERS | {"exec", "command", "srun"}
# steps that only name a shell: `test -x /bin/bash`, `. init/bash`, `apt-get install zsh`
NAMES_ONLY = {"eval", "source", "test", "if", "for", "which", "type", "hash", "cd", "pushd", "export", "set", "alias", "unset", "mkdir",
              "ls", "echo", "printf", "touch", "rm", "cp", "mv", "ln", "cat", "module", "chsh", "install", "pull", "add", "dpkg", "rpm",
              "pacman", "git", "make", "rsync", "grep"}
_CLUSTER_C = re.compile("-[A-Za-z]*c[A-Za-z]*")
# `eval "$@"`, `eval` at the end, and `cmd="$*"; eval "$cmd"`; not `eval "$(mise activate)"; ...`
_EVAL = re.compile(r"eval(?:[^;&|\n]*\$\{?[@*1-9]|[^;&|\n]*\Z)")
_EVAL_SAVED = re.compile(r"=[\"']?\$\{?[@*](?s:.*)eval[^;&|\n]*\$", re.A)
_TAKES_COMMAND = re.compile("-[A-Za-z]*c|-c[a-z]{1,2}|--run")
_ONLY_OPTIONS = re.compile(_OPTIONS, re.A)
# ssh's own options that take the next item as their value: `-p 22`, `-tp 22`
_SSH_VALUE = re.compile("-[^BbcDEeFIiJLlmOoPpQRSWw-]*[BbcDEeFIiJLlmOoPpQRSWw]")
# These change [env], or start the worker where it is not set.
DROPS_ENV = {"sudo", "docker", "podman", "nerdctl", "kubectl", "oc", "devcontainer", "systemd-run"}
# These run the worker on this machine as this user, but it may see other files or no network there.
SANDBOXES = {"firejail", "bwrap", "sandbox-exec", "chroot", "unshare", "nsenter", "apptainer", "singularity", "distrobox", "toolbox"}
# These only start the worker: same machine, same user, same variables.
ONLY_STARTS = {"env", "nice", "ionice", "nohup", "setsid", "stdbuf", "timeout", "gtimeout", "time", "chrt", "taskset", "numactl",
               "caffeinate", "arch", "strace", "xvfb-run", "exec", "command", "@", "*", "0"}
STARTER_VALUES = {"env": "uC", "nice": "n", "timeout": "sk", "gtimeout": "sk", "ionice": "cn", "stdbuf": "ioe", "strace": "oes",
                  "time": "of", "xvfb-run": "nsefwp", "taskset": "c", "sudo": "ugpCDhRrtTU"}
STARTER_LONG_VALUE = {"--signal", "--kill-after", "--unset", "--chdir", "--adjustment", "--class", "--output", "--format", "--server-args",
                      "--server-num", "--user", "--group"}
CLEARS_ENV = {"--ignore-environment", "--clearenv", "--cleanenv", "--containall"}
_ENV_CLEARS = re.compile("-(?:[v0]*i.*)?")
_HERE_DOCUMENT = re.compile("(?:^|[^<])<<-?[ \\t]*[\"'\\\\]?([^ \\t\"'\\\\<>|;&()]+)")
_ARRAY_OR_SAVED = re.compile(r"""(?:^|[ \t\n\r\f])\w+\+?=(?:\(|"[^"]*\$\{?[@*]|\$\{?[@*])""", re.A)
_MASKED_VALUE = re.compile("=(?:\"_*\"|'_*')")
_REDIRECTION = re.compile(r"[0-9]*[<>]+&?[ \t\n\r\f]*[^ \t\n\r\f;]*")
_OPENS_STEP = re.compile(r"[ \t\n\r\f]*(?:\{|(?:if|while|until|!)[ \t\n\r\f])")
# in a script that has a function or sets "$@" itself, "$@" can be something else than the worker's command
_OTHER_ARGUMENTS = re.compile(r"""(?m)(?:^|[;&|{(]|\b(?:then|else|do)[ \t\n\r\f])[ \t\n\r\f]*[^ \t\n\r\f"'()]+[ \t\n\r\f]*\([ \t\n\r\f]*\)"""
                              r"|\bfunction[ \t\n\r\f]|\bset[ \t\n\r\f]+(?:(?:[-+]\w+[ \t\n\r\f]+(?:\w+[ \t\n\r\f]+)?)*--(?:[ \t\n\r\f]|$)|-[ \t\n\r\f])", re.A)
_OPTION_LIKE = re.compile(r"-|\d|[A-Za-z_]\w*=", re.A)
_KEEPS_ENV = re.compile("-[A-Za-z]*E|--preserve-env|--scope")
# sudo's options: `-i`, `-Hiu x`; and those that take the next word as their value
_SUDO_SHELL_FLAG = re.compile(r"-[^-ugpCDhRrtTU]*[is].*|--log(?:in?)?|--sh(?:e(?:ll?)?)?")
_SUDO_VALUE_FLAG = re.compile("-[^-ugpCDhRrtTU]*[ugpCDhRrtTU]|--(?:user|group|chdir|chroot|close-from|command-timeout|host|prompt"
                              "|role|type|other-user)")
# a script that hands "$@" on to a shell, and signs that it quotes them itself
_ALL_ARGUMENTS = re.compile(r"\$\{?[@*]")
_QUOTES_ITSELF = re.compile(r"%q|@Q|\(q|:q|\bsed\b|quote|escape", re.A | re.I)
_ARGS_TO_SHELL = re.compile(r"""[ \t\n\r\f]-[A-Za-z]*c[ \t\n\r\f]+(?:"[^"]*)?\$\{?[@*]""")
_SPECIAL = re.compile(r"[^\w@%+=:,./ -]")


# What _printed hides as octal: the signs that sh reads in double quotes, those that a csh or fish reads in single ones,
# braces (bash 3.2 of macOS expands {a,b} here), characters above U+FFFF (a tcsh cuts them to one byte: an emoji becomes
# a backtick), bytes that are no UTF-8, and characters that are not ASCII among the last four, next to the quote.
_HIDDEN = re.compile("""[\n!\\\\'"$`{}\udc80-\udcff\U00010000-\U0010ffff]|[^\x00-\x7f](?=(?s:.{0,3})\\Z)""")
_HIDDEN_ASCII = re.compile("""[\n!\\\\'"$`{}]|[^\x00-\x7f]""")
_NEAR_QUOTE = re.compile("[^\x00-\x7f].{0,3}'")   # there a quote can be taken as a part of the character


# $1 is a line end and a dot. In a locale that is not UTF-8 a bash or ksh of macOS adds bytes to what $(...) gives, so
# sh puts the words together in the C locale, and env gives the worker its own LC_ALL ($2; empty when it had none).
_PUT_BACK = ("""set -- "$(printf "\\012.")"; case ${LC_ALL:-${LC_CTYPE:-${LANG-}}} in ""|C|POSIX|*[Uu][Tt][Ff]*);; """
             """*) set -- "$1" "${LC_ALL-}"; export LC_ALL=C;; esac; exec ${2+env} ${2+"LC_ALL=$2"} """)


def _line(argv, ascii_only=False):
    """argv as one line for a shell ajx does not know. Between single quotes csh still reads a line end and `!`, fish a
    backslash, and a bash in a Chinese or Japanese locale takes the last byte of a character and the quote after it as
    one character (GBK on macOS; with a digit between them GB18030 on Linux too). A line with one of these goes to sh,
    as words that printf puts back: sh reads none of the text as code. ascii_only hides every character that is not ASCII."""
    line = shlex.join(argv)
    if not re.search(r"[\n!\\]|[^\x00-\x7f]", line) or "\0" in line:   # no program starts with a NUL in its arguments
        return line
    # env would take a=b/tool as an assignment; nice takes it as the program
    start = _PUT_BACK + ("${2+nice} ${2+-n} ${2+0} " if "=" in argv[0] else "")
    return f"sh -c '{start}{' '.join(_printed(word, ascii_only) for word in argv)}'"


def _printed(word, ascii_only=False):
    """word for sh, in double quotes, with nothing in it that a shell reads. $(...) drops line ends: they follow as ${1%.}."""
    text = word.rstrip("\n")
    ends = "${1%.}" * (len(word) - len(text))
    hidden = (_HIDDEN_ASCII if ascii_only else _HIDDEN).sub(lambda m: "".join(f"\\{byte:03o}" for byte in m[0].encode("utf-8", "surrogateescape")), text)
    if hidden != text:
        hidden = re.sub("^-", r"\\055", hidden)   # no option of printf
        hidden = f"""$(printf "{hidden.replace("%", "%%")}")"""
    return f'"{hidden}{ends}"'


def _packed_script(argv):
    """The command for a program that spoils some of its words. sudo -i and sudo -s put a backslash before each sign but
    `$`, join the words and give them to a shell: a line end and an empty word are gone, $20 becomes 0, and in a GBK or
    Big5 locale a character takes the backslash with it. systemd-run fills in ${NAME}. So sh gets the command as
    printf text without any of these. "" when it has none of them: then it stays as it is."""
    script = _packed_text(argv, True)
    # A long text that is not ASCII would be too long for one argument (128 KB on Linux). Its characters go as they are
    # then, which is right in UTF-8 (fish does not start it).
    if len(os.fsencode(_backslashed(script))) > 120000 and _charset_is_plain():
        return _packed_text(argv, False)
    return script


def _charset_is_plain():
    """The locale of this machine is UTF-8 or none, so a backslash is never taken as a part of a character."""
    name = os.environ.get("LC_ALL") or os.environ.get("LC_CTYPE") or os.environ.get("LANG") or ""
    return name in ("", "C", "POSIX") or "UTF" in name.upper()


def _packed_text(argv, ascii_only):
    if all(word and word.isascii() and not re.search(r"[$\n!\\]", word) for word in argv):
        return ""
    hidden = re.sub("""[\x01-\x1f\x7f!\\\\'"$`{}]""", lambda m: f"\\{ord(m[0]):03o}", "exec " + _line(argv, ascii_only))
    return f"""eval "`printf '{hidden.replace("%", "%%")}'`\""""


def _packed(argv):
    script = _packed_script(argv)
    return ["sh", "-c", script] if script else list(argv)


def _packed_line(argv):
    """_packed as one line for a shell. Each sign has a backslash of its own, which every shell reads the same, and
    sudo leaves alone."""
    script = _packed_script(argv)
    return "sh -c " + _backslashed(script) if script else shlex.join(argv)


def _backslashed(text):
    return re.sub("([^A-Za-z0-9_])", r"\\\1", text)


def _spoils(words):
    """Whether these words run sudo -i, sudo -s or systemd-run."""
    for i, word in enumerate(words):
        rest = words[i + 1:]
        if _name(word) == "systemd-run" and "--scope" not in rest:
            return True
        if _name(word) not in ("sudo", "doas"):
            continue
        k = 0
        while k < len(rest) and (rest[k].startswith("-") and rest[k] != "--" or re.match(r"[A-Za-z_]\w*=", rest[k], re.A)):
            if _SUDO_SHELL_FLAG.fullmatch(rest[k]):
                return True
            k += 2 if _SUDO_VALUE_FLAG.fullmatch(rest[k]) else 1
    return False


def _name(word):
    return word.rsplit("/", 1)[-1].removesuffix(".exe")


def _words(text):
    return [w for w in re.split(r"""[\s\0;&|()<>'"`$\\{}]+""", text, flags=re.A) if w]


def _joins(word):
    return word in JOINS or (_name(word) in SSH and not re.search("[:=@]", word))


def _joiners(item, first):
    if first:
        return int(_name(item) in JOINS)
    return sum(_joins(w) and (w != "eval" or bool(_EVAL.search(_plain(item)) or _EVAL_SAVED.search(_plain(item)))) for w in _words(item))


def _text(tail):
    return _RCFILE.sub("", "".join(" " + w for w in tail))


def _awaits(name, tail):
    return bool((_USER_AWAITS if name in USER_SHELLS else _AWAITS).fullmatch(_text(tail)))


def _starts_shell(step, k, operator):
    """Whether word k of this step starts a shell that reads its commands from standard input: `bash -s`, and before
    an operator also `bash -l`, `su - x` and `sudo -i`. None: ajx cannot tell (`conda run -n e bash &&`)."""
    name, tail = _name(step[k]), step[k + 1:]
    shell = _is_shell(step[k]) and name not in USER_SHELLS and not _awaits(name, tail)
    if shell and _READS.fullmatch(_text(tail)):
        return True
    if not operator or step[0].startswith("#") or step[0] in (".", "[", "[[") or NAMES_ONLY & set(step[:k]) or (
            step[0] == "command" and step[1:2] in (["-v"], ["-V"])):
        return False
    if name in ("sudo", "doas"):
        starts = _SUDO.fullmatch(_text(tail)) and _SUDO_SHELL.search(_text(tail))
    elif name in ("su", "runuser", "newgrp"):
        starts = not any(_FLAG_C.fullmatch(w) or _CLUSTER_C.fullmatch(w) for w in tail)
    else:
        starts = shell and _ONLY_OPTIONS.fullmatch(_text(tail)) and not {"--version", "--help"} & set(tail)
    return (True if _runs(step, k) else None) if starts else False


def _runs(step, k):
    """Whether ajx sees that this step runs word k as a program: it stands first, or behind a launcher and its options."""
    for i, word in enumerate(step[:k]):
        if _name(word) in CONTAINERS:
            return bool({"exec", "run", "enter"} & set(step[i:k]))
        if not (_name(word) in LAUNCHERS or re.match(r"-|\d|[A-Za-z_]\w*=", word, re.A) or (i and step[i - 1].startswith("-"))):
            return False
    return True


def _plain(text):
    """text without `$(...)`."""
    return re.sub(r"\$\([^()]*\)|`[^`]*`", " ", re.sub(r"\$\([^()]*\)", " ", text))


def _command(words):
    """words without what can stand before a command: `!`, `then`, `NAME=value`."""
    while words and (words[0] in ("!", "then", "do", "else", "time") or re.match(r"[A-Za-z_]\w*=", words[0], re.A)):
        words = words[1:]
    return words


def _steps(text):
    """The words of each step of a shell text. `$(...)` is left out, and a step with < or |, whose shell reads that:
    `bash -s < file`, `cmd | bash -s`."""
    text = re.sub("=(?:\"[^\"]*\"|'[^']*')", "=x", _plain(text))
    return [[] if re.search("[<|]", part) else _command(_words(part)) for part in re.split(r"&&|\|\||[;\n]", text)]


def _split(text):
    """The steps of a shell text, without `$(...)`."""
    return re.split(r"&&|\|\||[;\n]", _plain(text.replace("\\\n", " ")))


def _takes_next(starter, option):
    """This option of a program that only starts the worker takes the next word as its value."""
    return option in STARTER_LONG_VALUE or (len(option) == 2 and option[0] == "-" and option[1] in STARTER_VALUES.get(starter, ""))


def _plain_steps(text, mask):
    """A script without comments, in which only what ends a step looks like it: `ssh h "cd /x && $*"` is one step,
    `ssh h & "$@"` is two. mask also makes the words in quotes unreadable, so that they name no program, but leaves
    "$@" and $* where the shell fills them in."""
    out, inside, i = [], "", 0
    while i < len(text):
        c = text[i]
        if c == "\\" and inside != "'" and i + 1 < len(text):
            out.append("__" if mask else text[i:i + 2])
            i += 2
            continue
        if inside:
            if c == inside:
                inside = ""
            elif mask and (inside == "'" or c not in "$@*{}()"):
                c = "_" * len(os.fsencode(c))
        elif c in "'\"":
            inside = c
        elif c == "#" and (i == 0 or text[i - 1] in " \t\n;&|("):
            end = text.find("\n", i)
            i = len(text) if end < 0 else end
            continue
        elif c == "&" and not (i and text[i - 1] in "&><") and text[i + 1:i + 2] not in ("&", ">"):
            c = ";"
        out.append(c)
        i += 1
    return "".join(out)


def _without_substitutions(text):
    """text without any `$(...)`, also one in another."""
    while len(shorter := _plain(text)) < len(text):
        text = shorter
    return text


def _masked_steps(text):
    """The steps of a script as _plain_steps masks them; what a pipe joins is two steps."""
    text = _plain_steps(text.replace("\\\n", " "), False)
    steps = re.split(r"&&|[;\n]", _plain_steps(_without_substitutions(text), True).replace("|", ";"))
    for i, step in enumerate(steps):
        while found := _OPENS_STEP.match(step):
            step = step[found.end():]
        steps[i] = _MASKED_VALUE.sub("=x", step)
    return steps


def _without_here_documents(text):
    """text without what stands between `<<EOF` and `EOF`."""
    out, end = [], ""
    for line in text.split("\n"):
        if end:
            end = "" if line.lstrip("\t") == end else end
            continue
        found = _HERE_DOCUMENT.search(line)
        end = found[1] if found else ""
        out.append(line)
    return "\n".join(out)


_INTERPRETER = re.compile(r"python[\d.]*|node|nodejs|bun|perl|ruby|php", re.A)
_SCRIPT_FILE = re.compile(r"\.(?:py|sh|[cm]?js|ts|pl|rb|php)\Z")
# {prompt} alone, or as the value of one option or variable: `--prompt={prompt}`, `TASK={prompt}`
_OWN_PART = re.compile(r"(?:-*\w[-\w.]*[=:]?|-*)\{prompt\}", re.A)
_ONE_WORD = re.compile(r"(?: -\S+)*(?: [^-\s]\S*)?(?: -\S+)*", re.A)


def code_reader(words, placeholder, stdin=False):
    """The program that reads the text of this placeholder as code, or "". It does where the word with the placeholder
    is the code of a shell or an interpreter (`bash -lc "agent {prompt}"`), not where it is an argument behind the code.
    stdin: the text also comes on standard input, and a bare `bash` runs that.
    shortcut: a line inside another word (`env -S`, a script that evals its own arguments) is not looked into."""
    words = [*map(str, words), *(["{prompt_file}"] if stdin else [])]
    for i, word in enumerate(words):
        for k in range(i if placeholder in word or word == "{prompt_file}" else 0):
            name, tail = _name(words[k].removeprefix("--entrypoint=")), words[k + 1:i]
            shell = name in SHELLS or _INTERPRETER.fullmatch(name)
            if placeholder not in word:   # `bash {prompt_file}`: the file itself is what the shell runs
                found = shell and name not in USER_SHELLS and _starts_shell(words[:i], k, True)
            elif name in SSH:   # all its words are one line for a shell; /etc/ssh is a folder
                found = (words[k] == name or words[k].endswith("bin/" + name)) and not re.search("[:=]", words[k]) and _runs(words, k)
            else:   # the word can start with its option: `--command=agent {prompt}`
                option = r"-\w*[eEr]|--eval" if name[:2] in ("no", "bu", "pe", "ru", "ph") and name != "runuser" else r"--command|-Command"
                tail = ["-c" if re.fullmatch(option, w, re.A) else w for w in (*tail, *re.findall(r"^-[-\w]+", word, re.A))]
                entry = words[k].startswith("--entrypoint=") or words[k - 1:k] == ["--entrypoint"]
                if option != "--command|-Command" and (entry or k and words[k - 1][:1] == "-") and re.match(r"[A-Za-z_]\w*=", word, re.A):
                    continue   # `docker run -u node -e TASK={prompt}`: a variable
                if entry or name == "su":   # words of its own can stand before -c; behind the code are arguments
                    first = next((j for j, w in enumerate(tail) if _CLUSTER_C.fullmatch(w)), None)
                    found = shell and first is not None and all(w.startswith("-") for w in tail[first:]) and (
                        first == 0 or not _SCRIPT_FILE.search(tail[first - 1]))   # `img agent.py -c {prompt}`
                else:
                    found = shell and _awaits(name, tail) and (
                        name not in ("runuser", "script") or _ONE_WORD.fullmatch(_text(tail)))   # a program behind these runs as it is
            if found:
                return name
    return ""


def text_in_line(words):
    """What to say of a command that code_reader lets pass and that can still lead to a shell: ("ssh", the word), ("line",
    the word that holds other text around {prompt}), or None. No list of programs: whatever runs the word, it is said."""
    words = [*map(str, words)]
    for i, word in enumerate(words):
        if "{prompt}" in word:
            far = next((w for w in words[:i] if _name(w) in SSH and not re.search("[:=]", w)), None)
            if far or not _OWN_PART.fullmatch(word):
                return ("ssh", far) if far else ("line", word)
    return None


def _is_shell(word):
    return _name(word) in SHELLS and "=" not in word


def _shell(item):
    return any(map(_is_shell, _words(item)))


# A variable that says where an agent's own folders are, set or unset by a prefix; not `$HOME/bin/x`.
_HOME_NAME = re.compile(r"(^|[^A-Za-z0-9_${]|(^| )-[A-Za-z]*[uS])(HOME|KIRO_HOME|CODEX_HOME|CLAUDE_CONFIG_DIR)($|[^A-Za-z0-9_/}])|[$][{](HOME|KIRO_HOME|CODEX_HOME|CLAUDE_CONFIG_DIR):?=", re.ASCII)


class Prefix:
    def __init__(self, conf):
        self.items = [str(p) for p in conf.get("prefix") or []]
        self.explicit = None if conf.get("shell_join") is None else bool(conf["shell_join"])
        self.program = _name((self.items[0].split() or [""])[0]) if self.items else ""   # for messages: nothing after it
        last = self.items[-1].rstrip() if self.items else ""
        found = [_joiners(item, i == 0) for i, item in enumerate(self.items)]
        if found and found[0]:
            found = [0 if i and self._takes_value(self.items[i - 1]) else n for i, n in enumerate(found)]
        elif found:   # `docker exec eval`: as an item of its own that is a name
            found = [0 if item in ("eval", "watch") else n for item, n in zip(self.items, found)]
        self.joiners = sum(found)
        self.at = next((i for i, n in enumerate(found) if n), None)   # the first item that names a joining program
        self.operator = last.endswith(("&&", ";", "||", "|")) and last[-2:-1] != "\\"
        words = [w for item in self.items for w in _words(item)]
        shell = next((i for i in range(len(words) - 1, -1, -1) if _is_shell(words[i])), len(words))
        name, tail = _name(words[shell]) if shell < len(words) else "", words[shell + 1:]
        awaits = bool(name) and _awaits(name, tail)
        self.awaits = awaits and not self.operator
        # the script of a shell further to the left: `sh -c '... "$@"' sh`
        self.script = next((k for i, item in enumerate(self.items) if _is_shell(item) for k in range(i + 1, len(self.items))
                            if _awaits(_name(item), self.items[i + 1:k])
                            and not _awaits(_name(item), self.items[i + 1:k + 1])), None)
        # the texts that a shell reads step by step: what ssh hands over, or what stands before a script and the script
        remote = self.items if self.at is None or self.explicit is False else self._behind_host()
        texts = [" ".join(remote)]
        if remote is self.items and self.script is not None:
            texts = [" ".join(self.items[self.script + 1:]), " ".join(self.items[:self.script]), self.items[self.script]]
        self.reads = self.may_read = ""   # the shell that would read the task text
        for steps in map(_steps, texts):
            for i, step in enumerate(steps):
                for k, word in enumerate(step):
                    starts = _starts_shell(step, k, i < len(steps) - 1)
                    if starts:
                        self.reads = self.reads or _name(word)
                    elif starts is None:
                        self.may_read = self.may_read or _name(word)
        # `ssh host $SHELL -c`: the line would need quoting twice if a shell reads it. `vagrant ssh box -c` is that
        # program's own option, and `nix develop -c` takes words
        end = _words(re.split(r"&&|[|;\n]", texts[-1])[-1])
        end = _command(end)
        end = end[end[:1] == ["exec"]:]
        while len(end) > 1 and _TAKES_COMMAND.fullmatch(end[-2]) and end[-1].startswith("-"):
            end = end[:-1]
        nix = end and _name(end[0]) == "nix" and not any(
            _name(w.split("=")[-1]) in SHELLS or "SHELL" in w or _TAKES_COMMAND.fullmatch(w) for w in end[:-1])
        self.unclear = bool(self.at is not None and not awaits and not self.operator and not nix and end
                            and not all(w.startswith("-") for w in end[:-1])
                            and (_TAKES_COMMAND.fullmatch(end[-1]) or (end[-1] == "--command" and self.at == 0)))
        self.posix = awaits and name in POSIX
        # `sh -c 'ssh host bash -lc "$@"' sh`: a shell behind the ssh in one item
        names = _words(self.items[self.at]) if self.at else []
        self.behind = any(_joins(w) and any(map(_is_shell, names[i + 1:])) for i, w in enumerate(names))
        # the worker's words go through sudo -i or the like: see _packed
        self.spoils = _spoils(self.items) or any(_spoils(_words(step)) for step in _split(" ".join(self.items)))
        self.joins = (self.operator or last.endswith("-c") or self.awaits or self.at == 0) if self.explicit is None else (
            self.explicit or (self.awaits and bool(self.at)))   # false: ssh is only a name, but `sh -c` still takes one line

    def _takes_value(self, item):
        return bool(_SSH_VALUE.fullmatch(item)) or (item == "-M" and _name(self.items[0]) == "autossh")

    def _behind_host(self):
        """The items the remote shell reads, without ssh, its options and the host."""
        rest, host = self.items[self.at + 1:], False
        while rest and (not host or rest[0].startswith("-")):
            host = host or not rest[0].startswith("-")
            rest = rest[2 if self._takes_value(rest[0]) else 1:]
        return rest

    def problem(self):
        """Why this prefix cannot be used, or ""."""
        apart = self.explicit is False
        if self.reads:
            return (f"runner.prefix starts a shell ({self.reads}) that reads its commands from standard input, where the task text can be: "
                    f"it would run as commands. Give that shell its command (bash -lc), or leave it out, for example {RIGHT}")
        if (self.script == len(self.items) - 1 and "$0" not in self.items[self.script]
                and (self.at is None or self.at >= self.script)):
            return ("runner.prefix ends in the script of a shell, which would drop the worker's command. End the script with "
                    f'exec "$@" and add a name after it, for example {SCRIPT}')
        if self.at == 0 and apart:
            return (f"runner.shell_join = false cannot be used with {self.program}: it joins its arguments into "
                    "one line for a shell, so words of the task text could run as commands. Leave shell_join out")
        script_joins = self._script_joins() if self.explicit is None else ""
        if script_joins:
            return (f"runner.prefix runs a script that hands its arguments to {script_joins}, which makes one line of them for a "
                    "shell: words of the task text would run as commands. Set runner.shell_join = true (ajx then quotes the "
                    "worker's command once), or shell_join = false when the script quotes them itself")
        if self.at is None or self.operator or apart:
            return ""
        several = self.joiners > 1 or (self.behind and self.at == self.script)
        if several and (self.at == 0 or self.explicit):
            return ("runner.prefix hands the worker's command to more than one remote shell, and ajx cannot quote it for "
                    f"all of them. Use one ssh (for a jump host: ssh -J), for example {RIGHT}")
        if self.at > 0 and self.explicit is None and (several or self.awaits or not self.joins):
            name = _name(next(filter(_joins, _words(self.items[self.at]))))
            return (f"ajx cannot tell whether runner.prefix runs {name}, which joins its arguments into one line for a "
                    f"shell, or only names it. Set runner.shell_join = true when it runs {name} (ajx then quotes the "
                    "worker's command once), or shell_join = false when it does not")
        if self.unclear:
            return ("runner.prefix ends in an option that takes a command behind ssh, and ajx cannot tell whether a shell reads "
                    "that command once more. End it in a shell ajx knows (bash -lc) or in an operator, for example "
                    f"{RIGHT}")
        return ""

    def _script_joins(self):
        """The program to which a shell script in this prefix hands its arguments and which joins them for a shell
        (`ssh host "$@"`), or "".
        shortcut: only a script named by its full path, or a first program found on PATH, is read, and only steps that
        name "$@" or $*; one that keeps them in a variable first gets the warning alone."""
        if self.at is not None:
            return ""
        for i, item in enumerate(self.items):
            path = item if i or "/" in item else shutil.which(item) or ""
            try:
                info = os.stat(path) if path.startswith("/") else None
                if not info or not stat.S_ISREG(info.st_mode) or info.st_size > 65536:
                    continue
                with open(path, "rb") as f:
                    text = f.read().decode("utf-8", "surrogateescape")
            except (OSError, ValueError):
                continue
            first = text.split("\n", 1)[0]
            if not first.startswith("#!") or "sh" not in first:
                continue
            text = _plain_steps(_without_here_documents(text), False)
            if _QUOTES_ITSELF.search(text) or _OTHER_ARGUMENTS.search(_without_substitutions(text)):
                continue
            for step in _masked_steps(text):
                if not _ALL_ARGUMENTS.search(step) or "$(" in step:
                    continue
                words, to_shell = _command(_words(step)), _ARGS_TO_SHELL.search(step)
                tries = words[:1] in (["retry"], ["sshpass"])
                for k, word in enumerate(words):
                    name = _name(word)
                    if (name in SSH and _joins(word)) or name == "eval" or (to_shell and _is_shell(word)):
                        if (_runs(words, k) and not (k and words[k - 1].startswith("-")) and "/" not in "".join(words[:k])) or tries:
                            return name
                        break
        return ""

    def sets_home(self):
        """The prefix gives the worker another home folder, or may: `env HOME=/x`."""
        return bool(_HOME_NAME.search(" ".join(self.items)))

    def reach(self):
        """What of ajx reaches the worker: (env, by, here). env: "yes", "no" or "" (ajx cannot tell) for the variables
        that ajx sets; by is the program that keeps them back. here: the worker runs on this machine, as this user, with
        the files and the network that ajx has."""
        if self.at is not None and self.explicit is not False:
            found = next((_name(w) for w in _words(self.items[self.at]) if _name(w) in SSH), "")
            return ("no", found, False) if found else ("", self.program, False)
        words = self.items
        if self.script is not None:   # the steps of the script that start the worker
            steps = _masked_steps(self.items[self.script])
            # `a=("$@"); sudo -u x "${a[@]}"`: ajx does not follow a variable
            if any(map(_ARRAY_OR_SAVED.search, steps)):
                return "", self.program, False
            starts = [own for step in steps if _ALL_ARGUMENTS.search(step)
                      and (own := _command(_words(_REDIRECTION.sub(" ", step)))) and own[0] not in NAMES_ONLY - {"set", "eval"}]
            if not starts or any(own[0] in ("set", "eval") for own in starts):   # `set -- sudo -u x "$@"; exec "$@"`
                return "", self.program, False
            shell = next((i for i in range(self.script - 1, 0, -1) if _is_shell(self.items[i])), 0)
            # behind the script: `sh -c '... "$@"' sh sudo -u x`
            words = self.items[:shell] + [w for own in starts for w in own] + self.items[self.script + 2:]
        here, boxed, starter = True, False, ""   # behind a sandbox the rest can be its paths; starter: whose options we read
        for i, word in enumerate(words):
            name = _name(word)
            if (word in CLEARS_ENV or (starter == "env" and _ENV_CLEARS.fullmatch(word))
                    or (starter in ("apptainer", "singularity") and word in ("-e", "-C"))):
                return "no", starter or _name(words[0]), False
            if name in DROPS_ENV:
                here, starter = False, name
                if not any(map(_KEEPS_ENV.fullmatch, words[i + 1:])):
                    return "no", name, False
            elif name in SANDBOXES:
                here, boxed, starter = False, True, name
            elif name in ONLY_STARTS:
                starter = name if not boxed or name == "env" else starter   # `apptainer exec img`: apptainer's own word
            elif i and (_takes_next(starter, words[i - 1]) or (starter == "taskset" and words[i - 1] == "taskset")):
                pass
            elif not boxed and _is_shell(word) and name not in USER_SHELLS:
                starter = ""   # what follows are its options
            elif not (boxed or _OPTION_LIKE.match(word)):
                return "", self.program, False
        return "yes", self.program, here

    def keeps_back(self, names):
        """The program of this prefix that does not pass on one of these variables that ajx sets, or where ajx cannot tell; "" when all
        get through. A prefix that mentions one sets it or takes it away."""
        env, by, _ = self.reach()
        return "" if env == "yes" and not set(re.split("[^A-Za-z0-9_]+", " ".join(self.items))) & set(names) else by or self.program

    def env_warning(self, groups):
        """(text, names): which of the names that ajx sets for the worker do not get through this prefix. groups are
        (what it is, name). A name that the prefix itself mentions is left out."""
        env, by, _ = self.reach()
        if env == "yes":
            return "", []
        own, missing = set(re.split("[^A-Za-z0-9_]+", " ".join(self.items))), {}
        for what, name in groups:
            if name not in own:
                missing.setdefault(name, what)
        if not missing:
            return "", []
        names = ", ".join(f"{name} ({what})" for name, what in missing.items())
        rest = ("uses what its own side has. Set them on that side, or, for a value that is no secret, end runner.prefix "
                "with env NAME=value")
        if env == "no":
            return (f"the worker does not get what ajx sets here: {names}. {by} in runner.prefix does not pass it on, so the "
                    f"worker {rest}"), list(missing)
        return (f"ajx cannot tell whether runner.prefix ({by} ...) passes on what ajx sets here: {names}. If it does not, the "
                f"worker {rest}"), list(missing)

    def warning(self):
        """What ajx cannot know about this prefix, or ""."""
        if self.may_read:
            return (f"ajx cannot tell whether runner.prefix starts {self.may_read} with nothing to run. That shell would read its "
                    "commands from standard input, where the task text can be: give it its command (bash -lc)")
        if self.joins and self.explicit is not False and re.search("[^\x00-\x7f].{0,3}[\"'`]", " ".join(self.items)):
            return ("runner.prefix has a character that is not ASCII right before a quote. A shell whose locale is Chinese and not "
                    "UTF-8 (GBK, Big5, GB18030) can lose that quote, and words of the task text can run as commands: use only "
                    "plain letters there, unless the locale on that side is UTF-8")
        rejoined = any("$*" in item for item in self.items)
        if not self.items or (self.joins and self.explicit is not False and not (rejoined and self.explicit is None)):
            return ""
        if self.explicit is not None:
            return "" if self.at is None else (
                "runner.shell_join = false, and runner.prefix names a program that joins its arguments for a shell: if "
                "that program gets the worker's command, words of the task text can run as commands there")
        if self.script is not None:
            script = self.items[self.script]
            behind = self.items[self.script + 2:]
            known = '"$@"' in script and not rejoined and (
                not behind or (_name(behind[0]) in APART and not any(map(_shell, behind))))
        else:
            known = _name(self.items[0]) in APART and not any(map(_shell, self.items))
        return "" if known else (
            f"ajx cannot tell whether runner.prefix ({self.program} ...) keeps the worker's arguments apart. If it "
            "joins them into one line for a shell, words of the task text can run as commands: set runner.shell_join = "
            "true then, or shell_join = false when it keeps them apart")

    def command(self, argv, values):
        """The full argv. Raises ValueError when there is no safe one."""
        problem = self.problem()
        if problem:
            raise ValueError(problem)
        items = list(self.items)
        if self.spoils and any(f"{{{name}}}" in "".join(items) and re.search(r"[$\n]", value) for name, value in values.items()):
            raise ValueError(_bad_path(next(name for name in sorted(values) if f"{{{name}}}" in "".join(items)
                                            and re.search(r"[$\n]", values[name]))))
        # From `start` on a shell reads the items as text: there a path is quoted too.
        start = len(items)
        if self.awaits and self.explicit is False:
            pass
        elif self.joins and self.at is not None:
            start = max(self.at, 1)
        elif self.joins and self.operator:
            start = min(1, len(items) - 1)
        elif self.joins and self.explicit and not self.awaits:   # which of the items the shell reads is not known
            for name, value in values.items():
                if f"{{{name}}}" in "".join(items) and (" " in value or _SPECIAL.search(value)):
                    raise ValueError(_bad_path(name))
        for i in range(start):
            items[i] = (_fill_shell(items[i], values, False) if i == self.script else
                        _PLACEHOLDER.sub(lambda m: values.get(m[1], m[0]), items[i]))
        if start < len(items):
            items[start:] = _fill_shell("\0".join(items[start:]), values, True).split("\0")
        # ssh host bash -lc: the remote shell reads the line first, then bash does
        twice = self.awaits and self.at is not None and self.explicit is not False
        if self.spoils and self.joins:
            line = _packed_line(argv)
            return items + [_backslashed(line) if twice else line]
        if self.spoils:
            return items + _packed(argv)
        if not self.joins:
            return items + list(argv)
        # a local `bash -c` is a shell ajx knows; so is no shell at all (`tool -c`)
        plain = self.at is None and not self.operator and (self.posix or not self.awaits) and not self.explicit
        line = shlex.join(argv) if plain and all(map(str.isascii, argv)) else _line(argv)
        if twice:
            line = shlex.quote(line)
        return items + [line]


def _bad_path(name):
    return (f"the {name} path has a character that the shell in runner.prefix would read as its own: use a path of letters, "
            "digits, '-', '_' and '.' (trial.workspace_root)")


def _fill_shell(text, values, joined):
    """Fill {name} in shell text. joined: the worker's command follows this text, so an open quote or comment
    would swallow the start of it and lay the rest open."""
    nested = _shell(text) or any(map(_joins, _words(text)[1:]))   # a second shell reads a part of it again
    out, inside, i = [], "", 0
    while i < len(text):
        found = _PLACEHOLDER.match(text, i)
        if found and found[1] in values:
            value = values[found[1]]
            if (nested and _SPECIAL.search(value)) or (joined and re.search("[\udc80-\udcff\U00010000-\U0010ffff]", value)) or any(c in value for c in {"": "", "'": "'", '"': '"$`'}[inside] + "\n!\\"):
                raise ValueError(_bad_path(found[1]))
            if not inside:
                value = shlex.quote(value)
                if _NEAR_QUOTE.search(value):
                    raise ValueError(_bad_path(found[1]))
            out.append(value)
            i = found.end()
            continue
        c, step = text[i], 1
        if c == "\\" and inside != "'":
            step = 2
        elif inside:
            inside = "" if c == inside else inside
        elif c in "'\"":
            inside = c
        elif c == "#" and (i == 0 or text[i - 1] in " \t\n\0;&|("):
            end = text.find("\n", i)
            if end < 0:
                inside, end = "#", len(text)
            step = end - i
        out.append(text[i:i + step])
        i += step
    if joined and inside:
        raise ValueError("runner.prefix leaves a quote or a comment open, so the shell would misread the worker's command "
                         f"after it. Close it, for example {RIGHT}")
    return "".join(out)
