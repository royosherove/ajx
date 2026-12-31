package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// Fault H1015: words that a person cut out of the pages were back in the copy, as the export made the pages anew first.
func TestExportCopiesAChangedPageAsItIs(t *testing.T) {
	offline(t)
	out := filepath.Join(t.TempDir(), "matrix")
	copyTree(t, filepath.Join(repoRoot(t), "docs", "example-report"), out)
	at := filepath.Join(out, "runs", "baseline-codex-r1")
	record := util.ReadMap(filepath.Join(at, "run.json"))
	delete(record, "example")
	if err := util.WriteJSON(filepath.Join(at, "run.json"), record); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(at, "report.html")
	data, _ := os.ReadFile(page)
	const words = "Make the quick-start export command executable"
	if !strings.Contains(string(data), words) {
		t.Fatal("the example has other asks now")
	}
	cut := strings.ReplaceAll(string(data), words, "[cut]")
	if err := os.WriteFile(page, []byte(cut), 0o644); err != nil {
		t.Fatal(err)
	}
	code, text, errText := run(t, "export", out, "--run", "baseline-codex-r1", "--json")
	copied, _ := os.ReadFile(filepath.Join(out, "share", "baseline-codex-r1", "report.html"))
	now, _ := os.ReadFile(page)
	if code != 0 || strings.Contains(string(copied), words) || !strings.Contains(string(copied), "[cut]") || string(now) != cut {
		t.Fatalf("export: %d %s %s", code, text, errText)
	}
	if said := strings.Join(util.Strings(decode(t, text)["warnings"]), " "); !strings.Contains(said, "report.html") || !strings.Contains(said, "copied as they are in "+at) {
		t.Fatal(said)
	}
	verify := util.ReadMap(filepath.Join(at, "verify.json"))
	was := verify["outcome"]
	for _, outcome := range []any{"partial", was} { // a page with an older verdict is not handed on
		verify["outcome"] = outcome
		if err := util.WriteJSON(filepath.Join(at, "verify.json"), verify); err != nil {
			t.Fatal(err)
		}
		if code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--force"); (code == 0) != (outcome == was) ||
			strings.Contains(errText, "show an older verdict") != (outcome != was) {
			t.Fatal(outcome, code, errText)
		}
	}
	shown := record["task_outcome_verified"]
	for _, verdict := range []any{nil, shown} { // no verdict on record: nobody can tell what the pages show
		record["task_outcome_verified"] = verdict
		if err := util.WriteJSON(filepath.Join(at, "run.json"), record); err != nil {
			t.Fatal(err)
		}
		if code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--force"); (code == 0) != (verdict == shown) || strings.Contains(errText, "show a verdict that is not on record in run.json") != (verdict != shown) {
			t.Fatal(verdict, code, errText)
		}
	}
	if err := os.Remove(page); err != nil {
		t.Fatal(err)
	}
	code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--force")
	if _, err := os.Lstat(page); code != 1 || err == nil || !strings.Contains(errText, "cannot export without report.html") {
		t.Fatalf("a deleted page: %d %s", code, errText)
	}
	if err := os.WriteFile(filepath.Join(at, "asks.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--ask", "ASK-001", "--format", "issue"); code != 0 ||
		!strings.Contains(errText, "ASK-001-issue.md is made from asks.json and telemetry.execute.json: what you took out of asks.md can be in it") {
		t.Fatal(code, errText)
	}
}
