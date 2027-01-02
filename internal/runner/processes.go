package runner

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

func (r *Run) processRecordPath() string {
	return filepath.Join(r.RunDir, "execute.process.json")
}

// workerStopped records `confirmed` only when the system itself says that no
// process of the worker is left.
func (r *Run) workerStopped(proven bool, reason string) error {
	if proven {
		r.State["worker_cleanup"] = M{"status": "stopped", "confirmed": true, "reason": reason}
	} else {
		r.State["worker_cleanup"] = M{"status": util.WorkerUnproven, "confirmed": false, "reason": reason}
		r.Log(fmt.Sprintf("[%s] worker stopped, not confirmed: %s", r.RunID, reason))
	}
	if ex := r.execState(); ex != nil {
		ex["reaped"] = true
	}
	return r.save()
}

func (r *Run) workerUnconfirmed(reason string) error {
	r.State["worker_cleanup"] = M{"status": "unconfirmed", "confirmed": false, "reason": reason}
	if ex := r.execState(); ex != nil {
		ex["reaped"] = false
	}
	// A previous task-cleanup result alone cannot confirm worker termination.
	r.State["teardown"] = M{"status": "skipped", "reason": "worker termination is unconfirmed"}
	_ = r.save() // lastSave tries again; whether the worker runs counts more
	return &ProcessRecoveryError{RunID: r.RunID, Reason: reason}
}

// stopRunnerWorker asks a runner that keeps its worker elsewhere (the docker
// runner's container) to end it; "" when it is gone or there was none.
func (r *Run) stopRunnerWorker() string {
	stopper, ok := r.Runner.(plugin.WorkerStopper)
	if !ok {
		return ""
	}
	stopped := stopper.StopWorker(r.Ctx())
	if stopped == nil {
		return ""
	}
	if ex := r.execState(); ex != nil {
		ex["runner_stop"] = stopped
	}
	if stopped["confirmed"] == true {
		return ""
	}
	reason := util.S(stopped["reason"])
	r.Log(fmt.Sprintf("[%s] %s", r.RunID, reason))
	return reason
}

// containerBack: the record of the container of a launch, the worker's or that of its journey call, went with the reports. The note of
// the launch beside them has it too, as long as docker did not say that the container ended; without it the end of the docker client
// would count as the end of the agent.
func (r *Run) containerBack(launch string) {
	path := filepath.Join(r.RunDir, "runner.container.json")
	if _, ok := r.Runner.(plugin.WorkerStopper); !ok || lexists(path) {
		return
	}
	for _, note := range launchNotes(launch) {
		if rec, ok := readLeft(note); ok && (LeftWorker{LeftRecord: rec}).contained() {
			_ = util.WriteJSON(path, rec.Container)
			return
		}
	}
}

// launchNotes are the notes beside the reports of the launch with this record.
func launchNotes(launch string) []string {
	token := util.S(util.ReadMap(launch)["token"])
	if token == "" {
		return nil
	}
	return util.LeftFiles("", token)
}

