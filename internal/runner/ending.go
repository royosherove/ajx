package runner

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/util"
)

// EndNow gives up on the runs of this process: see util.EndNow. The process
// must exit once wait has returned. wait gives what may still run, one sentence
// each, and what is known about the cleanup of the attempts in the output folder out.
func EndNow() (wait func(out string, limit time.Duration) (running, cleanup []string)) {
	ended := util.EndNow()
	return func(out string, limit time.Duration) (running, cleanup []string) {
		until := time.Now().Add(limit)
		running = ended(limit)
		found, _ := filepath.Glob(filepath.Join(out, "runs", "*", "state.json"))
		for _, path := range found {
			id := filepath.Base(filepath.Dir(path))
			state := util.ReadMap(path)
			// A stopped docker client is not a stopped container: the run itself, which still goes on, ends the
			// worker in there and then says so in its state.
			if !util.Truthy(state["setup_started"]) && util.S(util.Get(state, "stages", "execute", "status")) == "" {
				continue // not started
			}
			for remove(path, state) != "" && !util.WorkerSettled(state) && time.Now().Before(until) &&
				util.S(util.Get(state, "stages", "execute", "status")) != "done" {
				time.Sleep(20 * time.Millisecond)
				state = util.ReadMap(path)
			}
			if command := remove(path, state); command != "" {
				what := "its container is not removed yet"
				if !util.WorkerSettled(state) {
					what = "its container, and the agent in it, may still run"
				}
				running = append(running, fmt.Sprintf("%s: %s: end it with `%s`", id, what, command))
			}
			switch util.S(util.Get(state, "stages", "teardown", "status")) {
			case "done", "error":
			case "interrupted":
				cleanup = append(cleanup, id+": its cleanup was cut by a signal, and a rerun does not repeat it: see teardown.json")
			case "running":
				cleanup = append(cleanup, id+": its cleanup was ended before it finished; a rerun repeats it")
			default:
				cleanup = append(cleanup, id+": its cleanup had not started; a rerun runs it")
			}
		}
		return running, cleanup
	}
}

// remove is the command that removes the container of the attempt with this state file, "" when it has none or it is gone.
func remove(path string, state M) string {
	if util.S(util.Get(state, "environment", "backend")) == "container" && !cleanupConfirmed(state) {
		return render.RemoveContainer(util.MapOr(state["environment"]))
	}
	if !util.WorkerSettled(state) { // the docker runner removes its container when it stops the worker
		if id := util.S(util.ReadMap(filepath.Join(filepath.Dir(path), "runner.container.json"))["id"]); id != "" {
			return "docker rm -f " + util.Clip(id, 12)
		}
	}
	return ""
}
