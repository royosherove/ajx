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
from pathlib import Path

from . import inputfiles, known_values
from .util import read_json

_values = {}   # value: the variable that it came with
_HERE = secrets.token_hex(32)   # makes the marks where there is no key: only this process can read them again
_NO_KEY = "no key "   # their sign begins so
_told_older, _told_keyless, _told_beside = [], [], []
keys = {}         # the sign of each settings.key that this process had: the key
_in_settings = set()   # values in the settings of an attempt's workspace: the next attempt brings the same ones
_elsewhere = {}   # state.json of another attempt: (its stamp and how many values were known, what _look found in it, its _tokens)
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


class Outside:
    """Stands for the attempt where none is at work (doctor, the question for the product's version, the console), so that _why asks the
    marks of all attempts of the output folder. Made before the first command: what the shell has under another name is hidden from then on."""
    run_id, _settings_key = "", ""

    def __init__(self, spec, log, run_dir=None, state=None):
        self.spec, self.log, self.state = spec, log, state or {}
        self.run_dir = run_dir or Path(spec["trial"]["output_dir"]) / "runs" / "-"
        _why(self)

    def _salt(self, create):
        from .runner import Run   # it imports this module
        return Run._salt(self, create)


def _marks(run, create):
    """(how a value is marked, a sign of the key)"""
    salt, sign = run._salt(create)
    if not sign:
        salt, sign = _HERE, _NO_KEY + inputfiles.keyed_digest(_HERE, "key")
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
    if any(keyless for *_, keyless in _elsewhere_of(run)) and not _told_keyless:
        _told_keyless.append(run.run_id)
        run.log(f"[{run.run_id}] WARNING ajx could not write .ajx-console/settings.key beside the trial file when another attempt began, so it cannot tell whether that one was "
                "given a key or password that is missing or another one in this terminal. If so, a log or a file that still holds it shows it in what the commands print: "
                "look at verify.json and teardown.json before you share them")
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
    """gone for the other attempts of this output folder, and for this one before it was prepared again: (the variables, the marks of one
    cannot be read)."""
    from . import kept_reports, spec as specmod   # they import this module
    _take_sign_ins()
    run._salt(False)   # keys has today's then
    known, runs = {*_values, *os.environ.values()}, run.run_dir.parent
    store = Path(kept_reports.place(runs.parent)).parent
    copies = {runs / f"copy of {path.relative_to(store)}".replace("/", " ") / "state.json": path for pattern in ("reports/runs/*/state.json", "apart/*/runs/*/state.json") for path in store.glob(pattern)}   # ajx still has them
    for at, path in {**copies, **{path: path for path in runs.glob("*/state.json")}}.items():
        with contextlib.suppress(OSError):
            info, name = os.stat(path), path.parent.name
            stamp = info.st_ino, info.st_size, info.st_mtime_ns, len(known), len(keys)
            if path.parent != run.run_dir and _elsewhere.get(at, ("",))[0] != stamp:
                state = {} if path.is_relative_to(runs) and specmod._of_person(runs.parent, run.spec, name) else _state(path)   # a damaged one is told elsewhere
                if at != path:   # with settings.key gone, nobody can tell whether it is another key, and nothing would ever end that
                    state = {**state, "given": {}, "given_before": None, **(_readable(state)[0] or {})}
                _elsewhere[at] = stamp, _look(state, known, runs / name), _tokens(state)
    _look_plan(run, known)
    found = _elsewhere_of(run) + [_look(run.state.get("given_before"), known)]
    return sorted({name for names, *_ in found for name in names}), any(unread for _, unread, _ in found)


def _tokens(state):
    """The attempt, its tries before, and each of their marks: with them _unseen tells what another record adds."""
    seen = []
    while isinstance(state, dict) and state:
        if isinstance(state.get("given"), dict):
            token = state.get("run_token") or ""
            seen += [token, *(f"{token} {mark}" for marks in state["given"].values() if isinstance(marks, dict) for mark in marks)]
        state = state.get("given_before")
    return seen


def _table(value):
    return value if isinstance(value, dict) else {}


