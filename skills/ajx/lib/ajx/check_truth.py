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
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path

from . import worker_owner
from .shared_links import shared_folder

# The variable ajx gives a trial's host checks, with the attempt's run token as its value. What a check starts
# inherits it, also in a session of its own, so ajx can tell whose it is and end it.
CHECK_MARK = "AJX_CHECK"
# Its value for [[setup]] and [[preflight]] commands: what they start is a service that attempts may share on purpose.
SETUP_MARK = "setup"
_CHECK_MARK = re.compile(rf"(?:^|[\x00 ]){CHECK_MARK}=([0-9A-Za-z_-]+)")
_TOKEN_MARK = re.compile(r"(?:^|[\x00 ])AJX_RUN_TOKEN=([0-9A-Za-z_-]+)")  # a worker has it too
_OTHER_WORKSPACE = re.compile(r"/[0-9a-f]{10}(?:-shared)?(?:/| \(deleted\)|$)")
# Servers that came up during a check of an attempt and carry no mark (a program that rewrites its environment, as
# nginx does): (process, port) -> the run folder. It is a guess: one process can hold ports for many (Docker's own proxy does).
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


def _listening(ip, port):
    """The sockets that listen on port, by their numbers (Linux)."""
    exact, wild, wild6 = set(), set(), set()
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
                (wild if addr.version == ip.version else wild6).add(fields[9])
    return exact or wild or wild6  # one on 0.0.0.0 answers before one on [::]


def _holders(sockets):
    """The processes that hold these sockets (Linux); none when not every socket's can be seen."""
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
            if link.startswith("socket:[") and link[8:-1] in sockets:
                pids.append(pid)
                seen.add(link[8:-1])
                break
    return pids if seen == sockets else []


def server_marks(ip, port):
    """What tells the servers on port from later ones: whose they are need not be known for that. `ip` None: any address."""
    if sys.platform.startswith("linux"):
        return [f"socket {inode}" for inode in _listening(_plain(ip) if ip else None, port)]
    return [f"process {number}" for pid in _listeners(ip, port)[0] if (number := _identity(pid)) is not None]


def server_names(port, marks):
    """The programs behind marks of server_marks, for a sentence."""
    if sys.platform.startswith("linux"):
        pids = _holders({mark.removeprefix("socket ") for mark in marks})
    else:
        pids = [pid for pid in listeners(port) if f"process {_identity(pid)}" in marks]
    return ", ".join([f"pid {worker_owner._name(pid)}" for pid in pids[:3]] + [f"and {len(pids) - 3} more"] * (len(pids) > 3)) \
        or "a program that ajx cannot see, as a container's or another user's"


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
    exact = _listening(ip, port)
    if not exact:
        return [], False
    return _holders(exact), True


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


def _folder(pid):
    if sys.platform == "darwin":
        lines = _ask("/usr/sbin/lsof", "-nP", "-a", "-p", str(pid), "-d", "cwd", "-Fn").splitlines()
        return next((line[1:] for line in lines if line[:1] == "n"), "")
    try:
        return os.readlink(f"/proc/{pid}/cwd")
    except OSError:
        return ""


