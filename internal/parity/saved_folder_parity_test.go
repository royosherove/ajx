package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

var printedCleanup = []string{"run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render"}

func teardownStatus(dir string) string {
	return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "teardown", "status"))
}

func startCLIWith(t *testing.T, which, dir, variable string, args ...string) *exec.Cmd {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env(variable)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func outputWith(t *testing.T, which, dir, variable string, args ...string) (string, int) {
	t.Helper()
	argv := []string{goBin}
	if which == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Dir, cmd.Env = dir, env(strings.Split(variable, "\x00")...)
	said, _ := cmd.CombinedOutput()
	return string(said), cmd.ProcessState.ExitCode()
}

// fakeDocker stands for docker compose, and for what ajx asks docker: a project is a
// file, named by -p or after the folder. down says ok, also when there is none. The real
// one was tried by hand (docs/GO-CLI.md says for what).
const fakeDocker = `#!/bin/sh
test ! -e HERE/silent || exit 1
case "$*" in
*.ID*) cat HERE/older 2>/dev/null; exit ;;
"ps -aq") cut -s -d' ' -f1 HERE/older 2>/dev/null; cut -s -d' ' -f2 HERE/mounts 2>/dev/null | head -1; exit ;;
"inspect "*) cat HERE/mounts; exit 1 ;; # one of them is gone meanwhile
esac
case $1 in
ps) for f in HERE/projects/*; do echo "$(basename "$f") $(cat "$f")"; done; exit ;;
network | volume) for last; do :; done; test ! -e "HERE/projects/${last##*=}" || echo id; exit ;;
compose) shift ;;
esac
p=$(basename "$PWD")
test "$1" != -p || { p=$2; shift 2; }
case $1 in
up) echo "$PWD" > "HERE/projects/$p" ;;
ps) test -e "HERE/projects/$p" ;;
down) rm -f "HERE/projects/$p" ;;
esac
`

func composeTrial(t *testing.T, up, check, teardown string) (dir, path string, projects func() int) {
	t.Helper()
	dir = printedTrial(t, up, check, teardown, "")
	put(t, dir+"projects/other", "/elsewhere\n")
	put(t, dir+"bin/docker", strings.ReplaceAll(fakeDocker, "HERE/", dir))
	if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, "PATH=" + dir + "bin:" + os.Getenv("PATH"), func() int {
		entries, _ := os.ReadDir(dir + "projects")
		return len(entries) - 1
	}
}

// TestParityOwedComposeCleanup: a cleanup failed, its attempt is archived, and the
// command that ajx prints runs it in the saved folder. docker compose looks for
// another project there. ajx changes no command, and says ok only when docker has
// nothing left of the attempt.
func TestParityOwedComposeCleanup(t *testing.T) {
	for name, c := range map[string]struct{ up, down, told string }{
		"plain":            {"docker compose up", "docker compose down", "OWN"},
		"a script":         {"docker compose up", "sh HERE/down.sh", "OWN"},
		"no answer":        {"docker compose up", "(docker compose down || true)", "docker did not answer"},
		"its own name":     {"docker compose -p mine up", "docker compose -p mine down", ""},
		"nothing removes":  {"docker compose -p mine up", "true", "of the project mine; others can use"},
		"no docker at all": {"true", "true", ""},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir, path, projects := composeTrial(t, c.up, "true", `test -e HERE/online && echo ran >> HERE/ran && test "$PWD" = "$(pwd -P)" && test -z "$(ls HERE/ws)" && `+c.down)
				put(t, dir+"down.sh", "docker compose down\n")
				outputWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				state := readJSON(dir + "own/runs/a-r1/state.json")
				own := filepath.Base(util.S(util.Get(state, "paths", "workspace")))
				if teardownStatus(dir) != "failed" || util.Get(state, "teardown", "left_behind") != nil || !here(dir+"own/runs/a-r1/workspace") {
					t.Fatalf("the first run: %v", state["teardown"])
				}
				put(t, dir+"online", "")
				silent, runs := name == "no answer" || name == "no docker at all", "ran\n"
				if silent {
					put(t, dir+"silent", "")
				}
				said, _ := outputWith(t, order[1], dir, path, printedCleanup...) // it exits 1 in any case: this trial has no reporter
				if c.told == "" {
					if teardownStatus(dir) != "ok" || strings.Contains(said, "not confirmed") {
						t.Errorf("%s\n%s", teardownStatus(dir), said)
					}
					return
				}
				remove := "docker compose -p " + own + " down -v"
				told := strings.ReplaceAll(c.told, "OWN", "`"+remove+"`")
				if silent { // what the cleanup was to remove can be there still: it runs again
					runs = "ran\nran\n"
				}
				again, _ := outputWith(t, order[0], dir, path, printedCleanup...) // docker is asked, nothing is repeated
				ran, _ := os.ReadFile(dir + "ran")
				if teardownStatus(dir) != "failed" || !strings.Contains(said, told) || !strings.Contains(again, told) || string(ran) != runs {
					t.Errorf("%s, ran %q\n%s%s", teardownStatus(dir), ran, said, again)
				}
				for _, which := range order {
					status, _ := outputWith(t, which, dir, path, "status", "own")
					page, _ := os.ReadFile(dir + "own/matrix.md")
					if !strings.Contains(status, told) || !strings.Contains(string(page), strings.ReplaceAll(told, "`", "&#96;")) {
						t.Errorf("%s status or the report does not say it:\n%s%s", which, status, page)
					}
				}
				put(t, dir+"silent", "") // no answer is no "gone"
				outputWith(t, order[1], dir, path, printedCleanup...)
				if teardownStatus(dir) != "failed" {
					t.Errorf("a silent docker: %s", teardownStatus(dir))
				}
				_ = os.Remove(dir + "silent")
				if silent {
					runs += "ran\nran\n"
				}
				if remove = strings.Replace(remove, own+" down", map[bool]string{true: "mine", false: own}[projects() > 0 && here(dir+"projects/mine")]+" down", 1); exec.Command(dir+"bin/docker", strings.Fields(remove)[1:]...).Run() != nil || projects() != 0 {
					t.Fatalf("%d projects are left", projects())
				}
				said, _ = outputWith(t, order[1], dir, path, printedCleanup...)
				if ran, _ = os.ReadFile(dir + "ran"); teardownStatus(dir) != "ok" || string(ran) != runs || !here(dir+"projects/other") {
					t.Errorf("after the removal: %s, ran %q\n%s", teardownStatus(dir), ran, said)
				}
			})
		}
	}
}

