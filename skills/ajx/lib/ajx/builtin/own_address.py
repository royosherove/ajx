"""An API key and the address it is for. An agent that does not read the person's own settings (the reporter, a clean
cell) would send a key to the provider's own address when only those settings name another one. No value of a settings
file is told."""

import contextlib
import json
import os
import re
import stat
import tomllib
from pathlib import Path

from .. import known_values, payers
from ..base import withheld, withheld_from
from ..util import codex_home, env_name_matches, own_codex_home, read_json

_ANTHROPIC_ITSELF = re.compile(r"(?i:https://api\.anthropic\.com)(:443)?(/.*)?")
_CHOOSES_PROFILE = re.compile(r"(--profile(=|\Z)|-p|(-c=?|--config=)?\s*profile\s*=)")
_ONE_REF = re.compile(r"\$\{[A-Za-z_][A-Za-z0-9_]*\}")
_LEAVE = ". If that address is not for this key, leave it as it is"   # ends the line about an address that may not belong to the key
_HELD_ELSEWHERE = "the key itself, or a ${VARIABLE} that holds it"
_CLAUDE_BASE = "ANTHROPIC_BASE_URL"
_CLAUDE_KEYS = ("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY")
NO_CALLERS_KEY = ("CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_*", "CLAUDE_CODE_USE_*")   # only a trial can bring them into a box


def _given(name, env, drop):
    return str(env.get(name, "" if env_name_matches(name, drop) else os.environ.get(name, ""))).strip()


def _table(value):
    return value if isinstance(value, dict) else {}


def _text(value):
    return value.strip() if isinstance(value, str) else ""


def _is_reporter(cell):
    return cell.get("id") == "reporter" and cell.get("environment") is None


def _alone(cell, auth):
    """The reporter has no sign-in of its own yet."""
    return _is_reporter(cell) and auth.profile != "report"


def _cure(cell, auth, variable, kind, itself, held="", more=""):
    """The reporter gets a sign-in of its own, so that a finished attempt stays as it was recorded. It never tells a key.
    held: the caller's own variable that holds the key, for a type that takes it under another name."""
    table, added = f"[auth.{auth.profile}]", f'{variable} = "..."'
    text = f", so the key of auth {auth.profile} would go to the provider's own address ({itself}). Write the right one (that one counts too) as {variable} in "
    alone = 'a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report]'
    if kind == "codex-chatgpt":   # Codex before 0.119.0 reads the variable, a later one the option
        place = alone + (f" as a copy of {table}" if auth.conf else "") if _alone(cell, auth) else table
        return f"""{text}{place} with type = "codex-chatgpt", env = {{ {added} }} and args = ["-c", 'openai_base_url="..."']{more}"""
    if auth.plugin_name == kind and auth.conf:   # the old table can hold more that counts: its key, unset, args
        if _alone(cell, auth):
            return f"{text}{alone} as a copy of {table} with {added} added to its env{more}"
        return f"{text}{table}: add {added} to its env{more}"
    if auth.plugin_name != kind:
        added = f'OPENAI_API_KEY = "{held or _HELD_ELSEWHERE}", {added}'
    return f'{text}{alone if _alone(cell, auth) else table} with type = "{kind}" and env = {{ {added} }}{more}'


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
    mode = data.get("auth_mode") or next((other for other in ("personal_access_token", "bedrock_api_key", "bedrock_access_keys")
                                          if data.get(other) is not None), "")   # they go before the key when no mode is named
    return "" if isinstance(mode, str) and mode and mode.lower() != "apikey" else _text(data.get("OPENAI_API_KEY")), True


_CODEX_LOGIN = re.compile(r"\bcodex\b.*\blogin\b|\bauth\.json\b", re.ASCII)


def _codex_provider(conf):
    """The model provider that this configuration chooses."""
    profile = _table(_table(conf.get("profiles")).get(conf["profile"])) if isinstance(conf.get("profile"), str) else {}
    return _text(profile.get("model_provider")) or _text(conf.get("model_provider")) or "openai"


def _codex_setting(conf):
    """(the setting by which Codex goes to an address that is not OpenAI's, "" for none; the variables and the texts that hold a key
    for it; whether the key of Codex itself goes there)"""
    from .codex import _OPENAI_ITSELF
    provider = _codex_provider(conf)
    setting, address, own, names, keys = "openai_base_url", conf.get("openai_base_url"), True, [], []
    if provider != "openai":
        found = _table(_table(conf.get("model_providers")).get(provider))
        setting, address = "model_provider", found.get("base_url")
        names, keys = [_text(found.get("env_key"))], [_text(found.get("experimental_bearer_token"))]
        own = not names[0] and found.get("requires_openai_auth") is True   # else env_key goes first
        names += map(_text, _table(found.get("env_http_headers")).values())
        keys += [_text(value).removeprefix("Bearer ") for value in _table(found.get("http_headers")).values()]
    return (setting, names, keys, own) if _elsewhere(address, _OPENAI_ITSELF) else ("", [], [], False)


