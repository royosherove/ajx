"""An agent runs as the person, so it can move the person's own Codex sign-in anywhere. ajx does not look where it went.
It notes the places before an agent runs, and looks at them before it archives or removes anything of that attempt. When
one is not as it was, ajx archives nothing and deletes nothing of the attempt, and says so in a file in the attempt's
folder. That holds until the person deletes the file. A sign-in that is back in its place does not end it: another one
can still lie in the workspace. Go: internal/util/sign_in_place.go and internal/runner/held.go."""

import fcntl
import hashlib
import json
import os
import re
import stat
import tempfile
import threading
import time
from contextlib import contextmanager, suppress
from dataclasses import dataclass
from pathlib import Path

from . import first_place, leftout, util

HELD_FILE = "SIGN-IN-MOVED.txt"
AT_WORK = "at-work.json"   # in the folder of a report call: what its killed ajx knew of the person's sign-ins
# Beside the folder of a report call that was moved out: where it is now, one path in a line.
HELD_CALLS_FILE = "SIGN-IN-MOVED-REPORT-CALLS.txt"
# The places as this process first saw them, or as they were when the last attempt began. _SUMS: all that a sign-in held
# while this process looked. _TRIAL: places that a command of the trial made: not the person's. _MADE: the same in the
# person's own folder: looked after, until a command of the trial removes it. _ENDED: those that one removed.
_KNOWN, _SUMS, _TRIAL, _MADE, _ENDED, _LOCK = {}, set(), set(), set(), set(), threading.Lock()
_SETUP = set()   # all that were ever in _MADE: when one is written again, that is a setup's doing too
_BUSY = []       # commands of trials that run now
_TURN = [0]      # how many have begun
_FRESH = set()   # not there when one of those began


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
    info: os.stat_result = None
    link: bool = False  # the file's own name was a link
    turn: int = -1     # how many commands of trials had begun; -1: one ran just then

    @classmethod
    def now(cls, path, folder):
        """Raises OSError when it is not there."""
        real = os.path.realpath(path, strict=True)
        if folder:
            return cls(path, real, folder_number(real), True)
        data = _read(real)
        return cls(path, real, "", True, _sum(data), util._last_renewal(real)[0] or 0, os.stat(real),
                   real != os.path.join(os.path.realpath(os.path.dirname(path)), os.path.basename(path)))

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
            if self.seen and not self.number and now.renewed > self.renewed \
                    and os.path.dirname(now.real) == os.path.realpath(os.path.dirname(self.path)):
                return ""   # a new sign-in took the place of the person's link
            return f"{self.path} now leads to another place"
        # A restart can give the disk another number, before the colon.
        if now.number != self.number and (self.seen or now.number.partition(":")[2] != self.number.partition(":")[2]):
            return f"{self.path} is another folder now"
        if self.seen:
            if now.sum != self.sum and now.renewed <= self.renewed:
                return f"{self.path} holds something else now"
            if self.info and now.sum == self.sum and not os.path.samestat(now.info, self.info) \
                    and util.original_lives(self.info):   # what lay beside it can have gone with it
                return f"{self.path} is a copy of the file that was there, and that one is somewhere else now"
            return ""
        if copied:   # without that copy (a restart can empty its folder) only a missing file tells something
            try:
                if _sum(_read(copied)) == now.sum:
                    return ""
            except FileNotFoundError:
                return ""
            except OSError:
                pass
            return f"{self.path} is not the same as ajx's copy of it, so one of the two was changed"
        return ""

    def moved(self):
        """As away, for a place that setups write or remove meanwhile. What it holds then tells nothing, but a file that
        lives on elsewhere was not written anew. What a link led to rightly lives on."""
        if self.link:
            return ""
        now = None
        with suppress(OSError):
            now = Place.now(self.path, self.number != "")
        if self.seen and now and now.real != self.real:
            return f"{self.path} now leads to another place"
        if self.seen and self.info and not (now and os.path.samestat(now.info, self.info)) and util.original_moved(self.info):
            return f"the file that was at {self.path} is somewhere else now"
        return ""


