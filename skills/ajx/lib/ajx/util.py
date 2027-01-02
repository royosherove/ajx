"""Shared helpers: time, hashing, json io, placeholder filling, subprocess with timestamps."""

import codecs
import hashlib
import io
import json
import math
import errno
import fcntl
import shutil
import stat
import os
import re
import secrets
import select
import shlex
import signal
import subprocess
import sys
import tempfile
import threading
import time
from contextlib import contextmanager, suppress
from datetime import datetime, timezone
from pathlib import Path

from . import auth_lines, cut_docker, known_values, worker_owner

SKILL_ROOT = Path(__file__).resolve().parents[2]
# Only these parts of the skill define its behavior; examples, tests and generated reports do not.
FINGERPRINT_PARTS = ("SKILL.md", "bin", "lib", "prompts", "schemas", "references", "assets")


@contextmanager
def say_when_slow(seconds=3):
    """Around a look at the files: says once in this process what takes so long. (Go: util.SayWhenSlow.)"""
    def say():
        if not _said:
            _said.append(True)
            with suppress(OSError, ValueError):   # nobody reads it any more
                print("ajx is still reading the starting files; many or large files take a while", file=sys.stderr, flush=True)
    timer = threading.Timer(seconds, say)
    timer.daemon = True
    timer.start()
    try:
        yield
    finally:
        timer.cancel()


_said = []


def now():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def say(ctx, text):
    """Tell the person watching the run something, when anybody listens."""
    if ctx.get("log"):
        ctx["log"](known_values.hide(text))


def one_line(text, limit):
    text = " ".join(str(text or "").split())
    return text if len(text) <= limit else text[:limit - 3] + "..."


def end_of(path, limit):
    """The last `limit` characters of a text file, "" when it cannot be read."""
    try:
        return Path(path).read_text(encoding="utf-8", errors="replace")[-limit:]
    except OSError:
        return ""


_DOCKER_TROUBLE = re.compile(
    r'(?m)^(?:time="[^"]*" level=error msg=")?(?:Error response from daemon|error during connect|'
    r"Cannot connect to the Docker daemon|error waiting for|unexpected EOF|OCI runtime exec failed|(?:read|write) unix ).*$")


def docker_client_words(stderr):
    """The lines of an error output that the docker client itself writes when a container or a command did not end
    by its own, in one line; "" when there are none. Nothing of what the program wrote is in it."""
    return one_line(" ".join(_DOCKER_TROUBLE.findall(stderr or "")), 600)


def parse_ts(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def seconds_between(a, b):
    if not a or not b:
        return None
    return round((parse_ts(b) - parse_ts(a)).total_seconds(), 3)


def same_process(record):
    """Whether the process that a record of ajx names (pid, started, at) still runs. Its number alone says nothing:
    after a restart of the machine or the container, or some time later, another process has it, this one perhaps.
    `started` is what worker_owner.process_start gave when the record was made. A record of an older ajx has none;
    what started after it was made is then another process."""
    try:
        pid = int(record.get("pid") or 0)
        if pid <= 0:
            return False
        os.kill(pid, 0)
    except PermissionError:
        pass
    except (OSError, TypeError, ValueError, OverflowError):
        return False
    try:  # ended, and its parent has not collected it: in a container whose first process collects nobody, for good
        with open(f"/proc/{pid}/stat", "rb") as fh:
            if fh.read().rpartition(b")")[2].split()[0] in (b"Z", b"X"):
                return False
    except (OSError, IndexError):
        pass  # no /proc, or it ended just now
    began, since = worker_owner.process_start(pid)
    if not began or record.get("started"):
        return not began or began == record["started"]
    try:
        made = parse_ts(str(record.get("at") or record.get("started_at"))).timestamp()
    except (ValueError, OverflowError):
        return True
    return since < made + 10  # the system's own start times are rounded, and a clock is set


def sha256_bytes(data):
    return hashlib.sha256(data).hexdigest()


def sha256_file(path):
    return sha256_bytes(Path(path).read_bytes())


def skill_fingerprint():
    """Content hash of the skill's behavior-defining files, used as ajx_skill_revision."""
    digest = hashlib.sha256()
    for part in FINGERPRINT_PARTS:
        root = SKILL_ROOT / part
        paths = [root] if root.is_file() else sorted(p for p in root.rglob("*") if p.is_file()) if root.exists() else []
        for path in paths:
            if "__pycache__" in path.parts:
                continue
            digest.update(str(path.relative_to(SKILL_ROOT)).encode())
            digest.update(path.read_bytes())
    return "sha256:" + digest.hexdigest()[:16]


def whole(text):
    """The text with half of a surrogate pair, which no file and no pipe takes, as U+FFFD."""
    return text if text.isascii() else re.sub("[\ud800-\udfff]", "\ufffd", text)


def decode(data):
    """An agent's bytes as the Go CLI reads them: each byte that is no UTF-8 becomes one U+FFFD."""
    return whole(data.decode("utf-8", "surrogateescape"))


# A half that may stand alone. A whole pair is common and does not match; two backslashes before it are looked at closely.
_HALF = re.compile(r"\\u[dD][89abAB]..(?!\\u[dD][c-fC-F])|(?<!\\u[dD][89abAB]..)\\u[dD][c-fC-F]|\\\\u[dD][89a-fA-F]", re.S)
# A pair and any other escape stay, also a written-out backslash before "ud83d"; group 1 is a half.
_ESCAPE = re.compile(r"\\(?:u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}|(u[dD][89a-fA-F][0-9a-fA-F]{2})|.)", re.S)


def loads(text, **options):
    """json.loads for text an agent had a part in. A tool that cuts a string inside an emoji writes half of
    it (\\ud83d alone), which Python keeps and then cannot write; it becomes U+FFFD here, as in the Go CLI."""
    if _HALF.search(text):
        text = _ESCAPE.sub(lambda m: "\\ufffd" if m[1] else m[0], text)
    return json.loads(whole(text), **options)


def clean(value):
    """A JSON value from a plugin or a person, with the same rule."""
    return loads(json.dumps(value))


def read_json(path, default=None):
    path = Path(path)
    if not path.exists():
        return default
    return loads(path.read_text(encoding="utf-8"))


def file_id(path):
    """The device and the inode number of the file or folder at path, as text; ("", "") when it is not
    there. A copy never has those of its original."""
    try:
        info = os.stat(path)
    except OSError:
        return "", ""
    return str(info.st_dev), str(info.st_ino)


# Which files this process wrote: `git checkout` and others can put a file of the same name in the place of one, and only who wrote
# it tells them apart. A file is known by its number on the disk, with its size and time, as a number is given again. The Go CLI does
# the same (util.Wrote).
_WRITTEN = {}   # (device, number) -> (size, time); None while it can still grow
OUTPUTS = {}    # folder of an attempt at work -> what to do when a command began to print into a file there, and when it ended: before ajx reads that file. And when its launch record was written, and before it writes over a file that is not its own


def wrote(path, grows=False):
    """ajx wrote what stands at path now. grows: a command goes on writing into it."""
    with suppress(OSError):
        info = os.lstat(path)
        _WRITTEN[info.st_dev, info.st_ino] = None if grows else (info.st_size, info.st_mtime_ns)


def _printed_all(file):
    """The command ended, so this does not grow any more. Else a file that gets the number of one that is gone counts as ajx's."""
    with suppress(OSError, ValueError):
        info = os.fstat(file.fileno())
        _WRITTEN[info.st_dev, info.st_ino] = (info.st_size, info.st_mtime_ns)


def wrote_it(info):
    """This process wrote that file."""
    return _WRITTEN.get((info.st_dev, info.st_ino), ()) in (None, (info.st_size, info.st_mtime_ns))


def others_first(path):
    """Before ajx writes over what stands at path: when it did not write that, another project can have come there, whose files go aside first."""
    with suppress(OSError):
        if not wrote_it(os.lstat(path)):
            outputs_at(Path(path).parent)


def write_text(path, text):
    """For a file of an attempt."""
    others_first(path)
    try:
        Path(path).write_text(text, encoding="utf-8")
    finally:
        wrote(path)


def outputs_at(folder):
    OUTPUTS.get(str(folder), lambda: None)()


def write_json(path, data):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    text = whole(json.dumps(data, indent=2, ensure_ascii=False)) + "\n"   # a file an agent named can be no UTF-8 either
    # Always a new file: what already holds the name <path>.tmp, a person's file or a link, is neither
    # written over nor followed.
    tmp = path.with_suffix(path.suffix + ".tmp")
    while True:
        try:
            handle = tmp.open("x", encoding="utf-8")
            break
        except FileExistsError:
            tmp = path.with_suffix(f"{path.suffix}.{secrets.token_hex(4)}.tmp")
    try:
        with handle:
            handle.write(text)
        others_first(path)
        tmp.replace(path)
        wrote(path)
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise


def write_record(path, data):
    """write_json for a record that must also be written on a full disk: it then uses the room kept in the same
    folder (worker_owner.keep_room)."""
    worker_owner.with_room(path, lambda: write_json(path, data))


# Every report page ajx writes ends with a mark: a comment with the hash of the text above it. A page whose mark
# does not fit was changed by a person (or is from an ajx without marks), and is never replaced without a copy.
# internal/util/page.go writes the same marks.
_PAGE_MARK = re.compile(r"^<!-- ajx page [0-9a-f]{64} -->\n?", re.M)
# What differs between two renderings of the same page: when and by which ajx it was made.
_PAGE_MADE = re.compile(rb"Generated \d{4}-\d\d-\d\dT[\d:.]+Z|<dt>Skill revision</dt><dd>[^<]*</dd>")


def unmark_page(text):
    return _PAGE_MARK.sub("", text)


def mark_page(text):
    """`text` with its mark as the last line."""
    text = text if text.endswith("\n") else text + "\n"
    return f"{text}<!-- ajx page {sha256_bytes(text.encode('utf-8'))} -->\n"


def edited_page(path):
    """(whether `path` holds anything but a page exactly as ajx wrote it, what it holds). A missing or empty file
    is not edited; a link, or a file that cannot be read, may be a person's."""
    try:
        mode = os.lstat(path).st_mode
    except OSError:
        return False, b""  # nothing is there, or nothing can be: the write says why
    if not stat.S_ISREG(mode):
        return not stat.S_ISDIR(mode), b""
    try:
        data = Path(path).read_bytes()
    except OSError:
        return True, b""
    if not data.strip():
        return False, b""
    text, mark, _ = data.rpartition(b"<!-- ajx page ")
    if not mark:
        return True, data
    try:
        return data != mark_page(text.decode("utf-8")).encode("utf-8"), data
    except UnicodeDecodeError:
        return True, data


def page_marked(path):
    """The page has a mark of ajx, right or not."""
    try:
        return marked(Path(path).read_bytes())
    except OSError:
        return False


def marked(data):
    return bool(_PAGE_MARK.search(data.decode("utf-8", "replace")))


_DATA = "asks.json, telemetry.execute.json, run.json, verify.json, digest.md and journey.md"
_MADE_FROM = {**dict.fromkeys(("digest.md", "digest.narrator.md"), "execute.raw.jsonl and verify.json"),
              **dict.fromkeys(("journey.md", "narrate.prompt.md", "extract.prompt.md"), "digest.md, digest.narrator.md and journey.md"),
              **dict.fromkeys(("matrix.md", "index.html"), "the files in runs/"), **dict.fromkeys(("README.md", "task-prompt.md"), "")}   # the last two: of the example


def keep_page(path, why):
    """Moves a page to <name>.earlier<ext> beside it, never over one that is there, and says so."""
    path = Path(path)
    kept, n = path.with_name(f"{path.stem}.earlier{path.suffix}"), 1
    while os.path.lexists(kept):
        n += 1
        kept = path.with_name(f"{path.stem}.earlier-{n}{path.suffix}")
    try:
        path.rename(kept)
    except OSError as exc:
        raise OSError(f"{path} {why}. It was not replaced, because that version could not be kept: {exc}") from exc
    try:
        source = _MADE_FROM.get(path.name, _DATA)
        print(f"{path} {why}. That version is kept as {kept.name}" + (f". The new page is made from {source}: what you took out of the old one can "
              "be in it again. Clean those first, then type this again" if source else ""), file=sys.stderr or io.StringIO())
    except OSError:
        pass  # nobody reads the notes; the kept file is there all the same


def write_page(path, text):
    """Write a report page with its mark. A page a person changed is first moved to <name>.earlier<ext> beside it,
    and that is said on standard error (standard output is a path or a JSON document)."""
    path = Path(path)
    edited, old = edited_page(path)
    if edited and _PAGE_MADE.sub(b"", old) != _PAGE_MADE.sub(b"", text.encode("utf-8")):  # the same words: nothing is lost
        keep_page(path, "was changed after ajx wrote it" if _PAGE_MARK.search(old.decode("utf-8", "replace")) else "was changed, or an older ajx wrote it")
    tmp = path.with_name(f"{path.name}.{secrets.token_hex(4)}.tmp")
    try:  # whole or not at all: a page cut by a full disk or a kill would look like one a person changed
        tmp.write_text(mark_page(text), encoding="utf-8")
        if path.is_file():  # a page others may read stays one
            tmp.chmod(stat.S_IMODE(path.stat().st_mode))
        others_first(path)
        tmp.replace(path)
        wrote(path)
    finally:
        tmp.unlink(missing_ok=True)


def kept_pages(folder):
    """The names of the pages in `folder` that write_page kept for the person."""
    try:
        return sorted(n for n in os.listdir(folder) if re.fullmatch(r".+\.earlier(-\d+)?\.(md|html|txt)", n))
    except OSError:
        return []


def read_jsonl(path):
    path = Path(path)
    if not path.exists():
        return []
    rows = []
    for line in decode(path.read_bytes()).split("\n"):   # not splitlines(): an agent's text can hold U+2028
        line = line.removesuffix("\r")
        if line.strip():
            try:
                rows.append(loads(line))
            except json.JSONDecodeError:
                rows.append({"_unparsed": line})
    return rows


_PLACEHOLDER = re.compile(r"\{([a-z_]+)\}")


def fill(template, values):
    """Replace {name} placeholders that are in `values`; leave every other brace untouched
    (unlike str.format, a literal '{' in a user's argv template is not an error)."""
    return _PLACEHOLDER.sub(lambda m: str(values[m.group(1)]) if m.group(1) in values else m.group(0), template)


def fill_all(items, values):
    return [fill(str(item), values) for item in items]


def env_name_matches(name, patterns):
    """Match an exact environment name or a trailing-star prefix, case-sensitively."""
    return any(name.startswith(pattern[:-1]) if pattern.endswith("*") else name == pattern
               for pattern in patterns)


# Variables that make git work on another repository than the one of its folder. Git sets them for a hook,
# so an ajx started by a hook has them.
GIT_ELSEWHERE = ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
                 "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX", "GIT_QUARANTINE_PATH")


