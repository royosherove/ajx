package runner

import (
	"fmt"
	"path/filepath"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The order inside one attempt, however its stages are named and in however
// many commands: setup, worker, checks, cleanup. What follows keeps it.

// SetupMayHaveRun: a [[setup]] command of this attempt was started. An ajx that
// did not record that cannot say; then a trial with [[setup]] may have run it.
// Such an attempt is never prepared again.
func SetupMayHaveRun(sp, state M) bool {
	if util.OlderKeyKnown(state, "setup_started") {
		return util.Truthy(state["setup_started"]) && !preflightGone(state)
	}
	return len(util.List(sp["setup"])) > 0
}

// checksRefused is why the checks of this attempt cannot be asked now, or again; "" when they can.
func (r *Run) checksRefused() string {
	if _, refusal := r.checkAgain(); refusal != "" {
		return refusal
	}
	if left := util.Strings(r.State["left_out"]); len(left) > 0 && util.Truthy(r.State["archived"]) {
		return "the checks are not run: the kept workspace lacks " + leftOutListing(left) + ", so a check could give another " +
			"answer now. For a verdict make a new attempt: raise repetitions, or use a new output directory"
	}
	return ""
}

// cleanupCounts drops the mark of a teardown that ran before the worker: it
// does not speak for what the worker made. An attempt that was cleaned up and
// whose worker is wanted only now is closed: what [[setup]] made is gone.
func (r *Run) cleanupCounts(stages []string, keep bool) error {
	if r.copied && r.Status("execute") != "" {
		return nil // what its worker made belongs to the folder this one is a copy of
	}
	began := util.S(util.Get(r.State, "execute", "started_at"))
	if early := util.SecondsBetween(util.S(util.Get(r.stages(), "teardown", "at")), began); early != nil && *early > 0 &&
		!util.Truthy(r.State["environment_cleanup"]) && util.S(util.Get(r.State, "worker_cleanup", "status")) != "not_started" {
		return r.forgetTeardown() // an older ajx started the worker after it
	}
	if r.Status("execute") != "" || len(stages) > 0 && !util.Contains(stages, "execute") {
		return nil
	}
	if _, recorded := r.State["setup_started"]; r.Status("prepare") == "interrupted" && !recorded && r.EnvironmentProfile == nil && SetupMayHaveRun(r.Spec, r.State) {
		r.State["setup_started"] = true // by an older ajx: what it may have set up is cleaned up, and the way on is named
	}
	if !r.done("prepare") {
		return nil
	}
	if err := r.preflightCleaned(); err != nil {
		return err
	}
	moved := util.Truthy(r.State["archived"]) || util.Truthy(r.State["environment_cleanup"])
	if !moved && (!r.cleanupBegan() || r.done("teardown") && len(util.List(r.Spec["teardown"])) == 0) {
		return r.forgetTeardown() // it had no command: nothing was taken away
	}
	if SetupMayHaveRun(r.Spec, r.State) || r.EnvironmentProfile != nil { // an environment is made only once, too
		r.State["setup_started"] = true
	} else if len(stages) > 0 {
		r.Log(fmt.Sprintf("[%s] the worker was not started: %s. `ajx run <trial> --runs %s` without --stages prepares it again",
			r.RunID, cleanedUpFirst, r.RunID))
		return r.mark("prepare", "error", M{"error": cleanedUpFirst})
	}
	if err := r.mark("prepare", "error", M{"error": cleanedUpFirst}); err != nil {
		return err
	}
	if r.setupStarted() {
		return r.placeProblem(stages) // a copy cleans up nothing
	}
	r.Log(fmt.Sprintf("[%s] this attempt was cleaned up before its worker started, so it is prepared again", r.RunID))
	return r.cleanupFailedPrepare(keep)
}

// CheckStillOwed: a check of this attempt was cut, and a plain rerun asks it
// again. It reads only.
func CheckStillOwed(sp, cell M, rep int) bool {
	r, err := loadRun(sp, cell, rep, func(string) {}, true)
	if err != nil || r.Status("verify") != "interrupted" && r.Status("verify") != "running" {
		return false
	}
	return r.checksRefused() == ""
}

const cleanedUpFirst = "this attempt was cleaned up before its worker started, so nothing is prepared for it any more"

func (r *Run) forgetTeardown() error {
	if !r.cleanupBegan() {
		return nil
	}
	delete(r.State, "teardown")
	delete(r.stages(), "teardown")
	return r.save()
}

// inOrder adds to the wanted stages those that must come before them: the
// checks before anything that takes away what they look at, and the teardown
// before the environment it runs in goes.
func (r *Run) inOrder(wanted []string) []string {
	if !util.Contains(wanted, "teardown") && r.addsTeardown(wanted) {
		wanted = append(wanted, "teardown")
	}
	if !isTerminal(r.Status("execute")) && !util.Contains(wanted, "execute") {
		return wanted
	}
	if !util.Contains(wanted, "teardown") || util.Contains(wanted, "verify") || r.skip("verify") {
		return wanted
	}
	if r.checksRefused() != "" {
		return wanted
	}
	if r.changed != "" {
		r.Log(fmt.Sprintf("[%s] cleaned up without its checks, so it gets no verdict: %s", r.RunID, r.changed))
		return wanted
	}
	r.Log(fmt.Sprintf("[%s] the checks come first: the cleanup takes away what they look at", r.RunID))
	return append(wanted, "verify")
}

// addsTeardown: these stages, which do not name it, bring the teardown with them. A crash between execute and teardown must still tear down.
func (r *Run) addsTeardown(stages []string) bool {
	return isTerminal(r.Status("execute")) && !r.done("teardown") || util.Contains(stages, "release") && !isTerminal(r.Status("teardown")) &&
		(util.Contains(stages, "execute") || r.EnvironmentProfile != nil && r.done("prepare"))
}

// LeftRunning says that something the worker of an attempt started still runs,
// until its teardown; "" when nothing does.
func LeftRunning(state M, runDir string) string {
	stage := func(name string) string { return util.S(util.Get(state, "stages", name, "status")) }
	if stage("execute") != "done" || isTerminal(stage("teardown")) || state["worker_cleanup"] != nil {
		return ""
	}
	left := util.RecordedWorkerLeft(filepath.Join(runDir, "execute.process.json"))
	if len(left) == 0 {
		return ""
	}
	if held := HeldNote(runDir); held != "" {
		return "its worker has ended, but what it started still runs until the teardown: " + spec.InputList(left) +
			". First do what " + held + " says: the teardown can delete files in the workspace"
	}
	again := "`ajx run <trial> --runs " + filepath.Base(runDir)
	return "its worker has ended, but what it started still runs until the teardown: " + spec.InputList(left) +
		". " + again + "` checks, ends it and finishes the report; " + again + " --stages teardown` only checks and ends it"
}
