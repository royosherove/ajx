package console

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Files of the person's own that an attempt took: its card, the Plan tab, `since`, and all of them once more from a fresh output
// folder, in the same words as the Python console. Healthy attempts and files that are back: no word.
func TestThePageAndSinceSayHowTheOwnFilesComeBack(t *testing.T) {
	d := newDemo(t, "0")
	t.Setenv("XDG_STATE_HOME", filepath.Join(d.tmp, "state"))
	done := map[string]string{"prepare": "done", "execute": "done", "verify": "done", "teardown": "done", "render": "done"}
	sp, _ := load(d.trial)
	store := spec.KeptFor(d.out())
	before, err := spec.LookAtProject(sp, true)
	if err != nil || store.Keep(before, "demo-r1", func(string) {}, func() bool { return false }) != nil {
		t.Fatal(err)
	}
	own := filepath.Join(filepath.Dir(d.trial), "fixture", "orders.json")
	bytes, _ := os.ReadFile(own)
	_ = os.Remove(own)
	now, err := spec.LookAtProject(sp, false)
	if err != nil {
		t.Fatal(err)
	}
	files, _, _ := now.Since(before)
	kept, _, err := store.Lost(before, now, "demo-r1")
	if err != nil {
		t.Fatal(err)
	}
	store.Closes("demo-r1")
	store.Finish()
	held := M{"why": "x leads to your own database", "step": "Take it out", "or": "If it may stay, type `touch a`"}
	d.state(done, M{"teardown": M{"status": "failed", "held_back": held},
		"project_folder": M{"since": util.Now(), "count": len(files), "files": files, "kept": []string{kept}}})
	look := func() (M, M) {
		t.Helper()
		ownFilesSeen.key = ""
		snap, err := Snapshot(d.trial, SnapshotOpts{})
		if err != nil {
			t.Fatal(err)
		}
		since, _ := Since(d.trial, 0, false)
		got := python(t, `
snap, since = console.snapshot(data["trial"]), console.since(data["trial"], touch=False)
print(json.dumps([snap["own_files"], [[r["own_files"], r["held_steps"], r["cleanup_way"]] for r in snap["runs"]], since["own_files"], since["headline"], since["do_not"], snap["output"]["blocker"]]))`, M{"trial": d.trial})
		runs := []any{}
		for _, r := range util.Maps(snap["runs"]) {
			runs = append(runs, []any{r["own_files"], r["held_steps"], r["cleanup_way"]})
		}
		var mine any
		data, _ := json.Marshal([]any{snap["own_files"], runs, since["own_files"], since["headline"], since["do_not"], util.Get(snap, "output", "blocker")})
		_ = json.Unmarshal(data, &mine)
		var theirs any
		data, _ = json.Marshal(got)
		_ = json.Unmarshal(data, &theirs)
		if util.PyJSON(mine) != util.PyJSON(theirs) {
			t.Fatalf("Go     %s\nPython %s", util.PyJSON(mine), util.PyJSON(theirs))
		}
		return snap, since
	}
	snap, since := look()
	run := util.Maps(snap["runs"])[0]
	says := "is gone now: orders.json. This brings it back and writes over nothing: `ajx put-back "
	if !strings.Contains(util.S(util.Get(run, "own_files", "kept")), says) || len(util.List(snap["own_files"])) != 1 {
		t.Error(run["own_files"], snap["own_files"])
	}
	if head := util.S(since["headline"]); !strings.HasPrefix(head, "1 of 1 attempts finished") && !strings.HasPrefix(head, "0 of 1 attempts finished") || !strings.Contains(head, says) {
		t.Error(head)
	}
	if !strings.Contains(util.PyJSON(since["do_not"]), "decided about their own files") {
		t.Error(since["do_not"])
	}
	if steps := util.PyJSON(run["held_steps"]); !strings.Contains(steps, `"first": ["Take it out"]`) || strings.Contains(steps, "<trial>") {
		t.Error(steps)
	}
	if err := os.WriteFile(own, bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if snap, since = look(); len(util.List(snap["own_files"])) != 0 || len(util.List(since["own_files"])) != 0 {
		t.Error("all is back", snap["own_files"])
	}
	_ = os.Remove(kept + "/back")
	_ = os.Remove(own)
	if _, err := freshOutput(d.trial, util.S(util.Get(snap, "trial", "sha256")), "user"); err != nil {
		t.Fatal(err)
	}
	snap, _ = look()
	if parts := util.Maps(snap["own_files"]); len(parts) != 1 || parts[0]["earlier"] != true || !strings.Contains(util.S(parts[0]["kept"]), says) {
		t.Error("a fresh folder", snap["own_files"])
	}
}
