"""The owner of one worker: a small process that starts it, keeps its descendants together and ends them.

The same launch record (execute.process.json) and the same messages as the Go CLI (internal/util/proc.go
and family.go), so either CLI can stop what the other one started, also after `kill -9` of ajx.

Only descendants of this worker are signalled, and none by a number read from disk. ajx signals nothing
itself: it asks the owner, through a private socket and with a random token. The owner knows the
descendants in one of two ways:

- Linux: it is their "child subreaper". Whatever a descendant does (a session of its own, a double
  fork, nohup), the kernel makes it a child of the owner when its parent ends. The owner signals only
  its own children that it has not collected yet, and their groups: such a pid cannot be reused. When
  the kernel says that no child is left, no descendant is left. Only this counts as confirmed.
- Elsewhere: it follows the parent links while the worker runs, remembers (pid, start time) and looks
  again right before each signal. A
  process that left the family between two looks is missed, so the result is never "confirmed".

Run as a script this file is the owner. It is started with `python -I`, so it imports only the standard
library and nothing from ajx."""

import errno
import json
import os
import secrets
import select
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ASK_SECONDS = 1.0    # from TERM to KILL; ends as soon as nothing is left
FORCE_SECONDS = 3.0  # how long the owner goes on with KILL before it says what is left
IDLE_SECONDS = 10.0  # an owner that is never told to start the worker ends by itself
_OWNERS = {}         # launch record -> the owner process this ajx started, until it is collected
FOLLOW = False       # tests: behave as on a system without a child subreaper


class WorkerStopError(RuntimeError):
    """The worker is not confirmed stopped; nothing was signalled without proof."""


def _write_json(path, value):
    """A whole file or none, on disk before it counts."""
    folder = os.path.dirname(path)
    handle, tmp = tempfile.mkstemp(dir=folder, prefix=".process-")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as fh:
            fh.write(json.dumps(value) + "\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except FileNotFoundError:
            pass
        raise


def _stamp():
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(now := time.time())) + f".{int(now * 1000) % 1000:03d}Z"


# ------------------------------------------------------------------ which processes there are


def _proc_table():
    """{pid: (parent, group, state)} from /proc, or None where /proc does not show this process."""
    try:
        if os.readlink("/proc/self") != str(os.getpid()):
            return None  # another pid namespace's /proc
        names = os.listdir("/proc")
    except OSError:
        return None
    table = {}
    for name in names:
        if name.isdigit():
            try:
                with open(f"/proc/{name}/stat", "rb") as fh:
                    fields = fh.read().rpartition(b")")[2].split()
                table[int(name)] = (int(fields[1]), int(fields[2]), fields[0].decode())
            except (OSError, IndexError, ValueError):
                continue  # it ended meanwhile
    return table


def _ps_table():
    """{pid: (parent, group, state, start time)} from ps; the ps process itself is left out."""
    ps = subprocess.Popen(["/bin/ps", "-axo", "pid=,ppid=,pgid=,stat=,lstart="], stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          env={"PATH": "/usr/bin:/bin", "LC_ALL": "C"},
                          start_new_session=True)  # a worker's `kill 0` must not hit it
    try:
        out = ps.communicate(timeout=5)[0].decode("utf-8", "replace")
    except BaseException:
        ps.kill()
        ps.wait()
        raise
    if ps.returncode:
        raise OSError("ps failed")
    table = {}
    for line in out.splitlines():
        fields = line.split(None, 4)
        if len(fields) == 5 and all(f.isdigit() for f in fields[:3]) and int(fields[0]) != ps.pid:
            table[int(fields[0])] = (int(fields[1]), int(fields[2]), fields[3], fields[4].strip())
    return table


