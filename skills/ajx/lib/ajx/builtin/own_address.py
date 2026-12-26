"""An API key and the address it is for. An agent that does not read the person's own settings (the reporter, a clean
cell) would send a key to the provider's own address when only those settings name another one. No value of a settings
file is told."""

import json
import os
import re
import stat
import tomllib
from pathlib import Path

from ..util import env_name_matches, own_codex_home

_ANTHROPIC_ITSELF = re.compile(r"(?i:https://api\.anthropic\.com)(:443)?(/.*)?")
_CHOOSES_PROFILE = re.compile(r"(--profile(=|\Z)|-p|(-c=?|--config=)?\s*profile\s*=)")
_ONE_REF = re.compile(r"\$\{[A-Za-z_][A-Za-z0-9_]*\}")
_HELD_ELSEWHERE = "the key itself, or a ${VARIABLE} that holds it"
_CLAUDE_KEYS = ("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY")
NO_CALLERS_KEY = ("CODEX_API_KEY", "ANTHROPIC_*", "CLAUDE_CODE_USE_*")   # only a trial can bring them into a box


def _given(name, env, drop):
    return str(env.get(name, "" if env_name_matches(name, drop) else os.environ.get(name, ""))).strip()


def _table(value):
    return value if isinstance(value, dict) else {}


def _text(value):
    return value.strip() if isinstance(value, str) else ""


def _is_reporter(cell):
    return cell.get("id") == "reporter" and cell.get("environment") is None


def _cure(cell, auth, variable, kind, itself, held="", more=""):
    """The reporter gets a sign-in of its own, so that a finished attempt stays as it was recorded. It never tells a key.
    held: the caller's own variable that holds the key, for a type that takes it under another name."""
    table, added = f"[auth.{auth.profile}]", f'{variable} = "..."'
    text = f", so the key of auth {auth.profile} would go to the provider's own address ({itself}). Write the right one as {variable} in "
    alone = 'a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report]'
    if auth.plugin_name == kind and auth.conf:   # the old table can hold more that counts: its key, unset, args
        if _is_reporter(cell):
            return f"{text}{alone} as a copy of {table} with {added} added to its env{more}"
        return f"{text}{table}: add {added} to its env{more}"
    if auth.plugin_name != kind:
        added = f'OPENAI_API_KEY = "{held or _HELD_ELSEWHERE}", {added}'
    return f'{text}{alone if _is_reporter(cell) else table} with type = "{kind}" and env = {{ {added} }}{more}'


def _codex_key_held(auth, key):
    """How the trial can name this key again: the reference in the profile, or the caller's own variable; "" elsewhere."""
    given = _table(auth.conf.get("env")).get("CODEX_API_KEY")
    if isinstance(given, str) and _ONE_REF.fullmatch(given):
        return given
    return "${CODEX_API_KEY}" if os.environ.get("CODEX_API_KEY", "").strip() == key else ""


def _short(path):
    home = str(Path.home()) + "/"
    return "~/" + path[len(home):] if path.startswith(home) else path


def _own_settings(path):
    """(the text of a settings file, whether it is there and cannot be read)"""
    try:
        if not stat.S_ISREG(os.stat(path).st_mode):   # a pipe would never end
            return "", True
        return Path(path).read_text(encoding="utf-8-sig"), False
    except FileNotFoundError:
        return "", False
    except (OSError, ValueError):
        return "", True


def _codex_setting(conf, key):
    """The setting by which Codex sends this very key to an address that is not OpenAI's; "" for none."""
    from .codex import _OPENAI_ITSELF
    profile = _table(_table(conf.get("profiles")).get(conf["profile"])) if isinstance(conf.get("profile"), str) else {}
    provider = _text(profile.get("model_provider")) or _text(conf.get("model_provider")) or "openai"
    setting, address = "openai_base_url", _text(conf.get("openai_base_url"))
    saved = not os.environ.get("CODEX_API_KEY")   # then the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
    names = ["OPENAI_API_KEY" if saved else "CODEX_API_KEY"]   # the key that is meant for it
    if provider != "openai":
        found = _table(_table(conf.get("model_providers")).get(provider))
        setting, address = "model_provider", _text(found.get("base_url"))
        own = _text(found.get("env_key"))
        if own or found.get("requires_openai_auth") is not True:   # it goes first
            names, saved = [own], False
        names += map(_text, _table(found.get("env_http_headers")).values())
    if not address or _OPENAI_ITSELF.fullmatch(address):
        return ""
    data = _own_settings(os.path.join(own_codex_home(), "auth.json"))[0] if saved else ""
    try:
        if data and _text(_table(json.loads(data)).get("OPENAI_API_KEY")) == key:
            return setting
        names = names[1:] if data else names   # it is signed in otherwise
    except (ValueError, RecursionError):
        pass
    return setting if any(name and os.environ.get(name, "").strip() == key for name in names) else ""


