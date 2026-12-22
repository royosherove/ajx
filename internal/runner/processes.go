package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/royosherove/ajx/internal/plugin"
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
	if err := r.save(); err != nil {
		return err
	}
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

func (r *Run) ensureWorkerStopped() error {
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
	if _, err := os.Lstat(r.processRecordPath()); util.S(ex["process_record"]) != "" && errors.Is(err, os.ErrNotExist) {
		return r.workerStopped(false, "there is no launch record, and ajx writes it before it starts a worker; no signal sent")
	}
	if util.S(ex["process_record"]) != "" {
		// The run may have moved; the record lives beside its current state.
		if err := util.StopRecordedProcess(r.processRecordPath()); err != nil {
			return r.workerUnconfirmed(err.Error())
		}
		if r.EnvironmentProfile != nil && util.S(r.EnvironmentProfile["backend"]) != "local" {
			// A docker client exiting does not stop docker-exec. The managed
			// backend authenticates its saved container identity before acting.
			mr, err := r.needManaged()
			if err != nil {
				return r.workerUnconfirmed(err.Error())
			}
			result := mr.Abort(r.Ctx())
			ex["environment_abort"] = result
			if result["confirmed"] != true {
				return r.workerUnconfirmed("the environment did not confirm that its workers stopped")
			}
		}
		if reason := r.stopRunnerWorker(); reason != "" {
			return r.workerUnconfirmed(reason)
		}
		if util.RecordedFamilyEnded(r.processRecordPath()) {
			return r.workerStopped(true, util.FamilyEnded)
		}
		return r.workerStopped(false, util.FamilyUnproven)
	}
	// Old records cannot authorize a signal. An absent recorded group can
	// establish termination, but a live/reused PID must be left alone.
	if pid := util.Int(ex["pid"], 0); pid > 1 {
		active, err := util.ProcessGroupActive(pid)
		if err == nil && !active {
			return r.workerStopped(false, "the group of an attempt without a launch record has no live members; no signal sent")
		}
	}
	return r.workerUnconfirmed("launch identity is missing; the original worker cannot be safely identified")
}

func (r *Run) setupStarted() bool {
	return util.Truthy(r.State["setup_started"])
}

func (r *Run) cleanupFailedPrepare(keep bool) error {
	if r.setupStarted() && (r.Status("teardown") != "done" || util.Get(r.State, "teardown", "status") != "ok") {
		if err := r.safe("teardown"); err != nil {
			return err
		}
	}
	if !keep && !r.done("archive") {
		return r.safe("archive")
	}
	return nil
}
