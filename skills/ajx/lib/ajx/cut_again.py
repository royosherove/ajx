"""A person takes a secret out of the reports while ajx works on them. ajx cannot tell that from a `git checkout`, so it puts its own files back and says so
once. That line can be lost: a closed terminal, `| head`, a run that the page began. So the names of these files stay on record in the output folder, and
text() tells of them until the person deletes the record. ajx does not look whether they were changed again: what it made from them meanwhile can have the
secret too. The record has names only, never what was taken out. The Go CLI does the same (internal/spec/cut_again.go)."""

import os
import shlex
import stat
from contextlib import suppress

from . import inputfiles, kept
from .util import write_json

FILE = "cut-again.json"   # that record
ABOUT = ("Files that somebody changed or deleted while ajx worked, and that ajx put back or made from what it had read before. ajx names them until you "
         "delete this file.")


class Cuts:
    """The record of one output folder, for one ajx run. Who calls holds the lock of the reports."""

    def __init__(self, store):
        self.store, self.path = store, f"{store.out}/{FILE}"
        self.swept = False   # a command deleted the whole output folder while ajx was at work, and this record with it
        self.undone = {}     # the record as this process knows it

    def begin(self):
        if not text(self.store.out, True):
            with suppress(OSError):
                os.unlink(self.path)   # their attempts are gone
        self.undone = self._now()

    def _now(self):
        """The record now. When a command of the trial cleaned the whole output folder, it went with it: else the person deleted it."""
        return _record(self.path) or (self.undone if self.swept else {})

    def goes_back(self, name, folder, files, gone=False):
        """Notes files of an attempt, or beside the attempts (name ""), that somebody changed, before they are put back: on a full disk nothing comes
        back unsaid. folder has them. gone: they were gone with the whole `runs/`, most likely by a command of the trial, so only a command
        that hands the reports on says it."""
        attempts = dict(_dict(self._now().get("attempts")))
        one, token = _dict(attempts.get(name)), _token(folder)
        known = {} if _another(token, one) else dict(_dict(one.get("files")))   # those of an attempt that is gone
        for file in files:
            with suppress(OSError):
                if stat.S_ISREG(os.lstat(f"{folder}/{file}").st_mode) and file != ".gitignore" and not file.startswith("docker-guard/"):
                    known[file] = {"all": bool(gone) and _dict(known.get(file, {"all": True})).get("all") is True}
        if known:
            attempts[name] = {"run_token": token, "files": known}
            self.undone = {"about": ABOUT, "attempts": attempts}
            write_json(self.path, self.undone)

    def hold(self):
        """The record comes back with the reports."""
        with suppress(OSError):
            if (record := self._now()) and not os.path.lexists(self.path):
                write_json(self.path, record)


def text(out, hands_on=False):
    """What a person is told of the files on that record, of attempts that are still there, "" for none. hands_on: for a command that hands them on."""
    store, said = kept.store(out), []
    for name, one in sorted(_dict(_record(f"{store.out}/{FILE}").get("attempts")).items()):
        folder, one = store.at(name) if name else store.out, _dict(one)
        with suppress(ValueError):   # no name of a folder
            if not os.path.lexists(folder) or _another(_token(folder), one):
                continue
            if files := [file for file, noted in sorted(_dict(one.get("files")).items()) if hands_on or _dict(noted).get("all") is not True]:
                said.append(f"{inputfiles.listing(files)} of {inputfiles.listing([name]) or 'the output folder'}")
    if not said:
        return ""
    out = os.path.abspath(out)   # the line is typed from any folder
    places = shlex.quote(out) + (" " + shlex.quote(f"{out}/runs/") if os.path.islink(f"{out}/runs") else "")   # grep passes by a link in it
    return (f"somebody changed or deleted these files while ajx worked, and ajx put its own back, or made them from what it had read before: {'; '.join(said)}. If you took a "
            "secret out, it came back, and what was made from them can have it too: take it out again before you hand anything on. "
            f"`grep -rlF 'part-of-it' {places}` (a part of it in the place of `part-of-it`) names each file that has it. When it names none, or when nothing was "
            f"to go: `rm {shlex.quote(f'{out}/{FILE}')}`. Until then ajx says this again.")


def _dict(value):
    return value if isinstance(value, dict) else {}


def _record(path):
    from .kept_reports import _record as read   # it imports this module
    return read(path)


def _token(folder):
    return str(_record(f"{folder}/state.json").get("run_token") or "")


def _another(token, one):
    was = one.get("run_token")
    return bool(token and was) and token != was
