"""Base contracts for plugins plus shared parsing helpers.

A run context `ctx` (dict) handed to plugins contains:
  spec, cell, run_dir (Path), workspace (Path), config_dir (str, per-run, empty),
  cache_dir, home_dir (explicit environments), run_token, timeout, prompt_text,
  state (per-stage results so far), environment_profile, agent_configuration_profile,
  env (dict: trial env + cell env + auth env, already resolved), unset_env (list),
  runner (Runner instance), auth (Auth instance or None).

Normalized telemetry returned by Harness.normalize():
  {"session_id", "model_ids", "final_text", "stop_reason",
   "events": [{"kind": "tool", "tool_use_id", "name", "input", "input_raw", "at", "end",
               "is_error", "output", "message_id"} | {"kind": "text", "text", "at", "message_id"}],
   "usage": [{"id", "at", "output_tokens"}],  # incremental, final value per message
   "usage_status", "expected_output_tokens", "tool_status", "expected_tool_calls",
   "harness_reported": {...},  # harness estimates (cost, credits), always labeled
   "timestamp_source", "limitations": [...], "message_ids": [...]}
"""

import json
import math
import os
import re
import shutil
import signal
import subprocess
import threading
import time
from pathlib import Path

from . import known_values, payers, worker_owner
from .util import check_stop, child_env, end_session, fill, loads, now, read_jsonl, run_streaming, say, tell_sign_in


# --------------------------------------------------------------------------- helpers

def end_call(record, ctx=None):
    """End what the agent of a call left running (record: its launch record), before anybody looks at its folder. On a Mac
    it can miss a process that moved to a session of its own."""
    if not worker_owner.launched(record):   # the record can be gone with the reports: this ajx knows what it started
        return
    try:
        if worker_owner.copied(record):   # the call belongs to the folder it was copied from, and may be at work there
            os.unlink(record)
            return
        if not worker_owner.stop_recorded(record) and worker_owner.names_left(record):
            say(ctx or {}, f"{Path(record).name.partition('.')[0]}: {worker_owner.unproven_reason(record)}")
    except (OSError, RuntimeError) as exc:
        tell_sign_in(f"ajx could not end all that the agent of a report call started ({exc}): it can still write into {os.path.dirname(record)}.")
    worker_owner.forget_launch(record)
    try:
        os.unlink(record)
    except OSError:
        pass


def _container_of(runner, argv, env):
    """The container that an agent runs in, when the process that ajx starts is only its docker client; None: there is none."""
    started = getattr(runner, "_started", None)
    if isinstance(started, dict) and started.get("container"):
        return {"id": started["container"], "env": {"DOCKER_HOST": runner.profile["docker_host"]}}
    if list(argv[:4]) == ["docker", "start", "-a", "-i"]:
        where = getattr(runner, "_where", None)   # as in its record, also when docker's own choice counted, which `docker context use` changes
        return {"id": argv[4], "env": where if isinstance(where, dict) else {key: env[key] for key in ("DOCKER_HOST", "DOCKER_CONTEXT") if env.get(key)}}
    return None


# What the AWS SDKs and CLI read to pick credentials, account and region (not output settings
# such as AWS_PAGER): a Bedrock-backed harness shares exactly these with an AWS task.
AWS_CREDENTIAL_ENV = ("AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID",
                      "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN", "AWS_CONFIG_FILE",
                      "AWS_SHARED_CREDENTIALS_FILE", "AWS_BEARER_TOKEN_*", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME",
                      "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_*", "AWS_EC2_METADATA_*", "AWS_ENDPOINT_URL*",
                      "AWS_SDK_LOAD_CONFIG", "AWS_STS_REGIONAL_ENDPOINTS", "AWS_CA_BUNDLE", "AWS_USE_FIPS_ENDPOINT")


NO_PROGRAM = "executable not found: "  # starts the error of a probe whose program is not on the PATH: nothing was asked


