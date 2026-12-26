"""The secret values ajx itself handed on, and one way to keep them out of what it records or prints.

A command of the trial runs with the auth profile's variables and may print one (`set -x`, an error that
repeats its arguments); a failed request names its url. ajx knows these values: `note` takes them where
they are read, and `hide` replaces them in a text, also in the forms in which programs commonly print
them. The register belongs to the process and is never written anywhere.

internal/util/known.go is the same code."""

import base64
import bisect
import contextlib
import html
import itertools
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
_BEFORE, _AFTER = "\0 \t\r\n\"'`=:,;([{<>&@#?", "\0 \t\r\n\"'`,;)]}<>&@\\#?"
_COLOUR = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")   # grep --color puts it into a value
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


def forms(value, coded=True):
    """The ways in which programs commonly print `value`, itself included; without `coded` those that can stand in base64
    or hex: of a file or an address only itself and as JSON."""
    raw = value.encode("utf-8", "surrogateescape")
    out = {value} | {line.strip() for line in value.splitlines() if len(line.strip()) >= 16}   # a key file, line by line
    for text in (json.dumps(value)[1:-1], json.dumps(value, ensure_ascii=False)[1:-1]):
        out |= {text, text.replace("/", "\\/"), text.replace("&", "\\u0026").replace("<", "\\u003c").replace(">", "\\u003e")}
    if not coded and re.search(r"[\n\"]|://", value):
        return {f for f in out if len(f) >= LONG}
    quoted = urllib.parse.quote(raw, safe="")
    out |= {quoted, re.sub("%..", lambda m: m.group().lower(), quoted), quoted.replace("%20", "+"),
            # Python, JavaScript, Go, JavaScript for a whole url
            *(urllib.parse.quote(raw, safe=safe) for safe in ("/", "!'()*", "$&+=:@", ";,/?:@&=+$!*'()#"))}
    for double, single in (("&quot;", "&#x27;"), ("&#34;", "&#39;"), ('"', "'")):
        out.add(html.escape(value, quote=False).replace('"', double).replace("'", single))
    out |= {value.replace("'", "'\\''"), re.sub("['!]", r"'\\\g<0>'", value), value.replace("'", "'\"'\"'"), re.sub(r'([$"`\\])', r"\\\1", value),
            re.sub(r"([^A-Za-z0-9_@%+=:,./-])", r"\\\1", value), re.sub(r"""([\s!"$&'()*,;<>?\[\\\]^`{|}])""", r"\\\1", value),
            repr(value)[1:-1]}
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


def _secrets_in(value, sure, deeper=2, random=_looks_random):
    """(the parts of a value that are a secret of their own, those that are hidden only as a word): the password of an address,
    of "user:password" or beside a name that says so, a token behind "Bearer", and what looks random. psql and redis-cli print it
    alone, or what stands before or behind a raw "/" or "@" in it, when they cannot read an address. `sure`: the name of
    the variable says that the value is a secret.

    shortcut: a part that is a short word, or the user, the host or the database too, stays readable: to hide "postgres"
    would blank ordinary output, and one under 8 characters is not looked for in base64 and hex, which is slow. Upgrade if
    ajx can tell where in an output a password stands."""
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
    anywhere, words = set(), set()
    for text in {_decoded(value, 16), *(_decoded(p, 8) for p in parts | maybe)} - {""} if deeper else ():   # a key file in base64, "Basic", what docker keeps
        parts.add(text)
        for all_of_them, found in zip((anywhere, words), _secrets_in(text, 2, deeper - 1)):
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


def _compiled():
    """(the forms of the long values, the short values, the lines of values that have several, the _probes of the long
    values and the short ones as they stand in decoded bytes, the _probes of private keys, whose lines can be broken anew, the
    forms of the long values that are no base64 or hex)"""
    global _ready
    with _lock:
        if _ready is None:
            inside = [_secrets_in(v, _sure.get(v, 0)) for v in _values if len(v) >= LONG]
            parts, words = (set().union(*(one[i] for one in inside)) for i in (0, 1))
            found = {f for v in _values if len(v) >= LONG for f in forms(v)} | {f for v in parts for f in forms(v, coded='"' in v and "\n" not in v and len(v) < 200)}
            plain = {f for v in _values | parts | words if len(v) >= LONG for part in (v, *(p for pattern in _SIGN_IN for p in pattern.findall(v))) for f in forms(part, coded=False)}
            order = lambda items: sorted(items, key=lambda v: (-len(v), v))  # noqa: E731  (the longest first)
            as_bytes = lambda items: [v.encode("utf-8", "surrogateescape").decode("latin-1") for v in order(items)]  # noqa: E731
            _ready = (order(found), order({v for v in _values if len(v) < LONG} | words),
                      order({part.strip() for v in _values | parts if len(v.splitlines()) > 1 for part in v.splitlines()
                             if len(part.strip()) >= 4}),
                      _probes(as_bytes(plain)),
                      as_bytes({v for v in _values if 4 <= len(v) < LONG}),   # "=x" stands in many a decoded byte
                      _probes({re.sub(r"(?m)^[A-Za-z-]+:.*$|[\s\\]", "", re.sub(r"\\[nr]", "\n", body)) for v in _values | parts for body in _KEY_BLOCK.findall(v)}),
                      order({f for v in {v for v in _values if len(v) >= LONG} | parts for f in forms(v, coded=False)}))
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
            if (text[at - 1] in before or len(value) > 3 and text[max(at - 2, 0):at] == "//" if at else len(value) >= 4) and (re.match(r"[:.]?([ \n]|$)|:[0-9<]", text[end:end + 2]) or text[end] in _AFTER):
                yield at, end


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


