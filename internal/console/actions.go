package console

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/export"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// onLaunch receives a command the caller launched (the server reaps its children).
type onLaunch func(cmd *exec.Cmd, entry M)

func asConsoleError(err error) (*Error, bool) {
	var ce *Error
	ok := errors.As(err, &ce)
	return ce, ok
}

func ensureIdle(trial string, entries []M) (M, error) {
	sp, _ := load(trial)
	if entries == nil {
		entries, _ = readEntries(trial, 0)
	}
	if job := activeJob(trial, entries, outputDir(trial, sp)); job != nil {
		cmd := util.OrStr(pstr(job["command"]), "a command")
		return nil, Conflict("%s is still running (pid %s)%s", cmd, py(job["pid"]), util.S(job["ways"]))
	}
	return sp, nil
}

// planMismatch says whether the plan the caller named is not the current one.
// A caller that names no plan is refused like one that names a wrong plan:
// nothing is approved or started for a plan nobody named.
func planMismatch(plan *string, current string) (string, bool) {
	if plan == nil {
		return "nothing", true
	}
	given := strings.ToLower(strings.TrimSpace(*plan))
	if util.RuneLen(given) < 7 || !strings.HasPrefix(current, given) {
		shown := util.Clip(given, 12)
		if shown == "" {
			shown = "nothing"
		}
		return shown, true
	}
	return "", false
}

// PreflightStart runs the checks that need no waiting; the caller then checks
// readiness and launches. plan may be the full plan id or a prefix of at least
// 7 characters (as `since` prints it); an empty plan is refused as a mismatch.
func PreflightStart(trial, plan string) error {
	trial, err := TrialFile(trial)
	if err != nil {
		return err
	}
	_, _, err = preflightStart(trial, &plan)
	if _, ok := asConsoleError(err); ok { // the page shows it, as it shows a start refused later
		record(trial, "agent", "start_blocked", M{"reason": clip(err.Error(), 1000)})
	}
	return err
}

func preflightStart(trial string, plan *string) (M, string, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, "", err
	}
	sp, loadErr := load(trial)
	if loadErr != "" {
		return nil, "", Errorf("the trial file has an error: %s", loadErr)
	}
	info, err := PlanInfo(trial, sp)
	if err != nil {
		return nil, "", err
	}
	current := util.S(info["sha"])
	if shown, bad := planMismatch(plan, current); bad {
		return nil, "", Conflict("plan mismatch: you passed %s, the current plan is %s. "+
			"The trial file, task, starting files or plugins changed after review, or the id is mistyped. "+
			"`ajx console since` shows the current plan and what changed.", shown, util.Clip(current, 12))
	}
	if info["complete"] != true {
		return nil, "", Errorf("the starting files or the trial's plugins are too large to fingerprint for approval " +
			"(over 2000 files or 64 MB); start this trial with `ajx run` instead")
	}
	if _, err := ensureIdle(trial, nil); err != nil {
		return nil, "", err
	}
	if err := otherCheck(trial); err != nil {
		return nil, "", err
	}
	out := outputDir(trial, sp)
	if blocked := outputView(sp, out, runViews(sp, out, 0)); blocked["blocker"] != nil {
		return nil, "", Errorf("%s", py(blocked["blocker"]))
	}
	if err := runner.OutputError(sp); err != nil {
		return nil, "", Errorf("%s", err.Error())
	}
	return sp, current, nil
}

// Start checks readiness (when a check counts for this exact plan, only the
// part that can have changed since), records the approval and launches `ajx run
// --expect-plan <plan>`. The run itself refuses to start if the plan changes
// after approval. On a task that acts in an account, readiness warnings must be accepted explicitly. Returns the
// job_started journal entry.
func Start(trial string, o StartOpts) (M, error) {
	plan := o.Plan
	return start(trial, o, &plan, "", nil)
}

func start(trial string, o StartOpts, plan *string, again string, launched onLaunch) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	cmd, entry, err := startInner(trial, o, plan, again)
	if err != nil {
		if _, ok := asConsoleError(err); ok {
			record(trial, o.Actor, "start_blocked", M{"reason": clip(err.Error(), 1000)})
		}
		return nil, err
	}
	if launched != nil {
		launched(cmd, entry)
	}
	return entry, nil
}

