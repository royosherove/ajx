package parity

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestParityThePersonsOwnServer: a server that works in the starting files' folder is told by validate, doctor, a run before its worker
// starts and status, in the same words, and right and wrong work keep their verdict. A [[preflight]] that looks for it ends that.
func TestParityThePersonsOwnServer(t *testing.T) {
	const quiet = "[[preflight]]\nrun = \"curl -s http://localhost:%s/ || true\"\n"
	for _, c := range []struct {
		check, more, outcome string
		said                 bool
	}{{"sh test.sh", "", "succeeded", true}, {"sh test.sh; false", "", "failed", true}, {"test -f a.txt", "", "succeeded", false}, {"sh test.sh", quiet, "succeeded", false}} {
		port, more := fmt.Sprint(freePort(t)), c.more
		if more != "" {
			more = fmt.Sprintf(more, port)
		}
		var said [2]string
		for i, which := range []string{"py", "go"} {
			dir := printedTrial(t, "true", c.check, "true", more)
			put(t, dir+"fixture/test.sh", "exit 0\n")
			put(t, dir+"fixture/page.txt", "x\n")
			put(t, dir+"server.py", apartServer)
			server := exec.Command(python, dir+"server.py", port, dir+"pids") // the port is on its command line, so it is no helper's
			server.Dir = dir + "fixture"
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			end := func() { _ = server.Process.Kill(); _ = server.Wait() }
			t.Cleanup(end)
			for till := time.Now().Add(20 * time.Second); len(pidsIn(dir+"pids")) == 0; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(till) {
					t.Fatal("the server did not start")
				}
			}
			for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--no-synthesis"}, {"status"}} {
				r := runCLI(t, which, dir, append([]string{args[0], dir + "trial.toml"}, args[1:]...)...)
				lines := regexp.MustCompile(`(?:a|while this check ran, a) server of yours .*`).FindAllString(r.stdout+r.stderr, -1)
				if (len(lines) > 0) != c.said || c.said && args[0] == "validate" && len(lines) != 1 {
					t.Errorf("%s %v, %q: said %q\n%s%s", which, args, c.check, lines, r.stdout, r.stderr)
				}
				said[i] += args[0] + ": " + strings.Join(lines, "\n") + "\n"
			}
			said[i] = strings.ReplaceAll(said[i], fmt.Sprintf("pid %d ", server.Process.Pid), "pid N ")
			if verify := readJSON(filepath.Join(dir, "own", "runs", "a-r1", "verify.json")); verify["outcome"] != c.outcome {
				t.Errorf("%s %q: %v, want %s", which, c.check, verify["outcome"], c.outcome)
			}
			end()
		}
		diff(t, c.check, said[0], said[1])
	}
}