def watch(spec):
    """(places, away): the places of the sign-ins that a trial can copy, for an attempt or a report call that begins now.
    away is one that was there earlier in this process and is not now: an agent of another attempt may have it."""
    places, away, noted = [], "", set()
    with _LOCK:
        for file in util.sign_in_files(spec):
            for path, folder in ((os.path.dirname(file), True), (file, False)):
                if path in noted or path in _TRIAL:
                    continue
                noted.add(path)
                if not folder:
                    util.note_original(path)   # keeps it open, for original_lives
                was, now = _KNOWN.get(path), None
                with suppress(OSError):
                    now = Place.now(path, folder)
                if was and now is None and path in _ENDED and not was.moved():   # a teardown is removing it
                    _KNOWN.pop(path)
                    was = None
                if was and path not in _MADE and (path not in _SETUP or was.moved()) and (now is None or now.real != was.real and was.away()):
                    away = path
                elif now:
                    now.turn = -1 if _BUSY else _TURN[0]
                    _KNOWN[path] = now
                    if now.info and now.info.st_size >= 20:   # "{}" is not known by its content
                        _SUMS.add(now.sum)
                    places.append(now)
    return places, away


def away(places, copy_of="", copied=""):
    """The first Place.away of places. copied is the copy of the file copy_of."""
    return next(filter(None, (place.moved() if _setups_own(place) else place.away(copied if place.path == copy_of else "")
                              for place in places if place.path not in _TRIAL)), "")


def _setups_own(place):
    """A setup made it, now or earlier, and it is there, or a teardown can have removed it. Setups of attempts that run at
    once can each write it. When no command of a trial ran since place was noted, only an agent can have changed it."""
    if place.seen and place.turn == _TURN[0]:
        return False
    return place.path in (_SETUP if os.path.exists(place.path) else _ENDED if not os.path.lexists(place.path) else ())


def last_copy_in(places, folders, ours=""):
    """A setup made a place, now or earlier, and since it was noted it was written anew, by another setup or by an agent.
    Then a copy in folders of what it held can be the only one. ours is ajx's own copy."""
    for place in places:
        if not place.info or place.info.st_size < 20 or place.path in _TRIAL or not os.path.lexists(place.path) \
                or not _setups_own(place) or not place.away():
            continue
        found = []
        for folder in filter(None, folders):
            _each_file(str(folder), lambda path, data: found.append(path) if _sum(data) == place.sum and path != ours else None)
        if found:
            return f"{place.path} does not hold any more what it held, and a copy of that is at {_listed(found)}"
    return ""


def trial_commands(spec):
    """Called before commands of the trial's own run, as its setup, and what it returns after them: (own, removed, made).
    own: the places that were not there before and that they made. Those are the trial's own from then on, also for the other
    attempts. A new link to a file that is older is not: that can be an account of the person. removed: the places that were there before and are gone. No agent of this attempt ran meanwhile, so for this
    attempt that is no loss. An agent of another attempt can have done it: that attempt still looks for them.
    made: as own, but in the person's own folder. Such a sign-in is looked after as the person's, until a command of the
    trial removes it again."""
    paths = list(dict.fromkeys(path for file in util.sign_in_files(spec) for path in (os.path.dirname(file), file)))
    there, began = {path: os.path.lexists(path) for path in paths}, time.time() - 1   # a disk's clock can be behind

    def changed(path):
        try:
            return os.stat(path).st_ctime >= began
        except OSError:
            return False

    with _LOCK:
        _FRESH.update(path for path in paths if not there[path] and path not in _KNOWN)   # one that is known is only away for a while
        if not _BUSY:   # what is there and no command wrote: the person signed in
            theirs = {path for path in paths if there[path] and path not in _MADE}
            _SETUP.difference_update(theirs)
            _ENDED.difference_update(theirs)
        _ENDED.update(path for path in paths if path in _SETUP)   # from now on it can go at any moment, also for an attempt beside this one
        _BUSY.append(1)
        _TURN[0] += 1

    def done():
        own, removed = [], []
        with _LOCK:
            _BUSY.pop()
            for path in paths:
                home = os.path.dirname(path) if os.path.basename(path) == "auth.json" else path
                personal = home in (str(Path.home() / ".codex"), util.own_codex_home())
                if os.path.lexists(path) and path in _FRESH | _SETUP and changed(path):
                    (_MADE if personal else _TRIAL).add(path)
                    if personal:
                        _SETUP.add(path)
                if path in _TRIAL:
                    own.append(path)
                elif there[path] and not os.path.lexists(path):
                    removed.append(path)
                    _KNOWN.pop(path, None)   # it is no reason to refuse later attempts
                    _MADE.discard(path)
                elif os.path.lexists(path) and not _BUSY:   # else a teardown beside this one can still remove it
                    _ENDED.discard(path)
            if not _BUSY:
                _FRESH.clear()
            return own, removed, [path for path in paths if path in _MADE]
    return done


def trial_sign_ins(paths, made=()):
    """For a later process: what trial_commands returned as own and made."""
    with _LOCK:
        for path in made:   # gone: a teardown can have removed it, of this attempt or of another
            _SETUP.add(path)
            (_MADE if os.path.lexists(path) else _ENDED).add(path)
        for path in paths:
            _TRIAL.add(path)
            _KNOWN.pop(path, None)