func startInner(trial string, o StartOpts, plan *string, again string) (*exec.Cmd, M, error) {
	_, current, err := preflightStart(trial, plan)
	if err != nil {
		return nil, nil, err
	}
	ready := readiness(trial, current)
	known, kept := knownOwn(ready, o.seen), readMap(readinessPath(trial))
	if !(ready["current"] == true && ready["status"] == "ready" && ready["shell"] == shellID() && ready["asks"] != nil) { // an older ajx marked no line
		kept = nil
	}
	if ready, err = checkPlan(o.Ctx, trial, o.Actor, current, kept); err != nil {
		return nil, nil, err
	}
	if err := mayStart(ready, o.AcceptWarnings, known, o.Via); err != nil {
		return nil, nil, err
	}
	leave, err := o.gate.enter()
	if err != nil {
		return nil, nil, err
	}
	defer leave()
	sp, _ := load(trial)
	if planSha(trial, sp) != current {
		return nil, nil, Conflict("the plan changed during the readiness check; review it and start again")
	}
	if _, err := ensureIdle(trial, nil); err != nil {
		return nil, nil, err
	}
	return approveAndLaunch(trial, current, again, ready, o)
}

// knownOwn are the lines about the person's own things that a yes covers: those the page showed (seen), or else
// those of the last check of this plan.
func knownOwn(ready M, seen []string) []string {
	if seen != nil || ready["current"] != true {
		return seen
	}
	return ownLines(ready)
}

// mayStart refuses a start after a setup check that failed, or whose warnings nobody accepted. known: see
// knownOwn, before this check ran. A line that is new since then was not seen, so accept is no yes to it.
func mayStart(ready M, accept bool, known []string, via string) error {
	if ready["status"] != "ready" {
		return Errorf("not ready; the readiness check lists what to fix")
	}
	own := util.Strings(ready["own_things"])
	if accept {
		own = slices.DeleteFunc(own, func(w string) bool { return slices.Contains(known, w) })
	}
	how := ""
	if via == "chat" {
		how = ". To accept: show this to the user, and when they accept it in their own words, give the same command again with --accept-warnings"
	}
	warnings := util.List(ready["warnings"])
	if len(own) == 0 && (!util.Truthy(ready["needs_ack"]) || len(warnings) == 0 || accept) {
		return nil
	}
	var shown []string
	for _, w := range warnings {
		if len(shown) < 3 && !slices.Contains(own, util.S(w)) {
			shown = append(shown, clip(w, 200))
		}
	}
	if len(own) > 0 {
		if len(shown) > 0 { // the yes is for these too
			shown[0] = "The check also said: " + shown[0]
		}
		return Errorf("an attempt can change things of yours outside its workspace, and none starts before you accept that: %s%s", strings.Join(append(own, shown...), " | "), how)
	}
	if util.Truthy(ready["unchecked"]) {
		return Errorf("the readiness check could not check everything; what is open needs your acceptance before "+
			"this task starts: %s%s", strings.Join(shown, " | "), how)
	}
	return Errorf("the readiness check passed with warnings that need your acceptance before this task "+
		"acts in an account: %s%s", strings.Join(shown, " | "), how)
}

// approveAndLaunch records the approval of exactly this plan and launches it.
func approveAndLaunch(trial, current, again string, ready M, o StartOpts) (*exec.Cmd, M, error) {
	entries, _ := readEntries(trial, 0)
	accepted := util.List(ownLines(ready)) // accepted now, or before: the next start of this plan does not ask again
	if o.AcceptWarnings {
		accepted = util.List(ready["warnings"])
	}
	if approval(entries, current)["state"] != "valid" || o.AcceptWarnings && len(util.List(ready["own_things"])) > 0 {
		fields := M{"plan": current, "via": o.Via}
		if o.Quote != "" {
			fields["quote"] = clip(o.Quote, 500)
		}
		if again != "" {
			fields["again"] = again
		}
		if o.AcceptWarnings || len(accepted) > 0 {
			fields["accepted_warnings"] = accepted // in full: a line that differs later is a new one
		}
		record(trial, o.Actor, "approved", fields)
	}
	args := []string{"run", trial, "--expect-plan", current}
	if len(o.runs) > 0 {
		args = append(args, "--runs", strings.Join(o.runs, ","))
	}
	cmd, entry, err := launch(trial, "run", args, o.Actor,
		M{"plan": util.Clip(current, 12), "via": o.Via, "runs": namedOnly(o.runs)})
	if err != nil {
		return nil, nil, err
	}
	return cmd, entry, nil
}

