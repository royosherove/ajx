"""One ask of one run as a Markdown text for a tracker or a coding agent (`ajx export --ask ID --format issue`).

The text is made to be pasted somewhere public, so every string taken from the run is treated as data:

- it goes through the export's path relabeling, then through a pattern mask (private keys, tokens and
  passwords, account and user names, home folders, e-mail addresses); each masked piece leaves a marker
  that names its kind, and the hits are counted per kind;
- control and bidirectional-override characters become U+FFFD; long text is cut with a marker;
- it is only ever written inside a code fence longer than any backtick run it holds, or a code span, so
  it cannot end its block, mention a name, or become a link.

The mask works by pattern only. It never reads the environment or a credential file, it can miss a
secret, and it keeps the rest of the command output: the text must be read before it is posted.
Nothing here opens a network connection or files anything.
"""

import json
import os
import re
from pathlib import Path

from .envcheck import task_outcome
from .export import ExportError, load_rules, rewrite_paths

ASK_ID = re.compile("ASK-[0-9]{1,9}")
_ANY_CASE_ASK_ID = re.compile("[Aa][Ss][Kk]-[0-9]{1,9}")
MASK_KINDS = ("private key", "secret", "account", "user", "email")
MAX_LINES, HEAD_LINES, TAIL_LINES = 20, 12, 7   # a cut block keeps 12 + marker + 7 lines
MAX_LINE = 200          # characters kept of one line
MAX_SPAN = 200          # characters kept of a one-line value (title, product, ids)
WRAP = 100              # prose is wrapped to this width inside its block
MAX_EVENTS = 5          # evidence events shown in full
MAX_LISTED = 20         # further event ids named
FOLLOW_UP = "ajx ci trial.toml --output <new-folder>"


def _ci(word):
    """A case-insensitive spelling of an ASCII word, the same bytes for Python's and Go's engines."""
    return "".join(f"[{c.upper()}{c.lower()}]" if c.isalpha() else re.escape(c) for c in word)


_NAME = "[A-Za-z0-9_.-]{0,40}"   # bounded: an unbroken run of any length is still read in linear time
_SECRET_WORDS = "(?:" + "|".join([_ci("password"), _ci("passwd"), _ci("passphrase"), _ci("secret"), _ci("token"),
                                  "(?:" + "|".join(_ci(w) for w in ("api", "access", "private", "signing", "encryption"))
                                  + ")[_-]?" + _ci("key"), _ci("cookie"), _ci("session") + "[_-]?" + _ci("id")]) + ")"
# Short names that only count right before the separator: DB_PASS=, Pwd=, sig=, auth= (not passed: or author:).
_EXACT_WORDS = "(?:" + "|".join(_ci(w) for w in ("pass", "pwd", "signature", "sig", "auth")) + ")"
# user, username, user.name, account_id ...: not user-agent or --user-data.
_ACCOUNT_WORDS = ("(?:" + "|".join([_ci("user"), _ci("login"), _ci("account"), _ci("owner")]) + ")(?:[_.-]?(?:"
                  + _ci("name") + "|" + _ci("id") + "))?")
_SEP = "\\\\{0,8}[\"']?\\]?[ \\t]*[:=][ \\t]*"
_QUOTED = "(?:\"(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n]*')[^ \\t\\n,;})\\]]*"   # with what is glued to the closing quote
# After name= or name: a quoted value, a YAML block, the rest of the line, or else the next line: when in doubt, mask.
_VALUE = "(?:" + _QUOTED + "|[|>][-+]?[ \\t]*\\n(?:[ \\t]+[^\\n]*\\n?)+|[^\\n]+|\\n[^\\n]+)"
# A value between escaped quotes, as in a JSON text inside a JSON text: \\"value\\".
_ESCAPED = "\\\\{1,8}\"[^\"\\\\\\n]*(?:\\\\{1,8}[^\"\\\\\\n][^\"\\\\\\n]*)*\\\\{1,8}\""
# A flag's value: quoted (to the end of the line when the quote stays open), on the next line after a
# shell line continuation, or one word. A word that
# starts with << opens a here-document or is <<<, and a lone < is a redirect: not a value. After { or [
# the value is somewhere inside: the rest of the line.
_FLAG_VALUE = "(?:" + _QUOTED + "|" + _ESCAPED + "[^ \\t\\n\\]\\\\]*|\\\\{1,8}\"[^\\n]*|\"[^\"\\n]*|'[^'\\n]*|\\\\\\n[ \\t]*[^ \\t\\n]+|[{\\[][^\\n]*|(?:[^ \\t\\n\\]<]|<[^ \\t\\n\\]<])[^ \\t\\n\\]]*)"
# A command recorded as a list of arguments, ["--password", "value"]: the flag's closing quote and the
# comma, then the value as the next item of the list.
_BLANKS = "(?:[ \\t\\n]|\\\\[nt])*"   # also a line end written out, as in a JSON text
_ITEM_END = "\\\\{0,8}[\"']" + _BLANKS + "," + _BLANKS
# The next item may be a key of its own, "--with-token", "token": "value": then the value is that key's.
_KEY_ITEM = "\\\\{0,8}[\"'][^\"'\\\\\\n]{1,80}\\\\{0,8}[\"'][ \\t]*:[ \\t]*(?:\\n[ \\t]*)?"   # the value may stand on the next line
_FLAG_END = "(?:[ \\t]+|" + _ITEM_END + "(?:" + _KEY_ITEM + ")?)"   # between a flag and its value
_DASHES = "-{4,5} ?"
_KEY_WORDS = " [A-Za-z0-9 ]{0,40}" + _ci("private") + " " + _ci("key") + "[A-Za-z0-9 ]{0,40} ?-{4,5}"
_KEY_BLOCK = _DASHES + _ci("begin") + _KEY_WORDS
# A private key as the value of a name is masked whole, not only its first line.
_VALUE = ("(?:\\\\{0,8}[\"']?\\n?[ \\t]*" + _KEY_BLOCK + "(?:[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS + "|[\\s\\S]*)|"
          + _VALUE + ")")
