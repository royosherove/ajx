"""The secret values ajx itself handed on, and one way to keep them out of what it records or prints.

A command of the trial runs with the auth profile's variables and may print one (`set -x`, an error that
repeats its arguments); a failed request names its url. ajx knows these values: `note` takes them where
they are read, and `hide` replaces them in a text, also in the forms in which programs commonly print
them. The register belongs to the process and is never written anywhere.

internal/util/known.go is the same code."""

import base64
import bisect
import functools
import itertools
import json
import os
import re
import stat
import subprocess
import threading
import time
import traceback
import urllib.parse

REDACTED = "<redacted>"   # stands in a record for a value ajx resolved
UNREAD = "<redacted: ajx failed as it looked for secrets in this text>"

# Values are printed only for names that are routinely non-secret; anything else shows as hidden.
SHOWN_SUFFIXES = ("_PROFILE", "_REGION", "_LOCATION", "_PROJECT", "_PROJECT_ID", "_SUBSCRIPTION_ID", "_ACCOUNT_ID")
SHOWN_NAMES = ("CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "AWS_PAGER",
               "AWS_DEFAULT_OUTPUT", "LANG", "LC_ALL", "LC_CTYPE", "TZ")
SENSITIVE_HINTS = ("KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "PWD", "CREDENTIAL", "SESSION", "COOKIE", "AUTH",
                   "HEADER", "PRIVATE", "CERT")

LONG = 8      # hidden wherever it stands; a shorter value only as a word of its own
_BEFORE, _AFTER = "\0\a\x1b \t\r\n\"'`=:,;([{<>&@#?", "\0\a\x1b \t\r\n\"'`,;)]}<>&@\\#?"
_COLOUR = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")   # grep --color puts it into a value
_ESCAPE = re.compile(_COLOUR.pattern + r"|\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)|\x1b(?:[ #%()*+./-]+[0-~]|[78=>cDEHM\\])?")   # and what else a terminal is told: a title, a link, `tput sc`
_lock = threading.Lock()
_values = set()
_sure = {}   # those of them whose variable's name says that they are a secret: 2, a password; 1, a key or a token
_ready = None   # what _compiled answers, made when first needed
# Everyday words that a variable can hold: hiding them blanks ordinary output and protects nothing.
_WORDS = ("true", "false", "null", "none", "localhost", "default", "production", "staging", "development")


_TYPED_NAME = re.compile(r"TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|KEY(_|$)|(^|_)(PASS|PWD|PIN|COOKIE)(_|$)")
_TYPED_TOO = re.compile(r"PASSPHRASE|PASSCODE|PSWD|PINCODE|(KEYS?|COOKIES|(^|_)(PASS|PWD|PW|PATS?|JWT|CREDS?|AUTHORIZATION|BEARER)|[A-Z](PASS|PWD|PW))_?[0-9]*$")


def typed_secret(name):
    """Stricter than names_a_secret, for a value typed into the trial file: KEYBOARD and AUTHOR hold no secret."""
    up = name.upper()
    return (_TYPED_NAME.search(up) or _TYPED_TOO.search(up)) is not None and not re.search("(BY|COM)PASS_?[0-9]*$|^OLDPWD$", up)


def typed_value_is_secret(name, value):
    """Is a value that the trial file gives to the variable `name` a secret, or is one in it? The name says so, or the value is an
    address with a sign-in, has a password beside a name (`Password=...;`) or a token behind `Bearer`, or looks random. A commit, a
    digest and an identifier look so too: small letters and digits alone count only in the address of a webhook."""
    up = name.upper()
    if _TYPED_NAME.search(up) and typed_secret(name):
        return True
    # REDIS_AUTH=disabled and SORT_KEYS=created_at are none.
    listed = re.search("(KEYS|COOKIES)_?[0-9]*$", up) and re.fullmatch(r"""[A-Za-z_.,:*+ '"\[\]-]+""", value) and not re.search("(API|ACCESS|PRIVATE|AUTH|SERVICE|SIGNING|ENCRYPTION|MASTER|LICENSE|SSH|DEPLOY)_?KEYS", up)
    if re.search("(AUTH|JWT|COOKIES|KEYS_?[0-9]*)$", up) and len(value) < 12 and _WORD.fullmatch(value) or listed:
        pass
    elif typed_secret(name) or re.search("REDIS.*AUTH$", up) or _SIGN_IN_NAME.search(up) and "://" not in value and (":" in value or not _names(value)):
        return True
    may_be = not _PUBLIC_NAME.search(up) and not re.search("sha[0-9]{3}-", value)
    random = lambda t: may_be and _looks_random(t) and ("hook" in value.lower() or re.search("[A-Z]", t) is not None)  # noqa: E731
    for text in (value.strip(), _decoded(value, 16)):
        if _ORACLE.search(text) or any(not _NO_SIGN_IN.search(m[1]) for pattern in _SIGNED_IN for m in pattern.finditer(text)):
            return True
        text = re.sub(r"\":\s*(-?[0-9][0-9.eE+-]{0,6}|true|false|null)(?=\s*[,}\]])", "\":\"\"", text, flags=re.A)   # {"max_tokens": 100}
        if "@sha256:" not in text and (m := _USER_FIRST.search(text)) and m[1] not in ("npm", "mailto", "jdbc") and (m[3] == "(" or "/" not in m[2] and (m[3] or not _names(m[2]))):
            return True
        # Behind a space it is no "user:password": "app:web;tier:db" is none. And "-parallel=4" is not mysql's -p.
        if not text.startswith("arn:") and any(_secrets_in(" " + re.sub(r"(?a)(^|\s)-p[a-z-]*=\S*", " ", text), 0, 0, random)):
            return True
    return False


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
    if value.lower() in _WORDS or len(value) < LONG and not (names_a_secret(name) or typed_secret(name) or name.upper().endswith("PIN")) \
            and re.fullmatch("[a-z]+|[0-9]+", value):   # CI=1, STAGE=test, PORT=8080
        return
    if value.startswith("/") and "\0" not in value and os.path.exists(value):
        return
    # A command prints it without its line end, a reader makes "\r\n" one, and bytes that are no text become a mark.
    seen = {value, value.strip(), value.replace("\r\n", "\n"), _COLOUR.sub("", value), value.encode(errors="surrogateescape").decode(errors="replace")}
    with _lock:
        sure = 0 if _OTHER_NAME.search(name.upper()) else 2 if _SECRET_NAME.search(name.upper()) or _SIGN_IN_NAME.search(name.upper()) and (":" in value or not _names(value)) else int(typed_secret(name))
        if sure and any(_sure.get(v, 0) < sure for v in seen):
            _sure.update(dict.fromkeys(seen, sure))
            _ready = None
        if not seen <= _values:
            _values.update(seen)
            _ready = None


_sign_ins, _signed_in = {}, set()   # the sign-in files that ajx copies and its copies, each with what the disk said when it was last read; the secrets that were in them
# A name and its text, a text alone, or a name before something else. It fits at each quote, also when the text was cut, so no text is read twice.
_IN_JSON = re.compile(r'"((?:[^"\\]|\\.)*)(?:"[ \t\r\n]*:[ \t\r\n]*"((?:[^"\\]|\\.)*)"?|"([ \t\r\n]*:)?|)', re.S)
# A date, a mail address and a number are no secret, whatever they stand beside.
_NEVER_SECRET = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}([T ][0-9:.,]+ ?(Z|[+-][0-9:]+)?)?|[^\s@:/]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+|[0-9.]+")
_UUID = re.compile("[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}")


def sign_in(file):
    """From now on the secrets in this sign-in file are hidden, also those that a renewal writes into it."""
    _sign_ins.setdefault(str(file), None)


def signed_in():
    """The secrets of the files that sign_in named, old and new. A file is read again when it changed: Codex renews its tokens as it runs."""
    for file, was in list(_sign_ins.items()):
        try:
            info = os.stat(file)
            now = info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns
            if now == was or not stat.S_ISREG(info.st_mode) or info.st_size > 1 << 20:
                continue
            with open(os.open(file, os.O_RDONLY | os.O_NONBLOCK), encoding="utf-8", errors="replace") as source:   # an agent can put a pipe there
                text = source.read(1 << 20)
        except OSError:   # not there, or a container's own user wrote it
            continue
        for name, value, other in _IN_JSON.findall(text):   # no json.loads: it can be read while it is written
            if other or max(len(name), len(value)) > 1 << 16:   # no token is so long
                continue
            name, value = (name, value) if value else ("", name)
            name, value = re.sub("([a-z])([A-Z])", r"\1_\2", _unquoted(name)), _unquoted(value).strip()
            up = name.upper()
            if _OTHER_NAME.search(up) or _PUBLIC_NAME.search(up) or _NEVER_SECRET.fullmatch(value) or len(value) < 12 and _WORD.fullmatch(value) \
                    or not typed_secret(name) and (_UUID.fullmatch(value) or all(len(word) < LONG or _names(word) for word in value.split())):
                continue
            note(name, value, LONG)
            if value in _values:
                _signed_in.add(value)
        if time.time() - info.st_mtime > 1:   # a disk's clock is coarse: a new text can come with the same time
            _sign_ins[file] = now
    return list(_signed_in)


def _never_raises(look):
    """A fault while ajx looks for secrets costs the text, never the attempt. And the text is not shown as it came."""
    @functools.wraps(look)
    def looked(*args, **kwargs):
        try:
            return look(*args, **kwargs)
        except Exception:  # noqa: BLE001
            return UNREAD
    return looked


