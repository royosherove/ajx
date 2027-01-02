package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// interruptSignals subscribes to the signals that interrupt one cleanup step
// at a time while interruption cleanup runs (tests replace it).
var interruptSignals = func() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, util.StopSignals...)
	return ch, func() { signal.Stop(ch) }
}

// stepWatcher gives each interruption-cleanup step a context that the next
// signal cancels, like Python's KeyboardInterrupt landing in one cleanup step.
type stepWatcher struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	last   string
	stop   func()
	done   chan struct{}
}

func newStepWatcher() *stepWatcher {
	ch, stop := interruptSignals()
	w := &stepWatcher{stop: stop, done: make(chan struct{})}
	go func() {
		for {
			select {
			case sig := <-ch:
				w.mu.Lock()
				w.last = signalText(sig)
				if w.cancel != nil {
					w.cancel()
				}
				w.mu.Unlock()
			case <-w.done:
				return
			}
		}
	}()
	return w
}

func signalText(sig os.Signal) string {
	if s, ok := sig.(syscall.Signal); ok {
		if s == syscall.SIGINT {
			return "" // signal.default_int_handler raises KeyboardInterrupt()
		}
		return fmt.Sprintf("signal %d", int(s))
	}
	return ""
}

func (w *stepWatcher) step() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	w.mu.Lock()
	w.cancel = cancel
	w.mu.Unlock()
	return ctx, func() {
		w.mu.Lock()
		w.cancel = nil
		w.mu.Unlock()
		cancel()
	}
}

func (w *stepWatcher) lastSignal() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

func (w *stepWatcher) close() {
	w.stop()
	close(w.done)
}

// cleanupInterrupted tries each cleanup step once; keeps a failed release
// recoverable and the interruption intact.
func (r *Run) cleanupInterrupted(stage string, keepWorkspace bool) error {
	cleanup := M{"stage": stage, "at": util.Now(), "steps": M{}}
	r.State["interruption_cleanup"] = cleanup
	steps := cleanup["steps"].(M)
	watcher := newStepWatcher()
	defer watcher.close()
	outer := r.goctx
	defer func() { r.goctx = outer }()
	var saveErr error

	attempt := func(name string, action func() error) {
		tracked := util.Contains(Stages, name) && name != stage
		stepCtx, done := watcher.step()
		r.goctx = stepCtx
		err := func() error {
			if tracked {
				if err := r.begin(name); err != nil {
					return err
				}
			}
			return action()
		}()
		interrupted := stepCtx.Err() != nil
		done()
		r.goctx = outer
		var result M
		switch {
		case err == nil && (!interrupted || name == "release"): // the removal is not cut short
			result = M{"status": "done"}
		case util.Interrupted(err) || interrupted:
			result = M{"status": "interrupted", "error": "KeyboardInterrupt: " + watcher.lastSignal()}
		default:
			result = M{"status": "error", "error": pyErrString(err)}
		}
		steps[name] = result
		if name == "teardown" && result["status"] == "error" {
			r.Log(fmt.Sprintf("[%s] teardown failed: %s", r.RunID, pyMessage(err)))
		}
		var serr error
		if tracked {
			extra := util.Copy(result)
			delete(extra, "status")
			serr = r.mark(name, util.S(result["status"]), extra)
		} else {
			serr = r.save()
		}
		if serr != nil && saveErr == nil {
			saveErr = serr
		}
	}

	released := func() bool {
		return r.EnvironmentProfile == nil || !util.Truthy(r.State["environment"]) || cleanupConfirmed(r.State)
	}

	// Harness.Run reaps an interrupted launch and cancels container workers.
	// A completed execution can still have descendants retained for verification.
	attempt("stop_processes", r.ensureWorkerStopped)
	if ((r.done("prepare") && isTerminal(r.Status("execute"))) || r.setupStarted()) && !r.done("teardown") && !r.staysCut() && stage != "teardown" {
		attempt("teardown", func() error { return r.callStage("teardown") })
	}
	// A removal that just failed is not tried twice: with a silent Docker that doubles the wait.
	if !released() && !(stage == "release" && util.Get(r.State, "environment_cleanup", "status") == "failed") {
		attempt("release", func() error { return r.callStage("release") })
	}
	if !keepWorkspace && util.Truthy(r.State["paths"]) {
		if released() {
			attempt("archive", func() error { return r.callStage("archive") })
		} else if stage != "archive" {
			if err := r.mark("archive", "error", M{"error": "environment release was not confirmed; " +
				"retaining original owned paths for cleanup retry"}); err != nil && saveErr == nil {
				saveErr = err
			}
		}
	}
	if !r.done("archive") {
		// Failed release and --keep-workspace retain evidence roots, never copied auth.
		attempt("credentials", func() error { return r.purgeCredentials(false) })
	}
	if !keepWorkspace {
		r.filesLeft()
	}
	if err := r.preflightCleaned(); err != nil && saveErr == nil {
		saveErr = err
	}
	return saveErr
}

