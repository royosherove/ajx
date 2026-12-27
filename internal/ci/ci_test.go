package ci

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"

	_ "github.com/royosherove/ajx/internal/builtin"
)

const trialBody = `[trial]
id = "t"
product = "p"
workspace_root = "%s"
repetitions = %d
[task]
prompt_file = "task-prompt.md"
[adapters.fake]
execute = ["/bin/sh", "-c", "true"]
%s
[reporter]
harness = "claude-code"
[[cells]]
id = "a"
harness = "fake"
[[cells]]
id = "b"
harness = "fake"
`

const oneCheck = "[[verify]]\nname = \"ok\"\nrun = \"true\"\n[[teardown]]\nrun = \"true\"\n"

func writeTrial(t *testing.T, reps int, extra string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	path := filepath.Join(dir, "trial.toml")
	os.WriteFile(path, []byte(fmt.Sprintf(trialBody, filepath.Join(dir, "ws"), reps, extra)), 0o644)
	return path
}

// fakeRun records attempts as a real run would: state.json, verify.json.
type attempt struct {
	outcome  string // succeeded | failed | "" (no verify.json)
	teardown string // ok | auth_errors | ""
	errStage string
	authErrs bool
	exitCode int // of the worker
}

func fakeRun(attempts map[string]attempt, err error) func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
	return func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
		out := util.S(util.Get(sp, "trial", "output_dir"))
		if len(attempts) > 0 {
			// The real read-only preflight needs the contract for later reuse.
			if e := util.WriteJSON(filepath.Join(out, "matrix-plan.json"), util.M{"task_inputs": runner.TaskInputs(sp),
				"trial_file": sp["path"], "trial_sha256": sp["sha256"], "task_prompt_sha256": util.Get(sp, "task", "prompt_sha256")}); e != nil {
				return nil, e
			}
		}
		for id, a := range attempts {
			dir := filepath.Join(out, "runs", id)
			stages := util.M{}
			for _, s := range runner.Stages {
				stages[s] = util.M{"status": "done"}
			}
			if a.errStage != "" {
				stages[a.errStage] = util.M{"status": "error", "error": "RuntimeError: boom"}
			}
			st := util.M{"stages": stages, "journey_provenance": "reconstructed", "execute": util.M{"started_at": "2026-01-01T00:00:00Z", "stopped_at": "2026-01-01T00:00:05Z", "exit_code": a.exitCode}}
			if a.teardown != "" {
				st["teardown"] = util.M{"status": a.teardown}
			}
			util.WriteJSON(filepath.Join(dir, "state.json"), st)
			util.WriteJSON(filepath.Join(dir, "run.json"), util.M{"review_status": "ready"})
			util.WriteJSON(filepath.Join(dir, "asks.json"), util.M{"extraction_status": "ok"})
			for _, name := range []string{"report.html", "pretty-journey.html", "journey.md", "asks.md"} {
				os.WriteFile(filepath.Join(dir, name), []byte("synthetic report\n"), 0o644)
			}
			if a.outcome != "" {
				v := util.M{"outcome": a.outcome, "passed": 1, "total": 1, "checks": []any{util.M{"name": "ok", "passed": a.outcome == "succeeded"}},
					"checks_with_auth_errors": []any{}}
				if a.authErrs {
					v["checks_with_auth_errors"] = []any{"ok"}
				}
				util.WriteJSON(filepath.Join(dir, "verify.json"), v)
			}
		}
		return util.M{}, err
	}
}

func hooks(doctorCode int, run func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error)) Hooks {
	return Hooks{
		Validate: func(trial string, cells []string) ([]string, util.M, error) { return []string{"ok"}, util.M{}, nil },
		Doctor: func(trial string) (int, []string, error) {
			return doctorCode, []string{"go 1.0 (ajx 0.0.0)", "doctor"}, nil
		},
		Run: run,
	}
}

func evaluate(t *testing.T, o Options, h Hooks) (int, util.M, string) {
	t.Helper()
	if o.Output == "" {
		o.Output = filepath.Join(t.TempDir(), "out")
	}
	s := New(o, h)
	code := s.Run(context.Background())
	result := s.Result()
	if resultPath, _ := s.Paths(); resultPath != "" {
		result = util.ReadMap(resultPath)
	}
	junit, _ := os.ReadFile(filepath.Join(o.Output, "junit.xml"))
	if len(junit) > 0 {
		var v any
		if err := xml.Unmarshal(junit, &v); err != nil {
			t.Fatalf("junit.xml is not XML: %v\n%s", err, junit)
		}
	}
	if util.Int(result["exit_code"], -1) != code {
		t.Fatalf("result exit_code %v != %d", result["exit_code"], code)
	}
	return code, result, string(junit)
}

func codes(result util.M) string {
	var out []string
	for _, r := range util.Maps(result["reasons"]) {
		out = append(out, util.S(r["code"])+"/"+util.S(r["severity"]))
	}
	return strings.Join(out, ",")
}

func TestPassedOnlyWhenEveryPlannedRunVerified(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	code, res, junit := evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"},
		"b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
	if code != ExitPassed || res["decision"] != Passed {
		t.Fatalf("%d %v %s", code, res["decision"], codes(res))
	}
	if util.Int(util.Get(res, "coverage", "passed"), 0) != 2 || !strings.Contains(junit, `name="a-r1"`) {
		t.Fatalf("coverage/junit: %v\n%s", res["coverage"], junit)
	}
	if util.Get(res, "plan", "sha256") == nil || util.Get(res, "trial", "sha256") == nil {
		t.Fatalf("hashes missing: %v %v", res["plan"], res["trial"])
	}
}

