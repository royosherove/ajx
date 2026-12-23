package runner

import (
	"path/filepath"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a later command must know before it asks the checks of an attempt, or
// runs its cleanup, in the place of the ajx that made it.

// teardownRuns: these stages (none: a plain run) start the [[teardown]] commands
// of this attempt, named or owed.
func (r *Run) teardownRuns(stages []string) bool {
	cut := r.setupStarted() && !r.done("prepare")
	return util.Contains(stages, "teardown") ||
		isTerminal(r.Status("execute")) && !r.done("teardown") && r.Status("teardown") != "interrupted" ||
		cut && util.S(util.Get(r.State, "teardown", "status")) != "ok"
}

// valuesProblem refuses a cleanup whose commands would get other variables than
// the attempt ran with: they could remove something else, and leave what the
// attempt made. The values themselves are kept nowhere: they can be secret.
func (r *Run) valuesProblem(stages []string) error {
	if r.cleanedByHand || len(util.List(r.Spec["teardown"])) == 0 ||
		!r.done("prepare") && !r.setupStarted() || // nothing was made yet, and it is prepared with today's values
		!r.teardownRuns(stages) || r.teardownSettled() {
		return nil
	}
	first := ""
	if note := HeldNote(r.RunDir); note != "" {
		first = "First do what " + note + " says. "
	}
	why := r.otherValues()
	if why == "" {
		return nil
	}
	put := "Put the values back as they were when the attempt ran"
	if spec.CannotTell(why) {
		put = "Put " + filepath.Base(util.S(r.Spec["path"])) + " back exactly as it was when the attempt ran"
	}
	put += ", and repeat this command; then change them again. Or remove"
	if !spec.CanPutBack(why) {
		put = "Remove"
	}
	return spec.Errorf("%s", spec.NameOutput(r.Spec, r.RunID+": its cleanup was not run: "+why+
		", so its commands could remove something else and leave what this attempt made. "+first+put+" what it made yourself, and say so: `ajx run <trial> --runs "+
		r.RunID+" --stages "+cleanupStages(r.State)+" --cleaned-by-hand`"))
}

func (r *Run) otherValues() string {
	return spec.ValuesChange(r.Spec, r.Cell, util.Map(r.State["command_values"]), r.RunDir)
}

func cleanupStages(state M) string {
	if util.Truthy(state["environment"]) {
		return "teardown,release,render,archive"
	}
	return "teardown,render"
}

// HeldNote is the file that a person must follow before anything else is done
// with an attempt whose agent moved their sign-in; "" when there is none.
func HeldNote(runDir string) string {
	if note := filepath.Join(runDir, heldFile); lexists(note) { // gone: they did, and the next run finds it so
		return note
	}
	return ""
}

// CleanupAgain is the command that repeats a cleanup which is on record as not
// confirmed; "" when none can: nothing is recorded, or something else comes first.
func CleanupAgain(state M, runDir string) string {
	runID := filepath.Base(runDir)
	_, problem := render.TeardownProblems[util.S(util.Get(state, "teardown", "status"))]
	ended := util.S(util.Get(state, "stages", "teardown", "status"))
	if !problem || ended != "done" && ended != "interrupted" || render.TeardownGone(state) || util.WorkerMayRun(state) || HeldNote(runDir) != "" {
		return ""
	}
	return "ajx run <trial> --runs " + runID + " --stages " + cleanupStages(state)
}

// noteWorkerLeft records what the worker left running for the checks, so that a
// later ajx can tell whether it still does.
func (r *Run) noteWorkerLeft() {
	r.State["worker_left"] = anyList(util.RecordedWorkerLeft(r.processRecordPath()))
	if runner, ok := r.Runner.(interface{ Began(*plugin.Ctx) string }); ok && r.inContainer() {
		r.State["container_began"] = runner.Began(r.Ctx())
	}
	if runner, ok := r.Runner.(interface{ WorkersLeft(*plugin.Ctx) bool }); ok && r.inContainer() {
		r.State["container_left"] = runner.WorkersLeft(r.Ctx())
	}
}

// endsAll notes, before everything in the attempt's container is ended (a check
// at its time limit, a stop), that the checks still to come miss what the worker left.
func (r *Run) endsAll() {
	if r.done("execute") && !r.done("verify") && r.State["container_left"] != false {
		r.State["worker_left_running"] = true
		_ = r.save() // a stop of ajx may not come back from here
	}
}

// missesWorld notes, for checks that another ajx left unasked, that what they
// look at is not there as the worker left it: ajx ended it as it gave up
// waiting, or the machine or the container was started again meanwhile.
func (r *Run) missesWorld(ctx *plugin.Ctx) {
	if r.workerRan {
		r.noteWorkerLeft() // what ended by itself meanwhile is no loss
		_ = r.save()
		return
	}
	if !r.done("execute") || r.cleanupBegan() {
		return
	}
	left, known := r.State["worker_left"]
	gone := util.LostSince(r.processRecordPath(), util.Strings(left), known)
	if runner, ok := r.Runner.(interface{ Ended(*plugin.Ctx) string }); ok && r.inContainer() && r.State["container_left"] != false {
		gone = gone || runner.Ended(ctx) != ""
	}
	began := util.S(r.State["container_began"])
	if runner, ok := r.Runner.(interface{ Began(*plugin.Ctx) string }); ok && !gone && began != "" && r.inContainer() && r.State["container_left"] != false {
		now := runner.Began(ctx)
		gone = now != "" && now != began
	}
	if gone {
		r.State["worker_left_running"] = true
	}
}
