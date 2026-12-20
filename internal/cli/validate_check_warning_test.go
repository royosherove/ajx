package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// warningTexts returns the trial-wide warnings of `validate --json` that
// start with prefix.
func warningTexts(t *testing.T, trial, prefix string) []string {
	t.Helper()
	code, out, errText := run(t, "validate", trial, "--json")
	if code != 0 {
		t.Fatalf("validate: %d %s %s", code, out, errText)
	}
	var texts []string
	for _, w := range util.Maps(decode(t, out)["warnings"]) {
		if text := util.S(w["text"]); strings.HasPrefix(text, prefix) {
			if w["cell"] != nil {
				t.Fatalf("a trial-wide warning belongs to no cell: %v", w)
			}
			texts = append(texts, text)
		}
	}
	return texts
}

const noCheckPrefix = "the trial has no success check"

// A trial with no [[verify]] check can never show that the task was done:
// validate and the dry run say so, and still exit 0.
func TestValidateWarnsOnNoSuccessCheck(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--task", "Install Demo and print its version."); code != 0 {
		t.Fatal(errText)
	}
	trial := filepath.Join(dir, "trial.toml")
	// The warning names the resolved file (a temporary folder can sit behind a link).
	named, err := filepath.EvalSymlinks(trial)
	if err != nil {
		t.Fatal(err)
	}
	got := warningTexts(t, trial, noCheckPrefix)
	if len(got) != 1 || !strings.Contains(got[0], "ajx ci can never end passed") || strings.Contains(got[0], "inconclusive") || !strings.HasSuffix(got[0], "add a [[verify]] check of the requested outcome to "+named) {
		t.Fatalf("want one warning that names the fix in %s, got %q", named, got)
	}
	code, text, _ := run(t, "validate", trial)
	if code != 0 || strings.Count(text, "WARNING "+got[0]+"\n") != 1 || strings.Count(text, noCheckPrefix) != 1 {
		t.Fatalf("text output must carry the same warning once and still exit 0: %d\n%s", code, text)
	}
	code, plan, diagnostic := run(t, "run", trial, "--dry-run")
	if code != 0 || strings.Count(diagnostic, "WARNING "+got[0]+"\n") != 1 || !strings.HasPrefix(plan, "{") || strings.Contains(plan, noCheckPrefix) {
		t.Fatalf("dry run must warn on stderr and keep the plan on stdout: %d\n%s\n%s", code, plan, diagnostic)
	}
	code, plan, _ = run(t, "run", trial, "--dry-run", "--json")
	warnings := util.Maps(decode(t, plan)["warnings"])
	if code != 0 || len(warnings) != 1 || warnings[0]["text"] != got[0] || warnings[0]["cell"] != nil {
		t.Fatalf("dry run --json must carry the warning: %d %s", code, plan)
	}

	// One check is enough: the warning goes everywhere.
	file, err := os.ReadFile(trial)
	if err != nil {
		t.Fatal(err)
	}
	withCheck := string(file) + "\n[[verify]]\nname = \"version file\"\nrun = \"test -s version.txt\"\n"
	if err := os.WriteFile(trial, []byte(withCheck), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := warningTexts(t, trial, noCheckPrefix); len(got) != 0 {
		t.Fatalf("a trial with a check got the warning: %q", got)
	}
	for _, args := range [][]string{{"validate", trial}, {"run", trial, "--dry-run"}, {"run", trial, "--dry-run", "--json"}} {
		code, out, diagnostic := run(t, args...)
		if code != 0 || strings.Contains(out+diagnostic, noCheckPrefix) {
			t.Fatalf("%v on a trial with a check: %d\n%s\n%s", args, code, out, diagnostic)
		}
	}
}

// Cleanup acts on the plan saved in the output folder; the trial file must
// stay as it was planned, so a cleanup-only dry run does not ask for a check.
func TestCleanupOnlyDryRunHasNoCheckWarning(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--task", "Install Demo and print its version."); code != 0 {
		t.Fatal(errText)
	}
	code, plan, diagnostic := run(t, "run", dir, "--dry-run", "--json")
	doc := decode(t, plan)
	if code != 0 || len(util.List(doc["warnings"])) != 1 {
		t.Fatalf("the planning dry run warns once: %d %s %s", code, plan, diagnostic)
	}
	attempt := filepath.Join(filepath.Dir(util.S(util.Get(doc, "plan", "trial_file"))), "ajx-reports", "Demo", "trial", "runs",
		util.S(util.List(util.Get(doc, "plan", "order"))[0]))
	if err := os.MkdirAll(attempt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attempt, "state.json"), []byte(`{"stages":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, plan, diagnostic = run(t, "run", dir, "--stages", "teardown", "--dry-run")
	if code != 0 || strings.Contains(diagnostic, "WARNING") || !strings.Contains(plan, "{") {
		t.Fatalf("cleanup-only dry run: %d\n%s\n%s", code, plan, diagnostic)
	}
	code, plan, _ = run(t, "run", dir, "--stages", "teardown", "--dry-run", "--json")
	if code != 0 || len(util.List(decode(t, plan)["warnings"])) != 0 {
		t.Fatalf("cleanup-only dry run --json: %d %s", code, plan)
	}
}
