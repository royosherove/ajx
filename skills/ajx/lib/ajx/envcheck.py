"""Environment and credential checks: what a worker really sees, and whether cleanup can work.

A cloud task's credentials pass through three environments that can disagree:

  harness process   ajx's worker env (trial [env], cell env, auth env), then the harness's own
                    settings env on top (Claude Code applies `env` from settings.json over its
                    process env). The model calls use this.
  agent tool shell  the harness process env, then the startup files of `<shell> -c` (Claude Code
                    runs every Bash call that way, so zsh reads ~/.zshenv). The agent's commands
                    use this, including the model's credentials it inherits.
  check shell       verify, teardown and preflight: ajx's env under /bin/sh, with no harness
                    settings and no startup files, plus AJX_RUN_TOKEN and AJX_TRIAL_DIR.

doctor and validate compare them before a run, prepare records them, and teardown, preflight
and verify output is scanned for credential errors so an exit 0 cannot hide a cleanup that
never authenticated.
"""

import hashlib
import inspect
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
from pathlib import Path

from . import asks, compose_name, doctor_compose, erroroutput, known_values, owncopy, ownvars, plugins, spec as specmod
from .auth_lines import ANSI, PASSED_TEST, auth_errors_of, auth_lines_seen, check_auth_errors_of
from .base import AWS_CREDENTIAL_ENV, Auth, excerpt, for_agent, probe_failure, unchecked_probe, withheld_from
from .payers import named_but_missing
from .util import child_env, copy_file, env_name_matches, guarded, one_line, run_shell

# Heuristic. Phrases that cloud/SaaS CLIs and SDKs print when they cannot authenticate...
CREDENTIAL_PATTERNS = (
    r"\b(NoCredentials|NoCredentialsError|NoCredentialProviders|CredentialsError|CredentialsProviderError|"
    r"ExpiredToken|ExpiredTokenException|InvalidClientTokenId|UnrecognizedClientException|InvalidAccessKeyId|"
    r"SignatureDoesNotMatch|AuthFailure|InvalidIdentityToken|ExpiredAuthenticationToken|"
    r"InvalidAuthenticationToken|UNAUTHENTICATED|ENEEDAUTH)\b",
    r"Unable to locate credentials",
    r"The config profile \(.+\) could not be found",
    r"(?i)\bcould not load credentials from any providers\b",
    r"(?i)\bno valid credential sources found\b",
    r"(?i)\bunable to resolve AWS account to use\b",
    r"(?i)\bfailed to refresh cached credentials\b",
    r"(?i)\bsecurity token included in the request is (invalid|expired)\b",
    r"(?i)\b(token|credentials?)( has| have| is)? expired\b",
    r"(?i)\bSSO session\b.*\b(expired|invalid)\b",
    r"(?i)\breauthentication (failed|required)\b",
    r"(?i)\bdo not currently have an active account\b",
    r"(?i)\b(run|running|use)\b[:\s`'\"$]*(aws (sso )?login|aws configure|gcloud auth|az login|gh auth login|"
    r"(vercel|netlify|firebase|heroku|npm|docker|fly|flyctl|wrangler|doctl|supabase|railway) login)\b",
    r"(?i)\bno (existing |valid )?credentials (found|provided|available)\b",
    r"(?i)could not (automatically determine|find default) credentials",
    r"(?i)\byou must be logged in to the server\b",
    r"\bnpm (ERR!|error) code E401\b",
    r"(?i)\bbad credentials\b",
    r"\bAADSTS\d{5,}\b",
)
# ...and when they are authenticated but not allowed (cleanup is just as incomplete).
PERMISSION_PATTERNS = (
    r"\b(AccessDenied|AccessDeniedException|UnauthorizedOperation|AuthorizationError|AuthorizationFailed|"
    r"PERMISSION_DENIED)\b",
    r"(?i)\bis not authorized to perform\b",
    r"(?i)\bnot (logged|signed) in\b",
    r"(?i)\bauthentication (failed|required)\b",
    r"(?i)\b(401 Unauthorized|403 Forbidden|HTTP 40[13])\b",
)
AUTH_ERROR_PATTERNS = tuple(re.compile(p, re.A) for p in CREDENTIAL_PATTERNS + PERMISSION_PATTERNS)

FIX_COLLISION = (
    "The worker has one environment for both, so the task's value either breaks model calls or is replaced "
    "before the agent sees it. Give the model an explicit, isolated auth profile of its own, and give the task "
    "its account without [env]: name it in the task prompt and pass it explicitly in [task] identity_cmd, "
    "[[preflight]], [[verify]] and [[teardown]].")
FIX_COLLISION_AWS = (
    " For Bedrock: [auth.<name>] type = \"claude-bedrock\", env = { AWS_PROFILE = \"<model profile>\", "
    "AWS_REGION = \"<region>\" }; for the task, --profile <task profile> (an explicit --profile beats AWS_PROFILE "
    "in the environment). AWS_CONFIG_FILE and AWS_SHARED_CREDENTIALS_FILE are read by the model's AWS SDK too; "
    "put them in [env] only when the model does not authenticate through AWS.")


def auth_error_lines(*texts, limit=5, width=240):
    """Lines of command output that look like a credential or permission failure (heuristic)."""
    hits = []
    for text in texts:
        for line in ANSI.sub("", text or "").splitlines():
            line = line.strip()
            if line and line[:width] not in hits and any(p.search(line) for p in AUTH_ERROR_PATTERNS):
                hits.append(line[:width])
    return hits[:limit]


