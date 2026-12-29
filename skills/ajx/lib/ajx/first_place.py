"""Where a check or a cleanup that is still owed runs once the workspace is in the reports.

The archive puts the workspace into the reports, as <run folder>/workspace. That folder has another name than the first one,
and it lies in the person's project: docker compose, npm, cargo and others take their project from the name of the folder or
from the folders above it, and would work on the person's own things. So no command of a trial runs there. What is owed runs
at the first place of the workspace, when the person has put the files back there: ajx names the command, and moves, copies
and removes nothing itself. (Go: internal/runner/firstplace.go.)"""
import os
import shlex
import stat
from contextlib import contextmanager, suppress

from . import closed_folder, root_inside
from . import spec as specmod

_ENDED = ("done", "error", "interrupted")


def saved_apart(run):
    """The workspace is in the reports, and not where the worker had it."""
    saved = (run.state.get("archived") or {}).get("workspace")
    return bool(saved) and saved != (run.state.get("paths") or {}).get("workspace")


def their_folder(state):
    """The worker's files are in the reports, and what is at their first place is not the original that ajx could not remove
    then ("workspace_left"). So the person made it, or ajx cannot tell, and no command of ajx takes, changes or removes it."""
    home, saved = ((state.get(key) or {}).get("workspace") for key in ("paths", "archived"))
    if not home or not saved or saved == home or os.path.islink(home) or not os.path.isdir(home):
        return False
    return (state.get("workspace_left") or {}) != _mark(home)


def _mark(folder):
    info = os.stat(folder)
    return {"dev": str(info.st_dev), "ino": str(info.st_ino)}


def around(run):
    """What of the person's the first place of the workspace lies in. No new attempt starts below what stops there
    (root_inside), and no command of one that an older ajx made. One of this ajx was asked before it began: there only a
    compose file that came later counts."""
    home = (run.state.get("paths") or {}).get("workspace") or ""
    if run.copied or not home:
        return root_inside.Place()
    saved = (run.state.get("archived") or {}).get("workspace")
    return root_inside.place_inside(run.spec, run.environment_profile, home, saved, run.state.get("root_asked") is True)


def in_project(run):
    return around(run).project


def asks_command(run, first):
    """A check runs a command of the trial (or a plugin, which can). first: the recorded checks, where one with a verdict is
    not asked again."""
    return any(starts_command(run, check) for check in still_asked(run, first))


def starts_command(run, check):
    return check["type"] not in ("file_exists", "http") and not run._needs_released(check)


def still_asked(run, first):
    return [check for i, check in enumerate(run.spec["verify"]) if not first or first[i].get("auth_errors") or first[i].get("not_made") or first[i].get("left_running")]


def confirmed(run):
    """The cleanup is confirmed, the trial has no command that this attempt never ran, and no preflight has made something
    since (of_earlier)."""
    done = run.state.get("teardown") or {}
    return done.get("status") == "ok" and not done.get("of_earlier") and run._all_ran()


def saved_there(run):
    return os.path.exists((run.state.get("archived") or {}).get("workspace") or (run.state.get("paths") or {}).get("workspace") or "")


def _command_gone(run, cmd):
    """The teardown command ran inside an environment that is gone. One that only waits for its teardown is there; and in the
    person's project the cleanup is theirs in any case."""
    return run._needs_released(cmd) and (run.state.get("environment_cleanup") or {}).get("confirmed") is True and not in_project(run)


def cleanup_stages(state):
    first = "verify," if state.get("checks_wait") else ""   # they are asked before the cleanup takes their world away
    return first + ("teardown,release,render,archive" if state.get("environment") else "teardown,render")


def by_hand_way(run):
    """The command with which the person says that the cleanup is done."""
    return specmod.name_output(run.spec, f"`ajx run <trial> --runs {run.run_id} --stages {cleanup_stages(run.state)} --cleaned-by-hand`")


def left_to_person(run):
    """The way on for the owed cleanup of an attempt whose folder lies in the person's project, as it follows "cleanup not
    confirmed"; "" for every other attempt."""
    return (f". Its folder lies inside {in_project(run)}, where ajx starts no cleanup."
            + _or_by_hand(_move(run), by_hand_way(run))) if in_project(run) and cleans_with_command(run) else ""