def child_env(extra=None, drop=()):
    """Inherit the caller's environment (credentials are the auth profile's concern), minus GIT_ELSEWHERE and
    variables an adapter or auth profile declares. Entries in `drop` ending in '*' are prefixes."""
    drop = (*drop, *GIT_ELSEWHERE)
    env = {k: v for k, v in os.environ.items() if not env_name_matches(k, drop)}
    env.update(extra or {})
    return env


def _killpg(pid, sig):
    try:
        os.killpg(pid, sig)
    except (ProcessLookupError, PermissionError):
        pass


# worker_cleanup in state.json. "confirmed" is only what the system itself says. UNPROVEN: its own
# group has ended, ajx names what else it saw, and the attempt goes on. The Go CLI has the same (internal/util/family.go).
UNPROVEN = "stopped_unproven"
ENDED = "the worker and every process it started have ended"


def without_password(address):
    """An address of docker, or docker's words with one, without the password in it: docker does not use one, and refuses it for ssh. Its user stays."""
    return re.sub(r"((?:^|://)[^/?#:\s]*):[^/?#\s]*@", r"\1@", address)   # docker takes one without tcp:// too


def docker_place(env):
    """Which docker the variables of a container record name ({}: not known), also as the command that a person types in any shell."""
    env = {key: str(value) for key, value in (env if isinstance(env, dict) else {}).items() if key in ("DOCKER_HOST", "DOCKER_CONTEXT") and value}
    if host := without_password(env.get("DOCKER_HOST", "")):   # docker takes it before the other; an older ajx recorded the password too
        env["DOCKER_HOST"] = host
        return env, f"docker --host {shlex.quote(host)}"
    if name := env.get("DOCKER_CONTEXT"):   # "default" means DOCKER_HOST, where the shell has one
        return env, f"{'env -u DOCKER_HOST ' if name == 'default' else ''}docker --context {shlex.quote(name)}"
    return env, "docker"


def worker_settled(state):
    """The worker's processes are dealt with: confirmed ended, or ended as far as ajx could see."""
    cleanup = state.get("worker_cleanup") or {}
    return cleanup.get("confirmed") is True or cleanup.get("status") == UNPROVEN


def worker_may_run(state):
    return (state.get("worker_cleanup") or {}).get("confirmed") is False and not worker_settled(state)


_stop = threading.Event()
_stop_taken = threading.local()


def request_stop():
    """Pass a stop on to the attempts that run in pool threads: a signal reaches the main thread only."""
    _stop.set()


def clear_stop():
    _stop.clear()


def stop_requested():
    return _stop.is_set()


_noting = []  # what each noted_stops() of the main thread that is open now has noted


def stop_pressed():
    """A stop came, also one that noted_stops() holds back: a wait that nothing depends on can end."""
    return _stop.is_set() or any(_noting)


def check_stop():
    """Raise KeyboardInterrupt once in a pool thread after request_stop(), as a signal does in the
    main thread, so a parallel attempt takes the same interruption path as a single one. Once only:
    the cleanup that follows must run."""
    if (_stop.is_set() and not getattr(_stop_taken, "done", False) and not getattr(_stop_taken, "waits", False)
            and threading.current_thread() is not threading.main_thread()):
        _stop_taken.done = True
        raise KeyboardInterrupt("stop requested")


@contextmanager
def stop_waits():
    """In a pool thread check_stop() raises only after this block: a cleanup that began runs to its end."""
    before, _stop_taken.waits = getattr(_stop_taken, "waits", False), True
    try:
        yield
    finally:
        _stop_taken.waits = before


def run_streaming(argv, cwd, out_path, err_path, timeout, env=None, stdin_data=None, grace=3.0,
                  reap_after_exit=True, record=None, container=None, stray=None, pieces=False):
    """Run a process in its own process group, stamping each stdout line with its arrival time.

    Writes {"at": ts, "line": raw} records to out_path. Kills the whole group on timeout, and
    (when reap_after_exit) again after a normal exit so leftovers do not outlive the stage. The
    execute stage passes reap_after_exit=False so a server the agent started is still up for
    verification; the runner reaps it afterwards. stdin is fed from a thread so a large prompt
    cannot deadlock against a chatty child.

    What the worker wrote before it ended is recorded, however it ended: after a stop too, the stage
    waits for the reader. It waits `grace` seconds at most. A child the worker left can hold the
    worker's output or input open long after the worker ended, so both pipes are plain descriptors
    that only their own thread touches: the reader stops recording when the stage ends and then only
    drains (a left server that still writes must not lose its output before teardown), and it closes
    its end when the last holder is gone. Returns dict(exit_code, timed_out, pid, started_at, stopped_at).

    A stop is noted, and raised only where the worker can be ended and its output kept: not inside the
    launch, which would lose the worker, and a further one does not cut the wait for the reader short.

    With `record` (every agent) the process runs under an owner that keeps all its descendants
    together, also those in a session of their own (worker_owner.py); `record` is the owner's launch
    record. At the time limit and on a stop the owner ends all of them. `pid` is then the owner. `container`: where the
    agent itself runs, when the process is only its docker client. `stray`: see end_session. `pieces`: see stream_note.
    """
    result = None
    try:
        with noted_stops() as raise_noted:
            check = raise_noted if threading.current_thread() is threading.main_thread() else check_stop
            if record:
                result = _run_owned(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, record, container, check, stray, pieces)
            else:
                result = _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check, pieces)
    except BaseException as stopped:
        if result and record:  # a stop just as the worker ended: what it left ends here too
            _stop_owned(record, stopped)
        elif result:
            _killpg(result["pid"], signal.SIGTERM)
            _killpg(result["pid"], signal.SIGKILL)
        raise
    return result


def _tell_cut(worker, stray):
    for one in cut_docker.of_record(worker.path) if stray else ():
        stray(one)


def _stop_owned(record, stopped):
    try:
        worker_owner.stop_recorded(record)
    except worker_owner.WorkerStopError as exc:  # the stop itself must not be lost; the runner tries again
        stopped.add_note(str(exc))


def _run_owned(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, record, container, check, stray, pieces):
    cap = _capture(out_path, err_path, stdin_data, owned=True, pieces=pieces)
    try:
        return _run_captured(cap, argv, cwd, timeout, env, grace, record, container, check, stray)
    except BaseException as stopped:  # what the recording lacks is told also then
        if len(cap.outputs) == 2:
            stopped.output_lost = _output_lost(cap).get("output_lost")
        raise