func (r *Run) detectInterrupted() error {
	if ex := r.execState(); len(ex) > 0 && util.OlderWorker(r.State, r.RunDir) == "" {
		if _, known := ex["runner_stop"]; !known { // from here on this ajx records the containers of an older one's attempt
			ex["runner_stop"] = nil
		}
	}
	if !r.copied {
		for _, record := range util.GlobIn(r.RunDir, "*.process.json") {
			if record != r.processRecordPath() { // a model call that a killed ajx left at work: this one would run beside it
				for _, s := range util.CutOf(record) {
					r.noteStray(s)
				}
				r.containerBack(record)
				util.EndCall(record, r.Log)
			}
		}
	}
	// Every ajx since v1.2.3 writes archive_tried when it begins to archive. An
	// archive that failed without it was the older ajx's: what is left of the
	// original can be less than its copy.
	// An older one that prepared again after this ajx kept its keys, but made a
	// new run_token.
	if !util.OlderKeyKnown(r.State, "archive_tried") && r.Status("archive") != "" && r.Status("archive") != "done" {
		r.State["archive_tried"], r.State["archive_error"] = true, util.Get(r.stages(), "archive", "error")
	}
	if !r.olderOwes && !util.OlderKeyKnown(r.State, "preflight_made") {
		delete(r.State, "preflight_made") // it may have run [[setup]] since
	}
	if token := util.S(r.State["run_token"]); token != "" {
		r.State["prepare_token"] = token
	}
	// A stage that still runs was cut by a kill: since when, and when that was found. A command of the
	// trial may have written a file in that time (spec.commandTimes), whatever becomes of the stage's mark.
	cut := util.List(r.State["cut"])
	for _, stage := range []string{"prepare", "verify", "teardown"} {
		at := util.Get(r.stages(), stage, "at")
		known := false // a cleanup leaves a cut verify as it was
		for _, c := range cut {
			c := util.List(c)
			known = known || len(c) == 2 && c[0] == at
		}
		if r.Status(stage) == "running" && !known {
			cut = append(cut, []any{at, util.Now()})
		}
	}
	if len(cut) > len(util.List(r.State["cut"])) {
		r.State["cut"] = cut
		if err := r.save(); err != nil {
			return err
		}
	}
	if (r.EnvironmentProfile != nil || r.setupStarted()) && r.Status("prepare") == "running" {
		if err := r.mark("prepare", "interrupted", M{"note": "ajx stopped during preparation; keeping the original " +
			"owned paths and environment for cleanup without replay",
			"started_at": nil}); err != nil { // when it was cut is not known: see "cut"
			return err
		}
		r.Log(fmt.Sprintf("[%s] prepare was interrupted; cleaning up the recorded attempt", r.RunID))
	}
	if r.Status("teardown") == "running" && util.Get(r.State, "teardown", "status") == "ok" {
		// Every command had passed; only the mark of its end is missing.
		if err := r.mark("teardown", "done", nil); err != nil {
			return err
		}
	}
	killed := slices.ContainsFunc([]string{"execute", "verify", "teardown"}, func(stage string) bool { return r.Status(stage) == "running" })
	if r.Status("execute") == "running" {
		if err := r.ensureWorkerStopped(); err != nil {
			return err
		}
		ex := util.Copy(r.execState())
		ex["stop_reason"] = "interrupted"
		ex["interrupted"] = true
		// When the task ended is not known: this is only when somebody looked. Its owner saw it, but of a
		// container only the docker client.
		if task := util.RecordedTask(r.processRecordPath()); task != nil && !contained(r.RunDir, r.State) && !util.Truthy(ex["stopped_at"]) {
			ex["started_at"], ex["stopped_at"] = task.StartedAt, task.StoppedAt
		}
		r.State["execute"] = ex
		if err := r.mark("execute", "interrupted", M{"note": "ajx was not running when this run was resumed; the worker " +
			"may have been killed or finished unobserved"}); err != nil {
			return err
		}
		r.Log(fmt.Sprintf("[%s] execute was interrupted; keeping its evidence, not re-running the task", r.RunID))
	}
	if killed {
		if said := spec.CountsAsWorkers(r.Spec); said != "" { // the cleanup comes next, and not each person asked for the status
			r.Log(fmt.Sprintf("[%s] %s", r.RunID, strings.TrimSpace(said)))
		}
	}
	if r.Status("execute") == "done" && !isTerminal(r.Status("teardown")) && r.State["worker_cleanup"] == nil {
		// The worker ended by itself in an earlier run (--stages prepare,execute).
		// What it left stays up for the checks, as in one run; teardown ends it.
		// (Not when teardown was cut: a rerun does not repeat that one.)
		return nil
	}
	if isTerminal(r.Status("execute")) || util.Get(r.State, "worker_cleanup", "confirmed") == false {
		return r.ensureWorkerStopped()
	}
	return nil
}

