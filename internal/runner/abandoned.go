package runner

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// StopStages do for an attempt that a dead ajx left what a stop does for a live
// one: they end its worker, with the proof of its launch record, run the task
// cleanup, release the environment and archive the evidence. No model call.
const StopStages = "teardown,release,archive"

// Abandoned is an attempt whose ajx is gone in the middle of a stage (a kill,
// a crash, a lost machine): its state still says "running".
type Abandoned struct {
	Stage   string
	Worker  string   // what util.RecordedWorker says, "not_started", or "elsewhere" for a copy
	Left    []string // what still runs, "12 (node)" each
	Cleanup string   // "not_run", "cut" or "ran"
	Older   string   // what util.OlderWorker says
	Held    string   // the note that comes before any command (HeldNote)
	NoRetry bool     // a setup command had begun: the attempt cannot start again
	Call    bool     // a call of its reporting agent is on record, and nobody saw its end
	Box     bool     // its container is not confirmed removed
	Copied  string   // what CopiedAttempt says: nobody here is to be stopped or cleaned up after
}

// AbandonedAttempt looks at an attempt whose state says "running"; nil when an
// ajx may be at work on it, or when nothing is running. The lock of the output
// folder is what an ajx at work holds, so what became of a dead one's lock does
// not matter: another command may have replaced or removed it since.
func AbandonedAttempt(runDir string, state M) *Abandoned {
	stage, began := runningStage(state)
	if stage == "" {
		return nil
	}
	copied := CopiedAttempt(runDir, state)
	if copied == "" && !stageLeft(filepath.Dir(filepath.Dir(runDir)), began) {
		return nil
	}
	// The ajx may have finished between the two reads.
	if again, at := runningStage(util.ReadMap(filepath.Join(runDir, "state.json"))); again != stage || at != began {
		return nil
	}
	a := &Abandoned{Stage: stage, Worker: "not_started", Cleanup: "not_run", Held: HeldNote(runDir), Older: util.OlderWorker(state, runDir), NoRetry: stage == "prepare" && util.Truthy(state["setup_started"]) && state["preflight_made"] != true}
	switch util.S(util.Get(state, "stages", "teardown", "status")) {
	case "done":
		a.Cleanup = "ran"
		if _, problem := render.TeardownProblems[util.S(util.Get(state, "teardown", "status"))]; problem { // it ended, and not well
			a.Cleanup = "cut"
		}
	case "running", "interrupted", "error":
		a.Cleanup = "cut"
	}
	if copied != "" {
		a.Worker, a.Copied, a.Older, a.NoRetry = "elsewhere", copied, "", false
		return a
	}
	a.Box = util.Get(state, "environment", "backend") == "container" && !cleanupConfirmed(state)
	up, _ := containerLeft(runDir)
	a.Call = up != ""
	for _, record := range util.GlobIn(runDir, "*.process.json") {
		a.Call = a.Call || filepath.Base(record) != "execute.process.json"
	}
	if util.Truthy(util.Get(state, "stages", "execute", "status")) {
		a.Worker, a.Left = attemptWorker(runDir, stage, state)
	}
	return a
}

func attemptWorker(runDir, stage string, state M) (string, []string) {
	// a container on record is the worker's, or later that of the agent that tells the journey
	boxed := stage != "narrate" && stage != "extract" && isFile(filepath.Join(runDir, "runner.container.json"))
	if !boxed && (util.WorkerSettled(state) || util.Get(state, "worker_cleanup", "later_stage") == true || util.OlderWorkerEnded(runDir)) {
		return util.WorkerHasEnded, nil
	}
	record := filepath.Join(runDir, "execute.process.json")
	worker := util.RecordedWorker(record)
	left := util.RecordedWorkerLeft(record)
	if worker == util.WorkerChildRuns && len(left) == 0 { // the last of it can have ended just now
		time.Sleep(300 * time.Millisecond)
		worker, left = util.RecordedWorker(record), util.RecordedWorkerLeft(record)
	}
	if worker != util.WorkerRuns && worker != util.WorkerChildRuns {
		left = nil // whose they are is not proven
	}
	if was := util.S(util.Get(state, "execute", "process_record")); was != "" && !boxed && !lexists(record) && len(allLeftWorkers(filepath.Dir(filepath.Dir(filepath.Dir(was))), false, false)) == 0 {
		return util.WorkerHasEnded, nil // the record went with the reports, and its other copy names no worker any more
	}
	if util.Get(state, "stages", "execute", "status") != "running" && !isFile(record) { // it came back, and no launch is on record
		worker = util.WorkerHasEnded
	}
	if worker == util.WorkerHasEnded && boxed { // what ended is only its docker client: docker is asked
		up, _ := containerLeft(runDir)
		return map[string]string{"": worker, containerUp: util.WorkerRuns, util.WorkerNotCertain: up}[up], nil
	}
	if worker == util.WorkerHasEnded && contained(runDir, state) { // only the client on this side has ended
		return util.WorkerNotCertain, nil
	}
	return worker, left
}

// contained: the worker is in a container, and the process on record is its docker client.
func contained(runDir string, state M) bool {
	backend := util.S(util.Get(state, "environment", "backend"))
	return backend != "" && backend != "local" ||
		util.Get(util.ReadMap(filepath.Join(runDir, "environment.json")), "runner", "type") == "docker"
}

func runningStage(state M) (stage, began string) {
	for _, name := range Stages {
		if rec := util.MapOr(util.Get(state, "stages", name)); rec["status"] == "running" {
			return name, util.S(util.Or(rec["at"], rec["started_at"])) // a repeated stage keeps its first started_at
		}
	}
	return "", ""
}