// TestParityOwedDockerCheck: ajx was stopped in a check, and the attempt is
// archived. A check that fails now is no verdict where the trial speaks of docker.
func TestParityOwedDockerCheck(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, c := range [][3]string{{"docker compose up", "docker compose ps", "not_run"}, {"docker compose up", "false", "not_run"},
			{"docker compose up", "true", "succeeded"}, {"true", "false", "failed"}} {
			t.Run(strings.Join(append(c[:], order[0]), " "), func(t *testing.T) {
				dir, path, _ := composeTrial(t, c[0], "test -e HERE/second || { touch HERE/at; sleep 30; }; "+c[1], "true")
				data, _ := os.ReadFile(dir + "trial.toml") // without a cleanup: after one, no check is asked again
				put(t, dir+"trial.toml", strings.Replace(string(data), "[[teardown]]\nrun = '''true'''\n", "", 1))
				put(t, dir+"fixture/compose.yaml", "services: {}\n") // the product's own says nothing about a check
				cmd := startCLIWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				appears(t, dir+"at")
				_ = cmd.Process.Signal(syscall.SIGINT)
				_ = cmd.Wait()
				put(t, dir+"second", "")
				said, _ := outputWith(t, order[1], dir, path, "run", "trial.toml", "--no-synthesis")
				verify, _ := os.ReadFile(dir + "own/runs/a-r1/verify.json")
				want, words := c[2], "could not check: it was asked in the saved folder"
				if runtime.GOOS != "linux" && want != "succeeded" { // ajx cannot tell there that all of the worker has ended, and says that first
					want, words = "not_run", "could not check: "
				}
				if got := util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]); got != want || (want == "not_run") != strings.Contains(string(verify), words) {
					t.Errorf("%s: %s\n%s", got, verify, said)
				}
			})
		}
	}
}