func (r *Run) ready(stage string) bool {
	if stage == "execute" {
		return r.done("prepare")
	}
	for _, p := range Prereqs[stage] {
		if !isTerminal(r.Status(p)) {
			return false
		}
	}
	return true
}

func (r *Run) skip(stage string) bool {
	st := r.Status(stage)
	if stage == "prepare" && r.EnvironmentProfile != nil && isTerminal(st) {
		return true // A failed owned attempt is evidence, not permission to allocate a replacement.
	}
	if stage == "prepare" && r.setupStarted() && isTerminal(st) {
		return true
	}
	if stage == "prepare" && st == "interrupted" {
		return SetupMayHaveRun(r.Spec, r.State) // cut before any setup: as after a kill, it is prepared again
	}
	if st == "interrupted" && (util.Contains(RedoWhenInterrupted, stage) || stage == "archive") { // archive can always be repeated
		return false // e.g. Stop during reporting: finish the report instead of leaving it half written
	}
	if stage == "extract" && r.asksOwed() || stage == "narrate" && r.journeyOwed() {
		return false
	}
	return st == "done" || st == "interrupted" || (stage == "execute" && st == "error")
}

// asksOwed: the extract stage reads done, but it holds no answer and there is a journey to ask about. An
// older ajx called a failed extraction done, also when only the journey was told again later.
func (r *Run) asksOwed() bool {
	return asksFailed(r.RunDir) && r.hasJourney()
}

func asksFailed(runDir string) bool {
	asks, err := util.ReadMapStrict(filepath.Join(runDir, "asks.json"))
	status := util.S(asks["extraction_status"])
	return err == nil && (strings.HasPrefix(status, "failed") || strings.HasPrefix(status, "skipped"))
}

// ReportCalls is how many model calls a plain start makes at most for the report
// of this attempt: the worker's own account, one by the reporter when that is no
// journey, and the asks. The rules are those of skip, stageNarrate and stageExtract.
func ReportCalls(h plugin.Harness, state M, runDir string, toStart bool) int {
	own := 0
	if h.Base().CanResume {
		own = 1
	}
	if toStart {
		return own + 2
	}
	status := func(stage string) string { return util.S(util.Get(state, "stages", stage, "status")) }
	execute, told := status("execute"), util.S(state["journey_provenance"])
	if execute != "running" && execute != "done" && execute != "interrupted" {
		return 0 // no worker ran, so there is nothing to tell
	}
	calls, has := 0, told != "" && told != JourneyUnavailable && isFile(filepath.Join(runDir, "journey.md"))
	if status("narrate") != "done" || told == JourneyUnavailable &&
		(status("normalize") != "done" || isFile(filepath.Join(runDir, "telemetry.execute.json"))) { // it is made again first
		switch {
		case !has || !strings.HasPrefix(told, "self-narrated"):
			calls = 1
			if util.Truthy(util.Get(state, "execute", "session_id")) || execute == "running" {
				calls += own
			}
		case !util.Truthy(state["archived"]) && !util.Truthy(state["environment_cleanup"]):
			calls = own
		}
	}
	if calls > 0 || has && (status("extract") != "done" || asksFailed(runDir)) {
		calls++
	}
	return calls
}