func (r *Run) ensureWorkerStopped() error {
	if r.copied {
		return nil // the records lead to the worker of the folder this one is a copy of
	}
	// A later stage (narration) can have left a container of its own, after
	// the worker was confirmed stopped and task cleanup ran. That keeps its
	// own mark, so the task cleanup result is not thrown away.
	later := util.Get(r.State, "worker_cleanup", "later_stage") == true
	if later || util.WorkerSettled(r.State) {
		if reason := r.stopRunnerWorker(); reason != "" {
			r.State["worker_cleanup"] = M{"status": "unconfirmed", "confirmed": false, "reason": reason, "later_stage": true}
			if err := r.save(); err != nil {
				return err
			}
			return &ProcessRecoveryError{RunID: r.RunID, Reason: reason}
		}
		if later {
			proven := util.S(util.Get(r.State, "execute", "process_record")) == "" || util.RecordedFamilyEnded(r.processRecordPath())
			return r.workerStopped(proven, "the container a later stage left is confirmed gone")
		}
		return nil
	}
	ex := r.execState()
	if ex == nil && r.Status("execute") == "" {
		return nil // The task was never attempted.
	}
	if reason := util.OlderWorker(r.State, r.RunDir); reason != "" { // the run refused before it came here
		return r.workerUnconfirmed(reason)
	}
	if util.S(ex["process_record"]) != "" && !util.Launched(r.processRecordPath()) {
		return r.workerStopped(false, "there is no launch record, and ajx writes it before it starts a worker; no signal sent")
	}
	if util.S(ex["process_record"]) != "" {
		r.containerBack(r.processRecordPath())
		if r.done("execute") && len(util.RecordedWorkerLeft(r.processRecordPath())) > 0 {
			r.State["worker_left_running"] = true // a check that is asked later may miss it
			if err := r.save(); err != nil {
				return err
			}
		}
		// The run may have moved; the record lives beside its current state.
		if err := util.StopRecordedProcess(r.processRecordPath()); err != nil {
			return r.workerUnconfirmed(err.Error())
		}
		for _, s := range util.CutOf(r.processRecordPath()) { // by a repair, else the stop of the run told it
			r.noteStray(s)
		}
		if err := r.stopEnvironmentWorker(ex); err != nil {
			return err
		}
		if reason := r.stopRunnerWorker(); reason != "" {
			return r.workerUnconfirmed(reason)
		}
		if util.RecordedFamilyEnded(r.processRecordPath()) {
			if r.State["worker_left_running"] == nil {
				r.State["worker_left_running"] = false
			}
			return r.workerStopped(true, util.FamilyEnded)
		}
		return r.workerStopped(false, util.UnprovenReason(r.processRecordPath()))
	}
	if len(ex) == 0 {
		return r.workerStopped(false, "no launch is on record, and ajx records one before it starts a worker; no signal sent")
	}
	// An older ajx. Its records cannot authorize a signal. An absent recorded
	// group can establish termination, but a live/reused PID must be left alone.
	if pid := util.Int(ex["pid"], 0); pid > 1 && ex["reaped"] != true && !util.OlderWorkerEnded(r.RunDir) {
		if active, err := util.ProcessGroupActive(pid); err != nil || active {
			return r.workerUnconfirmed(fmt.Sprintf("launch identity is missing; the original worker cannot be safely identified, "+
				"and process group %d still runs. End it if it is the worker (`ps -o pid,lstart,args -g %d`); if it is another "+
				"program, %s", pid, pid, util.OlderWayOut(r.RunDir)))
		}
		return r.workerStopped(false, "the group of an attempt without a launch record has no live members; no signal sent")
	}
	if !cleanupConfirmed(r.State) {
		if err := r.stopEnvironmentWorker(ex); err != nil {
			return err
		}
		if util.Truthy(util.Get(ex, "environment_abort", "confirmed")) {
			return r.workerStopped(false, util.OlderStopped)
		}
	}
	return r.workerStopped(false, util.OlderEnded)
}

// stopEnvironmentWorker ends the worker inside an environment profile's
// container: a docker client that ends does not stop docker-exec. The managed
// backend authenticates its saved container identity before acting.
func (r *Run) stopEnvironmentWorker(ex M) error {
	if r.EnvironmentProfile == nil || util.S(r.EnvironmentProfile["backend"]) == "local" {
		return nil
	}
	mr, err := r.needManaged()
	if err != nil {
		return r.workerUnconfirmed(err.Error())
	}
	result := mr.Abort(r.Ctx())
	if ex != nil {
		ex["environment_abort"] = result
	}
	if result["confirmed"] != true {
		return r.workerUnconfirmed("the environment did not confirm that its workers stopped")
	}
	return nil
}

func (r *Run) setupStarted() bool {
	return util.Truthy(r.State["setup_started"])
}

// preflightOwes: a [[preflight]] that uses the run token can make what only the [[teardown]] of this
// attempt finds, and a new prepare gives it another token. So its cleanup is owed before it starts, as for
// [[setup]]. A [[preflight]] that only looks owes nothing.
func (r *Run) preflightOwes(cmd M, workspace string) error {
	if r.setupStarted() || len(util.List(r.Spec["teardown"])) == 0 || !spec.UsesRunToken(r.Spec, util.S(cmd["run"]), workspace) {
		return nil
	}
	delete(r.State, "teardown") // of an earlier prepare
	delete(r.stages(), "teardown")
	r.State["setup_started"], r.State["preflight_made"] = true, true
	return r.save()
}

