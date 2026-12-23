package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	Worker  string // what util.RecordedWorker says, or "not_started"
	PID     int    // of what still runs
	Cleanup string // "not_run", "cut" or "ran"
	NoRetry bool   // a setup command had begun: the attempt cannot start again
}

// AbandonedAttempt looks at an attempt whose state says "running"; nil when an
// ajx may be at work on it, or when nothing is running. The lock of the output
// folder is what an ajx at work holds, so what became of a dead one's lock does
// not matter: another command may have replaced or removed it since.
func AbandonedAttempt(runDir string, state M) *Abandoned {
	stage, began := runningStage(state)
	if stage == "" || !stageLeft(filepath.Dir(filepath.Dir(runDir)), began) {
		return nil
	}
	// The ajx may have finished between the two reads.
	if again, at := runningStage(util.ReadMap(filepath.Join(runDir, "state.json"))); again != stage || at != began {
		return nil
	}
	a := &Abandoned{Stage: stage, Worker: "not_started", Cleanup: "not_run", NoRetry: stage == "prepare" && util.Truthy(state["setup_started"])}
	switch util.S(util.Get(state, "stages", "teardown", "status")) {
	case "done":
		a.Cleanup = "ran"
	case "running", "interrupted", "error":
		a.Cleanup = "cut"
	}
	if util.Truthy(util.Get(state, "stages", "execute", "status")) {
		a.Worker, a.PID = attemptWorker(runDir, state)
	}
	return a
}

func attemptWorker(runDir string, state M) (string, int) {
	if util.WorkerSettled(state) {
		return util.WorkerHasEnded, 0
	}
	record := filepath.Join(runDir, "execute.process.json")
	worker, pid := util.RecordedWorker(record)
	if util.Get(state, "stages", "execute", "status") != "running" && !isFile(record) { // it came back, and no launch is on record
		worker = util.WorkerHasEnded
	}
	backend := util.S(util.Get(state, "environment", "backend"))
	contained := util.Get(util.ReadMap(filepath.Join(runDir, "environment.json")), "runner", "type") == "docker" ||
		backend != "" && backend != "local"
	if worker == util.WorkerHasEnded && contained { // only the client on this side has ended
		return util.WorkerNotCertain, 0
	}
	return worker, pid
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
// output folder now. A lock of another machine proves nothing.
func stageLeft(out, began string) bool {
	path := filepath.Join(out, ".lock")
	if info, err := os.Lstat(path); err != nil {
		return os.IsNotExist(err)
	} else if info.Size() == 0 {
		return true
	}
	lock := util.ReadMap(path)
	if util.S(lock["host"]) != hostname() || hostname() == "" {
		return false
	}
	if !PidAlive(lockPid(lock["pid"])) {
		return true
	}
	taken, err1 := util.ParseTS(util.S(lock["at"]))
	start, err2 := util.ParseTS(began)
	return err1 == nil && err2 == nil && start.Before(taken)
}

// MayRun: its worker, or a program it started, runs or may still run.
func (a *Abandoned) MayRun() bool {
	return a != nil && a.Worker != util.WorkerHasEnded && a.Worker != "not_started"
}

// Short is what became of the worker, for a list.
func (a *Abandoned) Short() string {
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
		return "; a call of its reporting agent may still run"
	}
	return ""
}

// Repair says how to finish this attempt, with the command. trial and out are
// paths; own says that out is the output folder the trial file names. `ajx run`
// only knows that one: anywhere else it would start a new attempt. An attempt
// that the trial sp no longer plans, or that a run would refuse because the
// trial changed since (refused), can only be cleaned up.
func (a *Abandoned) Repair(sp M, trial, out, runID string, own, refused bool) string {
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'" }
	does, again := "Repair it with: ", ""
	if a.NoRetry {
		does = "Its setup had begun, so its worker never starts; finish its cleanup with: "
	}
	if trial == "" {
		return does + "ajx run <trial> --runs " + runID
	}
	if sp == nil { // which folder is its own is not known then
		return "The trial file cannot be used now: repair it, then ask again with: ajx status " + quote(out)
	}
	planned := true
	if refused {
		planned, again = false, "The trial changed since, so it cannot be finished: "
		if !own {
			again = "The trial changed since: undo that, then "
		}
	}
	for _, it := range Unplanned(sp, out) {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == runID {
			if !refused {
				again = "The trial file no longer plans it: "
			}
			if planned = false; it.Cell["harness"] == nil {
				again += "put back the cell or model that made it, then "
			} else if !own {
				again += "raise `repetitions` again, then "
			}
		}
	}
	if !own { // `ajx ci` has no way to name one attempt
		if does = "Finish it, and the attempts of its cell that did not run yet, with: "; !planned {
			does = again + "finish it, and the attempts of its cell that did not run yet, with: "
		}
		return does + "ajx ci " + quote(trial) + " --output " + quote(out) + " --allow-reuse --cells " + runID[:max(strings.LastIndex(runID, "-r"), 0)]
	}
	command := "ajx run " + quote(trial) + " --runs " + runID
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
	worker := map[string]string{
		"not_started":         "its worker never started",
		util.WorkerRuns:       fmt.Sprintf("its worker STILL RUNS (pid %d), with no time limit", a.PID),
		util.WorkerChildRuns:  fmt.Sprintf("its worker ended, but a program it started STILL RUNS (pid %d)", a.PID),
		util.WorkerHasEnded:   "its worker has ended",
		util.WorkerNotCertain: "ajx cannot tell whether its worker still runs",
	}[a.Worker]
	cleanup := map[string]string{"not_run": "its cleanup did not run", "cut": "its cleanup did not finish", "ran": "its cleanup ran"}[a.Cleanup]
	return fmt.Sprintf("%s was abandoned during %s, the ajx that ran it is gone: %s%s; %s. %s", runID, a.Stage, worker, a.command(), cleanup, repair)
}