// journeyOwed: narrate reads done, but the reporter had returned no text. An older ajx called that done.
func (r *Run) journeyOwed() bool {
	ran := r.Status("execute") == "done" || r.Status("execute") == "interrupted"
	return ran && r.State["journey_provenance"] == JourneyUnavailable && isFile(filepath.Join(r.RunDir, "telemetry.execute.json"))
}

// hasJourney: a journey is told, by the worker or by the reporter.
func (r *Run) hasJourney() bool {
	told := util.S(r.State["journey_provenance"])
	return told != "" && told != JourneyUnavailable && isFile(filepath.Join(r.RunDir, "journey.md"))
}

// signInEnds is what a process does with the copy of the sign-in when it leaves the attempt.
func (r *Run) signInEnds(stages []string, ended bool, err error) {
	// Who runs stage by stage needs the sign-in once more: narrate resumes the agent's session.
	var refused *StageRefusalError
	if !((ended || errors.As(err, &refused)) && len(stages) > 0 && !util.Contains(stages, "archive") && r.done("prepare") && !isTerminal(r.Status("narrate"))) {
		r.leaveNoSignIn()
	} else if len(util.Map(r.State["archived"])) == 0 { // the process of the next stages would not know it
		r.noteRenewal(r.liveRoot("config_dir"))
	}
	r.signInsChecked()
}

