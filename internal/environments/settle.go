package environments

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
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
}

// clientTrouble is what the docker client itself writes when a command did not
// end by its own.
var clientTrouble = regexp.MustCompile(`(?m)^(Error response from daemon|error during connect|Cannot connect to the Docker daemon|` +
	`error waiting|unexpected EOF|OCI runtime exec failed|.*level=error msg=)|connection reset by peer|broken pipe|use of closed network connection`)

// execEnds reads what Docker's event log says of a container's commands:
// whether the marked one is known there, its exit code once it ended, and the
// exit code of the last command that ended.
type execEnds struct {
	id         string // Docker's id of the marked command, "" when the log does not name it
	code, last *int64
	any        bool // the log holds something about this container's commands
}

func (r *EnvironmentRunner) execEnds(handle util.M, e startedExec) (ends execEnds, err error) {
	until := time.Now().Add(r.clockSkew)
	result, err := r.docker([]string{"events", "--since", "0", "--until", fmt.Sprintf("%d.%09d", until.Unix(), until.Nanosecond()),
		"--filter", "container=" + e.container, "--filter", "event=exec_create", "--filter", "event=exec_die",
		"--format", "{{json .}}"}, handle, 5)
	if err != nil || result.Code != 0 {
		return ends, err
	}
	for _, line := range strings.Split(result.Stdout, "\n") {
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
			if strings.Contains(event.Action, " "+e.mark) {
				ends.id = id
			}
			continue
		}
		if code, err := strconv.ParseInt(event.Actor.Attributes["exitCode"], 10, 64); err == nil {
			ends.last = &code
			if id == ends.id {
				ends.code = &code
			}
		}
	}
	return ends, nil
}

// daemonSkew learns how far Docker's clock is from this one (a virtual machine
// can lag): its event log is asked by its own time.
func (r *EnvironmentRunner) daemonSkew(handle util.M) {
	r.skewKnown = true
	result, err := r.docker([]string{"info", "--format", "{{.SystemTime}}"}, handle, 10)
	if err != nil || result.Code != 0 {
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(result.Stdout)); err == nil {
		r.clockSkew = time.Until(at)
	}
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
	defer r.stopWith(ctx)()
	var silent, seen time.Time
	waited := false
	for looks := 0; ; looks++ {
		ends, _ := r.execEnds(handle, e)
		data, err := util.M(nil), error(nil)
		// 137 is also how a command ends when its container does.
		if ends.code == nil || *ends.code == 137 {
			data, err = r.find(handle, "")
		} else {
			own = *ends.code
			if waited || !silent.IsZero() || own != code {
				note = outlivedDocker(what)
			}
			return own, note, "", false, nil
		}
		if ctx.Context().Err() != nil || util.Interrupted(err) {
			return code, "", "", false, util.ErrInterrupted
		}
		if err != nil {
			if silent.IsZero() {
				silent = time.Now()
				ctx.Say(fmt.Sprintf("the connection to Docker was lost while %s ran (%s); asking again for up to %.0f seconds", what,
					util.OneLine(pyStrErr(err), 200), dockerLostWait.Seconds()))
			}
			if r.hurried > 0 || time.Since(silent) > dockerLostWait {
				return code, "", fmt.Sprintf("Docker gave no answer after the connection to it was lost, so ajx does not know how "+
					"%s ended (%s)", what, util.OneLine(pyStrErr(err), 200)), false, nil
			}
		} else if gone := r.containerGone(handle, e, data, what); gone != "" {
			return code, "", gone, false, nil
		} else {
			live := util.Strings(data["ExecIDs"])
			switch {
			case len(live) > 0 && (ends.id == "" || util.Contains(live, ends.id)):
				if seen.IsZero() {
					seen = time.Now()
				} else if !waited && time.Since(seen) > 300*time.Millisecond { // it can end a moment after its client
					waited = true
					ctx.Say("the connection to Docker was lost, but " + what + " still runs in the container; ajx waits for its end or its time limit")
				}
			case ends.code != nil: // 137, and the container lives: look twice, for its processes end a moment before it
				if looks >= 4 {
					return *ends.code, note, "", false, nil
				}
			case strings.Contains(stderr, "OCI runtime exec failed"):
				return code, "", "Docker could not start " + what + ": " + stderrTail(stderr), false, nil
			case !r.skewKnown:
				r.daemonSkew(handle)
				continue
			case ends.id != "" && looks < 20: // the log is written a moment after the stream closes
			case code != 0 && !clientTrouble.MatchString(stderr):
				return code, "", "", false, nil
			case ends.id == "" && ends.last != nil && code == 0 && !waited:
				return *ends.last, "", "", false, nil // the log is too short to name the command; this is the last that ended
			case !ends.any && code == 0 && !waited: // an engine without such a log
				return code, "", "", false, nil
			default:
				return code, "", "Docker does not say how " + what + " ended: " + util.OrStr(stderrTail(stderr), "the connection to it was lost"), false, nil
			}
		}
		if !until.IsZero() && time.Now().After(until) {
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