// The result names no plan id for a plan too large to fingerprint: the same id would stand for changed files.
func TestAPlanTooLargeToFingerprintHasNoID(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	dir := filepath.Dir(trial)
	data, _ := os.ReadFile(trial)
	os.WriteFile(trial, []byte(strings.Replace(string(data), "[task]\n", "[task]\nfixture_dir = \"fixture\"\n", 1)), 0o644)
	os.Mkdir(filepath.Join(dir, "fixture"), 0o755)
	for i := 0; i < 2001; i++ {
		os.WriteFile(filepath.Join(dir, "fixture", fmt.Sprint(i)), nil, 0o644)
	}
	var said []string
	code, res, _ := evaluate(t, Options{Trial: trial, Say: func(line string) { said = append(said, line) }}, hooks(0, fakeRun(map[string]attempt{
		"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
	if sha, given := util.Map(res["plan"])["sha256"]; code != ExitPassed || !given || sha != nil {
		t.Fatalf("exit %d, plan %v, %s", code, res["plan"], codes(res))
	}
	if text := strings.Join(said, "\n"); !strings.Contains(text, "ci: validate ok (2 run(s) planned, no plan id: ") {
		t.Fatalf("said %s", text)
	}
}

func TestFailedVerificationFailsTheCell(t *testing.T) {
	trial := writeTrial(t, 2, oneCheck)
	runs := map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "a-r2": {outcome: "failed", teardown: "ok"},
		"b-r1": {outcome: "succeeded", teardown: "ok"}, "b-r2": {outcome: "succeeded", teardown: "ok"}}
	code, res, junit := evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(runs, nil)))
	if code != ExitFailed || !strings.Contains(codes(res), "success_rate_below_target/failure") {
		t.Fatalf("%d %s", code, codes(res))
	}
	if !strings.Contains(junit, `<failure type="verification_failed"`) {
		t.Fatalf("junit:\n%s", junit)
	}
	half := 0.5
	code, res, _ = evaluate(t, Options{Trial: trial, MinSuccessRate: &half}, hooks(0, fakeRun(runs, nil)))
	if code != ExitPassed {
		t.Fatalf("rate 0.5: %d %s", code, codes(res))
	}
}

func TestMissingEvidenceIsInconclusiveNotPassed(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	code, res, _ := evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(map[string]attempt{
		"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {errStage: "execute", teardown: "ok"}}, nil)))
	if code != ExitInconclusive || !strings.Contains(codes(res), "stage_error/inconclusive") ||
		!strings.Contains(codes(res), "insufficient_evidence") {
		t.Fatalf("%d %s", code, codes(res))
	}
	code, res, _ = evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
	if code != ExitInconclusive || !strings.Contains(codes(res), "run_missing") {
		t.Fatalf("missing run: %d %s", code, codes(res))
	}
	code, res, _ = evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(map[string]attempt{
		"a-r1": {outcome: "succeeded", teardown: "ok", authErrs: true}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
	if code != ExitInconclusive || !strings.Contains(codes(res), "verification_untrusted") {
		t.Fatalf("auth errors: %d %s", code, codes(res))
	}
	noChecks := writeTrial(t, 1, "")
	code, res, _ = evaluate(t, Options{Trial: noChecks}, hooks(0, fakeRun(map[string]attempt{
		"a-r1": {outcome: "not_run"}, "b-r1": {outcome: "not_run"}}, nil)))
	if code != ExitInconclusive || !strings.Contains(codes(res), "no_checks") {
		t.Fatalf("no checks: %d %s", code, codes(res))
	}
}

func TestCleanupPolicy(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	runs := map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "auth_errors"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}
	code, res, _ := evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(runs, nil)))
	if code != ExitPassed || !strings.Contains(codes(res), "cleanup_not_confirmed/warning") {
		t.Fatalf("not required: %d %s", code, codes(res))
	}
	code, res, junit := evaluate(t, Options{Trial: trial, RequireCleanup: true}, hooks(0, fakeRun(runs, nil)))
	if code != ExitFailed || !strings.Contains(codes(res), "cleanup_not_confirmed/failure") || !strings.Contains(junit, `<failure type="cleanup_not_confirmed"`) {
		t.Fatalf("required: %d %s\n%s", code, codes(res), junit)
	}
	policy := filepath.Join(t.TempDir(), "acceptance.toml")
	os.WriteFile(policy, []byte("schema_version = 1\n[acceptance]\nrequire_cleanup = true\nmin_success_rate = 1.0\n"), 0o644)
	code, res, _ = evaluate(t, Options{Trial: trial, Policy: policy}, hooks(0, fakeRun(runs, nil)))
	if code != ExitFailed || util.Get(res, "policy", "sha256") == nil {
		t.Fatalf("policy: %d %s %v", code, codes(res), res["policy"])
	}
}

func TestStopsEarlyAndMapsExitCodes(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	called := false
	runFn := func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
		called = true
		return nil, nil
	}
	code, res, _ := evaluate(t, Options{Trial: trial}, hooks(1, runFn))
	if code != ExitInconclusive || called || !strings.Contains(codes(res), "not_ready") {
		t.Fatalf("doctor: %d %v %s", code, called, codes(res))
	}
	// Exit 4: nothing failed for good, and doctor could not settle every check. That is no reason to stop, and it is said.
	passed := map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}
	code, res, _ = evaluate(t, Options{Trial: trial}, hooks(ExitInconclusive, fakeRun(passed, nil)))
	if code != ExitPassed || !strings.Contains(codes(res), "doctor_unchecked/warning") || util.Get(res, "doctor", "ready") != nil {
		t.Fatalf("not fully checked: %d %s %v", code, codes(res), res["doctor"])
	}
	code, res, _ = evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(nil, &runner.LockedError{Msg: "held"})))
	if code != ExitLocked || !strings.Contains(codes(res), "locked") {
		t.Fatalf("locked: %d %s", code, codes(res))
	}
	code, res, _ = evaluate(t, Options{Trial: trial}, hooks(0, fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}}, util.ErrInterrupted)))
	if code != ExitInterrupted || !strings.Contains(codes(res), "interrupted") {
		t.Fatalf("interrupted: %d %s", code, codes(res))
	}
	out := filepath.Join(t.TempDir(), "out")
	evaluate(t, Options{Trial: trial, Output: out}, hooks(0, fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
	code, res, _ = evaluate(t, Options{Trial: trial, Output: out}, hooks(0, fakeRun(nil, nil)))
	if code != ExitInvalid || !strings.Contains(codes(res), "output_not_fresh") {
		t.Fatalf("reuse: %d %s", code, codes(res))
	}
	code, _, _ = evaluate(t, Options{Trial: trial, Output: out, AllowReuse: true}, hooks(0, fakeRun(nil, nil)))
	if code != ExitPassed {
		t.Fatalf("allow reuse: %d", code)
	}
	resultPath := filepath.Join(t.TempDir(), "r.json")
	badHooks := hooks(0, nil)
	badHooks.Validate = func(string, []string) ([]string, util.M, error) { return nil, nil, fmt.Errorf("broken") }
	code, res, _ = evaluate(t, Options{Trial: trial, Result: resultPath}, badHooks)
	if code != ExitInvalid || !strings.Contains(codes(res), "invalid_config") {
		t.Fatalf("invalid: %d %s", code, codes(res))
	}
	policy := filepath.Join(t.TempDir(), "acceptance.toml")
	os.WriteFile(policy, []byte("[acceptance]\nrequired_cells = [\"zzz\"]\n"), 0o644)
	code, res, _ = evaluate(t, Options{Trial: trial, Policy: policy}, hooks(0, nil))
	if code != ExitInvalid || !strings.Contains(util.S(util.Maps(res["reasons"])[0]["message"]), "zzz") {
		t.Fatalf("required cell: %d %s", code, codes(res))
	}
	os.WriteFile(policy, []byte("[acceptance]\nmin_sucess_rate = 1\n"), 0o644)
	if _, err := LoadPolicy(policy); err == nil || !strings.Contains(err.Error(), "min_sucess_rate") {
		t.Fatalf("typo accepted: %v", err)
	}
	os.WriteFile(policy, []byte("[acceptance]\r\nrequired_cells = [\"\"\"\r\na\r\nb\"\"\"]\r\n"), 0o644)
	if p, err := LoadPolicy(policy); err != nil || strings.Contains(fmt.Sprint(p), "\r") {
		t.Fatalf("Windows line ends: %q %v", fmt.Sprint(p), err)
	}
}

func TestAbortWritesAnInconclusiveResult(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	out := filepath.Join(t.TempDir(), "out")
	block := make(chan struct{})
	var s *Session
	runFn := func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
		if code := s.Abort(5, "ajx ci t --allow-reuse", func(got string) ([]string, []string) {
			first := util.ReadMap(filepath.Join(out, "ci-result.json"))
			if got != spec.Resolve(out) || !strings.Contains(codes(first), "cleanup_not_confirmed") {
				t.Errorf("no result on disk before the wait: %q %v", got, first["reasons"])
			}
			return []string{"the agent may still run: end it with `kill -9 -12`"}, []string{"a-r1: its cleanup was ended"}
		}); code != ExitInterrupted {
			t.Errorf("abort code %d", code)
		}
		close(block)
		return nil, util.ErrInterrupted
	}
	s = New(Options{Trial: trial, Output: out}, hooks(0, runFn))
	code := s.Run(context.Background())
	<-block
	res := util.ReadMap(filepath.Join(out, "ci-result.json"))
	if code != ExitInterrupted || res["decision"] != Inconclusive || !strings.Contains(codes(res), "cleanup_not_confirmed") {
		t.Fatalf("%d %v %s", code, res["decision"], codes(res))
	}
	if text := fmt.Sprint(res["reasons"]); strings.Count(text, "cleanup_not_confirmed") != 1 || !strings.Contains(text, "kill -9 -12") ||
		!strings.Contains(text, "a-r1: its cleanup was ended") || !strings.Contains(text, "`ajx ci t --allow-reuse`") {
		t.Fatalf("reasons: %s", text)
	}
}

