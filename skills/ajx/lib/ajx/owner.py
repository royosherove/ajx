"""What ajx keeps outside a project belongs to the very folder that holds the trial file, never to the path: folders get other names, and another one
comes to that path. Here is the one record of a folder, the one question whose it is, and the one way to the store of an output folder (kept.store).
The Go CLI does the same (internal/spec/owner.go)."""

import base64
import contextlib
import functools
import glob
import json
import os
import sys
import threading
import time
from pathlib import Path

from . import kept
from .util import read_json, write_json

OWNER = "owner.json"   # in a store: for which trial's folder and which output folder it is, in the words of reports/place.json, which an older ajx writes too
PLACE = "place.json"
HERE = "here"   # the word of a person: the folder whose path this file holds is the one that the store is of


def _born(path):
    """When the folder was made, in ns: no copy, move or change gives it another time. 0 when the disk does not tell, or is an overlay: there the first write into
    a folder of an image gives it a new one."""
    with contextlib.suppress(OSError, AttributeError, ValueError):
        info = os.stat(path)
        if hasattr(info, "st_birthtime"):
            return int(info.st_birthtime * 1e9)
        import ctypes
        found = ctypes.create_string_buffer(256)   # struct statx
        if not _overlay(info.st_dev) and kept._libc().statx(-100, os.fsencode(path), 0, 0x800, found) == 0 and int.from_bytes(found[0:4], sys.byteorder) & 0x800:
            return int.from_bytes(found[80:88], sys.byteorder) * 10**9 + int.from_bytes(found[88:92], sys.byteorder)
    return 0


@functools.cache
def _overlay(dev):
    with contextlib.suppress(OSError), open("/proc/self/mountinfo", "rb") as mounts:
        return any(line.split()[2] == b"%d:%d" % (os.major(dev), os.minor(dev)) and b" - overlay " in line for line in mounts)
    return False


def folder(path):
    """The record of the folder at path: a rename keeps its number and its time of birth, and no copy has them."""
    dev, ino = kept.number_of(path)
    return {"path": os.path.realpath(path), "dev": dev, "ino": ino} | ({"born": str(born)} if (born := _born(path)) else {})


def same_folder(then, path, *written):
    """The folder at path is the very one of this record, whatever path it had then. written: the files that ajx wrote with a record without a birth (an older
    one): a number is given again after a delete, so the folder has to be older than these. Where the disk tells no birth, something in it has to be."""
    return _same(then, folder(path), *written)


def _ns(text):
    return int(text) if isinstance(text, str) and text.isdecimal() else 0


def _same(then, now, *written):
    then = then if isinstance(then, dict) else {}
    at, disk = str(then.get("path") or then.get("run_dir") or ""), then.get("dev") == now["dev"]
    if not now["ino"] or now["ino"] != then.get("ino"):
        return False
    was, born = _ns(then.get("born")), _ns(now.get("born"))
    if was and born:
        # A snapshot of a disk has the numbers and births of the first one. Else a disk can get another number with a restart. `touch -t` moves a birth back on a Mac.
        return (disk or at == now["path"] or any((first := folder(at)).get(key) != then.get(key) for key in ("ino", "born"))) and (abs(born - was) < 10**6 or sys.platform == "darwin" and disk and born < was)
    if not disk and at != now["path"]:
        return False
    if not written:
        return True
    last = max((os.stat(path).st_mtime_ns for path in written if os.path.exists(path)), default=0)
    past = last <= time.time_ns()   # else the clock went back since
    return born < last and past if born else at == now["path"] or past and kept.holds_older(now["path"], *written)


def _older(record, written):
    with contextlib.suppress(OSError):
        return 0 < _ns(record.get("born")) < os.stat(written).st_mtime_ns <= time.time_ns()   # else the clock went back
    return False


def surely_another(then, path, written):
    """The folder is not the one of this record, and it was there when ajx wrote that. Else nobody can tell: a clone looks the same as a folder that git made anew since."""
    return kept.is_another(then, path, written) and _older(folder(path), written)


_lock, _trials, _found = threading.RLock(), {}, {}   # the folders of the trials that this process works for, by their paths; what store_of found, for a moment


