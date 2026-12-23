"""What doctor can tell about an agent's sign-in without a model call and without reading a secret."""

import json
import os
import re
import shutil
from datetime import datetime, timezone
from pathlib import Path

from .base import _ENV_REF, Auth, probe_failure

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


def _at_least(version, since):
    found = re.search(r"([0-9]{1,9})\.([0-9]{1,9})\.([0-9]{1,9})", version)
    return bool(found) and tuple(map(int, found.groups())) >= since


def _given(env, *names):
    return next(((GIVEN, f"{name} is set") for name in names if env.get(name)), None)


def _credential_refs(auth):
    """The variables with which a profile of type env or codex-provider hands a sign-in over."""
    conf = auth.conf.get("env") or {}
    return [*auth.required_env, *(key for key in sorted(conf) if _ENV_REF.search(str(conf[key])))]


def sign_in_of(harness, auth, clean, env, binary, run):
    """(state, text) of the sign-in that harness gets from auth in env, the agent's own environment.
    clean: it runs with a fresh configuration folder. run(env, *argv) starts one free command there;
    None when the agent works elsewhere."""
    name = harness.name
    if name == "console-demo":
        return NONE, ""
    if not type(harness).__module__.startswith("ajx.builtin."):
        return UNKNOWN, ""
    if auth.name in ("env", "codex-provider"):
        if found := _given(env, *_credential_refs(auth)):
            return found
    if name == "claude-code":
        return _claude(env, binary, run)
    if name == "codex":
        return _codex(auth, clean, env, binary, run)
    if name == "kiro-cli":
        return _given(env, "KIRO_API_KEY") or _status(env, run, "kiro-cli", "whoami")
    if name == "cursor-agent":
        return _given(env, "CURSOR_API_KEY") or _status(env, run, binary, "status")
    if name == "gemini-cli":
        return _gemini(env, run is not None)
    if name == "copilot-cli":
        return _given(env, "COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN") or (
            OPEN, "GitHub Copilot CLI has no command that says whether it is signed in")
    return UNKNOWN, ""


_NOT_SIGNED_IN = re.compile(r"\bnot (currently )?(logged|signed) in\b|\bnot authenticated\b", re.IGNORECASE)


def _status(env, run, *argv):
    if run is None:
        return OPEN, ""
    asked = f"`{' '.join([os.path.basename(argv[0]), *argv[1:]])}`"
    probe = run(env, *argv)
    if _NOT_SIGNED_IN.search(probe["output"]):
        return OUT, f"not signed in, says {asked}"
    if probe["ok"]:
        return GIVEN, f"signed in, says {asked}"
    return OPEN, f"{asked} gave no answer ({probe_failure(probe)})"


def _one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit - 3] + "..."