// A trial with no [[verify]] check can never show the task was done, so
// nothing is started for it: not the worker, and not doctor's commands.
func TestNoChecksEndsBeforeDoctorAndWorker(t *testing.T) {
	strict := filepath.Join(t.TempDir(), "acceptance.toml")
	os.WriteFile(strict, []byte("[acceptance]\nrequire_cleanup = true\nrequire_reports = true\n"), 0o644)
	for name, o := range map[string]Options{"default": {}, "skip doctor": {SkipDoctor: true}, "one cell": {Cells: []string{"a"}},
		"strict policy": {Policy: strict}} {
		t.Run(name, func(t *testing.T) {
			o.Trial = writeTrial(t, 2, "[[teardown]]\nrun = \"false\"\n")
			o.Output = filepath.Join(t.TempDir(), "out")
			var said []string
			o.Say = func(line string) { said = append(said, line) }
			doctor, launched := 0, 0
			h := hooks(0, func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
				launched++
				return util.M{}, nil
			})
			h.Doctor = func(string) (int, []string, error) { doctor++; return 0, []string{"doctor"}, nil }
			code, res, junit := evaluate(t, o, h)
			if launched != 0 || doctor != 0 {
				t.Fatalf("started work for a trial that cannot be judged: worker %d, doctor %d", launched, doctor)
			}
			// The same verdict word, exit code and reason as before.
			if code != ExitInconclusive || res["decision"] != Inconclusive || codes(res) != "no_checks/inconclusive" {
				t.Fatalf("%d %v %s", code, res["decision"], codes(res))
			}
			message := util.S(util.Maps(res["reasons"])[0]["message"])
			if !strings.Contains(message, "nothing was run") || !strings.Contains(message, "[[verify]]") {
				t.Fatalf("the reason must say that nothing was run, and why: %s", message)
			}
			if len(util.List(res["runs"])) != 0 || res["doctor"] != nil || util.Int(util.Get(res, "plan", "verify_checks"), -1) != 0 {
				t.Fatalf("the result must show no run and no doctor: %v", res)
			}
			if !strings.Contains(junit, `<error type="no_checks"`) || !strings.Contains(junit, "nothing was run") {
				t.Fatalf("junit.xml must say it:\n%s", junit)
			}
			// Nothing ran, so the evaluation did not complete: that case is not a pass.
			if !strings.Contains(junit, `name="evaluation completed" time="0.000">`+"\n      <error type=\"no_checks\"") {
				t.Fatalf("junit.xml must not show the evaluation as completed:\n%s", junit)
			}
			if !strings.Contains(junit, `name="cleanup confirmed" time="0.000">`+"\n      <skipped ") || !strings.Contains(junit, `errors="2" skipped="1"`) {
				t.Errorf("a cleanup that nobody needed is counted as confirmed:\n%s", junit)
			}
			summary, err := os.ReadFile(filepath.Join(o.Output, "ci-summary.md"))
			if err != nil || !strings.Contains(string(summary), "inconclusive") || !strings.Contains(string(summary), "`no_checks`") ||
				!strings.Contains(string(summary), "nothing was run") {
				t.Fatalf("ci-summary.md must say it: %v\n%s", err, summary)
			}
			// The files are named as in a finished evaluation: beneath the output folder.
			if !strings.Contains(string(summary), "- `ci-result.json`, `junit.xml`\n") {
				t.Fatalf("ci-summary.md must name its files beneath the output folder:\n%s", summary)
			}
			for _, gone := range []string{"runs", "ci-doctor.txt", "matrix-plan.json"} {
				if _, err := os.Stat(filepath.Join(o.Output, gone)); err == nil {
					t.Fatalf("%s exists, so something ran", gone)
				}
			}
			if !strings.Contains(strings.Join(said, "\n"), "nothing was run") {
				t.Fatalf("the terminal lines must say it: %q", said)
			}
		})
	}
}

