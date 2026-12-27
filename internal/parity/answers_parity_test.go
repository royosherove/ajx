package parity

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// What `ajx run` refuses because the trial changed, status, report, its page
// and export say too: one comparison, in both CLIs. Undone, nobody says it.
func TestParityWhatTheRunRefusesIsSaidEverywhere(t *testing.T) {
	const profiles = `[environments.dev]
backend = "local"
tools = [{ name = "sh", argv = ["sh", "-c", "echo 1"], required = true }]
[agent_configurations.plain]
skills = { mode = "selected", paths = ["../shared/greet"] }
[auth.none]
type = "env"
isolates_config = true
[trial]
`
	for _, maker := range []string{"py", "go"} {
		base, trial, original, _ := rerunFolder(t, maker, "[trial]\n", profiles, `prompt_file = "task-prompt.md"`, `prompt_file = "../shared/p.md"`)
		dir := filepath.Dir(trial)
		prompt := filepath.Join(base, "shared", "p.md")
		text, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
		put(t, prompt, string(text))
		skill := filepath.Join(base, "shared", "greet", "SKILL.md")
		put(t, skill, "---\nname: greet\ndescription: Say hello.\n---\nSay hello.\n")
		if r := runCLI(t, maker, base, "run", trial, "--no-synthesis"); r.code != 0 {
			t.Fatalf("%s: %d\n%s%s", maker, r.code, r.stdout, r.stderr)
		}
		plan := filepath.Join(dir, "out", "matrix-plan.json")
		record, _ := os.ReadFile(plan)
		for _, c := range []struct{ name, file, old, new string }{
			{"[environments.dev] (changed)", trial, "echo 1", "echo 2"},
			{"[environments.dev] (gone)", trial, "[environments.dev]", "[environments.other]"},
			{"[environments.more] (new)", trial, "[trial]", "[environments.more]\nbackend = \"local\"\n[trial]"},
			{"[agent_configurations.plain] (changed)", trial, `skills = { mode = "selected", paths = ["../shared/greet"] }`, `skills = { mode = "none" }`},
			{"[agent_configurations.plain] (changed)", skill, "", "Twice.\n"},
			{"[agent_configurations] (cannot be used now: ", trial, `mode = "selected"`, `mode = "nonsense"`},
			{"the task prompt ../shared/p.md (changed)", prompt, "", "More.\n"},
			{"the task prompt ../shared/p.md (gone, or cannot be read)", prompt, "gone", ""},
			{"matrix-plan.json has no record of them", plan, `"task_inputs"`, `"task_input"`},
		} {
			was, _ := os.ReadFile(c.file)
			switch {
			case c.old == "gone":
				os.Remove(c.file)
			case c.old == "":
				put(t, c.file, string(was)+c.new)
			default:
				if !strings.Contains(string(was), c.old) {
					t.Fatalf("%s: no %q", c.name, c.old)
				}
				put(t, c.file, strings.Replace(string(was), c.old, c.new, 1))
			}
			for _, args := range [][]string{{"status", trial}, {"status", filepath.Join(dir, "out")}} {
				py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
				diff(t, maker+": "+c.name, py.stdout, gov.stdout)
				if !strings.Contains(gov.stdout, "CHANGED SINCE THESE RUNS: ") || !strings.Contains(gov.stdout, c.name) {
					t.Errorf("%s: %v does not say %q\n%s%s", maker, args, c.name, gov.stdout, gov.stderr)
				}
			}
			for _, which := range []string{"py", "go"} {
				if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code != 2 {
					t.Errorf("%s, %s: %s run exit %d\n%s%s", maker, c.name, which, r.code, r.stdout, r.stderr)
				}
			}
			if c.old != "gone" && !strings.Contains(c.name, "cannot") { // a trial that cannot be read makes no report
				for _, which := range []string{"py", "go"} {
					report := runCLI(t, which, base, "report", trial, "--no-synthesis")
					copied := runCLI(t, which, base, "export", trial, "--run", "demo-r1", "--dest", filepath.Join(t.TempDir(), "copy"))
					page, _ := os.ReadFile(filepath.Join(dir, "out", "index.html"))
					if !strings.Contains(report.stdout+report.stderr, "CHANGED SINCE") || !strings.Contains(copied.stderr, "CHANGED SINCE") || !strings.Contains(string(page), "Changed since these runs:") {
						t.Errorf("%s, %s: %s\n%s%s%s", maker, c.name, which, report.stdout, report.stderr, copied.stderr)
					}
				}
			}
			put(t, c.file, string(was))
		}
		put(t, plan, string(record))
		put(t, trial, original)
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "status", trial); r.code != 0 || strings.Contains(r.stdout, "CHANGED") {
				t.Errorf("%s: %s after the undo: %d\n%s", maker, which, r.code, r.stdout)
			}
			if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code != 0 {
				t.Errorf("%s: %s run after the undo: %d\n%s%s", maker, which, r.code, r.stdout, r.stderr)
			}
		}
		// each edit that the run refuses
		for _, change := range rerunChanges {
			put(t, trial, strings.Replace(original, change[1], change[2], 1))
			for _, which := range []string{"py", "go"} {
				if r := runCLI(t, which, base, "status", trial); !strings.Contains(r.stdout, "CHANGED SINCE THESE RUNS: ") {
					t.Errorf("%s: %s says nothing of a changed %s\n%s%s", maker, which, change[0], r.stdout, r.stderr)
				}
			}
		}
	}
}