// Go runs the wanted stages of this attempt (Python Run.go). ctx cancellation
// is an interruption: the worker is stopped, cleanup runs, and the returned
// error satisfies util.Interrupted.
func (r *Run) Go(ctx context.Context, stages []string, keepWorkspace bool) (state M, err error) {
	if r.crowd != nil {
		defer r.crowd.leaves(r)
	}
	defer r.guardEnds()
	if r.Status("execute") == "" && !isTerminal(r.Status("prepare")) && (len(stages) == 0 || util.Contains(stages, "prepare")) {
		// Before anything is marked: a prepare that failed cannot always be repeated. In the folder
		// above: a run folder that holds something and no state is refused.
		err := r.roomIn(r.OutDir)
		util.DropRoom(r.OutDir)
		if err != nil {
			return r.State, err
		}
	} else if r.done("prepare") && r.Status("execute") == "" && (len(stages) == 0 || util.Contains(stages, "execute")) {
		if err := r.hasRoom(); err != nil {
			return r.State, err
		}
	}
	ended, named := false, stages // archive counts also when the workspace is kept
	defer func() {
		if !r.endsOnly { // else this process goes on with the attempt, or endCut's caller does it
			r.signInEnds(named, ended, err)
		}
		r.signInGone()
	}()
	r.takeUpSignIns()
	r.holdsSignIn()
	defer func() {
		if saveErr := r.lastSave(); saveErr != nil && err == nil {
			err = saveErr
		}
	}()
	defer func() {
		if r.State["run_dir_mode"] != nil && !r.checksOwed() { // given up, or refused: nothing runs in the saved folder any more
			r.closeArchived(false)
		}
	}()
	defer r.stopCheckLeftovers() // when no teardown followed the checks
	defer func() {
		if syncErr := r.syncRunRecord(); syncErr != nil {
			if err == nil {
				err = syncErr
			} else {
				r.Log(fmt.Sprintf("[%s] final run.json update failed: %s", r.RunID, pyMessage(syncErr)))
			}
		}
	}()
	defer r.projectCloses()
	defer r.noteBeside()
	defer r.closeHome()
	defer r.noteWorkspace()
	if ctx == nil {
		ctx = context.Background()
	}
	r.goctx = ctx
	if !r.copied && exists(r.processRecordPath()) {
		util.NoteRecord(r.processRecordPath()) // what an earlier ajx left of the worker ends with this one too
	}
	if util.Truthy(r.Spec["_cleanup_only"]) && !CleanupOnly(stages) {
		return r.State, spec.Errorf("saved cleanup profiles allow only teardown, release, render and archive")
	}
	// A release-only request explicitly disposes of the environment. A teardown retry
	// that also names release must still retain the environment if that retry fails.
	r.explicitRelease = util.Contains(stages, "release") && !util.Contains(stages, "teardown")
	if err := r.noteOlderShell(); err != nil { // before anything changes the attempt
		return r.State, err
	}
	if err := r.detectInterrupted(); err != nil {
		if r.interrupted() {
			r.logContainer()
			return r.State, &interruptError{}
		}
		return r.State, err
	}
	if r.State["run_dir_mode"] != nil { // left by an ajx that was killed
		r.closeArchived(r.checksOwed())
	}
	if r.endsOnly {
		return r.State, nil
	}
	r.checksRan = r.Status("verify") != "" // a killed ajx could not end what its checks started
	if len(stages) > 0 {
		var unknown []string
		for _, s := range stages {
			if !util.Contains(Stages, s) {
				unknown = append(unknown, s)
			}
		}
		if len(unknown) > 0 {
			return r.State, valueErr("unknown stage(s) %s; stages are %s", pyList(unknown), pyList(Stages))
		}
	}
	if err := r.valuesProblem(stages); err != nil {
		return r.State, err
	}
	if err := r.acceptShell(); err != nil {
		return r.State, err
	}
	r.closeHome()                                                                     // left open by an ajx that was killed
	if r.State["workspace_left"] != nil && !lexists(util.S(r.paths()["workspace"])) { // the person removed the original: what comes there now is theirs
		delete(r.State, "workspace_left")
		if err := r.save(); err != nil {
			return r.State, err
		}
	}
	if err := r.useFirstPlace(stages); err != nil {
		return r.State, err
	}
	r.compareWorkspace(stages)
	keepWorkspace = r.keeps(stages, keepWorkspace)
	r.keeping = keepWorkspace
	if err := r.cleanupCounts(stages, keepWorkspace); err != nil {
		return r.State, err
	}
	if r.setupStarted() && isTerminal(r.Status("prepare")) && !r.done("prepare") && util.Contains(stages, "teardown") {
		delete(r.stages(), "teardown") // asked for by name: repeat it, also when a signal cut it
	}
	if r.waiting["teardown"] && r.setupStarted() && isTerminal(r.Status("prepare")) && !r.done("prepare") { // the folder stays until the person said that the cleanup is done
		err := r.purgeCredentials(false)
		r.Log(r.waits)
		return r.State, err
	}
	if r.EnvironmentProfile != nil && r.Status("prepare") == "interrupted" && !(r.cleanedByHand && r.setupStarted()) {
		if r.cleanedByHand && len(util.List(r.State["still_running"])) > 0 { // what a cut preflight left; the rest is as ever
			if err := r.safeOrInterrupt("teardown", keepWorkspace); err != nil {
				return r.State, err
			}
		}
		// As with failed preparation, release before archiving and purging credentials.
		// Retry unconfirmed cleanup against the same paths, even with --stages prepare.
		if !r.done("archive") {
			if keepWorkspace {
				if err := r.cleanupInterrupted("prepare", true); err != nil {
					return r.State, err
				}
			} else if err := r.cleanupFailedPrepare(false); err != nil {
				return r.State, err
			}
		}
		r.logNotStarted(stages)
		return r.State, nil
	}
	if r.setupStarted() && isTerminal(r.Status("prepare")) && !r.done("prepare") {
		err := r.cleanupFailedPrepare(keepWorkspace)
		if err == nil {
			r.logNotStarted(stages)
		}
		return r.State, err
	}
	if len(stages) == 0 && r.containerOwed() {
		return r.State, r.removeOwedContainer(keepWorkspace)
	}
	if len(stages) > 0 {
		var blocked []string
		for _, s := range stages {
			if util.Contains(NotRedoable, s) && isTerminal(r.Status(s)) {
				blocked = append(blocked, s)
			}
		}
		if len(blocked) > 0 {
			return r.State, &StageRefusalError{RunID: r.RunID, Stages: blocked}
		}
		if util.Contains(stages, "verify") {
			if _, refusal := r.checkAgain(); refusal != "" {
				return r.State, &StageRefusalError{RunID: r.RunID, Stages: []string{"verify"}, Reason: refusal}
			}
		}
		if keepWorkspace { // archive is not done, so its mark stays
			stages = without(stages, "archive")
		}
		if util.Truthy(r.State["archived"]) {
			if util.Truthy(r.State["left_out"]) && util.Contains(stages, "teardown") && util.Get(r.State, "teardown", "status") == "ok" {
				r.Log(fmt.Sprintf("[%s] teardown is confirmed and the kept workspace lacks files it may need; nothing is repeated", r.RunID))
				stages = slices.DeleteFunc(slices.Clone(stages), func(s string) bool { return s == "teardown" })
				if len(stages) == 0 {
					return r.State, nil
				}
			}
			if left := util.Strings(r.State["left_out"]); len(left) > 0 && util.Contains(stages, "verify") {
				r.Log(fmt.Sprintf("[%s] refusing to redo ['verify'] after archive: the kept workspace lacks %s, so a check could "+
					"give another answer now; the existing results are kept. Add a repetition to check again", r.RunID, leftOutListing(left)))
				stages = slices.DeleteFunc(slices.Clone(stages), func(s string) bool { return s == "verify" })
				if len(stages) == 0 {
					return r.State, nil
				}
			}
			var late, keep []string
			for _, s := range stages {
				if util.Contains(NotRedoableAfterArchive, s) {
					late = append(late, s)
				} else {
					keep = append(keep, s)
				}
			}
			if len(late) > 0 {
				r.Log(fmt.Sprintf("[%s] refusing to redo %s after archive: the session can no longer be "+
					"resumed from its original workspace; the existing journey is kept", r.RunID, pyList(late)))
				stages = keep
			}
		} else if util.Truthy(r.State["environment_cleanup"]) && util.Contains(stages, "narrate") {
			r.Log(fmt.Sprintf("[%s] refusing to resume narration after environment release; "+
				"keeping the existing journey", r.RunID))
			stages = without(stages, "narrate")
		}
		if len(stages) == 0 { // every named stage was refused; an empty list below means all stages
			ended = true
			return r.State, nil
		}
		for _, s := range stages { // explicitly requested post-processing stages are redone
			delete(r.stages(), s)
		}
		if err := r.save(); err != nil {
			return r.State, err
		}
	}
	var wanted []string
	for _, s := range Stages {
		if len(stages) == 0 || util.Contains(stages, s) || s == "archive" && util.Truthy(r.State["workspace_waits"]) {
			wanted = append(wanted, s)
		}
	}
	if keepWorkspace {
		wanted = without(wanted, "archive")
	}
	wanted = r.inOrder(wanted)
	r.wanted = wanted
	r.State["wanted"] = anyList(wanted) // saved with the next mark: `ajx status` tells a pause from an end without a word
	redo := []string(nil)               // checks that were asked again: the report was made with the older ones
	// A plain rerun that tells the journey or extracts the asks again (they had failed) also does
	// again what is made from them: finished asks or a finished report would still show the failure.
	stale := func(stage string) bool {
		return len(stages) == 0 && (stage == "extract" && r.retold || (stage == "measure" || stage == "render") && r.remade)
	}
	for _, stage := range Stages {
		if (!util.Contains(wanted, stage) || r.skip(stage) && !stale(stage)) && !util.Contains(redo, stage) {
			continue
		}
		if stage == "archive" && !util.Truthy(r.State["paths"]) {
			continue
		}
		if !r.ready(stage) {
			r.Log(fmt.Sprintf("[%s] skip %s: prerequisites %s not reached", r.RunID, stage, pyTuple(Prereqs[stage])))
			continue
		}
		if r.waiting[stage] {
			if stage == "verify" {
				if r.Status(stage) == "running" { // cut by a kill, and not asked again
					if err := r.mark(stage, "interrupted", nil); err != nil {
						return r.State, err
					}
				}
				r.State["no_verdict"] = true // the digest and the pages are made again once there is one
			}
			continue
		}
		if stage == "verify" {
			if refusal := r.checksRefused(); refusal != "" { // the checks were cut or broke, and the cleanup ran since
				r.Log(fmt.Sprintf("[%s] %s", r.RunID, refusal))
				if r.Status(stage) == "running" { // cut by a kill, and never asked again
					if err := r.mark(stage, "interrupted", nil); err != nil {
						return r.State, err
					}
				}
				continue
			}
		}
		var err error
		if r.interrupted() {
			// The interruption landed between stages: Python marks the next stage interrupted.
			err = util.ErrInterrupted
		} else if err = r.begin(stage); err == nil {
			err = r.callStage(stage)
			if err == nil && !r.interrupted() {
				if stage == "verify" && r.State["no_verdict"] == true { // so say the digest and the pages: make them again
					delete(r.State, "no_verdict")
					for _, s := range []string{"normalize", "measure", "render"} {
						if r.stages()[s] != nil {
							delete(r.stages(), s)
							wanted = append(wanted, s)
						}
					}
				}
				err = r.mark(stage, "done", nil)
			}
		}
		if err == nil && stage == "verify" && isFile(filepath.Join(r.RunDir, "run.json")) {
			redo = []string{"measure", "render"}
		}
		if err == nil && !r.interrupted() {
			continue
		}
		if r.notBegun {
			return r.State, &interruptError{}
		}
		if util.Interrupted(err) || r.interrupted() {
			return r.State, r.handleInterrupt(stage, keepWorkspace)
		}
		if stage == "verify" {
			r.State["no_verdict"] = true
		}
		_ = r.mark(stage, "error", M{"error": pyErrString(err), "trace": traceText(err)})
		r.Log(fmt.Sprintf("[%s] %s failed: %s", r.RunID, stage, pyMessage(err)))
		if stage == "release" {
			r.logContainer()
		}
		if stage == "execute" {
			// A lost process owner is not a normal task failure. Verification
			// and reporting must not race a worker whose stop is uncertain.
			serr := r.ensureWorkerStopped()
			if serr != nil && util.DiskFull(serr) { // it is stopped, only not on record: the teardown is owed
				serr = nil
			}
			if serr != nil {
				r.logContainer()
				return r.State, serr
			}
		}
		if stage == "prepare" {
			if serr := r.cleanupFailedPrepare(keepWorkspace); serr != nil {
				return r.State, serr
			}
			break
		}
	}
	if r.waits != "" {
		r.Log(r.waits)
		r.closeArchived(false) // the reports are done, and nobody knows when the person comes back
	}
	ended = true
	return r.State, nil
}

