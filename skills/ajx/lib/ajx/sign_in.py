"""What doctor can tell about an agent's sign-in without a model call and without reading a secret."""

import json
import os
import re
import shutil
from datetime import datetime, timezone
from typing import NamedTuple

from . import payers
from .base import _ENV_REF, Auth, probe_failure
from .payers import agent_of, ask_aws, pay_with

UNKNOWN = "unknown"  # not a built-in agent: AJX knows no way to ask it
NONE = "none"        # the simulated agent: there is no sign-in
SHOWN = "shown"      # the provider answered with who this is
GIVEN = "given"      # a sign-in is there; whether the provider takes it is open
OPEN = "open"        # nothing here can tell
OUT = "out"          # there is no sign-in, or it has ended

# The oldest versions whose status command is safe to run. An older claude takes the words for a task
# (before 2.1.41) or can lose a sign-in that it is renewing (fixed in 2.1.317) or leave a lock behind
# (fixed in 2.1.325).
CLAUDE_STATUS_SINCE = (2, 1, 325)
CODEX_STATUS_SINCE = (0, 30, 0)
CODEX_KEY_SINCE = (0, 44, 0)  # the first that reads CODEX_API_KEY


def asks_own_status(auth):
    """The identity of auth is the agent's own status command, not a command of the trial. Ask it before
    identity(), which fills it in."""
    return auth.name in ("kiro-login", "cursor-login") and not auth.conf.get("identity_cmd")


def saved_env(auth, env):
    """(env with the sign-in that a run copies, where it lies now; whether the auth type says where). A plugin
    that copies another sign-in than its base class does not say it by inheriting the base class's answer."""
    kinds = type(auth).__mro__
    says, copies = (next((i for i, kind in enumerate(kinds) if name in vars(kind)), len(kinds))
                    for name in ("saved_sign_in_env", "prepare"))
    if says == len(kinds) or says > copies:
        return env, False
    return {**env, **auth.saved_sign_in_env()}, True


# The agent's own words only: a wrapper may print the version of another program first.
CLAUDE_VERSION = re.compile(r"([0-9]{1,9})\.([0-9]{1,9})\.([0-9]{1,9}) \(Claude Code\)")
CODEX_VERSION = re.compile(r"codex(?:-cli)? v?([0-9]{1,9})\.([0-9]{1,9})\.([0-9]{1,9})")


def _at_least(version, words, since):
    found = words.search(version)
    return bool(found) and tuple(map(int, found.groups())) >= since


def old_codex(version):
    """A Codex that does not read CODEX_API_KEY yet."""
    return bool(CODEX_VERSION.search(version)) and not _at_least(version, CODEX_VERSION, CODEX_KEY_SINCE)


def _given(env, *names):
    return next(((GIVEN, f"{name} is set") for name in names if env.get(name)), None)


_CREDENTIAL_NAME = re.compile("key|token|secret|password|credential", re.IGNORECASE)


def _credential_refs(auth):
    """The variables with which a profile hands a sign-in over to a model provider of the person's own, or to a
    plugin's. An address, a region or a PATH is no sign-in. The variables that an agent itself reads are known by
    name: a token of another service is not its sign-in."""
    conf = auth.conf.get("env") or {}
    names = [*auth.required_env, *(key for key in sorted(conf) if _ENV_REF.search(str(conf[key])))]
    return [name for name in names if _CREDENTIAL_NAME.search(name)]


class Query(NamedTuple):
    """What an answer depends on."""
    harness: object
    auth: object
    clean: bool      # it runs with a fresh configuration folder
    env: dict        # the agent's own environment
    args: list       # what the cell adds to its command line
    binary: str
    folder: object   # the one it works in: its settings files count
    run: object      # run(folder, env, *argv) starts one free command there; None when the agent works elsewhere
    kept: tuple = ()  # the caller's own that the sign-in keeps from it (payers.kept)
    said: object = str   # the words for what a command printed (given.answer)

    def ask(self, *argv):
        return self.run(self.folder, self.env, *argv)

    def passes(self, *words):
        """An argument of its command line holds one of words."""
        return any(word in str(arg) for arg in [*self.auth.extra_args(), *self.args] for word in words)


def not_used(query, out=False):
    """What doctor adds about the credentials of the shell that the sign-in of the trial keeps from this agent. _codex says its own."""
    from .builtin.codex import CodexChatGPT
    if not query.kept or isinstance(query.auth, CodexChatGPT) and not query.env.get("CODEX_API_KEY") and not query.env.get("CODEX_ACCESS_TOKEN"):
        return ""
    return (f". {payers.not_used(query.kept)}"
            + (f": to use it, {pay_with(query.auth, query.kept[0])}" if out else ""))


