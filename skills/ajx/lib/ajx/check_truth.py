"""What makes a host check's answer say something else than it seems to: another attempt's server, git that starts
what a worker left in its repository or refuses to look, files that belong to another user. The Go CLI has the same
rules (internal/util/server_owner.go, internal/util/safe_git.go)."""
import ipaddress
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path

from . import worker_owner

# The variable ajx gives a trial's host checks, with the attempt's run token as its value. What a check starts
# inherits it, also in a session of its own, so ajx can tell whose it is and end it.
CHECK_MARK = "AJX_CHECK"
_CHECK_MARK = re.compile(rf"(?:^|[\x00 ]){CHECK_MARK}=([0-9A-Za-z_-]+)")
# What [[setup]] or [[preflight]] started has the run token only: a service that attempts may share on purpose.
_SETUP_MARK = re.compile(r"(?:^|[\x00 ])AJX_RUN_TOKEN=[0-9A-Za-z_-]+")
# Servers that came up during a check of an attempt and carry no mark (a program that rewrites its environment, as
# nginx does): the process's unique number -> the run folder.
_SEEN_SERVERS = {}


def _ask(*argv):
    try:
        return subprocess.run(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10,
                              env={"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL": "C"},
                              start_new_session=True).stdout.decode("utf-8", "replace")
    except (OSError, subprocess.SubprocessError):
        return ""


def _pids():
    try:
        return [int(name) for name in os.listdir("/proc") if name.isdigit()]
    except OSError:
        return []


def _plain(ip):
    ip = ipaddress.ip_address(ip.partition("%")[0])
    return getattr(ip, "ipv4_mapped", None) or ip


def _listeners(ip, port):
    """(pids, whether somebody listens). No pids when somebody does and not every one of them can be seen (another
    user's server, a container's). `ip` None: any address of this machine."""
    ip = _plain(ip) if ip else None
    if sys.platform == "darwin":  # lsof shows the person's own programs only
        exact, wild, pid = [], [], 0
        for line in _ask("/usr/sbin/lsof", "-nP", "-a", f"-iTCP:{port}", "-sTCP:LISTEN", "-Fpn").splitlines():
            if line[:1] == "p":
                pid = int(line[1:])
            elif line[:1] == "n" and pid:
                host = line[1:].rpartition(":")[0].strip("[]")
                try:
                    same = ip is None or _plain(host) == ip
                except ValueError:
                    same = False
                (exact if same else wild if host == "*" else []).append(pid)
        found = exact or wild
        return found, bool(found or ip)
    if not sys.platform.startswith("linux"):
        return [], bool(ip)
    exact, wild = set(), set()
    for name in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            rows = Path(name).read_text().splitlines()
        except OSError:
            continue
        for row in rows:
            fields = row.split()
            if len(fields) < 10 or fields[3] != "0A":  # LISTEN
                continue
            at, _, on = fields[1].partition(":")
            if int(on, 16) != port:
                continue
            raw = b"".join(int(at[i:i + 8], 16).to_bytes(4, sys.byteorder) for i in range(0, len(at), 8))
            addr = ipaddress.ip_address(raw)
            addr = getattr(addr, "ipv4_mapped", None) or addr
            if ip is None or addr == ip:
                exact.add(fields[9])
            elif addr.is_unspecified and (addr.version == ip.version or addr.version == 6):
                wild.add(fields[9])
    exact = exact or wild
    if not exact:
        return [], False
    pids, seen = [], set()
    for pid in _pids():
        try:
            opened = os.listdir(f"/proc/{pid}/fd")
        except OSError:
            continue  # another user's, or it ended
        for fd in opened:
            try:
                link = os.readlink(f"/proc/{pid}/fd/{fd}")
            except OSError:
                continue
            if link.startswith("socket:[") and link[8:-1] in exact:
                pids.append(pid)
                seen.add(link[8:-1])
                break
    return (pids if seen == exact else []), True


def _environ(pid):
    if sys.platform == "darwin":
        return _ask("/bin/ps", "-Eww", "-o", "command=", "-p", str(pid))
    try:
        return Path(f"/proc/{pid}/environ").read_bytes().decode("utf-8", "replace")
    except OSError:
        return ""


def _live_worker(path):
    """The pid of the owner process of a worker that still runs. A pid on disk can be anybody's by now: only its owner
    knows the token."""
    try:
        record = worker_owner._read_record(path)
        if record.get("stopped") or record["pid"] <= 1:
            return 0
        worker_owner._call(record, "status", time.monotonic() + 2, line=False)  # it can be another thread's attempt
        return record["pid"]
    except (OSError, ValueError, EOFError, worker_owner.WorkerStopError):
        return 0


def other_worker_lives(run_dir):
    """Another attempt of this output folder has a worker, or what it started, that still runs."""
    return any(_live_worker(path) for path in Path(run_dir).parent.glob("*/execute.process.json")
               if path.parent != Path(run_dir))


