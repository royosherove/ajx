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
		if out == "" {
			return running, nil
		}
		found, _ := filepath.Glob(filepath.Join(out, "runs", "*", "state.json"))
		for _, path := range found {
			id := filepath.Base(filepath.Dir(path))
			state := util.ReadMap(path)
			if MadeElsewhere(filepath.Dir(path), state) {
				continue // a copy: its worker and its container belong to the folder it was made in
			}
			// A stopped docker client is not a stopped container: the run itself, which still goes on, ends the
			// agent in there. It says so in its state, or its container record goes.
			command, agent := container(path, state)
			for command != "" && agent && time.Now().Before(until) {
				time.Sleep(20 * time.Millisecond)
				state = util.ReadMap(path)
				command, agent = container(path, state)
			}
			if command != "" {
				what := "its container is not removed yet"
				if agent {
					what = "its container, and the agent in it, may still run"
				}
				running = append(running, fmt.Sprintf("%s: %s: end it with `%s`", id, what, command))
			}
			util.DropRoom(filepath.Dir(path)) // the run would have given it back
			if !util.Truthy(state["setup_started"]) && util.S(util.Get(state, "stages", "execute", "status")) == "" {
				continue // not started: there is nothing to clean up
			}
			util.NoteOlderCut(state, filepath.Dir(path))
			switch util.S(util.Get(state, "stages", "teardown", "status")) {
			case "done", "error":
				if _, bad := render.TeardownProblems[util.S(util.Get(state, "teardown", "status"))]; bad {
					cleanup = append(cleanup, id+": its cleanup failed: see teardown.json"+repeat(state, filepath.Dir(path)))
				}
			case "interrupted":
				cleanup = append(cleanup, id+": its cleanup was cut by a signal, and a rerun does not repeat it: see teardown.json"+repeat(state, filepath.Dir(path)))
			case "running":
				cleanup = append(cleanup, id+": its cleanup was ended before it finished; a rerun repeats it")
			default:
				cleanup = append(cleanup, id+": its cleanup had not started; a rerun runs it")
			}
		}
		return running, cleanup
	}
}

func repeat(state M, runDir string) string {
	if way := CleanupAgain(state, runDir); way != "" {
		return render.Follows("; repeat it with ", way)
	}
	return ""
}

// container gives the command that removes the container of the attempt with
// this state file, "" when it has none or it is gone, and whether an agent may run in it.
func container(path string, state M) (command string, agent bool) {
	if util.S(util.Get(state, "environment", "backend")) == "container" && !cleanupConfirmed(state) {
		status := util.S(util.Get(state, "stages", "execute", "status"))
		agent = status != "" && status != "done" && !util.WorkerSettled(state) ||
			util.S(util.Get(state, "stages", "narrate", "status")) == "running" // the agent tells its journey in there
		return render.RemoveContainer(util.MapOr(state["environment"])), agent
	}
	// The docker runner has one for each call of the agent, and removes the record with the container.
	record := util.ReadMap(filepath.Join(filepath.Dir(path), "runner.container.json"))
	if id := util.S(record["id"]); id != "" {
		_, docker := util.DockerPlace(map[string]string{"DOCKER_HOST": util.S(util.Get(record, "env", "DOCKER_HOST")), "DOCKER_CONTEXT": util.S(util.Get(record, "env", "DOCKER_CONTEXT"))})
		return docker + " rm -f " + util.Clip(id, 12), true
	}
	return "", false
}