// A [[setup]] that failed, mended or not: doctor is not ready when a run would
// start nothing, both name the way on, and that works. With another attempt to
// start doctor stays ready and says it in one line.
func TestParityDoctorAfterAFailedSetup(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "touch HERE/worked", "test -f HERE/worked", "test -f HERE/clean", "[[setup]]\nrun = \"touch -t 0102030405 .; test -f "+"HERE/ok\"\n") // the touch says what the person says: its cleanup may run
		run := filepath.Join(dir, "own", "runs", "a-r1")
		both := func(want string, code int, args ...string) string {
			t.Helper()
			py, gov := runCLI(t, "py", dir, args...), runCLI(t, "go", dir, args...)
			for _, r := range []result{py, gov} {
				if r.code != code || !strings.Contains(r.stdout, want) {
					t.Errorf("%s: %v exit %d, no %q\n%s%s", which, args, r.code, want, r.stdout, r.stderr)
				}
			}
			return gov.stdout
		}
		const never = "a-r1: its worker never starts: an earlier run stopped after [[setup]] had begun, and ajx never runs setup twice in one attempt. "
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		put(t, dir+"ok", "")
		// its cleanup is open: the folder is what it is retried from
		for _, args := range [][]string{{"doctor", "trial.toml"}, {"doctor", "trial.toml", "--offline"}, {"status", "trial.toml"}} {
			if said := both(never, 1, args...); strings.Contains(said, "or delete") {
				t.Errorf("%s: %v gives the open cleanup away\n%s", which, args, said)
			}
		}
		both("a-r1: its worker never starts: ", 1, "status", dir+"own")
		put(t, dir+"clean", "")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		way := "For a fresh attempt, use a new output_dir or delete " + run
		both("    FAILED trial.output_dir: `ajx run` would start no worker here. "+never+way+"\n", 1, "doctor", "trial.toml")
		both("  "+never+way+"\n", 1, "status", "trial.toml")

		trial, _ := os.ReadFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(string(trial), "[trial]", "[trial]\nrepetitions = 2", 1))
		if said := both("    "+never+way+"\n", 0, "doctor", "trial.toml"); !strings.Contains(said, "\nREADY") || strings.Contains(said, "FAILED") {
			t.Errorf("%s: with another attempt to start\n%s", which, said)
		}
		put(t, dir+"trial.toml", string(trial))
		if here(dir + "worked") {
			t.Fatalf("%s: a worker started", which)
		}
		if err := os.RemoveAll(run); err != nil {
			t.Fatal(err)
		}
		both("\nREADY", 0, "doctor", "trial.toml")
		if r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis"); !strings.Contains(r.stdout, "  succeeded") || !here(dir+"worked") {
			t.Errorf("%s: the way on does not work: %d\n%s%s", which, r.code, r.stdout, r.stderr)
		}
	}
}

