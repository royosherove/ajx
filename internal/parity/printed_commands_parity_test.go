package parity

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// printedTrial is a trial whose worker, check and teardown are shell commands;
// HERE in them is its folder. It returns the folder with a last slash.
func printedTrial(t *testing.T, worker, check, teardown, more string) string {
	t.Helper()
	dir := realpath(t.TempDir()) + "/"
	copyTree(t, filepath.Join(example("console-demo"), "plugins"), dir+"plugins")
	put(t, dir+"task-prompt.md", "x\n")
	put(t, dir+"fixture/a.txt", "a\n")
	put(t, dir+"trial.toml", strings.ReplaceAll(`[trial]
id = "t"
product = "p"
output_dir = "own"
workspace_root = "HERE/ws"
timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[reporter]
harness = "console-demo"
[adapters.sh1]
version = ["true"]
execute = ["/bin/sh", "-c", '''`+worker+`''']
[[verify]]
name = "check"
run = '''`+check+`'''
[[teardown]]
run = '''`+teardown+`'''
[[cells]]
id = "a"
harness = "sh1"
`+more, "HERE/", dir))
	return dir
}

// typed runs a command as it was printed, with the CLI which.
func typed(t *testing.T, which, dir, command string) string {
	t.Helper()
	ajx := `ajx() { "` + goBin + `" "$@"; }; `
	if which == "py" {
		ajx = `ajx() { "` + python + `" -I "` + filepath.Join(root, "skills", "ajx", "bin", "ajx") + `" "$@"; }; `
	}
	cmd := exec.Command("/bin/sh", "-c", ajx+command)
	cmd.Dir, cmd.Env = dir, env()
	said, _ := cmd.CombinedOutput()
	return string(said)
}

