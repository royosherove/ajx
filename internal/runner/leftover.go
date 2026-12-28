package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What an attempt that did not get to its end still owes, and whether a run can
// go on with it: one answer for `ajx run`, status, doctor and the pages.

func init() { render.CleanupLeft = cleanupLeft } // render cannot import this package

// CleanupOwed says what a run that did not get to its end may have left: the trial
// has [[teardown]] commands with no recorded end, or the attempt has a container,
// or that of an agent is still on record.
// A pause (--stages prepare,execute) is no such run.
func CleanupOwed(runDir string, state M) string {
	trouble := inTrouble(state)
	due := func(stage string) bool { // `wanted`: what the last run of this attempt set out to do; an older ajx did not say
		return trouble || util.Contains(util.Strings(state["wanted"]), stage)
	}
	var owed []string
	commands := util.List(util.Get(util.ReadMap(filepath.Join(runDir, "..", "..", "matrix-plan.json")), "task_inputs", "teardown"))
	teardown := util.S(util.Get(state, "stages", "teardown", "status"))
	started := util.Get(state, "stages", "prepare", "status") == "done" || util.Truthy(state["setup_started"]) || teardown != ""
	finished := teardown == "done" || teardown == "interrupted" || util.Get(state, "teardown", "status") == "ok"
	if len(commands) > 0 && started && !finished && due("teardown") {
		owed = append(owed, "no finished teardown is on record")
	}
	for _, s := range util.Maps(state["still_running"]) {
		if (!finished || util.Map(state["teardown"]) == nil) && util.Int(s["pid"], 0) == 0 { // a container (noteStray), else the ended cleanup names it
			owed = append(owed, util.S(s["name"])+" may still run")
		}
	}
	if !util.WorkerSettled(state) { // a stop that no run made told only the launch record
		for _, s := range util.CutOnRecord(filepath.Join(runDir, "execute.process.json")) {
			if !util.Contains(owed, s.Name+" may still run") {
				owed = append(owed, s.Name+" may still run")
			}
		}
	}
	if name := util.S(util.Get(state, "environment", "name")); name != "" && len(util.MapOr(state["environment_cleanup"])) == 0 && due("release") {
		owed = append(owed, "its container "+name+" may still run")
	}
	if _, box := containerLeft(runDir); box != "" {
		owed = append(owed, box)
	}
	return strings.Join(owed, ", and ")
}

// owedCleanups are the attempts here whose cleanup never ended, or whose worker may still run.
func owedCleanups(out string) (owed []string) {
	for _, a := range spec.AllAttempts(out) {
		if cleanupLeft(a.Dir, a.State) != "" && util.OlderWorker(a.State, a.Dir) == "" {
			owed = append(owed, filepath.Base(a.Dir))
		}
	}
	return owed
}

func inTrouble(state M) bool {
	for _, s := range util.MapOr(state["stages"]) {
		if status := util.S(util.Get(s, "status")); status == "running" || status == "interrupted" || status == "error" {
			return true
		}
	}
	return false
}

// cleanupLeft is what the pages say of the cleanup of an attempt that no ajx
// will finish by itself, beside the result of a teardown that ended; "" for
// nothing. What a copy names belongs to the folder it was copied from.
func cleanupLeft(runDir string, state M) string {
	out := filepath.Dir(filepath.Dir(runDir))
	left := AbandonedAttempt(runDir, state)
	if CopiedAttempt(runDir, state) != "" || left == nil && !leftAlone(out, runDir, state) {
		return ""
	}
	return notCleaned(runDir, state, left)
}

// notCleaned is that by what is on record alone, whoever works on the attempt.
func notCleaned(runDir string, state M, left *Abandoned) string {
	if older := util.OlderWorker(state, runDir); older != "" {
		return older
	}
	if util.OlderSetupBegan(state, util.MapOr(util.ReadMap(filepath.Join(filepath.Dir(filepath.Dir(runDir)), "matrix-plan.json"))["task_inputs"]), runDir) {
		state["setup_started"] = true
	}
	var said []string
	if owed := CleanupOwed(runDir, state); owed != "" {
		said = append(said, owed)
	}
	if left.MayRun() {
		said = append(said, left.Short())
	}
	return strings.Join(said, "; ")
}

