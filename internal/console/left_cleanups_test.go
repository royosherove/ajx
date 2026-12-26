package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// failedCleanup is an attempt in this folder whose teardown failed, and its run is over.
func (d *demo) failedCleanup() (out string, run M) {
	d.t.Helper()
	d.start(d.t)
	out = d.out()
	path := filepath.Join(out, "runs", "demo-r1", "state.json")
	state := readMap(path)
	state["teardown"] = M{"status": "failed", "failed": []any{int64(0)}}
	writeJSONFile(d.t, path, state)
	entries, _ := readEntries(d.trial, 0)
	run = last(entries, "job_started")
	finishJob(d.trial, entryN(run), util.Int(run["pid"], 0), 1, "run", run["log"])
	return out, run
}

// A fresh folder never hides a cleanup that failed in the old one: the command, the page, `since` and
// the old log name it, in the same words as the Python console. internal/parity types what is printed.
func TestAFreshFolderKeepsNamingTheCleanupItLeaves(t *testing.T) {
	d := newDemo(t, "0")
	old, run := d.failedCleanup()
	if said := LeftSays(d.trial); !strings.Contains(said, "the cleanup of demo-r1 in "+old) || !strings.Contains(said, "ajx status "+old) {
		t.Fatalf("before the start: %q", said)
	}
	ran, err := d.again(t, "fresh-folder")
	wantRan(t, "a fresh folder", ran, err, "demo-r1")
	snap, err := Snapshot(d.trial, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	left := util.Maps(snap["left_cleanups"])
	if d.out() == old || len(left) != 1 || left[0]["dir"] != old {
		t.Fatalf("left %v, now in %s", left, d.out())
	}
	log, _ := os.ReadFile(filepath.Join(StateDir(d.trial), "logs", util.S(run["log"])))
	if command := util.S(util.Maps(left[0]["attempts"])[0]["command"]); !strings.Contains(command, " --output "+old+" --runs demo-r1 ") {
		t.Fatal(command)
	}
	if !strings.HasSuffix(string(log), "ajx status "+old+"\n") {
		t.Fatalf("the old log ends with\n%s", log)
	}
	since, _ := Since(d.trial, 0, false)
	if !strings.Contains(util.S(since["headline"]), "Cleanup not confirmed in the earlier output folder "+old+": demo-r1.") {
		t.Fatal(since["headline"])
	}
	got := python(t, `
snap = console.snapshot(data["trial"])
print(json.dumps({"says": console.left_cleanups.says(data["trial"], data["old"], console._run_state), "left": snap["left_cleanups"], "headline": console.since(data["trial"], touch=False)["headline"]}))`, M{"trial": d.trial, "old": old})
	if util.Get(got, "says") != leftIn(d.trial, old) || util.PyJSON(util.Get(got, "left")) != util.PyJSON(snapshotJSON(t, left)) || util.Get(got, "headline") != since["headline"] {
		t.Fatalf("Python says\n%v\nGo\n%v\n%v", got, left, since["headline"])
	}
}

func snapshotJSON(t *testing.T, v any) any {
	t.Helper()
	back, err := util.DecodeJSON([]byte(util.PyJSON(v)))
	if err != nil {
		t.Fatal(err)
	}
	return back
}

func TestAGoodCleanupLeavesNothingToSay(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	if said := LeftSays(d.trial); said != "" {
		t.Fatal(said)
	}
	ran, err := d.again(t, "fresh-folder")
	wantRan(t, "a fresh folder", ran, err, "demo-r1")
	snap, _ := Snapshot(d.trial, SnapshotOpts{})
	if len(util.List(snap["left_cleanups"])) != 0 {
		t.Fatal(snap["left_cleanups"])
	}
}

// What the page says of the old folder follows its state, in both consoles.
func TestTheWordsForALeftCleanupFollowItsState(t *testing.T) {
	d := newDemo(t, "0")
	old, _ := d.failedCleanup()
	path := filepath.Join(old, "runs", "demo-r1", "state.json")
	state := readMap(path)
	stray := []any{M{"name": "a container (ajx cannot tell whether it still runs: repeat the cleanup with --cleaned-by-hand)", "pid": int64(0)}}
	for name, c := range map[string]struct {
		teardown M
		stage    string
		why, end string
	}{
		"only a cut client":                        {M{"status": "failed", "still_running": []any{"a container (ajx cannot tell whether it still runs: repeat the cleanup with --cleaned-by-hand)"}}, "done", "a command that ajx stopped may still run", "render --cleaned-by-hand"},
		"and a failed teardown":                    {M{"status": "failed", "failed": []any{int64(0)}}, "done", "repeat them first", "teardown,render"},
		"and a cut teardown":                       {M{"status": "unfinished"}, "interrupted", "repeat them first", "teardown,render"},
		"a cut client, and no end of the teardown": {M{}, "error", "repeat them first", "teardown,release,archive"},
	} {
		state["teardown"], state["still_running"] = c.teardown, stray
		util.MapOr(util.MapOr(state["stages"])["teardown"])["status"] = c.stage
		writeJSONFile(t, path, state)
		left := cleanupsLeft(d.trial, old)
		if len(left) != 1 || !strings.Contains(util.S(util.Get(left[0], "why")), c.why) || !strings.HasSuffix(util.S(util.Get(left[0], "command")), c.end) {
			t.Errorf("%s: %v", name, left)
		}
		got := python(t, `print(json.dumps(console.left_cleanups.in_folder(data["trial"], data["old"], console._run_state)))`, M{"trial": d.trial, "old": old})
		if util.PyJSON(got) != util.PyJSON(snapshotJSON(t, left)) {
			t.Errorf("%s: Python %v\nGo %v", name, got, left)
		}
	}
}

// The folder is found after the trial's folder was moved, and another trial file beside it has no part in it.
func TestALeftFolderBelongsToItsTrial(t *testing.T) {
	d := newDemo(t, "0")
	d.failedCleanup()
	if _, err := freshOutput(d.trial, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(d.tmp, "moved")
	if err := os.Rename(filepath.Dir(d.trial), moved); err != nil {
		t.Fatal(err)
	}
	trial, other := filepath.Join(moved, "trial.toml"), filepath.Join(moved, "other.toml")
	text, _ := os.ReadFile(trial)
	if err := os.WriteFile(other, text, 0o644); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{trial: 1, other: 0} {
		snap, err := Snapshot(path, SnapshotOpts{})
		if err != nil || len(util.List(snap["left_cleanups"])) != want {
			t.Errorf("%s: %v %v", path, snap["left_cleanups"], err)
		}
		got := python(t, `print(json.dumps(console.snapshot(data)["left_cleanups"]))`, path)
		if util.PyJSON(got) != util.PyJSON(snapshotJSON(t, snap["left_cleanups"])) {
			t.Errorf("Python %v\nGo %v", got, snap["left_cleanups"])
		}
	}
}

// The folder that the trial names now has its own cards, and a folder that nobody left by a restart is not looked at.
func TestOnlyFoldersThatWereLeftAreNamed(t *testing.T) {
	d := newDemo(t, "0")
	old, _ := d.failedCleanup()
	for _, kind := range []string{"restart_requested", "fresh_output"} {
		if left := foldersLeft(d.trial, "/now", []M{{"kind": kind, "from": old}, {"kind": kind, "from": old}}); len(left) != 1 {
			t.Fatalf("%s left %v", kind, left)
		}
	}
	if left := foldersLeft(d.trial, old, []M{{"kind": "fresh_output", "from": old}}); len(left) != 0 {
		t.Fatalf("its own folder: %v", left)
	}
	if left := foldersLeft(d.trial, "/now", []M{{"kind": "note", "from": old}, {"kind": "fresh_output"}}); len(left) != 0 {
		t.Fatalf("no restart: %v", left)
	}
}
