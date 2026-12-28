package parity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

func ajxArgv(which string) []string {
	if which == "py" {
		return []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	return []string{goBin}
}

// ended waits until a process is gone.
func ended(pid int) bool {
	for i := 0; i < 400 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	return syscall.Kill(pid, 0) != nil
}

// TestParityWorkerWhoseReportsAreGone: ajx is killed and the person removes or
// moves the reports. Every command knows of the worker that goes on, starts no
// second one and names the command that ends it, whichever CLI is asked.
func TestParityWorkerWhoseReportsAreGone(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		for _, moved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s moved %v", first, moved), func(t *testing.T) {
				dir := printedTrial(t, `echo x >> HERE/starts; echo $$ > HERE/worker.pid; [ -e HERE/quick ] || sleep 300`, "true", "true", "")
				starts := func() int { return strings.Count(readFile(dir+"starts"), "x") }
				stranger := exec.Command("sleep", "300")
				if err := stranger.Start(); err != nil {
					t.Fatal(err)
				}
				go stranger.Wait()
				defer stranger.Process.Kill()
				worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
				defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
				if moved {
					if err := os.Rename(dir+"own", dir+"away"); err != nil {
						t.Fatal(err)
					}
				} else if err := os.RemoveAll(dir + "own"); err != nil {
					t.Fatal(err)
				}
				said := map[string][]string{}
				for _, which := range []string{"py", "go"} {
					tell := func(what string, code int, args ...string) {
						t.Helper()
						r := runCLI(t, which, dir, args...)
						text := r.stdout + r.stderr
						if r.code != code || !strings.Contains(text, "he worker of a-r1, started ") || !strings.Contains(text, " STILL RUNS, with no time limit.") ||
							strings.Contains(text, "start with: ajx run") {
							t.Errorf("%s %s: exit %d\n%s", which, what, r.code, text)
						}
						if what == "status" || what == "run" || what == "start" {
							said[what] = append(said[what], text)
						}
					}
					tell("status", 1, "status", "trial.toml")
					tell("run", 3, "run", "trial.toml", "--no-synthesis")
					tell("doctor", 1, "doctor", "trial.toml", "--offline")
					if which == "go" {
						tell("ci", 3, "ci", "trial.toml", "--output", "own")
						tell("results", 1, "results", "trial.toml")
					}
					var doc util.M
					r := runCLI(t, which, dir, "console", "since", "trial.toml", "--cursor", "0")
					if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
						t.Fatal(err, r.stderr)
					}
					if util.Get(doc, "output", "blocker_kind") != "left_worker" || !strings.Contains(util.S(doc["headline"]), "STILL RUNS") {
						t.Errorf("%s since: %v %v", which, doc["headline"], doc["output"])
					}
					tell("start", 2, "console", "start", "trial.toml", "--plan", util.S(util.Get(doc, "plan", "sha")), "--quote", "yes")
					if here(dir + "own") {
						t.Errorf("%s made the output folder in the place of the one that was moved", which)
					}
				}
				for what, texts := range said {
					diff(t, what, texts[0], texts[1])
				}
				if moved { // put back, the folder tells of its own worker again
					if err := os.Rename(dir+"away", dir+"own"); err != nil {
						t.Fatal(err)
					}
					for _, which := range []string{"py", "go"} {
						r := runCLI(t, which, dir, "status", "trial.toml")
						if !strings.Contains(r.stdout, "a-r1 was abandoned during execute") || strings.Contains(r.stdout, "--end-left-worker") {
							t.Errorf("%s status of the folder put back:\n%s", which, r.stdout)
						}
					}
					if err := os.Rename(dir+"own", dir+"away"); err != nil {
						t.Fatal(err)
					}
				}
				other := map[string]string{"py": "go", "go": "py"}[first]
				command := regexp.MustCompile(`ajx run '[^']+' --end-left-worker`).FindString(said["status"][0])
				if out := typed(t, other, dir, command); !strings.Contains(out, "ended execute of a-r1 (pid ") || !ended(worker) {
					t.Errorf("%s: %q did not end the worker\n%s", other, command, out)
				}
				if out := typed(t, first, dir, command); !strings.Contains(out, "nothing to end") {
					t.Errorf("%s: the second time\n%s", first, out)
				}
				if syscall.Kill(stranger.Process.Pid, 0) != nil {
					t.Error("a process of the person was ended")
				}
				if starts() != 1 {
					t.Errorf("%d workers were started", starts())
				}
				put(t, dir+"quick", "")
				{ // moved or deleted, a look in between or not: nobody knows who deleted them, and the worker was paid: what it printed is back, and a new start is for the person to ask
					r := runCLI(t, other, dir, "status", "trial.toml")
					kept := regexp.MustCompile("a-r1: reports of it are gone from .* ajx still has them in `([^`]+)`.*delete that folder too").FindStringSubmatch(r.stdout)
					again := runCLI(t, other, dir, "run", "trial.toml", "--no-synthesis")
					checked := runCLI(t, "go", dir, "ci", "trial.toml", "--output", "own", "--allow-reuse", "--no-synthesis", "--skip-doctor")
					says := "a-r1: no new agent was started: its worker had started before and was stopped. Its reports were gone, and ajx put back what it had of them. " +
						"For a fresh attempt, which is paid again, use a new output_dir, or delete `" + dir + "own/runs/a-r1` and run again."
					lines := strings.Split(strings.TrimSpace(again.stdout), "\n")
					if last := strings.Join(lines[max(0, len(lines)-4):], "\n"); kept == nil || r.code != 1 || again.code != 1 || checked.code == 0 || starts() != 1 ||
						!here(dir+"own/runs/a-r1/execute.raw.jsonl") || !strings.Contains(last, says) || !strings.Contains(checked.stdout+checked.stderr, says) {
						t.Fatalf("%d workers, exit %d, %d and %d\n%s%s%s%s%s", starts(), r.code, again.code, checked.code, r.stdout, again.stdout, again.stderr, checked.stdout, checked.stderr)
					}
					if err := os.RemoveAll(dir + "own/runs/a-r1"); err != nil {
						t.Fatal(err)
					}
				}
				if r := runCLI(t, other, dir, "run", "trial.toml", "--no-synthesis"); starts() != 2 {
					t.Errorf("a start after that: exit %d, %d workers\n%s%s", r.code, starts(), r.stdout, r.stderr)
				}
				if out := typed(t, other, dir, command); !strings.Contains(out, "nothing to end") { // a whole run leaves no copy of its records
					t.Errorf("after a whole run\n%s", out)
				}
			})
		}
	}
}

