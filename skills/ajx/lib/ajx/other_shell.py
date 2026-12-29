"""Owed checks and cleanups in another shell: a variable that leads to a database or an account can be gone there, have another value, or be set
where it was not. Then the same command works on something else. The attempt keeps a keyed mark of each variable of the shell that began it, and each
difference counts, whatever its name: libraries join names (ConnectionStrings__Default, SHOP_DB_NAME), so no search in the project finds them all. Only
what a terminal sets anew by itself does not, unless a command names it (assets/another-terminal.json). internal/runner/othershell.go is the same code."""

import functools
import json
import os
import re
import shlex
import time
from pathlib import Path

from . import given, inputfiles, payers, unrun_setup
from .base import env_refs
from .util import SKILL_ROOT, env_name_matches

_LIST = json.loads((SKILL_ROOT / "assets" / "another-terminal.json").read_text(encoding="utf-8"))
_ANEW, _JOB, _NEVER = " ".join(_LIST["names"].values()).split(), _LIST["job"].split(), _LIST["never"].split()
# Told, not asked: temporary AWS keys and the token of a GitHub job are new each time.
_DAY = {"AWS_SESSION_TOKEN", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}
_EACH_DAY = {"AWS_SECURITY_TOKEN", "AWS_CREDENTIAL_EXPIRATION", "AWS_SESSION_EXPIRATION"}
_EACH_JOB = {"GITHUB_TOKEN", "GH_TOKEN"}
_RENEWED = {"CLAUDE_CODE_OAUTH_TOKEN", "CODEX_ACCESS_TOKEN"}   # short-lived, and only an agent signs in with them
_LEADS_ANYWAY = re.compile(r"(?:^|_)(?:DB|DATABASE|HOME)(?:_|$)")   # KIRO_HOME, KITTY_DB: no prefix of the list takes it
_NAMED = 6   # so many variables are named in a question


def address_names(checks):
    """The variables in the addresses of these checks. ajx itself fills them in, always from the shell."""
    return [name for check in checks if check.get("type") == "http" for name in env_refs(check["url"])]


def can_reach(check):
    """It can reach another place in another shell: a command, a plugin's check, an address with a variable in it."""
    return check.get("type") not in ("file_exists", "http") or bool(address_names([check]))


def named(run, commands):
    """The variables of the shell that these commands and the sign-in table name. What the trial sets itself is compared by refuse_values."""
    table = payers.table_names(run.auth) if any(cmd.get("type") != "http" for cmd in commands) else ()   # no sign-in reaches an address
    return {name for name in {*run._shell_names(commands), *table} if not _kept_out(run, name)}


def _kept_out(run, name):
    return _set_here(run, name) and name not in address_names(run.spec["verify"])   # no table reaches an address


def _set_here(run, name):
    own = getattr(run.auth, "conf", None)
    own = own.get("env") if isinstance(own, dict) else None
    return not name.isprintable() or env_name_matches(name, _NEVER) or name not in payers.table_names(run.auth) | payers.agents_own(run.spec)[1] and (
        any(name in (table or {}) for table in (run.spec.get("env"), run.cell.get("env"), own)) or env_name_matches(name, payers.for_commands(run.auth, run.auth.unset())))


def _terminal_sets(name, names):
    """The list has the name, or a prefix of it."""
    return name in names or env_name_matches(name, names) and not _LEADS_ANYWAY.search(name)


def _key(run, create):
    return inputfiles.settings_key(Path(run.spec["path"]).resolve(), create)


def _mark(key, name, value=None):
    return inputfiles.keyed_digest(key, name if value is None else name + "\0" + value)[:16]


KEY_LOST = "`.ajx-console/settings.key` is gone or another one, so ajx cannot tell what "
NO_KEY = "ajx could not write and read `.ajx-console` when this attempt began, so it cannot tell what "


def marks_lost(run):
    """The attempt has marks of the shell, and the key that they were made with is not there."""
    saved = run.state.get("shell_values")
    return isinstance(saved, dict) and isinstance(saved.get("values"), dict) and saved.get("key") != inputfiles.keyed_digest(_key(run, False), "key")


def no_marks(spec):
    """What a person must know before an attempt begins whose shell cannot be told from another one later; "" when it can."""
    path = Path(spec["path"]).resolve()
    def asks_of(check):   # as others() does for a check that is due
        return can_reach(check) and (check.get("type") != "shell" or any(unrun_setup.check_reaches(spec, cell, spec["task"].get("fixture_dir") or "/nowhere", check) for cell in spec["cells"]))
    if not spec["teardown"] and not any(map(asks_of, spec["verify"])) or inputfiles.settings_key(path, True):
        return ""
    folder = path.parent / ".ajx-console"
    return (f"ajx cannot write and read {folder}, so it cannot tell later whether a shell is this one. What this call leaves owed (checks, a cleanup) then waits and asks first. "
            f'Make that a folder which you can read and write; if `sudo ajx` or a container made it: `sudo chown -R "$(id -u)" {shlex.quote(str(folder))}`')