def pays_first(query):
    """A credential that Claude Code takes before the AWS account that an identity_cmd of the trial asks for; "" for none."""
    conf = getattr(query.auth, "conf", None)   # a plugin's own Auth may keep none
    argv = conf.get("identity_cmd") if isinstance(conf, dict) else None
    if (not isinstance(argv, list) or not query.env.get("CLAUDE_CODE_USE_BEDROCK") or agent_of(query.auth) != "claude-code"
            or not re.search(r"\baws\b", " ".join(map(str, argv)), re.ASCII)):
        return ""
    return next(filter(query.env.get, ("CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK")), "")


def sign_in_of(query):
    """(state, text): what is known about the sign-in of an agent."""
    state, text = _sign_in_of(query)
    if state == OUT and not type(query.auth).__module__.startswith("ajx."):
        return OPEN, f"{text}; the auth plugin {query.auth.name} may sign it in"
    return state, text


def _sign_in_of(query):
    name, auth, env = query.harness.name, query.auth, query.env
    if name == "console-demo":
        return NONE, ""
    if not type(query.harness).__module__.startswith("ajx.builtin."):
        return UNKNOWN, ""
    if not type(auth).__module__.startswith("ajx."):
        if found := _given(env, *_credential_refs(auth)):
            return found
    if name == "claude-code":
        return _claude(query)
    if name == "codex":
        return _codex(query)
    if name == "kiro-cli":
        given = _given(env, "KIRO_API_KEY")   # a saved login goes before it
        if given and query.run is not None:
            state, text = _status(query._replace(env={key: value for key, value in env.items() if key != "KIRO_API_KEY"}), "kiro-cli", "whoami")
            if state == GIVEN:
                return GIVEN, f"{text}. Kiro CLI takes this saved login before KIRO_API_KEY"
        return given or _status(query, "kiro-cli", "whoami")
    if name == "cursor-agent":
        return _given(env, "CURSOR_API_KEY") or _status(query, query.binary, "status")
    if name == "gemini-cli":
        return _gemini(query)
    if name == "copilot-cli":
        return _given(env, "COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN") or (
            OPEN, "GitHub Copilot CLI has no command that says whether it is signed in")
    return UNKNOWN, ""


_SIGNED_OUT = re.compile(r"\bnot (currently )?(logged|signed) in\b|\bnot authenticated\b", re.IGNORECASE)
# What aws says about the sign-in itself. A question that did not get through says nothing about it.
_AWS_SIGNED_OUT = re.compile(r"credentials|expired|\bsso\b|InvalidClientTokenId|SignatureDoesNotMatch|AuthFailure|"
                             r"config profile .* could not be found|aws (sso )?login", re.IGNORECASE)


def says_signed_out(text):
    """The text of a status command says so."""
    return bool(_SIGNED_OUT.search(text))


def _status(query, *argv):
    if query.run is None:
        return OPEN, ""
    asked = f"`{' '.join([os.path.basename(argv[0]), *argv[1:]])}`"
    probe = query.ask(*argv)
    if says_signed_out(probe["output"]):
        return OUT, f"not signed in, says {asked}"
    if probe["ok"]:
        return GIVEN, f"signed in, says {asked}"
    return OPEN, f"{asked} gave no answer ({probe_failure(probe)})"


def _one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit - 3] + "..."


def _any_file(folder, *names):
    return any(os.path.exists(os.path.join(folder, name)) for name in names)


def aws_from_settings(query):
    """Claude Code gets its AWS sign-in from a command in its own settings: then what aws says is not the answer.
    Only the names of the settings are looked at."""
    folder = query.env.get("CLAUDE_CONFIG_DIR") or os.path.join(query.env.get("HOME", ""), ".claude")
    for file in (os.path.join(folder, "settings.json"), os.path.join(query.folder, ".claude", "settings.json"),
                 os.path.join(query.folder, ".claude", "settings.local.json"), query.harness.managed_settings):
        try:
            with open(file, encoding="utf-8") as text:
                settings = json.load(text)
        except (OSError, ValueError, RecursionError):
            continue
        if isinstance(settings, dict) and (settings.get("awsCredentialExport") or settings.get("awsAuthRefresh")):
            return True
    return query.passes("--settings")


_AWS_FROM_SETTINGS = "`aws sts get-caller-identity` failed, but a command in Claude Code's own settings may sign it in"


