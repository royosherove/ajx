package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// However the stages of one attempt are named, and in however many commands:
// setup, worker, checks, cleanup. The check needs what [[setup]] made and the
// teardown takes away, so any other order gives another verdict. An attempt
// that was cleaned up first starts no worker and says how to get one.
func TestParityTheOrderOfAnAttemptHoldsForEveryStageList(t *testing.T) {
	stages := []string{"prepare", "execute", "verify", "teardown", "normalize", "narrate", "release", "extract", "measure", "render", "archive"}
	const plain = ""
	lists := map[string][]string{} // no comma in a name: it becomes the folder of the trial
	for n := 1; n < len(stages); n++ {
		first := strings.Join(stages[:n], ",")
		lists["the first "+fmt.Sprint(n)+" then plain"] = []string{first, plain}
		lists["the first "+fmt.Sprint(n)+" then the rest"] = []string{first, strings.Join(stages[n:], ","), plain}
	}
	for _, next := range []string{"normalize", "normalize,narrate", "teardown", "teardown,render", "release", "release,archive", "archive",
		"extract,measure,render", "render", "teardown,release,render,archive"} {
		lists["the worker then "+next] = []string{"prepare,execute", next, plain}
	}
	for _, all := range []string{"prepare,execute,teardown", "prepare,execute,release", "prepare,execute,teardown,archive", "prepare,execute,archive"} {
		lists[strings.ReplaceAll(all, ",", " ")] = []string{all, plain}
	}
	for _, early := range []string{"prepare,teardown", "prepare,teardown,archive"} {
		lists[strings.ReplaceAll(early, ",", " ")] = []string{early, plain, plain}
	}
	lists["the setup then its cleanup"] = []string{"prepare", "teardown", plain, plain}
	lists["the setup then its cleanup and the worker by name"] = []string{"prepare", "teardown", "execute", plain}
	for name, commands := range lists {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cleanedFirst, worker := false, false
			for _, c := range commands {
				worker = worker || c == plain || strings.Contains(c, "execute")
				cleanedFirst = cleanedFirst || !worker && strings.Contains(c, "teardown") || strings.HasPrefix(c, "prepare,teardown")
			}
			want := "preflight setup worker check teardown | succeeded, cleanup ok"
			if cleanedFirst {
				want = "preflight setup teardown | <nil>, cleanup ok, exit 1, says why"
			}
			for _, which := range []string{"py", "go"} {
				dir, trial := orderTrial(t)
				code, text := 0, ""
				for _, stages := range commands {
					args := []string{"run", trial}
					if stages != plain {
						args = append(args, "--stages", stages)
					}
					res := runCLI(t, which, dir, args...)
					code, text = res.code, text+"\n$ "+strings.Join(args[2:], " ")+"\n"+res.stdout+res.stderr
				}
				run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
				verify, state := readJSON(filepath.Join(run, "verify.json")), readJSON(filepath.Join(run, "state.json"))
				cleanup, _ := state["teardown"].(map[string]any)
				did, _ := os.ReadFile(filepath.Join(dir, "ws", "world", "did"))
				got := fmt.Sprintf("%s | %v, cleanup %v", strings.Join(strings.Fields(string(did)), " "), verify["outcome"], cleanup["status"])
				if verify["outcome"] == nil { // else it is 1 because this trial has no reporter
					got += fmt.Sprintf(", exit %d", code)
				}
				if strings.Contains(text, "the worker was not started: this attempt was cleaned up before its worker started") &&
					strings.Contains(text, "or delete "+run) {
					got += ", says why"
				}
				if got != want {
					t.Errorf("%s: %q\n got %s\nwant %s\n%s", which, commands, got, want, text)
				}
			}
		})
	}
}

// An environment is made only once in one attempt. Cleaned up before the
// worker, in whatever way: no worker, and both CLIs say so.
func TestParityAnEnvironmentCleanedUpFirstStartsNoWorker(t *testing.T) {
	for name, stages := range map[string]string{"teardown": "teardown", "release alone": "release"} {
		t.Run(name, func(t *testing.T) {
			for _, which := range []string{"py", "go"} {
				dir, trial := orderTrial(t)
				data, _ := os.ReadFile(trial)
				text := string(data)
				text = text[:strings.Index(text, "[[setup]]")] + text[strings.Index(text, "[[verify]]"):] + "environment = \"dev\"\nauth = \"none\"\n"
				text = strings.Replace(text, "[[preflight]]", "[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\nisolates_config = true\n[[preflight]]", 1)
				os.WriteFile(trial, []byte(strings.Replace(text, "[adapters.quick]\n", "[adapters.quick]\nversion = [\"true\"]\n", 1)), 0o644)
				runCLI(t, which, dir, "run", trial, "--stages", "prepare")
				runCLI(t, which, dir, "run", trial, "--stages", stages)
				res := runCLI(t, which, dir, "run", trial)
				did, _ := os.ReadFile(filepath.Join(dir, "ws", "world", "did"))
				if got := strings.Join(strings.Fields(string(did)), " "); got != "preflight teardown" || res.code != 1 ||
					!strings.Contains(res.stdout, "the worker was not started: this attempt was cleaned up before its worker started") {
					t.Errorf("%s: %s, exit %d\n%s", which, got, res.code, res.stdout+res.stderr)
				}
			}
		})
	}
}

