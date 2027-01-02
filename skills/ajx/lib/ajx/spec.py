"""Trial file (trial.toml) loading, validation and plugin resolution."""

import contextlib
import functools
import json
import math
import os
import random
import re
import shlex
import stat
import tomllib
import urllib.parse
import warnings
from pathlib import Path

from . import asks, closed_folder, erroroutput, given, kept, known_values, plugins, printed, root_inside, shellchecks
from .base import env_refs, withheld
from .payers import LOGIN_ALONE, PAYER_CHANGES, TOKEN_FIRST, named_but_missing, signs_in
from .util import codex_home, env_name_matches, ignore_marked, read_json, sha256_bytes, sha256_file, taken_by_git

CONFIGS = ("clean", "user")
SHELL_STARTUP = ("inherit", "skip")
# shell_startup = "skip": the agent's `zsh -c` tool shell reads $ZDOTDIR/.zshenv, so an empty ZDOTDIR
# keeps ~/.zshenv (for example an exported AWS_PROFILE) out of it; bash and sh read BASH_ENV / ENV.
SHELL_STARTUP_SKIP_ENV = {}
SHELL_STARTUP_DROP = ("BASH_ENV", "ENV")
_ID = re.compile(r"^[a-z0-9][a-z0-9._-]{0,47}$")
_NOT_ID = re.compile(r"[^a-z0-9._-]+")


class SpecError(ValueError):
    pass


class RunHarnessError(Exception):
    """A saved run's harness could not be resolved; views choose their own error detail."""

    def __init__(self, name, cause):
        self.name, self.cause = name, cause
        super().__init__(cause)


def _need(cond, msg):
    if not cond:
        raise SpecError(msg)


# The kind of each value that reaches a worker, a check or a report: the rules and the words of the Go CLI (internal/spec/schema.go).

def _need_strings(table, field, *keys):
    for key in keys:
        value = table.get(key)
        _need(value is None or isinstance(value, str) and "\0" not in value, f"{field}.{key} must be a string without NUL characters")


def _need_string_lists(table, field, *keys):
    for key in keys:
        value = table.get(key, [])
        _need(isinstance(value, list), f"{field}.{key} must be a list of strings")
        _need(all(isinstance(item, str) and "\0" not in item for item in value),
              f"{field}.{key} must be a list of strings without NUL characters")


def _need_env(table, field, *keys):
    for key in keys:
        env = table.get(key, {})
        _need(isinstance(env, dict), f"{field}.{key} must be a table of scalar environment values")
        for name, value in sorted(env.items()):
            good = "\0" not in value if isinstance(value, str) else isinstance(value, int) or isinstance(value, float) and math.isfinite(value)
            _need(good and name and "=" not in name and "\0" not in name,
                  f"{field}.{key}.{name} must be a scalar environment value with a valid name")


def _plugin_harness(name):
    """A plugin of the trial: it reads its own values."""
    return isinstance(name, str) and name in plugins.names("harness") and not plugins.is_builtin("harness", name)


def _need_expectations(check, field, starts):
    """What a check expects. The pattern is only asked before a start: it would stop the check after a paid worker, but
    a cleanup, a report and the console's page do not use it, and the Go CLI takes patterns that Python does not."""
    for key in {"shell": ("expect_stdout",), "file_exists": ("contains",), "http": ("expect_body",)}.get(check["type"], ()):
        _need_strings(check, field, key)
        if starts:
            try:
                with warnings.catch_warnings():
                    warnings.simplefilter("ignore")
                    re.compile(check.get(key) or "")
            except (re.error, ValueError, OverflowError, RecursionError) as exc:
                raise SpecError(f"{field}.{key} is not a valid regular expression: {exc}") from None
    for key in ("expect_exit", "expect_status"):
        try:
            int(check.get(key, 0))
        except (TypeError, ValueError, OverflowError):
            raise SpecError(f"{field}.{key} must be an integer") from None


def _read(path, what):
    """A file's bytes, read as the Go CLI reads it, with the same words when it cannot."""
    try:
        return path.read_bytes()
    except OSError as exc:
        step = "read" if isinstance(exc, IsADirectoryError) else "open"
        raise SpecError(f"cannot read {what} {path}: {step} {path}: {(exc.strerror or str(exc)).lower()}") from None


def _text(data, path, what):
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError:
        raise SpecError(f"{what} {path} is not valid UTF-8") from None


def _same_file(a, b):
    """Whether two paths name one file or folder: by name, or by identity when both exist (a link, a
    hard link, a disk that ignores case)."""
    if str(a) == str(b):
        return True
    try:
        return os.path.samefile(a, b)
    except OSError:
        return False


def product_folder_problem(product):
    """Why the default report folder, ajx-reports/<product>/<id>/, cannot be made from this product, or "".
    The words follow the name of the setting."""
    if "\0" not in product and os.path.normpath(product.lstrip("/")).split("/")[0] != "..":
        return ""
    return f"{product!r} cannot name the report folder (ajx-reports/<product>/<id>): it leads out of ajx-reports or holds a NUL"


def default_output_dir(base, product, trial_id):
    """ajx-reports/<product>/<id> beside the trial file. A product that starts with "/" is a name
    here, not a path from the root."""
    inside = str(Path("/") / product / trial_id).lstrip("/")
    return Path(os.path.normpath(base / "ajx-reports" / inside))


def output_name(path, written):
    """The name under which a run of the trial file at path is found by the output path as written, also when a link
    in it leads elsewhere now. With the trial file in it: another trial may write by the same link."""
    return "/" + os.path.normpath(written).lstrip("/") + "\0" + str(path)


def output_dir_problem(trial_file, prompt_path, output_dir):
    """Why a run must not write into output_dir, or "". A run saves the plan, the reports and a copy of
    the prompt (task-prompt.md) there, so the folder must be neither the trial's own nor one where
    that copy would be the prompt itself. The words follow the name of the setting."""
    if _same_file(output_dir, Path(trial_file).resolve().parent):
        return (f"must not be the trial's own folder ({output_dir}): a run would write its reports over "
                "the trial's files; name another folder")
    saved = Path(output_dir) / "task-prompt.md"
    if _same_file(saved, prompt_path):
        return (f"must not hold the task prompt as {saved}: a run saves its copy of the prompt under that "
                "name; name another folder or move task.prompt_file")
    return ""


_NAMES_ATTEMPTS = re.compile(r"(ajx run (?:<trial>|trial\.toml)) --runs ")


def dead_output(spec):
    """dead_link for the output folder of a trial."""
    return dead_link((spec.get("_output_name") or "").partition("\0")[0])


def dead_link(out):
    """Says that out, or a folder above it, is a link to a folder that is not there; "" when it is not. ajx makes no such folder:
    its disk can be away, and the reports with it."""
    if not out:
        return ""
    out = Path(os.path.abspath(out))
    for at in (out, *out.parents):
        if os.path.islink(at):
            try:
                os.stat(at)
            except FileNotFoundError:
                to = os.path.realpath(at)
                return (f"the output folder {out} cannot be used: {at} is a link to {to}, and that folder is not there. Nothing was started. Put it back, or make an empty one with "
                        f"`mkdir -p {shlex.quote(to)}`, or name another output_dir")
            except OSError:
                pass
            return ""
        if os.path.lexists(at):
            return ""
    return ""


def name_output(spec, text):
    """Adds --output to the commands in a text of ajx's own when the attempts are not in the folder that the trial
    file names (`ajx ci --output`): without it `ajx run` looks for them in the trial's own folder."""
    out, own = spec["trial"]["output_dir"], spec.get("_own_output_dir")
    if not own or out == own:
        return text
    return _NAMES_ATTEMPTS.sub(lambda m: f"{m[1]} --output {shlex.quote(str(out))} --runs ", text)


def name_output_of(out, text):
    """name_output for the attempts in the output folder out, by what is recorded there. --output is left out only when
    the trial file is known to name that folder: named without need it is right too, and without it `ajx run` would
    start a new attempt."""
    if not _NAMES_ATTEMPTS.search(text):
        return text
    try:
        own = load((read_json(Path(out) / "matrix-plan.json", {}) or {})["trial_file"], cleanup_only=True)["_own_output_dir"]
    except Exception:  # noqa: BLE001 - a saved folder is read without its trial
        own = "?"
    return name_output({"trial": {"output_dir": os.path.realpath(out)}, "_own_output_dir": own}, text)


# A file with the text a trial file would have: the console checks a new attempt with it before it edits the
# trial. It holds only for the trial beside whose .ajx-console folder it lies.
CANDIDATE_ENV = "AJX_TRIAL_CANDIDATE"


def _candidate(path):
    named = Path(os.environ.get(CANDIDATE_ENV) or "/")
    return named if named.parent == path.parent / ".ajx-console" and named.name.endswith("-" + path.name) else path


def parse_toml(text):
    """The text of a trial file as TOML; a byte order mark in front of it is not TOML."""
    return tomllib.loads(text.removeprefix("\ufeff"))


def _way_back(path):
    from . import kept_reports   # it imports this module
    return kept_reports.way_back(path)


def load(path, *, cleanup_only=False, readiness=True, starts=True, output=None):
    """Parse and validate a trial file. `readiness=False` skips only the checks that resolve the
    caller's credentials (`ajx console` validates edits without the trial's secrets exported).
    `starts=False`: for a command that starts no worker (`ajx report`), so a cell a run would refuse
    (cell_problem) does not keep finished results from being read.
    `output` takes the place of trial.output_dir, as in the native CLI's `ajx ci --output`.
    A file that is no TOML, and a value of the wrong kind that the checks trip over, are the
    user's to fix, not a crash: both are a SpecError. A plugin that fails to load is not."""
    path = Path(path).resolve()
    try:
        found = path.exists()
    except OSError:   # a folder on the way may not be searched
        found = False
    _need(found, f"trial file not found: {path}{'' if found else _way_back(path)}")
    text = _text(_read(_candidate(path), "trial file"), path, "trial file").removeprefix("\ufeff")   # a byte order mark is not TOML
    try:
        raw = tomllib.loads(text)
    except (tomllib.TOMLDecodeError, RecursionError) as exc:
        raise SpecError(_key_of_line(text, str(exc)) + str(exc)) from None
    plugins.load(path.parent)
    try:
        spec = _load(path, raw, cleanup_only, readiness, starts, output)
        older = _older_raw(text)
        if older not in (None, raw):
            try:
                spec["_older"] = _load(path, older, cleanup_only, readiness, starts, output)
            except (SpecError, AttributeError, TypeError, ValueError, OverflowError):
                pass   # the older CLI refused the file, so it recorded nothing
        return spec
    except SpecError:
        raise
    except (AttributeError, TypeError, ValueError, OverflowError) as exc:
        raise SpecError(str(exc)) from exc


def _key_of_line(text, message):
    """"NAME: " for the key that the line of a syntax error sets, or "": also where the lines above it are not whole, as the
    line is then a part of a value."""
    at = re.search(r"\(at line ([0-9]+), ", message)
    lines = text.split("\n")
    key = at and re.match(r"[ \t]*([A-Za-z0-9_][A-Za-z0-9_.-]*)[ \t]*=[ \t]*[^= \t\r]", lines[int(at[1]) - 1])
    if not key:
        return ""
    try:
        tomllib.loads("\n".join(lines[:int(at[1]) - 1]) + "\n")
    except (tomllib.TOMLDecodeError, RecursionError):
        return ""
    return f"{key[1]}: "


def _older_raw(text):
    """The trial file as an older Go CLI read it, or None when that is no different. It kept the carriage returns of a
    file with Windows line ends inside multi-line strings and recorded them: in matrix-plan.json, and in digests. That
    reading is only compared with such records; nothing runs from it. internal/spec/older.go is the same."""
    if "\r\n" not in text:
        return None
    lower = text.lower()
    free = (c for c in map(chr, range(0xE000, 0xF8FF)) if c not in text and f"\\u{ord(c):04x}" not in lower and f"\\u0000{ord(c):04x}" not in lower)
    mark, joined = next(free, None), next(free, None)
    if not joined:
        return None

    def kept(found):
        token = found[0]
        if token[:3] not in ('"""', "'''"):
            return token
        body = token[3:-3]
        body = body[2:] if body.startswith("\r\n") else body.removeprefix("\n")   # the first line end is not in the text
        if token[0] == '"':   # a backslash at a line's end takes the line ends and blanks after it away
            body = re.sub(r"\\(?:[ \t]*\r?\n[ \t\r\n]*|(.))", lambda m: m[0] if m[1] else joined, body, flags=re.S)
        return token[:3] + "\n" + body.replace("\r\n", mark + "\n") + token[-3:]

    try:
        raw = tomllib.loads(_TOML_TOKEN.sub(kept, text))
    except tomllib.TOMLDecodeError:
        return None
    return _map_texts(raw, lambda t: t.replace(mark + "\n", "\r\n").replace(joined, ""))


# a comment, or a string of one of TOML's four kinds
_TOML_TOKEN = re.compile(r"""#[^\n]*|\"{3}(?:\\.|[^\\])*?\"{3,5}|'{3}.*?'{3,5}|"(?:\\.|[^"\\\n])*"|'[^'\n]*'""", re.S)


def _map_texts(value, change):
    if isinstance(value, str):
        return change(value)
    if isinstance(value, dict):
        return {k: _map_texts(v, change) for k, v in value.items()}
    return [_map_texts(v, change) for v in value] if isinstance(value, list) else value


def as_today(spec, saved):
    """A recorded value with each text that an older Go CLI read differently as it is read today."""
    texts = {}

    def pair(old, now):
        if isinstance(old, str) and isinstance(now, str) and old != now:
            texts[old] = now
        elif isinstance(old, dict) and isinstance(now, dict):
            for k in old:
                pair(old[k], now.get(k))
        elif isinstance(old, list) and isinstance(now, list):
            for a, b in zip(old, now):
                pair(a, b)

    if spec.get("_older"):
        pair(spec["_older"], spec)
    return _map_texts(saved, lambda t: texts.get(t, t)) if texts else saved


def today(spec, skills=True):
    """What the trial says now of the task prompt and the named profiles, however it was loaded: a load for a cleanup
    takes them from the saved plan. "prompt_sha256" is None when the file cannot be read; "<table>_problem" says why a
    run cannot use the profiles. A cleanup must not hang on a skill, so it asks without skills: then nothing is said
    of the agent profiles."""
    from . import agent_configuration, environments
    raw, base = spec.get("_today"), Path(spec["path"]).parent
    if raw is None:
        return {"prompt": spec["task"]["prompt_path"], "prompt_sha256": spec["task"]["prompt_sha256"],
                "environments": spec.get("environments") or {}, "agent_configurations": spec.get("agent_configurations") or {}}
    now = {"prompt": None, "prompt_sha256": None}
    try:
        now["prompt"] = str((base / raw["prompt_file"]).resolve())
        if Path(now["prompt"]).is_file():   # a pipe would never end
            now["prompt_sha256"] = sha256_file(now["prompt"])
    except (OSError, ValueError, TypeError, RuntimeError):
        pass
    for key, module in (("environments", environments), *((("agent_configurations", agent_configuration),) if skills else ())):
        if not isinstance(raw[key], dict):
            now[f"{key}_problem"] = f"{key} must contain named profile tables"
            continue
        try:
            now[key] = module.normalize_profiles(raw[key], base)
        except (TypeError, ValueError, OSError) as exc:
            now[f"{key}_problem"] = str(exc)
    return now


