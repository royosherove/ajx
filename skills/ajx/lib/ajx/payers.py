"""Which credentials of the caller's shell an agent would use in place of the one that the trial names."""

import os
import re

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
TOKEN_FIRST = "ANTHROPIC_AUTH_TOKEN in your shell pays, not ANTHROPIC_API_KEY"   # stands in what Call._token_first says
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


def shell_payer(auth):
    """The variable of the shell with which an agent whose sign-in names none pays, "" for none or for a sign-in that names one."""
    orders = PAYERS.get(agent_of(auth), ())
    env = auth.env() if auth.plugin_name == "inherit" and orders else {}
    for name in "|".join(orders[0]).split("|") if auth.plugin_name == "inherit" and orders else ():
        if name == "login" or str(env.get(name) or "").strip():   # ajx cannot see whether a login is saved
            return ""
        if name not in env and _is_on(os.environ.get(name)) and not env_name_matches(name, auth.unset()):
            return name
    return ""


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


_ENV_REF = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}")


def refs(text):
    return _ENV_REF.findall(text) if isinstance(text, str) else []


def named_but_missing(auth, env):
    """Why no call with this sign-in may start: its table names a variable that has no value here, whatever it is for, so a call or a
    command could act with another account, address or setting. "" for none. env: what the trial gives."""
    conf = getattr(auth, "conf", None)
    if not isinstance(conf, dict):
        return ""
    out = []
    own = conf.get("env") if isinstance(conf.get("env"), dict) else {}
    account, place = getattr(auth, "account", ("", ""))

    def ask(name, text):
        return [(name, ref) for ref in refs(text) if not os.environ.get(ref, "").strip()]

    def say(found, place):
        what, named = (", ".join(sorted({one[at] for one in found})) for at in (1, 0))
        out.append(f"auth {auth.profile} has no value for {what}, so its calls could use another account, address or setting: "
                   f"set {what}, or take {named} out of {place}")
    home = account if auth.plugin_name == "codex-chatgpt" else conf.get("codex_home")   # of another type it has no effect
    found = [one for name in own if not may_be_missing(auth, env, name) for one in ask(name, own[name])]
    found += [one for arg in conf.get("args") or () for one in ask("args", arg)] + (ask("codex_home", home) if not place else [])
    given = {**env, "CODEX_HOME": account} if auth.plugin_name == "codex-chatgpt" else env   # not env: a call has its own there
    found += [(name, name) for name in conf.get("required_env") or () if not refs(own.get(name)) and not _elsewhere(auth, name)
              and not str(given.get(name) or "").strip() and (name in own or not os.environ.get(name, "").strip()) and not may_be_missing(auth, env, name)]
    if found:
        say(found, f"[auth.{auth.profile}]")
    if place and ask("CODEX_HOME", account):
        say(ask("CODEX_HOME", account), place)
    return "; ".join(out)


# Keys that nothing but the agent signs in with: without one, a check or a cleanup acts in no other account.
_PAYS_ONLY = {"ANTHROPIC_API_KEY": "claude-code", "ANTHROPIC_AUTH_TOKEN": "claude-code", "CLAUDE_CODE_OAUTH_TOKEN": "claude-code",
              "CODEX_API_KEY": "codex", "CODEX_ACCESS_TOKEN": "codex", "OPENAI_API_KEY": "codex", "COPILOT_GITHUB_TOKEN": "copilot-cli",
              "CURSOR_API_KEY": "cursor-agent", "GEMINI_API_KEY": "gemini-cli", "KIRO_API_KEY": "kiro-cli"}


AGENT_KEYS = frozenset(_PAYS_ONLY)


def table_names(auth):
    """The variables of the shell that a sign-in table names for the checks and the cleanup."""
    conf = getattr(auth, "conf", None)
    own = conf.get("env") if isinstance(conf, dict) and isinstance(conf.get("env"), dict) else {}
    names = [*own, *((conf or {}).get("required_env") or ())] if isinstance(conf, dict) else []
    return {ref for name in names if (name, agent_of(auth)) not in _PAYS_ONLY.items() for ref in (refs(own[name]) if name in own else [name])}


def pays_with(auth):
    """The variables of the shell from which a sign-in takes the key of its own agent. table_names leaves them out: only missing, they hold nothing."""
    conf = getattr(auth, "conf", None) if isinstance(getattr(auth, "conf", None), dict) else {}
    own = conf.get("env") if isinstance(conf.get("env"), dict) else {}
    return {ref for name in AGENT_KEYS & {*own, *(conf.get("required_env") or ()), *(getattr(auth, "required_env", None) or ())} for ref in (refs(own[name]) if name in own else [name])}


def agents_own(spec):
    """The variables of the shell that the sign-in tables hand to an agent: (all of codex_home, all of its own key). Not one in a longer text or in args:
    a stage or a database can stand there."""
    def whole(texts):
        return {ref for text in texts for ref in refs(text) if text == "${%s}" % ref}
    tables = [(conf, conf.get("env") if isinstance(conf.get("env"), dict) else {}) for conf in (spec.get("auth") or {}).values()]
    return whole(conf.get("codex_home") for conf, _ in tables), whole(own[name] for _, own in tables for name in AGENT_KEYS & {*own})


def commands_miss(auth, env):
    """The variables without a value that the checks and the cleanup would get by this sign-in. args and codex_home reach the agent
    alone, and _PAYS_ONLY pays it alone."""
    conf = getattr(auth, "conf", None)
    if not isinstance(conf, dict):
        return []
    own, missing = conf.get("env") if isinstance(conf.get("env"), dict) else {}, []
    for name in (*sorted(own), *(conf.get("required_env") or ())):
        named = refs(own.get(name))
        if not named and name not in own and not _elsewhere(auth, name) and not str(env.get(name) or "").strip():
            named = [name]
        if (name, agent_of(auth)) not in _PAYS_ONLY.items() and not may_be_missing(auth, env, name):
            missing += [ref for ref in named if not os.environ.get(ref, "").strip()]
    return sorted(set(missing))


