package parity

import (
	"bytes"
	"encoding/base64"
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
			// broken: only the worker can be ended, and every place says that the cleanup is owed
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
			if headline, _ := since(t, impl, base, trial); broken && !strings.Contains(headline, "its worker has ended; its cleanup did not run") {
				t.Errorf("%s: a broken trial file, after Stop: %s", impl, headline)
			} else if broken && (!strings.Contains(headline, "repair it, then ask again with: ") || strings.Contains(headline, "--runs a-r1")) {
				t.Errorf("%s: a broken trial file: a command that cannot work: %s", impl, headline)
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

// TestParityADeadAttemptOfAChangedTrial: the check was tightened after ajx was
// killed. A run would refuse to go on, so the command named only cleans up.
func TestParityADeadAttemptOfAChangedTrial(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, _ := verdictFolder(t, "true", "test -d .", "slow", 60)
		worker := killedRun(t, impl, base, trial)
		defer syscall.Kill(worker, syscall.SIGKILL)
		data, _ := os.ReadFile(trial)
		if err := os.WriteFile(trial, bytes.Replace(data, []byte("test -d ."), []byte("test -d . && true"), 1), 0o644); err != nil {
			t.Fatal(err)
		}
		want := "The trial changed since, so it cannot be finished: end its worker and clean up with: "
		command := " run '" + trial + "' --runs a-r1 --stages teardown,release,archive"
		for _, reader := range []string{"py", "go"} {
			status := runCLI(t, reader, base, "status", trial)
			headline, _ := since(t, reader, base, trial)
			for what, text := range map[string]string{"status": status.stdout, "since": headline} {
				if !strings.Contains(text, want) || !strings.Contains(text, command) {
					t.Errorf("%s run, %s %s: %s", impl, reader, what, text)
				}
			}
		}
		runCLI(t, impl, base, "run", trial, "--runs", "a-r1", "--stages", "teardown,release,archive")
		if after := runCLI(t, "go", base, "status", trial); syscall.Kill(worker, 0) == nil || strings.Contains(after.stdout, "abandoned") {
			t.Errorf("%s: the named command did not end it\n%s", impl, after.stdout)
		}
	}
}

// TestParityADeadAttemptOfATrialThatCannotLoad: an older ajx ran with a budget of 0, which is refused now. The
// trial did not change and the attempt can be finished, so status names what to repair.
func TestParityADeadAttemptOfATrialThatCannotLoad(t *testing.T) {
	base, trial, _ := verdictFolder(t, "true", "test -d .", "slow", 60)
	worker := killedRun(t, "go", base, trial)
	defer syscall.Kill(worker, syscall.SIGKILL)
	good, _ := os.ReadFile(trial)
	bad := bytes.Replace(good, []byte("[trial]\n"), []byte("[trial]\nmax_budget_usd = 0\n"), 1)
	for _, reader := range []string{"py", "go"} {
		for data, want := range map[string]string{string(bad): "remove the line for no cap. The trial file cannot be used now: repair it, then ask again with: ",
			string(good): "Repair it with: "} {
			if err := os.WriteFile(trial, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if r := runCLI(t, reader, base, "status", trial); !strings.Contains(r.stdout, want) || strings.Contains(r.stdout, "changed since") {
				t.Errorf("%s status, want %q:\n%s", reader, want, r.stdout)
			}
		}
	}
}

// TestParityAnAttemptThatIsNoLongerPlannedStillOwesItsCleanup: `repetitions`
// was lowered after ajx was killed. The attempt is named, its command ends the
// worker and cleans up, and `ci --require-cleanup` does not pass over it.
func TestParityAnAttemptThatIsNoLongerPlannedStillOwesItsCleanup(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, run := verdictFolder(t, "true", "test -d .", "slow", 60)
		worker := killedRun(t, impl, base, trial)
		defer syscall.Kill(worker, syscall.SIGKILL)
		gone := filepath.Join(filepath.Dir(run), "b-r2") // the attempt of a repetition that is not planned
		if err := os.Rename(run, gone); err != nil {
			t.Fatal(err)
		}
		for _, of := range util.GlobIn(home, ".local/state/ajx/kept/*/of") { // else a-r1 comes back
			if strings.Contains(readFile(of), base64.StdEncoding.EncodeToString([]byte(filepath.Join(base, "trial", "out")))) {
				gone := filepath.Dir(of) + "/reports"
				if err := os.RemoveAll(gone); err != nil {
					t.Fatal(err)
				}
			}
		}
		state := filepath.Join(gone, "state.json") // it says which cell it was made with
		data, _ := os.ReadFile(state)
		if err := os.WriteFile(state, bytes.ReplaceAll(data, []byte(`"slow"`), []byte(`"good"`)), 0o644); err != nil {
			t.Fatal(err)
		}
		runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "b")
		rp, rg := runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
		command := " run '" + trial + "' --runs b-r2 --stages teardown,release,archive\n"
		for reader, r := range map[string]result{"py": rp, "go": rg} {
			if r.code != 1 || !strings.Contains(r.stdout, "b-r2 was abandoned during execute") || !strings.Contains(r.stdout, "no longer plans it") || !strings.Contains(r.stdout, command) {
				t.Errorf("%s run, %s status: exit %d\n%s", impl, reader, r.code, r.stdout)
			}
		}
		ci := func() (int, string) {
			r := runCLI(t, "go", base, "ci", trial, "--output", filepath.Join(base, "trial", "out"), "--allow-reuse", "--require-cleanup", "--cells", "b")
			return r.code, r.stdout + r.stderr
		}
		if code, text := ci(); code != 1 || !strings.Contains(text, "b-r2 is no longer in the plan") {
			t.Errorf("%s run: ci passes over it: exit %d\n%s", impl, code, text)
		}
		runCLI(t, impl, base, "run", trial, "--runs", "b-r2", "--stages", "teardown,release,archive")
		if syscall.Kill(worker, 0) == nil {
			t.Errorf("%s: its clean-up command left the worker", impl)
		}
		if code, text := ci(); strings.Contains(text, "b-r2") {
			t.Errorf("%s run: ci after the clean-up: exit %d\n%s", impl, code, text)
		}
	}
}

