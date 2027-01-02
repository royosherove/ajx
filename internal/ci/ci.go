// Package ci is `ajx ci`: a headless evaluation for pipelines. It validates
// the trial, checks readiness (doctor), runs the planned matrix in a fresh
// output folder, and decides passed, failed or inconclusive from the
// recorded evidence (verify.json, state.json, cleanup records), writing
// ci-result.json and junit.xml. It never waits for input.
//
// The decision uses the deterministic task checks only: an empty asks list
// or a zero worker exit code is never treated as success.
package ci

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// SchemaVersion of ci-result.json.
const SchemaVersion = 1

// Decisions.
const (
	Passed       = "passed"
	Failed       = "failed"
	Inconclusive = "inconclusive"
)

// Exit codes.
const (
	ExitPassed       = 0
	ExitFailed       = 1
	ExitInvalid      = 2
	ExitLocked       = 3
	ExitInconclusive = 4
	ExitInterrupted  = 130
)

// Reason severities: a failure fails the decision, an inconclusive reason
// makes it inconclusive unless something already failed, a warning is
// recorded only.
const (
	SevFailure      = "failure"
	SevInconclusive = "inconclusive"
	SevWarning      = "warning"
)

// Options configure one evaluation.
type Options struct {
	Trial          string
	Output         string // overrides trial.output_dir
	JUnit          string // default <output>/junit.xml
	Result         string // default <output>/ci-result.json
	Policy         string
	MinSuccessRate *float64
	RequireCleanup bool
	AllowReuse     bool
	Cells          []string
	NoSynthesis    bool
	SkipDoctor     bool
	Log            func(string) // run progress; nil = discard
	Say            func(string) // ci summary lines; nil = discard
}

// Hooks are the CLI commands the evaluation reuses (so `ajx ci` checks
// exactly what `ajx validate` and `ajx doctor` check).
type Hooks struct {
	Validate func(trial string, cells []string) (lines []string, doc util.M, err error)
	Doctor   func(trial string) (code int, lines []string, err error)
	Run      func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error)
}

// Session is one `ajx ci` evaluation.
type Session struct {
	o              Options
	h              Hooks
	mu             sync.Mutex
	result         util.M
	paths          struct{ result, junit, out string }
	written        struct{ result, junit, summary string }
	summary        string // the Markdown last published
	pages          util.M // digests of the text files that ajx ci wrote last
	lock           *runner.MatrixLock
	suppressWrites bool
	others         bool // the output folder holds the results of another trial
	sp             util.M
	policy         Policy
	plan           []spec.PlanItem
	done, aborted  bool
}

// New creates a session.
func New(o Options, h Hooks) *Session {
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.Say == nil {
		o.Say = func(string) {}
	}
	s := &Session{o: o, h: h, suppressWrites: true}
	s.result = util.M{
		"schema_version": SchemaVersion,
		"tool":           util.M{"name": "ajx", "implementation": "go", "version": ajx.Version},
		"started_at":     util.Now(),
		"decision":       Inconclusive,
		"reasons":        []any{},
		"runs":           []any{},
		"cells":          []any{},
		"exit_code":      ExitInconclusive,
		"artifacts":      util.M{},
	}
	return s
}

func reason(code, sev, msg string, extra util.M) util.M {
	r := util.M{"code": code, "severity": sev, "message": msg}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

// Run performs the evaluation and returns the exit code.
func (s *Session) Run(ctx context.Context) int {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.done = true
		if err := s.lock.Close(); err != nil {
			s.o.Say("ci: cannot release output lock: " + err.Error())
		}
		s.lock = nil
	}()
	return s.run(ctx)
}

func (s *Session) finish(decision string, code int, reasons ...util.M) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return util.Int(s.result["exit_code"], code)
	}
	s.result["decision"] = decision
	s.result["exit_code"] = code
	list := util.List(s.result["reasons"])
	for _, r := range reasons {
		list = append(list, r)
	}
	s.result["reasons"] = list
	s.result["finished_at"] = util.Now()
	// Early invalid input may only have an explicit standalone result path.
	// Exclusive publication in writeLocked preserves any prior file there.
	if s.paths.out == "" && s.lock == nil {
		s.suppressWrites = false
	}
	s.writeLocked(ExitInconclusive)
	s.done = true
	return util.Int(s.result["exit_code"], code)
}

// Abort records an interruption that outlived the grace period and writes
// the result now; safe to call from a signal goroutine. Then it waits for
// settle, which ends what still runs and gives what may run on and what became
// of each cleanup, and writes that down too. rerun is the command that goes on.
func (s *Session) Abort(graceSeconds int, rerun string, settle func(out string) (running, cleanup []string)) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return util.Int(s.result["exit_code"], ExitInterrupted)
	}
	s.done = true
	s.result["decision"] = Inconclusive
	s.aborted = true
	s.result["exit_code"] = ExitInterrupted
	before := util.List(s.result["reasons"])
	write := func(running, cleanup []string) {
		list := append([]any{}, before...)
		list = append(list, reason("interrupted", SevInconclusive, fmt.Sprintf("cancelled; ajx ci had not finished %ds after the signal, so it ended what still ran and did not wait for more. "+
			"To go on with this evaluation: `%s`", graceSeconds, rerun), nil))
		for _, text := range running {
			list = append(list, reason("still_running", SevInconclusive, text, nil))
		}
		for _, text := range cleanup {
			list = append(list, reason("cleanup_not_confirmed", SevInconclusive, text, nil))
		}
		s.result["reasons"] = list
		s.result["finished_at"] = util.Now()
		s.writeLocked(ExitInterrupted)
	}
	write(nil, []string{"cleanup was still running when ajx ci stopped waiting"}) // first of all: a hard kill can come while we wait
	running, cleanup := settle(s.paths.out)
	for i := range cleanup {
		cleanup[i] = s.command(cleanup[i])
	}
	write(running, cleanup)
	return ExitInterrupted
}

