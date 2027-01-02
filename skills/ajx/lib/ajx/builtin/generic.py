"""Harness-agnostic plugins: inherit/env auth, declarative harness, runners, checks."""

import base64
import http.client
import json
import os
import re
import shutil
import signal
import socket
import ssl
import stat
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from contextlib import ExitStack, contextmanager, nullcontext
from pathlib import Path

from .. import known_values, payers
from ..base import (AWS_CREDENTIAL_ENV, Auth, Check, Harness, Runner, auth_args, empty_telemetry, env_refs, fill, plain_output,
                    probe_failure, read_jsonl, resolve, version_of, which)
from ..environments import _run_docker
from ..outsearch import ABSENT, NOTES, OutputSearch, names_cr, without_mark
from ..plugins import names as plugin_names, register
from .codex import codex_account
from ..util import check_stop, child_env, context_shell, docker_place, fill_all, docker_client_words, end_of, now, one_line, run_shell, say, whole, without_password, write_json
from ..wrapper_prefix import POSIX, Prefix, code_reader, text_in_line


# ----------------------------------------------------------------------------- auth

@register("auth", "inherit")
class InheritAuth(Auth):
    """Default: the worker sees the caller's environment and the harness's own stored login.

    Config isolation is off by default because a login stored in the harness's home directory
    (Claude subscription, Kiro, Cursor...) is not visible from a fresh config dir. If your provider
    is env-driven (Bedrock, Vertex, API keys), set `isolates_config = true` in an [auth.*] profile
    of type "inherit" or use the matching provider type instead.
    """
    harnesses = ("*",)
    isolates_config = False

    # (marker var, provider label, harnesses that read it, other vars that provider reads)
    _HINTS = (("CLAUDE_CODE_USE_BEDROCK", "claude via Amazon Bedrock (AWS credentials)", ("claude-code",),
               ("ANTHROPIC_BEDROCK_*", "CLAUDE_CODE_SKIP_BEDROCK_AUTH") + AWS_CREDENTIAL_ENV),
              ("CLAUDE_CODE_USE_VERTEX", "claude via Google Vertex AI", ("claude-code",),
               ("CLOUD_ML_REGION", "ANTHROPIC_VERTEX_*", "VERTEX_REGION_*", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_*")),
              ("CLAUDE_CODE_USE_FOUNDRY", "claude via Microsoft Foundry", ("claude-code",), ("ANTHROPIC_FOUNDRY_*", "AZURE_*")),
              ("ANTHROPIC_API_KEY", "Anthropic API key", ("claude-code",), ("ANTHROPIC_BASE_URL",)),
              ("CODEX_API_KEY", "OpenAI API key", ("codex",), ("OPENAI_*",)),
              ("OPENAI_API_KEY", "OpenAI API key", (), ("OPENAI_*",)),  # Codex does not read it since 0.35.0
              ("GEMINI_API_KEY", "Gemini API key", ("gemini-cli",), ()),
              ("GOOGLE_GENAI_USE_VERTEXAI", "Gemini via Vertex AI", ("gemini-cli",), ("GOOGLE_*", "CLOUDSDK_*")),
              ("CURSOR_API_KEY", "Cursor API key", ("cursor-agent",), ()),
              ("COPILOT_GITHUB_TOKEN", "GitHub token for Copilot", ("copilot-cli",), ("GH_TOKEN", "GITHUB_TOKEN")))

    def _hints(self, env=None, any_adapter=True):
        """The providers env selects. A declarative adapter may read any of them (any_adapter);
        it is not known to sign in with any, unless its auth profile names an identity command."""
        env = os.environ if env is None else env
        declared = (any_adapter or bool(self.conf.get("identity_cmd"))) and self.harness not in plugin_names("harness")
        return [h for h in self._HINTS if env.get(h[0]) and (not self.harness or declared or self.harness in h[2])]

    def sign_in_vars(self, env=None):
        """model_vars without the providers a declarative adapter only may read: what a sign-in
        check (an identity command) may act on for this cell."""
        return super().model_vars(env) + tuple(v for h in self._hints(env, False) for v in (h[0],) + h[3])

    def provider_hint(self, env=None):
        return "; ".join(h[1] for h in self._hints(env)) or "no provider env vars set: harness stored login, if any"

    def describe(self):
        return {**super().describe(), "provider_hint": self.provider_hint()}

    def model_vars(self, env=None):
        return super().model_vars(env) + tuple(v for h in self._hints(env) for v in (h[0],) + h[3])

    def identity(self, env=None):
        if self.conf.get("identity_cmd"):
            return super().identity(env)
        # Only Bedrock model access has an AWS identity; an AWS_PROFILE alone belongs to the task.
        if not any(h[0] == "CLAUDE_CODE_USE_BEDROCK" for h in self._hints(env, False)):
            return None
        if not which("aws") and not self.identity_dry:  # dry: another place answers, with programs of its own
            return None
        source = os.environ if env is None else env
        for var in ("AWS_BEARER_TOKEN_BEDROCK", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"):
            if source.get(var):  # a Bedrock API key or a gateway: no SigV4 identity to show
                return f"not checked: Bedrock through {var} has no STS identity"
        return self._identity_of(["aws", "sts", "get-caller-identity", "--output", "text"], env)


@register("auth", "env")
class EnvAuth(Auth):
    """Generic profile for any provider: set/unset env vars, add args, run an identity command.

    [auth.my-gateway]
    type = "env"
    env = { ANTHROPIC_BASE_URL = "https://gateway.example", ANTHROPIC_AUTH_TOKEN = "${GATEWAY_KEY}" }
    unset = ["ANTHROPIC_API_KEY"]
    args = []
    required_env = ["GATEWAY_KEY"]
    identity_cmd = ["my-cli", "whoami"]
    isolates_config = true
    model_env = ["MY_PROVIDER_*"]      # other vars the provider reads; [env] keys matching them are flagged
    """
    harnesses = ("*",)
    description = "generic: set/unset env vars, add CLI args, run an identity command (any provider)"

    def __init__(self, conf=None):
        super().__init__(conf)
        self.required_env = tuple(self.conf.get("required_env") or ())
        self.isolates_config = bool(self.conf.get("isolates_config", True))


# ----------------------------------------------------------------------------- declarative harness

class Declarative(Harness):
    """Any headless agent CLI described in trial.toml, no code:

    [adapters.opencode]
    execute       = ["opencode", "run", "{prompt}"]       # argv list; never a shell string
    model_args    = ["--model", "{model}"]                 # appended when the cell sets a model
    effort_args   = []
    clean_args    = []                                     # present => clean supported
    clean_env     = { XDG_CONFIG_HOME = "{config_dir}" }   # env used for config="clean"
    resume        = ["opencode", "run", "--session", "{session_id}", "{prompt}"]  # enables self-narration
    no_tools_args = []                                     # appended on resume to keep narration read-only
    session_id_regex = "session[:= ]+([A-Za-z0-9_-]{8,})"  # searched in stdout+stderr
    prompt_via    = "arg"                                  # arg | stdin
    version       = ["opencode", "--version"]
    strip_env     = []
    env           = {}

    Placeholders: {prompt} {prompt_file} {model} {effort} {workspace} {config_dir} {session_id} {run_token}.
    {session_id} inside execute is a pre-generated UUID for CLIs that accept one.
    Telemetry: wall clock + stdout/stderr. Write a Python plugin for tokens/tool calls.
    """

    def __init__(self, name, conf):
        self.plugin_name = name
        self.conf = conf
        self.binary = conf["execute"][0]
        self.version_argv = conf.get("version")
        self.can_resume = bool(conf.get("resume"))
        self.clean_supported = "clean_args" in conf or "clean_env" in conf
        self.strip_env = tuple(conf.get("strip_env") or ())
        # A key it has no place for changes nothing in the worker's command.
        used = json.dumps([conf.get(k) for k in ("execute", "resume", "env", "clean_args", "clean_env")], default=str)
        self.takes = tuple(k for k in ("model", "effort") if conf.get(f"{k}_args") or "{" + k + "}" in used)
        self.telemetry = "wall clock and stdout only (declarative adapter)"

    def prompt_argument(self, text, args=()):
        """What can go wrong with this task text as an argument: ("code", "option" or "long", the words) or None.
        shortcut: only Linux's limit for one argument is known here; macOS counts all arguments together, and a
        text over that limit fails there when the worker starts."""
        for key in ("execute", "resume"):
            problem = self._code_problem(key, args)
            if problem:
                return "code", problem
        words = [*self.conf["execute"], *(args or ())]
        for i, arg in enumerate(words):
            if not isinstance(arg, str) or "{prompt}" not in arg:
                continue
            size = len(arg.replace("{prompt}", text).encode("utf-8", "replace"))
            if sys.platform == "linux" and size > 131071:
                return "long", (f"the task text makes an argument of {size} bytes for {self.binary}, and Linux takes at "
                                "most 131071")
            if arg.startswith("{prompt}") and text.startswith("-") and "--" not in words[:i]:
                return "option", (f'the task text starts with "-" and is passed as an argument, so {self.binary} may '
                                  "read it as an option")
        return None

    def _code_problem(self, key, args):
        """Why the task text would run as commands in this command of the adapter, or ""."""
        words = self.conf.get(key)
        reader = code_reader([*(words if isinstance(words, list) else ()), *(args or ())], "{prompt}", self.conf.get("prompt_via") == "stdin")
        if not reader:
            return ""
        own = (f'pass the text as an argument of its own, as in ["{reader}", "-c", "agent \\"$1\\"", "agent", "{{prompt}}"], or '
               if reader in POSIX else 'pass the text as a variable, with env = { TASK = "{prompt}" } and \\"$TASK\\" in the line, or '
               if reader == "script" else "")   # its agent has a terminal, not standard input
        return (f"{reader} reads the task text in [adapters.{self.plugin_name}] {key} as code, so words of the text can run as "
                f'commands; {own}give it to the agent on standard input (prompt_via = "stdin", without {{prompt}})')

    def prompt_line(self, args=()):
        """One line on a command in which a shell may read the task text, or ""."""
        for key in ("execute", "resume"):
            parts = [self.conf.get(k) for k in (key, "model_args", "effort_args", "clean_args", "no_tools_args")]
            kind, word = text_in_line([w for part in (*parts, args) if isinstance(part, (list, tuple)) for w in part]) or ("", "")
            where = f"[adapters.{self.plugin_name}] {key}"
            if kind == "ssh":
                return (f"{where} has {one_line(word, 60)} in front of the task text. When it runs ssh, a shell on the other side reads the text, and "
                        'words of the task can run as commands. The text on standard input ends this line: prompt_via = "stdin", '
                        "without {prompt}")
            if kind:
                return (f"{where} has the task text and other words in one part ({one_line(word, 60)}). When a shell reads this part, words of the "
                        'task can run as commands. Safe then: the text on standard input (prompt_via = "stdin", without {prompt}), or '
                        '["bash", "-c", "agent \\"$1\\"", "agent", "{prompt}"]. For an agent that only reads its arguments, "{prompt}" as a '
                        "part of its own ends this line")
        return ""

    def _model(self, cell):
        """The cell's model where it reaches the command."""
        used = "model" in self.takes or any("{model}" in a for a in cell.get("args") or [])
        return cell.get("model") if used else None

    def _values(self, ctx, prompt, sid, write=True):
        pf = ctx["run_dir"] / "prompt-input.txt"
        if write:
            pf.write_text(prompt, encoding="utf-8")
        cell = ctx["cell"]
        return {"prompt": prompt, "prompt_file": str(pf), "model": cell.get("model") or "",
                "effort": cell.get("effort") or "", "workspace": str(ctx["workspace"]),
                "config_dir": ctx["config_dir"], "session_id": sid or "", "run_token": ctx.get("run_token", "")}

    def _argv(self, ctx, template, values, extra=()):
        cell = ctx["cell"]
        argv = list(template)
        if cell.get("model"):
            argv += self.conf.get("model_args") or []
        if cell.get("effort"):
            argv += self.conf.get("effort_args") or []
        argv += list(extra) + list(cell.get("args") or [])
        return fill_all(argv, values) + auth_args(ctx)

    def _env(self, ctx, values):
        env = codex_account(ctx)  # of an adapter that wraps codex
        env.update({k: fill(str(v), values) for k, v in (self.conf.get("env") or {}).items()})
        if ctx["cell"]["config"] == "clean":
            env.update({k: fill(str(v), values) for k, v in (self.conf.get("clean_env") or {}).items()})
        return env

    def clean_env(self, ctx):
        """The adapter's own env/clean_env as launched, so doctor and prepare model the worker's env."""
        return self._env(ctx, self._values(ctx, ctx.get("prompt_text", ""), None, write=False))

    def _stdin(self, prompt):
        return prompt if self.conf.get("prompt_via") == "stdin" else None

    def _find_session(self, ctx, stage, fallback):
        rx = self.conf.get("session_id_regex")
        if not rx:
            return fallback
        text = "\n".join(r.get("line", "") for r in read_jsonl(ctx["run_dir"] / f"{stage}.raw.jsonl"))
        err = ctx["run_dir"] / f"{stage}.stderr.txt"
        text += "\n" + (err.read_text(errors="replace") if err.exists() else "")
        m = re.search(rx, text)
        return m.group(1) if m else fallback

    def execute(self, ctx):
        pre = str(uuid.uuid4()) if "{session_id}" in " ".join(self.conf["execute"]) else None
        values = self._values(ctx, ctx["prompt_text"], pre)
        extra = (self.conf.get("clean_args") or []) if ctx["cell"]["config"] == "clean" else []
        argv = self._argv(ctx, self.conf["execute"], values, extra)
        proc = self.run(ctx, argv, "execute", stdin_data=self._stdin(ctx["prompt_text"]),
                        extra_env=self._env(ctx, values))
        proc["argv"] = self.safe_argv(ctx, argv, hide=(ctx["prompt_text"],))
        proc["session_id"] = self._find_session(ctx, "execute", pre)
        problem = self.prompt_argument(ctx["prompt_text"], ctx["cell"].get("args"))
        if problem and proc.get("exit_code") not in (0, None):
            proc["argument_problem"] = problem[1]
        return proc

    def narrate(self, ctx, prompt):
        sid = self.stage_state(ctx, "execute").get("session_id")
        if not (self.conf.get("resume") and sid):
            return None
        args = ctx["cell"].get("args")
        problem = self._code_problem("resume", args)   # an attempt of an older ajx is not asked at the start
        if not problem and re.search(r"[^\w.:@%+=,/-]", str(sid), re.A) and code_reader([*self.conf["resume"], *(args or ())], "{session_id}"):
            problem = f"the session id that session_id_regex found has signs that a shell in [adapters.{self.plugin_name}] resume reads as its own"
        if problem:
            raise ValueError(problem)
        values = self._values(ctx, prompt, sid)
        argv = self._argv(ctx, self.conf["resume"], values, self.conf.get("no_tools_args") or [])
        proc = self.run(ctx, argv, "narrate", stdin_data=self._stdin(prompt), extra_env=self._env(ctx, values))
        proc.update(argv=self.safe_argv(ctx, argv, hide=(prompt,)), session_id=sid,
                    tools_disabled=bool(self.conf.get("no_tools_args")))
        return proc

    def normalize(self, ctx, stage, exclude_message_ids=()):
        return empty_telemetry(
            session_id=self.stage_state(ctx, stage).get("session_id"),
            model_ids=[self._model(ctx["cell"]) or "harness default (unrecorded)"],
            **plain_output(ctx["run_dir"] / f"{stage}.raw.jsonl", whole=stage != "execute"),
            timestamp_source="ajx process start/stop and stdout arrival",
            limitations=[f"{self.name}: declarative adapter; no token or tool-call telemetry"])


# ----------------------------------------------------------------------------- runners

@register("runner", "local")
class LocalRunner(Runner):
    """Run the worker directly on this machine (default)."""


# The docker runner's own settings. internal/builtin/docker_conf.go has the same rules and words.
_DOCKER_KEYS = ("type", "image", "mounts", "args", "local_transcripts")
# docker options people write as a [runner] key
_DOCKER_FLAGS = ("network", "user", "memory", "cpus", "platform", "hostname", "entrypoint", "gpus")
_DOCKER_SWITCHES = ("read_only", "privileged", "init")   # the ones that take no value
_VOLUME_NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_.-]+")
_HOST_PATH = re.compile(r"(~|\.\.?)?(/|\Z)")


def docker_problems(conf, base):
    """What docker would not get from a [runner] table with type = "docker", or would read as something else than it
    says. base: the folder of trial.toml."""
    out = []
    for key in sorted(set(conf) - set(_DOCKER_KEYS)):
        value, flag = conf[key], "--" + key.replace("_", "-")
        hint = 'docker\'s own options go into args, as in args = ["--network", "none"]'
        if key == "env":
            hint = "the worker's variables go into [env], or into env of the cell"
        elif key in ("volumes", "mount", "volume"):
            hint = 'folders go into mounts = ["./data:/data"]'
        elif key in _DOCKER_SWITCHES:
            hint = f'write args = ["{flag}"]'
        elif isinstance(value, str) and key in _DOCKER_FLAGS:
            hint = f'write args = ["{flag}", "{value}"]'
        out.append(f"the docker runner has no setting {key}, so docker would not get it: {hint}")
    if not isinstance(conf.get("image"), str) or not conf["image"].strip():
        out.append("the docker runner needs image, the name of the image to start")
    if not _string_list(conf.get("args")):
        out.append('the docker runner\'s args must be a list of strings, as in args = ["--network", "none"]')
    if not _string_list(conf.get("mounts")):
        return [*out, 'the docker runner\'s mounts must be a list of strings, as in mounts = ["./data:/data"]']
    for m in conf.get("mounts") or []:
        try:
            _mount_source(m, base)
        except ValueError as exc:
            out.append(str(exc))
    return out


def _string_list(value):
    return value is None or isinstance(value, list) and all(isinstance(v, str) for v in value)


def _list_of(value):
    return [value] if isinstance(value, str) else list(value or [])


def _mount_source(m, base):
    """(What docker gets for the left part of a mount, the path it is or None for a volume), read as docker compose
    reads it: ./x and ../x are beside trial.toml, ~ is the home folder, a bare name is a docker volume."""
    parts = m.split(":")
    if not 2 <= len(parts) <= 3 or "" in parts or not parts[1].startswith("/"):
        raise ValueError(f'the mount "{m}" must read FOLDER:/PATH/IN/THE/CONTAINER, with :ro after it for a read-only one')
    source = parts[0]
    if _HOST_PATH.match(source):
        if source[0] == "~":
            if not os.environ.get("HOME"):
                raise ValueError(f'the mount "{m}" needs the home folder, and HOME is not set')
            source = os.path.expanduser("~") + source[1:]
        source = "/" + os.path.normpath(os.path.join(base, source)).lstrip("/")
        return source, source
    volume = _VOLUME_NAME.fullmatch(source)
    if volume and not os.path.lexists(os.path.join(base, source)):
        return source, None
    if volume:
        raise ValueError(f'the mount "{m}" names a docker volume, and {source} is also beside trial.toml: write "./{m}" for '
                         f'that one, or args = ["-v", "{m}"] for the volume')
    if source[0] in "$~":
        raise ValueError(f'the mount "{m}" starts with something ajx does not fill in: write the path itself, or start it with ~/')
    raise ValueError(f'the mount "{m}" names neither a docker volume nor a path that ajx reads: write "./{m}" for a path '
                     "beside trial.toml, or start it with ~/ or /")


def missing_mounts(conf, base):
    """The mounts whose folder is not there. docker would make an empty one in its place, owned by root."""
    return sorted(f'the mount "{m}": {path} does not exist (a path that only docker knows goes into args = ["-v", "{m}"])' for m, path in _missing_mounts(conf, base).items())


def _missing_mounts(conf, base):
    """The path of each mount that is not there."""
    out = {}
    for m in (conf.get("mounts") or []) if _string_list(conf.get("mounts")) else []:
        try:
            path = _mount_source(m, base)[1]
            if path:
                os.stat(path)
        except (FileNotFoundError, NotADirectoryError):
            out[m] = path
        except (OSError, ValueError):
            pass
    return out


def mounts_beside(conf):
    """A mount of a folder named from trial.toml (./x, ../x). An older ajx gave docker something else for it."""
    return _string_list(conf.get("mounts")) and any(m.startswith(".") for m in conf.get("mounts") or [])


def mount_lines(conf, base):
    """What each mount is on this machine: a path, or a docker volume."""
    out = []
    for m in (conf.get("mounts") or []) if _string_list(conf.get("mounts")) else []:
        try:
            source, path = _mount_source(m, base)
        except ValueError:
            continue
        out.append(f'mount "{m}": {path or f"the docker volume {source}, no folder of yours"}')
    return out


@register("runner", "docker")
class DockerRunner(Runner):
    """Run the worker inside a container. The workspace is bind-mounted at the same path so
    paths in transcripts stay meaningful. Env vars are forwarded by name (values never logged).

    [runner]                      # or per cell: runner = { type = "docker", image = "..." }
    type = "docker"
    image = "my-agent-image:latest"
    mounts = ["~/.claude:/root/.claude"]   # optional extra mounts: ./x and ../x are beside trial.toml, a bare name is a docker volume
    args = ["--network", "bridge"]
    local_transcripts = false               # set true if transcripts are mounted back to the host

    Stopping a docker client does not stop its container. So AJX creates the container itself
    (`docker create` with the options above), records the id docker returns in the run folder, and
    streams `docker start -a -i <id>`. When that client ends, AJX asks Docker how the container ended:
    a lost connection is not the worker's end. When the worker ends, hits the time limit or is cancelled,
    AJX removes that one container by its id and checks that it is gone.
    """
    create_wait = 120   # seconds for `docker create`
    stop_wait = 20      # seconds for one stop_worker call
    lost_wait = 60      # seconds in which a Docker that gives no answer is asked what became of the worker

    def __init__(self, conf=None):
        super().__init__(conf)
        self.local_transcripts = bool(self.conf.get("local_transcripts", False))
        self._launch_env = None  # the environment docker create ran with: the stop must reach the same daemon
        self._container = None   # the one this ajx made and has not removed: its record can go with the run folder
        self._where = None       # which docker that is, as in its record
        self._unstopped = None   # an unconfirmed stop, kept so one `ajx run` waits for docker once, not at every step

    def wrap(self, argv, ctx, env):
        ws = str(ctx["workspace"])
        out = ["docker", "run", "--rm", "-i", "-v", f"{ws}:{ws}", "-w", ws]
        parent = ((ctx.get("state") or {}).get("paths") or {}).get("workspace_parent")
        if parent and os.path.dirname(ws) == parent:
            # Docker makes that folder for root alone. A worker can write beside its folder (`../x`), as in /tmp itself.
            out += ["--tmpfs", f"{parent}:exec,mode=1777"]
        for extra in (ctx.get("config_dir"), ctx.get("cache_dir")):  # keep transcripts/caches on the host
            if extra and Path(extra).exists():
                out += ["-v", f"{extra}:{extra}"]
        base = Path(ctx["spec"]["path"]).parent if (ctx.get("spec") or {}).get("path") else Path(ws)
        missing = _missing_mounts(self.conf, base)
        # The worker tells its journey after [[teardown]], which may have removed a folder again, and also when an older
        # ajx let it work with a setting that is refused today: it goes on without that mount.
        execute = ((ctx.get("state") or {}).get("stages") or {}).get("execute") or {}
        problems = docker_problems(self.conf, base) + missing_mounts(self.conf, base)
        if problems and execute.get("status") not in ("done", "error", "interrupted"):
            raise RuntimeError("; ".join(problems))
        for m in _list_of(self.conf.get("mounts")):
            try:
                source = _mount_source(m, base)[0]
            except ValueError:
                continue
            if m not in missing:
                out += ["-v", source + m[m.index(":"):]]
        for name in sorted(env):
            out += ["-e", name]
        out += _list_of(self.conf.get("args")) + [self.conf["image"]]
        return out + list(argv)

    def prepare_worker(self, ctx, argv, env):
        """Turn wrap's `docker run ...` into a created container and the command that runs it. The id
        comes from docker itself and is saved before the container starts, so a cancel at any instant
        finds it."""
        if len(argv) < 3 or list(argv[:2]) != ["docker", "run"]:
            return argv
        stopped = self.stop_worker(ctx)
        if stopped and not stopped["confirmed"]:
            raise RuntimeError(f"refusing to start another container: {stopped['reason']}")
        execution = (ctx.get("state") or {}).get("execute")
        if stopped and execution:
            execution["runner_stop"] = stopped  # an earlier "not confirmed" is no longer true
        image = str(self.conf["image"])
        options = _without_removal(argv[2:], list(self.conf.get("args") or []), image)
        files = _line_files(_list_of(self.conf.get("args")))
        _refuse_wrong_line(files)   # before the pull, and before docker can repeat the line
        if not image_id(env, image)[0]:
            # Pull first, where a cancel can end the docker client and leave nothing behind.
            # A failed pull is reported by create below.
            _pull(env, ctx.get("timeout") or 3600, image)
        if ctx.get("pulled"):   # the image is here, and nothing is started
            ctx["pulled"]()
        # which docker: the trial can name another one by the time the container is ended
        where = {k: without_password(env[k]) for k in _DOCKER_PLACE if env.get(k)}
        if not where:   # then docker's own choice counts, and `docker context use` changes it
            code, name, _ = _docker(env, 5, "context", "show")
            where = {"DOCKER_CONTEXT": name.strip()} if code == 0 and len(name.split()) == 1 else {}
        # Not cancelled part way: a docker client killed while the daemon creates the container
        # would leave one that nothing knows about.
        with _signals_held():
            code, out, err = _docker(env, self.create_wait, "create", *options)
            cid = (out.split() or [""])[-1]
            if code is None and "did not finish" in err:
                err += (". If docker still makes the container, nothing starts it: look for one with status "
                        "Created in `docker ps -a` and remove it")
            if code and files:
                unread = _refuse_wrong_line(files)   # a file that was changed since
                if _REPEATS_LINE.search(err) or unread and len(err) >= 600:   # the end of a longer answer
                    err = _hidden_answer(files)
            if code != 0 or not _DOCKER_ID.fullmatch(cid):
                raise RuntimeError(f"docker create did not give a container: {err or out or 'no output'}")
            self._launch_env = env
            try:
                _docker_record(ctx).write_text(json.dumps({"id": cid, "env": where}) + "\n", encoding="utf-8")
            except OSError:
                _docker(env, 10, "rm", "-f", "-v", cid)
                raise
            self._container, self._where = cid, where
            record = Path(ctx["run_dir"]) / IMAGE_RECORD
            if not record.exists():   # the worker's: a later call in this folder (its own narration) may find another
                # Asked of the container: `docker create` can have pulled another image than the name led to before.
                _, own, _ = _docker(env, 10, "container", "inspect", "--format", "{{.Image}}", cid)
                write_json(record, {"image": image, "id": (own and image_id(env, own)[0]) or image_id(env, image)[0]})
        return ["docker", "start", "-a", "-i", cid]

    def ask(self, env, ask):
        """(problem, missing): why this runner cannot start a worker here: no docker, or a Docker that does not
        answer. missing says that a run will pull the image. Starts no container and pulls nothing. env is the
        worker's: ajx starts docker with it. ask(*argv) runs one bounded command."""
        if not shutil.which("docker", path=env.get("PATH", "")):
            return ("docker is not on the PATH" if not which("docker") else
                    f"docker is not on the PATH that this trial gives the worker ({env.get('PATH', '')})"), ""
        probe = ask("docker", "ps", "-q")
        if not probe["ok"]:
            said = " ".join(without_password(probe["output"]).split())
            return f"Docker does not answer ({probe_failure(probe)}): " + (said if len(said) <= 300 else said[:297] + "..."), ""
        image = str(self.conf.get("image") or "")
        if not ask("docker", "image", "inspect", image)["ok"]:
            return "", f"Docker does not have the image {image} yet: `ajx run` pulls it. "
        return "", ""

    def settle_worker(self, ctx, argv, err_path, proc, until):
        """Ask Docker what became of the worker's container once the docker client has ended: `docker start -a`
        ends too when it loses Docker, and also when the container never started."""
        if len(argv) != 5 or argv[1] != "start":
            return ""
        cid, waited, lost, silent, looks = argv[4], False, False, None, 0
        while True:
            code, out, err = _docker(self._launch_env, 10, "container", "inspect", "--format", "{{json .State}}", cid)
            check_stop()
            state = None
            if code == 0:
                try:
                    state = json.loads(out)
                except ValueError:
                    err = "Docker returned invalid inspection data"
            if not isinstance(state, dict) or not state.get("StartedAt"):
                if "no such container" in err.lower():
                    return "the worker's container was removed while the worker ran"
                cause = one_line(err or "Docker returned invalid inspection data", 200)
                if silent is None:
                    silent, lost = time.monotonic(), True
                    say(ctx, f"the connection to Docker was lost while the worker ran ({cause}); asking again for up to "
                             f"{self.lost_wait} seconds")
                elif time.monotonic() - silent > self.lost_wait or time.monotonic() > until:
                    return (f"Docker gave no answer for {time.monotonic() - silent:.0f} seconds after the connection to it was lost, so ajx "
                            f"does not know how the worker ended ({cause})")
            elif str(state.get("StartedAt")).startswith("0001-"):
                printed = end_of(err_path, 600).strip()
                cause = state.get("Error") or printed or "Docker gives no cause"
                if 'exec: "' in cause:  # after the names of four layers of Docker
                    cause = cause[cause.index('exec: "'):].removesuffix(": unknown")
                return "the worker never started in its container: " + one_line(cause, 600)
            elif not any(state.get(key) for key in ("Running", "Paused", "Restarting")):
                printed = end_of(err_path, 4000)
                lost = lost or waited or docker_client_words(printed)
                if lost and proc["exit_code"] != state.get("ExitCode") and not state.get("OOMKilled") and state.get("ExitCode") in (137, 143, 255):
                    # Docker itself ends a container so, for example when it restarts.
                    return (f"the worker's container was stopped while the connection to Docker was lost (exit {state['ExitCode']})")
                if lost or proc["exit_code"] != state.get("ExitCode"):
                    proc.update(docker_note=WORKER_OUTLIVED_DOCKER, stopped_at=now())
                proc["exit_code"] = state.get("ExitCode")
                return ""
            elif not str(state.get("FinishedAt") or "0001-").startswith("0001-"):
                return "the worker's container was restarted while the worker ran, so the task began again"
            else:  # it can end a moment after its client: say nothing at the first look
                silent = None
                if looks and not waited:
                    waited = True
                    say(ctx, "the connection to Docker was lost, but the worker still runs in its container; ajx waits for "
                             "its end or the time limit")
            if time.monotonic() > until:
                proc.update(timed_out=True, stopped_at=now())
                return ""
            looks += 1
            time.sleep(min(looks * 0.3, 2))
            check_stop()

    def stop_worker(self, ctx):
        """Remove the container this run recorded, by its id, and prove it is gone. None: no container
        is recorded. Safe to call again."""
        if self._unstopped:
            return self._unstopped
        path, record = _docker_record(ctx), {}
        try:
            record = {} if self._container else json.loads(path.read_text(encoding="utf-8"))
            cid = self._container or record["id"]
        except FileNotFoundError:
            return None
        except (OSError, ValueError, KeyError, TypeError):
            cid = None
        if not isinstance(cid, str) or not _DOCKER_ID.fullmatch(cid):
            return {"confirmed": False, "reason": f"the docker runner cannot read its container record {path}; "
                    "the worker's container may still be running: check `docker ps -a`, remove it by hand, "
                    "then delete that file"}
        # On a resume the launch environment is rebuilt from the trial.
        env = self._launch_env or child_env(dict(ctx.get("env") or {}), ctx.get("unset_env") or ())
        if not self._launch_env and isinstance(record.get("env"), dict):
            env = {**{k: v for k, v in env.items() if k not in _DOCKER_PLACE}, **{k: str(v) for k, v in record["env"].items() if k in _DOCKER_PLACE and v}}
        deadline = time.monotonic() + self.stop_wait
        status, last = "gone", ""
        with _signals_held():  # a second Ctrl-C must not cut the removal short
            while True:
                code, _, err = _docker(env, 5, "container", "inspect", "--format", "{{.Id}}", cid)
                if code == 0:
                    status = "removed"
                    rm_code, _, rm_err = _docker(env, 10, "rm", "-f", "-v", cid)
                    if rm_code != 0:
                        last = rm_err
                elif "no such container" in err.lower():
                    path.unlink(missing_ok=True)
                    self._container = None
                    return {"confirmed": True, "container": cid, "status": status}
                else:
                    last = err
                if time.monotonic() > deadline:
                    self._unstopped = {"confirmed": False, "container": cid, "reason":
                            f"the docker runner could not confirm that the worker's container {cid[:12]} is gone "
                            f"({last}); it may still be running: check `docker ps -a` and remove it with "
                            f"`{docker_place(self._where or record.get('env'))[1]} rm -f {cid[:12]}`"}
                    return self._unstopped
                time.sleep(0.2)


IMAGE_RECORD = "runner.image.json"


def image_id(env, image, wait=10):
    """(the id of the image that a name leads to now, or None; why there is none)."""
    code, out, err = _docker(env, wait, "image", "inspect", "--format", "{{.Id}}", image)
    return (out, "") if code == 0 and out else (None, err or "no answer")


WORKER_OUTLIVED_DOCKER = ("the connection to Docker was lost while the worker ran; ajx waited for the worker's own end. "
                          "What it printed after the loss is not in this record")


def _without_removal(argv, args, image):
    """Drop --rm, wrap's own and one in the trial's `args`, from the options of a container that ajx makes: a
    container that Docker removes by itself cannot be asked how it ended. ajx removes it. Docker refuses a restart
    policy beside --rm; so does ajx, for a worker that starts again would run the task twice."""
    for i, arg in enumerate(args):
        policy = arg.removeprefix("--restart=") if arg.startswith("--restart=") else (
            args[i + 1] if arg == "--restart" and i + 1 < len(args) else None)
        if policy not in (None, "no"):
            raise RuntimeError(f"the docker runner takes no restart policy ({policy}): the worker would run the task again")
    argv = list(argv[1:] if argv[:1] == ["--rm"] else argv)
    for i in range(len(argv) - len(args)):
        if argv[i:i + len(args) + 1] == [*args, image]:
            return argv[:i] + [arg for arg in args if arg != "--rm" and not arg.startswith("--rm=")] + argv[i + len(args):]
    return argv


# Docker's words for a line of an --env-file or --label-file that it does not take. They repeat the line, value and all.
_REPEATS_LINE = re.compile("contains whitespaces|no variable name on line|invalid utf8 bytes|poorly formatted")
_RIGHT_LINE = "A line reads NAME=VALUE or NAME, with no space in or behind the name, and a value ends with its line"


def _line_files(words):
    """The files that --env-file and --label-file name in these words of a docker command."""
    out = []
    for i, word in enumerate(words):
        option, one, value = word.partition("=")
        if option in ("--env-file", "--label-file") and (one or i + 1 < len(words)):
            out.append(value if one else words[i + 1])
    return out


def _hidden_answer(files):
    return f"docker may not take a line of {' or '.join(files)}: its answer can repeat the line, so ajx does not show it. {_RIGHT_LINE}"


def _refuse_wrong_line(files):
    """Raise for the first line that docker does not take, by docker's own rules (opts/file.go, pkg/kvfile of its client), and
    without a word of the line. True: ajx cannot read one of the files, which docker may (a pipe, or docker is a script with other rights)."""
    unread = False
    for name in files:
        try:
            if not stat.S_ISREG(os.stat(name).st_mode):   # a pipe can be read once, and that is docker's
                unread = True
                continue
            lines = Path(name).read_bytes().split(b"\n")
        except FileNotFoundError:   # docker says so, and reads no further
            return True
        except (OSError, ValueError):
            unread = True
            continue
        for number, line in enumerate(lines, 1):
            wrong = ""
            try:
                text = line.decode()
            except UnicodeDecodeError:
                text, wrong = "", "it is not UTF-8 text"
            text = re.sub(r"\A[^\S\x1c-\x1f]+", "", text.removeprefix("\ufeff") if number == 1 else text)   # what is a space to docker
            key, equals, _ = text.partition("=")
            if len(line) >= 65536:
                wrong = "it is longer than 65535 bytes"
            elif text and text[0] != "#":
                if not key:
                    wrong = "it has no name before the `=`"
                elif equals and "\0" in key:
                    wrong = "it has a zero byte in the name (is the file UTF-16?)"
                elif " " in key or "\t" in key:
                    wrong = "it has a space or a tab before the first `=`" if equals else "it has a space or a tab, and no `=`"
            if wrong:
                raise RuntimeError(f"docker does not take line {number} of {name}: {wrong}. {_RIGHT_LINE}. "
                                   "ajx does not show the line, because it can hold a secret")
    return unread


_DOCKER_ID = re.compile(r"[0-9a-f]{64}")


_DOCKER_PLACE = ("DOCKER_HOST", "DOCKER_CONTEXT")   # the variables that choose the docker a command talks to


def _docker_record(ctx):
    return Path(ctx["run_dir"]) / "runner.container.json"


def _docker(env, limit, *args):
    """One docker command in its own session, so a Ctrl-C typed at the terminal does not reach it.
    Returns (exit code or None, stdout, stderr tail)."""
    try:
        proc = subprocess.run(["docker", *args], env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True,
                              errors="replace", timeout=limit, start_new_session=True)
    except subprocess.TimeoutExpired:  # its text holds the whole command line: the worker's arguments stay out
        return None, "", f"docker {args[0]} did not finish in {limit} seconds"
    except OSError as exc:
        return None, "", f"{type(exc).__name__}: {exc}"[-600:]
    return proc.returncode, proc.stdout.strip(), without_password(proc.stderr.strip())[-600:]


def _pull(env, limit, image):
    """`docker pull`, ended at once by a stop, also one that is passed on to a pool thread (`parallel` above 1)."""
    try:
        _run_docker(["docker", "pull", image], env=env, timeout=limit, grace=0, watch=True)
    except (OSError, subprocess.TimeoutExpired):
        pass


@contextmanager
def _signals_held():
    """Hold SIGINT, SIGTERM and SIGHUP back until the block ends; they are then delivered."""
    held = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM, signal.SIGHUP})
    try:
        yield
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, held)