// RunAgain starts a new attempt of the same task: "same-folder" adds one
// attempt for each worker to this output folder (the settings must be
// unchanged, so the attempts stay comparable) and starts only that; attempts
// that were left stay left. "fresh-folder" points output_dir at a new, empty
// folder. Finished and stopped attempts are kept, never run again. When the
// new attempt does not start, the trial file is not changed.
func RunAgain(trial string, o AgainOpts) (M, error) {
	plan := o.Plan
	return runAgain(trial, o, &plan, nil)
}

func runAgain(trial string, o AgainOpts, plan *string, launched onLaunch) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	cmd, entry, err := againInner(trial, o, plan)
	if err != nil {
		// A new attempt that was asked for and did not start leaves a line, as a refused Start does.
		if _, ok := asConsoleError(err); ok {
			record(trial, o.Actor, "start_blocked", M{"reason": clip(err.Error(), 1000)})
		}
		return nil, err
	}
	if launched != nil {
		launched(cmd, entry)
	}
	return entry, nil
}

// againPreflight is what run again can check without changing anything: the
// mode, the trial file, the plan the caller named, and a same-folder attempt's
// unchanged settings. Restart runs it before it stops the run.
func againPreflight(trial, mode string, plan *string) (current, fileSha, rest string, err error) {
	if !util.Contains(AgainModes, mode) {
		return "", "", "", Errorf("run again needs a mode: %s", strings.Join(AgainModes, " or "))
	}
	sp, loadErr := load(trial)
	if loadErr != "" {
		return "", "", "", Errorf("the trial file has an error: %s", loadErr)
	}
	info, fileSha, rest, err := planParts(trial, sp)
	if err != nil {
		return "", "", "", err
	}
	current = util.S(info["sha"])
	if shown, bad := planMismatch(plan, current); bad {
		return "", "", "", Conflict("plan mismatch: you passed %s, the current plan is %s; "+
			"`ajx console since` shows what changed", shown, util.Clip(current, 12))
	}
	if info["complete"] != true {
		return "", "", "", Errorf("the starting files or the trial's plugins are too large to fingerprint for approval " +
			"(over 2000 files or 64 MB); start this trial with `ajx run` instead")
	}
	if mode == "same-folder" {
		out := outputDir(trial, sp)
		view := outputView(sp, out, runViews(sp, out, 0))
		if view["blocker_kind"] == "changed" || view["blocker_kind"] == "question" {
			return "", "", "", Errorf("%s", py(view["blocker"]))
		}
		reps, _ := againRuns(sp, out, mode, nil)
		if reps > maxAttempts {
			return "", "", "", tooMany()
		}
		// A restart asks while the run still works. How that run ends its worker is seen afterwards, by the start.
		var worker *runner.ProcessRecoveryError
		if err := runner.OutputError(withReps(sp, reps)); err != nil && // with the attempt that is asked for
			!(errors.As(err, &worker) && runner.LockError(out) != nil) {
			return "", "", "", Errorf("%s", err.Error())
		}
	} else if inside := spec.RootInside(sp, util.Maps(sp["cells"])...); inside != "" { // before a restart stops the run
		return "", "", "", Errorf("%s", inside)
	} else {
		for _, cell := range util.Maps(sp["cells"]) {
			if missing := spec.MissingKeys(sp, cell, nil); len(missing) > 0 {
				return "", "", "", Errorf("cell %s: %s", util.Str(cell["id"]), strings.Join(missing, "; "))
			}
		}
	}
	return current, fileSha, rest, nil
}