// keeps says whether the folders of this attempt stay where they are. Once asked for (--keep-workspace) that holds for
// every later run: the person may have worked in them. Only an archive that is named without a cleanup takes them, and
// ends the wish when it begins; the commands that ajx prints for an owed cleanup name one too. An older ajx did not note
// the wish: then they stay as well.
func (r *Run) keeps(stages []string, asked bool) bool {
	noted, known := r.State["workspace_kept"].(bool)
	why := "an earlier run was asked to keep it (--keep-workspace)"
	if !known { // a kill during prepare is no wish: nobody worked there
		killed := r.Status("prepare") == "interrupted" && r.State["interruption_cleanup"] == nil
		noted, why = r.Status("prepare") != "" && !killed && r.Status("archive") == "", "an older ajx did not note whether you asked to keep it"
	}
	if r.Status("archive") == "running" { // a kill cut it as it began: it was ordered, or nobody had the wish
		noted = false
	}
	names := util.Contains(stages, "archive")
	ordered := names && !util.Contains(stages, "teardown") && !util.Contains(stages, "release")
	if known || asked || ordered || !noted { // an order can be refused, and then leaves a mark at the archive
		r.State["workspace_kept"] = asked || noted
	}
	keep := asked || noted && !ordered
	tried := keep && r.Status("archive") != "" && !r.done("archive") && r.archived()["workspace"] == nil
	if tried { // refused or cut: nobody waits for it any more, so it is no failure
		delete(r.stages(), "archive")
	}
	if tried || asked && !noted && r.Status("prepare") != "" {
		_ = r.save() // perhaps no stage is left whose mark would do it; lastSave tries again
	}
	if asked || !keep {
		return keep
	}
	held := HeldNote(r.RunDir)
	if at := util.S(r.paths()["workspace"]); exists(at) && !TheirFolder(r.State) && (len(stages) == 0 || names) {
		way := fmt.Sprintf("To move it into the reports, without what git ignores and without .git, which are then deleted (what you change or add of them goes to %s): "+
			"`ajx run <trial> --runs %s --stages archive,render`", ChangedFolder(at), r.RunID)
		if len(stages) == 0 && !r.skip("prepare") {
			way = "The attempt is prepared again, in a new folder"
		} else if held != "" {
			way = "First do what " + held + " says"
		}
		r.keptNamed = true
		r.Log(fmt.Sprintf("[%s] %s stays as it is: %s. %s", r.RunID, at, why, way))
	}
	return true
}

