"""Shared helpers: time, hashing, json io, placeholder filling, subprocess with timestamps."""

import hashlib
import json
import os
import re
import signal
import subprocess
import threading
import time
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


def run_streaming(argv, cwd, out_path, err_path, timeout, env=None, stdin_data=None, grace=3.0,
                  reap_after_exit=True):
    """Run a process in its own process group, stamping each stdout line with its arrival time.

    Writes {"at": ts, "line": raw} records to out_path. Kills the whole group on timeout, and
    (when reap_after_exit) again after a normal exit so leftovers do not outlive the stage. The
    execute stage passes reap_after_exit=False so a server the agent started is still up for
    verification; the runner reaps it afterwards. stdin is fed from a thread so a large prompt
    cannot deadlock against a chatty child. Returns dict(exit_code, timed_out, pid, started_at,
    stopped_at).
    """
    started = now()
    out_path, err_path = Path(out_path), Path(err_path)
    with out_path.open("w", encoding="utf-8") as out, err_path.open("w", encoding="utf-8") as err:
        proc = subprocess.Popen(
            argv, cwd=str(cwd), env=env, stdout=subprocess.PIPE, stderr=err,
            stdin=subprocess.PIPE if stdin_data is not None else subprocess.DEVNULL,
            text=True, encoding="utf-8", errors="replace", start_new_session=True)
        timed_out = threading.Event()

        def killer():
            timed_out.set()
            _killpg(proc.pid, signal.SIGTERM)
            time.sleep(5)
            _killpg(proc.pid, signal.SIGKILL)

        def feeder():
            try:
                proc.stdin.write(stdin_data)
                proc.stdin.close()
            except (BrokenPipeError, OSError):
                pass

        def reader():
            try:
                for line in proc.stdout:
                    out.write(json.dumps({"at": now(), "line": line.rstrip("\n")}) + "\n")
                    out.flush()
            except ValueError:  # output file closed after the stage ended; a leftover child kept writing
                pass

        timer = threading.Timer(timeout, killer) if timeout else None
        threads = [threading.Thread(target=reader, daemon=True)]
        if stdin_data is not None:
            threads.append(threading.Thread(target=feeder, daemon=True))
        try:
            if timer:
                timer.start()
            for t in threads:
                t.start()
            code = proc.wait()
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
            raise
        finally:
            if timer:
                timer.cancel()
            for stream in (proc.stdout, proc.stdin):
                if stream:
                    try:
                        stream.close()
                    except OSError:
                        pass
    return {"exit_code": code, "timed_out": timed_out.is_set(), "pid": proc.pid,
            "started_at": started, "stopped_at": now()}


def _text(value):
    """Output kept by a TimeoutExpired: bytes or text, by Python version."""
    return value.decode(errors="replace") if isinstance(value, bytes) else (value or "")


def _stop_shell_group(proc, *signals):
    """Signal the process group of a `run_shell` command, and only that one.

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
    for sig in signals:
        _killpg(proc.pid, sig)


_interruptions = 0


def note_interruption():
    """Called by ajx's signal handlers. Python delivers a signal to the main thread only; a command
    that runs for a parallel run, in another thread, learns here that ajx was told to stop."""
    global _interruptions
    _interruptions += 1


def run_shell(cmd, cwd, timeout=600, env=None, shell=None):
    """`/bin/sh -c cmd` (or `<shell> -c cmd`), non-interactive, output tails kept.

    The command runs in a session of its own, like the Go CLI's RunShell. At the time limit, or when
    ajx is interrupted, its whole process group is stopped: a pipe, `make`, a script's children and
    background jobs go with the shell (also for a command of a parallel run, which the signal does
    not reach by itself). A child that moved to a session of its own is out of reach;
    ajx then stops waiting for the output after 5 seconds. A command that ends by itself is not
    signalled, so a server that `[[setup]]` started in the background stays up."""
    started = now()
    code, timed_out, out, err = None, False, "", ""
    off_main, seen = threading.current_thread() is not threading.main_thread(), _interruptions
    try:
        proc = subprocess.Popen(cmd, shell=True, executable=shell, cwd=str(cwd), stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True, env=env, errors="replace",
                                stdin=subprocess.DEVNULL, start_new_session=True)
        try:
            end = time.monotonic() + timeout
            try:
                while off_main and end - time.monotonic() > 0.2:
                    try:
                        out, err = proc.communicate(timeout=0.2)
                        break
                    except subprocess.TimeoutExpired:
                        if _interruptions != seen:
                            raise KeyboardInterrupt("ajx was interrupted") from None
                else:
                    out, err = proc.communicate(timeout=max(end - time.monotonic(), 0))
                code = proc.returncode
            except subprocess.TimeoutExpired:
                timed_out = True
                _stop_shell_group(proc, signal.SIGKILL)
                try:
                    out, err = proc.communicate(timeout=5)
                except subprocess.TimeoutExpired as exc:  # a child in another session holds the output open
                    out, err = _text(exc.stdout), _text(exc.stderr)
        except BaseException:
            _stop_shell_group(proc, signal.SIGTERM, signal.SIGKILL)
            raise
        finally:
            for stream in (proc.stdout, proc.stderr):
                try:
                    stream.close()
                except OSError:
                    pass
            if proc.returncode is None:  # stopped above: collect it
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    pass
    except OSError as exc:  # missing shell or cwd
        code, timed_out, out, err = None, False, "", f"{type(exc).__name__}: {exc}"
    return {"cmd": cmd, "exit_code": code, "timed_out": timed_out, "stdout": out[-8000:],
            "stderr": err[-4000:], "started_at": started, "stopped_at": now()}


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
