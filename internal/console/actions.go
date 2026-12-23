package console

import (
	"errors"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/export"
	"github.com/royosherove/ajx/internal/runner"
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
		return nil, Conflict("%s is still running (pid %s)", cmd, py(job["pid"]))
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
	out := outputDir(trial, sp)
	if blocked := outputView(sp, out, runViews(sp, out, 0)); blocked["blocker"] != nil {
		return nil, "", Errorf("%s", py(blocked["blocker"]))
	}
	if err := runner.OutputError(sp); err != nil {
		return nil, "", Errorf("%s", err.Error())
	}
	return sp, current, nil
}

// Start checks readiness when it is missing for this exact plan, records the
// approval and launches `ajx run --expect-plan <plan>`. The run itself refuses
// to start if the plan changes after approval. On a task that acts in an
// account, readiness warnings must be accepted explicitly. Returns the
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
	if !(ready["current"] == true && ready["status"] == "ready") {
		if ready, err = check(trial, o.Actor); err != nil {
			return nil, nil, err
		}
	}
	if ready["status"] != "ready" {
		return nil, nil, Errorf("not ready; the readiness check lists what to fix")
	}
	warnings := util.List(ready["warnings"])
	if util.Truthy(ready["needs_ack"]) && len(warnings) > 0 && !o.AcceptWarnings {
		var shown []string
		for i, w := range warnings {
			if i >= 3 {
				break
			}
			shown = append(shown, clip(w, 200))
		}
		if util.Truthy(ready["unchecked"]) {
			return nil, nil, Errorf("the readiness check could not check everything; what is open needs your acceptance before "+
				"this task starts: %s", strings.Join(shown, " | "))
		}
		return nil, nil, Errorf("the readiness check passed with warnings that need your acceptance before this task "+
			"acts in an account: %s", strings.Join(shown, " | "))
	}
	sp, _ := load(trial)
	if planSha(trial, sp) != current {
		return nil, nil, Conflict("the plan changed during the readiness check; review it and start again")
	}
	entries, _ := readEntries(trial, 0)
	if approval(entries, current)["state"] != "valid" {
		fields := M{"plan": current, "via": o.Via}
		if o.Quote != "" {
			fields["quote"] = clip(o.Quote, 500)
		}
		if again != "" {
			fields["again"] = again
		}
		if o.AcceptWarnings {
			accepted := []any{}
			for _, w := range warnings {
				accepted = append(accepted, clip(w, 300))
			}
			fields["accepted_warnings"] = accepted
		}
		record(trial, o.Actor, "approved", fields)
	}
	cmd, entry, err := launch(trial, "run", []string{"run", trial, "--expect-plan", current}, o.Actor,
		M{"plan": util.Clip(current, 12), "via": o.Via})
	if err != nil {
		return nil, nil, err
	}
	return cmd, entry, nil
}

// RunAgain starts a new attempt of the same task: "same-folder" adds one
// attempt to this output folder (the settings must be unchanged, so the
// attempts stay comparable); "fresh-folder" points output_dir at a new, empty
// folder. Finished and stopped attempts are kept, never run again.
func RunAgain(trial string, o AgainOpts) (M, error) {
	plan := o.Plan
	return runAgain(trial, o, &plan, nil)
}

func runAgain(trial string, o AgainOpts, plan *string, launched onLaunch) (M, error) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, err
	}
	next, err := prepareAgain(trial, o, plan)
	if err != nil {
		// A new attempt that was asked for and did not start leaves a line, as a refused Start does.
		if _, ok := asConsoleError(err); ok {
			record(trial, o.Actor, "start_blocked", M{"reason": clip(err.Error(), 1000)})
		}
		return nil, err
	}
	return start(trial, StartOpts{Actor: o.Actor, Via: o.Via, Quote: o.Quote, AcceptWarnings: o.AcceptWarnings},
		&next, o.Mode, launched)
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
		if view["blocker_kind"] == "changed" {
			return "", "", "", Errorf("%s", py(view["blocker"]))
		}
		next, trialTable := maps.Clone(sp), maps.Clone(util.Map(sp["trial"]))
		trialTable["repetitions"] = util.Int(trialTable["repetitions"], 1) + 1 // the attempt that is asked for
		next["trial"] = trialTable
		if err := runner.OutputError(next); err != nil {
			return "", "", "", Errorf("%s", err.Error())
		}
	}
	return current, fileSha, rest, nil
}

