package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityLeftComparison: `ajx report` is killed while a model call compares
// the attempts. No attempt tells of that call, so every command does, and names
// the one that ends it. While the report is at work nobody says or ends anything.
func TestParityLeftComparison(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		other := map[string]string{"py": "go", "go": "py"}[first]
		for _, end := range []string{"typed", "run", "report", "itself", "run after the reports went"} {
			t.Run(first+" ended by "+end, func(t *testing.T) {
				at, environ := graceTrial(t, `[ -e $HERE/hold ] && { echo $$ > $HERE/worker.pid; sleep 300 > /dev/null 2>&1 & echo $! > $HERE/child; exec sleep 300; }`, "true")
				dir := at("")
				ask := `{"title": "x", "requested_behavior": "x", "evidence_status": "observed_friction", "how_observed": "x", "consequence": "x", "event_refs": [], "journey_anchors": [], "labels": [], "priority_rationale": "x", "verification": "x"}`
				put(t, at("bin/codex"), strings.Replace(readFile(at("bin/codex")), `\"asks\": []`, `\"asks\": [`+strings.ReplaceAll(ask, `"`, `\"`)+`]`, 1))
				put(t, at("trial.toml"), strings.Replace(readFile(at("trial.toml")), "[env]", "repetitions = 2\n[env]", 1))
				put(t, at("home/.codex/auth.json"), `{"tokens":{"refresh_token":"MADE-UP"},"last_refresh":"2099-01-01T00:00:00Z"}`)
				argv := func(which string, args ...string) []string {
					return append(append(append([]string{"env", "-i"}, environ...), "HOME="+at("home")), append(ajxArgv(which), args...)...)
				}
				ajx := func(which string, args ...string) (string, int) {
					cmd := exec.Command(argv(which, args...)[0], argv(which, args...)[1:]...)
					cmd.Dir = dir
					out, _ := cmd.CombinedOutput()
					return string(out), cmd.ProcessState.ExitCode()
				}
				if out, code := ajx(first, "run", "trial.toml", "--no-synthesis"); code != 0 {
					t.Fatal(out)
				}
				put(t, at("hold"), "")
				report := argv(first, "report", "trial.toml", "--new-synthesis")
				cmd := exec.Command(report[0], report[1:]...)
				cmd.Dir = dir
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				appears(t, at("child"))
				call, child := pidIn(at("worker.pid")), pidIn(at("child"))
				defer func() { _, _ = syscall.Kill(call, syscall.SIGKILL), syscall.Kill(child, syscall.SIGKILL) }()
				for _, which := range []string{"py", "go"} {
					status, code := ajx(which, "status", "trial.toml")
					said, _ := ajx(which, "run", "trial.toml", "--end-left-worker")
					if code != 0 || strings.Contains(status, "STILL RUN") || !strings.Contains(said, "nothing to end") {
						t.Errorf("%s, while the report is at work: exit %d\n%s%s", which, code, status, said)
					}
				}
				_, _ = cmd.Process.Kill(), cmd.Wait()
				if syscall.Kill(call, 0) != nil {
					t.Fatal("the call did not outlive its ajx")
				}
				says := func(text string) bool {
					return strings.Contains(text, "he model call that compares the attempts, started ") && strings.Contains(text, " STILL RUNS, with no time limit.")
				}
				texts := map[string]string{}
				for _, which := range []string{"py", "go"} {
					for _, args := range [][]string{{"status", "trial.toml"}, {"status", "ajx-reports/p/t"}, {"doctor", "trial.toml", "--offline"}, {"results", "trial.toml"}} {
						if args[0] == "results" && which == "py" {
							continue // the Python CLI has none
						}
						if text, code := ajx(which, args...); !says(text) || args[0] != "doctor" && code != 1 {
							t.Errorf("%s %v: exit %d\n%s", which, args, code, text)
						} else if args[0] == "status" {
							texts[which] += text
						}
					}
					var doc util.M
					out, _ := ajx(which, "console", "since", "trial.toml", "--cursor", "0")
					if err := json.Unmarshal([]byte(out), &doc); err != nil {
						t.Fatal(err, out)
					}
					if !says(util.S(doc["headline"])) || !says(util.S(util.Get(doc, "output", "left_call"))) || util.Get(doc, "output", "blocker_kind") != "complete" {
						t.Errorf("%s since: %v %v", which, doc["headline"], doc["output"])
					}
				}
				diff(t, "status", texts["py"], texts["go"])
				commands := regexp.MustCompile(`ajx run '[^']+' --end-left-worker( --output '[^']+')?`).FindAllString(texts["go"], -1)
				if len(commands) != 2 || !strings.Contains(commands[1], " --output '") {
					t.Fatalf("commands %q in\n%s", commands, texts["go"])
				}
				var out string
				switch end {
				case "typed":
					out = typed(t, other, dir, commands[len(first)%2]) // each of the two, and either CLI
				case "run":
					out, _ = ajx(other, "run", "trial.toml", "--no-synthesis")
				case "report":
					out, _ = ajx(other, "report", "trial.toml", "--no-synthesis")
				case "run after the reports went": // a comparison is no attempt: nothing to put back, and it blocks no start
					if err := os.RemoveAll(at("ajx-reports")); err != nil {
						t.Fatal(err)
					}
					if text, code := ajx(first, "status", "trial.toml"); !says(text) || code != 1 {
						t.Errorf("%s status, reports gone: exit %d\n%s", first, code, text)
					}
					if err := os.Remove(at("hold")); err != nil {
						t.Fatal(err)
					}
					for _, command := range map[string][]string{"py": {"run", "report"}, "go": {"report", "run"}}[first] { // the first one ends it
						text, code := ajx(other, command, "trial.toml", "--no-synthesis")
						if out += text; code != 0 {
							t.Errorf("%s %s, reports gone: exit %d\n%s", other, command, code, text)
						}
					}
				case "itself":
					_, _ = syscall.Kill(call, syscall.SIGKILL), syscall.Kill(child, syscall.SIGKILL)
				}
				if end != "itself" && !strings.Contains(out, "ended the model call that compares the attempts (pid ") {
					t.Errorf("%s did not say what it ended\n%s", other, out)
				}
				if !ended(call) || !ended(child) {
					t.Errorf("%s by %s: the call runs on\n%s", first, end, out)
				}
				for _, which := range []string{"py", "go"} {
					if status, code := ajx(which, "status", "trial.toml"); code != 0 || strings.Contains(status, " RUN") {
						t.Errorf("%s, after the end: exit %d\n%s", which, code, status)
					}
				}
			})
		}
	}
}