def _state(run_dir):
    try:
        state = json.loads((Path(run_dir) / "state.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    return state if isinstance(state, dict) else {}


def _in_workspace(folder, run_dir):
    """folder lies in the workspace of the attempt of run_dir."""
    state = _state(run_dir)
    roots = [(state.get(key) or {}).get("workspace") for key in ("paths", "archived")]
    roots.append(roots[0] and shared_folder(roots[0]))
    return bool(folder) and any(root and (folder + os.sep).startswith(os.path.realpath(root) + os.sep) for root in roots)


def _run_of_folder(folder, run_dir):
    """The attempt in whose workspace folder lies; "*" when it is one of another output folder, "" when it is none."""
    if not folder:
        return ""
    for path in [run_dir / "state.json", *run_dir.parent.glob("*/state.json")]:
        if _in_workspace(folder, path.parent):
            return path.parent.name
    state = _state(run_dir)
    for path in ((state.get("paths") or {}).values(), [state.get("host_dir")]):  # its home, its cache
        if any(one and (folder + os.sep).startswith(os.path.realpath(one) + os.sep) for one in path):
            return run_dir.name
    own = (state.get("paths") or {}).get("workspace")
    if own:
        root = os.path.realpath(os.path.dirname(state["paths"].get("workspace_parent") or own)).rstrip("/")
        if folder.startswith(root) and _OTHER_WORKSPACE.match(folder[len(root):]):
            return "*"
    for at in (Path(folder), *Path(folder).parents):  # archived: .../runs/<attempt>/workspace
        if at.name == "workspace" and at.parent.parent.name == "runs" and (at.parent / "state.json").exists():
            return "*"
    return ""


def other_attempt_ran(run_dir):
    """Another attempt of this output folder had a worker: what that one left can still answer."""
    return any(_state(path.parent).get("execute") for path in Path(run_dir).parent.glob("*/state.json")
               if path.parent != Path(run_dir))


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


_IDENTITY = threading.Lock()


def _identity(pid):
    with _IDENTITY:  # on macOS the answer comes through one shared buffer
        found = worker_owner._relative(pid)
    return found[0] if found else None


def note_servers(run_dir, port, before, after):
    """Remember who came to listen on port during a check of run_dir: `before` listened when it began, `after` at its end."""
    for pid in after:
        if pid not in before and (number := _identity(pid)) is not None:
            _SEEN_SERVERS.setdefault((number, port), Path(run_dir))


def forget_servers(port):
    """Drop what was noted for a port that is free again."""
    live = {_identity(pid) for pid in listeners(port)}
    for key in [key for key in list(_SEEN_SERVERS) if key[1] == port and key[0] not in live]:
        _SEEN_SERVERS.pop(key, None)


@dataclass
class PortServer:
    """Who listens on a port, as far as ajx can tell."""
    owner: str = ""  # "attempt a-r1", "another ajx run", or "" when ajx cannot tell
    sure: bool = False  # it is below that attempt's worker and works in its workspace; else it is likely
    mine: bool = False  # it is this attempt's
    listening: bool = False
    pids: list = field(default_factory=list)


def server_owner(run_dir, ip, port):
    """Whose server listens on port. A service that [[setup]] started counts as nobody's: nothing listens, for this
    question. `ip` is the address that was reached, None for any of this machine."""
    run_dir = Path(run_dir)
    pids, listening = _listeners(ip, port)
    unknown = PortServer(listening=listening, pids=pids)
    if not pids:
        return unknown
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
    found, sure = "", True
    for pid in pids:
        name, certain, at, steps = "", True, pid, 0
        while at > 1 and not name and steps < 100:
            parent, group = table.get(at, (0, 0))[:2]
            for one in (at, group):
                if not name and one in recorded and _live_worker(recorded[one]) == one:
                    name = recorded[one].parent.name
            at, steps = parent, steps + 1
        if name and name != run_dir.name:
            # A daemon belongs to the worker that called it first, and serves others too (tmux). So the folder counts as well.
            folder = _folder(pid)
            if _in_workspace(folder, run_dir):
                name = run_dir.name
            elif not _in_workspace(folder, run_dir.parent / name):
                certain = False
        if not name:
            environ = _environ(pid)
            check, token = _CHECK_MARK.search(environ), _TOKEN_MARK.search(environ)
            if check and check[1] == SETUP_MARK:
                return PortServer(pids=pids)
            if check:  # the mark says who started it, not whose app a daemon serves by now
                name, certain = _run_of_token(run_dir, check[1]), False
            elif token:  # a worker's that left its family, as on macOS, or of another trial
                name, certain = _run_of_token(run_dir, token[1]), False
            elif at_work := _run_of_folder(_folder(pid), run_dir):  # no mark, as with a cleaned environment
                name, certain = at_work, False
            elif (seen := _SEEN_SERVERS.get((_identity(pid), port))) and seen.parent == run_dir.parent:
                name, certain = seen.name, False
        if not name or found not in ("", name):
            return unknown
        found, sure = name, sure and certain
    return PortServer("another ajx run" if found == "*" else f"attempt {found}", sure, found == run_dir.name, True, pids)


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
    """(the folders of a tree from which git can find a repository, what could not be looked at). One with .git, one that
    is laid out as a repository itself (it has a HEAD), and one outside the tree, or inside a .git, that a link leads to."""
    root = os.path.realpath(root)
    places, waiting, unknown = [], [root], ""
    while waiting:
        folder = waiting.pop()
        if time.monotonic() > end:
            return places, "the workspace is too large to look for git repositories"
        try:
            with os.scandir(folder) as found:
                entries = list(found)
        except OSError:
            if os.path.lexists(folder + "/."):  # git can go in there
                unknown = f"the folder {folder} cannot be listed"
            continue
        if any(entry.name.lower() in (".git", "head") for entry in entries):  # macOS finds .GIT too
            places.append(folder)
        for entry in entries:
            if entry.is_symlink():
                target = os.path.realpath(entry.path)
                inside = (target + os.sep).startswith(root + os.sep)
                if (not inside or "/.git/" in target.lower()) and os.path.isdir(target) and os.path.lexists(target + "/."):
                    places.append(target)
            elif entry.is_dir(follow_symlinks=False) and entry.name.lower() != ".git":
                waiting.append(entry.path)
    return places, unknown


_GIT_WORD = re.compile(r"(?:^|[^\w.-])git(?:$|[^\w.-])", re.A)
_GIT_ASKS = re.compile(r"(?:^|[^\w.-])git\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*([a-z][a-z-]*)", re.A)
_USES_HOOKS = {"commit", "push", "merge", "am", "rebase", "hook", "config", "checkout", "switch", "pull"}


_REDIRECTS = re.compile(r"\d*>>?\s*(?:&\d|[\w./-]+)", re.A)
_SHELL_PARTS = re.compile(r"[|;&()`\n]")
_READS_ONLY = re.compile(
    r"""^[\s"'!${]*(?:(?:if|then|else|elif)\s+)*[!\s]*(?:\w+=)?[\s"'$]*(?:git\s+(?:-[cC]\s+[\w./=-]+\s+)*config\s"""
    r"""|(?:test|\[|grep|echo|printf|cat|wc|head|tail|sort|uniq|cut|tr|exit|fi|true|false)(?:\s|$)|[=\]}-]|$)""", re.A)
# What `git lfs install` writes. No other filter stays on: the text of a command does not show what of the workspace it
# would run or read.
_LFS = {"filter.lfs.clean": "git-lfs clean -- %f", "filter.lfs.smudge": "git-lfs smudge -- %f",
        "filter.lfs.process": "git-lfs filter-process", "filter.lfs.required": "true"}


class GitRules:
    """A repository that a worker could write can name programs which git starts. This switches off, for the host checks
    of an environment profile, those that `git status`, `git diff` and `git log` would start, through git's own
    environment variables; the repository is not changed, and what it does not name is not touched. Needs git 2.31 or
    newer. `fixture` is the trial's folder of starting files: Git LFS that its repository has too stays on while the
    worker changed no setting."""

    def __init__(self, env, workspace, fixture=None):
        self.settings, self.hooks = [("core.fsmonitor", "false")], [("core.hooksPath", os.devnull)]
        self.off = []  # what is switched off and can change git's answer
        self.unknown = ""  # why ajx cannot know all that git would start
        self._git = shutil.which("git", path=env.get("PATH") or "/nonexistent")
        if not self._git:
            return
        self._end = time.monotonic() + _GIT_WALK_LIMIT
        self._asking = {**_with_settings(env, self.settings), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}
        places, self.unknown = _git_places(workspace, self._end)
        named = set()
        for place in places:
            entries = self._config(place)
            own = fixture and self._own_lfs(str(fixture), entries)
            for name in (entry.partition("\n")[0] for entry in entries):
                kind, _, rest = name.partition(".")
                driver, dot, key = rest.rpartition(".")  # the driver's name can be empty
                if name == "diff.external" or name in _GPG_PROGRAMS:
                    named.add(name)
                elif kind == "includeif" and rest.startswith("onbranch:"):
                    self.unknown = f"the repository in {place} includes settings for some branches only"
                elif dot and (kind == "hook" or (kind == "filter" and not own and key in ("clean", "smudge", "process"))):
                    named.add(f"{kind}.{driver}.")
                elif dot and kind == "diff" and key in ("command", "textconv"):
                    named.add(name)
        for name in sorted(named):
            if name in _GPG_PROGRAMS:
                self.settings.append((name, _GPG_PROGRAMS[name]))
                continue
            if name.startswith("hook."):
                self.hooks.append((f"{name}enabled", "false"))
                continue
            if name.startswith("filter."):
                self.settings += [(f"{name}clean", ""), (f"{name}smudge", ""), (f"{name}process", ""), (f"{name}required", "false")]
            elif name.endswith(".textconv"):
                self.settings.append((name, "cat"))
            else:  # diff.external, diff.<driver>.command
                self.settings += [(name, _OWN_DIFF), (name.removesuffix("command").removesuffix("external") + "trustExitCode", "false")]
            self.off.append(name.removesuffix("."))

    def _config(self, place):
        """Git itself is asked, so that included files and a work tree's own configuration count too: "name\\nvalue" each.
        `git config --list` starts no program."""
        left = self._end - time.monotonic()
        if left <= 0:
            self.unknown = "the workspace holds too many git repositories"
            return []
        try:
            listed = subprocess.run([self._git, "config", "--list", "-z"], cwd=place, env=self._asking, timeout=min(left, 10),
                                    stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                    start_new_session=True)
        except subprocess.TimeoutExpired:
            self.unknown = f"git did not list the settings of {place} in time"
            return []
        except OSError:
            return []  # nobody can go in there
        # Settings that git cannot read stop its other commands too.
        return [] if listed.returncode else listed.stdout.decode("utf-8", "surrogateescape").removesuffix("\0").split("\0")

    def _own_lfs(self, fixture, entries):
        """The worker changed no setting of the repository it was given, and every filter in it is Git LFS, as installed."""
        for name, _, value in (entry.partition("\n") for entry in entries):
            if name.startswith("filter.") and _LFS.get(name) != value:
                return False
            # Git LFS has settings of its own that name programs (lfs.extension.*).
            if name.startswith("lfs.") and name != "lfs.repositoryformatversion" and not name.endswith(".access"):
                return False
        return os.path.lexists(os.path.join(fixture, ".git")) and self._config(fixture) == entries

    @staticmethod
    def _reads_settings_only(command):
        """All that the line does is to look at git's settings. Then git starts nothing, and they are to be seen as they are."""
        return set(_GIT_ASKS.findall(command)) == {"config"} \
            and all(_READS_ONLY.search(part) for part in _SHELL_PARTS.split(_REDIRECTS.sub(" ", command)))

    def env(self, command, env):
        """env for one check. Raises when the command speaks of git and ajx cannot know what git would start."""
        if self._reads_settings_only(command):
            return env  # it starts nothing
        if self.unknown and _GIT_WORD.search(command):
            raise RuntimeError("ajx did not run this check, for it cannot know which programs of the worker git would start on "
                               f"your machine: {self.unknown}")
        return _with_settings(env, self.settings + ([] if _USES_HOOKS & set(_GIT_ASKS.findall(command)) else self.hooks))

    def note(self, command, passed):
        """What to say beside a check's verdict about what was off, when that can matter."""
        if not self.off or self._reads_settings_only(command) or (passed and not _GIT_WORD.search(command)):
            return ""
        return (f"{', '.join(self.off)} of the worker's repository was switched off for this check on your machine, so git can say "
                "something else about its files than in the repository itself; location = \"environment\" runs the check with it")


def git_allows_foreign(folder):
    """The person's own git settings let git read this repository of another user."""
    try:
        res = subprocess.run(["git", "-C", "/", "config", "--get-all", "safe.directory"], stdin=subprocess.DEVNULL,
                             stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10, start_new_session=True)
    except (OSError, subprocess.SubprocessError):
        return True
    folders = (str(folder), os.path.realpath(folder))
    return any(line == "*" or line.rstrip("/") in folders or (line.endswith("/*") and any(f.startswith(line[:-1]) for f in folders))
               for line in res.stdout.decode("utf-8", "replace").splitlines())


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
