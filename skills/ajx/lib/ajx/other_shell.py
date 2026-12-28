"""Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be set
where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each such variable of the shell that began it.
Which ones: those that the text of the commands and the sign-in table name; those that a settings file of the project sets, for the shell's value
stands before the file's; those whose value is an address; and a few that tools read by themselves. internal/runner/othershell.go is the same code."""

import os
import shlex
from pathlib import Path

from . import given, inputfiles, payers, unrun_setup
from .util import env_name_matches

RIGHT = "touch -t 0203040506"   # what the person types when today's values are right: another date than unrun_setup.STAYS, one yes is not two
RIGHT_AT = 1015218360
_KEPT_OUT = payers.AGENT_KEYS | {"HOME", "USER", "TERM", "PATH", "PWD", "OLDPWD", "SHLVL", "_"}
_EACH_DAY = {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}   # told, not asked, beside _DAY: a new token each day
_DAY = "AWS_SESSION_TOKEN"
_TOOLS = {"AWS_PROFILE", "DOCKER_CONTEXT", "DOCKER_HOST", "KUBECONFIG", "MYSQL_HOST", "PGDATABASE", "PGHOST", "PGPORT", "PGSERVICE"}


def named(run, commands):
    """The variables of the shell that these commands and the sign-in table name. What the trial sets itself is compared by refuse_values."""
    return ({name for name in run._shell_names(commands) if not _set_here(run, name)} | payers.table_names(run.auth)) - _KEPT_OUT


def _set_here(run, name):
    own = getattr(run.auth, "conf", None)
    own = own.get("env") if isinstance(own, dict) else None
    return any(name in (table or {}) for table in (run.spec.get("env"), run.cell.get("env"), own)) or env_name_matches(name, run.auth.unset())


def _leading(run, names=()):
    """These, and the others of the shell that lead somewhere though nothing of the trial names them."""
    if run.environment_profile:
        return set()
    names = {*names, *_TOOLS, *(name for name, value in os.environ.items() if unrun_setup._ADDRESS.match(value) and not value.startswith("unix:"))}
    return {name for name in names - _KEPT_OUT if not name.startswith("AJX_") and not _set_here(run, name)}


def _key(run, create):
    return inputfiles.settings_key(Path(run.spec["path"]).resolve(), create)


def _mark(key, name, value=None):
    return inputfiles.keyed_digest(key, name if value is None else name + "\0" + value)[:16]


def record(run):
    """Before the first command of an attempt."""
    commands = [*run.spec["teardown"], *(check for check in run.spec["verify"] if check.get("run"))]
    if not commands or not (key := _key(run, True)):
        run.state.pop("shell_values", None)
        return
    fixture = run.spec["task"].get("fixture_dir")
    names = named(run, commands) | _leading(run, unrun_setup.settings_names(fixture) if fixture else ())
    # The names of those that were not set are marks too: a .env can have many, and the reports are shared.
    run.state["shell_values"] = {"key": inputfiles.keyed_digest(key, "key"), "values": {name: _mark(key, name, os.environ[name]) for name in sorted(names) if name in os.environ},
                                 "unset": sorted(_mark(key, name) for name in names if name not in os.environ)}


def others(run, cleans, checks):
    """({name: how it differs}, those of them that are told and not asked) for what is due now; None in place of the first when nobody can tell: an older
    ajx began the attempt, or the key is gone. checks: the shell checks that are due."""
    saved, key = run.state.get("shell_values"), _key(run, False)
    if not isinstance(saved, dict) or "unset" not in saved or not key or saved.get("key") != inputfiles.keyed_digest(key, "key"):
        return None, set()
    reaches = not run.environment_profile and (cleans or any(unrun_setup.check_reaches(run.spec, run.cell, where(run), check) for check in checks))
    due, leading = named(run, [*(run.spec["teardown"] if cleans else ()), *checks]), _leading(run) if reaches else ()
    was, unset, out = saved.get("values") or {}, saved["unset"], {}
    for name, mark in was.items():
        if name in due or reaches:
            if name not in os.environ:
                out[name] = "is not set, and was when this attempt began"
            elif mark != _mark(key, name, os.environ[name]):
                out[name] = "has another value than when this attempt began"
    for name in os.environ:
        if name not in was and (name in leading or (name in due or reaches) and _mark(key, name) in unset):
            out[name] = "is set, and was not when this attempt began"
    return out, {_DAY, *_EACH_DAY} & set(out) if _DAY in {*was, *out} else set()


def where(run):
    return str((run.state.get("archived") or {}).get("workspace") or (run.state.get("paths") or {}).get("workspace") or "/nowhere")


def asks(run, cleans, checks):
    """Why what is due waits for the person, "" when it does not. Without its folder no command runs."""
    found, told = others(run, cleans, checks)
    said = [f"{name} {how}" for name, how in sorted((found or {}).items()) if name not in told]
    if not said or not os.path.isdir(where(run)) or unrun_setup.touched(where(run), RIGHT_AT):
        return ""
    return (f"{'; '.join(said)}. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it was then. "
            f"If it is right as it is today, first type `{RIGHT} {shlex.quote(where(run))}`")


def accept(run):
    """What the person said holds for these values alone."""
    if unrun_setup.touched(where(run), RIGHT_AT):
        os.utime(where(run))
        record(run)
        run.save()


def keys_missing(run, ctx, check):
    """The agent's own keys that the attempt began with and this shell does not have, for a check that failed: the product can need the same one.
    They hold no cleanup. Not for a check that only reads, nor when the check never gets the key, or the workspace has its own."""
    names = [name for name in given.gone(run) if name in payers.AGENT_KEYS and not os.environ.get(name, "").strip() and not env_name_matches(name, ctx.get("unset_env") or ())]
    workspace = str(ctx["workspace"])
    if not names or not unrun_setup.check_reaches(run.spec, run.cell, workspace, check):
        return []
    own = unrun_setup.settings_names(workspace)
    return [name for name in names if name not in own]