def asked_aws(query, failed):
    """The answer for an identity that aws gave: a failure is open when Claude Code gets its AWS sign-in from its
    own settings."""
    if failed and query.harness.name == "claude-code" and not query.auth.conf.get("identity_cmd") and aws_from_settings(query):
        return OPEN, _AWS_FROM_SETTINGS
    return SHOWN, ""


def _claude(query):
    env, here = query.env, query.run is not None
    if env.get("CLAUDE_CODE_USE_BEDROCK"):
        if found := _given(env, "CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK"):
            return found
        if here and shutil.which("aws", path=env.get("PATH", "")):
            probe = query.ask(*ask_aws(["aws", "sts", "get-caller-identity", "--output", "text"], env))
            said = query.said(_one_line(probe["output"]))
            if probe["ok"]:
                return SHOWN, said
            if probe["timed_out"] or not _AWS_SIGNED_OUT.search(probe["output"]):
                return OPEN, f"`aws sts get-caller-identity` gave no answer ({probe_failure(probe)}): {said}"
            if aws_from_settings(query):
                return OPEN, _AWS_FROM_SETTINGS
            return OUT, f"`aws sts get-caller-identity` failed ({probe_failure(probe)}): {said}"
        if env.get("AWS_ACCESS_KEY_ID") and env.get("AWS_SECRET_ACCESS_KEY"):
            return _given(env, "AWS_ACCESS_KEY_ID")
        return OPEN, "Claude Code signs in to Amazon Bedrock with the AWS sign-in, and there is no `aws` program to ask"
    if env.get("CLAUDE_CODE_USE_MANTLE") or env.get("CLAUDE_CODE_USE_ANTHROPIC_AWS"):
        return OPEN, "Claude Code signs in with the AWS sign-in, which AJX does not ask here"
    if env.get("CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD"):
        return OPEN, "Claude Code signs in with the Google sign-in, which AJX does not ask here"
    if env.get("CLAUDE_CODE_USE_VERTEX"):
        return _google(query)
    if env.get("CLAUDE_CODE_USE_FOUNDRY"):
        return _given(env, "ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "AZURE_CLIENT_SECRET") or (
            OPEN, "Claude Code signs in to Microsoft Foundry with the Azure sign-in, which AJX does not ask")
    if found := _given(env, "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"):
        return found
    if not here:
        return OPEN, ""
    version = query.ask(query.binary, "--version")
    if not version["ok"]:
        return OPEN, f"`claude --version` gave no answer ({probe_failure(version)})"
    if not _at_least(version["output"], CLAUDE_VERSION, CLAUDE_STATUS_SINCE):
        return OPEN, ("`claude auth status` can say it, but this Claude Code is older than 2.1.325, where asking is safe: "
                      "update it")
    probe = query.ask(query.binary, "auth", "status")
    try:
        status = json.loads(probe["output"], parse_constant=_no_constant)
    except (ValueError, RecursionError):
        status = None
    if not isinstance(status, dict) or not isinstance(status.get("loggedIn"), bool):
        return OPEN, f"`claude auth status` gave no answer ({probe_failure(probe) or 'no JSON'})"

    def out(said):
        said += ", says `claude auth status`"
        if (env.get("ANTHROPIC_BASE_URL") or env.get("ANTHROPIC_CUSTOM_HEADERS") or query.passes("--settings", "--setting-sources")
                or _any_file(query.folder, ".claude/settings.json", ".claude/settings.local.json")):
            return OPEN, said + "; the settings or the gateway of this trial may sign it in"
        return OUT, said + ". Sign in with `claude auth login`"
    if not status["loggedIn"]:
        return out("not signed in")
    ends = _date(status.get("loginExpiresAt"))
    if ends and ends < datetime.now(timezone.utc):
        return out(f"the saved sign-in ended on {ends:%Y-%m-%d}")
    method = status.get("authMethod")
    method = f" ({method})" if isinstance(method, str) and re.fullmatch(r"[a-z_.]{1,30}", method) else ""
    return GIVEN, f"signed in, says `claude auth status`{method}"


def _no_constant(name):
    raise ValueError(name)  # NaN is no JSON


def _date(value):
    if not isinstance(value, str) or not re.fullmatch(
            r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)", value, re.ASCII):
        return None
    try:
        return datetime.fromisoformat(value).astimezone(timezone.utc)
    except (ValueError, OverflowError):
        return None