def forms(value):
    """`value` in base64 and hex: how programs print it so. In all other forms _spelled finds it."""
    raw = value.encode("utf-8", "surrogateescape")
    out = {raw.hex(), raw.hex().upper()}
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


# A program that prints a value puts signs of quoting into it (\, ', ", `, and $ and % twice) or writes a character as a code:
# \n, \303, \xc3, \u00fc of a shell, C, Python and JSON, %C3 of an address, &quot; of a page, and each of them once more for a text
# inside a text. So a value and a text are compared without those signs, once as they stand (bash's `\n` for a quoted n) and
# once with the codes read.
_SIGNS, _AS_SPACE = b"\\'\"$`%", bytes.maketrans(b"+", b" ")
_SIGN = re.compile(b"[" + re.escape(_SIGNS) + b"]")
_CODE = re.compile(rb"(?<!\\)\\+(?:u([dD][89abAB]HH)\\{1,16}u([dD][c-fC-F]HH)|(?:u(HHHH)|U(H{8})|[ux]\{(H{1,6})\})|x(HH|H(?!\Z))|([0-7]{3}|[0-7]{1,2}(?![0-7]|\Z))|([abefnrtvE]))"
                   rb"|%(?:25){0,8}(HH)|&(?=[#aglq])(?:amp;){0,4}(?:#([0-9]{1,7})|#[xX](H{1,6})|(amp|lt|gt|quot|apos));".replace(b"H", b"[0-9a-fA-F]"))
_A_CODE = re.compile(b"(" + re.sub(rb"\((?!\?)", b"(?:", _CODE.pattern) + b")")
_NAMED_CODES = dict(zip((b"a", b"b", b"e", b"E", b"f", b"n", b"r", b"t", b"v", b"amp", b"lt", b"gt", b"quot", b"apos"), (bytes([c]) for c in b"\a\b\x1b\x1b\f\n\r\t\v&<>\"'")))
# What is left of a code that was cut: at the end of a text, and at the start.
_CODE_BEGUN = re.compile(rb"(?<!\\)\\+(?:[uUx]\{?[0-9a-fA-F]{0,7}|[0-7]{0,2})\Z|%(?:25)*[0-9a-fA-F]?\Z|&(?:amp;)*#?[a-z0-9]{0,6}\Z")
_CODE_ENDED = re.compile(rb"[uUx]?\{?[0-9a-fA-F]{1,8}\}?(?:\xef\xbf\xbd)?|[nrtv]|(?:#?[a-z0-9]{0,5};){1,3}")