// againInner checks the new attempt first, and edits the trial file only when it starts. That edit
// changes the plan id, so it proves the new id is the plan the caller named plus the edit and nothing
// else: the file it edits is the one whose id matched, the file on disk afterwards is the one it wrote,
// and everything else the id covers is unchanged.
func againInner(trial string, o AgainOpts, plan *string) (*exec.Cmd, M, error) {
	from, fileSha, rest, err := againPreflight(trial, o.Mode, plan)
	if err != nil {
		return nil, nil, err
	}
	sp, err := ensureIdle(trial, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := otherCheck(trial); err != nil {
		return nil, nil, err
	}
	before, err := os.ReadFile(trial)
	if err != nil {
		return nil, nil, err
	}
	entries, _ := readEntries(trial, 0)
	edit, err := buildAgain(trial, o.Mode, sp, string(before), entries)
	if err != nil {
		return nil, nil, err
	}
	out := outputDir(trial, sp)
	reps, runs := againRuns(sp, out, o.Mode, entries)
	named, only := runs, runs
	if o.Mode != "same-folder" {
		only = nil
	} else if o.left {
		named, only = append(util.Strings(outputView(sp, out, runViews(sp, out, 0))["to_start"]), runs...), nil
		// What can start only since the stop was not named to the person: it stays left. The others go on as they are.
		untold := func(id string) bool { return o.told != nil && !util.Contains(o.told, id) }
		later, owed := laterRuns(sp, out, reps) // planned from now on, and not asked for
		later = append(later, owed...)
		if len(later) > 0 || slices.ContainsFunc(named, untold) {
			left := named
			only = slices.DeleteFunc(plannedIDs(withReps(sp, reps)), func(id string) bool { return util.Contains(later, id) || util.Contains(left, id) && untold(id) })
			named = slices.DeleteFunc(slices.Clone(named), untold)
		}
	}
	record(trial, o.Actor, "run_again", M{"mode": o.Mode, "from_plan": util.Clip(from, 12), "runs": named, "pid": os.Getpid()})
	known := knownOwn(readiness(trial, from), o.seen)
	ready, err := checkAgain(o.Ctx, trial, o.Actor, from, edit)
	if err != nil {
		return nil, nil, err
	}
	if err := mayStart(ready, o.AcceptWarnings, known, o.Via); err != nil {
		return nil, nil, err
	}

	leave, err := o.gate.enter()
	if err != nil {
		return nil, nil, err
	}
	defer leave()
	changed := Conflict("the plan changed while the new attempt was being set up; nothing was started. " +
		"Look at the plan, then run again.")
	if _, err := ensureIdle(trial, nil); err != nil {
		return nil, nil, err
	}
	sp, _ = load(trial)
	if planSha(trial, sp) != from {
		return nil, nil, changed
	}
	saved, err := writeTrial(trial, edit.text, fileSha, o.Actor, edit.kind, edit.fields)
	if err != nil {
		return nil, nil, err
	}
	// The run did not start after all: the file goes back, unless somebody changed it in between.
	undo := func() {
		_, _ = writeTrial(trial, string(before), saved, o.Actor, "again_undone", nil)
	}
	sp, _ = load(trial)
	info, fileNow, restNow, err := planParts(trial, sp)
	if err != nil {
		undo()
		return nil, nil, err
	}
	if fileNow != saved || restNow != rest {
		undo()
		return nil, nil, changed
	}
	next := util.S(info["sha"])
	// shortcut: a kill between the edit above and this launch leaves the edit; it is a few milliseconds.
	cmd, entry, err := approveAndLaunch(trial, next, o.Mode, ready, StartOpts{Actor: o.Actor, Via: o.Via, Quote: o.Quote,
		AcceptWarnings: o.AcceptWarnings, runs: only})
	if err != nil {
		undo()
		return nil, nil, err
	}
	checked := readMap(readinessPath(trial)) // as it was written: ready says what was accepted too
	checked["plan"] = next
	_ = writePrivate(readinessPath(trial), checked)
	if edit.kind == "fresh_output" {
		releaseAbandoned(trial, out)
		tellOldLogs(trial, out)
	}
	return cmd, entry, nil
}

// Stop sends SIGINT to the running `ajx run`: AJX, woken when it is
// suspended (Ctrl-Z), stops the worker of every running attempt, runs task cleanup, releases the environment and archives the
// evidence; an attempt that waits its turn never starts. Returns M{pid}.
// When no ajx runs, it ends the workers that a killed one left.
func Stop(trial, actor string) (M, error) {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil, err
	}
	return stopRun(trial, actor, nil, nil)
}