def _run_captured(cap, argv, cwd, timeout, env, grace, record, container, check, stray):
    started = now()
    with cap:
        try:
            try:
                worker = worker_owner.OwnedWorker(record, argv, cwd, env, cap.stdin, cap.stdout, cap.stderr, container, own_docker=bool(stray))
            except BaseException:
                check()  # a stop counts more than a launch that failed
                raise
            end = time.monotonic() + timeout if timeout else math.inf
            cap.launched()
            timed_out = False
            try:
                while not (done := worker.result()):
                    check()
                    if time.monotonic() >= end:
                        timed_out = True
                        break
                    time.sleep(0.02)
            except BaseException as stopped:
                worker.hand.close()
                _tell_cut(worker, stray)
                _stop_owned(record, stopped)
                raise
            if timed_out:
                _tell_cut(worker, stray)
                worker.stop(worker_owner.LIMIT_ASK_SECONDS)
        finally:
            cap.recorded(grace)
    if not timed_out:
        worker.read_on(cap.left_open())  # a server for the checks, which can be another ajx's
    return {"exit_code": -signal.SIGKILL if timed_out else done["exit_code"], "timed_out": timed_out,
            "pid": worker.pid, "worker_pid": worker.worker_pid, "process_record": str(record),
            "started_at": started if timed_out else done["started_at"],
            "stopped_at": now() if timed_out else done["stopped_at"], **_output_lost(cap)}


def _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check, pieces):
    started = now()
    with _capture(out_path, err_path, stdin_data, pieces=pieces) as cap:
        try:
            proc = subprocess.Popen(argv, cwd=str(cwd), env=env, stdout=cap.stdout, stderr=cap.stderr, stdin=cap.stdin,
                                    start_new_session=True)
        except BaseException:
            check()  # a stop counts more than a launch that failed
            raise
        timed_out, gone = threading.Event(), threading.Event()

        def killer():
            if gone.is_set():  # it ended in time; only its output is still waited for
                return
            timed_out.set()
            _killpg(proc.pid, signal.SIGTERM)
            if not gone.wait(5):  # once it is collected, its number can belong to anybody
                _killpg(proc.pid, signal.SIGKILL)

        timer = threading.Timer(timeout, killer) if timeout else None
        try:
            if timer:
                timer.start()
            cap.launched()
            while True:
                try:
                    code = proc.wait(0.05)
                    gone.set()
                    break
                except subprocess.TimeoutExpired:
                    check()
            if timed_out.is_set():
                _killpg(proc.pid, signal.SIGKILL)  # what is left of its group, at once
            # The pipe stays open while grandchildren hold it; give them a moment, then reap
            # (or leave them for the runner when the stage wants survivors kept alive).
            cap.recorded(grace, check)
            if reap_after_exit:
                _killpg(proc.pid, signal.SIGTERM)
                if not cap.recorded(grace, check):
                    _killpg(proc.pid, signal.SIGKILL)
                    cap.recorded(grace, check)
                rest = Leftover(proc.pid)  # a child that ignores TERM and holds no output ends here too
                rest._gone(1)
                rest.kill()
        except BaseException:
            _killpg(proc.pid, signal.SIGTERM)
            _killpg(proc.pid, signal.SIGKILL)
            try:
                proc.wait(5)  # the caller goes on to drop the lock: the worker must be gone first
            except subprocess.TimeoutExpired:
                pass
            cap.recorded(grace)
            raise
        finally:
            gone.set()
            if timer:
                timer.cancel()
    return {"exit_code": code, "timed_out": timed_out.is_set(), "pid": proc.pid,
            "started_at": started, "stopped_at": now(), **_output_lost(cap)}


WAITING_BYTES = 16 << 20  # how much of a worker's output may wait for a full disk


STREAMS = {}   # of each such file that this process printed: the digest of what it wrote, also when the note is gone with its folder


def stream_note(path):
    """Beside a *.raw.jsonl. Its first lines tell of that file, of the *.stderr.txt and of the words below them how much ajx wrote so far, and
    the digest of that (taken_out). The words: what an agent sends in small pieces, joined, as no search finds it in the raw file."""
    return Path(path).with_name(f"runner.printed.{Path(path).name.partition('.')[0]}.json")


_NOTE_LINE, _WORDS_AT, _NOTE_LOCK = b'{"bytes": %20d, "sha256": "%s"}\n', 330, threading.Lock()   # the words come after three lines; the errors have one of these


class _StreamNote:
    """Writes one of these lines: a person can change the file while the worker works, and a kill leaves no end. Only of the worker's own words."""

    def __init__(self, path, line=0, first=None):
        self.path, self.line, self.size, self.sum, self.file = str(path), line, 0, hashlib.sha256(), first and first.file
        self.last = first.last if first else [0, 0, 0]   # its size and time as ajx left it, and how often it was another one. Not seen: as long as before, in the same tick of the clock
        if not line:
            with suppress(OSError):
                self.file = stream_note(path).open("w+b", buffering=0) if path.name in ("execute.raw.jsonl", "narrate.raw.jsonl") else None
                wrote(stream_note(path), grows=True)
        self.add(b"")

    def add(self, data):
        if self.file:
            self.size += len(data)
            self.sum.update(data)
            line = _NOTE_LINE % (self.size, self.sum.hexdigest().encode())
            STREAMS[self.path, self.line] = self.sum.hexdigest()
            with suppress(OSError, ValueError):   # it can be behind on a full disk, never before
                self.write_at(line, self.line * len(line))

    def write_at(self, data, at):
        with _NOTE_LOCK:
            was, done = os.fstat(self.file.fileno()), 0
            try:
                done = os.pwrite(self.file.fileno(), data, at)
            finally:
                now = os.fstat(self.file.fileno())
                changed = [was.st_size, was.st_mtime_ns] != self.last[:2] or now.st_size != max(was.st_size, at + done)
                self.last[:] = now.st_size, now.st_mtime_ns, self.last[2] + changed
            return done


class _SaidWords:
    """Writes the words, each before its piece is in the raw file."""

    def __init__(self, note):   # shown: each text that is not over, also a tool's when another one speaks. None: a person changed the words before
        self.note, self.at, self.edits, self.waits, self.of, self.shown = note, _WORDS_AT, note.last[2], b"", "", {}   # waits: for a full disk. of: whose text grows at the end

    def over(self, of):   # only a text with its end counts in the report, and all of it stands before that. A tool is not over when another one speaks
        if text := self.shown.get(of):
            self.waits += (self.mark(of) + text if self.of != of or self.far else b"") + b"\n[ajx: end]\n"
            del self.shown[of]
        self.of = ""

    def mark(self, of):
        return f"\n[ajx: {of}]\n".encode("utf-8", "surrogatepass")

    def look(self):
        self.note.add(b"")   # an older copy of the file has an older digest
        before, self.edits = self.edits, self.note.last[2]
        if before != self.edits and words_cut(self.note.file.name):   # not only touched. A text that is not over can end what a person took out: it gets no end, and no more of it is kept
            self.at = max(self.note.last[0], _WORDS_AT)
            self.waits, self.shown = b"".join(map(self.mark, self.shown)), dict.fromkeys(self.shown)

    def add(self, records):
        for record in records.splitlines():
            self.look()
            with suppress(OSError, ValueError, KeyError, TypeError, RecursionError):
                of, parts = pieces(ev := json.loads((row := json.loads(record))["line"]))
                if of and of != self.of:
                    self.over("said")
                    self.shown.pop("said", None)   # each text of its own
                for text in (part[key] for part, key in parts if part.get(key) and isinstance(part[key], str) and self.shown.get(of, b"") is not None):
                    was = self.shown.setdefault(of, bytearray())
                    if not self.of:
                        self.of, self.far = of, len(was) > 6000   # only the end of it stands here again: enough to find a word after a kill
                        self.waits += self.mark(row["at"] if of == "said" else of) + was[-6000:]
                    self.waits += (text := text.encode("utf-8", "surrogatepass"))
                    was += text
                if of.startswith("shown") and ev["data"]["update"].get("status") in ("completed", "failed"):
                    self.over(of)
            self.flush()   # each: the next one can need what stands there

    def flush(self):
        with suppress(OSError, ValueError):
            done = self.note.write_at(self.waits, self.at)
            self.at += done
            self.note.add(self.waits[:done])
            self.waits = self.waits[done:]


def note_lines(note):
    with suppress(OSError):
        return Path(note).read_bytes().split(b"\n", 3)
    return []


def line_changed(line, data):
    with suppress(ValueError, KeyError, TypeError):
        note = json.loads(line)
        return sha256_bytes(data[:note["bytes"]]) != note["sha256"]
    return True


def words_cut(note):
    lines = note_lines(note)
    return len(lines) < 4 or line_changed(lines[2], lines[3])


def pieces(ev):
    """Whose text ("said": the agent's) an event of Kiro CLI or Gemini CLI has, and where. Another name ends the text before it, "" does not."""
    def table(value):
        return value if isinstance(value, dict) else {}
    ev, update = table(ev), table(table(table(ev).get("data")).get("update"))
    kind = update.get("sessionUpdate")
    if kind == "agent_message_chunk":
        return "said", [(table(update.get("content")), "text")]
    if kind in ("tool_call", "tool_call_update"):
        parts = update.get("content") if kind == "tool_call_update" and isinstance(update.get("content"), list) else ()
        return " ".join(f"shown by {update.get('toolCallId')}".split()), [(table(table(one).get("content")), "text") for one in parts]
    if ev.get("type") == "message":
        return ("said", [(ev, "content")]) if ev.get("role") == "assistant" else ("", [])
    return "other" if ev.get("type") in ("tool_use", "tool_result") else "", []


class _Recording:
    """The file for what a worker prints. What a full disk does not take waits in memory and is tried again. What is
    lost in the end is counted: a recording with a hole must never pass for a whole one."""

    def __init__(self, path, room=None, note=None, pieces=False):
        """`room`: the folder whose room (worker_owner.keep_room) must not go to what waits here. `note`: of the output, for that of the errors."""
        self.note = _StreamNote(path, int(bool(note)), note)   # before the other is emptied
        lines = () if note else [_StreamNote(path, line, self.note) for line in (1, 2)]
        self.said = _SaidWords(lines[1]) if pieces and lines and self.note.file else None
        self.file, self.room = path.open("wb", buffering=0), room
        self.size = 0  # whole lines only once a write failed: half a record is cut off again
        self.waiting = bytearray()
        self.tried = None  # the last write that failed; None when none did since
        self.lines, self.error = 0, None  # lost, and why

    def write(self, data):
        if self.said:
            self.said.add(data)
        self.waiting += data
        if self.tried is None or time.monotonic() - self.tried > 0.2 or len(self.waiting) > WAITING_BYTES:
            self._flush()
        if len(self.waiting) > WAITING_BYTES:
            self._drop()

    def _flush(self):
        done = 0
        try:
            if self.tried is not None and self.room:
                worker_owner.keep_room(self.room, again=True)
            with memoryview(self.waiting) as data:
                while done < len(data):
                    done += os.pwrite(self.file.fileno(), data[done:], self.size + done)
        except OSError as exc:
            self.tried, self.error = time.monotonic(), exc
            done = self.waiting.rfind(b"\n", 0, done) + 1
            self.note.add(self.waiting[:done])
            del self.waiting[:done]
            self.size += done
            try:
                os.ftruncate(self.file.fileno(), self.size)
            except OSError:
                pass
            return
        self.size += done
        self.note.add(self.waiting)
        self.waiting.clear()
        self.tried = None

    def _drop(self):
        self.lines += max(self.waiting.count(b"\n"), 1)
        self.waiting = bytearray()

    def close(self):
        if self.waiting:
            self._flush()
        if self.waiting:
            self._drop()
        if not self.lines:
            self.error = None
        if self.said:
            self.said.look()
            self.said.over("said")
            self.said.flush()
        self.note.add(b"")   # a full disk can have refused this line
        try:
            _printed_all(self.file)
            self.file.close()
            if self.note.file and not self.note.line:   # both write into it, and this one ends last
                _printed_all(self.note.file)
                self.note.file.close()
        except OSError as exc:
            self.error = self.error or exc


