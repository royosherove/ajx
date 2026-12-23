"""Shared helpers: time, hashing, json io, placeholder filling, subprocess with timestamps."""

import codecs
import hashlib
import io
import json
import math
import errno
import shutil
import stat
import os
import re
import secrets
import select
import signal
import subprocess
import sys
import threading
import time
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path

from . import worker_owner

SKILL_ROOT = Path(__file__).resolve().parents[2]
# Only these parts of the skill define its behavior; examples, tests and generated reports do not.
FINGERPRINT_PARTS = ("SKILL.md", "bin", "lib", "prompts", "schemas", "references", "assets")


def now():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def parse_ts(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def seconds_between(a, b):
    if not a or not b:
        return None
    return round((parse_ts(b) - parse_ts(a)).total_seconds(), 3)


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


def read_json(path, default=None):
    path = Path(path)
    if not path.exists():
        return default
    return json.loads(path.read_text(encoding="utf-8"))


def write_json(path, data):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    text = json.dumps(data, indent=2, ensure_ascii=False) + "\n"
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
        tmp.replace(path)
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise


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


def write_page(path, text):
    """Write a report page with its mark. A page a person changed is first moved to <name>.earlier<ext> beside it,
    and that is said on standard error (standard output is a path or a JSON document)."""
    path = Path(path)
    edited, old = edited_page(path)
    if edited and _PAGE_MADE.sub(b"", old) != _PAGE_MADE.sub(b"", text.encode("utf-8")):  # the same words: nothing is lost
        kept, n = path.with_name(f"{path.stem}.earlier{path.suffix}"), 1
        while os.path.lexists(kept):
            n += 1
            kept = path.with_name(f"{path.stem}.earlier-{n}{path.suffix}")
        try:
            path.rename(kept)
        except OSError as exc:
            raise OSError(f"{path} was changed after ajx wrote it. It was not replaced, because the changed version "
                          f"could not be kept: {exc}") from exc
        why = ("was changed after ajx wrote it" if _PAGE_MARK.search(old.decode("utf-8", "replace"))
               else "was changed, or an older ajx wrote it")
        try:
            print(f"{path} {why}. That version is kept as {kept.name}", file=sys.stderr or io.StringIO())
        except OSError:
            pass  # nobody reads the notes; the kept file is there all the same
    tmp = path.with_name(f"{path.name}.{secrets.token_hex(4)}.tmp")
    try:  # whole or not at all: a page cut by a full disk or a kill would look like one a person changed
        tmp.write_text(mark_page(text), encoding="utf-8")
        if path.is_file():  # a page others may read stays one
            tmp.chmod(stat.S_IMODE(path.stat().st_mode))
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def kept_pages(folder):
    """The names of the pages in `folder` that write_page kept for the person."""
    try:
        return sorted(n for n in os.listdir(folder) if re.fullmatch(r".+\.earlier(-\d+)?\.(md|html)", n))
    except OSError:
        return []


def read_jsonl(path):
    path = Path(path)
    if not path.exists():
        return []
    rows = []
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.strip():
            try:
                rows.append(json.loads(line))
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


def child_env(extra=None, drop=()):
    """Inherit the caller's environment (credentials are the auth profile's concern), minus
    variables an adapter or auth profile declares. Entries in `drop` ending in '*' are prefixes."""
    drop = tuple(drop)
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
                  reap_after_exit=True, record=None):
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

    With `record` (the execute stage) the process runs under an owner that keeps all its descendants
    together, also those in a session of their own (worker_owner.py); `record` is the owner's launch
    record. At the time limit and on a stop the owner ends all of them. `pid` is then the owner.
    """
    result = None
    try:
        with noted_stops() as raise_noted:
            check = raise_noted if threading.current_thread() is threading.main_thread() else check_stop
            if record:
                result = _run_owned(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, record, check)
            else:
                result = _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check)
    except BaseException as stopped:
        if result and record:  # a stop just as the worker ended: what it left ends here too
            _stop_owned(record, stopped)
        elif result:
            _killpg(result["pid"], signal.SIGTERM)
            _killpg(result["pid"], signal.SIGKILL)
        raise
    return result


def _stop_owned(record, stopped):
    try:
        worker_owner.stop_recorded(record)
    except worker_owner.WorkerStopError as exc:  # the stop itself must not be lost; the runner tries again
        stopped.add_note(str(exc))


def _run_owned(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, record, check):
    started = now()
    with _capture(out_path, err_path, stdin_data, owned=True) as cap:
        try:
            try:
                worker = worker_owner.OwnedWorker(record, argv, cwd, env, cap.stdin, cap.stdout, cap.stderr)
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
                _stop_owned(record, stopped)
                raise
            if timed_out:
                worker.stop(worker_owner.LIMIT_ASK_SECONDS)
        finally:
            cap.recorded(grace)
    if not timed_out:
        worker.read_on(cap.left_open())  # a server for the checks, which can be another ajx's
    return {"exit_code": -signal.SIGKILL if timed_out else done["exit_code"], "timed_out": timed_out,
            "pid": worker.pid, "worker_pid": worker.worker_pid, "process_record": str(record),
            "started_at": started if timed_out else done["started_at"],
            "stopped_at": now() if timed_out else done["stopped_at"]}


def _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check):
    started = now()
    with _capture(out_path, err_path, stdin_data) as cap:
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
            "started_at": started, "stopped_at": now()}


class _Output:
    """One output of a worker, recorded while its stage runs. Every chunk is read and recorded in one step
    under `recording`, so when finish() finds the pipe empty, all that was written is recorded. The Go CLI
    has the same (internal/util/capture.go)."""

    def __init__(self, path, lines):
        """`lines`: one {"at", "line"} record per line; else the bytes as they are."""
        self.lines, self.rest, self.over = lines, "", False  # rest: the start of a line that has no end yet
        self.left = math.inf  # after worker_ended(): how much more is recorded
        self.recording = threading.Lock()
        # The same text rules as a text-mode pipe: UTF-8 with replacement, any newline form.
        self.decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("replace"), translate=True)
        self.file = path.open("w", encoding="utf-8") if lines else path.open("wb", buffering=0)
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
        finally:  # also when the record cannot be written (a full disk): the worker must not wait for a reader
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
                *lines, self.rest = (self.rest + self.decoder.decode(chunk, final=not chunk)).split("\n")
                self._write(lines + ([self.rest] if self.rest and not chunk else []))
                self.rest = self.rest if chunk else ""
            else:
                try:
                    self.file.write(chunk)
                except OSError:  # a full disk: lost, as when the worker writes there itself
                    pass
            self.left -= len(chunk)
            if self.left <= 0:
                self._end()
        return len(chunk)

    def _write(self, lines):
        if lines:
            self.file.write("".join(json.dumps({"at": now(), "line": line}) + "\n" for line in lines))
            self.file.flush()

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

    def __init__(self, out_path, err_path, stdin_data, owned=False):
        self.out_path, self.err_path, self.stdin_data, self.owned = Path(out_path), Path(err_path), stdin_data, owned
        self.over = threading.Event()   # the stage ended: feed nothing more
        self.outputs, self.err_file, self.stdin, self.feed_fd = [], None, subprocess.DEVNULL, None

    def __enter__(self):
        try:
            self.outputs.append(_Output(self.out_path, lines=True))
            if self.owned:
                self.outputs.append(_Output(self.err_path, lines=False))
            else:
                self.err_file = self.err_path.open("wb")
            if self.stdin_data is not None:
                self.stdin, self.feed_fd = os.pipe()
        except BaseException:
            self.__exit__()
            raise
        self.stdout, self.stderr = self.outputs[0].worker_end, self.err_file or self.outputs[1].worker_end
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
        for output in self.outputs:
            output.finish()
        if self.feed_fd is not None:  # the launch failed
            os.close(self.feed_fd)
        if self.err_file:
            self.err_file.close()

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
    """The end of an output: enough bytes for its last `chars` characters. `watch` is given all of it."""

    def __init__(self, chars, watch=None):
        self.size, self.watch, self.data = 4 * chars + 4, watch, bytearray()
        self.count, self.busy, self.waited = 0, None, 0.0

    def take(self, chunk):
        self.count += len(chunk)
        self.data += chunk
        if len(self.data) > 2 * self.size:
            del self.data[:-self.size]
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
    """What an ended command left running in the process group ajx made for it.

    The shell is collected, so its pid, the group's id, is the command's only while the group has a
    member. This looks five times a second, and an empty group is never signalled again. As long as it
    runs, its output is read (a server that logs must not end with a broken pipe); only a tail is kept."""

    def __init__(self, pid):
        self.pid, self.empty, self.over = pid, False, threading.Event()

    def alive(self):
        if not self.empty:
            try:
                os.killpg(self.pid, 0)
            except ProcessLookupError:
                self.empty = True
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
        if self.alive():
            _killpg(self.pid, signal.SIGKILL)
        self.over.set()

    def stop(self):
        try:
            if self.alive():
                _killpg(self.pid, signal.SIGTERM)
                self._gone(2)
        finally:
            if self.alive():
                _killpg(self.pid, signal.SIGKILL)
                self._gone(1)
            self.over.set()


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
    note_original(Path.home() / ".codex" / "auth.json")
    for conf in (spec.get("auth") or {}).values():
        if isinstance(conf, dict) and conf.get("codex_home"):
            note_original(Path(conf["codex_home"]) / "auth.json")


def original_folder(info):
    """The folder is the one the person's own sign-in lies in."""
    return (info.st_dev, info.st_ino) in _ORIGINAL_FOLDERS


