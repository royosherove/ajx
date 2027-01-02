package console

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A copy of a trial folder brings the journal, the lock and the launch records of
// the first folder's run along. Nothing the copy's page does may reach that run.
func TestTheConsoleOfACopyLeavesTheFirstFoldersRunAlone(t *testing.T) {
	d := newDemo(t, "0")
	out, sleeper := d.terminalRun(d.trial)
	_, ino := util.FileID(StateDir(d.trial))
	entry := M{"job": "run", "pid": sleeper.Process.Pid, "host": hostname(), "journal_ino": ino}
	other := filepath.Join(t.TempDir(), "trial.toml")
	if !jobAlive(entry) || !ownJob(d.trial, entry) || ownJob(other, entry) {
		t.Fatal("the journal's run counts for its own folder only")
	}
	if lockInfo(out)["alive"] != true {
		t.Fatal("the run of this folder is not seen")
	}
	lock := readMap(filepath.Join(out, ".lock"))
	lock["place"] = M{"run_dir": "/elsewhere", "dev": "1", "ino": "1"} // what the first folder's file had
	writeJSONFile(t, filepath.Join(out, ".lock"), lock)
	if lockInfo(out) != nil || foreignLock(out) != "" || activeJob(d.trial, nil, out) != nil {
		t.Fatal("a copied lock is taken for a run of this folder: Stop would end the first folder's run")
	}
	var asked []string
	was := stopRecorded
	stopRecorded = func(record string) error { asked = append(asked, record); return nil }
	t.Cleanup(func() { stopRecorded = was })
	run := filepath.Join(out, "runs", "demo-r1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, filepath.Join(run, "execute.process.json"), M{})
	for made, want := range map[string]int{filepath.Join(t.TempDir(), "demo-r1"): 0, run: 1} {
		asked = nil
		writeJSONFile(t, filepath.Join(run, "state.json"), M{"execute": M{"process_record": filepath.Join(made, "execute.process.json")}})
		if releaseAbandoned("", out); len(asked) != want {
			t.Fatalf("made in %s: asked %v", made, asked)
		}
	}
}

// The page names the run, and Stop reaches it, after the link to the reports was
// removed under it; it shows the folder that run works in.
func TestThePageNamesTheRunWhoseReportsLinkWasRemoved(t *testing.T) {
	d := newDemo(t, "0")
	named, real := outputName(d.trial), resolvePath(t.TempDir())
	_, sleeper := d.terminalRun(d.trial)
	if err := os.RemoveAll(named); err != nil { // as if a link had been there, and was removed
		t.Fatal(err)
	}
	secondLock(t, lockName(d.trial), "", real, sleeper.Process.Pid)
	if got := outputDir(d.trial, d.spec()); got != real {
		t.Fatal(got)
	}
	if process := util.Map(d.snap()["process"]); process["state"] != "running" || util.Int(process["pid"], 0) != sleeper.Process.Pid {
		t.Fatal(process)
	}
	if _, err := Stop(d.trial, "user"); err != nil {
		t.Fatal(err)
	}
}

// secondLock: another process holds the second lock, what runner.AcquireMatrixLock leaves in /tmp. The answer ends that.
func secondLock(t *testing.T, name, more, out string, pid int) (release func()) {
	t.Helper()
	path := fmt.Sprintf("/tmp/.ajx-lock-%d-%s", os.Geteuid(), util.Sha256Bytes([]byte(name))[:16]) + more
	writeJSONFile(t, path, M{"pid": pid, "host": hostname(), "at": util.Now(), "output": out})
	t.Cleanup(func() { _ = os.Remove(path) })
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { held.Close() }
}

// The trial's folder, or one above it, is renamed or deleted during a run whose page is open: the page still says that
// the run is at work, Stop reaches it, and once it ended the page says that too.
func TestThePageKnowsTheRunWhenTheTrialsFolderIsGone(t *testing.T) {
	for how, lose := range map[string]func(dir string) error{
		"deleted": os.RemoveAll,
		"renamed": func(dir string) error { return os.Rename(dir, dir+"-2") },
		"parent":  func(dir string) error { return os.Rename(filepath.Dir(dir), filepath.Dir(dir)+"-2") },
	} {
		t.Run(how, func(t *testing.T) {
			d := newTestServer(t, "0")
			d.set("trial", "id", "its-own-name", 0) // a page that forgot it looks for "trial"
			process := func() M { t.Helper(); return util.Map(d.state()["process"]) }
			if process()["state"] != "idle" {
				t.Fatal("no run began")
			}
			out, sleeper := d.terminalRun(d.trial)
			over := secondLock(t, "\x00"+d.trial, "-one", out, sleeper.Process.Pid)
			if err := lose(filepath.Dir(d.trial)); err != nil {
				t.Fatal(err)
			}
			if p := process(); p["state"] != "running" || util.Int(p["pid"], 0) != sleeper.Process.Pid {
				t.Fatal(p)
			}
			if status, _, raw := d.request("/api/stop", M{}, true, nil); status != 200 {
				t.Fatal(status, string(raw))
			}
			_ = sleeper.Wait()
			over()
			if p := process(); p["state"] != "idle" {
				t.Fatal(p)
			}
			if status, _, raw := d.request("/api/stop", M{}, true, nil); status != 400 || !strings.Contains(string(raw), "no run is in progress") {
				t.Fatal(status, string(raw))
			}
		})
	}
}

// The folder goes while a stopped run still cleans up, and the trial file named another output folder before it went: the
// page still says "stopping", and a second Stop, which would cut the cleanup short, is refused.
func TestASecondStopIsRefusedWhenTheTrialsFolderWentInTheCleanup(t *testing.T) {
	d := newTestServer(t, "0")
	state := func() any { t.Helper(); return util.Get(d.state(), "process", "state") }
	run := exec.Command("sh", "-c", "trap 'echo stopped' INT; echo ready; while :; do sleep 0.1; done")
	run.Args[0] = "ajx run x"
	said, err := run.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })
	lines := bufio.NewReader(said)
	if line, err := lines.ReadString('\n'); line != "ready\n" {
		t.Fatal(line, err)
	}
	secondLock(t, "\x00"+d.trial, "-one", d.out()+"-first", run.Process.Pid)
	if state() != "running" {
		t.Fatal(state())
	}
	if status, _, raw := d.request("/api/stop", M{}, true, nil); status != 200 {
		t.Fatal(status, string(raw))
	}
	if line, err := lines.ReadString('\n'); line != "stopped\n" {
		t.Fatal(line, err)
	}
	d.set("trial", "output_dir", "elsewhere", 0)
	if state() != "stopping" { // its reports are not there, and the file names another folder
		t.Fatal(state())
	}
	if err := os.RemoveAll(filepath.Dir(d.trial)); err != nil {
		t.Fatal(err)
	}
	if state() != "stopping" {
		t.Fatal(state())
	}
	if status, _, raw := d.request("/api/stop", M{}, true, nil); status != 409 || !strings.Contains(string(raw), "already stopping") {
		t.Fatal(status, string(raw))
	}
}

