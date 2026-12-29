"""The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them: `git clean
-fdx` does, when the trial lies in the project. So while ajx runs attempts, each file of the finished ones has a second name in
the store of the kept copies (kept.py), below `reports`, and at the end what is gone comes back. Then these names go: a person who
deletes a report means all of it. A second name has the same bytes, so it helps against a deletion only.

The Go CLI does the same (internal/spec/kept_reports.go), and each goes on with what the other left."""

import base64
import errno
import hashlib
import os
import re
import secrets
import stat
import time
from contextlib import suppress
from pathlib import Path

from . import inputfiles, kept
from .util import edited_page, file_id, keep_page, kept_pages, page_marked, own_folder, read_json, write_json, write_text, wrote, wrote_it

ROOM = 100 << 20   # on another disk each file is copied: that is to cost less than a second
# In these folders of an attempt a killed ajx can have left a copy of the person's sign-in. ajx takes it away, so it never gets a
# second name and never comes back.
HOLDS_SIGN_INS = re.compile(r"[a-z]+\.reporter|host-environment")
# These stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
OUT_FILES = (".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json")
# What ajx itself writes of an attempt. In the folder of one that is not finished a sign-in can lie (auth.json, a home, host-environment),
# so only these files have a second name. ajx never takes one of them away, so they are missed at any time; only project-files goes, after
# its second name (kept.Store.closes). The .gitignore comes back before the others: git takes in what stands there without it.
OWN_FILES = tuple(""".gitignore project-files environment.json preflight.json setup.json setup-left.json execute.process.json verify.json teardown.json
    telemetry.execute.json telemetry.narrate.json events.jsonl final-message.txt digest.md digest.narrator.md narrate.prompt.md extract.prompt.md
    journey.md pretty-journey.html asks.json asks.md measurements.json measure.manifest.json measure.events.jsonl run.json report.html
    execute.raw.jsonl execute.stderr.txt reconstruct.raw.jsonl reconstruct.stderr.txt narrate.raw.jsonl narrate.stderr.txt extract.raw.jsonl extract.stderr.txt
    state.json""".split())


# Pages that ajx writes without its mark, so nobody can tell whose they are now; the workspace is the worker's.
NO_MARK = re.compile(r"(?:^|/)(?:task-prompt|ci-summary|digest(?:\.narrator)?|(?:narrate|extract)\.prompt)\.md\Z|/runs/[^/]+/workspace(?:\.previous-\d+)?/")


def place(out):
    """Where the second names lie."""
    return f"{kept.store(out).dir}/reports"


def left(out):
    """The attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back."""
    runs, there = f"{place(out)}/runs", kept.store(out).runs()
    with suppress(OSError):
        if kept.home():
            return [name for name in sorted(os.listdir(runs), key=os.fsencode) if _miss(f"{runs}/{name}", f"{there}/{name}") and not _settled(out, name)]
    return []


def _ended(out):
    """The last ajx was not killed. What it left here is for a cleanup that is owed."""
    return os.path.lexists(f"{place(out)}/ended")


def _after_kill(out):
    """And one before it was."""
    with suppress(OSError):
        return os.path.getsize(f"{place(out)}/ended") > 0
    return False


def over(out):
    """That one ended, and nothing of what it left has to come back. Then the plan and the record in the output folder are as the person left them, too."""
    return _ended(out) and not left(out)


def _settled(out, name):
    """Since that end the folder of this attempt is the person's own affair. Either it still tells of the owed cleanup itself, and what is deleted or
    changed there is meant so. Or the attempt is gone, and its cleanup had run to its end: that it failed was told, and who works on a [[teardown]]
    deletes the reports to begin anew. Not after a kill: there `ajx status` goes on naming the cleanup."""
    copy, there = f"{place(out)}/runs/{name}", f"{kept.store(out).runs()}/{name}"
    if not _ended(out):
        return False
    if os.path.lexists(f"{there}/state.json"):
        return not other_reports(there, copy)
    teardown = _record(f"{copy}/state.json").get("teardown")
    return (nothing_began(os.listdir(there) if os.path.isdir(there) else ()) and not _after_kill(out) and isinstance(teardown, dict) and not teardown.get("held_back")
            and teardown.get("status") in ("failed", "auth_errors"))


def _same_state(copy, there):
    return _same(f"{copy}/state.json", f"{there}/state.json")


def _same(copy, there):
    try:
        with open(copy, "rb") as one, open(there, "rb") as other:
            return one.read() == other.read()
    except OSError:
        return False


def _archived(folder):
    """The attempt is finished."""
    with suppress(OSError, ValueError, AttributeError, TypeError, KeyError, RecursionError):
        return read_json(f"{folder}/state.json", {})["stages"]["archive"]["status"] == "done"
    return False


STAGES = "prepare execute verify teardown normalize narrate release extract measure render archive".split()   # runner.STAGES


