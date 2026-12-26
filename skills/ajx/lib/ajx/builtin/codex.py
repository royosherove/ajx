"""OpenAI Codex CLI (`codex exec --json`). NOT verified live by ajx tests on this machine.

Event schema (documented JSONL): thread.started{thread_id}, turn.started, item.started/
item.updated/item.completed{item:{id,type,...}}, turn.completed{usage:{input_tokens,
cached_input_tokens,output_tokens}}, turn.failed{error}, error{message}.
Item types: agent_message{text}, reasoning, command_execution{command,aggregated_output,
exit_code,status}, file_change{changes}, mcp_tool_call{server,tool,status}, web_search{query}.
"""

import contextlib
import json
import os
import re
import shlex
import tempfile
from pathlib import Path

from ..base import _ENV_REF, auth_args, Auth, Harness, empty_telemetry, env_refs, finish_tool, permission_args, stream_records, text_event, tool_event, withheld_from
from ..agent_configuration import (configuration, ensure_reporter_context, launch_args, launch_binary,
                                   launch_context, launch_env)
from ..plugins import register
from .own_address import _codex_args, _codex_provider, _codex_setting, _own_settings, _saved_key, _strings, _toml, call_of, callers_drop, key_stays
from ..util import (copy_sign_in, decode, env_name_matches, note_original, original_folder, originals_last_name,
                    own_codex_home, read_json)

_TOOL_ITEMS = ("command_execution", "file_change", "mcp_tool_call", "web_search", "todo_list")


def codex_account(ctx):
    """Lead a worker with the person's own settings to the account that the trial names."""
    auth = ctx.get("auth")
    named = isinstance(auth, CodexChatGPT) and auth.conf.get("codex_home")
    return {"CODEX_HOME": named} if named else {}