# How a text of the trial or of a config.toml names a variable, and a header that carries a secret.
_KEY_FROM = re.compile(r"\b(?:env_key|bearer_token_env_var)[\"']*\s*=[\"'\s]*([A-Za-z_]\w*)", re.ASCII)
_HEADERS_FROM = re.compile(r"\benv_http_headers([\"']*\s*=\s*\{[^}]*|[\"']*\s*\][^\[]*|\.[^=\n]*=[\"'\s]*\w+)", re.ASCII)
_COMMENT = re.compile(r'''("""(?s:\\.|[^\\])*?"{3,5}|\'\'\'(?s:.)*?'{3,5}|"(?:\\.|[^"\\\n])*"|'[^'\n]*')|#[^\n]*''')   # a bracket in it would end a list
_VARS_FROM = re.compile(r"\benv_vars[\"']*\s*=\s*\[([^\]]*)", re.ASCII)
_HEADER_FROM = re.compile(r"(?<![\w-])([\w-]+)[\"']*\s*=[\"'\s]*([A-Za-z_]\w*)", re.ASCII)
_KEY_HEADER = re.compile(r"(?i)(?:^|[-_])(?:api)?(?:key|token|secret|password|auth|authorization|cookie)$")
_HANDS_OVER = re.compile(r"[\s\"'](?:--(?:set)?env\b|--preserve-env=|-[A-Za-z]*?e)[=\s\"',]*([A-Za-z_]\w*(?:,[A-Za-z_]\w*)*)", re.ASCII)


def placeholder(name, value):
    """A short word or a number beside KEY or TOKEN in a settings file: ANTHROPIC_AUTH_TOKEN=lmstudio, MAX_MCP_OUTPUT_TOKENS=100000. It is no secret."""
    return not re.search("PASS|PWD|PW|PIN|SECRET", name.upper()) and bool(re.fullmatch("[a-z]{1,8}|[0-9]{1,9}", str(value)))


def named_in(spec, folder=None):
    """(the variables from which Codex takes a key: in the config.toml of the person or of the project in folder, or in an option that
    the trial has; those that can hold a secret or not: for its other headers, what its MCP servers get, and what a runner or a
    command of the trial hands over by name)"""
    from ..owncopy import small_text   # it needs spec.py, which needs this one
    parts = [spec.get(name) or {} for name in ("reporter", "runner", "auth", "adapters", "environments", "cells")]
    texts, homes = [re.sub(r"\\.", " ", json.dumps(parts, default=str, ensure_ascii=False))], {own_codex_home()}   # a quote or a line end in a text: a blank
    for one in map(_table, (spec, parts[0], *(one for part in parts[2:5] for one in part.values()), *parts[5])):
        with contextlib.suppress(ValueError):   # whoever needs it says so
            homes.add(codex_home(one.get("codex_home"), _table(one.get("env")).get("CODEX_HOME")) or own_codex_home())
    if folder:
        homes.add(os.path.join(folder, ".codex"))
    for home in homes:
        with contextlib.suppress(OSError):   # with the profiles, which are files beside it in newer versions
            texts += [_COMMENT.sub(r"\1", small_text(os.path.join(home, name))) for name in os.listdir(home) if name.endswith("config.toml")]
    keys, others = _KEY_FROM.findall("\n".join(texts)), ",".join(_HANDS_OVER.findall(texts[0])).split(",")
    others += [name for name in re.findall(r"[A-Za-z_]\w*", " ".join(_VARS_FROM.findall("\n".join(texts))), re.ASCII) if not placeholder(name, os.environ.get(name, ""))]
    for found in _HEADERS_FROM.findall("\n".join(texts)):
        for header, name in _HEADER_FROM.findall(found):
            (keys if _KEY_HEADER.search(header) or known_values.typed_secret(name) else others).append(name)
    return keys, others


def _toml(text):
    try:
        return tomllib.loads(text)
    except (ValueError, RecursionError):
        return None


def _deep(old, new):
    return {**old, **{name: _deep(old[name], value) if isinstance(value, dict) and isinstance(old.get(name), dict) else value
                      for name, value in new.items()}}


_PROFILE_ARG = re.compile(r"(?:--profile(?:=|\Z)|-p=?)(.*)")


def _codex_args(conf, args, home):
    """conf with what the options of a command line set over it. A profile is a table of config.toml, in newer versions a file
    beside it (in home, if read)."""
    def profile(i):
        of = _PROFILE_ARG.fullmatch(args[i])
        return of and (of[1] or (args[i + 1] if i + 1 < len(args) else ""))
    for i in range(len(args)):   # each -c goes over such a file, wherever it stands
        name = profile(i)
        if home and name and name == os.path.basename(name):
            conf = _deep(conf, _toml(_own_settings(os.path.join(home, f"{name}.config.toml"))[0]) or {})
    for i, arg in enumerate(args):
        if arg in ("-c", "--config"):
            value = args[i + 1] if i + 1 < len(args) else ""
        elif arg.startswith("--config="):
            value = arg.removeprefix("--config=")
        elif arg.startswith("-c"):
            value = arg[2:].removeprefix("=")
        elif (name := profile(i)) is not None:
            value = f"profile={name}"
        else:
            continue
        found = _toml(value)
        if found is None:   # as Codex does: then it is a text
            name, _, text = value.partition("=")
            found = _toml(f"{name} = {json.dumps(text.strip())}")
        conf = _deep(conf, found or {})
    return conf


