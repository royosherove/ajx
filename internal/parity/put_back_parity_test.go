package parity

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityThePutBackFolderStaysThePersons: once the printed command was typed, no later command
// takes, changes or moves anything in that folder, in no order of the steps and in neither CLI.
func TestParityThePutBackFolderStaysThePersons(t *testing.T) {
	const cleanup = "teardown,release,render,archive"
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for name, steps := range map[string][][]string{
			"by hand": {{"--runs", "a-r1", "--stages", cleanup, "--cleaned-by-hand"}, {}, {"--runs", "a-r1", "--stages", "archive,render"}},
			"kept":    {{"--keep-workspace"}, {}, {"--runs", "a-r1", "--stages", cleanup, "--cleaned-by-hand"}, {}, {"--runs", "a-r1", "--stages", "archive,render"}},
			"online":  {{"--runs", "a-r1", "--stages", cleanup}, {"--runs", "a-r1", "--stages", cleanup}, {"--runs", "a-r1", "--stages", "archive"}, {}},
		} {
			dir := printedTrial(t, "touch x", "true", "test -e HERE/online'''\nlocation = '''host",
				"environment = \"dev\"\nauth = \"none\"\n[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\nisolates_config = true\n")
			put(t, dir+"fixture/.gitignore", ".env\n")
			runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			if !putBack(t, runCLI(t, order[1], dir, "status", "trial.toml").stdout) {
				t.Fatalf("%v %s: no command puts the files back", order, name)
			}
			home := util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
			put(t, home+"/.env", "KEY=mine\n")
			put(t, home+"/.git/mine", "a commit\n")
			put(t, home+"/new.txt", "mine\n")
			if name == "online" {
				put(t, dir+"online", "")
			}
			whole := func() bool {
				return readFile(home+"/.env") == "KEY=mine\n" && readFile(home+"/.git/mine") == "a commit\n" && readFile(home+"/new.txt") == "mine\n" && here(home+"/x")
			}
			for i, step := range steps {
				r := runCLI(t, order[i%2], dir, append([]string{"run", "trial.toml", "--no-synthesis"}, step...)...)
				said := r.stdout + r.stderr + runCLI(t, order[1-i%2], dir, "status", "trial.toml").stdout
				if !whole() || strings.Contains(said, "which are then deleted") || strings.Contains(said, "files are still in") || strings.Contains(said, home+".old-") {
					t.Fatalf("%v %s, step %v: whole %v\n%s", order, name, step, whole(), said)
				}
				if names := strings.Join(step, " "); strings.Contains(names, "archive") && (name != "kept" || !strings.Contains(names, "teardown")) && !strings.Contains(said, "archive: "+home+" stays as it is") {
					t.Errorf("%v %s, step %v: %d %s", order, name, step, r.code, said)
				}
			}
		}
	}
}