def probe_command(argv, timeout, env=None, folder=None):
    """Run a version or identity command, headless and bounded, and keep how it ended apart from what
    it printed: output alone is no evidence that the command worked. Holds neither argv nor env values.
    folder: where it runs; None for ajx's own."""
    probe = {"checked": True, "ok": False, "exit_code": None, "timed_out": False, "output": "", "error": None}
    argv = list(argv) if isinstance(argv, (list, tuple)) else [argv]  # a bare value names the program
    binary = isinstance(argv[0], str) and shutil.which(argv[0], path=None if env is None else env.get("PATH", ""))
    if not binary:
        probe["error"] = f"{NO_PROGRAM}{argv[0]}"
        return probe
    # The program gets a session of its own, so a stop sent to ajx's group does not reach it: from
    # before it starts, a plain TERM or HUP ends ajx through the finally below, which takes it along.
    stops, proc, out, err, ended = {}, None, b"", b"", False
    stop = {"held": True, "signal": None}

    def stopped(signum, frame):
        if stop["signal"] is None:  # a second stop must not cut the clean-up short
            stop["signal"] = signum
            if not stop["held"]:  # while the program starts or is cleaned up, the stop waits its turn
                if proc is not None:
                    try:  # ended here too, so no moment of the raise below can leave it running
                        os.killpg(proc.pid, signal.SIGKILL)
                    except OSError:
                        pass
                raise SystemExit(128 + signum)

    if threading.current_thread() is threading.main_thread():
        for s in (signal.SIGTERM, signal.SIGHUP):
            if signal.getsignal(s) is signal.SIG_DFL:
                stops[s] = signal.SIG_DFL
                signal.signal(s, stopped)
    try:
        try:
            proc = subprocess.Popen([os.path.abspath(binary), *argv[1:]], cwd=folder, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env,
                                    stdin=subprocess.DEVNULL, start_new_session=True)
        except (OSError, TypeError, ValueError) as exc:  # cannot start, or an argv that is no list of text
            probe["error"] = f"{type(exc).__name__}: {getattr(exc, 'strerror', None) or exc}"
        finally:
            stop["held"] = False
        if stop["signal"] is not None:
            raise SystemExit(128 + stop["signal"])
        if proc is None:
            return probe
        end, over = time.monotonic() + timeout, None
        while True:
            try:
                out, err = proc.communicate(timeout=max(0, min(0.2, end - time.monotonic())))
                ended = True
                break
            except subprocess.TimeoutExpired as exc:
                check_stop()  # one that is passed on to this pool thread
                if over is None and proc.poll() is not None:
                    over = time.monotonic()
                if over is not None and time.monotonic() > over + 0.5:
                    out, err = exc.output or b"", exc.stderr or b""  # it ended; a child it left holds the output
                    if not (out.strip() or err.strip()):  # without an answer nothing is checked
                        probe["error"] = "it printed nothing, and a process it left still holds its output"
                    ended = True
                    break
                if over is None and time.monotonic() >= end:
                    probe["timed_out"] = True
                    break
    finally:
        stop["held"] = True
        if proc:
            if not ended:  # stopped or out of time: all of it, also what `timeout` put in a group of its own
                end_session(proc.pid)
            try:  # the whole group: a probe must not leave descendants, and one may hold the pipes open
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                pass
            try:
                proc.wait(timeout=5)  # reaped here, also when a stop cut the wait above short
            except subprocess.TimeoutExpired:
                pass
            if not probe["timed_out"] or stop["signal"] is not None:
                _close_pipes(proc)
        for s, handler in stops.items():
            signal.signal(s, handler)
        if stop["signal"] is not None:  # also a stop that came during the clean-up
            raise SystemExit(128 + stop["signal"])
    if probe["timed_out"]:
        try:
            out, err = proc.communicate(timeout=5)
        except subprocess.TimeoutExpired:
            pass
        finally:
            _close_pipes(proc)
    probe["exit_code"] = proc.returncode
    probe["ok"] = proc.returncode == 0 and not probe["timed_out"] and not probe["error"]
    text = out[-8000:] if out.strip() else err[-8000:]
    probe["output"] = known_values.hide_tail(text.decode(errors="replace"), 8000).strip()
    return probe


def _close_pipes(proc):
    """communicate() does it only when it comes to its end."""
    proc.stdout.close()
    proc.stderr.close()


def probe_failure(probe):
    """Why a checked probe is not ok; "" when it is ok or was never run."""
    if probe["timed_out"]:
        return "timed out"
    if probe["error"]:
        return probe["error"]
    return f"exit {probe['exit_code']}" if probe["exit_code"] else ""