def nothing_began(names):
    """The folder of an attempt, with these names in it, holds nothing that only a started one has. ajx makes the folders of all attempts first, and its
    .gitignore can stand in one before the first stage, or alone after `rm -rf runs/a-r1/*`."""
    return not {*names} - {".gitignore"}


def attempt_in(folder):
    """The state of the attempt in this folder, None when it holds none: what ajx writes there tells, never a name."""
    with suppress(OSError, ValueError, AttributeError, TypeError, KeyError, RecursionError):
        state = read_json(f"{folder}/state.json", {}) if os.path.isfile(f"{folder}/state.json") else {}
        if all(name in STAGES and isinstance(stage, dict) for name, stage in state["stages"].items()):
            return state
    return None


_TIME = r'"20\d\d-\d\d-\d\dT\d\d:[^"]*"'


def last_time(folder):
    """The newest one in the state of an attempt, as it is written there."""
    return last_time_in(f"{folder}/state.json")


def last_time_in(path):
    from .owncopy import small_text   # it imports this module
    return max(re.findall(_TIME, small_text(path)), default="")


def other_reports(there, copy):
    """What is there is not what ajx wrote last: `git checkout` can bring back reports that were committed, and `git pull` those of somebody else, all
    or some of them. What an ajx did since for the attempt has newer times and the same run_token. A person who wrote in a report, or took a
    secret out of it, changed nothing that _verdict_of reads."""
    if not os.path.lexists(f"{there}/state.json"):
        return False
    now, was = last_time(there), last_time(copy)
    if now != was:
        mine = _record(f"{copy}/state.json").get("run_token")
        return now < was or bool(mine) and _record(f"{there}/state.json").get("run_token") != mine
    if os.path.lexists(f"{os.path.dirname(os.path.dirname(copy))}/ended"):
        return False
    done = _archived(copy)
    if done and not _record(f"{there}/state.json"):
        return True
    for file in VERDICT_FILES if done else VERDICT_FILES[:1]:   # the other one ajx is still to write
        is_there, is_copy = _info(f"{there}/{file}"), _info(f"{copy}/{file}")
        if is_there and is_copy and (is_there.st_size, is_there.st_mtime_ns) != (is_copy.st_size, is_copy.st_mtime_ns):
            mine, now = _verdict_of(copy, file), _verdict_of(there, file)
            if mine and now != mine and (now or file == "verify.json"):   # `ajx report` of a few files makes a page without the time
                return True
    return False


# They say how an attempt ended.
VERDICT_FILES = ("verify.json", "report.html")


def _verdict_of(folder, file):
    """What tells the verdict of one attempt from that of any other: its times, and in verify.json the outcome too."""
    from .owncopy import small_text   # it imports this module
    if file == "verify.json":
        doc = _record(f"{folder}/{file}")
        window = doc.get("window") if isinstance(doc.get("window"), dict) else {}
        return doc and [window.get("start"), window.get("end"), doc.get("outcome"), doc.get("passed"), doc.get("total")]
    found = re.search(r"Task window: [^<(]*", small_text(f"{folder}/{file}"))
    return found and found[0]


def _record(path):
    with suppress(OSError, ValueError, RecursionError):
        doc = read_json(path, {})
        return doc if isinstance(doc, dict) else {}
    return {}


def _cut_off(folder):
    """An ajx was killed in this attempt, and no other one has gone on with it: --runs can name others only."""
    with suppress(OSError, ValueError, AttributeError, TypeError, KeyError, RecursionError):
        return any(stage["status"] == "running" for stage in read_json(f"{folder}/state.json", {})["stages"].values())
    return False


def _miss(copy, there):
    """A file of the copy is not there. Of an attempt that was worked on since, as its state says, ajx took some away itself."""
    if other_reports(there, copy):
        return True
    if not os.path.lexists(f"{copy}/state.json") or _archived(copy) and os.path.lexists(f"{there}/state.json") and not _same_state(copy, there):
        return False
    return not os.path.lexists(there) or any(not os.path.lexists(f"{there}{at[len(copy):]}/{name}") for at, folders, names in os.walk(copy) for name in folders + names)


def drop(out):
    """The reports are all there and finished, so what an ajx that was killed still has of them goes. The caller holds the lock of out."""
    if kept.home() and not left(out) and os.path.isdir(place(out)):
        runs, there = f"{place(out)}/runs", kept.store(out).runs()
        plan = read_json(Path(f"{os.path.realpath(out)}/matrix-plan.json"), {})
        ids = [*((plan.get("order") if isinstance(plan, dict) else None) or []), *(os.listdir(runs) if os.path.isdir(runs) else ())]
        if any(not _archived(f"{there}/{name}") or os.path.lexists(f"{there}/{name}/project-files") or edited_in(f"{there}/{name}", f"{runs}/{name}")[0] for name in ids) or any(
                os.path.lexists(f"{out}/{file}") and os.path.lexists(f"{place(out)}/{file}") and other(file, f"{out}/{file}", f"{place(out)}/{file}") for file in OUT_FILES[2:]):
            return   # the next run needs them
        kept._drop(place(out))
        with suppress(OSError):
            kept._drop_empty(kept.store(out).dir)