def group_active(group):
    """Whether a process that can still act is in the group. An inventory that fails raises: it is
    never proof that a group ended."""
    if group <= 1:
        raise WorkerStopError("invalid recorded process group")
    table = _proc_table()
    if table is None and sys.platform.startswith("linux"):  # ps would show another pid namespace
        try:
            os.killpg(group, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            pass
        return True
    if table is None:
        try:
            table = _ps_table()
        except (OSError, subprocess.SubprocessError) as exc:
            raise WorkerStopError(f"cannot inspect recorded process group: {exc}") from None
    return any(row[1] == group and row[2][:1] not in "ZX" for row in table.values())


# ------------------------------------------------------------------ the owner process


def _signal(send, number, signum):
    try:
        send(number, signum)
    except (ProcessLookupError, PermissionError):
        pass


def _become_subreaper():
    if FOLLOW or not sys.platform.startswith("linux") or _proc_table() is None:
        return False
    try:
        import ctypes
        prctl = ctypes.CDLL(None, use_errno=True).prctl
        return prctl(36, ctypes.c_ulong(1), ctypes.c_ulong(0), ctypes.c_ulong(0), ctypes.c_ulong(0)) == 0
    except (ImportError, OSError, AttributeError):
        return False


class _Family:
    """Everything the worker started. One thread only: nothing collects a child while a signal is sent."""

    def __init__(self):
        self.me = os.getpid()
        self.whole = _become_subreaper()
        self.worker = None      # pid of the worker until it is collected
        self.code = None        # its exit code after that
        self.left = []          # what the last stop could not end
        self.known = {}         # without a subreaper: pid -> start time
        self.groups = {}        # group a known process led -> that leader's start time
        # Linux without a /proc of its own: ps would show another pid namespace. Only the owner's group then.
        self.blind = not self.whole and sys.platform.startswith("linux") and _proc_table() is None
        self.forks = None
        self.watched = set()
        self.next_look = 0.0
        if not self.whole and hasattr(select, "kqueue"):
            self.forks = select.kqueue()

    def _collected(self, pid, status):
        if pid == self.worker:
            self.worker, self.code = None, os.waitstatus_to_exitcode(status)

    def collect(self):
        """Take in every child that ended. True when the kernel says there is no child at all."""
        while True:
            if not self.whole and self.worker is None:
                return True
            try:
                pid, status = os.waitpid(-1 if self.whole else self.worker, os.WNOHANG)
            except ChildProcessError:
                return True
            if pid == 0:
                return False
            self._collected(pid, status)

    # -------------------------------------------------- with a subreaper

    def _children(self):
        return [pid for pid, row in (_proc_table() or {}).items() if row[0] == self.me]

    def _uncollected(self, pid):
        """The kernel's own word that `pid` is a child of the owner, alive or ended: it cannot be reused."""
        try:
            os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            return True
        except ChildProcessError:
            return False

    def _end_children(self):
        begun, asked = time.monotonic(), set()
        _signal(os.killpg, self.me, signal.SIGTERM)  # the owner itself does not end on TERM
        while True:
            force = time.monotonic() >= begun + ASK_SECONDS
            children = [pid for pid in self._children() if self._uncollected(pid)]
            for pid in children:
                group = os.getpgid(pid)
                if force:
                    # KILL first, whatever its state: one whose main thread ended looks ended and still runs.
                    # Then its group, all at once: a child that forks and ends faster than one look cannot
                    # outrun that. The number is held by the uncollected child.
                    _signal(os.kill, pid, signal.SIGKILL)
                    if group not in (self.me, 0, 1):
                        _signal(os.killpg, group, signal.SIGKILL)
                elif pid not in asked:
                    asked.add(pid)
                    if group == pid:  # TERM once each: some programs read a second one as "quit now"
                        _signal(os.killpg, pid, signal.SIGTERM)
                    elif group != self.me:
                        _signal(os.kill, pid, signal.SIGTERM)
            if self.collect():
                return []
            if time.monotonic() >= begun + ASK_SECONDS + FORCE_SECONDS:
                return sorted(filter(self._uncollected, self._children())) or [0]  # 0: one we cannot see
            time.sleep(0.002 if force else 0.01)

    # -------------------------------------------------- without one

    def look(self):
        """Bring `known` up to date and return {pid: group} of the live descendants."""
        table = _ps_table()
        live = {pid: row for pid, row in table.items() if row[2][:1] != "Z" and pid != self.me}
        known = {pid: start for pid, start in self.known.items() if pid in live and live[pid][3] == start}
        used = {row[1] for row in live.values()}
        groups = {}
        for group, start in self.groups.items():
            leader = table.get(group)
            if group in used and (leader is None or leader[3] == start):
                groups[group] = start
        found = True
        while found:
            found = False
            for pid, (parent, group, _, start) in live.items():
                if pid not in known and (parent == self.me or parent in known or group == self.me or group in groups):
                    known[pid], found = start, True
                if pid in known and group == pid and group not in groups:
                    groups[group], found = start, True
        self.known, self.groups = known, groups
        if self.forks is not None:
            self.watched &= set(known)
            for pid in set(known) - self.watched:
                try:
                    self.forks.control([select.kevent(pid, select.KQ_FILTER_PROC, select.KQ_EV_ADD | select.KQ_EV_CLEAR,
                                                      select.KQ_NOTE_FORK)], 0, 0)
                    self.watched.add(pid)
                except OSError:
                    pass  # it ended meanwhile
        return {pid: live[pid][1] for pid in known}

    def follow(self, forked):
        """One look when a known process forked, or when the last one is old."""
        if self.whole or self.blind or time.monotonic() < self.next_look and not forked:
            return
        try:
            self.look()
        except (OSError, subprocess.SubprocessError):
            pass  # the next look may work; the result is never "confirmed" here
        self.next_look = time.monotonic() + (2.0 if self.forks is not None else 0.5)

    def _end_known(self):
        begun, asked = time.monotonic(), set()
        _signal(os.killpg, self.me, signal.SIGTERM)
        while True:
            self.collect()
            force = time.monotonic() >= begun + ASK_SECONDS
            try:
                live = self.look()  # a fresh look before every signal: same pid, same start time
            except (OSError, subprocess.SubprocessError):
                if time.monotonic() >= begun + ASK_SECONDS + FORCE_SECONDS:
                    raise
                time.sleep(0.05)
                continue
            if not live:
                return []
            if time.monotonic() >= begun + ASK_SECONDS + FORCE_SECONDS:
                return sorted(live)
            for pid, group in live.items():
                if force or pid not in asked:
                    if force or group != self.me:
                        _signal(os.kill, pid, signal.SIGKILL if force else signal.SIGTERM)
                    asked.add(pid)
            time.sleep(0.02)

    def end(self):
        """End every descendant. What cannot be ended is kept in `left`."""
        try:
            if self.blind:
                _signal(os.killpg, self.me, signal.SIGTERM)
                time.sleep(ASK_SECONDS)
                raise OSError("no process list")
            self.left = self._end_children() if self.whole else self._end_known()
        except (OSError, subprocess.SubprocessError):  # no way to look: end the owner's own group, itself included
            os.killpg(self.me, signal.SIGKILL)
        return not self.left


def _serve(spec):
    decode = lambda text: text.encode("latin-1")  # noqa: E731  (bytes as ajx had them, whatever the locale)
    argv = [decode(a) for a in spec["argv"]]
    env = {decode(k): decode(v) for k, v in spec["env"].items()}
    control = os.path.dirname(spec["socket"])
    globals()["FOLLOW"] = bool(spec.get("follow"))
    wake_read, wake_write = os.pipe()
    os.set_blocking(wake_read, False)
    os.set_blocking(wake_write, False)
    signal.set_wakeup_fd(wake_write, warn_on_full_buffer=False)
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGQUIT, signal.SIGUSR1, signal.SIGUSR2,
                   signal.SIGCHLD):
        # The owner must outlive what is sent to its group (a worker's `kill 0`, its own TERM). An ignored
        # signal stays ignored, also for the worker.
        if signal.getsignal(signum) is not signal.SIG_IGN or signum == signal.SIGCHLD:
            signal.signal(signum, lambda *_: None)
    family = _Family()
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    server.bind(spec["socket"])
    server.listen(8)
    started_at, proc, reported, began = None, None, False, time.monotonic()
    unwritten = None  # the worker's result until it is on disk: a full disk must not end the owner

    def result(**fields):
        return {"started_at": started_at, "stopped_at": _stamp(), "worker_pid": 0, **fields}

    while True:
        watch = [server, wake_read] + ([family.forks] if family.forks is not None else [])
        ready = select.select(watch, [], [], 0.2)[0]
        if wake_read in ready:
            try:
                os.read(wake_read, 4096)
            except BlockingIOError:
                pass
        if proc is not None:
            family.collect()
            if family.code is not None and not reported:
                reported = True
                unwritten = result(exit_code=family.code, worker_pid=proc.pid)
            forked = family.forks is not None and family.forks in ready and bool(family.forks.control(None, 64, 0))
            family.follow(forked)
            if forked:
                time.sleep(0.05)  # a build forks a lot: look at most about ten times a second
        elif started_at is None and time.monotonic() > began + IDLE_SECONDS:
            return  # ajx went away before it let the worker start
        if unwritten:
            try:
                _write_json(os.path.join(control, "result.json"), unwritten)
                unwritten = None
            except OSError:
                pass  # tried again at the next turn
        if server not in ready:
            continue
        client, _ = server.accept()
        with client:
            client.settimeout(2)
            reply, action = {"pid": family.me}, None
            try:
                request = json.loads(client.makefile("rb").readline(65536))
                if not isinstance(request, dict) or not secrets.compare_digest(str(request.get("token")), spec["token"]):
                    raise ValueError
                action = request.get("action")
            except (OSError, ValueError, TypeError):
                reply["error"] = "worker control identity rejected"
            else:
                if action not in ("status", "start", "stop"):
                    reply["error"] = "unknown worker control action"
                elif family.left:
                    reply["left"] = family.left
            if action == "start" and started_at is None:
                started_at = _stamp()
                try:
                    proc = subprocess.Popen(argv, env=env)
                    family.worker = proc.pid
                    family.next_look = 0.0
                except (OSError, ValueError) as exc:
                    unwritten = result(exit_code=-1, error=f"{type(exc).__name__}: {exc}", errno=getattr(exc, "errno", None))
                quiet = os.open(os.devnull, os.O_RDWR)  # the owner must not hold the worker's output open
                for fd in (0, 1, 2):
                    os.dup2(quiet, fd)
                os.close(quiet)
            try:
                client.sendall(json.dumps(reply).encode() + b"\n")
            except OSError:
                pass
        if action == "stop" and family.end():
            try:
                _write_json(os.path.join(control, "ended.json"), {"descendants": "none" if family.whole else "unproven"})
            except OSError:
                pass  # ajx then says "not proven"
            return