def unchecked_probe(output=None):
    """What stands for a version or identity that no recorded command gave: unknown, not passed."""
    return {"checked": False, "ok": None, "exit_code": None, "timed_out": False, "output": output or "", "error": None}


def version_of(argv):
    try:
        probe = probe_command(argv, 20)  # a stop or the time limit takes the program's children along
        if probe["timed_out"] or probe["error"]:
            return f"unavailable ({probe_failure(probe)})"
        return probe["output"].splitlines()[0][:120] if probe["output"] else None
    except Exception as exc:  # noqa: BLE001 - doctor/report only
        return f"unavailable ({type(exc).__name__})"


def excerpt(value, limit=600):
    if value is None:
        return ""
    if not isinstance(value, str):
        value = json.dumps(value, ensure_ascii=False)
    value = value.strip()
    return value if len(value) <= limit else value[:limit] + f"... [{len(value) - limit} more chars]"


def summarize_input(data):
    if isinstance(data, dict):
        for key in ("command", "cmd", "file_path", "path", "absolute_path", "pattern", "url",
                    "query", "description"):
            if key in data:
                val = data[key]
                if isinstance(val, list):
                    val = " ".join(map(str, val))
                return excerpt(f"{key}: {val}", 300)
    return excerpt(data, 300)


def stream_records(raw_path):
    """Yield (arrival_ts, parsed_json_or_None, raw_line) from a run_streaming capture."""
    for rec in read_jsonl(raw_path):
        line = rec.get("line", "")
        try:
            parsed = loads(line)
        except (json.JSONDecodeError, TypeError):
            parsed = None
        yield rec.get("at"), parsed, line


def empty_telemetry(**overrides):
    out = {"session_id": None, "model_ids": [], "final_text": "", "stop_reason": None,
           "events": [], "usage": [], "usage_status": "unavailable", "expected_output_tokens": None,
           "tool_status": "unavailable", "expected_tool_calls": None, "harness_reported": {},
           "timestamp_source": "unknown", "limitations": [], "message_ids": []}
    out.update(overrides)
    return out


PLAIN_LINES = 2000
TEXT_EVENT_MAX = 1200


def plain_output(raw_path, whole=False):
    """final_text of an agent that prints plain text: what it printed, or its last PLAIN_LINES lines and how
    many came before them. The capture at raw_path keeps every line, also that of an env file
    which docker repeats."""
    lines = [r.get("line", "") for r in read_jsonl(raw_path)]
    before = 0 if whole else max(len(lines) - PLAIN_LINES, 0)
    out = {"final_text": known_values.without_said("\n".join(lines[before:]))}
    return {**out, "final_text_lines_before": before} if before else out


def tool_event(tid, name, raw_input, at, message_id=None):
    return {"kind": "tool", "tool_use_id": tid, "name": name, "input": summarize_input(raw_input),
            "input_raw": raw_input, "at": at, "end": None, "is_error": None, "output": "",
            "message_id": message_id}


def text_event(text, at, message_id=None):
    return {"kind": "text", "text": excerpt(text, TEXT_EVENT_MAX), "at": at, "message_id": message_id}


def finish_tool(call, at, is_error, output):
    if call is None:
        return
    call["end"] = at
    call["is_error"] = bool(is_error)
    if output:
        call["output"] = excerpt(output if isinstance(output, str) else json.dumps(output), 1500)


# --------------------------------------------------------------------------- contracts