def originals_last_name(info):
    """Without this name the person's own sign-in would be gone. (A second name of it, which an agent can make,
    may go.)"""
    return (info.st_dev, info.st_ino) in _ORIGINAL_FILES and info.st_nlink < 2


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


# What a run writes can hold a copy of a file that git ignores by its path, a sign-in, or what the agent printed. So
# a folder that ajx makes says itself that git leaves it out. The same texts and rules as internal/util/gitignore.go.
_IGNORE_MARK = "# ajx made this file"
_IGNORE_ALL = (_IGNORE_MARK + ": what ajx keeps here can hold secrets, such as copies of your files and what the\n"
               "# agent printed, so git leaves this folder out. To commit it, delete the line below and keep this file.\n*\n")
_IGNORE_AGENT = _IGNORE_MARK + ": git leaves out the agent's own folders here, which can hold a sign-in.\n"
_IGNORE_LOCK = threading.Lock()


def own_folder(folder, ours=False, top=None, mode=0o777, siblings=False):
    """Make a folder of ajx's own, and have git leave it out. A folder that was there already stays as it is, unless
    `ours`: its name or its records say that ajx made it. A .gitignore that is there is never changed, and a folder
    git tracks files of is a person's choice. `top`: the output folder it lies in; the choice made for that one counts.
    `siblings`: reports tracked in a folder beside it are that choice too. Returns what a person should hear, or ""."""
    folder, made = Path(folder), False
    folder.parent.mkdir(parents=True, exist_ok=True)
    try:
        folder.mkdir(mode)
        made = True
    except FileExistsError:
        if not folder.is_dir():
            raise
    if not (made or ours) or os.path.lexists(folder / ".gitignore") or top and _ignore_marked(top):
        return ""
    tracked = _tracked_by_git(top or folder, siblings)
    if tracked:
        return (f"git tracks reports in or beside {folder}, so ajx does not keep it out of git; look for secrets in it "
                "before you commit it" if made else "")
    try:
        fh = open(folder / ".gitignore", "x", encoding="ascii")
    except FileExistsError:   # another ajx was faster
        return ""
    try:
        with fh:
            fh.write(_IGNORE_ALL)
    except BaseException:   # an empty one, as on a full disk, would stand for a person's choice
        (folder / ".gitignore").unlink()
        raise
    return (f"git leaves {folder} out, as reports can hold secrets. To commit them, see the .gitignore in it"
            if tracked is False else "")


