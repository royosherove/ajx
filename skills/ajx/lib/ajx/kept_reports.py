"""The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them: `git clean
-fdx` does, when the trial lies in the project. So while ajx runs attempts, each file of the finished ones has a second name in
the store of the kept copies (kept.py), below `reports`, and at the end what is gone comes back. Then these names go: a person who
deletes a report means all of it. A second name has the same bytes, so it helps against a deletion only.

The Go CLI does the same (internal/spec/kept_reports.go), and each goes on with what the other left."""

import base64
import errno
import os
import re
import stat
import time
from contextlib import suppress

from . import inputfiles, kept
from .util import file_id, read_json, write_json

ROOM = 100 << 20   # on another disk each file is copied: that is to cost less than a second
# In these folders of an attempt a killed ajx can have left a copy of the person's sign-in. ajx takes it away, so it never gets a
# second name and never comes back.
HOLDS_SIGN_INS = re.compile(r"[a-z]+\.reporter|host-environment")
# These stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
OUT_FILES = (".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json")
# What ajx itself writes of an attempt. In the folder of one that is not finished a sign-in can lie (auth.json, a home, host-environment),
# so only these files have a second name. ajx never takes one of them away, so they are missed at any time.
OWN_FILES = tuple("""environment.json preflight.json setup.json setup-left.json execute.process.json verify.json teardown.json
    telemetry.execute.json telemetry.narrate.json events.jsonl final-message.txt digest.md digest.narrator.md narrate.prompt.md extract.prompt.md
    journey.md pretty-journey.html asks.json asks.md measurements.json measure.manifest.json measure.events.jsonl run.json report.html
    execute.raw.jsonl execute.stderr.txt reconstruct.raw.jsonl reconstruct.stderr.txt narrate.raw.jsonl narrate.stderr.txt extract.raw.jsonl extract.stderr.txt
    state.json""".split())


def place(out):
    """Where the second names lie."""
    return f"{kept.store(out).dir}/reports"


def left(out):
    """The attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back."""
    runs, there = f"{place(out)}/runs", f"{os.path.realpath(out)}/runs"
    with suppress(OSError):
        if kept.home():
            return [name for name in sorted(os.listdir(runs), key=os.fsencode) if _miss(f"{runs}/{name}", f"{there}/{name}")]
    return []


def _same_state(copy, there):
    try:
        with open(f"{copy}/state.json", "rb") as one, open(f"{there}/state.json", "rb") as other:
            return one.read() == other.read()
    except OSError:
        return False


def _archived(folder):
    """The attempt is finished."""
    with suppress(OSError, ValueError, AttributeError, TypeError, KeyError, RecursionError):
        return read_json(f"{folder}/state.json", {})["stages"]["archive"]["status"] == "done"
    return False