// unplaced is what a person has to hear before a stop ends a run, or a left
// worker, whose records do not prove which folder it belongs to: an older ajx made
// them, and in a copy (`cp -r`) of its folder they are the same. They name the trial
// file by its path, which a renamed folder lost and a copy in its place has: it is
// told, and the person decides. run: what the answer is for.
func unplaced(out, run, what string) M {
	named := util.S(readMap(filepath.Join(out, "matrix-plan.json"))["trial_file"])
	if named != "" {
		named = "They name the trial file " + named + ". "
	}
	return M{"run": run, "text": "An older ajx started " + what + ", and its records do not prove which folder it belongs to. " + named +
		"If this folder is a copy of another one, made while the run went on, the run belongs to that folder, and a stop here can end it there. " +
		"If this folder is no copy, the run is its own."}
}

// askLeft is askUnplaced for the workers that a killed ajx left in these attempts.
func askLeft(out string, rids []string, sure any) error {
	var asked, workers []string
	for _, rid := range rids {
		state := readMap(runner.StateOf(out, rid))
		if state["place"] != "here" && util.S(util.Get(state, "place", "ino")) == "" {
			asked = append(asked, rid)
			workers = append(workers, rid+" "+util.S(util.Get(state, "execute", "started_at"))) // a later one has the same id
		}
	}
	if len(asked) == 0 {
		return nil
	}
	return askUnplaced(unplaced(out, strings.Join(workers, ", "), "the worker of "+strings.Join(asked, ", ")), sure)
}

// unplacedJob is unplaced for the job of activeJob; nil: its folder is known.
func unplacedJob(trial, out string, job M) M {
	if job["journal_ino"] != nil { // see ownJob
		return nil
	}
	pid, _ := intOf(job["pid"])
	lock := lockInfo(out, lockName(trial)) // not that of a copy; the second lock names its folder in output
	if holder, ok := intOf(lock["pid"]); ok && holder == pid && (util.Map(lock["place"]) != nil || util.S(lock["output"]) != "") {
		return nil
	}
	return unplaced(out, strconv.Itoa(pid), "this run (process "+strconv.Itoa(pid)+")")
}

// askUnplaced refuses a stop until the person was told: sure is the run they said yes to.
func askUnplaced(ask M, sure any) error {
	if ask == nil || util.S(sure) == ask["run"] {
		return nil
	}
	return &Error{Status: 409, Extra: M{"unplaced": ask}, Msg: "Nothing was stopped. " + util.S(ask["text"])}
}

// stopsSent holds, by pid, when each process began that this one asked to stop: the journal, which says it too, can go
// with the trial's folder, and a second signal would cut the cleanup short.
var stopsSent sync.Map

func stopAsked(trial, actor string, pid int, jobN any) {
	began, _ := util.ProcessStart(pid)
	stopsSent.Store(pid, began)
	record(trial, actor, "stop_requested", M{"pid": pid, "job_n": jobN})
}

func stopSent(pid int) bool {
	began, sent := stopsSent.Load(pid)
	now, _ := util.ProcessStart(pid)
	return sent && began == now
}

