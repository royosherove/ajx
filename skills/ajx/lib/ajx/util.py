"""Shared helpers: time, hashing, json io, placeholder filling, subprocess with timestamps."""

import codecs
import hashlib
import io
import json
import math
import os
import re
import secrets
import select
import signal
import subprocess
import threading
import time
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path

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


def kill_group(pid):
    """SIGTERM then SIGKILL a process group left behind by a worker (dev servers, watchers)."""
    _killpg(pid, signal.SIGTERM)
    time.sleep(1)
    _killpg(pid, signal.SIGKILL)


_stop = threading.Event()
_stop_taken = threading.local()


def request_stop():
    """Pass a stop on to the attempts that run in pool threads: a signal reaches the main thread only."""
    _stop.set()


def clear_stop():
    _stop.clear()


def stop_requested():
    return _stop.is_set()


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
                  reap_after_exit=True):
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
    """
    result = None
    try:
        with noted_stops() as raise_noted:
            check = raise_noted if threading.current_thread() is threading.main_thread() else check_stop
            result = _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check)
    except BaseException:
        if result:  # a stop just as the worker ended: nobody learns the pid, so what it left ends here
            _killpg(result["pid"], signal.SIGTERM)
            _killpg(result["pid"], signal.SIGKILL)
        raise
    return result


def _run_streaming(argv, cwd, out_path, err_path, timeout, env, stdin_data, grace, reap_after_exit, check):
    started = now()
    out_path, err_path = Path(out_path), Path(err_path)
    with out_path.open("w", encoding="utf-8") as out, err_path.open("w", encoding="utf-8") as err:
        read_fd, write_fd = os.pipe()
        feed_read, feed_fd = os.pipe() if stdin_data is not None else (None, None)
        over = threading.Event()   # the stage ended: record nothing more, feed nothing more
        recording = threading.Lock()
        rest = ""  # the line that has no end yet

        def record(text, last=False):
            nonlocal rest
            with recording:
                if over.is_set():
                    return
                *lines, rest = (rest + text).split("\n")
                if last and rest:
                    lines, rest = [*lines, rest], ""
                if lines:
                    out.write("".join(json.dumps({"at": now(), "line": line}) + "\n" for line in lines))
                    out.flush()

        def read():
            # The same text rules as a text-mode pipe: UTF-8 with replacement, any newline form.
            decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("replace"), translate=True)
            try:
                chunk = b"-"
                while chunk:
                    try:
                        chunk = os.read(read_fd, 65536)
                    except InterruptedError:
                        continue
                    except OSError:
                        break
                    record(decoder.decode(chunk, final=not chunk), last=not chunk)
            finally:
                os.close(read_fd)

        reader = threading.Thread(target=read, daemon=True)
        try:
            reader.start()  # it ends when every writer is gone, also when the launch below fails
            proc = subprocess.Popen(
                argv, cwd=str(cwd), env=env, stdout=write_fd, stderr=err,
                stdin=feed_read if stdin_data is not None else subprocess.DEVNULL, start_new_session=True)
        except BaseException:
            if feed_fd is not None:
                os.close(feed_fd)
            check()  # a stop counts more than a launch that failed
            raise
        finally:
            for fd in (write_fd, feed_read):
                if fd is not None:
                    os.close(fd)
        timed_out = threading.Event()

        def recorded(check=lambda: None):
            """Wait for the reader, `grace` seconds at most."""
            return _drained([reader], time.monotonic() + grace, check)

        def killer():
            timed_out.set()
            _killpg(proc.pid, signal.SIGTERM)
            time.sleep(5)
            _killpg(proc.pid, signal.SIGKILL)

        def feeder():
            data = memoryview(stdin_data.encode("utf-8", "replace"))
            try:
                os.set_blocking(feed_fd, False)
                ready = select.poll()  # not select(): that one fails on a descriptor number above 1023
                ready.register(feed_fd, select.POLLOUT)
                while data and not over.is_set():
                    if ready.poll(200):
                        try:
                            data = data[os.write(feed_fd, data[:65536]):]
                        except BlockingIOError:
                            pass
            except (OSError, ValueError):  # the worker closed its input, or ended
                pass
            finally:
                os.close(feed_fd)

        timer = threading.Timer(timeout, killer) if timeout else None
        try:
            if timer:
                timer.start()
            if stdin_data is not None:
                threading.Thread(target=feeder, daemon=True).start()
            while True:
                try:
                    code = proc.wait(0.05)
                    break
                except subprocess.TimeoutExpired:
                    check()
            # The pipe stays open while grandchildren hold it; give them a moment, then reap
            # (or leave them for the runner when the stage wants survivors kept alive).
            recorded(check)
            if reap_after_exit:
                _killpg(proc.pid, signal.SIGTERM)
                if not recorded(check):
                    _killpg(proc.pid, signal.SIGKILL)
                    recorded(check)
        except BaseException:
            _killpg(proc.pid, signal.SIGTERM)
            _killpg(proc.pid, signal.SIGKILL)
            try:
                proc.wait(5)  # the caller goes on to drop the lock: the worker must be gone first
            except subprocess.TimeoutExpired:
                pass
            recorded()
            raise
        finally:
            if timer:
                timer.cancel()
            with recording:
                if rest:  # a child still holds the pipe, so this line gets no end
                    out.write(json.dumps({"at": now(), "line": rest}) + "\n")
                over.set()
    return {"exit_code": code, "timed_out": timed_out.is_set(), "pid": proc.pid,
            "started_at": started, "stopped_at": now()}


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
def noted_stops():
    """While a command runs in the main thread, a stop signal is only noted, and the caller raises it
    at a point of its own with the function this gives. An exception raised by a handler can land
    inside Popen and lose the process it just made, or in a weakref callback, where Python drops it.
    TERM and HUP left at their default (ajx doctor) are noted too: the command is in a session of its
    own and would outlive ajx. The exit code stays the signal's."""
    noted, replaced = [], {}

    def noting(handler):
        def note(signum, frame):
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

    try:
        if threading.current_thread() is threading.main_thread():
            for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                handler = signal.getsignal(sig)
                if callable(handler) or handler is signal.SIG_DFL:  # an ignored signal stays ignored
                    replaced[sig] = handler
                    signal.signal(sig, noting(handler))
        yield raise_noted
    finally:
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
