package parity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityACheckWhoseProgramIsNotThere: the verdict stays, and every place
// that shows it says that the check did not find its program. Before the start
// validate and doctor name the program, and a command that hides a failure.
func TestParityACheckWhoseProgramIsNotThere(t *testing.T) {
	const doubt = "1 check(s) did not find a program they need"
	for _, c := range []struct{ check, outcome string }{{"gone-tool -q", "failed"}, {"! gone-tool -q", "succeeded"}} {
		for _, impl := range []string{"py", "go"} {
			base, trial, run := verdictFolder(t, "true", c.check, "good", 60)
			runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "a")
			for _, reader := range []string{"py", "go"} {
				if headline, row := since(t, reader, base, trial); !strings.Contains(headline, "a-r1: "+c.outcome+" ("+doubt+")") || row["verified_doubt"] != doubt {
					t.Errorf("%s, %s run, %s since: %s %v", c.check, impl, reader, headline, row)
				}
			}
			rp, rg := runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
			same(t, c.check+": status", rp, rg, nil)
			for what, text := range map[string]string{"status": rg.stdout, "results": runCLI(t, "go", base, "results", trial).stdout,
				"compare": runCLI(t, "go", base, "compare", run, filepath.Join(root, "docs", "example-report", "runs", "baseline-codex-r1")).stdout} {
				if !strings.Contains(text, doubt) && !strings.Contains(text, "a program that this check needs was not found") && !strings.Contains(text, "a program was not found") {
					t.Errorf("%s, %s run: %s says nothing of the program\n%s", c.check, impl, what, text)
				}
			}
			for _, name := range []string{"report.html", "asks.md", "run.json", "digest.md", "../../index.html", "../../matrix.md"} {
				if data, _ := os.ReadFile(filepath.Join(run, name)); !strings.Contains(string(data), doubt) && !strings.Contains(string(data), "a program that this check needs was not found") {
					t.Errorf("%s, %s run: %s says nothing of the program", c.check, impl, name)
				}
			}
		}
	}
	base, trial, _ := verdictFolder(t, "true", "test -f a\ngone-tool | tail -5", "good", 60)
	data, _ := os.ReadFile(trial)
	os.WriteFile(trial, []byte(strings.Replace(string(data), "run = \"true\"", "run = \"rm-tool a; rm-tool b\"", 1)+"[[setup]]\nrun = \"make-tool a; make-tool b\"\n"), 0o644)
	for _, command := range []string{"validate", "doctor"} {
		rp, rg := runCLI(t, "py", base, command, trial), runCLI(t, "go", base, command, trial)
		for _, want := range []string{"the check 'outcome' can pass when 'test -f a' fails", "[[setup]] 1 counts as done when 'make-tool a; make-tool b' fails",
			"[[teardown]] 1 counts as done when 'rm-tool a; rm-tool b' fails", "the check 'outcome' starts gone-tool"} {
			line := func(text string) string {
				for _, l := range strings.Split(text, "\n") {
					if strings.Contains(l, want) {
						return strings.TrimSpace(l)
					}
				}
				return ""
			}
			if p, g := line(rp.stdout), line(rg.stdout); p == "" || p != g {
				t.Errorf("%s: %q\npy: %q\ngo: %q\n%s", command, want, p, g, rg.stdout)
			}
		}
	}
}