// TestParityOwedCleanupWithAnotherShell: a variable that only the person's shell
// sets is another one than when the attempt was made. The cleanup says so, by
// name, and runs.
func TestParityOwedCleanupWithAnotherShell(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		t.Run(first, func(t *testing.T) {
			dir := printedTrial(t, "true", "true", "test -e HERE/online && OWN=x && LATER=${LATER:-y} && echo $OWN$STACK_NAME $LATER \\$NOT >> HERE/ran", "")
			stack := dir + "fixture/hunter-one" // a path into the starting files: the workspace's own, wherever that is
			run := func(which string, args ...string) result {
				said, code := outputWith(t, which, dir, "STACK_NAME="+stack, args...)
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

// TestParityOwedCheckBesideAContainer: no text of the trial speaks of docker, and an owed
// check fails. It is no verdict only when docker shows that it depends on a container of
// the worker which cannot answer truly now.
func TestParityOwedCheckBesideAContainer(t *testing.T) {
	for name, c := range map[string]struct {
		script, mount string
		check         string
		other         bool
		want          string
	}{
		"compose in a script":              {"docker compose up", "", "make -s test", false, "not_run"},
		"compose for something else":       {"true", "", "make -s test", false, "failed"},
		"the folder that went":             {"true", "HOME/public", "make -s test", true, "not_run"},
		"another folder":                   {"true", "HOME-2", "make -s test", true, "failed"},
		"a check that asks no server":      {"true", "HOME", "grep -q x a.txt", true, "failed"},
		"a passing one for something gone": {"true", "HOME", "! curl -s http://127.0.0.1:1/", true, "not_run"},
		"the folder in its place":          {"true", "HOME", "make -s test", false, "failed"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				if runtime.GOOS != "linux" {
					t.Skip("ajx cannot tell there that all of the worker has ended, and says that first")
				}
				dir, path, _ := composeTrial(t, "sh work.sh", "test -e HERE/second || { touch HERE/at; sleep 30; }; "+c.check, "true")
				put(t, dir+"fixture/work.sh", c.script+"\n")
				put(t, dir+"fixture/Makefile", "test:\n\t@sh run.sh\n")
				put(t, dir+"fixture/run.sh", "docker compose ps\n")
				data, _ := os.ReadFile(dir + "trial.toml")
				text := strings.Replace(string(data), "[[teardown]]\nrun = '''true'''\n", "", 1)
				if c.other {
					other := otherDisk(t, dir)
					if other == "" {
						t.Skip("no second file system")
					}
					text = strings.Replace(text, dir+"ws", other, 1)
				}
				put(t, dir+"trial.toml", text)
				cmd := startCLIWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				appears(t, dir+"at")
				_ = cmd.Process.Signal(syscall.SIGINT)
				_ = cmd.Wait()
				put(t, dir+"second", "")
				home := util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
				put(t, dir+"mounts", "/x id\n"+strings.Replace(c.mount, "HOME", home, 1)+"\n")
				said, _ := outputWith(t, order[1], dir, path, "run", "trial.toml", "--no-synthesis")
				if got := readJSON(dir + "own/runs/a-r1/verify.json"); got["outcome"] != c.want {
					t.Errorf("%v\n%s", got, said)
				}
			})
		}
	}
}

// TestParityCleanupOfAnOlderAttempt: an older ajx gave the attempt a variable of the shell
// with a path into the person's project, this one points it at the workspace. When the
// cleanup can read it, the cleanup is not confirmed, until the person says so.
func TestParityCleanupOfAnOlderAttempt(t *testing.T) {
	for name, c := range map[string]struct {
		variable, down string
		unsure, bare   bool
	}{
		"in its text":            {"STACK_DIR", "test -d $STACK_DIR", true, true},
		"in a script":            {"STACK_DIR", "make -s down", true, false},
		"read by compose":        {"COMPOSE_FILE", "docker compose down", true, true},
		"nobody reads it":        {"STACK_DIR", "true; : STACK_DIRS", false, false},
		"no script has it":       {"STACK_DIR", "sh other.sh", false, true},
		"no script asks compose": {"COMPOSE_FILE", "sh other.sh", false, true},
		"no script is started":   {"COMPOSE_FILE", "docker rm -f x || true", false, false},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir, path, _ := composeTrial(t, "true", "true", "test -e HERE/online && "+c.down)
				if !c.bare {
					put(t, dir+"fixture/Makefile", "down:\n\t@sh ops/down.sh\n")
					put(t, dir+"fixture/ops/down.sh", ". \"$(dirname \"$0\")/lib.sh\"\n")
					put(t, dir+"fixture/ops/lib.sh", "test -d \"$STACK_DIR\"\n")
				}
				put(t, dir+"fixture/other.sh", "true\n")
				put(t, dir+"fixture/README.md", "STACK_DIR, COMPOSE_FILE, docker compose\n")
				led := func(which string, args ...string) string {
					out, _ := outputWith(t, which, dir, path, args...)
					return out
				}
				with := func(which string, args ...string) string {
					out, _ := outputWith(t, which, dir, path+"\x00"+c.variable+"="+dir+"fixture", args...)
					return out
				}
				with(order[0], "run", "trial.toml", "--no-synthesis")
				state := dir + "own/runs/a-r1/state.json"
				put(t, dir+"online", "")
				made := readJSON(state)
				delete(made, "shell_led") // as an older ajx leaves it
				delete(made, "shell_values")
				text, _ := json.Marshal(made)
				put(t, state, string(text))
				said := with(order[1], printedCleanup...)
				if !c.unsure {
					if teardownStatus(dir) != "ok" || strings.Contains(said, "older ajx made this attempt and let") {
						t.Errorf("%s\n%s", teardownStatus(dir), said)
					}
					return
				}
				told := "let its commands use " + c.variable + " as"
				again := led(order[0], printedCleanup...) // in a shell without it
				status := led(order[1], "status", "own")
				for _, text := range []string{said, again, status} {
					if teardownStatus(dir) != "failed" || !strings.Contains(text, told) || strings.Contains(text, dir+"fixture") {
						t.Errorf("%s\n%s", teardownStatus(dir), text)
					}
				}
				led(order[1], append(slices.Clone(printedCleanup), "--cleaned-by-hand")...)
				with(order[1], printedCleanup...)
				if teardownStatus(dir) != "ok" {
					t.Errorf("by hand: %v", readJSON(state)["teardown"])
				}
			})
		}
	}
}