// stageLeft: no ajx that could have begun a stage at that time holds the
// output folder now, by its .lock or by the second lock of a run whose folder
// was removed. A lock of another machine proves nothing.
func stageLeft(out, began string) bool {
	lock, err := LockRecord(out)
	if lock == nil {
		return err == nil
	}
	if util.S(lock["host"]) != hostname() || hostname() == "" {
		return false
	}
	if !RecordRuns(lock) {
		return true
	}
	taken, err1 := util.ParseTS(util.S(lock["at"]))
	start, err2 := util.ParseTS(began)
	return err1 == nil && err2 == nil && start.Before(taken)
}

// MayRun: its worker, or a program it started, runs or may still run.
func (a *Abandoned) MayRun() bool {
	return a != nil && a.Worker != util.WorkerHasEnded && a.Worker != "not_started" && a.Worker != "elsewhere"
}

// Short is what became of the worker, for a list.
func (a *Abandoned) Short() string {
	if a.Copied != "" {
		return "a copy of an attempt in another folder"
	}
	return map[string]string{"not_started": "its worker never started", util.WorkerRuns: "its worker still runs",
		util.WorkerChildRuns: "a program its worker started still runs", util.WorkerHasEnded: "its worker has ended",
		util.WorkerNotCertain: "its worker may still run"}[a.Worker] + a.command()
}

// command: a dead ajx leaves more than the worker. What a setup, check, cleanup
// or reporter command does now is on no record, so it is only named.
func (a *Abandoned) command() string {
	switch a.Stage {
	case "prepare", "verify", "teardown":
		return "; a command of that stage may still run"
	case "narrate", "extract":
		if !a.Call {
			return ""
		}
		return "; a call of its reporting agent may still run"
	}
	return ""
}

// Repair says how to finish this attempt, with the command. trial and out are
// paths; own says that out is the output folder the trial file names: any other
// has to be named. An attempt
// that the trial sp no longer plans, or that a run would refuse because the
// trial or the image changed since (refused: "The trial", "": it would not), can only be cleaned up. Beside the worker of
// an older ajx no command helps before a person has looked for it.
func (a *Abandoned) Repair(sp M, trial, out, runID string, own bool, refused string) string {
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'" }
	if a.Older != "" {
		return "A" + strings.TrimPrefix(a.Older, "a")
	}
	if a.Held != "" {
		return "First do what " + a.Held + " says, then ask again with: ajx status " + quote(out)
	}
	does, again := "Repair it with: ", ""
	if a.NoRetry {
		does = "Its setup had begun, so its worker never starts; finish its cleanup with: "
	}
	if trial == "" {
		return does + "ajx run <trial> --output " + quote(out) + " --runs " + runID // whether it names out is not known: without it a run there is a new attempt
	}
	if sp == nil { // which folder is its own is not known then
		return "The trial file cannot be used now: repair it, then ask again with: ajx status " + quote(out)
	}
	planned := true
	if refused != "" {
		planned, again = false, refused+" changed since, so it cannot be finished: "
	} else if ajxsCopy(filepath.Join(out, "runs", runID)) { // a report made there would go with it
		planned, again = false, "This is ajx's copy, for its cleanup only: "
	}
	for _, it := range Unplanned(sp, out) {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == runID {
			if refused == "" {
				again = "The trial file no longer plans it: "
			}
			if planned = false; it.Cell["harness"] == nil {
				again += "put back the cell or model that made it, then "
			}
		}
	}
	command := "ajx run " + quote(trial) + " --runs " + runID
	if !own {
		command = "ajx run " + quote(trial) + " --output " + quote(out) + " --runs " + runID
	}
	if a.Cleanup != "ran" {
		deletes := spec.CleanupDeletes(sp, util.S(util.Get(util.ReadMap(filepath.Join(out, "runs", runID, "state.json")), "paths", "workspace")))
		if a.Worker != "not_started" {
			deletes += spec.CountsAsWorkers(sp)
		}
		does, again = deletes+does, deletes+again
	}
	if !planned && a.Cleanup == "ran" && (a.Box || a.Call && (a.Stage == "narrate" || a.Stage == "extract")) { // no teardown: it ended well
		return again + "end what may still run of it with: " + command + " --stages release,archive"
	}
	if !planned && a.Cleanup == "ran" && !a.MayRun() {
		return again + "nothing of it is left to clean up"
	}
	if !planned {
		return again + "end its worker and clean up with: " + command + " --stages " + StopStages
	}
	return does + command
}

// Text says what the attempt is; repair is what Repair says.
func (a *Abandoned) Text(runID, repair string) string {
	if a.Copied != "" {
		return a.Copied
	}
	left := ""
	if len(a.Left) > 0 {
		left = ": " + spec.InputList(a.Left)
	}
	worker := map[string]string{
		"not_started":         "its worker never started",
		util.WorkerRuns:       "its worker STILL RUNS, with no time limit" + left,
		util.WorkerChildRuns:  "its worker ended, but what it started STILL RUNS" + left,
		util.WorkerHasEnded:   "its worker has ended",
		util.WorkerNotCertain: "ajx cannot tell whether its worker still runs",
	}[a.Worker]
	cleanup := map[string]string{"not_run": "its cleanup did not run", "cut": "its cleanup did not finish", "ran": "its cleanup ran"}[a.Cleanup]
	return fmt.Sprintf("%s was abandoned during %s, the ajx that ran it is gone: %s%s; %s. %s", runID, a.Stage, worker, a.command(), cleanup, repair)
}