# The value of a name in the next item of a list, or in a "value" field beside a "name" field.
_PAIR_VALUE = "(?:" + _QUOTED + "|" + _ESCAPED + "[^ \\t\\n,;})\\]\\\\]*)"
_PAIR_NAME = "(?:" + _ci("authorization") + "|" + _SECRET_WORDS + _NAME + "|-" + _ci("key") + ")"
_HOMES = "(/" + _ci("home") + "/|/" + _ci("users") + "/)"
_WIN_HOMES = "(\\\\{1,4}" + _ci("users") + "\\\\{1,4})"
_HOME_NAME = "[^/ \\t\\n\"'`:<>]+"
_WIN_NAME = "[^\\\\ \\t\\n\"'`:<>]+"
_S, _A, _U = "<secret removed>", "<account removed>", "<user removed>"
# Token shapes that are known by their prefix alone: the common ones, not a complete list.
_TOKENS = "(?:" + "|".join((
    "[sr]k_(?:live|test|prod)_[A-Za-z0-9]{10,}", "whsec_[A-Za-z0-9]{20,}",    # Stripe
    "hf_[A-Za-z0-9]{20,}",                                                    # Hugging Face
    "SG\\.[A-Za-z0-9_-]{16,}\\.[A-Za-z0-9_-]{16,}",                           # SendGrid
    "shp(?:at|ca|pa|ss)_[A-Za-z0-9]{20,}",                                    # Shopify
    "do[opr]_v1_[A-Za-z0-9]{20,}",                                            # DigitalOcean
    "pypi-Ag[A-Za-z0-9_-]{22,}", "npm_[A-Za-z0-9]{30,}", "dckr_pat_[A-Za-z0-9_-]{20,}",
    "gl(?:ptt|dt|rt)-[A-Za-z0-9_-]{20,}", "xapp-[0-9]-[A-Za-z0-9-]{20,}",           # GitLab, Slack
    "ya29\\.[A-Za-z0-9_-]{20,}", "GOCSPX-[A-Za-z0-9_-]{20,}",                 # Google
    "dapi[a-f0-9]{32}", "hvs\\.[A-Za-z0-9_-]{20,}", "AGE-SECRET-KEY-1[A-Z0-9]{20,}",
    "sntry[su]_[A-Za-z0-9_=+/-]{20,}", "glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}", "NRAK-[A-Z0-9]{20,}",
    "PMAK-[A-Fa-f0-9]{24}-[A-Fa-f0-9]{20,}", "lin_api_[A-Za-z0-9]{20,}", "ATATT3[A-Za-z0-9_=-]{20,}",
    "pul-[a-f0-9]{40}", "dp\\.(?:pt|st|ct|sa|scim|audit)\\.[A-Za-z0-9]{20,}",
    "pscale_(?:tkn|pw|oauth)_[A-Za-z0-9_.=-]{20,}", "sbp_[a-f0-9]{40}", "ntn_[A-Za-z0-9]{20,}",
    "gsk_[A-Za-z0-9]{20,}", "xai-[A-Za-z0-9]{20,}", "r8_[A-Za-z0-9]{20,}", "pplx-[A-Za-z0-9]{20,}",
)) + ")"
_TWELVE = "[0-9]{12}"
_UUID_HEAD = re.compile("[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-")   # 24 characters

