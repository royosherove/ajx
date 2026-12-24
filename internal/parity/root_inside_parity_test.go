package parity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityWorkspaceRootInTheProject: with a workspace_root in the person's
// project no command starts anything, and all say the same; once it lies outside
// the run goes on. An attempt that was made before is ended and cleaned up
// where it is.
func TestParityWorkspaceRootInTheProject(t *testing.T) {
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	const says = "is inside the git repository "
	begin := func(t *testing.T) (dir, trial string) {
		dir = printedTrial(t, "touch HERE/started; echo x > out.txt", "test -s out.txt", "! test -e HERE/block && touch HERE/cleaned", "")
		return dir, dir + "trial.toml"
	}
	for _, args := range [][]string{{"validate"}, {"run", "--dry-run"}, {"run", "--no-synthesis"}, {"ci"}, {"doctor", "--offline"}} {
		var results [2]result
		dirs := map[string]string{}
		for i, which := range []string{"py", "go"} {
			if args[0] == "ci" && which == "py" {
				continue // only the Go CLI has it
			}
			dir, trial := begin(t)
			dirs[which] = strings.TrimSuffix(dir, "/")
			put(t, dir+".git/HEAD", "")
			r := runCLI(t, which, dir, append([]string{args[0], trial}, args[1:]...)...)
			results[i] = r
			want := 2
			if args[0] == "doctor" {
				want = 1
			}
			if r.code != want || !strings.Contains(r.stdout+r.stderr, says) || !strings.Contains(r.stdout+r.stderr, `Set workspace_root = "/tmp"`) {
				t.Errorf("%s %v: exit %d\n%s\n%s", which, args, r.code, r.stdout, r.stderr)
			}
			for _, name := range []string{"ws", "started", "own/runs"} {
				if exists(dir + name) {
					t.Errorf("%s %v made %s", which, args, name)
				}
			}
		}
		if args[0] == "run" || args[0] == "validate" {
			for i, which := range []string{"py", "go"} {
				results[i].stderr = strings.ReplaceAll(results[i].stderr, dirs[which], "DIR")
			}
			diff(t, strings.Join(args, " "), results[0].stderr, results[1].stderr)
		}
	}
	for _, which := range []string{"py", "go"} {
		dir, trial := begin(t)
		put(t, dir+"block", "")
		if r := runCLI(t, which, dir, "run", trial, "--no-synthesis"); r.code != 1 {
			t.Fatalf("%s: a run with a cleanup that fails: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
		put(t, dir+".git/HEAD", "") // as if an older ajx had made the attempt there
		_ = os.Remove(dir + "block")
		if r := runCLI(t, which, dir, "run", trial, "--runs", "a-r1", "--stages", "teardown,render"); r.code == 2 || !exists(dir+"cleaned") {
			t.Errorf("%s: the owed cleanup: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
		data, _ := os.ReadFile(trial)
		again := strings.Replace(string(data), "timeout_seconds", "repetitions = 2\ntimeout_seconds", 1)
		put(t, trial, again)
		if r := runCLI(t, which, dir, "run", trial, "--no-synthesis"); r.code != 2 || !strings.Contains(r.stderr, says) {
			t.Errorf("%s: a second attempt: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
		put(t, trial, strings.Replace(again, dir+"ws", filepath.Join(realpath(t.TempDir()), "ws"), 1))
		if r := runCLI(t, which, dir, "run", trial, "--no-synthesis"); r.code == 2 || !exists(dir+"own/runs/a-r2/verify.json") {
			t.Errorf("%s: with a root outside: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
	}
}
