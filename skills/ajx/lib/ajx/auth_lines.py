"""Find credential and permission errors in all of a command's output while it is written, and keep only those lines.

What such a line looks like is envcheck's word (AUTH_ERROR_PATTERNS). The Go CLI does the same in
internal/util/auth_lines.go.
"""

import re
import threading

from . import known_values

KEPT = 1000     # different lines that are kept: who asks may leave some out
WINDOW = 8000   # bytes of a line that are looked at in one piece
OVERLAP = 1000  # of them again with the next piece
SEEN = "auth_lines_seen"  # where a command's result holds {stream: lines}, only when something was found

# The colour codes of a terminal: in front of a name they would hide where the name begins.
ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
_ANSI_BYTES = re.compile(ANSI.pattern.encode())

# A line that fits one of the patterns holds one of these, in any case. They are looked for first, because the
# patterns are slow and an output can be long.
def _words(text):
    return tuple(word.encode() for word in text.split("|"))


WORDS = _words(
    "credential|expired|invalidclienttokenid|unrecognizedclientexception|"
    "invalidaccesskeyid|signaturedoesnotmatch|authfailure|invalididentitytoken|invalidauthenticationtoken|"
    "unauthenticated|eneedauth|config profile|unable to resolve aws account|security token included|sso session|"
    "authentication failed|authentication required|active account|login|aws configure|gcloud auth|logged in|"
    "signed in|code e401|aadsts|accessdenied|unauthorizedoperation|authorizationerror|authorizationfailed|"
    "permission_denied|not authorized to perform|401 unauthorized|403 forbidden|http 40")
# The longer ones, for one line: few lines without an error hold one of them.
PHRASES = _words(
    "nocredential|credentialserror|credentialsprovidererror|expiredtoken|invalidclienttokenid|"
    "unrecognizedclientexception|invalidaccesskeyid|signaturedoesnotmatch|authfailure|"
    "invalididentitytoken|expiredauthenticationtoken|invalidauthenticationtoken|unauthenticated|"
    "eneedauth|unable to locate credentials|config profile|not load credentials|valid credential sources|"
    "unable to resolve aws account|refresh cached credentials|security token included|token expired|"
    "token has expired|token have expired|token is expired|credential expired|credential has expired|"
    "credential have expired|credential is expired|credentials expired|credentials has expired|"
    "credentials have expired|credentials is expired|sso session|authentication failed|"
    "authentication required|active account|aws login|sso login|aws configure|gcloud auth|az login|"
    "gh auth login|vercel login|netlify login|firebase login|heroku login|npm login|docker login|"
    "fly login|flyctl login|wrangler login|doctl login|supabase login|railway login|credentials found|"
    "credentials provided|credentials available|determine credentials|default credentials|logged in|"
    "signed in|code e401|bad credentials|aadsts|accessdenied|unauthorizedoperation|authorizationerror|"
    "authorizationfailed|permission_denied|not authorized to perform|401 unauthorized|403 forbidden|"
    "http 401|http 403")
# How test runners begin or end the line of a test that passed.
PASSED_TEST = re.compile(r"^\s*([✓✔√]|ok \d|(--- )?PASS(ED)?\b)|\b(PASSED|ok)\s*(\[\s*\d+%\])?$", re.A)


def _holds_one(data, words):
    if b"\x1b" in data:
        data = _ANSI_BYTES.sub(b"", data)
    data = data.lower()
    return any(word in data for word in words)


class AuthScan:
    def __init__(self):
        self._busy, self._rest, self._lines, self._passed, self._seen = threading.Lock(), b"", [], 0, set()

    def feed(self, chunk):
        with self._busy:
            for at in range(0, len(chunk), 1 << 16):
                if len(self._lines) >= KEPT:
                    return
                data = self._rest + chunk[at:at + (1 << 16)]
                end = max(data.rfind(b"\n"), data.rfind(b"\r")) + 1
                self._look(data[:end])
                rest = data[end:]
                while len(rest) > WINDOW:
                    self._look(rest[:WINDOW])
                    rest = rest[WINDOW - OVERLAP:]
                self._rest = rest

    def _look(self, data):
        if not _holds_one(data, WORDS) or not _holds_one(data, PHRASES):
            return
        for line in re.split(rb"[\r\n]", data):
            while len(line) > WINDOW:
                self._add(line[:WINDOW])
                line = line[WINDOW - OVERLAP:]
            self._add(line)

    def _add(self, line):
        from .envcheck import auth_error_lines
        if len(self._lines) < KEPT and _holds_one(line, PHRASES):
            line = ANSI.sub("", line.decode(errors="replace"))
            for found in auth_error_lines(line, width=480):   # the end of a value that is cut there is dropped below
                if found in self._seen or self._passed >= 5 and PASSED_TEST.search(found):
                    continue   # to hide takes its time: once for a line, and only what is kept of it
                self._seen.add(found)
                found = known_values.hide_line(found)[:240]
                passed = bool(PASSED_TEST.search(found))  # a long list of them must not fill the place of an error
                if found not in self._lines and not (passed and self._passed >= 5):
                    self._lines.append(found)
                    self._passed += passed

    def lines(self):
        """What was found up to now, a last line without an end included."""
        with self._busy:
            self._look(self._rest)
            return list(self._lines)


