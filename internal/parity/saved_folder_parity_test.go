package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// compose is a stand-in for docker compose: its project is named after the
// folder it runs in, links resolved, and `down` finds nothing in any other.
const compose = `#!/bin/sh
p="HERE/projects/$(basename "$(pwd -P)")"
case $1 in
up) mkdir -p "$p" ;;
ps) test -d "$p" ;;
down) test -e HERE/online || exit 1
	rm -rf "$p" ;;
esac
`

// otherDisk is a folder on another file system than dir; "" when there is none.
func otherDisk(t *testing.T, dir string) string {
	t.Helper()
	var here, there syscall.Stat_t
	if syscall.Stat(dir, &here) != nil || syscall.Stat("/dev/shm", &there) != nil || here.Dev == there.Dev {
		return ""
	}
	other, err := os.MkdirTemp("/dev/shm", "ajx-test-")
	if err != nil {
		return ""
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	return other
}

func projects(dir string) int {
	entries, _ := os.ReadDir(dir + "projects")
	return len(entries)
}

func startCLI(t *testing.T, which, dir string, args ...string) *exec.Cmd {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// output runs a CLI with one more variable and gives back all it printed.
func output(t *testing.T, which, dir, variable string, args ...string) (string, int) {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env(variable)
	said, _ := cmd.CombinedOutput()
	return string(said), cmd.ProcessState.ExitCode()
}

func composeTrial(t *testing.T, check, teardown, more string) (dir, saved string, home func() string) {
	t.Helper()
	if !strings.Contains(check, "ps") {
		check = "HERE/compose ps"
	}
	dir = printedTrial(t, "HERE/compose up; ls -di . > HERE/ino; echo hi > done.txt; touch -t 2001010000 done.txt; ln -s $PWD/done.txt link", check, teardown, more)
	put(t, dir+"compose", strings.ReplaceAll(compose, "HERE/", dir))
	if err := os.Chmod(dir+"compose", 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, dir + "own/runs/a-r1/workspace", func() string {
		return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
	}
}

var printedCleanup = []string{"run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render"}

func teardownStatus(dir string) string {
	return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "teardown", "status"))
}

// TestParityOwedCleanupInTheFirstFolder: a cleanup failed and its attempt is
// archived. The command that ajx prints finds what the attempt made, whatever
// the disk, and the files are in the reports again after it.
func TestParityOwedCleanupInTheFirstFolder(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}, {"go", "go"}, {"py", "py"}} {
		for _, disk := range []string{"same disk", "other disk", "root gone"} {
			t.Run(order[0]+" "+order[1]+" "+disk, func(t *testing.T) {
				dir, saved, home := composeTrial(t, "", "HERE/compose down", "")
				if disk == "other disk" {
					other := otherDisk(t, dir)
					if other == "" {
						t.Skip("no second file system")
					}
					data, _ := os.ReadFile(dir + "trial.toml")
					put(t, dir+"trial.toml", strings.Replace(string(data), dir+"ws", other, 1))
				}
				runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				if projects(dir) != 1 || teardownStatus(dir) != "failed" || !here(saved+"/done.txt") || here(home()) {
					t.Fatalf("the first run: %d projects, %s", projects(dir), teardownStatus(dir))
				}
				put(t, dir+"online", "")
				if disk == "root gone" {
					_ = os.RemoveAll(dir + "ws")
				}
				r := runCLI(t, order[1], dir, printedCleanup...)
				if projects(dir) != 0 || teardownStatus(dir) != "ok" {
					t.Errorf("the printed command: %d projects, %s\n%s%s", projects(dir), teardownStatus(dir), r.stdout, r.stderr)
				}
				state := readJSON(dir + "own/runs/a-r1/state.json")
				st, err := os.Stat(saved + "/done.txt")
				if err != nil || st.ModTime().Year() != 2020 || !here(saved+"/link") || here(home()) || state["workspace_home"] != nil {
					t.Errorf("the files are not back: %v", err)
				}
				left, _ := filepath.Glob(saved + ".*")
				if more, _ := filepath.Glob(home() + "*"); len(left)+len(more) > 0 {
					t.Errorf("left: %v %v", left, more)
				}
			})
		}
	}
}