def _output_lost(cap):
    """What a stage's record says when a recording is not whole, else nothing."""
    files = [output.file for output in cap.outputs]
    error = next((file.error for file in files if file.error), None)
    if not error:
        return {}
    return {"output_lost": {"stdout_lines": files[0].lines, "stderr_lines": sum(file.lines for file in files[1:]),
                            "error": (error.strerror or str(error)).lower()}}


class _Output:
    """One output of a worker, recorded while its stage runs. Every chunk is read and recorded in one step
    under `recording`, so when finish() finds the pipe empty, all that was written is recorded. The Go CLI
    has the same (internal/util/capture.go)."""

    def __init__(self, path, lines, room=None, **note):
        """`lines`: one {"at", "line"} record per line; else the bytes as they are."""
        self.lines, self.rest, self.over = lines, "", False  # rest: the start of a line that has no end yet
        self.left = math.inf  # after worker_ended(): how much more is recorded
        self.recording = threading.Lock()
        # Any newline form, as a text-mode pipe has it; what is no UTF-8 is replaced in _next, as decode() does.
        self.decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("surrogateescape"), translate=True)
        self.file = _Recording(path, room, **note)
        try:
            self.fd, self.worker_end = os.pipe()
        except OSError:
            self.file.close()
            raise
        os.set_blocking(self.fd, False)
        self.reader = threading.Thread(target=self._read, daemon=True)
        self.reader.start()  # from the launch on; it ends when every writer is gone, also when the launch fails

    def _read(self):
        """Until no writer is left: a server the worker left must not end with a broken pipe before teardown."""
        ready = select.poll()  # not select(): that one fails on a descriptor number above 1023
        ready.register(self.fd, select.POLLIN)
        more = True
        try:
            while more:
                ready.poll()
                with self.recording:
                    more = self._next() != 0
        finally:
            with self.recording:
                os.close(self.fd)
                self.fd = -1

    def _next(self):
        """Read what is there: its size, None for nothing now, 0 when no writer is left. The caller holds `recording`."""
        try:
            chunk = os.read(self.fd, 65536)
        except BlockingIOError:
            return None
        except OSError:
            chunk = b""
        if not self.over:
            if self.lines:
                *lines, self.rest = (self.rest + whole(self.decoder.decode(chunk, final=not chunk))).split("\n")
                self._write(lines + ([self.rest] if self.rest and not chunk else []))
                self.rest = self.rest if chunk else ""
            else:
                self.file.write(chunk)
            self.left -= len(chunk)
            if self.left <= 0:
                self._end()
        return len(chunk)

    def _write(self, lines):
        if lines:
            self.file.write("".join(json.dumps({"at": now(), "line": line}) + "\n" for line in lines).encode())

    def finish(self):
        """End the recording: first what is already in the pipe, also a line without an end. No wait for a
        writer that is left."""
        with self.recording:
            got = 0
            while self.fd >= 0 and got < PIPE_BYTES and (size := self._next()):  # one that never stops must not hold this
                got += size
            self._end()
            self.file.close()

    def _end(self):
        if self.rest:
            self._write([self.rest])
            self.rest = ""
        self.over = True

    def worker_ended(self):
        with self.recording:
            self.left = LEFT_BYTES

    def close_worker_end(self):
        if self.worker_end >= 0:
            os.close(self.worker_end)
            self.worker_end = -1


class _capture:
    """The worker's three streams: `stdin`, `stdout`, `stderr` for the launch, then launched(). At the end
    of the block nothing more is recorded or fed; the threads close their pipe ends themselves.
    `owned`: the error output comes through a pipe too, for what a server says after the stage."""

    def __init__(self, out_path, err_path, stdin_data, owned=False, pieces=False):
        self.out_path, self.err_path, self.stdin_data, self.owned = Path(out_path), Path(err_path), stdin_data, owned
        self.over, self.pieces = threading.Event(), pieces   # over: the stage ended: feed nothing more
        self.outputs, self.err_file, self.stdin, self.feed_fd = [], None, subprocess.DEVNULL, None

    def __enter__(self):
        try:
            room = self.out_path.parent if self.owned else None
            others_first(self.out_path)
            self.outputs.append(_Output(self.out_path, lines=True, room=room, pieces=self.pieces))
            if self.owned:
                self.outputs.append(_Output(self.err_path, lines=False, room=room, note=self.outputs[0].file.note))
            else:
                self.err_file = self.err_path.open("wb")
            if self.stdin_data is not None:
                self.stdin, self.feed_fd = os.pipe()
        except BaseException:
            self.__exit__()
            raise
        self.stdout, self.stderr = self.outputs[0].worker_end, self.err_file or self.outputs[1].worker_end
        wrote(self.out_path, grows=True)
        wrote(self.err_path, grows=True)
        outputs_at(self.out_path.parent)
        return self

    def launched(self):
        """The worker has its ends of the pipes: close ours, and feed."""
        self._close_worker_ends()
        if self.feed_fd is not None:
            feeder, self.feed_fd = threading.Thread(target=self._feed, args=(self.feed_fd,), daemon=True), None
            feeder.start()

    def recorded(self, grace, check=lambda: None):
        """Wait until the worker's output is closed, `grace` seconds at most."""
        self._close_worker_ends()
        for output in self.outputs:
            output.worker_ended()
        begun = time.monotonic()
        for output, wait in zip(self.outputs, (grace, min(LATE_ERRORS, grace))):  # both from the same moment on
            while not output.over and time.monotonic() < begun + wait:
                if _drained([output.reader], min(begun + wait, time.monotonic() + 0.1), check):
                    break
        return not self.outputs[0].reader.is_alive()

    def left_open(self):
        """After the end: the outputs that something the worker left still holds."""
        return [output for output in self.outputs if output.reader.is_alive()]

    def _close_worker_ends(self):
        for output in self.outputs:
            output.close_worker_end()
        if self.stdin >= 0:  # not subprocess.DEVNULL
            os.close(self.stdin)
            self.stdin = -1

    def __exit__(self, *_):
        self._close_worker_ends()
        self.over.set()
        for output in reversed(self.outputs):
            output.finish()
        if self.feed_fd is not None:  # the launch failed
            os.close(self.feed_fd)
        if self.err_file:
            _printed_all(self.err_file)
            self.err_file.close()
        outputs_at(self.out_path.parent)

    def _feed(self, fd):
        data = memoryview(self.stdin_data.encode("utf-8", "replace"))
        try:
            os.set_blocking(fd, False)
            ready = select.poll()
            ready.register(fd, select.POLLOUT)
            while data and not self.over.is_set():
                if ready.poll(200):
                    try:
                        data = data[os.write(fd, data[:65536]):]
                    except BlockingIOError:
                        pass
        except (OSError, ValueError):  # the worker closed its input, or ended
            pass
        finally:
            os.close(fd)


# What is recorded of an output after the worker's own end, while its children get a moment to finish: a server
# that floods must not fill the disk in that time.
LEFT_BYTES = 64 << 20
# How long the error output is waited for when it alone is still held: a filter behind the worker's stderr can
# lag. A server that only holds its stderr costs the stage no more than this.
LATE_ERRORS = 0.3
HELD_SECONDS = 5  # how long an ended command's output is waited for when a child holds it open
PIPE_BYTES = 1 << 18  # more than an ended command can have left in its pipe


class _Tail:
    """The end of an output: enough bytes for its last `chars` characters. `watch` and `auth`, an AuthScan, are
    given all of it."""

    def __init__(self, chars, watch=None, auth=None):
        self.auth = auth
        self.size, self.watch, self.data = 4 * chars + 4, watch, bytearray()
        self.count, self.busy, self.waited = 0, None, 0.0

    def take(self, chunk):
        self.count += len(chunk)
        self.data += chunk
        if len(self.data) > 2 * self.size:
            del self.data[:-self.size]
        if self.auth:
            self.auth.feed(chunk)
        if self.watch:
            self.busy = time.monotonic()
            self.watch(chunk)
            self.waited, self.busy = self.blocked(), None

    def blocked(self):
        """How long `watch` kept the command waiting: that is not the command's time."""
        began = self.busy
        return self.waited + (time.monotonic() - began if began else 0)

    def clock(self, seconds, most=math.inf):
        """A function that gives the seconds left of `seconds`, the time in `watch` not counted. After
        `most` more bytes that time counts too: an ended command had no more than that in its pipe."""
        end, waited, count, extra = time.monotonic() + seconds, self.blocked(), self.count, 0.0

        def left():
            nonlocal extra
            if self.count - count <= most:
                extra = self.blocked() - waited
            return end + extra - time.monotonic()
        return left


class Leftover:
    """What an ended command left running in the session ajx made for it: its process group and those that
    `timeout` and others make.

    The shell is collected, so its pid, the number of both, is the command's only while they have a
    member. This looks five times a second, and an empty one is never signalled again. As long as it
    runs, its output is read (a server that logs must not end with a broken pipe); only a tail is kept."""

    def __init__(self, pid):
        self.pid, self.empty, self.over = pid, False, threading.Event()

    def alive(self):
        if not self.empty:
            try:
                os.killpg(self.pid, 0)
            except ProcessLookupError:
                self.empty = not _session_active(self.pid)
            except PermissionError:  # macOS says this of a group whose processes have all ended
                pass
        return not self.empty

    def watch(self):
        while not self.over.wait(0.2) and self.alive():
            pass
        self.over.set()

    def _gone(self, seconds):
        end = time.monotonic() + seconds
        while self.alive() and time.monotonic() < end:
            time.sleep(0.05)
        return not self.alive()

    def kill(self):
        cut = []
        left = end_session(self.pid, cut.append, True) if self.alive() else []
        self.over.set()
        return left + cut

    def stop(self):
        """TERM, and KILL for what is left after two seconds. Returns what it could not end."""
        try:
            if self.alive():
                _killpg(self.pid, signal.SIGTERM)
                _ask_session(self.pid)
                self._gone(2)
        except BaseException:
            self.kill()
            raise
        return self.kill()