# (kind, pattern, replacement). A pattern's first group, when it has one, is kept in front of the
# replacement. A rule with no kind keeps its match as it is, so that no later rule starts inside it.
# One pass over the text, leftmost match first, earlier rules first at the same place, so
# an inserted marker is never matched again. No lookaround, only explicit ASCII classes and bounded
# prefixes: Go's regexp gives the same matches and Python's stays linear on long unbroken text.
MASK_RULES = (
    ("private key", _KEY_BLOCK + "[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS, "<private key removed>"),
    ("private key", _KEY_BLOCK + "[\\s\\S]*", "<private key removed>"),
    ("private key", _ci("private-lines") + "[\\s\\S]*", "<private key removed>"),
    ("", "://[^/ \\t\\n@:]{1,200}:[0-9]{1,5}/", ""),   # host:port/ is not a sign-in part
    ("secret", "(://)[^/ \\t\\n@]{0,100}:[^ \\t\\n]{0,300}@", _S + "@"),
    ("secret", "(://)[^/ \\t\\n@]{1,200}@", _S + "@"),
    ("secret", "(" + _ci("authorization") + _SEP + ")" + _VALUE, _S),
    ("secret", "(" + _ci("bearer") + "[ \\t]+)[A-Za-z0-9._~+/=-]{8,}", _S),
    ("secret", "(?:AKIA|ASIA)[A-Z0-9]{16}", _S),
    ("secret", "gh[pousr]_[A-Za-z0-9]{20,}", _S),
    ("secret", "github_pat_[A-Za-z0-9_]{20,}", _S),
    ("secret", "glpat-[A-Za-z0-9_-]{20,}", _S),
    ("secret", "sk-[A-Za-z0-9_-]{20,}", _S),
    ("secret", "xox[abeprs]-[A-Za-z0-9-]{10,}", _S),
    ("secret", "AIza[A-Za-z0-9_-]{35}", _S),
    ("secret", "eyJ[A-Za-z0-9_-]{8,500}\\.eyJ[A-Za-z0-9_-]{8,}\\.[A-Za-z0-9_-]*", _S),
    ("secret", "(--?" + _NAME + _SECRET_WORDS + _NAME + _FLAG_END + ")" + _FLAG_VALUE, _S),
    ("secret", "(--?" + _NAME + _EXACT_WORDS + _FLAG_END + ")" + _FLAG_VALUE, _S),
    ("secret", "(-u[ \\t]*)[^ \\t\\n:]{1,64}:" + _FLAG_VALUE, _S),
    ("secret", "(" + _SECRET_WORDS + _NAME + _SEP + ")" + _VALUE, _S),
    ("secret", "(" + _EXACT_WORDS + _SEP + ")" + _VALUE, _S),
    # A header as a pair, 'X-Acme-Key', 'value', or as {"name": "Authorization", "value": "..."}.
    # When the next item is a key, "token", "refresh_token": "...", the value is that key's.
    ("secret", "(" + _PAIR_NAME + _ITEM_END + _KEY_ITEM + ")(?:" + _PAIR_VALUE + "|[{\\[][^\\n]*|[^ \\t\\n,;})\\]]+)", _S),
    ("secret", "(" + _PAIR_NAME + _ITEM_END + ")" + _PAIR_VALUE, _S),
    # A header whose name ends in -Key, whatever the vendor: X-Acme-Key: value.
    # Its line may go on after \\, and a private key that starts on it is masked whole.
    ("secret", "(-" + _ci("key") + "\\\\{0,8}[\"']?\\]?[ \\t]*:[ \\t]*)"
     + "(?:[^\\n]{0,300}?(?:\\\\\\n[^\\n]{0,300}?)?" + _KEY_BLOCK + "(?:[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS + "|[\\s\\S]*)|"
     + _VALUE.replace("|[^\\n]+|", "|(?:\\\\\\n|[^\\n])+|") + ")", _S),
    ("account", "(--?" + _NAME + _ACCOUNT_WORDS + _FLAG_END + ")" + _FLAG_VALUE, _A),
    ("account", "(" + _ACCOUNT_WORDS + _SEP + ")" + _VALUE, _A),
    ("account", "(arn:aws[a-z-]{0,20}:[a-z0-9-]{0,40}:[a-z0-9-]{0,40}:)[0-9]{12}(?::[^ \\t\\n\"',]*)?", _A),
    ("", "[0-9]{13,}", ""),   # a longer number is not an account id
    ("account", _TWELVE, _A),   # but not the last group of a UUID: a request id is not an account id
    ("user", _HOMES + _HOME_NAME + " " + _HOME_NAME + "/", _U + "/"),   # a two-word name
    ("user", _HOMES + _HOME_NAME, _U),
    ("user", _WIN_HOMES + _WIN_NAME + " " + _WIN_NAME + "\\\\", _U + "\\"),
    ("user", _WIN_HOMES + _WIN_NAME, _U),
    ("email", "[^ \\t\\n@<>()\\[\\]\"',;:=/`]{1,64}@(?:[A-Za-z0-9-]+\\.)+[A-Za-z]{2,}", "<email removed>"),
)

