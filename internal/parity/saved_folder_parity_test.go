package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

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

// outputWith does what a person does: when ajx names the command that puts the files of an
// attempt back at their first place, it is run word for word, and the ajx command again.
func outputWith(t *testing.T, which, dir, variable string, args ...string) (string, int) {
	t.Helper()
	said, code := onceWith(t, which, dir, variable, args...)
	if putBack(t, said) {
		said, code = onceWith(t, which, dir, variable, args...)
	}
	return said, code
}

func putBack(t *testing.T, said string) (done bool) {
	t.Helper()
	for _, line := range strings.Split(said, "\n") {
		if strings.HasPrefix(line, "  ") && strings.Contains(line, "mkdir -m 700 ") {
			if out, err := exec.Command("/bin/sh", "-c", line).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", line, err, out)
			}
			done = true
		}
	}
	return done
}

// TestParityStatusNamesTheStepBeforeAFailedCleanup: the files are in the reports, so the cleanup that status advises
// waits for them. status names that step first, and then its command works at the first try.
func TestParityStatusNamesTheStepBeforeAFailedCleanup(t *testing.T) {
	for _, edit := range [][2]string{{"", ""}, {"id = \"a\"", "id = \"b\""}} {
		for _, which := range []string{"py", "go"} {
			dir := printedTrial(t, "true", "true", "echo x >> HERE/cleaned; [ -e HERE/online ]", "")
			runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"online", "")
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), edit[0], edit[1], 1))
			said := map[string]string{}
			for _, asked := range []string{"py", "go"} {
				said[asked] = runCLI(t, asked, dir, "status", "trial.toml").stdout
			}
			diff(t, "status", said["py"], said["go"])
			if !strings.Contains(said["go"], "\nFirst: a-r1: its cleanup does not run now. ") || !putBack(t, said["go"]) {
				t.Fatalf("%s %v:\n%s", which, edit, said["go"])
			}
			if after := runCLI(t, which, dir, "status", "trial.toml").stdout; strings.Contains(after, "First: ") || !strings.Contains(after, "NOT CONFIRMED") {
				t.Errorf("%s %v, the files are back:\n%s", which, edit, after)
			}
			r := runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render")
			if readFile(dir+"cleaned") != "x\nx\n" || strings.Contains(r.stdout+r.stderr, "NOT CONFIRMED") {
				t.Errorf("%s %v: cleaned %q\n%s%s", which, edit, readFile(dir+"cleaned"), r.stdout, r.stderr)
			}
		}
	}
}

// TestParityStatusSaysThatOtherValuesHoldTheCleanupUp: before the files count, the cleanup is refused for its values.
func TestParityStatusSaysThatOtherValuesHoldTheCleanupUp(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "[ -e HERE/online ] && rm HERE/res-$WHO", "env = { WHO = \"me\" }\n")
		put(t, dir+"res-me", "")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "\"me\"", "\"you\"", 1))
		py, goes := runCLI(t, "py", dir, "status", "trial.toml").stdout, runCLI(t, "go", dir, "status", "trial.toml").stdout
		diff(t, "status", py, goes)
		if _, first, _ := strings.Cut(goes, "\nFirst: a-r1: its cleanup does not run now: "); !strings.Contains(first, "Put the values back") || strings.Contains(first, "mkdir") {
			t.Errorf("%s:\n%s", which, goes)
		}
	}
}

