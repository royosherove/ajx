"""An API key and the address it is for. An agent that does not read the person's own settings (the reporter, a clean
cell) would send a key to the provider's own address when only those settings name another one. No value of a settings
file is told."""

import json
import os
import re
import stat
import tomllib
from pathlib import Path

from ..base import env_refs
from ..util import env_name_matches, own_codex_home

_ANTHROPIC_ITSELF = re.compile(r"(?i:https://api\.anthropic\.com)(:443)?(/.*)?")
_CHOOSES_PROFILE = re.compile(r"(--profile(=|\Z)|-p|(-c=?|--config=)?\s*profile\s*=)")
NO_CALLERS_KEY = ("CODEX_API_KEY", "ANTHROPIC_*", "CLAUDE_CODE_USE_*")   # only a trial can bring them into a box


def _given(name, env, drop):
    return str(env.get(name, "" if env_name_matches(name, drop) else os.environ.get(name, ""))).strip()


def _table(value):
    return value if isinstance(value, dict) else {}


def _text(value):
    return value.strip() if isinstance(value, str) else ""


def _is_reporter(cell):
    return cell.get("id") == "reporter" and cell.get("environment") is None


def _cure(cell, name, variable, kind, itself, more=""):
    """The reporter gets a sign-in of its own, so that a finished attempt stays as it was recorded."""
    text = f", so the key of auth {name} would go to the provider's own address ({itself}). Write the right one as {variable}"
    if _is_reporter(cell):
        return (f'{text} in the env of a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report] with '
                f'type = "{kind}" and env = {{ {variable} = "..." }}{more}')
    return f'{text} in the env of [auth.{name}] (type = "{kind}"){more}'


def _short(file):
    return "~" + file[len(str(Path.home())):] if file.startswith(str(Path.home()) + "/") else file


def _own_settings(file):
    """(the text of a settings file, its path when it is there and cannot be read)"""
    try:
        if not stat.S_ISREG(os.stat(file).st_mode):   # a pipe would never end
            return "", _short(file)
        return Path(file).read_text(encoding="utf-8-sig"), ""
    except FileNotFoundError:
        return "", ""
    except (OSError, ValueError):
        return "", _short(file)


def _codex_setting(conf, key, env):
    """The setting by which Codex sends the key, known by its name or its value, to an address that is not OpenAI's."""
    from .codex import _OPENAI_ITSELF
    profile = _table(_table(conf.get("profiles")).get(conf["profile"])) if isinstance(conf.get("profile"), str) else {}
    provider = _text(profile.get("model_provider")) or _text(conf.get("model_provider")) or "openai"
    setting, address = "openai_base_url", _text(conf.get("openai_base_url"))
    if provider != "openai":
        found = _table(_table(conf.get("model_providers")).get(provider))
        setting, address = "model_provider", _text(found.get("base_url"))
        names = [_text(found.get("env_key")), *map(_text, _table(found.get("env_http_headers")).values())]
        known = {"OPENAI_API_KEY", "CODEX_API_KEY", *env_refs(env.get("OPENAI_API_KEY")), *env_refs(env.get("CODEX_API_KEY"))}
        if found.get("requires_openai_auth") is not True and not any(
                name and (name in known or os.environ.get(name, "").strip() == key) for name in names):
            return ""
    return setting if address and not _OPENAI_ITSELF.fullmatch(address) else ""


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
    cure = _cure(cell, auth.profile, "OPENAI_BASE_URL", "openai-api", "https://api.openai.com/v1", ", or use the auth type codex-provider")
    if any(map(_CHOOSES_PROFILE.match, args)):
        return f"the args of auth {auth.profile} name a profile of your own Codex folder, which this agent does not read{cure}", ""
    if any(map(_CHOOSES_PROVIDER.match, args)):
        return "", ""
    file = os.path.join(own_codex_home(), "config.toml")
    text, unread = _own_settings(file)
    try:
        setting = _codex_setting(tomllib.loads(text), key, auth.conf.get("env") or {})
    except (ValueError, RecursionError):
        return "", _short(file)
    return (f"{setting} in {_short(file)} sends this key to another address, and this agent does not read that file{cure}" if setting else ""), unread


def _claude(cell, auth, env, drop, clean):
    token, key = _given("ANTHROPIC_AUTH_TOKEN", env, drop), _given("ANTHROPIC_API_KEY", env, drop)
    if (not (token or key) or not clean or not auth.isolates_config and not cell.get("agent_configuration")
            or any(_given(name, env, drop) for name in ("ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
                                                        "CLAUDE_CODE_USE_FOUNDRY"))
            or any(arg.startswith("--settings") for arg in auth.extra_args())):
        return "", ""
    file = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR") or str(Path.home() / ".claude"), "settings.json")
    text, unread = _own_settings(file)
    try:
        own = _table(_table(json.loads(text)).get("env")) if text else {}
    except (ValueError, RecursionError):
        return "", _short(file)
    address, own_token, own_key = (_text(own.get(name)) for name in ("ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"))
    if (not address or _ANTHROPIC_ITSELF.fullmatch(address)
            or (own_token or own_key) and not (own_token and own_token == token or own_key and own_key == key)):   # the address has a key of its own
        return "", unread
    more = ', or write auth = "inherit" there: with that it reads the file' if _is_reporter(cell) else ""
    return (f"ANTHROPIC_BASE_URL in {_short(file)} sends this key to another address, and this agent does not read that file"
            + _cure(cell, auth.profile, "ANTHROPIC_BASE_URL", auth.plugin_name, "https://api.anthropic.com", more)), ""


def key_elsewhere(cell, harness, auth, env, drop):
    """(why the key may not go to this agent, a settings file that ajx cannot read)"""
    from .claude_code import ClaudeCode
    from .codex import Codex
    ask = _codex if isinstance(harness, Codex) else _claude if isinstance(harness, ClaudeCode) else None
    if auth is None or ask is None:
        return "", ""
    return ask(cell, auth, env, drop, cell.get("config") != "user" or bool(cell.get("agent_configuration")))


def workers_key_elsewhere(reporter, auth, env, worker, worker_drop):
    """Why the Claude Code reporter may not get this key: a worker sends the same one to an address that the trial names
    for it alone."""
    drop, address = auth.unset(), str(worker.get("ANTHROPIC_BASE_URL", "")).strip()
    if not address or _ANTHROPIC_ITSELF.fullmatch(address) or _given("ANTHROPIC_BASE_URL", env, drop):
        return ""
    if any((key := _given(name, env, drop)) and key == _given(name, worker, worker_drop) for name in ("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY")):
        return ("the trial names ANTHROPIC_BASE_URL for the worker only, and the reporter has the same key"
                + _cure(reporter, auth.profile, "ANTHROPIC_BASE_URL", auth.plugin_name, "https://api.anthropic.com"))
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
