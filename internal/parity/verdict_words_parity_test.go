package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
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

const verdictTrial = `[trial]
id = "t"
product = "p"
workspace_root = %q
output_dir = "out"
timeout_seconds = %d

[task]
prompt_file = "task-prompt.md"

[[verify]]
name = "outcome"
run = '''%s'''

[[teardown]]
run = "true"

[reporter]
harness = "console-demo"

[adapters.good]
execute = ["/bin/sh", "-c", %q]

[adapters.slow]
execute = ["/bin/sh", "-c", "echo $$ > %s/worker.pid; exec sleep 60"]

[[cells]]
id = "a"
harness = %q

[[cells]]
id = "b"
harness = "good"
`

func verdictFolder(t *testing.T, worker, check, harness string, limit int) (base, trial, run string) {
	t.Helper()
	base = realpath(t.TempDir())
	dir := filepath.Join(base, "trial")
	copyTree(t, example("console-demo"), dir)
	trial = filepath.Join(dir, "trial.toml")
	text := fmt.Sprintf(verdictTrial, filepath.Join(realpath(t.TempDir()), "ws"), limit, strings.ReplaceAll(check, "BASE", base), worker, base, harness)
	if err := os.WriteFile(trial, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return base, trial, filepath.Join(dir, "out", "runs", "a-r1")
}

func since(t *testing.T, impl, base, trial string) (headline string, run util.M) {
	t.Helper()
	r := runCLI(t, impl, base, "console", "since", trial, "--cursor", "0")
	var doc util.M
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		t.Fatalf("%s since: %v\n%s", impl, err, r.stderr)
	}
	for _, one := range util.Maps(doc["runs"]) {
		if one["id"] == "a-r1" {
			run = one
		}
	}
	return util.S(doc["headline"]), run
}

// TestParityADoubtStandsBesideTheVerdict: no place of either CLI prints a
// plain verdict when the checks hit credential errors or judged what a worker
// left that did not end well.
func TestParityADoubtStandsBesideTheVerdict(t *testing.T) {
	const cred, limit = "1 check(s) hit credential errors", "the worker reached the time limit"
	for _, c := range []struct {
		what, worker, check, outcome, doubt, badge string
		limit                                      int
	}{
		{"credential errors", "true", "echo 'Unable to locate credentials' >&2", "succeeded", cred, "Not verified: credential errors", 60},
		{"credential errors on standard output", "true", "(echo 'Unable to locate'' credentials' >&2) 2>&1", "succeeded", cred, "Not verified: credential errors", 60},
		{"time limit", "sleep 30", "test -s out.txt", "failed", limit, "Verification failed", 1},
	} {
		for _, impl := range []string{"py", "go"} {
			base, trial, run := verdictFolder(t, c.worker, c.check, "good", c.limit)
			runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "a")
			for _, reader := range []string{"py", "go"} {
				headline, row := since(t, reader, base, trial)
				if !strings.Contains(headline, "a-r1: "+c.outcome+" ("+c.doubt+")") || row["verified"] != c.outcome || row["verified_doubt"] != c.doubt {
					t.Errorf("%s, %s run, %s since: %s %v", c.what, impl, reader, headline, row)
				}
			}
			rp, rg := runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
			same(t, c.what+": status", rp, rg, nil)
			for what, text := range map[string]string{"status": rg.stdout, "results": runCLI(t, "go", base, "results", trial).stdout,
				"compare": runCLI(t, "go", base, "compare", run, filepath.Join(root, "docs", "example-report", "runs", "baseline-codex-r1")).stdout} {
				if !strings.Contains(text, c.doubt) && !(what == "results" && strings.Contains(text, "credential errors in checks")) {
					t.Errorf("%s, %s run: %s leaves the doubt out\n%s", c.what, impl, what, text)
				}
				if strings.Contains(text, "; 1 verified") || strings.Contains(text, "verified        1 of 1    1 of 1") {
					t.Errorf("%s, %s run: %s counts it as verified\n%s", c.what, impl, what, text)
				}
			}
			html, _ := os.ReadFile(filepath.Join(run, "report.html"))
			index, _ := os.ReadFile(filepath.Join(run, "..", "..", "index.html"))
			asks, _ := os.ReadFile(filepath.Join(run, "asks.md"))
			if n := strings.Count(string(html), c.badge); n != 2 || !strings.Contains(string(html), c.doubt) || strings.Contains(string(html)+string(index), "Verified success") ||
				!strings.Contains(string(index), c.badge) || !strings.Contains(string(asks), c.doubt) {
				t.Errorf("%s, %s run: a page shows a plain verdict (%d badges)", c.what, impl, n)
			}
		}
	}
}

