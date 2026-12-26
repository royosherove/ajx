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

// Only docker's client is a process of a `docker run`, `docker compose up` or `docker exec`, so
// its end by a stop or a time limit leaves the container, or the command in it, at work. ajx cannot
// tell which container it was: other people's start in the same seconds. So whatever the client was
// asked, ajx says that something may still run and where to look, and ends none.
// shortcut: a client that ended before the stop is not seen, nor a program that speaks to docker
// without a client. The same as cut_docker.py.

const dockerOptions = `(?:(?:-[Hclfp]|--(?:host|config|context|log-level|tlscacert|tlscert|tlskey|file|project-name|project-directory|profile|env-file|` +
	`parallel|ansi|progress|url|connection|root|runroot))\x00[^\x00]*\x00|-[^\x00]*\x00)*`

// dockerWords is a client with what it was asked (4) and what is behind that (5), each word with a \0 behind it.
// sudo can stand before it, or the shell of a script of that name.
const dockerWords = `(?:[^\x00]*/)?(docker|podman|nerdctl|com\.docker\.cli)(-compose)?\x00` + dockerOptions +
	`((?:(?:container|compose)\x00` + dockerOptions + `)*)([^\x00]+)\x00((?s:.*))`

var (
	dockerClient = regexp.MustCompile(`^(?:(?:[^\x00]*/)?(?:sudo\x00(?:-[ug]\x00[^\x00]*\x00|-[^\x00]*\x00)*|(?:env|sh|bash|dash|zsh|python[\d.]*)\x00))?` + dockerWords)
	dockerInside = regexp.MustCompile(`(?:^|\x00)` + dockerWords)
	// leavesNothing: nothing runs on after these. Any other word is told, one that ajx does not know too.
	leavesNothing = regexp.MustCompile(`^(?:-.*|build|buildx|builder|pull|push|images?|search|login|logout|version|info|ps|ls|inspect|history|config|cp|diff|save|load|` +
		`export|import|commit|tag|manifest|context|volumes?|network|system|plugin|scout|help|compose|container)$`)
	onlyLooks     = regexp.MustCompile(`^(?:logs|events|stats|top|port|wait|attach)$`) // at a container that runs without it
	execContainer = regexp.MustCompile(`^(?:-\w*[euw]\x00[^\x00]*\x00|--(?:env|env-file|user|workdir|detach-keys)\x00[^\x00]*\x00|-[^\x00]*\x00)*([A-Za-z0-9][\w.-]*)\x00`)
)

var wordsOf = processWords // tests give their own

func processWords(pids []int) (words []string) {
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

// cutDocker says what may still run once these processes of a command have ended, in one Stray
// for all of them. It repeats nothing of their words but the container of an exec: an address can hold a
// password. ended: the command itself had ended, and this is what it left in the background.
func cutDocker(pids []int, ended bool) (cut []Stray) {
	for _, words := range wordsOf(pids) {
		found := dockerClient.FindStringSubmatch(words)
		if found == nil || leavesNothing.MatchString(found[4]) || ended && onlyLooks.MatchString(found[4]) {
			continue
		}
		tool, of := strings.Replace(found[1], "com.docker.cli", "docker", 1), ""
		if found[2] != "" || strings.Contains(found[3], "compose\x00") {
			of = "compose"
		}
		if found[4] != "exec" {
			if cut == nil {
				cut = []Stray{{Of: of, Name: "a container of a `" + tool + "` command that was cut at " + Now() + " (ajx cannot tell which one: look with `" + tool +
					" ps` at the docker that the command used)"}}
			}
			continue
		}
		where, box := "a container (`"+tool+" ps` shows which there are)", "CONTAINER"
		if name := execContainer.FindStringSubmatch(found[5]); name != nil && of == "" {
			where, box = "the container "+name[1], name[1]
			of = name[1]
		}
		return []Stray{{Of: "exec " + of, Name: "a command inside " + where + ", whose `" + tool + " exec` was cut at " + Now() + " (an agent there can go on working and spending: `" +
			tool + " top " + box + "` shows it, `" + tool + " restart " + box + "` ends it and all else in there. Then repeat the cleanup with --cleaned-by-hand)"}}
	}
	return cut
}

// EndsWith reports whether a cleanup with this command, which ended well, plainly ended what s names:
// `docker compose down` for what compose started, `docker rm -f NAME` for a command in that container.
func (s Stray) EndsWith(command string) bool {
	if name, exec := strings.CutPrefix(s.Of, "exec "); exec && name != "" && name != "compose" {
		return regexp.MustCompile(`\b(?:docker|podman|nerdctl)\s+(?:container\s+)?(?:rm|stop|kill|restart)\s(?:[^\n;&|]*\s)?["']?` + regexp.QuoteMeta(name) + `["']?(?:[\s;&|]|$)`).MatchString(command)
	}
	return strings.HasSuffix(s.Of, "compose") && composeDown.MatchString(command)
}

var composeDown = regexp.MustCompile(`\bcompose\b[^\n;&|]*\sdown\b`)

// DockerWorker says before the start what a stop does not end when these words start the worker through docker; else "".
func DockerWorker(words []string) string {
	found := dockerInside.FindStringSubmatch(strings.Join(strings.Fields(strings.Join(words, " ")), "\x00") + "\x00")
	if found == nil || leavesNothing.MatchString(found[4]) {
		return ""
	}
	return "starts the worker through " + found[1] + ", so a stop or a time limit ends only the client here, and the agent in the container can go on working and " +
		"spending until you end it there (`" + found[1] + " restart CONTAINER`)"
}

// CutOnRecord is what CutOf kept.
func CutOnRecord(path string) []Stray {
	if rec, err := readLaunch(path); err == nil && rec.Cut != nil {
		return []Stray{{Name: rec.Cut.Name, Of: rec.Cut.Of}}
	}
	return nil
}

// CutOf is what cutDocker says of the worker of a launch record, asked once, before its first stop, and kept there.
func CutOf(path string) []Stray {
	defer lockRecord(path)()
	rec, err := readLaunch(path)
	if err == nil && rec.Cut == nil && rec.OwnDocker && !rec.Stopped && rec.PID > 1 && RecordedWorker(path) == WorkerRuns {
		for _, s := range cutDocker(below(rec.PID), false) {
			rec.Cut = &CutClient{Name: s.Name, Of: s.Of}
			_ = writeLaunch(path, rec) // a full disk does not stop a stop
		}
	}
	return CutOnRecord(path)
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