# A trial command runs as the leader of a session of its own. `timeout`, a shell with job control and others put
# what they start into process groups of their own, so the command's group is not all of it. This finds the rest:
#
# - every process of the command's session. The session's number is the shell's pid, and no other process can get
#   it while the session has a member.
# - on Linux, every process that a found one started, also in a session of its own. The found ones are stopped
#   first, so none can end, let go of a child's number, or start one more.
#
# Never by name. On Linux a process is held by a descriptor before it is looked at, so the signal cannot reach
# another one that got its number later. Elsewhere it is looked at just before the signal. The Go CLI has the
# same (internal/util/session.go).


def _session_of(pid):
    try:
        return os.getsid(pid)
    except OSError:
        return 0


def _session_table():
    """{pid: (parent, group, state)}, or {} where it is not to be had: ps on Linux could show another pid namespace."""
    table = worker_owner._proc_table()
    if table is None and not sys.platform.startswith("linux"):
        try:
            table = worker_owner._ps_table()
        except (OSError, subprocess.SubprocessError):
            pass
    return table or {}


def _session_active(session):
    return any(row[2][:1] not in "ZX" and pid > 1 and _session_of(pid) == session for pid, row in _session_table().items())


def _now_of(pid):
    """(state, parent) on Linux; ("", 0) when it is not there."""
    try:
        with open(f"/proc/{pid}/stat", "rb") as fh:
            fields = fh.read().rpartition(b")")[2].split()
        return fields[0].decode(), int(fields[1])
    except (OSError, IndexError, ValueError):
        return "", 0


def _process_ended(pid):
    """Gone, or ended and not collected."""
    if not sys.platform.startswith("linux"):
        return not _session_of(pid)
    state = _now_of(pid)[0]
    return state in ("Z", "X") or not state and not _there(pid)


def _there(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except OSError:
        pass
    return True


class _Member:
    """A process of a command, held until release()."""

    def __init__(self, pid, session):
        self.pid, self.session, self.fd = pid, session, -1
        if hasattr(os, "pidfd_open"):  # Linux 5.3
            try:
                self.fd = os.pidfd_open(pid)
            except OSError:
                pass

    def send(self, signum):
        if self.fd >= 0:
            signal.pidfd_send_signal(self.fd, signum)
        elif _session_of(self.pid) != self.session:
            raise ProcessLookupError
        else:
            os.kill(self.pid, signum)

    def there(self):
        try:
            self.send(0)
        except OSError:
            return False
        return True

    def release(self):
        if self.fd >= 0:
            os.close(self.fd)
            self.fd = -1


def _session_members(session, freeze):
    """Hold what is there of the command that led `session`: ({pid: _Member}, [pid it may not signal]). With
    `freeze` each is stopped as it is found, and children in other sessions are found too."""
    found, refused, seen = {}, [], {os.getpid()}
    if session <= 1 or session == _session_of(0):
        return found, refused
    for _ in range(100):
        more = False
        for pid, row in _session_table().items():
            if pid <= 1 or row[2][:1] in "ZX" or pid in seen:
                continue
            within, parent = _session_of(pid) == session, found.get(row[0])
            if not within and (parent is None or not freeze):
                continue
            member = _Member(pid, session)
            if _session_of(pid) != session:  # it is held, so this is about it and nobody else
                if not within and member.fd < 0:  # only its parent says whose it is: named, not signalled
                    seen.add(pid)
                    refused.append(pid)
                    continue
                if within or _now_of(pid)[1] != row[0] or not parent.there():
                    member.release()
                    continue
            try:
                member.send(signal.SIGSTOP if freeze else 0)
            except OSError as exc:
                member.release()
                if exc.errno == errno.EPERM:  # another user's: sudo
                    seen.add(pid)
                    refused.append(pid)
                continue
            seen.add(pid)
            found[pid] = member
            more = True
        if not more or not freeze:
            break
    return found, refused


def _ask_session(session):
    """TERM once to what is left of a command outside its group."""
    for pid, member in _session_members(session, False)[0].items():
        try:
            if os.getpgid(pid) != session:
                member.send(signal.SIGTERM)
        except OSError:
            pass
        member.release()


def end_session(session, stray=None, ended=False):
    """End at once every process of the command that led `session`: a child of ajx whose pid that is. Returns
    those it could not end, as {"pid", "id", "name"}. A stop that comes meanwhile is raised afterwards: it must
    not leave them frozen. `stray` is told of a container that may outlive a docker client in there; `ended`: see cut_docker.named."""
    with noted_stops():
        return _end_session(session, stray, ended)


def _end_session(session, stray, ended):
    members, refused = _session_members(session, True)
    cut = cut_docker.named([*members, *refused], ended) if stray else []
    for member in members.values():
        try:
            member.send(signal.SIGKILL)
        except OSError:
            pass
    _killpg(session, signal.SIGKILL)
    end = time.monotonic() + 2
    while members:
        for pid, member in list(members.items()):
            late = time.monotonic() > end
            if late or _process_ended(pid) or not member.there():
                member.release()
                del members[pid]
                if late:
                    refused.append(pid)
        if members:
            time.sleep(0.005)
    left = [{"pid": pid, "id": str((worker_owner._relative(pid) or ("",))[0]), "name": worker_owner._name(pid)}
            for pid in refused]
    for one in cut:
        stray(one)
    return [one for one in left if stray_runs(one)]


def stray_runs(stray):
    """Whether a process that end_session() gave is still there."""
    if not _there(stray["pid"]) or _process_ended(stray["pid"]):
        return False
    return not stray["id"] or str((worker_owner._relative(stray["pid"]) or ("",))[0]) == stray["id"]


# The person's own sign-in: its file and its folder, noted by identity (device, inode) before an agent runs.
# An agent can move or link them anywhere; no clean-up of ajx may remove them there. Each is kept open (its content
# is not read): the number of a file that is gone could else be given to ajx's own copy.
_ORIGINAL_FILES, _ORIGINAL_FOLDERS = {}, {}


def note_original(file):
    """Note a sign-in file, and its folder as named and where its links lead."""
    real = os.path.realpath(file)
    for path, noted in ((real, _ORIGINAL_FILES), (os.path.dirname(real), _ORIGINAL_FOLDERS),
                        (os.path.dirname(os.path.abspath(file)), _ORIGINAL_FOLDERS)):
        try:
            fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
        except OSError:
            continue
        info = os.fstat(fd)
        if stat.S_ISDIR(info.st_mode) != (noted is _ORIGINAL_FOLDERS) or (info.st_dev, info.st_ino) in noted:
            os.close(fd)
        else:
            noted[info.st_dev, info.st_ino] = fd


def note_originals(spec):
    """Note every sign-in that a trial can copy."""
    from . import held_sign_in
    held_sign_in.watch(spec)
    for file in sign_in_files(spec):
        note_original(file)


def sign_in_files(spec):
    """Where the sign-ins that a trial can copy would lie."""
    def env(holder):
        return (holder.get("env") or {}).get("CODEX_HOME")
    homes = [str(Path.home() / ".codex"), own_codex_home()]
    named = [(None, env(spec))] + [(None, env(cell)) for cell in spec.get("cells") or []]
    for conf in (spec.get("auth") or {}).values():
        if isinstance(conf, dict):
            named += [(conf.get("codex_home"), None), (None, env(conf))]
    for values in named:
        try:
            homes.append(codex_home(*values))
        except ValueError:
            continue
    return [str(Path(home) / "auth.json") for home in filter(None, homes)]


_ENV_REF = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}")


def codex_home(named, *envs):
    """The folder of the Codex account that a trial names: `named` (codex_home of the auth profile), else the first of
    envs (CODEX_HOME of the profile's env, of the cell's and of [env]) that is there. "" when the trial names none: the
    account is then the person's own (own_codex_home). A variable without a value stays as text: a folder that is not there,
    never another account's."""
    def resolve(value):
        home = _ENV_REF.sub(lambda m: value if (value := os.environ.get(m.group(1), "")).strip() else m.group(), str(value))
        return str(Path.home()) + home[1:] if home == "~" or home.startswith("~/") else home
    if named is not None and str(named) != "":
        home = resolve(named)
        if not home or home[0] == "~":
            raise ValueError(f"codex_home {json.dumps(str(named), ensure_ascii=False)} names no folder: write a path, or one that "
                             "starts with ~/")
        return os.path.abspath(home)
    for value in envs:
        if value is not None:
            home = resolve(value)
            return os.path.abspath(home) if home else str(Path.home() / ".codex")  # so codex reads an empty CODEX_HOME
    return ""


def own_codex_home():
    """The folder that the person's own codex uses."""
    home = os.environ.get("CODEX_HOME")
    return os.path.abspath(home) if home else str(Path.home() / ".codex")


def original_folder(info):
    """The folder is the one the person's own sign-in lies in."""
    return (info.st_dev, info.st_ino) in _ORIGINAL_FOLDERS


def originals_last_name(info):
    """Without this name the person's own sign-in would be gone. (A second name of it, which an agent can make,
    may go.)"""
    return (info.st_dev, info.st_ino) in _ORIGINAL_FILES and info.st_nlink < 2


def original_lives(info):
    """A file that note_original noted still has a name. One that a program wrote anew, and moved over the old one, does not."""
    fd = _ORIGINAL_FILES.get((info.st_dev, info.st_ino))
    return fd is None or os.fstat(fd).st_nlink > 0


def original_moved(info):
    """A file that note_original noted has all the names it had, so nothing removed it or was moved over it."""
    fd = _ORIGINAL_FILES.get((info.st_dev, info.st_ino))
    return fd is not None and 0 < os.fstat(fd).st_nlink >= info.st_nlink


def copy_sign_in(src, dst):
    """Make dst a new file with the contents, mode and time of src. What lies at dst, a link or a second name of
    another file, is not written through."""
    with open(src, "rb") as own:
        info = os.fstat(own.fileno())
        try:
            if originals_last_name(os.lstat(dst)):
                raise FileExistsError(errno.EEXIST, "the person's own sign-in lies there", str(dst))
            os.unlink(dst)
        except FileNotFoundError:
            pass
        with open(os.open(dst, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600), "wb") as copy:
            shutil.copyfileobj(own, copy)
            os.fchmod(copy.fileno(), stat.S_IMODE(info.st_mode))
    os.utime(dst, ns=(info.st_atime_ns, info.st_mtime_ns))
    known_values.sign_in(dst)


# A copy of the person's sign-in is made only where nothing takes it along: not in the output folder, which people
# upload, and not in a git repository, where `git add .` takes it. That holds while an agent runs, and after a hard kill.
def _sign_in_roots(spec):
    """The folders to try, in order."""
    roots = []
    for root in (str(spec["trial"].get("workspace_root") or ""), "/tmp", tempfile.gettempdir(), "/var/tmp"):
        real = os.path.realpath(root)
        if os.path.isabs(root) and os.path.isdir(real) and real not in roots:
            roots.append(real)
    return roots