# These also match what a good product or its test runner prints: the name of a test, a log line, a page.
# They count on error output, not on standard output.
_LOOSE = (CREDENTIAL_PATTERNS[0], CREDENTIAL_PATTERNS[12],
    r"(?i)\b(token|credentials?)( has| have| is)? expired\b",
    r"(?i)\bno (existing |valid )?credentials (found|provided|available)\b",
    r"(?i)\bbad credentials\b", *PERMISSION_PATTERNS)
# What a program inside a script says about its sign-in, in whole sentences.
_SIGN_IN_SENTENCE = re.compile(r"(?i)\btoken has expired and refresh failed\b|\bAn error occurred \([A-Za-z.]+\) when calling the \w+ operation\b", re.A)


def check_auth_errors(check, res):
    """The credential errors a shell check printed. Error output counts as it is. Standard output is often the
    product's own, so it counts only where the command sends error output there (`2>&1`), and then not: the
    line of a passed test, words that expect_stdout asks for, and words that stand in the check's own command.
    Unless a program that signs in (aws, gcloud, gh, ...) runs in the command, only whole sentences count, not a
    bare error code: test runners print those for good products."""
    cmd = check.get("run") or ""
    lines = known_values.hide(ANSI.sub("", str(res.get("stdout") or ""))).splitlines() + auth_lines_seen(res, str(cmd), "stdout")
    hits = check_auth_errors_of(res, str(cmd))
    if check.get("type") != "shell" or not isinstance(cmd, str) or not erroroutput.error_output(cmd)[0]:
        return hits
    try:
        wanted = re.compile(check["expect_stdout"], re.M) if check.get("expect_stdout") else None
    except (re.error, TypeError):
        wanted = None
    own, signs_in = cmd.lower(), erroroutput.signs_in(cmd)
    for line in lines:
        line = line.strip()
        if PASSED_TEST.search(line) or not signs_in and not _strict_auth_error(line):
            continue
        found = [m for m in (p.search(line) for p in AUTH_ERROR_PATTERNS) if m and m[0].lower() not in own]
        # expect_stdout names these very words: not only the line, nor just anything (`.+`)
        names = re.findall("[a-z]{4,}", (check.get("expect_stdout") or "").lower()) if wanted else []
        spans = [m.span() for m in found]
        if code := _AWS_ERROR_CODE.search(line):
            spans = [code.span(1)] if found else []  # the rest of that sentence shares words with many products ("token", "request")
        found = [(span, any(word in line[slice(*span)].lower() for word in names)) for span in spans]
        asked = [m.span() for m in wanted.finditer(line)] if any(named for _, named in found) else []
        met = any(named and any(start < span[1] and span[0] < end for start, end in asked) for span, named in found)
        if found and not met and len(hits) < 5 and line[:240] not in hits:
            hits.append(line[:240])
    return hits


_AWS_ERROR_CODE = re.compile(r"\bAn error occurred \(([A-Za-z.]+)\)", re.A)


def _strict_auth_error(line):
    return bool(_SIGN_IN_SENTENCE.search(line) or any(p.search(line) for p in AUTH_ERROR_PATTERNS if p.pattern not in _LOOSE))


def shown(name, value):
    """A value for terminal output and logs: only allowlisted, non-secret-looking names show a value."""
    if value is None:
        return "<unset>"
    if not known_values.may_show(name):
        return "<value hidden>"
    return json.dumps(value if len(value) <= 80 else value[:77] + "...")


# The attempt's token, for the worker and for every command of the trial; and its value when the attempt has none on
# record: no resource has that tag.
RUN_TOKEN_VAR = "AJX_RUN_TOKEN"
NO_RUN_TOKEN = "no-run-token-recorded"


def check_vars(spec, run_token):
    """Variables ajx adds for setup, preflight, verify and teardown commands: the run token that tags and finds
    a run's resources, which the worker gets too, and the directory holding trial.toml, which it does not
    (so a host-located command need not hard-code it). The token is never empty: `delete everything tagged ""`
    could reach what other runs and people made."""
    out = {RUN_TOKEN_VAR: run_token or NO_RUN_TOKEN}
    trial_file = (spec or {}).get("path")
    if trial_file:
        out["AJX_TRIAL_DIR"] = str(Path(trial_file).parent)
    return out


def command_env(env, unset, run_token, spec=None):
    """Env of verify/teardown/preflight commands, which ajx runs under /bin/sh."""
    return child_env({**env, **check_vars(spec, run_token)}, unset)


def scratch_workspace(spec, tmp):
    """A stand-in workspace for doctor/validate: the fixture, as prepare would copy it, in a temp dir."""
    ws = Path(tmp) / "workspace"
    if spec["task"].get("fixture_dir"):
        shutil.copytree(spec["task"]["fixture_dir"], ws, dirs_exist_ok=True, copy_function=copy_file,
                        ignore=specmod.fixture_filter(spec, ws))
        owncopy.own_copy(spec, ws)
    ws.mkdir(exist_ok=True)
    return ws


