package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

const deadWorkerTrial = `[trial]
id = "t"
product = "orders-cli"
workspace_root = %q
output_dir = "out"
timeout_seconds = %d

[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"

[[verify]]
name = "still there"
run = "test -s orders.json"

[reporter]
harness = "console-demo"

[adapters.sh1]
execute = ["/bin/sh", "-c", %q]

[[cells]]
id = "a"
harness = "sh1"
`

// TestParityDeadWorkerIsNotSucceeded: the check already holds on the starting
// files. No surface of either CLI calls the run succeeded when its worker
// exited with an error, was killed or hit the time limit, also not for a
// folder that an older ajx made.
func TestParityDeadWorkerIsNotSucceeded(t *testing.T) {
	for _, c := range []struct {
		what, worker, problem string
		limit                 int
	}{
		{"exits at once", "echo unknown model >&2; exit 1", "the worker exited with an error (exit 1)", 60},
		{"fails after work", "echo x > made.txt; exit 3", "the worker exited with an error (exit 3)", 60},
		{"killed", "kill -9 $$", "the worker was ended by signal 9", 60},
		{"time limit", "sleep 30", "the worker reached the time limit", 1},
		{"ends well", "true", "", 60},
	} {
		t.Run(c.what, func(t *testing.T) {
			outcome, badge := "worker_failed", "Not verified: the worker failed"
			if c.problem == "" {
				outcome, badge = "succeeded", "Verified success"
			}
			for _, impl := range []string{"py", "go"} {
				base := t.TempDir()
				dir := filepath.Join(base, "trial")
				copyTree(t, example("console-demo"), dir)
				trial, run := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out", "runs", "a-r1")
				text := fmt.Sprintf(deadWorkerTrial, filepath.Join(realpath(base), "ws"), c.limit, c.worker)
				if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				first := runCLI(t, impl, base, "run", trial, "--no-synthesis")
				for _, name := range []string{"verify.json", "run.json"} {
					saved := util.ReadMap(filepath.Join(run, name))
					if got := util.Or(saved["task_outcome_verified"], saved["outcome"]); got != outcome {
						t.Errorf("%s: %s says %v, want %s\n%s", impl, name, got, outcome, first.stdout)
					}
				}
				verify := util.ReadMap(filepath.Join(run, "verify.json"))
				if util.Int(verify["passed"], -1) != 1 || util.S(verify["worker_problem"]) != c.problem {
					t.Errorf("%s: verify.json lost the check's own result or the reason: %v", impl, verify)
				}
				for _, page := range []string{filepath.Join(run, "report.html"), filepath.Join(dir, "out", "index.html")} {
					html, _ := os.ReadFile(page)
					if !strings.Contains(string(html), badge) || (c.problem != "" && (strings.Contains(string(html), "Verified success") || !strings.Contains(string(html), c.problem))) {
						t.Errorf("%s: %s does not say %q and why", impl, filepath.Base(page), badge)
					}
				}
				// what an ajx before this rule saved
				for name, key := range map[string]string{"verify.json": "outcome", "run.json": "task_outcome_verified"} {
					saved := util.ReadMap(filepath.Join(run, name))
					saved[key] = "succeeded"
					delete(saved, "worker_problem")
					if err := util.WriteJSON(filepath.Join(run, name), saved); err != nil {
						t.Fatal(err)
					}
				}
				rp, rg := runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
				same(t, impl+" folder: status", rp, rg, marks("TRIAL", dir))
				if !strings.Contains(rg.stdout, outcome) || !strings.Contains(rg.stdout, c.problem) {
					t.Errorf("%s folder: status does not say %s and why\n%s", impl, outcome, rg.stdout)
				}
				old := map[string][]byte{}
				for _, name := range []string{"run.json", "digest.md"} {
					data, _ := os.ReadFile(filepath.Join(run, name))
					old[name] = []byte(strings.ReplaceAll(string(data), "-> worker_failed", "-> succeeded"))
				}
				for _, use := range [][]string{{"py", "report"}, {"go", "report"}, {"py", "run"}, {"go", "run"}, {"py", "export"}, {"go", "export"}} {
					reader, command := use[0], use[1]
					for name, data := range old {
						if err := os.WriteFile(filepath.Join(run, name), data, 0o644); err != nil {
							t.Fatal(err)
						}
					}
					if c.problem != "" { // old pages
						for _, name := range []string{"report.html", "asks.md"} {
							os.WriteFile(filepath.Join(run, name), []byte("Verified success\n"), 0o644)
						}
					}
					if command == "export" {
						dest := filepath.Join(base, "shared-"+reader)
						if c.problem != "" { // a page that cannot be written: refused, and tried again next time
							os.Remove(filepath.Join(run, "report.html"))
							os.Mkdir(filepath.Join(run, "report.html"), 0o755)
							if r := runCLI(t, reader, base, "export", trial, "--run", "a-r1", "--dest", dest); r.code != 1 || !strings.Contains(r.stderr, "could not be rendered again") {
								t.Errorf("%s: export of a page it could not correct: %d\n%s", reader, r.code, r.stderr)
							}
							os.Remove(filepath.Join(run, "report.html"))
						}
						if r := runCLI(t, reader, base, "export", trial, "--run", "a-r1", "--dest", dest); r.code != 0 {
							t.Fatalf("export: %d\n%s", r.code, r.stderr)
						}
						html, _ := os.ReadFile(filepath.Join(dest, "report.html"))
						if c.problem != "" && (strings.Contains(string(html), "Verified success") || !strings.Contains(string(html), badge)) {
							t.Errorf("%s folder: %s shares a report that says Verified success", impl, reader)
						}
						continue
					}
					runCLI(t, reader, base, command, trial, "--no-synthesis")
					if command == "report" {
						runCLI(t, reader, base, command, trial, "--no-synthesis") // the second one keeps the correction
					}
					rows := util.Maps(util.ReadMap(filepath.Join(dir, "out", "matrix.json"))["runs"])
					if len(rows) != 1 || rows[0]["verified"] != outcome || util.S(rows[0]["worker_problem"]) != c.problem {
						t.Errorf("%s folder: the matrix of %s reads it as %v", impl, reader, rows)
					}
					html, _ := os.ReadFile(filepath.Join(run, "report.html"))
					asks, _ := os.ReadFile(filepath.Join(run, "asks.md"))
					if !strings.Contains(string(html), badge) || !strings.Contains(string(asks), "verified outcome: **"+outcome+"**") ||
						(c.problem != "" && (strings.Contains(string(html), "Verified success") || strings.Contains(string(html), "succeeded"))) {
						t.Errorf("%s folder: the run's pages written by %s do not say %s", impl, reader, outcome)
					}
				}
			}
		})
	}
}