def _taken_along(folder, output):
    """folder lies in the output folder or in a git repository."""
    at = str(folder)
    while True:
        try:
            if at == str(output) or os.path.samefile(at, output):
                return True
        except OSError:
            pass
        if os.path.lexists(os.path.join(at, ".git")):
            return True
        if at == os.path.dirname(at):
            return False
        at = os.path.dirname(at)


def sign_in_root(spec):
    """The folder in which ajx makes one that will hold a copy of a sign-in: trial.workspace_root, or a temporary
    folder when that is taken along."""
    roots = _sign_in_roots(spec)
    for root in roots:
        if not _taken_along(root, spec["trial"].get("output_dir") or "") and os.access(root, os.W_OK | os.X_OK):
            return Path(root)
    raise RuntimeError(f"no place for a copy of the sign-in: {', '.join(roots)} each lie in the output folder or in a git "
                       "repository, or cannot be written; set trial.workspace_root to a folder outside of both")


def nearest_folders(spec, path):
    """The folders to which a rename can move path, out of the trial's folder with its reports and of any git repository, the
    nearest first."""
    output = Path(os.path.realpath(spec["trial"].get("output_dir") or os.path.dirname(path)))
    top = [at for at in (output, *output.parents) if at.name == "ajx-reports"] or [output]   # all of it can be shared
    found = []
    with suppress(OSError):
        disk = os.stat(path).st_dev
        found = [str(at) for at in list(top[-1].parent.parents)[:-1] if os.stat(at).st_dev == disk
                 and not _taken_along(at, output) and os.access(at, os.W_OK | os.X_OK)]
    return found


_REPORTER_FOLDER = re.compile(r"ajx-reporter-[0-9a-f]{10}-[0-9A-Za-z_]+")
_SIGN_IN_NOTES = []


def _reporter_folder_prefix(scratch):
    scratch = os.path.join(os.path.realpath(os.path.dirname(scratch)), os.path.basename(scratch))
    return f"ajx-reporter-{sha256_bytes(os.fsencode(scratch))[:10]}-"


class ReporterFolder:
    """The private folder that holds the sign-in of one report call. Its maker holds a lock on it, so that another
    ajx can tell a call that runs from what a killed ajx left. `pointer` is a file in the call's own folder that says
    where this one is."""

    def __init__(self, path, pointer, fresh=False):
        """Raises OSError for what is not a real folder of this user and that name, and for one that an ajx at work holds."""
        self.path, self.pointer = Path(path), Path(pointer)
        if not _REPORTER_FOLDER.fullmatch(self.path.name):
            raise OSError(errno.EINVAL, "not a folder of a report call", str(path))
        info = os.lstat(path)
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid():
            raise PermissionError(errno.EPERM, "not this user's folder", str(path))
        _opened(path, info)
        self.fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            try:
                fcntl.flock(self.fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise
            except OSError:
                # shortcut: a disk without such locks (some network disks): a folder is left when it is a day old.
                if not fresh and time.time() - info.st_mtime < 86400:
                    raise
            if not os.path.samestat(os.fstat(self.fd), os.lstat(path)):
                raise FileNotFoundError(errno.ENOENT, "taken for a left one", str(path))
        except BaseException:
            os.close(self.fd)
            raise

    @classmethod
    def new(cls, spec, scratch):
        """For a call whose own folder is scratch. A later ajx finds what is left of it by the note in scratch, and
        by its name when the reports are gone."""
        for attempt in range(10):  # another ajx can take a new folder for a left one before the lock is on it
            path = tempfile.mkdtemp(prefix=_reporter_folder_prefix(scratch), dir=sign_in_root(spec))
            try:
                folder = cls(path, Path(scratch) / f"{os.path.basename(path)}.at", fresh=True)
                break
            except OSError:
                if attempt == 9:
                    raise
        try:
            with open(os.open(folder.pointer, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "wb") as note:
                note.write(os.fsencode(path))
        except BaseException:
            folder.remove()
            raise
        return folder

    @classmethod
    def left(cls, spec, scratch):
        """The private folders that killed ajx left of calls whose own folder is scratch. Each is locked now: end
        with remove_left."""
        found = []
        for path, pointer in sorted(cls._all_of(spec, scratch).items()):
            try:
                found.append(cls(path, pointer))
            except OSError:
                continue
        return found

    @classmethod
    def at_work(cls, spec, scratch, left):
        """An ajx that is at work holds a private folder of a call whose own folder is scratch. left: those that this
        process took."""
        for path in set(cls._all_of(spec, scratch)) - {str(folder.path) for folder in left}:
            with suppress(OSError):
                info = os.lstat(path)
                if stat.S_ISDIR(info.st_mode) and info.st_uid == os.geteuid():
                    return True
        return False

    @staticmethod
    def _all_of(spec, scratch):
        """All private folders of such calls, each with the note in scratch that names it."""
        scratch, pointers = Path(scratch), {}
        for note in scratch.glob("*.at") if scratch.is_dir() and not scratch.is_symlink() else ():
            if _REPORTER_FOLDER.fullmatch(note.stem) and note.is_file() and not note.is_symlink():
                try:
                    with open(note, "rb") as text:
                        path = os.fsdecode(text.read(8192))
                except OSError:
                    continue
                if os.path.isabs(path) and os.path.basename(path) == note.stem:
                    if os.path.lexists(path):
                        pointers[path] = note
                    else:
                        note.unlink(missing_ok=True)  # gone already
        prefix = _reporter_folder_prefix(scratch)
        for root in _sign_in_roots(spec):
            try:
                names = [name for name in os.listdir(root) if name.startswith(prefix)]
            except OSError:
                continue
            for name in names:
                pointers.setdefault(os.path.join(root, name), scratch / f"{name}.at")
        return pointers

    def close(self):
        """Leave the folder as it is."""
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None

    def remove(self):
        """End the folder of a call that is over. The sign-in of the person is in its place then: else the folder is held
        (held_sign_in)."""
        try:
            for at, _, _ in os.walk(self.path):
                with suppress(OSError):
                    _opened(at, os.lstat(at))
                    for name in os.listdir(at):
                        if os.path.isdir(os.path.join(at, name)) and not os.path.islink(os.path.join(at, name)):
                            _opened(os.path.join(at, name), os.lstat(os.path.join(at, name)))
            shutil.rmtree(self.path, ignore_errors=True)
            with suppress(OSError):
                self.pointer.unlink()
        finally:
            self.close()

    def remove_left(self):
        """End a folder that a killed ajx left, after its copies are gone. ajx cannot tell any more whether the
        person's own file was moved there: it takes away empty folders only."""
        try:
            for at, _, _ in os.walk(self.path, topdown=False):
                with suppress(OSError):
                    os.rmdir(at)
            if not os.path.lexists(self.path):
                with suppress(OSError):
                    self.pointer.unlink()
        finally:
            self.close()


def _opened(folder, info):
    """Give the owner back the rights to a folder that an agent closed."""
    if info.st_mode & 0o700 != 0o700:
        with suppress(OSError):
            os.chmod(folder, 0o700)


def tell_sign_in(note):
    """Keep what the person must hear about their sign-in until the command ends."""
    if note not in _SIGN_IN_NOTES:
        _SIGN_IN_NOTES.append(note)


def sign_in_notes():
    return _SIGN_IN_NOTES + renewal_notes()


# Codex renews a ChatGPT sign-in while it runs, about 8 days after the last renewal, and a renewal uses up the
# sign-in it started from. In a clean run it renews the copy that ajx makes and removes: the person's own file is
# then used up. ajx never changes that file, so it can only say so: doctor before the run (renewal_due), and every
# command after it (note_renewal). Only the date of the last renewal is read, and it is not printed or kept.
_RENEWAL_NEAR = 7 * 86400   # a day less than Codex's 8, so that a run that takes hours is told too
_RENEWAL_DATE = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)", re.ASCII)
_RENEWALS = {}   # the person's file: (what to tell, the copy's date or None)
_RENEWALS_LOCK = threading.Lock()


def _no_number(name):
    raise ValueError(f"{name} is no JSON")


def _last_renewal(path, flags=0):
    """(date of the last renewal or None, when the file was written) of a sign-in file."""
    fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | flags)
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode):
            return None, info.st_mtime
        try:
            with open(fd, "rb", closefd=False) as file:
                document = json.loads(file.read(1 << 20).decode("utf-8", "replace"), parse_int=str, parse_constant=_no_number)
            text = document.get("last_refresh")
            if isinstance(text, str) and _RENEWAL_DATE.fullmatch(text):
                return datetime.fromisoformat(text).timestamp(), info.st_mtime
        except (OSError, ValueError, AttributeError, OverflowError, RecursionError):
            pass
        return None, info.st_mtime
    finally:
        os.close(fd)


def sign_in_cure(file):
    """The command that signs in again where the file lies."""
    home = os.path.dirname(file)
    if home == str(Path.home() / ".codex") == own_codex_home():
        return "`codex login`"
    return "`CODEX_HOME='" + home.replace("'", "'\"'\"'") + "' codex login`"


def renewal_due(file):
    """Why a run may renew the sign-in in `file`; "" when that is not expected, or when there is no such file."""
    file = str(file)
    try:
        date = _last_renewal(file)[0]
    except FileNotFoundError:
        return ""
    except OSError:
        date = None
    then = "A run gives Codex a copy and removes it afterwards, so a renewal there leaves your own Codex signed out. "
    if date is None:
        return (f"{file} has no date of its last renewal that ajx can read, so ajx does not know whether Codex will renew it "
                f"during the run. {then}If that happens, run {sign_in_cure(file)}")
    if time.time() - date >= _RENEWAL_NEAR:
        return (f"The sign-in in {file} was last renewed more than 7 days ago, and Codex renews it after about 8 days, "
                f"so it will likely do that during the run. {then}Run {sign_in_cure(file)} first, then start the run")
    return ""


def note_renewal(auth, config_dir):
    """Look at the copy that `auth` made in config_dir, before it is removed. Returns what to tell the person
    the first time that a copy of their file turns out to be renewed."""
    file = getattr(auth, "sign_in_source", None)
    if file is None or not str(config_dir):
        return ""
    known_values.signed_in()   # the last look: the new tokens stay hidden
    file = str(file())
    try:
        theirs, their_time = _last_renewal(file)
        ours, our_time = _last_renewal(os.path.join(config_dir, os.path.basename(file)), os.O_NOFOLLOW)
    except OSError:
        return ""
    if ours is not None and (theirs is None or ours > theirs):
        note = (f"Codex renewed your sign-in during this run, in ajx's copy, which does not stay. ajx never changes your own file, "
                f"{file}, and what it holds is now used up: Codex can say that its refresh token was already used, also in attempts "
                f"and reports that are still to come. To sign in again, run {sign_in_cure(file)}.")
    elif ours is None and our_time - their_time > 2:   # the copy has the time of the original
        note = (f"ajx's copy of your sign-in was changed during this run, and it has no date that tells whether Codex renewed it. "
                f"ajx never changes your own file, {file}. If Codex now says that you are signed out, run {sign_in_cure(file)}.")
    else:
        return ""
    with _RENEWALS_LOCK:
        if file in _RENEWALS and not _cured(_RENEWALS[file], theirs):
            return ""
        _RENEWALS[file] = note, ours
    return note