// A cancelled evaluation says so, also for a trial with no check.
func TestCancelledBeforeTheRunStaysInterruptedWithNoChecks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(Options{Trial: writeTrial(t, 1, ""), Output: filepath.Join(t.TempDir(), "out")}, hooks(0, fakeRun(nil, nil)))
	if code := s.Run(ctx); code != ExitInterrupted || codes(s.Result()) != "interrupted/inconclusive" {
		t.Fatalf("%d %s", code, codes(s.Result()))
	}
}

// TestOutputInTheTrialFolderIsRefused: --output replaces trial.output_dir, so
// it is held to the same rule: the trial's own folder, by any spelling, is
// refused before a run, and nothing is written there. `ajx ci trial.toml
// --output .` from inside the trial folder used to empty task-prompt.md.
func TestOutputInTheTrialFolderIsRefused(t *testing.T) {
	for _, output := range []string{".", "./", "sub/..", "FULL", "../link"} {
		t.Run(output, func(t *testing.T) {
			trial := writeTrial(t, 1, oneCheck)
			dir := filepath.Dir(trial)
			if err := os.Symlink(dir, filepath.Join(filepath.Dir(dir), "link")); err != nil && !os.IsExist(err) {
				t.Fatal(err)
			}
			defer os.Remove(filepath.Join(filepath.Dir(dir), "link"))
			if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if output == "FULL" {
				output = dir
			}
			t.Chdir(dir)
			ran := false
			run := func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
				ran = true
				return util.M{}, nil
			}
			if output == "./" { // refused for another reason as well: still nothing lands in the trial folder
				os.WriteFile("trial.toml", []byte("[trial\n"), 0o644)
			}
			s := New(Options{Trial: "trial.toml", Output: output, AllowReuse: true}, hooks(0, run))
			code := s.Run(context.Background())
			msg := ""
			for _, r := range util.Maps(s.Result()["reasons"]) {
				msg += util.S(r["message"])
			}
			if code != ExitInvalid || ran || !strings.HasPrefix(codes(s.Result()), "invalid_config/") ||
				!strings.HasPrefix(msg, "--output must not be the trial's own folder") {
				t.Fatalf("code %d ran %v reasons %s: %s", code, ran, codes(s.Result()), msg)
			}
			entries, _ := os.ReadDir(dir)
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			if got := strings.Join(names, " "); got != "sub task-prompt.md trial.toml" {
				t.Fatalf("the trial folder now holds: %s", got)
			}
			if got, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md")); string(got) != "x\n" {
				t.Fatalf("the prompt is now %q", got)
			}
		})
	}
}