class Reports:
    """Those of one output folder, for one ajx run. back: what an ajx that was killed still had, which comes back first."""

    def __init__(self, out, say, bring=True):
        self.kept, self.say, self.room, self.ids, self.back = kept.store(out), say, ROOM, left(out) if bring else [], []
        self.looked = self.ended = False   # the run has seen to it, and for the last time
        self.again = False   # something came back at the last look
        self.owed = lambda name: False   # this attempt owes a cleanup: then its names stay, so that it is told and can be done, also when the folder goes
        self.killed = False  # an ajx before this one was killed, and what it owes is not done: a cleanup that fails since then is not forgotten with the folder
        self.begun = False   # this run has kept what was there before its first command
        self.first = []      # the folders in runs/ that held something then
        self.known = set()   # attempts of which this process knows each file that is their own
        self.came = set()    # the attempts of which something came back before the end
        if bring and os.path.isdir(place(out)):   # an ajx before this one was killed, or left them for what is owed
            self.killed = not _ended(out) or _after_kill(out)
            with suppress(OSError):   # what a person wrote in a page can be in the copy alone
                for name in os.listdir(f"{place(out)}/runs"):
                    if not _settled(out, name):
                        self.ids = sorted({*self.ids, name}, key=os.fsencode)
                    elif not os.path.lexists(f"{self.kept.runs()}/{name}/state.json"):
                        kept._drop(f"{place(out)}/runs/{name}")   # it is made anew
            if not over(out):
                self.back, *_ = self._bring()   # the second names stay: this run can be refused
            with suppress(OSError):
                if not _ended(out):
                    self.first = os.fsdecode(Path(f"{place(out)}/first").read_bytes()).split("\n")
                    if came := self._strange():   # they can be paid for, as when another machine went on
                        self.say(f"NOTE {inputfiles.listing(came)} came into the output folder after an ajx began there that was killed, and that one did not make them. Those with a `state.json` count as they are, "
                                 f"but ajx cannot tell whether they were made from today's files. To make one anew, or when only a few of its files came, delete its folder in `{self.kept.runs()}`.")
        for name in self.back:
            path = f"{self.kept.runs()}/{name}/state.json"
            with suppress(OSError, ValueError, AttributeError, KeyError, TypeError, RecursionError):
                state = read_json(path)
                if state["stages"]["execute"]["status"] in ("running", "interrupted"):
                    state["came_back"] = True   # no worker starts for it; what tells it is project_files.gone_reports
                    write_json(path, state)

    def begin(self):
        """Keeps what is there before the first command."""
        began, runs = time.monotonic(), self.kept.runs()
        self.first, copies = self._filled(), f"{self.kept.dir}/reports"
        with self.kept.lock, suppress(OSError, ValueError):
            for name in os.listdir(f"{copies}/runs") if kept.home() and os.path.isdir(f"{copies}/runs") else ():
                if _settled(self.kept.out, name):
                    kept._drop(f"{copies}/runs/{name}")
            Path(f"{copies}/ended").unlink(missing_ok=True)
        with self.kept.lock, suppress(OSError, ValueError):
            if kept.home() and runs != f"{self.kept.out}/runs":
                self.kept._begin(self.say)
                os.makedirs(f"{self.kept.dir}/reports", 0o700, exist_ok=True)
                self.kept.note_runs(runs)
        for name in sorted(os.listdir(runs), key=os.fsencode) if os.path.isdir(runs) else ():
            if "stages" not in (attempt_in(f"{runs}/{name}") or {}):   # none, or a folder of the person
                continue
            if not _archived(f"{runs}/{name}"):
                self.keep_output(name)
            else:
                # shortcut: five seconds for those of earlier runs, some 100,000 files; what comes after has no copy, and its loss is told
                self.keep(name, time.monotonic() - began < 5, begins=True)
                self._know(name)
        with self.kept.lock, suppress(OSError, ValueError):
            if kept.home():
                self.kept._begin(self.say)
                os.makedirs(f"{self.kept.dir}/reports", 0o700, exist_ok=True)
                self._keep_files(self.kept.out, f"{self.kept.dir}/reports", OUT_FILES)
                Path(f"{copies}/first").write_bytes(os.fsencode("\n".join(self.first)))
        self.begun = True

    def _filled(self):
        """The folders in runs/ that hold something now."""
        runs = self.kept.runs()
        return [name for name in (sorted(os.listdir(runs), key=os.fsencode) if os.path.isdir(runs) else ())
                if not os.path.islink(f"{runs}/{name}") and os.path.isdir(f"{runs}/{name}") and not nothing_began(os.listdir(f"{runs}/{name}"))]

    def _strange(self):
        """Planned attempts that were not there when the run began, and that no run made."""
        from .spec import in_plan   # it imports this module
        return [name for name in self._filled() if name not in self.first and name not in self.ids and name not in self.known and in_plan(self.kept.out, None, name)]

    def _strangers(self):
        """They go aside, whole or a few files of one. The record of the starting files is the one of this run, so
        nobody could tell any more that they are of other files."""
        for name in self._strange() if self.begun else ():
            aside = self._aside(name)
            with suppress(OSError):
                self._moves(f"{self.kept.runs()}/{name}", aside)
                self.again = True
                self.say(f"NOTE {name} came into the output folder while ajx worked: something put it there, maybe `git checkout`. No run of this trial made it "
                         f"from the files that ajx has on record, so it does not count, and ajx moved it to `{aside}`.")

    def keep_output(self, name, begins=False):
        """For an attempt that is not finished, at each stage and each time that its state is saved: what is gone of its OWN_FILES and
        of OUT_FILES comes back, and all have a second name then. The state is the last: what comes back after a kill has to know of
        each command that began, and never of more than the other files do. begins: the raw output still grows, so a copy of it is no use."""
        with self.kept.lock, suppress(OSError, ValueError):
            self.ids = sorted({*self.ids, name}, key=os.fsencode)
            folder, copies = f"{self.kept.runs()}/{name}", f"{self.kept.dir}/reports/runs/{name}"
            if not kept.home() or os.path.realpath(folder) != folder:
                return
            self.kept._begin(self.say)
            os.makedirs(copies, 0o700, exist_ok=True)
            self.kept.note_runs(os.path.dirname(folder))
            self._out_own()
            self._keep_files(self.kept.out, f"{self.kept.dir}/reports", OUT_FILES)
            self._know(name)
            self._own(name)
            if self._keep_files(folder, copies, OWN_FILES, begins):
                self.came.add(name)

    def _out_own(self):
        """What ajx wrote last beside the attempts holds as well. An older one goes aside. Another ajx can add to a record meanwhile, as `ajx doctor`
        does, so the times in it tell. shortcut: those of a record above 8 MB, some 50,000 files, are not read."""
        others, aside = [], f"{self.kept.out}/replaced/{secrets.token_hex(4)}"
        for file in OUT_FILES[1:]:
            path, copy = f"{self.kept.out}/{file}", f"{self.kept.dir}/reports/{file}"
            if not kept.home() or not os.path.lexists(path) or not os.path.lexists(copy):
                continue
            if other(file, path, copy) or self.begun and file == "matrix-plan.json" and not wrote_it(os.lstat(path)) and not _same(copy, path):
                with suppress(OSError):
                    self._moves(path, f"{aside}/{file}")
                    _gives(copy, path)
                    others.append(file)
        if others:
            self.again = True
            self.say(f"NOTE other files stood in the output folder: {inputfiles.listing(others)}. Something put them there, maybe `git checkout`. "
                     f"ajx put back what it wrote last, and moved the others to `{aside}`.")

    def hold(self):
        """Gives what ajx wrote now beside the attempts second names."""
        with self.kept.lock, suppress(OSError):
            if kept.home() and os.path.isdir(f"{self.kept.dir}/reports"):
                self._out_own()
                self._keep_files(self.kept.out, f"{self.kept.dir}/reports", OUT_FILES)

    def out_of_git(self, name):
        """The .gitignore of the output folder and of this attempt are there, when they were there before."""
        with self.kept.lock, suppress(OSError, ValueError):
            folder, copies = f"{self.kept.runs()}/{name}", f"{self.kept.dir}/reports"
            if kept.home() and os.path.realpath(folder) == folder and os.path.isdir(f"{copies}/runs/{name}"):
                self._keep_files(self.kept.out, copies, OWN_FILES[:1])
                self._keep_files(folder, f"{copies}/runs/{name}", OWN_FILES[:1])

    def starts(self, name, began):
        """For an attempt whose turn has come. began: it has a stage on record. When not, all that is in its folder was put there by
        something else since the run began."""
        folder = f"{self.kept.runs()}/{name}"
        with self.kept.lock, suppress(OSError):   # its launch is refused then
            if began or name in self.known or os.path.realpath(folder) != folder:
                return
            if os.path.isdir(folder) and not nothing_began(os.listdir(folder)):   # a .gitignore can come back alone
                aside = self._aside(name)
                self._moves(folder, aside)
                os.mkdir(folder)
                _ignore_stays(aside, folder)
                self.say(f"NOTE a folder of {name} came back before that attempt began: something put it there, maybe `git checkout`. "
                         f"It is not of this run, so ajx moved it to `{aside}`.")
            self._know(name)

    def own(self, name):
        """Puts back the files of an attempt at work in whose place something else put others: they are never read, nor written over."""
        with self.kept.lock:
            self._own(name)

    def _aside(self, name):
        return f"{self.kept.out}/replaced/{name}-{secrets.token_hex(4)}"

    def _moves(self, path, aside):
        """Puts what stands at path aside, where git leaves it out too: by a .gitignore in that folder, as `replaced` can be a person's."""
        own_folder(path if os.path.isdir(path) else os.path.dirname(aside), ours=True, top=self.kept.out, siblings=True)
        os.makedirs(os.path.dirname(aside), exist_ok=True)
        kept.move_over(path, aside)

    def _know(self, name):
        """What stands there now is this attempt's; from now on only what this process writes."""
        if name not in self.known:
            self.known.add(name)
            for file in OWN_FILES:
                wrote(f"{self.kept.runs()}/{name}/{file}")

    def _own(self, name):
        folder, copies = f"{self.kept.runs()}/{name}", f"{self.kept.dir}/reports/runs/{name}"
        if name not in self.known or os.path.realpath(folder) != folder:
            return
        if kept.home() and os.path.isdir(copies):
            with suppress(OSError):
                self._keep_files(folder, copies, OWN_FILES[:1])
        aside, moved = self._aside(name), False
        for file in OWN_FILES[1:]:   # whoever changed the .gitignore, it is a person's choice
            path, second = f"{folder}/{file}", f"{copies}/{file}"
            there, copy = _info(path), _info(second)
            if not there or wrote_it(there):
                continue
            if copy and (os.path.samestat(there, copy) or there.st_size == copy.st_size and _starts_as(second, path)):   # `git stash` and `pop` give the same again
                wrote(path)
                continue
            try:
                if copy and there.st_size < copy.st_size and _grows(file) and _starts_as(second, path):   # or what had been printed until then
                    os.unlink(path)
                else:
                    self._moves(path, f"{aside}/{file}")
                    moved = True
            except OSError:
                continue
            if copy:
                _gives(second, path)
                wrote(path)
        if moved:
            self.say(f"NOTE other files stood in the place of those of {name} while ajx worked on it: something put them there, maybe `git checkout`. "
                     f"ajx put back what it has of its own, and moved the others to `{aside}`. If you took a secret out of them meanwhile, do it again.")

    def _keep_files(self, folder, copies, names, begins=False):
        """Gives these files second names in copies. True: one that was gone came back."""
        came = False
        for file in names:
            path, at, new = f"{folder}/{file}", f"{copies}/{file}", f"{self.kept.dir}/reports/next"
            there, copy = _info(path), _info(at)
            if not there and copy and file != "state.json":
                os.makedirs(folder, exist_ok=True)
                came = bool(_gives(at, path)) or came
                wrote(path)
            elif there and stat.S_ISREG(there.st_mode) and (not copy or (there.st_dev, there.st_ino) != (copy.st_dev, copy.st_ino) and (there.st_size, there.st_mtime_ns) != (copy.st_size, copy.st_mtime_ns)):
                with suppress(FileNotFoundError):
                    os.unlink(new)
                if folder != self.kept.out and file != ".gitignore" and not wrote_it(there):
                    continue   # it came just now: the next look sees to it
                how = _gives(path, new, file in ("state.json", ".gitignore") or self.room >= there.st_size and not (begins and file.startswith("execute.")))
                self.room -= there.st_size if how == "copied" else 0
                if how:
                    os.replace(new, at)   # a kill leaves the old one or the new one
                elif copy:
                    os.unlink(at)
        return came

    def still_has(self, name, file):
        """ajx has a second name of this file of an attempt."""
        return bool(kept.home()) and os.path.lexists(f"{self.kept.dir}/reports/runs/{name}/{file}")

    def keep(self, name, copies=True, begins=False):
        """For an attempt that this run is done with. begins: no command ran yet, so what the person changed there since the copy was made is meant so."""
        with self.kept.lock:
            self.ids = sorted({*self.ids, name}, key=os.fsencode)
            if not copies or not kept.home():
                return
            at, whole, before = (f"{self.kept.dir}/reports/{one}" for one in (_at(name), "whole", "before"))
            try:
                self.kept._begin(self.say)
                source = self.kept.at(name)
                if os.path.lexists(f"{at}/state.json") and _archived(at) and (not os.path.lexists(f"{source}/state.json") or other_reports(source, at) or not begins and _same_state(at, source)):
                    return   # nothing was done for it, so the first copy is the good one: some of the reports can be gone already
                # What ajx had stays until all is there: a command of another attempt can delete the reports right now, and so can a kill.
                for one in (whole, before):
                    if os.path.lexists(one):
                        kept._drop(one)
                room = self.room
                try:
                    self._second(source, whole)
                except OSError as exc:
                    if exc.errno not in (errno.ENOSPC, errno.EDQUOT) or not os.path.lexists(at):
                        raise
                    kept._drop(at)   # no room for both, and the reports are there
                    self.room = room
                    self._second(source, whole)
                for file in OWN_FILES:
                    if not os.path.lexists(f"{whole}/{file}") and os.path.lexists(f"{at}/{file}"):
                        os.link(f"{at}/{file}", f"{whole}/{file}")
                os.makedirs(os.path.dirname(at), 0o700, exist_ok=True)
                if os.path.lexists(at):
                    os.rename(at, before)
                os.rename(whole, at)
            except (OSError, ValueError):
                pass
            for one in (whole, before):
                with suppress(OSError):
                    if os.path.lexists(one):
                        kept._drop(one)

    def look(self):
        """Brings back what is gone of the reports, and all second names stay: ajx is still at work. It gives what end gives."""
        back, gone, _ = self._bring()
        came, self.came = self.came, set()
        return sorted({*back, *came}, key=os.fsencode), gone

    def end(self):
        """The last look: (the attempts of which something came back, {an attempt that has no reports now: where ajx still has them, as
        after a full disk or when something stands in their place; "": no copy})."""
        back, gone, stays = self._bring()
        runs = f"{self.kept.dir}/reports/runs"
        names = os.listdir(runs) if os.path.isdir(runs) else []
        if not stays and not any(_cut_off(f"{self.kept.runs()}/{name}") for name in names):
            done = [name for name in names if not self.owed(name)]
            if len(done) == len(names):
                self.drop()
            else:
                with suppress(OSError):
                    Path(f"{self.kept.dir}/reports/ended").write_text("after a kill" if self.killed else "")
                for name in done:   # a person who deletes one of these means it
                    kept._drop(f"{runs}/{name}")
        return sorted({*back, *self.came}, key=os.fsencode), gone

    def drop(self):
        """Lets the second names go."""
        with self.kept.lock:
            if kept.home():
                if os.path.isdir(f"{self.kept.dir}/reports"):
                    kept._drop(f"{self.kept.dir}/reports")
                if not self.kept.begun:   # else finish does it
                    with suppress(OSError):
                        kept._drop_empty(self.kept.dir)

    def _bring(self):
        """end without that the second names go. The last it gives: ajx still has some of them."""
        back, gone, stays = [], {}, False
        with self.kept.lock:
            self.room, self.again = ROOM, False
            self._out_own()
            for name in (*OUT_FILES[:1], *self.ids, *OUT_FILES[1:]):   # the .gitignore first, as in OWN_FILES
                mark = "" if name in OUT_FILES else "/state.json"
                there, copy = self.kept.at(name), f"{self.kept.dir}/reports/{_at(name)}"
                missed, has, made = not os.path.lexists(there + mark), bool(kept.home()) and os.path.lexists(copy + mark), 0
                stale = has and mark and other_reports(there, copy) and os.path.realpath(there) == there
                if stale and not _archived(copy):
                    self.known.add(name)   # of what an ajx that was killed wrote, only the second names tell
                    self._own(name)   # what is not there at all comes back below
                    _made_here(there)
                elif stale:
                    aside = self._aside(name)   # nobody's file is written over
                    try:
                        self._moves(there, aside)
                        try:
                            self._second(copy, there)
                        except OSError:
                            kept.move_over(aside, there)
                            raise
                        _ignore_stays(aside, there)
                        _made_here(there)
                        self.again = True
                        self.say(f"NOTE other reports stood in the place of those of {name}: something put them there, maybe `git checkout` or `git pull`. "
                                 f"ajx put back what it wrote last, with its verdict, and moved the others to `{aside}`. If you took a secret out of them meanwhile, do it again.")
                    except OSError:
                        gone[name], stays = copy, True
                    continue
                if has and mark and _archived(copy) and os.path.realpath(there) == there:
                    self._edited(name, there, copy)
                if has and (not mark or _miss(copy, there)) and os.path.realpath(there) == there:   # else a link that came in the place of the folder leads elsewhere
                    with suppress(OSError):
                        os.makedirs(self.kept.out, exist_ok=True)   # _second would close it to others
                        made = self._second(copy, there)
                if made and mark:
                    back.append(name)
                    self.again = True
                    if missed:
                        _made_here(there)
                elif mark and has and _miss(copy, there):
                    gone[name], stays = copy, True
                elif mark and missed:
                    gone[name] = ""
            self._strangers()
        return back, gone, stays

    def _edited(self, name, there, copy):
        """A page in which the person wrote is theirs. When another version stands there now, the one from before is not dropped."""
        files, aside = [], self._aside(name)
        theirs, unknown = edited_in(there, copy)
        for file in unknown:
            with suppress(OSError):
                os.unlink(f"{copy}/{file}")   # told once
        if unknown:
            self.say(f"NOTE {inputfiles.listing(unknown)} of {name} changed after ajx had a copy. An older ajx made that attempt, so ajx cannot tell whether you had "
                     "written in the version from before, and did not keep it.")
        for file in theirs:
            with suppress(OSError):
                self._moves(f"{copy}/{file}", f"{aside}/{file}")
                files.append(file)
        if files:
            self.say(f"NOTE {inputfiles.listing(files)} of {name} changed after ajx had a copy: you did it, or a command such as `git checkout`. "
                     f"The version from before, with what you wrote in it, lies in `{aside}`. If you took a secret out of it, delete that version too.")

    def _second(self, source, to):
        """Gives each file in source a second name in to, where nothing has that name. The state is the last: with it all is
        there. It gives how many. When it cannot give all, it takes its own away again."""
        made = []
        os.makedirs(os.path.dirname(to), 0o700, exist_ok=True)
        try:
            self._give(source, to, made, f"{source}/state.json")
            if os.path.lexists(f"{source}/state.json"):
                self._give(f"{source}/state.json", f"{to}/state.json", made, own=True)
            for at, info in reversed(made):   # now that they are filled
                if stat.S_ISDIR(info.st_mode):
                    os.chmod(at, stat.S_IMODE(info.st_mode))
        except BaseException:
            for at, info in reversed(made):
                with suppress(OSError):
                    os.rmdir(at) if stat.S_ISDIR(info.st_mode) else os.unlink(at)
            raise
        return len(made)

    def _give(self, path, at, made, but="", own=False):
        info, there = os.lstat(path), os.path.lexists(at)
        if stat.S_ISDIR(info.st_mode):
            if not there:
                made.append((at, info))
                os.mkdir(at, 0o700)
            elif not stat.S_ISDIR(os.lstat(at).st_mode):
                raise NotADirectoryError(errno.ENOTDIR, os.strerror(errno.ENOTDIR), at)   # or a link that leads elsewhere
            for name in sorted(os.listdir(path), key=lambda name: (name != ".gitignore", os.fsencode(name))):
                if f"{path}/{name}" != but and not (but and HOLDS_SIGN_INS.fullmatch(name)):
                    self._give(f"{path}/{name}", f"{at}/{name}", made, own=bool(but) and not _grows(name))
        elif there or not (stat.S_ISLNK(info.st_mode) or stat.S_ISREG(info.st_mode)):
            return
        elif stat.S_ISLNK(info.st_mode):
            made.append((at, info))
            os.symlink(os.readlink(path), at)
        else:
            made.append((at, info))
            try:
                kept._bring(path, at) if own and info.st_size <= 10 << 20 else os.link(path, at)   # bytes of its own: `cp` writes into each name of a file
            except OSError:
                with suppress(OSError):
                    os.unlink(at)
                self.room -= info.st_size
                if self.room < 0:
                    raise OSError(errno.ENOSPC, os.strerror(errno.ENOSPC), at) from None
                kept._bring(path, at)


