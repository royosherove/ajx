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
_LEAVE = ". If that address is not for this key, leave it as it is"   # ends the line about an address that may not belong to the key
_HELD_ELSEWHERE = "the key itself, or a ${VARIABLE} that holds it"
_CLAUDE_BASE = "ANTHROPIC_BASE_URL"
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
    if kind == "codex-chatgpt":   # Codex before 0.119.0 reads the variable, a later one the option
        place = alone + (f" as a copy of {table}" if auth.conf else "") if _is_reporter(cell) else table
        return f"""{text}{place} with type = "codex-chatgpt", env = {{ {added} }} and args = ["-c", 'openai_base_url="..."']{more}"""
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


def _elsewhere(address, itself):
    return bool(_text(address)) and not itself.fullmatch(_text(address))


def _cannot_read(file):
    return f"ajx cannot read your own settings in {file}, so it cannot tell whether they name another address for the key of this trial"


def _strings(value):
    return [word for word in value if isinstance(word, str)] if isinstance(value, (list, tuple)) else []


def _env(value):
    return {name: str(text) for name, text in _table(value).items()}


def _saved_key(folder):
    """(the API key that `codex login` saved in this folder, "" for another sign-in; whether there is one at all)"""
    try:
        data = _table(json.loads(_own_settings(os.path.join(folder, "auth.json"))[0]))
    except (ValueError, RecursionError):
        return "", False
    mode = data.get("auth_mode")
    return "" if isinstance(mode, str) and mode and mode.lower() != "apikey" else _text(data.get("OPENAI_API_KEY")), True


def _codex_setting(conf, key, folder):
    """(the setting by which Codex goes to an address that is not OpenAI's, whether it sends this very key there)"""
    from .codex import _OPENAI_ITSELF
    profile = _table(_table(conf.get("profiles")).get(conf["profile"])) if isinstance(conf.get("profile"), str) else {}
    provider = _text(profile.get("model_provider")) or _text(conf.get("model_provider")) or "openai"
    setting, address, own, names, keys = "openai_base_url", conf.get("openai_base_url"), True, [], []
    if provider != "openai":
        found = _table(_table(conf.get("model_providers")).get(provider))
        setting, address = "model_provider", found.get("base_url")
        names, keys = [_text(found.get("env_key"))], [_text(found.get("experimental_bearer_token"))]
        own = not names[0] and found.get("requires_openai_auth") is True   # else env_key goes first
        names += map(_text, _table(found.get("env_http_headers")).values())
    if not _elsewhere(address, _OPENAI_ITSELF):
        return "", False
    if own:   # CODEX_API_KEY or the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
        saved, there = _saved_key(folder)
        names, keys = [*names, "CODEX_API_KEY"], [*keys, saved]
        if not there and not os.environ.get("CODEX_API_KEY"):
            names.append("OPENAI_API_KEY")
    keys += [os.environ.get(name, "").strip() for name in names if name]
    return setting, bool(key) and key in keys


def _claude_settings():
    """(the env of the person's own Claude Code settings, the file, whether it is there and cannot be read)"""
    path = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR") or str(Path.home() / ".claude"), "settings.json")
    text, bad = _own_settings(path)
    try:
        return _table(_table(json.loads(text)).get("env")) if text else {}, _short(path), bad
    except (ValueError, RecursionError):
        return {}, _short(path), True


def _claude_keys(own, env, drop):
    """The keys that Claude Code gets, by name: its settings win over the variables."""
    return {name: key for name in _CLAUDE_KEYS if (key := _text(own.get(name)) or _given(name, env, drop))}


def _same_key(mine, theirs):
    """The name in mine of a key that theirs has too; "" for none."""
    return next((name for name in sorted(mine) if mine[name] and mine[name] in theirs.values()), "")