def _cured(renewal, theirs):
    """The person signed in again after that renewal."""
    return renewal[1] is not None and theirs is not None and theirs > renewal[1]


def renewal_notes():
    """What note_renewal found in this process and what still holds."""
    notes = []
    for file, renewal in list(_RENEWALS.items()):
        try:
            theirs = _last_renewal(file)[0]
        except OSError:
            theirs = None
        if not _cured(renewal, theirs):
            notes.append(renewal[0])
    return sorted(notes)


# What a run writes can hold a copy of a file that git ignores by its path, a sign-in, or what the agent printed. So
# a folder that ajx makes says itself that git leaves it out. The same texts and rules as internal/util/gitignore.go.
_IGNORE_MARK = "# ajx made this file"
IGNORE_ALL = (_IGNORE_MARK + ": what ajx keeps here can hold secrets, such as copies of your files and what the\n"
              "# agent printed, so git leaves this folder out. To commit it, delete the line below and keep this file.\n*\n")
_IGNORE_AGENT = _IGNORE_MARK + ": git leaves out the agent's own folders here, which can hold a sign-in.\n"
_IGNORE_LOCK = threading.Lock()


def own_folder(folder, ours=False, top=None, mode=0o777, siblings=False):
    """Make a folder of ajx's own, and have git leave it out. A folder that was there already stays as it is, unless
    `ours`: its name or its records say that ajx made it. A .gitignore that is there is never changed, that of an output
    folder comes back from git as it was, and where a person chose that git takes the attempts there is none (taken_by_git).
    `top`: the output folder it lies in; the choice made for that one counts. `siblings`: it is an output folder, with a
    choice of its own. Returns what a person should hear, or ""."""
    folder, made = Path(folder), False
    folder.parent.mkdir(parents=True, exist_ok=True)
    try:
        folder.mkdir(mode)
        made = True
    except FileExistsError:
        if not folder.is_dir():
            raise
    if not (made or ours) or os.path.lexists(folder / ".gitignore") or top and _closed(top) and not _in_git(top):
        return ""
    own = IGNORE_ALL.encode("ascii")
    text = _in_git(folder) if siblings and not top else None   # somebody deleted the folder
    name = os.path.relpath(folder, top) if top else ""
    if not name or name.startswith("replaced/"):   # attempts lie there too: the choice for those in runs/ counts
        name = "runs/new"
    if text is None and (top or siblings) and taken_by_git(top or folder, [name]):
        return ""   # said before a start
    try:
        fh = open(folder / ".gitignore", "xb")
    except FileExistsError:   # another ajx was faster
        return ""
    try:
        with fh:
            fh.write(own if text is None else text)
    except BaseException:   # an empty one, as on a full disk, would stand for a person's choice
        (folder / ".gitignore").unlink()
        raise
    return (f"git leaves {folder} out, as reports can hold secrets. To commit them, see the .gitignore in it"
            if text in (None, own) and in_repository(folder) else "")


def own_output(out):
    """own_folder for an output folder: each command that makes one asks this. `ajx-reports/<product>/<id>` is ajx's own
    place, also when an older ajx made it. A repository of that name is not."""
    place = Path(out).parent.parent
    return own_folder(out, ours=place.name == "ajx-reports" and not os.path.lexists(place / ".git"), siblings=True)


def taken_by_git(out, folders):
    """One line when `git add` takes something of these folders, which a run would now make in this output folder, or ""."""
    top = Path(os.path.realpath(out))
    if _closed(top) or not in_repository(top):
        return ""
    there = _nearest(top)
    make = "" if there == top else f"mkdir -p {shlex.quote(str(out))} && "
    if ignore_marked(top):
        why = "the .gitignore in it lets them in"
    elif not os.path.lexists(top / ".gitignore") and (theirs := _in_git(top)):   # it comes back, with its rules
        if not theirs.startswith(_IGNORE_MARK.encode()) or {b"*", b"/*", b"/runs/", b"runs/", b"/runs", b"runs"} & {line.strip() for line in theirs.splitlines()}:
            return ""
        why = "the .gitignore that git has for it lets them in"
        make = f"git -C {shlex.quote(str(there))} checkout -- {shlex.quote(str((top / '.gitignore').relative_to(there)))} && "   # with the person's own rules
    elif _tracked_by_git(top):
        why = "earlier ones in it or beside it are committed"
    else:
        return ""   # own_folder closes each of them, and so where a rule leaves all of it out: that rule can go
    paths = [str(top / folder / name) for folder in folders for name in _KEPT]
    asked = _git(there, "check-ignore", "--no-index", "--", *paths)
    if asked and asked.returncode == 0 and len(asked.stdout.splitlines()) == len(paths):   # no answer: the choice stands
        return ""
    return (f"`git add` takes the reports of new attempts in {out}, as {why}. They can hold secrets, such as what the agent printed. To keep new ones "
            f"out of git, type: {make}printf '\\n/runs/\\n/synthesis/\\n/share/\\n' >> {shlex.quote(f'{out}/.gitignore')}")


# Files of an attempt and beside it: a rule can leave out some kinds of them.
_KEPT = tuple("""execute.raw.jsonl execute.stderr.txt final-message.txt state.json run.json verify.json telemetry.execute.json asks.json
    asks.md digest.md journey.md report.html pretty-journey.html clusters.json""".split())


def _closed(folder):
    """The .gitignore of the folder is the one that ajx writes, unchanged."""
    try:
        return (Path(folder) / ".gitignore").read_bytes() == IGNORE_ALL.encode("ascii")
    except OSError:
        return False


def _in_git(folder):
    """What git has as the .gitignore of the folder, there or not; None: nothing."""
    top = Path(os.path.realpath(folder))
    if not in_repository(top.parent):
        return None
    there = _nearest(top)
    shown = _git(there, "show", f":./{(top / '.gitignore').relative_to(there)}")
    return shown.stdout if shown and shown.returncode == 0 else None


def agent_folders(root, folders):
    """Make the workspace root. When ajx made it, inside a repository, git leaves out the agent's own folders in it.
    The workspace is not among them: git would then find nothing in it for the agent either."""
    root = Path(root)
    with _IGNORE_LOCK:   # attempts prepare in parallel
        made = not root.exists()
        root.mkdir(parents=True, exist_ok=True)
        if made and in_repository(root) or ignore_marked(root):
            with open(root / ".gitignore", "a", encoding="utf-8") as fh:
                fh.write(("" if fh.tell() else _IGNORE_AGENT) + "".join(f"/{Path(f).name}/\n" for f in folders))


def ignore_marked(folder):
    try:
        with open(Path(folder) / ".gitignore", "rb") as fh:
            return fh.read(len(_IGNORE_MARK)) == _IGNORE_MARK.encode()
    except OSError:
        return False


def in_repository(folder):
    folder = Path(os.path.realpath(folder))   # resolve() fails on a link to itself before Python 3.13
    return any(os.path.lexists(above / ".git") for above in (folder, *folder.parents))


def _tracked_by_git(folder):
    """Whether git tracks an attempt in folder, or in an output folder beside it: somebody committed what a run
    keeps. A file of the person's there, or a page of ajx's, says nothing about attempts. None: git was not
    asked or gave no answer, as outside a repository."""
    folder = Path(os.path.realpath(folder))   # resolve() fails on a link to itself before Python 3.13
    if not in_repository(folder.parent):
        return None   # and no question: on a Mac without its developer tools `git` opens a window
    there = _nearest(folder.parent)   # git still tracks a folder that somebody deleted
    listed = _git(there, "ls-files", "-z")
    if listed is None or listed.returncode != 0:
        return None
    way = "".join(f"{part}/" for part in folder.parent.relative_to(there).parts)
    names = [name[len(way):].split("/") for name in map(os.fsdecode, listed.stdout.split(b"\0")) if name.startswith(way)]
    plans = {folder.name, *(n[0] for n in names if n[1:] == ["matrix-plan.json"])}
    states, runs = ({(n[0], n[2]) for n in names if len(n) == 4 and n[0] in plans and n[1] == "runs" and n[3] == file} for file in ("state.json", "run.json"))
    return bool(states & runs)   # an own folder in runs/ can have one of them


def _nearest(folder):
    return next(place for place in (folder, *folder.parents) if place.is_dir())


def _git(folder, *args):
    """The person's git, asked in folder. None: it did not run to an end."""
    env = {k: v for k, v in os.environ.items() if not re.fullmatch("GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)", k)}   # a hook's
    try:
        return subprocess.run(["git", "-c", "core.fsmonitor=false", *args], cwd=folder, env=env,
                              stdin=subprocess.DEVNULL, capture_output=True, timeout=20)
    except (OSError, subprocess.SubprocessError):
        return None


def _drain(stream, tail, over):
    """Read a command's output until it is closed or `over` is set, then close this end: a child
    that left the group and still writes gets a broken pipe, and nothing is read for it."""
    try:
        ready = select.poll()
        ready.register(stream, select.POLLIN)
        while not over.is_set():
            if ready.poll(200):
                chunk = os.read(stream.fileno(), 65536)
                if not chunk:
                    break
                tail.take(chunk)
    except (OSError, ValueError):
        pass
    finally:
        stream.close()


def _drained(readers, end, check):
    """Wait until the command's output is closed. False when `end` came first."""
    for reader in readers:
        while reader.is_alive():
            left = end - time.monotonic()
            if left <= 0:
                return False
            reader.join(min(left, 0.1))
            check()
    return True