def note(spec):
    """Notes the folder of a loaded trial and its output folder. While this process holds an output folder the first record stays: the folder can be renamed now, and
    another one come to its path."""
    from . import runner   # it imports this module
    at, trial = os.path.dirname(str(spec["path"])), spec["trial"]
    with _lock:
        now = _trials.get(at)
        outs = now["outs"] if now else set()
        if not now or not runner._LOCK_FDS:
            now = folder(at)
        _trials[at] = now | {"outs": outs | {os.path.realpath(trial["output_dir"])}, "id": trial.get("id"), "product": trial.get("product")}
        _found.clear()


class Stored:
    """A store of ajx's, the output folder that it is for, and its record of the trial's folder: {} in one of an older ajx that noted none."""

    def __init__(self, dir, of):
        self.dir, self.of, self.owner, self.written, self.plain = dir, of, {}, "", os.path.basename(dir) == kept._id(of)   # plain: as an older ajx finds it
        for file in (f"{dir}/reports/{PLACE}", f"{dir}/{OWNER}"):   # the first one is newer, when an older ajx wrote it
            with contextlib.suppress(OSError, ValueError, RecursionError):
                record = read_json(file, {})
                if not self.owner and isinstance(record, dict) and isinstance(record.get("trial"), dict) and record["trial"].get("ino"):
                    self.owner, self.written = record, file
        self.trial, self.here = self.owner.get("trial") or {}, ""
        with contextlib.suppress(OSError):
            self.here = os.fsdecode(Path(f"{dir}/{HERE}").read_bytes()).rstrip("\r\n")

    def mine(self, out):
        """It is of the folder of the trial that this output folder (its kept.store) is of. A page works for more trials than one."""
        return bool(out.owner) and _same(self.trial, out.owner, self.written)

    def at(self):
        """Where the output folder of the store lies now: it moved along with the folder of a trial that this process works for."""
        with _lock:
            now = next((now for now in _trials.values() if _same(self.trial, now, self.written)), None)
        return kept.moved(str(self.trial.get("path") or ""), now["path"], self.of) if now else self.of

    def anothers(self, out):
        """Surely of another folder than that of this output folder's trial (surely_another)."""
        return bool(out.owner) and not self.mine(out) and _older(out.owner, self.written)

    def fits(self, out, now):
        """How surely the store is the one of this output folder, for the trial's folder now: 0 not at all. The very output folder, or the same way to it from the
        trial's folder, or the same path outside of both."""
        if not self.owner:
            return int(self.plain and self.of == out)
        if self.here != now["path"] and not _same(self.trial, now, self.written):
            return 0
        if self.owner.get("ino") and same_folder({**self.owner, "path": self.of}, out, self.written):
            return 4
        if os.path.normpath(os.path.join(now["path"], os.path.relpath(self.of, str(self.trial.get("path") or "/")))) == out:
            return 3
        return 2 if self.of == out and out in now["outs"] else 0


def stores():
    """All of them."""
    place, found = kept.home(), []
    for dir in sorted(glob.glob(f"{glob.escape(place)}/*")) if place else ():
        with contextlib.suppress(OSError, ValueError, TypeError, IndexError, KeyError):   # none of ajx's
            one = Stored(dir, os.fsdecode(base64.b64decode(json.loads(Path(f"{dir}/of").read_text())[1])))
            if one.plain or os.path.lexists(f"{dir}/{OWNER}"):
                found.append(one)
    return found


def _named(out, owner):
    return f"{kept.home()}/{kept._id(f'{out}' + chr(0) + (owner or {}).get('ino', '') + chr(0) + (owner or {}).get('born', ''))}"