// TestParityOwedCleanupWithoutItsFolder: something else is at the first path, so
// the cleanup cannot look where the attempt worked. It is refused, not ok.
func TestParityOwedCleanupWithoutItsFolder(t *testing.T) {
	dir, saved, home := composeTrial(t, "", "HERE/compose down", "")
	runCLI(t, "go", dir, "run", "trial.toml", "--no-synthesis")
	put(t, dir+"online", "")
	put(t, home()+"/other.txt", "mine")
	py, gov := runCLI(t, "py", dir, printedCleanup...), runCLI(t, "go", dir, printedCleanup...)
	same(t, "refused", py, gov, nil)
	if gov.code != 1 || !strings.Contains(gov.stdout, "the cleanup was not run") || projects(dir) != 1 || teardownStatus(dir) == "ok" ||
		!here(saved+"/done.txt") || !here(home()+"/other.txt") {
		t.Errorf("%d projects, %s: %+v", projects(dir), teardownStatus(dir), gov)
	}
	if status := runCLI(t, "go", dir, "status", "trial.toml"); status.code != 1 || !strings.Contains(status.stdout, "CLEANUP NOT CONFIRMED") {
		t.Errorf("status: %+v", status)
	}
	// The same files there can be a copy of this trial folder at work.
	_ = os.RemoveAll(home())
	if out, err := exec.Command("cp", "-Rp", saved, home()).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, which := range []string{"py", "go"} {
		if runCLI(t, which, dir, printedCleanup...); projects(dir) != 1 || !here(home()+"/done.txt") {
			t.Errorf("%s took a folder that another one can use", which)
		}
	}
	_ = os.RemoveAll(home())
	if runCLI(t, "py", dir, printedCleanup...); projects(dir) != 0 || teardownStatus(dir) != "ok" {
		t.Error("the folder is free again")
	}
}

// TestParityOwedChecksInTheFirstFolder: ajx was stopped in a check. The same
// command asks the checks again, and they find what the worker made.
func TestParityOwedChecksInTheFirstFolder(t *testing.T) {
	for _, order := range [][3]string{{"py", "go"}, {"go", "py"}, {"py", "go", "other disk"}, {"go", "py", "other disk"}} {
		t.Run(strings.Join(order[:], " "), func(t *testing.T) {
			// What a container has mounted is that folder, not another one of its name: "docker" stands for one.
			dir, saved, home := composeTrial(t, "HERE/compose ps && { test \"$(ls -di .)\" = \"$(cat HERE/ino)\" || { echo docker; false; }; } && { test -e HERE/second || { touch HERE/at; sleep 30; }; }", "", "")
			data, _ := os.ReadFile(dir + "trial.toml")
			text := strings.Replace(string(data), "[[teardown]]\nrun = ''''''\n", "", 1)
			if order[2] != "" {
				other := otherDisk(t, dir)
				if other == "" {
					t.Skip("no second file system")
				}
				text = strings.Replace(text, dir+"ws", other, 1)
			}
			put(t, dir+"trial.toml", text)
			cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			appears(t, dir+"at")
			_ = cmd.Process.Signal(syscall.SIGINT)
			_ = cmd.Wait()
			put(t, dir+"second", "")
			r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
			want := "succeeded"
			if order[2] != "" {
				want = "not_run"
				if text, _ := os.ReadFile(dir + "own/runs/a-r1/verify.json"); !strings.Contains(string(text), "a container that has it mounted sees the old folder") {
					t.Errorf("no word about containers: %s", text)
				}
			}
			if got := util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]); got != want || !here(saved+"/done.txt") || here(home()) {
				t.Errorf("%s: %s%s", got, r.stdout, r.stderr)
			}
		})
	}
}

// TestParityKilledInAnOwedCleanup: the files are at their first path when ajx is
// killed. The next command goes on from there.
func TestParityKilledInAnOwedCleanup(t *testing.T) {
	for _, order := range [][3]string{{"py", "go"}, {"go", "py"}, {"py", "go", "other disk"}, {"go", "py", "other disk"}, {"py", "go", "disk emptied"}, {"go", "py", "disk emptied"}, {"py", "go", "disk cleaned"}, {"go", "py", "disk cleaned"}} {
		t.Run(strings.Join(order[:], " "), func(t *testing.T) {
			dir, saved, home := composeTrial(t, "", "echo $PWD >> made; test ! -e HERE/hang || { touch HERE/at; sleep 30; }; HERE/compose down", "")
			other := ""
			if order[2] != "" {
				if other = otherDisk(t, dir); other == "" {
					t.Skip("no second file system")
				}
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(data), dir+"ws", other, 1))
			}
			runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"hang", "")
			cmd := startCLI(t, order[0], dir, printedCleanup...)
			appears(t, dir+"at")
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if !here(home()+"/done.txt") || !here(saved+"/done.txt") { // a saved copy stays
				t.Fatal("the files are not at their first path")
			}
			py, gov := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
			if same(t, "status", py, gov, nil); !strings.Contains(gov.stdout, "the worker's files are at "+home()) || !strings.Contains(gov.stdout, "abandoned during teardown") {
				t.Errorf("status: %s", gov.stdout)
			}
			if order[2] == "disk emptied" {
				_ = os.RemoveAll(other)
			}
			if order[2] == "disk cleaned" { // old files go, the folder stays
				_ = os.Remove(home() + "/done.txt")
				defer func() {
					if !here(saved + ".previous-1/done.txt") {
						t.Error("the saved copy of a file is lost")
					}
				}()
			}
			_ = os.Remove(dir + "hang")
			put(t, dir+"online", "")
			r := runCLI(t, order[1], dir, printedCleanup...)
			if left, _ := filepath.Glob(saved + ".*"); projects(dir) != 0 || teardownStatus(dir) != "ok" || here(saved+"/done.txt") == (order[2] == "disk cleaned") || !here(saved+"/made") || here(home()) || (len(left) > 0) != (order[2] == "disk cleaned" || order[2] == "other disk") { // the cut cleanup had changed a file
				t.Errorf("%d projects, %s: %s%s", projects(dir), teardownStatus(dir), r.stdout, r.stderr)
			}
		})
	}
}