@register("runner", "wrapper")
class WrapperRunner(Runner):
    """Any argv prefix: ssh, a CI sandbox, firejail, `sandbox-exec`, a devcontainer exec...

    [runner]
    type = "wrapper"
    prefix = ["ssh", "builder@host", "cd {workspace} &&"]
    local_transcripts = false

    A program that keeps its arguments apart (sudo -u x, docker exec c) gets the worker's words as they are; ssh and
    `sh -c` get one quoted line. shell_join = true or false says which, for a program ajx does not know: see
    wrapper_prefix.py.

    AJX stops only the local prefix process (TERM, then KILL, to its process group). What the prefix
    started elsewhere (a remote shell behind ssh, a job in a sandbox service) ends only if the prefix
    program ends it when it is signaled; AJX cannot see or stop it.
    """
    def __init__(self, conf=None):
        super().__init__(conf)
        self.local_transcripts = bool(self.conf.get("local_transcripts", False))

    def prefix(self):
        return Prefix(self.conf)

    def wrap(self, argv, ctx, env):
        return self.prefix().command(argv, {"workspace": str(ctx["workspace"]), "run_token": ctx.get("run_token", "")})


# ----------------------------------------------------------------------------- checks

def _env_for_checks(ctx):
    """Same env as preflight and teardown: the caller's, minus what the auth profile unsets, plus ajx's."""
    from ..util import child_env
    return child_env(ctx.get("check_env", {}), payers.commands_unset(ctx))