def default_output(out):
    """`ajx-reports/<product>/<id>` is ajx's own place, also when an older ajx made it. A repository of that name is not."""
    place = Path(out).parent.parent
    return place.name == "ajx-reports" and not os.path.lexists(place / ".git")


def agent_folders(root, folders):
    """Make the workspace root. When ajx made it, inside a repository, git leaves out the agent's own folders in it.
    The workspace is not among them: git would then find nothing in it for the agent either."""
    root = Path(root)
    with _IGNORE_LOCK:   # attempts prepare in parallel
        made = not root.exists()
        root.mkdir(parents=True, exist_ok=True)
        if made and in_repository(root) or _ignore_marked(root):
            with open(root / ".gitignore", "a", encoding="utf-8") as fh:
                fh.write(("" if fh.tell() else _IGNORE_AGENT) + "".join(f"/{Path(f).name}/\n" for f in folders))


def _ignore_marked(folder):
    try:
        with open(Path(folder) / ".gitignore", "rb") as fh:
            return fh.read(len(_IGNORE_MARK)) == _IGNORE_MARK.encode()
    except OSError:
        return False


def in_repository(folder):
    folder = Path(folder).resolve()
    return any(os.path.lexists(above / ".git") for above in (folder, *folder.parents))


def _tracked_by_git(folder, siblings):
    """Whether git tracks a file in folder, or with `siblings` the reports in a folder beside it. None: git was not
    asked or gave no answer, as outside a repository."""
    folder = Path(folder).resolve()
    if not in_repository(folder.parent):
        return None   # and no question: on a Mac without its developer tools `git` opens a window
    env = {k: v for k, v in os.environ.items() if not re.fullmatch("GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)", k)}   # a hook's
    try:
        listed = subprocess.run(["git", "-c", "core.fsmonitor=false", "ls-files", "-z"], cwd=folder.parent, env=env,
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=20)
    except (OSError, subprocess.SubprocessError):
        return None
    if listed.returncode != 0:
        return None
    names = [os.fsdecode(name).split("/") for name in listed.stdout.split(b"\0")]
    return any(len(n) > 1 and n[0] == folder.name or siblings and len(n) == 2 and n[1] == "matrix-plan.json"
               for n in names)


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