def yes_file(run, name):
    """The file of ajx's own folder with which the person says yes, or that of the attempt when ajx cannot use its own."""
    folder = Path(run.spec["path"]).resolve().parent / ".ajx-console"
    return folder / name if _key(run, True) and os.access(folder, os.W_OK | os.X_OK) else run.run_dir / name


def record(run):
    """Before the first command of an attempt."""
    key = _key(run, True)   # without one a mark would give a short value away
    run.state["shell_values"] = {"key": key and inputfiles.keyed_digest(key, "key"), "at": int(time.time()), "addresses": True, "agent_keys": True, "ajx_names": True, "type_names": True,
                                 "values": {name: _mark(key, name, os.environ[name]) if key else "unknown" for name in sorted(os.environ) if not _kept_out(run, name)}}


def others(run, cleans, checks):
    """({name: how it differs}, those of them that are told and not asked) for what is due now; None in place of the first when nobody can tell: an older
    ajx began the attempt. With a lost key each one counts: nobody can compare it. checks: the shell checks that are due."""
    saved, key = run.state.get("shell_values"), _key(run, False)
    if not isinstance(saved, dict) or not isinstance(saved.get("values"), dict):
        return None, set()
    lost = marks_lost(run)
    reaches = not run.environment_profile and (cleans or any(check["type"] not in ("shell", "http") or unrun_setup.check_reaches(run.spec, run.cell, where(run), check) for check in checks))
    home, keys = payers.agents_own(run.spec)
    in_files = functools.cache(lambda: unrun_setup.keys_in_files(run.spec, where(run), payers.AGENT_KEYS | keys))

    def leads(name, now):   # a missing key leads on where a file has another one, a renewed one where a script reads it
        sets, words = in_files()
        return name in sets or now and name in words
    due, out = named(run, [*((*run.spec["teardown"], *run.spec["setup"]) if cleans else ()), *checks]), {}
    for name in {*saved["values"], *due, *os.environ} if reaches else due | payers.pays_with(run.auth):
        was, now = saved["values"].get(name) or (saved.get("others") or {}).get(_mark(key, name)), _mark(key, name, os.environ[name]) if name in os.environ else None   # others: as that ajx kept them
        if _set_here(run, name) and (name not in address_names(checks) or not was and "addresses" not in saved):
            continue
        if not was and "others" in saved and env_name_matches(name, _LIST["before"].split()):   # an older ajx kept no mark of these
            continue
        if not was and "type_names" not in saved and env_name_matches(name, run.auth.unset()):
            continue   # nor of what the sign-in type keeps from the agent, and it gave that to no command
        agents = name in payers.AGENT_KEYS or name in keys
        if agents and was != now and ("agent_keys" not in saved or (not now or was and not lost and name in _RENEWED) and name not in due and not leads(name, now)):
            continue   # a key that is only missing leads nowhere else, and a new token is that of the same person. An older ajx kept no mark of them
        anew = not agents and (_terminal_sets(name, _ANEW) or name in home) or was and now and os.environ.get("CI") and _terminal_sets(name, _JOB)
        unknown = was and lost or not was and name.startswith("AJX_") and "ajx_names" not in saved   # an older ajx kept no mark of these
        if was != now and (name in due or not anew):
            out[name] = "is not set, and was when this attempt began" if not now else "cannot be compared with how it was when this attempt began" if unknown else "has another value than when this attempt began" if was else "is set, and was not when this attempt began"
    told = _DAY | _EACH_DAY if all(os.environ.get(name) and saved["values"].get(name) not in (None, _mark(key, name, "")) for name in _DAY) else set()   # temporary ones then and now
    if os.environ.get("GITHUB_ACTIONS") and "GITHUB_ACTIONS" not in out:
        told |= {name for name in _EACH_JOB if out.get(name, "").startswith("has")}
    return out, set() if lost else told & set(out)


def address_changed(run):
    """A check would ask another server than when the attempt began."""
    web = [check for check in run.spec["verify"] if check["type"] == "http"]
    return bool(others(run, False, web)[0])


def where(run):
    saved = (run.state.get("archived") or {}).get("workspace")   # when it is not there, the person may have put it back at its first place
    return str(saved if saved and os.path.isdir(saved) else (run.state.get("paths") or {}).get("workspace") or "/nowhere")


