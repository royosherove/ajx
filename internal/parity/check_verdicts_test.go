package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Both CLIs judge the same checks the same way: a pattern far from the end of a
// long output, odd bytes and line ends, and a background server that holds the
// output, that a later check and the teardown still use, and that ends with the run.
func TestParityCheckVerdicts(t *testing.T) {
	long := `i=0; while [ $i -lt 4000 ]; do echo 123456789; i=$((i+1)); done`
	answers, refusals := map[string]string{}, map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		pidFile := filepath.Join(dir, "server.pid")
		var checks strings.Builder
		for _, c := range [][2]string{
			{"echo id,item; " + long, "^id,item$"},
			{long, "absent"},
			{`printf "a\342\202b\r\nno end"`, "^a.b$"},
			{`printf "a\342\202b\r\nno end"; exit 3`, "end$"},
			{"sleep 623 >/dev/null 2>&1 & echo $! > " + pidFile + "; echo up", "^up$"},
			{"kill -0 $(cat " + pidFile + ") && echo there", "there"},
			{"sleep 623 & echo $! >> " + pidFile, "late"},
		} {
			fmt.Fprintf(&checks, "[[verify]]\nrun = '%s'\nexpect_stdout = '%s'\ntimeout = 60\n", c[0], c[1])
		}
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		body := `[trial]
id = "t"
product = "p"
workspace_root = "` + filepath.Join(dir, "ws") + `"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
` + checks.String() + `[[teardown]]
run = "kill -0 $(head -n 1 ` + pidFile + `)"
[[cells]]
id = "s"
harness = "quick"
`
		os.WriteFile(trial, []byte(body), 0o644)
		res := runCLI(t, which, dir, "run", trial, "--stages", "prepare,execute,verify,teardown")
		run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		verify := readJSON(filepath.Join(run, "verify.json"))
		list, _ := verify["checks"].([]any)
		answers[which] = fmt.Sprintf("exit=%d outcome=%v stages[%s]", res.code, verify["outcome"], stageStatuses(t, run))
		for _, item := range list {
			c := item.(map[string]any)
			answers[which] += fmt.Sprintf("\npassed=%v detail=%v code=%v timed_out=%v held=%v", c["passed"], c["detail"], c["exit_code"], c["timed_out"], c["output_held_open"] == true)
		}
		if left := stillRunning(t, pidsIn(pidFile)); len(left) > 0 {
			t.Errorf("%s: the server of a check outlived the run: %v", which, left)
		}
		// The checks alone, after the teardown: nothing else stops the servers then.
		runCLI(t, which, dir, "run", trial, "--stages", "verify")
		if pids := pidsIn(pidFile); len(pids) != 2 || len(stillRunning(t, pids)) > 0 {
			t.Errorf("%s: a server outlived --stages verify: %v", which, pids)
		}
		os.WriteFile(trial, []byte(strings.Replace(body, "[[teardown]]", "location = \"environment\"\n[runner]\ntype = \"docker\"\n"+
			"image = \"i\"\n[[teardown]]", 1)), 0o644)
		refused := runCLI(t, which, dir, "validate", trial)
		refusals[which] = fmt.Sprintf("exit=%d %s%s", refused.code, refused.stdout, refused.stderr)
	}
	want := ""
	for i, c := range []string{"true exit=0 code=0", "false exit=0; expect_stdout not found code=0", "true exit=0 code=0",
		"false exit=3 code=3", "true exit=0 code=0", "true exit=0 code=0",
		"false exit=0; expect_stdout not found; a background process still held the output 5 seconds after the command ended, " +
			"and what it wrote later was not looked at code=0"} {
		passed, rest, _ := strings.Cut(c, " ")
		want += "\npassed=" + passed + " detail=" + rest + " timed_out=false held=" + fmt.Sprint(i == 6)
	}
	if !strings.HasSuffix(answers["go"], want) {
		t.Errorf("go: not the right answers:\n%s\nwant the end:%s", answers["go"], want)
	}
	diff(t, "answers of the checks", answers["py"], answers["go"])
	if !strings.Contains(refusals["go"], `verify[6].location = "environment" needs an environment profile`) {
		t.Errorf("go: not refused: %s", refusals["go"])
	}
	diff(t, "a location the cell cannot give", refusals["py"], refusals["go"])
}