@register("check", "shell")
class ShellCheck(Check):
    """run = "<shell command>"; expect_exit (default 0); expect_stdout = "<regex>" (optional)."""

    def run(self, check, ctx):
        pattern = check.get("expect_stdout")
        with OutputSearch(pattern, min(max(check["timeout"], 10), 60)) if pattern else nullcontext() as search:
            if search:
                ctx = {**ctx, "watch_stdout": search.feed}
            res = context_shell(check["run"], ctx, timeout=check["timeout"], location=check.get("location", "host"))
            passed = (not res["timed_out"]) and res["exit_code"] == int(check.get("expect_exit", 0))
            detail = f"exit={res['exit_code']}" + (" timeout" if res["timed_out"] else "")
            if passed and search:
                passed, note = search.found(res["stdout"])
                detail += f"; {note}" if note else ""
                if not passed and res.get("docker_note"):
                    res["error"] = f"expect_stdout was not found, but {res['docker_note']}"
                if note and res.get("output_held_open"):
                    detail += ("; a background process still held the output 5 seconds after the command ended, "
                               "and what it wrote later was not looked at")
        return {**res, "passed": passed, "detail": detail}


@register("check", "file_exists")
class FileExistsCheck(Check):
    """path = "<glob relative to workspace>"; min_count (default 1); contains = "<regex>" (optional).
    A [part] of path stands for its own name too."""

    LOOKED_FOR = "; looked for "   # begins what the detail says of a path with a [name] in it
    # [slug], as Next.js, SvelteKit, Nuxt and Astro name the files of a route. Not [0-9], and not [Mm]akefile.
    _NAME_PART = re.compile(r"(?<![A-Za-z\]])\[\[?(?:\.\.\.)?(?:[A-Za-z_]|[A-Za-z_]{2}[\w.=+-]*)\]\]?(?![A-Za-z\[])", re.A)
    _SET = re.compile(r"\[(!(?:\][^\]]*|[^\]]+)|\][^\]]*|[^!\]][^\]]*)\]")
    LIMIT = 1_000_000_000  # how much of a file, in bytes, `contains` is looked for in; the Go CLI has the same limit

    @classmethod
    def _search(cls, fd, regex):
        """(found, what to tell the person): in pieces when the file is long, by the search of expect_stdout."""
        too, only = names_cr(regex.pattern)
        if os.fstat(fd).st_size <= 1 << 20:
            with os.fdopen(fd, encoding="utf-8", errors="replace", closefd=False, newline="") as stream:
                text = without_mark(stream.read(), regex.pattern)
            return bool(not only and regex.search(re.sub("\r\n?", "\n", text)) or too and regex.search(text)), ""
        for lines in (*(() if only else (True,)), *(("raw",) if too else ())):
            os.lseek(fd, 0, os.SEEK_SET)
            with OutputSearch(regex.pattern, 60, lines=lines) as search:
                left = cls.LIMIT
                while left > 0 and (chunk := os.read(fd, min(left, 1 << 20))):
                    search.feed(chunk)
                    left -= len(chunk)
                found, note = search.found()
            if found:
                return True, ""
        if left <= 0 and os.fstat(fd).st_size > cls.LIMIT:
            return False, f"only the first {cls.LIMIT // 1_000_000} MB were looked at"
        return False, "" if note == NOTES[ABSENT] else note.replace("expect_stdout", "contains")

    @classmethod
    def _matches(cls, root_fd, relative, regex):
        """Open every component beneath the workspace without following worker-created links. Gives (match, note)."""
        if not relative.parts or any(part in (".", "..") for part in relative.parts):
            return False, ""
        try:
            with ExitStack() as opened:
                parent_fd = root_fd
                for part in relative.parts[:-1]:
                    parent_fd = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                                        dir_fd=parent_fd)
                    opened.callback(os.close, parent_fd)
                fd = os.open(relative.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                             dir_fd=parent_fd)
                opened.callback(os.close, fd)
                if not stat.S_ISREG(os.fstat(fd).st_mode):
                    return False, ""
                return (True, "") if regex is None else cls._search(fd, regex)
        except (OSError, ValueError):
            return False, ""

    @staticmethod
    def _through_links(ctx, relative):
        """The place in the workspace that `relative` leads to, or None when a link on the way was not among the starting
        files (the worker made it) or leads out of the workspace."""
        root, at = os.path.realpath(ctx["workspace"]), ""
        fixture = ((ctx.get("spec") or {}).get("task") or {}).get("fixture_dir")
        for part in relative.parts:
            at = os.path.join(at, part)
            if not os.path.islink(os.path.join(root, at)):
                continue
            real = os.path.realpath(os.path.join(root, at))
            if not fixture or not os.path.islink(os.path.join(fixture, at)) or not real.startswith(root + "/"):
                return None
            at = real[len(root) + 1:]
        return Path(at)

    @classmethod
    def _glob(cls, ctx, workspace, pattern):
        """pathlib's glob, but a [part] also stands for itself: [slug] is the name of a folder too. It goes through no link that the worker made."""
        parts = [part for part in pattern.split("/") if part not in ("", ".")]
        if pattern.endswith("/") or not any(map(cls._SET.search, parts)):
            yield from workspace.glob(pattern)
            return

        seen = set()

        def walk(folder, parts):
            if (folder, len(parts)) in seen:   # with two ** one folder is reached in many ways
                return
            seen.add((folder, len(parts)))
            try:
                plain = not re.search(r"[*?[]", parts[0])   # looked up by name: a Mac's disk takes App for app
                names = [parts[0]] * os.path.lexists(folder / parts[0]) if plain else sorted(os.listdir(folder))
            except OSError:
                return
            deep = parts[0] == "**"
            rest = parts[1:]
            if deep and rest:
                yield from walk(folder, rest)
            name = None if deep or plain else re.compile(cls._part(parts[0]), re.S)
            for path in (folder / one for one in names if not name or name.fullmatch(one)):
                if not rest:
                    yield path
                if deep and os.path.isdir(path) and not os.path.islink(path):   # path.is_dir() raises where the folder cannot be entered
                    yield from walk(path, parts)
                elif not deep and rest and os.path.isdir(path) and (not os.path.islink(path) or cls._through_links(ctx, path.relative_to(workspace))):
                    yield from walk(path, rest)
        yield from walk(workspace, parts)

    @classmethod
    def _part(cls, text):
        out, end = "", 0
        for found in [*cls._SET.finditer(text), None]:
            out += "".join({"*": ".*", "?": "."}.get(c) or re.escape(c) for c in re.sub(r"\*+", "*", text[end:found.start() if found else None]))
            if found:
                body, end = found[1], found.end()
                no, body = body[0] == "!", body.removeprefix("!")
                chars = re.escape(body[0]) + re.sub(r"\\-(.[^-]?)", r"-\1", re.escape(body[1:]), flags=re.S)   # a dash between two is a range
                out += f"(?:{re.escape(found[0])}|[{'^' * no}{chars}])"
                try:
                    re.compile(out)
                except re.error:   # [...sign-in] is no set: n comes after i
                    out = out[:out.rindex("(?:")] + re.escape(found[0])
        return out

    @classmethod
    def read_as_set(cls, spec, check):
        """What to know before the start of a file check on a [name]: the starting files pass it already, by a file that has one of the letters
        there and not the name. "" when they do not."""
        fixture, pattern = spec["task"].get("fixture_dir"), check.get("path")
        if check.get("type") != "file_exists" or not fixture or not cls._NAME_PART.search(pattern):
            return ""
        name, ctx = cls._NAME_PART.sub(lambda m: m[0].replace("[", "[[]"), pattern), {"workspace": str(fixture), "spec": spec}
        try:
            now, by_name = (cls().run({**check, "path": path}, ctx) for path in (pattern, name))
        except (TypeError, ValueError, re.error):   # a wrong setting: the check itself says it
            return ""
        if not now["passed"] or by_name["passed"]:
            return ""
        return (f"the check {check.get('name')!r} passes on the starting files as they are, whatever the worker does: {now['detail'].partition(cls.LOOKED_FOR)[0]}. "
                f"It takes {pattern} by this name, and also with each [ ] as one character of those in it. For the name alone write path = '{name}'")

    def run(self, check, ctx):
        from ..util import now
        started = now()
        workspace, pattern = Path(ctx["workspace"]), check.get("path")
        if not isinstance(pattern, str) or not pattern or "\x00" in pattern \
                or Path(pattern).is_absolute() or ".." in Path(pattern).parts:
            return {"passed": False, "detail": "file_exists requires a glob beneath the workspace",
                    "started_at": started, "stopped_at": now()}
        regex = re.compile(check["contains"], re.M) if check.get("contains") else None
        hits, notes = [], []
        try:
            root_fd = os.open(workspace, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                for path in dict.fromkeys(self._glob(ctx, workspace, pattern)):   # with two ** pathlib finds one file twice
                    relative = path.relative_to(workspace)
                    place = self._through_links(ctx, relative)
                    match, note = self._matches(root_fd, place, regex) if place else (False, "")
                    if match:
                        hits.append(path)
                    elif note:
                        notes.append((note, str(relative)))
            finally:
                os.close(root_fd)
        except OSError:
            pass  # Missing, replaced, or inaccessible workspaces cannot supply file evidence.
        passed = len(hits) >= int(check.get("min_count", 1))
        rel = [whole(str(p.relative_to(workspace))) for p in hits[:20]]
        detail = f"{len(hits)} match(es): {rel}"
        for note in dict.fromkeys(note for note, _ in notes if not passed):
            detail += f"; {note} of {[whole(name) for other, name in notes if other == note][:5]}"
        if self._NAME_PART.search(pattern):
            detail += f"{self.LOOKED_FOR}{pattern} by this name, and with each [ ] as one character of those in it"
        return {"passed": passed, "detail": detail, "started_at": started,
                "stopped_at": now()}


def _server_of(ctx, sock):
    """Whose server a check reached, while the connection is open: {"port", "owner" (or None), "mine", "sure", "unknown"}.
    unknown: it is a server of this machine and ajx cannot tell whose."""
    from ..check_truth import PortServer, server_owner
    try:
        there, here = sock.getpeername(), sock.getsockname()
    except OSError:
        return None
    found = PortServer()
    if ctx.get("run_dir") and (there[0] == here[0] or there[0].startswith("127.")):  # this machine
        found = server_owner(ctx["run_dir"], there[0], there[1])
    return {"address": there[0], "port": there[1], "owner": found.owner or None, "mine": found.mine, "sure": found.sure,
            "unknown": found.listening and not found.owner}


@register("check", "http")
class HttpCheck(Check):
    """url = "..."; expect_status (default 200); expect_body = "<regex>" (optional), looked for in the answer
    whatever its status is.

    The url may hold ${VAR} references and a sign-in (`https://user:${PASSWORD}@host/`), sent as basic
    authentication. A record names the url as it is written in the trial file."""

    BODY = 10_000_000  # how much of an answer, in bytes, is looked at; the Go CLI has the same limit
    HEAD = 1 << 16     # as much when no text is asked for

    @staticmethod
    def _get(open_url, request, seconds, most):
        """Send `request` and read `most` bytes, all within `seconds`: urllib counts them for each read alone.
        Returns (status or None, body, the error that ended it early or None)."""
        answer, body, trouble, over = [], bytearray(), [], threading.Event()

        def ask():
            try:
                try:
                    resp = open_url(request, timeout=seconds)
                except urllib.error.HTTPError as exc:  # an answer too, with a status from 400 up
                    resp = exc
                with resp:
                    answer.append(resp.status)
                    while len(body) < most and not over.is_set():
                        chunk = resp.read1(1 << 16)
                        if not chunk:
                            if getattr(resp, "length", None):
                                trouble.append(ConnectionError("the connection ended early"))
                            break
                        body.extend(chunk)
            except Exception as exc:  # noqa: BLE001
                trouble.append(exc)

        reader = threading.Thread(target=ask, daemon=True)
        end = time.monotonic() + seconds
        reader.start()
        while reader.is_alive() and (left := end - time.monotonic()) > 0:
            reader.join(min(left, 0.1))
            check_stop()
        late = reader.is_alive()
        over.set()
        why = TimeoutError("timed out") if late else trouble[0] if trouble else None
        return answer[0] if answer else None, bytes(body[:most]), why

    def _look(self, pattern, body, seconds, broke, url):
        """Look for `pattern` in the answer. Returns (found, what to tell the person)."""
        longer, body = len(body) > self.BODY, body[:self.BODY]
        with OutputSearch(pattern, seconds, lines=False) as search:
            search.feed(body)
            found, note = search.found()
        if found:
            return True, ""
        if longer:
            note += f" in the first {self.BODY // 1_000_000} MB; the answer is longer, and the rest was not looked at"
        elif broke:
            note += "; the answer broke off"
            if isinstance(broke, (TimeoutError, ConnectionError)) and not broke.errno:
                note += f": {broke}"
            elif not env_refs(url):  # its text can name the host (_why)
                note += f": {type(broke).__name__}: {broke}"
        return False, "; " + note.replace("expect_stdout", "expect_body")


    class _SameHost(urllib.request.HTTPRedirectHandler):
        """A redirect to the same scheme, host and port keeps the sign-in; another one does not get it."""

        def redirect_request(self, req, *args):
            new = super().redirect_request(req, *args)
            signin = req.unredirected_hdrs.get("Authorization")
            # full_url: behind a proxy, `host` is the proxy
            if new and signin and urllib.parse.urlsplit(new.full_url)[:2] == urllib.parse.urlsplit(req.full_url)[:2]:
                new.add_unredirected_header("Authorization", signin)
            return new

    class _ProxyUnread(Exception):
        """Names the variable only: urllib's own errors repeat the address, its password too."""

        def __init__(self, variable):
            super().__init__(f"the proxy address in {variable} cannot be read; write it as "
                             "http://user:password@host:port, and percent-encode each character of the user name and "
                             "password that is not a letter, a digit or one of - . _ ~")

    class _Proxy(urllib.request.ProxyHandler):
        def proxy_open(self, req, proxy, type):
            if req.host and urllib.request.proxy_bypass(req.host):
                return None  # super() would read the address first
            try:
                kind, _, _, host = urllib.request._parse_proxy(proxy)  # as super() reads it
                if not host or type == "http" and kind not in (None, "http", "https", "socks4", "socks5", "socks5h"):
                    raise ValueError
                http.client.HTTPConnection(urllib.parse.unquote(host))  # reads the port, connects to nothing
            except (ValueError, http.client.InvalidURL):
                raise HttpCheck._ProxyUnread(max((name for name, value in os.environ.items()  # the lowercase one wins
                                                  if value == proxy and name.lower() == f"{type}_proxy"),
                                                 default=f"{type}_proxy")) from None
            return super().proxy_open(req, proxy, type)

    @staticmethod
    def _request(url):
        """A Request, with the sign-in that the url may hold."""
        parts = urllib.parse.urlsplit(url)
        signin, at, host = parts.netloc.rpartition("@")
        if not at:
            return urllib.request.Request(url)
        if not re.fullmatch(r"(?:[A-Za-z0-9._:~!$&'()*+,;=@-]|%[0-9A-Fa-f]{2})*", signin):
            raise ValueError("invalid userinfo")
        request = urllib.request.Request(parts._replace(netloc=host).geturl())
        user, _, password = signin.partition(":")
        pair = urllib.parse.unquote_to_bytes(user) + b":" + urllib.parse.unquote_to_bytes(password)
        request.add_unredirected_header("Authorization", "Basic " + base64.b64encode(pair).decode())
        return request

    @staticmethod
    def _why(url, exc):
        """What went wrong. The error's own text can repeat any piece of the url, cut at any place, so for a url
        with a variable it is not used."""
        if isinstance(exc, HttpCheck._ProxyUnread):
            return str(exc)
        if not env_refs(url):
            return f"{type(exc).__name__}: {exc}"
        cause = exc.reason if isinstance(exc, urllib.error.URLError) and isinstance(exc.reason, Exception) else exc
        why = ("the host name was not found" if isinstance(cause, socket.gaierror)
               else "timed out" if isinstance(cause, TimeoutError)
               else "connection refused" if isinstance(cause, ConnectionRefusedError)
               else "the TLS connection failed" if isinstance(cause, ssl.SSLError)
               else "the url is not valid once its variables are filled in; percent-encode a value that holds a space, "
               "%, or one of / ? # @ : [ ]" if isinstance(cause, (ValueError, http.client.InvalidURL))
               or cause is exc and isinstance(exc, urllib.error.URLError)
               else "the connection failed")
        return f"{why} (url as written: {url})"

    def run(self, check, ctx):
        from ..spec import note_url
        from ..util import now
        note_url(check["url"])
        started = now()
        isolated = bool(ctx.get("environment_profile"))
        proxy_policy = "disabled" if isolated else "urllib_default"
        # A fresh opener avoids both ambient proxy discovery and any global opener
        # another coordinator component installed. Never mutate urllib's global state.
        server = []  # of the last connection: a redirect can lead to another one

        class Seen:
            def do_open(self, http_class, req, **kwargs):
                class Connection(http_class):
                    def connect(self):
                        super().connect()
                        server[:] = [_server_of(ctx, self.sock)]
                return super().do_open(Connection, req, **kwargs)

        handlers = [type("Http", (Seen, urllib.request.HTTPHandler), {}), type("Https", (Seen, urllib.request.HTTPSHandler), {})]
        proxies = urllib.request.ProxyHandler({}) if isolated else self._Proxy()
        pattern = check.get("expect_body")
        try:
            request = self._request(resolve(check["url"]))
            open_url = urllib.request.build_opener(*handlers, self._SameHost(), proxies).open
        except Exception as exc:  # noqa: BLE001
            status, broke = None, exc
        else:
            status, body, broke = self._get(open_url, request, check["timeout"], self.BODY + 1 if pattern else self.HEAD)
        if status is None:
            return {"passed": False, "detail": f"request failed: {self._why(check['url'], broke)}",
                    "proxy_policy": proxy_policy, "started_at": started, "stopped_at": now()}
        passed, detail = status == int(check.get("expect_status", 200)), f"status={status}"
        if passed and pattern:
            passed, note = self._look(pattern, body, min(max(check["timeout"], 10), 60), broke, check["url"])
            detail += note
        return {"passed": passed, "detail": detail,
                "stdout": known_values.hide_cut(body[:self.HEAD].decode(errors="replace"))[:2000],
                "server": server[0] if server else None, "proxy_policy": proxy_policy, "started_at": started, "stopped_at": now()}


__all__ = ["Declarative", "version_of", "which"]
