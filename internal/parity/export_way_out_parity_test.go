package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The export of a changed page with an older verdict names a command. Typed as it is printed, it makes the pages of that attempt anew and of
// no other, for a person can have taken a secret out of those too, and it calls no agent. An attempt without pages is told what is missing.
func TestParityExportNamesAWayOutForOneAttempt(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		t.Run(impl, func(t *testing.T) {
			base := realpath(t.TempDir())
			dir := filepath.Join(base, "trial")
			copyTree(t, example("console-demo"), dir)
			trial, out, starts := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out"), filepath.Join(base, "starts")
			text := strings.Replace(fmt.Sprintf(deadWorkerTrial, filepath.Join(base, "ws"), 60, "echo x >> '"+starts+"'"), "[trial]\n", "[trial]\nrepetitions = 2\n", 1)
			if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			export := func() result {
				return runCLI(t, impl, base, "export", trial, "--run", "a-r1", "--dest", filepath.Join(base, "copy"), "--force")
			}
			runCLI(t, impl, base, "run", trial, "--stages", "prepare,execute,verify")
			if r := export(); r.code != 1 || !strings.Contains(r.stderr, "cannot export without report.html") || !strings.Contains(r.stderr, "ajx run <trial> --runs a-r1") ||
				strings.Contains(r.stderr, "older verdict") {
				t.Fatalf("no pages yet: %d %s", r.code, r.stderr)
			}
			runCLI(t, impl, base, "run", trial, "--no-synthesis") // the simulated reporter cannot tell this worker's journey: exit 1, and the pages are there
			for _, id := range []string{"a-r1", "a-r2"} {
				for _, name := range []string{"report.html", "pretty-journey.html", "asks.md"} {
					page := filepath.Join(out, "runs", id, name)
					data, _ := os.ReadFile(page)
					if err := os.WriteFile(page, []byte(strings.ReplaceAll(string(data), "orders-cli", "[cut]")), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			at := filepath.Join(out, "runs", "a-r1", "verify.json")
			verify := util.ReadMap(at)
			verify["outcome"] = "failed"
			if err := util.WriteJSON(at, verify); err != nil {
				t.Fatal(err)
			}
			saved := filepath.Join(out, "task-prompt.md") // as a formatter leaves it: it stops nothing, and is kept
			prompt, _ := os.ReadFile(saved)
			if err := os.WriteFile(saved, append([]byte("\r\n"), prompt...), 0o644); err != nil {
				t.Fatal(err)
			}
			files := func() string { // all of the other attempt, and what each call printed
				var all strings.Builder
				other, _ := filepath.Glob(filepath.Join(out, "runs", "a-r2", "*"))
				printed, _ := filepath.Glob(filepath.Join(out, "runs", "a-r1", "*.raw.jsonl"))
				calls, _ := filepath.Glob(filepath.Join(out, "synthesis", "*"))
				for _, path := range append(append(append(other, printed...), calls...), starts) {
					data, _ := os.ReadFile(path)
					all.WriteString(path + " " + util.Sha256Bytes(data) + "\n")
				}
				return all.String()
			}
			before, r := files(), export()
			command := regexp.MustCompile("`ajx (run <trial> [^`]*)`").FindStringSubmatch(r.stderr)
			if r.code != 1 || command == nil || !strings.Contains(r.stderr, "what you took out could be in them again") {
				t.Fatalf("export: %d %s", r.code, r.stderr)
			}
			if r := runCLI(t, impl, base, strings.Fields(strings.Replace(command[1], "<trial>", trial, 1))...); r.code != 0 && r.code != 1 {
				t.Fatalf("%s: %d %s %s", command[1], r.code, r.stdout, r.stderr)
			}
			if after := files(); after != before {
				t.Fatalf("the way out touched more than its attempt, or called an agent:\n%s\n%s", before, after)
			}
			if r := export(); r.code != 0 {
				t.Fatalf("export after the way out: %d %s", r.code, r.stderr)
			}
			if page, _ := os.ReadFile(filepath.Join(base, "copy", "report.html")); strings.Contains(string(page), "Verified success") {
				t.Fatal("the old verdict was handed on")
			}
			runCLI(t, impl, base, "run", trial, "--no-synthesis")
			kept, _ := os.ReadFile(filepath.Join(out, "task-prompt.earlier.md"))
			if now, _ := os.ReadFile(saved); string(now) != string(prompt) || string(kept) != "\r\n"+string(prompt) {
				t.Fatalf("the saved prompt: %q, kept %q", now, kept)
			}
		})
	}
}
