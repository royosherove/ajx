"""A server of the person's own that works in the starting files' folder, such as `npm run dev`. A test that finds its
port in use can ask that one (Playwright's reuseExistingServer, start-server-and-test), and then it tests the person's
folder and not the worker's copy. ajx tells before the start and beside the verdict; no verdict changes.
(Go: internal/spec/ownserver.go, internal/util/own_server.go.)"""
import os
import re
import stat
import sys
import time
from pathlib import Path

from . import check_truth, erroroutput, worker_owner
from . import spec as specmod
from .base import resolve

# Ports of helpers beside a dev server: a debugger's, live reload's, vite's websocket.
_HELPER_PORTS = {9222, 9229, 9230, 24678, 35729}
_HELPERS = re.compile(r"(?:^|[/\s])(?:[\w.-]*lang(?:uage)?[-_.]?server|(?:[\w.]+-)?lsp|gopls|jdtls|tsserver|rust-analyzer|pylsp|pyright|metals)(?:\.\w+)?(?:[/\s]|$)", re.A | re.I)
_SLOW = []   # not empty: lsof took too long
_CONSOLE = re.compile(r"ajx\S* console ")
# Programs that ask no server, but for one that the command names.
_ASKS_NONE = {*specmod._SAME_ON_BOTH_SIDES, *"awk basename break chmod comm continue cksum cp date dirname done du egrep esac expr export fgrep fi file find for git gunzip gzip jq ln local md5sum mkdir mktemp mv paste pwd read readlink realpath return rg rm sed seq sha1sum sha256sum shasum shift sleep stat strings tac tar tee touch tr trap type uname unset unzip which xxd zcat".split()}

# How one of them asks an address that the command does not show, or starts another program; also a program named by $(...).
_ASKS_MORE = re.compile(r"""\b(?:curl|wget)\b[^;|&\n]*(?:\$|\s-K|\s--config)|\bawk\b[^\n]*\bsystem\(|\bgit\b[^;|&\n]*\s(?:bisect|submodule)\s|(?:^|[;&|(\n]|\b(?:then|do|else|if|while)\s|!)\s*["']?(?:\$\([^(]|`)""", re.A)
# What erroroutput's reading of a command does not know: what starts no program, and where one starts.
_PLAINER = ((re.compile(r"\bcommand\s+-[vV]\s+[^\s;|&)]+|\$?\(\([^()]*\)\)", re.A), "true"), (re.compile(r"\s-(?:exec|ok)(?:dir)?\s|[<>]\(", re.A), " ; "),
            (re.compile(r'\$"'), '"'))


def _any_port():
    """The ports that the system gives to a program that asks for any free one, as language servers do."""
    try:
        first, last = Path("/proc/sys/net/ipv4/ip_local_port_range").read_text().split()
        return range(max(int(first), 32768), int(last) + 1)   # a range from 1024 on says nothing
    except (OSError, ValueError):
        return range(49152, 65536)