class Harness:
    """Agent harness adapter. Override execute/narrate/normalize; set the capability flags."""
    plugin_name = "base"
    binary = None                 # executable name, for availability/doctor
    version_argv = None
    says_in_pieces = False        # its words come in small pieces, which normalize joins
    can_resume = False            # can re-enter the worker's own session to self-narrate
    can_report = False            # fresh reporting call with restricted tool permissions
    clean_supported = False       # can run with user skills/memory/MCP/instructions disabled
    enforces_budget = False       # stops a worker at [trial] max_budget_usd
    takes = None                  # which of the cell keys model, effort, permission_mode and permission_args it
                                  # passes on; None: it does not say (ajx then claims nothing about them)
    verified_live = False         # adapter validated against a real installed CLI by ajx tests
    default_auth = "inherit"
    strip_env = ()                # env vars (or 'PREFIX*') coupling a child to a parent agent session
    telemetry = "wall clock only"  # human-readable summary for doctor/report

    @property
    def name(self):
        return self.plugin_name

    def available(self):
        return bool(self.binary) and shutil.which(self.binary) is not None

    def version(self):
        return version_of(self.version_argv) if self.version_argv and self.available() else None

    def version_probe(self):
        """version(), with how the version command ended; an adapter without one is not checked."""
        if not self.version_argv or type(self).version is not Harness.version:  # a plugin's own version() stands
            return unchecked_probe(self.version())
        probe = probe_command(self.version_argv, 20)
        probe["output"] = (probe["output"].splitlines() or [""])[0][:120]
        return probe

    def clean_env(self, ctx):
        """Env vars that isolate harness config for config='clean' (e.g. a per-run home dir)."""
        return {}

    def settings_env(self, env, project_dir=None):
        """Env the harness applies from its own settings on top of the process env `env`, as
        [(source label, {name: value}), ...] lowest precedence first. Default: none."""
        return []

    tool_shell_observed = False   # True once tool_shell() matches what the real CLI was seen to run
    tool_shell_restores = ()      # env vars the harness resets before each tool command (e.g. a PATH snapshot)

    def tool_shell(self, env):
        """Shell the agent's tool commands run in (`<shell> -c <command>`). Default `$SHELL`: assumed,
        not observed; claude-code overrides it with its observed behavior."""
        return env.get("SHELL") or "/bin/sh"

    def run(self, ctx, argv, stage, stdin_data=None, timeout=None, extra_env=None):
        """Launch argv for `stage`, capturing stdout/stderr under run_dir. The returned proc dict
        carries a redacted `argv` (secrets and prompts never reach state.json)."""
        env = dict(ctx["env"])
        env.update(extra_env or {})
        if why := payers.named_but_missing(ctx.get("auth"), env):
            raise RuntimeError(why)
        drop = tuple(self.strip_env) + tuple(ctx.get("unset_env") or ())
        drop += withheld_from(ctx, env)
        env.update(for_agent(ctx.get("auth"), env, drop))
        environment = bool(ctx.get("environment_profile"))
        full_env = ctx["runner"].child_env(env, drop) if environment else child_env(env, drop)
        if environment and ctx.get("auth"):
            problems = ctx["auth"].environment_problems(full_env, ctx["environment_profile"])
            if problems:
                raise RuntimeError(f"environment authentication configuration is not ready: {'; '.join(problems)}")
        full_argv = ctx["runner"].wrap(argv, ctx, env)
        if stage == "narrate" and timeout is None:
            timeout = ctx.get("narrate_timeout") or 900
        # A runner that keeps its worker elsewhere (the docker runner's container) prepares it and
        # ends it itself: ending the local process does not.
        prepare = getattr(ctx["runner"], "prepare_worker", None)
        stop = getattr(ctx["runner"], "stop_worker", None)
        settle = getattr(ctx["runner"], "settle_worker", None)
        limit = timeout or ctx["timeout"]
        # Every agent runs under an owner, which ends all that it started. The worker's is the runner's to end: what it left
        # stays up for the checks. That of every other call ends here, with the call.
        record, call = ctx.get("process_record"), None
        if stage != "execute":
            record = call = Path(ctx["run_dir"]) / f"{stage}.process.json"
        try:
            if prepare:
                full_argv = prepare(ctx, full_argv, full_env)
            began = time.monotonic()
            # Else the runner ends what its docker client leaves.
            own_docker = getattr(type(ctx["runner"]), "stop_worker", Runner.stop_worker) is Runner.stop_worker and (not environment or ctx["environment_profile"].get("backend") == "local")
            proc = run_streaming(full_argv, ctx["workspace"], ctx["run_dir"] / f"{stage}.raw.jsonl",
                                 ctx["run_dir"] / f"{stage}.stderr.txt", timeout or ctx["timeout"],
                                 env=full_env, stdin_data=stdin_data, reap_after_exit=(stage != "execute"),
                                 record=record, container=_container_of(ctx["runner"], full_argv, full_env),
                                 stray=ctx.get("stray") if own_docker else None, pieces=self.says_in_pieces)
            if call:
                end_call(call, ctx)
                if proc.pop("process_record", None):   # of the owner, which is over
                    proc["pid"] = proc.pop("worker_pid", None)
            if settle and not proc["timed_out"]:
                # The launched command is only the client of the place where the worker runs.
                problem = settle(ctx, full_argv, ctx["run_dir"] / f"{stage}.stderr.txt", proc,
                                 began + limit if limit else math.inf)
                if problem:
                    problem = known_values.hide(problem)  # it can repeat the program's arguments
                    if stage == "execute" and ctx["state"].get("execute"):
                        ctx["state"]["execute"].update(proc, exit_code=None, runner_problem=problem,
                                                       stop_reason="unknown", stopped_at=now())
                    raise RuntimeError(problem)
        except BaseException as interrupted:
            if call:
                end_call(call, ctx)
            if environment:
                try:
                    if not isinstance(interrupted, Exception) and hasattr(ctx["runner"], "hurry"):
                        ctx["runner"].hurry()
                    ctx["runner"].abort(ctx)
                except BaseException as cleanup_error:
                    interrupted.add_note(f"Worker cancellation did not finish: {type(cleanup_error).__name__}")
            if stop:
                try:
                    stopped = stop(ctx)
                    if stopped and not stopped["confirmed"]:
                        interrupted.add_note(stopped["reason"])
                except BaseException as cleanup_error:
                    interrupted.add_note(f"Worker cancellation did not finish: {type(cleanup_error).__name__}")
            raise
        stopped = stop(ctx) if stop else None
        if stopped:
            proc["runner_stop"] = stopped
            if not stopped["confirmed"]:
                raise RuntimeError(stopped["reason"])
        if proc.get("output_lost") and stage != "execute":
            # The worker's evidence is kept with its hole. An answer with a hole is no answer.
            raise RuntimeError(f"the disk did not take all of the agent's answer ({proc['output_lost']['error']}); "
                               "it is not used")
        if environment and proc["timed_out"]:
            # Killing a Docker client does not stop the process inside its container.
            # The provider owns cancellation and must not silently recreate the worker.
            proc["environment_abort"] = ctx["runner"].abort(ctx)
        proc["argv"] = self.safe_argv(ctx, argv, hide=(stdin_data,))
        note_kept(ctx, proc)
        return proc

    def safe_argv(self, ctx, argv, hide=()):
        """argv for the record: prompts replaced by a marker, auth values redacted in any
        spelling ("--key=<redacted>" keeps the flag name)."""
        redact = auth_redactor(ctx.get("auth"))
        return ["<prompt>" if a in hide and a else redact(a) for a in argv]

    @staticmethod
    def stage_state(ctx, stage):
        return (ctx.get("state") or {}).get(stage) or {}

    def plan(self, ctx):
        """Facts knowable before launch (e.g. a pre-chosen session id), saved to state first."""
        return {}

    def execute(self, ctx):
        raise NotImplementedError

    def narrate(self, ctx, prompt):
        """Resume the worker's own session read-only and ask for the journey. None = unsupported."""
        return None

    def report(self, ctx, prompt, schema=None):
        """Return {proc, text, structured} from a fresh, restricted reporter session."""
        raise NotImplementedError(f"{self.name} has no reporter adapter")

    def report_result(self, ctx, proc):
        """Common response extraction for reporters using normalized event streams."""
        tel = self.normalize(ctx, ctx["stage_name"])
        proc.update(
            output_tokens=sum(u["output_tokens"] for u in tel.get("usage") or []
                              if u.get("output_tokens") is not None) if tel.get("usage") else None,
            model_ids=",".join(tel.get("model_ids") or []) or None,
            result_subtype=tel.get("stop_reason"),
            is_error=bool(proc.get("timed_out") or proc.get("exit_code") not in (None, 0)
                          or tel.get("stop_reason") in ("error", "failed", "cancelled")),
            limitations=tel.get("limitations") or [],
        )
        return {"proc": proc, "text": tel.get("final_text") or "", "structured": None}

    def normalize(self, ctx, stage, exclude_message_ids=()):
        raise NotImplementedError

    def transcripts(self, ctx):
        """The files in config_dir or home_dir that normalize reads. Only these, and the `transcript_path` that
        normalize returned, are kept when the attempt is archived; the rest of both folders is removed."""
        return []

    def progress(self, run_dir, stage="execute", limit=10):
        """Recent human-readable events from the stage's raw stream for live status; [] when unsupported.
        Each item: {'at': iso-or-None, 'kind': 'text'|'tool'|'result', 'text': str (<= 200 chars)}"""
        return []


