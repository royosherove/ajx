"""Shared helpers: time, hashing, json io, placeholder filling, subprocess with timestamps."""

import codecs
import hashlib
import io
import json
import math
import os
import re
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
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    tmp.replace(path)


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
    if (_stop.is_set() and not getattr(_stop_taken, "done", False)
            and threading.current_thread() is not threading.main_thread()):
        _stop_taken.done = True
        raise KeyboardInterrupt("stop requested")


def run_streaming(argv, cwd, out_path, err_path, timeout, env=None, stdin_data=None, grace=3.0,
                  reap_after_exit=True):
    """Run a process in its own process group, stamping each stdout line with its arrival time.

    Writes {"at": ts, "line": raw} records to out_path. Kills the whole group on timeout, and
    (when reap_after_exit) again after a normal exit so leftovers do not outlive the stage. The
    execute stage passes reap_after_exit=False so a server the agent started is still up for
    verification; the runner reaps it afterwards. stdin is fed from a thread so a large prompt
    cannot deadlock against a chatty child.

    The stage never waits on the pipes. A child the worker left can hold the worker's output or
    input open long after the worker ended, so both pipes are plain descriptors that only their own
    thread touches: the reader stops recording when the stage ends and then only drains (a left
    server that still writes must not lose its output before teardown), and it closes its end when
    the last holder is gone. Returns dict(exit_code, timed_out, pid, started_at, stopped_at).
    """
    started = now()
    out_path, err_path = Path(out_path), Path(err_path)
    with out_path.open("w", encoding="utf-8") as out, err_path.open("w", encoding="utf-8") as err:
        read_fd, write_fd = os.pipe()
        feed_read, feed_fd = os.pipe() if stdin_data is not None else (None, None)
        try:
            proc = subprocess.Popen(
                argv, cwd=str(cwd), env=env, stdout=write_fd, stderr=err,
                stdin=feed_read if stdin_data is not None else subprocess.DEVNULL, start_new_session=True)
        except BaseException:
            for fd in (read_fd, feed_fd):
                if fd is not None:
                    os.close(fd)
            raise
        finally:
            for fd in (write_fd, feed_read):
                if fd is not None:
                    os.close(fd)
        timed_out = threading.Event()
        over = threading.Event()   # the stage ended: record nothing more, feed nothing more
        recording = threading.Lock()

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

        def record(text):
            with recording:
                if not over.is_set():
                    out.write(json.dumps({"at": now(), "line": text}) + "\n")
                    out.flush()

        def reader():
            # The same text rules as a text-mode pipe: UTF-8 with replacement, any newline form.
            decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("replace"), translate=True)
            rest = ""
            try:
                while True:
                    try:
                        chunk = os.read(read_fd, 65536)
                    except InterruptedError:
                        continue
                    except OSError:
                        break
                    *lines, rest = (rest + decoder.decode(chunk, final=not chunk)).split("\n")
                    for line in lines:
                        record(line)
                    if not chunk:
                        if rest:
                            record(rest)
                        break
            finally:
                os.close(read_fd)

        timer = threading.Timer(timeout, killer) if timeout else None
        threads = [threading.Thread(target=reader, daemon=True)]
        if stdin_data is not None:
            threads.append(threading.Thread(target=feeder, daemon=True))
        try:
            if timer:
                timer.start()
            for t in threads:
                t.start()
            while True:
                try:
                    code = proc.wait(0.2)
                    break
                except subprocess.TimeoutExpired:
                    check_stop()  # a stop passed on to this pool thread ends the worker as a signal does
            # The pipe stays open while grandchildren hold it; give them a moment, then reap
            # (or leave them for the runner when the stage wants survivors kept alive).
            threads[0].join(grace)
            if reap_after_exit:
                _killpg(proc.pid, signal.SIGTERM)
                threads[0].join(grace)
                if threads[0].is_alive():
                    _killpg(proc.pid, signal.SIGKILL)
                    threads[0].join(grace)
        except BaseException:
            _killpg(proc.pid, signal.SIGTERM)
            _killpg(proc.pid, signal.SIGKILL)
            try:
                proc.wait(5)  # the caller goes on to drop the lock: the worker must be gone first
            except BaseException:  # noqa: BLE001
                pass
            raise
        finally:
            if timer:
                timer.cancel()
            with recording:
                over.set()
    return {"exit_code": code, "timed_out": timed_out.is_set(), "pid": proc.pid,
            "started_at": started, "stopped_at": now()}


def _drain(stream, chunks):
    try:
        while chunk := stream.read1(65536):
            chunks.append(chunk)
    except (OSError, ValueError):
        pass


def _drained(readers, end, watch):
    """Wait until the command's output is closed. False when `end` came first."""
    for reader in readers:
        while reader.is_alive():
            left = end - time.monotonic()
            if left <= 0:
                return False
            reader.join(min(left, 0.2) if watch else (None if left == math.inf else left))
            if watch:
                check_stop()
    return True


