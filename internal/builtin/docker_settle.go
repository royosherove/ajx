package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// DockerLostWait bounds how long a Docker that gives no answer is asked what
// became of a worker (a variable for tests).
var DockerLostWait = time.Minute

// WorkerOutlivedDocker is the note on a worker whose client lost Docker.
const WorkerOutlivedDocker = "the connection to Docker was lost while the worker ran; ajx waited for the worker's own end. " +
	"What it printed after the loss is not in this record"

// SettleWorker asks Docker what became of the worker's container once the
// docker client has ended: `docker start -a` ends too when it loses Docker,
// and also when the container never started.
func (r *DockerRunner) SettleWorker(ctx *plugin.Ctx, argv []string, errPath string, proc M, until time.Time) (string, error) {
	if len(argv) != 5 || argv[1] != "start" {
		return "", nil
	}
	id, waited, lost := argv[4], false, false
	var silent time.Time
	for looks := 0; ; looks++ {
		out, errText, err := dockerCall(ctx.Context(), 10*time.Second, r.launchEnv, "container", "inspect", "--format", "{{json .State}}", id)
		if ctx.Context().Err() != nil {
			return "", util.ErrInterrupted
		}
		var state struct {
			Error, StartedAt, FinishedAt string
			Running, Paused, Restarting  bool
			ExitCode                     int64
			OOMKilled                    bool
		}
		if err == nil {
			if err = json.Unmarshal([]byte(out), &state); err == nil && state.StartedAt == "" {
				err = errors.New("no state")
			}
		}
		switch {
		case err != nil && strings.Contains(strings.ToLower(errText), "no such container"):
			return "the worker's container was removed while the worker ran", nil
		case err != nil:
			cause := util.OneLine(util.OrStr(errText, "Docker returned invalid inspection data"), 200)
			if silent.IsZero() {
				silent, lost = time.Now(), true
				ctx.Say(fmt.Sprintf("the connection to Docker was lost while the worker ran (%s); asking again for up to %.0f seconds",
					cause, DockerLostWait.Seconds()))
			} else if time.Since(silent) > DockerLostWait || !until.IsZero() && time.Now().After(until) {
				return fmt.Sprintf("Docker gave no answer for %.0f seconds after the connection to it was lost, so ajx does not know "+
					"how the worker ended (%s)", time.Since(silent).Seconds(), cause), nil
			}
		case strings.HasPrefix(state.StartedAt, "0001-"):
			data, _ := os.ReadFile(errPath)
			cause := util.OrStr(state.Error, util.Tail(string(data), 600), "Docker gives no cause")
			if at := strings.Index(cause, `exec: "`); at >= 0 { // after the names of four layers of Docker
				cause = strings.TrimSuffix(cause[at:], ": unknown")
			}
			return "the worker never started in its container: " + util.OneLine(cause, 600), nil
		case !state.Running && !state.Paused && !state.Restarting:
			data, _ := os.ReadFile(errPath)
			lost = lost || waited || util.DockerClientWords(util.Tail(string(data), 4000)) != ""
			if code := state.ExitCode; lost && util.Int(proc["exit_code"], -1) != int(code) && !state.OOMKilled && (code == 137 || code == 143 || code == 255) {
				// Docker itself ends a container so, for example when it restarts.
				return fmt.Sprintf("the worker's container was stopped while the connection to Docker was lost (exit %d)", code), nil
			}
			if lost || util.Int(proc["exit_code"], -1) != int(state.ExitCode) {
				proc["docker_note"], proc["stopped_at"] = WorkerOutlivedDocker, util.Now()
			}
			proc["exit_code"] = state.ExitCode
			return "", nil
		case state.FinishedAt != "" && !strings.HasPrefix(state.FinishedAt, "0001-"):
			return "the worker's container was restarted while the worker ran, so the task began again", nil
		default: // it can end a moment after its client: say nothing at the first look
			silent = time.Time{}
			if looks > 0 && !waited {
				waited = true
				ctx.Say("the connection to Docker was lost, but the worker still runs in its container; ajx waits for its end or the time limit")
			}
		}
		if !until.IsZero() && time.Now().After(until) {
			proc["timed_out"], proc["stopped_at"] = true, util.Now()
			return "", nil
		}
		select {
		case <-ctx.Context().Done():
			return "", util.ErrInterrupted
		case <-time.After(min(time.Duration(looks+1)*300*time.Millisecond, 2*time.Second)):
		}
	}
}

// withoutRemoval drops --rm from the options of a container that ajx makes,
// Wrap's own and one in the trial's args: a container that Docker removes by
// itself cannot be asked how it ended. ajx removes it. Docker refuses a restart
// policy beside --rm; so does ajx, for a worker that starts again would run the
// task twice.
func withoutRemoval(argv, args []string, image string) ([]string, error) {
	var own []string
	for i, a := range args {
		policy, set := strings.CutPrefix(a, "--restart=")
		if a == "--restart" && i+1 < len(args) {
			policy, set = args[i+1], true
		}
		if set && policy != "no" {
			return nil, fmt.Errorf("the docker runner takes no restart policy (%s): the worker would run the task again", policy)
		}
		if a != "--rm" && !strings.HasPrefix(a, "--rm=") {
			own = append(own, a)
		}
	}
	if len(argv) > 0 && argv[0] == "--rm" {
		argv = argv[1:]
	}
	declared := append(slices.Clone(args), image)
	for i := 0; i+len(declared) <= len(argv); i++ {
		if slices.Equal(argv[i:i+len(declared)], declared) {
			return slices.Concat(argv[:i], own, argv[i+len(args):]), nil
		}
	}
	return argv, nil
}