def other(file, path, copy):
    """What stands there beside the attempts is older than what ajx wrote last, or was made for another folder. The prompt has no time, and no other
    ajx writes it."""
    if (info := _info(path)) and wrote_it(info):
        return False   # the clock can have gone back
    if file == "task-prompt.md":
        return not _same(copy, path)
    key = {"matrix-plan.json": "output_dir", "input-files.json": "recorded_at"}[file]
    return last_time_in(path) < last_time_in(copy) or not _same(copy, path) and _record(path).get(key) != _record(copy).get(key)


# The pages of an attempt that ajx writes without its mark. `pages` in its state has the page_sums of each.
PLAIN_PAGES = ("digest.md", "digest.narrator.md", "narrate.prompt.md", "extract.prompt.md", "journey.md", "final-message.txt")


def _plain_sums(folder, name, pages):
    """How ajx wrote this page last. None: that is not on record. pages: as the state of the attempt has them."""
    if name == "final-message.txt" and (last := _record(f"{folder}/run.json").get("final_message_sha256")):   # `ajx report` writes it too
        return [last]
    return pages.get(name) if isinstance(pages, dict) else None


def page_sums(path):
    """What tells what ajx wrote from what a person changed in it: all, and a digest without its verdict, which `ajx report` writes anew, and that verdict."""
    from .evidence import VERIFICATION_HEADING
    text = b""
    with suppress(OSError):
        text = Path(path).read_bytes()
    start = text.rfind(f"\n{VERIFICATION_HEADING}".encode())
    end = text.find(b"\n\n## ", start + 1)
    return [hashlib.sha256(one).hexdigest() for one in (text, *([text[:start] + text[end:], text[start:end]] if start >= 0 and end >= 0 else []))]