def record(places):
    """What state.json holds of places: where, never what."""
    return [{"path": place.path, "real": place.real, "number": place.number} for place in places]


def places_from(recorded):
    return [Place(str(one.get("path") or ""), str(one.get("real") or ""), str(one.get("number") or ""))
            for one in recorded or [] if isinstance(one, dict)]


def mounts_reach(words, base, places):
    """One of words, the mounts and arguments of a container, names a folder of this machine in which one of places lies, or
    the file itself."""
    files = [os.path.realpath(place.path) for place in places if not place.number]
    for path in (part for word in words
                 for part in re.split("[:,=]", str(word).removeprefix("-v")) if part):   # docker also takes -v/folder:/place
        path = os.path.expanduser(path)
        if not os.path.isabs(path):
            if not path.startswith("."):
                continue
            path = os.path.join(base, path)
        path = os.path.realpath(path)
        if any(path == "/" or file == path or file.startswith(path + "/") for file in files):
            return True
    return False


def renewed_since(file, copied):
    """file has a later renewal than copied. So with a copied that is still as ajx made it, the person's own Codex can have
    renewed file."""
    try:
        return bool(0 < Place.now(copied, False).renewed < Place.now(file, False).renewed)
    except OSError:
        return False


def other_content(file, data):
    """file is not there, or holds something else than data that has no date of a renewal. With a date it is a sign-in that
    came before or after data."""
    try:
        now = Place.now(file, False)
    except OSError:
        return True
    return now.sum != _sum(data) and not now.renewed


def content(file):
    """What a sign-in file holds, for copies_in; empty when it is not there."""
    try:
        return _read(file)
    except OSError:
        return b""


def copies_in(folder, places, *contents, fixture=""):
    """(copies, alike, unread) of the files in folder. It follows no link, and leaves out the sign-in in its place.
    copies: they hold one of contents, or what a sign-in had while this process looked. alike: they only have the form of a
    sign-in: a copy whose content is known no more, or another account, of which this can be the only file. So those never
    go. One that lies in fixture too, the person's folder that this one was made from, is left out. unread: what it could not
    look into."""
    with _LOCK:
        sums = set(_SUMS)
    copies, form, own = [], {}, {place.real for place in places} | {os.path.realpath(place.path) for place in places}
    for data in [*contents, *(content(place.path) for place in places if not place.number)]:
        if len(data) >= 20:   # "{}" is not known by its content
            sums.add(_sum(data))

    def visit(path, data):
        known = _sum(data) in sums
        if not known and not _looks_like_sign_in(data) or os.path.realpath(path) in own:
            return
        if known:
            copies.append(path)
        else:
            form[path] = _sum(data)
    unread, theirs = _each_file(str(folder), visit), set()
    if fixture and form:
        _each_file(os.path.realpath(fixture), lambda path, data: theirs.add(_sum(data)), may_open=False)
    return sorted(copies), sorted(path for path, one in form.items() if one not in theirs), sorted(unread)


def _looks_like_sign_in(data):
    """data has a form that Codex writes. Such a file is only held, so when in doubt it is one. But an app's own settings can
    have an OPENAI_API_KEY."""
    if b'_token"' not in data and b'"auth_mode"' not in data and b'"OPENAI_API_KEY"' not in data:
        return False

    def refuse(name):
        raise ValueError(name)

    def text(value):
        return isinstance(value, str) and value != ""
    try:
        form = json.loads(data.decode("utf-8-sig", "replace"), parse_constant=refuse)
    except (ValueError, RecursionError):
        return False
    if not isinstance(form, dict):
        return False
    tokens = form.get("tokens") if isinstance(form.get("tokens"), dict) else {}
    token = any(map(text, map(tokens.get, ("access_token", "refresh_token", "id_token"))))
    if token and text(form.get("last_refresh")):
        return True
    newer = {"agent_identity", "personal_access_token", "bedrock_api_key"}
    if ("auth_mode" in form or "OPENAI_API_KEY" in form) and any(map(form.get, newer)):
        return True
    known = {"auth_mode", "OPENAI_API_KEY", "tokens", "last_refresh", *newer}
    return (token or text(form.get("OPENAI_API_KEY"))) and ("auth_mode" in form or len(form) > 1 and set(form) <= known)   # alone it is as often an app's


def file_mark(path):
    """Tells later whether a file is still the one it was, without a word of what it holds. It has no number of the disk: a
    restart can change that."""
    try:
        info = os.lstat(path)
    except OSError:
        return ""
    return f"{info.st_ino}:{info.st_mtime_ns}" if stat.S_ISREG(info.st_mode) else ""


