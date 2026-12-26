"""The docker compose stack that a [[preflight]] leaves in doctor's own project would hold the ports that the run needs, so
doctor removes it. (Go: internal/envcheck/doctor_compose.go.)"""
import hashlib
import os
import re

from .util import noted_stops


def project(tmp):
    """The docker compose project of the doctor with this scratch folder. No other doctor has it, here or in a container
    beside the same docker, so all that carries it is this doctor's."""
    return "ajx-doctor-" + hashlib.sha256(os.path.realpath(tmp).encode()).hexdigest()[:8]


# By label, not with `docker compose down`: that reads compose files and wants their variables. Each container of
# compose says whether it is a oneoff; one that only inherits the project from its image does not. An image goes only
# when compose named it after the project. A trial that sets the name itself is left alone. A volume goes by its name,
# not by the label: one with a fixed `name:` can hold the person's data by now. The second look: after a cut command
# docker can still be at work on its last request.
_ASK = """[ "$COMPOSE_PROJECT_NAME" = OURS ] && command -v docker >/dev/null || exit 0
of=label=com.docker.compose.project=OURS
ask() {
  c=$(docker ps -aq --filter $of --filter label=com.docker.compose.oneoff) && n=$(docker network ls -q --filter $of) &&
  v=$(docker volume ls -q --filter name=^OURS_) && i=$(docker image ls --filter 'reference=OURS*' --format '{{.Repository}}:{{.Tag}}') || exit 3
  [ -z "$c$n$v" ]
}
"""
_REMOVE = """for try in 1 2 3; do
  ask && sleep 2 && ask && break
  [ -z "$c" ] || docker rm -fv $c
  [ -z "$n" ] || docker network rm $n
  [ -z "$v" ] || docker volume rm $v
done
[ -z "$i" ] || docker image rm $i
ask && exit 0
[ -z "$c" ] && exit 2 || exit 1"""


# Commands that start no program of the trial, so no stack: only then docker is not asked. Any other one can start compose
# without a word of it: a script, a Makefile, a tool of the person's.
_LOOK = r"\s*(?:true|(?:test|\[|command -v|cd) (?:[^;&|<`(\\\n]|>&)*)\s*"
LOOKS = re.compile(f"{_LOOK}(?:&&{_LOOK})*", re.A)


def remove(commands, tmp, cut, run, silences):
    """run runs a command where these preflight commands ran; cut: a stop or a time limit ended one. silences: when docker
    did not answer this doctor in time. From then on it is asked in full only when it answers one
    question in a second: it can be another docker, or one that is back.
    Returns (what is wrong when that did not work, whether docker still has containers of it)."""
    if all(LOOKS.fullmatch(cmd["run"]) for cmd in commands):
        return "", False
    first = "ask; exit 1" if cut else 'ask && [ -z "$i" ]'

    def script(text, limit, where):
        text = (_ASK + text).replace("OURS", project(tmp))
        rec = run({"run": text, "timeout": limit, "location": where})
        return "late" if rec["timed_out"] else rec["exit_code"]
    left = used = silent = late = False
    with noted_stops():   # a further Ctrl-C does not cut the removal
        for where in dict.fromkeys(cmd.get("location") for cmd in commands):
            code = "late" if silences and script("docker ps -q", 1, where) == "late" else script(first, 10, where)
            silent = silent or code not in (0, 1, "late")
            if code == "late":
                late = late or not silences
                silences.append(where)
            if code == 1:
                code = script(_REMOVE, 120, where)
                left, used = left or code not in (0, 2), used or code == 2
    if left:
        problem = "docker still has the docker compose stack of a [[preflight]], and the run may need its ports. Remove it: "
    elif used:
        problem = "docker still has a network or volume of the docker compose stack of a [[preflight]], because something else uses it. When that has ended, type "
    elif late:
        problem = "docker did not answer in 10 seconds. If a [[preflight]] started a docker compose stack, it may be left. When docker answers, type "
    elif silent and any(re.search(r"(?a)\b(docker|compose)\b", cmd["run"]) for cmd in commands):   # shortcut: a script behind a command is not read
        problem = "docker did not answer, so a docker compose stack of a [[preflight]] may be left. When docker answers, type "
    else:
        return "", False
    of = project(tmp)   # `down` leaves what `docker compose run` made
    return (f"{problem}`docker rm -fv $(docker ps -aq --filter label=com.docker.compose.oneoff=True --filter label=com.docker.compose.project={of}); "
            f"docker compose -p {of} down; docker volume rm $(docker volume ls -q --filter name=^{of}_)`"), left