// ContainerLeft is the words of containerLeft, or of an environment's container
// that is not confirmed removed, once no ajx is at work on the attempt; "" for
// nothing, for a copy, and for a container that is kept on purpose.
func ContainerLeft(runDir string, state M) string {
	box := ""
	if util.Get(state, "environment_cleanup", "status") != "deferred_teardown" {
		box = render.LeftContainer(state, filepath.Base(runDir))
	}
	if box == "" && !isFile(filepath.Join(runDir, "runner.container.json")) || CopiedAttempt(runDir, state) != "" ||
		AbandonedAttempt(runDir, state) == nil && !leftAlone(filepath.Dir(filepath.Dir(runDir)), runDir, state) {
		return ""
	}
	_, words := containerLeft(runDir)
	return util.OrStr(words, box)
}

// leftAlone: no ajx is at work on this attempt. A run marks what it works on, so
// an attempt whose marks are all older than its lock is not touched by it. Of
// those that the run which asks here works on, only one whose teardown was tried
// and did not end is left: for the others it is still to come.
func leftAlone(out, runDir string, state M) bool {
	again := util.ReadMap(filepath.Join(runDir, "state.json"))
	lock, err := LockRecord(out)
	if err != nil || util.PyJSON(again["stages"]) != util.PyJSON(state["stages"]) { // it goes on
		return false
	}
	if lock == nil {
		return true
	}
	if util.S(lock["host"]) != hostname() || hostname() == "" {
		return false
	}
	if !RecordRuns(lock) || lockPid(lock["pid"]) == os.Getpid() && util.Get(state, "stages", "teardown", "status") == "error" {
		return true
	}
	taken, err := util.ParseTS(util.S(lock["at"]))
	if err != nil {
		return false
	}
	for _, s := range util.MapOr(state["stages"]) {
		if at, err := util.ParseTS(util.S(util.Get(s, "at"))); err != nil || !at.Before(taken) {
			return false
		}
	}
	return true
}

// NotStarted is why `ajx run` never starts the worker of an attempt that has
// none yet, and the way on; "" when it does, or when the worker began.
type NotStarted struct{ RunID, Why, Way string }

// WhyNotStarted reads one attempt of the plan; it changes nothing. nil: a run
// can start its worker, or it began already.
func WhyNotStarted(sp, cell M, rep int) *NotStarted {
	r, err := loadRun(sp, cell, rep, func(string) {}, true)
	if err != nil || r.copied || r.Status("execute") != "" {
		return nil
	}
	why := r.whyNotStarted()
	if why == "" {
		return nil
	}
	way := r.freshAttempt()
	// Nothing is promised of a [[teardown]] whose environment and folder are put away: it can fail.
	// A [[teardown]] that ended and failed is repeated by its named stages only, and only before a plain run puts its folder away.
	unprepared := r.EnvironmentProfile != nil && r.Status("prepare") == "error" && !r.setupStarted() && !r.teardownOpen()
	idle := unprepared && render.TeardownProblems[util.S(util.Get(r.State, "teardown", "status"))] != "" ||
		r.EnvironmentProfile != nil && r.done("archive") && (render.TeardownGone(r.State) || unprepared) &&
			(!util.Truthy(r.State["environment"]) || cleanupConfirmed(r.State))
	if render.ClientCut(r.State) && !render.TeardownGone(r.State) {
		way = "Its cleanup is yours to confirm. " + render.CleanupWay(r.State, "ajx run <trial> --runs "+r.RunID+" --stages "+cleanupStages(r.State)) + ". "
		if why == preflightOpen {
			way += "Then `ajx run <trial> --runs " + r.RunID + "` starts it"
		} else {
			way += r.freshAttempt()
		}
	} else if why == preflightOpen && r.inProject() == "" {
		way = fmt.Sprintf("`ajx run <trial> --runs %s` finishes its cleanup, or names the step that comes first; once that is confirmed, the same command starts it. If it cannot end well, remove yourself what was made under the token %s, then type %s", r.RunID, util.S(r.State["run_token"]), r.byHandWay())
	} else if !r.cleanedUp() && !idle {
		if r.inProject() != "" && r.cleansWithCommand() {
			way = "Its cleanup is yours, for its folder lies inside " + r.inProject() + ": remove what the task made, then type " + r.byHandWay() + ". " + way
		} else {
			way = fmt.Sprintf("`ajx run <trial> --runs %s` only finishes its cleanup%s. %s", r.RunID, render.AfterStep(r.State), way)
		}
	}
	return &NotStarted{r.RunID, why, spec.NameOutput(sp, way)}
}