// TestResultPathOnAnInputFileIsRefused: --result and --junit are written
// whole, so neither may be the trial file or the task prompt.
func TestResultPathOnAnInputFileIsRefused(t *testing.T) {
	for _, c := range []struct{ result, junit, want string }{
		{"trial.toml", "", "the result artifact path is the trial file"},
		{"", "task-prompt.md", "the junit artifact path is the task prompt"},
		{"link", "", "the result artifact path is the task prompt"},
	} {
		trial := writeTrial(t, 1, oneCheck)
		dir := filepath.Dir(trial)
		if err := os.Symlink("task-prompt.md", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		o := Options{Trial: trial, Output: filepath.Join(dir, "out")}
		if c.result == "trial.toml" { // refused for another reason as well, before the trial is loaded
			o.Policy = filepath.Join(dir, "no-such-policy.toml")
		}
		if c.result == "link" { // and after it is loaded
			o.Cells = []string{"no-such-cell"}
		}
		if c.result != "" {
			o.Result = filepath.Join(dir, c.result)
		}
		if c.junit != "" {
			o.JUnit = filepath.Join(dir, c.junit)
		}
		before, _ := os.ReadFile(trial)
		s := New(o, hooks(0, fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}}, nil)))
		code := s.Run(context.Background())
		msg := ""
		for _, r := range util.Maps(s.Result()["reasons"]) {
			msg += util.S(r["message"])
		}
		if code != ExitInvalid || !strings.Contains(msg, c.want) {
			t.Errorf("%+v: code %d: %s", c, code, msg)
		}
		after, _ := os.ReadFile(trial)
		prompt, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
		if string(after) != string(before) || string(prompt) != "x\n" {
			t.Errorf("%+v: an input file was written over", c)
		}
	}
}

// TestOutputThatHoldsThePromptIsRefused: the second rule for --output, known
// only once the trial is loaded: the folder must not hold the prompt under
// the name of the copy a run saves.
func TestOutputThatHoldsThePromptIsRefused(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	dir := filepath.Dir(trial)
	out := filepath.Join(dir, "prompts")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "task-prompt.md"), filepath.Join(out, "task-prompt.md")); err != nil {
		t.Fatal(err)
	}
	ran := false
	run := func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
		ran = true
		return util.M{}, nil
	}
	s := New(Options{Trial: trial, Output: out}, hooks(0, run))
	code := s.Run(context.Background())
	msg := ""
	for _, r := range util.Maps(s.Result()["reasons"]) {
		msg += util.S(r["message"])
	}
	if code != ExitInvalid || ran || !strings.HasPrefix(msg, "--output must not hold the task prompt as ") {
		t.Fatalf("code %d ran %v: %s", code, ran, msg)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md")); string(got) != "x\n" {
		t.Fatalf("the prompt is now %q", got)
	}
}

// TestOutputBesideALinkToTheTrialIsAccepted: the trial's own folder is the
// folder of the trial file itself, not of a link that leads to it.
func TestOutputBesideALinkToTheTrialIsAccepted(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	other := t.TempDir()
	link := filepath.Join(other, "t.toml")
	if err := os.Symlink(trial, link); err != nil {
		t.Fatal(err)
	}
	ran := false
	run := func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
		ran = true
		return util.M{}, nil
	}
	s := New(Options{Trial: link, Output: other}, hooks(0, run))
	if code := s.Run(context.Background()); !ran || code == ExitInvalid {
		t.Fatalf("ran %v code %d reasons %s", ran, code, codes(s.Result()))
	}
}