def run_shell(cmd, cwd, timeout=600, env=None, shell=None, watch=None, left=None, keep=8000):
    """`/bin/sh -c cmd` (or `<shell> -c cmd`), non-interactive, output tails kept: the last `keep`
    characters of stdout.

    The command runs in a session of its own, like the Go CLI's RunShell. At the time limit, or when
    ajx is interrupted, its whole process group is stopped: a pipe, `make`, a script's children and
    background jobs go with the shell (also for a command of a parallel run, which the signal does
    not reach by itself). A child that moved to a session or process group of its own is out of
    reach; ajx then stops waiting for the output after 5 seconds.

    The answer is the command's own exit code. A background child that keeps the output open holds it
    for at most 5 seconds. What the command left running is not signalled here: a server that `[[setup]]`
    started stays up. With `left` (a list) it is added there as a Leftover, for the caller to stop.
    `watch` is called with every piece of the standard output; the result holds only its end.

    While the shell is not collected its pid, which is the group's id, cannot be reused, so the group
    signal can only reach this command. After that Leftover keeps watch."""
    with noted_stops() as raise_noted:
        if threading.current_thread() is threading.main_thread():
            return _run_shell(cmd, cwd, timeout, env, shell, raise_noted, watch, left, keep)
        # In a pool thread a stop is passed on by request_stop(). A command started after the stop is
        # cleanup (the runner starts nothing else then), so it runs to its end.
        return _run_shell(cmd, cwd, timeout, env, shell, (lambda: None) if stop_requested() else check_stop,
                          watch, left, keep)


def _run_shell(cmd, cwd, timeout, env, shell, check, watch, left, keep):
    """`check` raises when ajx was told to stop; nothing else interrupts this."""
    started = now()
    code, timed_out, tails = None, False, (_Tail(keep, watch), _Tail(4000))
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
    held, stays, cut_off = False, False, False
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
            _killpg(proc.pid, signal.SIGKILL)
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
            _killpg(proc.pid, signal.SIGTERM)
            _killpg(proc.pid, signal.SIGKILL)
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
    out, err = (_shell_text(bytes(tail.data), timed_out) for tail in tails)
    # Said only when it happened: 5 seconds after the command ended, its standard output was still open.
    late = {"output_held_open": True} if cut_off else {}
    return {"cmd": cmd, "exit_code": code, "timed_out": timed_out, "stdout": out[-keep:],
            "stderr": err[-4000:], "started_at": started, "stopped_at": now(), **late}


def _shell_text(data, cut_short):
    """Output as text, as before: the locale's encoding with newlines made "\n", or, for a command
    stopped at its time limit, the bytes read as UTF-8."""
    if cut_short:
        return data.decode(errors="replace")
    return io.TextIOWrapper(io.BytesIO(data), errors="replace").read()


def context_shell(cmd, ctx, timeout=600, location="host"):
    """Run a trusted lifecycle/check command at its declared execution location.

    Host verification is deliberately independent of the worker's process and
    container. An environment-located check has that environment's trust limits.
    Legacy runners retain their original host-side lifecycle behavior: the trial loader refuses
    location = "environment" for the ones whose worker runs elsewhere.
    `ctx["watch_stdout"]` and `ctx["left_running"]` are run_shell's `watch` and `left`.
    """
    runner = ctx.get("runner")
    managed = bool(ctx.get("environment_profile"))
    extra = dict(ctx.get("check_env") or ctx.get("env") or {})
    if managed and location == "environment":
        result = runner.shell(cmd, ctx, timeout, env=extra)
        return {**result, "location": "environment"}
    env = (runner.host_env(ctx, extra, ctx.get("unset_env") or ()) if managed else
           child_env(extra, ctx.get("unset_env") or ()))
    return {**run_shell(cmd, ctx["workspace"], timeout=timeout, env=env, watch=ctx.get("watch_stdout"),
                        left=ctx.get("left_running")), "location": "host"}