@register("harness", "codex")
class Codex(Harness):
    binary = "codex"
    version_argv = ["codex", "--version"]
    can_resume = True
    can_report = True
    clean_supported = True        # per-run CODEX_HOME (no user AGENTS.md / config / MCP)
    default_auth = "codex-chatgpt"
    takes = ("model", "effort", "permission_args")
    telemetry = "per-turn output tokens (turn.completed), command/file/mcp items; arrival timestamps"

    def _isolated(self, ctx):
        return bool(configuration(ctx)) or ctx["cell"]["config"] == "clean"

    def clean_env(self, ctx):
        if configuration(ctx):
            return launch_env(ctx, self)
        if self._isolated(ctx):
            return {"CODEX_HOME": ctx["config_dir"]}
        return codex_account(ctx)

    def _common(self, ctx):
        key_stays(ctx, self)
        cell, args = ctx["cell"], []
        if cell.get("model"):
            args += ["--model", cell["model"]]
        if cell.get("effort"):
            args += ["-c", f"model_reasoning_effort={cell['effort']}"]
        if isinstance(ctx.get("auth"), OpenAIApi):
            args += ctx["auth"].base_args(ctx)
        elif ctx.get("auth") and (base := call_of(ctx, self).codex_address()):
            args += ["-c", f'openai_base_url="{base}"']
        return args + auth_args(ctx) + launch_args(ctx, self)

    def execute(self, ctx):
        argv = [launch_binary(ctx, self), "exec", "--json", "--skip-git-repo-check",
                "--cd", str(ctx["workspace"])] + self._common(ctx)
        if ctx.get("run_token"):  # Codex can keep variables with TOKEN in their name from the commands it runs
            argv += ["-c", f'shell_environment_policy.set.AJX_RUN_TOKEN="{ctx["run_token"]}"']
        argv += permission_args(ctx, "--dangerously-bypass-approvals-and-sandbox")
        argv += list(ctx["cell"].get("args") or []) + ["-"]
        with _provider_in_folder(ctx) as key:
            proc = self.run(launch_context(ctx), argv, "execute", stdin_data=ctx["prompt_text"], extra_env={**self.clean_env(ctx), **key})
        proc["session_id"] = self._thread(ctx["run_dir"] / "execute.raw.jsonl")
        proc["kept_from_agent"] = list(withheld_from(ctx, ctx.get("env") or {}))
        return proc

    @staticmethod
    def _thread(raw):
        for _, ev, _ in stream_records(raw):
            if ev and ev.get("type") == "thread.started":
                return ev.get("thread_id")
        return None

    def narrate(self, ctx, prompt):
        sid = self.stage_state(ctx, "execute").get("session_id")
        if not sid:
            return None
        if why := key_without_provider(ctx["cell"], ctx.get("auth"), ctx["env"], callers_drop(ctx)):
            raise RuntimeError(why)   # an attempt from before ajx refused the trial
        # --sandbox belongs to exec, not to its resume subcommand (codex-rs/exec/src/cli.rs).
        # So do --profile, --oss and --local-provider, which an auth profile's args can hold.
        # They stand first: --image takes every word up to the next option.
        argv = [launch_binary(ctx, self), "exec", *self._common(ctx), "--sandbox", "read-only", "resume", sid,
                "--json", "--skip-git-repo-check", "-"]
        with _provider_in_folder(ctx) as key:
            proc = self.run(launch_context(ctx), argv, "narrate", stdin_data=prompt, extra_env={**self.clean_env(ctx), **key})
        proc.update(session_id=sid, tools_disabled="read-only sandbox (commands may still run read-only)")
        return proc

    def report(self, ctx, prompt, schema=None):
        ensure_reporter_context(ctx)
        stage = ctx["stage_name"]
        response = ctx["run_dir"] / f"{stage}.response.txt"
        response.unlink(missing_ok=True)
        argv = ["codex", "exec", "--json", "--skip-git-repo-check", "--ephemeral",
                "--ignore-user-config", "--ignore-rules", "--sandbox", "read-only",
                "-c", 'approval_policy="never"', "--cd", str(ctx["workspace"]),
                "--output-last-message", str(response)] + self._common(ctx)
        if schema:
            schema_path = ctx["run_dir"] / f"{stage}.schema.json"
            schema_path.write_text(json.dumps(schema), encoding="utf-8")
            argv += ["--output-schema", str(schema_path)]
        proc = self.run(ctx, argv + ["-"], stage, stdin_data=prompt, extra_env=self.clean_env(ctx))
        proc["kept_from_agent"] = list(withheld_from(ctx, ctx.get("env") or {}))
        proc["tools_policy"] = "read-only sandbox; read-only commands may still run"
        result = self.report_result(ctx, proc)
        if response.exists():
            result["text"] = decode(response.read_bytes())
        return result

    def normalize(self, ctx, stage, exclude_message_ids=()):
        out = empty_telemetry(model_ids=[ctx["cell"].get("model") or "codex default (unrecorded)"],
                              timestamp_source="ajx line-arrival timestamps",
                              limitations=["codex adapter not verified live by ajx tests"])
        items, events, usage, texts, turns_completed = {}, [], [], [], 0
        for at, ev, _ in stream_records(ctx["run_dir"] / f"{stage}.raw.jsonl"):
            if not ev:
                continue
            t = ev.get("type")
            if t == "thread.started":
                out["session_id"] = ev.get("thread_id")
            elif t in ("item.started", "item.completed"):
                item = ev.get("item") or {}
                iid, itype = item.get("id"), item.get("type") or item.get("item_type")
                if itype in _TOOL_ITEMS:
                    if iid not in items:
                        raw = {k: item.get(k) for k in ("command", "changes", "server", "tool", "query")
                               if item.get(k) is not None}
                        items[iid] = tool_event(iid, itype, raw, at)
                        events.append(items[iid])
                    if t == "item.completed":
                        failed = item.get("status") == "failed" or (item.get("exit_code") not in (None, 0))
                        finish_tool(items[iid], at, failed, item.get("aggregated_output") or item.get("result"))
                elif itype == "agent_message" and t == "item.completed":
                    events.append(text_event(item.get("text") or "", at))
                    texts.append(item.get("text") or "")
            elif t == "turn.completed":
                turns_completed += 1
                u = ev.get("usage") or {}
                usage.append({"id": f"turn-{turns_completed}", "at": at,
                              "output_tokens": int(u.get("output_tokens") or 0)})
                out["harness_reported"].setdefault("turn_usage", []).append(u)
            elif t in ("turn.failed", "error"):
                out["stop_reason"] = "error"
                out["limitations"].append(f"{stage}: {t}: {str(ev.get('error') or ev.get('message'))[:200]}")
        out["events"], out["usage"] = events, usage
        out["final_text"] = texts[-1] if texts and stage == "execute" else "\n\n".join(texts)
        out["stop_reason"] = out["stop_reason"] or ("completed" if turns_completed else None)
        if usage:
            out["usage_status"] = "partial"
            out["limitations"].append("codex usage is per turn with no independent session total; partial")
        out["tool_status"] = "partial" if events else "unavailable"
        return out


