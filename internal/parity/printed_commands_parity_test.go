package parity

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
		for _, from := range []string{"ci", "ci again", "status", "renamed", "broken"} {
			t.Run(reader+" "+from, func(t *testing.T) {
				dir := printedTrial(t, "touch done.txt", "test -f done.txt",
					"test -e HERE/began || { touch HERE/began; sleep 30; }; rm HERE/resource", "")
				put(t, dir+"resource", "")
				out := "res out"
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
				} else if from != "ci" {
					trial, _ := os.ReadFile(dir + "trial.toml")
					if from == "renamed" {
						_ = os.Rename(dir+"res out", dir+"kept")
						out = "kept"
					} else if from == "broken" {
						put(t, dir+"trial.toml", "[")
					}
					text = runCLI(t, reader, dir, "status", out).stdout
					put(t, dir+"trial.toml", string(trial))
					pattern = `(ajx run <trial> --output .* --stages teardown,render) `
				}
				found := regexp.MustCompile(pattern).FindStringSubmatch(text)
				if found == nil || !here(dir+"resource") {
					t.Fatalf("no command, or already clean:\n%s", text)
				}
				command := strings.NewReplacer("<trial>", "trial.toml", "<attempt>", "a-r1").Replace(found[1])
				if text = typed(t, reader, dir, command); putBack(t, text) { // its files are in the reports
					text = typed(t, reader, dir, command)
				}
				if after := runCLI(t, reader, dir, "status", out).stdout; here(dir+"resource") || here(dir+"own") || strings.Contains(after, "CLEANUP NOT") {
					t.Errorf("%s\n%s\n%s", command, text, after)
				}
			})
		}
	}
}

// TestParityEachLineOfASetupThatWasCutNamesItsFolder: the attempts are in another folder than the trial file names. Without
// --output the printed cleanup would work on an attempt of the same name in that one.
func TestParityEachLineOfASetupThatWasCutNamesItsFolder(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "sh down.sh", "[[setup]]\nrun = \"test ! -e HERE/slow || { touch HERE/began; sleep 30; }\"\n[[setup]]\nrun = \"true\"\n")
		put(t, dir+"fixture/down.sh", "true\n")
		twice := strings.Replace(readFile(dir+"trial.toml"), "[trial]", "[trial]\nrepetitions = 2", 1)
		put(t, dir+"trial.toml", twice)
		runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1")
		put(t, dir+"trial.toml", strings.Replace(twice, `output_dir = "own"`, `output_dir = "other"`, 1))
		put(t, dir+"slow", "")
		args := []string{goBin}
		if which == "py" {
			args = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
		}
		var said strings.Builder
		cmd := exec.Command(args[0], append(args[1:], "run", "trial.toml", "--output", "own", "--runs", "a-r2")...)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env(), &said, &said
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		appears(t, dir+"began")
		_ = cmd.Process.Signal(syscall.SIGINT)
		_ = endsWithin(t, cmd, 60*time.Second, "run")
		if text := said.String(); !strings.Contains(text, "commands had started can still be there") || !strings.Contains(text, "`ajx run <trial> --output ") || strings.Contains(text, "ajx run <trial> --runs") {
			t.Errorf("%s: a line without the folder\n%s", which, text)
		}
	}
}

// TestParityThePrintedSearchFollowsALinkedRunsFolder: grep passes by a link that lies in the folder it is given.
func TestParityThePrintedSearchFollowsALinkedRunsFolder(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "echo pumpkin-lantern", "true", "true", "")
		if err := errors.Join(os.MkdirAll(dir+"own", 0o755), os.Mkdir(dir+"disk", 0o755), os.Symlink(dir+"disk", dir+"own/runs")); err != nil {
			t.Fatal(err)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		raw := dir + "own/runs/a-r1/execute.raw.jsonl"
		put(t, raw, strings.ReplaceAll(readFile(raw), "pumpkin-lantern", "gone"))
		again := runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "normalize")
		found := regexp.MustCompile("`(grep -rlF 'part-of-it' [^`]+)`").FindStringSubmatch(again.stdout + again.stderr)
		if found == nil {
			t.Fatalf("%s: no search is printed\n%s%s", which, again.stdout, again.stderr)
		}
		if named := typed(t, which, dir, strings.Replace(found[1], "part-of-it", "pumpkin", 1)); !strings.Contains(named, "/a-r1/report.html") {
			t.Errorf("%s: %s names only\n%s", which, found[1], named)
		}
	}
}