// olderPreflightOwes: v1.2.3 prepared an attempt again after a failed or cut [[preflight]] and forgot the token under
// which that had made something. Until the next prepare the token is still on record, so the cleanup is owed as above.
func olderPreflightOwes(state, sp M, runDir string) bool {
	prepare := util.S(util.Get(state, "stages", "prepare", "status"))
	if util.OlderKeyKnown(state, "setup_started") || prepare == "" || prepare == "done" || util.S(state["run_token"]) == "" ||
		len(util.List(sp["teardown"])) == 0 || prepare == "interrupted" && len(util.List(sp["setup"])) > 0 { // see cleanupCounts
		return false
	}
	cleaned := util.SecondsBetween(util.S(util.Get(state, "stages", "prepare", "at")), util.S(util.Get(state, "stages", "teardown", "at")))
	if util.Get(state, "teardown", "status") == "ok" && cleaned != nil && *cleaned >= 0 {
		return false
	}
	began, key := util.Maps(sp["preflight"]), "run"
	if prepare == "error" { // what ran is on record, also when the trial file has another command by now
		recorded, _ := util.ReadJSON(filepath.Join(runDir, "preflight.json"), nil)
		began, key = util.Maps(recorded), "cmd"
		// It can be of a try before, whose token is still the one on record when the last try stopped early. ajx cannot tell, so it is owed.
	} else if state["owned_paths"] == nil {
		return false
	}
	return slices.ContainsFunc(began, func(cmd M) bool {
		return spec.UsesRunToken(sp, util.S(cmd[key]), filepath.Join(runDir, "workspace"))
	})
}

// preflightCleaned: what such a [[preflight]] made is gone, and no [[setup]] ran: the attempt can be prepared again.
// (Not one with a named environment, which is made only once.)
func (r *Run) preflightCleaned() error {
	if r.EnvironmentProfile != nil || !preflightGone(r.State) || r.Status("execute") != "" {
		return nil
	}
	r.State["setup_started"] = false
	delete(r.State, "preflight_made")
	if !r.done("prepare") {
		r.Log(fmt.Sprintf("[%s] the cleanup after its [[preflight]] is confirmed; the next `ajx run` prepares this attempt again", r.RunID))
	}
	return r.save()
}

func preflightGone(state M) bool { // an older ajx keeps the mark and runs [[setup]]
	return state["preflight_made"] == true && util.OlderKeyKnown(state, "preflight_made") && util.Get(state, "teardown", "status") == "ok"
}

func (r *Run) cleanupFailedPrepare(keep bool) error {
	if err := r.closeFailedPrepare(keep); err != nil {
		return err
	}
	return r.preflightCleaned()
}

func (r *Run) closeFailedPrepare(keep bool) error {
	if r.setupStarted() && util.Get(r.State, "teardown", "status") != "ok" {
		if r.cleanedByHand || !render.TeardownGone(r.State) && !r.teardownCut() { // else its commands have nowhere to run
			if err := r.safeOrInterrupt("teardown", keep); err != nil {
				return err
			}
		}
	} else if r.setupStarted() && !r.done("teardown") {
		// every command had passed; only what follows them was cut
		if err := r.mark("teardown", "done", nil); err != nil {
			return err
		}
	}
	if r.setupStarted() && r.EnvironmentProfile != nil && util.Truthy(r.State["environment"]) && !cleanupConfirmed(r.State) {
		// keeps the environment when the teardown still needs it
		if err := r.safeOrInterrupt("release", keep); err != nil {
			return err
		}
	}
	if r.done("archive") {
		return nil
	}
	if keep {
		if err := r.purgeCredentials(false); err != nil { // a kept workspace never keeps copied credentials
			r.Log(fmt.Sprintf("[%s] %v", r.RunID, err))
		}
		return nil
	}
	return r.safeOrInterrupt("archive", keep)
}

// safeOrInterrupt is safe; a signal that cuts the stage gets the cleanup of any other interruption.
func (r *Run) safeOrInterrupt(stage string, keep bool) error {
	err := r.safe(stage)
	if util.Interrupted(err) {
		return r.handleInterrupt(stage, keep)
	}
	return err
}

// removeOwedContainer is all a plain rerun does for an attempt whose container
// an interrupted run left behind: no worker, no narration, no report.
func (r *Run) removeOwedContainer(keep bool) error {
	r.Log(fmt.Sprintf("[%s] an interrupted run did not confirm that its container is gone; this run only cleans up", r.RunID))
	if err := r.safeOrInterrupt("release", keep); err != nil {
		return err
	}
	if !keep && cleanupConfirmed(r.State) && !r.done("archive") {
		if err := r.safeOrInterrupt("archive", keep); err != nil {
			return err
		}
	}
	r.logContainer()
	if cleanupConfirmed(r.State) {
		r.Log(fmt.Sprintf("[%s] to finish its report, run the same command again", r.RunID))
	}
	return nil
}

// logNotStarted says why a rerun started no worker, and the way on.
func (r *Run) logNotStarted(stages []string) {
	if !r.setupStarted() && r.EnvironmentProfile == nil || CleanupOnly(stages) {
		return
	}
	if why := r.whyNotStarted(); why != "" {
		r.Log(fmt.Sprintf("[%s] the worker was not started: %s. %s", r.RunID, why, r.freshAttempt()))
	}
}
