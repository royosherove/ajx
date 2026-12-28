"""Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be set
where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each variable of the shell that began it. One counts
when the text of the commands, the sign-in table or any text file of the project has its name, when its value is an address, or when a tool reads it by
itself. internal/runner/othershell.go is the same code."""

import os
import shlex
import time
from pathlib import Path

from . import given, inputfiles, payers, unrun_setup
from .util import env_name_matches

# What another terminal, or the next step of a CI job, has of its own.
_KEPT_OUT = ("HOME", "USER", "LOGNAME", "HOSTNAME", "SHELL", "TERM*", "PATH", "PWD", "OLDPWD", "SHLVL", "_", "TMPDIR", "TMP", "TEMP", "EDITOR", "VISUAL", "PAGER", "LANG", "LC_*", "COLUMNS", "LINES",
             "DISPLAY", "SSH_AGENT_PID", "SSH_ASKPASS", "SSH_AUTH_SOCK", "SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "XDG_*", "CI", "DEBUG", "NO_COLOR", "FORCE_COLOR", "COLORTERM", "ALL_PROXY", "FTP_PROXY",
             "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "RSYNC_PROXY", "all_proxy", "ftp_proxy", "http_proxy", "https_proxy", "no_proxy", "VIRTUAL_ENV*", "CONDA_*", "BASH_ENV", "TMUX*", "NVIM*", "INIT_CWD",
             "JAVA_HOME", "CLAUDE_PROJECT_DIR", "RUNNER_*", "GITHUB_ACTION*", "GITHUB_ENV", "GITHUB_JOB", "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_RUN_*", "GITHUB_SHA", "GITHUB_STEP_SUMMARY", "COMPOSE_PROJECT_NAME", "AJX_*",   # ajx gives the last two
             *payers.AGENT_KEYS)
_EACH_DAY = {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}   # told, not asked, beside _DAY: a new token each day
_DAY = "AWS_SESSION_TOKEN"
# Read by a tool or a framework itself: the project does not have to name them.
_TOOLS = ("APP_ENV", "ASPNETCORE_ENVIRONMENT", "AWS_DEFAULT_REGION", "AWS_ENDPOINT_URL*", "AWS_PROFILE", "AWS_REGION", "CLOUDSDK_*", "COMPOSE_FILE", "DJANGO_SETTINGS_MODULE",
          "DOCKER_CONTEXT", "DOCKER_HOST", "DOTNET_ENVIRONMENT", "GOOGLE_CLOUD_PROJECT", "KUBECONFIG", "MIX_ENV", "MYSQL_*", "NODE_ENV", "PG*", "PULUMI_STACK", "RACK_ENV", "RAILS_ENV", "REDISCLI_*",
          "SPRING_PROFILES_ACTIVE", "TF_*")
_RIGHT = 1015218360   # 2002-03-04: the touch that says that today's values are right is a minute from here on. unrun_setup.STAYS is in 2001: one yes is not two


def named(run, commands):
    """The variables of the shell that these commands and the sign-in table name. What the trial sets itself is compared by refuse_values."""
    return {name for name in {*run._shell_names(commands), *payers.table_names(run.auth)} if not _kept_out(run, name)}


def _kept_out(run, name):
    own = getattr(run.auth, "conf", None)
    own = own.get("env") if isinstance(own, dict) else None
    return env_name_matches(name, _KEPT_OUT) or name not in payers.table_names(run.auth) and (
        any(name in (table or {}) for table in (run.spec.get("env"), run.cell.get("env"), own)) or env_name_matches(name, run.auth.unset()))


def _leading(run, names, workspace):
    """Those of these that lead somewhere though no command names them."""
    if run.environment_profile:
        return set()
    sure = {name for name in names if env_name_matches(name, _TOOLS) or unrun_setup._ADDRESS.match(os.environ.get(name, "")) and "unix:" not in os.environ[name]}
    return sure | unrun_setup.mentions(str(Path(run.spec["path"]).resolve().parent), [folder for folder in (run.spec["task"].get("fixture_dir"), workspace) if folder], names - sure)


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
    names = {name for name in os.environ if not _kept_out(run, name)}
    leads = names & (named(run, commands) | _leading(run, names, workspace))
    # The names of the others are marks too: the reports are shared.
    run.state["shell_values"] = {"key": inputfiles.keyed_digest(key, "key"), "values": {name: _mark(key, name, os.environ[name]) for name in sorted(leads)},
                                 "others": {_mark(key, name): _mark(key, name, os.environ[name]) for name in names - leads}}


def others(run, cleans, checks):
    """({name: how it differs}, those of them that are told and not asked) for what is due now; None in place of the first when nobody can tell: an older
    ajx began the attempt, or the key is gone. checks: the shell checks that are due."""
    saved, key = run.state.get("shell_values"), _key(run, False)
    if not isinstance(saved, dict) or "others" not in saved or not key or saved.get("key") != inputfiles.keyed_digest(key, "key"):
        return None, set()
    reaches = not run.environment_profile and (cleans or any(unrun_setup.check_reaches(run.spec, run.cell, where(run), check) for check in checks))
    due, leads, out = named(run, [*(run.spec["teardown"] if cleans else ()), *checks]), saved.get("values") or {}, {}
    for name in {*leads, *due, *(os.environ if reaches else ())}:
        was, now = leads.get(name) or saved["others"].get(_mark(key, name)), _mark(key, name, os.environ[name]) if name in os.environ else None
        if was != now and (reaches or name in due) and not _kept_out(run, name):
            out[name] = "is not set, and was when this attempt began" if not now else "has another value than when this attempt began" if was else "is set, and was not when this attempt began"
    if more := {*out} - {*leads} - due:
        more -= _leading(run, more, where(run))
    out = {name: how for name, how in out.items() if name not in more}
    return out, {_DAY, *_EACH_DAY} & set(out) if _DAY in {*leads, *out} else set()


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
    said = [f"{name} {found[name]}" for name in asked]
    today = date(_RIGHT + 60 * (int(inputfiles.keyed_digest(key, "\n".join([*said, *(os.environ.get(name, "") for name in asked)]))[:8], 16) % 400_000))
    if date(os.stat(where(run)).st_mtime) == today:
        run.said_right = True
        return ""
    return (f"{'; '.join(said)}. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it "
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
    if not names or not any(name in check.get("run", "") for name in names) and not unrun_setup.check_reaches(run.spec, run.cell, workspace, check):
        return []
    own = unrun_setup.own_keys(workspace)
    return [name for name in names if name not in own]