func TestParityRunOutput(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	runCLI(t, "go", dir, "run", "trial.toml", "--dry-run") // a plan and no attempt: nothing is started there
	_ = os.Rename(dir+"own", dir+"plan")
	for _, args := range [][]string{{"--output", "plan", "--runs", "a-r1"}, {"--output", "x"}, {"--output", "x", "--runs", "a-r1"}, {"--output", "", "--runs", "a-r1"}} {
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
		{"sign-in", `"me"`, `"you"`, "", "the [auth] table of a changed since"},
		{"profile", `"one"`, `"two"`, "", "the [env] values of a changed since"},
		{"an older ajx", `"one"`, `"two"`, "", "an older ajx did not record its [env] and [auth] values"},
		{"an older ajx again", `"one"`, `"two"`, "", "may have changed since this attempt read it, and an older ajx did not record"},
		{"an older ajx gone", `NAME = "one", PIN = "hunter-one"`, "", "", "an older ajx did not record its [env] and [auth] values"},
		{"cache", "[trial]\n", "[trial]\ncache = \"shared\"\n", "", "trial.cache changed since"},
		{"sign-in kind", tables, strings.NewReplacer(`auth = "gw"`, `auth = "inherit"`, "[auth.gw]", "[auth.old]").Replace(tables), "", "of a changed since"},
		{"no key", "[trial]\n", "[trial]\n# note\n", "", "the key to compare its [env] and [auth] values with is gone"},
		{"setup failed", `"one"`, `"two"`, "[[setup]]\nrun = \"touch -t 0102030405 .; false\"\n", "the [env] values of a changed since"},
	} {
		for _, first := range []string{"py", "go"} {
			t.Run(c.name+" "+first, func(t *testing.T) {
				cell := tables
				if c.name == "profile" {
					cell = "environment = \"e\"\nconfig = \"clean\"\n" + tables + "[environments.e]\nbackend = \"local\"\n"
				}
				dir := printedTrial(t, "touch done.txt", "test -f done.txt", "test -f HERE/online && rm HERE/res-$NAME-$WHO", cell+c.more)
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
				if strings.HasPrefix(c.name, "an older ajx") { // what it did not write; then a plan made anew
					_ = os.Remove(dir + "own/input-files.json")
					state := readJSON(dir + "own/runs/a-r1/state.json")
					delete(state, "command_values")
					text, _ := json.Marshal(state)
					put(t, dir+"own/runs/a-r1/state.json", string(text))
					if c.name == "an older ajx again" { // it wrote the hash of today's file into the plan
						plan := readJSON(dir + "own/matrix-plan.json")
						today, _ := os.ReadFile(dir + "trial.toml")
						plan["trial_sha256"], plan["planned_at"] = fmt.Sprintf("%x", sha256.Sum256(today)), time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
						text, _ = json.Marshal(plan)
						put(t, dir+"own/matrix-plan.json", string(text))
					}
					if r := runCLI(t, first, dir, "run", "trial.toml", "--dry-run"); r.code != 0 && c.name == "an older ajx" {
						t.Fatalf("dry run: %+v", r)
					}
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
				if c.name == "sign-in" || c.name == "profile" {
					said := typed(t, first, dir, strings.Replace(hand[1], "<trial>", "trial.toml", 1))
					if !all() || !strings.Contains(state(), "by_hand") {
						t.Errorf("by hand: %s", said)
					}
					return
				}
				if c.name == "an older ajx again" {
					return // the old file would not help
				}
				put(t, dir+"trial.toml", string(data))
				r := runCLI(t, first, dir, append([]string{"run", "trial.toml"}, commands[0]...)...)
				if yes := regexp.MustCompile("first type `touch ([^`]+)`").FindStringSubmatch(r.stderr); c.name == "no key" && yes != nil { // the marks of the shell and of the files cannot be read without it either
					put(t, yes[1], "")
					r = runCLI(t, first, dir, append([]string{"run", "trial.toml"}, commands[0]...)...)
				}
				if putBack(t, r.stderr) { // not when its setup failed: then the files were never moved
					r = runCLI(t, first, dir, append([]string{"run", "trial.toml"}, commands[0]...)...)
				}
				if here(dir+"res-one-me") || !here(dir+"res-two-me") {
					t.Errorf("the values are back: %+v", r)
				}
			})
		}
	}
}

// TestParityOwedCleanupOfALaterOlderAttempt: an older ajx made an attempt with
// other values in a folder that this one had recorded. The record says nothing
// about it: its cleanup runs while the trial file is the one it ran with.
func TestParityOwedCleanupOfALaterOlderAttempt(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		for _, folder := range []string{"recorded", "adopted"} {
			t.Run(folder+" "+first, func(t *testing.T) {
				dir := printedTrial(t, "touch done.txt", "test -f done.txt", "test -f HERE/online && rm HERE/res-$NAME", "env = { NAME = \"one\" }\n")
				put(t, dir+"res-one", "")
				put(t, dir+"res-two", "")
				runCLI(t, first, dir, "run", "trial.toml", "--no-synthesis")
				record := readJSON(dir + "own/input-files.json")
				if folder == "adopted" {
					record["adopted_at"] = record["recorded_at"]
				}
				_ = os.RemoveAll(dir + "own")
				one, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", strings.Replace(string(one), `"one"`, `"two"`, 1))
				runCLI(t, first, dir, "run", "trial.toml", "--no-synthesis")
				state := readJSON(dir + "own/runs/a-r1/state.json")
				delete(state, "command_values")
				delete(state, "cell_contract")
				for path, v := range map[string]any{"own/input-files.json": record, "own/runs/a-r1/state.json": state} {
					text, _ := json.Marshal(v)
					put(t, dir+path, string(text))
				}
				put(t, dir+"online", "")
				args := []string{"run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render"}
				two, _ := os.ReadFile(dir + "trial.toml")
				put(t, dir+"trial.toml", string(one)) // what the record holds is not what this attempt had
				py, gov := runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
				same(t, "the first values", py, gov, nil)
				if gov.code != 2 || !strings.Contains(gov.stderr, "its cleanup was not run") || !here(dir+"res-one") || !here(dir+"res-two") {
					t.Fatalf("the first values: %+v", gov)
				}
				// Changed while that ajx ran, before it made this attempt; then it ran again.
				put(t, dir+"trial.toml", string(one))
				at := func(seconds int) string {
					return time.Now().Add(time.Duration(seconds) * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
				}
				write := func(path string, v any) {
					text, _ := json.Marshal(v)
					put(t, dir+path, string(text))
				}
				plan := readJSON(dir + "own/matrix-plan.json")
				planned, hash := plan["planned_at"], plan["trial_sha256"]
				late := readJSON(dir + "own/runs/a-r1/state.json")
				state["command_values"] = map[string]any{"key": "k"} // one that this ajx made before the change
				write("own/runs/a-r2/state.json", state)
				delete(state, "command_values")
				late["stages"].(map[string]any)["prepare"].(map[string]any)["at"] = at(1)
				write("own/runs/a-r1/state.json", late)
				plan["planned_at"], plan["trial_sha256"] = at(2), fmt.Sprintf("%x", sha256.Sum256(one))
				write("own/matrix-plan.json", plan)
				py, gov = runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
				same(t, "changed while it ran", py, gov, nil)
				if gov.code != 2 || !strings.Contains(gov.stderr, "may have changed since this attempt read it") || !here(dir+"res-one") {
					t.Fatalf("changed while it ran: %+v", gov)
				}
				_ = os.RemoveAll(dir + "own/runs/a-r2")
				write("own/runs/a-r1/state.json", state)
				plan["planned_at"], plan["trial_sha256"] = planned, hash
				write("own/matrix-plan.json", plan)
				put(t, dir+"trial.toml", string(two))
				if r := runCLI(t, first, dir, args...); !putBack(t, r.stderr) {
					t.Fatalf("%+v", r)
				}
				if r := runCLI(t, first, dir, args...); !strings.Contains(r.stdout, "stage teardown: done") || !here(dir+"res-one") || here(dir+"res-two") {
					t.Errorf("its own values: %+v", r)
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
		{"itself", "", `partial`}, {"itself", "!", `succeeded`}, // it ended while its owner lived: the worker left it so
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
				if c.how == "itself" {
					_ = syscall.Kill(server, syscall.SIGKILL)
					time.Sleep(300 * time.Millisecond)
				}
				if c.how == "boot" {
					_ = syscall.Kill(int(readJSON(dir + "own/runs/a-r1/execute.process.json")["pid"].(float64)), syscall.SIGKILL)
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
		text, _ := os.ReadFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(string(text), dir+"ws", realpath(t.TempDir())+"/ws", 1)) // outside the repository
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

// TestParityHeldAttemptNamesTheNoteFirst: the agent moved the person's sign-in.
// Until they did what the note says, no line of status names a command for that
// attempt: a teardown can delete the file.
func TestParityHeldAttemptNamesTheNoteFirst(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "sleep 300 > /dev/null 2>&1 & echo $! > HERE/server", "true", "false", "")
		see := func(what string) {
			t.Helper()
			note := dir + "own/runs/a-r1/SIGN-IN-MOVED.txt"
			put(t, note, "made up\n")
			py, gov := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
			same(t, what, py, gov, nil)
			if strings.Contains(gov.stdout, "ajx run") || !strings.Contains(gov.stdout, "irst do what "+note+" says") {
				t.Errorf("%s, %s:\n%s", which, what, gov.stdout)
			}
			_ = os.Remove(note)
		}
		runCLI(t, which, dir, "run", "trial.toml", "--stages", "prepare,execute")
		defer syscall.Kill(pidIn(dir+"server"), syscall.SIGKILL)
		see("a server is left")
		state := readJSON(dir + "own/runs/a-r1/state.json")
		state["stages"].(map[string]any)["verify"] = map[string]any{"status": "running", "at": "2026-01-02T10:00:00.000Z"}
		text, _ := json.Marshal(state)
		put(t, dir+"own/runs/a-r1/state.json", string(text))
		see("ajx was killed in the checks")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		see("the teardown failed")
	}
}

// TestParityStatusOfAChangedTrial: a run refuses to go on once the trial
// changed, so status names what still works.
func TestParityStatusOfAChangedTrial(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "sleep 300 > /dev/null 2>&1 & echo $! > HERE/server", "true", "touch HERE/cleaned", "")
		runCLI(t, which, dir, "run", "trial.toml", "--stages", "prepare,execute")
		server := pidIn(dir + "server")
		defer syscall.Kill(server, syscall.SIGKILL)
		data, _ := os.ReadFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(string(data), "sleep 300", "sleep 301", 1))
		py, gov := runCLI(t, "py", dir, "status", "trial.toml"), runCLI(t, "go", dir, "status", "trial.toml")
		same(t, "status", py, gov, nil)
		found := regexp.MustCompile("`(ajx run <trial>[^`]+)`").FindAllStringSubmatch(gov.stdout, -1)
		if len(found) != 1 {
			t.Fatalf("%s: %s", which, gov.stdout)
		}
		said := typed(t, which, dir, strings.Replace(found[0][1], "<trial>", "trial.toml", 1))
		if !here(dir+"cleaned") || syscall.Kill(server, 0) == nil {
			t.Errorf("%s: %s", which, said)
		}
	}
}
