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
        ["CLAUDE_CODE_SKIP_BEDROCK_AUTH", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE", "AWS_ACCESS_KEY_ID"],
        ["CLAUDE_CODE_SKIP_VERTEX_AUTH", "GOOGLE_APPLICATION_CREDENTIALS"],
        ["ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "AZURE_CLIENT_ID"]],
    "codex": [["CODEX_API_KEY", "CODEX_ACCESS_TOKEN"]],   # before a saved sign-in: CodexChatGPT.withhold
    "copilot-cli": [["COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "login"]],
    "cursor-agent": [["CURSOR_API_KEY", "login"]],
    "gemini-cli": [["GOOGLE_GENAI_USE_GCA", "GOOGLE_GENAI_USE_VERTEXAI", "GEMINI_API_KEY"],
                   ["GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"]],
    "kiro-cli": [["KIRO_API_KEY", "login"]],   # a saved login goes first; the key pays when that login has ended
}
# The credential that a sign-in type itself names.
PAYER_OF = {"claude-subscription": "CLAUDE_CODE_OAUTH_TOKEN", "claude-bedrock": "CLAUDE_CODE_USE_BEDROCK", "claude-vertex": "CLAUDE_CODE_USE_VERTEX",
            "claude-foundry": "CLAUDE_CODE_USE_FOUNDRY", "gemini-vertex": "GOOGLE_GENAI_USE_VERTEXAI",
            "kiro-login": "login", "cursor-login": "login", "github-login": "login"}
PAYER_CHANGES = "from here on "   # begins what Call.payer_changes says


def outranked(auth, env):
    """The variables of the caller's shell with which the agent would use another credential than the one that the trial names in
    its sign-in: by a type that the trial chose, in its env or its required_env, or as the variable that the type needs. Who
    names none goes on with what the shell has. env: what the trial gives this call."""
    conf = getattr(auth, "conf", None)   # a plugin's own Auth may keep no conf, or its own kind
    conf = conf if isinstance(conf, dict) else {}
    own = conf.get("env") if isinstance(conf.get("env"), dict) else {}
    kind = getattr(auth, "plugin_name", "")
    # Else a command of the trial's own.
    orders = PAYERS.get(getattr(auth, "harness", None)) or PAYERS.get(next(iter(getattr(auth, "harnesses", None) or ()), None), [])
    named = {*(conf.get("required_env") or ()), PAYER_OF.get(kind, "") if getattr(auth, "named", False) else ""}
    named.update(name for name in (*own, *(getattr(auth, "required_env", None) or ())) if str(env.get(name) or "").strip())
    out = []
    for order in orders:
        at = next((i for i, rank in enumerate(order) if named.intersection(rank.split("|"))), -1)
        out += [name for name in "|".join(order[:at + 1]).split("|") if name not in ("", "login") and name not in named]
    # A gateway that signs in for the caller: its address goes with it.
    out += [f"ANTHROPIC_{cloud}_BASE_URL" for cloud in ("BEDROCK", "VERTEX")
            if f"CLAUDE_CODE_SKIP_{cloud}_AUTH" in out and os.environ.get(f"CLAUDE_CODE_SKIP_{cloud}_AUTH")]
    # A folder of its own is how Claude Code keeps two accounts apart. Without a login there it can be for settings alone.
    if (kind == "claude-subscription" and "CLAUDE_CONFIG_DIR" in own and env.get("CLAUDE_CONFIG_DIR") and not env.get("CLAUDE_CODE_OAUTH_TOKEN")
            and os.path.exists(os.path.join(env["CLAUDE_CONFIG_DIR"], ".credentials.json"))):
        out.append("CLAUDE_CODE_OAUTH_TOKEN")
    return out


def kept(auth, names):
    """Those of names that the shell has and the sign-in keeps from the agent."""
    unset = auth.unset() if auth and names else ()
    return [name for name in names if os.environ.get(name) and not env_name_matches(name, unset)]


def pay_with(auth, name):
    """How the trial names this credential of the shell, so that it pays."""
    return f'write {name} = "${{{name}}}" in the env of [auth.{auth.profile}] (type = "{auth.plugin_name}")'
