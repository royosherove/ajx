"""An agent runs as the person, so it can move the person's own Codex sign-in anywhere. ajx does not look where it went.
It notes the places before an agent runs, and looks at them before it archives or removes anything of that attempt. When
one is not as it was, ajx archives nothing and deletes nothing of the attempt, and says so in a file in the attempt's
folder. That holds until the person deletes the file. A sign-in that is back in its place does not end it: another one
can still lie in the workspace. Go: internal/util/sign_in_place.go and internal/runner/held.go."""

import hashlib
import os
import stat
import tempfile
import threading
from contextlib import suppress
from dataclasses import dataclass
from pathlib import Path

from . import util

HELD_FILE = "SIGN-IN-MOVED.txt"
AT_WORK = "at-work.json"   # in the folder of a report call: what its killed ajx knew of the person's sign-ins
_KNOWN, _LOCK = {}, threading.Lock()   # the places as this process first saw them, or as they were when the last attempt began


class SignInHeldError(RuntimeError):
    """The person's sign-in was moved or changed: nothing may go."""


def _read(file):
    """What can be a sign-in: a regular file, not large."""
    with open(os.open(file, os.O_RDONLY | os.O_NONBLOCK), "rb") as source:
        info = os.fstat(source.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > 1 << 20:
            raise OSError("no sign-in")
        return source.read()


def _sum(data):
    return hashlib.sha256(data).digest()


def folder_number(path):
    """The number the disk gave a folder."""
    info = os.stat(path)
    if not stat.S_ISDIR(info.st_mode):
        raise NotADirectoryError(str(path))
    return f"{info.st_dev}:{info.st_ino}"


@dataclass
class Place:
    """A sign-in file, or the folder it lies in, as it was."""
    path: str
    real: str = ""     # where its links led; empty when that was not noted
    number: str = ""   # of a folder: what the disk calls it
    seen: bool = False  # by this process: the content below is known. It is never written or told
    sum: bytes = b""
    renewed: float = 0

    @classmethod
    def now(cls, path, folder):
        """Raises OSError when it is not there."""
        real = os.path.realpath(path, strict=True)
        if folder:
            return cls(path, real, folder_number(real), True)
        data = _read(real)
        return cls(path, real, "", True, _sum(data), util._last_renewal(real)[0] or 0)

    def away(self, copied=""):
        """Why the place is not as it was; "" when it is. A later renewal of the sign-in in its place is no change.
        copied is ajx's copy of the file, when the attempt had one: after a kill, only that tells what the file held."""
        try:
            now = Place.now(self.path, self.number != "")
        except PermissionError:
            return f"ajx cannot look at {self.path} any more"
        except OSError:
            return f"{self.path} is not there any more"
        if self.real and now.real != self.real:
            return f"{self.path} now leads to {now.real}"
        if now.number != self.number:
            return f"{self.path} is another folder now"
        if self.seen:
            return "" if now.sum == self.sum or now.renewed > self.renewed else f"{self.path} holds something else now"
        if copied:
            with suppress(OSError):
                if _sum(_read(copied)) == now.sum:
                    return ""
            return f"{self.path} is not the same as ajx's copy of it, so one of the two was changed"
        return ""


def watch(spec):
    """(places, away): the places of the sign-ins that a trial can copy, for an attempt or a report call that begins now.
    away is one that was there earlier in this process and is not now: an agent of another attempt may have it."""
    places, away, noted = [], "", set()
    with _LOCK:
        for file in util.sign_in_files(spec):
            for path, folder in ((os.path.dirname(file), True), (file, False)):
                if path in noted:
                    continue
                noted.add(path)
                was, now = _KNOWN.get(path), None
                with suppress(OSError):
                    now = Place.now(path, folder)
                if was and (now is None or now.real != was.real):
                    away = path
                elif now:
                    _KNOWN[path] = now
                    places.append(now)
    return places, away


def away(places, copy_of="", copied=""):
    """The first Place.away of places. copied is the copy of the file copy_of."""
    return next(filter(None, (place.away(copied if place.path == copy_of else "") for place in places)), "")


def record(places):
    """What state.json holds of places: where, never what."""
    return [{"path": place.path, "real": place.real, "number": place.number} for place in places]


def places_from(recorded):
    return [Place(str(one.get("path") or ""), str(one.get("real") or ""), str(one.get("number") or ""))
            for one in recorded or [] if isinstance(one, dict)]


def remove_copies(folder, places):
    """Remove from folder every file with the content of a sign-in that is in its place now, or that it had when places
    were noted. Returns their paths. It follows no link, and never removes the sign-in in its place."""
    sums, removed, own = set(), [], {place.real for place in places} | {os.path.realpath(place.path) for place in places}
    if os.path.islink(folder):   # an agent put it there: it can lead to the person's own folder
        return removed
    for place in places:
        with suppress(OSError):
            data = b"" if place.number else _read(place.path)
            if len(data) >= 20:   # "{}" is not known by its content
                sums |= {_sum(data), place.sum}
    for at, _, names in os.walk(folder) if sums else ():
        for name in names:
            path = os.path.join(at, name)
            try:
                info = os.lstat(path)
                if not stat.S_ISREG(info.st_mode) or not 20 <= info.st_size <= 1 << 20 or os.path.realpath(path) in own \
                        or _sum(_read(path)) not in sums:
                    continue
            except OSError:
                continue
            util._opened(at, os.stat(at))
            try:
                os.unlink(path)
            except OSError as exc:
                raise RuntimeError(f"could not take a copy of your sign-in out of {path}: {exc.strerror or exc}") from None
            removed.append(path)
    return removed


def hold_call(spec, scratch, config, why):
    """Move the folders of a report call out of the output folder, whole."""
    from .runner import _move_tree, _remove_own_tree
    begin = f"Your Codex sign-in was moved or changed while the agent of a report call ran: {why}. ajx "
    kept = ""
    try:
        try:
            root = util.sign_in_root(spec)
        except RuntimeError:
            root = os.path.dirname(scratch)
        kept = tempfile.mkdtemp(prefix="kept-report-call-", dir=root)
        for name, source in (("config", config), ("call", scratch)):
            if source and os.path.lexists(source) and _move_tree(source, os.path.join(kept, name)):
                _remove_own_tree(source)
        util.tell_sign_in(f"{begin}does not know where it is now. It took the folders of that call out of the reports, whole, and deleted nothing: "
                          f"look for it in {kept}. ajx does not touch that folder again: delete it when you are done.")
    except OSError as exc:
        util.tell_sign_in(f"{begin}could not take the folders of that call out of the reports ({exc}): look for it in {scratch}, {config} and {kept}.")
    return SignInHeldError(f"your Codex sign-in was moved or changed: {why}")


def hold_left_call(spec, scratch):
    """Do that for a call that a killed ajx left."""
    path = Path(scratch) / AT_WORK
    if os.path.islink(scratch) or not os.path.lexists(path):
        return False
    recorded = util.read_json(path)
    recorded = recorded if isinstance(recorded, dict) else {}
    left = util.ReporterFolder.left(spec, scratch)
    try:
        config, copy_of = str(left[-1].path) if left else "", str(recorded.get("copy_of") or "")
        if not config and copy_of:
            if os.path.lexists(str(recorded.get("config") or "")):
                return False   # the call is at work
            copy_of = ""   # a restart emptied that folder
        why = away(places_from(recorded.get("places")), copy_of, os.path.join(config, "auth.json"))
        if why:
            hold_call(spec, str(scratch), config, why)
            return True
        path.unlink(missing_ok=True)
        return False
    finally:
        for folder in left:
            folder.close()


class Holder:
    """The part of runner.Run that holds an attempt."""

    _sign_ins = None   # where the person's sign-ins were when this process took up the attempt

    def _watch_sign_ins(self):
        """Note the person's sign-ins for an attempt that begins now."""
        places, missing = watch(self.spec)
        if missing:
            raise RuntimeError(f"no attempt was started: your Codex sign-in was there when ajx started, and is not now: {missing}")
        self._note_sign_ins(places)
        self.state.pop("sign_in_copy_of", None)

    def _note_sign_ins(self, places):
        self._sign_ins = places
        self.state["sign_in_places"], self.state["sign_ins_checked"] = record(places), False

    def _take_up_sign_ins(self):
        """For a process that goes on with an attempt. What it finds now is what the agent had, when the last process
        checked it at its end."""
        if not self.state.get("paths") or self.copied or self.done("archive") or self.state.get("sign_ins_checked") is not True:
            return
        places, missing = watch(self.spec)
        if not missing and not away(places_from(self.state.get("sign_in_places"))):
            self._note_sign_ins(places)

    def _sign_ins_checked(self):
        """Write down at the end of a process that all is as it was."""
        if "sign_in_places" in self.state and self.state.get("sign_ins_checked") is not True and not util.worker_may_run(self.state):
            with suppress(SignInHeldError):
                self._refuse_when_held()
                self.state["sign_ins_checked"] = True
                self.save()

    def _refuse_when_held(self):
        """Raises SignInHeldError when nothing of this attempt may go."""
        if not self.state.get("paths") or self.copied or self.done("archive"):
            return
        note = self.run_dir / HELD_FILE
        refusal = f"your Codex sign-in was moved or changed: see {note}"
        if self.state.get("sign_in_held") is True:
            try:
                os.lstat(note)
                text = ""
                with suppress(OSError):
                    text = note.read_text(encoding="utf-8", errors="replace").strip()
                util.tell_sign_in(text or refusal)
            except FileNotFoundError:   # the person has looked: what is there now is as it should be
                del self.state["sign_in_held"]
                self._note_sign_ins(watch(self.spec)[0])
                self.state["sign_ins_checked"] = True
                self.save()
                return
            raise SignInHeldError(refusal)
        why = self._sign_in_away()
        if not why:
            return
        folders = [self._live_root(key) for key in ("workspace", "config_dir", "home_dir", "cache_dir")]
        text = (f"Your Codex sign-in was moved or changed while the agent of {self.run_id} ran: {why}. ajx does not know where it is now, so it took "
                f"nothing of this attempt into the reports and deleted nothing. Look for it in {', '.join(f for f in folders if f and os.path.exists(f))}. "
                "Put it back, or sign in again, and take every sign-in out of these folders. "
                f"Then delete {note}: the next `ajx run` goes on with this attempt, takes the folders into the reports and removes them.")
        if util.in_repository(folders[0]):
            text += f" {folders[0]} lies in a git repository: do not commit it before."
        util.tell_sign_in(text)
        with suppress(OSError):
            note.unlink()   # an agent can have put a link there
        try:
            with open(os.open(note, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w", encoding="utf-8", errors="surrogateescape") as file:
                file.write(text + "\n")
        except OSError:
            raise SignInHeldError(f"your Codex sign-in was moved or changed: {why}") from None   # the next look finds the same
        self.state["sign_in_held"] = True
        with suppress(OSError):
            self.save()
        self.log(f"[{self.run_id}] SIGN-IN: {text}")
        raise SignInHeldError(refusal)

    def _live_root(self, key):
        path, owned = (self.state.get("paths") or {}).get(key) or "", self.state.get("owned_paths")
        return path if owned is None or path in owned else ""

    def _sign_in_away(self):
        if self._sign_ins is not None:
            return away(self._sign_ins)
        copied = os.path.join(self._live_root("config_dir"), "auth.json")
        recorded, copy_of = self.state.get("sign_in_places"), str(self.state.get("sign_in_copy_of") or "")
        if self.state.get("sign_ins_checked") is True:   # the last process removed the copy, if it had to
            copy_of = ""
        if "sign_in_places" not in self.state:   # an attempt of an older ajx
            if not hasattr(self.auth, "sign_in_source") or not os.path.lexists(copied):
                return ""
            copy_of = str(self.auth.sign_in_source())
            recorded = [{"path": copy_of}]
        return away(places_from(recorded), copy_of, copied)

    def _leave_out_copies(self):
        """Take copies of the sign-in that is in its place out of the workspace, before that goes into the reports."""
        places = self._sign_ins if self._sign_ins is not None else places_from(self.state.get("sign_in_places"))
        workspace = self._live_root("workspace")
        for path in remove_copies(workspace, places) if workspace and not self.copied else ():
            self.log(f"[{self.run_id}] left out of the reports, as it is a copy of your Codex sign-in: {path}")
