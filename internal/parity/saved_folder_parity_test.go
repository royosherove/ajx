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

// fakeDocker writes down which project name it was given, and fails until the
// file "online" is there. (docker compose 5.8.1 itself: the name it gives a
// folder, and what beats that name, were tried by hand for each case below.)
const fakeDocker = "#!/bin/sh\necho \"${COMPOSE_PROJECT_NAME-none}\" >> HERE/named\ntest -e HERE/online\n"

// TestParityOwedComposeCleanup: a cleanup failed, its attempt is archived, and
// the command that ajx prints runs it in the saved folder. docker compose gets
// the project name of the first one, unless the name comes from elsewhere.
func TestParityOwedComposeCleanup(t *testing.T) {
	const down = "docker compose down -v"
	for name, c := range map[string]struct{ files, command, want string }{
		"plain":           {"compose.yaml", down, "first"},
		"a script":        {"docker-compose.yml", "sh -c 'docker compose down'", "first"},
		"a file on top":   {"prod.yaml", "docker compose -f ./prod.yaml down", "first"},
		"by PWD":          {"prod.yaml", "docker compose --file=\"$PWD/prod.yaml\" down", "first"},
		"a file below":    {"compose.yaml sub/c.yaml", "docker compose -f sub/c.yaml down", "none"},
		"a folder below":  {"compose.yaml sub/c.yaml", "docker compose --project-directory sub down", "none"},
		"it goes below":   {"compose.yaml sub/c.yaml", "cd sub && docker compose down", "none"},
		"no compose file": {"", down, "none"},
		"its own name":    {"compose.yaml name:", down, "none"},
		"in .env":         {"compose.yaml .env", down, "none"},
		"in another .env": {"compose.yaml my.env", "docker compose --env-file my.env down", "none"},
		"from the shell":  {"compose.yaml", down, "mine"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir := printedTrial(t, "true", "true", "PATH=HERE/bin:$PATH; "+c.command, "")
				put(t, dir+"bin/docker", strings.ReplaceAll(fakeDocker, "HERE/", dir))
				if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
					t.Fatal(err)
				}
				for _, file := range strings.Fields(c.files) {
					switch text := "services: {}\n"; {
					case file == "name:":
						put(t, dir+"fixture/compose.yaml", "name: shop\n"+text)
					case strings.HasSuffix(file, ".env"):
						put(t, dir+"fixture/"+file, "COMPOSE_PROJECT_NAME=mine\n")
					default:
						put(t, dir+"fixture/"+file, text)
					}
				}
				variable := "OTHER=1"
				if c.want == "mine" {
					variable = "COMPOSE_PROJECT_NAME=mine"
				}
				output(t, order[0], dir, variable, "run", "trial.toml", "--no-synthesis")
				first := filepath.Base(util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace")))
				if teardownStatus(dir) != "failed" || !here(dir+"own/runs/a-r1/workspace") {
					t.Fatalf("the first run: %s", teardownStatus(dir))
				}
				put(t, dir+"online", "")
				said, _ := output(t, order[1], dir, variable, printedCleanup...)
				before := "none"
				if c.want == "mine" {
					before = "mine"
				}
				want := before + "\n" + strings.Replace(c.want, "first", first, 1) + "\n"
				if named, _ := os.ReadFile(dir + "named"); string(named) != want || teardownStatus(dir) != "ok" {
					t.Errorf("%s: compose got %q, not %q\n%s", teardownStatus(dir), named, want, said)
				}
			})
		}
	}
}

// TestParityOwedDockerCheck: ajx was stopped in a check, and the attempt is
// archived. What docker says about it now is no verdict; other checks run.
func TestParityOwedDockerCheck(t *testing.T) {
	for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		for _, docker := range []bool{true, false} {
			t.Run(order[0]+map[bool]string{true: " docker", false: ""}[docker], func(t *testing.T) {
				check := "test -e HERE/second || { touch HERE/at; sleep 30; }"
				if docker {
					check += "; docker compose ps"
				}
				dir := printedTrial(t, "true", check, "", "")
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(data), "[[teardown]]\nrun = ''''''\n", "", 1))
				cmd := startCLI(t, order[0], dir, "run", "trial.toml", "--no-synthesis")
				appears(t, dir+"at")
				_ = cmd.Process.Signal(syscall.SIGINT)
				_ = cmd.Wait()
				put(t, dir+"second", "")
				r := runCLI(t, order[1], dir, "run", "trial.toml", "--no-synthesis")
				verify, _ := os.ReadFile(dir + "own/runs/a-r1/verify.json")
				want := map[bool]string{true: "not_run", false: "succeeded"}[docker]
				if got := util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"]); got != want || docker != strings.Contains(string(verify), "could not check: the attempt is archived") {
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