// command completes the `ajx run <trial>` commands in a text with this trial and folder.
func (s *Session) command(text string) string {
	return strings.ReplaceAll(spec.NameOutput(s.sp, text), "ajx run <trial>", "ajx run "+util.ShellQuote(s.o.Trial))
}

// StatusCommand shows the attempts of this evaluation.
func (s *Session) StatusCommand() string {
	if s.o.Output != "" {
		return "ajx status " + util.ShellQuote(s.o.Output)
	}
	return "ajx status " + util.ShellQuote(s.o.Trial)
}

// Aborted reports that Abort wrote the result: its caller ends the process.
func (s *Session) Aborted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborted
}

func abs(p string) string {
	if p == "" {
		return ""
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// Result returns a copy of the current result document.
func (s *Session) Result() util.M {
	s.mu.Lock()
	defer s.mu.Unlock()
	return util.DeepCopy(s.result).(util.M)
}

// Claimed is the output folder and the result and JUnit paths this invocation
// asked for, written or not: files a refused invocation must still not touch.
func (s *Session) Claimed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []string{s.paths.out, s.paths.result, s.paths.junit}
}

// Paths returns where the result and JUnit files are written ("" = not written).
func (s *Session) Paths() (result, junit string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written.result, s.written.junit
}

func (s *Session) set(key string, v any) {
	s.mu.Lock()
	if !s.done {
		s.result[key] = v
	}
	s.mu.Unlock()
}

func (s *Session) run(ctx context.Context) int {
	o := s.o
	output := "" // its links are followed once: one that is changed later must not lead the run elsewhere
	if o.Output != "" {
		output = spec.Resolve(o.Output)
	}
	// Where the result goes is known before anything can fail.
	s.mu.Lock()
	s.paths.result, s.paths.junit = abs(o.Result), abs(o.JUnit)
	if o.Output != "" {
		if s.paths.result == "" {
			s.paths.result = filepath.Join(output, "ci-result.json")
		}
		if s.paths.junit == "" {
			s.paths.junit = filepath.Join(output, "junit.xml")
		}
	}
	s.mu.Unlock()
	if code, ok := s.refuseInputAsArtifact(); !ok {
		return code
	}
	if o.Output != "" {
		// Before the folder is claimed: a refusal for any reason must not put
		// its result files among the trial's own.
		if problem := spec.OutputDirProblem(o.Trial, "", output); problem != "" {
			s.mu.Lock()
			s.paths.out = output // a refused output folder gets no result file
			s.mu.Unlock()
			return s.refuseOutput(spec.Errorf("--output %s", problem))
		}
		if err := s.claimOutput(output); err != nil {
			return s.refuse(err)
		}
	}
	pol, err := LoadPolicy(o.Policy)
	if err != nil {
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, "acceptance policy: "+err.Error(), nil))
	}
	if o.MinSuccessRate != nil {
		if !validRate(*o.MinSuccessRate) {
			return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, "--min-success-rate must be a finite number between 0 and 1", nil))
		}
		pol.MinSuccessRate = *o.MinSuccessRate
	}
	if o.RequireCleanup {
		pol.RequireCleanup = true
	}
	s.policy = pol
	s.set("policy", pol.Doc())

	lines, vdoc, err := s.h.Validate(o.Trial, o.Cells)
	if err != nil {
		var se *spec.Error
		msg := err.Error()
		if !errors.As(err, &se) {
			msg = "validate: " + msg
		}
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, msg, nil))
	}
	sp, err := spec.Load(o.Trial, spec.LoadOpts{})
	if err != nil {
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, err.Error(), nil))
	}
	s.sp = sp
	out := output
	if out == "" {
		out = util.S(util.Get(sp, "trial", "output_dir"))
	}
	util.MapOr(sp["trial"])["output_dir"] = out
	spec.NoteTrial(sp)
	if o.Output != "" {
		if problem := spec.OutputDirProblem(util.S(sp["path"]), util.S(util.Get(sp, "task", "prompt_path")), out); problem != "" {
			return s.refuseOutput(spec.Errorf("--output %s", problem))
		}
	}
	s.mu.Lock()
	s.paths.out = out
	if s.paths.result == "" {
		s.paths.result = filepath.Join(out, "ci-result.json")
	}
	if s.paths.junit == "" {
		s.paths.junit = filepath.Join(out, "junit.xml")
	}
	s.mu.Unlock()
	if code, ok := s.refuseInputAsArtifact(); !ok {
		return code
	}
	// --output may name the fixture itself; refuse before the folder is claimed.
	if err := runner.CheckFixture(sp, runner.MatrixOpts{}); err != nil {
		return s.refuseOutput(err)
	}
	if err := runner.CheckStart(sp, runner.MatrixOpts{OnlyCells: o.Cells, DryRun: true}); err != nil {
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, err.Error(), nil))
	}
	if s.lock == nil {
		if err := s.claimOutput(out); err != nil {
			return s.refuse(err)
		}
	}
	plan, err := spec.RunPlan(sp, o.Cells)
	if err != nil {
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, err.Error(), nil))
	}
	s.plan = plan
	planSha, noID := console.PlanSha(util.S(sp["path"]), sp)
	t := util.MapOr(sp["trial"])
	task := util.MapOr(sp["task"])
	var planned []any
	cellsInPlan := map[string]bool{}
	for _, it := range plan {
		cellsInPlan[util.Str(it.Cell["id"])] = true
		planned = append(planned, fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep))
	}
	s.set("trial", util.M{"path": sp["path"], "id": t["id"], "product": t["product"], "sha256": sp["sha256"],
		"prompt_sha256": task["prompt_sha256"]})
	s.set("plan", util.M{"sha256": nilIfEmpty(planSha), "runs": planned, "cells": cellsInOrder(plan),
		"verify_checks": len(util.List(sp["verify"])), "only_cells": strs(o.Cells)})
	s.set("output_dir", out)
	s.set("validate", util.M{"ok": true, "warnings": util.Or(vdoc["warnings"], []any{}), "lines": strs(lines)})
	for _, c := range pol.RequiredCells {
		if !cellsInPlan[c] {
			return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive,
				fmt.Sprintf("the policy requires cell %s, which this plan does not run", c), util.M{"cell": c}))
		}
	}
	if err := s.checkArtifactPaths(); err != nil {
		s.mu.Lock()
		s.suppressWrites = true
		s.mu.Unlock()
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, err.Error(), nil))
	}
	// Result files a person keeps beside the trial are ajx's own, not inputs of a check.
	sp["_ajx_files"] = []any{s.paths.result, s.paths.junit}
	matrixOpts := runner.MatrixOpts{Anew: !o.AllowReuse, OnlyCells: o.Cells, Synthesize: !o.NoSynthesis, Log: o.Log}
	unfinished := func() (code int, ended bool) {
		s.mu.Lock()
		if s.done {
			code := util.Int(s.result["exit_code"], ExitInterrupted)
			s.mu.Unlock()
			return code, true
		}
		// The files of the last call can say "passed", and asking for the versions takes time: a kill in it must not leave them.
		s.suppressWrites = false
		s.result["reasons"] = []any{reason("incomplete", SevInconclusive,
			"the evaluation has not finished; this file is replaced when it does", nil)}
		doctorKey := s.pageKey(DoctorFile)
		doctorSums := s.pagesLocked()[doctorKey]
		delete(s.pages, doctorKey) // it is written before the next result: a kill in between must not make it a changed one
		if err := s.writeLocked(ExitInvalid); err != nil {
			s.done = true
			code := util.Int(s.result["exit_code"], ExitInvalid)
			s.mu.Unlock()
			return code, true
		}
		s.result["reasons"] = []any{}
		if doctorSums != nil {
			s.pages[doctorKey] = doctorSums
		}
		s.mu.Unlock()
		return 0, false
	}
	if code, ended := unfinished(); ended {
		return code
	}
	// Refuse incompatible or damaged saved attempts before anything starts.
	// The same held lock covers this read-only check, execution and final writes.
	// A worker that may still run is no fault of the settings: the run below says it, and the result names it.
	var worker *runner.ProcessRecoveryError
	if err := runner.ValidateMatrixLocked(sp, matrixOpts, s.lock); err != nil && !errors.As(err, &worker) {
		return s.refuse(err)
	}
	unsure := []any{} // the result files are read without the log
	if err := runner.RefuseUnsure(ctx, sp, util.Strings(planned), func(line string) {
		s.o.Say("ci: " + line)
		unsure = append(unsure, reason("inputs_unsure", SevWarning, line, nil))
	}); err != nil && !util.Interrupted(err) {
		text := s.command(err.Error())
		if worker != nil {
			text += ". " + worker.Error()
		}
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, text, nil))
	}
	sp["_version_asked"] = true                        // the run does not ask again
	for _, line := range spec.TextWarnings(sp, plan) { // before doctor: a preflight that needs the value stops there. The caller says it beside the decision
		unsure = append(unsure, reason("env_taken_as_text", SevWarning, line, nil))
	}
	if s.others { // no refusal comes any more: from here on the files are this trial's
		s.mu.Lock()
		s.others = false
		s.mu.Unlock()
		if code, ended := unfinished(); ended {
			return code
		}
	}
	s.set("reasons", unsure)
	id := "plan " + util.Clip(planSha, 12)
	if noID != nil {
		id = "no plan id: " + noID.Error()
	}
	s.o.Say(fmt.Sprintf("ci: validate ok (%d run(s) planned, %s)", len(plan), id))

	if ctx.Err() != nil {
		return s.finish(Inconclusive, ExitInterrupted, reason("interrupted", SevInconclusive, "cancelled before the run started", nil))
	}
	// With no success check no attempt can show the task was done, whatever
	// the worker does: end here, before doctor's commands and the paid run.
	if len(util.List(sp["verify"])) == 0 {
		s.o.Say("ci: the trial has no [[verify]] checks; nothing was run")
		return s.finish(Inconclusive, ExitInconclusive, reason("no_checks", SevInconclusive,
			"the trial has no [[verify]] checks, so no attempt can show the task was done; nothing was run: "+
				"add a [[verify]] check of the requested outcome to the trial file", nil))
	}
	doctorFrom := util.Now()
	code, dlines, err := s.h.Doctor(o.Trial)
	spec.NotePreflights(sp, doctorFrom, util.Now())
	if ctx.Err() != nil {
		return s.finish(Inconclusive, ExitInterrupted, reason("interrupted", SevInconclusive, "cancelled before the run started", nil))
	}
	unchecked := err == nil && code == ExitInconclusive // doctor found nothing that must stop the run, and could not settle every check; a sign-in that was asked and failed is not among them, unless a step of the trial says that it makes that one
	doctorFile, doctorText := filepath.Join(out, DoctorFile), strings.Join(dlines, "\n")+"\n"
	s.mu.Lock()
	doctorErr := s.keepLocked(DoctorFile, doctorText, ownDoctor)
	s.mu.Unlock()
	if doctorErr == nil {
		doctorErr = writeArtifact(doctorFile, []byte(doctorText), ownDoctor)
	}
	if err := doctorErr; err != nil {
		return s.finish(Inconclusive, ExitInconclusive, reason("artifact_write_error", SevInconclusive, err.Error(), nil))
	}
	var ready any = err == nil && code == 0
	if unchecked {
		ready = nil
	}
	s.set("doctor", util.M{"ready": ready, "exit_code": code, "lines": strs(dlines), "file": doctorFile})
	if err != nil {
		return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, "doctor: "+err.Error(), nil))
	}
	if unchecked {
		s.o.Say("ci: doctor could not check everything (NOT CHECKED in " + doctorFile + "); the run goes on")
	} else if code != 0 {
		if !o.SkipDoctor {
			s.o.Say("ci: doctor reported problems; see " + doctorFile)
			message := "ajx doctor reported problems (harness, credentials, identity or preflight); nothing was run"
			for _, line := range dlines {
				if strings.Contains(line, "`signs_in = ") {
					message += ". " + line
				}
			}
			return s.finish(Inconclusive, ExitInconclusive, reason("not_ready", SevInconclusive, message, util.M{"file": doctorFile}))
		}
		s.o.Say("ci: doctor reported problems (--skip-doctor: running anyway)")
	} else {
		s.o.Say("ci: doctor ready")
	}

	said := s.notSaidByRun(sp, plan, slices.Concat(lines, dlines))
	for _, line := range spec.CellWarnings(sp, plan) { // doctor does not know --output
		if strings.HasPrefix(line, builtin.PayerChanges) {
			s.o.Say("ci: WARNING " + line)
		}
	}
	had := runner.InputsSince(sp)
	before := had.Refused()
	_, runErr := s.h.Run(ctx, sp, matrixOpts, s.lock)
	var extra []util.M
	exitOverride := -1
	if runErr != nil {
		var le *runner.LockedError
		var se *spec.Error
		switch {
		case errors.As(runErr, &le):
			return s.finish(Inconclusive, ExitLocked, reason("locked", SevInconclusive, runErr.Error(), nil))
		case errors.As(runErr, &se):
			return s.finish(Inconclusive, ExitInvalid, reason("invalid_config", SevInconclusive, runErr.Error(), nil))
		case util.Interrupted(runErr):
			extra = append(extra, reason("interrupted", SevInconclusive, "the run was cancelled; cleanup was attempted before ajx ci exited", nil))
			exitOverride = ExitInterrupted
		default:
			extra = append(extra, reason("run_error", SevInconclusive, runErr.Error(), nil))
		}
	}
	if len(before) > 0 { // finished, but the gate asks about today's files
		extra = append(extra, reason("inputs_changed", SevInconclusive, "the attempts were finished with the starting files that they began with, and these changed since: "+
			spec.InputList(before)+". Their verdict is not about today's files; use a new output directory", nil))
	}
	since := runner.InputsSince(sp)
	if !had.Started { // each verdict is of today
		since.Outside = nil
	}
	if len(since.Changed) > 0 {
		s.o.Say("ci: changed since these runs were made: " + spec.InputList(since.Changed))
	}
	for _, line := range since.UnsureLines() {
		s.o.Say("ci: " + line)
	}
	for _, line := range said {
		s.o.Say("ci: WARNING " + line)
	}
	hidden := spec.HiddenErrorChecks(sp)
	for _, line := range hidden {
		s.o.Say("ci: WARNING " + line)
	}
	passedOver := spec.LostFailureWarnings(sp, true, "verify")
	for _, line := range passedOver {
		s.o.Say("ci: WARNING " + line)
	}
	decision, code, reasons := s.evaluate()
	if exitOverride == ExitInterrupted && slices.ContainsFunc(reasons, func(r util.M) bool { return r["code"] == "cleanup_not_confirmed" }) {
		extra[0]["message"] = "the run was cancelled, and its cleanup is NOT confirmed: `" + s.StatusCommand() + "` says what may be left"
	}
	for _, line := range passedOver {
		reasons = append(reasons, reason("check_failure_passed_over", SevWarning, line, nil))
	}
	for _, line := range hidden {
		reasons = append(reasons, reason("check_errors_hidden", SevWarning, line, nil))
	}
	if len(since.Changed) > 0 && len(before) == 0 {
		reasons = append(reasons, reason("inputs_changed", SevWarning,
			"files or settings changed while the attempts were made: "+spec.InputList(since.Changed), nil))
	}
	for _, line := range since.UnsureLines() { // the result files are read without the log
		reasons = append(reasons, reason("inputs_unsure", SevWarning, line, nil))
	}
	for _, r := range reasons { // else only the result files have it
		if r["code"] == "project_folder_changed" || r["code"] == "earlier_attempt" || r["code"] == "taken_out_is_back" {
			s.o.Say("ci: " + util.S(r["message"]))
		}
	}
	for _, note := range util.RenewalNotes() {
		reasons = append(reasons, reason("sign_in_renewed", SevWarning, note, nil))
	}
	reasons = append(extra, reasons...)
	if unchecked {
		reasons = append(reasons, reason("doctor_unchecked", SevWarning,
			"ajx doctor could not make every check (sign-in, task identity or preflight of a cell); its file names each one", util.M{"file": doctorFile}))
	}
	if exitOverride >= 0 {
		decision, code = Inconclusive, exitOverride
	} else if len(extra) > 0 && decision == Passed {
		decision, code = Inconclusive, ExitInconclusive
	}
	return s.finish(decision, code, reasons...)
}