def _settings_option(args):
    """(the env that a --settings of Claude Code brings: its text, or a file; the name of one that ajx cannot read)"""
    env = {}
    for i, arg in enumerate(args):
        if arg == "--settings" and i + 1 < len(args):
            value = args[i + 1]
        elif arg.startswith("--settings="):
            value = arg.removeprefix("--settings=")
        else:
            continue
        text, name = value, "its text"
        if not value.strip().startswith("{"):   # one that is not a whole path lies in the workspace, which is not there yet
            text, name = _own_settings(value)[0] if os.path.isabs(value) else "", _short(value)
        try:
            env = _table(_table(json.loads(text)).get("env"))
        except (ValueError, RecursionError):
            return {}, name
    return env, ""


_ADDRESS_GIVEN = re.compile(r"\b(ANTHROPIC_BASE_URL|OPENAI_BASE_URL)=[\"']?([^\s\"']+)", re.ASCII)
_BASE_ARG = re.compile(r"\b(openai_base_url|base_url)\s*=\s*[\"']?([^\"',}\s]+)", re.ASCII)
_KEY_ARG = re.compile(r"\benv_key\s*=\s*[\"']?([A-Za-z0-9_]+)", re.ASCII)
_STARTING_FILE = "the starting files, .claude/"


def _address_words(words):
    out = {}
    for i, word in enumerate(words):
        out.update(_ADDRESS_GIVEN.findall(word))
        name = word.removeprefix("--env=")
        if (name != word or i and words[i - 1] in ("-e", "--env")) and name in (_CLAUDE_BASE, "OPENAI_BASE_URL") and os.environ.get(name):
            out[name] = os.environ[name]   # docker takes the caller's
    return out


