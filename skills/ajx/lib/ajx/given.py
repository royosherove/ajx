"""The values that an attempt was given, for a later process that goes on with it from another terminal.

known_values hides what this process knows. An attempt that began with a key, and goes on where that key is missing or is another
one, can have the old one in its files, and a check or a [[teardown]] can print it. So the attempt keeps a mark of each value, made
with .ajx-console/settings.key, and while one of them is not found here, what its commands print is not written down. They run all
the same, and their verdict counts. The value itself, its length and a digest that a guess can be tested with are kept nowhere.
What one attempt was given, a check of the next one can print too (a log, a file in the home), so the marks of all attempts in the
output folder count.

internal/runner/given.go is the same code."""

import contextlib
import os
import re
import secrets

from . import inputfiles, known_values
from .util import read_json

_values = {}   # value: the variable that it came with
_HERE = secrets.token_hex(32)   # makes the marks where there is no key: only this process can read them again
_told_older = []
keys = {}         # the sign of each settings.key that this process had: the key
_elsewhere = {}   # state.json of another attempt: (its stamp and how many values were known, what _look found in it)
# Claude Code gives each of its sessions a new one, for messages on this machine: it would hold back the output of whoever goes on in a new session.
_EACH_SESSION = "CLAUDE_CODE_MESSAGING_TOKEN"


def note(name, value, least=1):
    """known_values.note, and the value is one that the attempts of this process are given."""
    known_values.note(name, value, least)
    if isinstance(value, str) and value in known_values._values and name != _EACH_SESSION:
        _values.setdefault(value, name)


def _take_sign_ins():
    for value in known_values.signed_in():
        _values.setdefault(value, "auth.json")


def _marks(run, create):
    """(how a value is marked, a sign of the key)"""
    salt, sign = run._salt(create)
    if not sign:
        salt, sign = _HERE, inputfiles.keyed_digest(_HERE, "key")
    return (lambda value: inputfiles.keyed_digest(salt, value)[:16]), sign


def add(run):
    """Before a command or the worker starts: mark what it can get."""
    if not isinstance(run.state.get("given"), dict):
        run.state["given"] = {}
        if not _told_older:
            _told_older.append(run.run_id)
            run.log(f"[{run.run_id}] WARNING an older ajx began this attempt and did not note which keys and passwords it was given. If one of them is not "
                    "in this terminal, ajx cannot hide it in what the checks and the cleanup print: look at verify.json and teardown.json before you share "
                    "them. This is so for each attempt that an older ajx began")
    _take_sign_ins()
    _gone_elsewhere(run)   # the command can delete those reports
    if not _values:
        return
    mark, sign = _marks(run, True)
    have = run.state["given"].get(sign) or {}
    new = {m: name for value, name in list(_values.items()) if (m := mark(value)) not in have}
    if new:
        run.state["given"][sign] = {**have, **new}
        with contextlib.suppress(OSError):   # the end of the stage says that it failed; the check it comes before did not crash
            run.save()


def gone(run):
    """The variables whose value the attempt was given and this process does not have. One that the shell has under any name is
    hidden from now on."""
    given = run.state.get("given")
    if not given or not isinstance(given, dict):
        return []
    _take_sign_ins()
    mark, sign = _marks(run, False)
    mine = given.get(sign) or {}
    for value in list(os.environ.values()):
        if (m := mark(value)) in mine:
            note(mine[m], value)
    here = {mark(value) for value in (*list(_values), *os.environ.values())}
    return sorted({name or "a variable" for key, marks in given.items() for m, name in marks.items() if key != sign or m not in here})


def _gone_elsewhere(run):
    """gone for the other attempts of this output folder: (the variables, the marks of one cannot be read)."""
    _take_sign_ins()
    run._salt(False)   # keys has today's then
    known, runs = {*_values, *os.environ.values()}, run.run_dir.parent
    for path in runs.glob("*/state.json"):
        with contextlib.suppress(OSError):
            info = os.stat(path)
            stamp = info.st_ino, info.st_size, info.st_mtime_ns, len(known), len(keys)
            if path.parent != run.run_dir and _elsewhere.get(path, ("",))[0] != stamp:
                _elsewhere[path] = stamp, _look(path, known)
    found = [gone for path, (_, gone) in list(_elsewhere.items()) if path.parent.parent == runs and path.parent != run.run_dir]
    return sorted({name for names, _ in found for name in names}), any(unread for _, unread in found)