_KEY_HELPER = ""   # no variable has this name


def _settings_env(found):
    """The env of a settings file; _KEY_HELPER is in it when a command of the person gives the key."""
    return {**_table(_table(found).get("env")), **({_KEY_HELPER: True} if _text(_table(found).get("apiKeyHelper")) else {})}


def _claude_settings(folder=""):
    """(the env of the person's own Claude Code settings, the file, whether it is there and cannot be read). folder: the one that
    the trial names, if any."""
    path = os.path.join(folder or os.environ.get("CLAUDE_CONFIG_DIR") or str(Path.home() / ".claude"), "settings.json")
    text, bad = _own_settings(path)
    try:
        return _settings_env(json.loads(text)) if text else {}, _short(path), bad
    except (ValueError, RecursionError):
        return {}, _short(path), True


def _claude_keys(own, env, drop):
    """The keys that Claude Code gets, by name: its settings win over the variables."""
    return {name: key for name in _CLAUDE_KEYS if (key := _text(own.get(name)) or _given(name, env, drop))}


def _same_key(mine, theirs):
    """The name in mine of a key that theirs has too; "" for none. The token of Claude Code goes before its key."""
    return next((name for name in sorted(mine, reverse=True) if mine[name] and mine[name] in theirs.values()), "")


def _settings_option(args, folder):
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
        if _FILE_NAME.fullmatch(value):   # one that is not a whole path lies in the workspace, which is not there yet
            value, name = os.path.normpath(os.path.join(folder, value)), _short(value)
            text = _own_settings(value)[0] if os.path.isabs(value) else ""
        try:
            env = _settings_env(json.loads(text))
        except (ValueError, RecursionError):
            return {}, name
    return env, ""


_NAMES = "ANTHROPIC_BASE_URL|ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN|OPENAI_BASE_URL|OPENAI_API_KEY|CODEX_API_KEY|CLAUDE_CODE_OAUTH_TOKEN|CODEX_ACCESS_TOKEN"
_WORD_GIVEN = re.compile(rf"\b({_NAMES}|CODEX_HOME|CLAUDE_CONFIG_DIR)=[\"']?(\$\{{[^}}]*\}}|[^\s\"';&|)]+)", re.ASCII)
_SHELL_REF = re.compile(r"\$(?:([A-Za-z_]\w*)|\{([A-Za-z_]\w*)(?::?-([^}]*))?\})", re.ASCII)
_NO_USER = re.compile(r"^--setting-sources[=\n](.*)$", re.MULTILINE)
_FILE_NAME = re.compile(r"[\w./~ -]+", re.ASCII)   # else it can be a text with a key in it
_STARTING_FILE = "the starting files, .claude/"


