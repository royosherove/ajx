package environments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// dockerLostWait bounds how long a Docker that gives no answer is asked what
// became of a command (a variable for tests).
var dockerLostWait = time.Minute

// outlivedDocker is the note on a command whose client lost Docker.
func outlivedDocker(what string) string {
	return "the connection to Docker was lost while " + what + " ran; ajx waited for the end of " + what +
		". What it printed after the loss is not in this record"
}

// startedExec is the last `docker exec` that Wrap made: the mark by which Docker's
// events name it, and the container as it was then.
type startedExec struct {
	mark, container, since string
	id                     string   // Docker's own id of it, once that is known
	others                 []string // the ids of commands that ran in the container before it
	learned                chan string
	enough                 context.CancelFunc // no more looking for the id
}

// learnIn is when a running command is looked up in Docker's event log. That
// log holds the last 256 events of the whole machine, so the start of a long
// command is soon gone from it.
const learnIn = time.Second

// learnID finds Docker's id of e while it runs.
func learnID(ctx context.Context, prefix []string, e startedExec) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(learnIn):
	}
	log := followEvents(prefix, e)
	defer log.stop()
	for i := range 50 {
		if ends := readEvents(log.text(), e); ends.id != "" {
			e.learned <- ends.id
			return
		} else if i%10 == 9 && !ends.any { // no such log: the only new command that runs is this one
			result, err := runManagement(ctx, append(slices.Clone(prefix), "container", "inspect", "--format", "{{json .ExecIDs}}", e.container),
				managerEnv(), 5, "container", true)
			var live []string
			if err == nil && json.Unmarshal([]byte(result.Stdout), &live) == nil {
				if live = slices.DeleteFunc(live, func(id string) bool { return slices.Contains(e.others, id) }); len(live) == 1 {
					e.learned <- live[0]
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// eventLog is Docker's event log of one container's commands: what it holds
// and what comes. It is read as a stream, without an end in time, for that
// would need Docker's clock, and a virtual machine has a clock of its own.
type eventLog struct {
	mu     sync.Mutex
	data   bytes.Buffer
	cancel context.CancelFunc
	ended  chan struct{} // closed when the docker client ended
}

func (l *eventLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Write(p)
}

func (l *eventLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.String()
}

func (l *eventLog) stop() {
	l.cancel()
	<-l.ended
}

func followEvents(prefix []string, e startedExec) *eventLog {
	ctx, cancel := context.WithCancel(context.Background())
	l := &eventLog{cancel: cancel, ended: make(chan struct{})}
	argv := append(slices.Clone(prefix), eventsArgv(e)...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env, cmd.Stdout, cmd.WaitDelay = util.EnvList(managerEnv()), l, time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // a terminal's Ctrl-C reaches ajx only
	go func() {
		defer close(l.ended)
		_ = cmd.Run()
	}()
	return l
}

// execEnds is what Docker's event log says of a container's commands.
type execEnds struct {
	id        string           // Docker's id of the marked command, "" when the log does not name it
	code      *int64           // its exit code, once it ended
	unnamed   map[string]int64 // the exit codes of commands of which the log does not hold the start
	last      string           // the last of those
	ended     []string         // every command that ended
	unstarted bool             // the log holds that the marked command was made, not that it was started
	any       bool             // the log holds something about this container's commands
}

// eventsArgv asks for the removal of the container too: a client that a kill
// of ajx left alone ends when it has something to write.
func eventsArgv(e startedExec) []string {
	return []string{"events", "--since", "0", "--filter", "container=" + e.container, "--filter", "event=exec_create",
		"--filter", "event=exec_start", "--filter", "event=exec_die", "--filter", "event=destroy", "--format", "{{json .}}"}
}

// events gives a function that reads the log so far, and one that ends that
// and notes a log that says nothing: one that Docker refuses is not asked
// again, and one that stays silent three times.
func (r *EnvironmentRunner) events(handle util.M, e startedExec) (func() string, func()) {
	if r.faked {
		return func() string {
			result, err := r.docker(eventsArgv(e), handle, 5)
			if err != nil || result.Code != 0 {
				return ""
			}
			return result.Stdout
		}, func() {}
	}
	prefix, err := r.dockerPrefix(handle)
	if r.noLog() || err != nil {
		return func() string { return "" }, func() {}
	}
	log, since := followEvents(prefix, e), time.Now()
	return func() string {
			select {
			case <-log.ended: // it lost Docker too
				if text := log.text(); time.Since(since) < time.Second || text != "" && readEvents(text, e).code != nil {
					return text
				}
				log, since = followEvents(prefix, e), time.Now()
			default:
				if log.text() == "" && time.Since(since) > 10*time.Second { // a connection that went mute
					log.stop()
					log, since = followEvents(prefix, e), time.Now()
				}
			}
			return log.text()
		}, func() {
			select {
			case <-log.ended:
				r.silentLogs = 3
			default:
				r.silentLogs++
			}
			if log.stop(); log.text() != "" {
				r.silentLogs = 0
			}
		}
}

func readEvents(log string, e startedExec) execEnds {
	ends, named := execEnds{id: e.id, unnamed: map[string]int64{}}, map[string]bool{}
	for _, line := range strings.Split(log, "\n") {
		var event struct {
			Action string
			Actor  struct{ Attributes map[string]string }
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Actor.Attributes["execID"] == "" {
			continue
		}
		ends.any = true
		id := event.Actor.Attributes["execID"]
		if strings.HasPrefix(event.Action, "exec_create") {
			named[id] = true
			if strings.Contains(event.Action, " "+e.mark) {
				ends.id, ends.unstarted = id, true
			}
			continue
		}
		if strings.HasPrefix(event.Action, "exec_start") {
			ends.unstarted = ends.unstarted && id != ends.id
			continue
		}
		if code, err := strconv.ParseInt(event.Actor.Attributes["exitCode"], 10, 64); err == nil {
			ends.ended = append(ends.ended, id)
			if id == ends.id {
				ends.code = &code
			} else if !named[id] {
				ends.unnamed[id], ends.last = code, id
			}
		}
	}
	return ends
}

// settle asks Docker how the last wrapped command really ended. The exit code
// of the docker client is not the command's: a client that loses its stream
// ends with 0 while the command goes on, and one that loses Docker ends with a
// code of its own.
//
// It returns the command's exit code, waiting for a command that outlived its
// client (note says so), or timedOut at until, or problem: why no exit code of
// the command is known.
func (r *EnvironmentRunner) settle(ctx *plugin.Ctx, what string, code int64, stderr string, until time.Time) (own int64, note, problem string, timedOut bool, err error) {
	e := r.started
	if r.backend != "container" || e.mark == "" {
		return code, "", "", false, nil
	}
	handle, err := r.handle(ctx, true)
	if err != nil {
		return code, "", err.Error(), false, nil
	}
	if e.enough != nil {
		e.enough()
	}
	defer r.stopWith(ctx)()
	var silent, seen, idle time.Time
	waited, lost, alive, ends := false, false, false, execEnds{}
	defer func() {
		if r.ended == nil {
			r.ended = map[string]bool{}
		}
		for _, id := range ends.ended {
			r.ended[id] = true
		}
	}()
	log, enough := r.events(handle, e)
	defer enough()
	began := time.Now()
	for looks := 0; ; looks++ {
		if e.id == "" && e.learned != nil {
			select {
			case e.id = <-e.learned:
			default:
			}
		}
		ends = readEvents(log(), e)
		for ends.code == nil && looks == 0 && !r.faked && !r.noLog() && time.Since(began) < time.Second && ctx.Context().Err() == nil {
			time.Sleep(5 * time.Millisecond) // the usual case: the log is about to say it
			ends = readEvents(log(), e)
		}
		e.id = ends.id     // the log forgets
		if ends.id == "" { // it can only be one that ended since the last command
			for id := range r.ended {
				delete(ends.unnamed, id)
			}
			for _, c := range ends.unnamed { // a lost client also ends with 0: then nothing more may say so
				if c == code && (code != 0 || !waited && !lost) {
					ends.code = &c
				}
			}
		}
		data, err := util.M(nil), error(nil)
		// 137 is also how a command ends when its container does.
		if ends.code == nil || *ends.code == 137 {
			data, err = r.find(handle, "")
		} else {
			own = *ends.code
			if waited || lost || own != code {
				note = outlivedDocker(what)
			}
			return own, note, "", false, nil
		}
		if ctx.Context().Err() != nil || util.Interrupted(err) {
			return code, "", "", false, util.ErrInterrupted
		}
		if err != nil {
			if silent.IsZero() {
				silent, lost = time.Now(), true
				ctx.Say(fmt.Sprintf("the connection to Docker was lost while %s ran (%s); asking again for up to %.0f seconds", what,
					util.OneLine(pyStrErr(err), 200), dockerLostWait.Seconds()))
			}
			if r.hurried > 0 || time.Since(silent) > dockerLostWait || !until.IsZero() && time.Now().After(until) {
				return code, "", fmt.Sprintf("Docker gave no answer after the connection to it was lost, so ajx does not know how "+
					"%s ended (%s)", what, util.OneLine(pyStrErr(err), 200)), false, nil
			}
		} else if gone := r.containerGone(handle, e, data, what); gone != "" {
			return code, "", gone, false, nil
		} else {
			silent = time.Time{}
			live := slices.DeleteFunc(util.Strings(data["ExecIDs"]), func(id string) bool { return slices.Contains(e.others, id) })
			young := time.Since(began) < 2*time.Second && !r.noLog() && !r.faked
			if idle.IsZero() || len(live) > 0 {
				idle = time.Now()
			}
			latest, one := ends.unnamed[ends.last]
			alive = false
			switch {
			case ends.unstarted && ends.code == nil && !young && code != 0:
				return code, "", "the connection to Docker was lost before " + what + " was started", false, nil
			case len(live) > 0 && (ends.id == "" || util.Contains(live, ends.id)):
				alive = true
				if seen.IsZero() {
					seen = time.Now()
				} else if !waited && time.Since(seen) > 300*time.Millisecond && (ends.id != "" || ends.any || !young) { // it can end a moment after its client
					waited = true
					ctx.Say("the connection to Docker was lost, but " + what + " still runs in the container; ajx waits for its end or its time limit")
				}
			case ends.code != nil: // 137, and the container lives: look twice, for its processes end a moment before it
				if looks >= 4 {
					if *ends.code != code {
						note = outlivedDocker(what)
					}
					return *ends.code, note, "", false, nil
				}
			case strings.Contains(stderr, "OCI runtime exec failed"):
				return code, "", "Docker could not start " + what + ": " + util.DockerClientWords(stderr), false, nil
			case time.Since(idle) < 2*time.Second && !r.noLog() && !r.faked: // the log can still be on its way
			case code > 0 && !waited && util.DockerClientWords(stderr) == "":
				return code, "", "", false, nil
			case ends.id == "" && one && len(ends.unnamed) == 1: // the log is too short to name the command: this one ended last
				if waited {
					note = outlivedDocker(what)
				}
				return latest, note, "", false, nil
			case !ends.any && code == 0 && !waited: // an engine without such a log
				return code, "", "", false, nil
			default:
				return code, "", "Docker does not say how " + what + " ended: " + util.OrStr(util.DockerClientWords(stderr), "the connection to it was lost"), false, nil
			}
		}
		if alive && !until.IsZero() && time.Now().After(until) { // a client that ended in time is no time limit
			if e.id == "" {
				return code, "", "Docker does not say which command still runs in the container, so ajx does not know how " + what + " ended", false, nil
			}
			return code, note, "", true, nil
		}
		pause := 100 * time.Millisecond
		if looks > 20 {
			pause = time.Second
		}
		select {
		case <-ctx.Context().Done():
			return code, "", "", false, util.ErrInterrupted
		case <-time.After(pause):
		}
	}
}

// Gone reports that Docker knows no container of this attempt any more.
func (r *EnvironmentRunner) Gone(ctx *plugin.Ctx) bool {
	if r.backend != "container" {
		return false
	}
	handle, err := r.handle(ctx, true)
	if err != nil {
		return false
	}
	data, err := r.find(handle, "")
	return err == nil && data == nil
}

// noLog: Docker's event log says nothing about commands.
func (r *EnvironmentRunner) noLog() bool { return r.silentLogs >= 3 }

// containerGone says why a command that was started in the container had no end
// of its own; "" while that same container runs.
func (r *EnvironmentRunner) containerGone(handle util.M, e startedExec, data util.M, what string) string {
	expires, _ := util.Num(handle["expires_at"])
	switch {
	case timeNow() >= expires || data == nil && timeNow() >= expires-2:
		return fmt.Sprintf("the container had ended (lifetime_seconds = %d)", r.limitInt("lifetime_seconds"))
	case data == nil || util.S(data["Id"]) != e.container:
		return "the container was gone before the end of " + what + " (it was removed, or Docker was restarted)"
	case util.Get(data, "State", "Running") != true:
		return "the container was stopped, restarted or removed while " + what + " ran"
	case util.S(util.Get(data, "State", "StartedAt")) != e.since:
		return "the container was restarted while " + what + " ran"
	}
	return ""
}

// SettleWorker is settle for a worker that was launched through Wrap.
func (r *EnvironmentRunner) SettleWorker(ctx *plugin.Ctx, _ []string, errPath string, proc util.M, until time.Time) (string, error) {
	if r.backend != "container" {
		return "", nil
	}
	data, _ := os.ReadFile(errPath)
	code, note, problem, timedOut, err := r.settle(ctx, "the worker", int64(util.Int(proc["exit_code"], -1)), util.Tail(string(data), 4000), until)
	if err != nil || problem != "" {
		return problem, err
	}
	proc["exit_code"], proc["timed_out"] = code, timedOut
	if note != "" {
		proc["docker_note"] = note
	}
	if note != "" || timedOut {
		proc["stopped_at"] = util.Now()
	}
	return "", nil
}