def _unseen(record, seen):
    """The record without the marks that are in seen, None when nothing is left. A state.json can be an older one than the plan."""
    token = record.get("run_token") or ""
    left = {sign: new for sign, marks in _table(record.get("given")).items()
            if (new := {mark: name for mark, name in _table(marks).items() if f"{token} {mark}" not in seen})}
    before = _unseen(_table(record.get("given_before")), seen) if _table(record.get("given_before")) else None
    if not left and before is None and token in seen:
        return None
    return {**({"attempt": record["attempt"]} if isinstance(record.get("attempt"), str) else {}), "run_token": token, "given": left, **({"given_before": before} if before else {})}


def _look_plan(run, known):
    """_look for the marks that are only in matrix-plan.json (marks_to_keep) by now."""
    runs = run.run_dir.parent
    seen = _tokens(run.state) + [token for path, (*_, tokens) in list(_elsewhere.items()) if path.parent.parent == runs for token in tokens]
    plan, at = runs.parent / "matrix-plan.json", runs / "in the plan" / "state.json"
    with contextlib.suppress(OSError):   # a command can delete it: then what it said holds
        info = os.stat(plan)
        stamp = info.st_ino, info.st_size, info.st_mtime_ns, len(known), len(keys), len(_in_settings), len(seen)
        if _elsewhere.get(at, ("",))[0] != stamp:
            found = []
            for kept in filter(None, (_unseen(kept, seen) for kept in _kept(plan))):
                folder = runs / kept.get("attempt", "-")
                if not _holds_attempt(folder):
                    kept = _readable(kept)[0]   # the others are told once (marks_lost)
                if kept:
                    found.append(_look(kept, {*known, *_in_settings}, folder))
            _elsewhere[at] = stamp, ({name for names, *_ in found for name in names}, any(unread for _, unread, _ in found), any(keyless for *_, keyless in found)), []


def _holds_attempt(folder):
    """Something of a started attempt is in the folder."""
    from .kept_reports import nothing_began   # it imports this module
    with contextlib.suppress(OSError):
        return os.path.isdir(folder) and not nothing_began(folder)
    return False


def _readable(record):
    """(the record of a deleted attempt without the marks whose settings.key is gone, None when none is left; there were such). keys has
    today's."""
    given = {sign: marks for sign, marks in _table(record.get("given")).items() if sign in keys or sign.startswith(_NO_KEY)}
    before, lost = _readable(_table(record["given_before"])) if _table(record.get("given_before")) else (None, False)
    lost = lost or len(given) < len(_table(record.get("given")))
    if not given and not before:
        return None, lost
    return {"run_token": record.get("run_token") or "", "given": given, **({"given_before": before} if before else {})}, lost


def _keys_now(spec):
    if key := inputfiles.settings_key(Path(spec["path"]).resolve(), False):
        keys[inputfiles.keyed_digest(key, "key")] = key


def _kept(plan):
    with contextlib.suppress(OSError, ValueError, RecursionError, AttributeError, TypeError, KeyError):
        return [kept for kept in read_json(plan, {})["met"]["given"] if isinstance(kept, dict)]
    return []


def _state(path):
    with contextlib.suppress(OSError, ValueError, RecursionError):
        return _table(read_json(path, {}))
    return {}


def marks_to_keep(spec, out):
    """The marks of all attempts for matrix-plan.json: one can lose its state.json or its folder before the next run. One without a folder
    has no name there any more: another attempt can get it. Marks that nobody can read are told before (marks_lost)."""
    from . import spec as specmod   # it imports this module
    _keys_now(spec)
    kept, seen, tries, runs = [], [], {}, Path(out) / "runs"
    for path in sorted(runs.glob("*/state.json")):
        state, name = _state(path), path.parent.name
        if isinstance(state.get("given"), dict) and not specmod._of_person(out, spec, name):
            kept.append({"attempt": name, **{key: state[key] for key in ("run_token", "given", "given_before") if state.get(key) is not None}})
            tries[name] = _tokens(state)
            seen += tries[name]
    for marks in _kept(Path(out) / "matrix-plan.json"):
        name = marks.get("attempt")
        there = isinstance(name, str) and _holds_attempt(runs / name) and (name not in tries or (marks.get("run_token") or "") in tries[name])
        marks = _unseen(marks, seen)
        if marks and not there:
            marks = _readable(marks)[0]
        if marks:
            kept.append(marks)
    return kept