// kinds: how a warning is known, and the sentence for it in ci's log.
var kinds = [][2]string{
	{"task prompt still holds the placeholder", "the task prompt still holds the placeholder text from ajx init"},
	{"is not a cell key that ajx knows", "a cell has a key that ajx does not know, so it has no effect"},
	{"has no effect in ", "a cell has a setting that its agent does not take"},
	{"start the same command", "cells start the same command, so a difference between their results is chance"},
	{"give it the text another way", "an agent can read the task text as an option"},
	{builtin.LoginAlone, "the trial names the login that an agent saved, so a key in the shell is not used"},
	{"args go to the worker only", "args of a cell do not reach the call in which the agent tells how the work went: another model or account can answer that one"},
	{"max_budget_usd", "max_budget_usd may not hold for an agent, so its spend may have no cap"},
	{"(lifetime_seconds)", "a container can end before its attempt does"},
	{"a server inside it is never reached", "an http check asks this machine, but the worker is in a container: right work can count as wrong"},
	{"the same address in every attempt", "attempts run in parallel, and the server of another attempt can answer a check"},
	{"which /bin/sh may not support", "a command of the trial uses syntax that /bin/sh may not know"},
	{" always passes", "a check always passes, so it says nothing about the work"},
	{" counts as done when ", "a setup, preflight or teardown counts as done though a part of it failed"},
	{builtin.TokenFirst, "a token in the shell can pay before the key that the trial names"},
	{"", "a setting of the trial can make the verdict wrong or move the bill"},
}

