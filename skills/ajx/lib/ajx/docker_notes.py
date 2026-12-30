"""What each attempt knows of docker is noted a second time, outside of its reports: another trial does not see these, and a person can delete them. So a
volume that was the person's before one attempt is not taken for the leftover of that attempt by the next one. Digests only. The second folder with the
script before docker lies there too. (Go: internal/runner/dockernotes.go.)"""
import contextlib
import os
import re
import secrets
import shlex
import stat
import tempfile
import time
from pathlib import Path

from . import inputfiles, kept, util, worker_owner

# Days, of an attempt that is over; without a note what it left counts as the person's. A guard folder is of an ajx that was killed: its command can
# still work, so no later ajx removes it at once.
_DAYS, _GUARD = 30, "guard-"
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
            if not (folder / ".gitignore").exists():
                (folder / ".gitignore").write_text("*\n")   # the home can be a repository
        info = folder.lstat()
    except OSError:
        return None
    return folder if stat.S_ISDIR(info.st_mode) and _own(info) else None


def fail(run):
    """Why this attempt cannot keep its note where the others look, or cannot read theirs, "" when it can. Without them nobody can tell it that a thing is the person's."""
    folder = home(True)
    if not folder or run.note_lost or not os.access(folder, os.R_OK | os.W_OK | os.X_OK):
        if not kept.home():
            return "HOME is no full path, so there is no folder for ajx's notes on docker (set it)"
        place = Path(kept.home()).with_name("docker")
        return f"the notes folder {place} cannot be written (make room when the disk is full, else make it and each folder above it one that you can write in: look with `ls -ld {shlex.quote(str(place))}`)"
    for each in filter(lambda each: _WORKSPACE.fullmatch(each.name), folder.iterdir()):
        try:
            read = inputfiles._dict(util.read_json(each, {"gone": "just now"}))
        except (OSError, ValueError, RecursionError):
            read = None
        if not read:
            return f"the note {each} cannot be read (make it readable, or delete it)"
    return ""


def write(run, over=False):
    """The note of this attempt. over: its commands are."""
    name, seen = str(run.state.get("compose_project") or ""), run.state.get("docker_seen") or {}
    folder = home(not over) if _WORKSPACE.fullmatch(name) else None
    if not folder:
        run.note_lost = run.note_lost or not over and bool(_WORKSPACE.fullmatch(name))
        return
    if not (folder / name).exists():
        if over or not seen or not run.docker_noted and not seen.get("used"):
            return
        with contextlib.suppress(OSError):
            for each in folder.iterdir():
                if each.name != ".gitignore" and time.time() - each.lstat().st_mtime > (7 if each.name.startswith(_GUARD) else _DAYS) * 86400:
                    remove(each)
    try:
        util.write_json(folder / name, {"theirs": [key for key in seen.get("theirs") or () if key not in (seen.get("met") or ())], "ours": seen.get("ours") or [], "late": bool(seen.get("late")), "over": over,
                                        "pid": os.getpid(), "started": worker_owner.process_start(os.getpid())[0], "at": util.now()})
    except OSError:
        run.note_lost = True


def of_all(run, reports):
    """Those of all attempts, by the name of the workspace. The reports beside this one's count where no note is. "same": they are of this very trial.
    The plan does not tell: a second trial file and a copy of the project write their own into it."""
    notes, folder, trial = {}, home(False), trial_key(run)
    out = os.path.dirname(run.spec["trial"].get("output_dir") or "")
    if (reports or not folder) and out and os.path.isdir(out):   # a fresh start has an output folder of its own
        for each in os.scandir(out):
            for i, (*_, state) in enumerate(inputfiles._attempts(each.path, every=True)):
                if seen := inputfiles._dict(state.get("docker_seen")):
                    notes[state.get("compose_project") or f"{each.path} {i}"] = {**seen, "over": True, "same": seen.get("trial") == trial}
    with contextlib.suppress(OSError):
        for name in filter(_WORKSPACE.fullmatch, os.listdir(folder) if folder else ()):
            with contextlib.suppress(OSError, ValueError):
                if note := inputfiles._dict(util.read_json(folder / name, {})):
                    notes[name] = {**note, "same": notes.get(name, {}).get("same"), **{of: [key for key in (note.get(of) if isinstance(note.get(of), list) else ()) if isinstance(key, str)] for of in ("theirs", "ours")}}
    return notes


def trial_key(run):
    from .docker_guard import _key   # it imports this module
    return _key("trial", *map(str, (run.spec["path"], run.spec["trial"]["id"], run.spec["trial"]["product"])))


def at_work(note):
    """The attempt of this note can have made what came after its first list."""
    return bool(note) and not note.get("over") and not note.get("late") and util.same_process(note)


def remove(folder):
    from .docker_guard import _remove   # it imports this module
    _remove(folder)


def tidy():
    """A trial without docker leaves nothing in the home."""
    folder = home(False)
    with contextlib.suppress(OSError):
        if folder and os.listdir(folder) == [".gitignore"]:
            (folder / ".gitignore").unlink()
            folder.rmdir()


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


def make_also(run, write_guard, name):
    """Writes the second folder: beside the notes, or in TMPDIR. Gives why it can lie in neither, "" when it lies there."""
    where = home(True)
    problem = ""
    for place in filter(None, (where and where / f"{_GUARD}{secrets.token_hex(5)}", Path(tempfile.gettempdir()) / f"{name}{secrets.token_hex(5)}")):
        if run.guard_also:
            remove(run.guard_also)
        run.guard_also = place
        try:
            place.mkdir(0o700)
            problem = write_guard(run, place, run.guard_folder)
        except OSError as exc:
            problem = str(exc)
        if not problem:
            return ""
    remove(run.guard_also)
    run.guard_also = None
    return f"in a second folder, which stays when the reports are deleted: {problem}"
