package ci

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

// withAsks records asks and measurements for a-r1 after the fake run, as the reporter would.
func withAsks(run func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error), title string) func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
	return func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
		meta, err := run(ctx, sp, o, lock)
		dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "a-r1")
		util.WriteJSON(filepath.Join(dir, "asks.json"), util.M{"extraction_status": "ok", "asks": []any{
			util.M{"id": "ASK-001", "title": title, "evidence_status": "observed_friction", "event_refs": []any{"E-003", "E-004"}},
			util.M{"id": "ASK-002", "title": "Say what was written", "evidence_status": "observed_friction", "event_refs": []any{"E-007"}}}})
		util.WriteJSON(filepath.Join(dir, "measurements.json"), util.M{"task_summary": util.M{"tool_calls": 5, "failed_tool_calls": 1,
			"output_tokens": 2862, "model_ids": []any{"example-model"}}})
		if strings.Contains(title, "|") { // the hostile case also gets a hostile failed check
			util.WriteJSON(filepath.Join(dir, "verify.json"), util.M{"outcome": "failed", "passed": 0, "total": 1,
				"checks_with_auth_errors": []any{}, "checks": []any{util.M{"name": "ok | <b>x</b>", "passed": false, "detail": "exit=1"}}})
		}
		return meta, err
	}
}

func section(t *testing.T, md, heading string) string {
	t.Helper()
	at := strings.Index(md, "\n### "+heading+"\n")
	if at < 0 {
		t.Fatalf("no %q section in:\n%s", heading, md)
	}
	rest := md[at+1:]
	if next := strings.Index(rest[1:], "\n### "); next >= 0 {
		rest = rest[:next+1]
	}
	return rest
}