def _run_of_token(run_dir, token):
    for path in [Path(run_dir) / "state.json", *Path(run_dir).parent.glob("*/state.json")]:
        try:
            if json.loads(path.read_text(encoding="utf-8")).get("run_token") == token:
                return path.parent.name
        except (OSError, ValueError, AttributeError):
            continue
    return "*"  # none of them


def listeners(port):
    """The processes that listen on port, as far as ajx can see them."""
    return _listeners(None, port)[0]


def _identity(pid):
    found = worker_owner._relative(pid)
    return found[0] if found else None


def note_servers(run_dir, port, before):
    """Remember who came to listen on port during a check of run_dir; `before` listened when it began."""
    for pid in listeners(port):
        if pid not in before and (number := _identity(pid)) is not None:
            _SEEN_SERVERS.setdefault(number, Path(run_dir))


def server_owner(run_dir, ip, port):
    """(whose server listens on port, whether it is this attempt's, whether anything listens). Whose: "attempt a-r1",
    "another ajx run", or "" when ajx cannot tell. A service that [[setup]] started counts as nobody's: nothing listens,
    for this question. `ip` is the address that was reached, None for any of this machine."""
    run_dir = Path(run_dir)
    pids, listening = _listeners(ip, port)
    if not pids:
        return "", False, listening
    try:
        table = worker_owner._proc_table() or worker_owner._ps_table()
    except (OSError, subprocess.SubprocessError):
        table = {}
    recorded = {}
    for path in run_dir.parent.glob("*/execute.process.json"):
        try:
            record = json.loads(path.read_text(encoding="utf-8"))
            if not record.get("stopped") and record["pid"] > 1:
                recorded[record["pid"]] = path
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            continue
    found = ""
    for pid in pids:
        name, at, steps = "", pid, 0
        while at > 1 and not name and steps < 100:
            parent, group = table.get(at, (0, 0))[:2]
            for one in (at, group):
                if not name and one in recorded and _live_worker(recorded[one]) == one:
                    name = recorded[one].parent.name
            at, steps = parent, steps + 1
        if not name:
            environ = _environ(pid)
            if mark := _CHECK_MARK.search(environ):
                name = _run_of_token(run_dir, mark[1])
            elif _SETUP_MARK.search(environ):
                return "", False, False
            elif (seen := _SEEN_SERVERS.get(_identity(pid))) and seen.parent == run_dir.parent:
                name = seen.name
        if not name or found not in ("", name):
            return "", False, True
        found = name
    if found == "*":
        return "another ajx run", False, True
    return f"attempt {found}", found == run_dir.name, True


def _marked(mark):
    if sys.platform == "darwin":
        found = []
        for line in _ask("/bin/ps", "-axEww", "-o", "pid=,command=").splitlines():
            number, _, text = line.strip().partition(" ")
            if number.isdigit() and f" {mark} " in text + " ":
                found.append(int(number))
        return found
    return [pid for pid in _pids() if pid != os.getpid() and _has(pid, mark)]


def _has(pid, mark):
    return f"\0{mark}\0" in f"\0{_environ(pid)}\0"


def _signal_marked(pids, mark, signum):
    """The handle is taken first and the mark is read again after that, so the signal can reach only a process that has
    the mark. False where the system has no such handle."""
    if not hasattr(os, "pidfd_open") or not hasattr(signal, "pidfd_send_signal"):
        return False
    for pid in pids:
        try:
            handle = os.pidfd_open(pid)
        except ProcessLookupError:
            continue
        except OSError:
            return False  # an old kernel
        try:
            if _has(pid, mark):
                signal.pidfd_send_signal(handle, signum)
        except OSError:
            pass
        finally:
            os.close(handle)
    return True


def end_marked(token, ports):
    """What a host check of this attempt left running in a session of its own. One that listens on a port the checks
    ask is ended (TERM, and KILL after two seconds): it would answer the next attempt's checks. Anything else stays, for
    it can be a daemon that others use by now, such as a build tool's. Gives the names of what still runs. On macOS nothing
    gives a signal that cannot reach another process by a reused number, so there ajx only names them."""
    if not token:
        return []
    mark = f"{CHECK_MARK}={token}"
    marked = _marked(mark)
    pids = [pid for pid in dict.fromkeys(pid for port in ports for pid in listeners(port)) if pid in marked] if marked else []
    try:
        for signum, wait in ((signal.SIGTERM, 2), (signal.SIGKILL, 1)):
            if not pids or not _signal_marked(pids, mark, signum):
                break
            end = time.monotonic() + wait
            while pids and time.monotonic() < end:
                time.sleep(0.05)
                pids = [pid for pid in pids if _has(pid, mark)]
    except BaseException:  # another Ctrl-C: no more waiting, but none stays
        _signal_marked(pids, mark, signal.SIGKILL)
        raise
    return [worker_owner._name(pid) for pid in _marked(mark)] if marked else []


def foreign_owner(path):
    """The user id that owns path when that is somebody else, or None."""
    try:
        uid = os.lstat(path).st_uid
    except OSError:
        return None
    return uid if uid != os.geteuid() else None


# ------------------------------------------------------------------ git