// A named environment is made only once, so nothing of a preflight in it can wait for a later run.
func TestParityAFailedPreflightInAnEnvironmentIsCleanedUp(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir, trial := orderTrial(t)
		data, _ := os.ReadFile(trial)
		text := strings.Replace(string(data), "[[preflight]]", "[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\nisolates_config = true\n[[preflight]]", 1)
		text = strings.Replace(text, `run = "echo preflight`, `run = ": $AJX_RUN_TOKEN; touch -t 0102030405 .; false || ! echo preflight`, 1)
		text = strings.Replace(text, "[adapters.quick]\n", "[adapters.quick]\nversion = [\"true\"]\n", 1) + "environment = \"dev\"\nauth = \"none\"\n"
		os.WriteFile(trial, []byte(text), 0o644)
		for range 2 {
			res := runCLI(t, which, dir, "run", trial)
			did, _ := os.ReadFile(filepath.Join(dir, "ws", "world", "did"))
			if got := strings.Join(strings.Fields(string(did)), " "); got != "preflight teardown" || res.code != 1 {
				t.Fatalf("%s: %s, exit %d\n%s", which, got, res.code, res.stdout+res.stderr)
			}
		}
	}
}

// orderTrial is a trial whose commands each leave their name in ws/world/did.
func orderTrial(t *testing.T) (dir, trial string) {
	t.Helper()
	dir = realpath(t.TempDir())
	world := filepath.Join(dir, "ws", "world") // not beside the trial: a change there would refuse the rerun
	os.MkdirAll(world, 0o755)
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	trial = filepath.Join(dir, "trial.toml")
	os.WriteFile(trial, []byte(strings.ReplaceAll(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "echo worker >> WORLD/did; echo made > WORLD/by-worker"]
[[preflight]]
name = "ready"
run = "echo preflight >> WORLD/did"
[[setup]]
run = "echo setup >> WORLD/did; touch WORLD/by-setup"
[[verify]]
run = "echo check >> WORLD/did; test -e WORLD/by-setup && test -e WORLD/by-worker"
[[teardown]]
run = "echo teardown >> WORLD/did; rm -f WORLD/by-setup WORLD/by-worker"
[[cells]]
id = "s"
harness = "quick"
`, "WORLD", world)), 0o644)
	return dir, trial
}

// A stop at a bad moment, then the command that ajx advises. Each command of
// the trial can stop its ajx: it does so when WORLD/stop-<its name> is there.
// (Exit 1 of a whole run is its journey: this trial has no reporter.)
func TestParityAStopThenTheAdvisedCommand(t *testing.T) {
	// The touch says what the person says after a stop in a [[setup]]: its cleanup may run.
	const stop = `touch -t 0102030405 .; rm WORLD/stop-NAME && kill -INT $PPID && sleep 30; `
	const expired = `{ echo "An error occurred (ExpiredToken) when calling HeadBucket" >&2; exit 254; }`
	noCleanup := func(s string) string { return s[:strings.Index(s, "[[teardown]]")] + s[strings.Index(s, "[[cells]]"):] }
	noSetup := func(s string) string {
		s = s[:strings.Index(s, "[[setup]]")] + s[strings.Index(s, "[[verify]]"):]
		return strings.ReplaceAll(s, "test -e WORLD/by-setup && ", "")
	}
	type step struct{ before, args, want string }
	for name, c := range map[string]struct {
		change func(string) string
		steps  []step
	}{
		"in the preflight without a setup": {noSetup, []step{
			{"stop-preflight", "", "130 | | <nil>"},
			{"", "", "1 | preflight worker check teardown | succeeded"},
			{"", "", "1 | preflight worker check teardown | succeeded"},
		}},
		"in the preflight before the setup": {nil, []step{
			{"stop-preflight", "", "130 | | <nil>"},
			{"", "", "1 | preflight setup worker check teardown | succeeded"},
		}},
		"in a preflight that uses the run token": {func(s string) string {
			return strings.Replace(s, `run = "if test -e WORLD/stop-preflight`, `run = ": $AJX_RUN_TOKEN; if test -e WORLD/stop-preflight`, 1)
		}, []step{
			{"stop-preflight", "", "130 | teardown | <nil>"},
			{"", "", "1 | teardown preflight setup worker check teardown | succeeded"},
		}},
		"in the setup": {nil, []step{
			{"stop-setup", "", "130 | preflight teardown | <nil>"},
			{"", "", "1 | preflight teardown | <nil>"},
		}},
		"in a check that is asked again": {func(s string) string {
			return strings.Replace(noCleanup(s), "[[cells]]", "[[verify]]\nrun = 'test -e WORLD/signed-in || "+expired+"'\n[[cells]]", 1)
		}, []step{
			{"", "", "1 | preflight setup worker check | partial"},
			{"signed-in stop-check2", "--stages verify,render", "130 | preflight setup worker check | partial, shown as check_cut"},
			{"", "", "1 | preflight setup worker check | succeeded"},
		}},
		"in a check that is asked again before the cleanup": {nil, []step{
			{"", "--stages prepare,execute,verify", "0 | preflight setup worker check | succeeded"},
			{"stop-check", "--stages verify", "130 | preflight setup worker check teardown | succeeded, shown as check_cut"},
			{"", "", "1 | preflight setup worker check teardown | succeeded, shown as check_cut"},
		}},
		"in the cleanup after a check that was asked again": {func(s string) string {
			s = strings.Replace(s, "[[cells]]", "[[verify]]\nrun = 'test -e WORLD/signed-in || "+expired+"'\n[[cells]]", 1)
			return strings.Replace(s, "echo teardown >> WORLD/did", "test -e WORLD/signed-in || "+strings.ReplaceAll(expired, `"`, `\"`)+"; test ! -e WORLD/stop-end || { rm WORLD/stop-end && kill -INT $PPID && sleep 30; }; echo teardown >> WORLD/did", 1)
		}, []step{
			{"", "", "1 | preflight setup worker check | partial"},
			{"signed-in stop-end", "--stages verify,teardown", "130 | preflight setup worker check | succeeded"},
			{"", "--stages teardown", "1 | preflight setup worker check teardown | succeeded, saved as succeeded"},
		}},
		"in the second attempt": {nil, []step{
			{"stop-second", "--stages prepare,execute", "130 | preflight setup worker | <nil>, names what still runs"},
			{"", "--runs s-r1 --stages teardown", "1 | preflight setup worker check teardown | succeeded"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, which := range []string{"py", "go"} {
				dir, trial := orderTrial(t)
				world := filepath.Join(dir, "ws", "world")
				data, _ := os.ReadFile(trial)
				text := string(data)
				for _, name := range []string{"preflight", "setup", "check"} {
					text = strings.Replace(text, `run = "echo `+name, `run = "`+strings.ReplaceAll("if test -e WORLD/stop-NAME; then "+stop+"fi; echo ", "NAME", name)+name, 1)
				}
				if name == "in the second attempt" {
					text = strings.Replace(text, "[task]", "repetitions = 2\n[task]", 1)
					text = strings.Replace(text, "echo worker", "sleep 60 >/dev/null 2>&1 & echo $! > WORLD/server; echo worker", 1)
					text = strings.Replace(text, `run = "`, `run = "test ! -e WORLD/by-worker || { `+strings.ReplaceAll(stop, "NAME", "second")+`}; `, 1)
				}
				if c.change != nil {
					text = c.change(strings.ReplaceAll(text, world, "WORLD"))
				}
				text = strings.ReplaceAll(text, "'test -e WORLD/signed-in", "'if test -e WORLD/stop-check2; then "+strings.ReplaceAll(stop, "NAME", "check2")+"fi; test -e WORLD/signed-in")
				os.WriteFile(trial, []byte(strings.ReplaceAll(text, "WORLD", world)), 0o644)
				for i, s := range c.steps {
					for _, file := range strings.Fields(s.before) {
						os.WriteFile(filepath.Join(world, file), nil, 0o644)
					}
					res := runCLI(t, which, dir, append([]string{"run", trial}, strings.Fields(s.args)...)...)
					if putBack(t, res.stdout+res.stderr) { // the files were in the reports
						res = runCLI(t, which, dir, append([]string{"run", trial}, strings.Fields(s.args)...)...)
					}
					out := res.stdout + res.stderr
					run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
					did, _ := os.ReadFile(filepath.Join(world, "did"))
					verify := readJSON(filepath.Join(run, "verify.json"))
					got := fmt.Sprintf("%d | %s | %v", res.code, strings.Join(strings.Fields(string(did)), " "), verify["outcome"])
					got = strings.Replace(got, "|  |", "| |", 1)
					status := runCLI(t, which, dir, "status", trial).stdout
					if strings.Contains(status, "check_cut: the last check has not finished") {
						got += ", shown as check_cut"
						if saved := readJSON(filepath.Join(run, "run.json")); len(saved) > 0 && saved["task_outcome_verified"] != "check_cut" {
							t.Errorf("%s: run.json says %v", which, saved["task_outcome_verified"])
						}
						if page, err := os.ReadFile(filepath.Join(run, "report.html")); err == nil && (strings.Contains(string(page), "Verified success") || !strings.Contains(string(page), "the last check has not finished")) {
							t.Errorf("%s: the page still shows the older verdict", which)
						}
					}
					if strings.Contains(out, "[s-r1] its worker has ended, but what it started still runs until the teardown") && strings.Contains(status, "s-r1: its worker has ended") &&
						strings.Contains(out, "rerun the same command without --stages") {
						got += ", names what still runs"
					}
					if strings.HasSuffix(s.want, ", saved as succeeded") && readJSON(filepath.Join(run, "run.json"))["task_outcome_verified"] == "succeeded" {
						got += ", saved as succeeded"
					}
					if got != s.want {
						t.Fatalf("%s, step %d:\n got %s\nwant %s\n%s\n%s", which, i+1, got, s.want, out, status)
					}
				}
			}
		})
	}
}

