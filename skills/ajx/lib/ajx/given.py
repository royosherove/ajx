"""The values that an attempt was given, for a later process that goes on with it from another terminal.

known_values hides what this process knows. An attempt that began with a key, and goes on where that key is missing or is another
one, can have the old one in its files, and a check or a [[teardown]] can print it. So the attempt keeps a mark of each value, made
with .ajx-console/settings.key, and while one of them is not found here, what its commands print is not written down. They run all
the same, and their verdict counts. The value itself, its length and a digest that a guess can be tested with are kept nowhere.

internal/runner/given.go is the same code."""

import contextlib
import os
import re
import secrets

from . import inputfiles, known_values

_values = {}   # value: the variable that it came with
_HERE = secrets.token_hex(32)   # makes the marks where there is no key: only this process can read them again
_told_older = []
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


def _why(names):
    return f"not kept: this attempt was given a value of {', '.join(names)} that ajx does not find here, so it cannot hide it in this text"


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
    names = gone(run)
    if not names or check["type"] == "shell" or check["type"] == "http" and str(res.get("detail")).startswith("status=") \
            or check["type"] == "file_exists" and res.get("detail") == "0 match(es): []":
        return res
    from .envcheck import auth_error_lines   # it imports spec, which imports this module
    why = _why(names)
    kept = {key: res[key] for key in ("exit_code", "timed_out", "not_made", "left_running") if isinstance(res.get(key), (bool, int, float))}
    errors = [_error_words(line, why) for line in auth_error_lines(str(res.get("stderr") or ""))]
    words = re.match("check crashed|request failed", str(res.get("detail")))
    _tell(run, why)
    return {"passed": bool(res["passed"]), **kept, "detail": (words[0] + "; " if words else "") + why, **({"stderr": "\n".join(errors)} if errors else {})}


def keep_back(run, res, errors):
    """A command's result and its sign-in errors, without what it printed when a value is gone."""
    names = gone(run)
    if not names:
        return res, errors
    why = _why(names)
    if res.get("stdout") or res.get("stderr"):
        _tell(run, why)
    return {**res, **{key: why for key in ("stdout", "stderr") if res.get(key)}}, [_error_words(line, why) for line in errors]


def _tell(run, why):
    if getattr(run, "_told_gone", False):
        return
    run._told_gone = True
    key = " (ajx cannot read its marks without the .ajx-console/settings.key that they were made with)" if set(run.state["given"]) - {_marks(run, False)[1]} else ""
    run.log(f"[{run.run_id}] what its checks and its cleanup print is {why}{key}. Their verdicts count as always. To read it, run the command yourself in the "
            "workspace. Another time, go on in a terminal that has that value")


def version(run, text, before):
    """The product's version after the worker, which a command prints too. The one of `before` is on record already."""
    names = text != before and gone(run)
    return f"unavailable ({_why(names)})" if names else text