// A stop cuts the teardown: the server a check left ends before the archive
// moves the workspace it may still write in.
func TestParityCheckServerEndsBeforeTheArchive(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		pidFile, ended := filepath.Join(dir, "server.pid"), filepath.Join(dir, "ended")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "server.sh"), []byte(`trap 'if [ -d "$1" ]; then echo before; else echo after; fi > `+ended+`; exit' TERM
echo $$ > `+pidFile+`
while :; do sleep 0.1; done
`), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
run = 'sh `+filepath.Join(dir, "server.sh")+` "$PWD" >/dev/null 2>&1 & while [ ! -s `+pidFile+` ]; do sleep 0.05; done'
[[teardown]]
run = "kill -INT $PPID; sleep 30"
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		res := runCLI(t, which, dir, "run", trial, "--stages", "prepare,execute,verify,teardown")
		if left := stillRunning(t, pidsIn(pidFile)); len(left) > 0 {
			t.Errorf("%s: the server outlived the run: %v", which, left)
		}
		run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		when, _ := os.ReadFile(ended)
		if stages := stageStatuses(t, run); string(when) != "before\n" || !strings.Contains(stages, "archive") {
			t.Errorf("%s: the server ended %q the archive (exit %d, stages %s)\n%s%s", which, when, res.code, stages, res.stdout, res.stderr)
		}
	}
}

// A stop while ajx ends a server that ignores TERM: every teardown command had
// passed, and that stays on record.
func TestParityStopWhileACheckServerIsEnded(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		pidFile := filepath.Join(dir, "server.pid")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
run = "(trap '' TERM; echo > ready; while :; do sleep 0.2; done) >/dev/null 2>&1 & echo $! > `+pidFile+`; while [ ! -e ready ]; do sleep 0.05; done"
[[teardown]]
run = "ajx=$PPID; (sleep 1; kill -INT $ajx) >/dev/null 2>&1 &"
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		res := runCLI(t, which, dir, "run", trial, "--stages", "prepare,execute,verify,teardown")
		state := readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "state.json"))
		teardown, _ := state["teardown"].(map[string]any)
		if res.code != 130 || teardown["status"] != "ok" || len(stillRunning(t, pidsIn(pidFile))) > 0 {
			t.Errorf("%s: exit %d, teardown %v, server left: %v\n%s%s", which, res.code, teardown, stillRunning(t, pidsIn(pidFile)), res.stdout, res.stderr)
		}
	}
}

// Checks without a teardown: what their server writes while ajx ends it was
// written by the trial, so the next run is not refused for a changed file.
func TestParityCheckServerWritesAsItEnds(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		data := filepath.Join(dir, "data.txt")
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(data, []byte("0\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "server.sh"), []byte(`trap 'sleep 0.3; echo $$ > `+data+`; exit' TERM
echo $$ > "$1"
while :; do sleep 0.1; done
`), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
run = 'rm -f ready; sh `+filepath.Join(dir, "server.sh")+` ready >/dev/null 2>&1 & while [ ! -s ready ]; do sleep 0.05; done'
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
		for _, stages := range []string{"prepare,execute,verify", "teardown", "verify", "verify"} {
			before, _ := os.ReadFile(data)
			res := runCLI(t, which, dir, "run", trial, "--stages", stages)
			after, _ := os.ReadFile(data)
			if res.code != 0 || (string(after) != string(before)) != (stages != "teardown") {
				t.Errorf("%s: --stages %s: exit %d, data %q then %q\n%s%s", which, stages, res.code, before, after, res.stdout, res.stderr)
			}
		}
	}
}