def marks_lost(spec):
    """What a person must know before the first command when nothing can tell what an attempt was given; "" else."""
    from . import spec as specmod   # it imports this module
    _keys_now(spec)
    out = Path(spec["trial"]["output_dir"])
    kept, lost, why = _kept(out / "matrix-plan.json"), [], "its state.json is gone or damaged"
    for folder in specmod.attempts_in(out, spec) if (out / "runs").is_dir() else []:
        state = _state(folder / "state.json")
        if _holds_attempt(folder) and not any(isinstance(state.get(key), dict) for key in ("given", "stages")) and not any(marks.get("attempt") == folder.name for marks in kept):
            lost.append(folder.name)
    if not lost and any(_readable(marks)[1] and not _holds_attempt(out / "runs" / str(marks.get("attempt") or "-")) for marks in kept):
        lost, why = ["an earlier attempt"], "it was deleted, and so was the .ajx-console/settings.key that its marks were made with"
    if not lost:
        return ""
    return (f"ajx cannot read which keys and passwords {', '.join(lost)} was given: {why}. If one of them is missing or another one in this terminal, a log or a file that "
            "still holds it shows it in what the commands print: look at verify.json, teardown.json and the reports before you share them")


def _elsewhere_of(run):
    return [gone for path, (_, gone, _) in list(_elsewhere.items()) if path.parent.parent == run.run_dir.parent and path.parent != run.run_dir]


def _look(state, known, run_dir=None):
    from .builtin.claude_code import ClaudeCode   # it imports this module
    names, unread, keyless = set(), False, False
    with contextlib.suppress(AttributeError, TypeError):
        while state:   # and the tries before, see Run.stage_prepare
            copy = f"{(state.get('paths') or {}).get('config_dir')}/auth.json"
            if os.path.isfile(copy):   # that worker can have renewed its sign-in just before ajx was killed or stopped
                known_values.sign_in(copy)
                _take_sign_ins()
                known = {*known, *_values}
            for workspace in {str(place) for place in ((state.get("paths") or {}).get("workspace"), (state.get("archived") or {}).get("workspace"), run_dir and run_dir / "workspace") if place}:
                # a [[setup]] brings the settings of the project, and with them the value: nothing here has it before that
                _in_settings.update(brought := {value for _, values in ClaudeCode().settings_env({}, workspace) for value in values.values()})
                known = {*known, *brought}
            for sign, marks in (state.get("given") or {}).items():
                if sign.startswith(_NO_KEY):   # of this process, or nobody can read them
                    keyless = keyless or not sign.endswith(inputfiles.keyed_digest(_HERE, "key"))
                    continue
                salt = inputfiles.keyed_digest(keys[sign], state.get("run_token") or "") if sign in keys else ""
                here = {inputfiles.keyed_digest(salt, value)[:16]: value for value in known} if salt else {}
                unread = unread or not salt
                for mark, name in marks.items():
                    if mark in here:
                        known_values.note(name, here[mark])   # hidden from now on, and not given to this attempt
                    else:
                        names.add(name if name and isinstance(name, str) else "a variable")
            state = state.get("given_before")
    return names, unread, keyless


def _why(run):
    """Why what a command prints now is not written down, "" when it is; and what else the terminal says of it."""
    names, whose, way = gone(run), "this attempt", ""
    unread = names and set(run.state["given"]) - {_marks(run, False)[1]}
    if not names:
        (names, unread), whose = _gone_elsewhere(run), "an earlier run of this trial"
        way = " (under any name). When the reports of that run are deleted and its cleanup is still owed, this ends once that cleanup is confirmed: `ajx status` names the command"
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
            or check["type"] == "file_exists" and re.fullmatch(r"0 match\(es\): \[\](?:; looked for .*)?", str(res.get("detail")), re.S):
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


def withheld(run):
    return bool(_why(run)[0])