// TestAWorkerThatFailedIsNeverPassed: its checks can hold on the starting
// files, so the decision has no evidence, whatever the policy tolerates.
func TestAWorkerThatFailedIsNeverPassed(t *testing.T) {
	dead := attempt{outcome: "succeeded", teardown: "ok", exitCode: 1}
	good := attempt{outcome: "succeeded", teardown: "ok"}
	trial := writeTrial(t, 2, oneCheck)
	for _, rate := range []float64{1, 0.5, 0} {
		attempts := map[string]attempt{"a-r1": good, "a-r2": dead, "b-r1": good, "b-r2": good}
		code, result, junit := evaluate(t, Options{Trial: trial, MinSuccessRate: &rate}, hooks(0, fakeRun(attempts, nil)))
		if code != ExitInconclusive || !strings.Contains(codes(result), "worker_failed/inconclusive") {
			t.Fatalf("rate %v: exit %d, reasons %s", rate, code, codes(result))
		}
		run := util.M{}
		for _, r := range util.Maps(result["runs"]) {
			if r["run_id"] == "a-r2" {
				run = r
			}
		}
		if run["outcome"] != "worker_failed" || util.Get(run, "verification", "outcome") != "worker_failed" ||
			util.Int(util.Get(run, "verification", "passed"), 0) != 1 || run["worker_problem"] != "the worker exited with an error (exit 1)" {
			t.Fatalf("run %v", run)
		}
		if !strings.Contains(junit, `<error type="worker_failed" message="the worker exited with an error (exit 1); the checks passed`) {
			t.Fatalf("junit does not name the worker:\n%s", junit)
		}
		if md := SummaryMarkdown(result); !strings.Contains(md, "the worker exited with an error (exit 1)") || !strings.Contains(md, "3 of 4 runs passed") {
			t.Fatalf("summary:\n%s", md)
		}
	}
	attempts := map[string]attempt{"a-r1": {outcome: "failed", teardown: "ok", exitCode: 1}, "b-r1": good}
	code, _, junit := evaluate(t, Options{Trial: writeTrial(t, 1, oneCheck)}, hooks(0, fakeRun(attempts, nil)))
	if code != ExitFailed || !strings.Contains(junit, "check(s) passed; the worker exited with an error (exit 1)") {
		t.Fatalf("a failed check after a failed worker: exit %d\n%s", code, junit)
	}
}

// TestACheckThatHidesItsErrorsDoesNotPassInSilence: an expired sign-in in it
// would look like a pass.
func TestACheckThatHidesItsErrorsDoesNotPassInSilence(t *testing.T) {
	trial := writeTrial(t, 1, "[[verify]]\nname = \"gone\"\ntype = \"shell\"\nrun = \"! ./gone.sh >/dev/null 2>&1\"\n")
	good, said := attempt{outcome: "succeeded", teardown: "ok"}, ""
	say := func(line string) { said += line + "\n" }
	code, result, _ := evaluate(t, Options{Trial: trial, Say: say}, hooks(0, fakeRun(map[string]attempt{"a-r1": good, "b-r1": good}, nil)))
	if code != ExitPassed || !strings.Contains(codes(result), "check_errors_hidden/warning") || !strings.Contains(said, "WARNING the check 'gone' throws away the error output of '! ./gone.sh'") ||
		!strings.Contains(SummaryMarkdown(result), "throws away the error output") {
		t.Fatalf("exit %d, reasons %s\n%s", code, codes(result), said)
	}
}

// TestLinesThatCanMakeTheVerdictWrongStandInTheLog: the log is what people read.
// Only the variable that stays text is a doubt in the result files.
func TestLinesThatCanMakeTheVerdictWrongStandInTheLog(t *testing.T) {
	t.Setenv("SHOP_TOKEN", "x")
	trial := writeTrial(t, 1, `[env]
SHOP_TOKEN = "${SHOP_TOKEN}"
[[setup]]
run = "TOKEN=a\\\\ never-shown make; true"
[[verify]]
name = "page"
run = "curl -fs localhost:8123/x"
[[verify]]
name = "bash"
run = "[[ -s out.csv ]]"
[[verify]]
name = "web"
type = "http"
url = "http://me@localhost:never-shown@localhost:8124/x?key=never-shown"
[[verify]]
run = "echo never-shown"
[[setup]]
run = "[[ never-shown = x ]]&&true"
[[teardown]]
run = "[[ never-shown = x ]]&&true --never-shown"
[[teardown]]
run = "true"
`)
	text, _ := os.ReadFile(trial)
	text = []byte(strings.Replace(string(text), "[task]\n", "parallel = 2\nmax_budget_usd = 1\n[task]\n", 1) + "modle = \"x\"\n[[cells]]\nid = \"c\"\nharness = \"fake\"\nenvironment = \"box\"\nauth = \"box\"\n[auth.box]\ntype = \"env\"\nenv = { BOX_KEY = \"made-up\" }\n[environments.box]\nbackend = \"container\"\nimage = \"sha256:" + strings.Repeat("c", 64) + "\"\n")
	os.WriteFile(trial, text, 0o644)
	good, said := attempt{outcome: "succeeded", teardown: "ok"}, ""
	say := func(line string) { said += line + "\n" }
	h := hooks(0, fakeRun(map[string]attempt{"a-r1": good, "b-r1": good, "c-r1": good}, nil))
	h.Validate = func(string, []string) ([]string, util.M, error) {
		return []string{"WARNING task prompt still holds the placeholder text from ajx init: x", "WARNING of another kind"}, util.M{}, nil
	}
	h.Doctor = func(string) (int, []string, error) {
		return 0, []string{"    WARNING this differs from the worker's tool shell identity: x"}, nil
	}
	code, result, junit := evaluate(t, Options{Trial: trial, Say: say}, h)
	for _, want := range []string{"does not know, so it has no effect. Run `ajx validate` here", "start the same command", "max_budget_usd may not hold", "run in parallel", "/bin/sh may not know",
		"a check always passes", "counts as done though", "an http check asks this machine", "the task prompt still holds the placeholder", "another identity than the agent"} {
		if strings.Count(said, want) != 1 || strings.Index(said, want) < strings.Index(said, "ci: doctor ready") {
			t.Errorf("%q stands %d times in the log", want, strings.Count(said, want))
		}
	}
	if strings.Contains(said, "never-shown") || strings.Contains(said, "of another kind") {
		t.Errorf("the log holds what it should not:\n%s", said)
	}
	const line = "cells a, b: SHOP_TOKEN in [env] is taken as written"
	if code != ExitPassed || strings.Count(codes(result), "env_taken_as_text/warning") != 2 || strings.Contains(said, line) { // cmd_ci says it beside the decision
		t.Errorf("exit %d, reasons %s\n%s", code, codes(result), said)
	}
	if md := SummaryMarkdown(result); !strings.Contains(md, "SHOP\\_TOKEN in \\[env\\] is taken as written") || !strings.Contains(md, "so its value can then be shown") || strings.Contains(md, "modle") {
		t.Errorf("summary:\n%s", md)
	}
	if !strings.Contains(junit, "note: "+line) || strings.Contains(junit, "modle") {
		t.Errorf("junit:\n%s", junit)
	}
	said = ""
	code, result, _ = evaluate(t, Options{Trial: trial, Say: say}, hooks(1, nil)) // a preflight can have needed the value
	if code != ExitInconclusive || !strings.Contains(codes(result), "env_taken_as_text/warning") {
		t.Errorf("not ready: exit %d, reasons %s", code, codes(result))
	}
}

