package parity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// TestParityWorkspaceRootInTheProject: with a workspace_root in the person's
// project no command starts anything, and all say the same; once it lies outside
// the run goes on. An attempt that was made before is ended and cleaned up
// where it is, but a cleanup that is still owed then would reach the project again: it is left to the person.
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
		if r := runCLI(t, which, dir, "run", trial, "--runs", "a-r1", "--stages", "teardown,render"); r.code != 2 || exists(dir+"cleaned") ||
			!strings.Contains(r.stderr, "is inside the git repository") || !strings.Contains(r.stderr, "--cleaned-by-hand") || strings.Contains(r.stderr, "cp -a") {
			t.Errorf("%s: the owed cleanup: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
		if r := runCLI(t, which, dir, "run", trial, "--runs", "a-r1", "--stages", "teardown,render", "--cleaned-by-hand"); r.code == 2 || exists(dir+"cleaned") {
			t.Errorf("%s: cleaned by hand: exit %d\n%s", which, r.code, r.stdout+r.stderr)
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

// TestParityRootInTheProjectNamesWhatToFinishFirst: a worker that an ajx killed
// with SIGKILL left runs on. The refusal of the next attempt names the command
// that ends it, and that works; an attempt that was only prepared goes on in
// its folder, which is said also when workspace_root is another one now.
func TestParityRootInTheProjectNamesWhatToFinishFirst(t *testing.T) {
	names := regexp.MustCompile(`ajx run \S+ --runs a-r1`)
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "echo $$ > HERE/pid; exec sleep 90", "test -s out.txt", "true", "")
		trial := dir + "trial.toml"
		data, _ := os.ReadFile(trial)
		put(t, trial, strings.Replace(string(data), "timeout_seconds", "repetitions = 2\ntimeout_seconds", 1))
		cmd := startCLI(t, which, dir, "run", trial, "--no-synthesis")
		worker := pidIn(dir + "pid")
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if worker <= 0 {
			t.Fatalf("%s: no worker", which)
		}
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		put(t, dir+".git/HEAD", "")
		r := runCLI(t, which, dir, "run", trial, "--no-synthesis")
		command := names.FindString(r.stderr)
		if r.code != 2 || command == "" || !strings.Contains(r.stderr, "a worker may still run") {
			t.Fatalf("%s: exit %d\n%s", which, r.code, r.stderr)
		}
		said := typed(t, which, dir, command)
		if syscall.Kill(worker, 0) == nil {
			t.Errorf("%s: the worker still runs after the named command\n%s", which, said)
		}

		dir = printedTrial(t, "touch HERE/started; echo x > out.txt", "test -s out.txt", "true", "")
		trial = dir + "trial.toml"
		if r := runCLI(t, which, dir, "run", trial, "--stages", "prepare"); r.code != 0 {
			t.Fatalf("%s: prepare: exit %d\n%s", which, r.code, r.stderr)
		}
		put(t, dir+".git/HEAD", "")
		data, _ = os.ReadFile(trial)
		put(t, trial, strings.Replace(string(data), dir+"ws", filepath.Join(realpath(t.TempDir()), "ws"), 1))
		r = runCLI(t, which, dir, "run", trial, "--no-synthesis")
		if !strings.Contains(r.stdout+r.stderr, "WARNING a-r1 was prepared in "+dir+"ws/") {
			t.Errorf("%s: a prepared attempt: exit %d\n%s", which, r.code, r.stdout+r.stderr)
		}
	}
}

// TestParityCIGoesOnInTheProject: an attempt that ci made in another output
// folder is known there: ci finishes it and starts nothing new.
func TestParityCIGoesOnInTheProject(t *testing.T) {
	dir := printedTrial(t, "echo x >> HERE/started; echo x > out.txt", "test -s out.txt", "true", "")
	trial := dir + "trial.toml"
	args := []string{"ci", trial, "--output", dir + "elsewhere", "--no-synthesis"}
	first := runCLI(t, "go", dir, args...)
	put(t, dir+".git/HEAD", "")
	again := runCLI(t, "go", dir, append(args, "--allow-reuse")...)
	if started, _ := os.ReadFile(dir + "started"); again.code != first.code || again.code == 2 || string(started) != "x\n" {
		t.Errorf("exit %d, then %d; started %q\n%s", first.code, again.code, started, again.stdout+again.stderr)
	}
}