def answer(run, text):
    """What an identity command, a tool or the worker's error output said, by the same rule as a check's output."""
    from .auth_lines import ANSI
    from .envcheck import auth_error_lines   # they import spec, which imports this module
    why, more = _why(run) if text else ("", "")
    if not why:
        return known_values.hide(text)   # a plugin or an environment has hidden nothing yet
    _tell(run, why, more)
    ours = re.match(r"identity check failed \([^()\n]*\)(: )?", str(text))   # Auth.identity
    lines = [line for line in ANSI.sub("", str(text)).splitlines() if auth_error_lines(line)][:5]   # whole: that function cuts a line, and the verdict needs the words
    return (ours[0] if ours else "") + ("\n".join(_error_words(line, why) for line in lines) or why)


def worker_error(run, harness, tel):
    """How a worker began to say why it failed, for the console: its last message, else the first line of its error output. It is recorded
    while the values are known (state.json, execute.error_text), and read out by who never opens the raw files, which stay as they are."""
    from . import base
    from .envcheck import auth_error_lines   # they import spec, which imports this module
    why, feed = _why(run)[0], []
    if harness and type(harness).progress is not base.Harness.progress:
        with contextlib.suppress(Exception):   # a summary must not fail on a half-written stream
            feed = [str(i.get("text") or "") for i in harness.progress(run.run_dir, "execute", 0) or [] if isinstance(i, dict) and i.get("kind") == "text"][-1:]
    texts = [("execute.raw.jsonl", text) for text in (str((tel or {}).get("final_text") or ""), *feed)]
    with contextlib.suppress(OSError):
        with open(run.run_dir / "execute.stderr.txt", encoding="utf-8", errors="replace") as fh:
            texts.append(("execute.stderr.txt", fh.read(1 << 16)))
    for file, text in texts:   # each can end inside a value: progress() cuts, and so does a worker that was ended
        text = known_values.hide_cut(text.removesuffix("...")) + "..." * text.endswith("...")
        if file == "execute.stderr.txt":
            text = known_values.without_said(next((line.strip() for line in text.splitlines() if line.strip()), ""))
        if text := " ".join(text.split()):
            if why:
                return f"{next((_error_words(line, why) for line in auth_error_lines(text)), why)}; it is in {file}"
            return text if len(text) <= 300 else f"{text[:100]} […] {text[-195:]}" if file == "execute.raw.jsonl" else text[:301]
    return ""


def identity(run, res):
    """envcheck.identity_result, for a record."""
    return res and {**res, "output": answer(run, res["output"]), "auth_errors": [answer(run, line) for line in res["auth_errors"]]}


def program_version(run, text, before=None):
    """What an agent or a tool says of its version: the number stays. before: what this attempt has on record."""
    why, more = _why(run) if isinstance(text, str) and text and text != before and not re.fullmatch(r"unavailable \((timed out|exit -?\d+|[*\w.]*Error)\)", text) else ("", "")
    if not why:
        return known_values.hide(text)
    if number := re.search(r"(?<![\w.-])\d{1,5}(\.\d{1,5}){1,3}(?![\w.])", text):
        return f"{number[0]} (the rest is not kept)"
    _tell(run, why, more)
    return why


def version_in_part(text):
    """The record of a version holds only a part of what the program said, so it does not tell two builds apart."""
    return isinstance(text, str) and (text.startswith("not kept: ") or text.endswith(" (the rest is not kept)") or known_values.REDACTED in text)


def _tell(run, why, more):
    if run.run_id and not getattr(run, "_told_gone", False):
        run._told_gone = True
        run.log(f"[{run.run_id}] what its commands print is {why}{more}")
    elif not run.run_id and not _told_beside:
        _told_beside.append(why)
        run.log(f"what the trial's commands print is {why}{more}")


def version(run, text, line, before=None, create=True):
    """The product's version, which a command prints too, and its line. One that is on record already, of `before` or of another attempt, is no
    news. Another one is hidden as a whole, with the mark that tells whether a later one is the same (runner.same_version)."""
    if not line or text == before:
        return text
    why, more = _why(run)
    from .runner import _version_mark, recorded_versions   # it imports this module
    if not why or any(text in was.values() for attempts in recorded_versions(run.spec).values() for was in attempts.values()):
        return text
    _tell(run, why, more)
    return f"{known_values.REDACTED} [hidden part {'-'.join(_version_mark(run.spec, line, create)) or 'unknown'}]"
