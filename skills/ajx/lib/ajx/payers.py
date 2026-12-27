"""Which credentials of the caller's shell an agent would use in place of the one that the trial names."""

import os

from .util import env_name_matches

# The order in which each agent takes its credentials, the first one first, by the public docs of each. A list is one way to
# sign in. Names with a "|" between them stand side by side. "login" is the one that the agent saved itself.
# internal/plugin/payers.go has the same table, and tests/fixtures/payers.json holds both to it.
PAYERS = {
    "claude-code": [
        ["CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX|CLAUDE_CODE_USE_FOUNDRY|CLAUDE_CODE_USE_MANTLE|CLAUDE_CODE_USE_ANTHROPIC_AWS|CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
         "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN|ANTHROPIC_PROFILE|ANTHROPIC_FEDERATION_RULE_ID"],
        ["CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_WEB_IDENTITY_TOKEN_FILE",
         "AWS_CONTAINER_CREDENTIALS_FULL_URI|AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"],
        ["CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_CONFIG_FILE|AWS_SHARED_CREDENTIALS_FILE"],
        ["CLAUDE_CODE_SKIP_VERTEX_AUTH", "GOOGLE_APPLICATION_CREDENTIALS"],
        ["ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "AZURE_CLIENT_ID"]],
    "codex": [["CODEX_API_KEY", "CODEX_ACCESS_TOKEN"]],   # before a saved sign-in: CodexChatGPT.withhold
    "copilot-cli": [["COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "login"]],
    "cursor-agent": [["CURSOR_API_KEY", "login"]],
    "gemini-cli": [["GOOGLE_GENAI_USE_GCA", "GOOGLE_GENAI_USE_VERTEXAI", "GEMINI_API_KEY"],
                   ["GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"]],
    "kiro-cli": [["login", "KIRO_API_KEY"]],
}
# The credential that a sign-in type itself names, or the first of those that it is for.
PAYER_OF = {"anthropic-api": "ANTHROPIC_AUTH_TOKEN",
            "claude-subscription": "CLAUDE_CODE_OAUTH_TOKEN", "claude-bedrock": "CLAUDE_CODE_USE_BEDROCK", "claude-vertex": "CLAUDE_CODE_USE_VERTEX",
            "claude-foundry": "CLAUDE_CODE_USE_FOUNDRY", "gemini-api": "GEMINI_API_KEY", "gemini-vertex": "GOOGLE_GENAI_USE_VERTEXAI",
            "kiro-login": "login", "cursor-login": "login", "github-login": "login"}
PAYER_CHANGES = "from here on "   # begins what Call.payer_changes says
LOGIN_ALONE = " names the login that the agent itself saved, and "   # stands in what Call._only_login says


_PROGRAMS = {"claude": "claude-code", "codex": "codex", "copilot": "copilot-cli", "cursor-agent": "cursor-agent", "gemini": "gemini-cli", "kiro-cli": "kiro-cli"}


def agent_of(auth):
    """The known agent that this sign-in is for: also when a command of the trial's own ([adapters.*]) starts it. "" for none."""
    if (harness := getattr(auth, "harness", None)) in PAYERS:
        return harness
    words = getattr(auth, "execute", ())
    for i, word in enumerate(words):
        if (agent := _PROGRAMS.get(os.path.basename(word))) and (not i or not words[i - 1].startswith("-")):
            return agent
    first = next(iter(getattr(auth, "harnesses", None) or ()), "")
    return first if first in PAYERS else ""


# These go with the variable that PAYERS has: only together are they a sign-in.
_HALVES = {"AWS_SECRET_ACCESS_KEY": "AWS_ACCESS_KEY_ID", "AWS_SESSION_TOKEN": "AWS_ACCESS_KEY_ID",
           "AZURE_CLIENT_SECRET": "AZURE_CLIENT_ID", "AZURE_TENANT_ID": "AZURE_CLIENT_ID"}


def signs_in(auth, name):
    """The agent takes this variable as a credential, and it is not the one that the sign-in type needs. Named in the [auth.*]
    table, it can pay."""
    name = _HALVES.get(name, name)
    return name not in (getattr(auth, "required_env", None) or ()) and any(
        name in rank.split("|") for order in PAYERS.get(agent_of(auth), ()) for rank in order)


def _is_on(value):
    """"0" and its like switch a variable such as CLAUDE_CODE_USE_BEDROCK off."""
    return (value or "").strip().lower() not in ("", "0", "false", "no", "off")


def ask_aws(argv, env):
    """argv for a question to aws about Claude Code on Bedrock: its SDK takes AWS_PROFILE before the keys beside it, aws only a
    --profile."""
    if (not isinstance(argv, list) or os.path.basename(str(argv[0])) != "aws" or not env.get("CLAUDE_CODE_USE_BEDROCK") or not env.get("AWS_PROFILE") or not env.get("AWS_ACCESS_KEY_ID")
            or any(str(word).startswith("--profile") for word in argv)):
        return argv
    return [*argv, "--profile", env["AWS_PROFILE"]]


def _given_before_login(auth, env):
    """The credentials that the trial itself gives the agent, wherever it does, beside a type that means the saved login."""
    if PAYER_OF.get(getattr(auth, "plugin_name", "")) != "login":
        return []
    required = auth.conf.get("required_env") or () if isinstance(getattr(auth, "conf", None), dict) else ()
    return [name for order in PAYERS.get(agent_of(auth), ()) for name in order
            if str(env.get(name) or "").strip() or name in required and os.environ.get(name)]


def login_pays(auth, env):
    """The trial names the saved login and gives no credential beside it."""
    return PAYER_OF.get(auth.plugin_name) == "login" and not _given_before_login(auth, env)


def outranked(auth, env):
    """The variables of the caller's shell with which the agent would use another credential than the one that the trial names in
    its sign-in: by a type that the trial chose, in its env or its required_env, or as the variable that the type needs. Who
    names none goes on with what the shell has. env: what the trial gives this call."""
    conf = getattr(auth, "conf", None)   # a plugin's own Auth may keep no conf, or its own kind
    conf = conf if isinstance(conf, dict) else {}
    own = conf.get("env") if isinstance(conf.get("env"), dict) else {}
    kind = getattr(auth, "plugin_name", "")
    typed = {PAYER_OF.get(kind, "")} if getattr(auth, "named", False) else set()
    named = set(conf.get("required_env") or ())
    named.update(name for name in (*own, *(getattr(auth, "required_env", None) or ())) if str(env.get(name) or "").strip())
    if any(typed) and (given := _given_before_login(auth, env)):   # the login is not what pays
        named.update(given)
        typed = set()
    out = []
    for order in PAYERS.get(agent_of(auth), ()):
        for by in (typed, named):
            at = next((i for i, rank in enumerate(order) if by.intersection(rank.split("|"))), -1)
            out += [name for name in "|".join(order[:at + 1]).split("|") if name not in ("", "login", *by, *named, *out)]
    # A gateway that signs in for the caller: its address goes with it.
    out += [f"ANTHROPIC_{cloud}_BASE_URL" for cloud in ("BEDROCK", "VERTEX", "FOUNDRY")
            if f"CLAUDE_CODE_SKIP_{cloud}_AUTH" in out and _is_on(os.environ.get(f"CLAUDE_CODE_SKIP_{cloud}_AUTH"))
            and (cloud != "FOUNDRY" or env.get("ANTHROPIC_FOUNDRY_RESOURCE"))]
    # A folder of its own is how Claude Code keeps two accounts apart. Without a login there it can be for settings alone.
    if (kind == "claude-subscription" and "CLAUDE_CONFIG_DIR" in own and env.get("CLAUDE_CONFIG_DIR") and not env.get("CLAUDE_CODE_OAUTH_TOKEN")
            and os.path.exists(os.path.join(env["CLAUDE_CONFIG_DIR"], ".credentials.json"))):
        out.append("CLAUDE_CODE_OAUTH_TOKEN")
    return out


def kept(auth, names):
    """Those of names that the shell has and the sign-in keeps from the agent."""
    unset = auth.unset() if auth and names else ()
    return [name for name in names if _is_on(os.environ.get(name)) and not env_name_matches(name, unset)]


def not_used(names):
    return f"{', '.join(names)} in your shell {'is' if len(names) == 1 else 'are'} not used"


def pay_with(auth, name):
    """How the trial names this credential of the shell, so that it pays."""
    return f'write {name} = "${{{name}}}" in the env of [auth.{auth.profile}] (type = "{auth.plugin_name}")'