// TestParityEndsALeftWorkerThatIsOnRecord: the command also ends the worker of an
// attempt that is there, and of one whose state.json is gone. A worker that has
// ended blocks no start, although its owner takes a moment to see it.
func TestParityEndsALeftWorkerThatIsOnRecord(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, noState := range []bool{false, true} {
			dir := printedTrial(t, `echo $$ > HERE/worker.pid; sleep 300`, "true", "true", "")
			worker := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
			defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
			if noState { // and what the trial needs to load
				for _, name := range []string{"own/runs/a-r1/state.json", "own/task-prompt.md", "task-prompt.md"} {
					if err := os.Remove(dir + name); err != nil {
						t.Fatal(err)
					}
				}
			}
			if !noState { // a copy that the person made beside it
				if out, err := exec.Command("cp", "-r", dir+"own/runs/a-r1", dir+"own/runs/a-r1-old").CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
			}
			r := runCLI(t, which, dir, "run", "trial.toml", "--end-left-worker")
			if !ended(worker) || r.code != 0 || !strings.Contains(r.stdout, "ended execute of a-r1") || strings.Contains(r.stdout, "Its reports are there") == noState {
				t.Errorf("%s, no state %v: exit %d\n%s%s", which, noState, r.code, r.stdout, r.stderr)
			}
			if stopped := util.ReadMap(dir + "own/runs/a-r1/execute.process.json")["stopped"]; !noState && stopped != true {
				t.Errorf("%s: the attempt does not know that its worker has ended: stopped %v", which, stopped)
			}
		}
		dir := printedTrial(t, `echo x >> HERE/starts`, "true", "true", "")
		for i := 1; i < 9; i++ {
			r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--stages", "prepare,execute")
			if got := strings.Count(readFile(dir+"starts"), "x"); got != i {
				t.Fatalf("%s: %d starts, want %d\n%s", which, got, i, r.stderr)
			}
			if err := os.RemoveAll(dir + "own"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestParityLeftNarrator: what the worker's agent starts in a session of its own
// while it tells its journey ends with that call, after a stop and after a kill,
// also when the reports went to another place and a link to them stays.
func TestParityLeftNarrator(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("elsewhere ajx can miss a process in a session of its own")
	}
	for _, which := range []string{"py", "go"} {
		for _, how := range []string{"stopped", "killed", "killed and linked"} {
			t.Run(which+" "+how, func(t *testing.T) {
				killed := how != "stopped"
				dir := printedTrial(t, `echo session: abc123`, "true", "true", "")
				hold := ""
				if killed {
					hold = `[ -e HERE/go ] || { echo $$ > HERE/worker.pid; sleep 300; }; `
				}
				trial := strings.Replace(readFile(dir+"trial.toml"), "[[verify]]", strings.ReplaceAll(`session_id_regex = "session: ([a-z0-9]+)"
resume = ["/bin/sh", "-c", '''echo "{session_id}" > /dev/null; setsid sleep 300 > /dev/null 2>&1 & echo $! >> HERE/left; `+hold+`printf '# Journey: x\n\n'; for i in 1 2 3 4 5 6 7 8 9; do echo "I made the file and looked at it again [E-001]."; done''']
[[verify]]`, "HERE/", dir), 1)
				put(t, dir+"trial.toml", trial)
				argv := append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")
				if killed {
					killedCommand(t, dir, argv...)
					put(t, dir+"go", "")
				}
				if how == "killed and linked" {
					if err := errors.Join(os.Rename(dir+"own", dir+"big"), os.Symlink(dir+"big", dir+"own")); err != nil {
						t.Fatal(err)
					}
				}
				r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
				pids := pidsIn(dir + "left")
				if want := map[bool]int{false: 1, true: 2}[killed]; len(pids) != want {
					t.Fatalf("%d narrate calls, want %d\n%s%s", len(pids), want, r.stdout, r.stderr)
				}
				for _, pid := range pids {
					if !ended(pid) {
						_ = syscall.Kill(pid, syscall.SIGKILL)
						t.Errorf("process %d of a narrate call runs on\n%s", pid, r.stdout)
					}
				}
				run := dir + "own/runs/a-r1/"
				if !strings.Contains(readFile(run+"journey.md"), "I made the file") {
					t.Errorf("the journey was lost\n%s", r.stdout)
				}
				if here(run + "narrate.process.json") {
					t.Error("the record of the call stays in the reports")
				}
			})
		}
	}
}

// TestParityModelCallWhoseReportsGo: the reports are cleaned during the narrate
// call. What its agent started ends all the same. And a copy of the reports, made
// while a call is at work in them, does not end that call.
func TestParityModelCallWhoseReportsGo(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, copied := range []bool{false, true} {
			dir := printedTrial(t, `echo session: abc123`, "true", "true", "")
			act := `rm -rf HERE/own/runs/a-r1/narrate.process.json`
			if copied {
				act = `cp -al HERE/own HERE/x || cp -r HERE/own HERE/x; echo > HERE/worker.pid.new; while [ ! -e HERE/go ]; do sleep 0.05; done`
			}
			trial := strings.Replace(readFile(dir+"trial.toml"), "[[verify]]", strings.ReplaceAll(`session_id_regex = "session: ([a-z0-9]+)"
resume = ["/bin/sh", "-c", '''echo "{session_id}" > /dev/null; (setsid sleep 300 || exec sleep 300) > /dev/null 2>&1 & echo $! >> HERE/left; `+act+`; printf '# Journey: x\n\n'; for i in 1 2 3 4 5 6 7 8 9; do echo "I made the file and looked at it again [E-001]."; done''']
[[verify]]`, "HERE/", dir), 1)
			put(t, dir+"trial.toml", trial)
			if copied {
				argv := append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")
				cmd := exec.Command(argv[0], argv[1:]...)
				cmd.Dir, cmd.Env = dir, env()
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				appears(t, dir+"worker.pid.new")
				if out := endCallOf(t, which, dir+"x/runs/a-r1/narrate.process.json"); here(dir + "x/runs/a-r1/narrate.process.json") {
					t.Errorf("%s: the copied record stays: %s", which, out)
				}
				put(t, dir+"go", "")
				_ = cmd.Wait()
				if journey := readFile(dir + "own/runs/a-r1/journey.md"); !strings.Contains(journey, "I made the file") {
					t.Errorf("%s: the copy ended the call of the original\n%s", which, journey)
				}
			} else {
				runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
			}
			for _, pid := range pidsIn(dir + "left") {
				if runtime.GOOS == "linux" && !ended(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("%s, copied %v: process %d of the narrate call runs on", which, copied, pid)
				}
			}
		}
	}
}

// endCallOf does what a run does first with a model call that a killed ajx left.
func endCallOf(t *testing.T, which, record string) string {
	if which == "go" {
		util.EndCall(record, nil)
		return ""
	}
	out, _ := exec.Command(python, "-I", "-c", "import sys; sys.path.insert(0, sys.argv[1]); from ajx import base; base.end_call(sys.argv[2])",
		filepath.Join(root, "skills", "ajx", "lib"), record).CombinedOutput()
	return string(out)
}

// TestParityStartSaysItsCalls: after `kill -9` under the worker, `console since`
// and `console start` name the report calls that the start makes.
func TestParityStartSaysItsCalls(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		at, environ := graceTrial(t, `case " $* " in *" resume "*) echo n >> $HERE/calls;; *output-last-message*) echo r >> $HERE/calls;; *) echo $$ > $HERE/worker.pid; [ -e $HERE/quick ] || sleep 300;; esac`, "true")
		dir := at("")
		if err := os.MkdirAll(at("home/.codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, at("home/.codex/auth.json"), `{"tokens":{"refresh_token":"MADE-UP"},"last_refresh":"2099-01-01T00:00:00Z"}`)
		argv := append([]string{"env", "-i"}, append(append(environ, "HOME="+at("home")), ajxArgv(which)...)...)
		worker := killedCommand(t, dir, append(argv, "run", "trial.toml")...)
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		ajx := func(args ...string) string {
			cmd := exec.Command(argv[0], append(append([]string{}, argv[1:]...), args...)...)
			cmd.Dir = dir
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		var doc util.M
		if err := json.Unmarshal([]byte(ajx("console", "since", "trial.toml", "--cursor", "0")), &doc); err != nil {
			t.Fatal(err)
		}
		if got := util.PyJSON(util.Get(doc, "output", "pending_reports")); got != `["c-r1"]` {
			t.Errorf("%s: pending_reports %s", which, got)
		}
		calls := util.MapOr(util.Get(doc, "output", "start_calls"))
		if calls["text"] != "Model calls: up to 3 for the report." || util.Int(calls["reports"], 0) != 3 {
			t.Errorf("%s: start_calls %v", which, calls)
		}
		out := ajx("console", "start", "trial.toml", "--plan", util.S(util.Get(doc, "plan", "sha")), "--quote", "yes", "--accept-warnings")
		if !strings.Contains(out, "this starts no agent and finishes the report for c-r1. Model calls: up to 3 for the report; checking") {
			t.Errorf("%s: %s", which, out)
		}
		state := at("ajx-reports/p/t/runs/c-r1/state.json")
		for i := 0; i < 600 && (here(at("ajx-reports/p/t/.lock")) || util.S(util.Get(util.ReadMap(state), "stages", "archive", "status")) != "done"); i++ {
			time.Sleep(50 * time.Millisecond)
		}
		if strings.Contains(out, "not ready") {
			t.Fatal(ajx("doctor", "trial.toml"))
		}
		if made := strings.Fields(readFile(at("calls"))); len(made) == 0 || len(made) > 3 {
			t.Errorf("%s: said up to 3 calls, made %v\n%s", which, made, out)
		}
	}
}

// TestParityStartSaysNoCallsForAnAttemptThatNeverStarts: prepared and then only
// cleaned up. `ajx status` says that its worker never starts, and so does the console.
func TestParityStartSaysNoCallsForAnAttemptThatNeverStarts(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, how := range []string{"cleaned", "paused", "container left"} { // the last: only its [[teardown]] ran, its environment is still there
			cleaned, more := how != "paused", "[[setup]]\nrun = \"true\"\n"
			if how == "container left" {
				more = "environment = \"dev\"\nauth = \"none\"\n[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\n"
			}
			dir := printedTrial(t, "true", "true", "true", more)
			runCLI(t, which, dir, "run", "trial.toml", "--stages", "prepare")
			if cleaned {
				runCLI(t, which, dir, "run", "trial.toml", "--stages", "teardown")
			}
			var doc util.M
			if r := runCLI(t, which, dir, "console", "since", "trial.toml", "--cursor", "0"); json.Unmarshal([]byte(r.stdout), &doc) != nil {
				t.Fatal(r.stdout, r.stderr)
			}
			want := `["a-r1"]`
			if cleaned {
				want = `[]`
			}
			if got := util.PyJSON(util.Get(doc, "output", "to_start")); got != want {
				t.Errorf("%s, %s: to_start %s, want %s", which, how, got, want)
			}
			if done := util.Int(util.Get(doc, "output", "complete"), -1); done != map[string]int{"cleaned": 1}[how] {
				t.Errorf("%s, %s: %d attempts complete", which, how, done)
			}
			if says := strings.Contains(runCLI(t, which, dir, "status", "trial.toml").stdout, "its worker never starts"); says != cleaned {
				t.Errorf("%s, %s: status says never starts: %v", which, how, says)
			}
		}
	}
}