def store_of(out):
    """(The folder of the store of an output folder for the trial that this process works for, whatever paths both have now; the record of the trial's folder). One of
    another folder that had this path before is never given: who has none gets a new one, under a name that no older ajx would look for."""
    with _lock:
        if (one := _found.get((kept.home(), out))) and time.monotonic() < one[2]:
            return one[:2]
        best, most, owner, known, all = None, 0, None, False, stores()
        for now in _trials.values():
            if out in now["outs"]:
                owner, known = now, True
        for now in [now for now in _trials.values() if not known or out in now["outs"]]:   # a page works for more trials than one
            for one in all:
                if fits := 2 * one.fits(out, now):
                    fits += bool(glob.glob(f"{glob.escape(one.dir)}/reports/runs/*"))   # of two of one folder the one with something in question
                    if fits > most:
                        best, most, owner = one, fits, now
        for one in all if not known and not most else ():   # nobody named a trial: the store says where its own one lies
            best = best or (one if one.fits(out, folder(str(one.trial.get("path") or "")) | {"outs": {out}}) else None)
        dir = best.dir if best else f"{kept.home()}/{kept._id(out)}"
        if not best and (owner or os.path.lexists(dir)):
            dir = _named(out, owner)
        _found[kept.home(), out] = dir, owner, time.monotonic() + 0.2
        return dir, owner


def forget_found():
    with _lock:
        _found.clear()


def record_of(store):
    """What the two records of a store say; None when this process works for no trial there."""
    here = folder(store.out)
    return store.owner and here | {"run_dir": here["path"], "trial": {key: value for key, value in store.owner.items() if key != "outs"}}


def note_owner(out, **more):
    """Writes that beside the copies of the reports, with more about the trial."""
    store = kept.store(out)
    if (record := record_of(store)) and os.path.isdir(f"{store.dir}/reports"):   # not in the plan: `cp` over that one writes into its copy too
        write_json(f"{store.dir}/reports/{PLACE}", record | {"trial": record["trial"] | more})


def follow(store, busy):
    """Has the store on record as it is found now: after a rename under its new path, and with the word of a person (HERE) by the number of that folder. The caller
    holds the lock of the output folder, or nobody does. One with a plain name gets one of its own: an older ajx could write into it for another folder. busy: an
    ajx works at that path. Returns what went wrong."""
    record = record_of(store)
    for one in stores() if record else ():
        if one.dir != store.dir or not one.owner or one.of == store.out and one.trial.get("path") == record["trial"]["path"] and not os.path.lexists(f"{one.dir}/{HERE}") or one.plain and one.of != store.out and busy(one.of):
            continue
        record["trial"]["changed"] = one.trial.get("changed")
        try:
            dir = _named(store.out, store.owner) if one.plain else one.dir
            if one.plain:
                os.rename(one.dir, dir)
            for file, data in ((f"reports/{PLACE}", record), (OWNER, record), ("of", [1, kept._b64(store.out)])):
                if os.path.isdir(os.path.dirname(f"{dir}/{file}")):
                    write_json(f"{dir}/{file}", data)
            Path(f"{dir}/{HERE}").unlink(missing_ok=True)
        except OSError as exc:
            return exc.strerror or str(exc)
        finally:
            forget_found()
    return ""


def strangers(out):
    """The stores for this very path of which nobody can tell whether they are of the folder that stands there now: a clone looks the same as a folder that git made
    anew. Surely another one is the folder of another trial, and one that was there when ajx wrote that. One that stands where it was has the same output folder:
    `beside` is its trial file."""
    mine, out = kept.store(out), os.path.realpath(out)
    for one in stores():
        plan, at = {}, str(one.trial.get("path") or "")
        with contextlib.suppress(OSError, ValueError, RecursionError):
            plan = read_json(f"{one.dir}/reports/matrix-plan.json", {})
        one.beside = str(plan.get("trial_file") or "") if same_folder(one.trial, at, one.written) and os.path.isfile(str(plan.get("trial_file") or "")) else ""
        if one.of == out and one.dir != mine.dir and not one.mine(mine) and (one.beside or not one.anothers(mine)) and not (mine.owner and (plan.get("trial_id"), plan.get("product")) != (mine.owner["id"], mine.owner["product"])):
            yield one


def trial_of_plan(out, place=""):
    """The trial file of the attempts in out: where it lies from there, for both can have been renamed, and another folder stand at the path of then. place: where
    that plan lies, when in ajx's own copies of out."""
    with contextlib.suppress(OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
        plan = read_json(Path(place or out) / "matrix-plan.json", {})
        there = os.path.normpath(os.path.join(os.path.realpath(out), os.path.relpath(plan["trial_file"], plan["output_dir"])))
        return there if os.path.isfile(there) else plan["trial_file"]
    return ""