// A named environment is made once in one attempt: after a preflight in it that
// failed, mended or not, a run starts no worker, and doctor says so. Without one the same attempt is prepared again.
func TestParityDoctorAfterAFailedPreflight(t *testing.T) {
	for _, profile := range []bool{true, false} {
		for _, which := range []string{"py", "go"} {
			more := "[[preflight]]\nrun = \"test -f HERE/ok\"\n"
			if profile {
				more = "environment = \"dev\"\nauth = \"none\"\n[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\n" + more
			}
			dir := printedTrial(t, "echo x > out.txt", "true", "touch HERE/cleaned", more)
			runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
			put(t, dir+"ok", "")
			for _, cli := range []string{"py", "go"} {
				r := runCLI(t, cli, dir, "doctor", "trial.toml", "--offline")
				if never := strings.Contains(r.stdout, "a-r1: its worker never starts: the environment of an earlier run could not be prepared"); never != profile || (r.code == 1) != profile {
					t.Errorf("profile %v, %s: doctor %d\n%s", profile, cli, r.code, r.stdout)
				}
			}
			r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
			if profile && !strings.Contains(r.stdout, "a-r1: its worker never starts: the environment of an earlier run") {
				t.Errorf("%s: the second run\n%s", which, r.stdout)
			}
			if profile {
				// a [[teardown]] that was tried without its environment (an older ajx did so on a rerun) is no cleanup that a run still finishes
				state := util.ReadMap(dir + "own/runs/a-r1/state.json")
				state["teardown"] = util.M{"status": "failed"}
				util.MapOr(state["stages"])["teardown"] = util.M{"status": "done", "at": util.Now()}
				if err := util.WriteJSON(dir+"own/runs/a-r1/state.json", state); err != nil {
					t.Fatal(err)
				}
				for _, gone := range []bool{false, true} { // also: [[setup]] and [[teardown]] failed in a container that is removed
					if gone {
						state["setup_started"], state["environment"] = true, util.M{"name": "ajx-not-there", "backend": "container"}
						state["environment_cleanup"] = util.M{"status": "removed", "confirmed": true, "teardown_repeatable": false}
						if err := util.WriteJSON(dir+"own/runs/a-r1/state.json", state); err != nil {
							t.Fatal(err)
						}
					}
					for _, cli := range []string{"py", "go"} {
						if said := runCLI(t, cli, dir, "status", "trial.toml").stdout; strings.Contains(said, "only finishes its cleanup") || strings.Contains(said, "or delete ") || !strings.Contains(said, "use a new output_dir") {
							t.Errorf("%s: gone %v: a teardown that nothing repeats\n%s", cli, gone, said)
						}
					}
				}
				os.RemoveAll(dir + "own/runs/a-r1") // what it names
				r = runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
			}
			if !strings.Contains(r.stdout, "  succeeded") {
				t.Errorf("profile %v, %s: the way on\n%s%s", profile, which, r.stdout, r.stderr)
			}
		}
	}
}

