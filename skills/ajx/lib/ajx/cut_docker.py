"""What ajx says when a stop or a time limit cuts a `docker run` (or `docker compose run`).

Only docker's client is a process of the command, so its end leaves the container at work. ajx cannot tell which container it
was: other people's start in the same seconds. So it says that one may still run and where to look, and ends none.
shortcut: a client that ended before the stop is not seen. (Go: internal/util/cut_docker.go.)"""
import os
import re
import shlex
import subprocess
import sys

from . import worker_owner

_OPTIONS = (r"((?:(?:-[Hclfp]|--(?:host|config|context|log-level|tlscacert|tlscert|tlskey|file|project-name|project-directory|profile|env-file|"
            r"parallel|ansi|progress))\0[^\0]*\0|-[^\0]*\0)*)")
# The words of a process up to `run`, each with a \0 behind it. One can stand before docker: sudo, or the shell of a script of that name.
_RUN = re.compile(r"(?:[^\0]*\0)?(?:[^\0]*/)?(docker|podman|nerdctl|com\.docker\.cli)(?:-compose)?\0" + _OPTIONS + r"(?:(?:container|compose)\0" + _OPTIONS + ")*run\0")


def _words(pids):
    if sys.platform.startswith("linux"):
        for pid in pids:
            try:
                with open(f"/proc/{pid}/cmdline", "rb") as fh:
                    yield os.fsdecode(fh.read())
            except OSError:
                pass   # it ended meanwhile
    elif pids:
        try:
            out = subprocess.run(["/bin/ps", "-ww", "-o", "args=", "-p", ",".join(map(str, pids))], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                 stderr=subprocess.DEVNULL, timeout=2, start_new_session=True).stdout.decode(errors="replace")
        except (OSError, subprocess.SubprocessError):
            return
        yield from ("\0".join(line.split()) + "\0" for line in out.splitlines())


def named(pids, docker):
    """What may still run once these processes of a command have ended, as strays of util.end_session. `docker`: the client as a
    person types it for the docker of the command's variables (util.docker_place)."""
    for words in _words(list(pids)):
        if found := _RUN.match(words):
            tool, options = found[1].replace("com.docker.cli", "docker"), found[2].split("\0")[:-1]
            look = shlex.join([tool, *options, "ps"]) if options or tool != "docker" else docker + " ps"
            return [{"pid": 0, "id": "", "name": f"a container of `{tool} run`, cut at {worker_owner._stamp()} (ajx cannot tell which one: look with `{look}`)"}]
    return []


def below(top):
    """The processes that this one started, and those that they did."""
    try:
        table = worker_owner._proc_table() or worker_owner._ps_table()
    except (OSError, subprocess.SubprocessError):
        return []
    found, size = {top}, 0
    while len(found) > size:
        size = len(found)
        found |= {pid for pid, row in table.items() if row[0] in found}
    return found - {top}