// TestParityChecksRunAgainAlone: the first check hit a credential error, so it
// may be asked again. After `--stages verify` no saved file or page
// of the run keeps the old verdict, and a page that kept it is repaired by
// `ajx report`.
func TestParityChecksRunAgainAlone(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, run := verdictFolder(t, "true", "test ! -e BASE/flag || { echo 'Unable to locate credentials' >&2; exit 0; }; false", "good", 60)
		if data, err := os.ReadFile(trial); err != nil {
			t.Fatal(err)
		} else if err := os.WriteFile(trial, bytes.Replace(data, []byte("[[teardown]]\nrun = \"true\"\n"), nil, 1), 0o644); err != nil {
			t.Fatal(err)
		}
		flag, out := filepath.Join(base, "flag"), filepath.Join(run, "..", "..")
		if err := os.WriteFile(flag, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "a")
		old := map[string][]byte{}
		for _, name := range []string{"run.json", "report.html", "asks.md", "digest.md"} {
			old[name], _ = os.ReadFile(filepath.Join(run, name))
		}
		if !strings.Contains(string(old["report.html"]), "Not verified: credential errors") || !strings.Contains(string(old["digest.md"]), "1/1 checks passed -> succeeded") {
			t.Fatalf("%s: the first run did not pass", impl)
		}
		if err := os.Remove(flag); err != nil {
			t.Fatal(err)
		}
		agree := func(what string) {
			t.Helper()
			html, _ := os.ReadFile(filepath.Join(run, "report.html"))
			digest, _ := os.ReadFile(filepath.Join(run, "digest.md"))
			index, _ := os.ReadFile(filepath.Join(out, "index.html"))
			rows := util.Maps(util.ReadMap(filepath.Join(out, "matrix.json"))["runs"])
			for name, text := range map[string]string{"report.html": string(html), "digest.md": string(digest), "index.html": string(index)} {
				if strings.Contains(text, "Verified success") || strings.Contains(text, "credential errors") || strings.Contains(text, "succeeded") || strings.Contains(text, "1/1") {
					t.Errorf("%s: %s: %s still says that it passed", impl, what, name)
				}
			}
			if got := util.ReadMap(filepath.Join(run, "run.json"))["task_outcome_verified"]; got != "failed" || len(rows) != 1 || rows[0]["verified"] != "failed" ||
				!strings.Contains(string(html), "0/1 ajx checks passed") || !strings.Contains(string(digest), "0/1 checks passed -&gt; failed") && !strings.Contains(string(digest), "0/1 checks passed -> failed") {
				t.Errorf("%s: %s: run.json %v, matrix.json %v", impl, what, got, rows)
			}
		}
		if first := runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "a", "--stages", "verify"); !putBack(t, first.stderr) {
			t.Fatalf("%s: %+v", impl, first)
		}
		runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "a", "--stages", "verify")
		agree("--stages verify")
		for _, reader := range []string{"py", "go"} {
			for _, command := range []string{"report", "export"} {
				for name, data := range old { // as an older ajx left them
					if err := os.WriteFile(filepath.Join(run, name), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if command == "export" {
					dest := filepath.Join(base, "shared-"+reader)
					runCLI(t, reader, base, "export", trial, "--run", "a-r1", "--dest", dest)
					if html, _ := os.ReadFile(filepath.Join(dest, "report.html")); !strings.Contains(string(html), "Verification failed") || strings.Contains(string(html), "credential errors") {
						t.Errorf("%s run: export of %s shares the old verdict", impl, reader)
					}
					continue
				}
				runCLI(t, reader, base, "report", trial, "--no-synthesis")
				agree("ajx report of " + reader)
			}
		}
	}
}