# ------------------------------------------------------------------ the side of ajx


def _call(record, action, deadline):
    """One message to the owner. OSError or ValueError: not reached. WorkerStopError: it is not ours."""
    left = deadline - time.monotonic()
    if left <= 0:
        raise TimeoutError
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(min(left, 2))
        client.connect(record["socket"])
        client.sendall(json.dumps({"token": record["token"], "action": action}).encode() + b"\n")
        reply = json.loads(client.makefile("rb").readline(65536))
    if not isinstance(reply, dict) or reply.get("error"):
        raise WorkerStopError(reply.get("error") if isinstance(reply, dict) else "worker control identity rejected")
    if not isinstance(reply.get("pid"), int) or reply["pid"] <= 1 or record["pid"] not in (0, reply["pid"]):
        raise WorkerStopError("worker control identity does not match its launch record")
    return reply


def _read_record(path):
    try:
        record = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        raise WorkerStopError(f"cannot read worker launch identity: {exc}") from None
    if (not isinstance(record, dict) or record.get("version") != 1 or not isinstance(record.get("pid"), int)
            or record["pid"] < 0 or record["pid"] == 1
            or not isinstance(record.get("token"), str) or len(record["token"]) != 64
            or not isinstance(record.get("socket"), str) or os.path.basename(record["socket"]) != "control.sock"):
        raise WorkerStopError("invalid worker launch identity")
    return record