def _look(path, known):
    names, unread = set(), False
    with contextlib.suppress(OSError, ValueError, AttributeError, TypeError, RecursionError):   # a damaged one is told elsewhere
        state = read_json(path, {})
        for sign, marks in (state.get("given") or {}).items():
            if sign == inputfiles.keyed_digest(_HERE, "key"):   # this process gave them
                continue
            salt = inputfiles.keyed_digest(keys[sign], state.get("run_token") or "") if sign in keys else ""
            here = {inputfiles.keyed_digest(salt, value)[:16]: value for value in known} if salt else {}
            unread = unread or not salt
            for mark, name in marks.items():
                if mark in here:
                    known_values.note(name, here[mark])   # hidden from now on, and not given to this attempt
                else:
                    names.add(name or "a variable")
    return names, unread


def _why(run):
    """Why what a command prints now is not written down, "" when it is; and what else the terminal says of it."""
    names, whose, way = gone(run), "this attempt", ""
    unread = names and set(run.state["given"]) - {_marks(run, False)[1]}
    if not names:
        (names, unread), whose = _gone_elsewhere(run), "another attempt of this trial"
        way = " (under any name), or use a new output_dir"
    if not names:
        return "", ""
    key = " (ajx cannot read its marks without the .ajx-console/settings.key that they were made with)" if unread else ""
    return (f"not kept: {whose} was given a value of {', '.join(names)} that ajx does not find here, so it cannot hide it in this text",
            f"{key}. Their verdicts count as always. To read it, run the command yourself in the workspace. Another time, go on in a terminal that has that value{way}")


def _error_words(line, why):
    """What says that a sign-in failed, without the rest of the line: the verdict needs it."""
    from .envcheck import AUTH_ERROR_PATTERNS   # it imports spec, which imports this module
    found = [m for p in AUTH_ERROR_PATTERNS if (m := p.search(line))]
    words = min(found, key=lambda m: m.start())[0] if found else ""
    words = re.sub(r"\(.+\)", "(...)", re.sub(r"(?i)(session)\b.*\b(expired|invalid)", r"\1 ... \2", words))
    return f"{words} (the rest is {why})"


def found(run, check, res):
    """What a check found, at once when it answered: its `detail` can name a file or repeat an answer, and a check plugin can put what
    it read into each field. Only the exit code of a shell command and the status of an http answer are ajx's own words."""
    why, more = _why(run)
    if not why or check["type"] == "shell" or check["type"] == "http" and str(res.get("detail")).startswith("status=") \
            or check["type"] == "file_exists" and res.get("detail") == "0 match(es): []":
        return res
    from .envcheck import auth_error_lines   # it imports spec, which imports this module
    kept = {key: res[key] for key in ("exit_code", "timed_out", "not_made", "left_running") if isinstance(res.get(key), (bool, int, float))}
    errors = [_error_words(line, why) for line in auth_error_lines(str(res.get("stderr") or ""))]
    words = re.match("check crashed|request failed", str(res.get("detail")))
    _tell(run, why, more)
    return {"passed": bool(res["passed"]), **kept, "detail": (words[0] + "; " if words else "") + why, **({"stderr": "\n".join(errors)} if errors else {})}


def keep_back(run, res, errors):
    """A command's result and its sign-in errors, without what it printed when a value is gone."""
    why, more = _why(run)
    if not why:
        return res, errors
    if res.get("stdout") or res.get("stderr"):
        _tell(run, why, more)
    return {**res, **{key: why for key in ("stdout", "stderr") if res.get(key)}}, [_error_words(line, why) for line in errors]


def _tell(run, why, more):
    if getattr(run, "_told_gone", False):
        return
    run._told_gone = True
    run.log(f"[{run.run_id}] what its commands print is {why}{more}")


def version(run, text, before=None):
    """The product's version, which a command prints too. One that is on record already, of `before` or of another attempt, is no news."""
    if not text or text == before or not (why := _why(run)[0]):
        return text
    from .runner import recorded_versions   # it imports this module
    if any(text in was.values() for attempts in recorded_versions(run.spec).values() for was in attempts.values()):
        return text
    return f"unavailable ({why})"
