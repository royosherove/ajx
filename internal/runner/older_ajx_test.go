package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// A folder that the Python CLI of v1.2.3 left when it was killed: refused
// before anything is written, and it goes on once a person said what they saw.
func TestAWorkerOfAnOlderAjxIsAskedAbout(t *testing.T) {
	root := resolvePath(t.TempDir())
	sp := loadSpec(t, writeTrial(t, root, "", ""))
	opts := MatrixOpts{Stages: []string{"prepare"}, Log: func(string) {}}
	if _, err := RunMatrix(context.Background(), sp, opts); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "f-r1")
	state := util.ReadMap(filepath.Join(dir, "state.json"))
	state["execute"] = M{"requested": M{"harness": "f"}, "started_at": util.Now(), "stop_reason": "running"}
	util.Map(state["stages"])["execute"] = M{"status": "running", "at": util.Now()}
	if err := util.WriteJSON(filepath.Join(dir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, filepath.Join(dir, "state.json"))
	for _, stages := range [][]string{nil, {"teardown", "render"}, {"verify"}} {
		_, err := RunMatrix(context.Background(), sp, MatrixOpts{Stages: stages, Log: func(string) {}})
		var recovery *ProcessRecoveryError
		if !errors.As(err, &recovery) || !strings.Contains(err.Error(), "may still run") {
			t.Fatalf("stages %v: %v", stages, err)
		}
	}
	if readFile(t, filepath.Join(dir, "state.json")) != before {
		t.Fatal("a refusal wrote the state")
	}
	// In a copy of a closed attempt it is the other folder's worker.
	util.Map(state["stages"])["teardown"], util.Map(state["stages"])["archive"] = M{"status": "done"}, M{"status": "done"}
	state["place"] = M{"run_dir": filepath.Join(filepath.Dir(dir), "elsewhere")}
	if err := util.WriteJSON(filepath.Join(dir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	if err := OutputError(sp); err != nil {
		t.Fatalf("a copy is refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "older-worker.json"), []byte(`{"stopped": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunMatrix(context.Background(), sp, MatrixOpts{Stages: []string{"verify", "teardown", "archive"}, Log: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	state = util.ReadMap(filepath.Join(dir, "state.json"))
	if util.Get(state, "stages", "archive", "status") != "done" || util.Get(state, "worker_cleanup", "status") != util.WorkerUnproven {
		t.Fatalf("the way out did not work: %v", state)
	}
}

// matrix-plan.json was written anew after a changed check (v1.2.3, Python):
// each attempt's own verify.json still says what it was checked with.
func TestARewrittenRecordDoesNotHideAChangedCheck(t *testing.T) {
	root := resolvePath(t.TempDir())
	path := writeTrial(t, root, "", "")
	sp := loadSpec(t, path)
	opts := MatrixOpts{Stages: []string{"prepare", "execute", "verify", "teardown"}, Log: func(string) {}}
	if _, err := RunMatrix(context.Background(), sp, opts); err != nil {
		t.Fatal(err)
	}
	if err := OutputError(sp); err != nil {
		t.Fatalf("an unchanged folder is refused: %v", err)
	}
	if err := os.WriteFile(path, []byte(readFile(t, path)+"\n[[verify]]\nname = \"one more\"\nrun = \"false\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp = loadSpec(t, path)
	out := util.S(util.Get(sp, "trial", "output_dir"))
	plan := util.ReadMap(filepath.Join(out, "matrix-plan.json"))
	plan["task_inputs"] = TaskInputs(sp)
	if err := util.WriteJSON(filepath.Join(out, "matrix-plan.json"), plan); err != nil {
		t.Fatal(err)
	}
	if err := OutputError(sp); err == nil || !strings.Contains(err.Error(), "verification changed: f-r1 had other checks") {
		t.Fatalf("a changed check is not seen: %v", err)
	}
	odd := filepath.Join(root, "out[1]")
	if err := os.Rename(out, odd); err != nil {
		t.Fatal(err)
	}
	util.Map(sp["trial"])["output_dir"] = odd
	if since := InputsSince(sp); len(since.Changed) == 0 {
		t.Fatal("status and results would not say that a check changed")
	}
}

// v1.2.3, Python: a failed [[setup]] left no mark in the state. What it made
// is torn down, and setup does not run a second time in the attempt.
func TestAnOlderSetupIsTornDownAndNotRepeated(t *testing.T) {
	root := resolvePath(t.TempDir())
	made, torn := filepath.Join(root, "made.log"), filepath.Join(root, "torn.log")
	sp := loadSpec(t, writeTrial(t, root, "[[setup]]\nrun = \"echo made >> "+made+"\"\n[[teardown]]\nrun = \"echo torn >> "+torn+"\"\n", ""))
	run := func(stages ...string) {
		if _, err := RunMatrix(context.Background(), sp, MatrixOpts{Stages: stages, Log: func(string) {}}); err != nil {
			t.Fatal(err)
		}
	}
	run("prepare")
	path := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "f-r1", "state.json")
	state := util.ReadMap(path)
	delete(state, "setup_started")
	util.Map(util.Get(state, "stages", "prepare"))["status"] = "error"
	if err := util.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	run("prepare", "execute", "teardown")
	if readFile(t, made) != "made\n" || readFile(t, torn) != "torn\n" || util.Get(util.ReadMap(path), "stages", "execute") != nil {
		t.Fatalf("made %q, torn %q: %v", readFile(t, made), readFile(t, torn), statuses(util.ReadMap(path)))
	}
}

// v1.2.3 copied to another disk, removed the original piece by piece and
// stopped at a folder it may not change: the copy holds more than what is left.
func TestAnOlderHalfDoneArchiveKeepsTheFullCopy(t *testing.T) {
	root := resolvePath(t.TempDir())
	fixture := filepath.Join(root, "fixture")
	if err := os.Mkdir(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, ".gitignore"), []byte("left\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", fixture, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"fixture\"\n", ""))
	if _, err := RunMatrix(context.Background(), sp, MatrixOpts{Stages: []string{"prepare", "execute", "teardown"}, Log: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, sp, nil)
	source, target := util.S(r.paths()["workspace"]), filepath.Join(r.RunDir, "workspace")
	for _, name := range []string{"left", "gone"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyTreeLinks(source, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(source, "gone")); err != nil {
		t.Fatal(err)
	}
	delete(r.State, "archive_tried")
	if err := r.mark("archive", "error", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Go(context.Background(), []string{"archive"}, false); err != nil {
		t.Fatal(err)
	}
	if aside, _ := filepath.Glob(target + ".*"); readFile(t, filepath.Join(target, "gone")) != "gone" || exists(source) || len(aside) > 0 {
		t.Fatalf("the full copy did not stay in place: source there %v, aside %v", exists(source), aside)
	}
	if r.State["left_out"] != nil || !exists(filepath.Join(target, "left")) {
		t.Fatalf("said to be left out: %v, but the older ajx had copied it", r.State["left_out"])
	}
	changed := filepath.Join(source, "left") // the original could not be removed, and something wrote to it since
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(changed, []byte("changed since"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.stageArchive(); err != nil || readFile(t, changed) != "changed since" { // a folder that ajx does not know
		t.Fatalf("a folder of the person: %v", err)
	}
	dev, ino := util.FileID(source)
	r.State["workspace_left"] = M{"dev": dev, "ino": ino}
	if err := r.stageArchive(); err == nil || !strings.Contains(err.Error(), "the original differs from its copy") || readFile(t, changed) != "changed since" {
		t.Fatalf("the changed original: %v", err)
	}
	if text := archiveLeftMessage("a-r1", []string{"x"}, nil, nil, true); strings.Contains(text, "complete") {
		t.Fatal(text)
	}
}

// v1.2.3 marked a [[teardown]] that a signal cut, and recorded no result of it. What the attempt made can still be
// there: it is named, with the command, as a cut of this ajx is. What ended well stays silent.
func TestAnOlderCutTeardownIsNamed(t *testing.T) {
	const cut, command = "teardown was interrupted before it finished", "ajx run <trial> --runs a-r1 --stages teardown,render"
	for _, c := range []struct {
		name, mark  string
		result      any
		commands    []any
		execute     M
		why, repeat string
	}{
		{"cut", "interrupted", nil, []any{M{"run": "true"}}, nil, cut, command},
		{"no [[teardown]]", "interrupted", nil, nil, nil, "", ""},
		{"ended well", "done", M{"status": "ok"}, []any{M{"run": "true"}}, nil, "", ""},
		{"ended well, its repeat was cut", "interrupted", M{"status": "ok"}, []any{M{"run": "true"}}, nil, "", ""},
		{"beside a worker that may still run", "interrupted", nil, []any{M{"run": "true"}}, M{"started_at": "2026-01-01T00:00:00.000Z", "stopped_at": "2026-01-01T00:00:00.100Z"},
			"an older ajx started this worker and kept no record of its process", ""},
	} {
		out := t.TempDir()
		dir := filepath.Join(out, "runs", "a-r1")
		execute := M{"status": "done"}
		if c.execute != nil {
			execute["status"] = "interrupted"
		}
		state := M{"stages": M{"prepare": M{"status": "done"}, "execute": execute, "teardown": M{"status": c.mark}}, "execute": c.execute, "teardown": c.result}
		for path, value := range map[string]M{filepath.Join(out, "matrix-plan.json"): {"task_inputs": M{"teardown": c.commands}}, filepath.Join(dir, "state.json"): state} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := util.WriteJSON(path, value); err != nil {
				t.Fatal(err)
			}
		}
		if why, repeat := LeftCleanup(util.ReadMap(filepath.Join(dir, "state.json")), dir); !strings.HasPrefix(why, c.why) || (why == "") != (c.why == "") || repeat != c.repeat {
			t.Errorf("%s: %q, %q", c.name, why, repeat)
		}
	}
}
