package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/util"
)

// ownWorkspaceCases are shared with the Python suite (test_own_workspace.py).
type ownWorkspaceCases struct {
	Snapshot string
	Cases    []struct {
		Name, Make, Fixture, Work, Trial string
		WorkspaceRoot                    string `json:"workspace_root"`
		Persons                          []string
		Left                             []string // helpers_left_out
		Env                              map[string]string
	}
}

// What a worker does with git or a Python environment in its workspace never
// reaches the repository or the environment the starting files came from.
func TestTheWorkerNeverReachesThePersonsOwn(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/own_workspace.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared ownWorkspaceCases
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			made, err := os.MkdirTemp("/var/tmp", "ajx-test-") // a case can set TMPDIR: then what is above the old one would count
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = exec.Command("chmod", "-R", "u+rwX", made).Run()
				_ = os.RemoveAll(made)
			})
			root, scratch := resolvePath(made), t.TempDir()
			for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
				"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
				t.Setenv(name, value)
			}
			fill := strings.NewReplacer("@R@", root, "@PYTHON@", python, "@PATH@", os.Getenv("PATH"),
				"@PERSONS@", strings.Join(c.Persons, " ")).Replace
			plain := os.Environ()
			sh := func(command string) (string, error) {
				cmd := exec.Command("sh", "-c", fill(command))
				cmd.Dir, cmd.Env = root, plain
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			if out, err := sh(c.Make); err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) && exit.ExitCode() == 77 {
					t.Skip("this git cannot make it")
				}
				t.Fatal(err, out)
			}
			before, _ := sh(shared.Snapshot)
			trial := filepath.Join(root, "trial")
			toml := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = %q\n[task]\nprompt_file = \"task-prompt.md\"\n"+
				"fixture_dir = %q\n[[setup]]\nrun = 'sh \"$AJX_TRIAL_DIR/work.sh\"'\n%s[[cells]]\nid = \"f\"\nharness = \"fake\"\n",
				filepath.Join(root, util.OrStr(c.WorkspaceRoot, "ws")), "../"+c.Fixture, c.Trial)
			if err := os.Mkdir(trial, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"task-prompt.md": "x\n", "work.sh": "set -e\n" + fill(c.Work) + "\n", "trial.toml": toml} {
				if err := os.WriteFile(filepath.Join(trial, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for name, value := range c.Env {
				t.Setenv(name, fill(value))
			}
			sp := loadSpec(t, filepath.Join(trial, "trial.toml"))
			if _, err := RunMatrix(context.Background(), sp, MatrixOpts{Log: func(string) {},
				Stages: []string{"prepare", "teardown", "release", "archive"}}); err != nil {
				t.Fatal(err)
			}
			run := filepath.Join(trial, "ajx-reports", "p", "t", "runs", "f-r1")
			setup, err := os.ReadFile(filepath.Join(run, "setup.json"))
			if err != nil || !strings.Contains(string(setup), `"exit_code": 0`) {
				t.Errorf("the worker's commands failed: %v %s", err, setup)
			}
			if left := util.Strings(util.ReadMap(filepath.Join(run, "state.json"))["helpers_left_out"]); !slices.Equal(left, c.Left) {
				t.Errorf("left out: %q", left)
			}
			// Doctor's own copy stands alone too.
			if ws, err := envcheck.ScratchWorkspace(sp, scratch); err != nil {
				t.Error(err)
			} else if st, err := os.Stat(filepath.Join(ws, ".git")); err == nil && !st.IsDir() {
				t.Error("doctor's workspace has a .git that leads elsewhere")
			}
			if after, _ := sh(shared.Snapshot); after != before {
				t.Errorf("the person's own changed.\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
