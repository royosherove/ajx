package console

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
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

// The page still names the run, and can stop it, after the link to the reports
// was removed under it; it shows the folder that run works in.
func TestThePageNamesTheRunWhoseReportsLinkWasRemoved(t *testing.T) {
	d := newDemo(t, "0")
	sp, _ := load(d.trial)
	named, real := outputName(d.trial), resolvePath(t.TempDir())
	if named != configuredOutput(d.trial, sp) {
		t.Fatal(named)
	}
	if err := os.MkdirAll(filepath.Dir(named), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(named)
	if err := os.Symlink(real, named); err != nil {
		t.Fatal(err)
	}
	l, err := runner.AcquireMatrixLock(real, named)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Remove(named); err != nil {
		t.Fatal(err)
	}
	sp, _ = load(d.trial)
	if lock := lockInfo(configuredOutput(d.trial, sp), named); util.Int(lock["pid"], 0) != os.Getpid() || lock["output"] != real {
		t.Fatalf("the live run is not named: %v", lock)
	}
}