def placeholder_ctx(spec, cell, auth, runner, tmp):
    """A full run ctx (see base.py) for doctor/validate, pointing at scratch dirs instead of a run."""
    tmp = Path(tmp)
    env = {**specmod.worker_env(spec, cell, auth), RUN_TOKEN_VAR: "doctor"}
    compose_name.own(spec, cell, env, doctor_compose.project(tmp))
    unset = list(auth.unset())
    if not specmod.environment_for(spec, cell) and cell.get("shell_startup") == "skip":
        quiet = tmp / "no-shell-startup"
        quiet.mkdir(parents=True, exist_ok=True)
        env.update(specmod.SHELL_STARTUP_SKIP_ENV, ZDOTDIR=str(quiet))
        unset += list(specmod.SHELL_STARTUP_DROP)
    drop = (*unset, *(specmod.harness_for(spec, cell["harness"]).strip_env if cell.get("harness") else ()))
    owncopy.own_env(spec, tmp / "workspace", env, not specmod.environment_for(spec, cell) and runner is not None and runner.name != "docker", drop)
    return {"spec": spec, "cell": cell, "run_dir": tmp, "workspace": tmp / "workspace",
            "config_dir": str(tmp / "harness-config"),
            "cache_dir": str(tmp / "cache"), "run_token": "doctor", "timeout": int(spec["trial"]["timeout_seconds"]),
            "narrate_timeout": int(spec["trial"]["narrate_timeout_seconds"]), "prompt_text": spec["task"]["prompt_text"],
            "state": {}, "env": env, "unset_env": unset, "runner": runner, "auth": auth,
            "check_env": {**env, **check_vars(spec, "doctor")}}


def environment_ctx(spec, cell, auth, runner, tmp):
    """placeholder_ctx for a cell with an environment profile: the environment that prepare gives the
    cell, in fresh folders under tmp. Cells with the same profile, auth and variables share them."""
    tmp = Path(tmp).resolve()  # an environment refuses a linked path, as in a run
    ctx = placeholder_ctx(spec, cell, auth, runner, tmp)
    key = json.dumps([cell.get("environment"), auth.profile, cell["harness"], ctx["env"]], sort_keys=True)
    base = tmp / f"environment-{hashlib.sha256(key.encode()).hexdigest()[:16]}"
    folders = {"run_dir": base / "run", "home_dir": base / "home", "config_dir": base / "config", "cache_dir": base / "cache"}
    for folder in folders.values():
        folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    workspace = tmp / "workspace"
    # Its own copy of the fixture: what one cell's preflight or tool leaves is not another's.
    if spec["preflight"] or specmod.environment_for(spec, cell).get("tools"):
        workspace = base / "workspace"
        if not workspace.exists():
            scratch_workspace(spec, base)
    ctx.update({k: str(v) for k, v in folders.items()}, run_dir=folders["run_dir"], workspace=workspace,
               environment_profile=specmod.environment_for(spec, cell),
               # prepare installs the agent configuration; the sign-in does not depend on it
               cell={k: v for k, v in cell.items() if k != "agent_configuration"})
    env = ctx["env"]
    if spec["trial"]["cache"] == "isolated":
        env.update({v: str(folders["cache_dir"] / v.lower()) for v in specmod.CACHE_VARS})
    declared, own = env.get("PATH"), runner.environment_env(ctx)
    env.update(own)
    for folder in (folders["home_dir"] / ".local" / "bin", *(v for k, v in own.items() if k != "PATH")):
        Path(folder).mkdir(mode=0o700, parents=True, exist_ok=True)  # prepare makes them too
    if declared is not None:
        env["PATH"] = declared
    ctx["check_env"] = {**env, **check_vars(spec, "doctor")}
    return ctx


def worker_view(spec, harness, auth, ctx):
    """The env a worker's harness process gets (as Harness.run builds it from `ctx`), the harness's own
    settings env on top of it, and the shell its tool commands run in. Holds secrets: never record it."""
    errors = []
    try:
        extra = harness.clean_env(ctx) or {}
    except Exception as exc:  # noqa: BLE001 - a plugin's clean_env must not break doctor or prepare
        extra, errors = {}, [f"{harness.name}.clean_env failed: {known_values.error(exc)}"]
    make_env = ctx["runner"].child_env if ctx.get("environment_profile") else child_env
    drop = tuple(harness.strip_env) + tuple(ctx.get("unset_env", auth.unset()))
    drop += withheld_from({**ctx, "auth": auth}, {**ctx["env"], **extra})
    extra = {**extra, **for_agent(auth, {**ctx["env"], **extra}, drop)}
    process = make_env({**ctx["env"], **extra}, drop)
    layers = harness.settings_env(process, ctx["workspace"])
    specmod.note_settings(layers)   # again, with the workspace: setup can have brought the project
    specmod.note_callers(spec, ctx["workspace"])
    effective, source = dict(process), {}
    for label, values in layers:
        effective.update(values)
        source.update(dict.fromkeys(values, f"harness settings {label}"))
    return {"intended": dict(ctx["env"]), "launch": dict(extra), "process": process, "effective": effective,
            "settings": layers, "source": source, "shell": harness.tool_shell(effective), "errors": errors}


_MARK = "__AJX_ENV__"


def shell_env(shell, env, cwd, timeout=30):
    """Exported variables a command sees inside `<shell> -c`, after the shell's startup files.
    `env -0` first (Python would coerce a C locale); a Python dump where env has no -0."""
    dumpers = [shlex.quote(shutil.which("env") or "/usr/bin/env") + " -0",
               f"{shlex.quote(sys.executable)} -I -c 'import os, sys; sys.stdout.write(chr(0).join(k + \"=\" + v for k, v in os.environ.items()))'"]
    for dump in dumpers:
        # In a session of its own: a stop or the time limit takes along what a startup file started.
        out = run_shell(f"printf %s {_MARK}; exec {dump}", cwd, timeout=timeout, env=env, shell=shell, keep=1 << 24, raw=True)
        if out["exit_code"] is None:
            return None
        if out["exit_code"] == 0 and _MARK in out["stdout"]:
            pairs = (item.partition("=") for item in out["stdout"].rsplit(_MARK, 1)[1].split("\0") if item)
            return {k: v for k, _, v in pairs}
    return None