const preflightOpen = "an earlier run stopped after a [[preflight]] that uses $AJX_RUN_TOKEN had begun, and what that made is cleaned up first"

// whyNotStarted is the same rule that Go follows: [[setup]] and an environment
// are made only once in one attempt, and what a cleanup took away is not made again.
func (r *Run) whyNotStarted() string {
	const setup = "an earlier run stopped after [[setup]] had begun, and ajx never runs setup twice in one attempt"
	prepare := r.Status("prepare")
	switch {
	case prepare == "":
		return ""
	case prepare == "done":
		moved := util.Truthy(r.State["archived"]) || util.Truthy(r.State["environment_cleanup"])
		if !moved && (!r.cleanupBegan() || r.done("teardown") && len(util.List(r.Spec["teardown"])) == 0) ||
			!SetupMayHaveRun(r.Spec, r.State) && r.EnvironmentProfile == nil {
			return ""
		} else if r.EnvironmentProfile == nil && r.State["preflight_made"] == true {
			return preflightOpen
		}
		return cleanedUpFirst
	case r.EnvironmentProfile == nil && r.State["preflight_made"] == true && r.setupStarted():
		return preflightOpen
	case util.S(util.Get(r.stages(), "prepare", "error")) == cleanedUpFirst && (r.setupStarted() || r.EnvironmentProfile != nil):
		return cleanedUpFirst
	case r.setupStarted() && r.State["preflight_made"] != true, prepare == "interrupted" && r.EnvironmentProfile == nil && SetupMayHaveRun(r.Spec, r.State):
		return setup
	case r.EnvironmentProfile != nil && prepare == "error":
		return "the environment of an earlier run could not be prepared, and ajx makes it only once in one attempt"
	case r.EnvironmentProfile != nil:
		return "an earlier run was stopped while it prepared the environment, and ajx makes it only once in one attempt"
	}
	return ""
}

// freshAttempt names the way on. The run folder is what a cleanup is retried
// from: deleting it is no advice before that is done.
func (r *Run) freshAttempt() string {
	way := "For a fresh attempt, use a new output_dir"
	if r.done("archive") && r.cleanedUp() {
		way += " or delete " + r.RunDir
	}
	if util.Truthy(r.State["setup_by_older"]) {
		way += ". An older ajx may have run setup more than once here; what its earlier tries made is not on record: look for it by hand"
	}
	return way
}

// teardownOpen: a [[teardown]] was begun and has no end on record. One that a
// signal cut has one: a plain run does not repeat it here.
func (r *Run) teardownOpen() bool {
	status := r.Status("teardown")
	return status == "running" || status == "error"
}

// cleanedUp: no cleanup of this attempt is open. A plain run still tries the
// [[teardown]] of an environment that could not be prepared.
func (r *Run) cleanedUp() bool {
	untried := r.EnvironmentProfile != nil && r.Status("prepare") == "error" && r.Status("teardown") == "" && len(util.List(r.Spec["teardown"])) > 0
	return !untried && CleanupOwed(r.RunDir, r.State) == "" && render.TeardownProblems[util.S(util.Get(r.State, "teardown", "status"))] == "" &&
		(!util.Truthy(r.State["environment"]) || cleanupConfirmed(r.State))
}

// AttemptsNotStarted are the attempts of the plan that `ajx run` never starts
// (WhyNotStarted), and how many it can start or is not done with.
func AttemptsNotStarted(sp M) (never []*NotStarted, others int) {
	plan, err := spec.RunPlan(sp, nil)
	if err != nil {
		return nil, 0
	}
	for _, it := range plan {
		if n := WhyNotStarted(sp, it.Cell, it.Rep); n != nil {
			never = append(never, n)
			continue
		}
		state := util.ReadMap(filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep), "state.json"))
		if util.S(util.Get(state, "stages", "render", "status")) != "done" {
			others++
		}
	}
	return never, others
}

// Text is what a command says that starts nothing.
func (n *NotStarted) Text() string {
	if n.Why == preflightOpen {
		return n.RunID + ": its worker does not start yet: " + n.Why + ". " + n.Way
	}
	return n.RunID + ": its worker never starts: " + n.Why + ". " + n.Way
}
