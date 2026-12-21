package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
	"github.com/royosherove/ajx/internal/wizard"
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

const neverFailsMark = ", so it cannot show whether the task succeeded; check the outcome instead"

// trialWith writes a trial with the given [[verify]] blocks and returns its file.
func trialWith(t *testing.T, verify string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--task", "Install Demo and print its version."); code != 0 {
		t.Fatal(errText)
	}
	trial := filepath.Join(dir, "trial.toml")
	file, err := os.ReadFile(trial)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trial, []byte(string(file)+"\n"+verify), 0o644); err != nil {
		t.Fatal(err)
	}
	return trial
}

// A check that can never fail gets one warning from the same rule in
// init --json, validate (text and --json) and the dry run.
func TestCheckThatNeverFailsWarnsEverywhere(t *testing.T) {
	offline(t)
	for _, check := range []string{"true", ":", "exit 0", "/bin/true", "  true  ", " exit 0 "} {
		t.Run(check, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "trial")
			code, out, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--task", "Install Demo.", "--check", check, "--json")
			doc := decode(t, out)
			warnings := util.Maps(doc["warnings"])
			if code != 0 || len(warnings) != 1 || warnings[0]["cell"] != nil || !strings.Contains(util.S(warnings[0]["text"]), neverFailsMark) {
				t.Fatalf("init --json must carry one warning: %d %s", code, out)
			}
			want := util.S(warnings[0]["text"])
			if !strings.HasPrefix(want, "the check "+spec.Repr(strings.TrimSpace(check))+" always passes") {
				t.Fatalf("the warning must name the check: %s", want)
			}
			if strings.Count(errText, "note: "+want+"\n") != 1 {
				t.Fatalf("init keeps its note on stderr: %s", errText)
			}
			trial := util.S(doc["trial_file"])
			if got := warningTexts(t, trial, "the check "); len(got) != 1 || got[0] != want {
				t.Fatalf("validate --json: want %q, got %q", want, got)
			}
			code, text, _ := run(t, "validate", trial)
			if code != 0 || strings.Count(text, "WARNING "+want+"\n") != 1 {
				t.Fatalf("validate text: %d\n%s", code, text)
			}
			code, plan, diagnostic := run(t, "run", trial, "--dry-run")
			if code != 0 || strings.Count(diagnostic, "WARNING "+want+"\n") != 1 || !strings.HasPrefix(plan, "{") {
				t.Fatalf("dry run: %d\n%s\n%s", code, plan, diagnostic)
			}
			code, plan, _ = run(t, "run", trial, "--dry-run", "--json")
			dry := util.Maps(decode(t, plan)["warnings"])
			if code != 0 || len(dry) != 1 || dry[0]["text"] != want || dry[0]["cell"] != nil {
				t.Fatalf("dry run --json: %d %s", code, plan)
			}
		})
	}
}

// The same checks written by hand in a [[verify]] block, and the ones that
// only look alike.
func TestHandWrittenCheckThatNeverFails(t *testing.T) {
	offline(t)
	for _, tc := range []struct {
		name, verify string
		want         int
	}{
		{"true", "[[verify]]\nrun = \"true\"\n", 1},
		{"colon", "[[verify]]\nname = \"done\"\nrun = \":\"\n", 1},
		{"exit 0", "[[verify]]\nrun = \"exit 0\"\n", 1},
		{"/bin/true", "[[verify]]\ntype = \"shell\"\nrun = \"/bin/true\"\n", 1},
		{"spaces around", "[[verify]]\nrun = \"   true \\t\"\n", 1},
		{"two of them", "[[verify]]\nrun = \"true\"\n[[verify]]\nrun = \":\"\n", 2},
		{"one of two", "[[verify]]\nrun = \"true\"\n[[verify]]\nrun = \"test -s version.txt\"\n", 1},
		{"real check", "[[verify]]\nrun = \"test -s version.txt\"\n", 0},
		{"true that must fail", "[[verify]]\nrun = \"true\"\nexpect_exit = 1\n", 0},
		{"echo with an output pattern", "[[verify]]\nrun = \"echo ok\"\nexpect_stdout = \"ok\"\n", 0},
		{"file check", "[[verify]]\ntype = \"file_exists\"\npath = \"true\"\n", 0},
		{"true then a real test", "[[verify]]\nrun = \"true && test -s version.txt\"\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trial := trialWith(t, tc.verify)
			if got := warningTexts(t, trial, "the check "); len(got) != tc.want {
				t.Fatalf("want %d warning(s), got %q", tc.want, got)
			}
			code, _, diagnostic := run(t, "run", trial, "--dry-run")
			if code != 0 || strings.Count(diagnostic, neverFailsMark) != tc.want {
				t.Fatalf("dry run: %d %s", code, diagnostic)
			}
		})
	}
}

// The checks `ajx init` writes for its three templates are real ones.
func TestTemplateChecksGetNoWarning(t *testing.T) {
	offline(t)
	for _, name := range wizard.TemplateNames() {
		dir := filepath.Join(t.TempDir(), name)
		code, out, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--template", name, "--json")
		doc := decode(t, out)
		if code != 0 || len(util.List(doc["warnings"])) != 0 || strings.Contains(errText, neverFailsMark) {
			t.Fatalf("%s: init warned: %d %s %s", name, code, out, errText)
		}
		if got := warningTexts(t, util.S(doc["trial_file"]), "the check "); len(got) != 0 {
			t.Fatalf("%s: validate warned: %q", name, got)
		}
	}
}