class Call:
    """One agent as the trial starts it (the worker with its account call, or the reporter), and what it gets: env from the
    trial, but for drop the caller's own variables too. direct: it runs here, so that its command line and its variables get
    there together. boxed: the caller's own keys and settings do not get there. The env of the cell's [adapters] and [environments] table, an address in the words of its runner or its
    adapter, and for Claude Code the settings in the starting files count too."""

    def __init__(self, spec, cell, harness, auth, env, drop, direct, boxed, state=None):
        from .claude_code import ClaudeCode
        from .codex import Codex
        from .generic import Declarative
        self.cell, self.auth, self.env, self.direct = cell, auth, {k: str(v) for k, v in env.items()}, direct
        runner = {} if _is_reporter(cell) else _table(cell.get("runner") or spec.get("runner"))
        given, handing = env, runner
        if isinstance(harness, Declarative):   # it hands over what its table has
            given = {**env, **_env(harness.conf.get("env")), **(_env(harness.conf.get("clean_env")) if cell.get("config") != "user" else {})}
            handing = {**runner, "args": _strings(runner.get("args")) + _strings(harness.conf.get("execute"))}
        self.withheld = withheld(auth, spec, cell, given, state, handing)   # the caller's own that would count before the sign-in
        drop = (*drop, *self.withheld)
        self.drop, self.boxed = NO_CALLERS_KEY if boxed else drop, boxed
        self.is_codex, self.is_claude, self.own = (isinstance(harness, kind) for kind in (Codex, ClaudeCode, Declarative))
        self.codex, self.claude, self.reads, self.unsure = self.is_codex, self.is_claude, False, False
        self.spec, self.state = spec, state or {}
        self.places, self.args, self.reporter, self.fixture = {}, list(auth.extra_args()), _is_reporter(cell), ""
        self.taken, self.helper = drop, False   # what the sign-in takes away; whether a command in the starting files gives the key
        if not self.reporter:
            name = cell.get("environment") or _table(spec.get("trial")).get("environment") or ""
            self._give(_env(_table(_table(spec.get("environments")).get(name)).get("env")), f"[environments.{name}]")
            self._give(_env(spec.get("env")), "[env]")
            self._give(_env(cell.get("env")), f"the env of cell {cell.get('id')}")
        self._give(auth.env(), f"[auth.{auth.profile}]")
        clean = cell.get("config") != "user" or bool(cell.get("agent_configuration"))
        # A step of the trial may sign Codex in before this call. A clean worker has its copy by then.
        self.mends = (self.reporter or not clean) and any(
            step.get("signs_in") is not None or _CODEX_LOGIN.search(str(step.get("run"))) for key in ("setup", "preflight") for step in spec.get(key) or ())
        self.execute, table = [], f"[adapters.{cell.get('harness')}]"
        if self.is_codex:
            self.reads = not clean and "--ignore-user-config" not in [*(cell.get("args") or ()), *self.args]
        elif self.is_claude:
            self.reads = not clean or not auth.isolates_config and not cell.get("agent_configuration")
            of = _NO_USER.search("\n".join([*self.args, *_strings(cell.get("args"))]))
            self.reads = self.reads and not (of and "user" not in of[1])
        elif self.own:
            self.execute = _strings(harness.conf.get("execute"))
            self._give(_env(harness.conf.get("env")), table, True)
            if clean:
                self._give(_env(harness.conf.get("clean_env")), table, True)
            self.args = [*self.execute, *_strings(cell.get("args")), *self.args]
            # one that gives the agent a folder of its own is as a clean cell
            self._give(self._words_give(self.execute)[0], table, True)
            at_home = "{config_dir}" in self.env.get("HOME", "")
            codex, claude = self._starts("codex"), self._starts("claude")
            self.codex = "{config_dir}" in self.env.get("CODEX_HOME", "") and not claude or codex and (at_home or "--ignore-user-config" in self.args)
            self.claude = "{config_dir}" in self.env.get("CLAUDE_CONFIG_DIR", "") and not codex or claude and at_home
            self.unsure = not self._starts("codex") and not self._starts("claude")
        self.in_box = boxed and self.reads   # shortcut: a docker runner that mounts ~/.claude does read it, until one asks for more
        self.reads = self.reads and not boxed
        if self.reporter:
            return
        words, handed = self._words_give(_strings(runner.get("prefix")) + _strings(runner.get("args")))
        for name, value in words.items():
            self._give({name: value}, self.places.get(name) or "your shell" if name in handed else "the runner", True)
        self.fixture = fixture = _table(spec.get("task")).get("fixture_dir") or ""
        for name in ("settings.json", "settings.local.json") if fixture and self.claude and not self.unsure else ():
            try:   # it wins over all of these
                found = json.loads(_own_settings(os.path.join(fixture, ".claude", name))[0])
                self._give(_env(_table(found).get("env")), _STARTING_FILE + name, True)
                self.helper = self.helper or _KEY_HELPER in _settings_env(found)
            except (ValueError, RecursionError):
                continue

    def _words_give(self, words):
        """The variables that these words set: docker takes the value that its own caller has, and so does a shell for $NAME
        (the second result names those)."""
        out, handed = {}, set()

        def give(word, named):
            for name, value in _WORD_GIVEN.findall(word):
                of = _SHELL_REF.fullmatch(value)   # else it keeps its $, and ajx cannot tell
                handed.discard(name)
                if of and (known := _given(of[1] or of[2], self.env, self.taken)) and (of[1] or of[2]) == name:
                    handed.add(name)
                known = known or of[3] or "" if of else value
                out[name] = known if known or name.endswith("_URL") or "-" in value else value
            if named and re.fullmatch(_NAMES, word) and (value := _given(word, self.env, self.taken)):
                out[word] = value
                handed.add(word)
        for i, word in enumerate(words):
            option, one, value = word.partition("=")
            if not one and i:
                option, value = words[i - 1], word
            if option == "--env-file":
                for line in _own_settings(value)[0].split("\n") if value else ():
                    if not line.strip().startswith("#"):
                        give(line.strip(), True)
                continue
            give(word, False)
            give(value, option in ("-e", "--env"))
        return out, handed

    def _give(self, env, place, over=False):
        """Later ones win. Not over: self.env has it already, or it is weaker."""
        self.places.update(dict.fromkeys(env, place))
        self.env = {**self.env, **env} if over else {**env, **self.env}

    def _starts(self, program):
        """A command of the trial's own names this program."""
        i = next((i for i, word in enumerate(self.execute) if word.rstrip("/").rpartition("/")[2] == program), None)
        return i is not None and (i == 0 or not self.execute[i - 1].startswith("-"))

    def key_elsewhere(self):
        """(why this agent may not get its API key: the key goes without an address, and the person's own settings, which the
        agent does not read, send this very key to another one; a line for what ajx cannot tell for sure). No value of a
        setting is told."""
        from .codex import CodexChatGPT
        if (isinstance(self.auth, CodexChatGPT) and not self.boxed and not self.mends and (self.codex or self._starts("codex"))
                and (why := self.auth.no_account(self))):
            return why, ""
        why, note = self._key_elsewhere()
        return why, "" if why else self.payer_changes() or note or self._only_login() or self._token_first()

    def _only_login(self):
        """The trial names the login that the agent saved. ajx cannot tell whether there is one, and until now a key of the shell
        paid."""
        kept = payers.kept(self.auth, self.withheld)
        if self.boxed or not kept or not payers.login_pays(self.auth, self.env):
            return ""
        return (f"auth {self.auth.profile}{payers.LOGIN_ALONE}{payers.not_used(kept)}. To use it, "
                f"{payers.pay_with(self.auth, kept[0])}")

    def _token_first(self):
        """The type is for the key and for the token, the shell has both, and the trial names neither: Claude Code takes the token."""
        names = ("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY")
        if (self.auth.plugin_name != "anthropic-api" or self.boxed or not self.claude and not self._starts("claude") or any((self.env.get(name) or "").strip() or name in (self.auth.conf.get("required_env") or ()) for name in names)
                or not all(os.environ.get(name, "").strip() and not env_name_matches(name, self.drop) for name in names)):
            return ""
        return f"auth {self.auth.profile}: {payers.TOKEN_FIRST}, because Claude Code takes the token first. To pay with the key, {payers.pay_with(self.auth, names[1])}"

    def payer_changes(self):
        """An older ajx handed a credential of the caller's, which this call does not get, to calls like it in the trial's output
        folder. What this ajx made says kept_from_agent."""
        from .codex import CodexChatGPT, pay_with
        names = payers.kept(self.auth, self.withheld)
        if self.boxed or not names:
            return ""
        runs = os.path.join(_table(self.spec.get("trial")).get("output_dir") or os.devnull, "runs")
        for run in sorted(os.listdir(runs)) if os.path.isdir(runs) else ():
            if not self.reporter and not re.fullmatch(re.escape(f"{self.cell['id']}-r") + "[0-9]+", run):
                continue
            text = _own_settings(os.path.join(runs, run, "state.json"))[0]
            if not text or '"kept_from_agent"' in text:
                continue
            with contextlib.suppress(OSError, ValueError, RecursionError, LookupError, TypeError, AttributeError):   # a damaged one says nothing
                state = json.loads(text)
                paid = (state["extract"]["harness"] == self.cell["harness"] if self.reporter else
                        state["stages"]["execute"]["status"] in ("done", "error", "interrupted", "running"))
                had = read_json(os.path.join(runs, run, "environment.json"), {}).get("caller_env_names", ())
                if paid and (name := next((name for name in names if name in had), "")):
                    who, cure = f"the sign-in that auth {self.auth.profile} names", f"go on with that one, start a new output folder and {payers.pay_with(self.auth, names[0] if name.endswith('_BASE_URL') else name)}"   # of a gateway that signs in: what says so stands first
                    if isinstance(self.auth, CodexChatGPT) and not self.env.get("CODEX_API_KEY") and not self.env.get("CODEX_ACCESS_TOKEN"):
                        who, cure = f"the ChatGPT account in {self.auth.sign_in_source().parent}", f"go on with the key, start a new output folder and {pay_with(name)}"
                    return f"{payers.PAYER_CHANGES}{who} pays. Earlier calls of this trial ({run}) got {name} from your shell. To {cure}"
        return ""

    def _key_elsewhere(self):
        why, note = self._codex_elsewhere() if self.codex else self._claude_elsewhere() if self.claude else ("", "")
        if (self.unsure or self.in_box) and why:
            return "", why + _LEAVE
        return (why, note) if why or note else self._login_elsewhere()

    def _login_elsewhere(self):
        """The same from the other side: a login (of Claude or ChatGPT, or its token) goes to an address that is not its own. Who
        does that on purpose gets a line. It is refused when the address belongs to a key of the shell that this sign-in takes away."""
        from .codex import _OPENAI_ITSELF, CodexChatGPT, OpenAIApi
        goes, fine = " goes to another address by ", ". Leave it as it is when you mean that; else take the address away"
        words = [*self.args, *_strings(self.cell.get("args"))]
        if self.is_claude or self._starts("claude"):
            own, file = _claude_settings(self.env.get("CLAUDE_CONFIG_DIR"))[:2] if self.reads or not self.is_claude and not self.claude else ({}, "")
            given = _settings_option(words, self.fixture)[0]
            login = "your Claude login"
            if _given("CLAUDE_CODE_OAUTH_TOKEN", self.env, self.drop):
                login = "the login in CLAUDE_CODE_OAUTH_TOKEN"
            elif (not file or self.boxed) and not _claude_keys({}, self.env, self.drop):
                return "", ""   # there is none
            place = "--settings" if _text(given.get(_CLAUDE_BASE)) else file if _text(own.get(_CLAUDE_BASE)) else self.places.get(_CLAUDE_BASE) or "your shell"
            own = {**own, **given}
            address = _text(own.get(_CLAUDE_BASE)) or _given(_CLAUDE_BASE, self.env, self.drop)
            keys, shell = _claude_keys(own, self.env, self.drop), _claude_keys({}, {}, ())
            keys = {_CLAUDE_KEYS[0]: keys[_CLAUDE_KEYS[0]]} if keys.get(_CLAUDE_KEYS[0]) else keys   # it goes before the key
            if (keys and shell and "$" not in keys[_same_key(keys, keys)] and _elsewhere(address, _ANTHROPIC_ITSELF) and place == "your shell" and not _same_key(keys, shell)
                    and not _claude_in_cloud(self.env, self.drop, own)):
                return "", (f"the key of auth {self.auth.profile} ({_same_key(keys, keys)}){goes}{_CLAUDE_BASE} in your shell, which is there "
                            f"for another key{fine}")
            if (not _elsewhere(address, _ANTHROPIC_ITSELF) or keys or _claude_in_cloud(self.env, self.drop, own)
                    or own.get(_KEY_HELPER) or self.helper):
                return "", ""
            if place == "your shell" and shell:
                at, conf = f"[auth.{self.auth.profile}]", self.auth.conf
                how = f' and "{_CLAUDE_BASE}" added to its unset' if conf.get("unset") else f' and unset = ["{_CLAUDE_BASE}"]'
                if _alone(self.cell, self.auth):
                    at = ('a sign-in for the reporter alone: auth = "report" under [reporter], and [auth.report]'
                          + (f" as a copy of {at}" if conf else ""))
                return (f"{login} would go to the {_CLAUDE_BASE} of your shell, which is there for its {_same_key(shell, shell)}: auth "
                        f'{self.auth.profile} takes only that key away. Write {at} with type = "{self.auth.plugin_name}"{how}'), ""
            return "", f"{login}{goes}{_CLAUDE_BASE} in {place}{fine}"
        key, name, _ = self._codex_key()
        shell = os.environ.get("OPENAI_API_KEY", "").strip()
        if (self.is_codex and isinstance(self.auth, OpenAIApi) and key and "$" not in key and shell and shell != key and not self.env.get("OPENAI_BASE_URL")
                and _elsewhere(_given("OPENAI_BASE_URL", self.env, self.taken), _OPENAI_ITSELF)):
            return "", f"the key of auth {self.auth.profile} ({name}){goes}OPENAI_BASE_URL in your shell, which is there for another key{fine}"
        if (not self.is_codex and not self._starts("codex") or isinstance(self.auth, OpenAIApi)
                or _given("CODEX_API_KEY", self.env, self.drop)):
            return "", ""
        reads, saved, file = self.reads or not self.is_codex and not self.codex, isinstance(self.auth, CodexChatGPT), self._config_file("")
        login = "the login in CODEX_ACCESS_TOKEN"
        if not _given("CODEX_ACCESS_TOKEN", self.env, self.drop):
            folder = str(self.auth.sign_in_source().parent) if saved else os.path.dirname(file)
            key, there = _saved_key(folder)
            if key or not there or self.in_box or not saved and not reads:
                return "", ""
            login = f"the login in {_short(os.path.join(folder, 'auth.json'))}"
        conf = (_toml(_own_settings(file)[0]) or {}) if reads else {}
        place = _short(file) if _codex_setting(conf)[0] else "args"
        setting, _, _, own = _codex_setting(_codex_args(conf, words, os.path.dirname(file) if reads else ""))
        if setting and own:
            return "", f"{login}{goes}{setting} in {place}{fine}"
        if _elsewhere(self.auth.env().get("OPENAI_BASE_URL"), _OPENAI_ITSELF):
            return "", (f"{login}{goes}OPENAI_BASE_URL in {self.places.get('OPENAI_BASE_URL')} when Codex is older than 0.119.0; a newer one does "
                        f"not read it{fine}")
        return "", ""

    def _codex_key(self):
        """(the key that Codex uses, where it stands, the folder of a saved sign-in). A CODEX_API_KEY goes before the one that
        `codex login` saved."""
        from .codex import CodexChatGPT, OpenAIApi
        key = _given("CODEX_API_KEY", self.env, self.drop)
        if isinstance(self.auth, OpenAIApi):
            own = self.auth._own(self.env)
            return (self.auth._route(self.env, self.drop)[0], "OPENAI_API_KEY", "") if own is None else (own, "CODEX_API_KEY", "")
        if isinstance(self.auth, CodexChatGPT) and not key and not self.in_box and not _given(
                "CODEX_ACCESS_TOKEN", self.env, self.drop):   # a token goes before the file, and is not for another address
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
        if (isinstance(self.auth, OpenAIApi) or not self.is_codex or self.reads or not self.direct   # openai-api does so itself
                or self._chooses_provider()):
            return ""
        base, key = str(self.auth.env().get("OPENAI_BASE_URL", "")).strip(), self._codex_key()[0]
        beside = str(self.auth.env().get("OPENAI_API_KEY", "")).strip()
        # Beside another key the address is for that one.
        return base if _PLAIN_ADDRESS.fullmatch(base) and key and beside in ("", key) else ""

    def _codex_has_address(self):
        """ajx hands this call the address of its key."""
        from .codex import OpenAIApi
        return bool(isinstance(self.auth, OpenAIApi) and self.auth._route(self.env, self.drop)[1] or self.codex_address())

    def _codex_cure(self, key, folder):
        if folder:
            return _cure(self.cell, self.auth, "OPENAI_BASE_URL", "codex-chatgpt", "https://api.openai.com/v1")
        return _cure(self.cell, self.auth, "OPENAI_BASE_URL", "openai-api", "https://api.openai.com/v1", _codex_key_held(self.auth, key),
                     ", or use the auth type codex-provider")

    def _config_file(self, folder):
        """The config.toml beside the sign-in, else the one that the agent reads, else the person's own."""
        from .codex import CodexChatGPT
        home = ""
        if self.reads:
            home = str(self.auth.sign_in_source().parent) if isinstance(self.auth, CodexChatGPT) else self.env.get("CODEX_HOME", "")
        return os.path.join(folder or home or own_codex_home(), "config.toml")

    def _codex_settings(self, folder):
        """(setting, file, the keys of the person that it sends there, whether ajx cannot read it), of that file"""
        path = self._config_file(folder)
        text, bad = _own_settings(path)
        conf = _toml(text)
        if bad or conf is None:
            return "", _short(path), [], True
        setting, names, keys, own = _codex_setting(conf)
        if own:   # CODEX_API_KEY or the one that `codex login` saved, else OPENAI_API_KEY (before 0.35.0)
            saved, there = _saved_key(os.path.dirname(path))
            names, keys = [*names, "CODEX_API_KEY"], [*keys, saved]
            if not there and not os.environ.get("CODEX_API_KEY"):
                names.append("OPENAI_API_KEY")
        return setting, _short(path), [key for key in [*keys, *(os.environ.get(name, "").strip() for name in names if name)] if key], False

    def _codex_elsewhere(self):
        from .codex import _OPENAI_ITSELF, OpenAIApi
        key, name, folder = self._codex_key()
        if not key and not folder or self._codex_has_address():
            return "", ""
        cure = self._codex_cure(key, folder)
        if key and not self.reads and any(map(_CHOOSES_PROFILE.match, self.args)):
            return f"the args of auth {self.auth.profile} name a profile of your own Codex folder, which this agent does not read{cure}", ""
        if self._chooses_provider():
            return "", ""
        setting, file, keys, unread = self._codex_settings(folder)
        # For a key beside it, also when `unset` takes it away. In a box only the trial's.
        base = _given("OPENAI_BASE_URL", self.env, ("OPENAI_BASE_URL",) if self.boxed or isinstance(self.auth, OpenAIApi) else ())
        if self.reads and (setting or unread):
            return "", ""
        if unread:
            return "", _cannot_read(file)
        if setting and key in keys:
            return f"{setting} in {file} sends this key ({name}) to another address, and this agent does not read that file{cure}", ""
        if key and _elsewhere(base, _OPENAI_ITSELF) and (
                (_given("OPENAI_API_KEY", self.env, self.drop) or key) == key
                or self.auth.env().get("CODEX_API_KEY") and self.auth.env().get("OPENAI_BASE_URL")):   # it can be for what the agent works on
            return "", (f"OPENAI_BASE_URL in {self.places.get('OPENAI_BASE_URL') or 'your shell'} is a variable that Codex reads only before "
                        f"0.119.0, and this agent has a key ({name}){cure}{_LEAVE}")
        if setting and not keys and not folder:
            return "", f"{setting} in {file} names another address, and this agent, which has a key ({name}), does not read that file{cure}{_LEAVE}"
        if setting and folder:
            return "", (f"{setting} in {file} names another address, and this agent does not read that file: it uses the sign-in in "
                        f"{_short(os.path.join(folder, 'auth.json'))}, at OpenAI. For the other address use the auth type codex-provider")
        return "", ""

    def _claude_cure(self, more=""):
        return _cure(self.cell, self.auth, _CLAUDE_BASE, self.auth.plugin_name, "https://api.anthropic.com", more=more)

    def _bare_claude_keys(self):
        """The keys that go to Claude Code without an address."""
        own = _claude_settings(self.env.get("CLAUDE_CONFIG_DIR"))[0] if self.reads else {}   # one that cannot be read names no address
        given, bad = _settings_option(self.args, self.fixture)
        own = {**own, **given}
        return {} if bad or _claude_has_address(self.env, self.drop, own) else _claude_keys(own, self.env, self.drop)

    def _claude_elsewhere(self):
        keys = self._bare_claude_keys()
        own, file, bad = _claude_settings()
        at = self.env.get("CLAUDE_CONFIG_DIR")
        if self.reads and (not at or _short(os.path.normpath(os.path.join(at, "settings.json"))) == file):
            own, bad = {}, False   # it reads them
        if not keys:
            return "", ""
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
            return self.own and "$" not in self.env.get(name, "") and self.places.get(name, "").startswith(("[adapters.", "[auth.", "the runner"))
        settings = {}
        if self.reads and self.is_claude:
            settings, file, _ = _claude_settings(self.env.get("CLAUDE_CONFIG_DIR"))
            if _elsewhere(settings.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):
                out.append((_claude_keys(settings, self.env, self.drop), f"{_CLAUDE_BASE} in {file}", True, True))
        cloud = _claude_in_cloud(self.env, self.drop, settings)
        claudes, place = (self.is_claude or self.own and self._starts("claude")) and not cloud, self.places.get(_CLAUDE_BASE, "")
        if _elsewhere(self.env.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):   # a clean one may not read the starting files
            out.append((_claude_keys(settings, self.env, self.drop), f"{_CLAUDE_BASE} in {place}",
                        sure(_CLAUDE_BASE) and not cloud
                        or claudes and not place.startswith(_STARTING_FILE) and "$" not in self.env[_CLAUDE_BASE], True))
        if self.is_claude or self.own:
            given, bad = _settings_option(words, self.fixture)
            keys = _claude_keys({**settings, **given}, self.env, self.drop)
            if bad:
                out.append((keys, f"a --settings that ajx cannot read ({bad})", False, True))
            elif _elsewhere(given.get(_CLAUDE_BASE), _ANTHROPIC_ITSELF):
                out.append((keys, f"{_CLAUDE_BASE} in --settings", claudes, True))
        key, name, folder = self._codex_key()
        if self.is_codex or self.own and self._starts("codex"):
            conf = (_toml(_own_settings(self._config_file(folder))[0]) or {}) if self.reads else {}
            setting, names, texts, itself = _codex_setting(_codex_args(conf, words, os.path.dirname(self._config_file(folder)) if self.reads else ""))
            place = _short(self._config_file(folder)) if setting and _codex_setting(conf)[0] == setting else "args"
            keys = {**{of: _given(of, self.env, self.drop) for of in names}, **{f"its text {i}": text for i, text in enumerate(texts)},
                    **({name: key} if itself else {})}
            if setting:
                out.append((keys, f"{setting} in {place}", True, False))
        if _elsewhere(self.env.get("OPENAI_BASE_URL"), _OPENAI_ITSELF):
            keys = {each: _given(each, self.env, self.drop) for each in ("OPENAI_API_KEY", "CODEX_API_KEY")}
            if keys["OPENAI_API_KEY"]:   # else the address is beside another key
                del keys["CODEX_API_KEY"]
            if self.is_codex and (not keys["OPENAI_API_KEY"] or self._codex_has_address()):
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
            setting, _, _, unread = self._codex_settings(folder)
            if self._codex_has_address() or self._chooses_provider() or self.reads and (setting or unread):   # that file says where it goes
                return "", ""
            keys, cure = {name: key}, self._codex_cure(key, folder)
        for theirs, setting, sure, claude in uses:
            name = _same_key(keys, theirs)
            if claude != self.claude or not name:
                continue
            # Claude Code takes the token before the key.
            sure = sure and (not claude or (theirs.get(_CLAUDE_KEYS[0]) or keys[name]) == keys[name])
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
    return bool(_text(own.get(_CLAUDE_BASE)) or _given(_CLAUDE_BASE, env, drop)) or _claude_in_cloud(env, drop, own)