def _claude(env, binary, run):
    if env.get("CLAUDE_CODE_USE_BEDROCK"):
        if found := _given(env, "AWS_BEARER_TOKEN_BEDROCK", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"):
            return found
        if run is not None and shutil.which("aws", path=env.get("PATH", "")):
            probe = run(env, "aws", "sts", "get-caller-identity", "--output", "text")
            if probe["ok"]:
                return SHOWN, _one_line(probe["output"])
            return OUT, f"`aws sts get-caller-identity` failed ({probe_failure(probe)}): {_one_line(probe['output'])}"
        if env.get("AWS_ACCESS_KEY_ID") and env.get("AWS_SECRET_ACCESS_KEY"):
            return _given(env, "AWS_ACCESS_KEY_ID")
        return OPEN, "Claude Code signs in to Amazon Bedrock with the AWS sign-in, and there is no `aws` program to ask"
    if env.get("CLAUDE_CODE_USE_VERTEX"):
        return _google(env, run is not None)
    if env.get("CLAUDE_CODE_USE_FOUNDRY"):
        return _given(env, "ANTHROPIC_FOUNDRY_API_KEY", "ANTHROPIC_FOUNDRY_AUTH_TOKEN", "AZURE_CLIENT_SECRET") or (
            OPEN, "Claude Code signs in to Microsoft Foundry with the Azure sign-in, which AJX does not ask")
    if found := _given(env, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"):
        return found
    if run is None:
        return OPEN, ""
    if not _at_least(run(env, binary, "--version")["output"], CLAUDE_STATUS_SINCE):
        return OPEN, ("`claude auth status` can say it, but this Claude Code is older than 2.1.325, where asking is safe: "
                      "update it")
    probe = run(env, binary, "auth", "status")
    try:
        status = json.loads(probe["output"])
    except ValueError:
        status = None
    if not isinstance(status, dict) or not isinstance(status.get("loggedIn"), bool):
        return OPEN, f"`claude auth status` gave no answer ({probe_failure(probe) or 'no JSON'})"
    if not status["loggedIn"]:
        return OUT, "not signed in, says `claude auth status`. Sign in with `claude auth login`"
    try:
        ends = datetime.fromisoformat(status["loginExpiresAt"]).astimezone(timezone.utc)
    except (KeyError, TypeError, ValueError, OverflowError):
        ends = None
    if ends and ends < datetime.now(timezone.utc):
        return OUT, (f"the saved sign-in ended on {ends:%Y-%m-%d}, says `claude auth status`. "
                     "Sign in with `claude auth login`")
    method = status.get("authMethod")
    method = f" ({method})" if isinstance(method, str) and re.fullmatch(r"[a-z_.]{1,30}", method) else ""
    return GIVEN, f"signed in, says `claude auth status`{method}"


def _codex(auth, clean, env, binary, run):
    if auth.name == "codex-provider":
        return OPEN, "AJX does not know whether this model provider needs a sign-in, and has nothing to ask"
    there, saved = saved_env(auth, env)
    if not saved and type(auth).prepare is not Auth.prepare:
        return OPEN, "The auth plugin copies a sign-in of its own, and only a run does that"
    if not saved:
        if found := _given(env, "CODEX_API_KEY", "OPENAI_API_KEY"):
            return found
    if run is None:
        return OPEN, ""
    if saved and clean:  # ajx copies the file from there
        env = there
    if not _at_least(run(env, binary, "--version")["output"], CODEX_STATUS_SINCE):
        return OPEN, "`codex login status` can say it, but this Codex is older than 0.30.0, where asking is safe: update it"
    state, text = _status(env, run, binary, "login", "status")
    if state == OUT:
        if not saved and not clean:
            return OPEN, text + "; a model provider in your Codex configuration may not need it"
        text += ". Sign in with `codex login`"
    return state, text


def _google(env, here):
    """Vertex AI: a key, or Application Default Credentials."""
    if found := _given(env, "GOOGLE_API_KEY"):
        return found
    if file := env.get("GOOGLE_APPLICATION_CREDENTIALS"):
        if here and not os.path.exists(file):
            return OUT, f"GOOGLE_APPLICATION_CREDENTIALS names a file that is not there: {file}"
        return _given(env, "GOOGLE_APPLICATION_CREDENTIALS")
    return OPEN, "Vertex AI signs in with Google's Application Default Credentials, which AJX does not ask"


def _gemini(env, here):
    if env.get("GOOGLE_GENAI_USE_VERTEXAI"):
        return _google(env, here)
    if found := _given(env, "GEMINI_API_KEY"):
        return found
    # Every Gemini CLI sign-in leaves this folder; these variables sign in without it.
    home = env.get("GEMINI_CLI_HOME") or env.get("HOME")
    if here and home and not env.get("GOOGLE_GENAI_USE_GCA") and not env.get("CLOUD_SHELL"):
        folder = Path(home) / ".gemini"
        if not folder.exists():
            return OUT, f"Gemini CLI was never signed in: there is no {folder}. Start `gemini` once and sign in"
    return OPEN, "Gemini CLI has no command that says whether it is signed in"