def _ajx_wrote(path, sums):
    """The copy of a page is as ajx wrote it. sums: as its state has them."""
    now = page_sums(path)
    return now[0] == sums[0] or len(now) > 1 and now[1:2] == sums[1:2] and verdict_known(path, sums)


def verdict_known(path, sums):
    """The verdict in a digest is as ajx wrote it, at first or since: `ajx report` notes the one it wrote in run.json (`digest_checks`)."""
    from .evidence import VERIFICATION_HEADING, with_verification
    now, folder = page_sums(path), os.path.dirname(path)
    verify = _record(f"{folder}/verify.json")
    text = Path(path).read_bytes().decode("utf-8", "replace")
    return (len(now) < 2 or now[2:] == sums[2:] or now[2] == _record(f"{folder}/run.json").get("digest_checks")
            or bool(verify) and f"\n{VERIFICATION_HEADING}\n" in text   # else with_verification can write nothing
            and with_verification(text, verify, _record(f"{folder}/state.json")) == text)


# This is said of one that an older ajx, or something else, can have written.
NO_NOTE_OF_IT = "was there, and ajx has no note that it wrote it: an older ajx did, or something else"


def why_kept(path, pages):
    """For a page without a mark that stands where ajx writes one now: why it is not known as what ajx wrote last. "": it is."""
    sums = _plain_sums(*os.path.split(path), pages)
    if not os.path.lexists(path) or sums and os.path.exists(path) and _ajx_wrote(path, sums):
        return ""
    return "was changed after ajx wrote it" if sums else NO_NOTE_OF_IT


