"""The secret values ajx itself handed on, and one way to keep them out of what it records or prints.

A command of the trial runs with the auth profile's variables and may print one (`set -x`, an error that
repeats its arguments); a failed request names its url. ajx knows these values: `note` takes them where
they are read, and `hide` replaces them in a text, also in the forms in which programs commonly print
them. The register belongs to the process and is never written anywhere.

internal/util/known.go is the same code."""

import base64
import bisect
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
_BEFORE, _AFTER = "\0 \t\r\n\"'`=:,;([{<>&@", "\0 \t\r\n\"'`,;)]}<>&@\\"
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
    seen = {value, value.strip(), value.replace("\r\n", "\n"), os.fsencode(value).decode(errors="replace")}
    with _lock:
        if not seen <= _values:
            _values.update(seen)
            _ready = None


def forms(value, coded=True):
    """The ways in which programs commonly print `value`, itself included; without `coded` those that are no base64 or hex."""
    raw = value.encode("utf-8", "surrogateescape")
    quoted = urllib.parse.quote(raw, safe="")
    out = {value, quoted, re.sub("%..", lambda m: m.group().lower(), quoted), quoted.replace("%20", "+"),
           # Python, JavaScript, Go, JavaScript for a whole url
           *(urllib.parse.quote(raw, safe=safe) for safe in ("/", "!'()*", "$&+=:@", ";,/?:@&=+$!*'()#"))}
    for text in (json.dumps(value)[1:-1], json.dumps(value, ensure_ascii=False)[1:-1]):
        out |= {text, text.replace("/", "\\/"), text.replace("&", "\\u0026").replace("<", "\\u003c").replace(">", "\\u003e")}
    for double, single in (("&quot;", "&#x27;"), ("&#34;", "&#39;"), ('"', "'")):
        out.add(html.escape(value, quote=False).replace('"', double).replace("'", single))
    out |= {value.replace("'", "'\\''"), value.replace("'", "'\"'\"'"), re.sub(r'([$"`\\])', r"\\\1", value),
            re.sub(r"([^A-Za-z0-9_@%+=:,./-])", r"\\\1", value), re.sub(r"""([\s!"$&'()*,;<>?\[\\\]^`{|}])""", r"\\\1", value),
            repr(value)[1:-1]}
    out |= {line.strip() for line in value.splitlines() if len(line.strip()) >= 16}   # a key file, line by line
    if coded:
        out |= {raw.hex(), raw.hex().upper()}
    for encode in (base64.standard_b64encode, base64.urlsafe_b64encode) if coded else ():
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
    """(the forms of the long values, the short values, the lines of values that have several, the _probes of the long
    values and the short ones as they stand in decoded bytes)"""
    global _ready
    with _lock:
        if _ready is None:
            found = {f for v in _values if len(v) >= LONG for f in forms(v)}
            order = lambda items: sorted(items, key=lambda v: (-len(v), v))  # noqa: E731  (the longest first)
            as_bytes = lambda items: [v.encode("utf-8", "surrogateescape").decode("latin-1") for v in order(items)]  # noqa: E731
            _ready = (order(found), order(v for v in _values if len(v) < LONG),
                      order({part.strip() for v in _values if len(v.splitlines()) > 1 for part in v.splitlines()
                             if len(part.strip()) >= 4}),
                      _probes(as_bytes({f for v in _values if len(v) >= LONG for f in forms(v, coded=False)})),
                      as_bytes({v for v in _values if 4 <= len(v) < LONG}))   # "=x" stands in many a decoded byte
        return _ready


def _places(text, part):
    at = -1
    while (at := text.find(part, at + 1)) >= 0:
        yield at


def _words(text, short):
    """Where a short value stands as a word of its own.

    shortcut: a value under 8 characters goes only where it is a word of its own, and one under 4 only after
    "=" and when it is not a number: hiding "1" everywhere would leave nothing to read. Upgrade if short secrets
    inside longer words matter."""
    for value in short:
        if len(value) < 4 and value.isdecimal():
            continue
        before = "=" if len(value) < 4 else _BEFORE
        for at in _places(text, value):
            end = at + len(value)
            if (text[at - 1] in before if at else len(value) >= 4) and (end == len(text) or text[end] in _AFTER):
                yield at, end


def _probes(values):
    """Every fourth place of the values: {the 4 characters there: [(value, place)]}"""
    out = {}
    for value in values:
        for i in range(0, len(value) - 3, 4):
            out.setdefault(value[i:i + 4], []).append((value, i))
    return out


def _pieces(text, probes):
    """Where 12 or more characters in a row of a value stand (7 at an end of the text, which can be cut there)."""
    found = {}
    for probe in sorted(probes.keys() & {text[i:i + 4] for i in range(len(text) - 3)}):
        for value, i in probes[probe]:
            seen = found.setdefault(value, [])
            for at in _places(text, probe):
                if any(a <= at and at + 4 <= b for a, b in seen):
                    continue
                a, b, left, right = at, at + 4, i, i + 4
                while a and left and text[a - 1] == value[left - 1]:
                    a, left = a - 1, left - 1
                while b < len(text) and right < len(value) and text[b] == value[right]:
                    b, right = b + 1, right + 1
                if b - a >= min(len(value), 12) or b - a >= 7 and (a < 3 or b > len(text) - 4):
                    seen.append((a, b))
    return [span for seen in found.values() for span in seen]