// A [[teardown]] asked for by name after a failed preflight, with a kept
// workspace: every way it can end, what status, doctor and run then say, and
// what the printed command does. ajx promises a cleanup exactly when the printed
// command runs one.
func TestParityANamedTeardownPromisesWhatACommandDoes(t *testing.T) {
	const promise = "only finishes its cleanup"
	more := "environment = \"dev\"\nauth = \"none\"\n[environments.dev]\nbackend = \"local\"\n[auth.none]\ntype = \"env\"\n[[preflight]]\nrun = \"false\"\n"
	for _, c := range []struct {
		end     string
		plain   bool // the plain run is promised to finish the cleanup, and does
		named   bool // --stages teardown,... is printed, and runs the teardown (not after Ctrl-C here: the folder is put away)
		repeats bool // the plain run runs the teardown again
	}{
		{"never begun", true, false, true},
		{"done", true, false, false},
		{"failed", false, true, false},
		{"error", true, false, true},
		{"interrupt", false, true, false},
		{"terminated", false, true, false},
		{"killed", true, false, true},
	} {
		for _, which := range []string{"py", "go"} {
			for _, way := range []string{"plain", "named"} {
				t.Run(c.end+"/"+which+"/"+way, func(t *testing.T) {
					t.Parallel()
					first := map[string]string{"failed": "exit 3", "interrupt": "sleep 60", "terminated": "sleep 60", "killed": "sleep 60"}[c.end]
					dir := printedTrial(t, "true", "true", "echo x >> HERE/ran; [ -e HERE/ok ] || "+util.OrStr(first, "true"), more)
					ran := func() int {
						data, _ := os.ReadFile(dir + "ran")
						return strings.Count(string(data), "x")
					}
					runDir := dir + "own/runs/a-r1/"
					runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--keep-workspace")
					state := util.ReadMap(runDir + "state.json")
					state["workspace_kept"] = false // the person wants it no longer: a plain run puts it away
					data, _ := json.Marshal(state)
					put(t, runDir+"state.json", string(data))
					if c.end == "error" { // what it did cannot be recorded
						if err := os.Mkdir(runDir+"teardown.json", 0o755); err != nil {
							t.Fatal(err)
						}
					}
					if stop := map[string]os.Signal{"interrupt": os.Interrupt, "terminated": syscall.SIGTERM, "killed": os.Kill}[c.end]; stop != nil {
						cmd, _ := startRun(t, which, dir, "--stages", "teardown")
						appears(t, dir+"ran")
						_ = cmd.Process.Signal(stop)
						_ = cmd.Wait()
					} else if c.end != "never begun" {
						runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis", "--stages", "teardown")
					}
					if c.end == "error" {
						_ = os.Remove(runDir + "teardown.json")
					}
					put(t, dir+"ok", "") // the cause is mended
					mark := util.S(util.Get(util.ReadMap(runDir+"state.json"), "stages", "teardown", "status"))
					if want := map[string]string{"done": "done", "failed": "done", "error": "error", "interrupt": "interrupted", "terminated": "interrupted", "killed": "running"}[c.end]; mark != want {
						t.Fatalf("the teardown stage is %q, want %q", mark, want)
					}

					status, doctor := runCLI(t, which, dir, "status", "trial.toml").stdout, runCLI(t, which, dir, "doctor", "trial.toml", "--offline").stdout
					repair := strings.Contains(status, "Repair it with: ajx run ") && strings.Contains(status, "--runs a-r1")
					if (strings.Contains(status, promise) || repair) != c.plain || strings.Contains(doctor, promise) != c.plain {
						t.Errorf("a plain run is promised: want %v\n%s\n%s", c.plain, status, doctor)
					}
					if strings.Contains(status, "--stages teardown,release,render,archive") != c.named {
						t.Errorf("the named stages are printed: want %v\n%s", c.named, status)
					}
					if c.end == "killed" {
						runCLI(t, which, dir, "report", "trial.toml", "--no-synthesis")
						if page, _ := os.ReadFile(dir + "own/index.html"); !strings.Contains(string(page), "no finished teardown is on record") {
							t.Error("index.html says nothing of the killed teardown")
						}
					}

					before, args := ran(), []string{"run", "trial.toml", "--no-synthesis", "--runs", "a-r1"}
					if way == "named" {
						args = append(args, "--stages", "teardown,release,render,archive")
					}
					r := runCLI(t, which, dir, args...)
					after := runCLI(t, which, dir, "status", "trial.toml").stdout
					clean := !strings.Contains(after, "NOT CONFIRMED") && !strings.Contains(after, "abandoned") &&
						util.Get(util.ReadMap(runDir+"state.json"), "stages", "archive", "status") == "done"
					if way == "plain" && (clean != c.plain || ran()-before != map[bool]int{true: 1}[c.repeats]) {
						t.Errorf("the plain run: clean %v, want %v; the teardown ran %d times\n%s%s\n%s", clean, c.plain, ran()-before, r.stdout, r.stderr, after)
					}
					if way == "named" && c.named && mark != "interrupted" && (!clean || ran() != before+1) {
						t.Errorf("the named stages: clean %v; the teardown ran %d times\n%s%s\n%s", clean, ran()-before, r.stdout, r.stderr, after)
					}
					// All is done that a command can do: nothing more is promised, by run neither.
					if said := r.stdout + r.stderr + after; strings.Contains(said, promise) || strings.Contains(said, "Repair it with") {
						t.Errorf("a promise after the last command\n%s%s\n%s", r.stdout, r.stderr, after)
					}
				})
			}
		}
	}
}