def write_plain(path, text, pages):
    """Writes such a page. pages: as the state of the attempt has them."""
    path = str(path)
    if why := why_kept(path, pages):
        old = b"?"
        with suppress(OSError):
            old = Path(path).read_bytes()
        if old != text.encode() and old.strip():   # else nothing is lost
            keep_page(path, why)
    write_text(path, text)


def edited_in(there, copy):
    """(these pages of an attempt, and files of the person beside them; those that an older ajx wrote, of which nothing tells). What ajx itself
    wrote is never among them: a person can have taken a secret out of it."""
    from .project_files import NO_NOTE   # it imports this module
    theirs, unknown, pages = [], [], _record(f"{copy}/state.json").get("pages")
    pages = pages if isinstance(pages, dict) else None
    for file in sorted(os.listdir(copy), key=os.fsencode) if os.path.isdir(copy) else ():
        path, info = f"{copy}/{file}", _info(f"{there}/{file}")
        if not info or not stat.S_ISREG(os.lstat(path).st_mode) or wrote_it(info):
            continue
        if file not in OWN_FILES:
            if not NO_NOTE.match(file) and not _same(path, f"{there}/{file}"):
                theirs.append(file)
        elif edited_since(path, f"{there}/{file}"):
            plain, sums = file in PLAIN_PAGES, _plain_sums(copy, file, pages)
            if plain and not sums or not plain and pages is None and not page_marked(path):
                unknown.append(file)
            elif not plain or not _ajx_wrote(path, sums):
                theirs.append(file)
    return theirs, unknown