@register("auth", "codex-chatgpt")
class CodexChatGPT(Auth):
    harnesses = ("codex",)
    description = "ChatGPT sign-in (auth.json in codex_home, else in $CODEX_HOME or ~/.codex); copied into an isolated CODEX_HOME for clean runs"
    model_env = ("CODEX_HOME",)

    def sign_in_source(self):
        """The person's own file, which prepare() copies. spec.auth_for put the folder that the trial names into
        codex_home, as a whole path."""
        return Path(self.conf.get("codex_home") or own_codex_home()) / "auth.json"

    def saved_sign_in_env(self):
        """Points a command at the person's own sign-in, the one that prepare copies: before that the
        agent's folder holds none."""
        return {"CODEX_HOME": str(self.sign_in_source().parent)}

    def _elsewhere(self, cell):
        """The options and the settings that this cell's Codex reads choose a model provider or an address of their own, so its
        calls are not the account's."""
        args, conf, home = [*self.extra_args(), *_strings(cell.get("args")), *_strings(cell.get("permission_args"))], {}, ""
        if cell.get("config") == "user" and not cell.get("agent_configuration") and "--ignore-user-config" not in args:
            home = str(self.sign_in_source().parent)
            conf = _toml(_own_settings(os.path.join(home, "config.toml"))[0]) or {}
        conf = _codex_args(conf, args, home)
        return bool(_codex_setting(conf)[0]) or _codex_provider(conf) != "openai" or any(map(_LOCAL_PROVIDER.match, args))

    def _signed_in(self):
        """A sign-in is saved there. One that ajx cannot read counts."""
        text, unread = _own_settings(self.sign_in_source())
        try:
            found = json.loads(text) if text else {}
        except (ValueError, RecursionError):
            found = {}
        return unread or isinstance(found, dict) and any(value for name, value in found.items() if name not in ("auth_mode", "last_refresh"))

    def withhold(self, spec, cell, state):
        """The caller's own key and token when there is a ChatGPT account that has to pay: Codex would take them before it.
        Who names no account and had none saved when the attempt began (an API key is none) goes on with the key."""
        # A CODEX_HOME in some env can be there for its settings alone. ajx does not know a folder that only the attempt has.
        home = str(((spec.get("auth") or {}).get(self.profile) or {}).get("codex_home") or "")
        named, copied = home and "{" not in _ENV_REF.sub("", home), state.get("sign_in_copied")
        if not self.sign_in_source():   # a plugin's own
            return ()
        key = _saved_key(self.sign_in_source().parent)[0]
        if not named and (key or not copied and (copied is False or not self._signed_in())):
            return ()
        if self._elsewhere(cell):   # a ChatGPT token is not for that address, a saved key can be
            return ("CODEX_ACCESS_TOKEN",) if key else ()
        return "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"

    def no_account(self, call):
        """Why the call of a named account may not start: nobody signed in there, and until now a key of the caller's paid in
        its place."""
        name = withheld_key(call.env, self.unset())
        if (not name or name not in call.withheld or self._signed_in() or call.state.get("sign_in_copied")
                or type(self).prepare is not CodexChatGPT.prepare):   # a plugin's own sign-in
            return ""
        home = str(self.sign_in_source().parent)
        return (f"the trial names the Codex account in {home}, but no sign-in is saved there, and {name} in your shell is not that account. "
                f"Sign in with `mkdir -p {shlex.quote(home)} && {login_at(home)}`, or {pay_with(name)}")

    def payer_changes(self, spec, call):
        """An older ajx handed a key of the caller's, which this call does not get, to calls like it in the trial's output folder.
        What this ajx made says kept_from_agent."""
        name, reporter = withheld_key(call.env, self.unset()), call.reporter
        if not name or name not in call.withheld:
            return ""
        runs = os.path.join((spec.get("trial") or {}).get("output_dir") or os.devnull, "runs")
        for run in sorted(os.listdir(runs)) if os.path.isdir(runs) else ():
            if not reporter and not re.fullmatch(re.escape(f"{call.cell['id']}-r") + "[0-9]+", run):
                continue
            text = _own_settings(os.path.join(runs, run, "state.json"))[0]
            if not text or '"kept_from_agent"' in text:
                continue
            with contextlib.suppress(OSError, ValueError, RecursionError, LookupError, TypeError, AttributeError):   # a damaged one says nothing
                state = json.loads(text)
                paid = (state["extract"]["harness"] == "codex" if reporter else
                        state["stages"]["execute"]["status"] in ("done", "error", "interrupted", "running"))
                if paid and name in read_json(os.path.join(runs, run, "environment.json"), {}).get("caller_env_names", ()):
                    return (f"{PAYER_CHANGES}{self.sign_in_source().parent} pays. Earlier calls of this trial ({run}) got {name} from your "
                            f"shell. To go on with the key, start a new output folder and {pay_with(name)}")
        return ""

    def prepare(self, ctx):
        if isinstance(ctx.get("state"), dict):   # on record, for payer_changes
            ctx["state"]["kept_from_agent"] = list(withheld_from(ctx, ctx.get("env") or {}))
        src = self.sign_in_source()
        if src.exists() and ctx.get("config_dir"):
            note_original(src)
            Path(ctx["config_dir"]).mkdir(parents=True, exist_ok=True)
            if original_folder(os.stat(ctx["config_dir"])):
                return  # the person's own folder: there is nothing to copy, and nothing to clean
            target = Path(ctx["config_dir"]) / "auth.json"
            copy_sign_in(src, target)
            if getattr(ctx.get("runner"), "backend", None) == "container" and os.geteuid() == 0:
                owner = Path(ctx["config_dir"]).stat()
                os.chown(target, owner.st_uid, owner.st_gid)

    def cleanup(self, ctx):
        """Whatever the agent put in place of ajx's folder or file: never the person's own sign-in."""
        note_original(self.sign_in_source())
        copied = Path(ctx.get("config_dir") or "") / "auth.json"
        if ctx.get("config_dir") and copied.exists() and not original_folder(copied.parent.stat()) \
                and not originals_last_name(copied.lstat()):
            copied.unlink()

    def problems(self):
        src = self.sign_in_source()
        return self.missing({**os.environ, **self.env()}) + ([] if src.exists() else [f"no codex login found at {src} (run `codex login`)"])


