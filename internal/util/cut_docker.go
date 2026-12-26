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

// dockerWords is a client with its options (3, 4), what it was asked (5) and what is behind that (6), each word with a \0 behind it.
// sudo can stand before it, or the shell of a script of that name.
const dockerWords = `(?:[^\x00]*/)?(docker|podman|nerdctl|com\.docker\.cli)(-compose)?\x00(` + dockerOptions +
	`)((?:(?:container|compose)\x00` + dockerOptions + `)*)([^\x00]+)\x00((?s:.*))`

var (
	dockerClient = regexp.MustCompile(`^(?:(?:[^\x00]*/)?(?:sudo\x00(?:-[ug]\x00[^\x00]*\x00|-[^\x00]*\x00)*|(?:env|sh|bash|dash|zsh|python[\d.]*)\x00))?` + dockerWords)
	// elsewhere: another docker or another compose project than the trial's commands get.
	elsewhere = regexp.MustCompile(`(?:^|\x00)(?:-[^-\x00]*[Hcp]|--(?:host|context|config|project-name))`)
	// leavesNothing: nothing runs on after these. Any other word is told, one that ajx does not know too.
	leavesNothing = regexp.MustCompile(`^(?:-.*|build|buildx|builder|pull|push|images?|search|login|logout|version|info|ps|ls|inspect|history|config|cp|diff|save|load|` +
		`export|import|commit|tag|manifest|context|volumes?|network|system|plugin|scout|help|compose|container)$`)
	onlyLooks     = regexp.MustCompile(`^(?:logs|events|stats|top|port|wait|attach)$`) // at a container that runs without it
	endsOne       = regexp.MustCompile(`^(?:stop|kill|rm|pause)$`)
	saidWord      = regexp.MustCompile(`^(?:run|create|start|up)$`)
	execContainer = regexp.MustCompile(`^(?:-[dit]*[euw]\x00[^\x00]*\x00|-[dit]*[euw][^\x00]+\x00|-[dit]+\x00|--(?:env|env-file|user|workdir|detach-keys)\x00[^\x00]*\x00|--[a-z-]+=[^\x00]*\x00|--(?:detach|interactive|tty|privileged)\x00)*([A-Za-z0-9][\w.-]*)\x00`)
)

var (
	wordsOf    = processWords            // tests give their own
	exactWords = runtime.GOOS == "linux" // else ps gives one line, and a value with a space in it moves every word behind it
)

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

// cutDocker says what may still run once these processes of a command have ended: one Stray for each
// thing to look for. It repeats nothing of their words but the container of an exec: an address can hold a
// password. ended: the command itself had ended, and this is what it left in the background.
func cutDocker(pids []int, ended bool) (cut []Stray) {
	at := Now()
	for _, words := range wordsOf(pids) {
		found := dockerClient.FindStringSubmatch(words)
		if found == nil || leavesNothing.MatchString(found[5]) || ended && onlyLooks.MatchString(found[5]) {
			continue
		}
		tool, of, box := strings.Replace(found[1], "com.docker.cli", "docker", 1), "", "CONTAINER"
		here, client, away := tool == "docker", tool, ""
		if elsewhere.MatchString(found[3] + found[4]) { // it says so: two with other answers never have one text
			here, away = false, " for another docker or project"
		}
		if found[2] != "" || strings.Contains(found[4], "compose\x00") {
			client += " compose"
			if here {
				of = "compose:" // no container has such a name
			}
		}
		s := Stray{Of: of, Name: "a container of a `" + client + "` command" + away + " that was cut at " + at + " (ajx cannot tell which one: look with `" + tool + " ps` at the docker that the command used)"}
		if of == "" && (onlyLooks.MatchString(found[5]) || endsOne.MatchString(found[5])) {
			s.Of = "looks" // it started nothing: a repeated cleanup counts
		} else if of == "" { // docker is never asked about it: another container can have the same image, words and name
			asked := client
			if saidWord.MatchString(found[5]) { // else it can be a value of the person's
				asked += " " + found[5]
			}
			s.Name = "a container of a `" + asked + "` command" + away + " that was cut at " + at + " (ajx cannot tell whether it still runs: look with `" + tool +
				" ps` at the docker that the command used, end it, then repeat the cleanup with --cleaned-by-hand)"
		}
		if found[5] == "exec" {
			where := "a container (`" + tool + " ps` shows which there are)"
			if name := execContainer.FindStringSubmatch(found[6]); name != nil && client == tool && exactWords {
				where, box = "the container "+name[1], name[1]
				if here {
					of = box
				}
			}
			s = Stray{Of: "exec " + of, Name: "a command inside " + where + ", whose `" + client + " exec`" + away + " was cut at " + at + " (an agent there can go on working and spending: `" +
				tool + " top " + box + "` shows it, `" + tool + " restart " + box + "` ends it and all else in there. Then repeat the cleanup with --cleaned-by-hand)"}
		}
		if !slices.Contains(cut, s) {
			cut = append(cut, s)
		}
	}
	return cut
}

// DockerWorker says before the start what a stop does not end when these words start the worker through docker; else "".
func DockerWorker(words []string) string {
	words = strings.Fields(strings.Join(words, " "))
	for i := range words {
		found := dockerClient.FindStringSubmatch(strings.Join(words[i:], "\x00") + "\x00")
		if found != nil && slices.Contains([]string{"exec", "run", "start"}, found[5]) { // `ssh docker cd x`: a host
			return "starts the worker through " + found[1] + ", so a stop or a time limit ends only the client here, and the agent in the container can go on working and " +
				"spending until you end it there (`" + found[1] + " restart CONTAINER`)"
		}
	}
	return ""
}

// atWork: the worker itself has not ended. Its owner's last word stays unread here: the stop that follows needs it.
func (rec ProcessRecord) atWork() bool {
	reply, err := processCall(rec, "status")
	if err != nil {
		return lineTo(rec) != nil // an owner of this ajx that is slow to answer
	}
	return !reply.Ended && len(reply.Result) == 0
}

// CutOnRecord is what CutOf kept.
func CutOnRecord(path string) (cut []Stray) {
	if rec, err := readLaunch(path); err == nil {
		for _, c := range rec.Cut {
			cut = append(cut, Stray{Name: c.Name, Of: c.Of})
		}
	}
	return cut
}

// CutOf is what cutDocker says of the worker of a launch record, asked once, before its first stop, and kept there.
func CutOf(path string) []Stray {
	defer lockRecord(path)()
	rec, err := readLaunch(path)
	if err == nil && rec.Cut == nil && rec.OwnDocker && !rec.Stopped && rec.PID > 1 && rec.atWork() {
		for _, s := range cutDocker(below(rec.PID), false) {
			rec.Cut = append(rec.Cut, CutClient{Name: s.Name, Of: s.Of})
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
