package parity

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The two CLIs read each other's kept synthesis: neither pays again for what
// the other one made. The reporter is a claude stand-in that counts its calls.
func TestParityKeptSynthesis(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "recording-claude"))
	if err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(fakeBin, "claude")
	plain, err := os.ReadFile(claude)
	if err != nil {
		t.Fatal(err)
	}
	defer os.WriteFile(claude, plain, 0o755)
	base := t.TempDir()
	record := filepath.Join(base, "calls.log")
	os.WriteFile(claude, []byte(strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\nAJX_FAKE_REC='"+record+"'\n", 1)), 0o755)
	os.WriteFile(filepath.Join(base, "task-prompt.md"), []byte("say hi\n"), 0o644)
	trial := filepath.Join(base, "trial.toml")
	os.WriteFile(trial, []byte(fmt.Sprintf(`[trial]
id = "t"
product = "Prüfung \"q\" 😀"
workspace_root = %q
output_dir = "out"
[task]
prompt_file = "task-prompt.md"
[[verify]]
name = "true"
run = "true"
[reporter]
harness = "claude-code"
model = "m"
effort = "low"
auth = "gateway"
[auth.gateway]
type = "env"
env = { ANTHROPIC_BASE_URL = "http://localhost:1", NOTE = "é\t😀" }
unset = ["OTHER"]
isolates_config = true
[[cells]]
id = "a"
harness = "claude-code"
[[cells]]
id = "b"
harness = "claude-code"
`, filepath.Join(base, "ws"))), 0o644)
	if r := runCLI(t, "py", base, "run", trial, "--no-synthesis"); r.code != 0 {
		t.Fatalf("run: %d %s%s", r.code, r.stdout, r.stderr)
	}
	asks := filepath.Join(base, "out", "runs", "a-r1", "asks.json")
	data, _ := os.ReadFile(asks)
	calls := func() int {
		data, _ := os.ReadFile(record)
		return strings.Count(string(data), "synthesize.reporter")
	}
	for i, order := range [][2]string{{"py", "go"}, {"go", "py"}} {
		// text the two languages could spell differently, longer than the 400 characters that are sent
		text := strings.Repeat(fmt.Sprintf(`%d ü😀 \u2028 \" \\ <&> \u007f 1.0 `, i), 40)
		os.WriteFile(asks, []byte(strings.Replace(string(data), `"how_observed": "x"`, `"how_observed": "`+text+`"`, 1)), 0o644)
		before := calls()
		first := runCLI(t, order[0], base, "report", trial)
		page, _ := os.ReadFile(filepath.Join(base, "out", "matrix.md"))
		if first.code != 0 || calls() != before+1 || !strings.Contains(string(page), "Shared ask") {
			t.Fatalf("%s: exit %d, %d calls\n%s", order[0], first.code, calls()-before, first.stderr)
		}
		second := runCLI(t, order[1], base, "report", trial)
		again := runCLI(t, order[0], base, "report", trial)
		same(t, "report from the kept synthesis", again, second, nil)
		if after, _ := os.ReadFile(filepath.Join(base, "out", "matrix.md")); string(after) != string(page) || calls() != before+1 {
			t.Errorf("%s after %s: %d calls, same page %v\n%s", order[1], order[0], calls()-before, string(after) == string(page), second.stderr)
		}
	}
	// a stop during the call ends the reporter's program too, and the next report works
	worker := filepath.Join(base, "worker.pid")
	answering, err := os.ReadFile(claude)
	if err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"py", "go"} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			os.Remove(worker)
			os.WriteFile(claude, []byte("#!/bin/sh\necho $$ > '"+worker+".tmp'; mv '"+worker+".tmp' '"+worker+"'; exec sleep 60\n"), 0o755)
			cmd := exec.Command(goBin, "report", trial, "--new-synthesis")
			if which == "py" {
				cmd = exec.Command(python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx"), "report", trial, "--new-synthesis")
			}
			cmd.Dir, cmd.Env = base, env()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := 0
			for end := time.Now().Add(30 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				data, _ := os.ReadFile(worker)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			}
			if pid == 0 {
				cmd.Process.Kill()
				t.Fatalf("%s: the reporter did not start", which)
			}
			cmd.Process.Signal(sig)
			cmd.Wait()
			gone := false
			for end := time.Now().Add(10 * time.Second); !gone && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				gone = syscall.Kill(pid, 0) == syscall.ESRCH
			}
			if !gone {
				syscall.Kill(pid, syscall.SIGKILL)
			}
			if !gone || cmd.ProcessState.ExitCode() != 130 {
				t.Errorf("%s stopped by %v: exit %d, reporter ended %v", which, sig, cmd.ProcessState.ExitCode(), gone)
			}
			os.WriteFile(claude, answering, 0o755)
			before := calls()
			if r := runCLI(t, which, base, "report", trial); r.code != 0 || calls() != before {
				t.Errorf("%s after %v: exit %d, %d calls\n%s", which, sig, r.code, calls()-before, r.stderr)
			}
		}
	}
	for _, args := range [][]string{{"report", "-h"}, {"report", "x", "--no-synthesis", "--new-synthesis"}} {
		py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
		// the Go CLI also has --json
		cut := func(s string) string {
			s = strings.ReplaceAll(s, " [--json]", "")
			i := strings.Index(s, "  --json ")
			if i >= 0 {
				s = s[:i]
			}
			return strings.TrimSpace(s)
		}
		if py.code != gov.code || cut(py.stdout) != cut(gov.stdout) || cut(py.stderr) != cut(gov.stderr) {
			t.Errorf("%v: python %d\n%s%s\ngo %d\n%s%s", args, py.code, py.stdout, py.stderr, gov.code, gov.stdout, gov.stderr)
		}
	}
}