// TestParityAServerOfAnEndedWorkerIsNotItsWorker: ajx was killed while a check
// ran. The worker had ended by then, the server it started had not: each CLI
// says so about a run of the other one, too.
func TestParityAServerOfAnEndedWorkerIsNotItsWorker(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, _ := verdictFolder(t, "sleep 90 >/dev/null 2>&1 & echo $! > server.pid",
			"test ! -e BASE/check.pid || exit 0; echo $$ > BASE/check.pid; cp server.pid BASE/worker.pid; exec sleep 90", "good", 60)
		server := killedRun(t, impl, base, trial)
		data, _ := os.ReadFile(filepath.Join(base, "check.pid"))
		check, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		t.Cleanup(func() {
			for _, pid := range []int{server, check} {
				if pid > 1 {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		})
		for _, reader := range []string{"py", "go"} {
			status := runCLI(t, reader, base, "status", trial)
			if status.code != 1 || !strings.Contains(status.stdout, "a-r1 was abandoned during verify") ||
				!strings.Contains(status.stdout, fmt.Sprintf("its worker ended, but what it started STILL RUNS: %d (sleep)", server)) {
				t.Errorf("%s run, %s status: exit %d\n%s", impl, reader, status.code, status.stdout)
			}
		}
		runCLI(t, impl, base, "run", trial, "--runs", "a-r1", "--stages", "teardown,release,archive")
		if after := runCLI(t, "go", base, "status", trial); syscall.Kill(server, 0) == nil || strings.Contains(after.stdout, "abandoned") {
			t.Errorf("%s: the cleanup did not end the server\n%s", impl, after.stdout)
		}
	}
}