_MARKERS = "<(?:private key|secret|account|user|email) removed>"
_MARKER = re.compile(_MARKERS)
# Later passes, over the masked text. A rule is (kept)(value) or (kept)(value)(kept): the value becomes a
# secret marker. A rule with no group keeps its match as it is.
_EDGE = "(?:^|[^A-Za-z0-9_.-])"   # the command word does not sit inside another word
_WORD = "(?:" + _MARKERS + "|\\\\[^\\n]|[^ \\t\\n;|&])+"
_P_VALUE = "(\\$?" + _QUOTED + "|" + _ESCAPED + "(?:" + _WORD + ")?|\\\\\\n[ \\t]*" + _WORD + "|" + _WORD + ")"
_REST = "[^\\n;|&]{0,200}?"   # the rest of one command
# From inside one item of a list of arguments to inside the next; an item may be masked already.
_NEXT_ITEM = "(?:\\\\{0,8}[\"']|" + _MARKERS + ")" + _BLANKS + "," + _BLANKS + "\\\\{0,8}[\"']"
# First a value sent to a command that reads a password from its input: echo VALUE | docker login
# --password-stdin, and the same with <<< VALUE. After echo, a lone $VARIABLE holds no value and stays.
_READS_INPUT = "(?:" + "|".join([_ci(w) for w in ("stdin", "login", "passw", "passphrase", "secret", "token",
                                                    "credential", "kinit", "cryptsetup", "htpasswd", "ssh-add")]
                                + ["sudo(?:[ \\t]+-[A-Za-z]+(?:[ \\t]+[A-Za-z0-9_]+)?){0,4}[ \\t]+-[A-Za-z]*S", "-fd[ =]?0"]) + ")"
_ECHO = _EDGE + "(?:echo|printf)(?:[ \\t]+-[A-Za-z]+){0,4}[ \\t]+(?:[\"']?%s(?:\\\\n)?[\"']?[ \\t]+)?"
_VARIABLE = "\"?\\$\\{?[A-Za-z_][A-Za-z0-9_]*\\}?\"?"
_ECHOED = "(?:\"(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n]*'|\\\\[^\\n]|[^%s\\n|;&\"'\\\\])"   # a | inside quotes is no pipe
# The pipe may sit on the next line, and one more command may stand between: echo V | tee log | docker login.
_PIPED_INTO = "([ \\t]*(?:\\\\\\n[ \\t]*)?\\|&?[ \\t\\n]*(?:[^ \\t\\n;&][^\\n;&]{0,199}?)?" + _READS_INPUT + ")"
INPUT_RULES = (
    _ECHO + _VARIABLE + "[ \\t]*\\|",
    "(" + _ECHO + ")(" + _ECHOED % " \\t" + "(?:(?:" + _ECHOED % "" + "){0,198}?" + _ECHOED % " \\t" + ")?)" + _PIPED_INTO,   # from a word to a word
    "(" + _ECHO + ")([^ \\t\\n|;&](?:[^\\n|;&]{0,198}?[^ \\t\\n|;&])?)" + _PIPED_INTO,   # a quote left open
    # An unquoted value ends at a quote: the next item of a list is not part of it.
    "(" + _READS_INPUT + _REST + "<<<[ \\t]*)(\\$?" + _QUOTED + "|" + _ESCAPED + "|[^ \\t\\n;|&\"'\\\\]+)",
)
# The lines of a here-document for such a command, <<WORD to the line that is WORD, are masked in code.
_HERE_WORD = "<<-?[ \\t]*\\\\?[\"']?([A-Za-z_][A-Za-z0-9_]{0,30})[\"']?"
_HERE = re.compile(_READS_INPUT + _REST + _HERE_WORD + "[^\\n<]{0,60}?(\\n|\\\\n)|"
                   + _HERE_WORD + "[^\\n<]{0,200}?" + _READS_INPUT + "[^\\n<]{0,60}?(\\n|\\\\n)")   # cat <<EOF | docker login