func appears(t *testing.T, path string) {
	t.Helper()
	for range 600 {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never came", path)
}

func here(path string) bool { _, err := os.Lstat(path); return err == nil }

// TestParityPrintedCleanupOfACIFolder: `ajx ci --output` is stopped in the
// cleanup. Each command that is printed then cleans up in that folder, and
// none of them is needed twice.
func TestParityPrintedCleanupOfACIFolder(t *testing.T) {
	for _, reader := range []string{"py", "go"} {
		for _, from := range []string{"ci", "ci again", "status"} {
			t.Run(reader+" "+from, func(t *testing.T) {
				dir := printedTrial(t, "touch done.txt", "test -f done.txt",
					"test -e HERE/began || { touch HERE/began; sleep 30; }; rm HERE/resource", "")
				put(t, dir+"resource", "")
				var said strings.Builder
				ci := exec.Command(goBin, "ci", "trial.toml", "--output", "res out", "--skip-doctor")
				ci.Dir, ci.Env, ci.Stdout, ci.Stderr = dir, env(), &said, &said
				if err := ci.Start(); err != nil {
					t.Fatal(err)
				}
				appears(t, dir+"began")
				_ = ci.Process.Signal(syscall.SIGTERM)
				if code := endsWithin(t, ci, 60*time.Second, "ci"); code != 130 {
					t.Fatalf("exit %d\n%s", code, said.String())
				}
				text, pattern := said.String(), "`(ajx run trial.toml --output [^`]+)`"
				if from == "ci again" { // it does not repeat the cleanup, and says so beside "passed"
					text = typed(t, "go", dir, regexp.MustCompile("`(ajx ci [^`]+--skip-doctor[^`]*)`").FindStringSubmatch(text)[1])
				} else if from == "status" {
					text = runCLI(t, reader, dir, "status", "res out").stdout
					pattern = `(ajx run <trial> --output .* --stages teardown,render) `
				}
				found := regexp.MustCompile(pattern).FindStringSubmatch(text)
				if found == nil || !here(dir+"resource") {
					t.Fatalf("no command, or already clean:\n%s", text)
				}
				command := strings.NewReplacer("<trial>", "trial.toml", "<attempt>", "a-r1").Replace(found[1])
				text = typed(t, reader, dir, command)
				if after := runCLI(t, reader, dir, "status", "res out").stdout; here(dir+"resource") || here(dir+"own") || strings.Contains(after, "CLEANUP NOT") {
					t.Errorf("%s\n%s\n%s", command, text, after)
				}
			})
		}
	}
}

func TestParityRunOutput(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	for _, args := range [][]string{{"--output", "x"}, {"--output", "x", "--runs", "a-r1"}, {"--output", "", "--runs", "a-r1"}} {
		args = append([]string{"run", "trial.toml"}, args...)
		py, gov := runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
		same(t, strings.Join(args, " "), py, gov, nil)
		if gov.code != 2 || here(dir+"x") || here(dir+"own") {
			t.Errorf("%v: %+v", args, gov)
		}
	}
}

// TestParityOwedCleanupWithOtherValues: a cleanup is owed, and the trial gives
// its commands other values now. Nothing is removed and nothing recorded, until
// the values are back or the person cleaned up.
func TestParityOwedCleanupWithOtherValues(t *testing.T) {
	const tables = "auth = \"gw\"\nenv = { NAME = \"one\", PIN = \"hunter-one\" }\n[auth.gw]\ntype = \"env\"\nenv = { WHO = \"me\" }\n"
	for _, c := range []struct{ name, old, new, more, why string }{
		{"env", `"one"`, `"two"`, "", "the [env] values of a changed since"},
		{"sign-in", `"me"`, `"you"`, "", "[auth.gw] of a changed since"},
		{"no key", "[trial]\n", "[trial]\n# note\n", "", "the key to compare its [env] and [auth] values with is gone"},
		{"setup failed", `"one"`, `"two"`, "[[setup]]\nrun = \"false\"\n", "the [env] values of a changed since"},
	} {
		for _, first := range []string{"py", "go"} {
			t.Run(c.name+" "+first, func(t *testing.T) {
				dir := printedTrial(t, "touch done.txt", "test -f done.txt", "test -f HERE/online && rm HERE/res-$NAME-$WHO", tables+c.more)
				for _, name := range []string{"one-me", "two-me", "one-you"} {
					put(t, dir+"res-"+name, "")
				}
				runCLI(t, first, dir, "run", "trial.toml", "--no-synthesis")
				put(t, dir+"online", "")
				data, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(data), c.old, c.new, 1))
				if c.name == "no key" {
					_ = os.Remove(dir + ".ajx-console/settings.key")
				}
				_ = filepath.WalkDir(dir+"own", func(path string, d fs.DirEntry, err error) error {
					if text, _ := os.ReadFile(path); strings.Contains(string(text), "hunter-one") {
						t.Errorf("%s holds the value", path)
					}
					return err
				})
				state := func() string { data, _ := os.ReadFile(dir + "own/runs/a-r1/state.json"); return string(data) }
				before := state()
				all := func() bool { return here(dir+"res-one-me") && here(dir+"res-two-me") && here(dir+"res-one-you") }
				commands := [][]string{{"--runs", "a-r1", "--stages", "teardown,render"}, {"--runs", "a-r1", "--stages", "teardown,release,archive"}}
				if c.more != "" {
					commands = append(commands, nil, []string{"--runs", "a-r1", "--stages", "release,archive"})
				}
				for _, args := range commands {
					args = append([]string{"run", "trial.toml"}, args...)
					py, gov := runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
					same(t, strings.Join(args, " "), py, gov, nil)
					if gov.code != 2 || !strings.Contains(gov.stderr, c.why) || !all() || state() != before {
						t.Fatalf("%v: %+v", args, gov)
					}
				}
				hand := regexp.MustCompile("`(ajx run [^`]+--cleaned-by-hand)`").FindStringSubmatch(runCLI(t, "go", dir, append([]string{"run", "trial.toml"}, commands[0]...)...).stderr)
				if c.name == "sign-in" {
					said := typed(t, first, dir, strings.Replace(hand[1], "<trial>", "trial.toml", 1))
					if !all() || !strings.Contains(state(), "by_hand") {
						t.Errorf("by hand: %s", said)
					}
					return
				}
				put(t, dir+"trial.toml", string(data))
				r := runCLI(t, first, dir, append([]string{"run", "trial.toml"}, commands[0]...)...)
				if here(dir+"res-one-me") || !here(dir+"res-two-me") {
					t.Errorf("the values are back: %+v", r)
				}
			})
		}
	}
}

