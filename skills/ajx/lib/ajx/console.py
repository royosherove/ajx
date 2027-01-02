"""AJX Console: a local web page for reviewing, starting and watching one trial.

`ajx console <trial>` serves the page on 127.0.0.1 and opens it. The console runs as the user who
started it and adds no execution path of its own: every action runs an existing `ajx` command
(validate, doctor, run, report, export) or edits the trial files shown on the page. Its state is
the trial's own files plus a small journal in <trial-dir>/.ajx-console/, so the page and a
coordinating agent see the same trial, and closing either one never stops a run.
`ajx console since|wait|note|start` give an agent the same view without the server.
"""

import hashlib
import codecs
import contextlib
import fcntl
import hmac
import http.client
import http.server
import itertools
import json
import os
import re
import secrets
import shlex
import shutil
import signal
import socket
import socketserver
import stat
import subprocess
import sys
import threading
import time
import tomllib
import unicodedata
import urllib.parse
import urllib.request
import webbrowser
from datetime import datetime
from pathlib import Path

from . import __version__, abandoned, asks, base, cut_docker, envcheck, export as exportmod, given, held_sign_in, inputfiles, kept_reports, known_values, left_cleanups, left_worker, leftover, older, plan_edit, plugins, project_files, render, root_inside, runner, spec as specmod
from . import model_catalog, unrun_setup, worker_owner
from .report_ui import LABELS, STATUSES
from .util import (SKILL_ROOT, clean, decode, edited_page, file_id, ignore_marked, kept_pages, loads, now, own_folder, parse_ts, same_process,
                   sha256_bytes, whole, worker_may_run)

# This program's own launcher. A release package keeps it as bin/ajx-python; bin/ajx is the native program there.
AJX_BIN = SKILL_ROOT / "bin" / "ajx-python"
if not AJX_BIN.is_file():
    AJX_BIN = SKILL_ROOT / "bin" / "ajx"
ASSETS = SKILL_ROOT / "assets"
DEMO_DIR = SKILL_ROOT / "examples" / "console-demo"
STATE_DIR = ".ajx-console"
DEMO_WORKSPACES = ".ajx-workspaces"  # in a demo copy: its attempts' workspaces
SCHEMA = 1
IDLE_SECONDS = 30 * 60
MAX_TEXT = 4000
# Offered in the model field; any other name the agent accepts still works (no spaces, no leading '-').
KNOWN_MODELS = model_catalog.KNOWN_MODELS
AGAIN_MODES = ("same-folder", "fresh-folder")

STOP_STAGES = abandoned.STOP_STAGES  # what Stop does for a live attempt

# Recovery commands the page offers for one run. Anything else stays a CLI decision.
STAGE_SETS = {
    "teardown,render": "Retry task cleanup",
    "teardown,release,render,archive": "Retry task cleanup in the kept environment",
    "verify,teardown,render": "Make the waiting checks, then clean up",
    "verify,teardown,release,render,archive": "Make the waiting checks, then clean up the kept environment",
    "release,render": "Release the environment",
    STOP_STAGES: "Stop the worker and clean up",
    "extract,measure,render": "Re-run the analysis (makes reporter model calls)",
}

# Advisory only: words that can turn the worker's task into a guided or observed one.
PROMPT_LINT = (
    (r"\bAJX\b", "names AJX"),
    (r"\b(evaluat\w*|benchmark\w*|usability (?:test|study|review))\b", "says the task is an evaluation"),
    (r"\b(this is a test|you are being (?:tested|evaluated|observed|watched))\b", "tells the worker it is observed"),
    (r"\b(journey|friction|product asks?)\b", "uses AJX reporting vocabulary"),
    (r"\b(?:known|expected) (?:bugs?|issues?|problems?|errors?)\b", "mentions an expected problem"),
    (r"\bwork-?arounds?\b", "suggests a workaround"),
)

CONTENT_TYPES = {".html": "text/html; charset=utf-8", ".md": "text/plain; charset=utf-8",
                 ".txt": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8",
                 ".jsonl": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8",
                 ".json": "application/json; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png"}
STATIC = {"console.js": "text/javascript; charset=utf-8", "console.css": "text/css; charset=utf-8"}
PAGE_CSP = ("default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; "
            "base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
REPORT_CSP = ("sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox allow-downloads; default-src 'none'; "
              "style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'")


class ConsoleError(Exception):
    status = 400
    extra = {}  # more for the page, beside the message


class Conflict(ConsoleError):
    status = 409


# --------------------------------------------------------------------------- paths and files

def trial_file(path, gone_ok=False):
    """The trial's full path. `gone_ok`, to look at a run or to stop it: a file that was deleted or renamed
    still has its path when a run of it left its records, or a console was opened for it."""
    p = Path(path).expanduser()
    if p.is_dir():
        p = p / "trial.toml"
    p = p.resolve()
    if not p.is_file():
        served = (read_json(p.parent / STATE_DIR / "server.json", None) or {}) if gone_ok else {}
        if not (gone_ok and (served.get("trial") == str(p) or any(_own_outputs(p, "matrix-plan.json")))):
            raise ConsoleError(f"trial file not found: {p}")
    return p


_KNOWN_STATE_DIRS = set()   # where it is settled whether git leaves the folder out: a page asks for it all the time


def state_dir(trial):
    d = Path(trial).parent / STATE_DIR
    if d not in _KNOWN_STATE_DIRS or not d.is_dir():
        try:
            own_folder(d, ours=True, mode=0o700)   # the page's key and what the runs printed lie here
        except OSError:
            if not d.is_dir():
                raise   # else it can only be read: nothing new lands there
        _KNOWN_STATE_DIRS.add(d)
    return d


def _write_private(path, data):
    """JSON readable only by the user (the server file carries the page's session key)."""
    path = Path(path)
    tmp = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(data, indent=2) + "\n")
    os.replace(tmp, path)


def _clip(text, limit):
    text = "" if text is None else str(text)
    return text if len(text) <= limit else text[:limit - 1] + "\u2026"


def _ends(text, limit):
    """_clip for what an agent said: how it ends counts most, so the cut is in the middle."""
    text = "" if text is None else str(text)
    head = limit // 3
    return text if len(text) <= limit else f"{text[:head]} [\u2026] {text[head + 5 - limit:]}"


def _short(path):
    text = str(path)
    try:
        home = str(Path.home())
    except RuntimeError:   # no HOME, and a user the system does not know
        return text
    return "~" + text[len(home):] if text == home or text.startswith(home + os.sep) else text


def short_trial(trial):
    """How a command names trial: by its folder, which means the trial.toml in it, or by the file when it
    has another name."""
    trial = Path(trial)
    return _short(trial.parent if trial.name == "trial.toml" else trial)


def _shell_word(path):
    """path as one word to paste into a shell: the home directory as ~ (unquoted, or it would not expand)."""
    short = _short(path)
    return short if re.fullmatch(r"[\w@%+=:,./~-]+", short) else shlex.quote(str(path))


# What a command to copy starts with. In a release package `ajx` is the native program, which runs no
# Python plugins, so a hint names this launcher and the Python that runs it.
CLI = "ajx" if AJX_BIN.name == "ajx" else f"{_shell_word(sys.executable)} {_shell_word(AJX_BIN)}"


def _alive(pid):
    try:
        return bool(pid) and runner._pid_alive(int(pid))
    except (TypeError, ValueError):
        return False


def _suspended(pid):
    """Whether a process was put to sleep (Ctrl-Z)."""
    if not _alive(pid):
        return False
    row = _proc_row(pid)
    if row or sys.platform.startswith("linux"):
        return bool(row) and row[1] == "T"
    try:
        return subprocess.run(["/bin/ps", "-o", "stat=", "-p", str(int(pid))], capture_output=True, text=True,
                              timeout=2).stdout.strip().startswith("T")
    except (OSError, subprocess.TimeoutExpired):
        return False


def _ps_env():
    """Make `ps` print a path as it is: in the C locale (ssh, cron) it shows "?" for each byte of a
    letter outside ASCII, and the trial's folder is not found. (Older macOS has no C.UTF-8.)"""
    return {**os.environ, "LC_ALL": "en_US.UTF-8" if sys.platform == "darwin" else "C.UTF-8"}


def _ps_command(pid):
    """pid's command line from the process table; "" when there is no such process, None when neither
    `ps` nor /proc can tell."""
    text = _ps_one(pid)
    if not text and _proc_row(os.getpid()):
        row = _proc_row(pid)
        return row[0] if row else ""
    return text


def _ps_one(pid):
    try:
        # -ww: without it `ps` cuts the line to $COLUMNS, also when its output is a pipe.
        res = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(int(pid))], capture_output=True,
                             encoding="utf-8", errors="replace", timeout=5, env=_ps_env())
    except (OSError, ValueError, subprocess.TimeoutExpired):
        return None
    return res.stdout.strip()


_PROC = Path("/proc")   # stands in for `ps` on a Linux system that has none (slim images); macOS has no such folder


def _proc_row(pid):
    """(command line, state letter, effective user) of pid from /proc, or None when there is no such process."""
    try:
        folder = _PROC / str(int(pid))
        status = dict(line.partition(":")[::2] for line in (folder / "status").read_text("utf-8", "replace").splitlines())
        state, uid = status["State"].split()[0], status["Uid"].split()[1]
    except (OSError, ValueError, KeyError, IndexError, TypeError):
        return None
    try:
        command = (folder / "cmdline").read_bytes().rstrip(b"\0").replace(b"\0", b" ").decode("utf-8", "replace")
    except OSError:
        command = ""
    command = (command or f"[{status.get('Name', '').strip()}]") + (" <defunct>" if state.startswith("Z") else "")
    return re.sub(r"[\x00-\x1f\x7f]", "?", command), state, uid   # one row is one line, as `ps` prints it


def _proc_elapsed(pid, uptime):
    """How long pid has run, as `ps` writes it: [[days-]hours:]minutes:seconds."""
    try:
        ticks = int((_PROC / str(pid) / "stat").read_bytes().rpartition(b")")[2].split()[19])
        s = max(0, int(uptime - ticks / os.sysconf("SC_CLK_TCK")))
    except (OSError, ValueError, IndexError):
        s = 0
    return ((f"{s // 86400}-" if s >= 86400 else "") + (f"{s // 3600 % 24:02}:" if s >= 3600 else "")
            + f"{s // 60 % 60:02}:{s % 60:02}")


def _proc_table():
    """The process table as _list_ps gives it, read from /proc; None when this very process is not in it."""
    try:
        pids = sorted(int(p.name) for p in _PROC.iterdir() if re.fullmatch("[0-9]+", p.name, re.ASCII))
        uptime = float((_PROC / "uptime").read_text().split()[0])
    except (OSError, ValueError, IndexError):
        return None
    rows = {pid: row for pid in pids if (row := _proc_row(pid))}
    if os.getpid() not in rows:
        return None
    return "".join(f"{pid} {uid} {state} {_proc_elapsed(pid, uptime)} {command}\n" for pid, (command, state, uid) in rows.items())


def _is_ajx(pid, verb):
    """Whether pid is still an `ajx <verb>` process, so a reused pid is never signalled or shown as
    running. None when `ps` cannot tell."""
    text = _ps_command(pid)
    if text is None:
        return None
    command = f" {text} "
    return "ajx" in command and f" {verb} " in command


def _seconds_since(at):
    try:
        return max(0, int(time.time() - parse_ts(str(at)).timestamp()))
    except (TypeError, ValueError):
        return None


def _raw(trial):
    try:
        raw = specmod.parse_toml(Path(trial).read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError):
        return {}
    # `trial = 5` parses, but is no table to read a value from
    return {k: v for k, v in raw.items() if k not in ("trial", "task") or isinstance(v, dict)}


def load(trial):
    """(spec, error). The page shows the trial as written, without the caller's secrets."""
    if not Path(trial).is_file():
        return None, f"trial file not found: {trial}"
    try:
        return specmod.load(trial, readiness=False), None
    except Exception as exc:  # noqa: BLE001 - an invalid trial is something to show, not a crash
        return None, known_values.message(exc) if isinstance(exc, specmod.SpecError) else known_values.error(exc)


def _has_file(path):
    try:
        return path.is_file()
    except OSError:  # a folder that cannot be read, a path that is too long
        return False


def _last_run(folder):
    try:
        return (folder / "matrix-plan.json").stat().st_mtime
    except OSError:
        return 0


def _own_outputs(trial, holds):
    """The output folders with the file `holds` whose last run was of this trial file: those remembered and
    the default ones (ajx-reports/<product>/<id>). The run's own record there names the trial file, so
    another trial's run is never taken for this one's."""
    base, seen = Path(trial).parent, read_json(Path(trial).parent / STATE_DIR / "outputs.json", None)
    seen = seen.get(Path(trial).name) if isinstance(seen, dict) else None
    folders = [Path(d) for d in (seen if isinstance(seen, list) else []) if isinstance(d, str)]
    for d in folders + [f.parent for f in sorted((base / "ajx-reports").glob(f"*/*/{holds}"))]:
        if _has_file(d / holds):
            plan = read_json(d / "matrix-plan.json", None)
            if isinstance(plan, dict) and plan.get("trial_file") == str(trial):
                yield d


def _live_output(trial):
    """The output folder of a run of this trial file that goes on, or None."""
    return next((d for d in _own_outputs(trial, ".lock") if (_lock(d) or {}).get("alive")), None)


def _remember_output(trial, spec):
    """Keep where this trial's runs write, for a trial file that breaks later. The default folders
    (ajx-reports/<product>/<id>) are found without it."""
    if not spec:
        return
    out, name, path = Path(spec["trial"]["output_dir"]), Path(trial).name, state_dir(trial) / "outputs.json"
    if out.parent.parent == Path(trial).parent / "ajx-reports":
        return
    seen = read_json(path, None)
    seen = seen if isinstance(seen, dict) else {}
    mine = seen.get(name) if isinstance(seen.get(name), list) else []
    if str(out) not in mine:
        try:
            _write_private(path, {**seen, name: [*mine, str(out)][-10:]})
        except OSError:
            pass  # another request wrote it at the same moment, or the folder is read only


def output_dir(trial, spec=None):
    """Where this trial's runs write. The file can be edited, broken or deleted after a run started: while the
    run goes on that is the run's own folder, and with a file that cannot be read the last run's."""
    out = _configured_output(trial, spec)
    lock = _lock(out, specmod.output_name(trial, _output_name(trial))) or {}
    if lock.get("alive"):
        at = lock.get("output")   # set when a link that led there was changed under the run
        return Path(at) if at and Path(at).is_dir() else out
    live = _live_output(trial)
    if live or spec or _has_file(out / "matrix-plan.json"):
        return live or out
    return max(_own_outputs(trial, "matrix-plan.json"), key=_last_run, default=out)


def _configured_output(trial, spec=None):
    if spec:
        return Path(spec["trial"]["output_dir"])
    return Path(os.path.realpath(_output_name(trial)))


def _output_name(trial):
    """The path that the trial file names, before its links are followed."""
    raw = _raw(trial).get("trial") or {}
    base_dir = Path(trial).parent
    product, tid = str(raw.get("product") or "product"), str(raw.get("id") or "trial")
    if specmod.product_folder_problem(f"{product}/{tid}"):   # the trial is refused; its page must not read a folder elsewhere
        product, tid = "product", "trial"
    default = specmod.default_output_dir(base_dir, product, tid.lstrip("/"))
    return str(base_dir / str(raw.get("output_dir") or default))


def prompt_path(trial, spec=None):
    if spec:
        return Path(spec["task"]["prompt_path"])
    name = (_raw(trial).get("task") or {}).get("prompt_file")
    return (Path(trial).parent / str(name)).resolve() if name else None


_DIGESTS = {}  # root -> (file stats, digest, complete): polling must not re-read unchanged files


def _tree_digest(root, ignore, omit="", max_files=2000, max_bytes=64 << 20):
    """(digest, complete) over a directory's files. `ignore` (as for shutil.copytree) names the folders and
    links that do not count. A link is its own text; when that text names something the walk does not meet
    in root, the files it leads to count as well, because a workspace gets their content. `omit`
    is a file the caller covers itself."""
    root = str(root)
    base = os.path.realpath(root)
    entries, total = [], 0
    open_folders = set()   # the folders the walk is in: a link back to one of them is not followed

    def met(real, text):
        """Whether the walk itself comes past what the text of a link in the folder real names, each link on
        the way included. Only the text is looked at: a link outside root on the way back in is not met.
        Asked only for a link the walk came to without a link: below one, the same text can lead elsewhere."""
        down = False
        for part in text.split("/"):
            if part == ".." and down:
                return False   # the way up from a folder that may itself be a link
            down = down or part not in ("..", ".", "")
        folder = os.path.normpath(os.path.join(real, text))
        folder = folder[1:] if folder.startswith("//") else folder   # normpath keeps two
        if not specmod._inside(folder, base):
            return False
        if os.path.isfile(folder) and not os.path.islink(folder):
            folder = os.path.dirname(folder)
        while folder != base:
            if ignore(os.path.dirname(folder), [os.path.basename(folder)]):
                return False
            folder = os.path.dirname(folder)
        return True

    def add(path, real, rel, info):   # False when the limit is reached
        nonlocal total
        if stat.S_ISDIR(info.st_mode):
            return real in open_folders or walk(path, real, rel + "/")
        if stat.S_ISREG(info.st_mode) and real != omit:
            total += info.st_size
            # real: a swapped link can lead to another file of the same size and time
            entries.append(("file", rel, info.st_size, info.st_mtime_ns, real))
        return len(entries) <= max_files and total <= max_bytes

    def walk(folder, real, rel):
        try:
            names = sorted(os.listdir(folder), key=os.fsencode)
        except OSError:
            return True   # a folder that cannot be read has no files to copy
        open_folders.add(real)
        try:
            for name in names:
                path, target = os.path.join(folder, name), os.path.join(real, name)
                try:
                    info = os.lstat(path)
                    link = stat.S_ISLNK(info.st_mode)
                    if ignore(folder, [name]) and not specmod.git_lock(path):
                        continue
                    if link:
                        text = os.readlink(path)
                        entries.append(("link", rel + name, text))
                        if len(entries) > max_files:
                            return False   # links to folders that hold only links
                        info = os.stat(path)
                        target = os.path.realpath(path, strict=True)
                        if real == os.path.normpath(os.path.join(base, rel)) and met(real, text):
                            continue
                except OSError:
                    continue   # gone, or a link that leads nowhere
                if not add(path, target, rel + name, info):
                    return False
            return True
        finally:
            open_folders.discard(real)

    if not walk(root, base, ""):
        return hashlib.sha256(b"<too large>").hexdigest(), False
    stats = tuple(entries)
    cached = _DIGESTS.get(root)
    if cached and cached[0] == stats:
        return cached[1], cached[2]
    h = hashlib.sha256()
    for item in entries:
        if item[0] == "link":
            h.update(b"link\0" + os.fsencode(item[1]) + b"\0" + os.fsencode(item[2]))
        else:
            try:
                data = Path(root, item[1]).read_bytes()
            except OSError:   # as the Go CLI: an id all the same; the copy says what it cannot read
                data = b""
            h.update(b"file\0" + os.fsencode(item[1]) + b"\0" + hashlib.sha256(data).digest())
    _DIGESTS[root] = (stats, h.hexdigest(), True)
    return h.hexdigest(), True


def _plugin_caches(folder, names):
    """What in a trial's plugins folder is no plugin."""
    return [n for n in names if n in (STATE_DIR, "__pycache__") and not os.path.isfile(os.path.join(folder, n))]


def plan_info(trial, spec=None):
    """What an approval covers, byte for byte: trial.toml, the task prompt, the starting files and
    the trial's own plugins. `complete` is False when those files are too large to fingerprint. The
    starting files are those a run copies into a workspace: a trial may live inside its own fixture, and
    the reports and workspaces ajx writes there are no part of the plan."""
    return _plan_parts(trial, spec)[0]


def _plan_parts(trial, spec=None):
    """plan_info plus the two halves of the plan id, taken in the same read: the trial file's sha256,
    and a digest of everything else the id covers. Run again rewrites the trial file itself, so it
    proves with these that nothing but its own edit changed between the plan the caller named and
    the plan it starts."""
    data = Path(trial).read_bytes() if Path(trial).is_file() else b""
    h, rest = hashlib.sha256(b"ajx-console-plan-2\0trial\0" + data), hashlib.sha256()

    def update(part):
        h.update(part)
        rest.update(part)
    pp = prompt_path(trial, spec)
    prompt = pp.read_bytes() if pp and pp.is_file() else b""
    update(b"\0prompt\0" + prompt)
    complete, covers = True, ["trial.toml", "the task prompt"]
    parts = {"trial": sha256_bytes(data), "prompt": sha256_bytes(prompt), "files": "", "plugins": ""}
    roots = _plan_roots(trial, spec)
    for label, key, ignore in (("the starting files", "files", "files" in roots and specmod.fixture_leaves_out(spec)),
                               ("the trial's plugins", "plugins", _plugin_caches)):
        if key in roots:
            root = roots[key]
            # The trial file is covered above; inside the fixture it must not count twice, or run again's
            # own edit of it would look like a change to the starting files.
            digest, ok = _tree_digest(root, ignore, omit=os.path.realpath(trial))
            update(b"\0" + label.encode() + b"\0" + digest.encode())
            parts[key] = digest
            complete &= ok
            covers.append(label)
    return {"sha": h.hexdigest(), "complete": complete, "covers": covers, "parts": parts}, sha256_bytes(data), rest.hexdigest()


def _plan_roots(trial, spec):
    """The folders a plan covers, by the name of their part; one that is not there is left out."""
    roots = {"files": (spec or {}).get("task", {}).get("fixture_dir"), "plugins": Path(trial).parent / "plugins"}
    return {key: root for key, root in roots.items() if root and Path(root).is_dir()}


def plan_contents(trial):
    """What the page compares to say what changed: the text of the trial file and of the task, and a
    short digest for each starting file and plugin."""
    for _ in range(3):
        spec, _ = load(trial)
        info = plan_info(trial, spec)
        pp = prompt_path(trial, spec)
        found = {"sha": info["sha"], "trial": Path(trial).read_text(encoding="utf-8", errors="replace"),
                 "prompt": pp.read_text(encoding="utf-8", errors="replace") if pp and pp.is_file() else "",
                 "files": {}, "plugins": {}}
        if info["complete"]:
            for key, root in _plan_roots(trial, spec).items():
                found[key] = _tree_files(root)
        if plan_sha(trial, spec) == info["sha"]:
            return found
    raise Conflict("the plan is changing right now; look again in a moment")


def _tree_files(root):
    """name -> short digest for the files _tree_digest counted in root on its last walk."""
    text = lambda name: os.fsencode(name).decode("utf-8", "replace")  # noqa: E731
    files = {}
    for item in _DIGESTS.get(str(root), ((),))[0]:
        if item[0] == "link":
            files[text(item[1])] = "-> " + text(item[2])
            continue
        try:
            data = Path(root, item[1]).read_bytes()
        except OSError:
            data = b""
        files[text(item[1])] = sha256_bytes(data)[:12]
    return files


def plan_sha(trial, spec=None):
    return plan_info(trial, spec)["sha"]


_MEANINGS = {}


def label_meanings():
    """Label -> one-line meaning, from references/vocabulary.md (the reporter's own vocabulary)."""
    if not _MEANINGS:
        try:
            text = (SKILL_ROOT / "references" / "vocabulary.md").read_text(encoding="utf-8")
        except OSError:
            return {}
        for line in text.splitlines():
            cells = [c.strip() for c in line.strip().strip("|").split("|")]
            if len(cells) == 2 and " " in cells[0]:
                name = cells[0].split(" ", 1)[1].strip()
                if name in LABELS:
                    _MEANINGS[name] = cells[1]
    return dict(_MEANINGS)


def lint_prompt(text):
    found = []
    for pattern, why in PROMPT_LINT:
        m = re.search(pattern, text or "", re.IGNORECASE)
        if m:
            found.append({"match": m.group(0), "why": why})
    return found


# --------------------------------------------------------------------------- journal and presence

def _journal(trial):
    return state_dir(trial) / "actions.jsonl"


def record(trial, actor, kind, **fields):
    """Append one action and return it with its line number `n`. A single O_APPEND write keeps lines
    whole across processes."""
    entry = clean({"at": now(), "actor": actor, "kind": kind, **{k: v for k, v in fields.items() if v is not None}})
    raw = json.dumps(entry, ensure_ascii=False, sort_keys=True).encode("utf-8")
    path = _journal(trial)
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, raw + b"\n")
    finally:
        os.close(fd)
    lines = path.read_bytes().split(b"\n")[:-1]
    entry["n"] = next((i for i in range(len(lines), 0, -1) if lines[i - 1] == raw), len(lines))
    return entry


def read_entries(trial, cursor=0):
    """(entries after `cursor`, new cursor). The cursor counts complete lines; each entry carries
    its 1-based line number `n`. A line still being written is left for the next read."""
    path = _journal(trial)
    data = path.read_bytes() if path.is_file() else b""
    complete = data.split(b"\n")[:-1]
    out = []
    for n, raw in enumerate(complete, 1):
        if n <= cursor:
            continue
        try:
            entry = json.loads(raw)
        except ValueError:
            entry = {"kind": "unreadable"}
        entry["n"] = n
        out.append(entry)
    return out, len(complete)


def touch_agent(trial, mode, until=None):
    _write_private(state_dir(trial) / "agent.json", {"last_seen": now(), "mode": mode, "until": until})


def presence(trial):
    info = read_json(state_dir(trial) / "agent.json", {}) or {}
    if not info.get("last_seen"):
        return {"state": "never", "last_seen": None}
    if info.get("mode") == "watching" and (info.get("until") or 0) > time.time():
        return {"state": "watching", "last_seen": info["last_seen"]}
    return {"state": "seen", "last_seen": info["last_seen"]}


# --------------------------------------------------------------------------- jobs

def _job_env():
    return {**os.environ, "PYTHONUNBUFFERED": "1"}


def _display(args):
    """The equivalent command line for people: the home directory as ~ (unquoted, to stay readable)
    and plan ids shortened."""
    def one(a):
        a = _short(a)
        if re.fullmatch(r"[0-9a-f]{40,}", a):
            return a[:12] + "\u2026"
        return a if re.fullmatch(r"[\w@%+=:,./~-]+", a) else shlex.quote(a)
    return f"{CLI} " + " ".join(one(a) for a in args)


def _jobs(entries):
    """Launched commands keyed by their `job_started` line number (pids can be reused)."""
    started = [e for e in entries if e.get("kind") == "job_started" and e.get("pid")]
    finished = {e.get("job_n") for e in entries if e.get("kind") == "job_finished"}
    return started, finished


def _own_job(trial, e):
    """False for a command that the journal of another folder recorded: this folder is a copy of that one. (A
    renamed folder keeps its inode.) And for one of another trial file that is in this folder: they share the journal.
    One that is not there was renamed, maybe to this one, but not when this one was there too as the command began
    ("beside")."""
    file, trial = Path(str(e.get("trial_file") or "")).name, Path(trial)
    return (e.get("journal_ino") is None or e["journal_ino"] == file_id(state_dir(trial))[1]) \
        and (file in ("", trial.name) or trial.name not in (e.get("beside") or []) and not (trial.parent / file).is_file())


def _job_alive(e):
    verb = "report" if e.get("job") == "report" else "run"
    return e.get("host") == socket.gethostname() and same_process(e) and _is_ajx(e["pid"], verb) is not False


_ATTEMPT_LINE = re.compile(r"(?m)^(\[[0-9:]+\] )?\[[^\]\s]+-r[0-9]+\] ")
_REFUSAL_LINE = re.compile(r"(trial file error|console|locked|stage refused|cleanup unconfirmed|ajx: error): (.+)")