// While the teardown of a run works, a report made beside it does not call the
// cleanup unconfirmed.
func TestParityPagesDuringALiveTeardown(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "touch HERE/began; while [ ! -e HERE/go ]; do sleep 0.1; done", "")
		cmd, _ := startRun(t, which, dir)
		appears(t, dir+"began")
		for _, other := range []string{"py", "go"} {
			r := runCLI(t, other, dir, "report", "trial.toml", "--no-synthesis")
			page, _ := os.ReadFile(dir + "own/index.html")
			if r.code != 0 || len(page) == 0 || strings.Contains(string(page), "Cleanup not confirmed") {
				t.Errorf("%s beside %s: exit %d, %d bytes\n%s", other, which, r.code, len(page), r.stderr)
			}
		}
		put(t, dir+"go", "")
		_ = cmd.Wait()
	}
}

// An attempt that was stopped, or whose ajx was killed, has no run.json. The
// pages say of its cleanup what status says; a run of another cell writes them.
func TestParityPagesOfAStoppedAttemptSayItsCleanup(t *testing.T) {
	for _, stop := range []syscall.Signal{syscall.SIGINT, syscall.SIGKILL} {
		for _, which := range []string{"py", "go"} {
			dir := printedTrial(t, "echo $$ > HERE/worker; exec sleep 300", "true", "test ! -e HERE/fail", "[[cells]]\nid = \"b\"\nharness = \"quick\"\n[adapters.quick]\nexecute = [\"true\"]\n")
			out := dir + "own/"
			put(t, dir+"fail", "")
			cmd, _ := startRun(t, which, dir, "--cells", "a", "--no-synthesis")
			appears(t, dir+"worker")
			for pidIn(dir+"worker") == 0 {
				time.Sleep(20 * time.Millisecond)
			}
			worker := pidIn(dir + "worker")
			defer syscall.Kill(worker, syscall.SIGKILL)
			_ = cmd.Process.Signal(stop)
			_ = cmd.Wait()
			want := "a teardown command failed or timed out, or a command that ajx stopped still runs"
			if stop == syscall.SIGKILL {
				want = "no finished teardown is on record; its worker still runs"
			}
			pages := func(what, want string) {
				t.Helper()
				row := readJSON(out + "matrix.json")["runs"].([]any)[0].(map[string]any)
				page, _ := os.ReadFile(out + "index.html")
				md, _ := os.ReadFile(out + "matrix.md")
				if fmt.Sprint(row["cleanup_not_confirmed"]) != want || strings.Contains(string(page), "Cleanup not confirmed") != (want != "<nil>") ||
					strings.Contains(string(md), "- a-r1: "+want+"\n") != (want != "<nil>") {
					t.Errorf("%v, %s, %s: matrix.json %v; want %q\n%s", stop, which, what, row["cleanup_not_confirmed"], want, md)
				}
			}
			var written []string
			for _, other := range []string{"py", "go"} {
				if r := runCLI(t, other, dir, "report", "trial.toml", "--no-synthesis"); r.code != 0 {
					t.Fatalf("%s: %s", other, r.stderr)
				}
				pages("report by "+other, want)
				md, _ := os.ReadFile(out + "matrix.md")
				page, _ := os.ReadFile(out + "index.html")
				at := regexp.MustCompile(`Generated [^ ]*Z|ajx page [0-9a-f]+`)
				written = append(written, at.ReplaceAllString(string(md)+string(page), ""))
			}
			diff(t, "pages", written[0], written[1])
			os.Remove(dir + "fail")
			runCLI(t, which, dir, "run", "trial.toml", "--cells", "b", "--no-synthesis")
			pages("a run of the other cell", want)
			// Cleaned up well, nobody says it any more.
			if stop == syscall.SIGINT { // its files are in the reports
				putBack(t, runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,release,archive").stderr)
			}
			runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,release,archive")
			pages("after the cleanup", "<nil>")
			if syscall.Kill(worker, 0) == nil {
				t.Errorf("%v, %s: the worker still runs", stop, which)
			}
		}
	}
}

// The docker runner's image was built again under its tag after ajx was
// killed. A plain run refuses, so status names the cleanup, and it works.
func TestParityRepairAfterTheImageWasBuiltAgain(t *testing.T) {
	const docker = `#!/bin/sh
case "$1" in
image) cat "HERE/image" ;;
rm) echo gone >> "HERE/removed" ;;
*) echo "Error response from daemon: No such container: x" >&2; exit 1 ;;
esac
`
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "touch HERE/cleaned", "[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [\"--user\", \"1:1\"]\n")
		put(t, dir+"bin/docker", strings.ReplaceAll(docker, "HERE/", dir))
		os.Chmod(dir+"bin/docker", 0o755)
		put(t, dir+"image", "sha256:one\n")
		ajx := func(cli string, args ...string) (string, int) {
			cmd := exec.Command(goBin, args...)
			if cli == "py" {
				cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
			}
			cmd.Dir, cmd.Env = dir, env()
			for i, v := range cmd.Env {
				if path, ok := strings.CutPrefix(v, "PATH="); ok {
					cmd.Env[i] = "PATH=" + dir + "bin:" + path
				}
			}
			said, _ := cmd.CombinedOutput()
			return string(said), cmd.ProcessState.ExitCode()
		}
		if said, code := ajx(which, "run", "trial.toml", "--stages", "prepare"); code != 0 {
			t.Fatalf("%s: %s", which, said)
		}
		// what a kill leaves while the worker works
		run := dir + "own/runs/a-r1/"
		at := time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
		state, _ := os.ReadFile(run + "state.json")
		put(t, run+"state.json", strings.Replace(string(state), `"stages": {`, `"execute": {"started_at": "`+at+`", "process_record": "execute.process.json", "runner_stop": null},
  "stages": {"execute": {"status": "running", "at": "`+at+`"},`, 1))
		put(t, run+"runner.image.json", `{"image": "img:1", "id": "sha256:one"}`)
		status := func(want string) string {
			t.Helper()
			py, _ := ajx("py", "status", "trial.toml")
			gov, _ := ajx("go", "status", "trial.toml")
			diff(t, "status", py, gov)
			found := regexp.MustCompile(`ajx (run '[^\n]*)\n`).FindStringSubmatch(gov)
			if len(found) != 2 || strings.HasSuffix(found[1], " --stages teardown,release,archive") != (want != "") || !strings.Contains(gov, want) {
				t.Fatalf("%s: want %q\n%s", which, want, gov)
			}
			return found[1]
		}
		status("")
		put(t, dir+"image", "sha256:two\n")
		again := status("The docker image changed since, so it cannot be finished: ")
		for _, cli := range []string{"py", "go"} { // the refusal names it, too
			if said, code := ajx(cli, "run", "trial.toml", "--runs", "a-r1"); code != 2 || !strings.Contains(said, "`ajx run <trial> --runs a-r1 --stages teardown,release,archive`") {
				t.Errorf("%s: a plain run: %d\n%s", cli, code, said)
			}
		}
		said, _ := ajx(which, strings.Fields(strings.ReplaceAll(again, "'", ""))...)
		if left, _ := ajx(which, "status", "trial.toml"); !here(dir+"cleaned") || strings.Contains(left, "NOT CONFIRMED") || strings.Contains(left, "abandoned") {
			t.Errorf("%s: %s\n%s\n%s", which, again, said, left)
		}
	}
}