PAYER_CHANGES = "from here on the ChatGPT account in "   # begins what payer_changes says
_LOCAL_PROVIDER = re.compile(r"--(oss|local-provider)(=|\Z)")


def login_at(home):
    """The command that signs in to the account in this folder."""
    return "codex login" if home == own_codex_home() else f"CODEX_HOME={shlex.quote(home)} codex login"


def withheld_key(env, unset):
    """The caller's key or token that this agent does not get, "" when there is none, or the trial gives one of its own or takes it away."""
    names = ("CODEX_API_KEY", "CODEX_ACCESS_TOKEN")
    return "" if any(map(env.get, names)) else next((name for name in names if os.environ.get(name) and not env_name_matches(name, unset)), "")


def pay_with(name):
    if name == "CODEX_ACCESS_TOKEN":
        return 'use the token: auth = "token", and [auth.token] with type = "env" and env = { CODEX_ACCESS_TOKEN = "${CODEX_ACCESS_TOKEN}" }'
    return 'use the key: auth = "key", and [auth.key] with type = "openai-api" and env = { OPENAI_API_KEY = "${CODEX_API_KEY}" }'


_OPENAI_ITSELF = re.compile(r"(?i:https://api\.openai\.com)(:443)?(/.*)?")
# An option of Codex that says where its calls go. A resumed session keeps the provider's name at most (from 0.129.0),
# never its address.
_CHOOSES_PROVIDER = re.compile(r"(--(profile|oss|local-provider)(=|\Z)|-p|(-c=?|--config=)?\s*(profile|openai_base_url|model_provider|"
                               r"(profiles|model_providers)\s*(\.[^=]*)?)\s*=)")