def _load(path, raw, cleanup_only, readiness, starts, output=None):
    base = path.parent

    trial = dict(raw.get("trial") or {})
    _need(_ID.match(str(trial.get("id", ""))), "trial.id must be a short lowercase slug")
    _need(trial.get("product"), "trial.product is required")
    defaults = {"product_version_cmd": None, "workspace_root": "/tmp", "repetitions": 1, "parallel": 1,
                "timeout_seconds": 1800, "max_budget_usd": None, "order_seed": 0, "cache": "isolated",
                "narrate_timeout_seconds": 900, "environment": None, "agent_configuration": None,
                "shell_startup": "inherit"}
    for k, v in defaults.items():
        trial.setdefault(k, v)
    default = default_output_dir(base, trial["product"], trial["id"])
    if "output_dir" not in trial:
        problem = product_folder_problem(trial["product"])
        _need(not problem, f"trial.product {problem}; name the folder in trial.output_dir")
        trial["output_dir"] = str(default)
    _need(trial["cache"] in ("isolated", "shared"), "trial.cache must be isolated|shared")
    _need(trial["shell_startup"] in SHELL_STARTUP, "trial.shell_startup must be inherit|skip")
    for key in ("repetitions", "parallel", "timeout_seconds", "narrate_timeout_seconds", "order_seed"):
        try:
            trial[key] = int(trial[key])
        except (TypeError, ValueError, OverflowError):   # OverflowError: inf
            raise SpecError(f"trial.{key} must be an integer") from None
    _need(trial["repetitions"] >= 1, "trial.repetitions must be >= 1")
    _need(trial["parallel"] >= 1, "trial.parallel must be >= 1")
    _need(trial["timeout_seconds"] >= 1 and trial["narrate_timeout_seconds"] >= 1, "timeouts must be >= 1 second")
    budget = trial["max_budget_usd"]
    if budget is not None and starts and not cleanup_only:
        _need(type(budget) in (int, float) and 0 < budget < float("inf"),   # a bool and nan are no amount
              "trial.max_budget_usd must be a finite positive number; remove the line for no cap")
    written = base / trial["output_dir"]
    own = os.path.realpath(written)
    if output:
        written = Path(os.path.abspath(output))
    trial["output_dir"] = os.path.realpath(written)   # resolve() of Python 3.11 breaks on a link that leads to itself
    if os.path.isfile(os.path.join(trial["output_dir"], "input-files.json")):
        printed.keep(base / ".ajx-console")   # a run compares the trial's files: what is printed from now on is noted
    trial["workspace_root"] = str(Path(trial["workspace_root"]).expanduser().resolve())

    saved_plan = (read_json(Path(trial["output_dir"]) / "matrix-plan.json", {}) or {}) if cleanup_only else {}
    _need(isinstance(saved_plan, dict), "saved matrix plan must be an object")
    saved_profiles = saved_plan.get("normalized_profiles")
    if saved_profiles is not None:
        _need(isinstance(saved_profiles, dict) and saved_profiles.get("schema_version") == 1
              and all(isinstance(saved_profiles.get(key), dict)
                      for key in ("environments", "agent_configurations")),
              "saved profile contract is invalid; cleanup requires the original matrix plan")
        here = os.path.realpath(str(saved_plan.get("trial_file") or "")) == str(path)   # also by a link that was left at its old name
        _need(here
              and saved_plan.get("trial_id") == trial["id"]
              and saved_plan.get("product") == trial["product"],
              "saved profile contract belongs to a different trial: its attempts were made with "
              f"{saved_plan.get('trial_file')} (id {saved_plan.get('trial_id')!r}, product {saved_plan.get('product')!r}). "
              + ("Put trial.id and trial.product back as they were, and repeat this command"
                 if here else "Use that folder; when this one was only renamed, move it back"))

    task = dict(raw.get("task") or {})
    _need(task.get("prompt_file"), "task.prompt_file is required")
    prompt_path = (Path(trial["output_dir"]) / "task-prompt.md" if saved_profiles is not None
                   else (base / task["prompt_file"]).resolve())
    if saved_profiles is None:
        problem = output_dir_problem(path, prompt_path, trial["output_dir"])
        _need(not problem, f"trial.output_dir {problem}")
    _need(prompt_path.exists(), f"task prompt not found: {prompt_path}{'' if prompt_path.exists() else _way_back(prompt_path)}")
    prompt_bytes = _read(prompt_path, "task prompt")
    _need(prompt_bytes.strip(), "task prompt is empty")
    if saved_profiles is not None and sha256_bytes(prompt_bytes) != saved_plan.get("task_prompt_sha256"):   # an editor or a formatter changed the copy: the prompt itself will do
        with contextlib.suppress(OSError, TypeError, ValueError):
            own = (base / task["prompt_file"]).read_bytes()
            prompt_bytes = own if sha256_bytes(own) == saved_plan.get("task_prompt_sha256") else prompt_bytes
    if saved_profiles is not None:
        _need(sha256_bytes(prompt_bytes) == saved_plan.get("task_prompt_sha256"),
              f"saved task prompt does not match the original matrix plan. Put the old prompt back in {(base / str(task['prompt_file'])).resolve()}, and repeat this command")
    task.update(prompt_path=str(prompt_path), prompt_sha256=sha256_bytes(prompt_bytes),
                prompt_text=_text(prompt_bytes, prompt_path, "task prompt"))
    task.setdefault("materials", [])
    task.setdefault("human", "unavailable")
    # The account the worker acts in, checked by doctor in the worker's own tool shell.
    ident = task.get("identity_cmd")
    if isinstance(ident, list):
        _need(ident and all(isinstance(a, str) for a in ident), "task.identity_cmd list must hold strings")
        ident = shlex.join(ident)
    _need(ident is None or (isinstance(ident, str) and ident.strip()),
          "task.identity_cmd must be a shell command string or an argv list")
    task["identity_cmd"] = ident
    if task.get("fixture_dir"):
        fixture = (base / task["fixture_dir"]).resolve()
        if not cleanup_only:
            begun = not fixture.exists() and any(Path(trial["output_dir"]).glob("runs/*/state.json"))
            _need(fixture.is_dir(), f"fixture_dir not found: {fixture}" + begun * (
                ". An attempt that began and is not finished has its own copy of it: put the folder back, or make an empty one there, "
                "and the same command finishes that attempt"))
        task["fixture_dir"] = str(fixture)
    else:
        task["fixture_dir"] = None

    def commands(key):
        out = []
        for i, item in enumerate(raw.get(key) or []):
            _need(isinstance(item, dict), f"{key}[{i}] must be a table")
            entry = dict(item)
            entry.setdefault("type", "shell")
            try:
                entry["timeout"] = int(item.get("timeout", 600))
            except (TypeError, ValueError, OverflowError):
                raise SpecError(f"{key}[{i}].timeout must be an integer") from None
            if key != "verify":
                _need(entry["type"] == "shell", f"{key}[{i}].type must be shell (only [[verify]] has other check types)")
            if entry["type"] == "shell":
                _need(item.get("run"), f"{key}[{i}].run is required for type=shell")
                _need(isinstance(item["run"], str) and item["run"].strip() and "\0" not in item["run"],
                      f"{key}[{i}].run must be a non-empty command string")
            # credential-error scanning opt-out, for a command that expects access to be denied
            entry["allow_auth_errors"] = bool(item.get("allow_auth_errors", False))
            entry.setdefault("name", item.get("run", entry["type"])[:60] if item.get("run") else entry["type"])
            if key == "verify":
                _need(entry["type"] in plugins.names("check"),
                      f"verify[{i}].type {entry['type']!r} unknown; available {plugins.names('check')}")
                if entry["type"] == "file_exists":
                    pattern = entry.get("path")
                    _need(isinstance(pattern, str) and bool(pattern) and "\x00" not in pattern
                          and not Path(pattern).is_absolute() and ".." not in Path(pattern).parts,
                          f"verify[{i}].path must be a non-empty glob beneath the workspace, without '..'")
            if plugins.is_builtin("check", entry["type"]):   # a plugin of the trial reads its own values
                _need(entry["timeout"] >= 1, f"{key}[{i}].timeout must be >= 1 second")
                _need_expectations(entry, f"{key}[{i}]", starts and readiness and not cleanup_only)
            if key in ("setup", "preflight"):
                _need("signs_in" not in item or (names := item["signs_in"] if isinstance(item["signs_in"], list) else [item["signs_in"]])
                      and all(isinstance(name, str) and name for name in names),
                      f'{key}[{i}].signs_in must name what the step signs in: "task", an auth profile, or a list of them')
            entry.setdefault("location", "host" if key == "verify" else "environment")
            _need(entry["location"] in ("host", "environment"),
                  f"{key}[{i}].location must be host|environment")
            _need(entry["type"] == "shell" or entry["location"] == "host",
                  f"{key}[{i}]: only shell checks can use location='environment'")
            out.append(entry)
        return out

    adapters = {str(k): dict(v) for k, v in (raw.get("adapters") or {}).items()}
    for name, conf in sorted(adapters.items()):
        _need(isinstance(conf.get("execute"), list) and conf["execute"],
              f"adapters.{name}.execute must be a non-empty argv list")
        _need_string_lists(conf, f"adapters.{name}", "execute", "resume", "report", "version", "model_args", "effort_args",
                           "clean_args", "no_tools_args", "report_args", "strip_env")
        _need(conf["execute"][0].strip(), f"adapters.{name}.execute must start with an executable")
        _need_env(conf, f"adapters.{name}", "env", "clean_env")
    auth_profiles = {str(k): dict(v) for k, v in (raw.get("auth") or {}).items()}
    for name, conf in sorted(auth_profiles.items()):
        _need(conf.get("type") in plugins.names("auth"),
              f"auth.{name}.type must be one of {plugins.names('auth')}")
        if plugins.is_builtin("auth", conf["type"]):   # a plugin reads its own keys
            _need_env(conf, f"auth.{name}", "env")
            _need_string_lists(conf, f"auth.{name}", "args", "unset", "required_env", "model_env", "identity_cmd")
            _need(not conf.get("identity_cmd") or conf["identity_cmd"][0].strip(), f"auth.{name}.identity_cmd must start with an executable")
    runner = dict(raw.get("runner") or {"type": "local"})
    from . import agent_configuration, environments
    profiles = {}
    for key, module in (("environments", environments), ("agent_configurations", agent_configuration)):
        table = saved_profiles[key] if saved_profiles is not None else raw.get(key, {})
        _need(isinstance(table, dict), f"{key} must contain named profile tables")
        _need(all(_ID.fullmatch(str(name)) for name in table), f"{key} names must be short lowercase slugs")
        try:
            profiles[key] = table if saved_profiles is not None else module.normalize_profiles(table, base)
        except (TypeError, ValueError) as exc:
            raise SpecError(str(exc)) from exc

    reporter = dict(raw.get("reporter") or {})
    reporter.setdefault("harness", None)
    reporter.setdefault("model", None)
    reporter.setdefault("effort", None)
    reporter.setdefault("auth", None)
    _need_string_lists(task, "task", "materials")

    spec = {
        "path": str(path), "sha256": sha256_file(path), "trial": trial, "task": task,
        "setup": commands("setup"), "verify": commands("verify"), "teardown": commands("teardown"),
        "preflight": commands("preflight"),
        "reporter": reporter, "env": {str(k): str(v) for k, v in (raw.get("env") or {}).items()},
        "adapters": adapters, "auth": auth_profiles, "runner": runner, "cells": [], **profiles,
        "_misspelt_tables": _misspelt_tables(raw),
        "_verify_as_written": raw.get("verify") or [],  # without the defaults
        "_configuration_environment": environments.normalize_profiles(
            {"ajx-local": {"backend": "local"}}, base)["ajx-local"],
        "_cleanup_only": cleanup_only,
        "_own_output_dir": own,
        "_output_name": output_name(path, written),
        # the cleanup works with what is saved; what the trial says today is only compared
        "_today": {"prompt_file": task["prompt_file"], **{key: raw.get(key, {}) for key in ("environments", "agent_configurations")}}
                  if saved_profiles is not None else None,
    }

    seen = set()
    for i, cell in enumerate(raw.get("cells") or []):
        cell = dict(cell)
        _need(_ID.match(str(cell.get("id", ""))), f"cells[{i}].id must be a short lowercase slug")
        _need(cell.get("harness") in harness_names(spec),
              f"cells[{i}].harness {cell.get('harness')!r} unknown; available {harness_names(spec)}")
        for k, v in {"model": None, "effort": None, "config": "clean", "args": [], "env": {},
                     "auth": None, "runner": None, "environment": trial["environment"],
                     "agent_configuration": trial["agent_configuration"],
                     "shell_startup": trial["shell_startup"]}.items():
            cell.setdefault(k, v)
        if not _plugin_harness(cell["harness"]):
            _need_strings(cell, f"cells[{i}]", "model", "effort")
        _need_env(cell, f"cells[{i}]", "env")
        _need(cell["config"] in CONFIGS, f"cells[{i}].config must be clean|user")
        _need(cell["shell_startup"] in SHELL_STARTUP, f"cells[{i}].shell_startup must be inherit|skip")
        _need(isinstance(cell["args"], list) and all(isinstance(a, str) for a in cell["args"]),
              f"cells[{i}].args must be a list of strings")
        for key, table in (("environment", "environments"), ("agent_configuration", "agent_configurations")):
            ref = cell[key]
            known = {*spec[table]}
            if saved_profiles is not None and isinstance(raw.get(table), dict):   # an attempt is cleaned up with the cell it ran with; today's is only compared
                known |= {*raw[table]}
            _need(ref is None or (isinstance(ref, str) and ref in known),
                  f"cells[{i}].{key} must name a [{table}.NAME] profile")
        if cell["environment"] or cell["agent_configuration"]:
            _need(not cell["runner"] and "runner" not in raw,
                  f"cells[{i}]: environment/agent profiles and legacy runner settings cannot be combined")
            _need(trial["cache"] == "isolated", f"cells[{i}]: environments require trial.cache='isolated'")
            _need(cell["config"] == "clean", f"cells[{i}]: environments require config='clean'")
        for one in _expand_models(cell, i):
            _need(one["id"] not in seen, f"duplicate cell id {one['id']}")
            seen.add(one["id"])
            spec["cells"].append(one)
    _need(spec["cells"], "at least one [[cells]] entry is required")
    if not reporter["harness"]:
        candidate = next((c for c in spec["cells"] if harness_for(spec, c["harness"]).can_report), None)
        reporter["harness"] = candidate["harness"] if candidate else "claude-code"
        if candidate and not reporter.get("auth"):
            reporter["auth"] = candidate.get("auth")
    if not _plugin_harness(reporter["harness"]):
        _need_strings(reporter, "reporter", "model", "effort")
    _need(reporter["harness"] in harness_names(spec),
          f"unknown reporter.harness {reporter['harness']!r}")
    _need(harness_for(spec, reporter["harness"]).can_report,
          f"reporter.harness {reporter['harness']!r} has no restricted reporter adapter; "
          "choose claude-code, codex, kiro-cli, or a plugin implementing report()")
    for cell in spec["cells"]:
        auth = auth_for(spec, cell)
        if saved_profiles is not None:   # the saved profiles belong to the cells that ran, and were asked then
            continue
        environment = environment_for(spec, cell)
        configuration = agent_configuration_for(spec, cell)
        try:
            if environment:
                _need(auth.isolates_config,
                      f"auth {auth.profile!r} cannot use fresh HOME/config directories; "
                      "environments require an auth profile that supplies credentials to isolated configuration")
                env = worker_env(spec, cell, auth)
                environments.validate_for_cell(environment, {**cell, "env": env, "unset_env": auth.unset()})
                if not cleanup_only and readiness:
                    # Readiness resolves ${VAR} references against the caller's shell. `ajx status` and the
                    # cleanup stages never start a worker, so they must not need the trial's secrets exported.
                    problems = auth.environment_problems(env, environment)
                    _need(not problems, f"auth {auth.profile!r} is not ready for the selected environment: "
                          + "; ".join(problems))
            elif not cleanup_only:
                problem = location_problem(raw, spec, cell)
                _need(not problem, problem)
            if configuration:
                agent_configuration.validate_for_cell(
                    configuration, cell, harness_for(spec, cell["harness"]), auth, environment)
        except (TypeError, ValueError) as exc:
            raise SpecError(f"cell {cell['id']}: {exc}") from exc
    auth_for(spec, {"id": "reporter", "harness": reporter["harness"], "auth": reporter.get("auth")})
    if not cleanup_only:
        problem = fixture_problem(spec)
        _need(not problem, problem)
        for cell in spec["cells"]:
            problem = starts and cell_problem(spec, cell)
            _need(not problem, f"cell {cell['id']}: {problem}")
            prefix = wrapper_prefix(spec, cell)
            if prefix:
                try:   # the workspace is a new folder under workspace_root
                    prefix.command(["worker"], {"workspace": trial["workspace_root"] + "/run", "run_token": "token"})
                except ValueError as exc:
                    raise SpecError(f"cell {cell['id']}: {exc}") from exc
    return spec