def _refusal(trial, log):
    """Read a command's log: the reason ajx gave at its end when it refused or failed (None when it did
    not), and whether an attempt was touched before that. A run that refuses at once and one that ends well can
    both be left without an exit code, so the code alone does not tell them apart."""
    lines = [line for line in _log_tail(trial, log) if line.strip()]
    if not lines:
        return None, False
    with open(state_dir(trial) / "logs" / Path(str(log)).name, encoding="utf-8", errors="replace") as fh:
        touched = bool(_ATTEMPT_LINE.search(fh.read(16 << 20)))
    for i in range(len(lines) - 1, -1, -1):
        if _ATTEMPT_LINE.match(lines[i]):
            break
        if found := _REFUSAL_LINE.fullmatch(lines[i].strip()):   # a command to type stands on a line of its own
            return "\n".join([found.group(2), *lines[i + 1:]]).strip(), touched
    last = lines[-1].strip()
    # A program that broke ends with the error's own line; a run that only printed a traceback goes on after it.
    broke = "Traceback (most recent call last):" in lines and re.match(r"[A-Za-z_][\w.]*(Error|Exception)\b", last)
    return (last if broke else None), touched


def _verified_words(run):
    """An attempt's verified outcome for a sentence."""
    verify = run.get("verify") or {}
    outcome, doubt = verify.get("outcome") or "not verified", verify.get("doubt")
    if outcome == "worker_failed":
        return "not verified (the worker failed" + (f"; {doubt}" if doubt else "") + ")"
    if outcome == "check_cut":
        return "not verified (the last check has not finished)"
    return outcome + (f" ({doubt})" if doubt else "")


_NOT_STARTED = "did not start: "   # begins the summary of a command that ajx refused


def _job_summary(trial, job, code, log=None):
    """What a finished command left behind, in words, rather than its exit code."""
    reason, touched = _refusal(trial, log)
    if code == 0:
        reason = None   # it ended well, whatever its last line looks like
    if reason and not touched:
        return _NOT_STARTED + reason   # whole: a command that is cut does something else
    if not reason:
        if code in (130, -2):
            return "was stopped; the evidence so far is kept"
        if code == 2:
            return _NOT_STARTED + "ajx refused it (see the log)"
        if code == 3:
            return "did not start: another ajx run holds this output folder"
    try:
        spec, _ = load(trial)
        runs = [r for r in _runs(spec, output_dir(trial, spec), 0) if r["started"]]
    except Exception:  # noqa: BLE001 - a summary is a courtesy; never fail the record
        runs = []
    parts = []
    for r in runs:
        result = r.get("result") or {}
        worker = (f"abandoned ({r['abandoned']['short']})" if r["abandoned"] else "could not start" if result.get("could_not_start") else
                  "stopped" if result.get("interrupted") else _verified_words(r))
        report = {"ready": "report ready", "incomplete": "report incomplete"}.get(r.get("review_status"), "no report yet")
        parts.append(f"{r['id']} {worker}, {report}")
    lead = ("ended with an error: " + _clip(reason, 1000) if reason else
            "ended without cleaning up" if job != "report" and any(r["abandoned"] for r in runs) else
            "finished" if code in (0, None) or job == "report" else "finished with problems")
    return lead + ((". " if reason else ": ") + "; ".join(parts) if parts else "")


def _last_tries(runs, entries):
    """Put beside each button of an attempt why its last try did not start, until another command for the attempt begins or
    its cleanup ran since."""
    tries, asked = {}, {}
    for e in entries:
        if e.get("job") != "stages" or not isinstance(e.get("at"), str) or not isinstance(e.get("run", ""), str):
            continue   # damaged
        if e.get("kind") == "job_started":
            asked[e["n"]] = e
            tries.pop(e.get("run"), None)
        elif e.get("kind") == "job_finished" and e.get("job_n") in asked and str(e.get("summary")).startswith(_NOT_STARTED):
            tries[asked[e["job_n"]].get("run")] = {"stages": asked[e["job_n"]].get("stages"), "at": e["at"], "text": e["summary"]}
    for r in runs:
        last = tries.get(r["id"])
        for x in r["recovery"] if last else ():
            if x["stages"] == last["stages"] and not any((s.get("at") or "") > last["at"] for s in r["stages"]):
                x["last_try"] = {"at": last["at"], "text": last["text"]}