// TestNoTextOfTheTrialStandsInTheNewLines: one trial for each kind of line, with
// a made-up secret in every field that takes a text.
func TestNoTextOfTheTrialStandsInTheNewLines(t *testing.T) {
	const x = "never-shown"
	for _, name := range []string{"CURSOR_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, x)
	}
	box := "environment = \"box\"\nauth = \"box\"\n[auth.box]\ntype = \"env\"\nenv = { BOX_KEY = \"" + x + "\" }\n[environments.box]\nbackend = \"container\"\nimage = \"sha256:" + strings.Repeat("c", 64) + "\"\n"
	for i, c := range []struct{ trial, tables, cell, printed string }{
		{printed: "WARNING task prompt still holds the placeholder text from ajx init: replace the <...> lines in " + x},
		{cell: "\"" + x + "\" = \"" + x + "\"\n"},
		{cell: "effort = \"" + x + "\"\n"},
		{cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"fake\"\n"},
		{tables: "[adapters.asks]\nexecute = [\"" + x + "\", \"{prompt}\"]\n", cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"asks\"\n"},
		{cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"cursor-agent\"\nauth = \"cursor-login\"\n"},
		{cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"claude-code\"\nargs = [\"--model\", \"" + x + "\"]\n"},
		{trial: "max_budget_usd = 1\n"},
		{cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"fake\"\n" + box + "limits = { lifetime_seconds = 60 }\n"},
		{tables: "[[verify]]\nname = \"" + x + "\"\ntype = \"http\"\nurl = \"http://" + x + "@localhost:" + "8124/" + x + "?" + x + "\"\n", cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"fake\"\n" + box},
		{trial: "parallel = 2\nrepetitions = 2\n", tables: "[[verify]]\nname = \"" + x + "\"\nrun = \"curl localhost:8124/" + x + "\"\n"},
		{tables: "[[verify]]\nrun = \"[[ " + x + " ]]\"\n"},
		{tables: "[[verify]]\nrun = \"echo " + x + "\"\n"},
		{tables: "[[setup]]\nrun = \"TOKEN=a\\\\\\\\ " + x + " make " + x + "; true\"\n"},
		{cell: "[[cells]]\nid = \"" + x + "-2\"\nharness = \"claude-code\"\nauth = \"" + x + "\"\n[auth." + x + "]\ntype = \"anthropic-api\"\n"},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("- "+x+"\n"), 0o644)
		text := "[trial]\nid = \"t\"\nproduct = \"" + x + "\"\nworkspace_root = \"" + dir + "/ws\"\n" + c.trial + "[task]\nprompt_file = \"task-prompt.md\"\n[env]\nA = \"" + x + "\"\n" +
			"[adapters.fake]\nexecute = [\"sh\", \"-c\", \"" + x + "\"]\n[[verify]]\nname = \"" + x + " one\"\nrun = \"test -s " + x + "\"\n" + c.tables +
			"[reporter]\nharness = \"claude-code\"\n[[cells]]\nid = \"" + x + "\"\nharness = \"fake\"\n" + c.cell
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(text), 0o644)
		sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
		if err != nil {
			t.Fatalf("%q: %v", kinds[i][0], err)
		}
		plan, _ := spec.RunPlan(sp, nil)
		said := strings.Join((&Session{}).notSaidByRun(sp, plan, []string{c.printed, "WARNING " + x}), "\n")
		if !strings.Contains(said, kinds[i][1]) || strings.Contains(said, x) || strings.Contains(said, kinds[len(kinds)-1][1]) {
			t.Errorf("%q: %s", kinds[i][0], said)
		}
	}
}

