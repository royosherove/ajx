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
	"sync"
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
	execContainer = regexp.MustCompile(`^(?:-[dit]*[euw]\x00[^\x00]*\x00|-[dit]*[euw][^\x00]+\x00|-[dit]+\x00|--(?:env|env-file|user|workdir|detach-keys)\x00[^\x00]*\x00|--[a-z-]+=[^\x00]*\x00|--(?:detach|interactive|tty|privileged)\x00)*([A-Za-z0-9][\w.-]*)\x00`)
)

var (
	wordsOf    = processWords            // tests give their own
	exactWords = runtime.GOOS == "linux" // else ps gives one line, and a value with a space in it moves every word behind it
)

// AskedOfDocker is what a cut client of the trial's own docker was asked: `run`, `start`, and the words behind it.
type AskedOfDocker struct {
	Verb  string
	Words []string
	Since time.Time // when it began; zero: not known
}

// askedOfDocker keeps that by Stray.Name, in this process only: the words can hold a password.
var askedOfDocker = struct {
	sync.Mutex
	of   map[string][]AskedOfDocker
	last time.Time // see cutAt
}{of: map[string][]AskedOfDocker{}}

// CutAsked is what the clients of a Stray were asked; nil when another process cut them, or docker cannot be asked.
func CutAsked(name string) []AskedOfDocker {
	askedOfDocker.Lock()
	defer askedOfDocker.Unlock()
	return slices.Clone(askedOfDocker.of[name])
}

const cannotTell = " (ajx cannot tell which one"

// CutShown is the text of a Stray once docker was asked. ids: what fits it; none: docker did not answer. sure: it is this
// attempt's own. Else it can be the person's or another attempt's, so no command that ends one is printed.
func CutShown(name string, ids []string, sure bool) string {
	var short []string
	for _, id := range ids {
		short = append(short, id[:min(12, len(id))])
	}
	what, _, _ := strings.Cut(name, cannotTell)
	if len(ids) == 0 {
		return what + " (docker could not be asked, so ajx cannot tell whether it still runs: look with `docker ps`)"
	}
	if sure {
		return what + " (docker shows it as `" + short[0] + "`: `docker rm -f " + short[0] + "` ends it)"
	}
	return what + " (docker shows what fits the command: `" + strings.Join(short, "`, `") + "`. ajx cannot tell whether that is this one or another one of yours: look with `docker ps` " +
		"before you end any. When none of them is this one, repeat the cleanup with --cleaned-by-hand)"
}

// SameCut: the row of a run that has this text is about that Stray, also since docker was asked.
func SameCut(row, name string) bool {
	what, _, found := strings.Cut(name, cannotTell)
	return row == name || found && strings.HasPrefix(row, what+" (docker ")
}

// DockerBoxFormat makes `docker inspect` give each container as one DockerBox.
const DockerBoxFormat = `{"id":{{json .Id}},"name":{{json .Name}},"created":{{json .Created}},"image":{{json .Config.Image}},"cmd":{{json .Config.Cmd}},` +
	`"env":{{json .Config.Env}},"labels":{{json .Config.Labels}},"binds":{{json .HostConfig.Binds}}}`

type DockerBox struct {
	ID, Name, Image string
	Created         time.Time
	Cmd, Env, Binds []string
	Labels          map[string]string
}

// options gives what stood before the image, and whether this image ran with these words; quotes and line ends can be lost.
func (a AskedOfDocker) options(c DockerBox) ([]string, bool) {
	ran := strings.Join(strings.Fields(strings.Join(c.Cmd, " ")), " ")
	for i, w := range a.Words {
		if rest := strings.Join(a.Words[i+1:], " "); w == c.Image && (rest == "" || rest == ran) {
			return a.Words[:i], true
		}
	}
	return nil, false
}

// holds is what a container shows of the options of its command.
func (c DockerBox) holds() []string {
	all := slices.Concat(c.Env, c.Binds, []string{strings.TrimPrefix(c.Name, "/")})
	for k, v := range c.Labels {
		all = append(all, k+"="+v)
	}
	for i, hold := range all {
		all[i] = strings.Join(strings.Fields(hold), " ")
	}
	return all
}

var givesHold = regexp.MustCompile(`^(?:--(name|label|env|volume)(?:=(.*))?|-[dit]*([lev])=?(.*))$`)