def _processes():
    """(pid, folder, command words, ports) of the processes that listen, as far as ajx can see them: the caller's own."""
    if sys.platform == "darwin":
        ports, pid, began = {}, 0, time.monotonic()
        if _SLOW:
            return
        for line in check_truth._ask("/usr/sbin/lsof", "-nP", "-a", "-iTCP", "-sTCP:LISTEN", "-Fpn").splitlines():
            if line[:1] == "p":
                pid = int(line[1:] or 0)
            elif line[:1] == "n" and (port := line.rpartition(":")[2]).isdigit():
                ports.setdefault(pid, set()).add(int(port))
        if time.monotonic() - began > 5:   # a dead network disk, say: not again at each check
            _SLOW.append(True)
            return
        if not ports:
            return
        names, folders, words = ",".join(map(str, ports)), {}, {}
        for line in check_truth._ask("/usr/sbin/lsof", "-nP", "-a", "-p", names, "-d", "cwd", "-Fpn").splitlines():
            if line[:1] == "p":
                pid = int(line[1:] or 0)
            elif line[:1] == "n":
                folders[pid] = os.fsdecode(re.sub(rb"\\x([0-9a-f]{2})", lambda m: bytes.fromhex(m[1].decode()), os.fsencode(line[1:])))   # so lsof writes what is not ASCII
        for line in check_truth._ask("/bin/ps", "-ww", "-o", "pid=,command=", "-p", names).splitlines():
            number, _, text = line.strip().partition(" ")
            words[int(number or 0)] = text.split()
        if time.monotonic() - began > 5:
            _SLOW.append(True)
        for pid in ports:
            yield pid, folders.get(pid, ""), words.get(pid, []), lambda pid=pid: ports[pid]
        return
    sockets = {}
    for name in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            rows = Path(name).read_text().splitlines()
        except OSError:
            continue
        for fields in map(str.split, rows):
            if len(fields) > 9 and fields[3] == "0A":  # LISTEN
                sockets[f"socket:[{fields[9]}]"] = int(fields[1].rpartition(":")[2], 16)

    def held(pid):
        found = set()
        try:
            for fd in os.scandir(f"/proc/{pid}/fd"):
                try:
                    found.add(sockets.get(os.readlink(fd.path)))
                except OSError:
                    continue
        except OSError:
            pass  # another user's, or it ended
        return found - {None}
    for pid in check_truth._pids() if sockets else ():
        if folder := check_truth._folder(pid):
            try:
                words = Path(f"/proc/{pid}/cmdline").read_bytes()
                words = os.fsdecode(words).rstrip("\0").split("\0")
            except OSError:
                continue
            yield pid, folder, words, lambda pid=pid: held(pid)


_SETTINGS = re.compile(r"^(?!.*[-.]lock)(?:\..*|.*(?:file|\.(?:[cm]?[jt]sx?|json|toml|ya?ml|ini|cfg|conf|properties|env|exs?|go|mk|php|py|rb|rs|sh)))\Z", re.A | re.I | re.S)


def _numbers(folders):
    """The numbers of five digits in the small settings and source files at the top of these folders: a port that the project chose is one."""
    found, room = set(), 2 << 20
    for folder in folders:
        try:
            names = sorted(os.listdir(folder), key=os.fsencode)
        except OSError:
            continue
        for name in names:
            path = os.path.join(folder, name)
            try:
                if _SETTINGS.search(name) and stat.S_ISREG((st := os.stat(path)).st_mode) and st.st_size <= min(room, 1 << 16):
                    room -= st.st_size
                    found.update(map(int, re.findall(rb"\b\d{5}\b", Path(path).read_bytes())))
            except OSError:
                continue
    return found


def listening(spec):
    """{port: pid} of the servers that work in the starting files, or whose command names a path there. Not what the copy
    leaves out (an attempt's workspace), nor what ajx, a [[setup]] or a worker started."""
    fixture = spec["task"].get("fixture_dir")
    try:
        top = os.stat(fixture) if fixture else None
    except OSError:
        top = None
    if not top:
        return {}
    root, leaves_out, known = os.path.realpath(fixture), specmod.fixture_leaves_out(spec), {}

    def inside(path):
        if path not in known:
            known[path] = False
            if not specmod._inside(path.lower(), root.lower()):   # asks no disk about another program's folder: it can hang
                return False
            try:   # by number: a Mac's disk does not tell A from a, a Linux one does
                if os.path.samestat(os.stat(path), top):
                    known[path] = True
                elif (above := os.path.dirname(path)) != path:
                    known[path] = inside(above) and not leaves_out(above, [os.path.basename(path)])
            except OSError:
                pass
        return known[path]

    def names_it(folder, words):
        for number, word in enumerate(words):
            path = word.rpartition("=")[2]
            if not path or number == 0 and os.path.isabs(path) or not os.path.isabs(path) and not specmod._inside(root, folder):
                continue
            path = os.path.normpath(os.path.join(folder, path))
            if specmod._inside(path.lower(), root.lower()) and inside(os.path.realpath(path)):
                return True
        return False

    found, any_port, numbers = {}, _any_port(), {}
    for pid, folder, words, ports in _processes():
        text = " ".join(words).replace(root, "")   # the project's own name says nothing
        if not (inside(folder) or names_it(folder, words)) or _HELPERS.search(text) or _CONSOLE.search(text):
            continue
        if not (held := ports() - _HELPER_PORTS):
            continue
        environ = check_truth._environ(pid)
        if check_truth._CHECK_MARK.search(environ) or check_truth._TOKEN_MARK.search(environ):
            continue
        for port in held:
            # What a language server gets when it asks for any free port counts only when the person chose it.
            if port in any_port and not re.search(rf"(?:^|\D){port}(?:\D|$)", text) and not re.search(
                    rf"(?:^|[\0 ])\w*(?:PORT|ADDR\w*|URL|HOST)=(?:[^\0 ]*:)?{port}(?:[\0 /]|$)", environ):
                if folder not in numbers:
                    numbers[folder] = _numbers(dict.fromkeys((folder, root)))
                if port not in numbers[folder]:
                    continue
            found[port] = min(pid, found.get(port, pid))
    return dict(sorted(found.items()))