def before_cleanup(run):
    """The step that comes before the named cleanup of an attempt, which is refused until then; "" when it runs at once."""
    stages = ("teardown", "release", "render", "archive") if run.state.get("environment") else ("teardown", "render")
    try:
        run.refuse_values(stages)
        why = must_put_back(run, stages)
    except specmod.SpecError as exc:   # refused first
        why = str(exc)
    return why.replace("its cleanup was not run", "its cleanup does not run now", 1)


def cleans_with_command(run):
    """A teardown now runs a command on this machine."""
    profile = run.environment_profile
    return not (run.cleaned_by_hand or run._teardown_settled() or run._nothing_started() or run._asks_docker_only()) and any(
        not _command_gone(run, cmd) and (not profile or profile["backend"] == "local" or cmd.get("location") != "environment")
        for cmd in run.spec["teardown"])


def owed(run, stages):
    """(the checks, the cleanup): what these stages (none: a plain run) would run with commands of the trial, of an attempt
    whose files are in the reports."""
    stages = stages or ()
    project = in_project(run)
    if not saved_apart(run) and not project or any(stage in stages and run.status(stage) in _ENDED for stage in ("prepare", "execute")):
        return False, False   # such stages pass over a finished attempt
    cleans = run._teardown_runs(stages) and cleans_with_command(run) and not (confirmed(run) and (project or not at_first_place(run)))
    asks = run._checks_run(stages) and not run._checks_refused() and asks_command(run, run._check_again()[0]) \
        and not (run.state.get("execute") or {}).get("runner_problem") and saved_there(run)
    return bool(asks), bool(cleans)


def _move(run):
    """The first way on, when nothing but files that can be moved stops the commands."""
    files = around(run).movable
    return f" Move {files} away and run the same command again." if files else ""


def _or_by_hand(ways, by_hand):
    """Adds the last way on, for an owed cleanup, to the other ones."""
    return f"{ways} {'Or remove' if ways else 'Remove'} yourself what the task made, and say so (no teardown runs then): {by_hand}" if by_hand else ways


def put_back(run, stages):
    """Why these stages (none: a plain run) must wait until the person has put the files of the workspace back at their first
    place, and with which command; "": they need not. Returns (text, the checks wait, the cleanup waits)."""
    asks, cleans = owed(run, stages)
    if not cleans and not asks:
        return "", False, False
    saved, home = (run.state.get("archived") or {}).get("workspace"), (run.state.get("paths") or {}).get("workspace") or ""
    project = in_project(run)
    files = around(run).files
    if not run.copied and not project and at_first_place(run):
        return "", False, False
    what = "its checks were not asked and its cleanup was not run" if cleans and asks else \
        "its cleanup was not run" if cleans else "its checks were not asked"
    why = (f"{run.run_id}: {what}. The worker's files are in the reports now ({saved}), and a command that runs there can reach your own "
           "things: the folder has another name, and tools like docker compose or npm look in the folders above it. ")
    by_hand = by_hand_way(run) if cleans else ""
    verdict = " For a verdict elsewhere use a new output_dir and another workspace_root." if asks else ""
    if not saved_apart(run):
        return (f"{run.run_id}: {what}. The attempt has its folder ({home}) inside {project}, where a command can reach your own things: "
                "tools like docker compose or npm look in the folders above it. So ajx runs none there." + _or_by_hand(_move(run) + verdict, by_hand)), asks, cleans
    if run.copied:
        return why + ("This is a copy, and the first place of the files belongs to the folder it was copied from: ask there, or use a new "
                      f'output_dir. Only if this folder took its place: set "place" to "here" in {run.state_path} and run again'), asks, cleans
    if not home or os.path.dirname(home) == home:
        return why + "Their first place is not on record, so ajx cannot name it." + _or_by_hand(" For a verdict use a new output_dir.", by_hand), asks, cleans
    if project:
        return why + (f"Their first place ({home}) is inside {project}, so a command there can reach them too, and ajx runs none.") + _or_by_hand(_move(run) + verdict, by_hand), asks, cleans
    if _anothers(run, home):
        return (why + f"The folder at their first place ({home}) belongs to another user of this machine, or a container gave it away, so ajx runs nothing there."
                + _or_by_hand(" When its owner or root has removed it, run the same command again: ajx then names the command that puts the "
                              f"files back. If the folder is yours, `sudo chown {_person(run)} {shlex.quote(home)}` gives it back to you." + verdict, by_hand)), asks, cleans
    if files:
        why += f"Look first: their first place is inside {files}. When a project of yours is among them, a command there can reach it too. "
    return (why + _not_used(run, home, saved) + f"Put them back at their first place with this command, then try again:\n  {back_command(saved, home, (run.state.get('paths') or {}).get('workspace_parent') or '')}\n"
            + _or_by_hand("ajx works there then, and leaves that folder to you.", by_hand)), asks, cleans


