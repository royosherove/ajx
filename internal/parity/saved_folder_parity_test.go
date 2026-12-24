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

var printedCleanup = []string{"run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render"}

func teardownStatus(dir string) string {
	return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "teardown", "status"))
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

// fakeDocker stands for docker compose: a project is a file, named by -p, by the
// variable, or after the folder; down says ok, also when there is none. The real
// one was tried by hand (docs/GO-CLI.md says for what).
const fakeDocker = `#!/bin/sh
case "$*" in
"ps -a -q --filter label=com.docker.compose.project="*) test ! -e "HERE/projects/${5##*=}" || echo id ; exit ;;
compose*) shift ;;
*) exit ;;
esac
p=${COMPOSE_PROJECT_NAME:-$(basename "$PWD")}
test "$1" != -p || { p=$2; shift 2; }
case $1 in
up) touch "HERE/projects/$p" ;;
ps) test -e "HERE/projects/$p" ;;
down) test -e HERE/online || exit 1; rm -f "HERE/projects/$p" ;;
esac
`

func composeTrial(t *testing.T, up, check, teardown string) (dir string, projects func() int) {
	t.Helper()
	const docker = "PATH=HERE/bin:$PATH; "
	dir = printedTrial(t, docker+up, docker+check, docker+teardown, "")
	put(t, dir+"projects/other", "")
	put(t, dir+"bin/docker", strings.ReplaceAll(fakeDocker, "HERE/", dir))
	if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, func() int {
		entries, _ := os.ReadDir(dir + "projects")
		return len(entries) - 1
	}
}

// TestParityOwedComposeCleanup: a cleanup failed, its attempt is archived, and
// the command that ajx prints runs it in the saved folder. docker compose finds
// what the attempt made, by the first folder's name or by its own.
func TestParityOwedComposeCleanup(t *testing.T) {
	for name, c := range map[string][2]string{
		"plain":        {"docker compose up", "docker compose down"},
		"a script":     {"docker compose up", "sh HERE/down.sh"},
		"its own name": {"docker compose -p mine up", "docker compose -p ${COMPOSE_PROJECT_NAME:-mine} down"}, // the variable would beat it
		"both":         {"docker compose up; docker compose -p mine up", "docker compose down'''\n[[teardown]]\nrun = '''PATH=HERE/bin:$PATH; docker compose -p ${COMPOSE_PROJECT_NAME:-mine} down"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir, projects := composeTrial(t, c[0], "true", c[1])
				put(t, dir+"down.sh", "docker compose down\n")
				path := "PATH=" + dir + "bin:" + os.Getenv("PATH")
				output(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				if projects() != strings.Count(c[0], "up") || teardownStatus(dir) != "failed" || !here(dir+"own/runs/a-r1/workspace") {
					t.Fatalf("the first run: %d projects, %s", projects(), teardownStatus(dir))
				}
				put(t, dir+"online", "")
				if said, _ := output(t, order[1], dir, path, printedCleanup...); projects() != 0 || teardownStatus(dir) != "ok" || !here(dir+"projects/other") {
					t.Errorf("%d projects are left, %s\n%s", projects(), teardownStatus(dir), said)
				}
			})
		}
	}
}

// TestParityOwedDockerCheck: ajx was stopped in a check, and the attempt is
// archived. A check finds what the worker made. One that asks docker and fails is
// no verdict: a container of the attempt can see its folder no more.
func TestParityOwedDockerCheck(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for check, want := range map[string]string{"docker compose ps": "succeeded", "docker compose ps && false": "not_run", "false": "failed"} {
			t.Run(order[0]+" "+want, func(t *testing.T) {
				dir, _ := composeTrial(t, "docker compose up", "test -e HERE/second || { touch HERE/at; sleep 30; }; "+check, "")
				path := "PATH=" + dir + "bin:" + os.Getenv("PATH")
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(data), "[[teardown]]\nrun = '''PATH="+dir+"bin:$PATH; '''\n", "", 1))
				cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				appears(t, dir+"at")
				_ = cmd.Process.Signal(syscall.SIGINT)
				_ = cmd.Wait()
				put(t, dir+"second", "")
				said, _ := output(t, order[1], dir, path, "run", "trial.toml", "--no-synthesis")
				verify, _ := os.ReadFile(dir + "own/runs/a-r1/verify.json")
				if got := util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]); got != want || (want == "not_run") != strings.Contains(string(verify), "could not check: the attempt is archived") {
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