def _miss(copy, there):
    """A file of the copy is not there. Of an attempt that was worked on since, as its state says, ajx took some away itself."""
    if not os.path.lexists(f"{copy}/state.json") or _archived(copy) and os.path.lexists(f"{there}/state.json") and not _same_state(copy, there):
        return False
    return not os.path.lexists(there) or any(not os.path.lexists(f"{there}{at[len(copy):]}/{name}") for at, folders, names in os.walk(copy) for name in folders + names)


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
        self.ended = False   # the run has seen to it
        self.came = set()    # the attempts of which something came back before the end
        if self.ids:
            self.ids += OUT_FILES
            self.back, _ = self.end()
        for name in self.back:
            path = f"{self.kept.out}/runs/{name}/state.json"
            with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
                state = read_json(path)
                if state["stages"]["execute"]["status"] in ("running", "interrupted"):
                    state["came_back"] = True   # no worker starts for it; what tells it is project_files.gone_reports
                    write_json(path, state)

    def begin(self):
        """Keeps what is there before the first command."""
        began, runs = time.monotonic(), f"{self.kept.out}/runs"
        for name in sorted(os.listdir(runs), key=os.fsencode) if os.path.isdir(runs) else ():
            if not os.path.lexists(f"{runs}/{name}/state.json"):
                continue
            if not _archived(f"{runs}/{name}"):
                self.keep_output(name)
            else:
                # shortcut: five seconds for those of earlier runs, some 100,000 files; what comes after has no copy, and its loss is told
                self.keep(name, time.monotonic() - began < 5)
        for name in OUT_FILES:
            self.keep(name)

    def keep_output(self, name, begins=False):
        """For an attempt that is not finished: what is gone of its OWN_FILES comes back, and all have a second name then.
        begins: the raw output grows from now on, so a copy of it is no use."""
        with self.kept.lock, suppress(OSError, ValueError):
            self.ids = sorted({*self.ids, name}, key=os.fsencode)
            folder, copies = f"{self.kept.out}/runs/{name}", f"{self.kept.dir}/reports/runs/{name}"
            if not kept.home() or os.path.realpath(folder) != folder:
                return
            self.kept._begin(self.say)
            os.makedirs(copies, 0o700, exist_ok=True)
            for file in OWN_FILES:
                path, at = f"{folder}/{file}", f"{copies}/{file}"
                there, copy = _info(path), _info(at)
                if not there and copy and file != "state.json":
                    os.makedirs(folder, exist_ok=True)
                    if _gives(at, path):
                        self.came.add(name)
                elif there and stat.S_ISREG(there.st_mode) and (not copy or (there.st_dev, there.st_ino) != (copy.st_dev, copy.st_ino) and (there.st_size, there.st_mtime_ns) != (copy.st_size, copy.st_mtime_ns)):
                    if copy:
                        os.unlink(at)
                    copies_too = self.room >= there.st_size and not (begins and file.startswith("execute."))
                    if _gives(path, at, copies_too) == "copied":
                        self.room -= there.st_size

    def keep_state(self, name):
        """Renews the second name of state.json, when there is one: what comes back after a kill has to know of each command that began."""
        store = f"{self.kept.dir}/reports"
        path, at, new = f"{self.kept.out}/runs/{name}/state.json", f"{store}/runs/{name}/state.json", f"{store}/state-{name}"
        with self.kept.lock, suppress(OSError):
            if kept.home() and os.path.lexists(at) and os.path.realpath(path) == path:
                with suppress(FileNotFoundError):
                    os.unlink(new)
                if _gives(path, new):
                    os.replace(new, at)

    def still_has(self, name, file):
        """ajx has a second name of this file of an attempt."""
        return bool(kept.home()) and os.path.lexists(f"{self.kept.dir}/reports/runs/{name}/{file}")

    def keep(self, name, copies=True):
        """For an attempt that this run is done with."""
        with self.kept.lock:
            self.ids = sorted({*self.ids, name}, key=os.fsencode)
            if not copies or not kept.home():
                return
            at = f"{self.kept.dir}/reports/{_at(name)}"
            try:
                self.kept._begin(self.say)
                source = f"{self.kept.out}/{_at(name)}"
                if os.path.lexists(f"{at}/state.json") and _archived(at) and (not os.path.lexists(f"{source}/state.json") or _same_state(at, source)):
                    return   # nothing was done for it, so the first copy is the good one: some of the reports can be gone already
                if os.path.lexists(at):
                    kept._drop(at)
                self._second(source, at)
            except (OSError, ValueError):
                with suppress(OSError):
                    kept._drop(at)

    def end(self):
        """Brings back what is gone of the reports: (these attempts, {an attempt that has none now: where ajx still has them, as
        after a full disk or when something stands in their place; "": no copy})."""
        back, gone, stays = [], {}, False
        with self.kept.lock:
            self.room = ROOM
            for name in self.ids:
                mark = "" if name in OUT_FILES else "/state.json"
                there, copy = f"{self.kept.out}/{_at(name)}", f"{self.kept.dir}/reports/{_at(name)}"
                missed, has, made = not os.path.lexists(there + mark), bool(kept.home()) and os.path.lexists(copy + mark), 0
                if has and (not mark or _miss(copy, there)) and os.path.realpath(there) == there:   # else a link that came in the place of the folder leads elsewhere
                    with suppress(OSError):
                        made = self._second(copy, there)
                if made and mark:
                    back.append(name)
                    if missed:
                        _made_here(there)
                elif mark and has and _miss(copy, there):
                    gone[name], stays = copy, True
                elif mark and missed:
                    gone[name] = ""
            if kept.home() and not stays:
                if os.path.isdir(f"{self.kept.dir}/reports"):
                    kept._drop(f"{self.kept.dir}/reports")
                if not self.kept.begun:   # else finish does it
                    with suppress(OSError):
                        kept._drop_empty(self.kept.dir)
        return sorted({*back, *self.came}, key=os.fsencode), gone

    def _second(self, source, to):
        """Gives each file in source a second name in to, where nothing has that name. The state is the last: with it all is
        there. It gives how many. When it cannot give all, it takes its own away again."""
        made = []
        os.makedirs(os.path.dirname(to), 0o700, exist_ok=True)
        try:
            self._give(source, to, made, f"{source}/state.json")
            if os.path.lexists(f"{source}/state.json"):
                self._give(f"{source}/state.json", f"{to}/state.json", made)
            for at, info in reversed(made):   # now that they are filled
                if stat.S_ISDIR(info.st_mode):
                    os.chmod(at, stat.S_IMODE(info.st_mode))
        except BaseException:
            for at, info in reversed(made):
                with suppress(OSError):
                    os.rmdir(at) if stat.S_ISDIR(info.st_mode) else os.unlink(at)
            raise
        return len(made)

    def _give(self, path, at, made, but=""):
        info, there = os.lstat(path), os.path.lexists(at)
        if stat.S_ISDIR(info.st_mode):
            if not there:
                made.append((at, info))
                os.mkdir(at, 0o700)
            elif not stat.S_ISDIR(os.lstat(at).st_mode):
                raise NotADirectoryError(errno.ENOTDIR, os.strerror(errno.ENOTDIR), at)   # or a link that leads elsewhere
            for name in sorted(os.listdir(path), key=os.fsencode):
                if f"{path}/{name}" != but and not (but and HOLDS_SIGN_INS.fullmatch(name)):
                    self._give(f"{path}/{name}", f"{at}/{name}", made)
        elif there or not (stat.S_ISLNK(info.st_mode) or stat.S_ISREG(info.st_mode)):
            return
        elif stat.S_ISLNK(info.st_mode):
            made.append((at, info))
            os.symlink(os.readlink(path), at)
        else:
            made.append((at, info))
            try:
                os.link(path, at)
            except OSError:
                self.room -= info.st_size
                if self.room < 0:
                    raise OSError(errno.ENOSPC, os.strerror(errno.ENOSPC), at) from None
                kept._bring(path, at)


def _gives(path, at, copies=True):
    """A second name for path, or a copy on another disk."""
    with suppress(OSError):
        os.link(path, at)
        return "linked"
    if copies:
        try:
            kept._bring(path, at)
            return "copied"
        except FileExistsError:
            pass
        except OSError:
            with suppress(OSError):
                os.unlink(at)   # half of it is worse than none
    return ""


def _info(path):
    try:
        return os.lstat(path)
    except OSError:
        return None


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
