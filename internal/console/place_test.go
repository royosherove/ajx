package console

import (
	"os"
	"path/filepath"
	"testing"
)

// A copy of a trial folder brings the journal, the lock and the launch records of
// the first folder's run along. Nothing the copy's page does may reach that run.
func TestTheConsoleOfACopyLeavesTheFirstFoldersRunAlone(t *testing.T) {
	d := newDemo(t, "0")
	out, sleeper := d.terminalRun(d.trial)
	entry := M{"job": "run", "pid": sleeper.Process.Pid, "host": hostname(), "trial_file": d.trial}
	other := filepath.Join(t.TempDir(), "trial.toml")
	if !jobAlive(d.trial, entry) || jobAlive(other, entry) {
		t.Fatal("the journal's run counts for its own trial only")
	}
	if lockInfo(out)["alive"] != true {
		t.Fatal("the run of this folder is not seen")
	}
	lock := readMap(filepath.Join(out, ".lock"))
	lock["ino"] = "1" // what the first folder's file had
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
