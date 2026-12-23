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
- Elsewhere (macOS): it signals its own process group and nothing else. While the worker runs it looks,
  reading only, who else descends from it, and names those that still run at the end. It can miss one, so
  the result is never "confirmed".

Every signal of the owner goes through _Family.signal.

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
import struct
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ASK_SECONDS = 1.0    # from TERM to KILL; ends as soon as nothing is left
FORCE_SECONDS = 3.0  # how long the owner goes on with KILL before it says what is left
IDLE_SECONDS = 10.0  # an owner that is never told to start the worker ends by itself
LIMIT_ASK_SECONDS = 5.0  # the same at the time limit: an agent may still save its session
_OWNERS = {}         # control socket -> the _Owner this ajx started, until it is collected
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


def collect(process):
    """Wait for an ended or killed child and return its exit code, for a clean-up after a stop.

    Not process.wait(): a Ctrl-C that lands inside subprocess just after that took its lock leaves the lock
    taken, and the next wait() hangs for ever. Only for a child that no other thread waits for."""
    while process.returncode is None:
        try:
            pid, status = os.waitpid(process.pid, os.WNOHANG)
        except ChildProcessError:  # collected in the moment of the stop: its code is lost, as in subprocess
            process.returncode = 0
            break
        if pid:
            process.returncode = os.waitstatus_to_exitcode(status)
        else:
            time.sleep(0.005)
    return process.returncode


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
    """{pid: (parent, group, state)} from ps; the ps process itself is left out."""
    ps = subprocess.Popen(["/bin/ps", "-axo", "pid=,ppid=,pgid=,stat="], stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          env={"PATH": "/usr/bin:/bin", "LC_ALL": "C"},
                          start_new_session=True)  # a worker's `kill 0` must not hit it
    try:
        out = ps.communicate(timeout=5)[0].decode("utf-8", "replace")
    except BaseException:
        ps.kill()
        collect(ps)
        raise
    if ps.returncode:
        raise OSError("ps failed")
    table = {}
    for line in out.splitlines():
        fields = line.split()
        if len(fields) == 4 and all(f.isdigit() for f in fields[:3]) and int(fields[0]) != ps.pid:
            table[int(fields[0])] = (int(fields[1]), int(fields[2]), fields[3])
    return table


_libproc = None


def _relative(pid):
    """(unique number, that of the process that started it), or None when it ended or is another user's."""
    global _libproc
    if sys.platform == "darwin":
        import ctypes
        if _libproc is None:
            _libproc = ctypes.CDLL(None)
            _libproc.proc_pidinfo.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_uint64, ctypes.c_void_p, ctypes.c_int]
            _libproc.info = ctypes.create_string_buffer(56)  # struct proc_uniqidentifierinfo
        if _libproc.proc_pidinfo(pid, 17, 0, _libproc.info, 56) != 56:
            return None
        return struct.unpack_from("<16xQQ", _libproc.info)
    try:  # Linux, in tests only: start time and pid stand in for the unique number; see _relatives
        with open(f"/proc/{pid}/stat", "rb") as fh:
            fields = fh.read().rpartition(b")")[2].split()
        return (int(fields[19]) << 22 | pid, int(fields[1])) if fields[0] not in (b"Z", b"X") else None
    except (OSError, IndexError, ValueError):
        return None


def process_start(pid):
    """When a process started: a text that no later process with its pid has, and the time in seconds. ("", 0) when
    that cannot be told. The Go CLI writes the same text (ProcessStart in internal/util/family_*.go)."""
    if sys.platform == "darwin":
        import ctypes
        _relative(pid)  # makes _libproc ready
        info = ctypes.create_string_buffer(136)  # struct proc_bsdinfo, which another user's process hides
        if _libproc.proc_pidinfo(pid, 3, 0, info, 136) != 136:
            return "", 0
        sec, usec = struct.unpack_from("<QQ", info, 120)  # pbi_start_tvsec, pbi_start_tvusec
        return f"{sec}.{usec:06d}", sec + usec / 1e6
    try:
        if os.readlink("/proc/self") != str(os.getpid()):
            return "", 0  # another pid namespace's /proc
        with open(f"/proc/{pid}/stat", "rb") as fh:
            ticks = int(fh.read().rpartition(b")")[2].split()[19])
        with open("/proc/stat", "rb") as fh:
            booted = next((int(line.split()[1]) for line in fh if line.startswith(b"btime ")), 0)
    except (OSError, IndexError, ValueError):
        return "", 0
    try:
        boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()  # the ticks count from the machine's start
    except OSError:
        boot = ""
    return f"{boot}:{ticks}", booted + ticks // 100  # 100 a second in /proc on every Linux


