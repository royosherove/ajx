"""The secret values ajx itself handed on, and one way to keep them out of what it records or prints.

A command of the trial runs with the auth profile's variables and may print one (`set -x`, an error that
repeats its arguments); a failed request names its url. ajx knows these values: `note` takes them where
they are read, and `hide` replaces them in a text, also in the forms in which programs commonly print
them. The register belongs to the process and is never written anywhere.

internal/util/known.go is the same code."""

import base64
import html
import json
import os
import re
import subprocess
import threading
import traceback
import urllib.parse

REDACTED = "<redacted>"   # stands in a record for a value ajx resolved

# Values are printed only for names that are routinely non-secret; anything else shows as hidden.
SHOWN_SUFFIXES = ("_PROFILE", "_REGION", "_LOCATION", "_PROJECT", "_PROJECT_ID", "_SUBSCRIPTION_ID", "_ACCOUNT_ID")
SHOWN_NAMES = ("CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "AWS_PAGER",
               "AWS_DEFAULT_OUTPUT", "LANG", "LC_ALL", "LC_CTYPE", "TZ")
SENSITIVE_HINTS = ("KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "PWD", "CREDENTIAL", "SESSION", "COOKIE", "AUTH",
                   "HEADER", "PRIVATE", "CERT")

LONG = 8      # hidden wherever it stands; a shorter value only as a word of its own
_BEFORE, _AFTER = " \t\r\n\"'`=:,;([{<>&@", " \t\r\n\"'`,;)]}<>&@\\"
_lock = threading.Lock()
_values = set()
_ready = None   # what _compiled answers, made when first needed
# Everyday words that a variable can hold: hiding them blanks ordinary output and protects nothing.
_WORDS = ("true", "false", "null", "none", "localhost", "default", "production", "staging", "development")


def typed_secret(name):
    """Stricter than names_a_secret, for a value typed into the trial file: KEYBOARD and AUTHOR hold no secret."""
    return re.search(r"TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|KEY(_|$)|(^|_)(PASS|PWD|PIN|COOKIE)(_|$)", name.upper()) is not None


def names_a_secret(name):
    return any(h in name.upper() for h in SENSITIVE_HINTS)


def may_show(name):
    up = name.upper()
    return not names_a_secret(up) and (up in SHOWN_NAMES or up.endswith(SHOWN_SUFFIXES))


def note(name, value, least=1):
    """Take a value of the variable `name`, when it has at least `least` characters. A region or a profile name is no secret, and neither is the
    path of something that is there."""
    global _ready
    if not isinstance(value, str) or len(value) < least or not value.strip() or may_show(name):
        return
    if value.lower() in _WORDS or len(value) < LONG and not (names_a_secret(name) or name.upper().endswith("PIN")) \
            and re.fullmatch("[a-z]+|[0-9]+", value):   # CI=1, STAGE=test, PORT=8080
        return
    if value.startswith("/") and "\0" not in value and os.path.exists(value):
        return
    # A command prints it without its line end, a reader makes "\r\n" one, and bytes that are no text become a mark.
    seen = {value, value.strip(), value.replace("\r\n", "\n"), value.encode(errors="surrogateescape").decode(errors="replace")}
    with _lock:
        if not seen <= _values:
            _values.update(seen)
            _ready = None