def _char(m):
    """The bytes that a code stands for, behind the backslashes that are none of its own."""
    kind, said = m.lastindex, m[m.lastindex]
    before = b"\\" * ((len(m[0]) - len(m[0].lstrip(b"\\"))) // 2)
    if kind in (8, 12):
        return before + _NAMED_CODES[said]
    number = int(said, {7: 8, 10: 10}.get(kind, 16))
    if kind in (6, 7, 9):
        return before + bytes([number & 255])
    if kind == 2:   # the two halves of UTF-16
        number += 0x10000 - 0xdc00 + (int(m[1], 16) - 0xd800 << 10)
    return before + chr(number if number < 0x110000 and not 0xd800 <= number < 0xe000 else 0xfffd).encode()


class _Codes(dict):
    """What each code says: a long text has the same few again and again."""
    def __missing__(self, said):
        self[said] = _char(_CODE.match(said + b" "))
        return self[said]


@functools.lru_cache(maxsize=3)   # hide reads a text twice, when it changes nothing in it
def _codes_read(raw):
    """`raw` with its codes read, or None when it has none."""
    if b"\\" not in raw and b"%" not in raw and b"&" not in raw:
        return None
    parts = _A_CODE.split(raw)   # faster than sub with a function
    parts[1::2] = map(_Codes().__getitem__, parts[1::2])
    return b"".join(parts) if len(parts) > 1 else None


_BEFORE_SECRET = re.compile(r"[A-Za-z][A-Za-z0-9+.-]*://([^\s:/@?#]*:(?=\S*@))?|[\w.-]+(?: [\w.-]+)?=|[\w-]+ |\{")   # an address, with its user; settings; a kind of key; JSON

_NAMED_FIRST = re.compile(r"[A-Za-z][A-Za-z0-9+.-]*://[^/?\s]*|[\w.-]+(?: [\w.-]+)?=[\s\S]*")


def _bare(text):
    return text.encode("utf-8", "surrogateescape").translate(_AS_SPACE, _SIGNS)


def _tokens(value, bare):
    """A part that _secrets_in does not know, a token in the path: 8 characters or more, letters and digits. The host, the user and the names of settings are none."""
    first = len(_bare(m[0])) if (m := _NAMED_FIRST.match(value)) else 0
    return [m for m in re.finditer(b"[A-Za-z0-9]{8,}", bare) if m.start() >= first and _MIXED.search(m[0].decode()) and not _PLAIN_BYTES.fullmatch(m[0])]


def _public(value, parts):
    """Where in a value, without the signs, its secret begins, whether that is the password of an address, and how much stands behind its last secret: 0 when no form tells.
    A random key has parts too."""
    bare = _bare
    if not (form := _BEFORE_SECRET.match(value)):
        return 0, False, 0
    tokens = lambda text: _tokens(value, text)  # noqa: E731
    at = min([at for part in parts if (at := bare(value).find(bare(part))) >= 0] + [len(bare(form[0]))] * bool(form[1]), default=0)
    ends = [bare(value).rfind(bare(part)) + len(bare(part)) for part in parts if bare(part) in bare(value)] + [len(bare(value[:value.rfind("@")]))] * bool(form[1])
    behind = len(bare(value)) - max(ends + [m.end() for m in tokens(bare(value))]) if ends else 0
    if form[1] and at == len(bare(form[0])):
        return at, True, behind
    return next((m.start() for m in tokens(bare(value)) if m.start() < at), at), False, behind


def _needles(values, least=LONG):
    """What _spelled looks for: (a value without the signs, the value, those before it, those behind it, how long it has to stand
    there, the first two read backwards, what stands before it). One of nothing but signs is looked for as it is: its first is ""."""
    out = set()

    def add(text, long=0, eaten=b""):
        bare = text.translate(_AS_SPACE, _SIGNS)
        if len(bare) >= (1 if least == LONG else 4):
            out.add((bare, text, text[:len(text) - len(text.lstrip(_SIGNS))], text[len(text.rstrip(_SIGNS)):], long, (b"", b"") if eaten else (bare[::-1], text[::-1]), eaten))
    for value in values:
        raw = value.encode("utf-8", "surrogateescape")
        if least == LONG <= len(value) and not raw.translate(None, _SIGNS):
            out.add((b"", raw, b"", b"", 0, (b"", b""), b""))
        # Which of a value's own signs look like codes to a program? One can read them all, or some.
        read = [_CODE.sub(lambda m: m[0] if m[0][:1] in kept else _char(m), raw + b" ")[:-1] for kept in (b"", b"\\", b"%", b"&", b"\\%", b"\\&", b"%&")]
        for text in {raw, *read, raw.decode("ascii", "replace").encode(), value.encode("latin-1") if max(value, default="") < "\u0100" else raw}:   # bash with LC_ALL=C, JavaScript's \xfc
            add(text, len(raw) if len(text.decode(errors="replace")) < least else 0)   # "%20%20ab" is no "  ab"
            for sign in (b"%", b"\\") if re.search(rb"[^\w.-]", raw) else ():   # one before it takes its first letters for a code: '%fa...%'
                if (m := _CODE.match(sign + text)) and not _SIGN.search(text, 0, m.end() - 1):
                    add(text[m.end() - 1:], eaten=text[:m.end() - 1])
    return sorted(out, key=lambda n: (-len(n[0]), n))


def _placed(passwords):
    """_needles for passwords, each with its user or "", that are hidden only in the place of one, whatever stands around it: before an "@" and behind `scheme://user:`, or
    behind their own user and a ":". No start and no end of one counts."""
    return [(*needle[:4], 0, (b"", _bare(user)), b"") for user, p in sorted(passwords) if _bare(p).strip() for needle in _needles({f":{p}@"}) if not needle[6]]


def _in_place(bare, at, user):
    before = bare[max(at - 300, 0):at]
    return before.endswith(user) if user else _USER_OF.search(before) is not None


_USER_OF = re.compile(rb"//[^\s/:?#]*\Z")
_USER_AND_PASSWORD = re.compile(r"(?:^|://)([^\s:/@?#\"'{]{1,64}):([^\s/]+)@", re.A)


def _has_signs(told, value):
    """Has `told` all the signs that `value` has? "a-b" is no `"a"-"b"`."""
    for sign in _SIGNS:
        if sign in value and told.count(sign) < value.count(sign):
            return False
    return True


def _spelled(raw, needles, start=0, end=0, each=False, broken=False, depth=3):
    """Where the bytes `raw` hold one of `needles`, in any way of quoting. `start`, `end`: they can begin, or end, inside one; that
    many bytes of it are enough. `broken`: a piece of one can stand anywhere, see _parts. `each`: one that stands inside another too. `depth`: how often codes are read, one text inside another."""
    spans, bare = [], raw.translate(_AS_SPACE, _SIGNS)
    hits = [(at, at + len(needle[0]), needle) for needle in needles if needle[0] for at in _places(bare, needle[0])
            if needle[5][0] or needle[6] or _in_place(bare, at, needle[5][1])]
    if depth == 3:
        spans += [(at, at + len(needle[1])) for needle in needles if not needle[0] for at in _places(raw, needle[1])]
    if start and (last := _cut_start(raw, needles, start)):
        hits.append((0, last, None))
    if end:
        hits += _cut_end(raw, needles, end, len(bare))
        for needle in needles:
            hits += [(first, last, (b"", b"", needle[2], b"", 0, None, needle[6])) for first, last, _ in _cut_end(raw, [(*needle[:5], (needle[0], b""), b"")], max(end - len(needle[6]), 1), len(bare))] if needle[6] else []
    signs = lambda: [m.start() - i for i, m in enumerate(_SIGN.finditer(raw))]   # noqa: E731  (how many bytes of `bare` stand before each)
    gone, whole = signs() if hits else [], []
    hits.sort(key=lambda hit: (hit[0], -hit[1]))
    found = 0, 0   # the last one, in `bare`
    for first, last, needle in hits:
        if needle and not each and last <= found[1] and (first > found[0] or not needle[2]) and (last < found[1] or not needle[3]):
            continue   # a part of it
        a, b = first + bisect.bisect_right(gone, first), last + bisect.bisect_right(gone, last - 1)
        if needle is None:   # a cut one
            spans.append((a if first else 0, b if last < len(bare) else len(raw)))
            whole.append((first, last))
            continue
        for sign in reversed(needle[2]):   # the value's own signs before it and behind it
            while a > 0 and raw[a - 1] != sign and raw[a - 1] in _SIGNS:
                a -= 1
            a = a - 1 if a > 0 and raw[a - 1] == sign else -1
        if needle[5] is None and a >= 0:   # a cut one, with a sign before it
            spans.append((a, len(raw), needle))
            continue
        for sign in needle[3]:
            while b < len(raw) and raw[b] != sign and raw[b] in _SIGNS:
                b += 1
            b = b + 1 if b < len(raw) and raw[b] == sign else len(raw) + 1
        if a < 0 or b > len(raw) or len(needle[0]) < len(needle[1]) and not _has_signs(raw[a:b], needle[1]):
            continue
        while a and raw[a - 1] == 92 and not raw[a:a + 1].isalnum():   # the backslash of its first sign
            a -= 1
        if not needle[5][0] and not needle[6]:   # _placed: the ":" and the "@" stay
            a, b = a + 1, b - 1
            if (quote := raw[a:b].lstrip(b"\\")[:1]) not in (b'"', b"'") or quote == needle[1][1:2]:   # {"http://a.test":"admin@example.org"}
                spans.append((a, b))
            continue
        spans.append((a, b, needle))
        if not needle[4] and not needle[6]:   # _as_long takes it
            found = first, last
            whole.append(found)
    if broken and (parts := [*_parts(bare, whole, not start)]):
        gone = gone or signs()
        spans += [(first + bisect.bisect_right(gone, first) if first else 0, last + bisect.bisect_right(gone, last - 1) if last < len(bare) else len(raw)) for first, last in parts]
    told = _codes_read(raw) if depth else None
    if told is not None and (inner := _spelled(told, needles, start, end, each, broken, depth - 1)):
        read, less = [], 0   # each code: where it begins and ends in `told`, and in `raw`
        for m in _CODE.finditer(raw):
            begin = m.start() - less
            less += m.end() - m.start() - len(_char(m))
            read.append((begin, m.end() - less, *m.span()))

        def place(at):
            """From where to where in `raw` the byte `at` of `told` was written."""
            i = bisect.bisect_right(read, (at, len(told) + 1)) - 1
            if i >= 0 and at < read[i][1]:
                return read[i][2:]
            at += read[i][3] - read[i][1] if i >= 0 else 0
            return at, at + 1
        spans += [(place(a)[0] if a else 0, place(b - 1)[1] if b < len(told) else len(raw), *needle) for a, b, *needle in inner]
    return spans if depth < 3 else [s for a, b, *needle in spans for s in _as_long(raw, a, b, *needle)]


_INSIDE = re.compile(rb"(?:[^A-Za-z][A-Za-z]{2,}|[^0-9][0-9]{2,})\Z")   # a word or a number goes on, and it is not the first


_HUMPS = re.compile(b"[A-Za-z]?[a-z]{1,15}(?:[A-Z][a-z]{2,15}){1,5}[0-9]{0,4}")   # newCheckoutFlow


def _known_parts(value, parts):
    """Those of the parts of a value that are secret alone: "x;Server=db", "x sslmode=disable" and "x@host/path" say more than the secret x."""
    return {p for p in parts if p != value and not value.startswith("arn:") and not any(q != p and p.startswith(q) and p[len(q)] in " \t\r\n;&,\"'@" for q in parts)}


def _secret_places(value, parts, known_parts, sure):
    """What _parts asks of a value, for each spelling of it without the signs: it; where its secret begins and ends; whether `scheme://user:` before that tells that it is a
    password; how many bytes of it are a piece: 8, its signs counted; how many bytes before each place are secret and in no everyday word, and the same for words like
    newCheckoutFlow. These two for a piece at an edge, where all from the first secret part to the last counts, and for one in the middle, where only what is known to be
    secret does: a host, a project or an account beside it stands in many an output. The last says whether anything is known to be."""
    all_secret = (sure or value in parts and value != value.lower()) and not (_BEFORE_SECRET.match(value) or "://" in value or value.startswith("arn:"))
    for bare, signs in {needle[0]: len(needle[1]) - len(needle[0]) for needle in _needles({value}, 4) if not needle[6]}.items():
        at, address, behind = _public(value, parts)
        at, end = min(at, len(bare)), max(len(bare) - (len(_bare(value[value.rfind("@"):])) if address else behind), 0)   # a code read is shorter than it
        known = [(m, m + len(part)) for part in {_bare(part) for part in known_parts} if part for m in _places(bare, part)] + [(at, end)] * address
        counts = []
        for spans in [(at, end)], [(0, len(bare))] if all_secret else known:
            secret, odd, humps = (bytearray(len(bare)) for _ in range(3))
            for a, b in spans:
                secret[a:b] = b"\1" * (b - a)
            for m in re.finditer(b"[A-Za-z0-9]+|[!#^~*?|<>]", bare):
                if not _PLAIN_BYTES.fullmatch(m[0]):
                    (humps if _HUMPS.fullmatch(m[0]) else odd)[slice(*m.span())] = secret[slice(*m.span())]
            counts.append(tuple((0, *itertools.accumulate(of)) for of in (odd, humps)))
        yield bare, at, end, address, LONG - (min(signs, 2) if all_secret else 0), *counts, bool(all_secret or known)


_WORD_FIRST, _WORD_LAST = re.compile(b"[A-Za-z0-9]+"), re.compile(rb"[A-Za-z0-9]+\Z")


_PORT = re.compile(b"[0-9]{1,5}")


def _plain(m):
    """How long the word is, when it is an everyday one."""
    return len(m[0]) if m and _PLAIN_BYTES.fullmatch(m[0]) else 0


def _parts(bare, whole, begins):
    """Where a piece of a secret stands, at an edge or in the middle: a command cut its output, or was stopped, and other text stands beside it. 8 characters in a row are
    enough, or 4 at the start of the output (`begins`) or when a line ends behind the start of a value; 4 of them in words that are not everyday ones (`postgres`, `shop-app1`). Words
    alone count in an address, where `scheme://user:` or `@host` beside them tells that they are the password (see _placed too), and when 8 characters or more are cut inside a word that
    is not the first, or the last at the start of the output (`correct-horse-bat`). A whole value without its own signs is one too. What stands in a value beside its secret does not count, and neither does what is hidden anyway."""
    known, seeds = _compiled()[-1]
    done, covered, whole = {}, {}, sorted(whole)
    reach = [0, *itertools.accumulate((to for _, to in whole), max)]   # how far those go that begin before a place
    for at, which, i in sorted((at, *place) for four in seeds.keys() & {bare[i:i + 4] for i in range(len(bare) - 3)} for at in _places(bare, four) for place in seeds[four]):
        if at < done.get((which, at - i), 0) or at + 4 <= covered.get(which, 0):   # a value can repeat itself
            continue
        value, first, last, address, enough, edge, middle, says_so = known[which]
        a, b, j = at, at + 4, i + 4
        while a and i and bare[a - 1] == value[i - 1]:
            a, i = a - 1, i - 1
        while b < len(bare) and j < len(value) and bare[b] == value[j]:
            b, j = b + 1, j + 1
        done[which, a - i] = b
        if i == 0 and b == len(bare) and j < len(value) or not (says_so or i == 0 or begins and a == 0 and j == len(value)):
            continue
        if reach[bisect.bisect_left(whole, (a + max(first - i, 0) + 1,))] >= b - max(j - last, 0):
            covered[which] = b
            continue
        front, long = begins and a == 0 and j == len(value), j - i >= enough   # front: the output begins inside the value
        odd, humps = edge if i == 0 or front else middle
        lone = b < len(bare) and bare[a:b + 1].isalpha()   # `test` in tests
        line_end = bare[b:b + 1] in (b"\r", b"\n")
        in_word = bare[max(a - 1, 0):a].isalnum()
        # What is there of the first and of the last word can be an everyday one, `test` of test7Kq2x, but not when it begins inside a word.
        inside = front or long and value[max(i - 1, 0):i].isalnum()
        c = i if inside else i + _plain(_WORD_FIRST.match(bare, a, b))
        d = j if inside and (front or bare[a:b].isalnum()) else j - _plain(_WORD_LAST.search(bare, a, b))
        count = odd[max(c, d)] - odd[c] + (humps[max(c, d)] - humps[c] if i == 0 or not value[i:i + 1].isupper() and not in_word else 0)
        begin = c
        for f, t in itertools.islice(whole, bisect.bisect_left(whole, (a,)), None):   # what is hidden in it anyway
            if f >= b or says_so:
                break
            x, y = min(max(i + f - a, begin), d), min(i + t - a, d)
            count, begin = count - max(odd[y] - odd[x], 0), max(begin, y)
        number = i > 0 and not front and bare[a:b].isdigit()   # 123456789, 00000000: they stand in many an output
        if i == 0 and j == len(value) and long and says_so or not number and count >= (1 if says_so and (front or i == 0) else 3) and (long or j == len(value) and (front or line_end and not in_word) and not lone or i == 0 and line_end) \
                or address and (long and i <= value.rfind(b"/", 0, max(first - 1, 0)) < first < j and (j < last or j == last and not bare[b:b + 1].isalnum() and not _PORT.fullmatch(value, first, last)) or long and first < i <= last - 4 and last < j == len(value) and bare[a:a + last - i] != value[:first - 1].rpartition(b"/")[2]) \
                or i == 0 and j >= LONG and not bare[b:b + 1].isalnum() and _INSIDE.search(value[first:j + 1]) \
                or front and i and last - i >= LONG and _INSIDE.search(value[i - 1:last][::-1]):
            covered[which] = b
            yield a, b


def _as_long(raw, a, b, needle=None):
    """The span, when it is what `needle` asks for: as long as that, and with what a sign before it took for a code."""
    if needle and needle[6]:
        if not raw.endswith(needle[6], 0, a):
            return
        a -= len(needle[6])
    if not needle or b - a >= needle[4]:
        yield a, b


def _spelled_in(text, needles, start=0, end=0, each=False, broken=False):
    """_spelled, for a text."""
    try:
        raw = text.encode(errors="surrogateescape")
    except UnicodeEncodeError:   # half a letter of UTF-16
        raw = re.sub("[\ud800-\udfff]", "?", text).encode()
    spans = _spelled(raw, needles, start, end, each, broken)
    if len(raw) == len(text):
        return spans
    places, at, count = {}, 0, 0
    for to in sorted({to for span in spans for to in span}):
        count += len(raw[at:to].decode(errors="surrogateescape"))
        places[to], at = count, to
    return [(places[a], places[b]) for a, b in spans]


# A secret inside a value. The names beside one: those that say so, those that often do, and what is none of them.
_NAMED = re.compile(r"([A-Za-z0-9_.-]{2,60})[\"']?[ \t]{0,9}[:=>]{1,2}[ \t]{0,9}(\"(?:[^\"\\]|\\[\s\S])*\"|'[^']*')?")
_SECRET_NAME = re.compile(r"PASS|PWD|PSWD|SECRET|CREDENTIAL|REDIS.*AUTH$|(^|_)PW$")
_MAYBE_NAME = re.compile(r"TOKEN|JWT|KEY([_0-9]|$)|(^|_)(PAT|COOKIE|AUTH|AUTHORIZATION|SIG|SIGNATURE|SID)$")
_OTHER_NAME = re.compile(r"(NAMES?|HOSTS?|SCOPES?|CMD|COMMAND|FROM|HINT|PROMPT|POLICY|FILE|PATH|TYPE|URL|URI|ENDPOINT|KEY_?ID|USER|TOKENIZER|PREFIX|ALGORITHM|METHOD|ARN)$|PASSIVE|PASSENGER|BYPASS|COMPASS|TOKENIZER_")
_SIGN_IN_NAME = re.compile("(AUTH|LOGIN|CREDS?)$")
_NO_PASSWORD = re.compile(r"^[{\[]\s*[\"{\[]|://|\n|^[A-Za-z0-9_.-]+=[^;, ]*[;, ][A-Za-z0-9_.-]+=", re.A)   # JSON, an address, settings
_PLACE = re.compile(r"^(~?/|[a-z_-]+:/[^/@]+/|\.\.?/|file:|vault:|arn:|projects/)[^@]*$|^([^@/#]*[^@/#0-9][/#][^@]*|[^@/#]*)\.(json|ya?ml|sh|txt|pem|key|env|ini|conf|py|js)$")   # where a secret is kept
_PGPASS = re.compile(r"(?m)^[^:\s]+:(?:[0-9]+|\*):[^:\s]*:[^:\s]*:(\S+)$", re.A)
_PUBLIC_NAME = re.compile(r"(^|_)(USER|USERNAME|UID|ID|DB|DBNAME|DATABASE|CATALOG|HOST|SERVER)$")
_WITH_WORD = re.compile(r"(?i)(?:^|[\s:=,;\"'])(--?[a-z-]*(?:pass|password|passwd|token|secret|key)|-[apu]|--user|bearer|basic|token|bot|apikey|password|passwd)[ \t]+[\"']?([^\s\"',;]+)", re.A)
_ADDRESS = re.compile(r"(?:[A-Za-z][A-Za-z0-9+.-]{0,20}://|^)([^:/?#\s\"']*)(:?)", re.A)
_SIGNED_IN = (re.compile(r"[A-Za-z][A-Za-z0-9+.-]{0,20}://[^:/?#\s\"'@]*:([^\s\"'<>]+)@", re.A), re.compile(r"^[A-Za-z][A-Za-z0-9+.-]{0,20}://[^:/?#\s\"'@]*:([^\r\n]+)@", re.A))
_NO_SIGN_IN = re.compile(r"^([0-9]{1,5}[/?#,\s]|\s)", re.A)   # a port
_USER_FIRST = re.compile(r"^([^:/@\s\"'{]{1,64}):(\S+)@[A-Za-z0-9.-]*(\(|:[0-9]|/|$)", re.A)   # app:x@tcp(db:3306)/shop
_ORACLE = re.compile(r"(?:^|\s)(?:jdbc:oracle:[a-z]+:[^/@\s]*/(\S+)@|[^/:@\s]+/(\S+)@//)", re.A)   # scott/x@//db:1521/XE
_PAIR = re.compile(r"^[^:/\s\"'{]{1,64}:([^/\s]\S{3,})$", re.A)
_ADDRESS_ENDS = (re.compile(r"[\s\"'<>\\]|[A-Za-z][A-Za-z0-9+.-]{0,20}://", re.A), re.compile(r"[\r\n]|[A-Za-z][A-Za-z0-9+.-]{0,20}://", re.A))
_VALUE_ENDS = (re.compile(r"[ \t\r\n;&,\"'\\<>)}\]]"), re.compile(r"[ \t\r\n;]"), re.compile(r"[\r\n;&]"), re.compile(r"[\r\n]"))
_KEY_BLOCK = re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY[A-Z ]*-----([^-]+)")
_QUOTED = re.compile(r"\\[\s\S]|\"((?:[^\"\\]|\\[\s\S])*)\"|'([^']*)'")
_MIXED = re.compile("[A-Za-z].*[0-9]|[0-9].*[A-Za-z]")
# A word, and what looks like the name of something: app-1, 1.25-alpine, hunter22, RSA_2048.
_WORD = re.compile("[A-Z]?[a-z]+|[A-Z]+")
_WORDS_OF_A_NAME = re.compile("[a-z]{0,19}(?:[A-Z][a-z]+)?(?:[A-Z][a-z]{2,}|Id|Db)*[A-Z]{0,4}[0-9]{0,4}|[A-Z]+[0-9]{0,4}|[0-9]{1,14}[A-Za-z]?")
_NAME = re.compile("(?:[A-Z]?[a-z]+|[A-Z]+)[0-9]{0,4}|[a-z0-9]+(?:[._-][a-z0-9]+)+|[A-Z0-9]+(?:[._-][A-Z0-9]+)+")


def _unquoted(text):
    """What a JSON text says, or it as it stands."""
    try:
        return json.loads(f'"{text}"').encode("utf-16", "surrogatepass").decode("utf-16", "replace")
    except ValueError:
        return text


def _decoded(text, least):
    """The text that `text` holds in base64, or ""."""
    text = "".join(text.split()).rstrip("=").replace("-", "+").replace("_", "/")
    try:
        out = base64.b64decode(text + "=" * (-len(text) % 4), validate=True).decode() if len(text) >= least else ""
    except ValueError:
        return ""
    return out if re.fullmatch(r"[^\x00-\x08\x0b-\x1f\x7f]*", out) else ""


def _before(text, at, end, last=None):
    """`text` from `at` to the first match of `end`."""
    m = end.search(text, at) if last is None else end.search(text, at, last)
    return text[at:m.start() if m else last]


def _names(text):
    """Is it made of names only: path/to/createApp, 1.25-alpine, us-east-1:123456789012:OrdersQueue?"""
    return all(map(_WORDS_OF_A_NAME.fullmatch, re.split(r"[/._:@+~,\\-]", text)))


def _halves(password):
    """What psql, redis-cli and others print of a password with a raw sign in it. What stands first can be the user."""
    if len(password.encode(errors="replace")) > 100:   # no password; and each piece costs time
        return set()
    signs = [m.start() for m in re.finditer(r"(?a)[/@?#,=;'\s]", password)][:20]
    out = {part for at in signs for part in (password[:at], password[at + 1:])}
    for i, piece in enumerate(re.split(r"(?a)[/@?#,=;'\s]", password, maxsplit=20)):
        out |= {piece, *piece.split(":")[i == 0:]}
    return {p for p in out if not re.search("[(]|=[^=]", p)}


def _looks_random(text):
    """12 or more letters and digits in a row, large and small ones mixed with digits, and 8 of them in no word; or 24 when all letters are small."""
    return any(len(run) >= 24 and len(re.findall("[a-z][0-9]", run)) >= 3 or len(re.sub("[A-Z]?[a-z]{3,}", "", run)) >= 8 and re.search("[a-z]", run) and re.search("[A-Z]", run) and re.search("[0-9][A-Za-z]", run) for run in re.findall("[A-Za-z0-9]{12,}", text))


def _secrets_in(value, sure, deeper=2, random=_looks_random, passwords=None):
    """(the parts of a value that are a secret of their own, those that are hidden only as a word): the password of an address,
    of "user:password" or beside a name that says so, a token behind "Bearer", and what looks random. psql and redis-cli print it
    alone, or what stands before or behind a raw "/" or "@" in it, when they cannot read an address. `sure`: the name of
    the variable says that the value is a secret. `passwords` takes them all, also those that are left out: for _placed.

    shortcut: a part that is a short word, or the user, the host or the database too, stays readable outside an address: to hide
    "postgres" would blank ordinary output, and one under 8 characters is not looked for in base64 and hex, which is slow. Upgrade
    if ajx can tell where else in an output a password stands."""
    if (place := bool(_PLACE.search(value)) and _names(value.replace("#", "/"))):
        sure = min(sure, 1)
    parts, maybe, public = set(), {t for t in re.findall("[A-Za-z0-9_-]{12,}", re.sub("//[a-z0-9.-]+|sha256:[0-9a-f]+", " ", value)) if random(t)}, set()
    inner = [t for both in _QUOTED.findall(value) for t in both if "\\" in t or "://" in t]
    room = 1 << 16   # one value can have a thousand names, and one name a long key
    for text in (value, *map(_unquoted, inner), *([_unquoted(value)] if '\\"' in value else ())):
        for m in _ADDRESS.finditer(text):
            password, at, behind = _before(text, m.end(), _ADDRESS_ENDS[m.start() == 0]).rpartition("@")
            user, scheme = m[1], m.start(1) > m.start()
            if scheme and "@" in user + at and len(first := user.split("@")[0]) >= 16 and "." not in first and _MIXED.search(first):
                maybe.add(first)   # a token in the place of the user
            elif scheme or at and m[2]:
                public.add(user)
            if not at or not m[2] or "@sha256:" in text or re.match("[0-9]{1,5}/", password) or not scheme and (password.endswith(":") or password[:1] in ("", "@") or user in ("npm", "mailto", "jdbc")):
                continue
            if scheme or ")/" in behind:
                public.update(re.split("[/?:,]", behind))
            first, more, _ = re.split("[/?#]", password + at, maxsplit=1)[0].rpartition("@")   # where the standard ends it
            pieces = re.split(r"(?a)[/?#@:,'\s]", password, maxsplit=20)
            parts |= {first, password, password[len(pieces[0]) + 1:], re.split("[/?#@:,][^/?#@:,]*$", password)[0] if len(pieces) > 1 else "",
                      *(p for p in pieces if not more or "." not in p or first == password)}   # one with a dot can be the host
            if not more or "." not in password or first == password:
                parts |= _halves(password)
        for m in _NAMED.finditer(text):
            name = re.sub("[-.]", "_", re.sub("([a-z])([A-Z])", r"\1_\2", m[1])).upper()
            says_so = _SECRET_NAME.search(name)
            if text.startswith("arn:"):
                break
            if _PUBLIC_NAME.search(name):
                public.add(m[2][1:-1] if m[2] else _before(text, m.end(), _VALUE_ENDS[0]))
            elif (says_so or _MAYBE_NAME.search(name)) and not _OTHER_NAME.search(name):
                found = {m[2][1:-1], _unquoted(m[2][1:-1])} if m[2] else {_before(text, m.end(), _VALUE_ENDS[0], None if room > 0 else m.end() + 256),
                         *(_before(text, m.end(), end, m.end() + 256) for end in _VALUE_ENDS[1:4 if says_so else 2])}
                room -= sum(map(len, found))
                (parts if says_so else maybe).update(p for p in found if says_so or not _names(p))
                for p in found if says_so and not place else ():   # libpq: up to the next name
                    more = re.search(r"[ \t][^\s=;]+=", p)
                    parts |= _halves(p if m[2] or text.startswith(";", m.end() + len(p)) else p[:more.start()] if more else p.split(" ")[0])
        maybe.update(re.findall(r"(?a)(?:^|\s)-p(\S+)", text))   # mysql
        for word, part in _WITH_WORD.findall(text):
            (parts if "pass" in word.lower() else maybe).update({part, *(_halves(part) if "pass" in word.lower() else ())})
            if word in ("-u", "--user"):
                parts.update(_PAIR.findall(part))
    parts.update(_PGPASS.findall(value))
    for part in filter(None, itertools.chain(*_ORACLE.findall(value))):
        parts |= {part, *_halves(part)}
    if sure == 2 and not _NO_PASSWORD.search(value):
        parts |= _halves(value)
    # What a shell and others print of it: a half that looks like no name.
    halves = {p for part in (*parts, *maybe, *([value] if sure else ())) if not re.search(r"(?a)[\s{]|://", part) and not _names(part)
              for signs in ("[/@?#:]", r"%[0-9A-Fa-f]{2}|[^\w.-]") for p in re.split(signs, part, maxsplit=20, flags=re.A)}
    if (m := _PAIR.search(value)) and "@sha256:" not in value and not value.startswith("arn:") and (sure or not _names(m[1]) and not m[1].startswith("sha-") or re.fullmatch("[a-z]+[0-9]{2,4}", m[1])):
        parts |= {m[1], *(_halves(m[1]) if sure == 2 and "://" not in value else ()), *(p for p in _halves(value) if "://" not in value and not _names(p))}
    found = parts | maybe
    for _ in range(6):   # host:port:database:user:password
        found = {m[1] for m in map(_PAIR.search, found) if m}
        maybe |= found
    if passwords is not None:
        passwords |= {p for part in parts | maybe for p in (part, urllib.parse.unquote(part))}
    anywhere, words = set(), set()
    for text in {_decoded(value, 16), *(_decoded(p, 8) for p in parts | maybe)} - {""} if deeper else ():   # a key file in base64, "Basic", what docker keeps
        parts.add(text)
        for all_of_them, found in zip((anywhere, words), _secrets_in(text, 2, deeper - 1, passwords=passwords)):
            all_of_them |= found
    for given in (parts, maybe, halves):
        for part in {p.strip() for part in given for p in (part, part.rstrip("="), part.strip("{}"), re.sub(r"\\(.)", r"\1", part), urllib.parse.unquote(part))} - public:
            size = len(part)
            if given is maybe and _names(part) or given is halves and _NAME.fullmatch(part):
                continue
            if size < 4 or part.lower() in _WORDS or "://" in part or size < 12 and _WORD.fullmatch(part) or size < LONG and re.fullmatch("[0-9]+", part) \
                    or size < 6 and re.fullmatch("[A-Za-z0-9._-]+", part) or part.startswith("/") and "\0" not in part and os.path.exists(part):
                continue
            if size >= LONG and not (size < 20 and _NAME.fullmatch(part)):
                anywhere.add(part)
            else:
                words.add(part)
    return anywhere, words


def _percent(value):
    upper = urllib.parse.quote(value.encode("utf-8", "surrogateescape"), safe="")
    return upper, re.sub("%..", lambda m: m[0].lower(), upper)


def _compiled():
    """What _spelled looks for of the long values, with their base64 and hex; the short values, those of them that _spelled leaves out, and what it looks for of the others; the lines
    of values that have several; the _probes of the long values and the short ones as they stand in decoded bytes; the _probes
    of private keys, whose lines can be broken anew; the first without base64 and hex; what a decoded text can hold in quotes; and where
    in a value its first secret part begins, whether the form says that it is a password, and how much stands behind the last, without the signs."""
    global _ready
    with _lock:
        if _ready is None:
            whole = [v for v in _values if len(v) >= LONG]
            passwords = {v for v in _values if len(v) < LONG and _sure.get(v) == 2}
            inside = [_secrets_in(v, _sure.get(v, 0), passwords=passwords) for v in whole]
            parts, words = (set().union(*(one[i] for one in inside)) for i in (0, 1))
            known = [_known_parts(v, set().union(*one)) for v, one in zip(whole, inside)]
            long = {v for v in _values if len(v) >= LONG}
            coded = {f for v in long | {v for v in parts if '"' in v and "\n" not in v and len(v) < 200} for f in forms(v)}
            inner = {part for v in _values | parts | words if len(v) >= LONG for part in (v, *(p for pattern in _SIGN_IN for p in pattern.findall(v)))}
            values = inner
            # A piece of 12 characters is hidden too, where base64 or hex breaks off: also of these forms.
            inner = inner | {form for v in inner if re.search(r"(?a)[^\w.-]", v) for form in (json.dumps(v)[1:-1], json.dumps(v, ensure_ascii=False)[1:-1], *_percent(v))}
            plain = long | parts | {line.strip() for v in long | parts for line in v.splitlines() if len(line.strip()) >= 16}   # a key file, line by line
            values |= plain
            order = lambda items: sorted(items, key=lambda v: (-len(v), v))  # noqa: E731  (the longest first)
            as_bytes = lambda items: [v.encode("utf-8", "surrogateescape").decode("latin-1") for v in order(items)]  # noqa: E731
            short = {v for v in _values if len(v) < LONG} | words
            placed = _placed({("", p) for p in passwords - parts} | {(m[1], m[2]) for v in _values if "@sha256:" not in v for m in _USER_AND_PASSWORD.finditer(v) if m[1] not in ("npm", "mailto")})
            _ready = (_needles(plain | coded) + placed, order(short), order({v for v in short if len(v.encode(errors="replace").translate(None, _SIGNS)) < 4}), _needles(short, 4),
                      _needles({part.strip() for v in _values | parts if len(v.splitlines()) > 1 for part in v.splitlines()}),
                      _probes(as_bytes(inner)),
                      as_bytes({v for v in _values if 4 <= len(v) < LONG}),   # "=x" stands in many a decoded byte
                      _probes({re.sub(r"(?m)^[A-Za-z-]+:.*$|[\s\\]", "", re.sub(r"\\[nr]", "\n", body)) for v in _values | parts for body in _KEY_BLOCK.findall(v)}),
                      _needles(plain) + placed, _needles({v for v in values if re.search(r"(?a)[^\w.-]", v)}) + placed,
                      _seeds(sorted(one for v, inner, alone, sure in (*((v, set().union(*one), alone, _sure.get(v, 0)) for v, one, alone in zip(whole, inside, known)), *((v, (), (), int(v in alone)) for alone in [set().union(*known)] for v in (plain | words) - _values), *((v, (), (), _sure.get(v, 0)) for v in _values if len(v) < LONG)) if len(v) > 4 for one in _secret_places(v, inner, alone, sure))))
        return _ready


def _places(text, part):
    at = -1
    while (at := text.find(part, at + 1)) >= 0:
        yield at


def _words(text, short, quoted=(), start=0, end=0, broken=False):
    """Where a short value stands as a word of its own. `quoted`: those that _spelled looks for. `start`, `end`, `broken`: as there.

    shortcut: a value under 8 characters goes only where it is a word of its own, and one under 4 only after
    "=" and when it is not a number: hiding "1" everywhere would leave nothing to read. Upgrade if short secrets
    inside longer words matter."""
    for value in short:
        if len(value) < 4 and value.isdecimal():
            continue
        before = "=" if len(value) < 4 else _BEFORE
        for at in _places(text, value):
            if _is_word(text, at, at + len(value), before):
                yield at, at + len(value)
    for at, end in _spelled_in(text, quoted, start, end, True, broken) if quoted else ():
        while at and text[at - 1] == "\\" and "\\" in text[at:end]:   # bash's \a\b
            at -= 1
        if _is_word(text, at, end, _BEFORE):
            yield at, end


def _is_word(text, at, end, before):
    return (text[at - 1] in before or before is _BEFORE and text[max(at - 2, 0):at] == "//" if at else before is _BEFORE) \
        and bool(re.match(r"[:.]?([ \n]|$)|:[0-9<]", text[end:end + 2]) or text[end] in _AFTER)


# What many values hold and what is no secret: harmless base64 holds it too. The BEGIN line and what each RSA key begins
# with, the header of a JWT, a kind of key, the names and Google's addresses in a JSON file, a scheme, a host with a path of
# small letters. A part of a host with a digit or a capital and more than 12 characters can be a secret, and so can what
# stands before an "@".
_HOST = r"(?:(?:[A-Za-z0-9-]{1,12}|[a-z-]{1,30}[0-9]{0,3})\.){1,9}[A-Za-z]{2,11}(?::[0-9]{1,5})?(?:\\?/[a-z_.-]{1,30}){0,9}/?"
_PUBLIC = [re.compile(part, re.A) for part in (
    r"(-----(?:BEGIN|END)(?:[A-Z0-9+]|\\? |%20)+-----|MII[A-Za-z0-9+/]{2,11}ANBgkqhkiG9w0BAQEFAA|^eyJ(?:hbGci|0eXAi|raWQi)[A-Za-z0-9_-]*\."
    r"|^sk-ant-[a-z]+[0-9]+-|(?:^|\n)[A-Za-z_]{1,40}=|service_account|googleapis\.com|https://[a-z0-9]{1,11}\.google(?:apis)?\.com/[a-z0-9/]{0,24}"
    r"|[\s,{\\]{0,40}\"(?:[A-Za-z_.-]|x509){1,40}\\?\"[\s\\]{0,9}:[\s\\]{0,9}\"?|[a-z][a-z0-9+.-]{0,11}(?::|%3[Aa])(?:\\?/|%2[Ff]){2})",
    r"(?:\\?/|%2[Ff]){2}(" + _HOST + r")(?:[^A-Za-z0-9@.-]|$)", r"(?:/|%2[Ff])[^\s\";]{0,400}((?:@|%40)" + _HOST + r")(?:[^A-Za-z0-9@.-]|$)")]
# The sign-in of an address, or its password; a password in a JSON file. Looked for on their own too.
_SIGN_IN = (re.compile(r"(?s)^[a-z][a-z0-9+.-]*://(?:[^:/@\s]*:)?(.{8,})@[^@]*$"),
            re.compile(r"(?i)(?:pass|secret|token|key)[a-z_]{0,20}\"\s{0,9}:\s{0,9}\"([^\"\\]{8,200})\"", re.A))


def _probes(values):
    """(the values, each with how many of its characters before a place are no space and not public; every fourth place of them:
    {the 4 characters there: [(which value, place)]}, of the same 4 the first eight)"""
    known, out = [], {}
    for value in sorted(values):
        counts = [c != " " for c in value]
        for m in (m for pattern in _PUBLIC for m in pattern.finditer(value)):
            counts[m.start(1):m.end(1)] = [False] * len(m[1])
        counts, seen = [0, *itertools.accumulate(counts)], {}
        if counts[-1] < 4:
            continue
        public = counts[-1] < LONG   # nothing much else in it: only the whole of it is looked for
        for i in range(0, len(value) - 3, 4):
            four = value[i:i + 4]
            seen[four] = seen.get(four, 0) + 1
            if seen[four] <= 8 and (public or counts[i] < counts[i + 4]):
                out.setdefault(four, []).append((len(known), i))
        known.append((value, counts))
    return known, out


def _seeds(known):
    """(what _parts looks for, {4 bytes of a secret: [(which, where in it)], of the same 4 the first eight}): every fourth place, and the last."""
    out = {}
    for which, (value, first, last, address, _, (odd, humps), *_) in enumerate(known):
        for i in sorted({*range(0, len(value) - 3, 4), len(value) - 4}):
            if odd[i + 4] > odd[i] or humps[i + 4] > humps[i] or address and first - 4 < i < last or i in (0, len(value) - 4):
                there = out.setdefault(value[i:i + 4], [])
                if sum(one == which for one, _ in there) < 8:
                    there.append((which, i))
    return known, out


def _pieces(text, probes):
    """Where a whole value stands, or 12 or more characters in a row of one, or 7 at an end of the text that cuts it. Spaces
    and what is public do not count."""
    (known, places), found, seen = probes, [], {}
    there = places.keys() & {text[i:i + 4] for i in range(len(text) - 3)}
    for at, which, i in sorted((at, *place) for four in there for at in _places(text, four) for place in places[four]):
        covered = seen.setdefault(which, bytearray(len(text)))
        if covered[at] and covered[at + 3]:
            continue
        (value, counts), a, b, left, right = known[which], at, at + 4, i, i + 4
        while a and left and text[a - 1] == value[left - 1]:
            a, left = a - 1, left - 1
        while b < len(text) and right < len(value) and text[b] == value[right]:
            b, right = b + 1, right + 1
        size = counts[right] - counts[left]
        if b - a == len(value) or size >= 12 or size >= 7 and (a < 3 and left or b > len(text) - 4 and right < len(value)):
            covered[a:b] = b"\1" * (b - a)
            found.append((a, b))
    return found


# What stands between the pieces of one base64 or hex text: a line break written as "\\n", the columns of xxd, od, hexdump,
# curl --trace and the like (offset and characters), and what a log puts in front of each line or behind it.
_NOISE = re.compile(r"<redacted>|\\[nrt]")
_CODED_SIGN = re.compile(r"(?:%(?:25)*|\\u00)(2[bB]|2[fF]|3[dD])|\\/")   # a "+", "/" or "=" of base64
_OFFSET = r"(?:.{0,200}?[^0-9a-z\n])??(?:0x)?[0-9a-f]{4,16}"
_DUMPS = (re.compile(r"(?mi)^((?:" + _OFFSET + r"[ \t])?[ \t]*)([0-9a-f]{2,64}(?:[ \t]+[0-9a-f]{2,64})*)([ \t]+[|>].*|[ \t\r]*)$"),
          re.compile(r"(?mi)^((?:" + _OFFSET + r":)?[ \t]*)([0-9a-f]{2,64}(?: [0-9a-f]{2,64})*)(  .*)$"),
          re.compile(r"(?mi)^(" + _OFFSET + r"(?::|[ \t]-)?[ \t]+)((?:[0-9a-f]{2}[ \t-]{1,2}){1,16})(.*)$"))
_BASE64, _BASE64_END = re.compile(r"[A-Za-z0-9+/_-]+"), re.compile(r"[A-Za-z0-9+/_-]+=*")
_HEX = re.compile(r"(?ai)\b(?:0?x)?([0-9a-f]+)\b|([0-9a-f]{8,})")
_NUMBER = range(4, 17, 2)   # the digits of a number of two to eight bytes
_HEX_GAP = re.compile(r"(?a)[\s:,x\\-]*")


def _column(text):
    """`text` with one piece of base64 of each line: the longest that the lines around it do not have too, or for a short
    rest the one below the piece before."""
    out, column, sign, found = [], 0, "", []
    for line in text.split("\n"):
        before, sign = sign, line[:1]
        if sign in ("+", "-") and before in ("+", "-", " "):   # git diff
            line = " " + line[1:]
        found.append((line, {(m.start(), m[0]) for m in _BASE64_END.finditer(line)}))
    for i, (line, pieces) in enumerate(found):
        around = (found[i - 1][1] if i else set()) | (found[i + 1][1] if i + 1 < len(found) else set())
        own = sorted(pieces - around) or [(0, "")]
        a, piece = max(own, key=lambda m: len(m[1]))
        if len(piece) < 16:
            a, piece = next((m for m in own if m[0] == column), (a, piece))
        column = a
        out.append(" " * a + piece + " " * (len(line) - a - len(piece)))
    return "\n".join(out)


def _coded(text, probes, short, quoted, cut, layers=2):
    """Where `text` holds a value in base64 or hex, or in that again. All pieces are decoded as one text, from each place
    where a group can begin, so it does not matter what stands before them and where the lines break."""
    blank = _NOISE.sub(lambda m: " \n" if m[0] == "\\n" else " " * len(m[0]), text)
    dumps = {pattern.sub(lambda m: " " * len(m[1]) + m[2] + " " * len(m[3]), blank) for pattern in _DUMPS} - {blank}
    in_dump, signs = False, blank if not any(begin in blank for begin in ("%2", "%3", "\\/", "\\u00")) else _CODED_SIGN.sub(lambda m: " " * (len(m[0]) - 1) + {"2b": "+", "3d": " "}.get((m[1] or "/").lower(), "/"), blank)
    for view in {blank, *dumps, _column(_NOISE.sub(lambda m: " " * len(m[0]), text)) if "\n" in text else blank, signs}:
        # characters of a group, and its bytes; od -x, hexdump and xxd -e print the bytes of a number the other way round
        for pattern, fill, size, count, turned in (_BASE64, "A", 4, 3, False), (_HEX, "0", 2, 1, False), (_HEX, "0", 2, 1, True):
            if fill == "0" and view is signs is not blank:
                continue
            found = [m.span(m.lastindex or 0) for m in pattern.finditer(view)]
            longest, whole = (max((b - a for a, b in found), default=0), sum(b - a for a, b in found))
            # A short value has to be a word: also with a gap between the pieces, and between those of a row of hex.
            for gap, rows in (("", True), (fill * 4, True), (fill * 4, False))[:3 if short and size == 2 else 2 if short and longest > 5 else 1] if whole > 5 else ():
                stream, starts, end = "", [], 0
                for a, b in found:
                    if stream and not (rows and fill == "0" and _HEX_GAP.fullmatch(view, end, a)):
                        stream += gap
                    starts.append(len(stream))
                    piece, end = view[a:b], b
                    if turned and len(piece) in _NUMBER:
                        piece = "".join(piece[i:i + 2] for i in range(len(piece) - 2, -1, -2))
                    stream += piece
                for skip in range(size):
                    part = stream[skip:] + fill * (-(len(stream) - skip) % size)
                    raw = base64.b64decode(part, "-_") if fill == "A" else bytes.fromhex(part)
                    data = raw.decode("latin-1")
                    for a, b in (*_pieces(data, probes), *_words(data, short), *(_spelled(raw[:(len(stream) - skip) * count // size], quoted, *cut) if quoted else ()), *(_coded(data, probes, short, quoted, cut, 1) if layers > 1 else ())):
                        ends = []   # the first and the last character that hold a bit of it
                        for at in (a * size // count + skip, (b * size - 1) // count + skip):
                            i = bisect.bisect_right(starts, at) - 1
                            start, stop = found[i]
                            if turned and stop - start in _NUMBER:
                                ends.append(stop - 1 if ends else start)
                            else:
                                ends.append(min(start + at - starts[i], stop - 1))
                        first, last = ends[0], ends[1] + 1
                        if view in dumps:   # with the column of characters
                            in_dump, line = True, view.find("\n", last) % (len(view) + 1)   # none: the end
                            last = line if view[last:line] != blank[last:line] else last
                        yield first, last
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


def _through(text, gaps, find):
    """The spans that find gives for `text` without `gaps`, as they stand in `text`."""
    parts, places, before, gone, end = [], [], [0], 0, 0   # where each gap stood in the text without them, and how much was gone by then
    for a, b in gaps:
        parts.append(text[end:a])
        places.append(a - gone)
        before.append(gone := gone + b - a)
        end = b
    place = lambda at: at + before[bisect.bisect_right(places, at)]  # noqa: E731
    return [(place(a), place(b - 1) + 1) for a, b in find("".join(parts) + text[end:])] if gaps else []


def _hidden(text, find):
    """`text` without the spans that find(text) gives. Colour codes are looked through: a value can have one in it. With what else a terminal is told it is looked at
    twice, without that and with it: a title can hold a value too."""
    if "\x1b" in text and (escapes := [m.span() for m in _ESCAPE.finditer(text)]) != [m.span() for m in _COLOUR.finditer(text)]:
        text = _without(text, _through(text, escapes, find))
    colours = [m.span() for m in _COLOUR.finditer(text)] if "\x1b" in text else []
    return _without(text, _through(text, colours, find) if colours else find(text))


_OFFSET_FIRST = re.compile("^([0-9a-f]{4,8}): ", re.M)
_OFFSET_CUT = re.compile("[0-9a-f]{0,8}: | ")
_FILL = " \t\r|\u2502"
_SOURCE = re.compile(r"[^\s\u2502|][ \t]+[^\s:@]{1,100}:[0-9]{1,6}$", re.A)   # behind a text: alone in its line, or behind an "@", it is the end of an address


def _offsets(text):
    """What curl --trace-ascii puts into its data after each 64 characters: a line break and the offset."""
    gaps, last, end = [m.span() for m in [_OFFSET_CUT.match(text)] if m], None, 0   # an output can begin inside such a line, or its offset
    for m in _OFFSET_FIRST.finditer(text):
        offset = int(m[1], 16)
        if (offset - last == 64 if last is not None else 0 < m.start() <= 73 and offset) and text.find("\n", end) == m.start() - 1:
            gaps.append((m.start() - 1, m.end()))
        last, end = offset, m.end()
    return gaps


def _line_ends(text):
    """The line breaks, with what stands beside them when a program fits a text into a column: spaces, the lines of a table, and
    the file and line that Python's rich writes at the right."""
    gaps, start, at, last = [], 0, text.find("\n"), 0
    while at >= 0:
        line = text[start:at].rstrip(_FILL)
        if line[-1:].isdecimal() and (m := _SOURCE.search(line[-400:])):
            line = line[:len(line) - len(m[0]) + 1]
        after = text.find("\n", at + 1)
        below = text[at + 1:after if after >= 0 else len(text)]
        gaps.append((max(start + len(line), last), last := at + 1 + len(below) - len(below.lstrip(_FILL))))
        start, at = at + 1, after
    return gaps


# How docker and compose repeat a line of an env file that they do not take, value and all: words to look for, what must stand
# before them in the output's line, and the sentence from there on. (docker/cli opts/file.go and pkg/kvfile, compose-go dotenv.)
_DOCKER = r"(?:poorly formatted environment|invalid env file \([^\n]*\)|failed to parse env_file [^\n]*): $"
_COMPOSE = r"failed to read [^\n]*: "   # and no less: a library that reads such files, or a template engine, says the rest too
_SAID = tuple((first, before, re.compile(re.escape(first) + rest)) for first, before, rest in (
    ("variable '", re.compile(_DOCKER), r"(?:([^\n]*)' contains whitespaces|([^\n]*))"),   # the second: a sign in the line ended the output's line
    ("no variable name on line '", re.compile(_DOCKER), r"(?:([^\n]*)'|([^\n]*))"),
    ("invalid utf8 bytes at line ", re.compile(_DOCKER + r"|env file [^\n]* contains $"), r"[0-9]{1,9}: \[([0-9 ]*)"),   # the bytes of the line, as numbers
    ("unterminated quoted value ", re.compile(_COMPOSE + "line [0-9]+: $"), r"([^\n]*)"),
    ("in variable name ", re.compile(_COMPOSE + r'line [0-9]+: unexpected character "[^\n]{1,12}" $'), r'"((?:[^"\\\n]|\\[^\n])*)'),
    ('Invalid template: "', re.compile(_COMPOSE + "$"), r'((?:[^"\\\n]|\\[^\n])*)')))
# The end of one, at the start of an output.
_SAID_END = re.compile(r"(?:[^\n]*?variable ')?([^\n]*)' contains whitespaces|(?:(?:[^\n]*?line [0-9]+: \[)?([0-9 ]+)\]|(?:[^\n]*?line ')?([^\n]*)')\.?(?:\r?\n){1,2}(?:See|Run) 'docker ")


def _said(text, start=False):
    """Where `text` holds a line of an env file, in the words of docker or compose. `start`: it can begin inside such a line."""
    found = []
    for first, before, sentence in _SAID:
        at = text.find(first)
        while at >= 0:
            line = text.rfind("\n", max(at - 4200, 0), at) + 1 or max(at - 4200, 0)   # as long as the path of a file can be
            end = at + len(first)
            if text[max(at - 2, 0):at] in (": ", "s ", '" ') and before.search(text[line:at]) and (m := sentence.match(text, at)):
                end = m.end()
                if m[m.lastindex or 0]:
                    found.append(m.span(m.lastindex))
            at = text.find(first, end)
    if start and (m := _SAID_END.match(text)) and m[m.lastindex] and all(a > m.end(m.lastindex) for a, _ in found):
        found.append(m.span(m.lastindex))
    return found


def _said_in(text, start=False):
    colours = [m.span() for m in _COLOUR.finditer(text)] if "\x1b" in text else []
    found = _through(text, colours, lambda text: _said(text, start))   # as it is, too: a cut colour code takes the next letter with it
    return found + [(a, b) for a, b in _said(text, start) if all(b <= c or d <= a for c, d in found)]


@_never_raises
def without_said(text):
    """`text`, which the worker printed, without the lines of env files that docker or compose repeats in it."""
    return _without(text, _said_in(text))


@_never_raises
def hide(text, start=False, end=False, line=False, broken=False):
    """`text` without the noted values and without what _said finds. `start`, `end`: it can begin, or end, inside a value: that part goes too. `line`: it can be one
    line of a value that has several."""
    if not isinstance(text, str) or not text:
        return text
    start, end, text = 4 if start else 0, end and 4, without_said(text)
    signed_in()
    if not _values:
        return text
    found, short, tiny, short_quoted, lines, probes, plain_short, keys, plain, quoted, _ = _compiled()
    found = found + lines if line else found
    whole = lambda text: _spelled_in(text, plain, start, end)  # noqa: E731
    text = _hidden(text, lambda text: [
        *_coded(text, probes, plain_short, quoted, (start or 7, end or 7)), *(_pieces(text, keys) if keys[0] else ()), *_spelled_in(text, found, start, end, broken=broken),
        *_through(text, _offsets(text), whole), *_through(text, _line_ends(text), whole)])
    if "\x1b" in text:   # a broken colour code: what looks like its end is the first letter of a value
        text = _without(text, _spelled_in(text, found))
    text = _hidden(text, lambda text: [*_words(text, tiny, short_quoted, *((0, 0) if line else (start, end)), broken), *_through(text, _offsets(text), lambda text: list(_words(text, short)))])
    _codes_read.cache_clear()   # it can hold a secret, and much
    return text


_A_CODE_GOES_ON = 0, 1   # any: no sign fits
_SCHEME = re.compile(rb"[a-z][a-z0-9+]{1,18}://")


def _cut(told, needles, code, least):
    """How many bytes, the signs not counted, at the end of `told` are the start of a value. `code`: one that goes on with what
    is written as a code, or with the sign that _left_code tells. `least`: how many it has to be."""
    bare, most, back = told.translate(_AS_SPACE, _SIGNS), least - 1, told[::-1]
    quote = back[:1] in (b"'", b'"', b"`") and not (back[:1] == b"'" and bare.endswith(b"!"))   # git writes '\!' for one sign
    for value, text in needles:
        first = value[:min(4, least)]
        if len(value) < 4 or first not in bare:
            continue
        at = bare.find(first, max(0, len(bare) - len(value)))
        while 0 <= at < len(bare) - most:
            size = len(bare) - at
            if value.startswith(bare[at:]):
                part = _part(text, size)
                after, there = text[len(part):][:1], _part(back, size)
                there = back[:len(back) - len(back[len(there):].lstrip(_SIGNS))]   # with the signs before it
                # Behind a quote that is not the value's own it was not cut.
                if (scheme := _SCHEME.match(text)) and len(part) <= scheme.end() or size < LONG and at and bare[at - 1:].isalpha():
                    pass   # `postgres`: no secret yet; `host` in localhost
                elif len(part) < len(text) and (not quote or after and after in _SIGNS or after + back[:1] == b"!'") and not (code and after and after[0] & code[0] != code[1] and (after.isalnum() or after in (b"-", b"_", b"."))) and _has_signs(there, part):
                    most = size
            at = bare.find(first, at + 1)
    return most if most >= least else 0


def _part(text, size):
    """The start of `text` with `size` bytes that are no signs."""
    at = 0
    while size:
        size -= text[at] not in _SIGNS
        at += 1
    return text[:at]


def _cut_start(told, needles, least):
    """How much of what _spelled reads is the end of a value, perhaps behind the rest of a code."""
    mark = len(told) - len(re.sub(rb"\A(?:\xef\xbf\xbd)+", b"", told))   # a character that was cut
    head = told[mark:mark + 10 + 7 * max((len(n[1]) for n in needles), default=0)]
    back = [n[5] for n in needles]
    skips = [0, *(k for k in range(1, 13) if _CODE_ENDED.fullmatch(head, 0, k))]
    return max((mark + k + most for k in skips if (most := _cut(head[k:][::-1], back, _left_code(head[:k]), least))), default=0)


def _left_code(left):
    """What the rest of a code says of the sign that was cut: (which bits, how they stand)."""
    m = re.search(rb"[0-9a-fA-F]{1,2}\Z", left)
    return left and (16 ** len(m[0]) - 1, int(m[0], 16)) if m else left and _A_CODE_GOES_ON


def _cut_end(told, needles, least, whole):
    """Where in what _spelled reads a value begins that is cut at the end, perhaps in a code. `whole`: how long it is."""
    tail = told[-10 - 7 * max((len(n[1]) for n in needles), default=0):]
    begun = _CODE_BEGUN.search(tail, max(len(tail) - 40, 0))
    firsts, letter = [], tail[-1:] == b"\\" == tail[-3:-2]   # bash's \a\b\ goes on with a letter
    values = [n[:2] for n in needles if n[5][0]]
    for cut in {0, len(begun[0]) if begun else 0}:
        text = re.sub(rb"(?:\xef\xbf\xbd)+\Z", b"", tail[:len(tail) - cut])
        gone = len(tail.translate(None, _SIGNS)) - len(text.translate(None, _SIGNS))
        if most := _cut(text, values, _A_CODE_GOES_ON if not letter and (begun[0][:1] == b"&" or not begun[0].strip(b"\\") if cut else tail[-1:] in (b"\\", b"$")) else None, least):
            firsts.append(whole - gone - most)
    return [(min(firsts), whole, None)] if firsts else []


_PLAIN_BYTES = re.compile(b"[A-Za-z]?[a-z]{1,15}[0-9]{0,4}|[A-Z]{1,10}[0-9]{0,4}|[0-9]{1,7}")


@_never_raises
def hide_tail(text, keep):
    """`hide` for the last `keep` characters of an output that is stored only from some point on: the value that
    was cut there is gone too. The cut comes first, so that what is hidden cannot bring back what was dropped. A command
    that was stopped, or a part of it that died, can end inside a value: no exit code tells, so the end always counts as cut.
    And what the next program printed can stand behind it: _parts. The start can be cut by the command itself (`tail -c 2000`)."""
    cut = max(len(text) - keep, 0)
    size = len(text.encode("utf-8", "replace"))
    # Looked for in all that is there: a line can be longer than what is kept. From four times that much on (see _Tail) more was there.
    said = [(max(a - cut, 0), b - cut) for a, b in _said_in(text, start=size >= 4 * keep or not cut and size >= keep) if b > cut]
    return hide(_without(text[cut:], said), start=size >= keep, end=not text.endswith("\n"), broken=True)


def hide_cut(text):
    """`hide` for a text that can end inside a value: the part of the value that is there goes too."""
    return hide(text, end=True, broken=True)


def hide_line(line):
    """`hide` for one line of an output, or a piece of a long one: it can begin and end inside a value, or be one
    line of a value that has several."""
    return hide(line, start=True, end=True, line=True, broken=True)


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
    swaps, said = {}, set()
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
                    said |= {part, *forms(part), *(line.strip() for line in part.splitlines() if len(line.strip()) >= 16)}
    order = sorted(swaps, key=lambda v: (-len(v), v))
    pattern = re.compile("|".join(map(re.escape, order))) if order else None
    said = _needles(said)
    return lambda text: plugin_text(_without(text := pattern.sub(lambda m: swaps[m.group()], text) if pattern else text, _spelled_in(text, said)))


@_never_raises
def message(exc):
    """str(exc) for a record."""
    return _without_arguments(exc)(str(exc))


def error(exc):
    """The type and the message, for a record."""
    return f"{type(exc).__name__}: {message(exc)}"


@_never_raises
def trace(exc):
    """The traceback, for a record."""
    return _without_arguments(exc)("".join(traceback.format_exception(exc)))