@contextmanager
def noted_stops(gate=None):
    """While a command runs in the main thread, a stop signal is only noted, and the caller raises it
    at a point of its own with the function this gives. An exception raised by a handler can land
    inside Popen and lose the process it just made, or in a weakref callback, where Python drops it.
    TERM and HUP left at their default (ajx doctor) are noted too: the command is in a session of its
    own and would outlive ajx. The exit code stays the signal's. A noted stop wins over an error of the
    block, which can come just after it (a time limit, a program that does not start).
    While `gate.open` is true, a stop is raised where it lands, as without this."""
    noted, replaced, failed = [], {}, None
    main = threading.current_thread() is threading.main_thread()

    def noting(handler):
        def note(signum, frame):
            if gate and gate.open:
                if handler is signal.SIG_DFL:
                    raise SystemExit(128 + signum)
                return handler(signum, frame)
            try:
                if handler is signal.SIG_DFL:
                    raise SystemExit(128 + signum)
                handler(signum, frame)
            except BaseException as stop:  # noqa: BLE001  (raised by raise_noted)
                noted[:] = noted or [stop]  # one is enough
        return note

    def raise_noted():
        if noted:
            raise noted[0]

    if main:
        _noting.append(noted)
    try:
        if main:
            for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                handler = signal.getsignal(sig)
                if callable(handler) or handler is signal.SIG_DFL:  # an ignored signal stays ignored
                    replaced[sig] = handler
                    signal.signal(sig, noting(handler))
        yield raise_noted
    except Exception as exc:  # noqa: BLE001  (raised below, once no further stop can be noted)
        failed = exc
    finally:
        if main:
            _noting.pop()
        if replaced:
            # Held back until every handler is back, so a stop cannot cut this short. Each step runs once.
            held = signal.pthread_sigmask(signal.SIG_BLOCK, replaced)
            for sig, handler in replaced.items():
                try:
                    signal.signal(sig, handler)
                except BaseException as stop:  # noqa: BLE001  (one that another thread took; the handler is back)
                    noted[:] = noted or [stop]
            signal.pthread_sigmask(signal.SIG_SETMASK, held)
    raise_noted()
    if failed is not None:
        raise failed


def files_in(folder):
    """{path below folder: what tells a change} of every file and link there; {} when there is no folder."""
    found = {}
    for place, dirs, files in os.walk(folder):
        for name in files + [d for d in dirs if os.path.islink(os.path.join(place, d))]:
            path = os.path.join(place, name)
            try:
                st = os.lstat(path)
            except OSError:
                continue
            found[os.path.relpath(path, folder)] = (st.st_ino, st.st_size, st.st_mtime_ns, st.st_ctime_ns)
    return found


def files_made(folder, before):
    """The files that are new or changed since files_in gave `before`."""
    return sorted(name for name, mark in files_in(folder).items() if before.get(name) != mark)


def remove_files(folder, names):
    """Unlink names below folder, never through a link, never the person's own sign-in. Returns (removed, still there)."""
    removed, left = [], []
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    for name in names:
        opened = []
        try:
            *parents, last = Path(name).parts
            opened.append(os.open(folder, flags))
            for part in parents:
                opened.append(os.open(part, flags, dir_fd=opened[-1]))
            if not originals_last_name(os.stat(last, dir_fd=opened[-1], follow_symlinks=False)):   # keep_original tells of it
                os.unlink(last, dir_fd=opened[-1])
                removed.append(name)
        except FileNotFoundError:
            pass
        except OSError:
            left.append(name)
        finally:
            for fd in opened:
                os.close(fd)
    return removed, left


def run_shell(cmd, cwd, timeout=600, env=None, shell=None, watch=None, left=None, keep=8000, raw=False, stray=None):
    """`/bin/sh -c cmd` (or `<shell> -c cmd`), non-interactive, output tails kept: the last `keep`
    characters of stdout. The values that known_values has are taken out of both, unless `raw`.

    The command runs in a session of its own, like the Go CLI's RunShell. At the time limit, or when
    ajx is interrupted, all of it is stopped (end_session): a pipe, `make`, `timeout`, a script's children
    and background jobs go with the shell (also for a command of a parallel run, which the signal does
    not reach by itself). `stray` is called with what ajx could not end, another user's process say (sudo).
    A child that holds the output and that ajx cannot see is waited for 5 seconds.

    The answer is the command's own exit code. A background child that keeps the output open holds it
    for at most 5 seconds. What the command left running is not signalled here: a server that `[[setup]]`
    started stays up. With `left` (a list) it is added there as a Leftover, for the caller to stop.
    `watch` is called with every piece of the standard output; the result holds only its end, and what
    auth_lines.auth_errors_of reads: credential errors anywhere in the two outputs.

    While the shell is not collected its pid, which is the group's id, cannot be reused, so the group
    signal can only reach this command. After that Leftover keeps watch."""
    with noted_stops() as raise_noted:
        if threading.current_thread() is threading.main_thread():
            return _run_shell(cmd, cwd, timeout, env, shell, raise_noted, watch, left, keep, raw, stray)
        # In a pool thread a stop is passed on by request_stop(). A command started after the stop is
        # cleanup (the runner starts nothing else then), so it runs to its end.
        return _run_shell(cmd, cwd, timeout, env, shell, (lambda: None) if stop_requested() else check_stop,
                          watch, left, keep, raw, stray)


def _run_shell(cmd, cwd, timeout, env, shell, check, watch, left, keep, raw, stray):
    """`check` raises when ajx was told to stop; nothing else interrupts this."""
    started = now()
    code, timed_out, tails = None, False, (_Tail(keep, watch, auth_lines.AuthScan()), _Tail(4000, None, auth_lines.AuthScan()))
    left_of = tails[0].clock(math.inf if timeout is None else timeout)
    try:
        proc = subprocess.Popen(cmd, shell=True, executable=shell, cwd=str(cwd), stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, env=env, stdin=subprocess.DEVNULL, start_new_session=True)
    except OSError as exc:  # missing shell or cwd
        return {"cmd": cmd, "exit_code": None, "timed_out": False, "stdout": "",
                "stderr": f"{type(exc).__name__}: {exc}"[-4000:], "started_at": started, "stopped_at": now()}
    rest = Leftover(proc.pid)
    readers = [threading.Thread(target=_drain, args=(stream, tail, rest.over), daemon=True)
               for stream, tail in zip((proc.stdout, proc.stderr), tails)]
    held, stays, cut_off, strays = False, False, False, []
    try:
        for reader in readers:
            reader.start()
        while not _drained(readers, time.monotonic() + max(min(left_of(), 0.1), 0.01), check):
            if code is None:
                code = proc.poll()
                if code is not None:  # ended, but a child it left holds the output
                    held, left_of = True, tails[0].clock(HELD_SECONDS, PIPE_BYTES)
            if left_of() <= 0:
                timed_out = code is None
                break
            if held:
                rest.alive()
        while code is None and not timed_out:  # a shell that closed its output by hand may still run
            try:
                code = proc.wait(max(min(left_of(), 0.1), 0))
            except subprocess.TimeoutExpired:
                check()
                timed_out = left_of() <= 0
        cut_off = held and readers[0].is_alive()
        if timed_out:
            strays = end_session(proc.pid, stray)
            _drained(readers, time.monotonic() + 5, lambda: None)
        elif code in (-signal.SIGINT, -signal.SIGTERM, -signal.SIGHUP):
            # A stop sent to ajx's group can hit the command before it has its own session. That is the
            # stop, not the command's answer: give ajx a moment to pass it on.
            for _ in range(10):
                check()
                time.sleep(0.05)
        stays = not timed_out and (held or left is not None) and rest.alive()
    except BaseException:
        if proc.returncode is None or rest.alive():
            strays = end_session(proc.pid, stray)
        raise
    finally:
        if proc.returncode is None:  # stopped above: collect it
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                pass
        if stays:
            threading.Thread(target=rest.watch, daemon=True).start()
            if left is not None:
                left.append(rest)
        else:
            rest.over.set()  # a child in another session may still hold the output: read no more of it
            for reader in readers:
                if reader.ident:
                    reader.join(1)
        for one in strays if stray else ():
            stray(one)
    out, err = (_shell_text(bytes(tail.data), timed_out) for tail in tails)
    if not raw:
        out, err = known_values.hide_tail(out, keep), known_values.hide_tail(err, 4000)
    # Said only when it happened: 5 seconds after the command ended, its standard output was still open.
    late = {"output_held_open": True} if cut_off else {}
    return auth_lines.note({"cmd": cmd, "exit_code": code, "timed_out": timed_out, "stdout": out[-keep:],
                            "stderr": err[-4000:], "started_at": started, "stopped_at": now(), **late},
                           *(tail.auth for tail in tails))


def _shell_text(data, cut_short):
    """Output as text, as before: the locale's encoding with newlines made "\n", or, for a command
    stopped at its time limit, the bytes read as UTF-8."""
    if cut_short:
        return data.decode(errors="replace")
    return io.TextIOWrapper(io.BytesIO(data), errors="replace").read()


SHELL_PATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"   # where a shell looks that gets no PATH at all


def guarded(ctx, env):
    """env, the whole environment of a command that starts on this machine now, with ajx's script before the docker that it would find (docker_guard).
    It stands here, behind all that makes an environment or a PATH: a profile, [env], a sign-in."""
    if not ctx.get("docker_guard"):
        return env
    path = env.get("PATH", SHELL_PATH)
    folder = path and shutil.which("docker", path=path) and ctx["docker_guard"]({**env, "PATH": path})
    if not folder or path.startswith(f"{folder}{os.pathsep}"):
        return env
    return {**env, "PATH": f"{folder}{os.pathsep}{path}"}


def context_shell(cmd, ctx, timeout=600, location="host", raw=False):
    """Run a trusted lifecycle/check command at its declared execution location.

    Host verification is deliberately independent of the worker's process and
    container. An environment-located check has that environment's trust limits.
    Legacy runners retain their original host-side lifecycle behavior: the trial loader refuses
    location = "environment" for the ones whose worker runs elsewhere.
    `raw`: the values that known_values has stay in the output, for a caller that hides them itself.
    `ctx["watch_stdout"]`, `ctx["left_running"]` and `ctx["stray"]` are run_shell's `watch`, `left` and `stray`.
    """
    runner = ctx.get("runner")
    managed = bool(ctx.get("environment_profile"))
    extra = dict(ctx.get("check_env") or ctx.get("env") or {})
    if managed and location == "environment":
        result = runner.shell(cmd, ctx, timeout, env=extra)
        return {**result, "location": "environment"} if raw else {
                **result, "stdout": known_values.hide_tail(result["stdout"], 8000),
                "stderr": known_values.hide_tail(result["stderr"], 4000), "location": "environment"}
    from .payers import commands_unset   # it imports this module
    unset = commands_unset(ctx)
    env = (runner.host_env(ctx, extra, unset) if managed else
           child_env(extra, unset))
    if ctx.get("git"):  # check_truth.GitRules
        env = ctx["git"].env(cmd, env)
    return {**run_shell(cmd, ctx["workspace"], timeout=timeout, env=guarded(ctx, env), watch=ctx.get("watch_stdout"),
                        left=ctx.get("left_running"), stray=ctx.get("stray"), raw=raw), "location": "host"}


def copy_file(src, dst):
    """shutil.copy2, but no more than the file had at the start: one that a program writes to all the time has no end."""
    with open(src, "rb") as source, open(dst, "wb") as target:
        size = os.fstat(source.fileno()).st_size or 1 << 20   # those of /proc say 0
        while size > 0 and (data := source.read(min(size, 1 << 20))):
            target.write(data)
            size -= len(data)
    shutil.copystat(src, dst)
    return dst