// `cp trial.toml trial-2.toml`: both files have one journal. Neither page takes the other's run for its own.
func TestTwoTrialFilesInOneFolderKeepTheirOwnRuns(t *testing.T) {
	d := newDemo(t, "0")
	second := filepath.Join(filepath.Dir(d.trial), "trial-2.toml")
	job := M{"journal_ino": nil, "trial_file": "trial-2.toml"}
	if !ownJob(d.trial, job) {
		t.Fatal("trial-2.toml is not there: it was renamed to this one")
	}
	if ownJob(d.trial, M{"trial_file": "trial-2.toml", "beside": []any{filepath.Base(d.trial)}}) {
		t.Fatal("this file was there beside it, so it is not the renamed one")
	}
	if err := os.WriteFile(second, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if ownJob(d.trial, job) || !ownJob(second, job) || !ownJob(d.trial, M{}) {
		t.Fatal("the run of the copy")
	}
}

// `ajx ci --output` works on the trial beside the page's run. A restart would stop the one and wait for the other: refused.
func TestARestartIsRefusedBesideAnotherRunOfTheTrial(t *testing.T) {
	d := newTestServer(t, "0")
	_, own := d.terminalRun(d.trial)
	other := exec.Command("sleep", "60")
	other.Args[0] = "ajx ci x"
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	until(t, 5*time.Second, func() bool { return isAjx(other.Process.Pid, "ci") == 1 })
	secondLock(t, "\x00"+d.trial, "-"+util.Sha256Bytes([]byte(resolvePath(d.out())))[:16], d.out(), own.Process.Pid)
	secondLock(t, "\x00"+d.trial, "-ci", d.out()+"-ci", other.Process.Pid)
	status, _, raw := d.request("/api/restart", M{"mode": "fresh-folder", "plan": d.plan()}, true, nil)
	if status != 409 || !strings.Contains(string(raw), "Not restarted, and the run goes on: another ajx (pid "+fmt.Sprint(other.Process.Pid)+")") {
		t.Fatal(status, string(raw))
	}
	if !alive(own.Process.Pid) || !alive(other.Process.Pid) {
		t.Fatal("a run was stopped")
	}
}

// The worker of an attempt that v1.2.3 left: no record proves which process it
// is. Stop says how to find it, signals nothing and starts no command.
func TestStopSaysWhatToDoAboutAnOlderWorker(t *testing.T) {
	d := newDemo(t, "0")
	sp, _ := load(d.trial)
	run := filepath.Join(outputDir(d.trial, sp), "runs", "demo-r1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	at := "2026-01-01T00:00:00.000Z"
	writeJSONFile(t, filepath.Join(run, "state.json"), M{"execute": M{"started_at": at},
		"stages": M{"prepare": M{"status": "done", "at": at}, "execute": M{"status": "running", "at": at}}})
	was := stopRecorded
	stopRecorded = func(record string) error { t.Errorf("asked to stop %s", record); return nil }
	t.Cleanup(func() { stopRecorded = was })
	started := false
	_, err := stopRun(d.trial, "user", func(*exec.Cmd, M) { started = true }, nil)
	if err == nil || !strings.Contains(err.Error(), "demo-r1: an older ajx started this worker") || started {
		t.Fatalf("started a command: %v; %v", started, err)
	}
	if view := runView(sp, filepath.Dir(filepath.Dir(run)), "demo-r1", true, 0); util.Get(view, "abandoned", "may_run") != true ||
		view["worker_may_run"] == nil || len(util.List(view["recovery"])) != 0 {
		t.Fatalf("the page offers what a run would refuse: %v", view["recovery"])
	}
}

// An older ajx wrote no folder into its records, so in a copy of that folder they are
// the same: nothing is stopped before the person was told, and said yes to that run.
func TestAStopAsksWhenTheRunMayBelongToAnotherFolder(t *testing.T) {
	d := newDemo(t, "0")
	out, sleeper := d.terminalRun(d.trial)
	pid := fmt.Sprint(sleeper.Process.Pid)
	asks := func(name string, want string, sure any) {
		t.Helper()
		_, err := stopRun(d.trial, "user", nil, sure)
		ce, ok := asConsoleError(err)
		if ask := util.Map(ce.Extra["unplaced"]); !ok || ce.Status != 409 || ask["run"] != want || !strings.Contains(ce.Msg, "the run belongs to that folder") {
			t.Fatalf("%s: %v", name, err)
		}
		if entries, _ := readEntries(d.trial, 0); last(entries, "stop_requested") != nil {
			t.Fatalf("%s: a stop was sent", name)
		}
	}
	if util.Map(d.snap()["process"])["unplaced"] != nil {
		t.Fatal("the page doubts a run whose folder is known")
	}
	job := M{"job": "run", "pid": sleeper.Process.Pid, "host": hostname(), "at": util.Now()}
	record(d.trial, "user", "job_started", job) // by the console of an older ajx, of a run that names its folder
	entries, _ := readEntries(d.trial, 0)
	if job := activeJob(d.trial, entries, out); job["outside"] != nil || unplacedJob(d.trial, out, job) != nil {
		t.Fatal(job)
	}
	lock := readMap(filepath.Join(out, ".lock"))
	delete(lock, "place")
	writeJSONFile(t, filepath.Join(out, ".lock"), lock)
	asks("the journal of an older ajx", pid, nil)
	record(d.trial, "console", "job_finished", M{"job_n": last(entries, "job_started")["n"]})
	asks("the lock of an older ajx", pid, nil)
	asks("a yes to another run", pid, "1")
	if said := util.S(util.Map(d.snap()["process"])["unplaced"]); !strings.Contains(said, "process "+pid) || !strings.Contains(said, "They name the trial file "+d.trial+".") {
		t.Fatalf("the page does not say it: %q", said)
	}
	if _, err := stopRun(d.trial, "user", nil, pid); err != nil {
		t.Fatal(err)
	}
	_ = sleeper.Wait()

	// Its ajx was killed, and the worker went on.
	os.Remove(filepath.Join(out, ".lock"))
	d = newDemo(t, "0")
	run := filepath.Join(d.out(), "runs", "gone-r1") // not in the plan: the console ends the worker itself
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	at := "2026-01-01T00:00:00.000Z"
	state := M{"execute": M{"started_at": at, "process_record": filepath.Join(run, "execute.process.json")},
		"stages": M{"execute": M{"status": "running", "at": at}}}
	writeJSONFile(t, filepath.Join(run, "execute.process.json"), M{})
	var stopped []string
	was := stopRecorded
	stopRecorded = func(record string) error { stopped = append(stopped, record); return nil }
	t.Cleanup(func() { stopRecorded = was })
	for _, place := range []any{nil, M{"run_dir": "/elsewhere"}} { // the second: a later ajx looked at the copy
		state["place"] = place
		writeJSONFile(t, filepath.Join(run, "state.json"), state)
		asks("a left worker", "gone-r1 "+at, nil)
		if asks("a yes to an earlier worker", "gone-r1 "+at, "gone-r1 2025-01-01T00:00:00.000Z"); len(stopped) > 0 {
			t.Fatal(stopped)
		}
	}
	if _, err := runStages(d.trial, "user", "gone-r1", stopStages, nil, nil); !isConflict(err) || !strings.Contains(err.Error(), "the worker of gone-r1") {
		t.Fatal("the cleanup button does not ask:", err)
	}
	if _, err := stopRun(d.trial, "user", nil, "gone-r1 "+at); err != nil || len(stopped) != 1 {
		t.Fatal(err, stopped)
	}
}