// TestParityTaskTimeAfterAKill: ajx is killed under the worker and somebody comes
// back later. The end of the task is what the worker's owner saw, or it is open:
// never the time of the rerun.
func TestParityTaskTimeAfterAKill(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		for _, second := range []string{"py", "go"} {
			for _, ends := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s then %s ended by itself %v", first, second, ends), func(t *testing.T) {
					t.Parallel()
					dir := printedTrial(t, `echo $$ > HERE/worker.pid; if [ -e HERE/short ]; then sleep 1; echo > HERE/over; else sleep 300; fi`, "true", "true", "")
					if ends {
						put(t, dir+"short", "")
					}
					worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
					defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
					if ends {
						appears(t, dir+"over")
					}
					time.Sleep(4 * time.Second)
					out := runCLI(t, second, dir, "run", "trial.toml", "--no-synthesis")
					run := dir + "own/runs/a-r1/"
					execute := util.MapOr(util.ReadMap(run + "state.json")["execute"])
					took := util.SecondsBetween(util.S(execute["started_at"]), util.S(execute["stopped_at"]))
					page := regexp.MustCompile(`(?s)Task time.{0,120}`).FindString(readFile(run + "report.html"))
					if ends && (took == nil || *took < 1 || *took > 3) || !ends && (took != nil || !strings.Contains(page, "Not recorded")) || execute["interrupted"] != true {
						t.Errorf("%v to %v, %s\n%s%s", execute["started_at"], execute["stopped_at"], page, out.stdout, out.stderr)
					}
				})
			}
		}
	}
}

// TestParityTaskTimeWhenTheStopIsCut: the second ajx is killed while it ends the
// left worker. The end that it caused is not the end of the task.
func TestParityTaskTimeWhenTheStopIsCut(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			// The worker ends at once when it is asked, what it started does not. Its error output goes
			// nowhere: dash and the bash of a Mac say "Terminated" there when their sleep ends, nobody
			// reads it after the kill, and so the write ends the shell (SIGPIPE) before its trap.
			dir := printedTrial(t, `exec 2>/dev/null; trap 'echo > HERE/asked; exit 1' TERM; (trap "" TERM; echo $$ > HERE/worker.pid; while :; do sleep 0.1; done) & while :; do sleep 0.1; done`, "true", "true", "")
			worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
			defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
			end := exec.Command(ajxArgv("go")[0], "run", "trial.toml", "--end-left-worker")
			said, err := os.Create(dir + "said")
			if err != nil {
				t.Fatal(err)
			}
			defer said.Close()
			end.Dir, end.Env, end.Stdout, end.Stderr = dir, env(), said, said
			if err := end.Start(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 400 && !here(dir+"asked"); i++ {
				time.Sleep(25 * time.Millisecond)
			}
			if !here(dir + "asked") {
				t.Fatalf("the worker was not asked to end\n%s\n%s", readFile(dir+"said"), readFile(dir+"own/runs/a-r1/execute.process.json"))
			}
			time.Sleep(300 * time.Millisecond)
			_, _ = end.Process.Kill(), end.Wait()
			time.Sleep(3 * time.Second)
			out := runCLI(t, "py", dir, "run", "trial.toml", "--no-synthesis")
			if execute := util.MapOr(util.ReadMap(dir + "own/runs/a-r1/state.json")["execute"]); execute["interrupted"] != true || execute["stopped_at"] != nil {
				t.Errorf("%v to %v\n%s%s", execute["started_at"], execute["stopped_at"], out.stdout, out.stderr)
			}
		})
	}
}