_INDENT = re.compile("(?:[ \\t]|\\\\{1,8}t)*")
_HERE_LINES = 100   # how far the end word is looked for
# Then a password after -p, only for the commands that take one there (-p is a port for ssh and psql):
# the command line up to -p is kept, and it stops at ; | & so that the next command's -p is left alone.
# The words of the command may be the items of a list of arguments: ["docker","login","-p","value"].
_LINE = "(?:\\\\\\n|,[ \\t]*\\n|[^\\n;|&]){0,120}?"   # the same line, or the next one after a line continuation or a list item
_GAP = "(?:[ \\t]|\\\\\\n|" + _NEXT_ITEM + ")"
_SPACE = "(?:[ \\t]+|" + _NEXT_ITEM + ")"
_P = "-p(?:" + _ITEM_END + "|[ \\t]*)"
_LOGIN_TOOLS = _EDGE + "(?:docker|podman|nerdctl|buildah|skopeo|oras|helm|oc|az|cf)(?:\\.exe)?"
_MYSQL_TOOLS = _EDGE + "(?:mysql|mariadb)(?:-?(?:dump|admin|import|check|show|pump|binlog|slap)|sh)?(?:\\.exe)?"
_PLAIN_WORD = "[ \\t]+[^- \\t\\n;|&][^ \\t\\n;|&]*"
P_RULES = (
    # Not a password: `login` run as a program inside a container, and -port after plain words.
    _EDGE + "(?:docker|podman|nerdctl)(?:\\.exe)?(?:[ \\t]+compose)?[ \\t]+exec(?:[ \\t]+-[^ \\t\\n;|&]+)*" + _PLAIN_WORD + "[ \\t]+login[ \\t]+-p",
    _MYSQL_TOOLS + "(?:" + _PLAIN_WORD + "){0,6}[ \\t]+-port[ \\t=]+[0-9]{1,5}",
    "(sshpass(?:[ \\t]+(?:(?:-v|-P[ \\t]*[^ \\t\\n]+)[ \\t]+){0,3}|" + _NEXT_ITEM + "(?:(?:-v|-P" + _NEXT_ITEM + "[^\"'\\\\\\n,]{0,80})"
    + _NEXT_ITEM + "){0,3})" + _P + ")" + _P_VALUE,
    "(" + _LOGIN_TOOLS + "(?:[ \\t]+[^ \\t\\n;|&]+|" + _NEXT_ITEM + "[^\"'\\\\\\n]{0,80}){0,3}?" + _SPACE + "login"
    "(?:" + _GAP + _LINE + ")??" + _GAP + _P + ")" + _P_VALUE,   # also helm registry login, az acr login
    "(" + _MYSQL_TOOLS + "(?:" + _GAP + _LINE + ")??" + _GAP + "-p)" + _P_VALUE,   # -p VALUE, with a space, names a database
)
# Then the token shapes that no name announces, where a word does not run into them.
TOKEN_RULES = (
    "(^|[^A-Za-z0-9]|\\\\[nrt])(" + _TOKENS + ")",   # \n: a line end written out, as in JSON
    "(hooks\\.slack\\.com/(?:services|workflows|triggers)/)([A-Za-z0-9/_+-]{20,})",
)
_LATER = tuple(re.compile("|".join(rules)) for rules in (INPUT_RULES, P_RULES, TOKEN_RULES))
_MASKED_ALREADY = re.compile("(?:" + _MARKERS + "|[\"'\\\\ \\t\\n])+")   # markers, quotes and a line continuation only


def _compile_mask():
    parts, table, index = [], [], 1
    for kind, pattern, replacement in MASK_RULES:
        groups = re.compile(pattern).groups
        parts.append("(" + pattern + ")")
        table.append((index, index + 1 if groups else None, kind, replacement, pattern == _TWELVE))
        index += 1 + groups
    return re.compile("|".join(parts)), table


_MASK, _MASK_TABLE = _compile_mask()


def _mask_here_documents(text, counts):
    """Mask the lines between <<WORD and the line that is WORD, for a command that reads a password from
    its input. With no such line within _HERE_LINES lines the text stays as it is."""
    out, pos = [], 0
    for match in _HERE.finditer(text):
        if match.start() < pos:
            continue
        word, line_end = [g for g in match.groups() if g is not None]   # the line end is real or written out
        at, end = match.end(), -1
        for _ in range(_HERE_LINES):
            stop = text.find(line_end, at)
            first = _INDENT.match(text, at, len(text) if stop < 0 else stop).end()   # the tab of <<- may be written out
            line = (text[first:] if stop < 0 else text[first:stop]).rstrip(" \t")
            if line == word or (line.startswith(word) and line[len(word)] in "\"'\\"):
                end = at
                break
            if stop < 0:
                break
            at = stop + len(line_end)
        body = text[match.end():end - len(line_end)] if end > match.end() else ""
        if not body or _MASKED_ALREADY.fullmatch(body):
            continue
        if counts is not None:
            counts["secret"] = counts.get("secret", 0) + 1
        out.append(text[pos:match.end()] + _S)
        pos = end - len(line_end)
    out.append(text[pos:])
    return "".join(out)


