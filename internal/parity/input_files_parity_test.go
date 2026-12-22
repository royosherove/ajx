package parity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityChangedInputFiles: a file that a check can read changes after the
// attempts were made. Neither CLI gives the old verdict as today's, whichever
// one made the attempts, and both say it with the same words.
func TestParityChangedInputFiles(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		// The worker is a command that cannot tell its story, so a run ends with exit code 1.
		base, trial, original, dirs := rerunFolder(t, first, "[trial]\n", "[env]\nFLAG = \"yes\"\n[adapters.sh1]\nversion = [\"true\"]\n"+
			"execute = [\"/bin/sh\", \"-c\", \"echo one > f\"]\n[trial]\n", "id = \"demo\"\nharness = \"console-demo\"", "id = \"demo\"\nharness = \"sh1\"")
		dir := filepath.Dir(trial)
		out := filepath.Join(dir, "out")
		write := func(name, text string) {
			t.Helper()
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		expected, err := os.ReadFile(filepath.Join(dir, "expected.csv"))
		if err != nil {
			t.Fatal(err)
		}
		before := evidence(t, out)
		for _, c := range []struct {
			name         string
			change, back func()
		}{
			{"expected.csv (changed)", func() { write("expected.csv", "NEVER\n") }, func() { write("expected.csv", string(expected)) }},
			{"expected.csv (gone)", func() { os.Remove(filepath.Join(dir, "expected.csv")) }, func() { write("expected.csv", string(expected)) }},
			{"expected.csv (changed)", func() { os.Chmod(filepath.Join(dir, "expected.csv"), 0o755) }, func() { os.Chmod(filepath.Join(dir, "expected.csv"), 0o644) }},
			{"fixture/more/case.json (new)", func() { write("fixture/more/case.json", "{}") }, func() { os.RemoveAll(filepath.Join(dir, "fixture", "more")) }},
			{"the worker's command ([adapters]) of demo (changed)", func() {
				write("trial.toml", strings.Replace(original, "echo one", "echo TWO", 1))
			}, func() { write("trial.toml", original) }},
			{"[runner] of demo (changed)", func() {
				write("trial.toml", "[runner]\ntype = \"docker\"\nimage = \"a:3\"\n"+original)
			}, func() { write("trial.toml", original) }},
			{"limits timeout_seconds: 60 -> 61", func() {
				write("trial.toml", strings.Replace(original, "timeout_seconds = 60", "timeout_seconds = 61", 1))
			}, func() { write("trial.toml", original) }},
			{"the [env] values of demo (changed)", func() { write("trial.toml", strings.Replace(original, "yes", "no", 1)) }, func() { write("trial.toml", original) }},
			{"trial.toml (changed, and the key to compare", func() {
				os.RemoveAll(filepath.Join(dir, ".ajx-console"))
				write("trial.toml", strings.Replace(original, "yes", "no", 1))
			}, func() { write("trial.toml", original) }},
		} {
			c.change()
			for _, args := range [][]string{{"run", trial, "--no-synthesis"}, {"run", trial, "--dry-run"}} {
				py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
				same(t, first+" then "+c.name, py, gov, dirs)
				for which, r := range map[string]result{"python": py, "go": gov} {
					if r.code != 2 || !strings.Contains(r.stderr, c.name) ||
						!strings.Contains(r.stderr, "use a new") {
						t.Errorf("%s then %s: %s %v: %d\n%s\n%s", first, c.name, which, args, r.code, r.stdout, r.stderr)
					}
				}
			}
			for _, input := range []string{trial, out} {
				py, gov := runCLI(t, "py", base, "status", input), runCLI(t, "go", base, "status", input)
				same(t, first+" status after "+c.name, py, gov, dirs)
				if !strings.Contains(gov.stdout, "CHANGED SINCE THESE RUNS: "+c.name) {
					t.Errorf("%s: status after %s:\n%s", first, c.name, gov.stdout)
				}
			}
			if after := evidence(t, out); after != before {
				diff(t, first+" then "+c.name+": the refused runs changed the folder", before, after)
			}
			c.back()
		}
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code == 2 || strings.Contains(r.stdout, "CHANGED") ||
				strings.Contains(r.stdout, "cannot tell") {
				t.Errorf("%s then %s with every file put back: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
		}
		write("notes.md", "a note")
		same(t, first+" status with a new file", runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial), dirs)
		write("expected.csv", "NEVER\n")
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "report", trial, "--no-synthesis"); r.code != 0 || !strings.Contains(r.stderr, "CHANGED SINCE THESE RUNS: expected.csv (changed)") || strings.Count(r.stdout, "\n") != 1 {
				t.Errorf("%s then %s report: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
			for _, page := range []string{"index.html", "matrix.md", "runs/demo-r1/report.html"} {
				if data, _ := os.ReadFile(filepath.Join(out, page)); !strings.Contains(string(data), "Changed since these runs:") {
					t.Errorf("%s then %s report: %s says nothing", first, which, page)
				}
			}
		}
	}
}
