package console

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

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
		if releaseAbandoned(out); len(asked) != want {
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
	// Another process holds the second lock: what runner.AcquireMatrixLock leaves in /tmp.
	path := fmt.Sprintf("/tmp/.ajx-lock-%d-%s", os.Geteuid(), util.Sha256Bytes([]byte(lockName(d.trial)))[:16])
	writeJSONFile(t, path, M{"pid": sleeper.Process.Pid, "host": hostname(), "at": util.Now(), "output": real})
	t.Cleanup(func() { _ = os.Remove(path) })
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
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
	_, err := stopRun(d.trial, "user", func(*exec.Cmd, M) { started = true })
	if err == nil || !strings.Contains(err.Error(), "demo-r1: an older ajx started this worker") || started {
		t.Fatalf("started a command: %v; %v", started, err)
	}
	if view := runView(sp, filepath.Dir(filepath.Dir(run)), "demo-r1", true, 0); util.Get(view, "abandoned", "may_run") != true ||
		view["worker_may_run"] == nil || len(util.List(view["recovery"])) != 0 {
		t.Fatalf("the page offers what a run would refuse: %v", view["recovery"])
	}
}