// TestParityOwedCleanupWithAnotherShell: a variable that only the person's shell
// sets is another one than when the attempt was made. The cleanup says so, by
// name, and runs.
func TestParityOwedCleanupWithAnotherShell(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		t.Run(first, func(t *testing.T) {
			dir := printedTrial(t, "true", "true", "test -e HERE/online && OWN=x && LATER=${LATER:-y} && echo $OWN$STACK_NAME $LATER \\$NOT >> HERE/ran", "")
			stack := "hunter-one"
			run := func(which string, args ...string) result {
				said, code := output(t, which, dir, "STACK_NAME="+stack, args...)
				return result{code: code, stdout: said}
			}
			run(first, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"online", "")
			_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
				if text, _ := os.ReadFile(path); strings.Contains(string(text), "hunter-one") {
					t.Errorf("%s holds the value", path)
				}
				return err
			})
			const told = "had another value when this attempt was made: STACK_NAME. If"
			if r := run("go", printedCleanup...); strings.Contains(r.stdout, "WARNING the cleanup") || teardownStatus(dir) != "ok" {
				t.Errorf("the same shell: %+v", r)
			}
			stack = "hunter-two"
			py, gov := run("py", printedCleanup...), run("go", printedCleanup...)
			same(t, "another shell", py, gov, nil)
			if !strings.Contains(gov.stdout, told) || strings.Contains(gov.stdout, "hunter-") || teardownStatus(dir) != "ok" {
				t.Errorf("another shell: %+v", gov)
			}
			_ = os.Remove(dir + ".ajx-console/settings.key")
			py, gov = run("py", printedCleanup...), run("go", printedCleanup...)
			if same(t, "no key", py, gov, nil); !strings.Contains(gov.stdout, "ajx cannot tell") || !strings.Contains(gov.stdout, "LATER, STACK_NAME") {
				t.Errorf("no key: %+v", gov)
			}
		})
	}
}

// TestParityASaveDuringAnOwedCleanup: a person writes into the saved folder, or
// into the first one, while the cleanup runs. Nothing of theirs is lost.
func TestParityASaveDuringAnOwedCleanup(t *testing.T) {
	for _, order := range [][2]string{{"py", "same disk"}, {"go", "same disk"}, {"py", "other disk"}, {"go", "other disk"}} {
		t.Run(order[0]+" "+order[1], func(t *testing.T) {
			dir, saved, home := composeTrial(t, "", "rm -f a.txt; HERE/compose down; test ! -e HERE/online || { touch HERE/at; while ! test -e HERE/go-on; do sleep 0.1; done; }", "")
			if order[1] == "other disk" {
				other := otherDisk(t, dir)
				if other == "" {
					t.Skip("no second file system")
				}
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(data), dir+"ws", other, 1))
			}
			runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"online", "")
			cmd := startCLI(t, order[0], dir, printedCleanup...)
			appears(t, dir+"at")
			put(t, saved+"/notes.md", "mine")
			put(t, home()+"/more.md", "mine too")
			put(t, dir+"go-on", "")
			_ = cmd.Wait()
			if teardownStatus(dir) != "ok" || !here(saved+".previous-1/notes.md") || !here(saved+"/more.md") || !here(saved+"/done.txt") || here(home()) {
				t.Errorf("%s: a file is lost", teardownStatus(dir))
			}
		})
	}
}