// In the folder of an older ajx, what changed since this one first saw it is as
// little what the attempt had: no checks in a cleanup, no Resume in the console.
func TestParityAChangedFileInAnOlderFolderGivesNoVerdict(t *testing.T) {
	makers := []string{"py", "go"}
	dirs := map[string]string{}
	for _, which := range makers {
		dir, trial := orderTrial(t)
		dirs[which] = dir
		world := filepath.Join(dir, "ws", "world")
		text, _ := os.ReadFile(trial)
		put(t, trial, strings.Replace(string(text), `run = "echo check`, `run = "rm `+world+`/kill && kill -9 $PPID && exit 1; echo check`, 1))
		put(t, filepath.Join(dir, "expected.csv"), "one\n")
		runCLI(t, which, dir, "run", trial)
		inputs, _ := filepath.Glob(filepath.Join(dir, "ajx-reports", "*", "*", "input-files.json"))
		if len(inputs) != 1 {
			t.Fatal(inputs)
		}
		os.Remove(inputs[0])
		put(t, filepath.Join(world, "kill"), "")
		text, _ = os.ReadFile(trial)
		put(t, trial, strings.Replace(string(text), "[task]", "repetitions = 2\n[task]", 1))
		runCLI(t, which, dir, "run", trial) // ajx dies in the check of the second attempt
		if readJSON(inputs[0])["adopted_at"] == nil {
			t.Fatalf("%s: the record does not say that the attempt is older", which)
		}
	}
	time.Sleep(6 * time.Second) // until then the cut check could have changed it
	for _, which := range makers {
		dir := dirs[which]
		trial := filepath.Join(dir, "trial.toml")
		put(t, filepath.Join(dir, "expected.csv"), "another\n")
		for _, reader := range makers {
			var state struct{ Output map[string]any }
			err := json.Unmarshal([]byte(runCLI(t, reader, dir, "console", "state", trial).stdout), &state)
			if output := state.Output; err != nil || output["blocker_kind"] != "changed" || output["resumable"] != false {
				t.Errorf("%s, read by %s: %v, %v, resumable %v", which, reader, err, output["blocker"], output["resumable"])
			}
		}
		res := runCLI(t, which, dir, "run", trial, "--runs", "s-r2", "--stages", "teardown,render")
		did, _ := os.ReadFile(filepath.Join(dir, "ws", "world", "did"))
		if got := strings.Join(strings.Fields(string(did)), " "); got != "preflight setup worker check teardown preflight setup worker teardown" ||
			!strings.Contains(res.stdout, "cleaned up without its checks, so it gets no verdict: these changed since the attempt was made: expected.csv") {
			t.Errorf("%s: %s\n%s", which, got, res.stdout+res.stderr)
		}
	}
}

// A cleanup is never held up. When the trial changed since, its checks are not
// those of the attempt: they are not asked, and ajx says so.
func TestParityACleanupAfterAChangedCheckAsksNothing(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir, trial := orderTrial(t)
		runCLI(t, which, dir, "run", trial, "--stages", "prepare,execute")
		data, _ := os.ReadFile(trial)
		os.WriteFile(trial, []byte(strings.Replace(string(data), "echo check", "echo another", 1)), 0o644)
		res := runCLI(t, which, dir, "run", trial, "--stages", "teardown,render")
		did, _ := os.ReadFile(filepath.Join(dir, "ws", "world", "did"))
		if got := strings.Join(strings.Fields(string(did)), " "); got != "preflight setup worker teardown" ||
			!strings.Contains(res.stdout, "cleaned up without its checks, so it gets no verdict") {
			t.Errorf("%s: %s\n%s", which, got, res.stdout+res.stderr)
		}
	}
}
