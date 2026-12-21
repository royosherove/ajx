package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// taskWarningTexts returns the task warnings of `validate --json`.
func taskWarningTexts(t *testing.T, trial string) []string {
	t.Helper()
	code, out, errText := run(t, "validate", trial, "--json")
	if code != 0 {
		t.Fatalf("validate: %d %s %s", code, out, errText)
	}
	var texts []string
	for _, w := range util.Maps(decode(t, out)["warnings"]) {
		if text := util.S(w["text"]); strings.HasPrefix(text, "task prompt ") {
			if w["cell"] != nil {
				t.Fatalf("a task warning belongs to no cell: %v", w)
			}
			texts = append(texts, text)
		}
	}
	return texts
}

func TestValidateWarnsOnUnfilledTask(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input", "--check", "test -s version.txt"); code != 0 {
		t.Fatal(errText)
	}
	trial, prompt := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "task-prompt.md")
	scaffold, err := os.ReadFile(prompt)
	if err != nil {
		t.Fatal(err)
	}
	block := taskPlaceholderLines()
	if len(block) < 2 || !strings.HasPrefix(block[0], "<") || !strings.HasSuffix(block[len(block)-1], ">") {
		t.Fatalf("the placeholder block is not read from the scaffold: %q", block)
	}
	real := "I want to try Demo.\n\nInstall it from the README and print its version.\n"
	for _, tc := range []struct {
		name, text, want string
	}{
		{"untouched scaffold", string(scaffold), "placeholder"},
		{"placeholder line left among real text", real + block[1] + "\nAlso clean up.\n", "placeholder"},
		{"indented placeholder line", real + "   " + block[0] + "  \r\n", "placeholder"},
		{"real task", real, ""},
		{"real task quoting similar words", real + "Describe the real outcome you want in a <placeholder> file.\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(prompt, []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			got := taskWarningTexts(t, trial)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("a real task got a warning: %q", got)
				}
				return
			}
			// The warning names the resolved file (a temporary folder can sit behind a link).
			named, err := filepath.EvalSymlinks(prompt)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) || !strings.Contains(got[0], " "+named+" ") {
				t.Fatalf("want one %q warning naming %s, got %q", tc.want, named, got)
			}
			code, text, _ := run(t, "validate", trial)
			if code != 0 || strings.Count(text, "WARNING "+got[0]+"\n") != 1 {
				t.Fatalf("text output must carry the same warning once and still exit 0: %d\n%s", code, text)
			}
			code, plan, diagnostic := run(t, "run", trial, "--dry-run")
			if code != 0 || strings.Count(diagnostic, "WARNING "+got[0]+"\n") != 1 || !strings.HasPrefix(plan, "{") {
				t.Fatalf("dry run must warn on stderr and keep the plan on stdout: %d\n%s\n%s", code, plan, diagnostic)
			}
			code, plan, _ = run(t, "run", trial, "--dry-run", "--json")
			warnings := util.Maps(decode(t, plan)["warnings"])
			if code != 0 || len(warnings) != 1 || warnings[0]["text"] != got[0] || warnings[0]["cell"] != nil {
				t.Fatalf("dry run --json must carry the warning: %d %s", code, plan)
			}
		})
	}
}

// An empty task is refused when the trial loads, before any warning.
func TestValidateStillRefusesEmptyTask(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input"); code != 0 {
		t.Fatal(errText)
	}
	for _, text := range []string{"", " \n\t\r\n\n"} {
		if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"validate", dir, "--json"}, {"run", dir, "--dry-run", "--json"}} {
			code, out, _ := run(t, args...)
			if code != 2 || !strings.Contains(util.S(util.Get(decode(t, out), "error", "message")), "task prompt is empty") {
				t.Fatalf("%v with task %q: %d %s", args, text, code, out)
			}
		}
	}
}

func TestValidateAcceptsTaskGivenToInit(t *testing.T) {
	offline(t)
	base := t.TempDir()
	source := filepath.Join(base, "source.md")
	if err := os.WriteFile(source, []byte("Install the tool and print its version.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"task":      {"--task", "Install the tool and print its version."},
		"task-file": {"--task-file", source},
	} {
		dir := filepath.Join(base, name)
		if code, _, errText := run(t, append([]string{"init", dir, "--product", "Demo", "--no-input", "--check", "test -s version.txt"}, args...)...); code != 0 {
			t.Fatal(errText)
		}
		trial := filepath.Join(dir, "trial.toml")
		if got := taskWarningTexts(t, trial); len(got) != 0 {
			t.Fatalf("--%s: a given task got a warning: %q", name, got)
		}
		code, plan, diagnostic := run(t, "run", trial, "--dry-run", "--json")
		if code != 0 || len(util.List(decode(t, plan)["warnings"])) != 0 || strings.Contains(diagnostic, "WARNING") {
			t.Fatalf("--%s: dry run warned: %d %s %s", name, code, plan, diagnostic)
		}
	}
}

// Cleanup reads the prompt copy saved in the output folder, which must stay
// as it was planned: a cleanup-only dry run never asks for it to be edited.
func TestCleanupOnlyDryRunHasNoTaskWarning(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input"); code != 0 {
		t.Fatal(errText)
	}
	code, plan, diagnostic := run(t, "run", dir, "--dry-run", "--json")
	doc := decode(t, plan)
	if code != 0 || !strings.Contains(plan, "task prompt still holds the placeholder text") {
		t.Fatalf("the planning dry run warns: %d %s %s", code, plan, diagnostic)
	}
	attempt := filepath.Join(filepath.Dir(util.S(util.Get(doc, "plan", "trial_file"))), "ajx-reports", "Demo", "trial", "runs",
		util.S(util.List(util.Get(doc, "plan", "order"))[0]))
	if err := os.MkdirAll(attempt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attempt, "state.json"), []byte(`{"stages":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("Install it and print its version.\n"), 0o644); err != nil {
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