def env_findings(spec, cell, auth, view, shell_vars):
    """Variables ajx sets that the harness or the agent's tool shell will not see as set."""
    origin = {}
    for label, values in (("[env]", spec["env"]), (f"cell {cell['id']} env", cell.get("env") or {}),
                          (f"auth {auth.profile}", auth.env())):
        origin.update(dict.fromkeys(values, label))
    out = []
    for name, label in origin.items():
        want, harness_val = view["intended"].get(name), view["effective"].get(name)
        tool_val = shell_vars.get(name) if shell_vars is not None else harness_val
        if harness_val != want or tool_val != harness_val:
            source = view["source"].get(name) or ("the harness's launch env" if name in view["launch"] else None)
            out.append({"name": name, "origin": label, "set": want, "harness": harness_val, "tool_shell": tool_val,
                        "settings_source": source if harness_val != want else None,
                        "shell_startup": tool_val != harness_val, "model_affected": harness_val != want,
                        "startup_source": startup_source(name, view["effective"]) if tool_val != harness_val else None})
    return out


_BASH_ONLY = ((re.compile(r"[<>]\("), "process substitution <(...)"), (re.compile(r"\[\["), "[[ ... ]] tests"),
              (re.compile(r"\{[^{}\s]+\.\.[^{}\s]+\}"), "brace ranges {a..b}"),
              (re.compile(r"(^|[;&|]\s*|\s)source\s"), "source (use . instead)"))


def shell_syntax_warnings(spec):
    """Lifecycle commands run as `/bin/sh -c`: flag bash-only syntax before a run, when a teardown that
    cannot parse would leave the task's resources behind."""
    out = []
    for key in ("setup", "preflight", "verify", "teardown"):
        for i, cmd in enumerate(spec.get(key) or []):
            if cmd.get("type", "shell") != "shell" or not cmd.get("run"):
                continue
            found = [label for pattern, label in _BASH_ONLY if pattern.search(cmd["run"])]
            if found:
                out.append(f"[[{key}]] {i + 1} ({cmd.get('name')}) uses {', '.join(found)}, which /bin/sh may not "
                           "support; AJX runs it with /bin/sh -c. Use POSIX syntax or wrap it in bash -c '...'")
    return out


def startup_source(name, env):
    """Where a non-login `zsh -c` or `bash -c` would set `name`: '~/.zshenv line 3', or None."""
    home = env.get("HOME") or str(Path.home())
    files = [Path(env.get("ZDOTDIR") or home) / ".zshenv"]
    if env.get("BASH_ENV"):
        files.append(Path(env["BASH_ENV"]).expanduser())
    pattern = re.compile(rf"^\s*(?:export\s+|typeset\s+-x\s+)?{re.escape(name)}=")
    for path in files:
        try:
            lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
        except OSError:
            continue
        for number, line in enumerate(lines, 1):
            if pattern.match(line):
                shown_path = str(path).replace(home, "~", 1) if str(path).startswith(home) else str(path)
                return f"{shown_path} line {number}"
    return None


SKIP_HINT = ('set shell_startup = "skip" in [trial] to redirect ZDOTDIR and unset BASH_ENV/ENV for '
             'legacy local launches; this does not trace or block all startup-file reads')


def override_text(finding, shell):
    n = finding["name"]
    text = f"{finding['origin']} sets {n}={shown(n, finding['set'])}, but "
    if finding["model_affected"]:
        text += (f"the harness applies {shown(n, finding['harness'])} from {finding['settings_source']} over it "
                 "(model calls use that); ")
    text += f"the agent's tool shell ({shell}) sees {shown(n, finding['tool_shell'])}"
    if finding["shell_startup"]:
        source = finding.get("startup_source")
        text += f" (set by {source}; {SKIP_HINT})" if source else " (set by that shell's startup files)"
    if not finding["model_affected"] and finding["origin"].startswith("auth "):
        text += "; model calls keep the profile's value"
    return text


def provider_label(auth, env):
    hint = getattr(auth, "provider_hint", None)
    return f"auth {auth.profile}: {hint(env) if hint else auth.description}"


def collision_findings(spec, cell, auth, view):
    """Trial [env] / cell env keys that are also the harness's model credentials under this auth.
    A key the auth profile itself supplies with the identical value (after ${VAR} resolution) can break
    neither side and is not reported; values are only compared here, never printed."""
    patterns = auth.model_vars(view["effective"])
    supplied = auth.env()
    layered = {**spec["env"], **{k: str(v) for k, v in (cell.get("env") or {}).items()}}
    return [k for k, v in layered.items()
            if env_name_matches(k, patterns) and not (k in supplied and supplied[k] == v)]


def collision_text(names, auth, view):
    text = (f"{', '.join(names)} from [env]/cell env also drive the harness's model access "
            f"({provider_label(auth, view['effective'])}). " + FIX_COLLISION)
    return text + (FIX_COLLISION_AWS if any(n.startswith("AWS_") for n in names) else "")


def auth_identity(auth, env):
    """auth.identity(env); identity() for plugins written before identity took the effective env."""
    try:
        takes_env = bool(inspect.signature(auth.identity).parameters)
    except (TypeError, ValueError):
        takes_env = False
    return known_values.plugin_text(auth.identity(env) if takes_env else auth.identity())