// TestALeftWorkerIsNoConfirmedCleanup: also without a [[teardown]], and also
// when the trial no longer plans the attempt.
func TestALeftWorkerIsNoConfirmedCleanup(t *testing.T) {
	good := attempt{outcome: "succeeded", teardown: "ok"}
	trial := writeTrial(t, 1, "[[verify]]\nname = \"ok\"\nrun = \"true\"\n")
	for _, left := range []bool{false, true} {
		inner := fakeRun(map[string]attempt{"a-r1": good, "b-r1": good}, nil)
		run := func(ctx context.Context, sp util.M, o runner.MatrixOpts, l *runner.MatrixLock) (util.M, error) {
			if left {
				dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "a-r9")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
				if err := util.WriteJSON(filepath.Join(dir, "state.json"), util.M{"stages": util.M{"execute": util.M{"status": "running", "at": "2020-01-01T00:00:00.000Z"}}}); err != nil {
					return nil, err
				}
			}
			return inner(ctx, sp, o, l)
		}
		code, result, _ := evaluate(t, Options{Trial: trial, RequireCleanup: true}, hooks(0, run))
		if want := map[bool]int{false: ExitPassed, true: ExitFailed}[left]; code != want || strings.Contains(codes(result), "cleanup_not_confirmed/failure") != left {
			t.Errorf("left worker %v: exit %d, reasons %s", left, code, codes(result))
		}
	}
}

// TestJUnitGivesNoTimeThatNobodyMeasured: after a kill the end of a task can be unknown. That is not 0 seconds.
func TestJUnitGivesNoTimeThatNobodyMeasured(t *testing.T) {
	text := JUnit(util.M{"trial": util.M{"id": "t"}, "runs": []any{
		util.M{"cell": "a", "run_id": "a-r1", "execute_seconds": nil}, util.M{"cell": "a", "run_id": "a-r2", "execute_seconds": 1.5}}})
	if !strings.Contains(text, `name="a-r1">`) || !strings.Contains(text, `name="a-r2" time="1.500">`) {
		t.Error(text)
	}
}

// TestJUnitConfirmsNoCleanupWithoutAnAttempt: planned runs that never started have nothing to confirm.
func TestJUnitConfirmsNoCleanupWithoutAnAttempt(t *testing.T) {
	missing, passed := util.M{"cell": "a", "run_id": "a-r1", "outcome": "missing"}, util.M{"cell": "a", "run_id": "a-r2", "outcome": "passed"}
	for want, runs := range map[bool][]any{true: {missing}, false: {missing, passed}} {
		if text := JUnit(util.M{"trial": util.M{"id": "t"}, "runs": runs}); strings.Contains(text, "<skipped ") != want {
			t.Errorf("skipped is not %v:\n%s", want, text)
		}
	}
	owed := reason("cleanup_not_confirmed", SevFailure, "a-r1: cleanup is not run", nil)
	if text := JUnit(util.M{"trial": util.M{"id": "t"}, "runs": []any{missing}, "reasons": []any{owed}}); strings.Contains(text, "<skipped ") || !strings.Contains(text, `<failure type="cleanup_not_confirmed"`) {
		t.Errorf("an owed cleanup is not told:\n%s", text)
	}
}

// TestOnlyAnAttemptHasACleanupToConfirm: a planned run that never started is not in the count of cleanups.
// One that left files without a record can owe a cleanup, so it is.
func TestOnlyAnAttemptHasACleanupToConfirm(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	good := attempt{outcome: "succeeded", teardown: "ok"}
	for _, c := range []struct {
		name      string
		attempts  map[string]attempt
		empty     string // the planned run that has only an empty folder: ajx makes them all before the first worker
		unrecord  string // the attempt whose record is lost
		confirmed int
		said      string // in ci-summary.md; "" = nothing about cleanups
	}{
		{"both ran", map[string]attempt{"a-r1": good, "b-r1": good}, "", "", 2, "cleanup confirmed for 2 of 2"},
		{"one never started", map[string]attempt{"a-r1": good}, "", "", 1, "cleanup confirmed for 1 of 1"},
		{"one stopped before it started", map[string]attempt{"a-r1": good}, "b-r1", "", 1, "cleanup confirmed for 1 of 1"},
		{"none started", nil, "", "", 0, ""},
		{"one lost its record", map[string]attempt{"a-r1": good, "b-r1": good}, "", "b-r1", 1, "cleanup confirmed for 1 of 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := fakeRun(c.attempts, nil)
			_, res, _ := evaluate(t, Options{Trial: trial}, hooks(0, func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
				doc, err := record(ctx, sp, o, lock)
				runs := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs")
				if c.empty != "" {
					os.MkdirAll(filepath.Join(runs, c.empty), 0o755)
				}
				if c.unrecord != "" {
					os.Remove(filepath.Join(runs, c.unrecord, "state.json"))
				}
				return doc, err
			}))
			if n := util.Int(util.Get(res, "coverage", "cleanup_confirmed"), -1); n != c.confirmed {
				t.Errorf("cleanup_confirmed is %d, not %d: %v", n, c.confirmed, res["coverage"])
			}
			if owed := strings.Contains(codes(res), "cleanup_not_confirmed"); owed != (c.unrecord != "") {
				t.Errorf("a cleanup is owed: %v, %s", owed, codes(res))
			}
			md := SummaryMarkdown(res)
			if c.said == "" && strings.Contains(md, "cleanup confirmed for") || !strings.Contains(md, c.said) {
				t.Errorf("not %q:\n%s", c.said, md)
			}
		})
	}
}
