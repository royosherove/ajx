package util

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Attempts that ajx v1.2.3 or older made. That version did not record the
// docker runner's container, and its Python CLI recorded no process of a
// worker that still ran. What is not on record is not known: it is never read
// as ended. The Python CLI has the same (skills/ajx/lib/ajx/older.py).

// OlderEnded is what to say of a worker whose end the older ajx, or a person, saw.
const OlderEnded = "an older ajx started the worker and kept no launch record; that ajx, or a person, saw it end"

// OlderStopped is the same for a worker that was ended in its environment profile's container now.
const OlderStopped = "an older ajx started the worker and kept no launch record; ajx ended what ran in its container"

func olderWorkerPath(runDir string) string { return filepath.Join(runDir, "older-worker.json") }

// OlderWorkerEnded: a person looked and wrote down that the worker has ended.
func OlderWorkerEnded(runDir string) bool {
	return ReadMap(olderWorkerPath(runDir))["stopped"] == true
}

// OlderWayOut is the last step of every way out: say that the worker has ended.
func OlderWayOut(runDir string) string {
	return fmt.Sprintf(`then run: echo '{"stopped": true}' > %s`, ShellQuote(olderWorkerPath(runDir)))
}

// OlderEndUnseen: no ajx saw how the worker ended. An ajx that did see it
// wrote another status, or another note.
func OlderEndUnseen(state M) bool {
	mark := MapOr(Get(state, "stages", "execute"))
	return mark["status"] == "running" ||
		mark["status"] == "interrupted" && strings.HasPrefix(S(mark["note"]), "ajx was not running")
}

// OlderWorker says why the worker of an attempt that an older ajx made may
// still run, and how to end it; "" when nothing speaks for that. It reads
// files only. An environment profile's container has a record of its own.
func OlderWorker(state M, runDir string) string {
	ex, status := Map(state["execute"]), S(Get(state, "stages", "execute", "status"))
	if len(ex) == 0 || status == "" || OlderWorkerEnded(runDir) {
		return ""
	}
	if backend := S(Get(state, "environment", "backend")); backend != "" && backend != "local" {
		return ""
	}
	workspace := OrStr(S(Get(state, "paths", "workspace")), filepath.Join(runDir, "workspace"))
	launched := S(ex["process_record"]) != ""
	if _, current := ex["runner_stop"]; !current && S(Get(ReadMap(filepath.Join(runDir, "environment.json")), "runner", "type")) == "docker" {
		// `docker run --rm` that ended by itself took its container with it.
		left := status == "running" || status == "interrupted" || status == "error" && launched ||
			status == "done" && (Truthy(ex["timed_out"]) || Int(ex["exit_code"], 0) < 0)
		_, err := os.Lstat(filepath.Join(runDir, "runner.container.json"))
		if left && err != nil && Get(state, "worker_cleanup", "status") != "not_started" {
			return "an older ajx started this worker in a docker container and kept no record of it, so the container may still " +
				"run. Look for it with `docker ps -a --filter volume=" + ShellQuote(workspace) + "` and end it with " +
				"`docker rm -f <id>`; " + OlderWayOut(runDir)
		}
	}
	if launched || Int(ex["pid"], 0) > 1 || WorkerSettled(state) || !OlderEndUnseen(state) {
		return ""
	}
	return fmt.Sprintf("an older ajx started this worker and kept no record of its process, so it may still run. Look for a "+
		"process of %s that started at %s and works in %s (`ps -eo pid,lstart,args`) and end it; %s",
		OrStr(S(Get(ex, "requested", "harness")), "the agent"), OrStr(S(ex["started_at"]), "an unknown time"), workspace, OlderWayOut(runDir))
}

// NoteOlderWorker makes a state that was read to be shown say what is not
// known: the older ajx wrote "stopped" and "cleanup ok" beside a worker that
// may still run. It returns the reason, "" when the state is left as it is.
func NoteOlderWorker(state M, runDir string) string {
	if Get(state, "stages", "execute", "status") == "running" { // perhaps under an older ajx that still works
		return ""
	}
	reason := OlderWorker(state, runDir)
	if reason != "" {
		state["worker_cleanup"] = M{"status": "unconfirmed", "confirmed": false, "reason": reason}
		if Truthy(state["teardown"]) {
			state["teardown"] = M{"status": "skipped", "reason": "worker termination is unconfirmed"}
		}
	}
	return reason
}