def probe_auth_identity(auth, env):
    """auth_identity, with how the identity command ended. An identity() that runs no recorded
    command stays unknown: its text is shown, never taken as a sign-in that passed."""
    auth.identity_probe = None
    text = auth_identity(auth, env)
    probe = getattr(auth, "identity_probe", None)
    return {**probe, "output": excerpt(probe["output"], 400)} if probe else unchecked_probe(text)


def asks_identity(auth, env):
    """Would identity(env) run an identity command? Runs none of the recorded kind: for a sign-in that
    can only be asked somewhere else. A plugin's own identity() may run any command, so it counts as a
    question and is not called."""
    if not type(auth).identity.__module__.startswith("ajx."):
        return True
    asked = []
    auth.identity_dry = True
    auth._identity_of = lambda argv, env=None: asked.append(argv) if argv else None
    try:
        auth_identity(auth, env)
    finally:
        del auth._identity_of, auth.identity_dry
    return bool(asked)


def stages_sign_in(auth):
    """prepare() copies a sign-in into the attempt: without it the sign-in is not there yet."""
    return getattr(type(auth), "prepare", Auth.prepare) is not Auth.prepare


def only_the_saved_sign_in_is_missing(auth):
    """problems() is about a file that a sign-in writes, not about the configuration."""
    return stages_sign_in(auth) and not Auth.problems(auth) and not named_but_missing(auth, auth.env())


def auth_probe_failure(probe):
    """Why a model identity check fails doctor: how the command ended first, then what it printed."""
    if probe["checked"] and not probe["ok"]:
        return probe_failure(probe)
    return "credential errors in identity output" if auth_error_lines(probe["output"]) else ""


def identity_result(cmd, cwd, env, shell=None, timeout=60):
    """Run an identity command as `<shell> -c` (shell None: /bin/sh, like verify and teardown)."""
    res = run_shell(cmd, cwd, timeout=timeout, env=env, shell=shell)
    errors = auth_errors_of(res, "stdout", "stderr")
    ok = res["exit_code"] == 0 and not res["timed_out"] and not errors
    text = res["stdout"].strip() if ok else "\n".join(errors) or (res["stderr"] or res["stdout"]).strip()
    return {"cmd": cmd, "shell": f"{shell or '/bin/sh'} -c", "exit_code": res["exit_code"],
            "timed_out": res["timed_out"], "ok": ok, "output": excerpt(text, 400), "auth_errors": errors}


DEFAULT_AWS_IDENTITY = "aws sts get-caller-identity --output text"


def uses_aws(spec, auth, view):
    """The model reads AWS credentials (Bedrock) or the task identity is an aws command."""
    return bool(shutil.which("aws", path=view["effective"].get("PATH"))) and (
        # not what a declared adapter merely may read
        env_name_matches("AWS_PROFILE", getattr(auth, "sign_in_vars", auth.model_vars)(view["effective"]))
        or (spec["task"].get("identity_cmd") or "").lstrip().startswith("aws "))


def configuration_controls(cell, harness, auth):
    """Requested adapter controls, not an observed permission boundary."""
    mode = cell.get("config") or "clean"
    auth_allows = auth.isolates_config if auth is not None else None
    note = ("Clean configuration was requested; inspect state.execute.config_isolated or the explicit "
            "configuration manifest for runtime evidence.")
    if mode == "user":
        note = "User configuration was requested; no clean-configuration guarantee is made."
    elif not harness.clean_supported:
        note = ("This adapter does not support clean configuration; a fresh task session does not "
                "remove caller configuration.")
    elif auth_allows is False:
        note = ("This auth profile requires caller configuration to remain available; clean mode applies only "
                "the adapter's supported controls. This does not establish which credential source was used.")
    return {"requested_mode": mode, "auth_allows_isolation": auth_allows,
            "clean_supported": harness.clean_supported,
            "note": note + " Configuration controls do not establish filesystem or network isolation."}


def shell_startup_controls(cell, ctx):
    """Prepared launch controls; an environment probe does not trace file reads."""
    mode = cell.get("shell_startup") or "inherit"
    configured, unset = [], []
    note = "Shell startup behavior is inherited; startup-file reads are not traced."
    if ctx.get("environment_profile"):
        note = ("The explicit environment profile controls the launch; legacy shell_startup controls are "
                "not applied. Startup-file reads are not traced.")
    elif mode == "skip":
        zdotdir = ctx.get("env", {}).get("ZDOTDIR")
        if ctx.get("run_dir") and zdotdir and Path(zdotdir) == Path(ctx["run_dir"]) / "no-shell-startup":
            configured.append("ZDOTDIR")
        unset = [name for name in specmod.SHELL_STARTUP_DROP if name in ctx.get("unset_env", [])]
        note = ("The prepared launch environment redirects ZDOTDIR and unsets BASH_ENV/ENV. This does not "
                "disable harness settings, system startup files, or every shell snapshot, and does not prove "
                "which files a worker reads.")
        if configured != ["ZDOTDIR"] or len(unset) != len(specmod.SHELL_STARTUP_DROP):
            note = ("Skip was requested; only the listed launch environment adjustments were prepared. "
                    "Startup-file reads are not traced.")
    return {"requested_mode": mode,
            "evidence_scope": "doctor_probe" if ctx.get("run_token") == "doctor" else "worker_prepare",
            "configured_env_names": configured, "unset_env_names": unset,
            "startup_files_read": None, "note": note}


def _aws_settings_sources(view):
    grouped = {}
    for name, source in view.get("source", {}).items():
        if env_name_matches(name, AWS_CREDENTIAL_ENV):
            grouped.setdefault(source, []).append(name)
    return [{"source": source, "names": sorted(names)} for source, names in sorted(grouped.items())]