def _expand_models(cell, i):
    """`models = ["sonnet", "opus"]` is one cell per model, ids `<id>-<model>`, grouped under `<id>`."""
    models = cell.pop("models", None)
    if models is None:
        return [cell]
    _need(isinstance(models, list) and models and all(isinstance(m, str) and m.strip() for m in models),
          f"cells[{i}].models must be a non-empty list of model names")
    _need(not cell.get("model"), f"cells[{i}]: set model or models, not both")
    _need(len(set(models)) == len(models), f"cells[{i}].models lists a model twice")
    out = []
    for model in models:
        cid = f"{cell['id']}-{_NOT_ID.sub('-', model.lower()).strip('-.')}"
        _need(_ID.match(cid), f"cells[{i}]: cell id {cid!r} derived from model {model!r} is not a short "
                              "lowercase slug; shorten the id or write a separate [[cells]] entry for this model")
        out.append({**cell, "id": cid, "model": model, "group": cell["id"]})
    return out


def harness_names(spec):
    return sorted(set(plugins.names("harness")) | set(spec.get("adapters") or {}))


def note_url(url):
    """A server can print a url's value as it came or decoded."""
    for name in env_refs(url):
        value = os.environ.get(name, "")
        given.note(name, value)
        given.note(name, urllib.parse.unquote(value))


def auth_env(auth):
    """auth.env(), and known_values gets every value the profile brings: a command can print it."""
    env = auth.env()
    for name, value in env.items():
        given.note(name, value, known_values.LONG)
    if hasattr(auth, "sign_in_source") and (file := auth.sign_in_source()):   # ajx copies it for the agent: known_values reads it
        known_values.sign_in(file)
    typed = _note_named(auth)
    if not type(auth).__module__.startswith("ajx."):   # a plugin can put a value of its own into an argument
        try:
            for arg in auth.extra_args():
                if arg not in typed:
                    given.note("", arg.partition("=")[2] if str(arg).startswith("-") else arg, known_values.LONG)
        except Exception:  # noqa: BLE001 - it may need what prepare() makes; the launch asks again and says so
            pass
    return env


def _note_named(auth):
    """The values of the variables that the profile names. Runs nothing of a plugin. Returns the typed arguments."""
    conf = getattr(auth, "conf", None)   # a plugin's own Auth may keep no conf, or its own kind
    conf = conf if isinstance(conf, dict) else {}
    typed = conf.get("args") if isinstance(conf.get("args"), list) else []
    for key, raw in [("", a) for a in typed] + list(conf["env"].items() if isinstance(conf.get("env"), dict) else ()):
        for ref in env_refs(raw):
            given.note(key if known_values.names_a_secret(key) else ref, os.environ.get(ref))
    required, others = ([n for names in lists if isinstance(names, (tuple, list)) for n in names]
                        for lists in ((auth.required_env, conf.get("required_env")), (auth.model_env,)))
    for name in required + others:
        if name in required or known_values.names_a_secret(name):
            given.note(name, os.environ.get(name))
    return typed


def note_typed(spec, env):
    """known_values gets what the trial file itself names: the secrets of `env`, and those in a check's url."""
    for name, value in env.items():
        if known_values.typed_value_is_secret(name, str(value)):   # typed into the trial file: "true" or "none" is none
            given.note("" if known_values.may_show(name) else name, str(value), 6)
    for check in spec.get("verify") or []:
        if check.get("type") == "http":
            note_url(check.get("url"))


def _note_proxy(name, address):
    """The sign-in of a proxy's address, whole and in the pieces that / ? # @ : make of it: curl repeats an address
    that it cannot read, or the piece that it took for the host. A long user name can be a token."""
    address = address.strip()
    address = address.partition("://")[2] if "://" in address else address
    if "@" in address:
        address = address.rpartition("@")[0]
    elif re.search(r"^(\[.*|[^:]*|[0-9a-fA-F.]*:[0-9a-fA-F.]*:[0-9a-fA-F:.]*|[^:/]*:([0-9]{0,5}|[0-9]{1,5}[/?#,].*))$", address):   # no sign-in; else "user:password" stands where the host belongs
        return
    user, _, password = address.partition(":")
    found = [(name + "_PASSWORD", password)]
    if not password or len(user.encode(errors="surrogateescape")) >= 16:
        found.append((name, user))
    for key, part in found:
        for value in (part, *re.split("[/?#@:]", part)):
            given.note(key, value)
            given.note(key, urllib.parse.unquote(value))


def note_settings(layers):
    """The secrets in the env of the agent's settings files, by the rule of [env]."""
    from .builtin.own_address import placeholder   # it imports this module
    for _, values in layers:
        note_typed({}, {name: value for name, value in values.items() if not placeholder(name, value)})


def note_callers(spec, folder):
    """What the caller's shell has for the sign-ins and the addresses that ajx knows, or that the trial, the person's Codex or
    the project in folder names."""
    from .builtin.own_address import NO_CALLERS_KEY, named_in   # it imports this module
    known = [*NO_CALLERS_KEY, "CLAUDE_CODE_MESSAGING_TOKEN", *(n for name in plugins.names("auth") for cls in [plugins.get("auth", name)] if cls.__module__.startswith("ajx.")
             for n in (*cls.required_env, *cls.model_env))]
    keys, others = named_in(spec, folder)
    for name, value in os.environ.items():
        if (name in keys or env_name_matches(name, known) and known_values.names_a_secret(name)
                or (name in others or env_name_matches(name, known)) and known_values.typed_value_is_secret(name, value)):
            given.note(name, value, 6 if name in others else known_values.LONG)
        if name.lower() in ("http_proxy", "https_proxy", "ftp_proxy", "all_proxy"):
            _note_proxy(name, value)


def note_workspace(spec, workspace):
    """What the settings files of this project give and name. Before each command: setup can have brought the project, and a later
    ajx goes on with it."""
    from .builtin.claude_code import ClaudeCode   # it imports this module
    note_settings(ClaudeCode().settings_env({}, workspace))
    note_callers(spec, workspace)


def note_secrets(spec):
    """Before the first command: one cell's command can print what another cell or the reporter signs in with, what the caller's
    shell has (note_callers), and what Claude Code's settings give. A plugin's env() is not asked: it can sign in, and this
    command may not need that cell."""
    from .builtin.claude_code import ClaudeCode   # it imports this module
    fixture = (spec.get("task") or {}).get("fixture_dir")
    note_callers(spec, fixture)
    for cell in (*spec["cells"], {**spec["reporter"], "id": "reporter"}):
        env = {**spec["env"], **(cell.get("env") or {})}
        note_typed(spec, env)
        try:
            auth = auth_for(spec, cell)
            if type(auth).__module__.startswith("ajx."):
                env.update(auth_env(auth))
            else:
                _note_named(auth)
        except Exception:  # noqa: BLE001 - whoever needs it says so
            pass
        note_settings(ClaudeCode().settings_env({**os.environ, **env}, fixture))


def worker_env(spec, cell, auth):
    """Variables ajx sets for a worker: trial [env], then the cell's env, then the auth profile's."""
    env = dict(spec["env"])
    env.update({k: str(v) for k, v in (cell.get("env") or {}).items()})
    note_typed(spec, env)
    env.update(auth_env(auth))
    if environment_for(spec, cell):
        # Selecting an auth profile authorizes its explicitly required variables,
        # without inheriting unrelated caller credentials or harness settings.
        for name in auth.required_env:
            if name not in env and name in os.environ:
                env[name] = os.environ[name]
    return env


def harness_for(spec, name):
    if name in (spec.get("adapters") or {}):
        from .builtin.generic import Declarative
        return Declarative(name, spec["adapters"][name])
    return plugins.get("harness", name)()


def harness_for_run(spec, run_dir):
    """Resolve a run's trial adapter, then its recorded harness; None means unknown.

    Run views may inspect incomplete output directories. Preserve the failed lookup's
    name and original exception so each view can choose how much detail to display.
    """
    name = None
    try:
        for cell in (spec or {}).get("cells") or []:
            prefix = f"{cell['id']}-r"
            if run_dir.name.startswith(prefix) and run_dir.name[len(prefix):].isdigit():
                return harness_for(spec, cell["harness"])
        name = (((read_json(run_dir / "run.json", {}) or {}).get("agent") or {}).get("harness_name")
                or ((read_json(run_dir / "environment.json", {}) or {}).get("harness") or {}).get("name"))
        return plugins.get("harness", name)() if name else None
    except Exception as exc:
        raise RunHarnessError(name, exc) from exc


def auth_for(spec, cell, override=None):
    """Cell auth may name a trial [auth.<profile>] or an auth plugin type directly."""
    harness = harness_for(spec, cell["harness"])
    ref = override or cell.get("auth") or harness.default_auth
    profile = (spec.get("auth") or {}).get(ref)
    if profile:
        cls, conf = plugins.get("auth", profile["type"]), profile
    else:
        _need(ref in plugins.names("auth"), f"cell {cell['id']}: auth {repr(ref) if _ID.match(str(ref)) else '(not shown: it can be a key)'} is neither a [auth.*] profile "
              f"nor an auth type {plugins.names('auth')}")
        cls, conf = plugins.get("auth", ref), {}
    _need("*" in cls.harnesses or cell["harness"] in cls.harnesses or cell["harness"] in (spec.get("adapters") or {}),
          f"cell {cell['id']}: auth type {cls.plugin_name!r} is for {cls.harnesses}, not {cell['harness']}")
    account = "", ""   # the folder of the Codex account as the trial writes it, and where, when that is not this profile
    if cls.plugin_name == "codex-chatgpt":   # worker, reporter and doctor: one account
        if str(conf.get("codex_home") or ""):
            account = str(conf["codex_home"]), ""
        elif (conf.get("env") or {}).get("CODEX_HOME") is None:   # named_but_missing asks for the profile's env
            account = next(((str(home), place) for holder, place in ((cell, f"the env of cell {cell['id']}"), (spec, "[env]"))
                            if (home := (holder.get("env") or {}).get("CODEX_HOME")) is not None), account)
        try:
            home = codex_home(conf.get("codex_home"), *((holder.get("env") or {}).get("CODEX_HOME") for holder in (conf, cell, spec)),
                              "" if "CODEX_HOME" in (conf.get("unset") or ()) else None)   # the person's own does not count
        except ValueError as exc:
            raise SpecError(f"cell {cell['id']}: {exc}") from None
        if home:
            conf = {**conf, "codex_home": home}
    auth = cls(conf)
    auth.profile = ref
    auth.account = account
    worker = any(one["id"] == cell["id"] for one in spec.get("cells") or ())   # the reporter is on this machine
    if worker and cell["id"] != "reporter" and cls.plugin_name != "codex-chatgpt" and not environment_for(spec, cell):   # a cell can be called so too
        auth.elsewhere = lambda name: _on_another_side(spec, cell, name)
    auth.harness = cell["harness"]
    execute = ((spec.get("adapters") or {}).get(cell["harness"]) or {}).get("execute")
    auth.execute = [word for word in execute if isinstance(word, str)] if isinstance(execute, list) else []
    auth.named = bool(override or cell.get("auth"))
    from .builtin.codex import Codex, OpenAIApi
    if isinstance(auth, OpenAIApi):
        auth.codex = isinstance(harness, Codex)
        auth.own_folder = cell.get("config") == "user" and not cell.get("agent_configuration")
        auth.trial = (cell.get("env") or {}, spec.get("env") or {})
        if worker:
            auth.cell_args = (*(cell.get("args") or ()), *(cell.get("permission_args") or ()))
        auth.keeps_back = lambda: _keeps_back(spec, cell)
        auth.unsure = lambda: _lost_address(spec, cell, auth)
    if cell.get("environment") or cell.get("agent_configuration"):
        environment = environment_for(spec, cell)
        # Resolve again at preparation, without caching secrets or binding host reporters
        # to the trial's worker environment.
        auth.environment_check = lambda: auth.environment_problems(worker_env(spec, cell, auth), environment)
    return auth


_ADDRESS_NAME = re.compile("[A-Za-z0-9_]*[Bb][Aa][Ss][Ee]_[Uu][Rr][Ll][A-Za-z0-9_]*")
_TAKES_ADDRESS = re.compile("(-u|unset)[ \\t='\"]*OPENAI_BASE_URL([^A-Za-z0-9_=]|$)")


def _names_address(part):
    """A part of the trial names an address that a key of OpenAI can be for: OPENAI_BASE_URL, Codex's own setting, one of
    a provider, or a file of variables. Another product's variable is none, nor is taking it away."""
    if isinstance(part, dict):
        return any(_names_address(key) or _names_address(item) for key, item in part.items())
    if isinstance(part, (list, tuple)):
        return (_names_address(_TAKES_ADDRESS.sub(" ", " ".join(item for item in part if isinstance(item, str))))
                or any(_names_address(item) for item in part if not isinstance(item, str)))
    return isinstance(part, str) and ("--env-file" in part or any(
        name.upper() == "OPENAI_BASE_URL" or name == "base_url"
        for name in _ADDRESS_NAME.findall(part)))


def _on_another_side(spec, cell, name):
    """The worker runs in a container or on another machine, which can have this variable by itself. Not when the runner names it
    without a value: it is then fetched from here. Any other prefix can hand on what this machine has."""
    conf = cell.get("runner") or spec.get("runner") or {}
    conf = conf if isinstance(conf, dict) else {}
    kind, words, prefix = conf.get("type"), conf.get("args"), conf.get("prefix")
    if kind == "wrapper" and isinstance(prefix, list) and prefix and os.path.basename(str(prefix[0])) in ("ssh", "docker", "podman", "kubectl"):
        words = prefix
    elif kind != "docker":
        return False
    return name not in " ".join(map(str, words if isinstance(words, list) else [])).replace(f"{name}=", "")


def _keeps_back(spec, cell):
    """The program in the worker's runner.prefix that takes away what Codex needs beside an address, or may do so; "" for none.
    The reporter has no prefix."""
    from .builtin.generic import WrapperRunner
    runner = runner_for(spec, cell) if any(one["id"] == cell["id"] for one in spec["cells"]) else None
    return runner.prefix().keeps_back(("CODEX_API_KEY", "OPENAI_API_KEY", "CODEX_HOME")) if isinstance(runner, WrapperRunner) else ""