func onceWith(t *testing.T, which, dir, variable string, args ...string) (string, int) {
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

// fakeDocker stands for docker compose, and for what ajx asks docker: a project is a
// file, named by -p or after the folder. down says ok, also when there is none. The real
// one was tried by hand (docs/GO-CLI.md says for what).
const fakeDocker = `#!/bin/sh
test ! -e HERE/silent || exit 1
case "$*" in
"ps -q") cut -s -d' ' -f2 HERE/mounts 2>/dev/null | head -1; exit ;;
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
// command that ajx prints runs it again. ajx changes no command, and says ok only when
// docker has nothing left of the attempt.
func TestParityOwedComposeCleanup(t *testing.T) {
	for name, c := range map[string]struct{ up, down, told string }{
		"plain":            {"docker compose up", "docker compose down", ""},
		"a script":         {"docker compose up", "sh HERE/down.sh", ""},
		"nothing at all":   {"docker compose up", "true", "OWN"},
		"no answer":        {"docker compose up", "(docker compose down || true)", "docker did not answer"},
		"its own name":     {"docker compose -p mine up", "docker compose -p mine down", ""},
		"nothing removes":  {"docker compose -p mine up", "true", "of the project mine; others can use"},
		"no docker at all": {"true", "true", ""},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir, path, projects := composeTrial(t, c.up, "true", `test -e HERE/online && echo ran >> HERE/ran && test "$PWD" = "$(pwd -P)" && test "$(basename "$PWD")" != workspace && `+c.down)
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
		for _, c := range [][3]string{{"docker compose up", "docker compose ps", "succeeded"}, {"docker compose up", "false", "not_run"},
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
				want, words := c[2], "could not check: it was asked after the files went into the reports"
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
// name, and waits until the person says that today's value is right.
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
			const told = "its cleanup was not run: STACK_NAME has another value than when this attempt began"
			if r := run("go", printedCleanup...); strings.Contains(r.stdout, "WARNING the cleanup") || teardownStatus(dir) != "ok" {
				t.Errorf("the same shell: %+v", r)
			}
			stack = "hunter-two"
			py, gov := run("py", printedCleanup...), run("go", printedCleanup...)
			same(t, "another shell", py, gov, nil)
			ran, _ := os.ReadFile(dir + "ran")
			if gov.code != 2 || !strings.Contains(gov.stdout, told) || strings.Contains(gov.stdout, "hunter-") || strings.Contains(string(ran), "hunter-two") {
				t.Errorf("another shell: %+v", gov)
			}
			way := regexp.MustCompile("`(touch [^`]+)`").FindStringSubmatch(gov.stdout)
			if way == nil || exec.Command("/bin/sh", "-c", way[1]).Run() != nil {
				t.Fatalf("no way on: %s", gov.stdout)
			}
			if r := run(first, printedCleanup...); r.code == 2 || strings.Contains(r.stdout, "WARNING the cleanup") {
				t.Errorf("after the touch: %+v", r)
			}
			if ran, _ = os.ReadFile(dir + "ran"); !strings.Contains(string(ran), "hunter-two") {
				t.Errorf("after the touch it ran %q", ran)
			}
			stack = "hunter-three"
			if r := run("go", printedCleanup...); r.code != 2 { // the yes was for that value alone
				t.Errorf("a third value: %+v", r)
			}
			_ = os.Remove(dir + ".ajx-console/settings.key")
			py, gov = run("py", printedCleanup...), run("go", printedCleanup...)
			if same(t, "no key", py, gov, nil); gov.code != 2 || !strings.Contains(gov.stdout, "STACK_NAME cannot be compared") {
				t.Errorf("no key: %+v", gov)
			}
		})
	}
}