def mask(text, counts=None):
    """Replace what the patterns find with markers; count hits per kind in `counts`."""
    def sub(match):
        for outer, keep, kind, replacement, uuid_tail in _MASK_TABLE:
            if match.group(outer) is not None:
                if not kind or (uuid_tail and _UUID_HEAD.fullmatch(text, max(0, match.start() - 24), match.start())):
                    return match.group(0)
                if counts is not None:
                    counts[kind] = counts.get(kind, 0) + 1
                return (match.group(keep) if keep else "") + replacement
        return match.group(0)

    def later(match):
        groups = [g for g in match.groups() if g is not None]
        if not groups or _MASKED_ALREADY.fullmatch(groups[1]):
            return match.group(0)   # a rule that keeps its match, or an earlier pass has masked it
        if counts is not None:
            counts["secret"] = counts.get("secret", 0) + 1
        return groups[0] + _S + "".join(groups[2:])
    text = _MASK.sub(sub, text)
    if "<<" in text:
        text = _mask_here_documents(text, counts)
    for pattern in _LATER if "|" in text or "<<<" in text else _LATER[1:]:   # every input rule needs a | or a <<<
        text = pattern.sub(later, text)
    return text


def _bad_char(ch):
    o = ord(ch)
    return (o < 0x20 and ch not in "\n\t") or 0x7f <= o <= 0x9f or 0xd800 <= o <= 0xdfff \
        or o in (0x2028, 0x2029, 0xfffd) or 0x202a <= o <= 0x202e or 0x2066 <= o <= 0x2069


_COLOR = re.compile("\x1b\\[[0-9;?]{0,40}[A-Za-z]")


def clean(text):
    """Line ends as \\n; terminal color codes dropped; control, surrogate and bidirectional-override
    characters as one U+FFFD per run."""
    text = _COLOR.sub("", text.replace("\r\n", "\n").replace("\r", "\n"))
    out, last_bad = [], False
    for ch in text:
        bad = _bad_char(ch)
        if not bad:
            out.append(ch)
        elif not last_bad:
            out.append("\ufffd")
        last_bad = bad
    return "".join(out)


def _keep(text, limit):
    """Where to cut `text` near `limit`: never inside a marker, which names what was masked."""
    for marker in _MARKER.finditer(text):
        if marker.start() < limit < marker.end():
            return marker.end()
    return limit


def _cut_line(line):
    if len(line) <= MAX_LINE:
        return line
    keep = _keep(line, MAX_LINE)
    return f"{line[:keep]} [... {len(line) - keep} more characters cut by ajx]"


def cut(text):
    """At most MAX_LINES lines of at most MAX_LINE characters; what was dropped is said in place."""
    lines = text.strip("\n").split("\n")
    if len(lines) > MAX_LINES:
        dropped = len(lines) - HEAD_LINES - TAIL_LINES
        lines = lines[:HEAD_LINES] + [f"[... {dropped} lines cut by ajx ...]"] + lines[len(lines) - TAIL_LINES:]
    return "\n".join(_cut_line(line) for line in lines)


def wrap(text):
    """Prose wrapped to WRAP characters at spaces; line breaks kept."""
    out = []
    for line in text.split("\n"):
        current = ""
        for word in [w for w in re.split("[ \t]+", line) if w]:
            if current and len(current) + 1 + len(word) > WRAP:
                out.append(current)
                current = word
            else:
                current = current + " " + word if current else word
        out.append(current)
    return "\n".join(out)


def _longest_backticks(text):
    return max((len(run) for run in re.findall("`+", text)), default=0)


def fence(text):
    """A code block the text cannot close: its fence is longer than any backtick run inside."""
    ticks = "`" * max(3, _longest_backticks(text) + 1)
    return f"{ticks}text\n{text}\n{ticks}\n"