class Auth:
    """Credential/provider profile for a harness.

    Config comes from trial.toml [auth.<profile>] with `type = "<plugin name>"`; values may
    reference the caller's environment as "${VAR}" so secrets never live in the trial file.
    """
    plugin_name = "inherit"
    harnesses = ("*",)            # harness plugin names this applies to
    description = "use whatever the caller's environment already provides"
    required_env = ()             # env vars that must resolve (names only are ever recorded)
    isolates_config = True        # whether harness clean-config isolation keeps auth working
    model_env = ()                # further vars (or 'PREFIX*') the provider reads for model access

    def __init__(self, conf=None):
        self.conf = dict(conf or {})
        if "isolates_config" in self.conf:
            self.isolates_config = bool(self.conf["isolates_config"])
        self.profile = self.plugin_name
        self.harness = None       # set by spec.auth_for to the cell's harness
        self.execute = ()         # the command of an [adapters.*] agent
        self.named = False        # the trial chose this sign-in: it is not the default of the agent
        self.environment_check = None  # optional readiness callback bound by spec.auth_for
        self.identity_probe = None     # how the last identity command ended (probe_command), if one ran

    @property
    def name(self):
        return self.plugin_name

    def env(self):
        """Env vars to set for the worker. Default: conf['env'] with ${VAR} resolution."""
        return {k: resolve(v) for k, v in (self.conf.get("env") or {}).items()}

    def for_agent(self, env, drop):
        """What the agent's own program gets beside its environment env, and no setup, check or cleanup command.
        drop: the caller's variables that the launch takes away."""
        return {}

    def withhold(self, spec, cell, state):
        """The caller's own variables that the agent's own program does not get, though each setup, check and cleanup command
        does: with them another sign-in would count. What the trial itself hands over stays. state: the attempt's."""
        return ()

    def unrecorded(self):
        """Further values that stay out of the record of a command line."""
        return []

    def extra_args(self):
        """Harness CLI args this profile needs (e.g. codex -c model_provider=...)."""
        return [resolve(a) for a in (self.conf.get("args") or [])]

    kept_from_agent = ()  # what the type itself unsets: for the agent, not for the trial's commands (payers.for_commands)

    def unset(self):
        """Env vars to remove so a different provider in the caller's env does not leak in."""
        return [*self.kept_from_agent, *(self.conf.get("unset") or ())]

    def prepare(self, ctx):
        """Hook to copy credentials into an isolated config dir, etc. Never log secret values."""
        note_kept(ctx, ctx.get("state"))

    def cleanup(self, ctx):
        """Hook to remove what prepare() placed in the per-run dirs before they are archived."""

    def missing(self, env):
        """The required variables that have no value. The profile can name some with any type of sign-in. Only type "env"
        hands those on to an explicit environment: with another one it is the caller's environment that must have them."""
        excused = [v for v in self.conf.get("required_env") or () if payers.may_be_missing(self, env, v)]
        named = [v for v in self.conf.get("required_env") or () if v not in self.required_env and not os.environ.get(v)]
        both = self.plugin_name == "anthropic-api" and (env.get("ANTHROPIC_AUTH_TOKEN") or "").strip()   # that type is for both
        return [payers.missing_var(v) for v in (*self.required_env, *named) if not env.get(v) and v not in excused and not (both and v in self.required_env)]

    def problems(self, env=None):
        """Check credentials, optionally against an explicit worker environment only."""
        explicit = env is not None
        env = {**os.environ, **self.env()} if env is None else env
        out = self.missing(env)
        for key, raw in (self.conf.get("env") or {}).items():
            if explicit and key not in env or payers.may_be_missing(self, env, key):
                continue
            for ref in re.findall(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}", str(raw)):
                if not os.environ.get(ref):
                    out.append(payers.empty_ref(key, ref))
        return out

    def environment_problems(self, env, environment):
        """Provider-specific checks before using a fresh HOME; never provision credentials."""
        return []

    def describe(self):
        """Non-secret record: type, var names, check command output (identity)."""
        env = self.env()
        return {"type": self.name, "env_names": sorted(env), "unset": self.unset(),
                "required_env": list(self.required_env), "isolates_config": self.isolates_config}

    def model_vars(self, env=None):
        """Env var names (or 'PREFIX*') the harness's model access depends on under this profile.
        A trial [env] or cell env key matching one shares a namespace with the model's credentials.
        `env` is the harness's effective environment, for profiles that infer their provider."""
        extra = self.conf.get("model_env") or ()
        return (tuple(self.conf.get("env") or {}) + tuple(self.required_env) + tuple(self.unset())
                + tuple(self.model_env) + ((extra,) if isinstance(extra, str) else tuple(extra)))

    def identity(self, env=None):
        """Who the model calls authenticate as. `env` is the environment the harness process really
        gets (worker env plus harness settings); default: the caller's env plus this profile's."""
        return self._identity_of(self.conf.get("identity_cmd"), env)

    identity_dry = False  # envcheck.asks_identity: record the question, run nothing

    def _identity_of(self, argv, env=None):
        if not argv:
            return None
        env = child_env(self.env(), self.unset()) if env is None else env
        self.identity_probe = probe = probe_command(payers.ask_aws(argv, env), 30, env)  # doctor reads how the command ended
        out = excerpt(probe["output"], 400)
        return out if probe["ok"] else f"identity check failed ({probe_failure(probe)}): {out}".strip()


