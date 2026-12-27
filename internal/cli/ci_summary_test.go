package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A value under [env] that stays text is said beside the decision, once; a trial without one says nothing new.
func TestCISaysAVariableThatStaysTextBesideTheDecision(t *testing.T) {
	for _, given := range []bool{false, true} {
		offline(t)
		t.Setenv("SHOP_TOKEN", "x")
		trial, _, _ := ciMarkerTrial(t, "\n[[verify]]\nrun = \"test -e out.csv\"\n"+map[bool]string{true: "\n[env]\nSHOP_TOKEN = \"${SHOP_TOKEN}\"\n"}[given])
		code, text, stderr := run(t, "ci", trial, "--output", filepath.Join(t.TempDir(), "ci"), "--no-synthesis")
		_, after, _ := strings.Cut(text, "ci: decision passed\n")
		said := strings.Count(text, "is taken as written")
		if code != 0 || strings.Contains(text, "ci: WARNING") || given != strings.HasPrefix(after, "ci:   env_taken_as_text: cell fake: SHOP_TOKEN in [env] is taken as written") || said != map[bool]int{true: 1}[given] {
			t.Errorf("[env] %v: exit %d, %d times\n%s\n%s", given, code, said, text, stderr)
		}
	}
}

// `ajx ci` writes ci-summary.md in the output folder and appends the same
// text to $GITHUB_STEP_SUMMARY when that is set. It posts nothing itself.
func TestCIWritesAMarkdownSummaryAndAppendsItToTheStepSummary(t *testing.T) {
	offline(t)
	t.Setenv("GITHUB_TOKEN", "must-not-be-read")
	dir := filepath.Join(t.TempDir(), "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	out := filepath.Join(t.TempDir(), "out")
	step := filepath.Join(t.TempDir(), "step-summary.md")
	os.WriteFile(step, []byte("earlier step\n"), 0o644)
	t.Setenv("GITHUB_STEP_SUMMARY", step)
	code, text, stderr := run(t, "ci", dir, "--output", out)
	if code != 0 {
		t.Fatalf("exit=%d\n%s\n%s", code, text, stderr)
	}
	path, _ := filepath.EvalSymlinks(filepath.Join(out, "ci-summary.md")) // ci follows the links once, at its start
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	md := string(data)
	if !strings.HasPrefix(md, "## AJX: ✅ passed\n\n**orders-cli** · trial `console-demo` · 1 of 1 runs passed") ||
		!strings.Contains(md, "| List the valid columns when --columns is missing | `demo-r1` `ASK-001` | `observed_friction` | `E-003, E-004, E-005` |") ||
		!strings.Contains(md, "`runs/demo-r1/report.html`") || strings.Contains(md, "must-not-be-read") {
		t.Errorf("summary:\n%s", md)
	}
	if !strings.Contains(text, "ci: summary "+path+"\n") {
		t.Errorf("stdout does not name the summary:\n%s", text)
	}
	if got, _ := os.ReadFile(step); string(got) != "earlier step\n"+md {
		t.Errorf("step summary:\n%s", got)
	}

	// A refused second evaluation leaves the file alone but still tells the step summary why.
	code, text, _ = run(t, "ci", dir, "--output", out)
	if again, _ := os.ReadFile(path); code != 2 || string(again) != md || strings.Contains(text, "ci: summary ") {
		t.Errorf("refused run: exit=%d\n%s", code, text)
	}
	got, _ := os.ReadFile(step)
	if rest := strings.TrimPrefix(string(got), "earlier step\n"+md); !strings.HasPrefix(rest, "## AJX: ⚠️ inconclusive\n") ||
		!strings.Contains(rest, "`output_not_fresh`") {
		t.Errorf("step summary after refusal:\n%s", rest)
	}

	// A step summary that is one of the evaluation's own files is refused: appending would spoil it.
	out4 := filepath.Join(t.TempDir(), "out4")
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(out4, "ci-result.json"))
	code, text, _ = run(t, "ci", dir, "--output", out4)
	raw, _ := os.ReadFile(filepath.Join(out4, "ci-result.json"))
	if code != 0 || !json.Valid(raw) || !strings.Contains(text, "ci: step summary not written: ") {
		t.Errorf("step summary on the result file: exit=%d valid=%v\n%s", code, json.Valid(raw), text)
	}
	out5 := filepath.Join(t.TempDir(), "out5")
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(out5, "matrix.json"))
	code, text, _ = run(t, "ci", dir, "--output", out5)
	raw, _ = os.ReadFile(filepath.Join(out5, "matrix.json"))
	if code != 0 || !json.Valid(raw) || !strings.Contains(text, "ci: step summary not written: ") {
		t.Errorf("step summary inside the output folder: exit=%d valid=%v\n%s", code, json.Valid(raw), text)
	}

	// A refused invocation must not append into the earlier evaluation's files either.
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(out5, "ci-result.json"))
	before, _ := os.ReadFile(filepath.Join(out5, "ci-result.json"))
	code, text, _ = run(t, "ci", dir, "--output", out5)
	after, _ := os.ReadFile(filepath.Join(out5, "ci-result.json"))
	if code != 2 || string(after) != string(before) || !strings.Contains(text, "ci: step summary not written: ") {
		t.Errorf("refused run with the step summary on the old result: exit=%d changed=%v\n%s", code, string(after) != string(before), text)
	}

	// No step summary file: nothing is created, and an unwritable one is said, not fatal.
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	if code, _, _ = run(t, "ci", dir, "--output", filepath.Join(t.TempDir(), "out2")); code != 0 {
		t.Errorf("without a step summary: exit=%d", code)
	}
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(t.TempDir(), "missing-dir", "step.md"))
	code, text, _ = run(t, "ci", dir, "--output", filepath.Join(t.TempDir(), "out3"))
	if code != 0 || !strings.Contains(text, "ci: step summary not written: ") {
		t.Errorf("unwritable step summary: exit=%d\n%s", code, text)
	}
}