def _set_for_worker(spec, cell, auth, ctx, view):
    """What ajx sets for the worker as (what it is, name): the trial's [env], the sign-in and the config folder. Names only."""
    out = [("[env]", name) for table in (spec["env"], cell.get("env") or {}) for name in sorted(table)]
    if auth is not None:
        out += [("sign-in", name) for name in sorted([*auth.env(), *auth.required_env,
                                                       *for_agent(auth, ctx["env"], ctx.get("unset_env") or ()),
                                                       *getattr(auth, "folder_names", lambda _: ())(ctx)])]
    folder = str(ctx.get("config_dir") or "")
    return out + [("config folder", name) for name, value in sorted(view["launch"].items()) if folder and str(value) == folder]


def inspect_cell(spec, cell, harness, auth, runner, cwd, ctx, identities=False):
    """What doctor, validate and prepare report about one cell's environment. Returns (report, view);
    the report holds no env values except identity output, the view holds secrets."""
    local = runner.name == "local" or (ctx.get("environment_profile") or {}).get("backend") == "local"
    view = worker_view(spec, harness, auth, ctx)
    if not local:  # the worker's env is rebuilt elsewhere; its harness settings and shell are unknown here
        view.update(effective=dict(view["process"]), settings=[], source={})
    shell_vars = shell_env(view["shell"], view["effective"], cwd) if local else None
    observed = getattr(harness, "tool_shell_observed", False)
    configuration, runs_here, env_warning, not_passed = configuration_controls(cell, harness, auth), local, "", []
    if isinstance(runner, plugins.get("runner", "wrapper")):
        prefix = runner.prefix()
        env, _, runs_here = prefix.reach()
        if env != "yes":
            configuration["known_where_worker_runs"] = False
            configuration["note"] += (" The worker runs behind runner.prefix: ajx cannot know which configuration it loads "
                                      "there, nor whether that is clean.")
        env_warning, not_passed = prefix.env_warning(_set_for_worker(spec, cell, auth, ctx, view))
    report = {
        "local_runner": local,
        "runs_here": runs_here,   # on this machine and as this user
        "env_warning": env_warning,
        "env_not_passed_on": not_passed,
        "harness_settings": [{"source": s, "names": sorted(v)} for s, v in view["settings"]],
        "tool_shell": (f"{view['shell']} -c" + ("" if observed else " (assumed)")) if local else None,
        "tool_shell_probed": shell_vars is not None,
        "overrides": env_findings(spec, cell, auth, view, shell_vars) if shell_vars is not None else [],
        "shell_leads_back": [f"{n} {startup_source(n, view['effective']) or 'in its startup files'}"
                             for n in ownvars.shell_leads_back(spec, cwd, shell_vars or {})],
        "collisions": collision_findings(spec, cell, auth, view),
        "snapshot_restored": sorted(n for n in (*spec["env"], *(cell.get("env") or {}))
                                    if n in getattr(harness, "tool_shell_restores", ())),
        "errors": view["errors"],
        "configuration": configuration,
        "shell_startup": shell_startup_controls(cell, ctx),
        "aws_settings_sources": _aws_settings_sources(view),
    }
    if identities:
        report["auth_identity"] = (auth_identity(auth, view["effective"])
                                   if local or not ctx.get("environment_profile") else None)
        cmd = spec["task"].get("identity_cmd")
        shell = view["shell"]
        report["task_identity"] = identity_result(cmd, cwd, guarded(ctx, view["effective"]), shell) if cmd and local else None
        # What a command that omits the task's --profile acts as: with Bedrock, the model's own account.
        report["default_aws_identity"] = (identity_result(DEFAULT_AWS_IDENTITY, cwd, view["effective"], shell)
                                          if local and uses_aws(spec, auth, view) else None)
        report["aws_profile_source"] = next((startup_source(n, view["effective"]) for n in ("AWS_PROFILE", "AWS_DEFAULT_PROFILE")
                                             if startup_source(n, view["effective"])), None) if local else None
    return report, view


def warnings(report, auth, view):
    out = [f"could not model the worker's env: {e}" for e in report.get("errors") or []]
    out += [override_text(f, report["tool_shell"]) for f in report["overrides"]]
    out += [asks.first(f"the shell of the agent's tool commands sets a path in your own folder of starting files again: {name}. Commands of the worker "
            "that use it work with your files, not the workspace's: take it out there, or set shell_startup = \"skip\" in the cell")
            for name in report.get("shell_leads_back") or ()]
    if report["collisions"]:
        out.append(collision_text(report["collisions"], auth, view))
    for name in report.get("snapshot_restored") or []:
        out.append(f"{name} is reset before every tool command from the harness's shell snapshot (taken from a login "
                   "shell with your rc files), so the agent may not see the value ajx sets; not probed")
    if report.get("env_warning"):
        out.append(report["env_warning"])
    if report["local_runner"] and not report["tool_shell_probed"]:
        out.append(f"could not probe the agent's tool shell ({view['shell']} -c); [env] overrides are unchecked")
    return out