def resolve(value):
    """Expand ${VAR} references from the caller's environment."""
    if not isinstance(value, str):
        return str(value)
    return _ENV_REF.sub(lambda m: os.environ.get(m.group(1), ""), value)


_ENV_REF = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}")


def env_refs(value):
    """The names of the ${VAR} references in value."""
    return _ENV_REF.findall(value) if isinstance(value, str) else []


REDACTED = known_values.REDACTED


def for_agent(auth, env, drop):
    give = getattr(auth, "for_agent", None)   # a plugin's own Auth may not have it
    return give(env, drop) if give else {}


def withheld(auth, spec, cell, env, state=None, runner=None):
    """The caller's own variables that the launch of the agent drops for auth. What the trial hands over stays: in env, or by
    name in the words of its runner (docker's -e NAME). runner: that table."""
    names = [*payers.outranked(auth, env), *(auth.withhold(spec or {}, cell, state or {}) if hasattr(auth, "withhold") else ())]
    words = set(re.findall(r"[A-Za-z0-9_]+", "\n".join(word for key in ("prefix", "args") for word in (runner or {}).get(key) or () if isinstance(word, str))))
    return tuple(name for name in dict.fromkeys(names) if name not in env and name not in words)


def withheld_from(ctx, env):
    """withheld for the call that ctx starts."""
    conf = getattr(ctx.get("runner"), "conf", None)
    return withheld(ctx.get("auth"), ctx.get("spec"), ctx.get("cell") or {}, env, ctx.get("state"), conf if isinstance(conf, dict) else None)