def _free_name(home):
    n = 1
    while os.path.lexists(f"{home}.old-{n}"):
        n += 1
    return f"{home}.old-{n}"


def _not_used(run, home, saved):
    """Why a folder at the first place does not do, and what the command does with it."""
    if os.path.islink(home) or not os.path.isdir(home):
        return ""
    if (run.state.get("first_place") or {}).get("ino") == str(os.stat(home).st_ino):
        why = "it has fewer files than the last command left there"
    else:
        why = (f"{_lacks(home, saved)} is missing there, or is not as it was saved (a copy that was cut looks the same; a change of yours counts "
               "after the first try there)")
    return f"The folder that is there now is not used: {why}. The command renames it to {_free_name(home)}, with all that is in it. "


def back_command(saved, home, parent=""):
    """Puts the files back, closed to other users of the machine from the first moment to the last. It never writes into a
    folder that is there: another user can have made it. parent: the folder of ajx that keeps others out, "" when there is
    none (see Run._make_workspace_parent)."""
    quote, first = shlex.quote, ""
    if os.path.islink(home):   # by an older ajx that was killed
        first = f"rm {quote(home)} && "
    elif os.path.lexists(home):
        first = f"mv {quote(home)} {quote(_free_name(home))} && "
    above, folder = "", os.path.dirname(home)
    while folder != os.path.dirname(folder) and not (closed_folder.own(folder) if folder == parent else os.path.exists(folder)):
        above = f"mkdir -m {'700' if folder == parent else '755'} {quote(folder)} && {above}"
        folder = os.path.dirname(folder)
    first += f"{above}mkdir -m 700 {quote(home)}"
    if not os.path.isdir(saved):
        return first
    sudo = "" if _readable(saved) else "sudo "
    if not parent or os.path.exists(parent) and os.stat(parent).st_mode & 0o007:
        # "cp -a saved/." would give its mode and group to the new folder
        return f"""{first} && {sudo}find {quote(saved)} -mindepth 1 -maxdepth 1 -exec sh -c 'cp -a "$@" "$0"' {quote(home)}/ {{}} +"""
    return f"{first} && {sudo}cp -a {quote(saved)}/. {quote(home)}/"


def _readable(folder):
    """False when a container's user made something in there that the person cannot copy."""
    closed = []
    for root, _, files in os.walk(folder, onerror=closed.append):
        for name in files:
            path = os.path.join(root, name)
            if stat.S_ISREG(os.lstat(path).st_mode):
                try:
                    os.close(os.open(path, os.O_RDONLY | os.O_NOFOLLOW))
                except OSError:
                    return False
    return not closed


def at_first_place(run):
    """A real folder is there that holds all that the reports have of the workspace. Once it was used, it is known by its
    inode, and must not have fewer files than the last command left (a cleaner of temporary folders takes old ones)."""
    home = (run.state.get("paths") or {}).get("workspace") or ""
    try:
        info = os.lstat(home)
    except OSError:
        return False
    if not stat.S_ISDIR(info.st_mode):
        return False
    known = run.state.get("first_place") or {}
    if known.get("ino") == str(info.st_ino) and known.get("dev") == str(info.st_dev):
        return known.get("entries") is None or _entries(home) >= known["entries"]
    saved = run.state["archived"]["workspace"]
    return not _anothers(run, home) and (not os.path.exists(saved) or not _lacks(home, saved))


def _anothers(run, home):
    """The folder at the first place is another user's. A closed folder of ajx around it lets nobody do that. The original,
    and a folder where commands ran, can have been given away by a container (chown): these are known by their inode."""
    if run.state["paths"].get("workspace_parent") or os.path.islink(home) or not os.path.isdir(home) \
            or str(os.lstat(home).st_uid) in ("0", _person(run), str(os.stat(run.run_dir).st_uid)) or not their_folder(run.state):
        return False
    known = run.state.get("first_place") or {}
    return _mark(home) != {key: known.get(key) for key in ("dev", "ino")}


