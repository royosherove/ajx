"""The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them: `git clean
-fdx` does, when the trial lies in the project. So while ajx runs attempts, each file of the finished ones has a second name in
the store of the kept copies (kept.py), below `reports`, and at the end what is gone comes back. Then these names go: a person who
deletes a report means all of it. A second name has the same bytes, so it helps against a deletion only.

The Go CLI does the same (internal/spec/kept_reports.go), and each goes on with what the other left."""

import base64
import errno
import os
import stat
import time
from contextlib import suppress

from . import inputfiles, kept
from .util import file_id, read_json, write_json

ROOM = 100 << 20   # on another disk each file is copied: that is to cost less than a second
# These stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
OUT_FILES = (".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json")


def place(out):
    """Where the second names lie."""
    return f"{kept.store(out).dir}/reports"


def left(out):
    """The attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back."""
    runs, there = f"{place(out)}/runs", f"{os.path.realpath(out)}/runs"
    with suppress(OSError):
        if kept.home():
            return [name for name in sorted(os.listdir(runs), key=os.fsencode)
                    if os.path.lexists(f"{runs}/{name}/state.json") and not os.path.lexists(f"{there}/{name}/state.json")]
    return []


def drop(out):
    """The reports are all there, so what an ajx that was killed still has of them goes. The caller holds the lock of out."""
    if kept.home() and not left(out) and os.path.isdir(place(out)):
        kept._drop(place(out))
        with suppress(OSError):
            kept._drop_empty(kept.store(out).dir)


class Reports:
    """Those of one output folder, for one ajx run. back: what an ajx that was killed still had, which comes back first."""

    def __init__(self, out, say):
        self.kept, self.say, self.room, self.ids, self.back = kept.store(out), say, ROOM, left(out), []
        if self.ids:
            self.ids += OUT_FILES
            self.back, _ = self.end()

    def begin(self, but):
        """Keeps what is there before the first command. but: the attempts that are not finished; keep comes after them."""
        began, runs = time.monotonic(), f"{self.kept.out}/runs"
        for name in sorted(os.listdir(runs), key=os.fsencode) if os.path.isdir(runs) else ():
            if name not in but and os.path.lexists(f"{runs}/{name}/state.json"):
                # shortcut: five seconds for those of earlier runs, some 100,000 files; what comes after has no copy, and its loss is told
                self.keep(name, time.monotonic() - began < 5)
        for name in OUT_FILES:
            self.keep(name)

    def keep(self, name, copies=True):
        """For an attempt that this run is done with."""
        with self.kept.lock:
            self.ids = sorted({*self.ids, name}, key=os.fsencode)
            if not copies or not kept.home():
                return
            at = f"{place(self.kept.out)}/{_at(name)}"
            try:
                self.kept._begin(self.say)
                if os.path.lexists(at):
                    kept._drop(at)
                self._second(f"{self.kept.out}/{_at(name)}", at)
            except (OSError, ValueError):
                with suppress(OSError):
                    kept._drop(at)

    def end(self):
        """Brings back the reports that are gone: (these attempts, those that have none and of which ajx has no copy). What has
        one and cannot come back now, as on a full disk, stays in the store: left names it."""
        back, lost, stays = [], [], False
        with self.kept.lock:
            for name in self.ids:
                mark = "" if name in OUT_FILES else "/state.json"
                there, copy = f"{self.kept.out}/{_at(name)}", f"{place(self.kept.out)}/{_at(name)}"
                if os.path.lexists(there + mark):
                    continue
                has = bool(kept.home()) and os.path.lexists(copy + mark)
                try:
                    if came := has and os.path.realpath(there) == there:   # else a link in the place of the folder leads elsewhere
                        self._second(copy, there)
                        if mark:
                            _made_here(there)
                except OSError:
                    came = False
                if mark:
                    back += [name] if came else []
                    lost += [name] if not has else []
                    stays = stays or has and not came
            if kept.home() and not stays:
                if os.path.isdir(place(self.kept.out)):
                    kept._drop(place(self.kept.out))
                if not self.kept.begun:   # else finish does it
                    with suppress(OSError):
                        kept._drop_empty(self.kept.dir)
        return back, lost

    def _second(self, source, to):
        """Gives each file in source a second name in to, where nothing has that name. The state is the last: with it all is there."""
        os.makedirs(os.path.dirname(to), 0o700, exist_ok=True)
        info = os.lstat(source)
        if not stat.S_ISDIR(info.st_mode):
            return self._give(source, to, info)
        made = not os.path.lexists(to)
        self._fill(source, to, info)
        if os.path.lexists(f"{source}/state.json"):
            self._give(f"{source}/state.json", f"{to}/state.json", os.lstat(f"{source}/state.json"))
        if made:
            os.chmod(to, stat.S_IMODE(info.st_mode))

    def _fill(self, source, to, info, top=True):
        made = not os.path.lexists(to)
        if made:
            os.mkdir(to, 0o700)
        elif not stat.S_ISDIR(os.lstat(to).st_mode):
            raise NotADirectoryError(errno.ENOTDIR, os.strerror(errno.ENOTDIR), to)   # or a link that leads elsewhere
        for name in sorted(os.listdir(source), key=os.fsencode):
            path, at = f"{source}/{name}", f"{to}/{name}"
            below = os.lstat(path)
            if stat.S_ISDIR(below.st_mode):
                self._fill(path, at, below, False)
            elif not top or name != "state.json":
                self._give(path, at, below)
        if made and not top:   # now that it is filled
            os.chmod(to, stat.S_IMODE(info.st_mode))

    def _give(self, path, at, info):
        if os.path.lexists(at):
            return
        if stat.S_ISLNK(info.st_mode):
            os.symlink(os.readlink(path), at)
        elif stat.S_ISREG(info.st_mode):
            try:
                os.link(path, at)
            except OSError:
                self.room -= info.st_size
                if self.room < 0:
                    raise OSError(errno.ENOSPC, os.strerror(errno.ENOSPC), at) from None
                kept._bring(path, at)


