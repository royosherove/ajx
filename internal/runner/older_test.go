package runner

import (
	"context"
	"errors"
	"os"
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
