package parity

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// killedRun starts `ajx run` of cell a, waits for its worker and kills ajx alone.
func killedRun(t *testing.T, impl, base, trial string) (worker int) {
	t.Helper()
	argv := []string{goBin}
	if impl == "py" {
		argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
	}
	return killedCommand(t, base, append(argv, "run", trial, "--no-synthesis", "--cells", "a")...)
}

// killedCommand starts ajx, waits for its worker and kills ajx alone.
func killedCommand(t *testing.T, base string, argv ...string) (worker int) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = base, env()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 600 && worker == 0; i++ {
		data, _ := os.ReadFile(filepath.Join(base, "worker.pid"))
		worker, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		time.Sleep(50 * time.Millisecond)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if worker == 0 || syscall.Kill(worker, 0) != nil {
		t.Fatalf("%v: the worker did not outlive its ajx", argv)
	}
	return worker
}

// TestParityStopEndsTheWorkerOfAKilledRun: the console says that a worker
// still runs, and its Stop ends it and runs the cleanup; when the trial file
// is broken, it ends the worker.
func TestParityStopEndsTheWorkerOfAKilledRun(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		for _, broken := range []bool{false, true} {
			base, trial, run := verdictFolder(t, "true", "test -d .", "slow", 60)
			worker := killedRun(t, impl, base, trial)
			for _, reader := range []string{"py", "go"} {
				headline, row := since(t, reader, base, trial)
				left := util.MapOr(row["abandoned"])
				if !strings.Contains(headline, "a-r1 was abandoned during execute") || !strings.Contains(headline, "STILL RUNS") || left["worker"] != "runs" || left["may_run"] != true ||
					left["cleanup"] != "not_run" {
					t.Errorf("%s run, %s since: %s %v", impl, reader, headline, left)
				}
			}
			if broken {
				data, _ := os.ReadFile(trial)
				if err := os.WriteFile(trial, append(data, "\n[[[broken\n"...), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			opened := runCLI(t, impl, base, "console", "open", trial, "--no-open")
			link := regexp.MustCompile(`(http://[0-9.:]+)/#token=([^\s&]+)`).FindStringSubmatch(opened.stdout + opened.stderr)
			if link == nil {
				t.Fatalf("%s: no console link\n%s", impl, opened.stderr)
			}
			t.Cleanup(func() { runCLI(t, impl, base, "console", "stop", trial) })
			press := func() (int, string) {
				req, _ := http.NewRequest("POST", link[1]+"/api/stop", bytes.NewReader([]byte("{}")))
				req.Header.Set("X-AJX-Token", link[2])
				req.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				body, _ := io.ReadAll(res.Body)
				return res.StatusCode, string(body)
			}
			if code, body := press(); code != 200 {
				t.Fatalf("%s, broken %v: Stop answered %d %s", impl, broken, code, body)
			}
			state := func() util.M { return util.ReadMap(filepath.Join(run, "state.json")) }
			for i := 0; i < 400 && (syscall.Kill(worker, 0) == nil || !broken && util.S(util.Get(state(), "stages", "archive", "status")) != "done"); i++ {
				time.Sleep(50 * time.Millisecond)
			}
			if syscall.Kill(worker, 0) == nil {
				syscall.Kill(worker, syscall.SIGKILL)
				t.Fatalf("%s, broken %v: Stop left the worker running", impl, broken)
			}
			if got := fmt.Sprint(util.Get(state(), "teardown", "status")); !broken && got != "ok" {
				t.Errorf("%s: the cleanup after Stop: %s", impl, got)
			}
			for i := 0; i < 200; i++ { // the command it started ends
				if code, body := press(); code == 400 && strings.Contains(body, "no run is in progress") {
					break
				} else if i == 199 {
					t.Errorf("%s, broken %v: with nothing left Stop answers %d %s", impl, broken, code, body)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
}
