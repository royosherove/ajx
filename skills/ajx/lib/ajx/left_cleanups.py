"""Cleanups that a restart, or run again in a fresh folder, left unconfirmed in another output folder. Nothing else on
the page looks at a folder that is not the trial's, so it shows these until they are confirmed. The Go console has the
same rules (internal/console/left_cleanups.go)."""

import contextlib
import os
import shlex
from pathlib import Path

from . import leftover, owner, project_files, spec as specmod, util


def in_folder(trial, out, state_of):
    """The attempts in out whose cleanup is not confirmed: why, the step that comes first (a line of it that begins with two
    spaces is a command), and the command that goes on with it. That one names its folder, so it means these attempts
    whatever the trial file names by then."""
    left, spec = [], None
    try:
        runs = project_files.attempts_of(out)
    except (OSError, ValueError):   # ValueError: a name that no file can have
        return left
    for name, run in runs:
        try:
            why, again = project_files.cleanup_left_in(out, run, state_of(run))
        except Exception:  # noqa: BLE001 - a damaged record of a folder that was left never stops the page
            why, again = f"what {run / 'state.json'} records cannot be read, so its cleanup is not known", ""
        if not why:
            continue

        def named(text, run_id=name):
            text = specmod.name_output({"trial": {"output_dir": str(out)}, "_own_output_dir": "?"}, text)
            return text.removesuffix(".").replace("<trial>", shlex.quote(str(trial))).replace("<attempt>", run_id)
        first = ""
        if again and " --cleaned-by-hand" not in again:
            with contextlib.suppress(Exception):   # the command says what is wrong with the trial file
                if spec is None:
                    spec = specmod.load(trial, cleanup_only=True)
                    spec["trial"]["output_dir"] = str(out)
                    owner.note(spec)
                first = leftover.before_cleanup(spec, name).removeprefix(f"{name}: ")
        left.append({"id": name, "why": named(why), "first": named(first), "command": named(again)})
    return left


def way(trial, out):
    """How the journal names a folder that is left: by its way from the trial's folder when it lies in there, so that it is
    found after both were moved, and a copy names its own."""
    out, home = Path(out), Path(trial).parent
    return str(out.relative_to(home) if out.is_relative_to(home) else out)


def _anothers(trial, out):
    """The attempts in out are those of another trial file here, which shares the journal."""
    try:
        file = Path(util.read_json(Path(out) / "matrix-plan.json", {})["trial_file"]).name
        return file != Path(trial).name and (Path(trial).parent / file).is_file()
    except (OSError, ValueError, KeyError, TypeError):
        return False


def folders(trial, out, entries, state_of):
    """The output folders that a restart, a fresh folder or a killed ajx left with such attempts."""
    left, seen = [], {"", str(out)}
    named = [e.get("from") for e in entries if e.get("kind") in ("fresh_output", "restart_requested")]
    named = [os.path.normpath(Path(trial).parent / folder) for folder in named if folder and isinstance(folder, str)]
    killed = project_files.killed_elsewhere(trial, out)
    for folder in named + killed:
        if folder in seen or folder in killed and project_files.renamed_from(folder):   # the commands need its old path: not_back says how
            continue
        seen.add(folder)
        if (attempts := in_folder(trial, folder, state_of)) and not _anothers(trial, folder):
            left.append({"dir": folder, "attempts": attempts})
    return left


def says(trial, out, state_of):
    ids = [a["id"] for a in in_folder(trial, out, state_of)]
    named = ", ".join(ids[:6]) + (f" and {len(ids) - 6} more" if len(ids) > 6 else "")
    return f"Not confirmed: the cleanup of {named} in {out}. Why, and how to finish it: ajx status {shlex.quote(str(out))}\n" if ids else ""


def tell_logs(folder, left, said, entries, finished):
    """The commands that a run in the folder left printed name no folder, so they act on the fresh one from now on. Its log says so
    at its end, once its own last line was read (_finish_job)."""
    logs, since = [], []   # since: of runs in the folder after it
    for e in entries:
        if e.get("kind") == "fresh_output":
            logs, since = since if e.get("from") == left else logs, []
        elif e.get("kind") == "job_started" and e.get("n") in finished and e.get("log"):
            since.append(Path(str(e["log"])).name)
    for name in logs if said else ():
        with contextlib.suppress(OSError), open(folder / name, "r+", encoding="utf-8") as log:
            log.seek(0, 2)
            log.write(f"\nThe trial file names a fresh output folder now, and the commands above act on that one. {said}")
