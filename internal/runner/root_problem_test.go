package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
)

// The Python CLI of v1.2.3 did not note that [[setup]] had begun. Its cut attempt is
// named before the way out: with a changed trial file it could not be ended any more.
func TestTheRefusalNamesAnAttemptThatAnOlderAjxCutInSetup(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("compose.yml", "services: {}\n")
	put("task-prompt.md", "x\n")
	put("trial.toml", "[trial]\nid = \"t\"\nproduct = \"p\"\noutput_dir = \"own\"\nrepetitions = 2\nworkspace_root = \""+dir+"/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
		"[[setup]]\nrun = \"true\"\n[[cells]]\nid = \"a\"\nharness = \"claude-code\"\n")
	put("own/runs/a-r1/state.json", `{"stages": {"prepare": {"status": "running"}}, "owned_paths": []}`)
	sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := spec.RunPlan(sp, nil)
	if err != nil {
		t.Fatal(err)
	}
	if said := RootProblem(sp, plan); !strings.Contains(said, "compose.yml") || !strings.Contains(said, "finish what was begun (a-r1)") {
		t.Error(said)
	}
}

// An attempt that was cut before its setup is prepared again in a new folder, so
// it is asked where that lies. The Python suite has the same cases.
func TestAnAttemptCutBeforeItsSetupIsANewOne(t *testing.T) {
	for _, c := range []struct {
		state M
		begun bool
	}{
		{M{"setup_started": false}, false}, {M{"setup_started": true}, true},
		{M{"setup_started": false, "environment_contract_sha256": "x"}, true},
	} {
		c.state["stages"] = M{"prepare": M{"status": "interrupted"}}
		if got := hasBegun(M{"setup": []any{M{}}}, c.state); got != c.begun {
			t.Errorf("%v: %v", c.state, got)
		}
	}
}