// notSaidByRun are the warnings of validate and doctor that can make the verdict
// wrong or the run dangerous and that the run's own log does not hold. That log
// has what the matrix says before the first worker (runner.RunMatrixLocked) and
// what each attempt finds. A program that a check did not find is told by the
// attempt. printed is what validate and doctor wrote. Others read this log, and
// any text of a trial can hold a secret: only the kind of each stands in it.
func (s *Session) notSaidByRun(sp util.M, plan []spec.PlanItem, printed []string) (out []string) {
	found := slices.Concat(spec.CellWarnings(sp, plan), spec.AccountWarnings(sp, plan), spec.BudgetWarnings(sp, plan), spec.LifetimeWarnings(sp, plan),
		spec.HTTPCheckWarnings(sp, plan), spec.PortWarnings(sp, plan), envcheck.ShellSyntaxWarnings(sp), spec.CheckWarnings(sp),
		spec.LostFailureWarnings(sp, true, "setup", "preflight", "teardown"))
	for _, line := range printed { // only the commands themselves can tell these
		text, _ := strings.CutPrefix(strings.TrimSpace(line), "WARNING ")
		if strings.HasPrefix(text, kinds[0][0]) {
			found = append(found, text)
		} else if strings.HasPrefix(text, "this differs from the worker's tool shell identity") {
			out = append(out, "the checks and the cleanup act as another identity than the agent: see ci-doctor.txt")
		}
	}
	said := slices.Concat(spec.TextWarnings(sp, plan), spec.HiddenErrorChecks(sp)) // they have lines of their own
	for _, line := range found {
		if strings.HasPrefix(line, builtin.PayerChanges) || util.Contains(said, line) {
			continue
		}
		at := slices.IndexFunc(kinds, func(kind [2]string) bool { return strings.Contains(line, kind[0]) })
		out = append(out, kinds[at][1]+". Run `ajx validate` here to see it")
	}
	return uniq(out)
}