// A check in doubt (a program from before the attempt answered it) is told
// beside the verdict in every place that shows the verdict, in the same words.
// Without such a check none of them says it.
func TestParityADoubtStandsBesideEachVerdict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	for _, doubt := range []bool{true, false} {
		base, py, gov, _ := demoCopies(t, func(base, dir string) {
			outTrial(t, dir)
			check := "type = \"http\"\nurl = \"" + server.URL + "/\"\n"
			if !doubt { // a program that is not there is told apart
				check = "type = \"shell\"\nrun = \"sh -c no-such-program-of-ajx\"\n"
			}
			trial, _ := os.ReadFile(filepath.Join(dir, "trial.toml"))
			put(t, filepath.Join(dir, "trial.toml"), strings.Replace(string(trial), "[[verify]]", "[[verify]]\nname = \"page\"\n"+check+"[[verify]]", 1))
		})
		for i, which := range []string{"py", "go"} {
			dir := []string{py, gov}[i]
			trial, run := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "out", "runs", "demo-r1")
			ran := runCLI(t, which, base, "run", trial, "--no-synthesis")
			said := map[string]string{"run": ran.stdout}
			said["status"] = runCLI(t, which, base, "status", trial).stdout
			said["console since"] = runCLI(t, which, base, "console", "since", trial).stdout
			runCLI(t, which, base, "export", trial, "--run", "demo-r1", "--dest", filepath.Join(dir, "copy"))
			runCLI(t, which, base, "export", trial, "--run", "demo-r1", "--ask", "ASK-001", "--format", "issue", "--dest", filepath.Join(dir, "issue"))
			for _, path := range []string{filepath.Join(dir, "out", "index.html"), filepath.Join(dir, "out", "matrix.md"), filepath.Join(dir, "out", "matrix.json"),
				filepath.Join(run, "report.html"), filepath.Join(run, "pretty-journey.html"), filepath.Join(run, "asks.md"), filepath.Join(run, "run.json"), filepath.Join(run, "digest.md"),
				filepath.Join(dir, "copy", "report.html"), filepath.Join(dir, "copy", "journey.html"), filepath.Join(dir, "copy", "asks.md"),
				filepath.Join(dir, "issue", "ASK-001-issue.md")} {
				text, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%v\n%s\n%s", err, ran.stdout, ran.stderr)
				}
				said[strings.TrimPrefix(path, dir)] = string(text)
			}
			for _, page := range []string{"/out/index.html", "/out/runs/demo-r1/report.html", "/out/runs/demo-r1/pretty-journey.html"} {
				if strings.Contains(said[page], `<span class="badge warn">1 check(s) in doubt</span>`) != doubt {
					t.Errorf("%s: %s: the badge beside the verdict: want %v", which, page, doubt)
				}
			}
			if !doubt && !strings.Contains(said["status"], "; check page: a program it needs was not found") {
				t.Errorf("%s: status does not name the missing program:\n%s", which, said["status"])
			}
			for place, text := range said {
				if strings.Contains(text, "in doubt") != doubt {
					t.Errorf("%s: %s: in doubt: want %v\n%.1500s", which, place, doubt, text)
				}
			}
		}
	}
}
