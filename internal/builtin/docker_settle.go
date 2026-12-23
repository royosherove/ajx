package builtin

import (
	"encoding/json"
	"fmt"
	"os"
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
	id, waited := argv[4], false
	var silent time.Time
	for looks := 0; ; looks++ {
		out, errText, err := dockerCall(ctx.Context(), 10*time.Second, r.launchEnv, "container", "inspect", "--format", "{{json .State}}", id)
		if ctx.Context().Err() != nil {
			return "", util.ErrInterrupted
		}
		var state struct {
			Status, Error, StartedAt    string
			Running, Paused, Restarting bool
			ExitCode                    int64
		}
		if err == nil {
			err = json.Unmarshal([]byte(out), &state)
		}
		switch {
		case err != nil && strings.Contains(strings.ToLower(errText), "no such container"):
			return "the worker's container was removed while the worker ran", nil
		case err != nil:
			if silent.IsZero() {
				silent = time.Now()
				ctx.Say(fmt.Sprintf("the connection to Docker was lost while the worker ran (%s); asking again for up to %.0f seconds",
					util.OneLine(errText, 200), DockerLostWait.Seconds()))
			} else if time.Since(silent) > DockerLostWait {
				return fmt.Sprintf("Docker gave no answer for %.0f seconds after the connection to it was lost, so ajx does not know "+
					"how the worker ended (%s)", DockerLostWait.Seconds(), util.OneLine(errText, 200)), nil
			}
		case strings.HasPrefix(state.StartedAt, "0001-"):
			data, _ := os.ReadFile(errPath)
			return "the worker never started in its container: " + util.OneLine(util.OrStr(state.Error,
				util.Tail(string(data), 600), "Docker gives no cause"), 600), nil
		case !state.Running && !state.Paused && !state.Restarting:
			if waited || !silent.IsZero() || util.Int(proc["exit_code"], -1) != int(state.ExitCode) {
				proc["docker_note"], proc["stopped_at"] = WorkerOutlivedDocker, util.Now()
			}
			proc["exit_code"] = state.ExitCode
			return "", nil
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

// withoutRemoval drops --rm from the options of a container that ajx makes: a
// container that Docker removes by itself cannot be asked how it ended. ajx
// removes it. Docker refuses a restart policy beside --rm; so does ajx, for a
// worker that starts again would run the task twice.
func withoutRemoval(options []string, image string) ([]string, error) {
	var out []string
	for i, o := range options {
		if o == image {
			return append(out, options[i:]...), nil
		}
		policy, set := strings.CutPrefix(o, "--restart=")
		if o == "--restart" && i+1 < len(options) {
			policy, set = options[i+1], true
		}
		if set && policy != "no" {
			return nil, fmt.Errorf("the docker runner takes no restart policy (%s): the worker would run the task again", policy)
		}
		if o != "--rm" && o != "--rm=true" {
			out = append(out, o)
		}
	}
	return out, nil
}
