package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// projectAttempt runs stages of one attempt whose worker and teardown run these commands, and returns what is on record.
func projectAttempt(t *testing.T, worker, teardown string) (root string, run func(stages ...string) (M, *Run)) {
	root = spec.Resolve(t.TempDir())
	if err := os.MkdirAll(root+"/p", 0o755); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer("@", root).Replace
	sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"p\"\n[[teardown]]\nrun = \""+fill(teardown)+"\"\n[[verify]]\nname = \"c\"\nrun = \"true\"\n"+
		"[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"-c\", \""+fill(worker)+"\"]\n", "[[cells]]\nid = \"a\"\nharness = \"sh1\"\n"))
	return root, func(stages ...string) (M, *Run) {
		r := newRun(t, sp, nil)
		state, _ := r.Go(context.Background(), stages, false)
		return util.Map(state["project_folder"]), r
	}
}

func TestEachPartOfAnAttemptSpeaksOfItsOwnTime(t *testing.T) {
	root, run := projectAttempt(t, "touch @/p/w", "touch @/p/t")
	record, _ := run("prepare", "execute")
	if strings.Join(util.Strings(record["files"]), ",") != "w (new)" || util.Int(record["count"], 0) != 1 || record["not_looked"] != nil {
		t.Errorf("%v", record)
	}
	if err := os.WriteFile(root+"/p/mine", nil, 0o644); err != nil { // the person, in between
		t.Fatal(err)
	}
	record, r := run("teardown")
	if strings.Join(util.Strings(record["files"]), ",") != "t (new),w (new)" || util.Int(record["count"], 0) != 2 {
		t.Errorf("%v", record)
	}
	if exists(filepath.Join(r.RunDir, projectFile)) {
		t.Error("the first look is still there")
	}
}

func TestAFirstLookThatAStoppedAjxLeftCounts(t *testing.T) {
	root, run := projectAttempt(t, "true", "true")
	_, r := run("prepare", "execute")
	look, err := spec.LookAtProject(r.Spec, true)
	if err == nil {
		err = look.Save(filepath.Join(r.RunDir, projectFile))
	}
	util.Map(r.State["project_folder"])["not_looked"] = stoppedBefore
	if err == nil {
		err = r.save()
	}
	if err == nil {
		err = os.WriteFile(root+"/p/w", nil, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	if record, _ := run("teardown"); strings.Join(util.Strings(record["files"]), ",") != "w (new)" || record["paused"] != true || record["not_looked"] != nil {
		t.Errorf("%v", record)
	}
}

func TestAnAttemptThatAnOlderAjxBeganIsNotCalledClean(t *testing.T) {
	_, run := projectAttempt(t, "true", "true")
	_, r := run("prepare", "execute")
	delete(r.State, "project_folder")
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	if record, _ := run("teardown"); record["not_looked"] != "an older ajx ran a part of it" {
		t.Errorf("%v", record)
	}
}

func TestAProjectThatCannotBeSeenIsSaid(t *testing.T) {
	_, run := projectAttempt(t, "mv @/p @/q", "true")
	if record, _ := run("prepare", "execute"); !strings.HasSuffix(util.S(record["not_looked"]), "/p is not there") {
		t.Errorf("%v", record)
	}
}

func TestTheSameChangeIsSaidOnce(t *testing.T) {
	same, open := M{"count": int64(1), "files": []any{"a (new)"}}, M{"count": int64(0), "files": []any{}, "not_looked": stoppedBefore}
	states := []M{{"project_folder": same}, {"project_folder": same}, {"project_folder": open}, {}}
	lines := ProjectLines([]string{"a-r1", "a-r2", "b-r1", "b-r2"}, states, []bool{false, false, true, false})
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "a-r1, a-r2: Your project's folder changed while these attempts ran: a (new).") {
		t.Errorf("%q", lines)
	}
	different := []M{{"project_folder": M{"count": int64(1), "files": []any{"a (new)"}}}, {"project_folder": M{"count": int64(300), "files": []any{"b (new)"}}},
		{"project_folder": M{"count": int64(1), "files": []any{"a (gone)"}}}, {"project_folder": M{"count": int64(0), "files": []any{}, "not_looked": "x"}}}
	if lines = ProjectLines([]string{"a", "b", "c", "d"}, different, make([]bool, 4)); len(lines) != 2 || !strings.HasPrefix(lines[0], "a, b, c: ") ||
		!strings.Contains(lines[0], "ran: a (changed), b (new) and 299 more. ") || !strings.HasPrefix(lines[1], "d: ajx could not see") {
		t.Errorf("%q", lines)
	}
	if lines = ProjectLines([]string{"b-r1"}, states[2:3], []bool{false}); len(lines) != 1 || !strings.Contains(lines[0], "could not see") {
		t.Errorf("%q", lines)
	}
}