// TestParityOwedCheckBesideAContainer: the workspace was copied to another disk, or put back
// since, and a container of the worker keeps the folder that was there first. An owed check that asks a server
// is no verdict then; every other one is.
func TestParityOwedCheckBesideAContainer(t *testing.T) {
	for name, c := range map[string]struct {
		mount, check string
		other        bool
		want         string
	}{
		"it asks a server":           {"HOME/public", "curl -s http://127.0.0.1:1/", true, "not_run"},
		"it wants an answer to fail": {"HOME", "! curl -s http://127.0.0.1:1/", true, "not_run"},
		"another folder":             {"HOME-2", "curl -s http://127.0.0.1:1/", true, "failed"},
		"it asks no server":          {"HOME", "make -s test", true, "failed"},
		"right and asks no server":   {"HOME", "! grep -q x a.txt", true, "succeeded"},
		"the folder was put back":    {"HOME", "curl -s http://127.0.0.1:1/", false, "not_run"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				if runtime.GOOS != "linux" {
					t.Skip("ajx cannot tell there that all of the worker has ended, and says that first")
				}
				dir, path, _ := composeTrial(t, "true", "test -e HERE/second || { touch HERE/at; sleep 30; }; "+c.check, "true")
				put(t, dir+"fixture/Makefile", "test:\n\t@false\nup:\n\tdocker compose up\n")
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
// with a path into the person's project, this one points it at the workspace. An owed
// cleanup of such an attempt is not confirmed, whatever it reads, until the person says so:
// also in the other CLI, in a shell without the variable, and after a new prepare.
func TestParityCleanupOfAnOlderAttempt(t *testing.T) {
	for name, c := range map[string]struct {
		preflight, first string
		variable, older  bool
	}{
		"in its cleanup":        {"", "run", true, true},
		"in its preflight":      {"test -e HERE/online", "run", true, true},
		"named first":           {"test -e HERE/online", "cleanup", true, true},
		"without the variable":  {"", "run", false, true},
		"one of this ajx's own": {"", "run", true, false},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				dir := printedTrial(t, "true", "true", "test -e HERE/online", "")
				if c.preflight != "" {
					data, _ := os.ReadFile(dir + "trial.toml")
					put(t, dir+"trial.toml", string(data)+"[[preflight]]\nrun = '''"+strings.ReplaceAll(c.preflight, "HERE/", dir)+"'''\n")
				}
				shell := "OTHER=x"
				if c.variable {
					shell = "STACK_DIR=" + dir + "fixture"
				}
				run := func(which, variable string, args ...string) string {
					out, _ := outputWith(t, which, dir, variable, args...)
					return out
				}
				all, state := []string{"run", "trial.toml", "--no-synthesis"}, dir+"own/runs/a-r1/state.json"
				run(order[0], shell, all...)
				begun := readJSON(state)["run_token"]
				if c.older { // as an older ajx leaves it
					made := readJSON(state)
					delete(made, "shell_led")
					text, _ := json.Marshal(made)
					put(t, state, string(text))
				}
				if c.first != "run" { // a cleanup that fails still marks it, and the next shell has no such variable
					run(order[1], shell, printedCleanup...)
					shell = "OTHER=x"
				}
				put(t, dir+"online", "")
				args := printedCleanup
				if c.preflight != "" {
					args = all
				}
				said := run(order[1], shell, args...)
				const told = "an older ajx began this attempt; STACK_DIR led its commands"
				if !c.variable || !c.older {
					if teardownStatus(dir) != "ok" || strings.Contains(said, "older ajx began") {
						t.Errorf("%s\n%s", teardownStatus(dir), said)
					}
					return
				}
				again := run(order[0], "OTHER=x", printedCleanup...)
				status := run(order[1], "OTHER=x", "status", "own")
				for _, text := range []string{said, again, status} {
					if teardownStatus(dir) != "failed" || !strings.Contains(text, told) || strings.Contains(text, dir+"fixture") {
						t.Errorf("%s\n%s", teardownStatus(dir), text)
					}
				}
				run(order[1], shell, append(slices.Clone(printedCleanup), "--cleaned-by-hand")...)
				run(order[0], "STACK_DIR="+dir+"fixture", printedCleanup...)
				status = run(order[1], shell, "status", "own")
				if way := regexp.MustCompile("`(ajx run [^`]*/ajx/kept/[^`]*--stages [^`]+)`").FindStringSubmatch(status); way != nil && readJSON(state)["run_token"] != begun {
					// Its preflight had failed, so it was prepared anew: what the first one made has a token of its own, and is asked about too.
					typed(t, order[0], dir, way[1]+" --cleaned-by-hand")
					status = run(order[1], shell, "status", "own")
				}
				if teardownStatus(dir) != "ok" || strings.Contains(status, "older ajx began") {
					t.Errorf("by hand: %v\n%s", readJSON(state)["teardown"], status)
				}
			})
		}
	}
}