def _made_here(folder):
    """The state says which folder the attempt was made in, by its inode; not of a copy of one that was made elsewhere."""
    with suppress(ValueError, AttributeError, TypeError, RecursionError):
        state = read_json(f"{folder}/state.json")
        if state["place"]["run_dir"] == folder:
            state["place"]["dev"], state["place"]["ino"] = file_id(folder)
            write_json(f"{folder}/state.json", state)


def _at(name):
    return name if name in OUT_FILES else f"runs/{name}"


def way_back(path):
    """What a person is told of a file or folder that is gone, when a command of a trial took it: where ajx has it. "" for nothing."""
    path = os.path.realpath(path)
    folders, places, reports = {}, [], []
    for store, out in kept._outputs():
        if (gone := left(out)) and out.startswith(f"{os.path.dirname(path)}/"):
            reports.append(f"The reports of {inputfiles.listing(gone)} are gone from `{out}` too. ajx still has them: once the trial is back, the next `ajx run` of it puts them back.")
        for name in sorted(os.listdir(f"{store}/runs"), key=os.fsencode) if os.path.isdir(f"{store}/runs") else ():
            if kept._NAME.fullmatch(name):
                with suppress(OSError, ValueError, TypeError, IndexError):
                    if any(f"{one}/".startswith(f"{path}/") for one in kept._read(f"{store}/runs/{name}")[0]):
                        folders[f"{store}/runs/{name}"] = str(kept._head_of(f"{store}/runs/{name}")[1])
        for name in kept._alls(store):   # an ajx was killed before it looked again
            with suppress(OSError, ValueError, TypeError, IndexError):
                project = os.fsdecode(base64.b64decode(kept.read_records(f"{store}/{name}/marks")[0][1]))
                if path.startswith(f"{project}/") and os.path.lexists(f"{store}/{name}/f{path[len(project):]}"):
                    places.append(f"`{store}/{name}/f`")
    said = kept.not_back(sorted(folders, key=folders.get, reverse=True)).lines
    if not said and places:
        said = [f"ajx was stopped before it looked again. Your files as they were before lie in {', '.join(places)}."]
    said = said + reports
    return ". " + " ".join(said).removesuffix(".") if said else ""
