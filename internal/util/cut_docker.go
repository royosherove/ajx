package util

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Only docker's client is a process of a `docker run` (or `docker compose run`), so its
// end by a stop or a time limit leaves the container at work. ajx cannot tell which
// container it was: other people's start in the same seconds. So it says that one may
// still run and where to look, and ends none.
// shortcut: a client that ended before the stop is not seen. The same as cut_docker.py.

const dockerOptions = `(?:(?:-[Hclfp]|--(?:host|config|context|log-level|tlscacert|tlscert|tlskey|file|project-name|project-directory|profile|env-file|` +
	`parallel|ansi|progress|url|connection|root|runroot))\x00[^\x00]*\x00|-[^\x00]*\x00)*`

// dockerRun is the words of a process up to `run`, each with a \0 behind it. One can stand
// before docker: sudo, or the shell of a script of that name.
var dockerRun = regexp.MustCompile(`^(?:[^\x00]*\x00)?(?:[^\x00]*/)?(docker|podman|nerdctl|com\.docker\.cli)(?:-compose)?\x00` + dockerOptions +
	`(?:(?:container|compose)\x00` + dockerOptions + `)*run\x00`)

func wordsOf(pids []int) (words []string) {
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
			words = append(words, string(data))
		}
		return words
	}
	if len(pids) == 0 {
		return nil
	}
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	limit, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	ps := exec.CommandContext(limit, "/bin/ps", "-ww", "-o", "args=", "-p", strings.Join(list, ","))
	ps.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, _ := ps.Output()
	for _, line := range strings.Split(string(out), "\n") {
		words = append(words, strings.Join(strings.Fields(line), "\x00")+"\x00")
	}
	return words
}

// cutDocker says what may still run once these processes of a command have ended. It
// repeats nothing of their words: an address can hold a password.
func cutDocker(pids []int) []Stray {
	for _, words := range wordsOf(pids) {
		if found := dockerRun.FindStringSubmatch(words); found != nil {
			tool := strings.Replace(found[1], "com.docker.cli", "docker", 1)
			return []Stray{{Name: "a container of `" + tool + " run`, cut at " + Now() + " (ajx cannot tell which one: look with `" + tool +
				" ps` at the docker that the command used)"}}
		}
	}
	return nil
}

// below gives the processes that top started, and those that they did.
func below(top int) (pids []int) {
	rows, _ := sessionTable()
	for size := -1; len(pids) > size; {
		size = len(pids)
		for _, r := range rows {
			if (r.parent == top || slices.Contains(pids, r.parent)) && !slices.Contains(pids, r.pid) {
				pids = append(pids, r.pid)
			}
		}
	}
	return pids
}