def default_identity_warning(report, said=str):
    """Warn when an aws command without the task's --profile would act as someone else. said: the words for what aws printed (given.answer)."""
    default, task = report.get("default_aws_identity"), report.get("task_identity")
    if not default or not default["ok"] or (task and task["ok"] and task["output"] == default["output"]):
        return None
    whose = " (the model's account)" if default["output"] == (report.get("auth_identity") or "").strip() else ""
    text = (f"an aws command or SDK call in the agent's tool shell that omits the task's --profile acts as "
            f"{said(default['output'])}{whose}, not as the task identity; teardown does not look there")
    if report.get("aws_profile_source"):
        text += f". {report['aws_profile_source']} sets the AWS profile for that shell; {SKIP_HINT}"
    for source in report.get("aws_settings_sources") or []:
        text += (f". Effective AWS environment settings {', '.join(source['names'])} come from {source['source']}; "
                 "skipping shell startup does not disable these harness settings")
    return text


def record(report):
    """environment.json form: names and sources only."""
    return {"harness_settings": report["harness_settings"], "tool_shell": report["tool_shell"],
            "tool_shell_probed": report["tool_shell_probed"], "collisions": report["collisions"],
            "snapshot_restored": report["snapshot_restored"], "errors": report["errors"],
            "configuration": report.get("configuration"), "shell_startup": report.get("shell_startup"),
            "aws_settings_sources": report.get("aws_settings_sources"), "env_not_passed_on": report.get("env_not_passed_on"),
            "overrides": [{k: f[k] for k in ("name", "origin", "settings_source", "shell_startup", "model_affected")}
                          for f in report["overrides"]]}


def recorded_notes(environment):
    """One sentence per recorded override or collision (environment.json), for reports and the digest."""
    checks = (environment or {}).get("env_checks") or {}
    out = []
    for o in checks.get("overrides") or []:
        where = ([o["settings_source"]] if o.get("settings_source") else []) \
            + (["the tool shell's startup files"] if o.get("shell_startup") else [])
        who = "the harness (model calls) and the agent's commands" if o.get("model_affected") else "the agent's commands"
        out.append(f"{o['origin']} {o['name']} was replaced by {' and '.join(where)}; {who} did not see the value ajx set")
    if checks.get("collisions"):
        out.append(f"{', '.join(checks['collisions'])} set for the task also drive the harness's model access; "
                   "one of the two did not get its intended value")
    return out


def run_preflight(commands, cwd, env, stop_on_failure=False, executor=None):
    """A preflight passes when it exits 0 within its timeout and prints no credential errors (unless the
    entry sets allow_auth_errors, e.g. for a check that expects access to be denied)."""
    results = []
    for cmd in commands:
        res = executor(cmd) if executor else run_shell(cmd["run"], cwd, timeout=cmd["timeout"], env=env)
        rec = {"name": cmd["name"], **{k: res[k] for k in ("cmd", "exit_code", "timed_out", "started_at",
                                                            "stopped_at", "stdout", "stderr")},
               "auth_errors": [] if cmd.get("allow_auth_errors") else auth_errors_of(res, "stdout", "stderr")}
        if "location" in res:
            rec["location"] = res["location"]
        rec["passed"] = res["exit_code"] == 0 and not res["timed_out"] and not rec["auth_errors"]
        results.append(rec)
        if stop_on_failure and not rec["passed"]:
            break
    return results


def preflight_failure(rec):
    why = "timed out" if rec["timed_out"] else f"exit {rec['exit_code']}"
    detail = "; ".join(rec["auth_errors"]) or excerpt((rec["stderr"] or rec["stdout"]).strip(), 300)
    return f"{why}" + (f": {detail}" if detail else "")


def no_verdict(state):
    """Why the checks of a run gave no result: their stage ended in an error. None: they did, or did not run. A
    verify.json beside it is the answer of an earlier check. The native CLI's envcheck.NoVerdict is the same."""
    stage = ((state or {}).get("stages") or {}).get("verify") or {}
    if stage.get("status") != "error":
        return None
    why = str(stage.get("error") or "")
    return "the checks gave no result: " + (why.partition("Error: ")[2] or why)[:600]


def output_lost(state):
    """Says that the recording of what the worker printed has a hole: the disk did not take a part of it. None: it is
    whole. The native CLI's envcheck.OutputLost is the same."""
    lost = ((state or {}).get("execute") or {}).get("output_lost")
    if not isinstance(lost, dict):
        return None
    what = "the recording of the worker's output is not whole"
    if lost.get("stdout_lines"):
        what = f"{lost['stdout_lines']} line(s) of the worker's output were lost"
    if lost.get("stderr_lines"):
        what += f"; {lost['stderr_lines']} line(s) of its error output were lost"
    return (f"{what} ({lost.get('error')}): the transcript is incomplete, and what is counted from it (tool calls, "
            "failures, tokens) can be too low")


CHECKS_PROVE_NOTHING = "the checks passed, but they do not show that the worker did the task"


def worker_problem(state):
    """Why the worker of a run did not end well, in plain words: the time limit, an interruption, an error
    exit, a signal or a failed launch. None: it exited 0, or the run records nothing about it.
    The native CLI's envcheck.WorkerProblem is the same rule."""
    def record(value):
        return value if isinstance(value, dict) else {}

    ex, stage = record(state.get("execute")), record(record(state.get("stages")).get("execute"))
    stop, status, code = str(ex.get("stop_reason") or ""), stage.get("status"), ex.get("exit_code")
    if ex.get("runner_problem"):
        return str(ex["runner_problem"])
    if ex.get("timed_out") or stop == "timeout":
        return "the worker reached the time limit"
    if ex.get("interrupted") or "interrupted" in (stop, status):
        return "the worker was interrupted"
    if type(code) in (int, float) and code < 0:
        return f"the worker was ended by signal {-code:.0f}"
    if type(code) in (int, float) and code != 0:
        cause = ex.get("argument_problem")
        return f"the worker exited with an error (exit {code:.0f})" + (f"; {cause}" if isinstance(cause, str) else "")
    if status == "error":
        return "running the worker failed"
    if stop.startswith("exit_"):
        return "the worker ended without an exit code"
    return None