def _asks(spec, check, cell, ports):
    """Those of these ports that a check can ask: all, for a program that ajx does not know."""
    if check["type"] == "http":
        return [port for port in ports if port in specmod.local_ports(resolve(check["url"]))]
    if check["type"] == "file_exists" or check.get("location") == "environment" and (
            specmod.environment_for(spec, cell) or {}).get("backend") == "container":
        return []
    run = check["run"] if check["type"] == "shell" else ""
    for old, new in _PLAINER:
        run = old.sub(new, run)
    if check["type"] != "shell" or _ASKS_MORE.search(check["run"]) or any(
            part.words and part.words[0] not in _ASKS_NONE for part in erroroutput.command_parts(run)):
        return list(ports)
    return [port for port in ports if port in specmod.local_ports(check["run"])]


def _meant(spec, port):
    return any(specmod.asks_port(command["run"], port) for command in spec["preflight"])   # a [[setup]] can wait for the server that it started


def _say(found):
    ports = " and ".join(f"port {port} (pid {worker_owner._name(pid)})" for port, pid in found.items())
    return ports, f"`curl -s -m 5 {' '.join(f'http://localhost:{port}/' for port in found)} || true`"


def warnings(spec, plan):
    """For validate, doctor and a run before its worker starts."""
    found = listening(spec) if spec["verify"] and plan else {}
    asked = {port for check in spec["verify"] for cell, _ in plan for port in _asks(spec, check, cell, found)}
    if not (found := {port: pid for port, pid in found.items() if port in asked and not _meant(spec, port)}):
        return []
    ports, look = _say(found)
    return [f"a server of yours works in your starting files' folder and listens on {ports}. A check that asks there, also inside a script or a test "
            "(Playwright's reuseExistingServer), gets its answer from that server and not from the worker's copy: right work can fail, and wrong work can pass. Stop that "
            f"server until the run has ended. If no check asks it, or it is meant to answer, say so with a [[preflight]] command: {look}. ajx then does "
            "not say this again"]


def before(run, check):
    """listening() when a check begins; {} when it can ask no server here."""
    return listening(run.spec) if _asks(run.spec, check, run.cell, range(1, 65536)) else {}


def note(run, check, res, was, said):
    """What to say beside the answer of a check that could ask such a server; `was` is before() when it began, and `said`
    what is said of it already."""
    asked = _asks(run.spec, check, run.cell, found := {**was, **before(run, check)})
    if check["type"] == "http":   # it knows who answered
        server = res.get("server") or {}
        asked = [port for port in asked if port == server.get("port") and server.get("unknown")]
    found = {port: pid for port, pid in found.items() if port in asked and not _meant(run.spec, port) and not re.search(rf"\bport {port}\b", said)}
    if not found:
        return ""
    ports, look = _say(found)
    return (f"while this check ran, a server of yours that works in your starting files' folder listened on {ports}: if the check asked there, also inside a "
            f"script or a test, its answer came from there and not from what the worker made. Stop that server before the next run, or say with a [[preflight]] command that all is well ({look})")