def _remove_control(record):
    """Remove the owner's private folder: only its own files, only when the folder is ours."""
    folder = os.path.dirname(record["socket"])
    if not os.path.basename(folder).startswith(".ajx-worker-"):
        return
    try:
        fd = os.open(folder, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError:
        return
    try:
        info = os.fstat(fd)
        if info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) != 0o700:
            return
        for name, kind in (("control.sock", stat.S_ISSOCK), ("result.json", stat.S_ISREG), ("ended.json", stat.S_ISREG)):
            try:
                found = os.stat(name, dir_fd=fd, follow_symlinks=False)
                if kind(found.st_mode) and found.st_uid == os.geteuid():
                    os.unlink(name, dir_fd=fd)
            except OSError:
                pass
        os.rmdir(folder)  # not recursive: nothing foreign can go with it
    except OSError:
        pass
    finally:
        os.close(fd)


def _way_out(path, when):
    return f'{when} (a restart, a new container), set "stopped" to true in {path} and run again'


def stop_recorded(path):
    """Ask the recorded owner to end the worker and everything it started, and wait until that is done.

    Returns True when the system itself says that nothing is left, False when ajx can only say that the
    worker's own group ended. Raises WorkerStopError when it may still run; nothing was signalled then
    that is not surely the worker's."""
    record = _read_record(path)
    if record.get("stopped") is True:
        return record.get("descendants") == "none"
    host = socket.gethostname()
    if not host or record.get("host") != host:
        try:  # a machine can get a new name: an owner that answers with our token is here all the same
            _call(record, "status", time.monotonic() + 2)
        except (OSError, ValueError, WorkerStopError):
            raise WorkerStopError("worker launch host is missing or differs from this host; cleanup is unconfirmed. "
                                  f"{_way_out(path, 'If that machine or container is gone')}") from None
    deadline = time.monotonic() + 5  # a fresh owner needs a moment before it listens
    reached = asked = False
    while True:
        if not asked:
            try:
                reply = _call(record, "status", deadline)
                reached = True
                if record["pid"] == 0:
                    record["pid"] = reply["pid"]
                    _write_json(path, record)  # kept first: this ajx can die too
                _call(record, "stop", deadline)
                asked, deadline = True, time.monotonic() + ASK_SECONDS + FORCE_SECONDS + 4
            except (OSError, ValueError):
                pass
        if str(path) in _OWNERS:
            _OWNERS[str(path)].poll()  # collected, so that an ended owner does not look like a live group
        if record["pid"] > 1 and not group_active(record["pid"]):
            ended = {}
            if reached:
                try:
                    ended = json.loads(Path(record["socket"]).with_name("ended.json").read_text(encoding="utf-8"))
                except (OSError, ValueError):
                    pass  # the owner was killed, or is an older one
            record.update(stopped=True, descendants="none" if ended.get("descendants") == "none" else "unproven")
            _write_json(path, record)
            owner = _OWNERS.pop(str(path), None)
            if owner:
                owner.wait()  # its group has no live member: this only collects it
            if reached:
                _remove_control(record)
            return record["descendants"] == "none"
        if time.monotonic() > deadline:
            if record["pid"] <= 1:
                # The start is granted only after the pid is on record: this worker never ran, and an owner
                # without a grant ends by itself.
                record.update(stopped=True, descendants="none")
                _write_json(path, record)
                return True
            if not asked:
                raise WorkerStopError("worker owner is unreachable and its group is still active; no process was "
                                      f"signaled. {_way_out(path, 'If pid %d is not the worker' % record['pid'])}")
            try:
                left = [pid for pid in _call(record, "status", time.monotonic() + 2).get("left") or [] if pid]
            except (OSError, ValueError, WorkerStopError):
                left = []
            raise WorkerStopError("worker process group did not stop; cleanup is unconfirmed"
                                  + (f" (still running: pid {', '.join(map(str, left))})" if left else ""))
        time.sleep(0.025)