def asks(run, cleans, checks):
    """Why what is due waits for the person, "" when it does not. Without its folder no command runs. The name of the file that says yes is made from
    today's values: made for one value, it says nothing of another. It holds for each attempt of the trial that differs in the same way and began before it."""
    found, told = others(run, cleans, checks)
    if not os.path.isdir(where(run)):
        return ""
    asked = sorted(set(found or ()) - told)
    run.shell_told = _tells(run, run.spec["teardown"] if cleans else checks, cleans, sorted(told) if found is not None else None)
    if not asked:
        return ""
    lost, never = marks_lost(run), run.state["shell_values"].get("key") == ""
    key = _key(run, lost)
    mark = _mark(key or run.state.get("run_token") or "", Path(run.spec["path"]).resolve().name, "\n".join([where(run)] * lost + [f"{name} {found[name]} {os.environ.get(name, '')}" for name in asked]))   # with a lost key that yes is for the files, too
    yes = yes_file(run, "right-" + (mark if key else mark[:3]))   # so short that nobody can test a guess with it, and another shell has another one: 4095 times of 4096
    if yes.exists() and int(yes.stat().st_mtime) >= run.state["shell_values"].get("at", 0):
        run.said_right, run.said_lost, run.said_once = True, lost and not never, None if key else yes
        return ""
    due = named(run, [*((*run.spec["teardown"], *run.spec["setup"]) if cleans else ()), *checks])
    asked.sort(key=lambda name: (found[name].startswith("cannot"), name not in due, not re.search("(?i)DB|DATA|URL|CONN|HOST|ENV", name)))   # what is likely to lead somewhere first
    rest = ", ".join(asked[1:_NAMED]) + (f" and {len(asked) - _NAMED} more" if len(asked) > _NAMED else "")
    once = "" if key else ". That holds for one call, while ajx cannot use its folder"
    if never:
        return (f"{asked[0]} {found[asked[0]]}{rest and f'. These differ too, or cannot be compared: {rest}'}. {NO_KEY}differs in this shell. So the commands could reach another database, server or account. The attempt "
                f"stays as it is. Look where this shell leads them. If it is right as it is today, first type `touch {shlex.quote(str(yes))}`{once}")
    if lost:
        return (f"{asked[0]} {found[asked[0]]}{rest and f'. These differ too, or cannot be compared: {rest}'}. {KEY_LOST}differs in this shell and in the files of {where(run)}. So the commands could reach another database, server or "
                f"account. The attempt stays as it is. Put that file back, or look where both lead. If it is right as it is today, first type `touch {shlex.quote(str(yes))}`{once}")
    too = "These differ too, or cannot be compared" if found[asked[-1]].startswith("cannot") else "These differ too"   # those stand last
    return (f"{asked[0]} {found[asked[0]]}{rest and f'. {too}: {rest}'}. So the commands could reach another database, server or account. The attempt stays as it is. Repeat this command where it is as it "
            f"was then. If it is right as it is today, first type `touch {shlex.quote(str(yes))}`")


def _tells(run, commands, cleans, names):
    """What differs where asks() does not ask: temporary keys are other ones each day; or nobody can tell (names is None)."""
    what = "variables that had another value when this attempt was made"
    if names is None:
        names = sorted(named(run, commands))
        what = "variables, and ajx cannot tell whether they had the same value when this attempt was made (an older ajx made it)"
    if not names:
        return ""
    if not cleans:
        return f"[{run.run_id}] WARNING the checks use {what}: {', '.join(names)}. If one leads to another server or account now, the checks look there"
    return (f"[{run.run_id}] WARNING the cleanup uses {what}: {', '.join(names)}. If one names what is removed, what this attempt made can stay, "
            "also when the cleanup ends well: look for it, and remove it yourself")


def accept(run):
    """Today's values are those of the attempt from now on."""
    if said := getattr(run, "shell_told", ""):
        run.log(said)
    if getattr(run, "said_right", False):
        record(run)
        if run.said_once:   # there is no mark for the next call to look at, so it holds for this one alone
            run.said_once.unlink(missing_ok=True)
        if run.said_lost:
            run.state["files_right"] = True
        run.save()


def keys_missing(run, ctx, check):
    """The agent's own keys that the attempt began with and this shell does not have, for a check that failed: the product can need the same one.
    They hold no cleanup. Not for a check that only reads, nor when the check never gets the key, or the workspace has its own."""
    names = [name for name in given.gone(run) if name in payers.AGENT_KEYS and not os.environ.get(name, "").strip() and not env_name_matches(name, payers.commands_unset(ctx))]
    workspace = str(ctx["workspace"])
    if not names or not any(name in check.get("run", "") for name in names) and not unrun_setup.check_reaches(run.spec, run.cell, workspace, check):
        return []
    own = unrun_setup.own_keys(workspace)
    return [name for name in names if name not in own]