def _lost_address(spec, cell, auth):
    """Why ajx does not know the address that a key of openai-api is for."""
    name = "OPENAI_BASE_URL"
    cure = (f": write {name} in the env of [auth.{auth.profile}], with a profile of its own for each address "
            "(https://api.openai.com/v1 is OpenAI itself)")
    own, mine = auth.env(), cell.get("env") or {}
    if name in own:
        if name in mine and str(mine[name]).strip() != own[name].strip():   # in [env] it can be for the task: the profile's counts
            return f"the trial names one {name} for this agent, and auth {auth.profile} another{cure}, or take it out of the env of the cell"
        return ""
    profiles = [{k: v for k, v in profile.items() if k != "unset"} for profile in (spec.get("auth") or {}).values()]
    if not any(map(_names_address, [*profiles, *(spec.get(key) for key in ("env", "cells", "adapters", "runner", "reporter"))])):
        return ""
    return (f"the trial names an address that an OpenAI key can be for ({name}, a base_url or --env-file), and auth {auth.profile} "
            f"has none, so its key could go to the wrong place{cure}")


def runner_for(spec, cell):
    environment = environment_for(spec, cell)
    if environment:
        from .environments import EnvironmentRunner
        made = EnvironmentRunner(environment)
        if spec.get("_older"):
            made.older = environment_for(spec["_older"], cell)
        return made
    conf = cell.get("runner") or spec.get("runner") or {"type": "local"}
    if isinstance(conf, str):
        conf = {"type": conf}
    return plugins.get("runner", conf.get("type", "local"))(conf)


def runner_type(spec, cell):
    """"local", "docker", "wrapper" or a plugin's name, for a cell without an environment profile."""
    conf = cell.get("runner") or spec.get("runner") or "local"
    return conf if isinstance(conf, str) else conf.get("type", "local")


def _auth_problems(spec, cell, ask, stages=None, setup=None):
    """What ask says of the worker's sign-in and of the reporter's, for the stages that use it. env: what the trial gives that agent.
    setup: what to ask of the worker's when only [[setup]] gets its table."""
    out = []
    for who, stage, item in (("", "execute", cell), ("reporter: ", "extract", {**(spec.get("reporter") or {}), "id": "reporter"})):
        calls = not stages or stage in stages
        if not calls and (who or not setup or "prepare" not in stages):
            continue
        try:
            auth = auth_for(spec, item)
            why = (ask if calls else setup)(auth, auth.env() if who else worker_env(spec, cell, auth))
        except Exception:  # noqa: BLE001 - a wrong setting or a plugin's own error: whoever needs the profile says it
            why = ""
        out += [who + why] if why else []
    return out


def missing_keys(spec, cell, stages=None):
    """What a start lacks and `ajx validate` only warns of: the key or another variable that a sign-in names."""
    from .builtin.codex import OpenAIApi

    def unfilled(auth, env):
        return "" if isinstance(auth, OpenAIApi) and auth.refusal() else named_but_missing(auth, env)   # setting_problems says that one

    def lacks(auth, env):
        return isinstance(auth, OpenAIApi) and auth.missing_key({}, auth.unset()) or unfilled(auth, env)
    out = _auth_problems(spec, cell, lacks, stages, unfilled)
    return [why for why in out if why.removeprefix("reporter: ") == why or why.removeprefix("reporter: ") not in out]   # once for both


def _call_of(spec, cell, reporter=False, other=False):
    """The call of a cell's agent, or of the reporter; None when a setting of it is wrong. other: a cell that may not be in this run,
    so a sign-in of a plugin is not asked: that can start one."""
    from .builtin.own_address import Call
    try:
        harness, auth = harness_for(spec, cell["harness"]), auth_for(spec, cell)
        if other and not type(auth).__module__.startswith("ajx."):
            return None
        if reporter:
            return Call(spec, cell, harness, auth, auth_env(auth), auth.unset(), True, False)
        try:
            direct = bool(environment_for(spec, cell)) or runner_for(spec, cell).plugin_name == "local"
        except Exception:  # noqa: BLE001 - as below
            direct = False
        return Call(spec, cell, harness, auth, worker_env(spec, cell, auth), auth.unset(), direct, not shares_home(spec, cell))
    except Exception:  # noqa: BLE001 - a wrong setting or a plugin's own error: whoever needs the profile says it
        return None


def _key_problem(spec, cell):
    """(why the key of the worker would go to an address that is not its own, a line for what ajx cannot tell)"""
    from .builtin.codex import key_without_provider
    call = _call_of(spec, cell)
    if call is None:
        return "", ""
    if call.is_codex and (why := key_without_provider(cell, call.auth, call.env, call.drop)):
        return why, ""
    why, note = call.key_elsewhere()
    if not why and not call.own:   # the args of an [adapters.*] agent reach each of its calls
        why = call.key_of_another(call.uses(), "")[0]
    return why, note


def _address_uses(spec, but=None):
    """The addresses that the trial names for its workers, but for the cell but."""
    return [use for cell in spec.get("cells") or () if cell["id"] != but and (call := _call_of(spec, cell, other=True)) for use in call.uses()]


def reporter_key_problem(spec, stages=None):
    """(why no report call may start with this trial, a line for what ajx cannot tell), for stages with such a call. A run
    whose worker is done asks it too."""
    if stages and "extract" not in stages:
        return "", ""
    reporter = {**(spec.get("reporter") or {}), "id": "reporter", "config": "clean"}   # reporter._reporter_ctx
    call = _call_of(spec, reporter, reporter=True)
    if call is None:
        return "", ""
    why, note = call.key_elsewhere()
    if not why:
        why, doubt = call.key_of_another(_address_uses(spec), "the reporter")
        note = note or doubt
    return (f"reporter: {why}", "") if why else ("", note)


def _key_warning(spec, plan):
    """The one line about addresses that may or may not be for a key, and one for each sign-in whose payer changes, or that no key
    of the shell helps."""
    out, first = {}, ""
    for cell in (None, *(cell for cell, _ in plan)):
        note = _key_problem(spec, cell)[1] if cell else reporter_key_problem(spec)[1]
        if note.startswith(PAYER_CHANGES) or LOGIN_ALONE in note or TOKEN_FIRST in note:
            out.setdefault(note.partition(" Earlier calls")[0], note)
        else:
            first = first or note
        if cell and not first and (call := _call_of(spec, cell)):
            first = call.key_of_another(_address_uses(spec, cell["id"]), "another cell")[1]
    return [*out.values(), *([first] if first else [])]


def setting_problems(spec, cell):
    """What a cell asks for and ajx would drop, so the worker would run somewhere else, or with other limits, than the
    trial file says. A trial with one loads (its recorded results stay readable), but `ajx validate`, `ajx doctor`
    and every start refuse it. The Go CLI's SettingProblems says the same."""
    from .builtin.codex import OpenAIApi
    from .builtin.generic import docker_problems
    def right(table, want):
        return "a [runner] table, or runner in the cell" if (table, want) == ("[trial]", "runner") else want

    out = [f"{table} has no setting {key}, so ajx would not use it: write {right(table, want)}"
           for table, items in (("cell", cell), ("[trial]", spec.get("trial") or {})) for key in sorted(items)
           for want in ("environment", "agent_configuration", "runner") if _misspelt(key, want) or (table, key, want) == ("[trial]", "runner", "runner")]
    out += spec.get("_misspelt_tables") or []
    out = sorted(out + _auth_problems(spec, cell, lambda auth, _: auth.refusal() if isinstance(auth, OpenAIApi) else "") + [why for why in [_key_problem(spec, cell)[0]] if why])
    if environment_for(spec, cell):
        return out
    conf = cell.get("runner") or spec.get("runner") or {}
    if isinstance(conf, str):
        conf = {"type": conf}
    elif not isinstance(conf, dict):
        return [*out, 'runner must be a table, as in runner = { type = "docker", image = "..." }']
    given = [key for key in ("image", "mounts", "args", "prefix") if conf.get(key) is not None]
    if "type" not in conf and given:
        kind = "wrapper" if given[0] == "prefix" else "docker"
        out.append(f'runner has {given[0]} but no type, so the worker would run on this machine: write type = "{kind}"')
    if _own_docker(conf):
        out += docker_problems(conf, Path(spec["path"]).parent)
    return out


def _misspelt_tables(raw):
    """Top-level tables that are close to one ajx reads."""
    return [f"the trial file has no table [{key}], so ajx would not use it: write [{want}]" for key in sorted(raw)
            for want in ("environments", "agent_configurations", "runner") if _misspelt(key, want)]


def missing_mounts(spec, cell):
    """The folders a docker cell mounts that are not there now."""
    from .builtin import generic
    return _of_docker(spec, cell, generic.missing_mounts)


def mounts_beside(spec, cell):
    """A docker cell mounts a folder named from trial.toml, which an older ajx gave docker as something else."""
    from .builtin import generic
    return bool(_of_docker(spec, cell, lambda conf, base: generic.mounts_beside(conf)))


def mount_lines(spec, cell):
    """What each mount of a docker cell is on this machine."""
    from .builtin import generic
    return _of_docker(spec, cell, generic.mount_lines)


def _of_docker(spec, cell, ask):
    conf = cell.get("runner") or spec.get("runner") or {}
    return [] if environment_for(spec, cell) or not _own_docker(conf) else ask(conf, Path(spec["path"]).parent)


def _own_docker(conf):
    """The docker runner is ajx's own, not a plugin of that name."""
    from .builtin.generic import DockerRunner
    return isinstance(conf, dict) and conf.get("type") == "docker" and plugins.get("runner", "docker") is DockerRunner