def _coded(text, probes, short, layers=2):
    """Where `text` holds a value in base64 or hex, or in that again. All pieces are decoded as one text, from each place
    where a group can begin, so it does not matter what stands before them and where the lines break."""
    blank = _NOISE.sub(lambda m: " \n" if m[0] == "\\n" else " " * len(m[0]), text)
    dumps = {pattern.sub(lambda m: " " * len(m[1]) + m[2] + " " * len(m[3]), blank) for pattern in _DUMPS} - {blank}
    in_dump = False
    for view in {blank, *dumps, _column(_NOISE.sub(lambda m: " " * len(m[0]), text)) if "\n" in text else blank}:
        # characters of a group, and its bytes; od -x, hexdump and xxd -e print the bytes of a number the other way round
        for pattern, fill, size, count, turned in (_BASE64, "A", 4, 3, False), (_HEX, "0", 2, 1, False), (_HEX, "0", 2, 1, True):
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
                    data = (base64.b64decode(part, "-_") if fill == "A" else bytes.fromhex(part)).decode("latin-1")
                    for a, b in (*_pieces(data, probes), *_words(data, short), *(_coded(data, probes, short, 1) if layers > 1 else ())):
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


def _through_colours(text, find):
    return _through(text, [m.span() for m in _COLOUR.finditer(text)], find) if "\x1b" in text else find(text)


def _hidden(text, find):
    """`text` without the spans that find(text) gives. Colour codes are looked through: a value can have one in it."""
    return _without(text, _through_colours(text, find))


_OFFSET_FIRST = re.compile("^([0-9a-f]{4,8}): ", re.M)
_OFFSET_CUT = re.compile("[0-9a-f]{0,8}: | ")
_FILL = " \t\r|\u2502"
_SOURCE = re.compile(r"[ \t][^\s:]{1,100}:[0-9]{1,6}$", re.A)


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
        if line[-1:].isdecimal() and (m := _SOURCE.search(line[-120:])):
            line = line[:len(line) - len(m[0])].rstrip(_FILL)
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
    ("variable '", re.compile(_DOCKER), r"(?:([^\n]*?)' contains whitespaces|([^\n]*))"),   # the second: a sign in the line ended the output's line
    ("no variable name on line '", re.compile(_DOCKER), r"(?:([^\n]*)'|([^\n]*))"),
    ("invalid utf8 bytes at line ", re.compile(_DOCKER + r"|env file [^\n]* contains $"), r"[0-9]{1,9}: \[([0-9 ]*)"),   # the bytes of the line, as numbers
    ("unterminated quoted value ", re.compile(_COMPOSE + "line [0-9]+: $"), r"([^\n]*)"),
    ("in variable name ", re.compile(_COMPOSE + r'line [0-9]+: unexpected character "[^\n]{1,12}" $'), r'"((?:[^"\\\n]|\\[^\n])*)'),
    ('Invalid template: "', re.compile(_COMPOSE + "$"), r'((?:[^"\\\n]|\\[^\n])*)')))
# The end of one, at the start of an output.
_SAID_END = re.compile(r"(?:[^\n]*?variable ')?([^\n]*?)' contains whitespaces|(?:[^\n]*?line [0-9]+: \[)?([0-9 ]+)\]\.?(?:\n|\Z)|(?:[^\n]*?line ')?([^\n]*)'\.?\n{1,2}(?:See|Run) 'docker ")


def _said(text, start=False):
    """Where `text` holds a line of an env file, in the words of docker or compose. `start`: it can begin inside such a line."""
    found = []
    for first, before, sentence in _SAID:
        at = text.find(first)
        while at >= 0:
            line = text.rfind("\n", max(at - 4200, 0), at) + 1 or max(at - 4200, 0)   # as long as the path of a file can be
            end = at + len(first)
            if before.search(text[line:at]) and (m := sentence.match(text, at)):
                end = m.end()
                if m[m.lastindex or 0]:
                    found.append(m.span(m.lastindex))
            at = text.find(first, end)
    if start and (m := _SAID_END.match(text)) and m[m.lastindex] and all(a > m.end(m.lastindex) for a, _ in found):
        found.append(m.span(m.lastindex))
    return found