def span(text):
    """A one-line code span: the text cannot end it, mention a name or become a link."""
    text = re.sub("[ \t\n]+", " ", text).strip(" ")
    if len(text) > MAX_SPAN:
        text = text[:_keep(text, MAX_SPAN)] + "..."
    if not text:
        return "(not recorded)"
    ticks = "`" * (_longest_backticks(text) + 1)
    pad = " " if text.startswith("`") or text.endswith("`") else ""
    return f"{ticks}{pad}{text}{pad}{ticks}"


def _str(value):
    return value if isinstance(value, str) else ""


def _blank(value):
    return not _str(value).strip(" \t\n\r")


def _refuse_constant(name):
    raise ValueError(name)


def _number(text):
    return None   # no number is used here, and Python refuses to convert a very long one


def _loads(text):
    """json.loads with Go's limits: NaN and Infinity are not JSON; numbers of any length are."""
    return json.loads(text, parse_constant=_refuse_constant, parse_int=_number, parse_float=_number)


def _read_text(path):
    return path.read_bytes().decode("utf-8", errors="replace")


def _read_object(path):
    """The JSON object in a file, or None when it is missing, unreadable or something else."""
    try:
        data = _loads(_read_text(path))
    except (OSError, ValueError, RecursionError):
        return None
    return data if isinstance(data, dict) else None


def _read_events(path):
    """eid (cleaned, as the refs are) -> first event with that eid; lines that are not JSON objects are skipped."""
    events = {}
    try:
        text = _read_text(path)
    except OSError:
        return events
    for line in text.split("\n"):
        try:
            row = _loads(line)
        except (ValueError, RecursionError):
            continue
        if isinstance(row, dict) and isinstance(row.get("eid"), str):
            events.setdefault(clean(row["eid"]), row)
    return events


def _command(event):
    raw = event.get("input_raw")
    if isinstance(raw, dict) and isinstance(raw.get("command"), str) and raw["command"]:
        return raw["command"]
    return _str(event.get("input"))


class _Writer:
    """Collects the text; every run string passes through `quoted` on its way in."""

    def __init__(self, rules):
        self.rules, self.replacements, self.masked, self.parts = rules, {}, {}, []

    def quoted(self, text):
        return mask(rewrite_paths(clean(text), self.rules, self.replacements), self.masked)

    def add(self, text):
        self.parts.append(text)

    def span(self, text):
        return span(self.quoted(text))

    def block(self, text, prose=False):
        text = self.quoted(text)
        self.add(fence(cut(wrap(text) if prose else text)))

    def section(self, title, value):
        if not _blank(value):
            self.add(f"## {title}\n")
            self.block(value, prose=True)

    def event(self, eid, event):
        label = f"Event {self.span(eid)}"
        if event is None:
            self.add(f"{label}: not found in the run's events.\n")
        elif event.get("kind") == "tool":
            failed = ", failed" if event.get("is_error") is True else ""
            self.add(f"{label}, tool {self.span(_str(event.get('name')))}{failed}:\n")
            command = _command(event)
            if not _blank(command):
                self.block(command)
            else:
                self.add("Command: not recorded.\n")
            output = _str(event.get("output"))
            if not _blank(output):
                self.add("Output:\n")
                self.block(output)
            else:
                self.add("Output: none recorded.\n")
        elif not _blank(event.get("text")):
            self.add(f"{label}, the agent's note:\n")
            self.block(event["text"], prose=True)
        else:
            self.add(f"{label}: no command or text recorded.\n")


def _asks(run_dir):
    path = run_dir / "asks.json"
    if not path.is_file():
        raise ExportError(f"{run_dir.name}: cannot export an ask without asks.json in {run_dir} "
                          "(extract the asks first: ajx run <trial> --stages extract,measure,render)")
    data = _read_object(path)
    if data is None:
        raise ExportError(f"{run_dir.name}: asks.json is unreadable in {run_dir}")
    asks = {}
    for ask in data.get("asks") if isinstance(data.get("asks"), list) else []:
        if isinstance(ask, dict) and isinstance(ask.get("id"), str) and ASK_ID.fullmatch(ask["id"]):
            asks.setdefault(ask["id"], ask)
    return asks