def _each_file(folder, visit, may_open=True):
    """Call visit(path, data) for the files below folder that can be a sign-in by their size. Returns what it could not look
    into. What is the caller's own and closed to them is opened for that time, when may_open."""
    unread, closed, folders = [], [], [folder]

    def opened(path, info):
        if not may_open or not stat.S_ISDIR(info.st_mode) and info.st_nlink > 1:   # the other name can be the person's file elsewhere
            return False
        try:
            os.chmod(path, stat.S_IMODE(info.st_mode) | 0o500)
        except OSError:
            return False
        closed.append((path, stat.S_IMODE(info.st_mode)))
        return True

    def read(path, info):
        try:
            return _read(path)
        except PermissionError:
            if not opened(path, info):
                raise
            return _read(path)
    try:
        while folders:
            at, names = folders.pop(), []
            try:
                info = os.lstat(at)
                if not stat.S_ISDIR(info.st_mode):   # a link can lead to the person's own folder
                    continue
                if info.st_mode & 0o500 != 0o500:
                    opened(at, info)
                names = os.listdir(at)
            except FileNotFoundError:
                continue
            except OSError:
                unread.append(at)
            for name in names:
                path = os.path.join(at, name)
                try:
                    info = os.lstat(path)
                    if stat.S_ISDIR(info.st_mode):
                        folders.append(path)
                    elif stat.S_ISREG(info.st_mode) and 20 <= info.st_size <= 1 << 20:
                        visit(path, read(path, info))
                except FileNotFoundError:
                    pass
                except OSError:
                    unread.append(path)
    finally:
        for path, mode in reversed(closed):
            with suppress(OSError):
                os.chmod(path, mode)
    return unread


UNSURE_CALL = "ajx cannot tell whether it is one: "   # begins what take_copies_out says


def _listed(paths):
    return os.fsencode(leftout.listing(paths)).decode("utf-8", "replace")


def _in_place_now(places):
    return {_sum(data) for data in (content(place.path) for place in places if not place.number) if data}


def other_sign_in(folders, places, copied=True, ours=""):
    """For what an ajx that was killed left: its folders, that would be deleted now. Not empty when one holds what can be a
    sign-in and is not the same as one that is in its place: the person can have signed in again meanwhile.
    copied: their auth.json was a copy of the person's, so it counts in any form. Else an auth plugin can have made it.
    ours: ajx's own copy, as it made it."""
    in_place, found = _in_place_now(places), []
    for folder in map(str, folders):
        copies, alike, unread = copies_in(folder, places)
        # What this process saw earlier is not what is there now.
        found += alike + [path for path in copies if (data := content(path)) and _sum(data) not in in_place] + unread
        for path in (os.path.join(folder, "auth.json"), os.path.join(folder, "config", "auth.json")) if copied else ():
            try:
                other = _sum(_read(path)) not in in_place
            except (FileNotFoundError, NotADirectoryError):
                other = False
            except OSError:
                other = True
            if other and path not in found:
                found.append(path)
    found = [path for path in found if path != ours]
    return UNSURE_CALL + _listed(found) if found else ""


def take_copies_out(folder, places, *contents):
    """Take the copies of a sign-in out of the folder of a report call, and say so. Returns why there can still be one."""
    copies, unsure, unread = copies_in(folder, places, *contents)
    try:
        remove_copies(copies)
    except (OSError, RuntimeError):
        return UNSURE_CALL + _listed(copies)
    if copies:
        util.tell_sign_in(f"An agent copied your Codex sign-in into the folder of a report call. ajx took the copy out: {_listed(copies)}.")
    unsure += unread
    return UNSURE_CALL + _listed(unsure) if unsure and has_file(places) else ""   # without a file no agent could reach one


def has_file(places):
    """A sign-in file is among places, not only its folder."""
    return any(not place.number for place in places)


def remove_copies(copies):
    """Remove what copies_in found."""
    for path in copies:
        util._opened(os.path.dirname(path), os.stat(os.path.dirname(path)))
        try:
            os.unlink(path)
        except OSError as exc:
            raise RuntimeError(f"could not take a copy of your sign-in out of {path}: {exc.strerror or exc}") from None