# Stands in for a diff program of the repository. Git has no value that switches one off; an empty one makes
# `git diff` fail.
_OWN_DIFF = 'f() { diff -u -L "a/$1" -L "b/$1" "$2" "$5"; :; }; f'
_GPG_PROGRAMS = {"gpg.program": "gpg", "gpg.openpgp.program": "gpg", "gpg.ssh.program": "ssh-keygen",
                 "gpg.x509.program": "gpgsm"}  # git's own defaults: the person's programs, not the repository's
_GIT_WALK_LIMIT = 60


def _with_settings(env, settings):
    """env with git settings after those it has already."""
    count = env.get("GIT_CONFIG_COUNT", "")
    n = int(count) if count.isdigit() else 0
    out = dict(env)
    for key, value in settings:
        out[f"GIT_CONFIG_KEY_{n}"], out[f"GIT_CONFIG_VALUE_{n}"] = key, value
        n += 1
    # A partial clone fetches what it lacks, through a program it can name.
    return {**out, "GIT_CONFIG_COUNT": str(n), "GIT_NO_LAZY_FETCH": "1"}


def _git_places(root, end):
    """The folders of a tree from which git can find a repository: one with .git, one that is laid out as a repository
    itself (it has a HEAD), also inside .git, and one that a link in the tree leads to."""
    root = os.path.realpath(root)
    places, waiting = [], [root]
    while waiting:
        folder = waiting.pop()
        if time.monotonic() > end:
            raise RuntimeError("the workspace is too large to look for git repositories before a check")
        try:
            with os.scandir(folder) as found:
                entries = list(found)
        except OSError:
            if os.path.lexists(folder + "/."):  # git can go in there
                raise RuntimeError(f"the folder {folder} cannot be listed, so ajx cannot make git safe for a check") from None
            continue
        if any(entry.name.lower() in (".git", "head") for entry in entries):  # macOS finds .GIT too
            places.append(folder)
        for entry in entries:
            if entry.is_symlink():
                if os.path.isdir(entry.path) and not (os.path.realpath(entry.path) + os.sep).startswith(root + os.sep):
                    places.append(entry.path)
            elif entry.is_dir(follow_symlinks=False):
                waiting.append(entry.path)
    return places


def safe_git_env(env, workspace):
    """A repository that a worker could write can name programs which git starts: filters, an external diff, a file
    monitor, hooks. This switches them off for the git commands of a host check, through git's own environment
    variables; the repository is not changed. Needs git 2.31 or newer. Raises when it cannot know what a repository
    names: the check is then not run."""
    git = shutil.which("git", path=env.get("PATH"))
    if not git:
        return env
    end = time.monotonic() + _GIT_WALK_LIMIT
    places = _git_places(workspace, end)
    settings = [("core.fsmonitor", "false"), ("core.hooksPath", "/dev/null"), ("log.showSignature", "false"),
                ("diff.trustExitCode", "false")]
    # Git itself is asked, so that included files and a work tree's own configuration count too.
    # `git config --list` starts no program.
    asking = {**_with_settings(env, settings), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}
    named = set()
    for place in places:
        left = end - time.monotonic()
        if left <= 0:
            raise RuntimeError(f"the workspace holds too many git repositories ({len(places)}) to make git safe for a check")
        try:
            listed = subprocess.run([git, "config", "--list", "--name-only", "-z"], cwd=place, env=asking, timeout=min(left, 10),
                                    stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                    start_new_session=True)
        except subprocess.TimeoutExpired:
            raise RuntimeError(f"git did not list the settings of {place} in time") from None
        if listed.returncode:
            continue  # settings git cannot read stop its other commands too
        for name in listed.stdout.decode("utf-8", "surrogateescape").split("\0"):
            kind, _, rest = name.partition(".")
            driver, dot, _ = rest.rpartition(".")  # the driver's name can be empty
            if name == "diff.external" or name in _GPG_PROGRAMS:
                named.add(name)
            elif dot and kind in ("filter", "diff"):
                named.add(f"{kind}.{driver}.")
            elif kind == "includeif" and rest.startswith("onbranch:"):
                raise RuntimeError(f"the repository in {place} includes settings for some branches only, so ajx cannot make git "
                                   "safe for a check")
    for name in sorted(named):
        if name == "diff.external":
            settings.append((name, _OWN_DIFF))
        elif name in _GPG_PROGRAMS:
            settings.append((name, _GPG_PROGRAMS[name]))
        elif name.startswith("filter."):
            settings += [(f"{name}clean", ""), (f"{name}smudge", ""), (f"{name}process", ""), (f"{name}required", "false")]
        else:
            settings += [(f"{name}command", _OWN_DIFF), (f"{name}textconv", "cat"), (f"{name}trustExitCode", "false")]
    return _with_settings(env, settings)


def first_foreign(folder):
    """The user id of the first thing in folder that another user owns, or None."""
    uid = foreign_owner(folder)
    if uid is not None:
        return uid
    for at, dirs, files in os.walk(folder):
        for name in dirs + files:
            if (uid := foreign_owner(os.path.join(at, name))) is not None:
                return uid
    return None