def _relatives():
    """{pid: (unique number, that of the process that started it)}, or None where that cannot be known."""
    if sys.platform == "darwin":
        import ctypes
        _relative(os.getpid())
        size = 8192
        while True:
            pids = (ctypes.c_int * size)()
            count = _libproc.proc_listallpids(pids, ctypes.sizeof(pids))
            if count < size:
                break
            size *= 2
        return {pid: found for pid in pids[:max(count, 0)] if (found := _relative(pid))} or None
    if _proc_table() is None:
        return None
    found = {int(name): row for name in os.listdir("/proc") if name.isdigit() and (row := _relative(int(name)))}
    return {pid: (own, found.get(parent, (0,))[0]) for pid, (own, parent) in found.items()}


def _owner_active(record):
    """Whether a process of the owner's group can still act. No new process gets a number that a living group has, so
    a stranger with the owner's pid (after a restart of the machine or the container) shows that all of it ended."""
    now = process_start(record["pid"])[0]
    if record.get("started") and now and now != record["started"]:
        return False
    return group_active(record["pid"])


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


_send = os.kill  # tests put a recorder here


def _above(pid):
    """`pid` and every process above it, with the groups they are in: never to be signalled."""
    table, pids, groups = _proc_table() or {}, set(), set()
    while pid > 1 and pid not in pids:
        pids.add(pid)
        try:
            groups.add(os.getpgid(pid))
        except OSError:
            pass
        pid = table.get(pid, (0,))[0]
    return pids, groups


def _name(pid):
    """"12 (node)". The program's name only: arguments can hold a secret. The system is asked and not ps: that is
    born in the owner's group, and a worker that signals its group without pause ends it at once."""
    name = "".join(c for c in _program(pid).decode("utf-8", "replace") if c.isprintable())[:40]
    return f"{pid} ({name})" if name else str(pid)


