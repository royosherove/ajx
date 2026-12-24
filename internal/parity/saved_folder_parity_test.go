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

func outputWith(t *testing.T, which, dir, variable string, args ...string) (string, int) {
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

// fakeDocker stands for docker compose: a project is a file, named by -p or after
// the folder that $PWD tells; down says ok, also when there is none. The real one
// was tried by hand (docs/GO-CLI.md says for what).
const fakeDocker = `#!/bin/sh
shift
p=$(basename "$PWD")
test "$1" != -p || { p=$2; shift 2; }
case $1 in
up) touch "HERE/projects/$p" ;;
ps) test -e "HERE/projects/$p" ;;
exec) exit 1 ;;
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

func firstFolder(dir string) string {
	return util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace"))
}

// TestParityOwedComposeCleanup: a cleanup failed, its attempt is archived, and
// the command that ajx prints runs it in the saved folder. docker compose finds
// what the attempt made: the command came there by the first folder's path.
func TestParityOwedComposeCleanup(t *testing.T) {
	const down, walk = "docker compose down", "test -n \"$(find \"$PWD\" -name name)\""
	for name, c := range map[string][2]string{
		"plain":        {"docker compose up", down},
		"its own name": {"docker compose -p mine up", "docker compose -p mine down"},
		"walks":        {"docker compose up; echo x > name", walk + " && " + down},
		"both":         {"docker compose up; docker compose -p mine up; mkdir sub; cd sub; docker compose up", down + "; docker compose -p mine down; cd sub && " + down},
		"by its path":  {"docker compose up; echo $PWD > path", down + " && test -e \"$(cat path)/path\"'''\n[[teardown]]\nrun = '''test -n \"$(find \"$PWD\" -name path)\""},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir, projects := composeTrial(t, c[0], "true", c[1])
				runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				if projects() != strings.Count(c[0], "up") || teardownStatus(dir) != "failed" || !here(dir+"own/runs/a-r1/workspace") {
					t.Fatalf("the first run: %d projects, %s", projects(), teardownStatus(dir))
				}
				put(t, dir+"online", "")
				r := runCLI(t, order[1], dir, printedCleanup...)
				if _, err := os.Lstat(firstFolder(dir)); projects() != 0 || teardownStatus(dir) != "ok" || !here(dir+"projects/other") || err == nil {
					t.Errorf("%d projects are left, %s, the link: %v\n%s%s", projects(), teardownStatus(dir), err, r.stdout, r.stderr)
				}
			})
		}
	}
}

// TestParityOwedCleanupByAScript: ajx does not see whether a script starts docker
// compose. The script works in the saved folder, not on a link to it, and ajx says
// what compose would miss, and how to remove it.
func TestParityOwedCleanupByAScript(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		t.Run(order[0], func(t *testing.T) {
			dir, _ := composeTrial(t, "docker compose up", "true", "test -e HERE/online && sh HERE/down.sh")
			put(t, dir+"fixture/compose.yaml", "services: {}\n")
			put(t, dir+"down.sh", "test ! -L \"${PWD%/}\" && docker compose down\n")
			first := runCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"online", "")
			r := runCLI(t, order[1], dir, printedCleanup...)
			told := "`docker compose -p " + filepath.Base(firstFolder(dir)) + " down`"
			if strings.Contains(first.stdout, "NOTE this cleanup") || !strings.Contains(r.stdout, told) || teardownStatus(dir) != "ok" {
				t.Errorf("%s\n%s%s", teardownStatus(dir), r.stdout, r.stderr)
			}
		})
	}
}

// TestParityOwedDockerCheck: ajx was stopped in a check, and the attempt is
// archived. A check finds what the worker made. One that looks into a container
// is no verdict when the workspace went to another disk: the container sees no files.
func TestParityOwedDockerCheck(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, c := range [][3]string{{"docker compose ps", "same disk", "succeeded"}, {"docker compose exec db true", "same disk", "failed"},
			{"sh HERE/plain.sh", "same disk", "succeeded"},
			{"docker compose ps", "other disk", "succeeded"}, {"docker compose exec db true", "other disk", "not_run"}, {"docker run x bundle exec y | false", "other disk", "failed"}} {
			t.Run(strings.Join(append(c[:], order[0]), " "), func(t *testing.T) {
				dir, _ := composeTrial(t, "docker compose up", "test -e HERE/second || { touch HERE/at; sleep 30; }; "+c[0], "")
				data, _ := os.ReadFile(dir + "trial.toml")
				text := strings.Replace(string(data), "[[teardown]]\nrun = '''PATH="+dir+"bin:$PATH; '''\n", "", 1)
				if c[1] == "other disk" {
					var here, there syscall.Stat_t
					other, err := os.MkdirTemp("/dev/shm", "ajx-test-")
					if err != nil || syscall.Stat(dir, &here) != nil || syscall.Stat(other, &there) != nil || here.Dev == there.Dev {
						_ = os.Remove(other)
						t.Skip("no second file system")
					}
					t.Cleanup(func() { _ = os.RemoveAll(other) })
					text = strings.Replace(text, dir+"ws", other, 1)
				}
				put(t, dir+"trial.toml", text)
				put(t, dir+"plain.sh", "test ! -L \"${PWD%/}\"\n") // a Go program walks from $PWD, and not into a link
				cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				appears(t, dir+"at")
				_ = cmd.Process.Signal(syscall.SIGINT)
				_ = cmd.Wait()
				put(t, dir+"second", "")
				r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
				verify, _ := os.ReadFile(dir + "own/runs/a-r1/verify.json")
				if got := util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]); got != c[2] || (c[2] == "not_run") != strings.Contains(string(verify), "could not check: the archive took the workspace to another disk") {
					t.Errorf("%s: %s\n%s%s", got, verify, r.stdout, r.stderr)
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