def _stop_shell_group(proc):
    """TERM then KILL the process group of a `run_shell` command, and only that one.

    The command is the leader of a session ajx made for it, so its group id is its pid. Until ajx
    has collected the leader, the system cannot hand that pid or that group id to another process;
    once it has, ajx sends nothing."""
    if proc.returncode is not None:
        return
    if hasattr(os, "waitid"):
        # An interruption can land between collecting the leader and recording it: ask the system.
        try:
            os.waitid(os.P_PID, proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        except ChildProcessError:
            return
        except OSError:
            pass
    try:
        _killpg(proc.pid, signal.SIGTERM)
    finally:
        _killpg(proc.pid, signal.SIGKILL)


@contextmanager
def _default_stops_raise():
    """A command in a session of its own does not get the TERM or HUP that ends ajx's group. Where
    ajx left such a signal at its default (doctor), it raises here, so the command is stopped too;
    the exit code stays the signal's own."""
    def ended(signum, frame):
        raise SystemExit(128 + signum)

    replaced = []
    try:
        if threading.current_thread() is threading.main_thread():
            for sig in (signal.SIGTERM, signal.SIGHUP):
                if signal.getsignal(sig) is signal.SIG_DFL:
                    replaced.append(sig)
                    signal.signal(sig, ended)
        yield
    finally:
        for sig in replaced:
            signal.signal(sig, signal.SIG_DFL)


class _Launch:
    """Start a process in a helper thread. A signal's exception is raised in the main thread only, so
    it cannot land inside Popen and lose the process that was just made."""

    def __init__(self, *args, **options):
        self.process = self.error = None
        self._lock, self._given_up = threading.Lock(), False
        self._thread = threading.Thread(target=self._start, args=(args, options), daemon=True)

    def _start(self, args, options):
        with self._lock:
            if self._given_up:
                return
            try:
                self.process = subprocess.Popen(*args, **options)
            except BaseException as exc:  # noqa: BLE001  (raised again in result)
                self.error = exc

    def result(self):
        self._thread.start()
        self._thread.join()
        if self.error:
            raise self.error
        return self.process

    def give_up(self):
        """The process when one was made; none is made after this."""
        with self._lock:
            self._given_up = True
        return self.process


def run_shell(cmd, cwd, timeout=600, env=None, shell=None):
    """`/bin/sh -c cmd` (or `<shell> -c cmd`), non-interactive, output tails kept.

    The command runs in a session of its own, like the Go CLI's RunShell. At the time limit, or when
    ajx is interrupted, its whole process group is stopped: a pipe, `make`, a script's children and
    background jobs go with the shell (also for a command of a parallel run, which the signal does
    not reach by itself). A child that moved to a session or process group of its own is out of
    reach; ajx then stops waiting for the output after 5 seconds. A command that ends by itself is
    not signalled, so a server that `[[setup]]` started in the background, with its output redirected, stays up.

    ajx does not collect the shell before the output is closed: while the shell is uncollected its
    pid, which is the group's id, cannot be reused, so the group signal can only reach this command."""
    with _default_stops_raise():
        return _run_shell(cmd, cwd, timeout, env, shell)


def _run_shell(cmd, cwd, timeout, env, shell):
    started = now()
    code, timed_out, chunks, proc, readers = None, False, ([], []), None, []
    # In a pool thread a stop is passed on by request_stop(). A command started after the stop is
    # cleanup (the runner starts nothing else then), so it runs to its end.
    watch = threading.current_thread() is not threading.main_thread() and not stop_requested()
    end = math.inf if timeout is None else time.monotonic() + timeout
    launch = _Launch(cmd, shell=True, executable=shell, cwd=str(cwd), stdout=subprocess.PIPE,
                     stderr=subprocess.PIPE, env=env, stdin=subprocess.DEVNULL, start_new_session=True)
    try:
        try:
            proc = launch.result()
            readers = [threading.Thread(target=_drain, args=pair, daemon=True)
                       for pair in zip((proc.stdout, proc.stderr), chunks)]
            for reader in readers:
                reader.start()
            timed_out = not _drained(readers, end, watch)
            if not timed_out:
                # The output is closed; a shell that closed it by hand may still run.
                try:
                    code = proc.wait(None if end == math.inf else max(end - time.monotonic(), 0))
                except subprocess.TimeoutExpired:
                    timed_out = True
            if timed_out:
                _killpg(proc.pid, signal.SIGKILL)  # the shell is not collected yet: the group is this command's
                _drained(readers, time.monotonic() + 5, False)
            elif watch and code in (-signal.SIGINT, -signal.SIGTERM, -signal.SIGHUP):
                # A stop sent to ajx's group can hit the command before it has its own session. That is
                # the stop, not the command's answer: give ajx a moment to pass it on.
                for _ in range(10):
                    check_stop()
                    time.sleep(0.05)
        except BaseException:
            proc = launch.give_up()
            if proc:
                _stop_shell_group(proc)
            raise
        finally:
            if proc and proc.returncode is None:  # stopped above: collect it
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    pass
            for reader, stream in zip(readers, (proc.stdout, proc.stderr) if proc else ()):
                if not reader.is_alive():  # a child in another session may still hold the other end
                    try:
                        stream.close()
                    except OSError:
                        pass
    except OSError as exc:  # missing shell or cwd
        return {"cmd": cmd, "exit_code": None, "timed_out": False, "stdout": "",
                "stderr": f"{type(exc).__name__}: {exc}"[-4000:], "started_at": started, "stopped_at": now()}
    out, err = (_shell_text(b"".join(part), timed_out) for part in chunks)
    return {"cmd": cmd, "exit_code": code, "timed_out": timed_out, "stdout": out[-8000:],
            "stderr": err[-4000:], "started_at": started, "stopped_at": now()}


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
    Legacy runners retain their original host-side lifecycle behavior.
    """
    runner = ctx.get("runner")
    managed = bool(ctx.get("environment_profile"))
    extra = dict(ctx.get("check_env") or ctx.get("env") or {})
    if managed and location == "environment":
        result = runner.shell(cmd, ctx, timeout, env=extra)
        return {**result, "location": "environment"}
    env = (runner.host_env(ctx, extra, ctx.get("unset_env") or ()) if managed else
           child_env(extra, ctx.get("unset_env") or ()))
    return {**run_shell(cmd, ctx["workspace"], timeout=timeout, env=env), "location": "host"}