def _made_again(path):
    """`ajx report` wrote this page anew."""
    return not edited_page(path)[0] and page_marked(path)


def other_copies(out):
    """{an attempt of which ajx still has a file that is not as it is there now: where}. A person can have taken a secret
    out of it."""
    found, runs, at = {}, f"{place(out)}/runs", kept.store(out).runs()
    for name in sorted(os.listdir(runs), key=os.fsencode) if kept.home() and os.path.isdir(runs) else ():
        files = [os.path.relpath(f"{folder}/{file}", f"{runs}/{name}") for folder, _, files in os.walk(f"{runs}/{name}") for file in files]
        for file in files if not _miss(f"{runs}/{name}", f"{at}/{name}") else ():   # else that is told
            copy, there = _info(f"{runs}/{name}/{file}"), _info(f"{at}/{name}/{file}")
            if (copy and there and stat.S_ISREG(copy.st_mode) and stat.S_ISREG(there.st_mode) and file not in ("state.json", "run.json") and not os.path.samestat(copy, there)
                    and (copy.st_size, copy.st_mtime_ns) != (there.st_size, there.st_mtime_ns) and not _same(f"{runs}/{name}/{file}", f"{at}/{name}/{file}") and not _made_again(f"{at}/{name}/{file}")):
                found[name] = f"{runs}/{name}"
                break
    return found


