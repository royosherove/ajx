"""Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be set
where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each such variable of the shell that began it.
Which ones: those that the text of the commands and the sign-in table name; those that a settings file of the project sets, for the shell's value
stands before the file's; those whose value is an address. internal/runner/othershell.go is the same code."""

import os
from pathlib import Path

from . import given, inputfiles, payers, unrun_setup
from .util import env_name_matches

RIGHT = "touch -t 0203040506"   # what the person types when today's values are right: another date than unrun_setup.STAYS, one yes is not two
RIGHT_AT = 1015218360
KEPT_OUT = {"HOME", "USER", "TERM", "PATH", "PWD", "OLDPWD", "SHLVL", "_"}
_EACH_DAY = {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}   # told, not asked, beside _DAY: a new token each day
_DAY = "AWS_SESSION_TOKEN"


def _named(run, commands):
    """The variables of the shell that these commands and the sign-in table name; what the trial sets itself is compared by refuse_values."""
    return ({name for name in run._shell_names(commands) if not _set_here(run, name)} | payers.table_names(run.auth)) - KEPT_OUT


def _set_here(run, name):
    own = getattr(run.auth, "conf", None)
    own = own.get("env") if isinstance(own, dict) else None
    return any(name in (table or {}) for table in (run.spec.get("env"), run.cell.get("env"), own)) or env_name_matches(name, run.auth.unset())


def _kept_out(run, name):
    return name.startswith("AJX_") or name in payers.AGENT_KEYS | KEPT_OUT or _set_here(run, name)


def _key(run, create):
    return inputfiles.settings_key(Path(run.spec["path"]).resolve(), create)


def record(run):
    """Before the first command of an attempt."""
    commands = [*run.spec["teardown"], *(check for check in run.spec["verify"] if check.get("run"))]
    if not commands or not (key := _key(run, True)):
        run.state.pop("shell_values", None)
        return
    fixture = run.spec["task"].get("fixture_dir")
    names = _named(run, commands)
    files = {name: values for name, values in unrun_setup.settings_values(fixture).items() if not _kept_out(run, name)} if fixture and not run.environment_profile else {}
    names |= {*files, *_addresses(run)}
    # "unset": what is as if the variable was not set, the value that the file has too (direnv). The names in it are marks: a .env can have many, and
    # the reports are shared.
    run.state["shell_values"] = {"key": inputfiles.keyed_digest(key, "key"), "values": {name: _mark(key, name, os.environ[name]) for name in sorted(names) if name in os.environ},
                                 "unset": sorted({mark for name in names if name not in os.environ or {os.environ[name]} == files.get(name)
                                                  for mark in (_mark(key, name), *(_mark(key, name, value) for value in files.get(name, ()) if len(files[name]) == 1))})}


def _mark(key, name, value=None):
    return inputfiles.keyed_digest(key, name if value is None else name + "\0" + value)[:16]


def _addresses(run):
    return () if run.environment_profile else [name for name, value in os.environ.items() if unrun_setup._ADDRESS.match(value) and not _kept_out(run, name)]


def others(run, cleans, checks):
    """({name: how it differs}, those of them that are told and not asked) for what is due now; None in place of the first when nobody can tell: an older
    ajx began the attempt, or the key is gone. checks: the shell checks that are due."""
    saved, key = run.state.get("shell_values"), _key(run, False)
    if not isinstance(saved, dict) or "unset" not in saved or not key or saved.get("key") != inputfiles.keyed_digest(key, "key"):
        return None, set()
    workspace = where(run)
    named = _named(run, [*(run.spec["teardown"] if cleans else ()), *checks])
    reaches = not run.environment_profile and (cleans and not unrun_setup.only_its_own(run.spec, run.cell, workspace)
                                               or any(unrun_setup.check_reaches(run.spec, run.cell, workspace, check) for check in checks))
    was, unset, out = saved.get("values") or {}, saved["unset"], {}
    for name, mark in was.items():
        if name in named or reaches:
            if name not in os.environ:
                if _mark(key, name) in unset:
                    continue
                out[name] = "is not set, and was when this attempt began"
            elif mark != _mark(key, name, os.environ[name]):
                out[name] = "has another value than when this attempt began"
    led = set(_addresses(run)) if reaches else ()
    for name in os.environ:
        if name not in was and (name in led or (name in named or reaches) and _mark(key, name) in unset) and _mark(key, name, os.environ[name]) not in unset:
            out[name] = "is set, and was not when this attempt began"
    told = {_DAY, *_EACH_DAY} & set(out) if _DAY in {*was, *out} else set()
    return out, told


def right(run):
    """The person says that today's values are right for what is due."""
    return unrun_setup.touched(where(run), RIGHT_AT)


def where(run):
    return str((run.state.get("archived") or {}).get("workspace") or (run.state.get("paths") or {}).get("workspace") or "/nowhere")


def accept(run):
    """What the person said holds for these values alone."""
    if right(run):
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
    own = unrun_setup.settings_values(workspace)
    return [name for name in names if name not in own]