def note_kept(ctx, record):
    """Put them on record for the call that ctx starts: an attempt of an older ajx has none (Call.payer_changes)."""
    if isinstance(record, dict) and not ctx.get("environment_profile") and (kept := payers.kept(ctx.get("auth"), withheld_from(ctx, ctx.get("env") or {}))):
        record["kept_from_agent"] = kept


def auth_redactor(auth):
    """A function that hides the auth profile's values in one argument.

    Hidden: every value a ${VAR} in the profile's env or args resolved to, every env value of
    8 or more characters, and a whole argument equal to one of the profile's args that is not
    a flag.
    shortcut: a value under 8 characters is hidden only as a whole argument or as the end of
    one after "=", because hiding "1" inside every word would leave no readable record;
    upgrade if short secrets inside longer words matter.
    """
    if not auth:
        return lambda arg: arg
    values = {v for v in auth.env().values() if isinstance(v, str) and len(v) >= 8}
    values.update(getattr(auth, "unrecorded", list)())
    whole = {a for a in auth.extra_args() if not a.startswith("-")}
    conf = getattr(auth, "conf", None)   # a plugin's own Auth may keep no conf, or its own kind
    conf = conf if isinstance(conf, dict) else {}
    args = [a for a in conf.get("args") or [] if isinstance(a, str)] if isinstance(conf.get("args"), list) else []
    env = conf.get("env") if isinstance(conf.get("env"), dict) else {}
    # An argument of the profile is recorded as written, each ${VAR} hidden:
    # exact for any length of value, and for values joined into one word.
    # With every variable unset, the empty value stays visible.
    written = {resolve(a): _ENV_REF.sub(REDACTED, a) for a in args
               if any(os.environ.get(name) for name in _ENV_REF.findall(a))}
    for raw in [*args, *env.values()]:
        if isinstance(raw, str):
            values.update(os.environ.get(name, "") for name in _ENV_REF.findall(raw))
    for found in (values, whole):
        found.discard("")
    written.pop("", None)
    # Longest first, so a value that begins with another is hidden whole.
    order = lambda items: sorted(items, key=lambda v: (-len(v), v))  # noqa: E731
    long = order(v for v in values if len(v) >= 8)
    short = order(v for v in values if len(v) < 8)
    pattern = re.compile("|".join(re.escape(v) for v in long)) if long else None

    def redact(arg):
        if arg in whole or arg in values:
            return REDACTED
        arg = written.get(arg, arg)   # typed text around the ${VAR} can still hold a value
        if pattern:
            arg = pattern.sub(lambda _: REDACTED, arg)
        for v in short:
            if arg.endswith("=" + v):
                return arg[:len(arg) - len(v)] + REDACTED
        return arg
    return redact