class Call:
    """One agent as the trial starts it (the worker with its account call, or the reporter), and what it gets: env from the
    trial, but for drop the caller's own variables too. direct: it runs here, so that its command line and its variables get
    there together. The env of the cell's [adapters] and [environments] table, an address in the words of its runner or its
    adapter, and for Claude Code the settings in the starting files count too."""

    def __init__(self, spec, cell, harness, auth, env, drop, direct):
        from .claude_code import ClaudeCode
        from .codex import Codex
        from .generic import Declarative
        self.cell, self.auth, self.env, self.drop, self.direct = cell, auth, {k: str(v) for k, v in env.items()}, drop, direct
        self.is_codex, self.is_claude, self.own = (isinstance(harness, kind) for kind in (Codex, ClaudeCode, Declarative))
        self.codex, self.claude, self.reads, self.unsure = self.is_codex, self.is_claude, False, False
        self.places, self.args, self.reporter = {}, list(auth.extra_args()), _is_reporter(cell)
        if not self.reporter:
            name = cell.get("environment") or _table(spec.get("trial")).get("environment") or ""
            self._give(_env(_table(_table(spec.get("environments")).get(name)).get("env")), f"[environments.{name}]")
            self._give(_env(spec.get("env")), "[env]")
            self._give(_env(cell.get("env")), f"the env of cell {cell.get('id')}")
        self._give(auth.env(), f"[auth.{auth.profile}]")
        clean = cell.get("config") != "user" or bool(cell.get("agent_configuration"))
        execute, table = [], f"[adapters.{cell.get('harness')}]"
        if self.is_codex:
            self.reads = not clean and "--ignore-user-config" not in [*(cell.get("args") or ()), *self.args]
        elif self.is_claude:
            self.reads = not clean or not auth.isolates_config and not cell.get("agent_configuration")
        elif self.own:
            execute = _strings(harness.conf.get("execute"))
            self._give(_env(harness.conf.get("env")), table, True)
            if clean:
                self._give(_env(harness.conf.get("clean_env")), table, True)
            self.args = [*execute, *_strings(cell.get("args")), *self.args]
            # one that gives the agent a folder of its own is as a clean cell
            self.codex = "{config_dir}" in self.env.get("CODEX_HOME", "")
            self.claude = "{config_dir}" in self.env.get("CLAUDE_CONFIG_DIR", "")
            self.unsure = not self._starts("codex") and not self._starts("claude")
        if self.reporter:
            return
        runner = _table(cell.get("runner") or spec.get("runner"))
        self._give(_address_words(execute), table, True)
        self._give(_address_words(_strings(runner.get("prefix")) + _strings(runner.get("args"))), "the runner", True)
        fixture = _table(spec.get("task")).get("fixture_dir")
        for name in ("settings.json", "settings.local.json") if fixture and self.claude and not self.unsure else ():
            try:   # it wins over all of these
                found = json.loads(_own_settings(os.path.join(fixture, ".claude", name))[0])
                self._give(_env(_table(found).get("env")), _STARTING_FILE + name, True)
            except (ValueError, RecursionError):
                continue

    def _give(self, env, place, over=False):
        """Later ones win. Not over: self.env has it already, or it is weaker."""
        self.places.update(dict.fromkeys(env, place))
        self.env = {**self.env, **env} if over else {**env, **self.env}

    def _starts(self, program):
        """A command of the trial's own names this program."""
        return any(word.rstrip("/").rpartition("/")[2] == program for word in self.args)

    def key_elsewhere(self):
        """(why this agent may not get its API key: the key goes without an address, and the person's own settings, which the
        agent does not read, send this very key to another one; a line for what ajx cannot tell for sure). No value of a
        setting is told."""
        why, note = self._codex_elsewhere() if self.codex else self._claude_elsewhere() if self.claude else ("", "")
        return ("", why + _LEAVE) if self.unsure and why else (why, note)

    def _codex_key(self):
        """(the key that Codex uses, where it stands, the folder of a saved sign-in). A CODEX_API_KEY goes before the one that
        `codex login` saved."""
        from .codex import CodexChatGPT, OpenAIApi
        key = _given("CODEX_API_KEY", self.env, self.drop)
        if isinstance(self.auth, OpenAIApi):
            own = self.auth._own(self.env)
            return (self.auth._route(self.env, self.drop)[0], "OPENAI_API_KEY", "") if own is None else (own, "CODEX_API_KEY", "")
        if isinstance(self.auth, CodexChatGPT) and not key:
            source = self.auth.sign_in_source()
            return _saved_key(source.parent)[0], _short(str(source)), str(source.parent)
        return key, "CODEX_API_KEY", ""

    def _chooses_provider(self):
        from .codex import _CHOOSES_PROVIDER
        return any(map(_CHOOSES_PROVIDER.match, self.args))

    def codex_address(self):
        """An OPENAI_BASE_URL beside the sign-in, which Codex reads only before 0.119.0: for an API key ajx hands it over as
        openai_base_url too."""
        from .codex import _PLAIN_ADDRESS, OpenAIApi
        if (isinstance(self.auth, OpenAIApi) or not self.codex or self.reads or not self.direct or self.unsure   # openai-api does so itself
                or self._chooses_provider()):
            return ""
        base = str(self.auth.env().get("OPENAI_BASE_URL", "")).strip()
        return base if _PLAIN_ADDRESS.fullmatch(base) and self._codex_key()[0] else ""

    def _codex_has_address(self):
        """ajx hands this call the address of its key."""
        from .codex import OpenAIApi
        return bool(isinstance(self.auth, OpenAIApi) and self.auth._route(self.env, self.drop)[1] or self.codex_address())

    def _codex_cure(self, key, folder):
        if folder:
            return _cure(self.cell, self.auth, "OPENAI_BASE_URL", "codex-chatgpt", "https://api.openai.com/v1")
        return _cure(self.cell, self.auth, "OPENAI_BASE_URL", "openai-api", "https://api.openai.com/v1", _codex_key_held(self.auth, key),
                     ", or use the auth type codex-provider")

    def _codex_settings(self, key, folder):
        """(setting, file, whether it sends this very key there, whether ajx cannot read it), of the person's own config.toml"""
        path = os.path.join(folder or own_codex_home(), "config.toml")
        text, bad = _own_settings(path)
        try:
            setting, same = _codex_setting(tomllib.loads(text), key, os.path.dirname(path))
        except (ValueError, RecursionError):
            bad = True
        return ("", _short(path), False, True) if bad else (setting, _short(path), same, False)

    def _codex_elsewhere(self):
        from .codex import _OPENAI_ITSELF
        key, name, folder = self._codex_key()
        if not key and not folder or self._codex_has_address():
            return "", ""
        cure = self._codex_cure(key, folder)
        if key and not self.reads and any(map(_CHOOSES_PROFILE.match, self.args)):
            return f"the args of auth {self.auth.profile} name a profile of your own Codex folder, which this agent does not read{cure}", ""
        if self._chooses_provider():
            return "", ""
        setting, file, same, unread = self._codex_settings(key, folder)
        # In a box it has not the caller's address.
        base = _given("OPENAI_BASE_URL", self.env, ("OPENAI_BASE_URL",) if env_name_matches("CODEX_API_KEY", self.drop) else self.drop)
        if self.reads and (setting or unread):
            return "", ""
        if unread:
            return "", _cannot_read(file)
        if same:
            return f"{setting} in {file} sends this key ({name}) to another address, and this agent does not read that file{cure}", ""
        if key and _elsewhere(base, _OPENAI_ITSELF):   # it can be for what the agent works on
            return "", (f"OPENAI_BASE_URL in {self.places.get('OPENAI_BASE_URL') or 'your shell'} is a variable that Codex reads only before "
                        f"0.119.0, and this agent has a key ({name}){cure}{_LEAVE}")
        if setting and folder:
            return "", (f"{setting} in {file} names another address, and this agent does not read that file: it uses the sign-in in "
                        f"{_short(os.path.join(folder, 'auth.json'))}, at OpenAI. For the other address use the auth type codex-provider")
        return "", ""

    def _claude_cure(self, more=""):
        return _cure(self.cell, self.auth, _CLAUDE_BASE, self.auth.plugin_name, "https://api.anthropic.com", more=more)

    def _bare_claude_keys(self):
        """The keys that go to Claude Code without an address."""
        own = _claude_settings()[0] if self.reads else {}   # one that cannot be read names no address
        given, bad = _settings_option(self.args)
        own = {**own, **given}
        return {} if bad or _claude_has_address(self.env, self.drop, own) else _claude_keys(own, self.env, self.drop)

    def _claude_elsewhere(self):
        keys = self._bare_claude_keys()
        if not keys or self.reads:
            return "", ""
        own, file, bad = _claude_settings()
        if bad:
            return "", _cannot_read(file)
        theirs = _claude_keys(own, {}, _CLAUDE_KEYS) or _claude_keys(own, {}, ())
        more = ', or write auth = "inherit" there: with that it reads the file' if self.reporter else ""
        if _elsewhere(own.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):
            if name := _same_key(keys, theirs):
                return (f"{_CLAUDE_BASE} in {file} sends this key ({name}) to another address, and this agent does not read that file"
                        + self._claude_cure(more)), ""
            if not theirs:
                return "", (f"{_CLAUDE_BASE} in {file} names another address, and this agent, which has a key ({_same_key(keys, keys)}), "
                            f"does not read that file{self._claude_cure(more)}{_LEAVE}")
        name = _same_key(keys, _claude_keys({}, {}, ()))
        if name and _elsewhere(os.environ.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):   # an image or an `unset` can mean that
            return "", (f"your shell has this key ({name}) together with an {_CLAUDE_BASE}, which this agent does not get"
                        + self._claude_cure() + _LEAVE)
        return "", ""

    def uses(self):
        """The addresses that the trial names for this worker: (the keys beside it, the setting and its place, whether the worker
        itself sends them there, whether it is one for Claude Code). Else it can be for what the worker works on."""
        from .codex import _OPENAI_ITSELF
        out, words = [], [*self.args, *_strings(self.cell.get("args")), *_strings(self.cell.get("permission_args"))]

        def sure(name):   # [env] and the env of a cell can be for that, the tables of the agent itself cannot
            return self.own and self.places.get(name, "").startswith(("[adapters.", "[auth.", "the runner"))
        settings = _claude_settings()[0] if self.reads and self.is_claude else {}
        claudes, place = self.is_claude or self.own and self._starts("claude"), self.places.get(_CLAUDE_BASE, "")
        if _elsewhere(self.env.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):   # a clean one may not read the starting files
            out.append((_claude_keys(settings, self.env, self.drop), f"{_CLAUDE_BASE} in {place}",
                        sure(_CLAUDE_BASE) or claudes and not place.startswith(_STARTING_FILE), True))
        if self.is_claude or self.own:
            given, bad = _settings_option(words)
            keys = _claude_keys({**settings, **given}, self.env, self.drop)
            if bad:
                out.append((keys, f"a --settings that ajx cannot read ({bad})", False, True))
            elif _elsewhere(given.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):
                out.append((keys, f"{_CLAUDE_BASE} in --settings", claudes, True))
        key, name, _ = self._codex_key()
        at, of = _BASE_ARG.search("\n".join(words)), _KEY_ARG.search("\n".join(words))
        if (self.is_codex or self.own) and at and _elsewhere(at[2], _OPENAI_ITSELF):
            keys = {of[1]: _given(of[1], self.env, self.drop)} if of and at[1] == "base_url" else {name: key}
            out.append((keys, f"{at[1]} in args", self.is_codex or self._starts("codex"), False))
        if _elsewhere(self.env.get("OPENAI_BASE_URL"), _OPENAI_ITSELF):
            keys = {each: _given(each, self.env, self.drop) for each in ("OPENAI_API_KEY", "CODEX_API_KEY")}
            if self.is_codex:
                keys[name] = key
            out.append((keys, f"OPENAI_BASE_URL in {self.places.get('OPENAI_BASE_URL', '')}",
                        sure("OPENAI_BASE_URL") or self.is_codex and self._codex_has_address(), False))
        return out

    def key_of_another(self, uses, who):
        """(why this agent may not get a key: the trial names an address for it, for a worker alone; a line as in
        key_elsewhere). who: "the reporter", "another cell", or "" for the account call of that very worker."""
        keys, cure, note = {}, "", ""
        if self.claude:
            keys, cure = self._bare_claude_keys(), self._claude_cure()
        elif self.codex:
            key, name, folder = self._codex_key()
            setting, _, _, unread = self._codex_settings(key, folder)
            if self._codex_has_address() or self._chooses_provider() or self.reads and (setting or unread):   # that file says where it goes
                return "", ""
            keys, cure = {name: key}, self._codex_cure(key, folder)
        for theirs, setting, sure, claude in uses:
            name = _same_key(keys, theirs)
            if claude != self.claude or not name:
                continue
            text = f"the trial names {setting} for the worker only, and {who} has the same key ({name}){cure}"
            if sure and not who:
                return (f"the cell's own args name an address for the worker only ({setting}), and the call in which the agent then tells how "
                        f"the work went has the same key ({name}). Move them to args = [...] in [auth.{self.auth.profile}] "
                        f'(type = "{self.auth.plugin_name}")'), ""
            if sure and who == "the reporter":
                return text, ""
            note = note or text + _LEAVE
        return "", note


def _claude_has_address(env, drop, own):
    """This call knows where its key goes, or needs none."""
    names = (_CLAUDE_BASE, "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY")
    return any(_given(name, env, drop) or _text(own.get(name)) for name in names)


def callers_drop(ctx):
    """What of the caller's own variables does not reach the agent of this call: in a box no key does."""
    from .generic import DockerRunner
    boxed = ctx.get("environment_profile") or isinstance(ctx.get("runner"), DockerRunner)
    return NO_CALLERS_KEY if boxed else tuple(ctx.get("unset_env") or ())


def call_of(ctx, harness):
    """The call that ctx starts."""
    from ..environments import EnvironmentRunner
    from .generic import LocalRunner
    direct = type(ctx.get("runner")) in (LocalRunner, EnvironmentRunner, type(None))
    return Call(ctx.get("spec") or {}, ctx["cell"], harness, ctx["auth"], ctx.get("env") or {}, callers_drop(ctx), direct)


def key_stays(ctx, harness):
    why = call_of(ctx, harness).key_elsewhere()[0] if ctx.get("auth") else ""
    if why:
        raise RuntimeError(why)