// prepareAgain points the trial at the new attempt and returns the plan id to
// start. Its own edit of the trial file changes the plan id, so it proves the
// new id is the plan the caller named plus that edit and nothing else: the
// file it edited is the one whose id matched, the file on disk afterwards is
// the one it wrote, and everything else the id covers is unchanged.
func prepareAgain(trial string, o AgainOpts, plan *string) (string, error) {
	from, fileSha, rest, err := againPreflight(trial, o.Mode, plan)
	if err != nil {
		return "", err
	}
	if _, err := ensureIdle(trial, nil); err != nil {
		return "", err
	}
	var saved M
	if o.Mode == "same-folder" {
		saved, err = addAttempt(trial, fileSha, o.Actor)
	} else {
		saved, err = freshOutput(trial, fileSha, o.Actor)
	}
	if err != nil {
		return "", err
	}
	sp, loadErr := load(trial)
	if loadErr != "" {
		return "", Errorf("the trial file has an error: %s", loadErr)
	}
	info, fileNow, restNow, err := planParts(trial, sp)
	if err != nil {
		return "", err
	}
	if fileNow != util.S(saved["sha256"]) || restNow != rest {
		return "", Conflict("the plan changed while the new attempt was being set up; nothing was started. " +
			"Look at the plan, then run again.")
	}
	record(trial, o.Actor, "run_again", M{"mode": o.Mode, "from_plan": util.Clip(from, 12)})
	return util.S(info["sha"]), nil
}

// Stop sends SIGINT to the running `ajx run`: AJX stops the worker of every
// running attempt, runs task cleanup, releases the environment and archives the
// evidence; an attempt that waits its turn never starts. Returns M{pid}.
// When no ajx runs, it ends the workers that a killed one left.
func Stop(trial, actor string) (M, error) { return stopRun(trial, actor, nil) }

func stopRun(trial, actor string, launched onLaunch) (M, error) {
	trial, err := watchedTrial(trial)
	if err != nil {
		return nil, err
	}
	sp, _ := load(trial)
	entries, _ := readEntries(trial, 0)
	job := activeJob(trial, entries, outputDir(trial, sp))
	if job == nil {
		return stopLeft(trial, actor, sp, entries, launched)
	}
	if job["job"] != "run" && job["job"] != "stages" {
		return nil, Errorf("no run is in progress")
	}
	pid, _ := intOf(job["pid"])
	if l := last(entries, "stop_requested"); l != nil {
		if lp, _ := intOf(l["pid"]); lp == pid && eq(l["job_n"], job["n"]) {
			return nil, Conflict("already stopping: AJX is stopping the worker and cleaning up, and a second signal could cut " +
				"that cleanup short")
		}
	}
	// SIGINT takes the runner's handled interruption: stop every running worker, tear down, release, archive.
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil, Errorf("the run already ended")
		}
		return nil, err
	}
	record(trial, actor, "stop_requested", M{"pid": pid, "job_n": job["n"]})
	return M{"pid": pid}, nil
}

// stopLeft ends the workers of attempts whose ajx is gone. The proof that a
// process is the worker's is the launch record's, as for every stop: nothing
// else is signalled. `ajx run` does it, for it also runs the cleanup. Of an
// attempt that the trial file cannot name any more, only the worker is ended.
func stopLeft(trial, actor string, sp M, entries []M, launched onLaunch) (M, error) {
	if ready := readiness(trial, ""); ready["status"] == "checking" || pendingStart(entries, ready) != nil {
		return nil, Conflict("a start is being checked; stop the run when it runs")
	}
	out := outputDir(trial, sp)
	var named, unnamed []string
	for _, rid := range runDirs(out) {
		d := filepath.Join(out, "runs", rid)
		if !runner.AbandonedAttempt(d, readMap(filepath.Join(d, "state.json"))).MayRun() {
			continue
		}
		if cellForRun(sp, rid) != nil {
			named = append(named, rid)
		} else {
			unnamed = append(unnamed, rid)
		}
	}
	if len(named)+len(unnamed) == 0 {
		return nil, Errorf("no run is in progress")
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
	var ended, failed []string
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
		record(trial, actor, "stop_requested", M{"pid": cmd.Process.Pid, "job_n": entry["n"]})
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

func runStages(trial, actor string, runID, stageSet any, launched onLaunch) (M, error) {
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
	res := runCLI([]string{"export", out, "--run", rid, "--force"}, 120*time.Second, filepath.Dir(trial))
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