func TestSummaryIsWrittenBesideTheResultVerdictFirst(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	out := filepath.Join(t.TempDir(), "out")
	s := New(Options{Trial: trial, Output: out}, hooks(0, withAsks(fakeRun(map[string]attempt{
		"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil),
		"List the valid columns")))
	if code := s.Run(context.Background()); code != ExitPassed {
		t.Fatalf("exit %d", code)
	}
	out, err := filepath.EvalSymlinks(out) // ci follows the links once, at its start
	path := filepath.Join(out, "ci-summary.md")
	if err != nil || s.SummaryPath() != path {
		t.Fatalf("SummaryPath %q", s.SummaryPath())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	md := string(data)
	if md != SummaryMarkdown(s.Result()) {
		t.Error("file differs from SummaryMarkdown of the final result")
	}
	if !strings.HasPrefix(md, "## AJX: ✅ passed\n\n**p** · trial `t` · 2 of 2 runs passed · cleanup confirmed for 2 of 2 · reports complete for 2 of 2\n") {
		t.Errorf("verdict is not first:\n%s", md)
	}
	order := []string{"## AJX:", "### Checks", "### Time and cost", "### Top asks", "### Artifacts"}
	at := -1
	for _, h := range order {
		next := strings.Index(md, h)
		if next <= at {
			t.Fatalf("%q out of order in:\n%s", h, md)
		}
		at = next
	}
	if got := section(t, md, "Checks"); !strings.Contains(got, "| `a-r1` | passed | 1 of 1 | ok | complete |") {
		t.Errorf("checks:\n%s", got)
	}
	if got := section(t, md, "Time and cost"); !strings.Contains(got, "| `a-r1` | `example-model` | 5.0 s | 5 (1) | 2862 |") ||
		!strings.Contains(got, "| `b-r1` | n/a | 5.0 s | n/a | n/a |") {
		t.Errorf("time and cost:\n%s", got)
	}
	if got := section(t, md, "Top asks"); !strings.Contains(got, "| List the valid columns | `a-r1` `ASK-001` | `observed_friction` | `E-003, E-004` |") ||
		strings.Index(got, "List the valid") > strings.Index(got, "Say what was written") {
		t.Errorf("top asks:\n%s", got)
	}
	// A reporter that failed leaves an empty register: that is not 0 asks.
	os.WriteFile(filepath.Join(out, "runs", "b-r1", "asks.json"), []byte(`{"asks": [], "extraction_status": "failed: no valid register"}`), 0o644)
	if got := section(t, SummaryMarkdown(s.Result()), "Top asks"); !strings.Contains(got, "in 1 of 1 runs.") || !strings.Contains(got, "Not counted: `b-r1`. No register of asks") {
		t.Errorf("b-r1 has no register:\n%s", got)
	}
	if got := section(t, md, "Artifacts"); !strings.Contains(got, "`ci-result.json`") || !strings.Contains(got, "`junit.xml`") ||
		!strings.Contains(got, "`runs/a-r1/report.html`") || !strings.Contains(got, out) {
		t.Errorf("artifacts:\n%s", got)
	}
}

func TestSummaryOfAFailedEvaluationNamesReasonsAndFailedChecks(t *testing.T) {
	trial := writeTrial(t, 2, oneCheck)
	runs := map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "a-r2": {outcome: "failed", teardown: "auth_errors"},
		"b-r1": {outcome: "succeeded", teardown: "ok"}, "b-r2": {outcome: "succeeded", teardown: "ok"}}
	out := filepath.Join(t.TempDir(), "out")
	s := New(Options{Trial: trial, Output: out}, hooks(0, fakeRun(runs, nil)))
	if code := s.Run(context.Background()); code != ExitFailed {
		t.Fatalf("exit %d", code)
	}
	md := SummaryMarkdown(s.Result())
	if !strings.HasPrefix(md, "## AJX: ❌ failed\n\n**p** · trial `t` · 3 of 4 runs passed · cleanup confirmed for 3 of 4") {
		t.Errorf("verdict:\n%s", md)
	}
	if !strings.Contains(md, "- **failure** `success_rate_below_target`") || !strings.Contains(md, "| `a-r2` | failed | 1 of 1 | auth\\_errors, not confirmed |") ||
		!strings.Contains(md, "Checks that did not pass:\n\n- `a-r2`: ok\n") {
		t.Errorf("reasons or failed checks missing:\n%s", md)
	}
	if strings.Index(md, "- **failure**") > strings.Index(md, "- **warning**") || strings.Index(md, "- **warning**") > strings.Index(md, "### Checks") {
		t.Error("reasons must come before the checks, failures before warnings")
	}
}

// Ask titles and check names are written by a model or a user: they must not
// break the table, notify people or add links when posted as a comment.
func TestSummaryNeutralisesMarkdownInReportedText(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	out := filepath.Join(t.TempDir(), "out")
	evil := "Fix | this\n## now @octocat [click](https://example.com) see http://example.org www.example.net #12 GH-7 " +
		"c0e7648051a84c9fc89e5634c654f4e15a065385 c0e7648 defafbd GHSA-c2qf-rxjj-qqgw ghsa-c2qf-rxjj-qqgw royosherove/ajx/pull/35 CVE-2024-1234 :octocat: $x^2$ <img src=x> `tick` " + strings.Repeat("long ", 80)
	s := New(Options{Trial: trial, Output: out}, hooks(0, withAsks(fakeRun(map[string]attempt{
		"a-r1": {outcome: "failed", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil), evil)))
	s.Run(context.Background())
	md := SummaryMarkdown(s.Result())
	asks := section(t, md, "Top asks")
	var row string
	for _, line := range strings.Split(asks, "\n") {
		if strings.Contains(line, "ASK-001") {
			row = line
		}
	}
	if row == "" || strings.Count(strings.ReplaceAll(row, `\|`, ""), "|") != 5 || !strings.Contains(row, "Fix \\| this") {
		t.Fatalf("ask row is broken: %q", row)
	}
	for _, bad := range []string{"@octocat", "[click](", "<img", "## now", "`tick`", "://example", "www.example", "#12", "GH-7",
		"c0e7648", "ajx/pull/35", "CVE-2024", ":octocat:", "$x^2$", "defafbd", "GHSA-c2qf", "ghsa-c2qf"} {
		if strings.Contains(mdText(evil, 400), bad) {
			t.Errorf("mdText leaves %q", bad)
		}
		if strings.Contains(md, bad) {
			t.Errorf("summary still contains %q", bad)
		}
	}
	if !strings.Contains(row, "...") || len(row) > 900 {
		t.Errorf("long title not cut: %d bytes", len(row))
	}
	if strings.Contains(md, "<b>x</b>") || !strings.Contains(md, "- `a-r1`: ok \\| &lt;b&gt;x&lt;/&#8203;b&gt; (exit=1)") {
		t.Errorf("check name not neutralised:\n%s", section(t, md, "Checks"))
	}
}

func TestSummaryNeverReplacesAnEarlierEvaluationsFile(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	out := filepath.Join(t.TempDir(), "out")
	run := fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)
	New(Options{Trial: trial, Output: out}, hooks(0, run)).Run(context.Background())
	before, _ := os.ReadFile(filepath.Join(out, "ci-summary.md"))
	s := New(Options{Trial: trial, Output: out}, hooks(0, run)) // refused: the folder holds attempts
	if code := s.Run(context.Background()); code != ExitInvalid || s.SummaryPath() != "" {
		t.Fatalf("exit %d, summary %q", code, s.SummaryPath())
	}
	after, _ := os.ReadFile(filepath.Join(out, "ci-summary.md"))
	if len(before) == 0 || string(after) != string(before) {
		t.Error("a refused invocation changed ci-summary.md")
	}
	if md := SummaryMarkdown(s.Result()); !strings.HasPrefix(md, "## AJX: ⚠️ inconclusive\n") || !strings.Contains(md, "`output_not_fresh`") {
		t.Errorf("refusal summary:\n%s", md)
	}
	junit := filepath.Join(t.TempDir(), "fresh", "ci-summary.md")
	s = New(Options{Trial: trial, Output: filepath.Dir(junit), JUnit: junit}, hooks(0, run))
	if code := s.Run(context.Background()); code != ExitInvalid {
		t.Errorf("--junit on the summary's path was accepted: exit %d", code)
	}
}

// The text must fit a pull request comment (65536 characters) however many
// checks failed and however long the reported text is.
func TestSummaryLeavesPlainProseAlone(t *testing.T) {
	for _, plain := range []string{"cell demo: 0 of 2 attempt(s) verified succeeded; the target is 1",
		"List the valid columns when --columns is missing", "out.csv has the three orders, in order (exit=1)", "a decade of feedback"} {
		if got := mdText(plain, 200); got != plain {
			t.Errorf("mdText(%q) = %q", plain, got)
		}
	}
}

func TestSummaryStaysUnderTheCommentLimit(t *testing.T) {
	var runs, reasons []any
	for i := 0; i < 60; i++ {
		var checks []any
		for j := 0; j < 40; j++ {
			checks = append(checks, util.M{"name": strings.Repeat("@", 300), "passed": false, "detail": strings.Repeat("#", 300)})
		}
		runs = append(runs, util.M{"run_id": fmt.Sprintf("cell-r%d", i), "outcome": "failed",
			"verification": util.M{"passed": 0, "total": 40, "checks": checks}, "cleanup": util.M{"status": "ok", "confirmed": true}})
		reasons = append(reasons, util.M{"code": "verification_failed", "severity": SevWarning, "message": strings.Repeat("@", 600)})
	}
	md := SummaryMarkdown(util.M{"decision": Failed, "reasons": reasons, "runs": runs,
		"artifacts": util.M{"output_dir": "/out", "result": "/out/ci-result.json"}})
	if len(md) > summaryBytes {
		t.Fatalf("summary is %d bytes", len(md))
	}
	for _, want := range []string{"## AJX: ❌ failed\n", "more reasons are in `ci-result.json`", "more failed checks are in `ci-result.json`",
		"35 more runs are in `ci-result.json`", "### Artifacts"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// A summary that cannot be replaced must not stay behind saying something older.
func TestAFailedSummaryWriteRemovesTheOlderFileAndKeepsTheDecision(t *testing.T) {
	trial := writeTrial(t, 1, oneCheck)
	out := filepath.Join(t.TempDir(), "out")
	run := fakeRun(map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "b-r1": {outcome: "succeeded", teardown: "ok"}}, nil)
	var said []string
	s := New(Options{Trial: trial, Output: out, Say: func(m string) { said = append(said, m) }},
		hooks(0, func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
			// From here on the summary cannot be published: its name is taken by a folder that is not empty.
			os.Remove(filepath.Join(out, SummaryFile))
			os.MkdirAll(filepath.Join(out, SummaryFile, "x"), 0o755)
			return run(ctx, sp, o, lock)
		}))
	if code := s.Run(context.Background()); code != ExitPassed || s.SummaryPath() != "" {
		t.Fatalf("exit %d, summary %q", code, s.SummaryPath())
	}
	if resultPath, _ := s.Paths(); util.ReadMap(resultPath)["decision"] != Passed {
		t.Error("the decision changed")
	}
	if !strings.Contains(strings.Join(said, "\n"), "ci: summary not written: ") {
		t.Errorf("nothing was said: %v", said)
	}
}

func TestSummarySaysWhenTheTargetOrTheCellsWereNarrowed(t *testing.T) {
	trial := writeTrial(t, 2, oneCheck)
	runs := map[string]attempt{"a-r1": {outcome: "succeeded", teardown: "ok"}, "a-r2": {outcome: "failed", teardown: "ok"}}
	half := 0.5
	s := New(Options{Trial: trial, Output: filepath.Join(t.TempDir(), "out"), MinSuccessRate: &half, Cells: []string{"a"}}, hooks(0, fakeRun(runs, nil)))
	if code := s.Run(context.Background()); code != ExitPassed {
		t.Fatalf("exit %d", code)
	}
	md := SummaryMarkdown(s.Result())
	if !strings.Contains(md, "1 of 2 runs passed") || !strings.Contains(md, "target for `a`: 0.5 of its runs") || !strings.Contains(md, "only cells a") {
		t.Errorf("head:\n%s", strings.SplitN(md, "###", 2)[0])
	}
}

// A command of ajx's own can be copied out of the summary; what others wrote stays text.
func TestSummaryKeepsAjxCommandsWhole(t *testing.T) {
	const command = "`ajx run a/t.toml --output '/x y/out' --runs a-r1 --stages teardown,render`"
	got := mdMessage("a-r1: cleanup is failed: @me. `ajx ci` does not repeat it: " + command)
	if !strings.HasSuffix(got, " "+command) || strings.Contains(got, "@me") {
		t.Error(got)
	}
	if text := strings.Repeat("a ", 400) + "#1"; mdMessage(text) != mdText(text, 2*summaryText) {
		t.Error("a message without a command changed")
	}
}