// Fits tells how well this container fits what the client was asked, 0: not at all. The client alone knows its number. The one
// that it left has the name, labels and variables that the command gave, and no other one has more of the rest.
func (a AskedOfDocker) Fits(c DockerBox) (how int) {
	name := strings.TrimPrefix(c.Name, "/")
	if a.Verb != "run" && a.Verb != "create" { // `logs`, `wait` and the like only look: one that was there before the whole command is not its own
		if (a.Verb == "start" || !a.Since.IsZero() && !c.Created.Before(a.Since)) && slices.ContainsFunc(a.Words, func(w string) bool { return w == name || len(w) > 2 && strings.HasPrefix(c.ID, w) }) {
			return 1
		}
		return 0
	}
	options, ran := a.options(c)
	if !ran || c.Created.Before(a.Since.Add(-10*time.Second)) { // the clocks are read apart
		return 0
	}
	how = 1
	for i, w := range options {
		found := givesHold.FindStringSubmatch(w)
		if found == nil {
			continue
		}
		value, kind := found[2]+found[4], found[1]+found[3]
		if value == "" && i+1 < len(options) {
			value = options[i+1]
		}
		key, _, sets := strings.Cut(value, "=")
		again := slices.ContainsFunc(options[min(i+2, len(options)):], func(later string) bool { return strings.Contains(later, key+"=") }) // the last one counts
		if slices.ContainsFunc(c.holds(), func(hold string) bool {
			return hold == value || hold == value+"=" || strings.HasPrefix(hold, value+" ")
		}) {
			how++
		} else if kind == "name" || !again && (kind[0] == 'l' || kind[0] == 'e' && sets) { // `-e K` takes what is set, a volume can have another form
			return 0
		}
	}
	return how
}

// Owns: no other container can be this one. It holds a mark of the attempt (its run token, its workspace), or it was made since
// the client began, with the name that the client gave.
func (a AskedOfDocker) Owns(c DockerBox, marks ...string) bool {
	if slices.ContainsFunc(append(c.holds(), c.Cmd...), func(text string) bool {
		return slices.ContainsFunc(marks, func(mark string) bool { return mark != "" && strings.Contains(text, mark) })
	}) {
		return true
	}
	options, ran := a.options(c)
	named := slices.ContainsFunc(options, func(w string) bool { return w == "--name" || strings.HasPrefix(w, "--name=") }) // Fits: it is this one
	return (a.Verb == "run" || a.Verb == "create") && ran && named && !a.Since.IsZero() && !c.Created.Before(a.Since)
}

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

// cutAt is now, but never the same twice: two attempts that are cut at once must not have one text.
func cutAt() string {
	askedOfDocker.Lock()
	defer askedOfDocker.Unlock()
	at := time.Now().Truncate(time.Millisecond)
	if !at.After(askedOfDocker.last) {
		at = askedOfDocker.last.Add(time.Millisecond)
	}
	askedOfDocker.last = at
	return FormatTS(at)
}

// cutDocker says what may still run once these processes of a command have ended: one Stray for each
// thing to look for. It repeats nothing of their words but the container of an exec: an address can hold a
// password. ended: the command itself had ended, and this is what it left in the background.
func cutDocker(pids []int, ended bool) (cut []Stray) {
	at, all := cutAt(), wordsOf(pids)
	for n, words := range all {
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
		s := Stray{Of: of, Name: "a container of a `" + client + "` command" + away + " that was cut at " + at + cannotTell + ": look with `" + tool + " ps` at the docker that the command used)"}
		if here && of == "" && found[5] != "exec" {
			makes := found[5] == "run" || found[5] == "create"
			asked := AskedOfDocker{Verb: found[5], Words: strings.Fields(strings.ReplaceAll(found[6], "\x00", " "))}
			its := pids
			if makes && runtime.GOOS == "linux" && len(all) == len(pids) { // else ps gives them in its own order: the oldest one counts
				its = pids[n : n+1]
			}
			for _, pid := range its {
				if _, began := ProcessStart(pid); !began.IsZero() && (asked.Since.IsZero() || began.Before(asked.Since)) {
					asked.Since = began
				}
			}
			askedOfDocker.Lock()
			askedOfDocker.of[s.Name] = append(askedOfDocker.of[s.Name], asked)
			askedOfDocker.Unlock()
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
