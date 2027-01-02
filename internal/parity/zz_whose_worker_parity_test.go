package parity

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityEndLeftWorkerEndsOnlyItsOwn: two trial folders changed names, or a new one stands at the old path of a renamed one. The command that ends a left
// worker, typed in a folder or printed for it, ends the worker that was started from that very folder and no other, whichever CLI started it.
func TestParityEndLeftWorkerEndsOnlyItsOwn(t *testing.T) {
	for _, c := range []struct{ first, which, scene string }{
		{"go", "py", "swap"}, {"py", "go", "swap"}, {"go", "go", "swap without reports"}, {"py", "py", "swap without reports"},
		{"py", "go", "new one"}, {"go", "py", "new one"}, {"go", "go", "renamed"}, {"py", "py", "renamed"},
	} {
		t.Run(fmt.Sprint(c), func(t *testing.T) {
			a := printedTrial(t, `echo $$ > HERE/worker.pid; sleep 300`, "true", "true", "")
			root := strings.TrimSuffix(a, "/")
			b, aside := root+"-b/", root+"-aside"
			defer os.RemoveAll(strings.TrimSuffix(b, "/"))
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			clone := func(at string) {
				must(os.MkdirAll(at, 0o755))
				copyTree(t, a+"plugins", at+"plugins")
				for _, name := range []string{"task-prompt.md", "fixture/a.txt"} {
					put(t, at+name, readFile(a+name))
				}
				put(t, at+"trial.toml", strings.ReplaceAll(readFile(a+"trial.toml"), a, at))
			}
			start := func(dir string) int {
				worker := killedCommand(t, dir, append(ajxArgv(c.first), "run", "trial.toml", "--no-synthesis")...)
				t.Cleanup(func() { _ = syscall.Kill(worker, syscall.SIGKILL) })
				if strings.Contains(c.scene, "without reports") {
					must(os.RemoveAll(dir + "own"))
				}
				return worker
			}
			swap := strings.HasPrefix(c.scene, "swap")
			if swap {
				clone(b)
			}
			mine, theirs := start(a), 0
			if swap {
				theirs = start(b)
				must(os.Rename(root, aside))
				must(os.Rename(root+"-b", root))
				must(os.Rename(aside, root+"-b"))
			} else {
				must(os.Rename(root, root+"-b"))
			}
			if c.scene == "new one" {
				old := a
				a = b
				clone(old)
				a = old
			}
			// What stood at a is at b now. At a: another folder, or nothing.
			if strings.Contains(c.scene, "without reports") { // typed anywhere, the reports go to the folder that they are of, and no worker ends
				back := regexp.MustCompile("`ajx put-back ([^`]+)`").FindStringSubmatch(runCLI(t, c.which, b, "status", "trial.toml").stdout)
				if back == nil {
					t.Fatal("no way back is printed")
				}
				r := runCLI(t, c.which, a, "put-back", back[1])
				if r.code != 0 || !here(b+"own/runs/a-r1") || here(a+"own/runs") || syscall.Kill(mine, 0) != nil || syscall.Kill(theirs, 0) != nil {
					t.Fatalf("%d %s", r.code, r.stdout+r.stderr)
				}
				gone(t, b+"own")
			}
			if c.scene != "renamed" {
				said := runCLI(t, c.which, a, "status", "trial.toml")
				if text := said.stdout + said.stderr; strings.Contains(text, " STILL RUNS, with no time limit") && strings.Contains(text, "trial.toml' --end-left-worker --output '"+a) {
					t.Errorf("%s", text)
				}
				r := runCLI(t, c.which, a, "run", "trial.toml", "--end-left-worker")
				if text := r.stdout + r.stderr; !strings.Contains(text, "so ajx does not end it from here") || strings.Contains(text, "nothing to end") || !swap && r.code != 1 {
					t.Errorf("%d %s", r.code, text)
				}
				back := regexp.MustCompile("`ajx put-back ([^`]+)`").FindStringSubmatch(said.stdout)
				if store := theOne.FindStringSubmatch(said.stdout); c.scene == "new one" { // what ajx has is of the first folder: a run would end its worker
					if back != nil || store == nil {
						t.Fatal(said.stdout)
					}
					at := strings.TrimSuffix(strings.Fields(store[1])[3], "/here") + "/reports"
					if r := runCLI(t, c.which, a, "put-back", at); r.code == 0 || !strings.Contains(r.stdout+r.stderr, "nothing was put back") || here(a+"own/runs/a-r1") {
						t.Errorf("%d %s", r.code, r.stdout+r.stderr)
					}
				} else if back != nil { // its own, and its worker was ended now
					token := util.ReadMap(back[1] + "/runs/a-r1/execute.process.json")["token"]
					if r := runCLI(t, c.which, a, "put-back", back[1]); r.code != 0 || token == nil || util.ReadMap(a + "own/runs/a-r1/execute.process.json")["token"] != token {
						t.Errorf("%d %s", r.code, r.stdout+r.stderr)
					}
				} else if c.scene == "swap without reports" {
					t.Error("no way back is printed: this test looks at nothing")
				}
				if syscall.Kill(mine, 0) != nil {
					t.Fatal("the worker of the other folder was ended")
				}
				if theirs != 0 && !ended(theirs) {
					t.Errorf("its own worker still runs: %s", r.stdout+r.stderr)
				}
			}
			args := []string{"run", "trial.toml", "--end-left-worker"}
			if said := runCLI(t, c.which, b, "status", "trial.toml").stdout; strings.Contains(c.scene, "without reports") && !strings.Contains(said, "trial.toml' --end-left-worker (or put") { // the reports count as here
				t.Fatal("no command for its own worker", said)
			}
			r := runCLI(t, c.which, b, args...)
			if !ended(mine) || !strings.Contains(r.stdout, "ended execute of a-r1") {
				t.Errorf("its own worker still runs: %d %s", r.code, r.stdout+r.stderr)
			} else if strings.Contains(r.stdout, "End it with") { // that one is of the folder that stands at the path of then
				t.Errorf("%s", r.stdout)
			}
		})
	}
}