// TestParityComposeOfAFailedPreflight: what a preflight brought up stays the attempt's
// when it is prepared again, in another folder.
func TestParityComposeOfAFailedPreflight(t *testing.T) {
	for _, byName := range []string{"", "by name", "removed, and again"} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(order[0]+" "+strings.ReplaceAll(byName, ",", ""), func(t *testing.T) {
				dir, path, projects := composeTrial(t, "true", "true", "docker compose down")
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", string(data)+"[[preflight]]\nrun = '''docker compose up; test -e "+dir+"ready'''\n")
				outputWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
				project := func() string {
					return filepath.Base(util.S(util.Get(readJSON(dir+"own/runs/a-r1/state.json"), "paths", "workspace")))
				}
				first := project()
				if byName != "" {
					outputWith(t, order[0], dir, path, printedCleanup...)
				}
				if byName == "removed, and again" { // that cleanup is confirmed, and says nothing about the next preflight
					_ = exec.Command(dir+"bin/docker", "compose", "-p", first, "down").Run()
					outputWith(t, order[1], dir, path, printedCleanup...)
					if teardownStatus(dir) != "ok" {
						t.Errorf("removed: %s", teardownStatus(dir))
					}
					outputWith(t, order[0], dir, path, "run", "trial.toml", "--no-synthesis")
					first = project()
				}
				put(t, dir+"ready", "")
				said, _ := outputWith(t, order[1], dir, path, "run", "trial.toml", "--no-synthesis")
				status, _ := outputWith(t, order[0], dir, path, "status", "own")
				if byName == "by name" { // that cleanup found what the preflight had made
					if teardownStatus(dir) != "ok" || projects() != 0 {
						t.Errorf("%s, %d projects\n%s", teardownStatus(dir), projects(), said)
					}
					return
				}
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

// TestParityNoOwedCommandRunsInTheReports: the person's own things are one named `workspace`
// and what a tool finds in the folders above the reports (climb stands for compose, npm, cargo).
func TestParityNoOwedCommandRunsInTheReports(t *testing.T) {
	const climb = `d=$PWD; until test -e "$d/project.file" || test "$d" = /; do d=$(dirname "$d"); done; `
	for name, c := range map[string]struct{ check, teardown, want string }{
		"a cleanup by name":     {"true", `rm -r HERE/things/"$(basename "$PWD")"`, "ok"},
		"a cleanup that climbs": {"true", climb + `test "$d" != / && rm -r "$d/things"`, "failed"},
		"a check that climbs":   {climb + `test -e "$d/things/workspace"`, "", "failed"},
		"a right check":         {"test -e made", "", "succeeded"},
	} {
		for _, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
			t.Run(name+" "+order[0], func(t *testing.T) {
				check, teardown := c.check, "test -e HERE/second && { "+c.teardown+"; }"
				if c.teardown == "" {
					check = "test -e HERE/second || { touch HERE/at; sleep 30; }; " + check
				}
				dir := printedTrial(t, `touch made; mkdir -p HERE/things/"$(basename "$PWD")"`, check, teardown, "")
				put(t, dir+"things/workspace/of-the-person", "")
				put(t, dir+"own/project.file", "") // above the reports of the attempt, not above its first place
				put(t, dir+"own/things/workspace/of-the-person", "")
				if c.teardown == "" {
					data, _ := os.ReadFile(dir + "trial.toml")
					before, after, _ := strings.Cut(string(data), "[[teardown]]\n")
					_, after, _ = strings.Cut(after, "\n")
					put(t, dir+"trial.toml", before+after)
				}
				args := []string{"run", "trial.toml", "--no-synthesis"}
				cmd := startCLIWith(t, order[0], dir, "A=b", args...)
				if c.teardown == "" {
					appears(t, dir+"at")
					_ = cmd.Process.Signal(syscall.SIGINT)
				} else {
					args = printedCleanup
				}
				_ = cmd.Wait()
				put(t, dir+"second", "")
				before, _ := os.ReadFile(dir + "own/runs/a-r1/state.json")
				py, code := onceWith(t, "py", dir, "A=b", args...)
				gov, goCode := onceWith(t, "go", dir, "A=b", args...)
				after, _ := os.ReadFile(dir + "own/runs/a-r1/state.json")
				want, untouched := 2, string(before) == string(after) && py == gov
				if c.teardown == "" { // a plain run does all but the checks
					want, untouched = 1, !here(dir+"own/runs/a-r1/verify.json")
				}
				if code != want || goCode != want || !untouched || !strings.Contains(py, "mkdir -m 700 ") || !strings.Contains(gov, "mkdir -m 700 ") {
					t.Fatalf("%d %d\n%s\n%s", code, goCode, py, gov)
				}
				said, _ := outputWith(t, order[1], dir, "A=b", args...)
				state := readJSON(dir + "own/runs/a-r1/state.json")
				got := teardownStatus(dir)
				if c.teardown == "" {
					got = util.S(readJSON(dir + "own/runs/a-r1/verify.json")["outcome"])
				}
				if runtime.GOOS != "linux" && c.teardown == "" && c.want == "failed" {
					c.want = "not_run" // ajx cannot tell there that all of the worker has ended, and says that first
				}
				if got != c.want || !here(dir+"things/workspace/of-the-person") || !here(dir+"own/things/workspace/of-the-person") || !here(dir+"own/runs/a-r1/workspace/made") {
					t.Errorf("%s: %v\n%s", got, state["teardown"], said)
				}
				if own := filepath.Base(util.S(util.Get(state, "paths", "workspace"))); c.want == "ok" && here(dir+"things/"+own) {
					t.Error("the attempt's own thing is still there")
				}
			})
		}
	}
}
