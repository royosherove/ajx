package util

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	if mark["status"] != "interrupted" {
		return mark["status"] == "running"
	}
	// A Ctrl-C in the moment of the launch could miss the worker: 1 to 2 ms, a second to be sure.
	lived := SecondsBetween(S(Get(state, "execute", "started_at")), S(Get(state, "execute", "stopped_at")))
	return strings.HasPrefix(S(mark["note"]), "ajx was not running") || lived != nil && *lived < 1
}

// olderContainerLeft: `docker run --rm` that ended by itself took its
// container with it. Any other end stopped only the docker client: of the
// worker, or of the agent that was resumed to narrate.
func olderContainerLeft(state M, runDir string) bool {
	cut := func(proc M) bool { return Truthy(proc["timed_out"]) || Int(proc["exit_code"], 0) < 0 }
	ex, narrate := MapOr(state["execute"]), MapOr(state["narrate"])
	status := S(Get(state, "stages", "execute", "status"))
	if Get(state, "worker_cleanup", "status") != "not_started" && (status == "running" || status == "interrupted" ||
		status == "error" && S(ex["process_record"]) != "" || status == "done" && cut(ex)) {
		return true
	}
	if status = S(Get(state, "stages", "narrate", "status")); status == "running" || status == "interrupted" {
		return true
	}
	if narrate["reconstruction"] == true { // it took the place of the first try's record
		why := S(Get(state, "narration_failure", "category"))
		if Get(state, "narration_failure", "stop_reason") != nil { // the agent said its last word
			// It ended by itself when the reconstruction began right after it, not at the time limit.
			var last string
			for _, line := range ReadJSONL(filepath.Join(runDir, "narrate.raw.jsonl")) {
				last = OrStr(S(Get(line, "at")), last)
			}
			waited := SecondsBetween(last, S(narrate["started_at"]))
			return waited == nil || *waited > 3
		}
		return why != "resume_unsupported" && why != "session_unavailable"
	}
	return cut(narrate)
}

// OlderWorker says why the worker of an attempt that an older ajx made may
// still run, and how to end it; "" when nothing speaks for that. It reads
// files only. An environment profile's container has a record of its own.
func OlderWorker(state M, runDir string) string {
	ex := MapOr(state["execute"])
	if !Truthy(ex["started_at"]) || S(Get(state, "stages", "execute", "status")) == "" || OlderWorkerEnded(runDir) {
		return "" // every ajx writes started_at before it starts a worker
	}
	if backend := S(Get(state, "environment", "backend")); backend != "" && backend != "local" {
		return ""
	}
	if _, current := ex["runner_stop"]; !current && S(Get(ReadMap(filepath.Join(runDir, "environment.json")), "runner", "type")) == "docker" {
		if _, err := os.Lstat(filepath.Join(runDir, "runner.container.json")); err != nil && olderContainerLeft(state, runDir) {
			workspace := OrStr(S(Get(state, "paths", "workspace")), filepath.Join(runDir, "workspace"))
			return "an older ajx started this worker in a docker container and kept no record of it, so the container may still " +
				"run. Look for it with `docker ps -a --filter volume=" + ShellQuote(workspace) + "` and end it with " +
				"`docker rm -f <id>`; " + OlderWayOut(runDir)
		}
	}
	if S(ex["process_record"]) != "" || Int(ex["pid"], 0) > 1 || WorkerSettled(state) || !OlderEndUnseen(state) {
		return ""
	}
	workspace := OrStr(S(Get(state, "archived", "workspace")), S(Get(state, "paths", "workspace")), filepath.Join(runDir, "workspace"))
	look := "ls -l /proc/*/cwd 2>/dev/null"
	if runtime.GOOS != "linux" {
		look = "lsof -d cwd"
	}
	return fmt.Sprintf("an older ajx started this worker and kept no record of its process, so it may still run. Look for a "+
		"process that works in its workspace (`%s | grep -F %s`; %s started at %s) and end it; %s", look, ShellQuote(workspace),
		OrStr(S(Get(ex, "requested", "harness")), "the agent"), S(ex["started_at"]), OlderWayOut(runDir))
}