def _codex(cell, auth, env, drop, clean):
    from .codex import _CHOOSES_PROVIDER, OpenAIApi
    key, args = _given("CODEX_API_KEY", env, drop), auth.extra_args()
    if isinstance(auth, OpenAIApi):
        key, address, _ = auth._route(env, drop)
        if address:
            return "", ""
        own = auth._own(env)
        key = key if own is None else own
    if not key or not clean and "--ignore-user-config" not in args:
        return "", ""
    cure = _cure(cell, auth, "OPENAI_BASE_URL", "openai-api", "https://api.openai.com/v1", _codex_key_held(auth, key),
                 ", or use the auth type codex-provider")
    if any(map(_CHOOSES_PROFILE.match, args)):
        return f"the args of auth {auth.profile} name a profile of your own Codex folder, which this agent does not read{cure}", ""
    if any(map(_CHOOSES_PROVIDER.match, args)):
        return "", ""
    path = os.path.join(own_codex_home(), "config.toml")
    text, bad = _own_settings(path)
    try:
        setting = _codex_setting(tomllib.loads(text), key)
    except (ValueError, RecursionError):
        return "", _short(path)
    if setting:
        return f"{setting} in {_short(path)} sends this key to another address, and this agent does not read that file{cure}", ""
    return "", _short(path) if bad else ""


def _claude_settings():
    """(the env of the person's own Claude Code settings, the file, whether it is there and cannot be read)"""
    path = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR") or str(Path.home() / ".claude"), "settings.json")
    text, bad = _own_settings(path)
    try:
        return _table(_table(json.loads(text)).get("env")) if text else {}, _short(path), bad
    except (ValueError, RecursionError):
        return {}, _short(path), True


def _claude_keys(own, env, drop):
    """The keys that Claude Code gets: its settings win over the variables."""
    return {key for name in _CLAUDE_KEYS if (key := _text(own.get(name)) or _given(name, env, drop))}


def _claude_has_address(auth, env, drop, own):
    """This call knows where its key goes, or needs none."""
    names = ("ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY")
    return (any(_given(name, env, drop) or _text(own.get(name)) for name in names)
            or any(arg.startswith("--settings") for arg in auth.extra_args()))


def _claude(cell, auth, env, drop, clean):
    if not clean or not auth.isolates_config and not cell.get("agent_configuration"):   # it reads them
        return "", ""
    keys = _claude_keys({}, env, drop)
    if not keys or _claude_has_address(auth, env, drop, {}):
        return "", ""
    own, file, bad = _claude_settings()
    if bad:
        return "", file
    theirs = _claude_keys(own, {}, _CLAUDE_KEYS) or _claude_keys(own, {}, ())
    address = _text(own.get("ANTHROPIC_BASE_URL"))
    if not address or _ANTHROPIC_ITSELF.fullmatch(address) or not keys & theirs:
        return "", ""   # another key than the one for that address
    more = ', or write auth = "inherit" there: with that it reads the file' if _is_reporter(cell) else ""
    return (f"ANTHROPIC_BASE_URL in {file} sends this key to another address, and this agent does not read that file"
            + _cure(cell, auth, "ANTHROPIC_BASE_URL", auth.plugin_name, "https://api.anthropic.com", more=more)), ""


def key_elsewhere(cell, harness, auth, env, drop):
    """(why the key may not go to this agent, a settings file that ajx cannot read)"""
    from .claude_code import ClaudeCode
    from .codex import Codex
    ask = _codex if isinstance(harness, Codex) else _claude if isinstance(harness, ClaudeCode) else None
    if auth is None or ask is None:
        return "", ""
    return ask(cell, auth, env, drop, cell.get("config") != "user" or bool(cell.get("agent_configuration")))


def workers_key_elsewhere(reporter, auth, env, worker, worker_drop, worker_reads):
    """Why the Claude Code reporter may not get this key: a worker sends the same one to an address that the trial names
    for it alone. worker_reads: that worker reads the person's own settings."""
    drop, address, own = auth.unset(), str(worker.get("ANTHROPIC_BASE_URL", "")).strip(), {}
    if not address or _ANTHROPIC_ITSELF.fullmatch(address):
        return ""
    if not auth.isolates_config:   # it reads the person's own settings
        own = _claude_settings()[0]   # one that cannot be read names no address
    if _claude_has_address(auth, env, drop, own):
        return ""
    if _claude_keys(own, env, drop) & _claude_keys(_claude_settings()[0] if worker_reads else {}, worker, worker_drop):
        return ("the trial names ANTHROPIC_BASE_URL for the worker only, and the reporter has the same key"
                + _cure(reporter, auth, "ANTHROPIC_BASE_URL", auth.plugin_name, "https://api.anthropic.com"))
    return ""


def callers_drop(ctx):
    """What of the caller's own variables does not reach the agent of this call: in a box no key does."""
    from .generic import DockerRunner
    boxed = ctx.get("environment_profile") or isinstance(ctx.get("runner"), DockerRunner)
    return NO_CALLERS_KEY if boxed else tuple(ctx.get("unset_env") or ())


def key_stays(ctx, harness):
    why = key_elsewhere(ctx["cell"], harness, ctx.get("auth"), ctx.get("env") or {}, callers_drop(ctx))[0]
    if why:
        raise RuntimeError(why)
