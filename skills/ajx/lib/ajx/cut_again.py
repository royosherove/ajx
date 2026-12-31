"""A person takes a secret out of the reports while ajx works on them. ajx cannot tell that from a `git checkout`, so it puts its own files back and says so
once. That line can be lost: a closed terminal, `| head`, a run that the page began. So the names of these files stay on record in the output folder, and
text() tells of them until each was changed again or is gone, or the person deletes the record. It has names and digests only, never what was taken
out. The Go CLI does the same (internal/spec/cut_again.go)."""

import hashlib
import os
import shlex
import stat
from contextlib import suppress

from . import inputfiles, kept
from .util import write_json, wrote_it

FILE = "cut-again.json"   # that record
ABOUT = ("Files that somebody changed while ajx worked, and that ajx put back or made from what it had read before. ajx names them until each was changed "
         "again, or this file is deleted.")


class Cuts:
    """The record of one output folder, for one ajx run. Who calls holds the lock of the reports."""

    def __init__(self, store):
        self.store, self.path = store, f"{store.out}/{FILE}"
        self.swept = False   # a command deleted the whole output folder while ajx was at work, and this record with it
        self.undone = {}     # the record as this process knows it
        self.ours = set()    # what this process put back

    def begin(self):
        if not text(self.store.out):
            with suppress(OSError):
                os.unlink(self.path)   # each was changed again
        self.undone = self._now()

    def _now(self):
        """The record now. When a command of the trial cleaned the whole output folder, it went with it: else the person deleted it."""
        return _record(self.path) or (self.undone if self.swept else {})

    def goes_back(self, name, folder, files, made=False):
        """Notes files of an attempt, or beside the attempts (name ""), that hold again what somebody changed. folder has them as they are then. It
        is written before they are put back: on a full disk nothing comes back unsaid. made: ajx made them from what it had read before the change."""
        attempts = dict(_dict(self._now().get("attempts")))
        one, token = _dict(attempts.get(name)), _token(folder)
        known = {} if _another(token, one) else dict(_dict(one.get("files")))   # those of an attempt that is gone
        for file in files:
            with suppress(OSError):
                info = os.lstat(f"{folder}/{file}")
                if file != ".gitignore" and stat.S_ISREG(info.st_mode) and info.st_size:
                    known[file] = {"bytes": info.st_size, "sha256": _sum(f"{folder}/{file}", info.st_size), "made": made}
                    if not made:
                        self.ours.add((name, file))
        if known:
            attempts[name] = {"run_token": token, "files": known}
            self.undone = {"about": ABOUT, "attempts": attempts}
            write_json(self.path, self.undone)

    def hold(self, grows):
        """ajx itself wrote some of these files anew since, from the same words."""
        with suppress(OSError):
            attempts = _dict(self._now().get("attempts"))
            if attempts and not os.path.lexists(self.path):
                write_json(self.path, self._now())
            for name, one in sorted(attempts.items()):
                folder = self.store.at(name) if name else self.store.out
                anew = []
                for file, noted in sorted(_dict(_dict(one).get("files")).items()):
                    with suppress(OSError):
                        if (name, file) in self.ours and not grows(file) and wrote_it(os.lstat(f"{folder}/{file}")) and not _still(f"{folder}/{file}", noted):
                            anew.append(file)
                if anew:
                    self.goes_back(name, folder, anew)


def text(out):
    """What a person is told of the files on that record that are still as ajx put them back, "" for none."""
    store, said = kept.store(out), []
    for name, one in sorted(_dict(_record(f"{store.out}/{FILE}").get("attempts")).items()):
        folder, one = store.at(name) if name else store.out, _dict(one)
        noted = {} if _another(_token(folder), one) else _dict(one.get("files"))
        still = [file for file in sorted(noted) if _still(f"{folder}/{file}", noted[file])]
        made = [file for file in noted if _dict(noted[file]).get("made") is True]
        files = [file for file in still if file not in made]
        if all(file in still for file in made):   # not each of these has what was taken out: when one was changed, the person has seen to it
            files += sorted(made)
        if files:
            said.append(f"{inputfiles.listing(files)} of {inputfiles.listing([name]) or 'the output folder'}")
    if not said:
        return ""
    out = os.path.abspath(out)   # the line is typed from any folder
    places = shlex.quote(str(out)) + (" " + shlex.quote(f"{out}/runs/") if os.path.islink(f"{out}/runs") else "")   # grep passes by a link in it
    return (f"somebody changed or deleted these files while ajx worked, and ajx put its own back, or made them from what it had read before: {'; '.join(said)}. If you took a "
            "secret out, it is there again, and in what was made from them: take it out again before you hand anything on. "
            f"`grep -rlF 'part-of-it' {places}` (a part of it in the place of `part-of-it`) names each file that has it. When that is done, or when nothing was "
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


def _still(path, noted):
    """The file begins as it did when it was noted. More can have been printed into it since."""
    size = _dict(noted).get("bytes")
    return isinstance(size, int) and size > 0 and _sum(path, size) == noted.get("sha256")


def _sum(path, size):
    """The digest of so many bytes of a file, "" when it has fewer."""
    found = hashlib.sha256()
    with suppress(OSError), open(path, "rb") as file:
        while size and (part := file.read(min(size, 1 << 20))):
            found.update(part)
            size -= len(part)
    return "" if size else found.hexdigest()