# What stands between the pieces of one base64 or hex text: a line break written as "\\n", the columns of xxd, od and
# hexdump (offset and characters), and what a log puts in front of each line.
_NOISE = re.compile(r"<redacted>|\\[nrt]")
_BEFORE_DUMP = r"(?:.{0,80}?[^0-9a-z\n])?"
_DUMP = re.compile(r"(?mi)^((?:" + _BEFORE_DUMP + r"[0-9a-f]{6,16}[ \t])?[ \t]*)([0-9a-f]{2,64}(?:[ \t]+[0-9a-f]{2,64})*)([ \t]+[|>].*|[ \t\r]*)$"
                   r"|^((?:" + _BEFORE_DUMP + r"[0-9a-f]{6,16}:)?[ \t]*)([0-9a-f]{2,64}(?: [0-9a-f]{2,64})*)(  .*)$")
_LAST = re.compile(r"(?m)^(.*[^A-Za-z0-9+/_\n-])([A-Za-z0-9+/_-]+[^A-Za-z0-9+/_\n-]*)$")
_BASE64 = re.compile(r"[A-Za-z0-9+/_-]+")
_HEX = re.compile(r"(?ai)\b(?:0?x)?([0-9a-f]+)\b|([0-9a-f]{8,})")
_HEX_GAP = re.compile(r"(?a)[\s:,x\\]*")


def _coded(text, probes, short, layers=2):
    """Where `text` holds a value in base64 or hex, or in that again. All pieces are decoded as one text, from each place
    where a group can begin, so it does not matter what stands before them and where the lines break."""
    blank = _NOISE.sub(lambda m: " \n" if m[0] == "\\n" else " " * len(m[0]), text)
    dump = _DUMP.sub(lambda m: " " * len(m[1] or m[4] or "") + (m[2] or m[5]) + " " * len(m[3] or m[6] or ""), blank)
    in_dump = False
    for view in {blank, dump, _LAST.sub(lambda m: " " * len(m[1]) + m[2], blank)}:
        for pattern, fill, groups in (_BASE64, "A", ((4, 3),)), (_HEX, "0", ((2, 1), (4, 2))):
            found = [m.span(m.lastindex or 0) for m in pattern.finditer(view)]
            for gap in {"", fill * 4 if short else ""}:   # a short value has to be a word: once with a gap between the pieces
                stream, starts, end = "", [], 0
                for a, b in found:
                    if stream and not (fill == "0" and _HEX_GAP.fullmatch(view, end, a)):
                        stream += gap
                    starts.append(len(stream))
                    stream, end = stream + view[a:b], b
                for size, count in groups if len(stream) >= 6 else ():   # characters of a group, and its bytes
                    for skip in range(size):
                        part = stream[skip:] + fill * (-(len(stream) - skip) % size)
                        data = base64.b64decode(part, "-_") if fill == "A" else bytes.fromhex(part)
                        if count == 2:   # od -x and hexdump print the bytes of a number the other way round
                            data = b"".join(data[i:i + 2][::-1] for i in range(0, len(data), 2))
                        data = data.decode("latin-1")
                        for a, b in (*_pieces(data, probes), *_words(data, short), *(_coded(data, probes, short, 1) if layers > 1 else ())):
                            if count == 2:
                                a, b = a // 2 * 2, (b + 1) // 2 * 2
                            ends = []   # the first and the last character that hold a bit of it
                            for at in (a * size // count + skip, (b * size - 1) // count + skip):
                                i = bisect.bisect_right(starts, at) - 1
                                ends.append(min(found[i][0] + at - starts[i], found[i][1] - 1))
                            first, last = ends[0], ends[1] + 1
                            line = (view + "\n").index("\n", last)
                            yield first, line if view[last:line] != blank[last:line] else last   # with the column of characters
                            in_dump = in_dump or view == dump != blank
    if in_dump:   # that column in a first line without its beginning
        yield from _pieces(text, probes)


def _without(text, spans):
    """`text` with REDACTED for the spans; those that overlap go as one."""
    out, end = "", 0
    for a, b in sorted(spans):
        if a >= end:
            out += text[end:a] + REDACTED
        end = max(end, b)
    return out + text[end:]


def hide(text):
    """`text` without the noted values."""
    if not isinstance(text, str) or not text or not _values:
        return text
    found, short, _, probes, plain_short = _compiled()
    text = _without(text, [*_coded(text, probes, plain_short), *((at, at + len(form)) for form in found for at in _places(text, form))])
    return _without(text, _words(text, short))


def hide_tail(text, keep):
    """`hide` for the last `keep` characters of an output that is stored only from some point on: the value that
    was cut there is gone too. The cut comes first, so that what is hidden cannot bring back what was dropped."""
    cut = len(text.encode("utf-8", "replace")) >= keep
    text = text[-keep:]
    if cut:
        start = len(text) - len(text.lstrip("\ufffd"))   # a character that was cut
        head, most = text[start:start + 4], 0
        for form in _compiled()[0] if len(head) == 4 else ():
            at = form.find(head, 1)
            while at > 0:
                if text.startswith(form[at:], start):
                    most = max(most, len(form) - at)
                at = form.find(head, at + 1)
        if most:
            text = REDACTED + text[start + most:]
    return hide(text)


def _without_end(text):
    """`text` without the part of a value at its end."""
    body = text.rstrip("\ufffd")   # a character that was cut
    first = len(body)
    for form in _compiled()[0]:
        at = body.find(form[:4], max(0, len(body) - len(form)))
        while 0 <= at < first:
            if form.startswith(body[at:]):
                first = at
            at = body.find(form[:4], at + 1)
    return body[:first] + REDACTED if first < len(body) else text


def hide_cut(text):
    """`hide` for a text that can end inside a value: the part of the value that is there goes too."""
    return hide(_without_end(text))


def hide_line(line):
    """`hide` for one line of an output, or a piece of a long one: it can begin and end inside a value, or be one
    line of a value that has several."""
    line = _without_end(line)
    line = hide_tail(line, len(line)) if line else line
    for part in _compiled()[2]:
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