def may_be_missing(auth, env, name):
    """The only names that a sign-in can go without: a lasting AWS key has no session token, codex_home counts before CODEX_HOME,
    and of two credentials of one agent the one that it takes first, when the table gives the next one too. The other way round the
    agent would not use the missing one: it is there for the task."""
    account, place = getattr(auth, "account", ("", ""))
    if name == "AWS_SESSION_TOKEN" or name == "CODEX_HOME" and account and not place:
        return True
    own = auth.conf["env"] if isinstance(auth.conf.get("env"), dict) else {}

    def given(one):
        value = own.get(one, "")
        if one not in own and one in (auth.conf.get("required_env") or ()):
            value = env.get(one) if one in env or env_name_matches(one, auth.unset()) else os.environ.get(one)   # blanked by [env], the cell or unset
        return not _is_switch(one) and _filled(value)
    for order in () if _is_switch(name) else PAYERS.get(agent_of(auth), ()):
        at = next((i for i, rank in enumerate(order) if name in rank.split("|")), None)
        if at is not None and any(map(given, "|".join(order[at + 1:]).split("|"))) and not any(map(given, "|".join(order[:at]).split("|"))):
            return True
    return False


def _filled(value):
    """It has a value once its ${VAR} are filled in."""
    return bool(_ENV_REF.sub(lambda m: os.environ.get(m.group(1), ""), "" if value is None else str(value)).strip())


def _is_switch(name):
    return "_USE_" in name or "_SKIP_" in name


def _elsewhere(auth, name):
    """The worker's container or other machine can have this variable on its own side."""
    return bool(asks := getattr(auth, "elsewhere", None)) and asks(name)


def problems(auth, env):
    """What auth asks itself and what named_but_missing says: for each name of its table the same answer as a start gives."""
    conf = getattr(auth, "conf", None)
    conf = conf if isinstance(conf, dict) else {}
    asked = [missing_var(name) for name in conf.get("required_env") or ()]   # by named_but_missing
    for name, value in (conf["env"] if isinstance(conf.get("env"), dict) else {}).items():
        for ref in refs(value):
            asked += [empty_ref(name, ref)] + ([] if os.environ.get(ref, "").strip() else [missing_var(name)])
    return [one for one in auth.problems() or () if one not in asked] + [why for why in [named_but_missing(auth, env)] if why]


def only_there(auth, env):
    """The names of required_env that this machine lacks and that the worker's container or other machine can have."""
    conf = getattr(auth, "conf", None)
    return [name for name in dict.fromkeys(isinstance(conf, dict) and conf.get("required_env") or ())
            if _elsewhere(auth, name) and not str(env.get(name) or "").strip() and not os.environ.get(name, "").strip()]


def missing_var(name):
    return f"missing env var {name}"


def empty_ref(name, ref):
    return f"env {name} references ${{{ref}}} which is empty in the caller's environment"


def kept(auth, names):
    """Those of names that the shell has and the sign-in keeps from the agent."""
    unset = auth.unset() if auth and names else ()
    return [name for name in names if _is_on(os.environ.get(name)) and not env_name_matches(name, unset)]


def _type_keeps(auth):
    """What the sign-in type itself has in unset(), beside what the trial wrote. A plugin's own Auth may have none."""
    names = getattr(auth, "kept_from_agent", ())
    return names if isinstance(names, (tuple, list)) else ()


def for_commands(auth, unset):
    """unset, what the agent does not get, for a setup, check or cleanup command: that one gets what the sign-in type keeps from the
    agent alone. What the trial itself wrote under unset stays away from both."""
    keeps, conf = _type_keeps(auth), getattr(auth, "conf", None)   # a plugin's own Auth may keep none
    own = (conf.get("unset") if isinstance(conf, dict) else None) or ()
    return [name for name in unset if name not in keeps or name in own]


def commands_unset(ctx):
    """The caller's variables that no setup, check or cleanup command gets. ctx["unset_env"] is for the agent."""
    unset = ctx.get("unset_env") or ()
    return list(unset) if older_commands(ctx.get("state")) else for_commands(ctx.get("auth"), unset)


def older_commands(state):
    """An older ajx began this attempt, and its commands had no key that the type keeps from the agent. It goes on so: what the setup made without
    the key is not for the cleanup to look for in the account of a key that nobody has a mark of."""
    marks = state.get("shell_values") if isinstance(state, dict) else None
    return isinstance(state, dict) and bool(state.get("paths")) and (marks.get("type_names") if isinstance(marks, dict) else None) is not True


def for_commands_alone(auth, env, withheld):
    """The variables of the shell that the commands get and the agent does not. env: what the trial gives both."""
    unset, kept = for_commands(auth, auth.unset()), {name for name in _type_keeps(auth) if env_name_matches(name, auth.unset())}   # a plugin's own can let one through
    return [name for name in sorted({*kept, *withheld}) if name not in env and _is_on(os.environ.get(name)) and not env_name_matches(name, unset)]


def not_used(names):
    return f"{', '.join(names)} in your shell {'is' if len(names) == 1 else 'are'} not used"


def pay_with(auth, name):
    """How the trial names this credential of the shell, so that it pays."""
    return f'write {name} = "${{{name}}}" in the env of [auth.{auth.profile}] (type = "{auth.plugin_name}")'
