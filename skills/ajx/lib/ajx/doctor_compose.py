"""The docker compose stack that a [[preflight]] leaves in doctor's own project would hold the ports that the run needs, so
doctor removes it. (Go: internal/envcheck/doctor_compose.go.)"""
import hashlib
import os
import re


def project(tmp):
    """The docker compose project of the doctor with this scratch folder. No other doctor has it, here or in a container
    beside the same docker, so all that carries it is this doctor's."""
    return "ajx-doctor-" + hashlib.sha256(os.path.realpath(tmp).encode()).hexdigest()[:8]


# By label, not with `docker compose down`: that reads compose files and wants their variables. An image goes only when
# compose named it after the project. A trial that sets the name itself is left alone. SETTLED: after a cut command docker
# can still be at work on its last request.
_REMOVE = """[ "$COMPOSE_PROJECT_NAME" = OURS ] && command -v docker >/dev/null || exit 0
of=label=com.docker.compose.project=OURS
ask() {
  c=$(docker ps -aq --filter $of --filter label=com.docker.compose.container-number) && n=$(docker network ls -q --filter $of) &&
  v=$(docker volume ls -q --filter $of) && i=$(docker image ls --filter 'reference=OURS-*' --format '{{.Repository}}:{{.Tag}}') || exit 3
  [ -z "$c$n$v$i" ]
}
for try in 1 2 3; do
  ask && SETTLED && exit 0
  [ -z "$c" ] || docker rm -fv $c
  [ -z "$n" ] || docker network rm $n
  [ -z "$v" ] || docker volume rm $v
  [ -z "$i" ] || docker image rm $i
done
ask"""


def remove(commands, tmp, cut, run):
    """run runs a command where these preflight commands ran; cut: a stop or a time limit ended one. Returns (what is wrong
    when that did not work, whether docker still has some of it)."""
    script = _REMOVE.replace("OURS", project(tmp)).replace("SETTLED", "sleep 2 && ask" if cut else "true")
    codes = [run({"run": script, "timeout": 20, "location": where})["exit_code"] for where in dict.fromkeys(cmd.get("location") for cmd in commands)]
    left = 1 in codes
    if left:
        problem = "docker still has the docker compose stack of a [[preflight]], and the run may need its ports. Remove it: "
    elif any(code != 0 for code in codes) and any(re.search(r"(?a)\b(docker|compose)\b", cmd["run"]) for cmd in commands):
        problem = "docker did not answer, so a docker compose stack of a [[preflight]] may be left. When docker answers, type "
    else:
        return "", False
    return f"{problem}`docker compose -p {project(tmp)} down -v`", left
