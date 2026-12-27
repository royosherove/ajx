"""The values that an attempt was given, for a later process that goes on with it from another terminal.

known_values hides what this process knows. An attempt that began with a key, and goes on where that key is missing or is another
one, can have the old one in its files, and a check or a [[teardown]] can print it. So the attempt keeps a mark of each value, made
with .ajx-console/settings.key, and while one of them is not found here, what its commands print is not written down. They run all
the same, and their verdict counts. The value itself, its length and a digest that a guess can be tested with are kept nowhere.

internal/runner/given.go is the same code."""

import os
import re
import secrets

from . import inputfiles, known_values

_values = {}   # value: the variable that it came with
_HERE = secrets.token_hex(32)   # makes the marks where there is no key: only this process can read them again
_told_older = []
# Claude Code gives each of its sessions a new one, for messages on this machine: it would hold back the output of whoever goes on in a new session.
_EACH_SESSION = "CLAUDE_CODE_MESSAGING_TOKEN"
OWN_CHECKS = ("shell", "file_exists", "http")
_NO_TEXT = ("type", "cmd", "location", "started_at", "stopped_at", "no_program", "note")


def note(name, value, least=1):
    """known_values.note, and the value is one that the attempts of this process are given."""
    known_values.note(name, value, least)
    if isinstance(value, str) and value in known_values._values and name != _EACH_SESSION:
        _values.setdefault(value, name)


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
    if not _values:
        return
    mark, sign = _marks(run, True)
    have = run.state["given"].get(sign) or {}
    new = {m: name for value, name in list(_values.items()) if (m := mark(value)) not in have}
    if new:
        run.state["given"][sign] = {**have, **new}
        run.save()


def gone(run):
    """The variables whose value the attempt was given and this process does not have. One that the shell has under any name is
    hidden from now on."""
    given = run.state.get("given")
    if not given or not isinstance(given, dict):
        return []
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


def keep_back(run, res, errors, own=True):
    """A command's result and its sign-in errors, without what they printed when a value is gone. own: ajx made the other texts of
    the result; else they are a check plugin's, and can repeat what it read."""
    names = gone(run)
    if not names:
        return res, errors
    why = _why(names)
    keep = {key: why if (key in ("stdout", "stderr") if own else key not in _NO_TEXT) and value and not isinstance(value, (bool, int, float)) else value
            for key, value in res.items()}
    if keep != res and not getattr(run, "_told_gone", False):
        run._told_gone = True
        run.log(f"[{run.run_id}] what its checks and its cleanup print is {why}. Their verdicts count as always. To have the text in the reports, go on in "
                "a terminal that has that value" + (", with the .ajx-console/settings.key that was beside the trial file" if set(run.state["given"]) - {_marks(run, False)[1]} else "")
                + ". Or run the command yourself in the workspace")
    return keep, [_error_words(line, why) for line in errors]


def version(run, text):
    """The product's version, which a command prints too."""
    names = text and gone(run)
    return f"unavailable ({_why(names)})" if names else text
