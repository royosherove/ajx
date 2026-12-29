"""What each attempt knows of docker is noted a second time, outside of its reports: another trial does not see these, and a person can delete them. So a
volume that was the person's before one attempt is not taken for the leftover of that attempt by the next one. Digests only. The second folder with the
script before docker lies there too. (Go: internal/runner/dockernotes.go.)"""
import contextlib
import os
import re
import stat
import time
from pathlib import Path

from . import inputfiles, kept, util, worker_owner

_DAYS = 30   # of an attempt that is over; without a note what it left counts as the person's
_WORKSPACE = re.compile(r"[0-9a-f]{10}")


def _own(info):
    return info.st_uid in (0, os.geteuid())


def home(makes):
    """The folder of these notes; None when there is none, and with makes when there can be none."""
    if not kept.home():
        return None
    folder = Path(kept.home()).with_name("docker")
    try:
        if makes:
            if not _own(next(each for each in (folder, *folder.parents) if os.path.lexists(each)).stat()):   # with sudo it would be root's folder in the person's home
                return None
            folder.mkdir(0o700, parents=True, exist_ok=True)
        info = folder.lstat()
    except OSError:
        return None
    return folder if stat.S_ISDIR(info.st_mode) and _own(info) else None


def write(run, over=False):
    """The note of this attempt. over: its commands are."""
    name, seen = str(run.state.get("compose_project") or ""), run.state.get("docker_seen") or {}
    folder = home(not over) if _WORKSPACE.fullmatch(name) else None
    if not folder:
        return
    if not (folder / name).exists():
        if over or not seen or not run.docker_noted and not seen.get("used"):
            return
        with contextlib.suppress(OSError):
            for each in folder.iterdir():
                if time.time() - each.lstat().st_mtime > _DAYS * 86400:
                    remove(each)   # also the folder of an ajx that was killed
    with contextlib.suppress(OSError):
        util.write_json(folder / name, {"theirs": seen.get("theirs") or [], "ours": seen.get("ours") or [], "late": bool(seen.get("late")), "over": over,
                                        "pid": os.getpid(), "started": worker_owner.process_start(os.getpid())[0], "at": util.now()})


def of_all(run, first):
    """Those of all attempts, by the name of the workspace. The reports beside this one's ("beside") count where no note is."""
    notes, folder = {}, home(False)
    out = os.path.dirname(run.spec["trial"].get("output_dir") or "")
    if (first or not folder) and out and os.path.isdir(out):   # a fresh start has an output folder of its own
        for each in os.scandir(out):
            for i, (*_, state) in enumerate(inputfiles._attempts(each.path, every=True)):
                if seen := inputfiles._dict(state.get("docker_seen")):
                    notes[state.get("compose_project") or f"{each.path} {i}"] = {**seen, "over": True, "beside": True}
    with contextlib.suppress(OSError):
        for name in filter(_WORKSPACE.fullmatch, os.listdir(folder) if folder else ()):
            with contextlib.suppress(OSError, ValueError):
                if note := inputfiles._dict(util.read_json(folder / name, {})):
                    notes[name] = {**note, "beside": name in notes}
    return notes


def at_work(note):
    """The attempt of this note can have made what came after its first list."""
    return bool(note) and not note.get("over") and not note.get("late") and util.same_process(note)


def remove(folder):
    from .docker_guard import _remove   # it imports this module
    _remove(folder)


def places(run):
    """The two folders with the script before docker: the one in the reports can be deleted while a command works."""
    return [each for each in (run.guard_folder, run.guard_also) if each]


def path(run):
    return os.pathsep.join(map(str, places(run)))


def did(run, name):
    """A command left this note in one of them."""
    return any((each / name).exists() for each in places(run))


def forget(run, *names):
    for each in places(run):
        for name in names:
            with contextlib.suppress(OSError):
                (each / name).unlink()


def also_in(run, folder):
    from .docker_guard import _key
    return folder / f"guard-{_key(os.path.realpath(run.run_dir))}"


def make_also(run, write_guard):
    """Writes the second folder; without it the first one stands alone."""
    if folder := home(True):
        run.guard_also = also_in(run, folder)
        if not write_guard(run, run.guard_also, run.guard_folder):
            return
        remove(run.guard_also)
        run.guard_also = None