def mark_at_work(path, recorded):
    """Write that file and hold a lock on it, which ends with ajx. Returns the open file."""
    path = Path(path)
    path.unlink(missing_ok=True)
    file = open(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w", encoding="utf-8", errors="surrogateescape")
    try:
        with suppress(OSError):   # some network disks have none
            fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
        file.write(json.dumps(recorded) + "\n")
        file.flush()
    except BaseException:
        file.close()
        raise
    return file


def hold_call(spec, scratch, configs, why):
    """Move the folders of a report call out of the output folder, whole. configs: its private ones, as calls that were killed
    earlier can have left some."""
    configs = [configs] if isinstance(configs, str) else configs
    from .runner import _move_tree, _remove_own_tree
    beside = os.path.dirname(scratch)
    if why.startswith(UNSURE_CALL):
        util.tell_sign_in(f"The agent of a report call can have left a copy of your Codex sign-in, or another one: {why}.")
    else:
        util.tell_sign_in(f"Your Codex sign-in was moved or changed while the agent of a report call ran: {why}. ajx does not know where it is now. "
                          f"Look in {beside} too: that agent could write there.")
    kept = ""
    try:
        try:
            root = util.sign_in_root(spec)
        except RuntimeError as exc:
            root = next(iter(util.nearest_folders(spec, scratch)), None)
            if root is None:
                raise OSError(str(exc)) from None
        kept = tempfile.mkdtemp(prefix="kept-report-call-", dir=root)
        _note_held_call(beside, kept)   # before anything moves: a kill can come
        for i, config in enumerate(configs):
            if config and os.path.lexists(config) and _move_tree(config, os.path.join(kept, f"config-{i + 1}" if i else "config")):
                _remove_own_tree(config)
        _move_call(spec, scratch, kept)
    except OSError as exc:
        util.tell_sign_in(f"ajx could not take the folders of that report call out of the reports ({exc}): look for your sign-in in {scratch}, {', '.join(configs)} and {kept}.")
    tell_held_calls(beside)
    return SignInHeldError(f"your Codex sign-in may have been moved, changed or copied: {why}")


def note_of(run_dir):
    """The file that a person must follow before anything else is done with an attempt whose agent moved their
    sign-in; "" when there is none."""
    note = os.path.join(run_dir, HELD_FILE)
    return note if os.path.lexists(note) else ""   # gone: they did, and the next run finds it so


def _note_held_call(folder, kept):
    with open(os.open(os.path.join(folder, HELD_CALLS_FILE), os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600), "ab") as file:
        file.write(os.fsencode(kept) + b"\n")


def _move_call(spec, scratch, kept):
    """Move the own folder of a report call to kept, or, when that is on another disk and a file cannot be read, beside the
    reports: there a rename will do."""
    from .runner import _move_tree, _remove_own_tree
    if not os.path.lexists(scratch):   # the agent removed it
        os.mkdir(os.path.join(kept, "call"), 0o700)
        return
    try:
        if _move_tree(scratch, os.path.join(kept, "call")):
            _remove_own_tree(scratch)
        return
    except OSError:
        for root in util.nearest_folders(spec, scratch):
            near = ""
            try:
                near = tempfile.mkdtemp(prefix="kept-report-call-", dir=root)
                _note_held_call(os.path.dirname(scratch), near)
                os.rename(scratch, os.path.join(near, "call"))
            except OSError:
                with suppress(OSError):
                    os.rmdir(near)
                continue
            with suppress(OSError):
                os.symlink(os.path.join(near, "call"), os.path.join(kept, "call"))
            return
        raise


def held_calls(folder):
    """Where the folders of report calls are, as long as they are there."""
    try:
        with open(os.path.join(folder, HELD_CALLS_FILE), "rb") as file:
            paths = [os.fsdecode(line) for line in file.read().split(b"\n")]
    except OSError:
        return []
    return [path for path in paths if os.path.isabs(path) and os.path.lexists(path)]


def tell_held_calls(folder):
    from .runner import _reporter_folders
    cut = any(os.path.lexists(os.path.join(scratch, AT_WORK)) for scratch in _reporter_folders(Path(folder)))
    for path in held_calls(folder):
        with suppress(OSError):
            if os.path.basename(path).startswith("kept-report-call-"):
                os.rmdir(path)   # nothing came into it
                continue
        if cut and not os.path.lexists(os.path.join(path, "call")):
            util.tell_sign_in("ajx could take only a part of the folders of a report call, whose agent may have moved or copied your Codex sign-in, out of the "
                              f"reports, to {path}. The rest is still in {folder}. Look for your sign-in in both, before you share the reports.")
            continue
        util.tell_sign_in(f"The folders of a report call, whose agent may have moved or copied your Codex sign-in, are in {path}. ajx took them out of the reports, whole, "
                          "and deleted nothing. Look for your sign-in there, and delete that folder when you are done.")


def _at_work(path):
    try:
        with open(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as file:
            fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True
    except OSError:
        pass
    return False


def hold_left_call(spec, scratch):
    """Do that for a call that a killed ajx left. True when nothing of the call may go, also as it is still at work."""
    from .reporter import end_call, lock_call
    lock = lock_call(scratch)
    if lock is None:
        return True
    lock.close()
    path = Path(scratch) / AT_WORK
    if os.path.islink(scratch) or not os.path.lexists(path):   # no call was cut, or its agent removed the note too
        return _hold_unnoted_call(spec, str(scratch))
    if _at_work(path):
        return True
    for kept in held_calls(os.path.dirname(scratch)):
        if not os.path.lexists(os.path.join(kept, "call")):   # a kill came between the two moves of hold_call
            with suppress(OSError):
                _move_call(spec, str(scratch), kept)
            tell_held_calls(os.path.dirname(scratch))
            return True
    end_call(scratch)
    recorded = util.read_json(path)
    recorded = recorded if isinstance(recorded, dict) else {}
    if not places_from(recorded.get("places")):   # none was there, or the agent wrote over the note
        if _hold_unnoted_call(spec, str(scratch)):
            return True
        path.unlink(missing_ok=True)
        return False
    left = util.ReporterFolder.left(spec, scratch)
    try:
        configs, places = [str(folder.path) for folder in left], places_from(recorded.get("places"))   # one for each call that was killed
        copy_of, mark = str(recorded.get("copy_of") or ""), recorded.get("copy_mark")
        ours = [path for path in (os.path.join(config, "auth.json") for config in configs) if mark and mark == file_mark(path) and renewed_since(copy_of, path)]
        why = away(places) or other_sign_in([*configs, scratch], places, bool(copy_of), "".join(ours[:1])) \
            or take_copies_out(scratch, places, *(content(os.path.join(config, "auth.json")) for config in configs))
        if why:
            hold_call(spec, str(scratch), configs, why)
            return True
        path.unlink(missing_ok=True)
        return False
    finally:
        for folder in left:
            folder.close()


def _hold_unnoted_call(spec, scratch):
    """What the sign-in was as that call began is not known, so ajx deletes only what is the same as the one in its place.
    True also when that call is still at work."""
    left = util.ReporterFolder.left(spec, scratch)
    try:
        if util.ReporterFolder.at_work(spec, scratch, left):
            return True
        from .reporter import end_call
        end_call(scratch)
        configs, places = [str(folder.path) for folder in left], watch(spec)[0]   # one for each call that was killed
        if os.path.lexists(scratch) and any(not os.path.lexists(folder.pointer) for folder in left):
            why = f"{UNSURE_CALL}the agent removed ajx's own notes in {scratch}"
        elif configs and not has_file(places):
            why = f"{UNSURE_CALL}your own is not in its place, and that call left {leftout.listing(configs)}"
        else:
            why = other_sign_in([*configs, scratch], places)
            copies = [path for path in copies_in(scratch, places)[0] if path != os.path.join(scratch, "config", "auth.json")]   # of version 1.2.3, which goes
            if copies and not why:
                why = UNSURE_CALL + _listed(copies)
        if why:
            hold_call(spec, scratch, configs, why)
        return bool(why)
    finally:
        for folder in left:
            folder.close()


class Holder:
    """The part of runner.Run that holds an attempt."""

    _found = None   # what the last look before the end of ajx's own copy found
    _sign_ins = None   # where the person's sign-ins were when this process took up the attempt

    def _watch_sign_ins(self):
        """Note the person's sign-ins for an attempt that begins now."""
        places, missing = watch(self.spec)
        if missing:
            raise RuntimeError(f"no attempt was started: your Codex sign-in was there when ajx started, and is not now: {missing}")
        self._note_sign_ins(places)
        for key in ("sign_in_copy_of", "sign_in_copy_mark", "sign_ins_gone", "sign_in_copies"):
            self.state.pop(key, None)

    def _note_sign_ins(self, places):
        self._sign_ins = places
        self.state["sign_in_places"], self.state["sign_ins_checked"] = record(places), False

    @contextmanager
    def _trial_commands(self):
        """The trial's own commands run inside: trial_commands."""
        done = trial_commands(self.spec)
        try:
            yield
        finally:
            own, removed, made = done()
            if own:
                self.state["trial_sign_ins"] = own
            self.state.pop("sign_ins_made", None)
            if made:
                self.state["sign_ins_made"] = made
            if removed:
                def stays(place):
                    return place.path not in removed and os.path.dirname(place.path) not in removed
                self._sign_ins = [place for place in self._sign_ins or [] if stays(place)]
                self.state["sign_in_places"] = record(place for place in places_from(self.state.get("sign_in_places")) if stays(place))

    def _take_up_sign_ins(self):
        """For a process that goes on with an attempt, before any agent of it runs. When the last process checked all at its
        end, or the person ended a hold, what is new is the person's doing."""
        if not self.state.get("paths") or self.copied or self.done("archive"):
            return
        trial_sign_ins(self.state.get("trial_sign_ins") or [], self.state.get("sign_ins_made") or [])
        held = self.state.get("sign_in_held") is True
        if not held and self.state.get("sign_ins_checked") is not True or os.path.lexists(self.run_dir / HELD_FILE):
            return
        before = places_from(self.state.get("sign_in_places"))
        places, missing = watch(self.spec)
        if missing:
            return   # it was there when this process began: an agent of another attempt may have it
        self.state.pop("sign_in_held", None)
        self._note_sign_ins(places)
        own, gone = self.state.get("trial_sign_ins") or [], list(self.state.get("sign_ins_gone") or [])   # see _sign_in_copies
        gone += [place.path for place in before if not place.number and not os.path.lexists(place.path) and place.path not in own]
        if gone:
            self.state["sign_ins_gone"] = list(dict.fromkeys(gone))

    def _sign_ins_checked(self):
        """Write down at the end of a process that all is as it was."""
        if not util.worker_may_run(self.state):
            try:
                self._refuse_when_held()
                self._look_for_copies()
            except SignInHeldError as exc:
                if self._keeping:   # no archive says it: the run counts as failed until the sign-in is back
                    self.state["workspace_kept"], self.state["archive_tried"] = True, self.state.get("archive_tried") is True
                    self._mark_anyway("archive", "error", error=str(exc))

    def _look_for_copies(self):
        """Called when all is as it was, before ajx's own copy goes. Only now is it known what a copy in the workspace holds:
        a later ajx can archive that workspace long after a new sign-in."""
        if "sign_in_places" not in self.state or self.state.get("sign_ins_checked") is True or not self.state.get("paths") or self.done("archive"):
            return
        self._found = self._sign_in_copies(content(os.path.join(self._live_root("config_dir"), "auth.json")))
        if not util.worker_may_run(self.state):
            self.state["sign_ins_checked"] = True   # before the copy goes: a later ajx must not miss it
        with suppress(OSError):   # the copy goes also when the disk is full
            self.save()

    def _refuse_when_held(self):
        """Raises SignInHeldError when nothing of this attempt may go."""
        if not self.state.get("paths") or self.copied or self.done("archive"):
            return
        note = self.run_dir / HELD_FILE
        if self.state.get("sign_in_held") is True or os.path.lexists(note):   # until _take_up_sign_ins finds that the person deleted it
            text, refusal = "", f"your Codex sign-in was moved or changed: see {note}"
            with suppress(OSError):
                text = note.read_text(encoding="utf-8", errors="replace").strip()
            text = text or refusal
            util.tell_sign_in(text if str(note) in text else f"{text} The file to delete is now {note}.")
            raise SignInHeldError(refusal)
        why = self._sign_in_away()
        if why:
            self._hold(why)

    def _hold(self, why):
        """Tell the person, here and in the note. Raises SignInHeldError."""
        note = self.run_dir / HELD_FILE
        folders = [self._live_root(key) for key in ("workspace", "config_dir", "home_dir", "cache_dir")]
        folders += [str(self.state.get("host_dir") or ""), *held_calls(self.run_dir)]
        text = (f"Your Codex sign-in was moved or changed while the agent of {self.run_id} ran: {why}. ajx does not know where it is now, so it took "
                f"nothing of this attempt into the reports and deleted nothing. Look for it in {', '.join(f for f in folders if f and os.path.exists(f))}. "
                "Put it back, with all that was moved with it, such as the rest of your .codex folder. If you sign in again instead, "
                "still take every old sign-in and every file of yours out of these folders: what stays there goes into the reports or is deleted. "
                f"Then delete {note}: the next `ajx run` goes on with this attempt.")
        if util.in_repository(folders[0]):
            text += f" {folders[0]} lies in a git repository: do not commit it before."
        if self.spec["teardown"]:
            text += " The trial's own teardown commands run all the same, and can delete files in the workspace."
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
        raise SignInHeldError(f"your Codex sign-in was moved or changed: see {note}")

    def _live_root(self, key):
        path, owned = (self.state.get("paths") or {}).get(key) or "", self.state.get("owned_paths")
        return path if (owned is None or path in owned) and not (key == "workspace" and first_place.their_folder(self.state)) else ""

    def _sign_in_away(self):
        if self._sign_ins is not None:
            mark, copied = self.state.get("sign_in_copy_mark"), os.path.join(self._live_root("config_dir"), "auth.json")
            folders = [*map(self._live_root, ("workspace", "config_dir", "home_dir", "cache_dir")), self.state.get("host_dir")]
            return away(self._sign_ins) or last_copy_in(self._sign_ins, folders, copied if mark and mark == file_mark(copied) else "")
        copied = os.path.join(self._live_root("config_dir"), "auth.json")
        recorded, copy_of = self.state.get("sign_in_places"), str(self.state.get("sign_in_copy_of") or "")
        if self.state.get("sign_ins_checked") is True:   # the last process removed the copy, if it had to
            copy_of = ""
        if "sign_in_places" not in self.state:   # an attempt of an older ajx: only a missing file tells something
            if not hasattr(self.auth, "sign_in_source") or not os.path.lexists(copied):
                return ""
            recorded = [{"path": str(self.auth.sign_in_source())}]
        places, mark, ours = places_from(recorded), self.state.get("sign_in_copy_mark"), ""
        if mark and mark == file_mark(copied) and renewed_since(copy_of, copied):
            copy_of, ours = "", copied
        why = away(places, copy_of, copied)
        if why or self.state.get("sign_ins_checked") is True or "sign_in_places" not in self.state \
                or self._apart(places) or not has_file(places):
            return why
        folders = [*map(self._live_root, ("config_dir", "home_dir", "cache_dir")), self.state.get("host_dir")]   # these would be deleted
        return other_sign_in(filter(None, folders), places, copied=False, ours=ours)

    def _apart(self, places):
        """The worker is in a container that has no folder of this machine in which one of places lies."""
        if self._in_container():
            words = [mount.get("source") or "" for mount in self.environment_profile.get("mounts") or []]
        elif self.runner.name == "docker":
            words = [*(self.runner.conf.get("mounts") or []), *(self.runner.conf.get("args") or [])]
        else:
            return False
        return not mounts_reach(words, os.path.dirname(str(self.spec.get("path") or "")), places)

    def _sign_in_copies(self, copied):
        """(copies, alike, unread), as paths below the workspace. copies: of the sign-in that is in its place and of what
        ajx's own copy held (copied). _leave_out takes them out. When a sign-in that was there is gone, such a copy can be the
        last one. alike: can be a sign-in, so the workspace stays where it is. unread: the same, when an agent could reach a
        sign-in."""
        places = self._sign_ins if self._sign_ins is not None else places_from(self.state.get("sign_in_places"))
        workspace = self._live_root("workspace")
        if not workspace or self.copied:
            return [], [], []
        copies, alike, unread = copies_in(workspace, places, copied, fixture=self.spec["task"]["fixture_dir"] or "")
        if self._sign_ins is None:   # after a kill: a file that the agent moved can hold the same as ajx's own copy
            in_place = _in_place_now(places)
            alike += [path for path in copies if _sum(content(path)) not in in_place]
            copies = [path for path in copies if path not in alike]
        told = set()
        for one in self.state.get("sign_in_copies") or []:   # found by an earlier look: what they hold may be known no more
            path = os.path.join(workspace, str(one.get("path") or "")) if isinstance(one, dict) else ""
            if path and file_mark(path) and file_mark(path) == one.get("mark"):
                told.add(path)
                if path not in copies:
                    copies.append(path)
        gone = self.state.get("sign_ins_gone") or []
        for path in gone if copies else ():
            if not os.path.lexists(path):
                self._hold(f"{path} is gone, and a copy of a sign-in is in the workspace")
        copy_of, noted = str(self.state.get("sign_in_copy_of") or ""), "sign_in_places" in self.state
        if copies and copied and copy_of and other_content(copy_of, copied):
            self._hold(f"{copy_of} does not hold any more what it held, and a copy of that is in the workspace")
        # An older ajx did not note the places.
        if not copy_of and (noted or not hasattr(self.auth, "sign_in_source")) \
                and (noted and not gone and not has_file(places) or self._apart(places)):
            alike, unread = [], []
        found = tuple([os.path.relpath(path, workspace) for path in paths] for paths in
                      (copies, [path for path in alike if path not in copies], [path for path in unread if path not in copies]))
        if set(copies) - told:
            self.log(f"[{self.run_id}] copies of your Codex sign-in in the workspace, which stay out of the reports: {leftout.listing(found[0])}")
        self.state.pop("sign_in_copies", None)
        marks = [{"path": name, "mark": file_mark(path)} for name, path in zip(found[0], copies)
                 if os.fsencode(name).decode("utf-8", "replace") == name]   # state.json holds no broken text
        if marks:
            self.state["sign_in_copies"] = marks
        return found
