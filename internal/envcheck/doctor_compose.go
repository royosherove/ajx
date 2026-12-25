package envcheck

import (
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// DoctorProject is the docker compose project of the doctor with this scratch folder. No other doctor
// has it, here or in a container beside the same docker, so all that carries it is this doctor's.
func DoctorProject(tmp string) string {
	return "ajx-doctor-" + util.Sha256Bytes([]byte(spec.Resolve(tmp)))[:8]
}

// By label, not with `docker compose down`: that reads compose files and wants their variables. Each
// container of compose says whether it is a oneoff; one that only inherits the project from its image does
// not. An image goes only when compose named it after the project. A trial that sets the name itself is
// left alone. A volume goes by its name, not by the label: one with a fixed `name:` can hold the person's
// data by now. The second look: after a cut command docker can still be at work on its last request.
// (Python: doctor_compose.py.)
const (
	askCompose = `[ "$COMPOSE_PROJECT_NAME" = OURS ] && command -v docker >/dev/null || exit 0
of=label=com.docker.compose.project=OURS
ask() {
  c=$(docker ps -aq --filter $of --filter label=com.docker.compose.oneoff) && n=$(docker network ls -q --filter $of) &&
  v=$(docker volume ls -q --filter name=^OURS_) && i=$(docker image ls --filter 'reference=OURS*' --format '{{.Repository}}:{{.Tag}}') || exit 3
  [ -z "$c$n$v" ]
}
`
	removeCompose = `for try in 1 2 3; do
  ask && sleep 2 && ask && break
  [ -z "$c" ] || docker rm -fv $c
  [ -z "$n" ] || docker network rm $n
  [ -z "$v" ] || docker volume rm $v
done
[ -z "$i" ] || docker image rm $i
ask && exit 0
[ -z "$c" ] && exit 2 || exit 1`
)

var saysDocker = regexp.MustCompile(`\b(docker|compose)\b`)

// Commands that start no program of the trial, so no stack: only then docker is not asked. Any other one can
// start compose without a word of it: a script, a Makefile, a tool of the person's.
const look = "\\s*(?:true|(?:test|\\[|command -v) (?:[^;&|<`(\\\\\\n]|>&)*)\\s*"

var onlyLooks = regexp.MustCompile("^" + look + "(?:&&" + look + ")*$")

// RemoveCompose removes the docker compose stack that these preflight commands left in doctor's own project: it
// would hold the ports that the run needs. run runs a command where they ran; cut: a stop or a time limit ended
// one. It says what is wrong when that did not work; left: docker still has containers of it.
// silenced: docker did not answer this doctor in time. From then on it is asked in full only when it
// answers one question in a second: it can be another docker, or one that is back.
func RemoveCompose(commands []M, tmp string, cut bool, run func(cmd M) M, silenced *bool) (problem string, left bool) {
	if !slices.ContainsFunc(commands, func(cmd M) bool { return !onlyLooks.MatchString(util.S(cmd["run"])) }) {
		return "", false
	}
	first := `ask && [ -z "$i" ]`
	if cut {
		first = "ask; exit 1"
	}
	script := func(text string, limit int, where any) M {
		text = strings.ReplaceAll(askCompose+text, "OURS", DoctorProject(tmp))
		return run(M{"run": text, "timeout": limit, "location": where})
	}
	says, silent, late, used, asked := false, false, false, false, map[string]bool{}
	for _, cmd := range commands {
		says = says || saysDocker.MatchString(util.S(cmd["run"])) // shortcut: a script behind a command is not read
		if where := util.S(cmd["location"]); !asked[where] {
			asked[where] = true
			var rec M
			if *silenced {
				rec = script("docker ps -q", 1, where)
			}
			if !util.Truthy(rec["timed_out"]) {
				rec = script(first, 10, where)
			}
			if util.Truthy(rec["timed_out"]) {
				late, *silenced = late || !*silenced, true
				continue
			}
			code, ended := util.Num(rec["exit_code"])
			if silent = silent || !ended || code > 1; code == 1 {
				code, ended = util.Num(script(removeCompose, 120, where)["exit_code"])
				left, used = left || !ended || code == 1 || code == 3, used || code == 2
			}
		}
	}
	switch {
	case left:
		problem = "docker still has the docker compose stack of a [[preflight]], and the run may need its ports. Remove it: "
	case used:
		problem = "docker still has a network or volume of the docker compose stack of a [[preflight]], because something else uses it. When that has ended, type "
	case late:
		problem = "docker did not answer in 10 seconds. If a [[preflight]] started a docker compose stack, it may be left. When docker answers, type "
	case silent && says:
		problem = "docker did not answer, so a docker compose stack of a [[preflight]] may be left. When docker answers, type "
	default:
		return "", false
	}
	of := DoctorProject(tmp) // `down` leaves what `docker compose run` made
	return problem + "`docker rm -fv $(docker ps -aq --filter label=com.docker.compose.oneoff=True --filter label=com.docker.compose.project=" + of + "); docker compose -p " + of + " down; docker volume rm $(docker volume ls -q --filter name=^" + of + "_)`", left
}