def _lost_provider(args, own_folder, auth):
    """Why a key may not go to the call that resumes the session: only the worker gets these options, and one says where
    Codex sends its calls."""
    if not any(_CHOOSES_PROVIDER.match(arg) or own_folder and arg == "--ignore-user-config" for arg in args):
        return ""
    return ("the cell's own options choose where Codex sends its calls, and the call in which the agent tells how the work went does "
            f"not get them: the key of auth {auth.profile} could go to another address. Move them to args = [...] in "
            f'[auth.{auth.profile}] (type = "{auth.plugin_name}")')


def key_without_provider(cell, auth, env, drop):
    """_lost_provider for the other auth types: Codex takes a CODEX_API_KEY of the trial or the caller before any other sign-in."""
    key = env.get("CODEX_API_KEY", "" if env_name_matches("CODEX_API_KEY", drop) else os.environ.get("CODEX_API_KEY", ""))
    if auth is None or isinstance(auth, OpenAIApi) or not str(key).strip():   # _route says it for openai-api
        return ""
    return _lost_provider([*(cell.get("args") or ()), *(cell.get("permission_args") or ())],
                          cell.get("config") == "user" and not cell.get("agent_configuration"), auth)


_PLAIN_ADDRESS = re.compile(r"(?i:https?)://[!#-;=A-Z\[\]_a-z~]+")  # no user, query or quote


@contextlib.contextmanager
def _provider_in_folder(ctx):
    """While Codex runs, its own folder says where the key goes (OpenAIApi.folder_address), and under which name it finds that
    key: one of ajx's own, which no shell profile on the way sets. Gives that variable."""
    auth, folder = ctx.get("auth"), Path(ctx.get("config_dir") or "")
    base = auth.folder_address(ctx) if isinstance(auth, OpenAIApi) else ""
    if not base:
        yield {}
        return
    file = folder / "config.toml"
    line = ('model_provider = "ajx"\n'
            f'model_providers.ajx = {{ name = "OpenAI", base_url = "{base}", env_key = "AJX_OPENAI_API_KEY", wire_api = "responses" }}\n')

    def put(first):
        if folder.is_symlink():
            raise RuntimeError("a link stands in place of the agent's Codex folder")
        old = ""
        with contextlib.suppress(PermissionError):   # a container's own user wrote it
            if file.is_file() and not file.is_symlink():
                old = file.read_text(encoding="utf-8", errors="surrogateescape")
        text = first + old.removeprefix(line)
        if text:
            made, new = tempfile.mkstemp(prefix="ajx-", dir=folder)
            with open(made, "w", encoding="utf-8", errors="surrogateescape") as out:
                out.write(text)
            os.replace(new, file)
        elif old:
            file.unlink()
    put(line)
    try:
        yield {"AJX_OPENAI_API_KEY": auth.for_agent(ctx["env"], tuple(ctx.get("unset_env") or ())).get("CODEX_API_KEY", "")}
    finally:
        with contextlib.suppress(OSError, RuntimeError):   # the address is no secret
            put("")