// TestParityChecksWithoutTheWorkersServer: ajx was stopped in a check, and the
// server that the worker left is gone when the checks are asked again, ended
// by ajx or by a restart. A check that looks for it, or wants it gone, says
// nothing then; one about a file does. While the server lives, all of them do.
func TestParityChecksWithoutTheWorkersServer(t *testing.T) {
	const second = "[[verify]]\nname = \"second\"\nrun = 'CHECK kill -0 $(cat HERE/server)'\n[[verify]]\nname = \"file\"\nrun = \"grep -q right made.txt\"\n"
	for _, c := range []struct{ how, check, want string }{
		{"grace", "", `not_run`}, {"grace", "!", `not_run`}, {"boot", "", `not_run`}, {"boot", "!", `not_run`},
		{"kill", "", `succeeded`}, {"kill", "!", `partial`},
	} {
		for _, pair := range [][2]string{{"go", "go"}, {"go", "py"}, {"py", "go"}, {"py", "py"}} {
			first, again := pair[0], pair[1]
			if c.how == "grace" && first == "py" {
				continue // it has no ci
			}
			t.Run(c.how+" "+c.check+" "+first+" "+again, func(t *testing.T) {
				dir := printedTrial(t, "echo right > made.txt; sleep 300 > /dev/null 2>&1 & echo $! > HERE/server",
					"test -e HERE/began || { touch HERE/began; sleep 30; }", "true", strings.Replace(second, "CHECK", c.check, 1))
				argv := []string{goBin}
				if first == "py" {
					argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
				}
				if argv = append(argv, "run", "trial.toml"); c.how == "grace" {
					argv = []string{goBin, "ci", "trial.toml", "--skip-doctor", "--timeout-grace", "0"}
				}
				ajx := exec.Command(argv[0], argv[1:]...)
				ajx.Dir, ajx.Env = dir, env()
				if err := ajx.Start(); err != nil {
					t.Fatal(err)
				}
				appears(t, dir+"began")
				time.Sleep(200 * time.Millisecond)
				server := pidIn(dir + "server")
				defer syscall.Kill(server, syscall.SIGKILL)
				if c.how == "grace" {
					_ = ajx.Process.Signal(syscall.SIGTERM)
				} else {
					_ = ajx.Process.Kill()
				}
				endsWithin(t, ajx, 60*time.Second, c.how)
				if c.how == "boot" {
					_ = syscall.Kill(server, syscall.SIGKILL)
					time.Sleep(300 * time.Millisecond)
				}
				said := runCLI(t, again, dir, "run", "trial.toml", "--no-synthesis")
				verify := readJSON(dir + "own/runs/a-r1/verify.json")
				if verify["outcome"] != c.want {
					t.Errorf("%v, want %s\n%s\n%v", verify["outcome"], c.want, said.stdout, verify["checks"])
				}
			})
		}
	}
}

// TestParityFilesThatWaitForTheCleanup: the workspace stays where it is until
// the teardown ended well. status names the command that does it, not one that
// leaves everything as it is.
func TestParityFilesThatWaitForTheCleanup(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "touch done.txt", "test -f done.txt", "test -e HERE/fixed", "")
		put(t, dir+".gitignore", ".env\n")
		put(t, dir+"fixture/.env", "K=made-up\n")
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		py, gov := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
		same(t, "status", py, gov, nil)
		found := regexp.MustCompile("a-r1: the worker's files stay in .*`(ajx run <trial>[^`]+)`").FindStringSubmatch(gov.stdout)
		if found == nil {
			t.Fatalf("%s: %s", which, gov.stdout)
		}
		put(t, dir+"fixed", "")
		said := typed(t, which, dir, strings.Replace(found[1], "<trial>", "trial.toml", 1))
		if after := runCLI(t, which, dir, "status", "trial.toml").stdout; !here(dir+"own/runs/a-r1/workspace/done.txt") || strings.Contains(after, "files stay") || strings.Contains(after, "CLEANUP NOT") {
			t.Errorf("%s: %s\n%s", which, said, after)
		}
	}
}