class OwnedWorker:
    """A worker started through an owner, for run_streaming."""

    def __init__(self, path, argv, cwd, env, stdin, stdout, stderr):
        self.path = str(path)
        if os.path.lexists(self.path):
            raise WorkerStopError("refusing to replace an existing worker launch record")
        self.folder = tempfile.mkdtemp(prefix=".ajx-worker-")
        if len(os.fsencode(os.path.join(self.folder, "control.sock"))) >= 104:  # the limit on macOS
            os.rmdir(self.folder)
            self.folder = tempfile.mkdtemp(prefix=".ajx-worker-", dir="/tmp")
        self.record = {"version": 1, "pid": 0, "host": socket.gethostname(), "token": secrets.token_hex(32),
                       "socket": os.path.join(self.folder, "control.sock"), "stopped": False}
        self.worker_pid = 0
        launched = False
        read_fd, write_fd = os.pipe()
        try:
            _write_json(self.path, self.record)
            encode = lambda value: os.fsencode(value).decode("latin-1")  # noqa: E731
            spec = json.dumps({"argv": [encode(a) for a in argv], "socket": self.record["socket"],
                               "token": self.record["token"], "follow": FOLLOW,
                               "env": {encode(k): encode(v) for k, v in (os.environ if env is None else env).items()}})
            self.owner = subprocess.Popen(
                [sys.executable or "python3", "-I", "-S", os.path.abspath(__file__), str(read_fd)], cwd=str(cwd),
                stdin=stdin, stdout=stdout, stderr=stderr, pass_fds=(read_fd,), start_new_session=True)
            launched = True
            _OWNERS[self.path] = self.owner  # it outlives this object: servers stay up for the checks
            self.pid = self.record["pid"] = self.owner.pid
            os.close(read_fd)
            read_fd = None
            _write_json(self.path, self.record)
            with os.fdopen(write_fd, "wb") as fh:
                write_fd = None
                fh.write(spec.encode())
            deadline = time.monotonic() + 10
            while True:  # the worker starts only now that its owner is on record
                try:
                    _call(self.record, "start", deadline)
                    break
                except (OSError, ValueError):
                    if self.owner.poll() is not None or time.monotonic() > deadline:
                        raise WorkerStopError("worker owner did not start") from None
                    time.sleep(0.01)
        except BaseException:
            if launched:
                try:
                    self.stop()
                except WorkerStopError:
                    pass  # the first problem counts; the record stays, and the runner tries again
            else:
                self.record.update(stopped=True, descendants="none")  # nothing was started
                try:
                    _write_json(self.path, self.record)
                finally:
                    shutil.rmtree(self.folder, ignore_errors=True)
            raise
        finally:
            for fd in (read_fd, write_fd):
                if fd is not None:
                    try:
                        os.close(fd)
                    except OSError:
                        pass

    def result(self):
        """What the owner wrote when the worker ended, or None while it runs."""
        try:
            done = json.loads(Path(self.folder, "result.json").read_text(encoding="utf-8"))
        except FileNotFoundError:
            if self.owner.poll() is not None and not os.path.exists(os.path.join(self.folder, "result.json")):
                raise WorkerStopError("worker owner exited before reporting the task result") from None
            return None
        if done.get("error"):
            code = done.get("errno")
            raise OSError(code, os.strerror(code), done["error"]) if code else RuntimeError(done["error"])
        self.worker_pid = done["worker_pid"]
        return done

    def stop(self):
        return stop_recorded(self.path)


if __name__ == "__main__":
    with os.fdopen(int(sys.argv[1]), "rb") as _launch:
        _spec = _launch.read()
    if _spec:  # empty: ajx went away before it said what to start
        _serve(json.loads(_spec))