def forms(value):
    """The ways in which programs commonly print `value`, itself included."""
    raw = value.encode("utf-8", "surrogateescape")
    quoted = urllib.parse.quote(raw, safe="")
    out = {value, quoted, re.sub("%..", lambda m: m.group().lower(), quoted), quoted.replace("%20", "+"),
           # Python, JavaScript, Go, JavaScript for a whole url
           *(urllib.parse.quote(raw, safe=safe) for safe in ("/", "!'()*", "$&+=:@", ";,/?:@&=+$!*'()#"))}
    for text in (json.dumps(value)[1:-1], json.dumps(value, ensure_ascii=False)[1:-1]):
        out |= {text, text.replace("&", "\\u0026").replace("<", "\\u003c").replace(">", "\\u003e")}
    for double, single in (("&quot;", "&#x27;"), ("&#34;", "&#39;"), ('"', "'")):
        out.add(html.escape(value, quote=False).replace('"', double).replace("'", single))
    out |= {value.replace("'", "'\\''"), value.replace("'", "'\"'\"'"), re.sub(r'([$"`\\])', r"\\\1", value),
            re.sub(r"([^A-Za-z0-9_@%+=:,./-])", r"\\\1", value), re.sub(r"""([\s!"$&'()*,;<>?\[\\\]^`{|}])""", r"\\\1", value),
            repr(value)[1:-1]}
    out |= {raw.hex(), raw.hex().upper()}
    out |= {line.strip() for line in value.splitlines() if len(line.strip()) >= 16}   # a key file, line by line
    for encode in (base64.standard_b64encode, base64.urlsafe_b64encode):
        for whole in (encode(raw).decode(), encode(raw + b"\n").decode()):
            out |= {whole, whole.rstrip("=")}
            for width in (64, 76):   # openssl and base64 break the line
                if len(whole) > width:
                    out |= {whole[i:i + width] for i in range(0, len(whole), width) if len(whole) - i >= 16}
        for before in range(3):   # inside a longer text, as in "user:password": the characters that are value alone
            text = encode(b"\0" * before + raw).decode()
            out.add(text[(before * 8 + 5) // 6:(before + len(raw)) * 8 // 6])
    return {f for f in out if len(f) >= LONG}


def _compiled():
    """(pattern of the long values' forms, the short values, these forms, the lines of values that have several)"""
    global _ready
    with _lock:
        if _ready is None:
            found = {f for v in _values if len(v) >= LONG for f in forms(v)}
            order = lambda items: sorted(items, key=lambda v: (-len(v), v))  # noqa: E731  (the longest first)
            _ready = (re.compile("|".join(map(re.escape, order(found)))) if found else None,
                      order(v for v in _values if len(v) < LONG), found,
                      order({part.strip() for v in _values if len(v.splitlines()) > 1 for part in v.splitlines()
                             if len(part.strip()) >= 4}))
        return _ready


def hide(text):
    """`text` without the noted values.

    shortcut: a value under 8 characters goes only where it is a word of its own, and one under 4 only after
    "=" and when it is not a number: hiding "1" everywhere would leave nothing to read. Upgrade if short secrets
    inside longer words matter."""
    if not isinstance(text, str) or not text:
        return text
    pattern, short = _compiled()[:2]
    if pattern:
        text = pattern.sub(REDACTED, text)
    for value in short:
        if len(value) < 4 and value.isdecimal():
            continue
        before, at = "=" if len(value) < 4 else _BEFORE, 0
        while (at := text.find(value, at)) >= 0:
            end = at + len(value)
            if (text[at - 1] in before if at else len(value) >= 4) and (end == len(text) or text[end] in _AFTER):
                text, end = text[:at] + REDACTED + text[end:], at + len(REDACTED)
            at = end
    return text


def hide_tail(text, keep):
    """`hide` for the last `keep` characters of an output that is stored only from some point on: the value that
    was cut there is gone too. The cut comes first, so that what is hidden cannot bring back what was dropped."""
    cut = len(text.encode("utf-8", "replace")) >= keep
    text = text[-keep:]
    if cut:
        start = len(text) - len(text.lstrip("\ufffd"))   # a character that was cut
        head, most = text[start:start + 4], 0
        for form in _compiled()[2] if len(head) == 4 else ():
            at = form.find(head, 1)
            while at > 0:
                if text.startswith(form[at:], start):
                    most = max(most, len(form) - at)
                at = form.find(head, at + 1)
        if most:
            text = REDACTED + text[start + most:]
    return hide(text)


def hide_cut(text):
    """`hide` for a text that can end inside a value: the part of the value that is there goes too."""
    body = text.rstrip("\ufffd")   # a character that was cut
    first = len(body)
    for form in _compiled()[2]:
        at = body.find(form[:4], max(0, len(body) - len(form)))
        while 0 <= at < first:
            if form.startswith(body[at:]):
                first = at
            at = body.find(form[:4], at + 1)
    return hide(body[:first] + REDACTED if first < len(body) else text)


def hide_line(line):
    """`hide` for one line of an output, or a piece of a long one: it can begin and end inside a value, or be one
    line of a value that has several."""
    line = hide_cut(line)
    line = hide_tail(line, len(line)) if line else line
    for part in _compiled()[3]:
        line = line.replace(part, REDACTED)
    return line


def hide_all(value):
    """`hide` for every text in a JSON-like value."""
    if isinstance(value, dict):
        return {k: hide_all(v) for k, v in value.items()}
    if isinstance(value, (list, tuple)):
        return [hide_all(v) for v in value]
    return hide(value)


# What Python itself says of a failed command: the whole command, in its text.
_FAILED_COMMAND = re.compile(r"Command '((?:(?!Command ').)*?)' (?=returned non-zero exit status|died with|timed out after)", re.S)
_FIRST_WORD = re.compile(r"""\[('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"), """)


def plugin_text(value):
    """`hide_all` for what a plugin says in its own words: one that puts a failed command's error into its text
    puts the command's arguments there, and ajx may never have seen the secret among them."""
    def without(match):
        first = _FIRST_WORD.match(match.group(1))
        listed = f"[{first.group(1)}, {REDACTED}]" if first else match.group(1)
        return f"Command '{listed if match.group(1).startswith('[') else REDACTED}' "
    if isinstance(value, (list, tuple)):
        return [plugin_text(v) for v in value]
    return hide(_FAILED_COMMAND.sub(without, value)) if isinstance(value, str) else value


def _chain(exc):
    seen = []
    while exc is not None and exc not in seen:
        seen.append(exc)
        exc = exc.__cause__ or exc.__context__
    return seen


def _without_arguments(exc):
    """A function that takes the arguments of the commands `exc` is about out of a text. An auth plugin's failed
    command can hold a secret that ajx never saw, and Python puts the whole command into the error's text."""
    swaps = {}
    for one in _chain(exc):
        if not isinstance(one, (subprocess.CalledProcessError, subprocess.TimeoutExpired)):
            continue
        cmd = one.cmd
        words = [os.fsdecode(w) if isinstance(w, (bytes, os.PathLike)) else str(w)
                 for w in (cmd if isinstance(cmd, (list, tuple)) else [cmd])]
        if isinstance(cmd, (list, tuple)):
            if len(words) > 1:
                swaps.update({str(cmd): f"[{words[0]!r}, {REDACTED}]", " ".join(words): f"{words[0]} {REDACTED}"})
            words = words[1:]
        else:   # a command line for the shell
            swaps[repr(cmd)] = REDACTED
            words += words[0].split()[1:]
        for word in words:
            for part in ("" if word.startswith("--") else word, word.partition("=")[2]):
                if len(part) >= LONG:
                    swaps.update(dict.fromkeys(forms(part), REDACTED))
    order = sorted(swaps, key=lambda v: (-len(v), v))
    pattern = re.compile("|".join(map(re.escape, order))) if order else None
    return lambda text: plugin_text(pattern.sub(lambda m: swaps[m.group()], text) if pattern else text)


def message(exc):
    """str(exc) for a record."""
    return _without_arguments(exc)(str(exc))


def error(exc):
    """The type and the message, for a record."""
    return f"{type(exc).__name__}: {message(exc)}"


def trace(exc):
    """The traceback, for a record."""
    return _without_arguments(exc)("".join(traceback.format_exception(exc)))