def finish_job(trial, job_n, pid, exit_code=None, job=None, log=None):
    """Record a launched command's end once, whichever process notices first."""
    marker = state_dir(trial) / f"finished-{int(job_n)}"
    try:
        os.close(os.open(marker, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
    except FileExistsError:
        return False
    record(trial, "console", "job_finished", job_n=int(job_n), pid=int(pid), job=job, exit_code=exit_code,
           summary=_job_summary(trial, job, exit_code, log))
    return True


def reconcile(trial, entries, skip=()):
    """Record the end of commands whose process is gone. The server records its own children with
    their exit codes; others wait a few quiet seconds so a reaper can record the code first."""
    started, finished = _jobs(entries)
    changed = False
    # shortcut: a pid that another process has taken since hides a dropped start; keep the start time too if that is ever seen.
    req = _dropped_start(entries)
    # Read again now that the process is gone: its last line may be the run it started.
    now_ = read_entries(trial)[0] if req and not _alive(req["pid"]) else []
    if req and _dropped_start(now_, req["pid"]) and not active_job(trial, now_, output_dir(trial)):
        _record_dropped(trial, "the console ended" if req.get("actor") == "user" else "the command that asked for it ended",
                        req["pid"])
        changed = True
    for e in started:
        if e["n"] in finished or int(e["pid"]) in skip or not _own_job(trial, e) or _job_alive(e):
            continue
        log = state_dir(trial) / "logs" / Path(str(e.get("log") or "none")).name
        if log.exists() and time.time() - log.stat().st_mtime < 3:
            continue
        changed |= finish_job(trial, e["n"], e["pid"], None, e.get("job"), e.get("log"))
    return changed


def _lock(out, named=None):
    """The lock of the run that holds out, or else, with named, that of a run of the same trial file at work in another
    folder, so that no start is made beside it and no page says that nothing runs. That one goes first when out is held by
    another trial file, as after `cp trial.toml trial-2.toml`: a Stop on this page is meant for this trial's run."""
    lock = _live_info(runner.lock_record(out, read_json, named))
    if lock and lock["alive"] and (not named or runner.trial_holds(out, named)):
        return lock
    others = (_live_info(info) for info in runner.trial_runs(out, named))
    return next((info for info in others if info and info["alive"]), lock)


def _live_info(info):
    if runner.no_record(info):
        return None
    same = info.get("host") == socket.gethostname()
    alive = same and same_process(info) and (
        _is_ajx(info.get("pid"), "run") is not False or _is_ajx(info.get("pid"), "ci") is not False)
    return {**info, "alive": alive, "same_host": same}


def _foreign_lock(out):
    """A lock in the output folder that ajx run refuses and the process view does not show: one
    of another machine, or a file that ajx run cannot take over. An empty file is no lock, and the
    record of a run on this machine that ended is replaced."""
    path = Path(out) / ".lock"
    way_out = f" Remove {path} only if no ajx is at work in that folder."
    try:
        info = path.lstat()   # ajx run follows no link here
    except OSError:
        return None
    lock = _lock(out)
    if lock is not None and not lock["same_host"]:
        return "The output folder holds the lock of a run on another machine. A start is refused while that lock is there." + way_out
    if lock is not None and lock["alive"]:
        return None
    opens = stat.S_ISREG(info.st_mode) and os.access(path, os.R_OK | os.W_OK)
    # A record that _lock leaves out came along in a copy of the folder that run is in.
    if opens and (info.st_size == 0 or lock is not None or isinstance(read_json(path, None), dict) and not runner.lock_unusable(out)):
        return None
    with contextlib.suppress(OSError):
        now = path.lstat()
        if (now.st_ino, now.st_size, now.st_mtime_ns) == (info.st_ino, info.st_size, info.st_mtime_ns):
            return "The output folder holds a lock file that cannot be used. A start is refused while it is there." + way_out
    return None   # a run took or released it while this looked


def active_job(trial, entries, out):
    """The command still running for this trial: one the console or an agent launched, or an
    `ajx run` started elsewhere that holds the output directory's lock."""
    started, finished = _jobs(entries)
    names_it = lambda e: e.get("trial_file") in (None, Path(trial).name)  # noqa: E731
    for e in sorted(reversed(started), key=names_it, reverse=True):   # first a command that names this file
        if e["n"] not in finished and _own_job(trial, e) and _job_alive(e):
            return e
    lock = _lock(out, specmod.output_name(trial, _output_name(trial)))
    if lock and lock["alive"]:
        at = lock.get("output") or os.path.realpath(out)
        # the file names another folder, so a second run can be meant
        ways = {"ways": f" since {lock.get('at')}, in {at}. {runner.trial_run_ways(lock, str(trial))}"} \
            if Path(trial).is_file() and at != str(_configured_output(trial)) else {}
        return {"job": "run", "pid": lock["pid"], "at": lock.get("at"), "actor": "outside",
                "command": "ajx run (started outside the console)", "outside": True, "elsewhere": runner.from_another_folder(lock, str(trial)), **ways}
    return None


def _beside_job(trial, job):
    """Refuse a restart of job while another run of the same trial file works in another folder: the new attempt would be
    refused beside it, after the stop."""
    for run in runner.trial_runs("/", specmod.output_name(trial, _output_name(trial))):
        if _live_info(run)["alive"] and run["pid"] != job["pid"]:
            raise Conflict(f"Not restarted, and the run goes on: {runner.trial_run_text(run)}. {runner.trial_run_ways(run, str(trial))}")


def launch(trial, job, args, actor, **fields):
    logs = state_dir(trial) / "logs"
    logs.mkdir(exist_ok=True)
    log = logs / f"{datetime.now().strftime('%Y%m%d-%H%M%S')}-{job}.log"
    with open(log, "ab") as fh:
        proc = subprocess.Popen([sys.executable, str(AJX_BIN), *args], cwd=str(Path(trial).parent),
                                stdin=subprocess.DEVNULL, stdout=fh, stderr=subprocess.STDOUT,
                                start_new_session=True, env=_job_env())
    entry = record(trial, actor, "job_started", journal_ino=file_id(state_dir(trial))[1], trial_file=Path(trial).name,
                   beside=sorted(p.name for p in Path(trial).parent.glob("*.toml") if p.name != Path(trial).name), job=job, pid=proc.pid,
                   started=worker_owner.process_start(proc.pid)[0], host=socket.gethostname(),
                   command=_display(args), log=log.name, **fields)
    return proc, entry


# How long a command of _run_cli gets to end what it runs itself (doctor: the person's [[preflight]]).
# `ajx console stop` waits for 5 seconds.
CHECK_ENDS = 3


def _run_cli(args, timeout, cwd, env=None, stop=None, started=None):
    """Run `ajx <args>` to its end, or until the event `stop` is set. started is given its pid. asks: the lines that it marked."""
    process = subprocess.Popen([sys.executable, str(AJX_BIN), *args], cwd=str(cwd), text=True, stdin=subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, env={**_job_env(), **(env or {})})
    if started:
        started(process.pid)
    deadline, timed_out, killed = time.monotonic() + timeout, False, False
    while True:
        try:
            parts = process.communicate(timeout=min(0.1, max(deadline - time.monotonic(), 0.01)))
            break
        except subprocess.TimeoutExpired as exc:
            parts = exc.stdout, exc.stderr
        if killed:  # what it left can hold its output open
            process.wait()
            break
        ending = stop is not None and stop.is_set()
        if ending or time.monotonic() >= deadline:
            if timed_out:
                process.kill()
                killed = True
            else:
                process.terminate()  # KILL would leave its commands running
                process.send_signal(signal.SIGCONT)  # Ctrl-Z of a foreground console freezes it too
            timed_out, stop, deadline = True, None, time.monotonic() + (1 if killed else CHECK_ENDS)
    said, errors = (x.decode("utf-8", "replace") if isinstance(x, bytes) else (x or "") for x in parts)
    errors, marked = asks.take(errors)
    output = said + errors
    code = None if timed_out else process.returncode
    if timed_out:
        output += f"\n(timed out after {timeout}s)"
    return {"command": _display(args), "exit_code": code, "timed_out": timed_out, "output": _clip(output, 40000), "asks": marked}


# --------------------------------------------------------------------------- readiness

def _readiness_path(trial):
    return state_dir(trial) / "readiness.json"


def readiness(trial, current_plan=None):
    r = read_json(_readiness_path(trial), {})
    r = dict(r) if isinstance(r, dict) else {}
    if not r:
        return {"status": "unknown", "current": False}
    if r.get("status") == "checking" and not same_process(r) and not same_process(_step(r)):
        r["status"], current_plan = "unknown", None   # it never said anything about this plan
    r["current"] = bool(current_plan) and r.get("plan") == current_plan
    return _with_own(trial, r) if r["current"] else r


def _shell_id():
    """Stands for the variables of this process. Some warnings come from them, and a plan does not hold them: a start from
    another shell checks again."""
    found = sorted(name + b"=" + value for name, value in os.environb.items() if name not in (b"PWD", b"OLDPWD", b"SHLVL", b"_",
                                                                                                 b"PYTHONUNBUFFERED"))   # _job_env
    return hashlib.sha256(b"\0".join(found)).hexdigest()


def _own_lines(ready):
    """The warnings of a check that an attempt can change or stop things of the person's (asks.first): no attempt starts here
    past one that nobody accepted. The Go console has the same."""
    warnings, marked = (found if isinstance(found := ready.get(key), list) else [] for key in ("warnings", "asks"))
    return [w for w in warnings if isinstance(w, str) and w in marked]


def _with_own(trial, ready):
    """The check as it counts now: own_things are those of its own lines that nobody accepted for its plan yet."""
    own = _own_lines(ready)
    if not own:
        return ready
    for e in read_entries(trial)[0]:
        if e.get("kind") == "approved" and e.get("plan") == ready.get("plan"):
            accepted = e.get("accepted_warnings")
            own = [w for w in own if not isinstance(accepted, list) or w not in accepted]
    return {**ready, "own_things": own, "needs_ack": bool(ready.get("needs_ack") or own)}


_PROBLEM = re.compile(r"NOT READY|FAILED|PROBLEMS|WARNING|trial file error|error:", re.IGNORECASE)


DOCTOR_UNCHECKED = 4  # `ajx doctor`: nothing failed for good, and it could not settle every check


def _step(ready):
    """The command that a check runs now: it outlives a console that is killed."""
    return ready["step"] if isinstance(ready.get("step"), dict) else {}


def other_check(trial):
    """Refuse a check while one of another process runs: the person's [[preflight]] would run twice at once.

    shortcut: two processes that start one in the same instant both go on; a lock that the console and doctor
    share if that is ever seen."""
    r = read_json(_readiness_path(trial), {})
    if not isinstance(r, dict) or r.get("status") != "checking":
        return
    if same_process(r):
        if r["pid"] != os.getpid():
            raise Conflict(f"a readiness check is already running (pid {r['pid']}); try again when it has ended")
        return
    step = _step(r)
    if same_process(step):
        raise Conflict(f"the readiness check of a console that is gone still runs (ajx {step.get('name')}, pid "
                       f"{step['pid']}). It ends by itself: check again then, or end it now with: kill {step['pid']}")


_CHECKS = []  # the checks of this process: a console waits for their end


def check(trial, actor="user", plan=None, env=None, stop=None, kept=None):
    """`ajx validate` then `ajx doctor`, recorded for the plan they checked. `env` is added to what the two get.
    The event `stop` ends it, and what it runs. `kept`: the last check, passed for this plan and shell. A plan does not
    hold what docker, git or the PATH have now, so validate always runs anew: when it warns of the same things, `kept`
    still counts and doctor is not repeated."""
    _CHECKS.append(trial)
    try:
        return _check(trial, actor, plan, env, stop or threading.Event(), kept)
    finally:
        _CHECKS.pop()


def _warned(step):
    """What a step of a check warned of: the lines it marked (a long output is cut) and its warnings."""
    marked = step.get("asks")
    return [*(marked if isinstance(marked, list) else []),
            *(line for line in re.split("\r\n|\r|\n", str(step.get("output"))) if line.startswith("WARNING "))]


def _check(trial, actor, plan, env, stop, kept):
    trial = trial_file(trial)
    other_check(trial)
    spec, _ = load(trial)
    plan = plan or plan_sha(trial, spec)
    checking = {"status": "checking", "plan": plan, "started_at": now(), "pid": os.getpid(),
                "started": worker_owner.process_start(os.getpid())[0]}
    _write_private(_readiness_path(trial), checking)
    if not kept:
        record(trial, actor, "check_started", plan=plan[:12])
    steps, ok, unchecked, marked = [], True, False, {}
    for name, timeout in (("validate", 120), ("doctor", 300)):
        res = _run_cli([name, str(trial)], timeout, trial.parent, {**(env or {}), asks.ENV: "1"}, stop, lambda pid: _write_private(
            _readiness_path(trial), {**checking, "step": {"name": name, "pid": pid, "at": now(),  # noqa: B023
                                                          "started": worker_owner.process_start(pid)[0]}}))
        if stop.is_set():
            _readiness_path(trial).unlink(missing_ok=True)
            record(trial, "console", "check_stopped", plan=plan[:12])
            raise Closing
        if kept:
            before = kept.get("steps")
            if isinstance(before, list) and before and isinstance(before[0], dict) and res["exit_code"] == 0 and _warned(before[0]) == _warned(res):
                _write_private(_readiness_path(trial), kept)
                return _with_own(trial, kept)
            kept = None
            record(trial, actor, "check_started", plan=plan[:12])
        marked.update(dict.fromkeys(res.get("asks", ())))
        steps.append({"name": name, **res})
        if name == "doctor" and res["exit_code"] == DOCTOR_UNCHECKED:
            unchecked = True
        elif res["exit_code"] != 0:
            ok = False
            break
    lines = [line.strip() for s in steps for line in re.split("\r\n|\r|\n", s["output"])]   # a name can hold another line end
    said = list(dict.fromkeys(line for line in lines if line.startswith(("WARNING ", "NOTE "))))  # validate and doctor say some both
    warnings = [line[len("WARNING "):] for line in said if line.startswith("WARNING ")]
    accept = bool(warnings)
    open_ = [w for w in warnings if w.startswith("NOT CHECKED ")]  # these come first: a start hangs on them
    own = [w for w in warnings if w not in open_ and any(line in w for line in marked)]  # then these: none is left out
    own += [line for line in marked if not any(line in w for w in own)]   # marked, and cut from a long output, or by a line end in a name
    first = open_[:12] + own
    warnings = first + [w for w in warnings if w not in open_ and w not in own][:max(12 - len(first), 0)]
    notes = [line[len("NOTE "):] for line in said if line.startswith("NOTE ")]  # to know, nothing to accept
    warnings += notes
    problems = [line for line in lines if _PROBLEM.search(line) and not line.startswith(("WARNING ", "NOTE "))][:12]
    account = bool(spec and (spec["task"].get("identity_cmd") or spec["preflight"]))
    left = next((line.partition(" Not checked: ")[2] for line in lines if line.startswith("READY: ")), "")
    note = f"Not checked: {left}" if left else ""  # what READY did not prove
    result = {"status": "ready" if ok else "not_ready", "plan": plan, "checked_at": now(), "steps": steps,
              "problems": problems, "warnings": warnings, "asks": own, "notes": notes, "needs_ack": accept and (account or unchecked),
              "unchecked": unchecked, "note": note, "shell": _shell_id()}
    _write_private(_readiness_path(trial), result)
    record(trial, actor, "checked", plan=plan[:12], status=result["status"], **({"unchecked": True} if unchecked else {}))
    return _with_own(trial, result)


# --------------------------------------------------------------------------- run views

def _harness_for_run(spec, run_dir):
    try:
        harness = specmod.harness_for_run(spec, run_dir)
        if harness is None:
            return None, "The agent for this run is not known yet."
        return harness, None
    except specmod.RunHarnessError as exc:
        return None, f"agent {exc.name!r} unavailable: {type(exc.cause).__name__}"


def _feed(spec, run_dir, limit):
    harness, why = _harness_for_run(spec, run_dir)
    if harness is None:
        return [], why
    if type(harness).progress is base.Harness.progress:
        return [], f"{harness.name} does not report live progress. The report lists every event after the run."
    try:
        items = list(harness.progress(run_dir, "execute", limit) or [])[-limit:]
    except Exception as exc:  # noqa: BLE001
        return [], f"live progress unavailable: {type(exc).__name__}"
    return [{"at": i.get("at"), "kind": i.get("kind"), "text": _clip(i.get("text"), 240), "error": bool(i.get("error"))}
            for i in items if isinstance(i, dict)], None


def _asks_view(asks, marks):
    if asks is None:
        extract = (marks.get("extract") or {}).get("status")
        return {"status": "generating" if extract == "running" else "pending"}
    status = asks.get("extraction_status") or "ok"
    if status == "in progress":
        return {"status": "generating"}
    if status != "ok":
        return {"status": "incomplete", "reason": status}
    items = asks.get("asks") or []
    return {"status": "ready", "count": len(items), "no_obstacles_observed": bool(asks.get("no_obstacles_observed")),
            "strengths": len(asks.get("strengths") or []), "gates": len(asks.get("gates") or []),
            "top": [{"id": a.get("id"), "title": a.get("title"), "labels": a.get("labels") or [],
                     "event_refs": a.get("event_refs") or [], "evidence_status": a.get("evidence_status"),
                     "requested_behavior": _clip(a.get("requested_behavior"), 400),
                     "consequence": _clip(a.get("consequence"), 300)} for a in items[:8]],
            "earlier": bool(asks.get("later_extraction")) and (marks.get("extract") or {}).get("status") != "running"}


def _analysis_confirm(rid, attempts):
    """What the page asks before it re-runs one attempt's analysis: every reporter model call the command can make."""
    if attempts < 2:
        return f"Re-run the analysis for attempt {rid}?\n\n1 reporter model call."
    return (f"Re-run the analysis for attempt {rid} only?\n\n"
            "- 1 reporter model call for this attempt.\n"
            f"- 1 more to group the asks across all {attempts} attempts again (the matrix synthesis), "
            "when two or more attempts have asks.\n\n"
            "At most 2 model calls. The other attempts' files are not changed.")


def _cleanup_way(st, run_dir):
    """What a person does in a terminal when no retry can confirm the cleanup; "" else."""
    if not (render.steps(st) or render.teardown_gone(st)) or runner.copied_attempt(run_dir, st) or held_sign_in.note_of(run_dir) or worker_may_run(st) \
            or (st.get("teardown") or {}).get("status") not in render.TEARDOWN_PROBLEMS or ((st.get("stages") or {}).get("teardown") or {}).get("status") not in ("done", "interrupted"):
        return ""
    why = "" if render.not_begun(st) else render.held(st)[0]   # else the page has said it
    return (why and f"{why[0].upper()}{why[1:]}. ") + render.cleanup_way(st, leftover.cleanup_command(st, run_dir.name))


def _held_steps(st, run_dir, trial, spec=None):
    """The steps before a held cleanup is repeated, and the other ways, to be typed as they stand."""
    first, others = render.held_steps(st, leftover.cleanup_command(st, run_dir.name)) if _cleanup_way(st, run_dir) else ([], [])
    named = lambda text: specmod.name_output({"trial": {"output_dir": str(run_dir.parent.parent)}, "_own_output_dir": str(spec["trial"]["output_dir"]) if spec else "?"}, text)  # noqa: E731
    return {name: [named(text).replace("<trial>", shlex.quote(str(trial))) for text in texts] for name, texts in (("first", first), ("others", others))}


def _recovery(run_dir, marks, teardown, env_cleanup):
    """The commands the page offers for one attempt. Each acts on that attempt only, and names the exact command."""
    out = []
    rid = run_dir.name
    command = lambda stages: f"ajx run <trial> --runs {rid} --stages {stages}"  # noqa: E731
    cleanup = env_cleanup or {}
    ended = (marks.get("teardown") or {}).get("status")
    left = cleanup and cleanup.get("confirmed") is not True and cleanup.get("status") != "deferred_teardown"
    if ended in ("done", "interrupted") and not (left and ended == "interrupted") \
            and cleanup.get("teardown_repeatable") is not False \
            and teardown in ("failed", "auth_errors", "skipped", "unfinished"):
        stages = "teardown,release,render,archive" if cleanup.get("status") == "deferred_teardown" else "teardown,render"
        container = f" Container {cleanup['name']} was left running for it." if stages != "teardown,render" and cleanup.get("name") else ""
        if _run_state(run_dir).get("checks_wait"):
            stages = f"verify,{stages}"
        out.append({"stages": stages, "label": STAGE_SETS[stages], "command": command(stages),
                    "why": f"Cleanup was not confirmed; resources the task created may still exist.{container}"})
    elif left:
        name = cleanup.get("name")
        out.append({"stages": "release,render", "label": STAGE_SETS["release,render"], "command": command("release,render"),
                    "why": f"Container {name} was not confirmed removed and may still run." if name
                    else "The worker's environment was not confirmed removed."})
    if runner.copied_attempt(run_dir, _run_state(run_dir)):
        out = []   # the cleanup belongs to the folder it was copied from, and is refused here
    if (marks.get("extract") or {}).get("status") == "error":
        # the attempts the matrix report reads: run folders with a state file
        attempts = sum(1 for d in run_dir.parent.iterdir() if (d / "state.json").is_file())
        out.append({"stages": "extract,measure,render", "label": STAGE_SETS["extract,measure,render"],
                    "command": command("extract,measure,render"), "confirm": _analysis_confirm(rid, attempts),
                    "why": "The analysis failed; the evidence is kept."})
    return out


def _cell_for_run(spec, rid):
    for cell in (spec or {}).get("cells") or []:
        prefix = f"{cell['id']}-r"
        if rid.startswith(prefix) and rid[len(prefix):].isdigit():
            return cell
    return None


def _no_constant(name):
    raise ValueError(f"{name} is no JSON")   # NaN, Infinity: the Go console refuses the file too


def read_json(path, default=None):
    """A JSON file as the Go console reads it: one that is missing, cannot be read or does not parse
    gives the default, and each byte that is no UTF-8 becomes one U+FFFD. The console shows a broken
    run folder; it does not stop on one. (The runner reads with util.read_json and still refuses it.)"""
    try:
        return loads(decode(Path(path).read_bytes()), parse_constant=_no_constant)
    except (OSError, ValueError, RecursionError):
        return default


_RECORDS = (*runner.STAGES, "archived", "paths", "environment_cleanup")


def _run_state(d):
    """A run's state.json as the Go console reads it. A file that holds no object counts as an empty
    record; so does a stage mark or a record that is no object."""
    st = read_json(Path(d) / "state.json", {})
    if not isinstance(st, dict):
        return {}
    marks = st.get("stages") if isinstance(st.get("stages"), dict) else {}
    st = {k: v for k, v in st.items() if k not in _RECORDS or isinstance(v, dict)}
    st["stages"] = {k: v for k, v in marks.items() if isinstance(v, dict)}
    if not isinstance(st.get("execute", {}).get("requested"), dict):
        st.get("execute", {}).pop("requested", None)
    return st


_EXECUTIONS = {}  # run dir -> (file mtimes, summary): the page polls; finished runs do not change


def _mtimes(d, *names):
    return tuple((Path(d) / n).stat().st_mtime_ns if (Path(d) / n).exists() else 0 for n in names)


def _execution(spec, d, st):
    """How the worker stopped, in words: exit code, stop reason, the error it printed, and whether it
    never got going (a non-zero exit within two minutes and no tool calls, such as a rejected model)."""
    key = _mtimes(d, "state.json", "telemetry.execute.json", "execute.raw.jsonl", "execute.stderr.txt")
    cached = _EXECUTIONS.get(str(d))
    if cached and cached[0] == key:
        return cached[1]
    result = _execution_uncached(spec, d, st)
    _EXECUTIONS[str(d)] = (key, result)
    return result


def _execution_uncached(spec, d, st):
    ex = st.get("execute") or {}
    code, timed_out = ex.get("exit_code"), bool(ex.get("timed_out"))
    tel = read_json(d / "telemetry.execute.json", None)
    feed = []
    harness = _harness_for_run(spec, d)[0] if spec else None
    if harness is not None and type(harness).progress is not base.Harness.progress:
        try:
            feed = [i for i in harness.progress(d, "execute", 0) or [] if isinstance(i, dict)]
        except Exception:  # noqa: BLE001 - a summary must not fail on a half-written stream
            feed = []
    tools = (sum(1 for e in (tel or {}).get("events") or [] if e.get("kind") == "tool") if tel
             else sum(1 for i in feed if i.get("kind") == "tool"))
    error = None
    if timed_out:
        error = "it reached the time limit"
    elif code not in (None, 0) and not ex.get("interrupted"):
        error = ex.get("error_text")
        if error is None and spec:   # an older ajx ran it
            specmod.note_secrets(spec)
            error = given.worker_error(given.Outside(spec, lambda text: None, d, st), harness, tel)
        error = error or f"exit {code}"
    duration = None
    began, ended = ex.get("started_at"), ex.get("stopped_at")
    if began and ended and isinstance(began, str) and isinstance(ended, str):  # a cut-off run has no stop time
        try:
            duration = parse_ts(ended).timestamp() - parse_ts(began).timestamp()
        except (ValueError, OverflowError):
            pass
    could_not_start = bool(error) and not timed_out and tools == 0 and duration is not None and duration < 120
    return {"exit_code": code, "stop_reason": ex.get("stop_reason"), "timed_out": timed_out,
            "interrupted": bool(ex.get("interrupted")), "tool_calls": tools,
            "error": _clip(error, 300) if error else None, "could_not_start": could_not_start,
            "model": (ex.get("requested") or {}).get("model")}


def _progress_text(rid, stage, status, d, st, mark, spec=None):
    if status == "error":
        return f"{rid}: {stage} failed: {_clip(mark.get('error'), 200)}"
    if stage == "prepare":
        return f"{rid}: stopped before the worker started" if status == "interrupted" else None
    if stage == "execute":
        if status == "running":
            return f"{rid}: the worker started"
        if status == "interrupted" and worker_may_run(st):
            return f"{rid}: the run was stopped; the worker is not confirmed stopped and may still run"
        if status == "interrupted":
            return f"{rid}: the worker was stopped; its evidence is kept"
        if status != "done":
            return None
        ex = _execution(spec, d, st)
        if ex["timed_out"]:
            return f"{rid}: the worker reached the time limit"
        if ex["could_not_start"]:
            return f"{rid}: the worker could not start: {ex['error']}"
        if ex["error"]:
            return f"{rid}: the worker stopped with an error ({ex['stop_reason']}): {ex['error']}"
        return f"{rid}: the worker finished"
    if stage == "teardown" and status == "interrupted":
        return f"{rid}: task cleanup was interrupted; resources may still exist"
    if status != "done":
        return None
    if stage == "verify":
        v = read_json(d / "verify.json", {}) or {}
        if not v:
            return f"{rid}: verification recorded no results"
        doubt = envcheck.verdict_doubt(v.get("outcome"), v.get("checks_with_auth_errors"), st, v)
        passed = f"({v.get('passed')}/{v.get('total')} checks passed{'; ' if doubt else ''}{doubt})"
        if envcheck.task_outcome(v.get("outcome"), st) == "worker_failed":
            return f"{rid}: not verified: {envcheck.worker_problem(st)} {passed}"
        return f"{rid}: verification {v.get('outcome')} {passed}"
    if stage == "teardown":
        td = (st.get("teardown") or {}).get("status")
        if worker_may_run(st):
            return f"{rid}: task cleanup is not confirmed: the worker may still run"
        if render.not_begun(st):
            return f"{rid}: task cleanup was not started; resources may still exist"
        if note := envcheck.not_run(st.get("teardown")):
            return f"{rid}: task cleanup was {note.removeprefix('its cleanup was ')}"
        return f"{rid}: task cleanup " + {"ok": "ok", "failed": "failed; resources may still exist",
                                           "auth_errors": "hit credential errors; resources may still exist",
                                           "skipped": "did not run"}.get(td, "had nothing to do")
    if stage == "narrate":
        made_up = str(st.get("journey_provenance") or "").startswith("EDITORIAL")
        return f"{rid}: journey written" + (" (a labeled reconstruction)" if made_up else "")
    if stage == "extract":
        a = read_json(d / "asks.json", {}) or {}
        if a.get("extraction_status") == "ok":
            return f"{rid}: {len(a.get('asks') or [])} ask(s) extracted"
        return f"{rid}: ask extraction {a.get('extraction_status') or 'incomplete'}"
    if stage == "render":
        run = read_json(d / "run.json", {}) or {}
        if run.get("review_status") in (None, "ready"):
            return f"{rid}: report ready"
        asks = read_json(d / "asks.json", {}) or {}
        why = asks.get("extraction_status") if asks.get("extraction_status") not in (None, "ok") else "see the report"
        return f"{rid}: report written, but incomplete ({why})"
    return None


def journal_progress(trial, out, spec=None):
    """Journal each run's milestones once (worker started or stopped, verification, cleanup, journey,
    asks, report, any stage error), so the page and `ajx console since` read one story."""
    runs = Path(out) / "runs"
    if not runs.is_dir():
        return False
    seen = state_dir(trial) / "seen"
    seen.mkdir(exist_ok=True)
    changed = False
    for d in specmod.attempts_in(out, spec):
        st = _run_state(project_files.state_folder(out, d.name))
        older.note(st, d, live=bool(runner.lock_problem(out)))
        marks = st.get("stages") or {}
        for stage in runner.STAGES:
            mark = marks.get(stage) or {}
            text = _progress_text(d.name, stage, mark.get("status"), project_files.state_folder(out, d.name), st, mark, spec) if mark.get("status") else None
            if not text:
                continue
            key = re.sub(r"[^A-Za-z0-9._-]", "_", f"{d.name}.{stage}.{mark['status']}.{mark.get('at')}")
            try:
                os.close(os.open(seen / key, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
            except FileExistsError:
                continue
            record(trial, "runner", "progress", run=d.name, stage=stage, status=mark["status"],
                   happened_at=mark.get("at"), text=text)
            changed = True
    return changed


SKIP_OUTPUTS = {".git", "node_modules", "__pycache__", ".venv", "venv", ".mypy_cache", ".pytest_cache"}


def _workspace(d, st):
    here, live = str(Path(d) / "workspace"), None   # the archived copy is always in the run folder
    if not (st.get("archived") or {}).get("workspace") and not runner.made_elsewhere(d, st):
        live = (st.get("paths") or {}).get("workspace")
    for candidate in (live, here):
        if candidate and Path(candidate).is_dir():
            return Path(candidate)
    return None


def _outputs(d, st, limit=200, budget=4000, fixture=None):
    """(files, truncated): the worker's files in its workspace (names, sizes, times), each marked
    `starting_file` when it is an unchanged copy of the trial's starting files. Bounded, and never
    inside dependency or VCS folders, so it stays cheap on every poll."""
    root = _workspace(d, st)
    if root is None:
        return [], False
    found, seen = [], 0
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(x for x in dirnames if x not in SKIP_OUTPUTS)
        for name in sorted(filenames):
            seen += 1
            if seen > budget or len(found) >= limit:
                return found, True
            path = Path(dirpath) / name
            try:
                info = path.lstat()
            except OSError:
                continue
            if stat.S_ISREG(info.st_mode):
                # A name that is not UTF-8 (possible on Linux) must not break the JSON of every poll.
                rel = whole(str(path.relative_to(root)))
                found.append({"path": rel, "size": info.st_size, "mtime": info.st_mtime,
                              "starting_file": _same_file(path, info, Path(fixture) / rel) if fixture else False})
    return found, False


def _same_file(path, info, original, limit=1 << 20):
    """Whether a workspace file is still the starting file it was copied from (bytes compared up to 1 MB)."""
    try:
        o = original.lstat()
        if not stat.S_ISREG(o.st_mode) or o.st_size != info.st_size:
            return False
        if info.st_size > limit:
            return True
        return path.read_bytes() == original.read_bytes()
    except OSError:
        return False


_STEP = re.compile(r"^\s*\d+[.)]\s+")


def journey_highlights(markdown):
    """Labeled steps of the journey's chronological account: [{label, text, refs}] in order."""
    steps, block, in_chronology = [], [], False
    for line in markdown.splitlines():
        if line.startswith("## "):
            if block:
                steps.append(" ".join(block))
                block = []
            in_chronology = "chronolog" in line.lower()
        elif in_chronology:
            if _STEP.match(line) and block:
                steps.append(" ".join(block))
                block = []
            if block or _STEP.match(line):
                block.append(line.strip())
    if block:
        steps.append(" ".join(block))
    out = []
    for step in steps:
        first = _STEP.sub("", step).lstrip("* ")
        label = next((name for name, (icon, _) in LABELS.items()
                      if re.match(rf"(?:{re.escape(icon)}\s*)?(?:\*\*)?{re.escape(name)}\b", first)), None)
        text = first
        if label:
            icon = LABELS[label][0]
            text = re.sub(rf"^(?:{re.escape(icon)}\s*)?(?:\*\*)?{re.escape(label)}(?:\*\*)?[.:]?\s*", "", first)
        out.append({"label": label, "text": _clip(re.sub(r"\s+", " ", text), 280), "refs": re.findall(r"\bE-\d{3,}\b", step)})
    return out


def _journey_view(d, st):
    path = Path(d) / "journey.md"
    if not path.is_file():
        return None
    markdown = path.read_text(encoding="utf-8", errors="replace")
    steps = journey_highlights(markdown)
    counts = {}
    for step in steps:
        if step["label"]:
            counts[step["label"]] = counts.get(step["label"], 0) + 1
    narrate = st.get("narrate") or {}
    ntel = read_json(Path(d) / "telemetry.narrate.json", None) or {}
    return {"provenance": st.get("journey_provenance"), "steps": steps[:30], "total_steps": len(steps), "counts": counts,
            # Why the journey is a labeled reconstruction rather than the worker's own account.
            "reconstruction": bool(narrate.get("reconstruction")),
            "self_narration_rejected": narrate.get("self_narration_rejected"),
            "safety_stops": (ntel.get("harness_reported") or {}).get("safety_stops") or 0}


def _run_view(spec, out, rid, planned, feed_limit):
    d = Path(out) / "runs" / rid
    kept = project_files.state_folder(out, rid)   # of reports that are gone and come back with the next run
    gone = not (d / "state.json").is_file() and bool(runner.lock_problem(out))   # deleted while an ajx works, which puts it back
    if gone and ((copied := Path(kept_reports.place(out)) / "runs" / rid) / "state.json").is_file():
        kept = copied
    st = _run_state(kept)
    may_run = older.note(st, d, live=bool(runner.lock_problem(out)))
    if older.setup_began(st, spec or {}, d):
        st["setup_started"] = True
    marks = st.get("stages") or {}
    stages = [{"name": s, "status": (marks.get(s) or {}).get("status"), "at": (marks.get(s) or {}).get("at"),
               "error": _clip((marks.get(s) or {}).get("error"), 300) or None} for s in runner.STAGES]
    started = any(s["status"] for s in stages)
    current = next((s["name"] for s in stages if s["status"] == "running"), None)
    execution = st.get("execute") or {}
    exec_mark = marks.get("execute") or {}
    exec_started = execution.get("started_at") or (exec_mark.get("at") if exec_mark.get("status") == "running" else None)
    verify = None if envcheck.no_verdict(st) else read_json(kept / "verify.json", None)
    run_json = read_json(kept / "run.json", None) or {}
    teardown = (st.get("teardown") or {}).get("status")
    env_cleanup = st.get("environment_cleanup")
    cell = _cell_for_run(spec, rid)
    owned_env = bool(cell and specmod.environment_for(spec, cell))
    prepared = (marks.get("prepare") or {}).get("status")
    # Finished means a resume can do nothing more: rendered, or a preparation that cannot be retried.
    never_ran = (prepared == "interrupted" and (owned_env or runner.setup_may_have_run(spec, st))
                 or prepared == "error" and (owned_env or bool(st.get("setup_started")))
                 # cleaned up before its worker started
                 or prepared == "done" and not exec_mark.get("status") and bool(cell)
                 and bool(leftover.why_not_started(spec, cell, int(rid.rpartition("-r")[2]))))
    # A resume still has the cleanup of a setup or a prepared environment to do until that is confirmed.
    cleanup_owed = never_ran and (prepared == "done" or bool(st.get("setup_started"))) and (
        teardown != "ok" or (marks.get("teardown") or {}).get("status") != "done"
        or bool(st.get("environment")) and (env_cleanup or {}).get("confirmed") is not True)
    # A start runs the worker of an attempt that has none yet, also after a preparation that ended before its [[setup]].
    to_start = not exec_mark.get("status") and not never_ran and not (
        prepared == "running" and (owned_env or bool(st.get("setup_started"))))
    complete = (marks.get("render") or {}).get("status") == "done" or (never_ran and not cleanup_owed)
    if complete and cell and envcheck.task_outcome("succeeded", st) == "check_cut":
        complete = not runner.check_still_owed(spec, cell, int(rid.rpartition("-r")[2]))
    left = None if gone else abandoned.look(d, st)
    # Would a start after a stop, asked for now, run its worker? Not once [[setup]] began. After a [[preflight]] it does,
    # also when that one's own cleanup comes first (runner._preflight_owes).
    # One that is prepared already is not touched by the stop while it waits.
    after_stop = to_start
    if left is None and prepared == "running":
        after_stop = not owned_env and (not st.get("setup_started") or st.get("preflight_made") is True)
    feed, note = (_feed(spec, kept, feed_limit) if exec_mark.get("status") and feed_limit > 0 else ([], None))
    asks_data = read_json(kept / "asks.json", None)
    # no command helps before the person has looked for the worker
    recovery = _recovery(d, marks, None if may_run else teardown, env_cleanup)
    if left:
        left = {**left, "may_run": abandoned.may_run(left), "short": abandoned.short(left),
                "text": abandoned.text(left, rid, abandoned.repair(left, spec, _trial_path(spec, out), out, rid, bool(spec) and str(spec["trial"]["output_dir"]) == str(out), _refused(spec, out, rid), CLI))}
        if left["may_run"] and not may_run:
            recovery.insert(0, {"stages": STOP_STAGES, "label": STAGE_SETS[STOP_STAGES],
                                "command": f"ajx run <trial> --runs {rid} --stages {STOP_STAGES}",
                                "why": f"The ajx that ran this attempt is gone; {left['short']}, with no time limit."})
    if (box := leftover.container_left(d, st)) and not env_cleanup:   # it has no button of its own: every command for the attempt ends it first
        what = STOP_STAGES if (marks.get("teardown") or {}).get("status") != "done" else "release,render"
        if not recovery or recovery[0]["stages"] == "extract,measure,render":
            recovery.insert(0, {"stages": what, "label": STAGE_SETS[what], "command": f"ajx run <trial> --runs {rid} --stages {what}", "why": ""})
        recovery[0]["why"] = f"{recovery[0]['why']} I{box[1:]}.".strip()
    outputs, truncated = (_outputs(d, st, fixture=((spec or {}).get("task") or {}).get("fixture_dir"))
                          if started and feed_limit > 0 else ([], False))
    asked = _asks_view(asks_data, marks)
    if asked["status"] == "generating" and not current:   # stopped in the middle of it
        asked = {"status": "pending"}
    view = {
        "id": rid, "waits_for": leftover.waits_for_variable(spec, rid) if planned and (left or not current) else "", "planned": planned, "started": started, "has_state": (d / "state.json").is_file(),
        "complete": complete, "never_ran": never_ran, "to_start": to_start, "after_stop": after_stop, "current": current,
        # the most model calls that a start makes for its report
        "report_calls": runner.report_calls(specmod.harness_for(spec, cell["harness"]), st, d, to_start) if cell and planned and not never_ran else 0,
        "stages": stages,
        "execute": {"status": exec_mark.get("status"), "started_at": exec_started,
                    "stopped_at": execution.get("stopped_at"),
                    "elapsed": _seconds_since(exec_started) if exec_mark.get("status") == "running" else None,
                    "timeout_seconds": (spec or {}).get("trial", {}).get("timeout_seconds"),
                    "timed_out": execution.get("timed_out"), "stop_reason": execution.get("stop_reason"),
                    "interrupted": bool(execution.get("interrupted"))},
        "verify": None if verify is None else {
            "outcome": envcheck.task_outcome(verify.get("outcome"), st), "passed": verify.get("passed"), "total": verify.get("total"),
            # when a later check was cut, the earlier ones do not count, nor does what they met
            "auth_errors": [] if envcheck.was_cut(st) else verify.get("checks_with_auth_errors") or [],
            "doubt": envcheck.verdict_doubt(verify.get("outcome"), verify.get("checks_with_auth_errors"), st, verify) or None,
            "without_program": [] if envcheck.was_cut(st) else envcheck.without_program(verify),
            "in_doubt": len(envcheck.check_notes(verify, st)), "worker_problem": envcheck.worker_problem(st) or "",
            "checks": [{"name": c.get("name"), "passed": c.get("passed"), "detail": _clip(c.get("detail"), 400),
                        "not_made": bool(c.get("not_made")), "no_program": bool(c.get("no_program")), "note": _clip(c.get("note"), 400) or None, "location": c.get("location") or (c.get("definition") or {}).get("location")}
                       for c in ([] if envcheck.was_cut(st) else verify.get("checks") or [])]},
        "teardown": teardown, "still_running": (st.get("teardown") or {}).get("still_running") or [],
        "left_behind": (st.get("teardown") or {}).get("left_behind") or "",
        "teardown_commands": [{"cmd": _clip(c.get("cmd"), 200), "exit_code": c.get("exit_code"),
                               "timed_out": bool(c.get("timed_out")), "location": c.get("location"),
                               "auth_errors": bool(c.get("auth_errors"))}
                              for c in (read_json(kept / "teardown.json", None) or []) if isinstance(c, dict)][:20],
        "environment_cleanup": None if not env_cleanup else {
            "status": env_cleanup.get("status"), "confirmed": env_cleanup.get("confirmed"),
            "reason": _clip(env_cleanup.get("reason"), 300) or None, "error": _clip(env_cleanup.get("error"), 300) or None},
        "cell": (cell or {}).get("id"), "group": (cell or {}).get("group"),
        "attempt": int(rid.rsplit("-r", 1)[1]) if re.fullmatch(r".+-r\d+", rid) else None,
        "asks": asked,
        "result": _execution(spec, kept, st) if exec_mark.get("status") in runner.TERMINAL else None,
        "model": (((st.get("execute") or {}).get("requested") or {}).get("model") if (st.get("execute") or {}).get("requested")
                  else (run_json.get("agent") or {}).get("model_requested") if run_json else (cell or {}).get("model")),
        "models_seen": list(((read_json(kept / "telemetry.execute.json", {}) or {}).get("model_ids") or [])),
        "strengths": [{"title": x.get("title"), "how_observed": _clip(x.get("how_observed"), 300),
                       "event_refs": x.get("event_refs") or []}
                      for x in ((asks_data or {}).get("strengths") or [])[:8]],
        "gates": [{"trigger": _clip(x.get("trigger"), 200), "agent_action": _clip(x.get("agent_action"), 200),
                   "resolved": x.get("resolved"), "event_refs": x.get("event_refs") or []}
                  for x in ((asks_data or {}).get("gates") or [])[:8]],
        "review_status": run_json.get("review_status"),
        "outputs": outputs, "outputs_truncated": truncated,
        "journey": _journey_view(kept, st) if feed_limit > 0 else None,
        "declared": _ends(run_json.get("task_outcome_declared"), 400) or None,
        "journey_provenance": st.get("journey_provenance"),
        "feed": feed, "feed_note": note,
        "links": {key: f"runs/{rid}/{name}" for key, name in (
            ("report", "report.html"), ("journey", "pretty-journey.html"), ("asks", "asks.md"),
            ("journey_md", "journey.md")) if (d / name).is_file() and kept == d},   # other reports can stand there now
        "kept_pages": kept_pages(kept),
        "recovery": recovery, "abandoned": left, "worker_may_run": may_run or None, "container_left": box or None,
        "teardown_owed": (st.get("teardown") or {}).get("owed") or [],
        "teardown_by_hand": bool((st.get("teardown") or {}).get("by_hand")), "teardown_note": envcheck.not_run(st.get("teardown")),
        "cleanup_way": _cleanup_way(st, d), "teardown_held": _clip(render.not_begun(st), 2000) or None, "held_steps": _held_steps(st, d, _trial_path(spec, out), spec),
    }
    return view


_REFUSED = {}  # (output folder, trial id) -> (when, how long it took, answer): of the last question only


def _refused(spec, out, rid):
    """What changed since the attempts in out, so that `ajx run` would refuse to go on with this one: "The trial", "The docker image", or
    "" for nothing. Asked as seldom as _inputs_since."""
    if not spec:
        return ""
    key = (str(out), spec["sha256"])
    known = _REFUSED.get(key)
    if known and time.monotonic() - known[0] < 5 * known[1]:
        return "" if known[3] and runner.finishes_attempt(spec, known[3], rid) else known[2]
    start, answer, since = time.monotonic(), "", None
    try:
        runner.refuse_output(spec)
        answer = "The docker image" if runner.image_refused(spec) else ""
    except (runner.ProcessRecoveryError, runner.WaitsForVariable):
        pass   # the trial did not change: an attempt waits for a person to look for its worker
    except Exception:  # noqa: BLE001 - whatever it is, the run would stop there too
        answer, since = "The trial", runner.inputs_since(spec)
    _REFUSED.clear()
    _REFUSED[key] = (time.monotonic(), time.monotonic() - start, answer, since)
    return "" if since and runner.finishes_attempt(spec, since, rid) else answer


def _trial_path(spec, out):
    """The trial's file, also when it cannot be read now."""
    return str((spec or {}).get("path") or (read_json(Path(out) / "matrix-plan.json", {}) or {}).get("trial_file") or "")


def _runs(spec, out, feed_limit):
    meta = read_json(Path(out) / "matrix-plan.json", {}) or {}
    planned = [f"{c['id']}-r{r}" for c, r in specmod.run_plan(spec)] if spec else list(meta.get("order") or [])
    runs_dir = Path(out) / "runs"
    existing = [d.name for d in specmod.attempts_in(out, spec)] if runs_dir.is_dir() else []
    ids = []
    for rid in list(meta.get("order") or []) + existing + planned:
        if rid not in ids:
            ids.append(rid)
    asked = project_files.in_question(out)
    return [_run_view(spec, out, rid, rid in planned, feed_limit) | ({"verify": None} if rid in asked else {}) for rid in ids]


_INPUTS = {}  # (output folder, trial id) -> (when, how long it took, answer): of the last comparison only


def _inputs_since(spec, out):
    """inputfiles.check for a page that asks every second: a folder that takes long to compare is compared
    less often."""
    key = (str(out), spec["sha256"])
    known = _INPUTS.get(key)
    if known and time.monotonic() - known[0] < 5 * known[1]:
        return known[2]
    start = time.monotonic()
    answer = inputfiles.check(spec)
    _INPUTS.clear()
    _INPUTS[key] = (time.monotonic(), time.monotonic() - start, answer)
    return answer


_OWN_FILES = {}  # as _INPUTS


def _own_files(spec, out):
    """What happened to the person's own folder: by attempt, and what is not as before now, in the words of `ajx status`
    (project_files.not_back), also of attempts in an earlier output folder. The bytes are compared, so a page that asks every
    second gets the last answer for a while when that takes long."""
    key = (str(out), spec and spec["sha256"])
    known = _OWN_FILES.get(key)
    if known and time.monotonic() - known[0] < 5 * known[1]:
        return known[2]
    start, live, folder = time.monotonic(), runner.at_work(out), Path(out) / "runs"
    attempts = [(d.name, _run_state(d), live) for d in specmod.attempts_in(out, spec)] if folder.is_dir() else []
    each, listed = {}, []
    with contextlib.suppress(TypeError, ValueError, KeyError, AttributeError, OSError):   # a damaged record never stops the page
        asked = project_files.kept.Asked(((spec or {}).get("task") or {}).get("fixture_dir") or "")
        each = {attempt[0]: said[0] for attempt in attempts if (said := project_files.not_back(None, [attempt], asked))}
        listed = [part for part in project_files.not_back(spec, attempts, asked) if part["kept"] or part["unseen"]]
    _OWN_FILES.clear()
    _OWN_FILES[key] = (time.monotonic(), time.monotonic() - start, (each, listed))
    return each, listed


# What a person does when the inputs changed; with files of theirs that ajx kept, the other.
FRESH_OR_UNDO = "Use a fresh output folder, or undo the change: put a changed or missing file back, move a new one away."
LOOK_FIRST = "AJX does not know yet whether your own files changed: the next `ajx run` of this trial looks. A fresh output folder gets your folder as it is now."
BRING_BACK_OR_FRESH = "Bring your own files back first: this page and ajx status say how. A fresh output folder gets your folder as it is now."


def _output(spec, out, runs):
    meta = read_json(Path(out) / "matrix-plan.json", {}) or {}
    started = [r for r in runs if r["started"]]
    planned = [r for r in runs if r["planned"]]
    done = [r for r in planned if r["complete"]]
    blocker, kind, since, unsure = None, None, None, []
    # The runner refuses a changed task or profile as soon as any attempt has a state file.
    if spec and any(r["has_state"] for r in runs):
        since, plan = _inputs_since(spec, out), specmod.run_plan(spec)
        unsure = since.unsure_lines()
        current_profiles = {"schema_version": 1, "environments": spec.get("environments", {}),
                            "agent_configurations": spec.get("agent_configurations", {})}
        elsewhere = runner.place_problem(spec)
        if elsewhere:
            kind, blocker = "changed", elsewhere
        elif meta.get("task_prompt_sha256") and meta["task_prompt_sha256"] != spec["task"]["prompt_sha256"]:
            kind = "changed"
            blocker = ("This output folder holds attempts of a different task prompt. Use a fresh output folder "
                       "to run the current task; the recorded attempts keep their original prompt.")
        elif meta.get("normalized_profiles") and \
                runner._profile_contract(specmod.as_today(spec, meta["normalized_profiles"])) != runner._profile_contract(current_profiles):
            kind = "changed"
            blocker = ("The environment or agent profiles changed after this output folder was started. "
                       "Use a fresh output folder.")
        elif settings := runner.contract_changes(runner.saved_contract(out, meta, spec), runner.cells_contract(spec)):
            kind = "changed"
            blocker = ("These attempts were recorded with other settings ("
                       + "; ".join(settings[:3])
                       + "). Run again in a fresh output folder so the results stay comparable.")
        elif "task_inputs" not in meta:
            kind = "changed"
            blocker = ("These attempts carry no record of the checks and task inputs they were made with, so no "
                       "attempt can be added to them. Use a fresh output folder.")
        elif not runner.same_inputs(specmod.as_today(spec, meta["task_inputs"]), runner.task_inputs(spec)) \
                or runner.checked_otherwise(spec):
            kind = "changed"
            blocker = ("The success checks, the setup, preflight or cleanup commands, or the task inputs changed "
                       "after this output folder was started. Use a fresh output folder; the recorded attempts "
                       "keep their original checks.")
        elif may_run := [f"{r['id']}: {r['worker_may_run']}" for r in runs if r["worker_may_run"]]:
            kind = "worker"
            blocker = "Worker cleanup is not confirmed. " + "\n".join(may_run)
        elif len(done) < len(planned) and runner.finishes(spec, since, plan):
            unsure = [runner.finished_as_begun(since), *unsure]
        elif since.refused():
            kind = "changed"
            blocker = (f"This changed after this output folder was started: {inputfiles.listing(since.refused())}. The worker or a "
                       "check may depend on it, so the recorded results are not today's. " + FRESH_OR_UNDO + runner.can_finish(spec, since, plan).removeprefix("."))
        elif planned and len(done) == len(planned):
            kind = "complete"
            blocker = ("Every planned attempt in this output folder has finished. Add another attempt (same folder, "
                       "comparable conditions) or use a fresh output folder.")
    try:
        project_files.question(out)
    except specmod.SpecError as exc:
        kind, blocker = "question", str(exc)
    left, left_call = left_worker.problems_of(spec, CLI) if spec else ("", "")
    if left and kind in (None, "complete", "question"):
        kind, blocker = "left_worker", left[0].upper() + left[1:]
    lock = _foreign_lock(out)
    if lock and kind is None:
        kind, blocker = "lock", lock
    # An attempt whose ajx was killed under the worker too: a start finishes its report as after Ctrl-C.
    pending = [r["id"] for r in started if not r["complete"]
               and (r["execute"]["status"] in runner.TERMINAL or r["execute"]["status"] == "running" and r["abandoned"])]
    unstarted = [r["id"] for r in planned if not r["has_state"]]
    return {"dir": str(out), "short": _short(out), "exists": Path(out).is_dir(), "started": len(started),
            "planned": len(planned), "complete": len(done), "blocker": blocker, "blocker_kind": kind, "left_call": left_call[:1].upper() + left_call[1:] or None,
            "resumable": bool(started) and not blocker, "pending_reports": pending, "unstarted": unstarted,
            "to_start": [r["id"] for r in planned if r["to_start"]],
            "start_calls": _start_calls(spec, runs) if spec and not blocker else None,
            "attempts_exist": any(r["has_state"] for r in runs),
            "index": "index.html" if (Path(out) / "index.html").is_file() else None,
            "kept_pages": kept_pages(out),
            "unsure": unsure}


def _start_calls(spec, runs):
    """Every model call that a start can make, counted from what is on record: the worker of each attempt that has none
    yet, the calls for its report, and one that compares the attempts."""
    if {c["harness"] for c in spec["cells"]} | {spec["reporter"]["harness"]} == {"console-demo"}:
        return {"workers": 0, "reports": 0, "compares": 0, "text": "The demo calls no model, so this costs nothing."}
    workers, owed = sum(r["to_start"] for r in runs if r["planned"]), [r for r in runs if r["report_calls"]]
    reports = sum(r["report_calls"] for r in owed)
    compares = int(sum(bool(r["report_calls"] or r["asks"].get("count")) for r in runs) > 1)   # none when the kept one still fits
    parts = [f"{workers} worker run{'' if workers == 1 else 's'}"] if workers else []
    parts += [f"up to {reports} for the report{'' if len(owed) == 1 else 's'}"] if reports else []
    text = ", then ".join(parts)
    if compares:
        text += (", and " if text else "") + "1 that compares the attempts"
    return {"workers": workers, "reports": reports, "compares": compares, "text": f"Model calls: {text or 'none'}."}


def _place(spec, cell):
    profile = specmod.environment_for(spec, cell)
    if profile and profile.get("backend") == "container":
        limits = profile.get("limits") or {}
        facts = [f"image {str(profile.get('image') or '')[:19]}\u2026",
                 "network: " + ("none" if profile.get("network") == "none" else "bridge (can reach your network and the internet)"),
                 "runs as a non-root user; files outside its folders are not visible"]
        if limits:
            facts.append(f"limits: {limits.get('cpus')} CPU, {limits.get('memory_mb')} MB, "
                         f"{limits.get('lifetime_seconds')} s lifetime")
        return {"kind": "container", "label": "In a container on your machine",
                "summary": "The worker runs inside a local Docker container with the restrictions below.",
                "facts": facts, "required": profile.get("required") or [], "sandbox": True}
    if profile:
        return {"kind": "local-profile", "label": "On your machine, with a fresh profile",
                "summary": "Fresh home, configuration and workspace folders. Not a sandbox: the worker runs as you "
                           "and can still reach your files and network.",
                "facts": [], "required": [], "sandbox": False}
    conf = cell.get("runner") or spec.get("runner") or {"type": "local"}
    kind = conf if isinstance(conf, str) else conf.get("type", "local")
    if kind == "local":
        return {"kind": "local", "label": "On your machine",
                "summary": f"The worker runs as you in a fresh folder under {_short(spec['trial']['workspace_root'])}. "
                           "Not a sandbox: it can read and change what you can, and use your network.",
                "facts": [], "required": [], "sandbox": False}
    return {"kind": kind, "label": f"Through the {kind} runner",
            "summary": "A legacy runner wraps the worker; see the trial file for its isolation.", "facts": [],
            "required": [], "sandbox": False}


def _signin(spec, cell):
    try:
        auth = specmod.auth_for(spec, cell)
    except Exception as exc:  # noqa: BLE001
        return {"profile": cell.get("auth"), "type": None, "description": f"unavailable: {known_values.message(exc)}"}
    desc = getattr(type(auth), "description", "") or ""
    if auth.plugin_name == "inherit":
        desc = "Uses the login and settings this agent CLI already has on your machine."
    return {"profile": auth.profile, "type": auth.plugin_name, "description": desc,
            "isolates_config": bool(auth.isolates_config)}


def _check_view(c):
    t = c.get("type")
    if t == "shell":
        detail = c.get("run")
    elif t == "file_exists":
        detail = str(c.get("path")) + (f" containing /{c['contains']}/" if c.get("contains") else "")
    elif t == "http":
        detail = str(c.get("url") or "")
    else:
        detail = json.dumps({k: v for k, v in c.items() if k not in ("name", "type")}, default=str)[:200]
    return {"name": c.get("name"), "type": t, "location": c.get("location"), "detail": _clip(detail, 400)}


_OWN_NOTES = {}   # the last answer, for a moment: the page asks every few seconds, and a project can have thousands of files


def _runs_as_you(trial, plan, spec):
    key, said = (str(trial), plan), _OWN_NOTES.get("last")
    if not said or said[0] != key or time.monotonic() - said[2] > 10:   # the plan does not cover a script outside the project
        said = _OWN_NOTES["last"] = key, "".join(unrun_setup.own_notes(spec, [(c, 1) for c in spec["cells"]])), time.monotonic()
    return said[1]


def _trial_view(trial, spec, error, out, plan):
    data = Path(trial).read_bytes() if Path(trial).is_file() else b""
    text = data.decode("utf-8", "replace").replace("\r\n", "\n").replace("\r", "\n")
    raw = _raw(trial)
    view = {"path": str(trial), "short": _short(trial), "dir": str(Path(trial).parent),
            "sha256": sha256_bytes(data),  # what _write_trial checks (CRLF files too)
            "error": error, "text_size": len(text)}
    pp = prompt_path(trial, spec)
    prompt_bytes = pp.read_bytes() if pp and pp.is_file() else b""
    prompt_text = prompt_bytes.decode("utf-8", "replace")
    view["prompt"] = {"path": str(pp) if pp else None, "short": _short(pp) if pp else None, "text": prompt_text,
                      "sha256": sha256_bytes(prompt_bytes), "lint": lint_prompt(prompt_text)}
    if not spec:
        t = raw.get("trial") or {}
        view.update(id=t.get("id"), product=t.get("product"), output_dir=str(out), cells=[], checks=[])
        return view
    t, task = spec["trial"], spec["task"]
    raw_cells = raw.get("cells") or []
    cells = []
    for c in spec["cells"]:
        source = c.get("group") or c["id"]
        index = next((i for i, rc in enumerate(raw_cells) if rc.get("id") == source), None)
        harness = specmod.harness_for(spec, c["harness"])
        cells.append({"id": c["id"], "harness": c["harness"], "model": c.get("model"), "config": c.get("config"),
                      "raw_index": index, "model_editable": index is not None and "models" not in raw_cells[index],
                      "verified_live": bool(harness.verified_live), "installed": _safe_available(harness),
                      "place": _place(spec, c), "signin": _signin(spec, c),
                      "budget_enforced": c["harness"] == "claude-code"})
    seen = {}
    for d in sorted((Path(out) / "runs").glob("*")) if (Path(out) / "runs").is_dir() else []:
        harness_name = (((_run_state(d)).get("execute") or {}).get("requested") or {}).get("harness")
        for mid in ((read_json(d / "telemetry.execute.json", {}) or {}).get("model_ids") or []):
            if harness_name and mid and mid not in seen.setdefault(harness_name, []):
                seen[harness_name].append(mid)
    for cell in cells:
        cell["model_suggestions"] = KNOWN_MODELS.get(cell["harness"], []) + seen.get(cell["harness"], [])
        cell["model_hint"] = model_catalog.hint(cell["harness"])
    rep = spec["reporter"]
    view.update({
        "id": t["id"], "product": t["product"], "output_dir": t["output_dir"], "workspace_root": t["workspace_root"],
        "timeout_seconds": t["timeout_seconds"], "narrate_timeout_seconds": t["narrate_timeout_seconds"],
        "repetitions": t["repetitions"], "parallel": t["parallel"], "max_budget_usd": t.get("max_budget_usd"),
        "materials": task.get("materials") or [], "human": task.get("human"),
        "fixture_dir": _short(task["fixture_dir"]) if task.get("fixture_dir") else None,
        "identity_cmd": task.get("identity_cmd"),
        "checks": [_check_view(c) for c in spec["verify"]],
        "setup": [c.get("name") for c in spec["setup"]], "teardown": [c.get("name") for c in spec["teardown"]],
        "preflight": [c.get("name") for c in spec["preflight"]],
        "runs_as_you": _runs_as_you(trial, plan, spec),   # before any check, for one press checks and starts
        "report_payer": unrun_setup.report_payer(spec, [(c, 1) for c in spec["cells"]]),
        "cells": cells, "reporter": {"harness": rep.get("harness"), "model": rep.get("model"), "auth": rep.get("auth"),
                                     "model_suggestions": KNOWN_MODELS.get(rep.get("harness"), []) + seen.get(rep.get("harness"), []),
                                     "model_hint": model_catalog.hint(rep.get("harness"))},
        "shell_startup": t.get("shell_startup"), "account_task": bool(task.get("identity_cmd") or spec["preflight"]),
    })
    return view


def _safe_available(harness):
    try:
        return bool(harness.available())
    except Exception:  # noqa: BLE001
        return False


def _log_tail(trial, name, lines=40):
    if not name:
        return []
    path = state_dir(trial) / "logs" / Path(str(name)).name
    try:
        with open(path, "rb") as fh:
            fh.seek(0, os.SEEK_END)
            fh.seek(max(0, fh.tell() - 16384))
            data = fh.read().decode("utf-8", "replace")
    except OSError:
        return []
    return data.splitlines()[-lines:]


def _last(entries, *kinds):
    return next((e for e in reversed(entries) if e.get("kind") in kinds), None)


def _approval(entries, plan):
    last = _last(entries, "approved")
    if not last:
        return {"state": "none"}
    return {"state": "valid" if last.get("plan") == plan else "stale", "at": last.get("at"), "via": last.get("via"),
            "actor": last.get("actor"), "quote": last.get("quote"), "plan": str(last.get("plan") or "")[:12]}


def _pending_start(entries, ready):
    """A start the user asked for that is still checking readiness. A request nothing followed (the
    server stopped mid-check) stops counting once its check is no longer running."""
    req = _last(entries, "start_requested")
    if not req or any(e["n"] > req["n"] and e.get("kind") in ("start_blocked", "job_started") for e in entries):
        return None
    age = _seconds_since(req.get("at"))
    if ready.get("status") == "checking" or (age is not None and age < 15):
        return {"at": req.get("at"), "actor": req.get("actor")}
    return None


def _process(trial, entries, job, out, ready, restarting=None):
    lock = _lock(out, specmod.output_name(trial, _output_name(trial)))
    last_job = _last(entries, "job_started")
    view = {"state": "idle", "stale_lock": bool(lock and lock["same_host"] and not lock["alive"]),
            "log": (job or last_job or {}).get("log"), "log_tail": _log_tail(trial, (job or last_job or {}).get("log"))}
    if job:
        stop = _last(entries, "stop_requested")
        stopping = bool(stop and int(stop.get("pid") or 0) == int(job.get("pid") or -1)
                        and stop.get("job_n") == job.get("n"))
        view.update(state="stopping" if stopping else ("running" if job.get("job") in ("run", "stages") else "busy"),
                    job=job.get("job"), pid=job.get("pid"), since=job.get("at"), by=job.get("actor"),
                    command=job.get("command"), outside=bool(job.get("outside")), runs=job.get("runs"), elsewhere=bool(job.get("elsewhere")),
                    paused=_suspended(job.get("pid")))
        if view["state"] == "running":
            view["unplaced"] = (_unplaced_job(trial, out, job) or {}).get("text")
        asked = _last(entries, "restart_requested", "start_blocked")
        view["restarting"] = bool(asked and asked["kind"] == "restart_requested" and asked.get("job_n") == job.get("n"))
    elif ready.get("status") == "checking":
        view["state"] = "checking"
    elif _pending_start(entries, ready):
        view["state"] = "starting"
    if restarting is not None:   # the console that does it knows
        view["restarting"] = restarting
        if restarting and view["state"] == "idle":   # between the old run's end and the setup check
            view["state"] = "starting"
    asked = _last(entries, "restart_requested")   # another run can have been started since, outside the console
    view["restart_taken_back"] = _restart_taken_back(entries) and (not job or asked.get("job_n") == job.get("n"))
    return view


def _restart_taken_back(entries):
    """The last start somebody asked for was a restart, and the person took it back."""
    last = _last(entries, "start_requested", "restart_requested", "run_again", "start_blocked", "job_started")
    return bool(last and last.get("taken_back"))


def describe(e):
    """One line a person can read, shared by the page and `ajx console since`."""
    k = e.get("kind")
    if k == "approved":
        text = f"Approved plan {str(e.get('plan'))[:7]} " + ("in chat" if e.get("via") == "chat" else "in the console")
        return text + (f": \u201c{e['quote']}\u201d" if e.get("quote") else "")
    if k == "job_started":
        job = e.get("job")
        if job == "run":
            return "Started the run" + (f" ({e['via']})" if e.get("via") == "chat" else "")
        if job == "stages":
            return f"Started: {STAGE_SETS.get(e.get('stages'), e.get('stages'))} for {e.get('run')}"
        return "Rebuilding the reports (no model calls)" if job == "report" else f"Started {job}"
    if k == "job_finished":
        what = {"run": "The run", "stages": "The recovery command", "report": "Rebuilding reports"}.get(e.get("job"), "A command")
        if e.get("summary"):
            return f"{what} {e['summary']}"
        code = e.get("exit_code")
        if code is None:
            return f"{what} ended"
        return f"{what} finished" if code == 0 else (f"{what} was stopped" if code in (130, -2) else f"{what} ended with exit {code}")
    if k == "run_again":
        if e.get("runs"):
            where = "this output folder" if e.get("mode") == "same-folder" else "a fresh output folder"
            return f"Run again in {where}: {agents(e['runs'])}"
        return ("Run again: one more attempt in this output folder" if e.get("mode") == "same-folder"
                else "Run again: a fresh output folder")
    if k == "left_stopped":
        return (f"Stopped the worker that a dead ajx left ({e.get('run')}). Its cleanup did not run: the trial file cannot "
                "name the attempt now")
    if k == "restart_requested":
        return "Restart: stop this run (AJX cleans up first), then run again"
    labels = {
        "stop_requested": "Asked the run to stop. AJX cleans up (teardown, release, archive) before it exits.",
        "check_started": "Checking readiness (ajx validate, then ajx doctor)",
        "check_stopped": "Ended the readiness check before it was done",
        "start_requested": "Asked to check readiness, then start",
        "prompt_edited": "Changed the task prompt",
        "trial_edited": "Edited trial.toml",
        "console_started": "Opened the console",
        "console_stopped": "Closed the console",
        "shutdown_requested": "Asked the console to stop (runs keep going)",
        "again_undone": "Put trial.toml back as it was before Run again",
    }
    if k in labels:
        return labels[k]
    if k == "checked":
        return "Readiness: " + ("not ready" if e.get("status") != "ready" else "not fully checked" if e.get("unchecked") else "ready")
    if k == "start_blocked":
        if e.get("taken_back"):
            return "Took the restart back: no new attempt starts"
        return f"Did not start: {e.get('reason')}"
    if k == "settings_changed":
        return "Changed settings: " + ", ".join(e.get("changes") or [])
    if k == "plan_changed":
        items = e.get("changes") or []
        return "Changed the plan: " + ("; ".join(items[:3]) + (f"; and {len(items) - 3} more" if len(items) > 3 else "")
                                       if items else "no visible change")
    if k == "fresh_output":
        return f"Switched to a fresh output folder: {e.get('output_dir')}" + (
            f" (attempts per worker: {e['attempts']}, as planned)" if e.get("attempts") is not None else "")
    if k in ("message", "note", "progress"):
        return str(e.get("text") or "")  # the actor says who wrote it
    if k == "attempt_added":
        return "Added one attempt per worker: " + ". ".join(e.get("changes") or [])
    if k == "exported":
        return f"Exported {e.get('run')} for sharing"
    return str(k)


def _entry_text(e):
    """An entry as the page and `ajx console since` tell it. One that did not start can hold a command, so it stays whole:
    _log_tail reads no more than this."""
    return _clip(describe(e), 16384 + 600 if str(e.get("summary")).startswith(_NOT_STARTED) else 600)


def _entry_view(e, texts=None, replied=()):
    view = {"n": e.get("n"), "at": e.get("at"), "actor": e.get("actor"), "kind": e.get("kind"),
            "text": _entry_text(e), "reply_to": e.get("reply_to")}
    if e.get("reply_to") and texts:
        view["reply_to_text"] = _clip(texts.get(e["reply_to"]), 160) or None
    if e.get("kind") == "message":
        view["answered"] = e.get("n") in replied
    return view


# The "checks" item of the Best result checklist (internal/advice in the Go CLI; a test compares the words).
NO_SUCCESS_CHECK = "No success check: AJX can only report what the worker said it did."


def _start_readiness(spec, error, complete, ready, process, output, lock):
    """(ready to start, why not). It reads what the page's Start card reads (startState in
    console.js): the trial error, the process, the output folder's blocker, the plan and the last
    check; a warning of that check and a missing success check count too. `plan.complete` alone
    only says that the plan can be fingerprinted."""
    if spec is None:
        return False, [f"The trial file has an error: {error}"]
    reasons = []
    if process.get("state") in ("running", "stopping", "checking", "starting", "busy"):
        reasons.append(f"A run or a check is in progress ({process['state']}).")
    if output.get("blocker"):
        reasons.append(str(output["blocker"]))
    if not complete:
        reasons.append("The starting files or trial plugins are too large to fingerprint for approval. "
                       "Start this trial with ajx run.")
    if process.get("stale_lock"):
        reasons.append("The runner of an earlier start is no longer active. Inspect the interrupted attempt first.")
    if lock and lock != output.get("blocker"):
        reasons.append(lock)
    if not any(isinstance(c, dict) for c in spec.get("verify") or []):
        reasons.append(NO_SUCCESS_CHECK)

    def words(key):
        """A hand-edited check file: only a list counts and only its strings are words. At most
        ten are shown, each clipped, so the answer stays short."""
        value, notes = ready.get(key), ready.get("notes")
        notes = notes if isinstance(notes, list) else []   # a note is no reason
        found = [item for item in value if isinstance(item, str) and item not in notes] if isinstance(value, list) else []
        return [_clip(item, 200) for item in found[:10]], max(len(found) - 10, 0)
    if not ready.get("current") or ready.get("status") not in ("ready", "not_ready"):
        reasons.append("The setup has not been checked for this plan. A start checks it first: "
                       "ajx validate, then ajx doctor.")
    elif ready["status"] == "not_ready":
        why, more = words("problems")
        why += [f"and {more} more"] if more else []
        reasons.append("The last setup check failed: " + "; ".join(why) if why else "The last setup check failed")
    else:
        warnings, more = words("warnings")
        reasons += [f"Warning from the last check: {w}" for w in warnings]
        reasons += [f"The last check gave {more} more warnings."] if more else []
    return not reasons, reasons


def snapshot(trial, *, feed_limit=14, skip=(), restarting=None):
    trial = trial_file(trial, gone_ok=True)
    spec, error = load(trial)
    _remember_output(trial, spec)
    out = output_dir(trial, spec)
    entries, _ = read_entries(trial)
    if reconcile(trial, entries, skip=skip):
        entries, _ = read_entries(trial)
    plan = plan_info(trial, spec)
    ready = readiness(trial, plan["sha"])
    job = active_job(trial, entries, out)
    runs = _runs(spec, out, feed_limit)
    journal_progress(trial, out, spec)
    entries, _ = read_entries(trial)
    _last_tries(runs, entries)
    each, own = _own_files(spec, out)
    gone, own = [part for part in own if part.get("reports")], [part for part in own if not part.get("reports")]
    for run in runs:
        run["own_files"] = each.get(run["id"])
        run["cleanup_left"] = None
    output = _output(spec, out, runs)
    if output["blocker_kind"] == "changed" and own:
        output["blocker"] = output["blocker"].replace(FRESH_OR_UNDO, BRING_BACK_OR_FRESH if any(part["kept"] for part in own) else LOOK_FIRST, 1)
    (reps, same), (_, fresh) = (_again_runs(spec, out, mode, entries) for mode in ("same-folder", "fresh-folder"))
    output["run_again"] = {"same_folder": same, "fresh_folder": fresh, "later": _later_says(spec, out, reps)}
    process = _process(trial, entries, job, out, ready, restarting)
    # As `ajx status` says it, of a cleanup that has no recorded end. A run that is at work can still do it.
    for left in left_cleanups.in_folder(trial, out, _run_state) if process["state"] == "idle" else ():
        for run in runs:
            if run["id"] == left["id"] and run["teardown"] is None and not run["abandoned"] and not run["worker_may_run"]:
                run["cleanup_left"] = left
    started = any(r["has_state"] for r in runs)
    lock_reason = ("Locked while a run or command is in progress." if job else
                   "This output folder already holds attempts of this task. Use a fresh output folder to change "
                   "the task; recorded attempts keep their original prompt." if started else None)
    settings_lock = ("Locked while a run or command is in progress." if job else
                     "Locked for this output folder: its attempts used these settings. To change them, run again "
                     "in a fresh output folder." if started and not error else None)  # a broken file can be repaired
    texts = {m["n"]: m.get("text") for m in entries if m.get("kind") == "message"}
    replied = {m.get("reply_to") for m in entries if m.get("kind") == "note"}
    try:
        plan_model = plan_edit.read_model(trial)
        plan_options = plan_edit.options(trial, plan_model)
        plan_options["prompt_lint"] = [list(x) for x in PROMPT_LINT]
    except Exception:  # noqa: BLE001 - an unreadable trial shows its error; the editor waits for a fix
        plan_model, plan_options = None, None
    ready_to_start, not_ready = _start_readiness(spec, error, plan["complete"], ready, process, output, _foreign_lock(out))
    return {
        "schema": SCHEMA, "generated_at": now(),
        "trial": _trial_view(trial, spec, error, out, plan["sha"]),
        "plan": {"sha": plan["sha"], "short": plan["sha"][:12], "complete": plan["complete"], "covers": plan["covers"],
                 "parts": plan["parts"],
                 "approval": _approval(entries, plan["sha"]), "ready_to_start": ready_to_start, "not_ready": not_ready},
        "readiness": ready,
        "process": process,
        "output": output,
        "runs": runs,
        "journal": {"cursor": entries[-1]["n"] if entries else 0,
                    "entries": [_entry_view(e, texts, replied) for e in entries[-80:]]},
        "agent": presence(trial),
        "console": _console_view(trial),
        "pending_start": _pending_start(entries, ready),
        "start_dropped": _start_dropped(entries),
        "start_waits": _start_waits(trial, entries),
        "left_cleanups": left_cleanups.folders(trial, out, entries, _run_state),
        "own_files": own, "gone_reports": gone,
        "locks": {"prompt": lock_reason, "settings": settings_lock, "kind": "job" if job else "attempts" if started else None},
        "plan_model": plan_model,
        "plan_options": plan_options,
        "vocabulary": {"labels": {k: list(v) for k, v in LABELS.items()},
                       "statuses": {k: list(v) for k, v in STATUSES.items()}, "meanings": label_meanings()},
    }


def _console_view(trial):
    info = read_json(_server_path(trial), {}) or {}
    return {"started_at": info.get("started_at"), "pid": info.get("pid")}


# --------------------------------------------------------------------------- agent view

def _headline(snap):
    proc, out, runs = snap["process"], snap["output"], snap["runs"]
    if snap["trial"].get("error") and proc["state"] not in ("running", "stopping"):
        head = "The trial configuration is invalid: " + snap["trial"]["error"]
    elif proc.get("stale_lock"):
        head = "The runner is no longer active; inspect the interrupted attempt and resume cleanup before trusting its results"
    elif proc["state"] in ("running", "stopping"):
        active = [f"{r['id']} at {r['current']}" for r in runs if r.get("current") and not r["abandoned"]]
        head = ("Stopping the run" if proc["state"] == "stopping" else "A run is in progress") + \
               (": " + ", ".join(active) if active else "")
        if proc.get("paused"):
            head += (". AJX itself is paused in its terminal (Ctrl-Z): the worker goes on, and its time limit does not end it "
                     "until AJX goes on. Type fg there, or stop the run")
        if snap["trial"].get("error"):
            head += ". The trial file cannot be used now: " + snap["trial"]["error"]
    elif proc["state"] in ("checking", "starting"):
        head = "Checking readiness" + (" before starting" if proc["state"] == "starting" else "")
    elif proc["state"] == "busy":
        head = "Rebuilding the reports"
    elif out["blocker_kind"] == "left_worker":
        head = out["blocker"]
    elif out["started"]:
        parts = []
        for r in runs:
            if not r["started"]:
                continue
            verified = ("" if r["abandoned"]["worker"] == abandoned.ELSEWHERE else "abandoned, ") + r["abandoned"]["short"] if r["abandoned"] else _verified_words(r)
            asks = r["asks"]
            parts.append(f"{r['id']}: {verified}, " + (f"{asks['count']} asks" if asks["status"] == "ready" else f"asks {asks['status']}"))
        head = f"{out['complete']} of {out['planned']} attempts finished" + ("; " + "; ".join(parts) if parts else "")
    elif snap["plan"]["approval"]["state"] == "valid":
        head = "Approved but not started"
    else:
        head = "Not started. The user reviews and starts the trial in the console."
    return head


OWN_FILES_FIRST = ("start anything, here or in a fresh output folder, before the user has decided about their own files (own_files): "
                   "a new worker gets their folder as it is now")


def since(trial, cursor=0, touch=True):
    """What changed after `cursor`, for an agent catching up before it replies."""
    trial = trial_file(trial, gone_ok=True)
    snap = snapshot(trial, feed_limit=3)
    trial_error = snap["trial"].get("error")
    if trial_error:
        snap["readiness"] = {**snap["readiness"], "status": "invalid", "current": True,
                             "problems": [*(snap["readiness"].get("problems") or []), trial_error]}
        snap["output"] = {**snap["output"], "blocker": trial_error, "blocker_kind": "invalid_trial"}
    entries, _ = read_entries(trial, cursor)
    new_cursor = snap["journal"]["cursor"]
    if touch:
        touch_agent(trial, "seen")
    all_entries, _ = read_entries(trial)
    replied = {e.get("reply_to") for e in all_entries if e.get("kind") == "note"}
    messages = [{"n": e["n"], "at": e.get("at"), "text": e.get("text"), "about": e.get("about")}
                for e in all_entries if e.get("kind") == "message" and e["n"] not in replied]
    where, short = short_trial(trial), snap["plan"]["short"]
    do_not = [f"approve, start, stop or retry for the user. If they approve in chat, run `{CLI} console start {where} "
              f"--plan {short} --quote \"<their words>\"`"]
    kind, busy = snap["output"]["blocker_kind"], snap["process"]["state"] in ("running", "stopping", "busy", "starting", "checking")
    if snap["own_files"] and not busy:
        do_not.append(OWN_FILES_FIRST)
    if busy:
        do_not.append("start another run or edit the trial while this one is in progress")
    elif kind == "complete":
        more = snap["output"]["run_again"]["later"]
        do_not.append(f"start again: every planned attempt finished. To run it again, use `{CLI} console again {where} "
                      f"--same-folder` (starts {agents(snap['output']['run_again']['same_folder'])}) or `--fresh-folder` "
                      f"(starts {agents(snap['output']['run_again']['fresh_folder'])}), with the user's approval of that number"
                      + (f". Tell them this of `--same-folder` too: {more}" if more else ""))
    elif kind == "changed":
        do_not.append("start in this output folder: the task, its files or profiles changed. Offer a fresh output folder")
    elif kind == "question":
        do_not.append("start in this output folder, or answer for the user: which reports stay is theirs to say. Show them the blocker")
    elif kind in ("worker", "left_worker"):
        do_not.append("start in this output folder or say that its worker has ended: only the user can look. Show them the blocker")
    if snap["output"]["started"] and kind != "changed":
        do_not.append("edit the task prompt, models or limits for this output folder; to change them, offer "
                      f"`{CLI} console again {where} --fresh-folder`")
    if snap["readiness"].get("needs_ack") and snap["readiness"].get("warnings"):
        do_not.append("pass --accept-warnings unless the user accepted those readiness warnings in their own words")
    info = server_info(trial)
    out, own = Path(snap["output"]["dir"]), [project_files.line(part) for part in snap["own_files"] + snap["gone_reports"]]
    return {
        "schema": SCHEMA, "trial": str(trial), "trial_error": trial_error, "since": cursor, "cursor": new_cursor,
        "headline": _headline(snap).rstrip(".") + "." + "".join(f" {line}" for line in own) + "".join(f" {r['abandoned']['text']}." for r in snap["runs"] if r["abandoned"])
        + "".join(f" The cleanup of {r['id']} is not confirmed: {r['cleanup_left']['why']}." for r in snap["runs"] if r["cleanup_left"])
        + "".join(f" {r['id']}: {r['container_left']}." for r in snap["runs"] if r["container_left"] and not r["cleanup_left"])
        + (f" {snap['output']['left_call']}" if snap["output"]["left_call"] else "")
        + "".join(f" Cleanup not confirmed in the earlier output folder {f['dir']}: {attempt_list([a['id'] for a in f['attempts']])}."
                  for f in snap["left_cleanups"])
        + (f" A start was dropped: {snap['start_dropped']['reason']}." if snap["start_dropped"] else "") + (f" {len(messages)} message(s) for you." if messages else ""),
        "changes": [{"n": e["n"], "at": e.get("at"), "actor": e.get("actor"), "kind": e.get("kind"),
                     "text": _entry_text(e)} for e in entries],
        "messages_for_agent": messages,
        "plan": {"sha": short, "complete": snap["plan"]["complete"], "approval": snap["plan"]["approval"],
                 "ready_to_start": snap["plan"]["ready_to_start"], "not_ready": snap["plan"]["not_ready"], "runs_as_you": snap["trial"].get("runs_as_you") or "",
                 "report_payer": snap["trial"].get("report_payer") or ""},
        "readiness": {"status": snap["readiness"].get("status"), "current": snap["readiness"].get("current"),
                      "problems": snap["readiness"].get("problems") or [],
                      "warnings": snap["readiness"].get("warnings") or [],
                      "warnings_need_acceptance": bool(snap["readiness"].get("needs_ack")),
                      "unchecked": bool(snap["readiness"].get("unchecked")), "note": snap["readiness"].get("note") or ""},
        "process": {k: snap["process"].get(k) for k in ("state", "job", "pid", "since", "by", "command", "stale_lock", "unplaced")},
        "output": {k: snap["output"][k] for k in ("dir", "started", "planned", "complete", "blocker", "blocker_kind", "left_call",
                                                   "index", "pending_reports", "unstarted", "to_start", "start_calls",
                                                   "run_again", "unsure")},
        "left_cleanups": snap["left_cleanups"], "own_files": own,
        "runs": [{"id": r["id"], "stage": r["current"], "complete": r["complete"], "model": r.get("model"),
                  "verified": (r.get("verify") or {}).get("outcome"),
                  "verified_doubt": (r.get("verify") or {}).get("doubt"), "cleanup": r["teardown"], "cleanup_note": r.get("teardown_note") or None,
                  "exit_code": (r.get("result") or {}).get("exit_code"),
                  "stop_reason": (r.get("result") or {}).get("stop_reason"),
                  "error": (r.get("result") or {}).get("error"),
                  "could_not_start": (r.get("result") or {}).get("could_not_start"),
                  "asks": r["asks"].get("count") if r["asks"]["status"] == "ready" else r["asks"]["status"],
                  "review_status": r["review_status"],
                  "files": {k: str(out / v) for k, v in r["links"].items()}, "abandoned": r["abandoned"], "cleanup_left": r["cleanup_left"]} for r in snap["runs"] if r["started"]],
        "console": {"running": info is not None, "url": info["url"] if info else None,
                    "results_url": info["url"] + "&tab=results" if info else None},
        "do_not": do_not,
    }


def wait(trial, cursor=0, timeout=90):
    """Block until the journal gains an entry after `cursor` (an action, or a run milestone such as
    verification or a finished report), or `timeout` seconds pass; then return `since`."""
    trial = trial_file(trial, gone_ok=True)
    timeout = max(1, min(int(timeout), 3600))
    deadline = time.time() + timeout
    touch_agent(trial, "watching", until=deadline)
    woke = "timeout"
    try:
        while time.time() < deadline:
            spec, _ = load(trial)
            journal_progress(trial, output_dir(trial, spec))
            reconcile(trial, read_entries(trial)[0])
            if read_entries(trial)[1] > cursor:
                woke = "journal"
                break
            time.sleep(1)
    finally:
        touch_agent(trial, "seen")
    result = since(trial, cursor, touch=False)
    result["woke"] = woke
    return result


def note(trial, text, reply_to=None, actor="agent"):
    trial = trial_file(trial)
    text = " ".join(str(text).split())
    if not text:
        raise ConsoleError("a note needs text")
    if reply_to is not None and not any(e["n"] == reply_to and e.get("kind") == "message"
                                        for e in read_entries(trial)[0]):
        raise ConsoleError(f"#{reply_to} is not a message from the user; `ajx console since` lists those under "
                           "messages_for_agent")
    entry = record(trial, actor, "note", text=_clip(text, MAX_TEXT), reply_to=reply_to)
    touch_agent(trial, "seen")
    return entry


# --------------------------------------------------------------------------- actions

def _ensure_idle(trial, entries=None):
    spec, _ = load(trial)
    if entries is None:
        entries, _ = read_entries(trial)
    job = active_job(trial, entries, output_dir(trial, spec))
    if job:
        raise Conflict(f"{job.get('command') or 'a command'} is still running (pid {job.get('pid')}){job.get('ways') or ''}")
    return spec


def _plan_mismatch(plan, current):
    """What the caller named, when it is not the current plan; None when it is. A caller that names
    no plan is refused like one that names a wrong plan: nothing is approved or started for a plan
    nobody named."""
    given = str(plan or "").strip().lower()
    if plan is None or len(given) < 7 or not current.startswith(given):
        return given[:12] or "nothing"
    return None


def preflight_start(trial, plan=None):
    """Checks that need no waiting; the caller then checks readiness and launches. `plan` may be the
    full plan id or a prefix of at least 7 characters (as `since` prints it)."""
    trial = trial_file(trial)
    spec, error = load(trial)
    if error:
        raise ConsoleError(f"the trial file has an error: {error}")
    info = plan_info(trial, spec)
    current = info["sha"]
    shown = _plan_mismatch(plan, current)
    if shown:
        raise Conflict(f"plan mismatch: you passed {shown}, the current plan is {current[:12]}. "
                       "The trial file, task, starting files or plugins changed after review, or the id is mistyped. "
                       "`ajx console since` shows the current plan and what changed.")
    if not info["complete"]:
        raise ConsoleError("the starting files or the trial's plugins are too large to fingerprint for approval "
                           "(over 2000 files or 64 MB); start this trial with `ajx run` instead")
    _ensure_idle(trial)
    other_check(trial)
    out = output_dir(trial, spec)
    blocked = _output(spec, out, _runs(spec, out, 0))
    if blocked["blocker"]:
        raise ConsoleError(blocked["blocker"])
    _refuse_output(spec)
    return spec, current


def _refuse_output(spec):
    """What `ajx run` would refuse in the output folder, before a start. A restart asks while the run still works: how
    that run ends its worker is seen afterwards, by the start."""
    try:
        runner.refuse_start(spec)
        runner.refuse_output(spec)
    except specmod.SpecError as exc:
        raise ConsoleError(str(exc)) from None
    except runner.ProcessRecoveryError as exc:
        if not runner.lock_problem(spec["trial"]["output_dir"]):
            raise ConsoleError(str(exc)) from None


def preflight_chat_start(trial, plan):
    """preflight_start for a start asked from chat: the page shows a refusal, as it shows one that comes later."""
    trial = trial_file(trial)
    try:
        preflight_start(trial, plan)
    except ConsoleError as exc:
        record(trial, "agent", "start_blocked", reason=_clip(str(exc), 1000))
        raise


def _known_own(ready, seen):
    """The lines about the person's own things that a yes covers: those the page showed (seen), or else those of the last
    check of this plan."""
    if seen is not None:
        return seen if isinstance(seen, list) else []
    return _own_lines(ready) if ready.get("current") else []


def _may_start(ready, accept_warnings, known, via):
    """Refuse a start after a setup check that failed, or whose warnings nobody accepted. `known`: see _known_own, before
    this check ran. A line that is new since then was not seen, so accept_warnings is no yes to it."""
    if ready.get("status") != "ready":
        raise ConsoleError("not ready; the readiness check lists what to fix")
    own = [w for w in ready.get("own_things") or [] if not (accept_warnings and w in known)]
    if not own and not (ready.get("needs_ack") and ready.get("warnings") and not accept_warnings):
        return
    shown = [_clip(w, 200) for w in ready["warnings"] if w not in own][:3]
    how = (". To accept: show this to the user, and when they accept it in their own words, give the same command again "
           "with --accept-warnings" if via == "chat" else "")
    if own:
        if shown:   # the yes is for these too
            shown[0] = f"The check also said: {shown[0]}"
        raise ConsoleError("an attempt can change things of yours outside its workspace, and none starts before you accept "
                           f"that: {' | '.join(own + shown)}{how}")
    raise ConsoleError(("the readiness check could not check everything; what is open needs your acceptance before "
                        "this task starts: " if ready.get("unchecked") else
                        "the readiness check passed with warnings that need your acceptance before this task "
                        "acts in an account: ") + " | ".join(shown) + how)


def _approve_and_launch(trial, current, ready, actor, via, quote, accept_warnings, again, runs=None):
    """Record the approval of exactly this plan and launch it: every attempt that is left, or only `runs`."""
    entries, _ = read_entries(trial)
    # accepted now, or before: the next start of this plan does not ask again
    accepted = list(ready.get("warnings") or []) if accept_warnings else _own_lines(ready) or None
    if _approval(entries, current)["state"] != "valid" or accept_warnings and ready.get("own_things"):
        record(trial, actor, "approved", plan=current, via=via, quote=_clip(quote, 500) if quote else None,
               again=again, accepted_warnings=accepted)   # in full: a line that differs later is a new one
    return launch(trial, "run", ["run", str(trial), "--expect-plan", current,
                                 *(["--runs", ",".join(runs)] if runs else [])], actor,
                  plan=current[:12], via=via, runs=runs or None)


def start(trial, *, actor, via, plan=None, quote=None, accept_warnings=False, again=None, on_launch=None, gate=None,
          stop=None, seen=None):
    """Check readiness (when a check counts for this exact plan, only the part that can have changed since), record
    approval, launch `ajx run`. `gate` and the event `stop` are of the console that starts it. `seen`: the own_things that the page showed when
    accept_warnings was ticked; None: those of the last check.
    The run itself refuses to start if the plan changes after approval (--expect-plan). On a task that
    acts in an account, readiness warnings must be accepted explicitly."""
    trial = trial_file(trial)
    try:
        _, current = preflight_start(trial, plan)
        ready = readiness(trial, current)
        known = _known_own(ready, seen)
        kept = read_json(_readiness_path(trial), {})
        if not (ready["current"] and ready.get("status") == "ready" and ready.get("shell") == _shell_id() and "asks" in ready):   # an older ajx marked no line
            kept = None
        ready = check(trial, actor, current, stop=stop, kept=kept)
        _may_start(ready, accept_warnings, known, via)
        with gate or contextlib.nullcontext():
            if plan_sha(trial, load(trial)[0]) != current:
                raise Conflict("the plan changed during the readiness check; review it and start again")
            _ensure_idle(trial)
            proc, entry = _approve_and_launch(trial, current, ready, actor, via, quote, accept_warnings, again)
    except ConsoleError as exc:
        record(trial, actor, "start_blocked", reason=_clip(str(exc), 1000))
        raise
    if on_launch:
        on_launch(proc, entry)
    return entry


def run_again(trial, *, actor, via, mode, plan=None, quote=None, accept_warnings=False, on_launch=None, left=False,
              told=None, gate=None, stop=None, seen=None):
    """Start a new attempt of the same task: 'same-folder' adds one attempt for each worker to this output
    folder (the settings must be unchanged, so the attempts stay comparable) and starts only that; attempts
    that were left stay left, unless `left` (Restart here). 'fresh-folder' points output_dir at a new, empty
    folder. Finished and stopped attempts are kept, never run again. When the new attempt does not start, the
    trial file is not changed. `told`: what the page said it starts; None: nobody was told."""
    trial = trial_file(trial)
    try:
        proc, entry = _again(trial, actor, via, mode, plan, quote, accept_warnings, left, told, gate, stop, seen)
    except ConsoleError as exc:
        # A new attempt that was asked for and did not start leaves a line, as a refused Start does.
        record(trial, actor, "start_blocked", reason=_clip(str(exc), 1000))
        raise
    if on_launch:
        on_launch(proc, entry)
    return entry


def _again_preflight(trial, mode, plan):
    """What run again can check without changing anything: the mode, the trial file, the plan the
    caller named, and a same-folder attempt's unchanged settings. Restart runs it before it stops
    the run. Returns the current plan id and its two halves."""
    if mode not in AGAIN_MODES:
        raise ConsoleError(f"run again needs a mode: {' or '.join(AGAIN_MODES)}")
    spec, error = load(trial)
    if error:
        raise ConsoleError(f"the trial file has an error: {error}")
    info, file_sha, rest = _plan_parts(trial, spec)
    current = info["sha"]
    shown = _plan_mismatch(plan, current)
    if shown:
        raise Conflict(f"plan mismatch: you passed {shown}, the current plan is {current[:12]}; "
                       "`ajx console since` shows what changed")
    if not info["complete"]:
        raise ConsoleError("the starting files or the trial's plugins are too large to fingerprint for approval "
                           "(over 2000 files or 64 MB); start this trial with `ajx run` instead")
    if mode == "same-folder":
        out = output_dir(trial, spec)
        view = _output(spec, out, _runs(spec, out, 0))
        if view["blocker_kind"] in ("changed", "question"):
            raise ConsoleError(view["blocker"])
        # with the attempt that is asked for
        reps = _again_runs(spec, out, mode, [])[0]
        if reps > MAX_ATTEMPTS:
            raise _too_many()
        _refuse_output(_with_reps(spec, reps))
    elif inside := specmod.root_problem(spec, specmod.run_plan(spec)):   # before a restart stops the run
        raise ConsoleError(inside)
    else:
        for cell in spec["cells"]:
            if missing := specmod.missing_keys(spec, cell):
                raise ConsoleError(f"cell {cell['id']}: {'; '.join(missing)}")
    return current, file_sha, rest


def _again(trial, actor, via, mode, plan, quote, accept_warnings, left, told, gate, stop, seen):
    """Check the new attempt first, and edit the trial file only when it starts. That edit changes the plan id,
    so it proves the new id is the plan the caller named plus the edit and nothing else: the file it edits is
    the one whose id matched, the file on disk afterwards is the one it wrote, and everything else the id
    covers is unchanged."""
    current, file_sha, rest = _again_preflight(trial, mode, plan)
    spec = _ensure_idle(trial)
    other_check(trial)
    before = _file_text(trial)
    entries, _ = read_entries(trial)
    text, kind, fields = _build_again(trial, mode, spec, before, entries)
    out = output_dir(trial, spec)
    reps, named = _again_runs(spec, out, mode, entries)
    runs = named
    if mode != "same-folder":
        runs = None
    elif left:
        named, runs = _output(spec, out, _runs(spec, out, 0))["to_start"] + named, None
        # What can start only since the stop was not named to the person: it stays left. The others go on as they are.
        untold = [rid for rid in named if told is not None and rid not in told]
        later_ = sum(_later_runs(spec, out, reps), [])   # planned from now on, and not asked for
        if untold or later_:
            named = [rid for rid in named if rid not in untold]
            runs = [rid for rid in (f"{c['id']}-r{r}" for c, r in specmod.run_plan(_with_reps(spec, reps))) if rid not in untold and rid not in later_]
    record(trial, actor, "run_again", mode=mode, from_plan=current[:12], runs=named, pid=os.getpid())
    known = _known_own(readiness(trial, current), seen)
    ready = _check_again(trial, actor, current, text, stop)
    _may_start(ready, accept_warnings, known, via)
    changed = Conflict("the plan changed while the new attempt was being set up; nothing was started. "
                       "Look at the plan, then run again.")
    with gate or contextlib.nullcontext():
        _ensure_idle(trial)
        if plan_sha(trial, load(trial)[0]) != current:
            raise changed
        saved = _write_trial(trial, text, file_sha, actor, kind, **fields)
        try:
            info, file_now, rest_now = _plan_parts(trial, load(trial)[0])
            if file_now != saved or rest_now != rest:
                raise changed
            # shortcut: a kill between the edit above and this launch leaves the edit; it is a few milliseconds.
            proc, entry = _approve_and_launch(trial, info["sha"], ready, actor, via, quote, accept_warnings, mode, runs)
        except BaseException:
            with contextlib.suppress(ConsoleError):   # the file goes back, unless somebody changed it in between
                _write_trial(trial, before, saved, actor, "again_undone")
            raise
        # as it was written: ready says what was accepted too
        _write_private(_readiness_path(trial), {**read_json(_readiness_path(trial), {}), "plan": info["sha"]})
        if kind == "fresh_output":
            _release_abandoned(out, trial)
            _tell_old_logs(trial, out)
    return proc, entry


# ---- one yes, what it starts

def check_quote(quote):
    """Refuse an approval without words: `--quote ""` (an unset variable in a script), or one that holds
    only spaces or characters nobody sees, is not the user's yes."""
    if not any(unicodedata.category(c) not in ("Zs", "Zl", "Zp", "Cc", "Cf") for c in str(quote or "")):
        raise ConsoleError("--quote is empty, so nothing was started. Ask the user, then pass their own words.")


def attempt_list(ids):
    """Attempts named in a sentence: at most six, then how many more."""
    return ", ".join(ids[:6]) + (f" and {len(ids) - 6} more" if len(ids) > 6 else "")


def agents(ids):
    """'1 agent (a-r4)' or '2 agents (a-r4, b-r4)'."""
    if not ids:
        return "no agent"
    return f"{len(ids)} agent{'' if len(ids) == 1 else 's'} ({attempt_list(ids)})"


def _planned_reps(spec, entries):
    """The number of attempts the person planned. Run again raises `repetitions` for each attempt it adds; a
    fresh folder starts over with what was planned, unless somebody set the number after that."""
    now_, undone = spec["trial"]["repetitions"], 0
    for e in reversed(entries):
        kind = e.get("kind")
        if undone and kind in ("attempt_added", "fresh_output"):
            undone -= 1   # AJX took this edit back
            continue
        if kind == "again_undone":
            undone += 1
        if kind == "attempt_added":
            planned = e.get("planned")
            return planned if isinstance(planned, int) and planned > 0 and e.get("repetitions") == now_ else now_
        if kind in ("trial_edited", "fresh_output") or (kind in ("settings_changed", "plan_changed")
                                                        and any("attempts" in str(c) for c in e.get("changes") or [])):
            return now_
    return now_


def _with_reps(spec, reps):
    return {**spec, "trial": {**spec["trial"], "repetitions": reps}}


MAX_ATTEMPTS = 50   # the most attempts a worker can have in one output folder


def _too_many():
    return ConsoleError(f"this output folder has no room for another attempt: {MAX_ATTEMPTS} per worker is the most. "
                        "Run again in a fresh folder.")


def _again_runs(spec, out, mode, entries):
    """What run again starts a worker for, one attempt for each worker of the plan, and the `repetitions` it
    writes. A new attempt in the same folder takes the first number above the plan that is free for every
    worker: each number that it leaves out is planned from then on, see _later_runs."""
    if not spec:
        return 0, []
    if mode != "same-folder":
        reps = _planned_reps(spec, entries)
        return reps, [f"{c['id']}-r{r}" for c, r in specmod.run_plan(_with_reps(spec, reps))]
    for n in range(spec["trial"]["repetitions"] + 1, MAX_ATTEMPTS + 1):
        ids = _numbered(spec, n)
        if all(_is_free(spec, out, rid) for rid in ids):
            return n, ids
    return MAX_ATTEMPTS + 1, []


def _numbered(spec, n):
    """The attempt n of each worker."""
    return [f"{c['id']}-r{r}" for c, r in specmod.run_plan(_with_reps(spec, n)) if r == n]


def _is_free(spec, out, rid):
    """No worker began the attempt, and its folder, when there is one, has nothing of the person."""
    folder = Path(out) / "runs" / rid
    try:
        names = [p.name for p in folder.iterdir()]
    except OSError:
        names = []
    if not (folder / "state.json").is_file() and any(name != ".gitignore" or not ignore_marked(folder) for name in names):
        return False
    return _run_view(spec, out, rid, False, 0)["to_start"]


def _later_runs(spec, out, reps):
    """What run again here plans beside its own attempts, for its `repetitions` is a count: the attempts below
    their number that nobody planned and that are not done. It starts none of them, and the next run does.
    (those that get a worker, those whose report alone calls a model, also after its last try failed)."""
    agents_, reports = [], []
    for n in range(spec["trial"]["repetitions"] + 1, min(reps, MAX_ATTEMPTS + 1)) if spec else ():
        for rid in _numbered(spec, n):
            if _is_free(spec, out, rid):
                agents_.append(rid)
            elif not (r := _run_view(_with_reps(spec, n), out, rid, True, 0))["to_start"] and r["report_calls"]:
                reports.append(rid)
    return agents_, reports


def _later_says(spec, out, reps):
    """_later_runs in words, "" when there is none."""
    runs, reports = _later_runs(spec, out, reps)
    does = ([f"starts {agents(runs)}"] if runs else []) + ([f"finishes the report for {attempt_list(reports)}"] if reports else [])
    if not does or reps > MAX_ATTEMPTS:
        return ""
    return (f"Later, the next Resume, `ajx run` or `ajx ci` also {' and '.join(does)}, "
            f"because the plan then goes up to attempt {reps}.")


def later(trial):
    """What `ajx console again --same-folder` plans beside what it starts, in words; "" when there is nothing."""
    trial = trial_file(trial)
    spec, _ = load(trial)
    out = output_dir(trial, spec)
    return _later_says(spec, out, _again_runs(spec, out, "same-folder", [])[0])


def _would_start(trial, mode="", restart=False):
    """What the page's button starts when it is pressed now: "" is Start, else a mode of run again. `restart`: the run is
    stopped first."""
    spec, _ = load(trial)
    out = output_dir(trial, spec)
    ids = _again_runs(spec, out, mode, read_entries(trial)[0])[1] if mode else []
    if not mode or restart and mode == "same-folder":
        key = "after_stop" if restart else "to_start"
        ids = [r["id"] for r in _runs(spec, out, 0) if r["planned"] and r[key]] + ids
    return ids


def _told_other(body, now_, kept, more=""):
    """Refuse a press on a button whose page named other agents than it would start by now. No `starts` in `body`: the
    caller named none. `more`: what a later run starts now, in words. `kept`: what did not happen."""
    if body.get("starts") in (None, now_) and body.get("later") in (None, more):
        return
    other = Conflict(f"{kept}the attempts moved on since the page showed what this starts. It is now {agents(now_)}. {more and more + ' '}"
                     "Look at the numbers, then press again.")
    other.extra = {"starts": now_}
    raise other


def starts(trial):
    """What a yes would start now: the attempts a start runs, those run again adds in this folder, those a
    fresh folder gets, and the attempts whose report a start finishes. Empty when the trial cannot be read;
    the start itself then says why."""
    trial = trial_file(trial)
    spec, _ = load(trial)
    if not spec:
        return [], [], [], []
    out, (entries, _) = output_dir(trial, spec), read_entries(trial)
    view = _output(spec, out, _runs(spec, out, 0))
    same, fresh = (_again_runs(spec, out, mode, entries)[1] for mode in ("same-folder", "fresh-folder"))
    return view["to_start"], same, fresh, view["pending_reports"]


def end_output(trial, output=None):
    """(the output folder, its other name) of a trial whose left worker is to be ended. The trial need not load for that:
    its prompt or its files can be gone with the reports."""
    trial = trial_file(trial)
    if not _raw(trial):
        specmod.load(trial)   # it says why the file cannot be read
    written = os.path.abspath(output) if output else _output_name(trial)
    return written if output else os.path.realpath(written), specmod.output_name(trial, written)


def start_says(trial):
    """What `ajx console start` says before it starts: the agents, and every model call that the start can make."""
    runs, _, _, reports = starts(trial)
    trial = trial_file(trial)
    spec, _ = load(trial)
    out = output_dir(trial, spec)
    calls = _output(spec, out, _runs(spec, out, 0))["start_calls"] if spec else None
    return (f"this starts {agents(runs)}" + (f" and finishes the report for {attempt_list(reports)}" if reports else "")
            + (f". {calls['text'][:-1]}" if calls else ""))


# Run again's own edit is written only when the run starts: the setup check before that reads the text from a
# file of its own, so a refusal has nothing to take back.
def _new_attempt(trial, spec, text, entries):
    """One more attempt for each worker in this output folder: (text, journal kind, its fields)."""
    before = spec["trial"]["repetitions"]
    out = output_dir(trial, spec)
    reps = _again_runs(spec, out, "same-folder", entries)[0]
    if reps > MAX_ATTEMPTS:
        raise _too_many()
    return set_value(text, "trial", "repetitions", reps), "attempt_added", {
        "changes": [f"attempts {before} -> {reps}", *filter(None, [_later_says(spec, out, reps)])], "repetitions": reps, "planned": _planned_reps(spec, entries)}


def _new_folder(trial, spec, text, entries):
    """output_dir at a new, empty folder next to the current one, with the attempts that were planned: those
    run again added to the old folder are not repeated."""
    current = output_dir(trial, spec)
    name = re.sub(r"-\d{8}-\d{6}$", "", current.name) + datetime.now().strftime("-%Y%m%d-%H%M%S")
    target = current.parent / name
    try:
        value = os.path.relpath(target, trial.parent)
    except ValueError:
        value = str(target)
    text, attempts = set_value(text, "trial", "output_dir", value), None
    reps = _planned_reps(spec, entries)
    if reps != spec["trial"]["repetitions"]:
        text, attempts = set_value(text, "trial", "repetitions", reps), reps
    return text, "fresh_output", {"output_dir": value, "from": left_cleanups.way(trial, current), "attempts": attempts}


def _build_again(trial, mode, spec, text, entries):
    return (_new_attempt if mode == "same-folder" else _new_folder)(trial, spec, text, entries)


def _write_again(trial, mode, spec, base_sha, actor):
    text, kind, fields = _build_again(trial, mode, spec, _file_text(trial), read_entries(trial)[0])
    sha = _write_trial(trial, text, base_sha, actor, kind, **fields)
    if kind == "fresh_output":
        _release_abandoned(output_dir(trial, spec), trial)
        _tell_old_logs(trial, output_dir(trial, spec))
    return {"sha256": sha, "output_dir": fields.get("output_dir"), "attempts": fields.get("attempts")}


def _check_again(trial, actor, plan, text, stop=None):
    """The setup check for the trial as run again's edit makes it. What it finds is kept for the plan the person
    named, so the page shows it and its warnings can be accepted."""
    candidate = state_dir(trial) / f"again-{os.getpid()}-{threading.get_ident()}-{Path(trial).name}"
    try:
        candidate.write_bytes(text.encode("utf-8"))
        candidate.chmod(0o600)
        return check(trial, actor, plan, {specmod.CANDIDATE_ENV: str(candidate)}, stop)
    finally:
        candidate.unlink(missing_ok=True)


def _dropped_start(entries, pid=None):
    """A start somebody asked for that neither ran nor was refused: its process, `pid` in the entry, has to
    say which it was before it ends. With a pid: the last one that process owes."""
    req = None
    for e in entries:
        kind = e.get("kind")
        if kind in ("start_requested", "restart_requested", "run_again"):
            if e.get("pid") is not None and pid in (None, e["pid"]):
                req = e
            elif pid is None:
                req = None
        elif kind == "approved" or kind == "job_started" and e.get("job") == "run":
            req = None   # an approval is written right before the launch: from there on the run speaks for itself
        elif kind == "start_blocked" and req and (e.get("actor") == req.get("actor") or e.get("actor") == "console"
                                                  and e.get("pid") in (None, req["pid"])):
            req = None   # not a refusal of somebody else's start
    return req


def _own_start(entries):
    """Whether this process still owes such a start."""
    return _dropped_start(entries, os.getpid()) is not None


def _record_dropped(trial, how, pid):
    """The line for a start that process pid did not make; the text it still checked goes."""
    record(trial, "console", "start_blocked", dropped=True, pid=pid, reason=f"{how} before the run began, so nothing was started")
    for path in state_dir(trial).glob(f"again-{pid}-*"):
        path.unlink(missing_ok=True)


def _start_waits(trial, entries):
    """Whether the console of this trial still owes a start: closing it would drop that."""
    pid = (read_json(_server_path(trial), {}) or {}).get("pid")
    return pid is not None and _dropped_start(entries, pid) is not None


def _start_dropped(entries):
    """The last start when it was dropped, until somebody asks for another; else None."""
    for e in reversed(entries):
        kind = e.get("kind")
        if kind == "start_blocked":
            return {"at": e.get("at"), "reason": e.get("reason")} if e.get("dropped") is True else None
        if kind in ("start_requested", "restart_requested", "run_again") or kind == "job_started" and e.get("job") == "run":
            return None
    return None


def journal_cursor(trial):
    """The number of the journal's last line."""
    try:
        return read_entries(trial_file(trial, gone_ok=True))[1]
    except ConsoleError:
        return 0


def dropped_since(trial, cursor):
    """Whether a start was dropped after the journal's line `cursor` (`ajx console stop` says so)."""
    try:
        return _start_dropped(read_entries(trial_file(trial, gone_ok=True), cursor)[0]) is not None
    except ConsoleError:
        return False


class Closing(Exception):
    """Ends a start of a console that is closing; the closing console writes the line that says so."""


class _Gate:
    """Keeps a closing console from starting anything: a start passes it to edit the trial and launch. `outer`: a
    gate it has to pass too."""

    def __init__(self, outer=None):
        self.lock, self.closed, self.passed, self.outer = threading.Lock(), False, False, outer

    def __enter__(self):
        self.lock.acquire()
        try:
            if self.closed:
                raise Closing
            if self.outer:
                self.outer.__enter__()
        except Closing:
            self.lock.release()
            raise
        self.passed = True

    def __exit__(self, *_):
        if self.outer:
            self.outer.__exit__()
        self.lock.release()

    def close(self):
        """Let nothing through from now on. Returns whether nothing went through before."""
        with self.lock:
            self.closed = True
            return not self.passed


class _Restart:
    """A restart whose new attempt has not begun: it waits for the old run's end, then for the setup check. The
    person can take it back until then. It is the event that ends that check."""

    def __init__(self, app):
        self.gate, self.closing, self.over = _Gate(app.gate), app.closing, threading.Event()

    def is_set(self):
        return self.gate.closed or self.closing.is_set()

    def take_back(self):
        if not self.gate.close():
            return False
        self.over.wait(10)   # the journal has the line then
        return True


def _unplaced(out, run, what):
    """What a person has to hear before a stop ends a run, or a left worker, whose records do not prove which folder
    it belongs to: an older ajx made them, and in a copy (`cp -r`) of its folder they are the same. They name the trial
    file by its path, which a renamed folder lost and a copy in its place has: it is told, and the person decides.
    `run`: what the answer is for."""
    plan = read_json(Path(out) / "matrix-plan.json", None)
    named = plan.get("trial_file") if isinstance(plan, dict) else None
    named = f"They name the trial file {named}. " if named and isinstance(named, str) else ""
    return {"run": run, "text": f"An older ajx started {what}, and its records do not prove which folder it belongs to. {named}"
                                "If this folder is a copy of another one, made while the run went on, the run belongs to that "
                                "folder, and a stop here can end it there. If this folder is no copy, the run is its own."}


def _unplaced_job(trial, out, job):
    """_unplaced for the job of active_job; None: its folder is known."""
    if job.get("journal_ino") is not None:   # see _own_job
        return None
    lock = _lock(out, specmod.output_name(trial, _output_name(trial))) or {}   # not that of a copy; the second lock names its folder in output
    if lock.get("pid") == job["pid"] and (isinstance(lock.get("place"), dict) or lock.get("output")):
        return None
    return _unplaced(out, str(job["pid"]), f"this run (process {job['pid']})")


def _ask_unplaced(ask, sure):
    """Refuse a stop until the person was told; `sure` is the run they said yes to."""
    if ask and sure != ask["run"]:
        asked = Conflict("Nothing was stopped. " + ask["text"])
        asked.extra = {"unplaced": ask}
        raise asked


def _ask_left(runs, rids, sure):
    """_ask_unplaced for the workers that a killed ajx left in these attempts."""
    asked, workers = [], []
    for rid in rids:
        state = _run_state(project_files.state_folder(runs.parent, rid))
        place = state.get("place")
        if place != "here" and not (isinstance(place, dict) and place.get("ino")):
            asked.append(rid)
            began = (state.get("execute") or {}).get("started_at")
            workers.append(f"{rid} {began if isinstance(began, str) else ''}")   # a later one has the same id
    if asked:
        _ask_unplaced(_unplaced(runs.parent, ", ".join(workers), f"the worker of {', '.join(asked)}"), sure)


def stop(trial, actor, on_launch=None, sure=None):
    """End the run in progress. When no ajx runs, end the workers that a killed one left."""
    trial = trial_file(trial, gone_ok=True)
    spec, _ = load(trial)
    entries, _ = read_entries(trial)
    out = output_dir(trial, spec)
    job = active_job(trial, entries, out)
    if not job:
        return _stop_left(trial, actor, spec, entries, on_launch, sure)
    if job.get("job") not in ("run", "stages"):
        raise ConsoleError("no run is in progress")
    pid = int(job["pid"])
    last = _last(entries, "stop_requested")
    stopping = bool(last and int(last.get("pid") or 0) == pid and last.get("job_n") == job.get("n"))
    if stopping and not _suspended(pid):
        raise Conflict("already stopping: AJX is stopping the worker and cleaning up, and a second signal could cut "
                       "that cleanup short")
    _ask_unplaced(_unplaced_job(trial, out, job), sure)
    if stopping:  # Ctrl-Z again, in the middle of the cleanup: it only goes on
        os.kill(pid, signal.SIGCONT)
        return {"pid": pid}
    # SIGINT takes the runner's handled interruption: stop every running worker, tear down, release, archive.
    # A run suspended with Ctrl-Z is woken first, not after it: on macOS a Go program never sees a signal that came
    # while it was suspended, and a second one could cut the cleanup short.
    try:
        os.kill(pid, signal.SIGCONT)
        os.kill(pid, signal.SIGINT)
    except ProcessLookupError:
        raise ConsoleError("the run already ended") from None
    record(trial, actor, "stop_requested", pid=pid, job_n=job.get("n"))
    return {"pid": pid}


def _stop_left(trial, actor, spec, entries, on_launch, sure=None):
    """End the workers of attempts whose ajx is gone. The proof that a process is the worker's is the launch
    record's, as for every stop: nothing else is signalled. `ajx run` does it, for it also runs the cleanup.
    Of an attempt that the trial file cannot name any more, only the worker is ended."""
    ready = readiness(trial, "")
    if ready.get("status") == "checking" or _pending_start(entries, ready):
        raise Conflict("a start is being checked; stop the run when it runs")
    runs = output_dir(trial, spec) / "runs"
    lefts = {d.name: abandoned.look(d, _run_state(project_files.state_folder(runs.parent, d.name))) for d in specmod.attempts_in(runs.parent, spec)} if runs.is_dir() else {}
    lefts = {rid: left for rid, left in lefts.items() if abandoned.may_run(left)}
    # of an older ajx's worker there is no proof which process it is
    problems = {rid: f"{rid}: {left['older']}" for rid, left in lefts.items() if left["older"]}
    ids = [rid for rid in lefts if rid not in problems]
    if not lefts:
        raise ConsoleError("no run is in progress")
    _ask_left(runs, ids, sure)
    named = [rid for rid in ids if spec and _cell_for_run(spec, rid)]
    unnamed = [rid for rid in ids if rid not in named]

    def end(rid):
        try:
            cut_docker.of_record(runs / rid / "execute.process.json")
            worker_owner.stop_recorded(runs / rid / "execute.process.json")
        except (OSError, RuntimeError) as exc:
            problems[rid] = f"{rid}: {exc}"

    threads = [threading.Thread(target=end, args=(rid,)) for rid in unnamed]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    ended, answer = [rid for rid in unnamed if rid not in problems], {"stopped": unnamed}
    if ended:
        record(trial, actor, "left_stopped", run=", ".join(ended))
    if named:
        proc, entry = launch(trial, "stages", ["run", str(trial), "--runs", ",".join(named), "--stages", STOP_STAGES], actor,
                             run=", ".join(named), stages=STOP_STAGES)
        answer["pid"] = proc.pid
        # It is the stop: another one must not cut its cleanup short.
        record(trial, actor, "stop_requested", pid=proc.pid, job_n=entry["n"])
        if on_launch:
            on_launch(proc, entry)
    if problems:
        raise ConsoleError("; ".join(problems[rid] for rid in sorted(problems)))
    return answer


def run_stages(trial, actor, run_id, stages, on_launch=None, sure=None):
    trial = trial_file(trial)
    if stages not in STAGE_SETS:
        raise ConsoleError(f"unsupported stage set {stages!r}")
    spec = _ensure_idle(trial)
    out = output_dir(trial, spec)
    if not re.fullmatch(r"[a-z0-9][a-z0-9._-]*-r\d+", str(run_id)) or not (out / "runs" / run_id / "state.json").is_file():
        raise ConsoleError(f"run {run_id!r} not found")
    left = abandoned.look(out / "runs" / run_id, _run_state(project_files.state_folder(out, run_id)))
    if abandoned.may_run(left) and not left["older"]:   # it would end the worker
        _ask_left(out / "runs", [run_id], sure)
    # One attempt only: its siblings in the cell keep their files, and no model call or cleanup command is repeated for them.
    proc, entry = launch(trial, "stages", ["run", str(trial), "--runs", run_id, "--stages", stages], actor,
                         run=run_id, stages=stages)
    if on_launch:
        on_launch(proc, entry)
    return entry


def rebuild_reports(trial, actor, on_launch=None):
    trial = trial_file(trial)
    _ensure_idle(trial)
    proc, entry = launch(trial, "report", ["report", str(trial), "--no-synthesis"], actor)
    if on_launch:
        on_launch(proc, entry)
    return entry


def export(trial, actor, run_id, replace=None):
    """Write the shared copy of an attempt. A copy the person changed is replaced only when `replace` names it
    with the hash of what it holds: the page asks first, and what was asked about is what is replaced."""
    trial = trial_file(trial, gone_ok=True)
    spec, _ = load(trial)
    out = output_dir(trial, spec)
    if not re.fullmatch(r"[a-z0-9][a-z0-9._-]*-r\d+", str(run_id)):
        raise ConsoleError("export needs a run id")
    dest = out / "share" / run_id
    replace = replace if isinstance(replace, dict) else {}
    pages = [(name, *edited_page(dest / name)) for _, name in exportmod.FILES]
    changed = [{"name": name, "sha256": sha256_bytes(data)} for name, edited, data in pages if edited]
    if any(replace.get(c["name"]) != c["sha256"] for c in changed):
        *more, last = [c["name"] for c in changed]
        names = f"{', '.join(more)} and {last}" if more else last
        asked = Conflict(f"not exported: {names} in the shared folder may hold changes of yours, and an export would "
                         "replace them")
        asked.extra = {"changed": changed}
        raise asked
    res = _run_cli(["export", str(out), "--run", run_id, "--force"], 120, trial.parent)
    if res["exit_code"] != 0:
        raise ConsoleError(res["output"].strip() or "export failed")
    record(trial, actor, "exported", run=run_id)
    return {"output": res["output"], "dest": _short(dest),
            "files": [f"share/{run_id}/{n}" for n in ("report.html", "journey.html", "asks.md") if (dest / n).is_file()]}


def message(trial, text, about=None):
    trial = trial_file(trial)
    text = str(text or "").strip()
    if not text:
        raise ConsoleError("write a message first")
    return record(trial, "user", "message", text=_clip(text, MAX_TEXT), about=_clip(about, 120) if about else None)


# --------------------------------------------------------------------------- editing trial files

_sections = plan_edit.sections


def set_value(text, table, key, value, index=0):
    """Set (or with value None, remove) `key` in `[table]` or the index-th `[[cells]]` (see plan_edit)."""
    try:
        return plan_edit.set_value(text, table, key, value, index)
    except plan_edit.PlanError as exc:
        raise ConsoleError(str(exc)) from None


def _like_file(text, current):
    """`text` with the kind of line end that `current`, the bytes of the file it replaces, has on most of its lines.
    The page edits with plain ones. A text that brings its own Windows ones was edited line by line and stays."""
    if "\r\n" in text or 2 * current.count(b"\r\n") <= current.count(b"\n"):
        return text
    return text.replace("\n", "\r\n")


def _file_text(trial):
    """The file with its own line ends, which set_value keeps line by line."""
    return Path(trial).read_bytes().decode("utf-8")


def _write_trial(trial, text, base_sha, actor, kind, **fields):
    current = Path(trial).read_bytes()
    if base_sha and base_sha != sha256_bytes(current):
        raise Conflict("trial.toml changed on disk (by your agent or an editor). Reload to see the new version.")
    text = _like_file(text, current)
    try:
        specmod.parse_toml(text)
    except tomllib.TOMLDecodeError as exc:
        raise ConsoleError(f"not valid TOML: {exc}") from None
    tmp = Path(trial).with_name(f".{Path(trial).name}.console-{os.getpid()}-{threading.get_ident()}.tmp")
    tmp.write_text(text, encoding="utf-8")
    try:
        specmod.load(tmp, readiness=False)
    except Exception as exc:  # noqa: BLE001 - reject the edit, keep the file as it was
        tmp.unlink(missing_ok=True)
        raise ConsoleError(f"not saved: {exc}") from None
    os.replace(tmp, trial)
    new_sha = sha256_bytes(text.encode("utf-8"))
    record(trial, actor, kind, before=sha256_bytes(current)[:12], after=new_sha[:12], **fields)
    return new_sha


def _contract_guard(trial, text):
    """A raw edit that would mix configurations in an output folder that holds attempts is refused."""
    spec, _ = load(trial)
    out = output_dir(trial, spec)
    meta = read_json(out / "matrix-plan.json", {}) or {}
    if not meta.get("cells_contract") or not any((out / "runs").glob("*/state.json")):
        return
    tmp = Path(trial).with_name(f".{Path(trial).name}.contract-{os.getpid()}.tmp")
    tmp.write_text(_like_file(text, Path(trial).read_bytes()), encoding="utf-8")
    try:
        new_spec = specmod.load(tmp, readiness=False)
    except Exception:  # noqa: BLE001 - the normal validation reports it
        return
    finally:
        tmp.unlink(missing_ok=True)
    if Path(new_spec["trial"]["output_dir"]) != out:
        return  # a new output folder starts a new set of attempts
    changed = runner.contract_changes(runner.saved_contract(out, meta, new_spec), runner.cells_contract(new_spec))
    if changed:
        raise ConsoleError("not saved: this output folder holds attempts made with the current settings ("
                           + "; ".join(changed[:3]) + "). Change output_dir too, or use Run again in a fresh folder.")


def save_trial_text(trial, text, base_sha, actor="user"):
    trial = trial_file(trial)
    _ensure_idle(trial)
    text = str(text).replace("\r\n", "\n")
    _contract_guard(trial, text)
    return {"sha256": _write_trial(trial, text, base_sha, actor, "trial_edited")}


def save_settings(trial, changes, base_sha, actor="user"):
    """Edit the few values the page exposes. `changes` keys: timeout_minutes, repetitions,
    max_budget_usd, reporter_model, cell_models ({raw cell index: model or ""})."""
    trial = trial_file(trial)
    spec = _ensure_idle(trial)
    out = output_dir(trial, spec)
    locked = sorted(k for k in changes if k != "repetitions")
    if locked and any((out / "runs").glob("*/state.json")):
        raise ConsoleError("these settings are locked for this output folder because its attempts used them; run "
                           "again in a fresh output folder to change " + ", ".join(k.replace("_", " ") for k in locked))
    old = (spec or {}).get("trial") or {}
    raw_cells = _raw(trial).get("cells") or []
    cells_before = {i: c.get("model") for i, c in enumerate(raw_cells)}
    text, notes = _file_text(trial), []
    if "timeout_minutes" in changes:
        minutes = _number(changes["timeout_minutes"], "time limit", 1, 24 * 60)
        text = set_value(text, "trial", "timeout_seconds", int(round(minutes * 60)))
        notes.append(f"time limit {(old.get('timeout_seconds') or 0) / 60:g} -> {minutes:g} min")
    if "repetitions" in changes:
        reps = _number(changes["repetitions"], "attempts", 1, 50)
        if reps != int(reps):
            raise ConsoleError("attempts must be a whole number")
        reps = int(reps)
        text = set_value(text, "trial", "repetitions", reps)
        notes.append(f"attempts {old.get('repetitions')} -> {reps}")
    if "max_budget_usd" in changes:
        raw = changes["max_budget_usd"]
        budget = None if raw in (None, "") else _number(raw, "budget", 0.01, 10000)
        text = set_value(text, "trial", "max_budget_usd", budget)
        before = old.get("max_budget_usd")
        notes.append("budget " + (f"${before:g}" if before else "none") + " -> "
                     + (f"${budget:g}" if budget is not None else "none"))
    if "reporter_model" in changes:
        model = _model_name(changes["reporter_model"], spec["reporter"]["harness"])
        text = set_value(text, "reporter", "model", model)
        before = ((spec or {}).get("reporter") or {}).get("model")
        notes.append(f"reporter model {before or 'default'} -> {model or 'default'}")
    for index, model in (changes.get("cell_models") or {}).items():
        i = int(index)
        harness = raw_cells[i].get("harness", "") if 0 <= i < len(raw_cells) else ""
        model = _model_name(model, harness)
        text = set_value(text, "cells", "model", model, index=int(index))
        notes.append(f"cell {int(index) + 1} model {cells_before.get(int(index)) or 'default'} -> {model or 'default'}")
    if not notes:
        raise ConsoleError("nothing to change")
    return {"sha256": _write_trial(trial, text, base_sha, actor, "settings_changed", changes=notes)}


def _model_name(value, harness=""):
    """A model name as an agent CLI takes it: an alias such as sonnet, or the provider's model id."""
    try:
        return model_catalog.parse_name(value, harness)
    except model_catalog.InvalidModelName as exc:
        raise ConsoleError(f"{exc.name!r} is not a model name an agent CLI accepts: use an alias such as sonnet, opus or "
                           "haiku, or the provider's model id (no spaces), or leave it empty for the agent's default") from None
    except ValueError as exc:
        raise ConsoleError(str(exc)) from exc


def _number(value, label, low, high):
    try:
        number = float(value)
    except (TypeError, ValueError):
        raise ConsoleError(f"{label} must be a number") from None
    if not low <= number <= high:
        raise ConsoleError(f"{label} must be between {low:g} and {high:g}")
    return number


def fresh_output(trial, base_sha, actor="user"):
    trial = trial_file(trial)
    return _write_again(trial, "fresh-folder", _ensure_idle(trial), base_sha, actor)


def _tell_old_logs(trial, out):
    entries = read_entries(trial)[0]
    left_cleanups.tell_logs(state_dir(trial) / "logs", left_cleanups.way(trial, out), left_cleanups.says(trial, out, _run_state), entries, _jobs(entries)[1])


def left_says(trial):
    """What `ajx console again --fresh-folder` says before it leaves an output folder whose cleanup is not confirmed; "" when it is."""
    trial = trial_file(trial)
    return left_cleanups.says(trial, output_dir(trial, load(trial)[0]), _run_state)


def _release_abandoned(out, trial=None):
    """Stop what a killed attempt in `out` left behind: only a later start in the same folder would, and a
    fresh folder never does. Its owner is reached through the launch record and proves itself with the
    record's token; one that cannot be reached is left. Side by side: giving up takes seconds."""
    def release(record):
        try:
            cut_docker.of_record(record)
            worker_owner.stop_recorded(record)
        except (OSError, RuntimeError):
            pass

    named = trial and specmod.output_name(trial, _output_name(trial))
    threads = [threading.Thread(target=left_worker.end, args=(out, named, lambda line: None, False))]   # one whose reports are gone, too
    for thread in threads:
        thread.start()
    for record in Path(out).glob("runs/*/execute.process.json"):
        try:
            state = read_json(record.with_name("state.json"), {}) or {}
            launched = (state.get("execute") or {}).get("process_record") \
                and not runner.made_elsewhere(record.parent, state)   # a copy's record leads to another folder's worker
        except (OSError, ValueError, AttributeError):
            continue
        if launched:
            threads.append(threading.Thread(target=release, args=(record,)))
            threads[-1].start()
    for thread in threads:
        thread.join()


def add_attempt(trial, base_sha, actor="user"):
    trial = trial_file(trial)
    spec = _ensure_idle(trial)
    if not spec:
        raise ConsoleError(load(trial)[1])
    return _write_again(trial, "same-folder", spec, base_sha, actor)


def _validated(trial, text, prompt=None):
    """(spec, None) when AJX can load this trial text, else (None, why). Loaded beside the real file, so
    relative paths resolve the same way; `prompt` (text) stands in for the task prompt file when the
    edit changes it."""
    try:
        specmod.parse_toml(text)
    except tomllib.TOMLDecodeError as exc:
        return None, f"not valid TOML: {exc}"
    tag = f"check-{os.getpid()}-{threading.get_ident()}"
    tmp = Path(trial).with_name(f".{Path(trial).name}.{tag}.tmp")
    tmp_prompt = None
    try:
        if prompt is not None:
            tmp_prompt = Path(trial).with_name(f".task-prompt.{tag}.tmp")
            tmp_prompt.write_text(prompt, encoding="utf-8")
            text = plan_edit.set_value(text, "task", "prompt_file", tmp_prompt.name)
        tmp.write_text(_like_file(text, Path(trial).read_bytes()), encoding="utf-8")
        return specmod.load(tmp, readiness=False), None
    except Exception as exc:  # noqa: BLE001 - report, never raise from a preview
        return None, str(exc)
    finally:
        tmp.unlink(missing_ok=True)
        if tmp_prompt is not None:
            tmp_prompt.unlink(missing_ok=True)


def _folder_lock(trial, new_spec, before_text, text, prompt_bytes):
    """Why these settings cannot be used in the output folder they point at, or []. The folder's own
    record decides (as `ajx run` does); for the current folder the checks and task inputs are kept too."""
    out = Path(new_spec["trial"]["output_dir"])
    if not any((out / "runs").glob("*/state.json")):
        return []
    meta = read_json(out / "matrix-plan.json", {}) or {}
    current, _ = load(trial)
    same = bool(current) and Path(current["trial"]["output_dir"]) == out
    profiles_of = lambda sp: {"schema_version": 1, "environments": sp.get("environments", {}),  # noqa: E731
                              "agent_configurations": sp.get("agent_configurations", {})}
    prompt_sha = meta.get("task_prompt_sha256") or (current["task"]["prompt_sha256"] if same else None)
    meta = specmod.as_today(new_spec, meta)
    recorded = meta.get("normalized_profiles") or (profiles_of(current) if same else None)
    contract = runner.saved_contract(out, meta, new_spec) or (runner.cells_contract(current) if same else None)
    found = []
    if prompt_sha and prompt_sha != sha256_bytes(prompt_bytes):
        found.append("the task prompt")
    if recorded and runner._profile_contract(recorded) != runner._profile_contract(profiles_of(new_spec)):
        found.append("the environments or agent configurations")
    if contract:
        found += runner.contract_changes(contract, runner.cells_contract(new_spec))
    inputs = meta.get("task_inputs")
    if inputs:  # recorded by `ajx run`: comparable for any folder, not only the current one
        now = runner.task_inputs(new_spec)
        for key, label in (("verify", "the success checks"), ("setup", "the setup commands"),
                           ("preflight", "the preflight commands"), ("teardown", "the cleanup commands")):
            if not runner.same_inputs(inputs.get(key) or [], now.get(key) or []):
                found.append(label)
        for key in runner.TASK_INPUT_KEYS:
            if not runner.same_inputs(inputs.get(key), now.get(key)):
                found.append(f"task {key.replace('_', ' ')}")
    elif same:  # folders made before task_inputs were recorded: compare with the current file
        old, new = specmod.parse_toml(before_text), specmod.parse_toml(text)
        for key, label in (("verify", "the success checks"), ("setup", "the setup commands"),
                           ("preflight", "the preflight commands"), ("teardown", "the cleanup commands")):
            if (old.get(key) or []) != (new.get(key) or []):
                found.append(label)
        for key in ("materials", "fixture_dir", "human", "identity_cmd"):
            if (old.get("task") or {}).get(key) != (new.get("task") or {}).get(key):
                found.append(f"task {key.replace('_', ' ')}")
    if not found:
        return []
    return ["Locked for this output folder: its attempts used other settings (" + "; ".join(found[:4])
            + "). Switch to a fresh output folder to change them."]


def save_plan(trial, model, base_sha=None, prompt_sha=None, actor="user", dry_run=False):
    """Preview (dry_run) or save the Plan tab's model: trial.toml section by section, and the prompt.
    An output folder that holds attempts takes only more attempts, new workers, or a switch of folder."""
    trial = trial_file(trial)
    if not dry_run:
        _ensure_idle(trial)
    before_bytes = Path(trial).read_bytes()
    before_text = before_bytes.decode("utf-8").replace("\r\n", "\n")  # edited with LF; _write_trial gives the file its own line ends
    try:
        current = plan_edit.read_model(trial, before_text)
        text, prompt, added = plan_edit.render(trial, model, before_text, current)
        change_list = plan_edit.changes(current, model)
    except plan_edit.PlanError as exc:
        if dry_run:
            return {"changes": [], "diff": [], "problems": [str(exc)], "added_auth": [], "text": before_text}
        raise ConsoleError(str(exc)) from None
    prompt_file = Path(trial).parent / (current["task"]["prompt_file"] or "task-prompt.md")
    with_nl = lambda t: t if t.endswith("\n") else t + "\n"  # noqa: E731 - the prompt is saved with one
    prompt_changed = prompt is not None and with_nl(prompt) != with_nl(current["task"]["prompt"] or "")
    body = None
    if prompt_changed:
        body = _like_file(with_nl(prompt).replace("\r\n", "\n"), prompt_file.read_bytes() if prompt_file.is_file() else b"")
    problems = []
    if prompt is not None and not prompt.strip():
        problems.append("the task prompt cannot be empty")
    # Always validated: an unchanged trial.toml that no longer loads cannot show whether its output
    # folder would accept the edit, so a prompt-only edit is refused until the file loads again.
    new_spec, error = _validated(trial, text, body)
    if error:
        problems.append(error)
    if new_spec is not None:
        prompt_bytes = body.encode("utf-8") if body is not None else (prompt_file.read_bytes() if prompt_file.is_file() else b"")
        problems += _folder_lock(trial, new_spec, before_text, text, prompt_bytes)
    diff = plan_edit.diff_lines(before_text, text, "trial.toml")
    if prompt_changed:
        diff += plan_edit.diff_lines(current["task"]["prompt"], prompt, current["task"]["prompt_file"] or "task-prompt.md")
    if dry_run:
        return {"changes": change_list, "diff": diff, "problems": problems, "added_auth": added, "text": text}
    if problems:
        raise ConsoleError(problems[0])
    if not base_sha:
        raise ConsoleError("the save did not say which version of trial.toml it edits; reload the page")
    if base_sha != sha256_bytes(before_bytes):
        raise Conflict("trial.toml changed on disk (by your agent or an editor). Reload to see the new version.")
    tmp = None
    if prompt_changed:
        on_disk = prompt_file.read_bytes() if prompt_file.is_file() else b""
        if not prompt_sha or prompt_sha != sha256_bytes(on_disk):
            raise Conflict("the task prompt changed on disk (by your agent or an editor). Reload to see it.")
        tmp = prompt_file.with_name(f".{prompt_file.name}.console-{os.getpid()}-{threading.get_ident()}.tmp")
        tmp.write_text(body, encoding="utf-8")
    texts = [c["text"] for c in change_list][:40]
    if text == before_text and not prompt_changed:
        return {"sha256": base_sha, "changes": change_list}  # nothing to write or to journal
    old_prompt = prompt_file.read_bytes() if prompt_changed and prompt_file.is_file() else None
    replaced = False
    try:
        if tmp is not None:  # the prompt first, so the journal never claims a change that failed
            os.replace(tmp, prompt_file)
            tmp, replaced = None, True
        if text != before_text:
            sha = _write_trial(trial, text, base_sha, actor, "plan_changed", changes=texts)
        else:
            sha = base_sha
            record(trial, actor, "plan_changed", changes=texts)
    except BaseException:
        if replaced:  # the trial file was not written: put the old prompt back, all or nothing
            if old_prompt is None:
                prompt_file.unlink(missing_ok=True)
            else:
                prompt_file.write_bytes(old_prompt)
        raise
    finally:
        if tmp is not None:
            tmp.unlink(missing_ok=True)
    return {"sha256": sha, "prompt_sha256": sha256_bytes(body.encode("utf-8")) if replaced else None, "changes": change_list}


def save_prompt(trial, text, base_sha, actor="user"):
    trial = trial_file(trial)
    spec, _ = load(trial)
    path = prompt_path(trial, spec)
    if not path:
        raise ConsoleError("task.prompt_file is not set in trial.toml")
    snap_lock = snapshot(trial, feed_limit=0)["locks"]["prompt"]
    if snap_lock:
        raise ConsoleError(snap_lock)
    current = path.read_bytes() if path.is_file() else b""
    if base_sha != sha256_bytes(current):
        raise Conflict("the task prompt changed on disk (by your agent or an editor). Reload to see it.")
    text = str(text).replace("\r\n", "\n")
    if not text.strip():
        raise ConsoleError("the task prompt cannot be empty")
    text = _like_file(text if text.endswith("\n") else text + "\n", current)
    tmp = path.with_name(f".{path.name}.console-{os.getpid()}-{threading.get_ident()}.tmp")
    tmp.write_text(text, encoding="utf-8")
    os.replace(tmp, path)
    new = sha256_bytes(text.encode("utf-8"))
    record(trial, actor, "prompt_edited", before=sha256_bytes(current)[:12], after=new[:12])
    return {"sha256": new}


# --------------------------------------------------------------------------- server

class App:
    def __init__(self, trial, token, idle):
        self.trial, self.token, self.idle = trial, token, idle   # token: the key, sent in a header by the page itself
        self.view = secrets.token_urlsafe(24)   # the cookie's value: opens files, never acts (see _viewing)
        self.tickets = {}   # one-time tickets that no page has used yet: when each ends
        self.port = None
        self.children = {}
        self.last_request = time.time()
        self.lock = threading.Lock()
        self.checking = threading.Event()
        self.closing = threading.Event()  # the console ends, and a readiness check with it
        self.gate = _Gate()   # closed once the console is: nothing starts after that
        self.restart = None   # the _Restart that can still be taken back
        self.shutdown = lambda: None  # set by make_server

    def watch(self, proc, entry):
        self.children[proc.pid] = proc

        def reap():
            code = proc.wait()
            finish_job(self.trial, entry["n"], proc.pid, code, entry.get("job"), entry.get("log"))
            self.children.pop(proc.pid, None)
        threading.Thread(target=reap, daemon=True).start()

    def new_ticket(self):
        """What the browser gets on its command line, where other users of the machine can read it:
        worth the key once, for two minutes."""
        ticket = secrets.token_urlsafe(24)
        self.tickets[ticket] = time.monotonic() + 120
        return ticket

    def use_ticket(self, ticket):
        ends = self.tickets.pop(ticket, None) if isinstance(ticket, str) else None
        return ends is not None and time.monotonic() < ends

    def take_back(self):
        """Take the restart that waits back. Returns whether there was one, and its new attempt had not begun."""
        restart = self.restart
        return restart is not None and restart.take_back()

    def busy(self):
        return any(p.poll() is None for p in list(self.children.values())) or self.checking.is_set()

    def background(self, fn):
        def run():
            try:
                fn()
            except (ConsoleError, Closing):
                pass  # already recorded in the journal for the page
            except Exception as exc:  # noqa: BLE001
                if Path(self.trial).exists():
                    record(self.trial, "console", "start_blocked", reason=f"{type(exc).__name__}: {_clip(exc, 200)}")
        threading.Thread(target=run, daemon=True).start()


def _restart_preflight(trial, spec, mode, plan):
    """Refuse a restart before the run is stopped, in words for the person at the page: why, that
    the run goes on, and what to do next."""
    goes_on = "Not restarted, and the run goes on: "
    if plan is None:
        raise Conflict(goes_on + "the request names no plan. Send the id of the plan you looked at.")
    current = plan_sha(trial, spec)
    shown = _plan_mismatch(plan, current)
    if shown:
        raise Conflict(f"{goes_on}the plan changed since you last looked at it (you saw {shown}, it is now "
                       f"{current[:12]}). Look at the Plan tab, then restart.")
    if mode == "same-folder" and output_dir(trial, spec) != _configured_output(trial, spec):
        raise ConsoleError(f"{goes_on}the trial file names another output folder now, or a link on the way there was changed, "
                           "so a restart here would start the whole trial there. "
                           "Put the old output_dir or link back, or restart in a fresh folder.")
    try:
        _again_preflight(trial, mode, plan)
    except ConsoleError as exc:
        raise type(exc)(goes_on + str(exc)) from None


NEED_KEY = "this page needs the link printed by `ajx console` (it carries a key)"
SPENT_TICKET = ("this link works once, for two minutes; it was used already or is too old. "
                "Run `ajx console open <trial>` for a new one")


# A console's key in a file: in its link, in its header, or in server.json and copies of it (quoted
# again inside JSON or HTML, or printed by Python).
_FILE_KEY = re.compile(
    rb"""(#token=|X-AJX-Token: ?|token\\*(?:"|'|&quot;|&#34;|&#39;|&#x27;)[ \t\r\n]*:[ \t\r\n]*\\*(?:"|'|&quot;|&#34;|&#39;|&#x27;))[A-Za-z0-9_-]{32}(_?(?:[^A-Za-z0-9_-]|$))""")


def _handler(app):
    class Handler(http.server.BaseHTTPRequestHandler):
        server_version = "AJXConsole/1"  # HTTP/1.0: one request per connection, no unread-body reuse

        def log_message(self, fmt, *args):  # quiet; the journal records actions
            pass

        def do_GET(self):
            self._dispatch("GET")

        def do_POST(self):
            self._dispatch("POST")

        def _dispatch(self, method):
            app.last_request = time.time()
            try:
                if not self._host_ok():
                    return self._json(403, {"error": "unexpected Host header"})
                path = urllib.parse.urlsplit(self.path).path
                if method == "GET" and path in ("/", "/index.html"):
                    return self._static(ASSETS / "console.html", "text/html; charset=utf-8", csp=True)
                if method == "GET" and path.startswith("/static/") and path[8:] in STATIC:
                    return self._static(ASSETS / path[8:], STATIC[path[8:]])
                if method == "POST" and path == "/api/session":
                    return self._session()
                self._cookie_only = not self._has_key()
                if self._cookie_only and not self._viewing(method, path):
                    return self._json(403, {"error": NEED_KEY})
                if method == "GET" and path.startswith("/files/"):
                    return self._file(path[len("/files/"):])
                if method == "GET" and path.startswith("/logs/"):
                    return self._log(path[len("/logs/"):])
                if method == "GET" and path.startswith("/workspace/"):
                    return self._workspace_file(path[len("/workspace/"):])
                body = self._body() if method == "POST" else {}
                result = self._route(method, path, body)
                if result is None:
                    return self._json(404, {"error": "not found"})
                status, data = result
                return self._json(status, data)
            except ConsoleError as exc:
                return self._json(exc.status, {"error": str(exc), **exc.extra})
            except (BrokenPipeError, ConnectionResetError):
                return None
            except Exception as exc:  # noqa: BLE001 - report, keep serving
                return self._json(500, {"error": known_values.error(exc)})

        def _route(self, method, path, body):
            t = app.trial
            if method == "GET":
                if path == "/api/ping":
                    return 200, {"ok": True, "trial": str(t), "pid": os.getpid()}
                if path == "/api/state":
                    restart = app.restart
                    return 200, snapshot(t, skip=set(app.children), restarting=restart is not None and not restart.gate.closed)
                if path == "/api/plan-contents":
                    return 200, plan_contents(t)
                if path == "/api/trial-text":
                    text = Path(t).read_text(encoding="utf-8", errors="replace")
                    return 200, {"text": text, "sha256": sha256_bytes(Path(t).read_bytes())}
                return None
            if path == "/api/ticket":
                return 200, {"ok": True, "ticket": app.new_ticket()}
            if path in ("/api/stages", "/api/report") and app.checking.is_set():
                raise Conflict("a readiness check or start is already in progress")
            if path == "/api/check":
                if app.checking.is_set():
                    raise Conflict("a readiness check is already running")
                _ensure_idle(t)
                other_check(t)
                app.checking.set()

                def run_check():
                    try:
                        check(t, "user", stop=app.closing)
                    finally:
                        app.checking.clear()
                app.background(run_check)
                return 202, {"ok": True}
            if path == "/api/start":
                with app.lock:
                    if app.busy():
                        raise Conflict("a readiness check or command is already running")
                    preflight_start(t, body.get("plan"))
                    _told_other(body, _would_start(t), "Nothing was started: ")
                    record(t, "user", "start_requested", plan=str(body.get("plan") or "")[:12], pid=os.getpid())
                    app.checking.set()

                def run_start():
                    try:
                        start(t, actor="user", via="console", plan=body.get("plan"),
                              accept_warnings=bool(body.get("accept_warnings")), on_launch=app.watch, gate=app.gate,
                              stop=app.closing, seen=body.get("own_things"))
                    finally:
                        app.checking.clear()
                app.background(run_start)
                return 202, {"ok": True}
            if path == "/api/stop":
                with app.lock:  # of two Stops at once the second is refused: its signal could cut the cleanup short
                    waits, problem, answer = app.restart is not None and not body.get("keep_restart"), None, None
                    try:
                        answer = stop(t, "user", app.watch, body.get("unplaced_ok"))
                    except ConsoleError as exc:
                        if "unplaced" in exc.extra:
                            raise
                        problem = exc
                    # Whoever asks for a stop wants no new attempt. The run stops already, or it was paused and goes on
                    # stopping now.
                    if waits and app.take_back():
                        return 200, {"restart_taken_back": True}
                    if waits and problem:   # the new attempt began just now
                        return 200, stop(t, "user", app.watch, body.get("unplaced_ok"))
                    if problem:
                        raise problem
                    return 200, answer
            if path == "/api/restart-back":
                if app.take_back() or _restart_taken_back(read_entries(t)[0]):   # pressed twice, or on two pages
                    return 200, {"ok": True}
                raise Conflict("too late to take the restart back: its new attempt has begun, or did not start. The Live tab "
                               "shows which. Stop ends a run that goes on")
            if path in ("/api/again", "/api/restart"):
                return self._again(t, path, body)
            if path == "/api/shutdown":
                # Closing ends a start that still checks. The page says so before it asks; one that did not know is told first.
                waits = _own_start(read_entries(t)[0])
                if waits != bool(body.get("drops_start")):
                    raise Conflict("a start is still being prepared, and closing the console now would drop it" if waits else
                                   "the start is no longer being prepared: look whether it runs, then close the console")
                app.gate.close()   # what has not started by now does not start
                entries, _ = read_entries(t)
                record(t, "user", "shutdown_requested")
                threading.Timer(0.3, app.shutdown).start()
                return 200, {"ok": True, "reopen": f"{CLI} console open {short_trial(t)}", "dropped": _own_start(entries)}
            if path == "/api/stages":
                return 200, {"ok": True, "entry": run_stages(t, "user", body.get("run"), body.get("stages"), app.watch,
                                                               body.get("unplaced_ok"))}
            if path == "/api/report":
                return 200, {"ok": True, "entry": rebuild_reports(t, "user", app.watch)}
            if path == "/api/export":
                return 200, export(t, "user", body.get("run"), body.get("replace"))
            if path == "/api/plan/preview":
                return 200, save_plan(t, body.get("model"), dry_run=True)
            if path == "/api/plan/save":
                return 200, save_plan(t, body.get("model"), body.get("base"), body.get("prompt_base"))
            if path == "/api/prompt":
                return 200, save_prompt(t, body.get("text", ""), body.get("base"))
            if path == "/api/settings":
                return 200, save_settings(t, body.get("changes") or {}, body.get("base"))
            if path == "/api/trial-text":
                return 200, save_trial_text(t, body.get("text", ""), body.get("base"))
            if path == "/api/fresh-output":
                return 200, fresh_output(t, body.get("base"))
            if path == "/api/add-attempt":
                return 200, add_attempt(t, body.get("base"))
            if path == "/api/message":
                return 200, {"entry": message(t, body.get("text"), body.get("about"))}
            return None

        def _again(self, t, path, body):
            mode = body.get("mode")
            if mode not in AGAIN_MODES:
                raise ConsoleError(f"choose where to run again: {' or '.join(AGAIN_MODES)}")
            restart = path == "/api/restart"
            # The plan the caller saw. It is checked here, before anything is stopped or changed,
            # and again when the new attempt starts.
            plan = body.get("plan")
            with app.lock:
                if app.checking.is_set():
                    raise Conflict("a readiness check or start is already in progress")
                if restart:
                    spec, _ = load(t)
                    job = active_job(t, read_entries(t)[0], output_dir(t, spec))
                    if not job:
                        raise ConsoleError("nothing is running; use Run again")
                    _beside_job(t, job)
                    _restart_preflight(t, spec, mode, plan)
                    _told_other(body, _would_start(t, mode, True), "Not restarted, and the run goes on: ", later(t) if mode == "same-folder" else "")
                    left = left_cleanups.way(t, output_dir(t, spec))   # asked before the stop: then the trial file can name another one
                    stop(t, "user", sure=body.get("unplaced_ok"))
                    record(t, "user", "restart_requested", mode=mode, **{"from": left}, job_n=job.get("n"), plan=str(plan or "")[:12],
                           pid=os.getpid())
                else:
                    _ensure_idle(t)
                    other_check(t)
                    _again_preflight(t, mode, plan)
                    _told_other(body, _would_start(t, mode), "Nothing was started: ", later(t) if mode == "same-folder" else "")
                app.checking.set()
                waits = app.restart = _Restart(app) if restart else None

            def after_stop():
                try:
                    deadline = time.time() + 15 * 60
                    while restart and time.time() < deadline and not waits.is_set():
                        spec, _ = load(t)
                        now_ = active_job(t, read_entries(t)[0], output_dir(t, spec))
                        if not now_ or now_["pid"] != job["pid"]:   # another run: the start says so
                            break
                        time.sleep(0.5)
                    if restart and waits.is_set():
                        raise Closing
                    run_again(t, actor="user", via="console", mode=mode, plan=plan,
                              accept_warnings=bool(body.get("accept_warnings")), on_launch=app.watch, left=restart, told=body.get("starts"),
                              gate=waits.gate if restart else app.gate, stop=waits or app.closing, seen=body.get("own_things"))
                finally:
                    app.restart = None
                    app.checking.clear()
                    if restart and waits.gate.closed and not waits.gate.passed and Path(t).exists():
                        record(t, "user", "start_blocked", taken_back=True,
                               reason="you took the restart back before the new attempt began")
                    if restart:
                        waits.over.set()
            app.background(after_stop)
            return 202, {"ok": True}

        # -- helpers
        def _host_ok(self):
            host = (self.headers.get("Host") or "").lower()
            return host in (f"127.0.0.1:{app.port}", f"localhost:{app.port}")

        def _cookie(self):
            for part in (self.headers.get("Cookie") or "").split(";"):
                name, _, value = part.strip().partition("=")
                if name == f"ajx_console_{app.port}":
                    return value
            return ""

        def _has_key(self):
            return hmac.compare_digest((self.headers.get("X-AJX-Token") or "").encode(), app.token.encode())

        def _viewing(self, method, path):
            """A link opened from the page (a report, a log, a worker's file), in a tab that has only the
            cookie. A browser sends the cookie to every other server on 127.0.0.1 too, so its value opens
            these files and nothing else."""
            return (method == "GET" and path.startswith(("/files/", "/logs/", "/workspace/"))
                    and hmac.compare_digest(self._cookie().encode(), app.view.encode()))

        def _session(self):
            """Let a page in that has the key or a ticket. A ticket's page gets the key in the answer."""
            ticket, answer = self._body().get("ticket"), {"ok": True}
            if app.use_ticket(ticket):
                answer["token"] = app.token
            elif not self._has_key():
                spent = ticket and isinstance(ticket, str)
                return self._json(410 if spent else 403, {"error": SPENT_TICKET if spent else NEED_KEY})
            self._json(200, answer, cookie=f"ajx_console_{app.port}={app.view}; HttpOnly; SameSite=Lax; Path=/")

        def _body(self):
            if "application/json" not in (self.headers.get("Content-Type") or ""):
                raise ConsoleError("expected a JSON body")
            try:
                length = int(self.headers.get("Content-Length") or 0)
            except ValueError:
                raise ConsoleError("malformed Content-Length") from None
            if not 0 <= length <= 2_000_000:
                raise ConsoleError("request too large or malformed")
            try:
                data = loads(decode(self.rfile.read(length)) or "{}")
            except (ValueError, RecursionError):
                raise ConsoleError("the request body is not valid JSON") from None
            if not isinstance(data, dict):
                raise ConsoleError("expected a JSON object")
            return data

        def _send_file(self, data, ctype, extra=None):
            if self._cookie_only:
                # It can hold this console's key or another one's (a trial made inside a workspace has its
                # own), and the cookie must not lead to either.
                data = _FILE_KEY.sub(rb"\1(key hidden)\2", data.replace(app.token.encode(), b"(key hidden)"))
            self._send(200, data, ctype, extra)

        def _send(self, status, data, ctype, extra=None):
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(data)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.send_header("Referrer-Policy", "no-referrer")
            for k, v in (extra or {}).items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(data)

        def _json(self, status, payload, cookie=None):
            extra = {"Set-Cookie": cookie} if cookie else None
            self._send(status, json.dumps(payload, ensure_ascii=False).encode("utf-8"),
                       "application/json; charset=utf-8", extra)

        def _static(self, path, ctype, csp=False):
            self._send(200, Path(path).read_bytes(), ctype, {"Content-Security-Policy": PAGE_CSP} if csp else None)

        def _file(self, rel):
            spec, _ = load(app.trial)
            root = output_dir(app.trial, spec).resolve()
            target = (root / urllib.parse.unquote(rel)).resolve()
            if not target.is_relative_to(root) or not target.is_file() or target.suffix not in CONTENT_TYPES:
                return self._json(404, {"error": "not found"})
            # Reports quote worker output: run them as an opaque origin, without the console's cookie.
            extra = {"Content-Security-Policy": REPORT_CSP} if target.suffix in (".html", ".svg") else None
            self._send_file(target.read_bytes(), CONTENT_TYPES[target.suffix], extra)

        def _workspace_file(self, rel):
            """A file the worker wrote, as plain text (or a download), from inside its workspace only."""
            run_id, _, inner = urllib.parse.unquote(rel).partition("/")
            spec, _ = load(app.trial)
            d = output_dir(app.trial, spec) / "runs" / Path(run_id).name
            root = _workspace(d, _run_state(d))
            if root is None or not inner:
                return self._json(404, {"error": "not found"})
            target = (root / inner).resolve()
            if not target.is_relative_to(root.resolve()) or not target.is_file():
                return self._json(404, {"error": "not found"})
            with open(target, "rb") as fh:
                data = fh.read(2_000_000)
            try:
                # The 2 MB cut can split a character: an incomplete UTF-8 tail is dropped, not called binary.
                text = codecs.getincrementaldecoder("utf-8")().decode(data, final=False)
                data = text.encode("utf-8")
                ctype, extra = "text/plain; charset=utf-8", {"Content-Security-Policy": "sandbox"}
            except UnicodeDecodeError:
                safe = urllib.parse.quote(target.name, safe="")  # the worker chose this name: percent-encode it
                ctype, extra = "application/octet-stream", {"Content-Disposition": f"attachment; filename*=UTF-8''{safe}"}
            self._send_file(data, ctype, extra)

        def _log(self, name):
            target = state_dir(app.trial) / "logs" / Path(urllib.parse.unquote(name)).name
            if not target.is_file():
                return self._json(404, {"error": "not found"})
            self._send_file(target.read_bytes(), "text/plain; charset=utf-8")

    return Handler


def _server_path(trial):
    return state_dir(trial) / "server.json"


# A console goes on with the program that started it: after an update its page still follows the old rules, and
# can run a cleanup that this ajx holds back. So it is never handed on as today's. Today's own console starts beside
# it, and server.json then has the old one's record under "other", to name it until it ends. ajx never ends it by
# itself: the person may be at work on its page. The Go CLI has the same rules (internal/console/other_ajx.go).

def _records(folder):
    """What server.json in folder says about its console, then about those that this one started beside."""
    try:
        info = json.loads((Path(folder) / STATE_DIR / "server.json").read_bytes().decode("utf-8", "replace"))
    except (OSError, ValueError, RecursionError):
        return
    while isinstance(info, dict):
        yield info
        info = info.get("other")


def _chain(consoles):
    """The record for server.json that names these consoles and no ended one; None for none."""
    first = None
    for info in reversed(consoles):
        first = {**{k: v for k, v in info.items() if k != "other"}, **({"other": first} if first else {})}
    return first


def _drop_record(trial):
    """Remove server.json, but for the records of live consoles in the folder that another ajx started: nothing else may
    tell of them."""
    path = _server_path(trial)
    try:
        if others := _chain(_other_ajx_of(trial, _in_folder)):
            _write_private(path, others)
            return
    except OSError:
        pass
    _forget(path)


def _record_of(folder, pid):
    """What server.json in folder says about the console pid, or None."""
    return next((info for info in _records(folder) if _pid_of(info) == pid), None)


def _other_ajx(trial):
    """The records of the live consoles of trial that another version of ajx started. One up to 1.2.3 gave no version."""
    try:
        trial = trial_file(trial, gone_ok=True)
    except (ConsoleError, OSError, ValueError, RuntimeError):
        return []
    return _other_ajx_of(trial, _same_trial)


def _other_ajx_of(trial, ours):
    """_other_ajx for the consoles whose trial is ours(path, trial): this file's, or any in its folder."""
    found = []
    for info in _records(trial.parent):
        pid = _live_pid(info)
        if pid is None or info.get("ajx") == __version__:
            continue
        served, kind = _served_by(pid)
        if kind is not True:
            continue
        answer = _ping_identity(info, 0.5)
        if answer is not None:
            if _pid_of(answer) == pid and ours(str(answer.get("trial") or ""), trial):
                found.append(info)
        elif ours(served, trial) or not os.path.isabs(served) and ours(str(info.get("trial") or ""), trial) and _wrote_record(pid, info):
            found.append(info)   # busy or stopped with Ctrl-Z
    return found


def _wrote_record(pid, info):
    """Whether pid began shortly before the record of its console was written: a process that took over the pid of a dead
    console began later."""
    row = next((parts for line in (_list_ps() or "").split("\n") if len(parts := line.split(None, 4)) == 5 and parts[0] == str(pid)), None)
    try:
        at = datetime.fromisoformat(info["started_at"].replace("Z", "+00:00")).timestamp()
        days, _, clock = row[3].rpartition("-")
        age = int(days or 0) * 86400 + sum(int(n) * 60 ** i for i, n in enumerate(reversed(clock.split(":"))))
    except (KeyError, AttributeError, TypeError, ValueError, OverflowError):
        return False
    return -2 < at - (time.time() - age) < 60


def _ajx_of(info):
    """The ajx that started a console."""
    version = info.get("ajx")
    return f"ajx {version}" if isinstance(version, str) and re.fullmatch(r"[0-9A-Za-z.+-]{1,40}", version) else "an older ajx"


def other_ajx_says(trial):
    """What is said about each console of trial that another ajx started."""
    return [f"a console that {_ajx_of(info)} started still runs for {short_trial(str(info.get('trial') or trial))} (process {_live_pid(info)}). Its page follows "
            "the rules of that ajx: it can run a cleanup that this one holds back. "
            f"End it with `kill {_live_pid(info)}`; runs keep going" for info in _other_ajx(trial)]


def held_says(trial):
    """Behind the way on for a cleanup of trial that is held back: "" when no such console runs."""
    return "".join(f". The page of process {_live_pid(info)}, a console that {_ajx_of(info)} started, would run it: "
                   f"end that console first with `kill {_live_pid(info)}`" for info in _other_ajx(trial))


def _ping_identity(info, timeout=2):
    """Ask the server on info's port, with info's session key, who it is: its answer ({ok, pid,
    trial}), or None when no console accepts that key."""
    return _ask_server(info, "/api/ping", None, timeout)


def _ask_server(info, path, body, timeout):
    """Send one request with info's session key to the server on info's port (a POST when there is a
    body): its answer, or None when it did not say ok."""
    try:
        req = urllib.request.Request(f"http://127.0.0.1:{int(info['port'])}{path}", data=body,
                                     headers={"X-AJX-Token": str(info["token"]), "Content-Type": "application/json"})
        # No proxy: the console is on this machine, whatever http_proxy says (as in the Go CLI).
        with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(req, timeout=timeout) as res:
            answer = json.loads(res.read())
    except (OSError, ValueError, KeyError, TypeError, OverflowError, http.client.HTTPException):
        return None
    return answer if isinstance(answer, dict) and answer.get("ok") is True else None


def _ticket_link(port, ticket):
    return f"http://127.0.0.1:{port}/#ticket={ticket}"


def _browser_link(info):
    """A link for the browser's command line, with a one-time ticket in place of the key; None when the
    console on info's port gives none (an older ajx, or one that is ending)."""
    ticket = (_ask_server(info, "/api/ticket", b"{}", 5) or {}).get("ticket")
    return _ticket_link(info["port"], ticket) if ticket else None


def _ping(info, timeout=2):
    return _ping_identity(info, timeout) is not None


def server_info(trial):
    try:
        trial = trial_file(trial, gone_ok=True)
    except ConsoleError:
        return None
    # A console of another ajx is not today's: see _other_ajx.
    info = next((one for one in _records(trial.parent) if one.get("ajx") == __version__ and _alive(one.get("pid")) and one.get("port")), None)
    if info is None:
        return None
    answer = _ping_identity(info)
    if answer is None:
        return None
    # It may serve another trial file of the folder (renamed or not there right now, too: its page would
    # show and start that one), or the folder that this one is a copy of.
    at = str(answer.get("trial") or "")
    return info if not os.path.isabs(at) or (os.path.isfile(at) and _same_trial(at, trial)) else None


class _LoopbackServer(http.server.ThreadingHTTPServer):
    def server_bind(self):
        # HTTPServer otherwise calls getfqdn, which can block on a machine's
        # resolver even for loopback. This console needs only its bound address.
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = self.server_address[:2]


def make_server(trial, port=0, idle=IDLE_SECONDS, foreground=False):
    """(httpd, app, info) bound to 127.0.0.1; `serve` runs it until shutdown or idle. `foreground`: it
    holds a terminal (`console open --foreground`), and server.json says so."""
    trial = trial_file(trial)
    app = App(trial, secrets.token_urlsafe(24), idle)
    httpd = _LoopbackServer(("127.0.0.1", int(port)), _handler(app))
    httpd.daemon_threads = True
    app.port = httpd.server_address[1]
    app.shutdown = lambda: threading.Thread(target=httpd.shutdown, daemon=True).start()
    url = f"http://127.0.0.1:{app.port}/#token={app.token}"
    info = {"pid": os.getpid(), "port": app.port, "token": app.token, "url": url, "started_at": now(),
            "trial": str(trial), "ajx": __version__}
    if foreground:
        info["foreground"] = True
    if others := _chain(_other_ajx(trial)):
        info["other"] = others
    _write_private(_server_path(trial), info)
    _remember_output(trial, load(trial)[0])
    record(trial, "console", "console_started", port=app.port)
    return httpd, app, info


_LOCK_ENV = "AJX_CONSOLE_LOCK"   # the open lock's descriptor, for the foreground console that an open becomes
_OPEN_WAIT = 30   # seconds; longer than one open takes to stop an old console and start a new one


def _open_lock(trial):
    """Make the opens of one trial take turns, those of the Go CLI too, so that two at once end with one
    console. It is an OS lock on the trial folder itself: a file in .ajx-console would go with
    `git clean -fdx`. It ends with the process that holds it. None means no lock: the file system has
    none, or the holder hangs; the open then goes on by what the process table shows."""
    try:
        fd = os.open(trial.parent, os.O_RDONLY)
    except OSError:
        return None
    deadline = time.time() + _OPEN_WAIT
    while True:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return fd
        except BlockingIOError:
            if time.time() < deadline:
                time.sleep(0.05)
                continue
        except OSError:
            pass
        os.close(fd)
        return None


def reserve_foreground(trial):
    """Give this process its turn to become trial's console in the terminal (foreground_argv): wait for
    other opens, stop a console that serves the trial but cannot be reached, and leave the lock to the
    command it becomes, which lets go once it serves. None when a console serves the trial already, else
    a function that gives the turn back when that command never ran."""
    lock = _open_lock(trial)

    def release():
        os.environ.pop(_LOCK_ENV, None)
        if lock is not None:
            os.close(lock)
    try:
        if server_info(trial):
            release()
            return None
        _clear_unreachable(trial)
    except BaseException:
        release()
        raise
    if lock is not None:
        os.set_inheritable(lock, True)
        os.environ[_LOCK_ENV] = str(lock)
    return release


def _inherited_lock(trial):
    """The lock that reserve_foreground left to this process, or None."""
    text = os.environ.pop(_LOCK_ENV, "")   # not for the commands this console starts
    if not re.fullmatch(r"[0-9]{1,9}", text, re.ASCII) or int(text) <= 2:
        return None
    try:
        if not os.path.samestat(os.fstat(int(text)), os.stat(trial.parent)):
            return None   # some other file of this process
        os.set_inheritable(int(text), False)
    except OSError:
        return None
    return int(text)


def _end_starts(trial, app):
    """A start that still waits or checks ends with the console: the journal says so."""
    app.gate.close()
    app.closing.set()
    deadline = time.monotonic() + CHECK_ENDS + 1
    while _CHECKS and time.monotonic() < deadline:
        time.sleep(0.02)
    if Path(trial).exists():
        if _own_start(read_entries(trial)[0]):
            _record_dropped(trial, "the console was closed", os.getpid())


def serve(trial, port=0, open_browser=False, idle=IDLE_SECONDS, announce=print, foreground=False):
    trial = trial_file(trial)
    httpd, stopped = None, False

    def shutdown(*_):
        nonlocal stopped
        stopped = True
        if httpd:
            threading.Thread(target=httpd.shutdown, daemon=True).start()

    main = threading.current_thread() is threading.main_thread()
    if main:   # before server.json says that this console is there: whoever reads that may stop it at once
        for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            if sig != signal.SIGHUP or signal.getsignal(sig) is not signal.SIG_IGN:  # nohup: it lives on when the terminal closes
                signal.signal(sig, shutdown)
    lock = _inherited_lock(trial)
    try:
        httpd, app, info = make_server(trial, port, idle, foreground)
    finally:
        if lock is not None:
            os.close(lock)   # server.json is there now: the next open finds this console
    url = info["url"]
    if stopped:   # while there was no server to tell yet
        shutdown()

    def watchdog():
        while True:
            time.sleep(15)
            if time.time() - app.last_request > app.idle and not app.busy():
                shutdown()
                return
    threading.Thread(target=watchdog, daemon=True).start()
    announce(url)
    if open_browser:
        webbrowser.open(_ticket_link(app.port, app.new_ticket()))
    try:
        httpd.serve_forever(poll_interval=0.5)
    except KeyboardInterrupt:
        pass
    finally:
        httpd.server_close()
        _end_starts(trial, app)
        if (read_json(_server_path(trial), {}) or {}).get("pid") == os.getpid():
            _drop_record(trial)
        record(trial, "console", "console_stopped")
        if main:   # a stop sends its signal twice: the second one must not kill what only exits now
            for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
                signal.signal(sig, signal.SIG_IGN)
    return 0


def foreground_argv(trial, port=0, open_browser=False):
    """The command that serves trial (an absolute trial file) in the terminal: the `console serve` line
    of a background console plus --foreground. `console open --foreground` becomes this command, so the
    process table shows a foreground console as it shows any other, with an absolute trial path, and
    list, stop and stop --all need no second rule."""
    return [sys.executable, *_interpreter_flags(), str(AJX_BIN), "console", "serve", str(trial),
            "--port", str(port), "--foreground", *(["--open"] if open_browser else [])]


def _interpreter_flags():
    """The flags this Python was started with that say what it may load or write (-I, or -E -s -P,
    and -B): the console that goes on in the terminal keeps them."""
    flags = sys.flags
    if flags.isolated:
        keep = ["-I"]
    else:
        keep = [flag for flag, on in (("-E", flags.ignore_environment), ("-s", flags.no_user_site),
                                      ("-P", getattr(flags, "safe_path", False))) if on]
    return keep + (["-B"] if flags.dont_write_bytecode else [])


_SPAWNED = {}  # servers this process started, so it can reap them when it stops one


def open_console(trial, *, port=0, open_browser=True, timeout=15):
    """Reuse this trial's console or start one in the background; return its server info. A console that
    serves the trial but cannot be reached (server.json is gone or it does not answer) is stopped first,
    so a trial never gets a second one. One that another version of ajx started goes on beside it (_other_ajx)."""
    trial = trial_file(trial)
    info = server_info(trial)
    if not info:
        lock = _open_lock(trial)
        try:
            info = server_info(trial) or _start_console(trial, port, timeout)   # another open may have started one
        finally:
            if lock is not None:
                os.close(lock)
    if open_browser:
        link = _browser_link(info)
        if link:
            webbrowser.open(link)
        else:
            info["not_opened"] = True   # no link that is safe on the browser's command line
    return info


def _start_console(trial, port, timeout):
    _clear_unreachable(trial)
    _drop_record(trial)
    log = state_dir(trial) / "server.log"
    with open(log, "ab") as fh:
        proc = subprocess.Popen([sys.executable, str(AJX_BIN), "console", "serve", str(trial), "--port", str(port)],
                                cwd=str(trial.parent), stdin=subprocess.DEVNULL, stdout=fh, stderr=subprocess.STDOUT,
                                start_new_session=True, env=_job_env())
    _SPAWNED[proc.pid] = proc
    deadline = time.time() + timeout
    while True:
        info = read_json(_server_path(trial), None)
        if isinstance(info, dict) and info.get("pid") == proc.pid and _ping(info):
            info["started"] = True
            return info
        if proc.poll() is not None or time.time() > deadline:
            if proc.poll() is None:
                _terminate(proc.pid)   # it would serve on, though this open says that it did not start
            tail = log.read_text(encoding="utf-8", errors="replace").splitlines()[-8:] if log.exists() else []
            raise ConsoleError("the console did not start" + (":\n" + "\n".join(tail) if tail else ""))
        time.sleep(0.1)


def _console_kind(text):
    """Read a command line from the process table: True when it is an `ajx console ...` process,
    False when it is not, None when that cannot be told (`ps` failed, or a console command under
    another program name)."""
    if text is None:
        return None
    if " console " not in f" {text} ":
        return False
    return True if "ajx" in text else None


def _served_path(text):
    """The trial named after `console serve` on a command line, or ""."""
    if not text or " console serve " not in f" {text} ":
        return ""
    path = f" {text} ".split(" console serve ", 1)[1].rsplit(" --port", 1)[0].strip()
    while path.endswith((" --foreground", " --open")):   # typed by hand, without --port
        path = path.rsplit(" --", 1)[0].strip()
    return path


def _served_by(pid):
    """_served_path and _console_kind for pid, a process known to be alive: a `ps` that says nothing
    about it cannot tell (None)."""
    text = _ps_command(pid) or None
    return _served_path(text), _console_kind(text)


def _folder_of(path):
    """The resolved folder of a trial path, or of a trial folder."""
    path = Path(path)
    return (path if path.is_dir() else path.parent).resolve()


def _in_folder(served, trial):
    """Whether served, the absolute trial path or folder on a console's command line, lies in trial's
    folder (one folder has one console)."""
    try:
        return os.path.isabs(served) and _same_folder(_folder_of(served), trial.parent)
    except (OSError, ValueError, RuntimeError):
        return False


def _same_trial(served, trial):
    """Whether served, as in _in_folder, is this very trial file and not another one in its folder. A
    served file that is gone was renamed: the console counts as that of any trial in the folder."""
    if not _in_folder(served, trial):
        return False
    if os.path.isdir(served):
        served = os.path.join(served, "trial.toml")
    try:
        there = os.stat(served)
    except OSError:
        return True
    try:
        return os.path.samestat(there, os.stat(trial))
    except OSError:
        return False


def _serves_other(pid, info, trial):
    """The trial file that pid, a console of trial's folder, serves when it is another one than trial, or ""."""
    served = _served_by(pid)[0]
    if not os.path.isabs(served):   # a foreground console of an older ajx
        served = str((info or {}).get("trial") or "")
    return served if _in_folder(served, trial) and not _same_trial(served, trial) else ""


def other_console(trial):
    """The console that serves another trial file of trial's folder, as (pid, that file), or (0, ""). The
    folder has room for one console (.ajx-console), and its page shows, starts and edits only its own
    file."""
    trial = trial_file(trial)
    for info in _records(trial.parent):
        pid = _live_pid(info)
        other = pid is not None and _serves_other(pid, info, trial)
        if other and _is_this_console(pid, info, trial)[0]:
            return pid, other
    return next(((p, served) for p, _, served in _scan_consoles() or []
                 if _in_folder(served, trial) and not _same_trial(served, trial)), (0, ""))


def _same_folder(a, b):
    """Also holds for two spellings of one folder (letter case on a file system that ignores it)."""
    if a == b:
        return True
    try:
        return os.path.samefile(a, b)
    except OSError:
        return False


def _serves_trial(pid, trial):
    served, kind = _served_by(pid)
    return kind is True and _in_folder(served, trial)


def _claims(folder, pid):
    """Whether folder still has a server.json naming pid."""
    return _record_of(folder, pid) is not None


def _is_this_console(pid, info, trial):
    """Prove, before any signal, that pid is the console server of this trial's folder and not a
    process that took over a dead console's pid. The process table must show pid as an `ajx console`
    process, so a process of any other kind is never signalled, whatever server.json or a listener
    says. Then one of two must hold.
    It answers: the server on the recorded port accepts the recorded session key (random, kept in this
    user-only file) and answers as pid, serving a trial in this folder. A reused pid does not answer
    so. When it serves a trial elsewhere, the folder was copied or moved: it is this folder's console
    only when the trial it serves is no longer there and no folder it names (in its answer, on its
    command line) still has a server.json for pid; a copied folder's original still has one of the two.
    It is silent (busy or hung): its command line is `ajx console serve` with an absolute trial path in
    this folder.
    The second result is False when pid is no console at all, True when it is, None when that cannot
    be told.
    shortcut: the pid can still change hands between this proof and the signal (milliseconds); hold a
    pidfd instead once every supported platform has one."""
    served, kind = _served_by(pid)
    if kind is not True:
        return False, kind
    answer = _ping_identity(info)
    at = str(answer.get("trial") or "") if answer is not None else ""
    if answer is not None and _pid_of(answer) == pid and os.path.isabs(at):
        try:
            there = _folder_of(at)
            if _same_folder(there, trial.parent):
                return True, True
            if not os.path.isfile(at) and not _claims(there, pid) and not (os.path.isabs(served) and _claims(_folder_of(served), pid)):
                return True, True
        except (OSError, ValueError, RuntimeError):
            pass
    return _in_folder(served, trial), True


_PID_MAX = 2**31 - 1   # no system gives a process a larger id; a larger number would be cut short


def _pid_of(info):
    pid = info.get("pid") if isinstance(info, dict) else None
    if isinstance(pid, bool) or not isinstance(pid, (int, float, str)):
        return None
    if isinstance(pid, str) and not re.fullmatch(r"[+-]?[0-9]+", pid.strip(), re.ASCII):
        return None
    try:
        return int(pid)
    except (ValueError, OverflowError):
        return None


def _forget(path):
    try:
        path.unlink(missing_ok=True)
    except OSError:
        try:
            path.rmdir()   # an empty folder in the file's place, as the Go CLI removes it
        except OSError:
            pass


def _live_pid(info):
    """The process that info (server.json) names, or None when it names none that runs."""
    pid = _pid_of(info)
    return pid if pid is not None and 1 < pid <= _PID_MAX and _alive(pid) else None


def _server_file(trial):
    try:
        return json.loads(_server_path(trial).read_bytes().decode("utf-8", "replace"))
    except (OSError, ValueError, RecursionError):
        return None


def stop_console(trial, timeout=5):
    """Stop every console server of this trial (never a run); False when none was running. A trial folder
    means every trial file in it; a trial file leaves a console that serves another file of the folder
    alone. It looks in server.json and in the process table (server.json may be gone, or name only the newest one),
    and looks again after the wait, so True and False both mean that none is left. Only a process proven
    to be such a server is signalled: when server.json names a live process that is not, ConsoleError
    says so (the file is removed when that process is no console). A console that could not be stopped is
    a ConsoleError too."""
    ours = _in_folder if Path(trial).expanduser().is_dir() else _same_trial
    trial = trial_file(trial)
    path = _server_path(trial)
    info = _server_file(trial)
    pid = _live_pid(info)
    first = [_live_pid(one) for one in _other_ajx_of(trial, ours)]   # the process table does not tell of a foreground one up to 1.2.3
    stale = None
    if pid is None:
        _drop_record(trial)
    elif pid in first:
        pid = None
    else:
        proven, kind = _is_this_console(pid, info, trial)
        if not proven and kind is not False:
            raise ConsoleError(f"{path} names process {pid}, which could not be proven to be this trial's console: "
                               "it may be another trial's, or one that does not answer. No signal was sent and the file "
                               "was kept. See what is running with: ajx console list")
        if not proven:
            _drop_record(trial)
            stale = ConsoleError(f"{path} named process {pid}, which is not this trial's console. No signal was "
                                 "sent and the stale file was removed. See what is running with: ajx console list")
            pid = None
        elif (other := _serves_other(pid, info, trial)) and not ours(other, trial):
            pid = None
    stopped = _stop_serving(trial, [one for one in first if one] + [pid] * (pid is not None), ours, timeout)
    if not stopped and stale:
        raise stale
    return stopped > 0


class _NoTable(ConsoleError):
    """Nobody can say which consoles run."""

    def __init__(self):
        super().__init__("the process table could not be read (`ps` failed, and there is no /proc), so it is not known "
                         "which consoles run")


_STOP_ROUNDS = 5   # something that starts a new console each time must not hold the command forever


def _stop_serving(trial, first, ours, timeout=5, spare=()):
    """Stop `first` (pids proven to be consoles of the trial) and every console in the process
    table whose path is ours(path, trial), until a look after the wait finds no other (at most
    _STOP_ROUNDS times). The consoles of `spare` get no signal. Returns how many it stopped; ConsoleError names each process that is left."""
    sent, left, seen, waited = [], [], {os.getpid(), *map(_live_pid, spare)}, 0

    def term(pid):
        seen.add(pid)
        try:
            _terminate(pid)
        except ProcessLookupError:
            return
        except OSError:
            left.append(f"process {pid} is a console of this trial, and the signal was refused")
            return
        sent.append(pid)

    for pid in first:   # in turn: today's console puts the record of one that still runs back
        term(pid)
        for one in sent[waited:]:
            _await_end(one, timeout)
        waited = len(sent)
    for turn in itertools.count(1):
        for pid in sent[waited:]:
            _await_end(pid, timeout)
        waited = len(sent)
        consoles = _scan_table()
        if consoles is None:
            raise _NoTable()
        unsure = []
        for pid, _, served, proven in consoles:
            if pid in seen or not ours(served, trial):
                continue
            if not proven:
                unsure.append(f"process {pid} names this trial as a console does, but could not be proven to be one, "
                              "so it got no signal")
                continue
            still = _still_console(pid, served)
            if still is None:
                raise _NoTable()
            if still and turn > _STOP_ROUNDS:
                left.append(f"process {pid} is a console of this trial that started while others were being stopped")
            elif still:
                term(pid)
        if waited == len(sent):
            left += unsure
            break
    alive = [pid for pid in sent if _still_runs(pid)]
    left += [f"process {pid} is a console of this trial and still runs after the signal" for pid in alive]
    stopped = len(sent) - len(alive)
    if left:
        raise ConsoleError(f"not stopped: {'; '.join(left)}."
                           + (f" {stopped} other console(s) of this trial stopped." if stopped else "")
                           + " See what is running with: ajx console list")
    return stopped


def _terminate(pid):
    """Ask a process to stop. A frozen one (Ctrl-Z) cannot end, so it is woken, with the signal waiting
    for it: it should not take up work first. The signal is sent again after that, because on macOS a Go
    program never sees one that came while it was frozen, and would serve on."""
    os.kill(pid, signal.SIGTERM)
    try:
        os.kill(pid, signal.SIGCONT)
        os.kill(pid, signal.SIGTERM)
    except OSError:
        pass   # it has ended already


def _await_end(pid, timeout):
    """Wait for a console that got its signal."""
    own = _SPAWNED.pop(pid, None)
    if own:
        try:
            own.wait(timeout)
        except subprocess.TimeoutExpired:
            pass
        return
    deadline = time.time() + timeout
    while time.time() < deadline and _alive(pid):
        time.sleep(0.1)


def _still_runs(pid):
    """Whether pid, a console that got its signal, is still there. A zombie, or a process that took over
    the pid, is not; when `ps` cannot tell, it is."""
    return _alive(pid) and _served_by(pid)[1] is not False and _alive(pid)


def _clear_unreachable(trial):
    """Stop the consoles that serve trial though none answers for it, before a new one starts, and refuse
    while another trial file of the folder has a console. When the
    process table cannot be read, or server.json names a process that is not provably this trial's, that
    says nothing and the new one starts."""
    pid, other = other_console(trial)
    if pid:
        raise ConsoleError(f"the console of another trial file runs in this folder: process {pid} serves {other}. A folder "
                           f"has one console at a time, so none was started for {trial}. Stop that one first: "
                           f"ajx console stop {other}")
    info = _server_file(trial)
    pid, others = _live_pid(info), _other_ajx(trial)
    if pid is not None and (others and _live_pid(others[0]) == pid or not _is_this_console(pid, info, trial)[0]):
        pid = None
    try:
        _stop_serving(trial, [] if pid is None else [pid], _same_trial, spare=others)
    except _NoTable:
        pass
    except ConsoleError as exc:
        raise ConsoleError(f"no new console was started, because one may still serve this trial: {exc}") from None


def _list_ps():
    """The process table, one `pid uid stat etime command` row per process; None when neither `ps` nor /proc can tell.
    -ww: without it `ps` cuts each row to $COLUMNS (and BSD `ps` to the terminal width), also when its
    output is a pipe, and a cut row hides a console. A table without this very process is not the whole
    table."""
    try:
        res = subprocess.run(["ps", "-axww", "-o", "pid=,uid=,stat=,etime=,command="], capture_output=True,
                             encoding="utf-8", errors="replace", timeout=10, env=_ps_env())
    except (OSError, subprocess.TimeoutExpired):
        return _proc_table()
    whole = res.returncode == 0 and re.search(rf"^ *{os.getpid()} ", res.stdout, re.MULTILINE)
    return res.stdout if whole else _proc_table()   # as the Go CLI: a failed `ps` tells nothing


def _console_argv(command):
    """Whether command is, word for word, how a console server is started: a program named ajx, alone or
    as the script file of a Python (ajx-python in a release package), and then `console serve`. A shell
    wrapper, an editor or a search that only shows those words is not, and neither is a Python module
    (`-m ajx`)."""
    if " console serve " not in f" {command} ":
        return False
    words = f" {command} ".split(" console serve ", 1)[0].split()
    if not words or os.path.basename(words[-1]) not in ("ajx", "ajx-python"):
        return False
    if len(words) == 1:
        return os.path.basename(words[0]) == "ajx"
    return ("/" in words[-1] and os.path.basename(words[0].rstrip("/")).lower().startswith("python")
            and all(w.startswith("-") and w not in ("-c", "-m") for w in words[1:-1]))


def _proven_console(pid, command, trial):
    """Whether the row (pid, command) of the process table is a real console server and not a process
    whose line only looks like one. Either the command is a console's word for word (_console_argv), or
    it starts with this very program, whatever its name, or the folder it names has a server.json for pid and pid passes the proof that `console stop <trial>`
    asks for (_is_this_console).
    shortcut: a program under another name, or a program or Python path with a space in it, fails the
    first test, so to other programs such a console is seen only while its folder has its server.json; read the argv
    itself (/proc, sysctl) when that matters."""
    if _console_argv(command) or command.startswith(f"{sys.executable} {AJX_BIN} console serve "):
        return True
    info = _record_of(Path(trial).parent, pid)
    return info is not None and _is_this_console(pid, info, Path(trial))[0]


_SHELLS = ("sh", "bash", "dash", "ash", "zsh", "ksh", "fish")


def _scan_consoles(known=0):
    """The console servers of the current user in the process table, as (pid, elapsed, trial): rows of
    other users, zombies and look-alikes are left out. None when the process table could not be read.
    `known` is a pid that was proven a console before: its row needs no second proof (a console removes
    its server.json while it shuts down)."""
    rows = _scan_table(known)
    return None if rows is None else [row[:3] for row in rows if row[3]]


def _scan_table(known=0):
    """_scan_consoles with the unproven rows left in, as (pid, elapsed, trial, proven)."""
    text = _list_ps()
    if text is None:
        return None
    found = []
    for line in text.split("\n"):
        parts = line.split(None, 4)
        if len(parts) < 5 or not all(re.fullmatch(r"[0-9]+", p, re.ASCII) for p in parts[:2]):
            continue
        pid, command = int(parts[0]), parts[4].strip()
        if not 1 < pid <= _PID_MAX or int(parts[1]) != os.geteuid() or parts[2].startswith("Z"):
            continue
        trial = _served_path(command)
        if not trial:
            continue
        proven = pid == known or _proven_console(pid, command, trial)
        if not proven and os.path.basename(command.split()[0]).removeprefix("-") in _SHELLS:
            continue   # a script that shows a console's command line: surely no console
        found.append((pid, parts[3], trial, proven))
    return found


def list_consoles():
    """Console servers running for this user: [{pid, elapsed, trial, short, url, started_at, other_ajx}]. short is the
    folder, or the trial file when it is not trial.toml; other_ajx says who started it when that was another version. ConsoleError when nobody can tell."""
    found = []
    consoles = _scan_consoles()
    if consoles is None:
        raise _NoTable()
    for pid, elapsed, trial in consoles:
        own = _record_of(Path(trial).parent, pid)
        info = own or read_json(Path(trial).parent / STATE_DIR / "server.json", {})
        info = info if isinstance(info, dict) else {}
        found.append({"pid": pid, "elapsed": elapsed, "trial": trial,
                      "short": short_trial(trial),
                      "url": own.get("url") if own else None, "started_at": info.get("started_at"),
                      "other_ajx": _ajx_of(own) if own and own.get("ajx") != __version__ else None})
    return found


def _still_console(pid, trial, signalled=False):
    """Whether a fresh look at the process table shows pid as this user's console server for trial: not
    ended, not a zombie, and not a pid that another process took over. None when the process table could
    not be read, so nothing is known. `signalled`: pid was proven and signalled already, so its row is
    enough."""
    consoles = _scan_consoles(pid if signalled else 0)
    return None if consoles is None else any(p == pid and t == trial for p, _, t in consoles)


def stop_all(timeout=5, before=None):
    """Stop every console server of the current user (never a run) and say what became of each:
    [(console, outcome, why)], where outcome is "stopped", "ended" (it was gone before a signal could be
    sent) or "failed". `before`, when given, gets the list before any is signalled. Each console is
    looked up again just before its signal, so only a process that is a console at that moment is
    signalled; one that cannot be stopped does not keep the rest from being stopped."""
    consoles = list_consoles()
    if before:
        before(consoles)
    results = []
    for c in consoles:
        pid = c["pid"]
        still = _still_console(pid, c["trial"]) if isinstance(pid, int) and pid > 1 else False
        if still is None:
            results.append((c, "failed", "the process table could not be read, so no signal was sent"))
            continue
        if not still:
            results.append((c, "ended", ""))
            continue
        try:
            _terminate(pid)
        except ProcessLookupError:
            results.append((c, "ended", ""))
            continue
        except OSError:
            results.append((c, "failed", "the signal was refused"))
            continue
        results.append((c, "stopped", ""))
        own = _SPAWNED.pop(pid, None)
        if own:
            try:
                own.wait(timeout)
            except subprocess.TimeoutExpired:
                pass

    def running(result):
        return result[1] == "stopped" and _alive(result[0]["pid"])

    deadline = time.time() + timeout
    while time.time() < deadline and any(running(r) for r in results):
        time.sleep(0.1)
    # A zombie still has its pid but is no console any more.
    return [(r[0], "failed", "it was still running after the signal")
            if running(r) and _still_console(r[0]["pid"], r[0]["trial"], True) is not False else r for r in results]


def copy_demo(dest, force=False):
    dest = Path(dest).expanduser().resolve()
    if dest.exists() and any(dest.iterdir()) and not force:
        raise ConsoleError(f"{dest} is not empty; choose a new folder or pass --force")
    shutil.copytree(DEMO_DIR, dest, dirs_exist_ok=True,
                    ignore=shutil.ignore_patterns("__pycache__", "*.pyc", "ajx-reports", STATE_DIR))
    # The copy keeps its attempts' workspaces inside itself, so a run killed halfway leaves no folder
    # in the system's temporary folder. Where no new attempt may start (root_inside), it takes a place that will do.
    trial = dest / "trial.toml"
    spec, problem = load(trial)
    workspaces = str(dest / DEMO_WORKSPACES)
    if not problem:
        spec["trial"]["workspace_root"] = workspaces
        if specmod.root_problem(spec, specmod.run_plan(spec)):
            workspaces = root_inside.free_root(spec) or "/tmp"
    trial.write_text(set_value(trial.read_text(encoding="utf-8"), "trial", "workspace_root", workspaces),
                     encoding="utf-8")
    return trial