def _claude_in_cloud(env, drop, own):
    """It sends no key of Anthropic's at all."""
    return any((_text(own.get(name)) or _given(name, env, drop)).lower() not in ("", "0", "false", "no", "off")
               for name in ("CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"))


def callers_drop(ctx):
    """What of the caller's own variables does not reach the agent of this call: in a box no key does."""
    return NO_CALLERS_KEY if _boxed(ctx) else (*(ctx.get("unset_env") or ()), *withheld_from(ctx, ctx.get("env") or {}))


def _boxed(ctx):
    from .generic import DockerRunner
    return bool(ctx.get("environment_profile")) or isinstance(ctx.get("runner"), DockerRunner)


def call_of(ctx, harness):
    """The call that ctx starts."""
    from ..environments import EnvironmentRunner
    from .generic import LocalRunner
    direct = type(ctx.get("runner")) in (LocalRunner, EnvironmentRunner, type(None))
    return Call(ctx.get("spec") or {}, ctx["cell"], harness, ctx["auth"], ctx.get("env") or {}, callers_drop(ctx), direct, _boxed(ctx), ctx.get("state"))


def key_stays(ctx, harness):
    why = call_of(ctx, harness).key_elsewhere()[0] if ctx.get("auth") else ""
    if why:
        raise RuntimeError(why)
