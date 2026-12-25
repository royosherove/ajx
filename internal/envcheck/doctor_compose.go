package envcheck

import (
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// DoctorProject is the docker compose project of the doctor with this scratch folder. No other doctor
// has it, here or in a container beside the same docker, so all that carries it is this doctor's.
func DoctorProject(tmp string) string {
	return "ajx-doctor-" + util.Sha256Bytes([]byte(spec.Resolve(tmp)))[:8]
}

// By label, not with `docker compose down`: that reads compose files and wants their variables. An image goes
// only when compose named it after the project. A trial that sets the name itself is left alone. SETTLED: after
// a cut command docker can still be at work on its last request. (Python: doctor_compose.py.)
const removeCompose = `[ "$COMPOSE_PROJECT_NAME" = OURS ] && command -v docker >/dev/null || exit 0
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
ask`

var saysDocker = regexp.MustCompile(`\b(docker|compose)\b`)

// RemoveCompose removes the docker compose stack that these preflight commands left in doctor's own project: it
// would hold the ports that the run needs. run runs a command where they ran; cut: a stop or a time limit ended
// one. It says what is wrong when that did not work; left: docker still has some of it.
func RemoveCompose(commands []M, tmp string, cut bool, run func(cmd M) M) (problem string, left bool) {
	settled, says, silent, asked := map[bool]string{true: "sleep 2 && ask", false: "true"}[cut], false, false, map[string]bool{}
	for _, cmd := range commands {
		says = says || saysDocker.MatchString(util.S(cmd["run"]))
		if where := util.S(cmd["location"]); !asked[where] {
			asked[where] = true
			script := strings.NewReplacer("OURS", DoctorProject(tmp), "SETTLED", settled).Replace(removeCompose)
			code, ended := util.Num(run(M{"run": script, "timeout": 20, "location": where})["exit_code"])
			left, silent = left || code == 1, silent || !ended || code > 1
		}
	}
	if left {
		problem = "docker still has the docker compose stack of a [[preflight]], and the run may need its ports. Remove it: "
	} else if silent && says {
		problem = "docker did not answer, so a docker compose stack of a [[preflight]] may be left. When docker answers, type "
	} else {
		return "", false
	}
	return problem + "`docker compose -p " + DoctorProject(tmp) + " down -v`", left
}