class Runner:
    """Where a worker process executes. `wrap` turns a local argv into the real argv."""
    plugin_name = "local"
    local_transcripts = True      # harness transcript files are readable on this machine

    def __init__(self, conf=None):
        self.conf = dict(conf or {})

    @property
    def name(self):
        return self.plugin_name

    def wrap(self, argv, ctx, env):
        return list(argv)

    def prepare_worker(self, ctx, argv, env):
        """Make what must exist before the launch and return the argv to stream. For a runner whose
        worker a signal to the local process group cannot end (a container)."""
        return argv

    def settle_worker(self, ctx, argv, err_path, proc, until):
        """Called when the launched command, a client of the place where the worker runs, ended by itself.
        Wait (at most until time.monotonic() is `until`) for a worker that outlived it, and write the worker's own
        exit_code, or timed_out, into proc. Returns why the worker has no end of its own: it never started, its
        place is gone, or nobody answers. "" when it has one."""
        return ""

    def stop_worker(self, ctx):
        """End what this run's last prepare_worker made and prove it. None when there is nothing,
        else dict(confirmed, container, status | reason). Safe to call again."""
        return None

    def describe(self):
        return {"type": self.name, **{k: v for k, v in self.conf.items() if k != "type"}}


class Check:
    """Deterministic verification step. `run` returns dict(passed: bool, detail: str, ...)."""
    plugin_name = "shell"

    @property
    def name(self):
        return self.plugin_name

    def run(self, check, ctx):
        raise NotImplementedError


# Linux takes at most 128 KiB in one argument, its end mark included. ajx leaves room below that for what a
# wrapper adds when it quotes the text for another shell.
ARG_TEXT_BYTES = 100_000


def prompt_args(text, *before):
    """How a text reaches an agent that takes it as an argument or on standard input: (arguments, stdin).
    An argument that starts with "-" is an option to most programs, and a long one cannot be passed at all,
    so such a text goes on standard input. `before`: what stands before the text as an argument."""
    # a wrapper that joins the command for a shell writes three more bytes for each '
    if text.startswith("-") or len(text.encode("utf-8", "replace")) + 3 * text.count("'") > ARG_TEXT_BYTES:
        return [], text
    return [*before, text], None


def permission_args(ctx, default):
    """The cell's permission_args exactly as written, also an empty list; the adapter's default without them."""
    args = ctx["cell"].get("permission_args")
    return [default] if args is None else list(args)


def auth_args(ctx):
    auth = ctx.get("auth")
    return auth.extra_args() if auth else []


def which(binary):
    return shutil.which(binary)


__all__ = ["AWS_CREDENTIAL_ENV", "Harness", "Auth", "Runner", "Check", "Path", "auth_args", "env_refs", "excerpt", "empty_telemetry",
           "fill", "finish_tool", "for_agent", "permission_args", "plain_output", "probe_command", "probe_failure", "prompt_args", "read_jsonl", "resolve", "stream_records", "summarize_input", "text_event",
           "tool_event", "unchecked_probe", "withheld", "withheld_from", "version_of", "which"]