// TestParityADeadAttemptIsNotRunning: ajx was killed. What any later command
// does to its lock changes nothing: the attempt is named with its live
// worker, its missing cleanup and the command that repairs it.
func TestParityADeadAttemptIsNotRunning(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base, trial, run := verdictFolder(t, "true", "test -d .", "slow", 60)
		argv := []string{goBin}
		if impl == "py" {
			argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
		}
		first := exec.Command(argv[0], append(argv[1:], "run", trial, "--no-synthesis", "--cells", "a")...)
		first.Dir, first.Env = base, env()
		if err := first.Start(); err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(base, "worker.pid")
		for i := 0; i < 600; i++ {
			if data, _ := os.ReadFile(pidFile); strings.HasSuffix(string(data), "\n") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if live := runCLI(t, "go", base, "status", trial); live.code != 0 || !strings.Contains(live.stdout, "run") || strings.Contains(live.stdout, "abandoned") {
			t.Errorf("%s: a live attempt: %d\n%s", impl, live.code, live.stdout)
		}
		first.Process.Kill()
		first.Wait()
		dead := func(what string) {
			t.Helper()
			rp, rg := runCLI(t, "py", base, "status", trial), runCLI(t, "go", base, "status", trial)
			for _, r := range []*result{&rp, &rg} {
				r.stdout = regexp.MustCompile(`Repair it with: .* run '`).ReplaceAllString(r.stdout, "Repair it with: ajx run '")
			}
			same(t, what+": status", rp, rg, nil)
			worker, _ := os.ReadFile(pidFile) // the worker itself is named, not ajx's own process beside it
			want := "a-r1 was abandoned during execute, the ajx that ran it is gone: its worker STILL RUNS, with no time limit: " + strings.TrimSpace(string(worker)) + " (sleep); " +
				"its cleanup did not run. Repair it with: ajx run '" + trial + "' --runs a-r1\n"
			if rg.code != 1 || !strings.Contains(rg.stdout, want) || strings.Contains(rg.stdout, "elapsed") {
				t.Errorf("%s run, %s: exit %d\n%s", impl, what, rg.code, rg.stdout)
			}
			if r := runCLI(t, "go", base, "results", trial); r.code != 1 || !strings.Contains(r.stdout, "interrupted") || strings.Contains(r.stdout, "still running") {
				t.Errorf("%s run, %s: results exit %d\n%s", impl, what, r.code, r.stdout)
			}
		}
		dead("after the kill")
		runCLI(t, impl, base, "run", trial, "--no-synthesis", "--runs", "nobody-r1") // refused, and takes the dead lock away
		dead("after a refused command")
		if r := runCLI(t, impl, base, "run", trial, "--no-synthesis", "--cells", "b"); r.code != 1 {
			t.Errorf("%s: a run of the other cell: exit %d, want 1", impl, r.code)
		}
		dead("after a run of the other cell")
		runCLI(t, impl, base, "run", trial, "--no-synthesis", "--runs", "a-r1")
		rg := runCLI(t, "go", base, "status", trial)
		if strings.Contains(rg.stdout, "abandoned") {
			t.Errorf("%s: the named command did not repair it\n%s", impl, rg.stdout)
		}
		data, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err != nil || syscall.Kill(pid, 0) == nil {
			t.Errorf("%s: its worker still runs", impl)
		}
		if state := util.ReadMap(filepath.Join(run, "state.json")); util.S(util.Get(state, "teardown", "status")) != "ok" {
			t.Errorf("%s: its cleanup did not run", impl)
		}
	}
}

// TestParityADeadCiRunNamesItsOwnFolder: without --output `ajx run` would start
// a new attempt in the trial's own folder.
func TestParityADeadCiRunNamesItsOwnFolder(t *testing.T) {
	base, trial, _ := verdictFolder(t, "true", "test -d .", "slow", 60)
	out := filepath.Join(base, "ci out")
	worker := killedCommand(t, base, goBin, "ci", trial, "--output", out, "--cells", "a")
	defer syscall.Kill(worker, syscall.SIGKILL)
	rp, rg := runCLI(t, "py", base, "status", out), runCLI(t, "go", base, "status", out)
	same(t, "status of a ci folder", rp, rg, nil)
	want := "ajx run '" + trial + "' --output '" + out + "' --runs a-r1\n"
	if rg.code != 1 || !strings.Contains(rg.stdout, want) {
		t.Fatalf("exit %d\n%s", rg.code, rg.stdout)
	}
	runCLI(t, "go", base, "run", trial, "--output", out, "--runs", "a-r1")
	if after := runCLI(t, "go", base, "status", out); strings.Contains(after.stdout, "abandoned") || syscall.Kill(worker, 0) == nil {
		t.Errorf("the named command did not repair it\n%s", after.stdout)
	}
}