@register("auth", "openai-api")
class OpenAIApi(Auth):
    """Codex reads OPENAI_API_KEY itself only before 0.35.0, and CODEX_API_KEY from 0.44.0; its address comes from
    OPENAI_BASE_URL only before 0.119.0, and from openai_base_url since. So ajx hands both over in both ways, and
    never the key without its address: a gateway's key is not for OpenAI."""
    harnesses = ("codex",)
    description = "OpenAI API key (OPENAI_API_KEY, which Codex gets as CODEX_API_KEY too); optional OPENAI_BASE_URL"
    required_env = ("OPENAI_API_KEY",)
    model_env = ("OPENAI_*", "CODEX_API_KEY")
    # What spec.auth_for knows of the trial.
    trial = ()       # the cell's env, then [env]
    codex = False    # the built-in agent, not a command of the trial's own
    own_folder = False   # the cell runs in the person's own Codex folder
    keeps_back = str     # the program in runner.prefix that may not pass the key on, though the address on the command line gets there
    cell_args = ()   # the options that only the worker gets, not the call that resumes its session
    unsure = str     # says why, when an address is named where ajx cannot follow it. Asked late: env() of a plugin can sign in

    def _value(self, name, env, drop):
        """(a variable as the agent gets it, whether the trial names it). What the trial sets counts, also beside an
        unset of the name, which takes away the caller's own only. env: the agent's environment as far as it is known."""
        for values in (env, self.env(), *self.trial):
            if name in values:
                return str(values[name]).strip(), True
        return "" if env_name_matches(name, drop) else os.environ.get(name, "").strip(), False

    def _route(self, env, drop):
        """(key, its address, why Codex gets neither)"""
        key, _ = self._value("OPENAI_API_KEY", env, drop)
        base, named = self._value("OPENAI_BASE_URL", env, drop)
        why = ""
        if named and not base:
            why = ("OPENAI_BASE_URL is named but empty, so ajx does not know where the key may go: write the address, "
                   "or https://api.openai.com/v1 for OpenAI itself")
        elif unsure := self.unsure():
            why = unsure
        elif self.codex and (lost := _lost_provider(self.cell_args, self.own_folder, self)):
            why = lost
        elif base and not _PLAIN_ADDRESS.fullmatch(base):
            why = ("OPENAI_BASE_URL is not a plain http address: write http:// or https://, a host and a path. It stands on Codex's "
                   "command line, so it may hold no user, password or query. For a gateway that asks for one use the auth type "
                   "codex-provider, with the secret in a variable that its env_key or env_http_headers names")
        elif base and self.codex and not _OPENAI_ITSELF.fullmatch(base) and (self.own_folder or self.keeps_back()):
            why = "OPENAI_BASE_URL is not OpenAI's own address, and " + (
                "with config = \"user\" a Codex before 0.44.0 would send the sign-in saved in your Codex folder there: write "
                "config = \"clean\" in the cell" if self.own_folder else
                f"{self.keeps_back()} in runner.prefix may not pass the key on, so Codex could send a sign-in of that side there: set key "
                "and address up on that side and use the auth type inherit")
            why += "" if named else f', or write unset = ["OPENAI_BASE_URL"] in [auth.{self.profile}]'
        elif self.codex and self._own(env) is None and (found := [name for name in drop if env_name_matches("CODEX_API_KEY", (name,))]):
            why = (f"`unset` takes CODEX_API_KEY away, the name by which Codex reads the key: take {found[0]} out of `unset`. The key of "
                   "this profile stands in place of the caller's CODEX_API_KEY anyway")
        return key, base, why

    def _own(self, env):
        """A CODEX_API_KEY that the profile itself names, else None."""
        own = self.env()
        return str({**own, **env}["CODEX_API_KEY"]).strip() if "CODEX_API_KEY" in own else None

    def missing_key(self, env, drop):
        """Why Codex may not start without a key: it would take another sign-in to the address of this one. "" for none."""
        own = self._own(env)
        if not self.codex or own or own is None and self._value("OPENAI_API_KEY", env, drop)[0]:
            return ""
        name = "OPENAI_API_KEY" if own is None else "CODEX_API_KEY"
        empty = [ref for ref in env_refs((self.conf.get("env") or {}).get(name)) if not os.environ.get(ref, "").strip()]
        cure = f"set {', '.join(empty) or name}"
        if own is not None and not empty:
            cure = "take the empty CODEX_API_KEY out of its env"
        elif not empty and os.environ.get(name, "").strip():
            cure = f'the trial leaves {name} empty or takes it away. Write {name} = "${{{name}}}" in the env of [auth.{self.profile}]'
        return f"auth {self.profile} has no key, and Codex could use another sign-in: {cure}"

    def refusal(self):
        """What the trial has to change before any call of this profile; "" for nothing. A missing key is no part of it."""
        return self._route({}, self.unset())[2] if self.codex else ""

    def for_agent(self, env, drop):
        """Give Codex the key and the address under the names that it reads."""
        key, base, why = self._route(env, drop)
        own = self._own(env)
        if own is not None:   # also as OPENAI_API_KEY: a Codex before 0.35.0 reads only that, and the caller's own is not for this address
            key = own if self.codex else ""
        if why or not key or base and not self.codex:  # ajx cannot tell a command of the trial's own the address
            return {}
        return {"OPENAI_API_KEY": key, "CODEX_API_KEY": key, **({"OPENAI_BASE_URL": base} if base else {})}

    def base_args(self, ctx):
        env, drop = ctx["env"], tuple(ctx.get("unset_env") or ())
        _, base, why = self._route(env, drop)
        why = why or self.missing_key(env, drop)
        if why:
            raise RuntimeError(why)
        return ["-c", f'openai_base_url="{base}"'] if base and not self.folder_address(ctx) else []

    def folder_address(self, ctx):
        """The address when it goes into the worker's own Codex folder, not onto its command line: behind a prefix, in a docker
        runner or with a runner plugin the command line always gets there, but CODEX_HOME and the key may not. Then Codex would
        send the sign-in of that side to this address. OpenAI's own is written there too: a login shell on the way can bring
        another address or key."""
        from ..environments import EnvironmentRunner
        from .generic import LocalRunner
        base = self._route(ctx["env"], tuple(ctx.get("unset_env") or ()))[1]
        if not self.codex or self.own_folder or type(ctx.get("runner")) in (LocalRunner, EnvironmentRunner, type(None)):
            return ""
        if "--ignore-user-config" in [*(ctx["cell"].get("args") or []), *permission_args(ctx, "")]:
            if base and not _OPENAI_ITSELF.fullmatch(base):
                raise RuntimeError("the cell gives Codex --ignore-user-config, and behind this runner ajx tells it OPENAI_BASE_URL in "
                                   "that file: take it out")
            return ""
        return base or "https://api.openai.com/v1"

    def folder_names(self, ctx):
        """The variable that Codex needs beside its folder then, for doctor's word about a prefix that drops some."""
        try:
            return ["AJX_OPENAI_API_KEY"] if self.folder_address(ctx) else []
        except RuntimeError:   # the launch says it
            return []

    def unrecorded(self):
        """The caller's own address stays out of the records."""
        return [os.environ.get("OPENAI_BASE_URL", "").strip()]


@register("auth", "codex-provider")
class CodexProvider(Auth):
    """Azure OpenAI, Ollama, OpenRouter, or any [model_providers.X] Codex supports.

    [auth.azure]
    type = "codex-provider"
    provider = "azure"                       # passed as -c model_provider=azure
    config = ['model_providers.azure.base_url="https://..."', 'model_providers.azure.env_key="AZURE_OPENAI_API_KEY"']
    env = { AZURE_OPENAI_API_KEY = "${AZURE_OPENAI_API_KEY}" }
    """
    harnesses = ("codex",)
    description = "custom/Azure/OSS model provider via `-c model_provider=...` overrides"

    def extra_args(self):
        args = ["-c", f"model_provider={self.conf['provider']}"] if self.conf.get("provider") else []
        for c in self.conf.get("config") or []:
            args += ["-c", c]
        return args + super().extra_args()
