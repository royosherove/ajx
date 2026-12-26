"""What ajx says when a stop or a time limit cuts a docker client: `docker run`, `docker compose up`, `docker exec`, any.

Only the client is a process of the command, so its end leaves the container, or the command in it, at work. ajx cannot tell
which container it was: other people's start in the same seconds. So whatever the client was asked, ajx says that something may
still run and where to look, and ends none.
shortcut: a client that ended before the stop is not seen, nor a program that speaks to docker without a client.
(Go: internal/util/cut_docker.go.)"""
import os
import re
import subprocess
import sys
from datetime import datetime

from . import worker_owner

_OPTIONS = (r"(?:(?:-[Hclfp]|--(?:host|config|context|log-level|tlscacert|tlscert|tlskey|file|project-name|project-directory|profile|env-file|"
            r"parallel|ansi|progress|url|connection|root|runroot))\0[^\0]*\0|-[^\0]*\0)*")
# A client with its options (3, 4), what it was asked (5) and what is behind that (6), each word with a \0 behind it. sudo can stand before it, or the
# shell of a script of that name.
_WORDS = (r"(?:[^\0]*/)?(docker|podman|nerdctl|com\.docker\.cli)(-compose)?\0(" + _OPTIONS + r")((?:(?:container|compose)\0" + _OPTIONS + r")*)([^\0]+)\0((?s:.*))")
_CLIENT = re.compile(r"(?:(?:[^\0]*/)?(?:sudo\0(?:-[ug]\0[^\0]*\0|-[^\0]*\0)*|(?:env|sh|bash|dash|zsh|python[0-9.]*)\0))?" + _WORDS)
_ELSEWHERE = re.compile(r"(?:^|\0)(?:-[^-\0]*[Hcp]|--(?:host|context|config|project-name))")   # another docker or compose project than the trial's commands get
# Nothing runs on after these. Any other word is told, one that ajx does not know too.
_LEAVES_NOTHING = re.compile(r"-.*|build|buildx|builder|pull|push|images?|search|login|logout|version|info|ps|ls|inspect|history|config|cp|diff|save|load|"
                             r"export|import|commit|tag|manifest|context|volumes?|network|system|plugin|scout|help|compose|container", re.S)
_ONLY_LOOKS = re.compile("logs|events|stats|top|port|wait|attach")   # at a container that runs without it
_CONTAINER = re.compile(r"(?a)(?:-[dit]*[euw]\0[^\0]*\0|-[dit]*[euw][^\0]+\0|-[dit]+\0|--(?:env|env-file|user|workdir|detach-keys)\0[^\0]*\0|--[a-z-]+=[^\0]*\0|"
                        r"--(?:detach|interactive|tty|privileged)\0)*([A-Za-z0-9][\w.-]*)\0")

_EXACT = sys.platform.startswith("linux")   # else ps gives one line, and a value with a space in it moves every word behind it


asked = {}   # name: what the clients of such a stray were asked (verb, words, when they began or 0). In this process only: the words can hold a password


_CANNOT_TELL = " (ajx cannot tell which one"


def shown(name, ids, sure):
    """The text of a stray once docker was asked. ids: what fits it; none: docker did not answer. sure: it is this attempt's
    own. Else it can be the person's or another attempt's, so no command that ends one is printed."""
    what, short = name.split(_CANNOT_TELL)[0], [one[:12] for one in ids]
    if not ids:
        return f"{what} (docker could not be asked, so ajx cannot tell whether it still runs: look with `docker ps`)"
    if sure:
        return f"{what} (docker shows it as `{short[0]}`: `docker rm -f {short[0]}` ends it)"
    return (f"{what} (docker shows what fits the command: `{'`, `'.join(short)}`. ajx cannot tell whether that is this one or another one of yours: look with `docker ps` "
            "before you end any. When none of them is this one, repeat the cleanup with --cleaned-by-hand)")


def same(row, name):
    """The row of a run that has this text is about that stray, also since docker was asked."""
    what, found, _ = name.partition(_CANNOT_TELL)
    return row == name or bool(found) and row.startswith(what + " (docker ")


BOX = ('{"id":{{json .Id}},"name":{{json .Name}},"created":{{json .Created}},"image":{{json .Config.Image}},"cmd":{{json .Config.Cmd}},'
       '"env":{{json .Config.Env}},"labels":{{json .Config.Labels}},"binds":{{json .HostConfig.Binds}}}')   # `docker inspect` gives each container so


def fits(client, box):
    """How well this container fits what the client was asked, 0: not at all. The client alone knows its number. The one that it
    left has all that another one can have of its words, so no other fits better."""
    (verb, words, since), name = client, box["name"].removeprefix("/")
    if verb not in ("run", "create"):
        return int(any(word == name or len(word) > 11 and box["id"].startswith(word) for word in words))
    if datetime.fromisoformat(box["created"].replace("Z", "+00:00")).timestamp() < since - 10:   # the clocks are read apart
        return 0
    ran = " ".join(" ".join(box["cmd"] or ()).split())
    if not any(word == box["image"] and " ".join(words[i:]) in ("", ran) for i, word in enumerate(words, 1)):
        return 0
    own = {*(box["env"] or ()), *(box["binds"] or ()), f"--name={name}", *(f"{k}={v}" for k, v in (box["labels"] or {}).items())}
    words = [f"--name={word}" if before == "--name" else word for before, word in zip(["", *words], words)]
    return 1 + sum(word in own or word.startswith("--") and word.partition("=")[2] in own for word in words)   # --label=a=b