func without(stages []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(stages), func(s string) bool { return s == name })
}

// handleInterrupt is Python's `except BaseException` branch of Run.go.
func (r *Run) handleInterrupt(stage string, keepWorkspace bool) error {
	ie := &interruptError{}
	r.stopped = true
	if h, ok := r.Runner.(interface{ Hurry() }); ok {
		h.Hurry() // someone waits for this run to end
	}
	if stage == "execute" {
		execution := util.Copy(r.execState())
		execution["stop_reason"] = "interrupted"
		execution["interrupted"] = true
		if !util.Truthy(execution["stopped_at"]) {
			execution["stopped_at"] = util.Now()
		}
		r.State["execute"] = execution
	}
	merr := r.mark(stage, "interrupted", M{"note": "execution interrupted; keeping captured evidence"})
	cerr := r.cleanupInterrupted(stage, keepWorkspace)
	r.logContainer()
	if merr != nil || cerr != nil {
		bad := merr
		if bad == nil {
			bad = cerr
		}
		ie.notes = append(ie.notes, "AJX interruption cleanup also failed: "+pyTypeName(bad))
	}
	return ie
}

// needRoom are the stages that do not start on a full disk: they would fail half
// way, a report call after it was paid. The others are owed and need little room.
var needRoom = []string{"prepare", "normalize", "narrate", "extract", "measure", "render"}