def _person(run):
    """The user number of the person, also when ajx runs with sudo."""
    return str(os.geteuid() or os.environ.get("SUDO_UID") or os.stat(run.run_dir).st_uid)


def _entries(folder):
    return 1 + sum(len(folders) + len(files) for _, folders, files in os.walk(folder))


def _lacks(src, old):
    """The first name under old that is not under src as the same kind of thing and as large; "": all are. What the person
    may not list is taken as copied: cp says when it was not."""
    try:
        was = os.lstat(old)
    except OSError:
        return src
    kind = stat.S_IFMT(was.st_mode)
    try:
        now = os.lstat(src)
    except OSError:
        return "" if kind in (stat.S_IFSOCK, stat.S_IFIFO) else src
    if stat.S_IFMT(now.st_mode) != kind or stat.S_ISREG(kind) and now.st_size != was.st_size:
        return src
    if not stat.S_ISDIR(kind):
        return ""
    try:
        names = sorted(os.listdir(old))
    except OSError:
        return ""
    return next(filter(None, (_lacks(os.path.join(src, name), os.path.join(old, name)) for name in names)), "")


def must_put_back(run, stages):
    """put_back for stages that stop here: those that were asked for by name and need a command of the trial. A plain run
    does what needs none, and so does a cleanup by hand."""
    why, asks, cleans = put_back(run, stages)
    return why if stages and (cleans or asks and "verify" in stages) else ""


def use(run, stages):
    """Let this run work in the folder that was put back. From then on it is the person's: no archive, of an older ajx either,
    takes it for the original and removes it. A plain run does what needs no command of the trial, and says at its end what
    waits."""
    if why := must_put_back(run, stages):
        raise specmod.SpecError(why)
    why, asks, cleans = put_back(run, stages)
    if why:
        run.waits, run.waiting = why, {"verify": asks, "teardown": cleans}
        return
    if not any(owed(run, stages)):
        return
    home = run.state["paths"]["workspace"]
    run._make_workspace_parent()
    owned = run.state.get("owned_paths")
    run.state["owned_paths"] = [path for path in (sorted(run.state["paths"].values()) if owned is None else owned) if path != home]
    _open(run, home)
    run.first_place = home
    run.save()


def _open(run, home):
    """A container of another user can need the folder open, as the first time. Without a closed folder around it that ends
    with Run._close_home, and where others can get to it ajx opens nothing."""
    mode, saved = stat.S_IMODE(os.stat(home).st_mode), run.state["archived"]["workspace"]
    if not run.state["paths"].get("workspace_parent"):
        run.state["first_place_mode"] = mode
        run.save()
        if closed_folder.admits(os.path.dirname(home))[1]:
            return
    with suppress(OSError):
        os.chmod(home, mode | (run.state.get("workspace_mode") or (stat.S_IMODE(os.stat(saved).st_mode) if os.path.exists(saved) else 0)))


@contextmanager
def for_checks(run):
    """With the saved files gone, a folder at the first place can serve a cleanup, but proves nothing about the work."""
    place = run.first_place
    if saved_apart(run) and not saved_there(run):
        run.first_place = ""
    try:
        yield
    finally:
        run.first_place = place


@contextmanager
def noted(run):
    """Note what the commands of a stage leave in the folder that was put back."""
    home = run.first_place
    if not home:
        yield
        return
    mark = _mark(home)
    run.state["first_place"] = mark   # no number: it can be cut
    run.state.pop("workspace_left", None)   # also when it is the original: it is the person's now
    run.save()
    try:
        yield
    finally:
        if os.path.isdir(home):
            run.state["first_place"] = {**mark, "entries": _entries(home)}
        run.save()
        run.log(f"[{run.run_id}] the commands ran in {home}, and what they wrote is there. ajx leaves that folder to you: delete it "
                "when you need it no more")


def never_in_reports(run, commands):
    """The last guard: a stage that would run a command of the trial in the reports, or in the person's project."""
    if commands and (not run.first_place and saved_apart(run) or in_project(run)):
        raise specmod.SpecError(put_back(run, ("verify", "teardown"))[0]
                                or "no command of the trial runs there; run the same command again")
