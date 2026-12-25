package parity

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An empty file that a command or the worker of the trial makes is no change of
// the person, however soon or late the next command of ajx looks.
func TestParityEmptyFileMadeWhileTheAttemptsRan(t *testing.T) {
	for _, wait := range []time.Duration{0, 2500 * time.Millisecond} {
		answers := map[string]string{}
		for _, which := range []string{"py", "go"} {
			dir := realpath(t.TempDir())
			os.Mkdir(filepath.Join(dir, "cases"), 0o755)
			os.WriteFile(filepath.Join(dir, "cases", "a.json"), []byte("{}\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			trial := filepath.Join(dir, "trial.toml")
			os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "touch `+dir+`/cases/worker.flag"]
[[setup]]
run = "touch `+dir+`/cases/setup.flag"
[[verify]]
run = "true"
[[cells]]
id = "s"
harness = "quick"
`), 0o644)
			for _, args := range [][]string{{"run", trial, "--no-synthesis"}, {"status", trial}, {"run", trial, "--no-synthesis"}, {"status", trial}} {
				res := runCLI(t, which, dir, args...)
				said := ""
				for _, line := range strings.Split(res.stdout+res.stderr, "\n") {
					if strings.Contains(line, ".flag") {
						said += strings.ReplaceAll(line, dir, "DIR") + "\n"
					}
				}
				if !strings.Contains(said, "cases/setup.flag (new while the attempts ran), cases/worker.flag (new while the attempts ran)") || strings.Contains(said, "(new)") {
					t.Errorf("%s %s after %v: exit %d\n%s", which, args[0], wait, res.code, said)
				}
				answers[which] += fmt.Sprintf("== %s: exit %d\n%s", args[0], res.code, said)
				time.Sleep(wait)
			}
		}
		diff(t, fmt.Sprintf("empty files, asked after %v", wait), answers["py"], answers["go"])
	}
}

// What ajx prints can reach a file only after the run has looked at it (`| tail`
// waits for the end): it stays ajx's output, also under a secret's name.
func TestParityOutputThatReachesItsFileAfterTheRun(t *testing.T) {
	answers := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		os.Mkdir(filepath.Join(dir, "cases"), 0o755)
		os.WriteFile(filepath.Join(dir, "cases", "a.json"), []byte("{}\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial, ready := filepath.Join(dir, "trial.toml"), filepath.Join(realpath(t.TempDir()), "ready")
		text := `[trial]
id = "t"
product = "p"
workspace_root = "` + filepath.Join(dir, "ws") + `"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[setup]]
run = "test -e ` + ready + `"
[[verify]]
run = "true"
[[cells]]
id = "s"
harness = "quick"
`
		os.WriteFile(trial, []byte(text), 0o644)
		runCLI(t, which, dir, "run", trial, "--no-synthesis") // no attempt has a verdict
		os.WriteFile(ready, nil, 0o644)
		os.WriteFile(trial, []byte(text+"[[cells]]\nid = \"z\"\nharness = \"quick\"\n"), 0o644)
		ajx := []string{goBin}
		if which == "py" {
			ajx = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
		}
		for _, name := range []string{"tokens.txt", "out.txt"} {
			cmd := exec.Command("/bin/sh", append([]string{"-c", `out=$1; shift; "$@" | tail -5 > "$out"`, "sh", filepath.Join(dir, "cases", name)},
				append(ajx, "run", trial, "--no-synthesis")...)...)
			cmd.Dir, cmd.Env = dir, env()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", which, err, out)
			}
			if saved, _ := os.ReadFile(filepath.Join(dir, "cases", name)); len(saved) == 0 {
				t.Fatalf("%s: nothing in %s", which, name)
			}
		}
		for _, args := range [][]string{{"status", trial}, {"run", trial, "--no-synthesis"}} {
			res := runCLI(t, which, dir, args...)
			if said := res.stdout + res.stderr; res.code == 2 || strings.Contains(said, "cases/") {
				t.Errorf("%s %s: exit %d\n%s", which, args[0], res.code, said)
			}
			answers[which] += fmt.Sprintf("%s: exit %d\n", args[0], res.code)
		}
	}
	diff(t, "output that came late", answers["py"], answers["go"])
}