def edited_since(copy, there):
    """The copy is a page that the person changed after ajx wrote it, and something else is there now."""
    folder = os.path.dirname(there)
    return (copy.endswith((".md", ".html", "/final-message.txt")) and not _same(copy, there) and edited_page(copy)[0]
            and not any(_same(copy, f"{folder}/{name}") for name in kept_pages(folder)))   # ajx wrote it anew, and kept that one beside it


def _ignore_stays(aside, folder):
    """The .gitignore of a folder that was moved is a person's choice, or as good as a new one."""
    if os.path.lexists(f"{aside}/.gitignore") and not os.path.lexists(f"{folder}/.gitignore"):
        with suppress(OSError):
            kept._bring(f"{aside}/.gitignore", f"{folder}/.gitignore")


def _starts_as(longer, path):
    """What is at path is how the other file begins."""
    try:
        with open(longer, "rb") as one, open(path, "rb") as two:
            while part := two.read(1 << 20):
                if one.read(len(part)) != part:
                    return False
        return True
    except OSError:
        return False


def _grows(file):
    """A command prints into it."""
    return file.endswith((".raw.jsonl", ".stderr.txt"))


def _gives(path, at, copies=True):
    """A second name for path, or a copy on another disk. What ajx writes at once is copied everywhere, when it is small: `cp -r` of older
    reports writes into the file that is there, and with it into each name of it."""
    if os.path.basename(path) not in OUT_FILES and not _grows(path) and (info := _info(path)) and info.st_size <= 10 << 20:
        try:
            kept._bring(path, at)
            return "whole"   # it costs no room
        except OSError:
            with suppress(OSError):
                os.unlink(at)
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
    with suppress(ValueError, AttributeError, TypeError, KeyError, RecursionError):   # an older ajx wrote no place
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