// begin marks a stage as running.
func (r *Run) begin(stage string) error {
	r.beganHere = r.beganHere || stage == "prepare" || stage == "execute"
	was := r.stages()[stage]
	begins := func() error { return r.mark(stage, "running", nil) }
	var err error
	if slices.Contains(commandStages, stage) {
		if err = r.projectOpens(begins); util.Interrupted(err) { // no command ran: as if the stage had never begun
			if delete(r.stages(), stage); was != nil {
				r.stages()[stage] = was
			}
			r.notBegun = true
			_ = r.save() // else lastSave does it
			r.Log(fmt.Sprintf("[%s] stopped while ajx kept a copy of your files, before any command of %s: the next `ajx run` begins it anew", r.RunID, stage))
		}
	} else {
		r.projectCloses()
		err = begins()
	}
	if err != nil {
		if stage == "teardown" {
			return r.teardownNotRun(err)
		}
		return err
	}
	if stage != "execute" {
		r.keepOutput(false)
	} else if r.dockerKnown == nil { // the ajx before this one prepared the attempt
		r.seeDocker()
	}
	if err := r.hasRoom(); err != nil && util.Contains(needRoom, stage) {
		return err
	}
	return nil
}

// hasRoom sets disk space aside for the records of the clean-up (util.KeepRoom).
func (r *Run) hasRoom() error {
	if err := r.roomIn(r.RunDir); err != nil {
		return err
	}
	r.hadRoom = true
	return nil
}

func (r *Run) roomIn(dir string) error {
	if util.KeepRoom(dir, r.hadRoom) != nil {
		return runtimeErr("not started: the disk that holds %s is full. Make room there, then run the same command again", dir)
	}
	return nil
}

// lastSave writes the state once more when an earlier write of it failed, and
// gives back the room that was kept for that.
func (r *Run) lastSave() error {
	defer util.DropRoom(r.RunDir)
	if r.unsaved == nil {
		return nil
	}
	err := r.save()
	if err != nil {
		r.Log(fmt.Sprintf("[%s] the end of this run is not on record: %v. Once it can be written again, run the same command", r.RunID, err))
	}
	return err
}

// filesLeft names the workspace that an archive did not get to.
func (r *Run) filesLeft() {
	if HeldNote(r.RunDir) != "" {
		return // that note names it, and comes first
	}
	if src := util.S(r.paths()["workspace"]); !r.done("archive") && r.Status("execute") != "" && src != "" && src != r.archived()["workspace"] && exists(src) && !TheirFolder(r.State) && !util.Truthy(r.State["files_gone"]) {
		r.Log(fmt.Sprintf("[%s] the worker's files are still in %s; run the same command again to move them into the run folder", r.RunID, src))
	}
}

// traceText stands in for Python's traceback.format_exc()[-3000:] (the Go
// CLI has no Python traceback; the last line has the same form).
func traceText(err error) string {
	return util.Tail("Traceback: not available in the Go CLI\n"+pyErrString(err)+"\n", 3000)
}

// safe runs one stage, recording a failure without raising (Python _safe).
func (r *Run) safe(stage string) error {
	if err := r.begin(stage); err != nil {
		return err
	}
	if err := r.callStage(stage); err != nil {
		if util.Interrupted(err) || r.interrupted() {
			return util.ErrInterrupted // Python's _safe catches Exception only
		}
		return r.mark(stage, "error", M{"error": pyMessage(err)})
	}
	return r.mark(stage, "done", nil)
}