// TestParityAFolderAboveIsOpenedLater: workspace_root was closed when the attempt was made, and is
// opened afterwards. A kept workspace and one that was put back stay closed to other users.
func TestParityAFolderAboveIsOpenedLater(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, beside := range []bool{false, true} {
			for _, keep := range []bool{true, false} {
				dir := printedTrial(t, "mkdir ../side; touch x", "ls -ld . | cut -c1-10 >> HERE/seen; touch HERE/at; test -e HERE/go || sleep 30", "", "")
				open := openPlace(t, dir)
				put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "[[teardown]]\nrun = ''''''\n", "", 1))
				if err := os.Chmod(dir+"fixture", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(open+"ws", 0o700); err != nil {
					t.Fatal(err)
				}
				if beside {
					put(t, open+"ws/mine.txt", "")
				}
				if err := os.Chmod(open+"ws", 0o700); err != nil {
					t.Fatal(err)
				}
				args := []string{"run", "trial.toml", "--no-synthesis"}
				if keep {
					put(t, dir+"go", "")
					args = append(args, "--keep-workspace")
				}
				cmd := startCLI(t, order[0], dir, args...)
				if appears(t, dir+"at"); !keep {
					_ = cmd.Process.Signal(syscall.SIGINT)
				}
				_ = cmd.Wait()
				if err := os.Chmod(open+"ws", 0o755); err != nil {
					t.Fatal(err)
				}
				home := util.S(util.Get(readJSON(open+"own/runs/a-r1/state.json"), "paths", "workspace"))
				if deeper := filepath.Dir(home) != open+"ws"; deeper == beside {
					t.Fatalf("beside %v: the workspace was %s", beside, home)
				}
				put(t, dir+"go", "")
				for i := range 3 {
					if r := runCLI(t, order[1-i%2], dir, "run", "trial.toml", "--no-synthesis"); !keep && i == 0 && !putBack(t, r.stdout) {
						t.Fatalf("%v: no command puts the files back: %+v", order, r)
					}
					if !closedFrom(t, open+"ws", home) {
						t.Errorf("%v beside %v keep %v, run %d: open", order, beside, keep, i)
					}
				}
				if seen := strings.Fields(readFile(dir + "seen")); seen[0] != "drwxr-xr-x" {
					t.Errorf("the check saw %v", seen)
				}
				if got := readJSON(open + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
					t.Errorf("%v beside %v keep %v: %v", order, beside, keep, got)
				}
			}
		}
	}
}

// TestParityACheckAfterAFolderWasOpened: a container of another user must read the workspace, or
// the worker gets the blame, and ajx cannot see each one. So it is open for that command alone, which says so.
func TestParityACheckAfterAFolderWasOpened(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, more := range []string{"", "exit 0; sudo -u ajx-nobody true"} {
			dir := printedTrial(t, "touch x", "ls -ld . | cut -c1-10 > HERE/seen; test -e x", more, "")
			open := openPlace(t, dir)
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "[[teardown]]\nrun = ''''''\n", "", 1))
			put(t, open+"ws/mine.txt", "")
			if err := os.Chmod(dir+"fixture", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(open+"ws", 0o700); err != nil {
				t.Fatal(err)
			}
			runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis", "--stages", "prepare,execute")
			home := util.S(util.Get(readJSON(open+"own/runs/a-r1/state.json"), "paths", "workspace"))
			if err := os.Chmod(open+"ws", 0o755); err != nil {
				t.Fatal(err)
			}
			before := modeOf(t, home)
			if more == "" { // a mode of the person stays for what runs there
				if err := os.Chmod(home, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis", "--stages", "verify")
			if before&0o077 != 0 || modeOf(t, home)&0o077 != 0 || readFile(dir+"seen") != map[bool]string{true: "drwxrwxrwx\n", false: "drwxr-xr-x\n"}[more == ""] || !strings.Contains(r.stdout+r.stderr, "`chmod o-rwx,g-rwx "+open+"ws`") {
				t.Errorf("%v %q: %o, the check saw %q, then %o: %+v", order, more, before, readFile(dir+"seen"), modeOf(t, home), r)
			}
			if got := readJSON(open + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
				t.Errorf("%v %q: %v", order, more, got)
			}
		}
	}
}

// TestParityAModeOfTheWorkerStays: ajx closed the workspace after `prepare`. What the worker then does to
// its own folder is not undone before the check.
func TestParityAModeOfTheWorkerStays(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		dir := printedTrial(t, "chmod 700 .", "ls -ld . | cut -c1-10 | grep -x drwx------", "true", "")
		put(t, dir+"ws/mine.txt", "")
		if err := os.Chmod(dir+"ws", 0o700); err != nil {
			t.Fatal(err)
		}
		runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis", "--stages", "prepare")
		r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
		if got := readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]; got != "succeeded" {
			t.Errorf("%v: %v\n%s%s", order, got, r.stdout, r.stderr)
		}
	}
}