def _program(pid):
    if sys.platform == "darwin":
        import ctypes
        _relative(pid)  # makes _libproc ready
        # pbi_name of struct proc_bsdinfo, or for another user's process pbsi_comm of struct proc_bsdshortinfo.
        for flavor, size, start, end in ((3, 136, 64, 96), (13, 64, 16, 32)):
            info = ctypes.create_string_buffer(size)
            if _libproc.proc_pidinfo(pid, flavor, 0, info, size) == size and (name := info.raw[start:end].partition(b"\0")[0]):
                return name
        return b""
    try:  # Linux, in tests only
        return Path(f"/proc/{pid}/comm").read_bytes().strip()
    except OSError:
        return b""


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
        self.pipes = []         # what a left server writes to, handed over by ajx
        self.running = []       # without a subreaper: what still runs outside the owner's group, by name
        self.force_group = False  # the group is to get KILL, the owner with it, once its last word is said
        self.above, self.above_groups = _above(os.getppid())  # ajx, the shell it runs in, and so on
        # Without a subreaper: the unique numbers of the owner and of all descendants ever seen, and the
        # sessions that one of them leads or led, with a live member at every look since.
        self.kin, self.sessions = set(), {self.me}
        self.blind = not self.whole  # no way to look either
        self.own = 0
        if not self.whole and (everyone := _relatives()):
            me, parent = everyone.get(self.me), everyone.get(os.getppid())
            # The numbers are trusted only when they name what is known: our parent.
            if me and parent and me[0] > parent[0] > 0 and me[1] == parent[0]:
                self.blind, self.own = False, me[0]  # every descendant has a higher number than the owner
                self.kin.add(me[0])
        self.forks = None
        self.watched = set()
        self.unseen = False     # a new watch was set after the last look: what it forked before is not seen yet
        self.next_look = 0.0
        self.spare, self.last_look = 0.0, time.monotonic()
        if not self.blind and not self.whole and hasattr(select, "kqueue"):
            self.forks = select.kqueue()

    def drain(self, ready):
        self.pipes = [fd for fd in self.pipes if fd not in ready or not _drained(fd)]

    def pause(self, seconds):
        """Sleep, but read on: a server that is told to end can have much to say before it does."""
        end = time.monotonic() + seconds
        while (left := end - time.monotonic()) > 0:
            self.drain(select.select(self.pipes, [], [], left)[0])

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

    def signal(self, child, signum, group=False):
        """The one place that sends a signal. Allowed is the owner's own group, and, where the kernel keeps
        the family together, a child of the owner that is not collected yet, or that child's group. The
        kernel itself is asked whether it is one. Everything else is refused: 0, 1, a negative number, the
        owner alone, ajx and all above it. Returns the number it went to, or None."""
        if type(child) is not int or child <= 1 or child in self.above or child == os.getppid():
            return None
        if child == self.me:
            if not group or os.getpgrp() != self.me:  # a group this process does not lead is not its own
                return None
            target = -self.me
        else:
            if not self.whole or not self._uncollected(child):
                return None
            target = child
            if group:
                try:
                    number = os.getpgid(child)
                except OSError:
                    return None
                # A number is safe while its holder cannot let go of it: a leader's own pid, or the group of a
                # child that ended and is not collected. A live child could leave its group right now, and
                # the number could go to a stranger before the signal.
                if number <= 1 or number == self.me or number in self.above_groups \
                        or number != child and not self._ended(child):
                    return None
                target = -number
        try:
            _send(target, signum)
        except (ProcessLookupError, PermissionError):
            pass
        return target

    # -------------------------------------------------- with a subreaper

    def _children(self):
        return [pid for pid, row in (_proc_table() or {}).items() if row[0] == self.me]

    def _uncollected(self, pid):
        """The kernel's own word that `pid` is a child of the owner, alive or ended: it cannot be reused."""
        try:
            os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            return True
        except (OSError, OverflowError):  # not a child, or not a pid at all
            return False

    def _ended(self, pid):
        """An own child that ended and is not collected yet. It holds its pid and its group's number."""
        try:
            return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
        except (OSError, OverflowError):
            return False

    def _childless(self):
        """The kernel says that there is no child, alive or ended."""
        try:
            os.waitid(os.P_ALL, 0, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            return False
        except ChildProcessError:
            return True

    def _end_children(self, ask):
        begun, asked = time.monotonic(), set()
        self.signal(self.me, signal.SIGTERM, group=True)  # the owner itself does not end on TERM
        while True:
            force = time.monotonic() >= begun + ask
            for pid in self._children():
                if force:
                    # KILL by pid, whatever /proc says: one whose main thread ended looks ended and still runs.
                    # Once it has ended, its group, all at once, and only then collect it: a child that forks
                    # and ends faster than one look cannot outrun that.
                    self.signal(pid, signal.SIGKILL)
                    if self._ended(pid):
                        self.signal(pid, signal.SIGKILL, group=True)
                        self._collected(*os.waitpid(pid, 0))
                elif pid not in asked and self._uncollected(pid):
                    asked.add(pid)
                    group = os.getpgid(pid)
                    if group != self.me:  # TERM once each: some programs read a second one as "quit now"
                        self.signal(pid, signal.SIGTERM, group=group == pid)
            if self._childless() if force else self.collect():
                return []
            if time.monotonic() >= begun + ask + FORCE_SECONDS:
                return sorted(filter(self._uncollected, self._children())) or [0]  # 0: one we cannot see
            self.pause(0.002 if force else 0.01)

    # -------------------------------------------------- without one

    def look(self):
        """Bring `kin` up to date and return {pid: unique number} of the live descendants.

        One belongs to the family when it is younger than the owner and a member started it, or it is in a
        session a member leads or led. A session holds its number while it has a member, so one that was never
        seen empty is still the same one."""
        everyone = _relatives()
        if not everyone:
            raise OSError("no process list")
        everyone = {pid: row for pid, row in everyone.items() if pid > 1}
        # Not 0 above all: macOS lists the kernel as pid 0, and getsid(0) answers for the caller itself. That
        # once made the kernel, launchd and so every process a member of the family.
        if len({own for own, _ in everyone.values()}) != len(everyone):
            raise OSError("two processes with one unique number")
        session = {}
        for pid in everyone:
            try:
                session[pid] = os.getsid(pid)
            except OSError:
                session[pid] = 0
        used = set(session.values())
        self.sessions = {s for s in self.sessions if s in used and (s not in everyone or everyone[s][0] in self.kin)}
        found = True
        while found:
            found = False
            for pid, (own, parent) in everyone.items():
                if own <= self.own:  # older than the owner: never one of its own
                    continue
                if own not in self.kin and (parent in self.kin or session[pid] in self.sessions):
                    self.kin.add(own)
                    found = True
                if own in self.kin and session[pid] == pid and pid not in self.sessions:
                    self.sessions.add(pid)
                    found = True
        live = {pid: own for pid, (own, _) in everyone.items() if own in self.kin and pid != self.me}
        self.unseen = False
        if self.forks is not None:
            self.watched &= set(live.values())
            for pid, own in live.items():
                if own not in self.watched:
                    try:
                        self.forks.control([select.kevent(pid, select.KQ_FILTER_PROC,
                                                          select.KQ_EV_ADD | select.KQ_EV_CLEAR, select.KQ_NOTE_FORK)], 0, 0)
                        self.watched.add(own)
                        self.unseen = True
                    except OSError:
                        pass  # it ended meanwhile
        return live

    def check_worker(self):
        """The numbers must name our own child too, else follow nobody."""
        if not self.whole and not self.blind:
            everyone = _relatives() or {}
            found = everyone.get(self.worker)
            if found and not (found[0] > self.own and found[1] == self.own):
                self.blind = True

    def follow(self, forked):
        """One look when a known process forked, or when the last one is old."""
        if self.whole or self.blind or time.monotonic() < self.next_look and not forked:
            return
        began = time.monotonic()
        try:
            for _ in range(4):
                self.look()
                if not self.unseen:
                    break
        except OSError:
            pass  # the next look may work; the result is never "confirmed" here
        now = time.monotonic()
        self.next_look = now + (2.0 if self.forks is not None else 0.5)
        # In a fork storm (a build) looking may use a tenth of the time that passes.
        self.spare = min(0.1, self.spare + (began - self.last_look) / 10) - (now - began)
        self.last_look = began
        if self.spare < 0:
            time.sleep(min(0.05, -10 * self.spare))

    def _end_group(self, ask):
        """End the owner's own group; look who else of the family still runs, and signal nobody else."""
        begun, others = time.monotonic(), {}
        try:
            self.follow(True)  # first of all: a member is best known while its parent lives
        except OSError:
            pass
        self.signal(self.me, signal.SIGTERM, group=True)
        while True:
            self.collect()
            inside = None  # not known
            if not self.blind:
                try:
                    live, inside = self.look(), []
                    others = {}
                    for pid, own in live.items():
                        try:
                            (inside.append(pid) if os.getpgid(pid) == self.me else others.update({pid: own}))
                        except OSError:
                            pass  # it ended meanwhile
                except OSError:
                    pass
            if inside == [] or time.monotonic() >= begun + ask:
                break
            self.pause(0.02)
        self.running, self.force_group = [_name(pid) for pid in sorted(others)], inside != []

    def empty(self):
        """Whether the worker and all it started have ended by themselves."""
        try:
            return self.worker is None and (self.collect() if self.whole else not self.blind and not self.look())
        except OSError:
            return False

    def end(self, ask):
        """End every descendant that may be signalled. What a subreaper cannot end is kept in `left`."""
        if self.whole:
            self.left = self._end_children(ask)
        else:
            self._end_group(ask)
        return not self.left


def _take_over(hand):
    """The end of a worker's output that ajx hands over when the stage is over, or None when that ajx is gone.
    The owner reads it until no writer is left, and keeps nothing: so a server the worker left can go on
    writing, also when that ajx is gone."""
    try:
        got, fds, _, _ = socket.recv_fds(hand, 1, 1)
    except OSError:
        return None
    if not got:
        return None
    try:
        hand.sendall(b"k")
    except OSError:  # that ajx went away meanwhile; the pipe is here
        pass
    return fds


def _drained(fd):
    """Read what is there. True when no writer is left, and then fd is closed."""
    try:
        if os.read(fd, 65536):
            return False
    except BlockingIOError:  # ajx, which reads too, took it
        return False
    except OSError:
        pass
    os.close(fd)
    return True


def _listen(path):
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        server.bind(path)
        server.listen(8)
        return server
    except OSError:
        server.close()
        return None


def _own_folder(path):
    """Make the folder, or find it there, as this user's own."""
    try:
        os.makedirs(path, 0o700, exist_ok=True)
        info = os.lstat(path)
    except OSError:
        return False
    return stat.S_ISDIR(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o700 and info.st_uid == os.geteuid()


def _serve(spec, line, lines, hand):
    """`line` leads to the ajx that started this owner, `lines` reads it; the socket is for a later one.
    The worker may empty or fill the temporary folder, so nothing that ajx needs goes through a file."""
    decode = lambda text: text.encode("latin-1")  # noqa: E731  (bytes as ajx had them, whatever the locale)
    argv = [decode(a) for a in spec["argv"]]
    env = {decode(k): decode(v) for k, v in spec["env"].items()}
    control = os.path.dirname(spec["socket"])
    globals()["FOLLOW"] = bool(spec.get("follow"))
    wake_read, wake_write = os.pipe()
    os.set_blocking(wake_read, False)
    os.set_blocking(wake_write, False)
    signal.set_wakeup_fd(wake_write, warn_on_full_buffer=False)
    sent_to_group = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGQUIT, signal.SIGUSR1, signal.SIGUSR2, signal.SIGALRM)
    # Held back, for good: a worker that signals its group without pause would keep this process busy with
    # nothing but handlers. The worker gets the mask that ajx has.
    mask = signal.pthread_sigmask(signal.SIG_BLOCK, sent_to_group)
    for signum in (*sent_to_group, signal.SIGCHLD):
        # The owner must outlive what is sent to its group (a worker's `kill 0`, its own TERM). An ignored
        # signal stays ignored, also for the worker.
        if signal.getsignal(signum) is not signal.SIG_IGN or signum == signal.SIGCHLD:
            signal.signal(signum, lambda *_: None)
    family = _Family()
    server = _listen(spec["socket"])  # None: a worker beside this one removed the folder; the line leads here
    line.sendall(json.dumps({"pid": family.me}).encode() + b"\n")
    started_at, proc, result, began = None, None, None, time.monotonic()
    parent, next_check, next_look = os.getppid(), 0.0, 0.0

    def close_books():
        last = {"descendants": "none" if family.whole else "unproven", "left": family.running,
                "token": spec["token"]}
        try:
            if line:
                line.sendall(json.dumps(last).encode() + b"\n")
        except OSError:
            pass
        try:
            _write_json(os.path.join(control, "ended.json"), last)  # for an ajx that comes later
        except OSError:
            pass  # it then says "not proven"

    def ended(**fields):
        return {"started_at": started_at, "stopped_at": _stamp(), "worker_pid": 0, **fields}

    while True:
        watch = [wake_read] + [end for end in (server, line, hand, family.forks) if end is not None] + family.pipes
        ready = select.select(watch, [], [], 0.2)[0]
        if wake_read in ready:
            try:
                os.read(wake_read, 4096)
            except BlockingIOError:
                pass
        if hand in ready:
            more = _take_over(hand)
            if more is None:
                hand.close()
                hand = None
            family.pipes += more or []
        family.drain(ready)
        if proc is not None:
            family.collect()
            if family.code is not None and result is None:
                result = ended(exit_code=family.code, worker_pid=proc.pid)
            family.follow(family.forks is not None and family.forks in ready and bool(family.forks.control(None, 64, 0)))
        elif started_at is None and time.monotonic() > began + IDLE_SECONDS:
            return  # ajx went away before it let the worker start
        if result and os.getppid() != parent and time.monotonic() > next_check:
            next_check = time.monotonic() + 1
            # Without a subreaper one that still writes can be one the owner did not see.
            if family.empty() and (family.whole or not family.pipes):  # ajx is gone and so is everything it could ask for
                close_books()
                return
        if line is None and time.monotonic() > next_look:
            next_look = time.monotonic() + 0.5
            # From now on the socket is the only way here: put it back when the worker removed it.
            if not os.path.lexists(spec["socket"]) and _own_folder(control) and (again := _listen(spec["socket"])):
                if server:
                    server.close()
                server = again
                continue
        if line in ready:
            client, reader = line, lines
        elif server and server in ready:
            client = server.accept()[0]
            reader = client.makefile("rb")
        else:
            continue
        reply, action, ask = {"pid": family.me}, None, ASK_SECONDS
        try:
            client.settimeout(2)
            text = reader.readline(65536)
            if client is line and not text:  # that ajx is gone
                raise EOFError
            request = json.loads(text)
            if not isinstance(request, dict) or not secrets.compare_digest(str(request.get("token")), spec["token"]):
                raise ValueError
            action, ask = request.get("action"), min(float(request.get("ask") or ASK_SECONDS), LIMIT_ASK_SECONDS)
        except (OSError, EOFError, ValueError, TypeError) as exc:
            if client is line and not isinstance(exc, (ValueError, TypeError)):
                lines.close()
                line.close()
                line = None
                continue
            reply["error"] = "worker control identity rejected"
        else:
            if action not in ("status", "start", "stop"):
                reply["error"] = "unknown worker control action"
            if family.left:
                reply["left"] = family.left
        if action == "start" and started_at is None:
            started_at = _stamp()
            try:
                # (No other thread runs here, so preexec_fn is safe.)
                proc = subprocess.Popen(argv, env=env, preexec_fn=lambda: signal.pthread_sigmask(signal.SIG_SETMASK, mask))
                family.worker = proc.pid
                family.check_worker()
                family.next_look = 0.0
            except (OSError, ValueError) as exc:
                result = ended(exit_code=-1, error=f"{type(exc).__name__}: {exc}", errno=getattr(exc, "errno", None))
            quiet = os.open(os.devnull, os.O_RDWR)  # the owner must not hold the worker's output open
            for fd in (0, 1, 2):
                os.dup2(quiet, fd)
            os.close(quiet)
        if result:
            reply["result"] = result
        try:
            client.sendall(json.dumps(reply).encode() + b"\n")
        except OSError:
            pass
        if client is not line:
            reader.close()
            client.close()
        if action == "stop" and family.end(ask):
            close_books()
            if family.force_group:
                family.signal(family.me, signal.SIGKILL, group=True)
            return


# ------------------------------------------------------------------ the side of ajx


class _Owner:
    """The owner process this ajx started, with its own line to it."""

    def __init__(self, process, line):
        self.process, self.line, self.lines = process, line, line.makefile("rb")
        self.asked = False  # it was told to end: its next word is its last one, not an answer

    def close(self):
        if self.line:
            self.lines.close()
            self.line.close()
            self.line = None


def _call(record, action, deadline, ask=ASK_SECONDS, wait=2):
    """One message to the owner. OSError or ValueError: not reached. WorkerStopError: it is not ours."""
    left = deadline - time.monotonic()
    if left <= 0:
        raise TimeoutError
    message = json.dumps({"token": record["token"], "action": action, "ask": str(ask)}).encode() + b"\n"
    own = _OWNERS.get(record["socket"])
    if own and own.line:
        try:
            own.line.settimeout(min(left, wait))
            own.line.sendall(message)
            reply = json.loads(own.lines.readline())
        except BaseException:  # a late answer must not be read as the next one: the socket from now on
            own.close()
            raise
    else:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
            client.settimeout(min(left, 2))
            client.connect(record["socket"])
            client.sendall(message)
            reply = json.loads(client.makefile("rb").readline(65536))
    if not isinstance(reply, dict) or reply.get("error"):
        raise WorkerStopError(reply.get("error") if isinstance(reply, dict) else "worker control identity rejected")
    if not isinstance(reply.get("pid"), int) or reply["pid"] <= 1 or record["pid"] not in (0, reply["pid"]):
        raise WorkerStopError("worker control identity does not match its launch record")
    return reply


# The workers this process started, by the path of their record. The report folder, and the record in it, can be
# removed, renamed or replaced during a run (`git clean -fdx`): that must not make ajx forget its worker.
_LAUNCHES = {}


def launched(path):
    """Whether a worker was launched for this record."""
    return str(path) in _LAUNCHES or os.path.lexists(path)


def _load_record(path):
    """The record at path; the one in memory when the file is gone or belongs to another launch."""
    known = _LAUNCHES.get(str(path))
    try:
        record = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        if known:
            return dict(known)
        raise
    if known and not (isinstance(record, dict) and record.get("token") == known["token"]):
        return dict(known)
    return record


def _save_record(path, record):
    """For a worker of this process the memory counts: a file that cannot be written does not stop a stop."""
    known = _LAUNCHES.get(str(path))
    if not known or known["token"] != record["token"]:
        return _write_json(path, record)
    _LAUNCHES[str(path)] = dict(record)
    try:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        _write_json(path, record)
    except OSError:
        pass


def _read_record(path):
    try:
        record = _load_record(path)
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


def _last_word(record):
    """What the owner left in its folder when it ended, or None. The token shows that it was this owner."""
    try:
        ended = json.loads(Path(record["socket"]).with_name("ended.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None  # it runs, was killed, or is an older one
    return ended if isinstance(ended, dict) and ended.get("token") == record["token"] else None


def _close_record(record, ended):
    left = ended.get("left")
    record.update(stopped=True, descendants="none" if ended.get("descendants") == "none" else "unproven",
                  left=[str(one) for one in left] if isinstance(left, list) else [])


def unproven_reason(path):
    """What to say when the end of the whole family is not proven."""
    try:
        left = _load_record(path).get("left") or []
    except (OSError, ValueError, AttributeError):
        left = []
    if left:
        return ("the worker's process group has ended, but these processes that it started may still run: "
                f"{', '.join(left)}. ajx does not end them on this system: end them yourself if you do not need them. "
                "There may be others that ajx did not see")
    return ("the worker's process group has ended; ajx saw no other process of the worker, and cannot prove that "
            "there is none")


def _way_out(path, when):
    return f'{when} (a restart, a new container), set "stopped" to true in {path} and run again'


def stop_recorded(path, ask=ASK_SECONDS):
    """Ask the recorded owner to end the worker and everything it started, and wait until that is done.

    `ask` is the time from TERM to KILL. Returns True when the system itself says that nothing is left, False when ajx can only say that the
    worker's own group ended. Raises WorkerStopError when it may still run; nothing was signalled then
    that is not surely the worker's."""
    record = _read_record(path)
    if record.get("stopped") is True:
        return record.get("descendants") == "none"
    own = _OWNERS.get(record["socket"])
    if not own and (ended := _last_word(record)):  # whatever this machine is called now, or who has that pid
        _close_record(record, ended)
        _save_record(path, record)
        _remove_control(record)
        return record["descendants"] == "none"
    host = socket.gethostname()
    if not host or record.get("host") != host:
        try:  # a machine can get a new name: an owner that answers with our token is here all the same
            _call(record, "status", time.monotonic() + 2)
        except (OSError, ValueError, WorkerStopError):
            raise WorkerStopError("worker launch host is missing or differs from this host; cleanup is unconfirmed. "
                                  f"{_way_out(path, 'If that machine or container is gone')}") from None
    deadline = time.monotonic() + 5  # a fresh owner needs a moment before it listens
    reached = asked = False
    if own and own.asked:  # a Ctrl-C cut the first wait short; the owner went on
        reached = asked = True
        deadline += ask + FORCE_SECONDS
    while True:
        if not asked:
            try:
                reply = _call(record, "status", deadline)
                reached = True
                if record["pid"] == 0:
                    record["pid"] = reply["pid"]
                    _save_record(path, record)  # kept first: this ajx can die too
                _call(record, "stop", deadline, ask)
                if own:
                    own.asked = True
                asked, deadline = True, time.monotonic() + ask + FORCE_SECONDS + 4
            except (OSError, ValueError):
                pass
        if own:
            own.process.poll()  # collected, so that an ended owner does not look like a live group
        if record["pid"] > 1 and not _owner_active(record):
            ended = _last_word(record)
            if not ended and own and own.line:  # the worker emptied or filled the temporary folder
                try:
                    own.line.settimeout(1)
                    ended = json.loads(own.lines.readline())
                except (OSError, ValueError):
                    pass
            _close_record(record, ended or {})
            _save_record(path, record)
            if own:
                del _OWNERS[record["socket"]]
                collect(own.process)  # its group has no live member: this only collects it
                own.close()
            if reached or ended:
                _remove_control(record)
            return record["descendants"] == "none"
        if time.monotonic() > deadline:
            if record["pid"] <= 1:
                # The start is granted only after the pid is on record: this worker never ran, and an owner
                # without a grant ends by itself.
                record.update(stopped=True, descendants="none")
                _save_record(path, record)
                return True
            if not asked:
                raise WorkerStopError("worker owner is unreachable and its group is still active; no process was "
                                      f"signaled. {_way_out(path, 'If pid %d is not the worker' % record['pid'])}")
            if own:
                own.asked = False  # it stays reachable: the next stop asks again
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
        try:
            self.folder = tempfile.mkdtemp(prefix=".ajx-worker-")
            if len(os.fsencode(os.path.join(self.folder, "control.sock"))) >= 104:  # the limit on macOS
                os.rmdir(self.folder)
                self.folder = None
        except OSError:  # it is not there: a worker can remove it
            self.folder = None
        self.folder = self.folder or tempfile.mkdtemp(prefix=".ajx-worker-", dir="/tmp")
        self.record = {"version": 1, "pid": 0, "host": socket.gethostname(), "token": secrets.token_hex(32),
                       "socket": os.path.join(self.folder, "control.sock"), "stopped": False}
        self.worker_pid = 0
        own = None
        mine, its = socket.socketpair()
        try:
            self.hand, its_hand = socket.socketpair()
        except OSError:
            mine.close()
            its.close()
            raise
        try:
            _write_json(self.path, self.record)
            encode = lambda value: os.fsencode(value).decode("latin-1")  # noqa: E731
            spec = json.dumps({"argv": [encode(a) for a in argv], "socket": self.record["socket"],
                               "token": self.record["token"], "follow": FOLLOW,
                               "env": {encode(k): encode(v) for k, v in (os.environ if env is None else env).items()}})
            process = subprocess.Popen(
                [sys.executable or "python3", "-I", "-S", os.path.abspath(__file__), str(its.fileno()),
                 str(its_hand.fileno())], cwd=str(cwd),
                stdin=stdin, stdout=stdout, stderr=stderr, pass_fds=(its.fileno(), its_hand.fileno()), start_new_session=True)
            # It outlives this object: servers stay up for the checks.
            own = _OWNERS[self.record["socket"]] = _Owner(process, mine)
            self.pid = self.record["pid"] = process.pid
            self.record["started"] = process_start(process.pid)[0]
            _LAUNCHES[self.path] = dict(self.record)
            its.close()
            its_hand.close()
            _write_json(self.path, self.record)
            try:
                mine.settimeout(10)
                mine.sendall(spec.encode() + b"\n")
                json.loads(own.lines.readline())  # it listens now
                # The worker starts only now that its owner is on record.
                self.done = _call(self.record, "start", time.monotonic() + 10, wait=10).get("result")
            except (OSError, ValueError) as exc:
                raise WorkerStopError(f"worker owner did not start: {type(exc).__name__}") from None
        except BaseException:
            for end in (its, its_hand, self.hand):
                end.close()
            if own:
                try:
                    self.stop()
                except WorkerStopError:
                    pass  # the first problem counts; the record stays, and the runner tries again
            else:
                mine.close()
                self.record.update(stopped=True, descendants="none")  # nothing was started
                try:
                    _write_json(self.path, self.record)
                finally:
                    shutil.rmtree(self.folder, ignore_errors=True)
            raise

    def result(self):
        """How the worker ended, or None while it runs."""
        try:
            # An owner that ended is known at once. One that is only slow (a very busy machine) is waited for.
            done = self.done or _call(self.record, "status", time.monotonic() + 10, wait=10).get("result")
        except (OSError, ValueError):
            raise WorkerStopError("worker owner ended before it reported the task result") from None
        if done and done.get("error"):
            code = done.get("errno")
            raise OSError(code, os.strerror(code), done["error"]) if code else RuntimeError(done["error"])
        if done:
            self.worker_pid = done["worker_pid"]
        return done

    def read_on(self, outputs):
        """Give the read ends of `outputs` to the owner too: it reads on when this ajx is gone."""
        with self.hand:
            self.hand.settimeout(2)
            try:
                sent = 0
                for output in outputs:
                    with output.recording:
                        if output.fd >= 0:
                            socket.send_fds(self.hand, [b"r"], [output.fd])
                            sent += 1
                for _ in range(sent):
                    self.hand.recv(1)  # the owner holds it now, so this ajx may go
            except OSError:  # the owner is gone, or very slow; this ajx reads on
                pass

    def stop(self, ask=ASK_SECONDS):
        self.hand.close()
        return stop_recorded(self.path, ask)


if __name__ == "__main__":
    # They have the numbers they had in ajx, which can be too high for select(): take the lowest free ones.
    _line, _hand = (socket.socket(fileno=os.dup(int(n))) for n in sys.argv[1:3])
    for _n in sys.argv[1:3]:
        os.close(int(_n))
    _lines = _line.makefile("rb")
    _text = _lines.readline()
    if _text.endswith(b"\n"):  # else ajx went away before it said what to start
        _serve(json.loads(_text), _line, _lines, _hand)