// TestParityOlderAttemptInThePersonsProject: an older ajx let docker compose work in the
// person's own folder. What it made there while the attempt ran keeps the cleanup from
// being confirmed, also when this shell has no such variable; what the person made at
// another time does not.
func TestParityOlderAttemptInThePersonsProject(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprint(order[0], failed), func(t *testing.T) {
				dir, path, _ := composeTrial(t, "true", "true", "test -e HERE/online")
				if failed {
					data, _ := os.ReadFile(dir + "trial.toml")
					put(t, dir+"trial.toml", string(data)+"[[preflight]]\nrun = '''test -e "+dir+"online'''\n")
				}
				outputWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				made := time.Now()
				state := dir + "own/runs/a-r1/state.json"
				old := readJSON(state)
				delete(old, "shell_led")
				text, _ := json.Marshal(old)
				put(t, state, string(text))
				line := func(id string, at time.Time, project, folder string) string {
					return id + at.Format(" 2006-01-02 15:04:05 -0700 MST|") + project + "|" + folder + "\n"
				}
				theirs := line("aa", made, "mine", dir+"fixture")
				rest := line("bb", made.Add(-time.Hour), "earlier", dir+"fixture") + line("cc", made.Add(time.Hour), "later", dir+"fixture") + line("dd", made, "else", dir+"fixture-2")
				put(t, dir+"older", theirs+rest)
				put(t, dir+"online", "")
				args := printedCleanup
				if failed {
					args = []string{"run", "trial.toml", "--no-synthesis"}
				}
				said, _ := outputWith(t, order[1], dir, path, args...)
				status, _ := outputWith(t, order[0], dir, path, "status", "own")
				const told = "ran this attempt, of the project mine. ajx"
				if teardownStatus(dir) != "failed" || !strings.Contains(said, told) || !strings.Contains(status, told) {
					t.Fatalf("%s\n%s%s", teardownStatus(dir), said, status)
				}
				put(t, dir+"older", rest)
				outputWith(t, order[0], dir, path, printedCleanup...)
				if teardownStatus(dir) != "ok" {
					t.Errorf("after the removal: %v", readJSON(state)["teardown"])
				}
			})
		}
	}
}

// TestParityComposeOfAFailedPreflight: what a preflight brought up stays the attempt's
// when it is prepared again, in another folder.
func TestParityComposeOfAFailedPreflight(t *testing.T) {
	for _, byName := range []bool{true, false} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(fmt.Sprint(order[0], byName), func(t *testing.T) {
				dir, path, projects := composeTrial(t, "true", "true", "docker compose down")
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", string(data)+"[[preflight]]\nrun = '''docker compose up; test -e "+dir+"ready'''\n")
				outputWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				first := filepath.Base(util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace")))
				if byName {
					outputWith(t, order[0], dir, path, printedCleanup...)
				}
				put(t, dir+"ready", "")
				said, _ := outputWith(t, order[1], dir, path, "run", "trial.toml", "--no-synthesis")
				status, _ := outputWith(t, order[0], dir, path, "status", "own")
				remove := "docker compose -p " + first + " down -v"
				if teardownStatus(dir) != "failed" || projects() != 1 || !strings.Contains(said, remove) || !strings.Contains(status, remove) {
					t.Fatalf("%s, %d projects\n%s%s", teardownStatus(dir), projects(), said, status)
				}
				if err := exec.Command(dir+"bin/docker", strings.Fields(remove)[1:]...).Run(); err != nil {
					t.Fatal(err)
				}
				outputWith(t, order[1], dir, path, printedCleanup...)
				if teardownStatus(dir) != "ok" {
					t.Errorf("after the removal: %s", teardownStatus(dir))
				}
			})
		}
	}
}
