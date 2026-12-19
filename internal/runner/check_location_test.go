package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The scaffold and examples/trial.toml tell people where a shell check runs:
// in the run's workspace, on the machine running ajx, with $AJX_TRIAL_DIR for
// the trial folder. This pins that statement.
func TestShellCheckRunsInTheRunWorkspaceOnTheHost(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := writeTrial(t, tmp, "[[verify]]\nname = \"where\"\ntype = \"shell\"\n"+
		"run = 'echo \"pwd=$(pwd -P)\"; echo \"trial=$AJX_TRIAL_DIR\"; test -f made.txt && test -f \"$AJX_TRIAL_DIR/trial.toml\"'\n", "")
	r := newRun(t, loadSpec(t, path), nil)
	state, err := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown"}, false)
	if err != nil {
		t.Fatal(err)
	}
	workspace := util.S(util.Get(state, "paths", "workspace"))
	verify, err := ReadJSON(filepath.Join(r.RunDir, "verify.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	check := util.Maps(util.Get(verify, "checks"))[0]
	out := util.S(check["stdout"])
	if check["passed"] != true || check["location"] != "host" ||
		!strings.Contains(out, "pwd="+workspace+"\n") || !strings.Contains(out, "trial="+tmp+"\n") {
		t.Fatalf("shell check ran somewhere else: workspace %s, trial dir %s, check %v", workspace, tmp, check)
	}
	if workspace == tmp || !strings.HasPrefix(workspace, filepath.Join(tmp, "ws")+string(filepath.Separator)) {
		t.Fatalf("workspace %s is not a fresh folder under workspace_root", workspace)
	}
}
