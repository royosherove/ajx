"""Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be set
where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each such variable of the shell that began it:
those that the text of the commands and the sign-in table name, that the project gives or reads, whose value is an address, and a few that tools
read by themselves. internal/runner/othershell.go is the same code."""

import os
import shlex
import time
from pathlib import Path

from . import given, inputfiles, payers, unrun_setup
from .util import env_name_matches

# What another terminal, or the next step of a CI job, has of its own.
_KEPT_OUT = ("HOME", "USER", "LOGNAME", "HOSTNAME", "SHELL", "TERM*", "PATH", "PWD", "OLDPWD", "SHLVL", "_", "TMPDIR", "TMP", "TEMP", "EDITOR", "VISUAL", "PAGER", "LANG", "LC_*", "COLUMNS", "LINES",
             "DISPLAY", "SSH_*", "XDG_*", "CI", "DEBUG", "NO_COLOR", "FORCE_COLOR", "ALL_PROXY", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "all_proxy", "http_proxy", "https_proxy", "no_proxy", "RUNNER_*",
             "GITHUB_ACTION*", "GITHUB_ENV", "GITHUB_JOB", "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_RUN_*", "GITHUB_STEP_SUMMARY", "AJX_*", *payers.AGENT_KEYS)
_EACH_DAY = {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}   # told, not asked, beside _DAY: a new token each day
_DAY = "AWS_SESSION_TOKEN"
_TOOLS = ("AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_REGION", "DOCKER_CONTEXT", "DOCKER_HOST", "KUBECONFIG", "MYSQL_HOST", "PGDATABASE", "PGHOST", "PGPORT", "PGSERVICE", "TF_*")
_RIGHT = 1015218360   # 2002-03-04: the touch that says that today's values are right is a minute from here on. unrun_setup.STAYS is in 2001: one yes is not two


def named(run, commands):
    """The variables of the shell that these commands and the sign-in table name. What the trial sets itself is compared by refuse_values."""
    return {name for name in {name for name in run._shell_names(commands) if not _set_here(run, name)} | payers.table_names(run.auth) if not env_name_matches(name, _KEPT_OUT)}


def _set_here(run, name):
    own = getattr(run.auth, "conf", None)
    own = own.get("env") if isinstance(own, dict) else None
    return any(name in (table or {}) for table in (run.spec.get("env"), run.cell.get("env"), own)) or env_name_matches(name, run.auth.unset())


def _leading(run, names=()):
    """These, and the others of the shell that lead somewhere though nothing of the trial names them."""
    if run.environment_profile:
        return set()
    names = {*names, *(name for name in _TOOLS if name[-1] != "*"), *(name for name, value in os.environ.items() if name.endswith("_ENV") or env_name_matches(name, _TOOLS)
                                                                     or unrun_setup._ADDRESS.match(value) and "unix:" not in value)}
    return {name for name in names if not env_name_matches(name, _KEPT_OUT) and not _set_here(run, name)}


def _key(run, create):
    return inputfiles.settings_key(Path(run.spec["path"]).resolve(), create)


def _mark(key, name, value=None):
    return inputfiles.keyed_digest(key, name if value is None else name + "\0" + value)[:16]


def record(run, workspace=None):
    """Before the first command of an attempt, and after its [[setup]] commands."""
    commands = [*run.spec["teardown"], *(check for check in run.spec["verify"] if check.get("run"))]
    if not commands or not (key := _key(run, True)):
        run.state.pop("shell_values", None)
        return
    folders = [folder for folder in (run.spec["task"].get("fixture_dir"), workspace) if folder and not run.environment_profile]
    names = named(run, commands) | _leading(run, {name for folder in folders for name in unrun_setup.env_names(folder)})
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
    """Why what is due waits for the person, "" when it does not. Without its folder no command runs. The date in the printed touch is made from today's
    values: typed for one value, it says nothing of another."""
    found, told = others(run, cleans, checks)
    asked = sorted(set(found or ()) - told)
    if not asked or not os.path.isdir(where(run)):
        return ""
    key, date = _key(run, False), lambda seconds: time.strftime("%y%m%d%H%M", time.localtime(seconds))
    today = date(_RIGHT + 60 * (int(inputfiles.keyed_digest(key, "\n".join(_mark(key, name, os.environ.get(name)) for name in asked))[:8], 16) % 400_000))
    if date(os.stat(where(run)).st_mtime) == today:
        run.said_right = True
        return ""
    return (f"{'; '.join(f'{name} {found[name]}' for name in asked)}. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it "
            f"was then. If it is right as it is today, first type `touch -t {today} {shlex.quote(where(run))}`")


def accept(run):
    """What the person said is used up, and today's values are those of the attempt."""
    if getattr(run, "said_right", False):
        os.utime(where(run))
        record(run, where(run))
        run.save()


def keys_missing(run, ctx, check):
    """The agent's own keys that the attempt began with and this shell does not have, for a check that failed: the product can need the same one.
    They hold no cleanup. Not for a check that only reads, nor when the check never gets the key, or the workspace has its own."""
    names = [name for name in given.gone(run) if name in payers.AGENT_KEYS and not os.environ.get(name, "").strip() and not env_name_matches(name, ctx.get("unset_env") or ())]
    workspace = str(ctx["workspace"])
    if not names or not unrun_setup.check_reaches(run.spec, run.cell, workspace, check):
        return []
    own = unrun_setup.own_keys(workspace)
    return [name for name in names if name not in own]