func cellsInOrder(plan []spec.PlanItem) []any {
	seen := map[string]bool{}
	var out []string
	for _, it := range plan {
		id := util.Str(it.Cell["id"])
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return strs(out)
}

func strs(items []string) []any {
	out := make([]any, 0, len(items))
	for _, s := range items {
		out = append(out, s)
	}
	return out
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---------------------------------------------------------------- evaluation

// RunRecord is one planned attempt as recorded on disk.
type RunRecord struct {
	ID, Cell       string
	Rep            int
	Dir            string
	Outcome        string // passed | failed | error | missing | interrupted | untrusted | not_run | worker_failed | check_cut
	Project        any    // what changed in the project's folder meanwhile (runner.ProjectLines)
	OutputLost     string // the recording of the worker's output has a hole ("" = it is whole)
	WorkerProblem  string // why the worker did not end well ("" = it did)
	Verify         util.M
	Notes          []string // what makes a check's answer doubtful (envcheck.CheckNotes); the verdict stands
	StageErrors    []util.M
	Stages         util.M
	Cleanup        string
	CleanupAgain   string // the way on for a cleanup which did not end well
	CleanupOK      bool
	CleanupNote    string // what a cleanup confirmed by hand did not run
	ReportDone     bool
	ReportProblems []string
	Seconds        any
	Harness        any
	Model          any
	VerifyReason   string
}

func readRecord(sp util.M, out string, it spec.PlanItem) RunRecord {
	id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
	dir := filepath.Join(out, "runs", id)
	r := RunRecord{ID: id, Cell: util.Str(it.Cell["id"]), Rep: it.Rep, Dir: dir, Stages: util.M{},
		Harness: it.Cell["harness"], Model: it.Cell["model"]}
	stPath := filepath.Join(dir, "state.json")
	if _, err := os.Stat(stPath); err != nil {
		r.Outcome = "missing"
		r.Cleanup = "not run"
		_, dirErr := os.Stat(dir)
		r.CleanupOK = os.IsNotExist(dirErr)
		return r
	}
	st := util.ReadMap(stPath)
	util.NoteOlderWorker(st, dir, false)
	stages := util.MapOr(st["stages"])
	interrupted := false
	for _, name := range runner.Stages {
		rec := util.MapOr(stages[name])
		status := util.S(rec["status"])
		r.Stages[name] = nilIfEmpty(status)
		switch status {
		case "error":
			r.StageErrors = append(r.StageErrors, util.M{"stage": name, "error": rec["error"]})
		case "interrupted":
			interrupted = true
		}
	}
	if d := util.SecondsBetween(util.S(util.Get(st, "execute", "started_at")), util.S(util.Get(st, "execute", "stopped_at"))); d != nil {
		r.Seconds = *d
	}
	// cleanup
	switch {
	case render.TeardownRecord(st, sp)["status"] == "none defined":
		r.Cleanup = "none defined"
	case util.Truthy(st["teardown"]):
		r.Cleanup = util.S(util.Get(st, "teardown", "status"))
	case util.S(util.Get(stages, "teardown", "status")) == "done":
		r.Cleanup = "unchecked"
	default:
		r.Cleanup = "not run"
	}
	// Preparation can create resources before the worker starts. A missing
	// teardown is only harmless when no preparation or execution was attempted.
	attemptStarted := util.Truthy(stages["prepare"]) || util.Truthy(stages["execute"]) ||
		util.Truthy(st["paths"]) || util.Truthy(st["setup_started"]) || fileExists(filepath.Join(dir, "setup.json"))
	r.CleanupAgain, r.CleanupNote = runner.CleanupAgain(st, dir), envcheck.NotRun(render.TeardownRecord(st, sp))
	r.CleanupOK = r.Cleanup == "ok" || r.Cleanup == "none defined" || (r.Cleanup == "not run" && !attemptStarted)
	if _, present := st["worker_cleanup"]; present && !util.WorkerSettled(st) {
		r.CleanupOK = false
		r.Cleanup += "; worker termination not confirmed"
	}
	if left := util.Maps(st["still_running"]); len(left) > 0 { // also when no teardown ran, after a preflight say
		r.CleanupOK = false
		r.Cleanup += "; a stopped command may still run: " + util.S(left[0]["name"])
	}
	if left := util.S(util.Get(st, "teardown", "left_behind")); left != "" {
		r.Cleanup += "; " + left
	}
	if util.Truthy(st["environment"]) && !util.Truthy(util.Get(st, "environment_cleanup", "confirmed")) {
		r.CleanupOK = false
		r.Cleanup += "; environment release not confirmed"
	}
	if left := runner.AbandonedAttempt(dir, st); left.MayRun() {
		r.CleanupOK = false
		r.Cleanup += "; the ajx that ran it is gone and " + left.Short()
	}
	r.ReportProblems = reportProblems(dir, st)
	r.ReportDone = len(r.ReportProblems) == 0
	verify := util.ReadMap(filepath.Join(dir, "verify.json"))
	if len(verify) > 0 {
		verify["outcome"] = envcheck.TaskOutcome(verify["outcome"], st)
		if verify["outcome"] == "check_cut" { // nor does what the earlier checks met count
			verify["checks_with_auth_errors"], verify["checks_without_program"], verify["checks"] = []any{}, []any{}, []any{}
		}
	}
	r.Notes = envcheck.CheckNotes(verify, st)
	r.Verify, r.WorkerProblem, r.OutputLost = verify, envcheck.WorkerProblem(st), envcheck.OutputLost(st)
	r.Project = st["project_folder"]
	outcome := util.S(verify["outcome"])
	switch {
	case verificationHasAuthErrors(verify):
		r.Outcome = "untrusted"
	case util.S(util.Get(stages, "execute", "status")) == "interrupted" ||
		util.Truthy(util.Get(st, "execute", "interrupted")) || util.S(util.Get(st, "execute", "stop_reason")) == "interrupted":
		r.Outcome = "interrupted"
	case util.S(util.Get(stages, "prepare", "status")) == "error" || util.S(util.Get(stages, "execute", "status")) == "error":
		r.Outcome = "error"
	case util.S(util.Get(stages, "verify", "status")) == "error": // verify.json, if any, is an earlier one
		r.Outcome = "error"
	case outcome == "worker_failed":
		r.Outcome = "worker_failed"
	case outcome == "succeeded":
		r.Outcome = "passed"
	case outcome == "failed" || outcome == "partial":
		r.Outcome = "failed"
	case outcome == "not_run", outcome == "check_cut":
		r.Outcome = outcome
	case interrupted:
		r.Outcome = "interrupted"
	default:
		r.Outcome = "error"
	}
	return r
}

func verificationHasAuthErrors(verify util.M) bool {
	if len(util.List(verify["checks_with_auth_errors"])) > 0 {
		return true
	}
	for _, check := range util.Maps(verify["checks"]) {
		if len(util.List(check["auth_errors"])) > 0 {
			return true
		}
	}
	return false
}

func reportProblems(dir string, state util.M) []string {
	var problems []string
	for _, stage := range []string{"extract", "render"} {
		if util.S(util.Get(state, "stages", stage, "status")) != "done" {
			problems = append(problems, stage+" did not finish")
		}
	}
	for _, name := range []string{"report.html", "pretty-journey.html", "journey.md", "asks.md"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			problems = append(problems, name+" is missing, empty or unreadable")
		}
	}
	run, err := util.ReadMapStrict(filepath.Join(dir, "run.json"))
	if err != nil || run["review_status"] != "ready" {
		problems = append(problems, "run.json does not record a ready review")
	}
	if render.ReviewStatus(dir, state) != "ready" {
		problems = append(problems, "journey or extraction is incomplete")
	}
	return problems
}

func (r RunRecord) doc() util.M {
	checks := []any{}
	for _, c := range util.Maps(r.Verify["checks"]) {
		checks = append(checks, util.M{"name": c["name"], "type": c["type"], "passed": util.Truthy(c["passed"]), "note": c["note"],
			"not_made": util.Truthy(c["not_made"]), "no_program": util.Truthy(c["no_program"]), "detail": c["detail"]})
	}
	errs := []any{}
	for _, e := range r.StageErrors {
		errs = append(errs, e)
	}
	art := util.M{}
	for key, name := range map[string]string{"report": "report.html", "journey": "pretty-journey.html", "asks": "asks.md",
		"run_json": "run.json", "verify_json": "verify.json", "state_json": "state.json", "measurements": "measurements.json"} {
		if p := filepath.Join(r.Dir, name); fileExists(p) {
			art[key] = p
		}
	}
	return util.M{"run_id": r.ID, "cell": r.Cell, "repetition": r.Rep, "harness": r.Harness, "model": r.Model,
		"outcome": r.Outcome, "stages": r.Stages, "stage_errors": errs, "execute_seconds": r.Seconds,
		"verification": util.M{"outcome": nilIfEmpty(util.S(r.Verify["outcome"])), "passed": r.Verify["passed"],
			"total": r.Verify["total"], "checks": checks,
			"checks_with_auth_errors": util.Or(r.Verify["checks_with_auth_errors"], []any{}),
			"checks_without_program":  util.Or(r.Verify["checks_without_program"], []any{}),
			"check_notes":             strs(r.Notes)},
		"worker_problem": nilIfEmpty(r.WorkerProblem),
		"cleanup":        util.M{"status": r.Cleanup, "confirmed": r.CleanupOK}, "report_complete": r.ReportDone,
		"report_problems": strs(r.ReportProblems),
		"artifacts":       art}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

var unknownReason = map[string][2]string{
	"missing":     {"run_missing", "no attempt was recorded for this planned run"},
	"error":       {"stage_error", "the attempt stopped with a stage error before verification produced an outcome"},
	"interrupted": {"interrupted", "the attempt was interrupted before verification produced an outcome"},
	"untrusted": {"verification_untrusted", "the checks printed credential or permission errors; their outcome is not trustworthy " +
		"(a check that prints such words on purpose: set allow_auth_errors = true on it)"},
	"not_run":       {"verification_missing", "no verification checks ran for this attempt"},
	"worker_failed": {"worker_failed", envcheck.ChecksProveNothing},
	"check_cut":     {"verification_cut", envcheck.CheckCut},
}

// notMade names the checks that could not be made, and why the first was not; "" when all were.
func notMade(checks any) string {
	var names []string
	why := ""
	for _, c := range util.Maps(checks) {
		if util.Truthy(c["not_made"]) {
			names = append(names, util.Str(c["name"]))
			why = util.OrStr(why, util.Str(c["detail"]))
		}
	}
	if names == nil {
		return ""
	}
	return fmt.Sprintf("%d check(s) could not be made, so this attempt has no verdict (%s): %s", len(names),
		util.OneLine(strings.Join(names, "; "), 200), util.OneLine(why, 300))
}

func (s *Session) again(r RunRecord) string {
	if r.CleanupAgain == "" {
		return ""
	}
	return s.command(". `ajx ci` does not repeat it" + render.Follows(": ", r.CleanupAgain))
}

// withoutProgram is what the first check that did not find a program saw.
func withoutProgram(checks any) string {
	for _, c := range util.Maps(checks) {
		if util.Truthy(c["no_program"]) {
			return util.S(c["no_program"])
		}
	}
	return ""
}

func (s *Session) evaluate() (string, int, []util.M) {
	pol := s.policy
	var reasons []util.M
	byCell := map[string][]RunRecord{}
	var cellOrder, ids []string
	var looks []util.M
	var runs []any
	cov := util.M{"planned": len(s.plan), "recorded": 0, "verified": 0, "passed": 0, "failed": 0, "unknown": 0,
		"cleanup_confirmed": 0, "reports_complete": 0}
	inc := func(k string) { cov[k] = util.Int(cov[k], 0) + 1 }
	for _, it := range s.plan {
		r := readRecord(s.sp, s.paths.out, it)
		if _, seen := byCell[r.Cell]; !seen {
			cellOrder = append(cellOrder, r.Cell)
		}
		byCell[r.Cell] = append(byCell[r.Cell], r)
		ids, looks = append(ids, r.ID), append(looks, util.M{"project_folder": r.Project})
		runs = append(runs, r.doc())
		if r.Outcome != "missing" {
			inc("recorded")
		}
		switch r.Outcome {
		case "passed":
			inc("verified")
			inc("passed")
		case "failed":
			inc("verified")
			inc("failed")
			reasons = append(reasons, reason("verification_failed", SevWarning,
				fmt.Sprintf("%s: %s of %s check(s) passed%s", r.ID, util.Str(r.Verify["passed"]), util.Str(r.Verify["total"]), left(r.WorkerProblem)),
				util.M{"run_id": r.ID, "cell": r.Cell}))
		default:
			inc("unknown")
			why := unknownReason[r.Outcome]
			msg := s.command(why[1])
			if r.Outcome == "worker_failed" {
				msg = r.WorkerProblem + "; " + msg
			}
			if cut := notMade(r.Verify["checks"]); r.Outcome == "not_run" && cut != "" {
				msg = cut
			}
			if len(r.StageErrors) > 0 {
				first := r.StageErrors[0]
				msg += fmt.Sprintf(" (%s: %s)", util.Str(first["stage"]), util.OneLine(util.Str(first["error"]), 300))
			}
			reasons = append(reasons, reason(why[0], SevInconclusive, r.ID+": "+msg, util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		if names := util.Strings(r.Verify["checks_without_program"]); len(names) > 0 {
			reasons = append(reasons, reason("check_program_missing", SevWarning, fmt.Sprintf("%s: %d check(s) did not find a program they need, so the "+
				"verdict may say nothing about the work (%s): %s", r.ID, len(names), util.OneLine(strings.Join(names, "; "), 200), util.OneLine(withoutProgram(r.Verify["checks"]), 300)),
				util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		for _, note := range r.Notes {
			reasons = append(reasons, reason("check_note", SevWarning, r.ID+": in doubt: check "+util.OneLine(note, 600), util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		if r.OutputLost != "" {
			reasons = append(reasons, reason("transcript_incomplete", SevWarning, r.ID+": "+r.OutputLost, util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		if r.CleanupNote != "" {
			reasons = append(reasons, reason("cleanup_by_hand", SevWarning, r.ID+": "+r.CleanupNote, util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		if r.CleanupOK {
			inc("cleanup_confirmed")
		} else {
			sev := SevWarning
			if pol.RequireCleanup {
				sev = SevFailure
			}
			reasons = append(reasons, reason("cleanup_not_confirmed", sev,
				fmt.Sprintf("%s: cleanup is %s; resources the task created may still exist%s", r.ID, r.Cleanup, s.again(r)),
				util.M{"run_id": r.ID, "cell": r.Cell}))
		}
		if r.ReportDone {
			inc("reports_complete")
		} else if r.Outcome != "missing" {
			sev := SevWarning
			if pol.RequireReports {
				sev = SevInconclusive
			}
			reasons = append(reasons, reason("reporting_incomplete", sev,
				r.ID+": the report was not completed ("+strings.Join(r.ReportProblems, "; ")+")", util.M{"run_id": r.ID, "cell": r.Cell}))
		}
	}
	for _, part := range runner.GoneReports(s.paths.out) {
		reasons = append(reasons, reason("reports_gone", SevInconclusive, runner.ProjectLine(part), nil))
	}
	for _, part := range runner.ApartParts(s.paths.out) {
		reasons = append(reasons, reason("earlier_attempt", SevWarning, runner.ProjectLine(part), nil))
	}
	for _, part := range runner.UndoneParts(s.paths.out, false) {
		reasons = append(reasons, reason("taken_out_is_back", SevWarning, runner.ProjectLine(part), nil))
	}
	for _, line := range runner.ProjectLines(nil, ids, looks, false) {
		reasons = append(reasons, reason("project_folder_changed", SevWarning, line, nil))
	}
	// An attempt that the trial no longer plans has no verdict here, but it can still owe its cleanup.
	// Nor has one outside --cells: that one counts when its worker may still run.
	others, unplanned := runner.Unplanned(s.sp, s.paths.out), map[string]bool{}
	for _, it := range others {
		unplanned[fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)] = true
	}
	if full, err := spec.RunPlan(s.sp, nil); err == nil && len(s.o.Cells) > 0 {
		others = append(others, full...)
	}
	for _, it := range others {
		r := readRecord(s.sp, s.paths.out, it)
		why := "is no longer in the plan"
		if !unplanned[r.ID] {
			if byCell[r.Cell] != nil || !runner.AbandonedAttempt(r.Dir, util.ReadMap(filepath.Join(r.Dir, "state.json"))).MayRun() {
				continue
			}
			why = "is not in this evaluation"
		}
		if !r.CleanupOK {
			sev := SevWarning
			if pol.RequireCleanup {
				sev = SevFailure
			}
			reasons = append(reasons, reason("cleanup_not_confirmed", sev,
				fmt.Sprintf("%s %s, and its cleanup is %s; its worker and resources the task created may still exist: `%s` shows it", r.ID, why, r.Cleanup, s.StatusCommand()),
				util.M{"run_id": r.ID, "cell": r.Cell}))
		}
	}
	var cells []any
	for _, cell := range cellOrder {
		rs := byCell[cell]
		n := len(rs)
		passed, failed, unknown := 0, 0, 0
		for _, r := range rs {
			switch r.Outcome {
			case "passed":
				passed++
			case "failed":
				failed++
			default:
				unknown++
			}
		}
		rate := float64(passed) / float64(n)
		best := float64(passed+unknown) / float64(n)
		status := Passed
		switch {
		case best+1e-9 < pol.MinSuccessRate:
			status = Failed
			reasons = append(reasons, reason("success_rate_below_target", SevFailure,
				fmt.Sprintf("cell %s: %d of %d attempt(s) verified succeeded; the target is %s", cell, passed, n, rateText(pol.MinSuccessRate)),
				util.M{"cell": cell}))
		case rate+1e-9 < pol.MinSuccessRate:
			status = Inconclusive
			reasons = append(reasons, reason("insufficient_evidence", SevInconclusive,
				fmt.Sprintf("cell %s: %d of %d attempt(s) verified succeeded and %d have no trustworthy outcome; the target %s cannot be decided",
					cell, passed, n, unknown, rateText(pol.MinSuccessRate)), util.M{"cell": cell}))
		}
		if pol.MinRepetitions > 0 && passed+failed < pol.MinRepetitions {
			if status == Passed {
				status = Inconclusive
			}
			reasons = append(reasons, reason("insufficient_repetitions", SevInconclusive,
				fmt.Sprintf("cell %s: %d verified attempt(s); the policy needs %d", cell, passed+failed, pol.MinRepetitions),
				util.M{"cell": cell}))
		}
		cells = append(cells, util.M{"cell": cell, "planned": n, "passed": passed, "failed": failed, "unknown": unknown,
			"success_rate": util.Round(rate, 4), "target": pol.MinSuccessRate, "status": status})
	}
	if cells == nil {
		cells = []any{}
	}
	if runs == nil {
		runs = []any{}
	}
	s.set("runs", runs)
	s.set("cells", cells)
	s.set("coverage", cov)
	s.set("artifacts", util.M{"output_dir": s.paths.out, "matrix_report": existing(filepath.Join(s.paths.out, "index.html")),
		"matrix_json":     existing(filepath.Join(s.paths.out, "matrix.json")),
		"matrix_markdown": existing(filepath.Join(s.paths.out, "matrix.md")),
		"result":          s.paths.result, "junit": s.paths.junit, "doctor": existing(filepath.Join(s.paths.out, DoctorFile))})
	decision, code := Passed, ExitPassed
	for _, r := range reasons {
		switch util.S(r["severity"]) {
		case SevFailure:
			decision, code = Failed, ExitFailed
		case SevInconclusive:
			if decision != Failed {
				decision, code = Inconclusive, ExitInconclusive
			}
		}
	}
	return decision, code, reasons
}

func left(problem string) string {
	if problem == "" {
		return ""
	}
	return after(problem + "; " + envcheck.ChecksJudgeWhatIsLeft)
}

// after adds a worker's problem to a sentence about its checks.
func after(problem string) string {
	if problem == "" {
		return ""
	}
	return "; " + problem
}

func existing(p string) any {
	if fileExists(p) {
		return p
	}
	return nil
}

func rateText(r float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", r), "0"), ".")
}

// Summary is the one-line decision for logs.
func Summary(result util.M) string {
	var parts []string
	for _, r := range util.Maps(result["reasons"]) {
		if util.S(r["severity"]) != SevWarning {
			parts = append(parts, util.S(r["code"]))
		}
	}
	line := "ci: decision " + util.Str(result["decision"])
	if len(parts) > 0 {
		line += " (" + strings.Join(uniq(parts), ", ") + ")"
	}
	return line
}

func uniq(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