func stopRun(trial, actor string, launched onLaunch, sure any) (M, error) {
	sp, _ := load(trial)
	entries, _ := readEntries(trial, 0)
	out := outputDir(trial, sp)
	job := activeJob(trial, entries, out)
	if job == nil {
		return stopLeft(trial, actor, sp, entries, launched, sure)
	}
	if job["job"] != "run" && job["job"] != "stages" {
		return nil, Errorf("no run is in progress")
	}
	pid, _ := intOf(job["pid"])
	stopping := stopSent(pid)
	if l := last(entries, "stop_requested"); l != nil && !stopping {
		lp, _ := intOf(l["pid"])
		stopping = lp == pid && eq(l["job_n"], job["n"])
	}
	if stopping && !util.Suspended(pid) {
		return nil, Conflict("already stopping: AJX is stopping the worker and cleaning up, and a second signal could cut " +
			"that cleanup short")
	}
	if err := askUnplaced(unplacedJob(trial, out, job), sure); err != nil {
		return nil, err
	}
	if stopping { // Ctrl-Z again, in the middle of the cleanup: it only goes on
		_ = syscall.Kill(pid, syscall.SIGCONT)
		return M{"pid": pid}, nil
	}
	// SIGINT takes the runner's handled interruption: stop every running worker, tear down, release, archive.
	// A run suspended with Ctrl-Z is woken first, not after it: on macOS a Go program never sees a signal that
	// came while it was suspended, and a second one could cut the cleanup short.
	_ = syscall.Kill(pid, syscall.SIGCONT)
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil, Errorf("the run already ended")
		}
		return nil, err
	}
	stopAsked(trial, actor, pid, job["n"])
	return M{"pid": pid}, nil
}

// stopLeft ends the workers of attempts whose ajx is gone. The proof that a
// process is the worker's is the launch record's, as for every stop: nothing
// else is signalled. `ajx run` does it, for it also runs the cleanup. Of an
// attempt that the trial file cannot name any more, only the worker is ended.
func stopLeft(trial, actor string, sp M, entries []M, launched onLaunch, sure any) (M, error) {
	if ready := readiness(trial, ""); ready["status"] == "checking" || pendingStart(entries, ready) != nil {
		return nil, Conflict("a start is being checked; stop the run when it runs")
	}
	out := outputDir(trial, sp)
	var named, unnamed, failed, ids []string
	for _, rid := range runDirs(out, sp) {
		d := filepath.Join(out, "runs", rid)
		left := runner.AbandonedAttempt(d, readMap(runner.StateOf(out, rid)))
		if !left.MayRun() {
			continue
		}
		if left.Older != "" { // ajx has no proof of which process it is
			failed = append(failed, rid+": "+left.Older)
			continue
		}
		ids = append(ids, rid)
		if cellForRun(sp, rid) != nil {
			named = append(named, rid)
		} else {
			unnamed = append(unnamed, rid)
		}
	}
	if len(named)+len(unnamed)+len(failed) == 0 {
		return nil, Errorf("no run is in progress")
	}
	if err := askLeft(out, ids, sure); err != nil {
		return nil, err
	}
	answer := M{"stopped": util.List(unnamed)}
	var wg sync.WaitGroup
	problems := make([]error, len(unnamed))
	for i, rid := range unnamed {
		wg.Add(1)
		go func() {
			defer wg.Done()
			problems[i] = stopRecorded(filepath.Join(out, "runs", rid, "execute.process.json"))
		}()
	}
	wg.Wait()
	var ended []string
	for i, err := range problems {
		if err != nil {
			failed = append(failed, unnamed[i]+": "+err.Error())
		} else {
			ended = append(ended, unnamed[i])
		}
	}
	if len(ended) > 0 {
		record(trial, actor, "left_stopped", M{"run": strings.Join(ended, ", ")})
	}
	if len(named) > 0 {
		cmd, entry, err := launch(trial, "stages", []string{"run", trial, "--runs", strings.Join(named, ","), "--stages", stopStages}, actor,
			M{"run": strings.Join(named, ", "), "stages": stopStages})
		if err != nil {
			return nil, err
		}
		answer["pid"] = cmd.Process.Pid
		// It is the stop: another one must not cut its cleanup short.
		stopAsked(trial, actor, cmd.Process.Pid, entry["n"])
		if launched != nil {
			launched(cmd, entry)
		}
	}
	if len(failed) > 0 {
		return nil, Errorf("%s", strings.Join(failed, "; "))
	}
	return answer, nil
}

var runIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*-r[0-9]+$`)

func runStages(trial, actor string, runID, stageSet any, launched onLaunch, sure any) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	set, isStr := stageSet.(string)
	if _, ok := StageSets[set]; !ok || !isStr {
		return nil, Errorf("unsupported stage set %s", pyRepr(stageSet))
	}
	sp, err := ensureIdle(trial, nil)
	if err != nil {
		return nil, err
	}
	out := outputDir(trial, sp)
	rid := pstr(runID)
	if _, isS := runID.(string); !isS || !runIDRe.MatchString(rid) || !isFile(filepath.Join(out, "runs", rid, "state.json")) {
		return nil, Errorf("run %s not found", pyRepr(runID))
	}
	d := filepath.Join(out, "runs", rid)
	if left := runner.AbandonedAttempt(d, readMap(runner.StateOf(out, rid))); left.MayRun() && left.Older == "" { // it would end the worker
		if err := askLeft(out, []string{rid}, sure); err != nil {
			return nil, err
		}
	}
	// One attempt only: its siblings in the cell keep their files, and no model call or cleanup command is repeated for them.
	cmd, entry, err := launch(trial, "stages", []string{"run", trial, "--runs", rid, "--stages", set}, actor,
		M{"run": rid, "stages": set})
	if err != nil {
		return nil, err
	}
	if launched != nil {
		launched(cmd, entry)
	}
	return entry, nil
}

func rebuildReports(trial, actor string, launched onLaunch) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	if _, err := ensureIdle(trial, nil); err != nil {
		return nil, err
	}
	cmd, entry, err := launch(trial, "report", []string{"report", trial, "--no-synthesis"}, actor, nil)
	if err != nil {
		return nil, err
	}
	if launched != nil {
		launched(cmd, entry)
	}
	return entry, nil
}

// exportRun writes the shared copy of an attempt. A copy the person changed
// is replaced only when replace names it with the hash of what it holds: the
// page asks first, and what was asked about is what is replaced.
func exportRun(trial, actor string, runID any, replace M) (M, error) {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil, err
	}
	sp, _ := load(trial)
	out := outputDir(trial, sp)
	rid, isStr := runID.(string)
	if !isStr || !runIDRe.MatchString(rid) {
		return nil, Errorf("export needs a run id")
	}
	dest := filepath.Join(out, "share", rid)
	var changed []any
	var names []string
	asked := true
	for _, f := range export.Files {
		edited, data := util.EditedPage(filepath.Join(dest, f[1]))
		if sha := sha256Hex(data); edited {
			asked = asked && util.S(replace[f[1]]) == sha
			changed = append(changed, M{"name": f[1], "sha256": sha})
			names = append(names, f[1])
		}
	}
	if !asked {
		return nil, &Error{Status: 409, Extra: M{"changed": changed}, Msg: "not exported: " + joinAnd(names) +
			" in the shared folder may hold changes of yours, and an export would replace them"}
	}
	res := runCLI(context.Background(), []string{"export", out, "--run", rid, "--force"}, 120*time.Second, filepath.Dir(trial), nil)
	if c, ok := intOf(res["exit_code"]); res["exit_code"] == nil || !ok || c != 0 {
		return nil, Errorf("%s", util.OrStr(strings.TrimSpace(util.S(res["output"])), "export failed"))
	}
	record(trial, actor, "exported", M{"run": rid})
	files := []any{}
	for _, n := range []string{"report.html", "journey.html", "asks.md"} {
		if isFile(filepath.Join(dest, n)) {
			files = append(files, "share/"+rid+"/"+n)
		}
	}
	return M{"output": res["output"], "dest": Short(dest), "files": files}, nil
}

func joinAnd(words []string) string {
	if n := len(words) - 1; n > 0 {
		return strings.Join(words[:n], ", ") + " and " + words[n]
	}
	return strings.Join(words, "")
}

func message(trial string, text, about any) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	t := strings.TrimSpace(pstr(text))
	if !util.Truthy(text) {
		t = ""
	}
	if t == "" {
		return nil, Errorf("write a message first")
	}
	fields := M{"text": clip(t, maxText)}
	if util.Truthy(about) {
		fields["about"] = clip(about, 120)
	}
	return record(trial, "user", "message", fields), nil
}

func pyRepr(v any) string { return runner.PyRepr(v) }
