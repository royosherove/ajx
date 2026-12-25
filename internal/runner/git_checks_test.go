package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_git_checks.py).
func TestWhatGitAnswersCounts(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/git_truth.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Make, Setup, Worker, Check, Warn, Note string
			Outcomes                                     []string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) < 20 {
		t.Fatal(err, len(shared.Cases))
	}
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(name, value)
	}
	quote := func(s string) string { data, _ := json.Marshal(s); return string(data) }
	for _, c := range shared.Cases {
		t.Run(strings.ReplaceAll(c.Name, ",", ""), func(t *testing.T) {
			root := spec.Resolve(t.TempDir())
			t.Setenv("AJX_ONCE", filepath.Join(root, "once"))
			cmd := exec.Command("sh", "-c", c.Make)
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			trial := filepath.Join(root, "trial")
			toml := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = %q\nrepetitions = %d\n[task]\nprompt_file = \"task-prompt.md\"\n"+
				"fixture_dir = \"../proj\"\n[[setup]]\nrun = %s\n[[verify]]\nname = \"c\"\nrun = %s\n[adapters.sh1]\nversion = [\"true\"]\n"+
				"execute = [\"/bin/sh\", \"-c\", %s]\n[[cells]]\nid = \"a\"\nharness = \"sh1\"\n",
				filepath.Join(root, "ws"), len(c.Outcomes), quote(c.Setup), quote(c.Check), quote(c.Worker))
			if err := os.Mkdir(trial, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"task-prompt.md": "x\n", "trial.toml": toml} {
				if err := os.WriteFile(filepath.Join(trial, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sp := loadSpec(t, filepath.Join(trial, "trial.toml"))
			if warned := strings.Join(spec.GitCheckWarnings(sp), "\n"); (warned == "") != (c.Warn == "") || !strings.Contains(warned, c.Warn) {
				t.Errorf("warnings: %q", warned)
			}
			for i, want := range c.Outcomes {
				r, err := NewRun(sp, util.Maps(sp["cells"])[0], i+1, func(string) {})
				if err != nil {
					t.Fatal(err)
				}
				state, err := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown", "archive"}, false)
				if why := util.S(util.Get(state, "stages", "prepare", "error")); err != nil || why != "" {
					if err != nil || !strings.Contains(why, want) {
						t.Error(err, why)
					}
					continue
				}
				verify, _ := r.readMap("verify.json")
				said := strings.Join(util.Strings(verify["check_notes"]), "\n")
				for _, check := range util.Maps(verify["checks"]) {
					if util.Truthy(check["not_made"]) {
						said += util.S(check["detail"])
					}
				}
				if verify["outcome"] != want || (said == "") != (c.Note == "") || !strings.Contains(said, c.Note) {
					t.Errorf("attempt %d: %v, said %q, %v", i+1, verify["outcome"], said, verify["checks"])
				}
			}
		})
	}
}