def _said_in(text, start=False):
    return _through_colours(text, lambda text: _said(text, start))


_MAY_SAY = re.compile(rb"variable |utf8 bytes|unterminated quoted|Invalid template|\x1b|\\u001b")   # a look at a raw line, before it is read as JSON


def hide_said(path, records=False):
    """Take the lines of env files out of a recorded output, line by line: a new file in its place, or nothing is changed. `records`:
    the lines are {"at", "line"}; one that is JSON itself is the agent's own event and stays. Returns why it could not, or ""."""
    def clean(raw):
        if not _MAY_SAY.search(raw):
            return raw
        try:
            record = json.loads(raw) if records else {}
        except ValueError:   # cut by a full disk
            return raw
        text = record["line"] if records else raw.decode("utf-8", "surrogateescape")
        spans = [] if records and text.lstrip()[:1] == "{" else _said_in(text)
        now = _without(text, spans)
        return raw if now == text else (json.dumps({**record, "line": now}) + "\n").encode() if records else now.encode("utf-8", "surrogateescape")
    new = f"{path}.new"
    try:
        with open(path, "rb") as old:
            if all(clean(raw) is raw for raw in old):
                return ""
            old.seek(0)
            with contextlib.suppress(FileNotFoundError):
                os.unlink(new)   # of an ajx that was killed
            with open(new, "xb") as out:
                os.fchmod(out.fileno(), os.fstat(old.fileno()).st_mode & 0o7777)
                out.writelines(map(clean, old))
        os.replace(new, path)
    except FileNotFoundError:
        return ""
    except OSError as exc:
        return f"{os.path.basename(path)} can hold a line of an env file that docker did not take, and ajx could not take it out: {exc}"
    finally:
        with contextlib.suppress(OSError):
            os.unlink(new)
    return ""


def hide(text, start=False, end=False, line=False):
    """`text` without the noted values and without what _said finds. `start`, `end`: it can begin, or end, inside a value: that part goes too. `line`: it can be one
    line of a value that has several."""
    if not isinstance(text, str) or not text:
        return text
    text = _without(text, _said_in(text))
    if not _values:
        return text
    found, short, lines, probes, plain_short, keys, plain = _compiled()
    found = [*found, *lines] if line else found
    whole = lambda text, found=plain: [*((at, at + len(form)) for form in found for at in _places(text, form)),  # noqa: E731
                                       *(_cut_start(text, found) if start else ()), *(_cut_end(text, found) if end else ())]
    text = _hidden(text, lambda text: [
        *_coded(text, probes, plain_short), *(_pieces(text, keys) if keys[0] else ()), *whole(text, found),
        *_through(text, _offsets(text), whole), *_through(text, _line_ends(text), whole)])
    if "\x1b" in text:   # a broken colour code: what looks like its end is the first letter of a value
        text = _without(text, [(at, at + len(form)) for form in found for at in _places(text, form)])
    return _hidden(text, lambda text: [*_words(text, short), *_through(text, _offsets(text), lambda text: list(_words(text, short)))])


def _cut_start(text, found):
    """The end of a value at the start of `text`."""
    start = len(text) - len(text.lstrip("\ufffd"))   # a character that was cut
    head, most = text[start:start + 4], 0
    for form in found if len(head) == 4 else ():
        at = form.find(head, 1)
        while at > 0:
            if text.startswith(form[at:], start):
                most = max(most, len(form) - at)
            at = form.find(head, at + 1)
    return [(0, start + most)] if most else []


def _cut_end(text, found):
    """The start of a value at the end of `text`."""
    body = text.rstrip("\ufffd")   # a character that was cut
    first = len(body)
    for form in found:
        at = body.find(form[:4], max(0, len(body) - len(form)))
        while 0 <= at < first:
            if form.startswith(body[at:]):
                first = at
            at = body.find(form[:4], at + 1)
    return [(first, len(text))] if first < len(body) else []


def hide_tail(text, keep):
    """`hide` for the last `keep` characters of an output that is stored only from some point on: the value that
    was cut there is gone too. The cut comes first, so that what is hidden cannot bring back what was dropped."""
    cut = max(len(text) - keep, 0)
    size = len(text.encode("utf-8", "replace"))
    # Looked for in all that is there: a line can be longer than what is kept. From four times that much on (see _Tail) more was there.
    said = [(max(a - cut, 0), b - cut) for a, b in _said_in(text, start=size >= 4 * keep or not cut and size >= keep) if b > cut]
    return hide(_without(text[cut:], said), start=size >= keep)


def hide_cut(text):
    """`hide` for a text that can end inside a value: the part of the value that is there goes too."""
    return hide(text, end=True)


def hide_line(line):
    """`hide` for one line of an output, or a piece of a long one: it can begin and end inside a value, or be one
    line of a value that has several."""
    return hide(line, start=True, end=True, line=True)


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