def task_outcome(outcome, state):
    """The verified outcome of a run: what its checks returned, except that checks that all pass after a
    worker that did not end well are "worker_failed", never "succeeded". They can hold on the starting
    files ("the tests still pass"), so they do not show that the task was done. Every reader goes through
    it, so a folder an older ajx made reads the same way.
    A verdict counts only while no later check was begun: one that was cut, that failed to run or that still
    runs leaves "check_cut", never the older verdict."""
    stages = state.get("stages") if isinstance(state, dict) else None
    mark = stages.get("verify") if isinstance(stages, dict) else None
    if outcome and isinstance(mark, dict) and mark.get("status") in ("running", "interrupted", "error"):
        return "check_cut"
    return checked_outcome(outcome, state)


def was_cut(state):
    """Whether no verdict of this run counts, because a later check of it was begun and has not finished."""
    return task_outcome("succeeded", state) == "check_cut"


CHECK_CUT = ("the last check has not finished, so an earlier result does not count; `ajx run <trial>` asks again, or says "
             "why it cannot")


def checked_outcome(outcome, state):
    """The outcome that finished checks give."""
    return "worker_failed" if outcome == "succeeded" and worker_problem(state) else outcome


def without_program(verify):
    """The checks that did not find a program they need."""
    names = verify.get("checks_without_program")
    return names if isinstance(names, list) else []


def in_doubt(record):
    """How many checks have a note that makes their answer doubtful; record is verify.json or run.json."""
    return max(0, len(record.get("check_notes") or []) - len(without_program(record)))


def doubt_notes(record):
    """Those notes in check_notes of verify.json or run.json: the first one of a check without its program says only that."""
    notes = list(record.get("check_notes") or [])
    for name in without_program(record):
        told = next((note for note in notes if str(note).startswith(f"{name}: ")), None)
        if told is not None:
            notes.remove(told)
    return notes


def check_notes(verify, state):
    """Those notes, "<check>: <note>" each. A program that was not found is told apart (without_program). None count
    while a later check has not finished. The native CLI's envcheck.CheckNotes is the same rule."""
    checks = verify.get("checks") if isinstance(verify, dict) and not was_cut(state) else None
    return [f"{str(c.get('name') or '')[:120]}: {c['note']}" for c in checks or [] if isinstance(c, dict) and c.get("note")]


def check_side(verify, state):
    """Where the checks of a run in a container ran, to stand beside its verdict: "" without a container, and while no
    verdict counts. The native CLI's envcheck.CheckSide is the same rule."""
    checks = [c for c in verify.get("checks") or [] if isinstance(c, dict) and not c.get("not_made")] if isinstance(verify, dict) else []
    if ((state or {}).get("environment") or {}).get("backend") != "container" or not checks or was_cut(state):
        return ""
    inside = sum((c.get("location") or (c.get("definition") or {}).get("location")) == "environment" for c in checks)
    if inside in (0, len(checks)):
        return "checked in the container" if inside else "checked on the machine that runs ajx, not in the container"
    return f"{inside} of {len(checks)} checks ran in the container, the others on the machine that runs ajx"


def verdict_doubt(outcome, checks_with_auth_errors, state, verify=None):
    """What must stand beside a verified outcome wherever it is shown: checks that hit credential errors
    measured ajx's access, and checks that failed after a worker that did not end well judged only what it
    left. verify holds the notes of checks whose answer can say something else than it seems to, or whose program
    was not there. "" when the outcome needs no such words. The native CLI's envcheck.VerdictDoubt is the same rule."""
    if was_cut(state):
        return ""  # nor does what the earlier checks met
    count = len(checks_with_auth_errors or [])
    problem = worker_problem(state) if outcome in ("failed", "partial") else None
    closed = (state or {}).get("image_user_problem") if outcome in ("failed", "partial") else None
    missing = len(without_program(verify or {}))
    notes = in_doubt(verify or {})
    return "; ".join(([f"{count} check(s) hit credential errors"] if count else [])
                     + ([f"{missing} check(s) did not find a program they need"] if missing else [])
                     + ([f"{notes} check(s) in doubt"] if notes > 0 else []) + ([closed] if closed else [])
                     + ([problem] if problem else []))


def not_run(teardown):
    """Which [[teardown]] commands had not ended well when the person confirmed the cleanup; "" for none. not_run is their
    list, or how many there are where the text of a command does not belong (a report)."""
    left = (teardown or {}).get("not_run") or ()
    names = f"{left} command(s), which `ajx status` names" if isinstance(left, int) else ", ".join(f"`{one_line(run, 200)}`" for run in left)
    return (f"its cleanup was confirmed by hand, and this [[teardown]] had not ended well and was not run again: {names}. What it removes is still there, "
            "unless you removed it") if names else ""


def teardown_summary(results, defined, ran):
    """status: ok | failed (a command exited non-zero or timed out) | auth_errors (credential or
    permission errors printed, whatever the exit code) | skipped (no workspace, so nothing ran)."""
    failed = [i for i, r in enumerate(results) if r["exit_code"] != 0 or r["timed_out"]]
    errors = [line for r in results for line in r.get("auth_errors") or []]
    status = ("ok" if not defined else "skipped" if not ran else "auth_errors" if errors
              else "failed" if failed else "ok")
    return {"status": status, "commands": len(results), "failed": failed, "auth_errors": errors[:10]}