def ask_issue(run_dir, ask_id, *, home=None):
    """(text, summary) for one ask. summary: ask_id, replacements, masked, warnings.

    Raises ExportError when the run directory or asks.json is missing or unreadable, when the run has no
    asks, or when it has no ask with that id (the message names the ids it has).
    """
    run_dir = Path(run_dir)
    if not run_dir.is_dir():
        raise ExportError(f"run directory not found: {run_dir}")
    asks = _asks(run_dir)
    if not asks:
        raise ExportError(f"{run_dir.name}: no asks recorded in asks.json; there is nothing to export")
    if not _ANY_CASE_ASK_ID.fullmatch(ask_id):
        raise ExportError("an ask id looks like ASK-001")
    ask_id = ask_id.upper()
    if ask_id not in asks:
        raise ExportError(f"ask {ask_id} not found in {run_dir.name}; asks: {', '.join(asks)}")
    ask = asks[ask_id]
    rules, warnings = load_rules(run_dir, home)
    run = _read_object(run_dir / "run.json") or {}
    state = _read_object(run_dir / "state.json") or {}
    events = _read_events(run_dir / "events.jsonl")
    w = _Writer(rules)

    w.add(f"# {w.span(_str(ask.get('title')))}\n")
    product = run.get("product") if isinstance(run.get("product"), dict) else {}
    of = ""
    if not _blank(product.get("name")):
        of = f" of {w.span(product['name'])}"
        if not _blank(product.get("version")):
            of += f" version {w.span(product['version'])}"
    w.add(f"Ask `{ask_id}` from an AJX trial{of}, run {w.span(run_dir.name)}. An agent used the product and "
          "this is what it asked for. Text in code blocks is quoted from the trial run; a marker such as "
          "`<secret removed>` stands for a value AJX masked.\n")
    execute = state.get("execute") if isinstance(state.get("execute"), dict) else {}
    stop = _str(run.get("task_stop_reason")) or _str(execute.get("stop_reason"))
    if stop and stop != "completed":
        w.add(f"Note: the agent's run did not complete (stop reason {w.span(stop)}), so the evidence may be partial.\n")
    verified = _str(task_outcome(run.get("task_outcome_verified"), state))
    if verified and verified != "succeeded":
        w.add(f"Note: the task's verified outcome was {w.span(verified)}.\n")

    w.section("Requested behavior", ask.get("requested_behavior"))
    w.section("What the agent saw", ask.get("how_observed"))
    w.section("Consequence", ask.get("consequence"))
    w.section("Workaround the agent used", ask.get("workaround"))

    refs = ask.get("event_refs") if isinstance(ask.get("event_refs"), list) else []
    refs = list(dict.fromkeys(clean(ref) for ref in refs if isinstance(ref, str)))
    failing = [ref for ref in refs if ref in events and events[ref].get("kind") == "tool"
               and events[ref].get("is_error") is True]
    others = [ref for ref in refs if ref not in failing]
    room = MAX_EVENTS
    w.add("## Failing command\n")
    if not failing:
        w.add("No failing command was recorded for this ask.\n")
    for ref in failing[:room]:
        w.event(ref, events[ref])
    room -= len(failing[:room])
    if others[:room]:
        w.add("## Other evidence from the run\n")
        for ref in others[:room]:
            w.event(ref, events.get(ref))
    hidden = (failing + others)[MAX_EVENTS:]
    if hidden:
        listed = ", ".join(w.span(ref) for ref in hidden[:MAX_LISTED])
        more = f" and {len(hidden) - MAX_LISTED} more" if len(hidden) > MAX_LISTED else ""
        w.add(f"Not shown here: {listed}{more}. They are in the run's events.jsonl.\n")

    w.section("Re-check", ask.get("verification"))
    w.add("## Follow-up trial\n")
    w.add("After the change, run the same trial again into a new output folder (the old folder only resumes "
          "its saved attempt), then look for this ask in the new run's asks. The command starts a new run of the "
          "agent, which can cost money:\n")
    w.add(fence(FOLLOW_UP))
    masked = {kind: w.masked[kind] for kind in MASK_KINDS if w.masked.get(kind)}
    return "\n".join(w.parts), {"ask_id": ask_id, "replacements": w.replacements, "masked": masked,
                                "warnings": warnings}


def export_ask_issue(run_dir, dest, ask_id, *, home=None, force=False):
    """Write <dest>/<ASK-ID>-issue.md (dest created with parents) and return the summary with `files` and
    `dest` added. Raises ExportError as ask_issue does, and when the file exists and `force` is false."""
    text, summary = ask_issue(run_dir, ask_id, home=home)
    dest = Path(dest)
    if dest.exists() and not dest.is_dir():
        raise ExportError(f"{dest} is not a directory")
    target = dest / f"{summary['ask_id']}-issue.md"
    if (target.exists() or target.is_symlink()) and not force:
        raise ExportError(f"{target} exists; pass --force to overwrite it")
    dest.mkdir(parents=True, exist_ok=True)
    if target.is_symlink():   # never write through a link into another file
        target.unlink()
    target.write_text(text, encoding="utf-8")
    os.chmod(target, 0o644)
    return {**summary, "files": [target.name], "dest": str(dest)}