def _codex(query):
    from .builtin.codex import login_at, pay_with as pay_with_codex, withheld_key
    auth, env = query.auth, query.env
    if auth.name == "codex-provider" or query.passes("model_provider", "profile", "--oss") or "-p" in query.args:
        return _given(env, *_credential_refs(auth)) or (OPEN, "AJX does not know whether this model provider needs a sign-in, and has nothing to ask")
    there, saved = saved_env(auth, env)
    if not saved and type(auth).prepare is not Auth.prepare:
        return OPEN, "The auth plugin copies a sign-in of its own, and only a run does that"
    openai, old_key = auth.name == "openai-api", False
    if why := getattr(auth, "refusal", str)() or getattr(auth, "missing_key", lambda *_: "")(env, auth.unset()):
        return OUT, why
    key = next((name for name in ("CODEX_API_KEY", "CODEX_ACCESS_TOKEN") if env.get(name)), "")
    if openai and (key or query.run is None and env.get("OPENAI_API_KEY")):
        key = "OPENAI_API_KEY"  # ajx gives it to Codex as CODEX_API_KEY
    if key:
        if query.run is not None and key != "CODEX_ACCESS_TOKEN":
            old_key = old_codex(query.ask(query.binary, "--version")["output"])
        if not old_key:
            return GIVEN, f"{key} is set"  # it wins over a saved sign-in
    elif openai and query.run is not None:
        return OUT, "Codex gets no CODEX_API_KEY, the name by which it reads the key: a command of your own has an address"
    if query.run is None:
        return OPEN, ""
    if saved and query.clean:  # ajx copies the file from there
        query = query._replace(env=there)
    version = query.ask(query.binary, "--version")
    if not version["ok"]:
        return OPEN, f"`codex --version` gave no answer ({probe_failure(version)})"
    if not _at_least(version["output"], CODEX_VERSION, CODEX_STATUS_SINCE):
        return OPEN, "`codex login status` can say it, but this Codex is older than 0.30.0, where asking is safe: update it"
    state, text = _status(query, query.binary, "login", "status")
    if state == OUT:
        if old_key:
            text += ". This Codex is older than 0.44.0, the first that reads CODEX_API_KEY: update it"
        elif not saved and not openai and env.get("OPENAI_API_KEY"):
            text += ". Codex does not read OPENAI_API_KEY by itself: use the auth type openai-api, and ajx gives it that key"
        elif saved or query.clean:
            text += f". Sign in with `{login_at(str(auth.sign_in_source().parent)) if hasattr(auth, 'sign_in_source') else 'codex login'}`"
        if not saved and not query.clean and not openai:
            return OPEN, text + "; a model provider in your Codex configuration may not need it"
    elif state == GIVEN and openai and not query.clean:
        return OPEN, "This Codex is older than 0.44.0 and takes a sign-in saved in your Codex folder before this key: update it"
    if saved and (name := withheld_key(env, auth.unset())):   # it paid until now
        text += f". {name} in your shell is not used" + (f": to {pay_with_codex(name)}" if state == OUT else "")
    return state, text


def _google(query):
    """Vertex AI: a key, or Application Default Credentials."""
    env = query.env
    if query.harness.name == "gemini-cli" and (found := _given(env, "GOOGLE_API_KEY")):
        return found
    if file := env.get("GOOGLE_APPLICATION_CREDENTIALS"):
        if query.run is None:  # the name gets there; whether the file does, only that place can say
            return OPEN, ""
        # The agent looks from its own folder.
        if not os.path.exists(os.path.join(query.folder, file)):
            return OUT, f"GOOGLE_APPLICATION_CREDENTIALS names a file that is not there: {file}"
        return _given(env, "GOOGLE_APPLICATION_CREDENTIALS")
    return OPEN, "Vertex AI signs in with Google's Application Default Credentials, which AJX does not ask"


def _gemini(query):
    env, here = query.env, query.run is not None
    if env.get("GOOGLE_GENAI_USE_VERTEXAI"):
        return _google(query)
    if env.get("GOOGLE_GENAI_USE_GCA") != "true" and (found := _given(env, "GEMINI_API_KEY")):
        return found
    # Every Gemini CLI sign-in leaves this folder; these variables, and a .env file, sign in without it.
    home = env.get("GEMINI_CLI_HOME") or env.get("HOME")
    if (here and home and not env.get("GOOGLE_GENAI_USE_GCA") and not env.get("CLOUD_SHELL")
            and not _any_file(home, ".gemini", ".env") and not _any_file(query.folder, ".gemini", ".env")):
        return OUT, (f"Gemini CLI was never signed in: there is no {os.path.join(home, '.gemini')}. "
                     "Start `gemini` once and sign in"
                     + (', or use your GEMINI_API_KEY with auth = "gemini-api"' if os.environ.get("GEMINI_API_KEY") else ""))
    return OPEN, "Gemini CLI has no command that says whether it is signed in"