// NoteOlderWorker makes a state that was read to be shown say what is not
// known: the older ajx wrote "stopped" and "cleanup ok" beside a worker that
// may still run. It returns the reason, "" when the state is left as it is.
// live: an ajx is at work in this folder, so a stage that runs is no loose end.
func NoteOlderWorker(state M, runDir string, live bool) string {
	if live && (Get(state, "stages", "execute", "status") == "running" || Get(state, "stages", "narrate", "status") == "running") {
		return ""
	}
	DropOlderTeardown(state, runDir)
	reason := OlderWorker(state, runDir)
	if reason != "" {
		state["worker_cleanup"] = M{"status": "unconfirmed", "confirmed": false, "reason": reason}
		if Truthy(state["teardown"]) {
			state["teardown"] = M{"status": "skipped", "reason": "worker termination is unconfirmed"}
		}
	}
	NoteOlderCut(state, runDir)
	return reason
}

// NoteOlderCut gives a [[teardown]] that a signal cut under v1.2.3 the result that this ajx
// records then: that one marked the stage only. Beside a worker that may still run nothing is
// added: what is said of it comes first.
func NoteOlderCut(state M, runDir string) {
	if S(Get(state, "stages", "teardown", "status")) != "interrupted" || Truthy(state["teardown"]) || OlderWorker(state, runDir) != "" ||
		len(List(Get(ReadMap(filepath.Join(runDir, "..", "..", "matrix-plan.json")), "task_inputs", "teardown"))) == 0 {
		return
	}
	state["teardown"] = M{"status": "unfinished", "commands": int64(0), "failed": []any{}, "auth_errors": []any{}}
}

// OlderKeyKnown: this ajx wrote key about the attempt as it is prepared now.
// The older ajx carries keys it does not know over to a new prepare, which
// gives the attempt a new run_token.
func OlderKeyKnown(state M, key string) bool {
	_, known := state[key]
	token := S(state["prepare_token"])
	return known && (token == "" || token == S(state["run_token"]))
}

// DropOlderTeardown forgets a teardown that ended before the setup it would
// answer for: v1.2.3 kept its result when it prepared the attempt once more.
func DropOlderTeardown(state M, runDir string) {
	stages := MapOr(state["stages"])
	if S(Get(stages, "prepare", "status")) == "done" {
		return
	}
	began := S(Get(stages, "prepare", "at"))
	if S(Get(stages, "prepare", "status")) == "error" { // else setup.json can be of an earlier try: it is written after a command
		setup, _ := ReadJSON(filepath.Join(runDir, "setup.json"), nil)
		ran := Maps(setup)
		if len(ran) == 0 {
			return
		}
		began = S(ran[0]["started_at"])
	}
	if later := SecondsBetween(S(Get(stages, "teardown", "at")), began); later != nil && *later > 0 {
		delete(stages, "teardown")
		delete(state, "teardown")
	}
}

// OlderCopied: the older ajx had copied the folder src into the run folder and
// failed when it removed the original. Its error names the original alone; an
// error of the copy itself names both, or the file it could not read.
func OlderCopied(archiveError, src, runDir string) bool {
	return src != "" && strings.Contains(archiveError, src) && !strings.Contains(archiveError, runDir) &&
		(strings.Contains(archiveError, "unlinkat ") || strings.Contains(archiveError, "[Errno "))
}

// OlderSetupBegan: the Python CLI of v1.2.3 did not record that [[setup]] had
// begun, so a failed or cut attempt looked as if nothing had to be torn down.
// Its files say it. Every ajx since writes setup_started when prepare begins.
func OlderSetupBegan(state, sp M, runDir string) bool {
	status := S(Get(state, "stages", "prepare", "status"))
	if OlderKeyKnown(state, "setup_started") || len(List(sp["setup"])) == 0 || status == "" || status == "done" {
		return false
	}
	setup, _ := ReadJSON(filepath.Join(runDir, "setup.json"), nil)
	if len(List(setup)) > 0 { // the commands that ended
		return true
	}
	if status == "error" || Get(state, "owned_paths") == nil {
		return false // a command that fails is in setup.json
	}
	// Cut: it was in its first command, or before it. preflight.json comes just before.
	preflight, _ := ReadJSON(filepath.Join(runDir, "preflight.json"), nil)
	for _, check := range Maps(preflight) {
		if check["passed"] != true { // of an earlier try: it did not come to setup
			return false
		}
	}
	return len(List(preflight)) > 0 || len(List(sp["preflight"])) == 0
}
