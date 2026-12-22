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
			{"sleep 623 & echo $! > " + pidFile + "; echo up", "^up$"},
			{"kill -0 $(cat " + pidFile + ") && echo there", "there"},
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
run = "kill -0 $(cat ` + pidFile + `)"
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
			answers[which] += fmt.Sprintf("\npassed=%v detail=%v code=%v timed_out=%v", c["passed"], c["detail"], c["exit_code"], c["timed_out"])
		}
		if left := stillRunning(t, pidsIn(pidFile)); len(left) > 0 {
			t.Errorf("%s: the server of a check outlived the run: %v", which, left)
		}
		os.WriteFile(trial, []byte(strings.Replace(body, "[[teardown]]", "location = \"environment\"\n[runner]\ntype = \"docker\"\n"+
			"image = \"i\"\n[[teardown]]", 1)), 0o644)
		refused := runCLI(t, which, dir, "validate", trial)
		refusals[which] = fmt.Sprintf("exit=%d %s%s", refused.code, refused.stdout, refused.stderr)
	}
	want := ""
	for _, c := range []string{"true exit=0 code=0", "false exit=0; expect_stdout not found code=0", "true exit=0 code=0",
		"false exit=3 code=3", "true exit=0 code=0", "true exit=0 code=0"} {
		passed, rest, _ := strings.Cut(c, " ")
		want += "\npassed=" + passed + " detail=" + rest + " timed_out=false"
	}
	if !strings.HasSuffix(answers["go"], want) {
		t.Errorf("go: not the right answers:\n%s\nwant the end:%s", answers["go"], want)
	}
	diff(t, "answers of the checks", answers["py"], answers["go"])
	if !strings.Contains(refusals["go"], `verify[5].location = "environment" needs an environment profile`) {
		t.Errorf("go: not refused: %s", refusals["go"])
	}
	diff(t, "a location the cell cannot give", refusals["py"], refusals["go"])
}