def note(result, stdout, stderr):
    """Put what the two scans found into a command's result."""
    seen = {name: lines for name, scan in (("stdout", stdout), ("stderr", stderr)) if (lines := scan.lines())}
    if seen:
        result[SEEN] = seen
    return result


_QUOTED = re.compile(r''''[^']*'|"(?:\\.|[^"\\])*"''', re.A)
_SCRIPT = re.compile(r'''\b(?:ba|da|z)?sh\s+-\w*c\s+(?:'([^']*)'|"((?:\\.|[^"\\])*)")''', re.A)
_COMMENT = re.compile(r'''(^|\s)#[^\n]*''', re.A)
_LOCAL_ANSWER = re.compile(r'''\$\(\s*(cat|wc|pwd|date|basename|dirname|ls|stat|sed|head|tail|tr|sort|find|echo|printf)\b[^)]*\)''', re.A)
_REFUSES_FAILURE = re.compile(r'''\bif\s+!\s[^;\n]*[;\n]\s*then\b[^\x01]*?\bexit\s+[1-9]''', re.A)
_HIDING_SIGN = re.compile(
    r'''(^|[\s(;&|{])!\s'''
    r'''|\|\|\s*(true|:|echo|printf|exit\s+0)(\s|[;)]|$)'''
    r'''|\|\s*([efr]?grep|rg|jq|wc|awk)\b'''
    r'''|(\btest|\[)\s[^;\n&|]*(\$\(|`)'''
    r'''|\|\|\s*\{\s*(true|:|echo|printf)\b[^;}]*;?\s*\}'''
    r'''|(\btest|\[)\s+\$\?\s+-(ne|gt)\s'''
    r'''|\bcase\s[^;\n&|]*(\$\(|`)'''
    r'''|=\$\([^;\n]*[;\n]\s*(test|\[)\s+-z\s'''
    r'''|&&\s*exit\s+[1-9]'''
    r'''|\bif\s+[^\s\[!;][^;\n]*[;\n]\s*then\b[^\x01]*?\bexit\s+[1-9]''', re.A)
_HIDING_END = re.compile(r'''[;\n]\s*(true|:|exit\s+0|echo\b[^;\n]*|printf\b[^;\n]*)\s*$''', re.A)
_STOPS_AT_ERROR = re.compile(r'''(^|[\n;])\s*set\s+-([a-z]*e|o\s+errexit)''', re.A)


def _hides_exit_code(command):
    """Whether a program in the shell command can fail and the command end with 0 all the same: "!", "|| true", a pipe
    into grep, an answer inside test, a last "echo". The Go CLI has the same rule.
    shortcut: read by signs, not as a shell does. What it does not see (a script that hides it inside, a program before
    the last one) is judged by the stored end of the output."""
    command = command.replace("\\\n", " ")
    if any(_hides_exit_code(single or double) for single, double in _SCRIPT.findall(command)):
        return True
    text = _QUOTED.sub(lambda m: f" {m[0].strip(chr(34))} " if m[0][0] == '"' and ("$(" in m[0] or "`" in m[0]) else "q", command)
    text = _LOCAL_ANSWER.sub("q", _COMMENT.sub(r"\1", text))
    text = _REFUSES_FAILURE.sub("q", re.sub(r"\bel(se|if)\b", "\x01", text, flags=re.A))
    return bool(_HIDING_SIGN.search(text) or _HIDING_END.search(text) and not _STOPS_AT_ERROR.search(text))


def check_auth_errors_of(result, command):
    """auth_errors_of for the error output of a check, where a test suite can report: the line of a passed test
    ("returns 401 Unauthorized ... ok") is no error. An error before the stored end of the output counts unless the
    command ended with 0 and does not hide the exit code of a program in it: then that code says that it worked,
    whatever a test logged."""
    if _exit_code_speaks(result, command):
        result.pop(SEEN, None)
    return auth_errors_of(result, "stderr", tests=True)


def _exit_code_speaks(result, command):
    return result.get("exit_code") == 0 and not _hides_exit_code(command)


def auth_lines_seen(result, command, stream):
    """The errors that a check printed on one stream before the stored end of its output, where they count (see
    check_auth_errors_of)."""
    return [] if _exit_code_speaks(result, command) else list((result.get(SEEN) or {}).get(stream) or [])


def auth_errors_of(result, *streams, tests=False):
    """The credential and permission errors in the named outputs of a command, at most 5, wherever they stood in
    them. For a result that was not made by run_shell or an environment (a check plugin's own) the stored text
    is looked at. What `note` put there is taken out: it is not for a record.
    `tests`: leave out the lines of passed tests."""
    from .envcheck import auth_error_lines
    seen = result.pop(SEEN, None) or {}
    lines = [line for stream in streams for line in seen.get(stream)
             or auth_error_lines(known_values.hide(ANSI.sub("", str(result.get(stream) or ""))))]
    lines = [line for line in lines if not (tests and PASSED_TEST.search(line))]
    return list(dict.fromkeys(lines))[:5]