def owns(client, box, *marks):
    """No other container can be this one. It holds a mark of the attempt (its run token, its workspace), or it was made since
    the client began, with the name that the client gave."""
    (verb, words, since), name = client, box["name"].removeprefix("/")
    holds = [*(box["env"] or ()), *(box["binds"] or ()), *(box["cmd"] or ()), name, *(f"{k}={v}" for k, v in (box["labels"] or {}).items())]
    if any(mark and mark in text for text in holds for mark in marks):
        return True
    named = f"--name={name}" in words or "--name" in words and words[words.index("--name") + 1:][:1] == [name]
    return bool(verb in ("run", "create") and named and since and datetime.fromisoformat(box["created"].replace("Z", "+00:00")).timestamp() >= since)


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


def named(pids, ended=False):
    """What may still run once these processes of a command have ended, as strays of util.end_session, one for each thing to look
    for. It repeats nothing of their words but the container of an exec: an address can hold a password. `ended`: the command
    itself had ended, and this is what it left in the background. `of`: "compose:", "exec CONTAINER", "exec compose:": what docker
    can be asked about (compose_left.containers). Else "exec " or ""."""
    cut, at, pids = [], worker_owner._stamp(), list(pids)
    for words in _words(pids):
        found = _CLIENT.match(words)
        if not found or _LEAVES_NOTHING.fullmatch(found[5]) or ended and _ONLY_LOOKS.fullmatch(found[5]):
            continue
        tool, of, box = found[1].replace("com.docker.cli", "docker"), "", "CONTAINER"
        # The text says it: two with other answers never have one text.
        away = " for another docker or project" if _ELSEWHERE.search(found[3] + found[4]) else ""
        here, compose = tool == "docker" and not away, bool(found[2] or "compose\0" in found[4])
        client = f"{tool} compose" if compose else tool
        if compose and here:
            of = "compose:"   # no container has such a name
        text = f"a container of a `{client}` command{away} that was cut at {at}{_CANNOT_TELL}: look with `{tool} ps` at the docker that the command used)"
        if here and not compose and found[5] != "exec":
            began = [when for pid in pids if (when := worker_owner.process_start(pid)[1])]
            asked.setdefault(text, []).append((found[5], found[6].replace("\0", " ").split(), min(began, default=0)))
        if found[5] == "exec":
            where = f"a container (`{tool} ps` shows which there are)"
            if not compose and _EXACT and (name := _CONTAINER.match(found[6])):
                where, box = f"the container {name[1]}", name[1]
                of = box if here else ""
            of = f"exec {of}"
            text = (f"a command inside {where}, whose `{client} exec`{away} was cut at {at} (an agent there can go on working and spending: `{tool} top {box}` "
                    f"shows it, `{tool} restart {box}` ends it and all else in there. Then repeat the cleanup with --cleaned-by-hand)")
        one = {"pid": 0, "id": "", "of": of, "name": text}
        if one not in cut:
            cut.append(one)
    return cut


def worker(words):
    """What a stop does not end when these words start the worker through docker, for before the start; else ""."""
    words = (words if isinstance(words, str) else " ".join(map(str, words))).split() if isinstance(words, (list, str)) else []
    for i in range(len(words)):
        found = _CLIENT.match("\0".join(words[i:]) + "\0")
        if found and found[5] in ("exec", "run", "start"):   # `ssh docker cd x`: a host
            return (f"starts the worker through {found[1]}, so a stop or a time limit ends only the client here, and the agent in the container can go on working and "
                    f"spending until you end it there (`{found[1]} restart CONTAINER`)")
    return ""


def on_record(path):
    """What of_record kept."""
    try:
        cut = worker_owner._load_record(path).get("cut")
    except (OSError, ValueError, AttributeError):
        cut = None
    return [{"pid": 0, "id": "", "name": one["name"], "of": one.get("of") or ""} for one in cut or () if isinstance(one, dict) and isinstance(one.get("name"), str)]


def of_record(path):
    """What `named` says of the worker of a launch record, asked once, before its first stop, and kept there."""
    try:
        record = worker_owner._read_record(path)
        if not record.get("cut") and record.get("own_docker") and record.get("stopped") is not True and record["pid"] > 1 \
                and worker_owner.recorded_worker(path) == worker_owner.RUNS:
            if cut := named(below(record["pid"])):
                record["cut"] = [{"name": one["name"], "of": one["of"]} for one in cut]
                worker_owner._save_record(path, record)
    except (OSError, worker_owner.WorkerStopError):
        pass   # the stop says it; a full disk does not stop a stop
    return on_record(path)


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