def _misspelt(key, want):
    """`key` is `want` but for its case, its separators or up to two slips of a letter (one in a short name)."""
    if key == want:
        return False
    a, b = re.sub(r"[_\- ]", "", key.lower()), want.replace("_", "")
    rows = [[i + j for j in range(len(b) + 1)] for i in range(len(a) + 1)]
    for i, x in enumerate(a):
        for j, y in enumerate(b):
            cost = min(rows[i][j] + (x != y), rows[i + 1][j] + 1, rows[i][j + 1] + 1)
            if i and j and x == b[j - 1] and a[i - 1] == y:
                cost = min(cost, rows[i - 1][j - 1] + 1)   # two letters swapped
            rows[i + 1][j + 1] = cost
    return rows[-1][-1] <= min(2, len(b) // 5)


def wrapper_prefix(spec, cell):
    """The parsed prefix of a cell that uses the built-in wrapper runner, else None."""
    conf = cell.get("runner") or spec.get("runner")
    if environment_for(spec, cell) or not isinstance(conf, dict) or conf.get("type") != "wrapper":
        return None
    prefix = getattr(runner_for(spec, cell), "prefix", None)
    return prefix() if callable(prefix) else None


def _workspace_in_repository(spec):
    """A workspace root inside a git repository when the workspace gets none of its own. owncopy.own_env keeps
    git out of it with a variable, and a wrapper's program may drop that."""
    fixture = spec["task"].get("fixture_dir")
    if fixture and os.path.lexists(os.path.join(fixture, ".git")):
        return ""
    root = Path(spec["trial"]["workspace_root"]).resolve()
    for folder in (root, *root.parents):
        if os.path.lexists(folder / ".git"):
            return asks.first(f"trial.workspace_root ({root}) is inside the git repository {folder}. If the runner's prefix does not "
                    "pass variables on (sudo and ssh do not), git commands of the worker change that repository: set "
                    "trial.workspace_root to a folder outside it")
    return ""


def _token_warning(spec, cell):
    """The trial tags or cleans up with the run token, and nothing in the wrapper prefix carries it to where the worker
    runs."""
    name, conf = "AJX_RUN_TOKEN", cell.get("runner") or spec.get("runner")
    texts = [spec["task"]["prompt_text"]] + [str(cmd.get("run") or "") for key in ("setup", "preflight", "verify", "teardown") for cmd in spec[key]]
    prefix = conf.get("prefix") or []
    prefix = prefix if isinstance(prefix, str) else " ".join(map(str, prefix))
    if not any(name in text for text in texts) or "{run_token}" in prefix or name in prefix:
        return ""
    return (f"the trial uses ${name}, and a wrapper passes it to the worker only if its program passes variables on, which ssh "
            "and sudo do not. What the worker tags would have an empty tag, and the cleanup would not find it: put {run_token} into "
            f'the prefix, as in ["ssh", "me@host", "cd {{workspace}} && env {name}={{run_token}}"] or ["sudo", "-u", "agent", "env", "{name}={{run_token}}"]')


def runner_warnings(spec, plan):
    """Wrapper prefixes of which ajx cannot tell how they pass the worker's command on, or that may let git
    leave the workspace, adapters in which a shell may read the task text, and workspaces that stay open to other users, each with its cells."""
    from . import compose_name, cut_docker, unrun_setup
    from .real_things import real_things  # it imports this module
    planned, cells = {c["id"] for c, _ in plan}, {}
    beside = functools.cache(lambda: root_inside.root_says(spec))   # one look for all cells

    @functools.cache
    def fixed():
        *found, code = compose_name.fixed_names(spec)
        return *found, compose_name.in_reach(spec, code)

    for c in spec["cells"]:
        prefix = wrapper_prefix(spec, c)
        if c["id"] not in planned:
            continue
        texts = [prefix.warning(), _token_warning(spec, c), _workspace_in_repository(spec)] if prefix else []
        docker = [cut_docker.worker((c.get("runner") or spec.get("runner"))["prefix"])] if prefix else [""]
        if (environment_for(spec, c) or {}).get("backend", "local") == "local":
            docker.append(cut_docker.worker(((spec.get("adapters") or {}).get(c["harness"]) or {}).get("execute")))
        texts += [f"{where} {said}" for where, said in zip(("runner.prefix", f"[adapters.{c['harness']}] execute"), docker) if said]
        line = harness_for(spec, c["harness"]).prompt_line(c["args"]) if c["harness"] in (spec.get("adapters") or {}) else ""
        for text in filter(None, [*texts, closed_folder.warning(spec, c, environment_for(spec, c)), line,
                                   *([beside(), *compose_name.warnings(spec, c, fixed)] if root_inside.starts_here(spec, environment_for(spec, c)) else ()),
                                   "" if environment_for(spec, c) else closed_folder.deeper(spec)]):
            cells.setdefault(text, []).append(c["id"])
    return [f"{'cells' if len(ids) > 1 else 'cell'} {', '.join(ids)}: {text}" for text, ids in cells.items()] + real_things(spec, plan) + unrun_setup.own_settings(spec, plan)


def root_problem(spec, plan):
    """Why no new attempt of these cells may start: trial.workspace_root lies in the person's project (root_inside)."""
    return root_inside.root_says(spec, stops_only=True) if any(root_inside.starts_here(spec, environment_for(spec, c)) for c, _ in plan) else ""


def environment_for(spec, cell):
    ref = cell.get("environment", spec["trial"].get("environment"))
    if ref:
        return (spec.get("environments") or {}).get(ref)
    if cell.get("agent_configuration", spec["trial"].get("agent_configuration")):
        return spec.get("_configuration_environment")
    return None


# Point package managers at the per-run cache when trial.cache = "isolated".
CACHE_VARS = ("npm_config_cache", "YARN_CACHE_FOLDER", "PNPM_STORE_DIR", "UV_CACHE_DIR",
              "PIP_CACHE_DIR", "POETRY_CACHE_DIR", "GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR",
              "DENO_DIR", "NUGET_PACKAGES", "GRADLE_USER_HOME")


def agent_configuration_for(spec, cell):
    ref = cell.get("agent_configuration", spec["trial"].get("agent_configuration"))
    return (spec.get("agent_configurations") or {}).get(ref) if ref else None


CHECK_SPACE = " \t\n"  # what may surround a check command (the shell skips these too); the native CLI trims the same


def never_fails(cmd):
    """A shell command that exits 0 whatever the worker did (true, :, exit 0, /bin/true, echo ...), so it cannot
    show whether the task succeeded. The native CLI's spec.NeverFails is the same rule.
    shortcut: only plain commands are read. Anything with shell syntax (pipes, lists, expansions, redirections,
    globs), a backslash, both kinds of quote, or a character outside printable ASCII counts as a real check: it may
    be a real test, or a syntax error that always fails. printf is left out: an option, a directive or a bare call
    fails. Read the shell grammar when constant tests such as `test 1 = 1` must
    be caught too."""
    c = cmd.strip(CHECK_SPACE)
    if not all(ch == "\t" or " " <= ch <= "~" for ch in c):
        return False
    double, single = c.count('"'), c.count("'")
    if any(ch in c for ch in "|&;><$`(){}\\*?[") or double % 2 or single % 2 or (double and single):
        return False
    words = [w for w in re.split("[ \t]+", c) if w]
    if not words:
        return False
    if words[0] in ("true", ":", "/bin/true", "/usr/bin/true", "echo"):
        return True
    if words[0] == "exit":
        return len(words) == 1 or (len(words) == 2 and words[1] == "0")
    return False


def never_fails_warning(cmd):
    """The warning for a check command never_fails reports."""
    c = cmd.strip(CHECK_SPACE)
    where = " where that command exists" if c.startswith("/") else ""  # /bin/true does not exist on macOS
    return (f"the check {c!r} always passes{where}, so it cannot show whether the task succeeded; "
            "check the outcome instead (for example a file the task creates, or a command that tests it)")


def budget_warnings(spec, plan):
    """A spend cap that the harness of a planned cell does not enforce: the cap is read and then ignored there.
    One warning for each such harness, naming its cells. Whether a harness enforces the cap is its own word
    (Harness.enforces_budget). For a harness ajx does not ship (one declared in the trial, or a plugin) that word
    may be missing though the harness has a cap of its own, so the warning only says ajx cannot tell."""
    if not spec["trial"].get("max_budget_usd"):
        return []
    planned = {c["id"] for c, _ in plan}
    cells, shipped = {}, {}
    for c in spec["cells"]:
        harness = harness_for(spec, c["harness"])
        if c["id"] in planned and not getattr(harness, "enforces_budget", False):
            cells.setdefault(c["harness"], []).append(c["id"])
            shipped[c["harness"]] = (c["harness"] not in (spec.get("adapters") or {})
                                     and type(harness).__module__.startswith("ajx.builtin."))
    out = []
    for name, ids in cells.items():
        where = f"{'cells' if len(ids) > 1 else 'cell'} {', '.join(ids)}"
        out.append(f"max_budget_usd is not enforced by {name}, so the worker spend of {where} has no cap: "
                   "timeout_seconds is what limits a run there" if shipped[name] else
                   f"ajx cannot tell whether {name} enforces max_budget_usd, so the worker spend of {where} may have "
                   "no cap: count on timeout_seconds to limit a run there")
    return out


# The keys of a [[cells]] table that ajx reads. `group` is ajx's own, for a `models` list.
CELL_KEYS = ("id", "harness", "model", "models", "effort", "config", "args", "env", "auth", "runner", "environment",
             "agent_configuration", "shell_startup", "permission_mode", "permission_args", "group")


# Where a misspelt key is refused: the worker would start with other rights or signed in otherwise. The keys that
# say where it runs are setting_problems' own.
LIMIT_KEYS = ("permission_mode", "permission_args", "auth", "config")


def _near_key(key):
    """The cell key that `key` looks like a misspelling of, or ""."""
    def distance(a, b):   # Levenshtein
        row = list(range(len(b) + 1))
        for i, x in enumerate(a, 1):
            last, row[0] = row[0], i
            for j, y in enumerate(b, 1):
                last, row[j] = row[j], min(row[j] + 1, row[j - 1] + 1, last + (x != y))
        return row[-1]

    plain = key.lower().replace("-", "_")
    found = [(d, i, k) for i, k in enumerate(CELL_KEYS) if k != "group"
             for d in [distance(plain, k)] if d <= (1 if len(k) < 6 else 2)]
    return min(found)[2] if found else ""


def _shipped(spec, name):
    """Whether ajx knows how this agent is started: a built-in one, or one declared in the trial."""
    return (name in (spec.get("adapters") or {})
            or type(harness_for(spec, name)).__module__.startswith("ajx.builtin."))


def said_takes(harness):
    """`takes` as this agent's own class says it (a class, or an agent made from one). A plugin that builds on a
    built-in agent may read more of the cell than that one, so it does not inherit the answer."""
    cls = harness if isinstance(harness, type) else type(harness)
    return getattr(harness, "__dict__", {}).get("takes", vars(cls).get("takes"))


def takes(spec, cell, key, harness=None):
    """Whether the worker's command depends on this cell key (model, effort, permission_mode, permission_args).
    True also where ajx cannot tell: an agent added by a plugin."""
    try:
        known = said_takes(harness or harness_for(spec, cell["harness"]))
    except KeyError:   # a saved run whose plugin is gone
        return True
    return known is None or key in known or any("{" + key + "}" in a for a in cell.get("args") or []
                                                if cell.get("harness") in (spec.get("adapters") or {}))


def cell_problem(spec, cell):
    """Why a run of this cell must not start, or "": a key that limits the worker and would do nothing, a
    misspelt key, or a task text that cannot be passed. A finished folder can still be read."""
    name = cell["harness"]
    if _shipped(spec, name):
        for key in sorted(set(cell) - set(CELL_KEYS)):
            near = _near_key(key)
            if near in LIMIT_KEYS:
                return f"{key!r} is not a cell key, so it would do nothing; did you mean {near!r}?"
    mode, args = cell.get("permission_mode"), cell.get("permission_args")
    _need(mode is None or isinstance(mode, str), f"cell {cell['id']}: permission_mode must be a string")
    _need(args is None or isinstance(args, list) and all(isinstance(a, str) for a in args),
          f"cell {cell['id']}: permission_args must be a list of strings")
    for key, value in (("permission_mode", mode), ("permission_args", args)):
        if value in (None, "", "bypassPermissions") or takes(spec, cell, key):   # full approval is what it gets
            continue
        if name in (spec.get("adapters") or {}):
            return (f"[adapters.{name}] has no place for {key}, so it would not limit the worker; put the options "
                    "in execute or in the cell's args")
        other, example = (("permission_mode", 'for example "plan"') if key == "permission_args" else
                          ("permission_args", "a list of its own options"))
        return (f"{name} does not take {key}, so the worker would get full approval; for {name} set {other} "
                f"({example}), or remove the key")
    asked = getattr(harness_for(spec, name), "prompt_argument", None)
    problem = asked and asked(spec["task"]["prompt_text"], cell["args"])
    if problem and problem[0] == "code":
        return problem[1]
    if problem and problem[0] == "long":
        return f'{problem[1]}; set prompt_via = "stdin" or use {{prompt_file}} in [adapters.{name}]'
    return ""


def _worker_command(spec, cell):
    """What decides the command a cell's worker is started with, without what its agent does not take."""
    harness = harness_for(spec, cell["harness"])
    def given(key, default=None):
        value = cell.get(key) if takes(spec, cell, key) else None
        return default if value is None or value == "" else value
    runner = cell.get("runner") or spec.get("runner") or "local"
    clean = environment_for(spec, cell) or getattr(harness, "clean_supported", False)
    return json.dumps([cell["harness"], given("model"), given("effort"), given("permission_mode", "bypassPermissions"),
                       given("permission_args"), cell["config"] if clean else None, cell["args"],
                       {**spec["env"], **{k: str(v) for k, v in (cell.get("env") or {}).items()}},
                       cell.get("auth") or harness.default_auth, {"type": runner} if isinstance(runner, str) else runner,
                       cell["environment"], cell["agent_configuration"], cell["shell_startup"],
                       # an agent of a plugin may read keys of its own
                       None if _shipped(spec, cell["harness"]) else {k: v for k, v in cell.items() if k not in CELL_KEYS}],
                      sort_keys=True, default=str)


def cell_warnings(spec, plan):
    """Cell settings that change nothing: a key the agent does not take, an unknown key, cells that start the
    same command, and a task text that a declared agent may read as an option."""
    planned = {c["id"] for c, _ in plan}
    cells, out = [c for c in spec["cells"] if c["id"] in planned], []

    def named(ids):
        return f"{'cells' if len(ids) > 1 else 'cell'} {', '.join(ids)}"

    ignored, unknown, options, same = {}, {}, {}, {}
    for c in cells:
        name = c["harness"]
        for key in ("model", "effort"):
            if c.get(key) and not takes(spec, c, key):
                ignored.setdefault((key, name), []).append(c["id"])
        if _shipped(spec, name):
            for key in sorted(k for k in set(c) - set(CELL_KEYS)
                              if not any(_misspelt(k, want) for want in ("environment", "agent_configuration", "runner"))):
                unknown.setdefault(key, []).append(c["id"])
        asked = getattr(harness_for(spec, name), "prompt_argument", None)
        problem = asked and asked(spec["task"]["prompt_text"], c["args"])
        if problem and problem[0] == "option":
            options.setdefault((name, problem[1]), []).append(c["id"])
        same.setdefault(_worker_command(spec, c), []).append(c)
    for (key, name), ids in ignored.items():
        why = f"[adapters.{name}] has no {key}_args" if name in (spec.get("adapters") or {}) else f"{name} takes no {key} setting"
        out.append(f"{key} has no effect in {named(ids)}: {why}")
    for key, ids in unknown.items():
        near = _near_key(key)
        out.append(f"{key!r} in {named(ids)} is not a cell key that ajx knows, so it has no effect"
                   + (f"; did you mean {near!r}?" if near else ""))
    for (name, problem), ids in options.items():
        out.append(f'{named(ids)}: {problem}; give it the text another way in [adapters.{name}]: prompt_via = "stdin" without '
                   "{prompt}, or {prompt_file}")
    for group in same.values():
        if len(group) > 1:
            keys = [k for k in ("model", "effort", "config") if len({str(c.get(k) or "") for c in group}) > 1]
            why = f" ({' and '.join(keys)} {'differ' if len(keys) > 1 else 'differs'}, and {group[0]['harness']} does not take that)" if keys else ""
            out.append(f"{named([c['id'] for c in group])} start the same command{why}: a difference between their "
                       "results is chance, not a setting")
    return out + _text_warnings(spec, plan) + _key_warning(spec, plan)


_ENV_TEXT = re.compile(r"\$(?:\{([A-Za-z_]\w*)\}|([A-Za-z]\w*|_\w+))", re.A)
# A shell reads these again and fills them in then; of CODEX_HOME ajx does it.
_FILLED_LATER = re.compile(r"BASH_ENV|ENV|PS[0-4]|LESSOPEN|LESSCLOSE|(?:\w*_)?(?:COMMAND|CMD|EDITOR)|VISUAL|\w*PAGER|CODEX_HOME", re.A)
# ajx or the agent sets, drops or moves these: a line that is left out does not leave the shell's value there.
_NOT_AS_IN_SHELL = re.compile(r"GIT_|CLAUDE|AJX_|COMPOSE_PROJECT_NAME$|ZDOTDIR$|PWD$|(?:BASH_)?ENV$")


def _text_warnings(spec, plan):
    """Values under [env] with a variable that a person expects to be filled in, as under [auth]: the worker gets the text."""
    isolated = spec["trial"].get("cache") == "isolated"   # ajx sets the cache folders
    known, said = {*os.environ, *env_refs(json.dumps(spec.get("auth"), default=str))}, {}
    for cell in {c["id"]: c for c, _ in plan}.values():
        auth, inside, own = auth_for(spec, cell), environment_for(spec, cell), cell.get("env") or {}
        filled = auth.env()
        for name, value in sorted({**spec["env"], **{k: str(v) for k, v in own.items()}}.items()):
            whole = value in (f"${name}", f"${{{name}}}")
            refs = {m[0]: m[1] or m[2] for m in _ENV_TEXT.finditer(value)
                    if (m[1] or m[2]) in known and value[max(m.start() - 1, 0):m.start()] not in ("\\", "$")}
            if not refs or name in filled or isolated and name in CACHE_VARS or _FILLED_LATER.fullmatch(name) and not whole:
                continue
            braced = ", ".join(dict.fromkeys(f"${{{ref}}}" for ref in refs.values()))
            # Written in the trial, these two mean the login alone: a key of the shell would pay no more.
            kind = "inherit" if auth.plugin_name in ("cursor-login", "github-login") and not auth.named else auth.plugin_name
            place = (f"[auth.{auth.profile}]" if auth.profile in (spec.get("auth") or {}) else
                     f'a table of its own such as [auth.mine], with type = "{kind}", and auth = "mine" in the cell')
            cure = f"Set {name} in the env of {place}: there ajx fills in {braced}"
            # One that this agent signs in with: named in the table, it would pay in place of what pays today (payers.py).
            if signs := signs_in(auth, name):
                cure = (f"Named in an [auth.*] table, {name} can be what the agent signs in with, in place of another sign-in. When only the task "
                        f"needs it, set it under another name, such as TASK_{name}, in the env of {place}, and set {name} from that in the "
                        "commands that need it")
            if (inside or runner_type(spec, cell) == "docker") and {"HOME", "PATH", "PWD", "TMPDIR", "USER", "SHELL"} & set(refs.values()):
                cure = "Write the value itself: the place where the agent runs has another one than your shell"
            elif (whole and not inside and runner_type(spec, cell) == "local" and name in os.environ
                  and not (name in own and name in spec["env"])
                  and name not in (getattr(auth, "required_env", None) or ())   # left out, it is not named: another credential can come first
                  and not _NOT_AS_IN_SHELL.match(name)
                  and not env_name_matches(name, auth.unset()) and name not in withheld(auth, spec, cell, auth.env())):
                cure = (f"Leave the line out: on this machine the agent and the checks get {name} from your shell. The agent can sign in "
                        "with it, as it can without this line; named in an [auth.*] table, it can do so in place of another sign-in") if signs else (   # ajx knows these names, and hides their values
                         f"{cure}. Or leave the line out: on this machine the agent and the checks get {name} from your shell"
                         + ("" if name in ((getattr(auth, "conf", None) or {}).get("required_env") or ()) else
                            ". But ajx hides only what the trial gives, so its value can then be shown"))
            said.setdefault(f"{name} in {'its env' if name in own else '[env]'} is taken as written, so the agent and the checks get the text "
                            f"{', '.join(refs)}, not the value. {cure}", []).append(cell["id"])
    return [f"{'cells' if len(ids) > 1 else 'cell'} {', '.join(ids)}: {text}" for text, ids in said.items()]


def account_warnings(spec, plan):
    """Cells whose args reach the worker and not the call that resumes its session for its own account of the work. An
    [adapters.*] agent passes them on, copilot-cli has no such call, and of a plugin ajx cannot tell."""
    lost = {}
    for cell, _ in plan:
        name, harness = cell["harness"], harness_for(spec, cell["harness"])
        if name not in (spec.get("adapters") or {}) and _shipped(spec, name) and harness.can_resume and harness.takes and cell["args"]:
            auth = auth_for(spec, cell)
            lost.setdefault((auth.profile, auth.plugin_name), {})[cell["id"]] = None
    return [
            f"cell{'s' if len(ids) > 1 else ''} {', '.join(ids)}: args go to the worker only, not to the call in which the agent then tells how "
            'the work went: a model, provider or account that they choose does not hold there. Write a model as model = "..." in the cell, and options '
            f'that choose a provider or an account as args = [...] in [auth.{profile}] (type = "{kind}"): each cell and reporter with that '
            "auth gets those" for (profile, kind), ids in lost.items()]


def check_warnings(spec):
    """Success checks that cannot judge a run: the trial loads and runs, but its result says nothing about the task."""
    if not spec["verify"]:
        return ["the trial has no success check, so no run can be verified and ajx ci can never end passed: "
                f"add a [[verify]] check of the requested outcome to {spec['path']}"]
    # A check that expects another exit code or reads the output can fail.
    out = [never_fails_warning(c["run"]) for c in spec["verify"]
           if c["type"] == "shell" and not c.get("expect_exit") and not c.get("expect_stdout") and never_fails(c["run"])]
    for c in spec["verify"]:
        if c["type"] == "shell" and not c.get("allow_auth_errors"):
            hidden = erroroutput.error_output(c["run"], bool(c.get("expect_exit")))[1]
            if hidden:
                out.append(erroroutput.hidden_errors_warning(c["name"], hidden))
    return out


def shell_warnings(spec, plan):
    """Commands that can fail unseen, and checks whose program is not on this machine now."""
    paths = []
    for cell, _ in plan:
        path = os.environ.get("PATH", "")  # an environment profile's checks use that of ajx
        if not environment_for(spec, cell):
            path = worker_env(spec, cell, auth_for(spec, cell)).get("PATH") or path
        paths.append(path)
    return shellchecks.lost_failure_warnings(spec) + shellchecks.missing_program_warnings(spec, paths)


def lifetime_warnings(spec, plan):
    """Each container environment of the plan that can end before its attempt does: the worker's time limit and the
    narration after it need the container, and checks inside it do too."""
    worker = int(spec["trial"]["timeout_seconds"])
    need, out = worker + int(spec["trial"]["narrate_timeout_seconds"]), []
    for cell, _ in plan:
        profile = environment_for(spec, cell) or {}
        life = (profile.get("limits") or {}).get("lifetime_seconds") or 0
        if profile.get("backend") == "container" and life < min(need, 86400):
            out.append(f"the container of environment {profile['id']!r} ends after {life} seconds (lifetime_seconds), and the "
                       f"worker may take {worker} of them (timeout_seconds): a check inside it, the cleanup or the narration "
                       f"can come too late. Set lifetime_seconds to {min(need + 600, 86400)} or more")
    return list(dict.fromkeys(out))


_HERE_URL = re.compile(r"(?i)^[^:/]+://(?:[^/@]*@)?(?:localhost|127(?:\.\d+){3}|0\.0\.0\.0|\[::1?\])(?::([^/?#]*))?(?:[/?#]|$)")


def http_check_warnings(spec, plan):
    """Each http check that asks this machine by a local address for a planned worker that lives in a container: no
    port of such a container is open here. Silent when a setup command on this machine names the port, for the
    server can then be here."""
    cells = sorted({c["id"] for c, _ in plan if (environment_for(spec, c) or {}).get("backend") == "container"})
    out = []
    for check in spec["verify"] if cells else ():
        found = _HERE_URL.match(str(check.get("url") or "")) if check["type"] == "http" else None
        if not found or any(cmd.get("location") == "host" and (found[1] or "") in cmd["run"] for cmd in spec["setup"]):
            continue
        out.append(f"the http check {check['name']!r} asks {check['url']} on this machine, but the worker of "
                   f"{'cells' if len(cells) > 1 else 'cell'} {', '.join(cells)} is in a container, and no port of it is open "
                   "here: a server inside it is never reached, so right work counts as wrong. Ask from inside: "
                   f"type = \"shell\", location = \"environment\", run = \"curl -fsS {check['url']}\" (with a program that "
                   "the image has)")
    return out


# The addresses of this machine in a shell command, with the port: localhost:3000, 127.0.0.1 3000,
# /dev/tcp/localhost/3000, and https://localhost without one.
_LOCAL_PORT = re.compile(
    r"(?:\blocalhost|\b127\.\d+\.\d+\.\d+|\b0\.0\.0\.0|\[::1?\])(?::|\s+)(\d{1,5})\b"
    r"|/dev/tcp/(?:localhost|127\.\d+\.\d+\.\d+|::1)/(\d{1,5})\b"
    r"""|(https?)://(?:[^\s/@'"]*@)?(?:localhost|127\.\d+\.\d+\.\d+|\[::1\])(?:$|[^\w.:-])""", re.I | re.A)
_PLAIN_ASK = re.compile(r"""^\s*(?:curl|wget)(?:\s+-[\w-]+(?:[= ](?:'[^']*'|[\w./][\w./-]*))?)*\s+['"]?((?:https?://)?[^\s'"|;&<>()$`]+)['"]?\s*(?:\|[^|;&\n]+)*\s*\Z""",
                        re.A)
_ELSEWHERE = re.compile(r"\s-x|proxy|--resolve|--connect-to|--unix-socket")


def local_ports(command):
    """The ports of this machine that a shell command or an address names.
    shortcut: only an address in the text itself is read. A port in a script, a variable or an option (--port 3000)
    is not seen."""
    ports = [int(one or two or {"http": 80, "https": 443}[scheme.lower()]) for one, two, scheme in _LOCAL_PORT.findall(command)]
    return [port for port in dict.fromkeys(ports) if 0 < port < 65536]


def only_asks(command, port):
    """Whether the command is one plain `curl ADDRESS` or wget, with what reads its answer (`| grep x`), and the address
    has this port of this machine. Anything more can ask another server, or none."""
    plain = _PLAIN_ASK.search(command)
    return bool(plain) and not _ELSEWHERE.search(command) and port in local_ports(plain[1])


_COMMAND_PARTS = re.compile(r"&&|\|\||[;|\n]")
_PART_START = re.compile(r"""\s*(?:(?:(?:then|else|do|time|exec)\s|[({]|(?:if|elif|while|until)\s+!?)\s*|\w+=(?:'[^']*'|"[^"]*"|[^\s'"])*(?:\s+|$))*""", re.A)
_ONLY_WRITES = re.compile(r"!|(?:echo|printf|export|set|cat|tee|sed)(?:\s|$)", re.A)
_ONE_ADDRESS = re.compile(r"127\.\d+\.\d+\.\d+|::1", re.A)


def asks_port(command, port):
    """Whether a command looks for what answers on this port of this machine (`nc -z`, `curl`, `if ! curl ...`). One
    that only writes the address down (`echo URL=http://localhost:3000 > .env`, `cat > .env <<E`), or wants nobody there
    (`! curl ...`), does not."""
    head, here, _ = command.partition("<<")
    if here:  # `cat > .env <<E` writes, `python3 - <<E` can ask
        last = _COMMAND_PARTS.split(head)[-1]
        return not _ONLY_WRITES.match(last[_PART_START.match(last).end():]) and port in local_ports(command)
    for part in _COMMAND_PARTS.split(command):
        rest = part[_PART_START.match(part).end():]
        if port in local_ports(rest) and (not _ONLY_WRITES.match(rest) or "/dev/tcp/" in rest):
            return True
    return False


def port_address(command, port):
    """The one address, 127.0.0.1 or ::1, at which a command names this port; "" when it says localhost, or more than one."""
    found = set()
    for match in _LOCAL_PORT.finditer(command):
        text = match[0]
        if port in local_ports(text):
            address = _ONE_ADDRESS.search(text)
            found.add("" if not address or "localhost" in text.lower() else address[0])
    return found.pop() if len(found) == 1 else ""


def port_warnings(spec, plan):
    """The checks that another attempt's server can answer when attempts run at once."""
    parallel = int(spec["trial"].get("parallel") or 1)
    names = [repr(c["name"]) for c in spec["verify"]
             if (c["type"] == "http" and (local_ports(c["url"]) or c["url"].startswith("${")))
             or (c["type"] == "shell" and c.get("location") != "environment" and local_ports(c["run"]))]
    if parallel < 2 or len(plan) < 2 or not names:
        return []
    word, asks, verdict = ("checks", "ask", "their verdict") if len(names) > 1 else ("check", "asks", "its verdict")
    return [f"parallel = {parallel}, and the {word} {', '.join(names)} {asks} the same address in every attempt: the server of "
            f"another attempt can answer, and {verdict} is then wrong. Set parallel = 1 under [trial], unless [[setup]] starts "
            "one server for all of them"]


def shares_home(spec, cell):
    """A cell whose attempts all use the same home folder: the caller's, or on the far side of a wrapper that of the
    account there. The docker runner's worker has the container's."""
    return not environment_for(spec, cell) and runner_type(spec, cell) != "docker"


SHARED_HOME_RESULT = (
    "These attempts are not independent of each other: they used the same home folder, so one can have found a tool or "
    "a setting that an earlier one installed there. An environment profile gives each attempt a home of its own.")


def shared_home_notes(spec, plan):
    """Attempts can find what an earlier one installed."""
    shared = sum(shares_home(spec, cell) for cell, _ in plan)
    if shared < 2:
        return []
    return [f"{shared} attempts use the same home folder: what one installs there (a tool in ~/.local/bin, a setting) "
            "the next one finds, so it can pass or be faster for that reason. For a home per attempt, give the cells an "
            "[environments.<name>] profile (ajx docs environments)"]


# Programs that say the same about the workspace, or about an address elsewhere, on this machine as in the container.
_SAME_ON_BOTH_SIDES = frozenset("test [ [[ grep cat ls head tail wc sort uniq cut diff cmp cd echo printf true curl wget : false exit set".split())
_OWN_TO_A_SIDE = re.compile(r"(?:\blocalhost|\b127\.[0-9.]+|\b0\.0\.0\.0|::1\]?)[:/]|\$\{?HOME\b|~/", re.A)  # each side has its own, whatever program asks for it


def file_check_notes(spec):
    """Each file check on a [name] that the starting files pass already by another file."""
    from .builtin.generic import FileExistsCheck
    return [note for check in spec["verify"] if (note := FileExistsCheck.read_as_set(spec, check))]


def check_place_notes(spec, plan):
    """One line for the shell checks that run on this machine because the trial file does not say where, while a
    [[setup]] prepares the project in a container: what it makes there (a .venv, a build folder) may not work here.
    shortcut: programs are known by name only; a check whose every program is in _SAME_ON_BOTH_SIDES is not named."""
    cells = sorted({c["id"] for c, _ in plan if (environment_for(spec, c) or {}).get("backend") == "container"})
    checks = [repr(str(c["name"])) for c, written in zip(spec["verify"], spec["_verify_as_written"]) if c["type"] == "shell" and "location" not in written
              and (_OWN_TO_A_SIDE.search(c["run"]) or any(p.words and p.words[0] not in _SAME_ON_BOTH_SIDES for p in erroroutput.command_parts(c["run"])))]
    if not cells or not checks or not any(cmd["location"] == "environment" for cmd in spec["setup"]):
        return []
    return [f"on this machine, not in the container, run these checks: {', '.join(checks)}. But [[setup]] prepares the project in the "
            f"container ({', '.join(cells)}), and what it makes there, such as a .venv or a build folder, may not work here: right work "
            'can fail, and wrong work can pass. To check in the container, write location = "environment" in the [[verify]]. If this '
            'machine is right, write location = "host", and this line is gone']


def run_as_you():
    """The setting that makes a container's worker use the caller's ids."""
    return f'"--user", "{os.getuid()}:{os.getgid()}" in args'


def docker_user(args):
    """The user that the runner's own arguments choose, "" when they leave it to the image."""
    user = ""
    for i, arg in enumerate(args):
        if arg in ("--user", "-u") and i + 1 < len(args):
            user = args[i + 1]
        elif arg.startswith("--user="):
            user = arg[len("--user="):]
        elif arg.startswith("-u") and len(arg) > 2:
            user = arg[2:].removeprefix("=")
    return user


def run_plan(spec, only_cells=None):
    """Interleaved, seeded order: every cell once for rep 1 (shuffled), then rep 2, ...
    `only_cells` may name a cell or the id of a `models = [...]` group."""
    known = {c["id"] for c in spec["cells"]} | {c["group"] for c in spec["cells"] if c.get("group")}
    unknown = [c for c in (only_cells or []) if c not in known]
    _need(not unknown, f"unknown cell id(s) {unknown}; cells are {sorted(known)}")
    cells = [c for c in spec["cells"] if not only_cells or c["id"] in only_cells or c.get("group") in only_cells]
    rng = random.Random(int(spec["trial"]["order_seed"]))
    plan = []
    for rep in range(1, int(spec["trial"]["repetitions"]) + 1):
        order = list(cells)
        rng.shuffle(order)
        plan += [(c, rep) for c in order]
    return plan


# The fixture copy. task.fixture_dir is copied into every fresh workspace, and a trial may live inside its
# own fixture (`ajx init trials/x --fixture .`). The folders ajx itself writes are then inside the fixture
# too, and a copy that took them along would hold every earlier attempt, grow with each run and show one
# attempt the reports of another. So the copy leaves ajx's own folders out, and refuses the two layouts that
# cannot be copied at all: a fixture that is one of ajx's folders, and a link that leads back to a folder
# that holds it.
#
# ajx's own folders are: this trial's output folder, workspace root and temp folder; the ajx-reports folder
# beside trial.toml; any folder named .ajx-console (a console's state, with its page key) or .ajx-workspaces
# (the workspaces of a console demo); and any output
# folder of a trial that is itself inside the fixture (another trial of the same repo, an earlier
# `ajx ci --output`), known by its matrix-plan.json. After `mv` or `cp -a` of the project the path in a plan is an
# old one, and `git clean` takes the plan alone: so an attempt's folder and each report file are ajx's too, wherever
# they lie, known by what is in them. Nothing else around them is. Folders named __pycache__ are left out too: Python
# rebuilds them, and it writes them beside a trial's plugins and checks while a run is going.
# Only what git tracks in them is brought afterwards (owncopy.tracked_caches), and does not count in the plan id.
#
# One of these folders can be the person's: reports/ with their template.html was there before the trial. What git
# tracks in it and ajx did not write is copied (_brought_from); left_out_notes names the rest of their files.
#
# The plan id (console.plan_info) covers what is copied, by this same rule.

def _inside(path, folder):
    """Whether path is folder or below it. Both are resolved paths."""
    return path == folder or path.startswith(folder.rstrip(os.sep) + os.sep)


def _own_folders(spec):
    """The folders ajx writes for this trial, resolved: the output folder, the default report folder and the
    console's state folder beside the trial file, the workspace root and the temp folder."""
    base = Path(spec.get("path") or ".").parent
    return (os.path.realpath(spec["trial"]["output_dir"]), os.path.realpath(base / "ajx-reports"),
            str((base / ".ajx-console").resolve()), str(Path(spec["trial"]["workspace_root"]).resolve()),
            # As the Go CLI's os.TempDir(): TMPDIR or /tmp, with no probing of other folders.
            str(Path(os.environ.get("TMPDIR") or "/tmp").resolve()))


def _output_of_trial_in(folder, fixture):
    """Whether folder is the output folder of a trial whose trial.toml is inside the fixture: ajx's own
    reports, not the person's files. An output folder kept as data (its trial is elsewhere) is the person's."""
    path = os.path.join(folder, "matrix-plan.json")
    try:
        # ajx writes a small regular file; a pipe or a huge file of that name is not one of its plans.
        info = os.stat(path)
        if not stat.S_ISREG(info.st_mode) or info.st_size > _MAX_PLAN_BYTES:
            return False
        with open(path, encoding="utf-8", errors="replace") as handle:   # Go reads past a bad byte too
            plan = json.load(handle, parse_constant=_not_json)   # NaN and Infinity are not JSON; Go refuses them
    except (OSError, ValueError, RecursionError):
        return False
    trial = plan.get("trial_file") if isinstance(plan, dict) else None
    # ajx records the full path.
    return isinstance(trial, str) and os.path.isabs(trial) and (_inside(str(Path(trial).resolve()), fixture) or _still_written(folder, fixture))


def _still_written(folder, fixture):
    """The project has another name than the plan in folder says, but folder and the trial lie in it where they lay; or the trial,
    seen from folder where it was, writes to folder."""
    plan = _plan_in(folder)
    made, trial, lay = plan.get("output_dir", ""), plan.get("trial_file", ""), folder.removeprefix(fixture)
    before = made.removesuffix(lay)
    if made.endswith(lay) and made != folder and _inside(trial, before) and os.path.isfile(fixture + trial[len(before):]):
        return True
    if not made or not os.path.isabs(trial) or not os.path.isabs(made):
        return False
    trial = os.path.normpath(os.path.join(folder, os.path.relpath(trial, made)))
    with contextlib.suppress(OSError, ValueError, KeyError, TypeError, RecursionError), open(trial, "rb") as handle:
        return os.path.realpath(os.path.join(os.path.dirname(trial), tomllib.load(handle)["trial"]["output_dir"])) == folder
    return False


def is_attempt(folder):
    """Whether it is the folder of an attempt, wherever it lies. The state.json of another tool is none."""
    from .kept_reports import attempt_in   # they import this module
    from .owncopy import small_text
    return os.path.isfile(folder + "/execute.raw.jsonl") or '"stages"' in small_text(folder + "/state.json") and bool((attempt_in(folder) or {}).get("stages"))


# What ajx writes in its files, v1.2.3 too; "": no person has a file of that name. A run.json or a report.html can be the person's.
_AJX_MARKS = {
    "run.json": '"journey_provenance"', "verify.json": '"checks_with_auth_errors"', "environment.json": '"caller_env_names"', "asks.json": '"extraction_status"',
    "measurements.json": '"phase_measurements"', "report.html": ": product asks</title>", "pretty-journey.html": ": agent journey</title>", "journey.html": ": agent journey</title>",
    "asks.md": "Task outcome declared by the agent", "digest.md": "generated by ajx", "digest.narrator.md": "generated by ajx", "journey.md": "<!-- provenance: ", "events.jsonl": '"input_raw"',
    "matrix-plan.json": '"task_prompt_sha256"', "matrix.json": '"configuration_note"', "matrix.md": "\n\nTask prompt sha256 `", "index.html": "<small>Agent Journey Experience</small>", "clusters.json": '"timed_out"',
    **dict.fromkeys(("telemetry.execute.json", "telemetry.narrate.json", "narrate.raw.jsonl", "reconstruct.raw.jsonl", "extract.raw.jsonl", "synthesize.raw.jsonl", "execute.stderr.txt", "synthesize.stderr.txt"), ""),
    "ci-summary.md": "## AJX: ", "ci-result.json": '"name": "ajx"', "junit.xml": 'name="ajx.', "ci-doctor.txt": " (ajx ", "input-files.json": '"ajx_files"', ".lock": '"started"'}

_ASIDE = re.compile(r"\.earlier(?:-[0-9]+)?\.")   # util.write_page


def _ajx_file(path):
    mark = _AJX_MARKS.get(_ASIDE.sub(".", os.path.basename(path)))
    if mark is None or not os.path.isfile(path):
        return False
    from .owncopy import small_text   # it imports this module
    text = small_text(path)
    words = mark.split()   # git and tools write a file with other blanks and line ends; most files of a person do not have even the longest word
    return max(words, key=len, default="") in text and "".join(words) in "".join(text.split())


# The names in the folder of an attempt beside OWN_FILES and NO_NOTE.
_ATTEMPT_NAME = re.compile(r"workspace(?:\.previous-[0-9]+)?|harness-config|agent-home|host-environment|environment-docker-.*|.*\.reporter|.*\.process\.json|.*\.earlier(?:-[0-9]+)?\.(?:html|md|txt)")


def ajx_made(path):
    """Whether it is a report file of ajx, what ajx made in the folder of an attempt, or such a folder with nothing else in it. A
    person can keep files of their own beside all of these."""
    from .kept_reports import OWN_FILES   # they import this module
    from .project_files import NO_NOTE
    if is_attempt(path):
        try:
            return all(not is_attempt(f"{path}/{name}") and ajx_made(f"{path}/{name}") for name in os.listdir(path))
        except OSError:
            return False
    folder, name = os.path.split(path)
    if name == ".gitignore":   # the first file in a new output folder: another trial can have made no more so far
        return ignore_marked(folder)
    return _ajx_file(path) or bool(name in OWN_FILES or NO_NOTE.match(name) or _ATTEMPT_NAME.fullmatch(name)) and is_attempt(folder)


_MAX_PLAN_BYTES = 16 << 20


def _not_json(name):
    raise ValueError(f"{name} is not JSON")


def _own_above(real, fixture, brought, part):
    """Whether a link's target is inside a console's state folder, a demo's workspaces or the output folder
    of a trial in the fixture. The walk itself never enters those; only a link can lead into the middle of one. The
    folders that hold the fixture do not count: a fixture inside such a folder is the person's choice. Nor does
    what is brought from such a folder."""
    folder = os.path.dirname(real)
    while folder != os.path.dirname(folder) and not _inside(fixture, folder):
        if os.path.basename(folder) in (".ajx-console", ".ajx-workspaces") or _output_of_trial_in(folder, fixture) and not brought(folder, real) or ajx_made(folder) and part(folder):
            return True
        folder = os.path.dirname(folder)
    return False


def location_problem(raw, spec, cell):
    """Names a command whose written location = "environment" a cell without an environment profile
    cannot give: a docker or wrapper runner starts the worker elsewhere and trial commands on the host.
    With the local runner both run in the same place. A location that is not written is no request."""
    runner = cell.get("runner") or spec.get("runner") or "local"
    kind = runner if isinstance(runner, str) else runner.get("type", "local")
    if kind == "local":
        return ""
    for key in ("setup", "preflight", "verify", "teardown"):
        for i, item in enumerate(raw.get(key) or []):
            if item.get("location") == "environment":
                return (f'{key}[{i}].location = "environment" needs an environment profile; with the {kind} runner '
                        f'ajx runs this command on the host. Write location = "host" to run it there, or give the '
                        f'cell an [environments.NAME] profile in place of the runner')
    return ""


def fixture_problem(spec, copying=False):
    """Names the setting to change when task.fixture_dir is itself the trial's output folder or workspace
    root; "" when the trial has no such fault. It reads no folder and depends on the trial file alone, so
    every command can ask. `copying`: for a command that copies the fixture, the temp folder of this
    process counts too."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return ""
    fixture = str(Path(fixture).resolve())
    output, _, _, workspaces, temp = _own_folders(spec)
    if not copying:
        temp = ""
    if fixture == output:
        return (f"task.fixture_dir and trial.output_dir are the same folder ({fixture}): reports would be written "
                "into the files every workspace starts from; set trial.output_dir to another folder")
    if fixture == workspaces:
        return (f"task.fixture_dir and trial.workspace_root are the same folder ({fixture}): workspaces would be "
                "made inside the files they are copied from; set trial.workspace_root to another folder")
    if fixture == temp:
        return (f"task.fixture_dir is the temp folder ({fixture}): ajx keeps its own temporary files there; "
                "set TMPDIR to another folder, or task.fixture_dir to a folder inside it")
    return ""


def _fixture_rule(spec, fixture, dst=None):
    """The one rule for what a copy of the resolved fixture leaves out: ajx's own folders when they are
    inside the fixture or a link in it leads to them or into them, Python's caches, Nx's record of the daemon
    that runs for the person (nx in the copy would ask that one, and `nx reset` end it), what Mill builds (its
    notes name the person's folder in full, and a build in the copy would remove the classes there),
    Gradle's configuration cache (gradle_cache), the links that Bazel makes, and dst, the copy's own target. Returns (left_out, ignore, shared): left_out takes the resolved path of a folder or of a link's
    target, and whether it is a link's; ignore is the function shutil.copytree calls; shared are the folders that ajx writes to,
    as they were met, with what is brought from each."""
    output, reports, console, workspaces, temp = _own_folders(spec)
    # A fixture inside the first three (an archived workspace used as the next starting point) is the
    # person's choice and is copied whole. The shared folders are left out whole only where the fixture holds
    # them. A link to one of them is left out; a link to the person's folder in one of them (/tmp/data) is
    # followed.
    own = [d for d in (output, reports, console) if not _inside(fixture, d)]
    own += [d for d in (workspaces, temp) if _inside(d, fixture)]
    outside, shared = [d for d in (workspaces, temp) if not _inside(d, fixture)], {}
    if dst:
        own.append(str(Path(dst).resolve()))
    if (copies := kept.home()) and not _inside(fixture, copies):   # what ajx keeps of the person's files
        own.append(copies)

    from .kept_reports import attempt_in   # they import this module
    from .owncopy import tracked

    first = functools.cache(lambda: _started_with(spec))

    def brought(root, real):
        if root not in shared:
            shared[root] = _brought_from(spec, root, first)
        return real in shared[root]

    def around(real):
        """Whether it lies in one of these folders, and is brought from it."""
        known, folder = False, real
        while shared:
            if folder in shared:
                known = True
                if real not in shared[folder]:
                    return True, False
            if folder in (fixture, os.path.dirname(folder)):
                break
            folder = os.path.dirname(folder)
        return known, known

    below = functools.cache(lambda folder: _in_git_below(folder) if _inside(folder, fixture) else set())   # with attempts or their files

    def part(real):
        """An attempt, or a file of one, that lies where no trial writes, is left out: git does not track it."""
        known, inside = around(real)
        if known:
            return not inside
        top = os.path.dirname(real)
        if _inside(os.path.dirname(top), fixture) and not os.path.lexists(top + "/.git"):   # one question to git for all attempts beside each other
            top = os.path.dirname(top)
        files = below(top)
        shared[real] = {path for path in files if _inside(path, real)} if real in files and os.path.isdir(real) else files & {real}
        return not shared[real]

    # The task is about these reports: the trial lies elsewhere and names the folder that holds them and nothing else.
    chosen = not _inside(os.path.realpath(spec.get("path") or "."), fixture) and any(
        ajx_made(str(path)) for glob in ("matrix-plan.json", "state.json", "report.html", "*/report.html", "runs/*/state.json") for path in Path(fixture).glob(glob)) and not _not_by_ajx(spec, fixture)
    near = tuple(f"{d.rstrip('/')}/" for d in own)

    runs = kept.store(output).linked_runs()

    def in_own(real):
        if runs and real.startswith(f"{runs}/") and attempt_in(f"{runs}/{real[len(runs) + 1:].partition('/')[0]}") is not None:
            return True
        return ((shared or f"{real}/".startswith(near)) and any(_inside(real, d) and not (d in (output, reports, workspaces) and brought(d, real)) for d in own)
                or around(real) == (True, False))   # of another trial

    def left_out(real, link):
        return (in_own(real) or real in outside or link and _own_above(real, fixture, brought, part)
                or os.path.basename(real) in (".ajx-console", ".ajx-workspaces", "__pycache__")
                or os.path.basename(real) == "d" and os.path.isfile(os.path.join(real, "server-process.json"))
                or mill_output(real) or gradle_cache(real) and not tracked(real)
                or _output_of_trial_in(real, fixture) and not brought(real, real)
                or not chosen and ajx_made(real) and part(real))

    at = {}

    def ignore(folder, names):
        if folder not in at:   # a folder is asked about file by file
            at.clear()
            at[folder] = os.path.realpath(folder)
        out = []
        for name in names:
            path = os.path.join(folder, name)
            if in_own(os.path.join(at[folder], name)) or git_lock(path):
                out.append(name)
                continue
            if os.path.isfile(path) and not os.path.islink(path):
                if not chosen and ajx_made(real := os.path.join(at[folder], name)) and part(real):
                    out.append(name)
                continue
            if bazel_link(path) or linked_cache(path) or _special(path):
                out.append(name)
                continue
            link = os.path.islink(path)
            if link or os.path.isdir(path):
                try:
                    real = os.path.realpath(path, strict=True)
                    if left_out(real, link):
                        out.append(name)
                except OSError:
                    pass
        return out

    return left_out, ignore, shared


def _started_with(spec):
    """The files that the attempts of this trial started from, and the folders on the way to them, as input-files.json has them.
    Empty: there is no attempt, or that is not known."""
    from . import inputfiles   # it imports this module
    first, output = set(), _own_folders(spec)[0]
    if not next(Path(output).glob("runs/*/state.json"), None):
        return first
    at = {"fixture": spec["task"].get("fixture_dir") or "/", "trial": Path(spec.get("path") or ".").parent}
    at = {label: inputfiles._key(os.path.realpath(folder)) for label, folder in at.items()}
    asked = None
    with contextlib.suppress(OSError):   # else a copy of it is read
        info = os.stat(f"{output}/{inputfiles.INPUTS_FILE}")
        asked = (output, *at.values(), info.st_size, info.st_mtime_ns)
    if asked in _STARTED_WITH:
        return _STARTED_WITH[asked]
    for label, keys in inputfiles._dict(inputfiles._read(Path(output) / inputfiles.INPUTS_FILE).get("files")).items():
        for path in (f"{at.get(label, '')}/{key}" for key in inputfiles._dict(keys)):
            while path not in first:   # a link to a folder is known by what is in it
                first.add(path)
                path = os.path.dirname(path)
    _STARTED_WITH.clear()
    if asked:
        _STARTED_WITH[asked] = first
    return first


_STARTED_WITH = {}   # one command asks again and again, and the record of a big project takes a while to read


def _brought_from(spec, root, started_with):
    """What the copy takes from root, a folder that ajx writes to: each file that git tracks and ajx did not write, and the
    folders on the way to it. An untracked file can be what ajx printed, so none comes by itself, but for one that the attempts
    of this trial have (_started_with): root was no folder of ajx then, or git tracked it. What git tracks and they have comes also when
    it looks as if ajx wrote it. What came after the first
    attempt is mostly about the attempts (a note, a saved log), and the next one would start from other files: no. Whole
    reports that the person moved and committed are files of the project now, and git would call them deleted. The default
    folder was ajx's from the start."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture or not _inside(root, os.path.realpath(fixture)) or _default_folder(spec, root):   # else no workspace has it, and the trial folder is as before
        return set()
    from . import inputfiles   # they import this module
    from .owncopy import ask_git
    moved, empty, first, files, known = _moved_reports(spec, root), [], started_with(), set(), False
    theirs, trial = _not_by_ajx(spec, root, empty), os.path.realpath(Path(spec.get("path") or ".").parent)
    if not moved and not theirs and inputfiles._key(root) not in first:   # the usual output folder
        return files
    if root == _own_folders(spec)[0] and first:   # else too many to be written down: which came later is not known
        part = "trial" if _inside(root, trial) else "fixture"
        known = isinstance(inputfiles._dict(inputfiles._read(Path(root) / inputfiles.INPUTS_FILE).get("files")).get(part), dict)
    names = [*filter(None, ask_git("/", None, "", "-C", root, "ls-files", "-z")[0].split("\0"))]

    def had(name):   # the record lists the trial folder for the checks: when root holds that folder, no workspace had it
        return inputfiles._key(f"{root}/{name}") in first and not (_inside(trial, root) and _inside(f"{root}/{name}", trial))
    theirs = theirs | set(filter(had, names))
    names += filter(had, theirs)
    for name in names:
        late = known and inputfiles._key(f"{root}/{name}") not in first and not name.endswith(".toml") and not any(map(inputfiles._never_input, name.split("/")))
        if (moved or name in theirs) and os.path.lexists(f"{root}/{name}") and not late:
            while (at := os.path.join(root, name).rstrip("/")) not in files:
                files.add(at)
                name = os.path.dirname(name)
    for name in empty if files else ():   # no answer is in an empty folder, and the first attempt can have had it
        while (at := os.path.join(root, name).rstrip("/")) not in files:
            files.add(at)
            name = os.path.dirname(name)
    return files


_REPEAT = re.compile(r"-r[0-9]+(?:-[0-9a-f]{8})?\Z")   # the second: in replaced/, where one file of an attempt can lie alone


_ARCHIVES = re.compile(r"workspace(?:\..*)?|harness-config|agent-home|\.process-.*", re.S)   # what the archive stage moves in, and a process record in the making


def _own_in(folder):
    """How many files there have a name of OWN_FILES; a person has a .gitignore, too."""
    from .kept_reports import OWN_FILES   # it imports this module
    return sum(os.path.isfile(f"{folder}/{file}") for file in OWN_FILES[1:])


def _looks_like_attempt(folder, own):
    """This folder, with so many of OWN_FILES in it, is an attempt that was put aside or lost its state."""
    return own > 2 or own > 0 and _REPEAT.search(folder) is not None


def no_state(folder):
    """The way out when the state of an attempt is gone: nobody knows whether it ran. The cheap one first."""
    return (f"its state is gone or unreadable. If this attempt never ran, or you do not need it: `rm -r {shlex.quote(str(folder))}`. The other attempts stay, and `ajx run` makes this one. "
            "Or keep the folder as evidence and use a new output folder: all attempts are paid again there")


def attempts_in(out, spec=None):
    """The attempts in the output folder, sorted: the folders in runs/, or links to one, without those of the person (notes, exp-r1,
    .idea). Everything that lists runs/ asks here. spec is the trial, None: the one that the folder has on record."""
    return [path for path in sorted((Path(out) / "runs").iterdir()) if path.is_dir() and not _of_person(out, spec, path.name)]


def _of_person(out, spec, name):
    """This folder in runs/ is no attempt. An attempt that lost its state stays one: it is in the plan, or ajx left something in it."""
    from . import kept_reports, project_files   # they import this module
    folder = f"{out}/runs/{name}"
    if kept_reports.attempt_in(folder) is not None:
        return False
    own = _own_in(folder)
    if os.path.isfile(f"{folder}/state.json"):
        with contextlib.suppress(OSError, ValueError, RecursionError):
            own -= bool(read_json(f"{folder}/state.json"))   # whole, and of another tool
    if _looks_like_attempt(name, own):
        return False
    if not _REPEAT.search(name):
        return True
    try:
        names = os.listdir(folder)
    except OSError:
        return False

    def left(one):
        if one == ".gitignore":
            return ignore_marked(folder)
        return (_ARCHIVES.fullmatch(one) or project_files.TAKES_AWAY.fullmatch(one) or project_files.BEGINS.fullmatch(one) or project_files.NO_NOTE.match(one)
                or kept_reports.HOLDS_SIGN_INS.fullmatch(one) or one.endswith(".process.json"))
    return bool(names) and not any(map(left, names)) and name not in kept_reports.left(out) and name not in (_plan_of(out).get("order") or ()) and not in_plan(out, spec, name)


def _plan_of(out):
    with contextlib.suppress(OSError, ValueError, RecursionError):
        plan = read_json(f"{out}/matrix-plan.json", {})
        if isinstance(plan, dict):
            return {**plan, "order": plan["order"] if isinstance(plan.get("order"), list) else None}
    return {}


def in_plan(out, spec, name):
    """The trial plans this attempt. When its file is gone or has an error, the last run planned it; True when that is not known either."""
    plan = _plan_of(out)
    if spec is None:
        try:
            spec = load(plan["trial_file"], cleanup_only=True)
        except Exception:  # noqa: BLE001 - whatever is wrong with that trial file, it is told elsewhere
            spec = {}
    if "cells" not in spec:
        return plan.get("order") is None or name in plan["order"]
    return name in {f"{c['id']}-r{r}" for c, r in run_plan(spec)}


def _not_by_ajx(spec, root, empty=None):
    """The files in root, a folder that ajx writes to, that ajx did not write. An attempt that was put aside there
    (runs-first/a-r1), or committed in part, is known by what is in the files. empty: gets the empty folders of theirs."""
    from . import inputfiles, kept_reports, project_files   # they import this module
    base = os.path.dirname(_plan_in(root).get("trial_file", ""))
    exported = [os.path.realpath(os.path.join(base, file)) for file in inputfiles._texts(inputfiles._read(Path(root) / inputfiles.INPUTS_FILE).get("ajx_files"))]

    order = _plan_of(root).get("order") or ()

    @functools.cache
    def of_attempt(folder):
        name = os.path.basename(folder)   # the last two: too little is left to tell
        return bool(folder) and (of_attempt(os.path.dirname(folder)) or folder == f"runs/{name}" and is_attempt(f"{root}/{folder}") or ajx_made(f"{root}/{folder}")
                                 or folder == f"runs/{name}" and name in order or folder == f"replaced/{name}" and _REPEAT.search(name) is not None)
    folders = []
    theirs = project_files.not_by_ajx(spec, root, folders)
    if empty is not None:
        empty += [name for name in folders if not of_attempt(name)]
    return {name for name in theirs
            if not of_attempt(os.path.dirname(name)) and not ajx_made(f"{root}/{name}") and not any(_inside(f"{root}/{name}", own) for own in exported)}


def _plan_in(root):
    plan = read_json(f"{root}/matrix-plan.json", {})
    return {key: value for key, value in plan.items() if isinstance(value, str)} if isinstance(plan, dict) else {}


def _default_folder(spec, root):
    """Whether root is the ajx-reports folder beside a trial file, or in it. A trial folder can have another name by now."""
    reports, trial, folder = _own_folders(spec)[1], os.path.basename(_plan_in(root).get("trial_file", "")), root
    while folder != os.path.dirname(folder):
        if folder == reports or os.path.basename(folder) == "ajx-reports" and os.path.isfile(f"{os.path.dirname(folder)}/{trial}"):
            return True
        folder = os.path.dirname(folder)
    return False


def _moved_reports(spec, root):
    """Whether root holds reports of a trial that no trial writes to there any more."""
    made, trial = _plan_in(root).get("output_dir"), _plan_in(root).get("trial_file", "")
    if not made or root == _own_folders(spec)[0] or os.path.realpath(made) == root or _still_written(root, os.path.realpath(spec["task"].get("fixture_dir") or "/")):
        return False
    try:   # the folder has another name now, and the trial names it
        with open(trial, "rb") as handle:
            return os.path.realpath(os.path.join(os.path.dirname(trial), tomllib.load(handle)["trial"]["output_dir"])) != root
    except (OSError, ValueError, KeyError, TypeError, RecursionError):
        return True


def _in_git_below(folder):
    """The files below folder that git tracks, and the folders on the way to them."""
    from .owncopy import ask_git   # it imports this module
    files = set()
    for name in filter(None, ask_git("/", None, "", "-C", folder, "ls-files", "-z")[0].split("\0")):
        path = f"{folder}/{name}"
        while path != folder and path not in files:
            files.add(path)
            path = os.path.dirname(path)
    return files


def older_rule(spec, root):
    """Tells of a file below root whether only the rule of ajx has changed since an older one looked: it took reports that lie where
    no trial writes, or that a plan with an old path names, for starting files, and a folder of the person with files such as
    run.json for an attempt."""
    theirs = functools.cache(lambda folder: _not_by_ajx(spec, folder))

    def older(path, there):
        real, own = os.path.realpath(path), False
        at = real
        while os.path.lexists(path) and at != root and _inside(at, root):
            own = own or there and at != real and _looks_like_attempt(at, _own_in(at))
            if not there and ajx_made(at) or at != real and _output_of_trial_in(at, root) and (own if there else real[len(at) + 1:] not in theirs(at)):
                return True
            at = os.path.dirname(at)
        return False
    return older


def mill_output(folder):
    """Whether Mill builds the project beside the folder in it. One that git tracks stays."""
    from .owncopy import tracked   # it imports this module
    return os.path.isfile(folder + "/mill-runner-state.json") and any(
        os.path.isfile(f"{os.path.dirname(folder)}/{name}") for name in ("build.mill", "build.sc", "build.mill.scala", "build.mill.yaml")) and not tracked(folder)


def gradle_cache(folder):
    """Whether Gradle keeps its configuration cache in the folder, with the full paths of the project: a build in a copy that
    has it can work in the person's folder. Gradle makes it anew. One that git tracks stays, for git would call it deleted: waysback.starting_files names it."""
    return os.path.isfile(folder + "/configuration-cache.lock") or folder.endswith("/.gradle/configuration-cache")


def linked_cache(path):
    """Whether path is a link in the place of Gradle's configuration cache. The lock has the name of the folder it leads to then."""
    from .owncopy import listed   # it imports this module
    return os.path.islink(path) and gradle_cache(path) and not listed(path)


# Where bazel-out, bazel-bin, bazel-testlogs and bazel-<project> lead: into the folder where Bazel works for this one project folder.
BAZEL_PLACE = re.compile(r"(/.+)/execroot/[^/]+(?:/bazel-out(?:/[^/]+/(?:bin|testlogs|genfiles))?)?/?")


def bazel_link(path):
    """Whether Bazel made the link path (with --symlink_prefix it has another name). It makes new ones for each folder it
    builds in, but not where a real folder has the name: with a copy of what the link leads to, `./bazel-bin/app` in the
    workspace would run the person's old build."""
    m = BAZEL_PLACE.fullmatch(os.readlink(path)) if os.path.islink(path) else None
    return bool(m) and (os.path.basename(path).startswith("bazel-") or os.path.isfile(m[1] + "/DO_NOT_BUILD_HERE"))


def git_lock(path):
    """path, a file of the starting files, is the lock of a git command that is at work there. In a copy it would stop
    the worker's git for ever."""
    folder = path
    while path.endswith(".lock") and folder != os.path.dirname(folder):
        folder = os.path.dirname(folder)
        if os.path.basename(folder) == ".git":
            return os.path.isfile(folder + "/HEAD")
        if os.path.lexists(folder + "/.git"):
            break   # a file of a work tree, also of one that a tool keeps in .git
    return False


def fixture_leaves_out(spec):
    """The `ignore` function of the copy, for a caller that copies nothing and only needs to know what
    would be copied."""
    return _fixture_rule(spec, str(Path(spec["task"]["fixture_dir"]).resolve()))[1]


def _special(path):
    """What it is, or leads to, when that is no file and no folder: such a thing holds nothing to copy, or never ends."""
    try:
        mode = os.stat(path).st_mode
    except OSError:
        return ""
    return "" if stat.S_ISREG(mode) or stat.S_ISDIR(mode) else "a named pipe" if stat.S_ISFIFO(mode) else "a socket" if stat.S_ISSOCK(mode) else "a device"


_ONLY_TRACKED = ". Reports of ajx come in only when git tracks them, whatever folder of the project they are in"


def left_out_notes(spec):
    """One line for the starting files that no copy can hold, one for the person's own files in a folder that ajx writes to, and
    outside_links.hook_notes. First util.taken_by_git."""
    found, shared, taken = [], {}, [line for line in (taken_by_git(spec["trial"]["output_dir"], [f"runs/{cell['id']}-r999" for cell in spec["cells"]]),) if line]
    try:
        fixture_filter(spec, special=found, shared=shared)
    except SpecError:
        return taken   # said elsewhere, and nothing is copied
    from . import inputfiles, outside_links, printed, project_files   # they import this module
    notes = [f"the workspace gets a copy of files and folders only, so these of your starting files are not in it: {inputfiles.listing(found)}"] if found else []
    fixture, workspaces, own = os.path.realpath(spec["task"].get("fixture_dir") or "/"), _own_folders(spec)[3], set()
    old, aside, said = [], "", printed.Printed(os.path.join(os.path.dirname(os.path.realpath(spec["path"])), ".ajx-console"))
    for root, brought in shared.items():
        if os.path.basename(root) in (".gitignore", ".lock"):   # nobody misses it
            continue
        name = os.path.relpath(root, fixture) if _inside(root, fixture) else root   # a link leads there
        if ajx_made(root) and not _output_of_trial_in(root, fixture):
            name += "/" if os.path.isdir(root) else ""
            if brought:
                old.append(name)
            else:
                own.add(name)
                aside = _ONLY_TRACKED
            continue
        if root == workspaces or _default_folder(spec, root) or not _inside(root, fixture):
            continue
        if _moved_reports(spec, root):
            if not brought:
                own.add(name + "/")
                aside = _ONLY_TRACKED
            if root + "/matrix-plan.json" in brought:
                old.append(name + "/")
        for name in _not_by_ajx(spec, root):
            rel, base = os.path.relpath(f"{root}/{name}", fixture), os.path.basename(name)
            if f"{root}/{name}" not in brought and not inputfiles._never_input(base) and not project_files.QUIET.search(rel) \
                    and not (inputfiles._log_file(base) and inputfiles.ajx_said(f"{root}/{name}", said)):
                own.add(rel)
    if own:
        notes.append("where ajx writes or wrote reports, the workspace gets only those of your files that git tracked before the first attempt. Not in it: "
                     f"{inputfiles.listing(sorted(own, key=os.fsencode))}. If the task or a check needs one, put it into another folder, or before the first attempt type `git add -f` for it{aside}")
    if old:
        notes.append("git tracks these reports of earlier attempts, so the workspace gets them and the worker can read them: "
                     f"{inputfiles.listing(sorted(old, key=os.fsencode))}. If it must not, move them out of {fixture}")
    return taken + notes + outside_links.hook_notes(spec)


def fixture_filter(spec, dst=None, special=None, shared=None):
    """Checks that task.fixture_dir can be copied and returns the `ignore` function of shutil.copytree for
    that copy (_fixture_rule). A link that leads back to a folder that holds it is a SpecError: the copy
    follows links and would never end. The check reads folder names and plan files and writes nothing. special: gets
    the names of what is no file and no folder, shared the folders that ajx writes to (_fixture_rule)."""
    fixture = spec["task"].get("fixture_dir")
    if not fixture:
        return lambda folder, names: ()
    problem = fixture_problem(spec, copying=True)
    _need(not problem, problem)
    fixture = str(Path(fixture).resolve())
    left_out, ignore, met = _fixture_rule(spec, fixture, dst)
    open_folders = set()

    def note(entry, rel):
        if special is not None and not entry.is_file() and (what := _special(entry.path)):
            special.append(f"{rel}/{entry.name} ({what})" if rel else f"{entry.name} ({what})")

    def walk(folder, real, rel):
        try:
            entries = sorted(os.scandir(folder), key=lambda e: e.name)
        except OSError:
            return  # the copy reports what it cannot read
        open_folders.add(real)
        try:
            for entry in entries:
                target = os.path.join(real, entry.name)
                try:
                    if entry.is_symlink():
                        if not entry.is_dir():
                            note(entry, rel)
                            continue
                        target = os.path.realpath(entry.path, strict=True)
                        if bazel_link(entry.path) or linked_cache(entry.path):
                            continue
                    elif not entry.is_dir():
                        note(entry, rel)
                        ignore(folder, [entry.name])   # for left_out_notes
                        continue
                except OSError:
                    continue
                if left_out(target, entry.is_symlink()):
                    continue
                name = f"{rel}/{entry.name}" if rel else entry.name
                _need(target not in open_folders,
                      f"task.fixture_dir has a link that leads back to a folder that holds it: {name} in {fixture}. "
                      "ajx copies what a link points at, so this copy would never end; remove the link or choose "
                      "another task.fixture_dir")
                walk(entry.path, target, name)
        finally:
            open_folders.discard(real)

    walk(fixture, fixture, "")
    if shared is not None:
        shared.update(met)
    return ignore
