package parity

import (
	"fmt"
	"os"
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
