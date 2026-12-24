package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_own_workspace.py).
func TestWhatSeveralLinksLeadToIsOne(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/shared_links.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Make, Setup, Worker, Check, Outcome, Kept, Error string
			Stays                                                  bool
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.Cases) != 16 {
		t.Fatalf("%d cases", len(shared.Cases))
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
				"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
				t.Setenv(name, value)
			}
			root := spec.Resolve(t.TempDir())
			sh := func(command string) (string, error) {
				cmd := exec.Command("sh", "-c", strings.ReplaceAll(command, "@PYTHON@", python))
				cmd.Dir = root
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			if out, err := sh(c.Make); err != nil {
				t.Fatal(err, out)
			}
			t.Cleanup(func() { _, _ = sh("chmod -R u+w .") })
			const snapshot = "for d in *; do case $d in ws|trial*|task*|out*|reports|ajx-reports) ;; *) find $d -type f -exec cksum {} + ; find $d -type l -exec ls -l {} + ;; esac; done | sort"
			before, _ := sh(snapshot)
			text := func(s string) string { data, _ := json.Marshal(s); return string(data) }
			sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"proj\"\n[[setup]]\nrun = "+text(c.Setup)+"\n[[verify]]\nname = \"c\"\nrun = "+text(c.Check)+"\n"+
				"[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"-c\", "+text(c.Worker)+"]\n", "[[cells]]\nid = \"a\"\nharness = \"sh1\"\n"))
			r := newRun(t, sp, nil)
			state, _ := r.Go(context.Background(), []string{"prepare", "execute", "verify", "teardown", "archive"}, false)
			if why := util.S(util.Get(state, "stages", "prepare", "error")); !strings.Contains(why, c.Error) || (why == "") != (c.Error == "") {
				t.Errorf("prepare: %q", why)
			}
			verify, _ := r.readMap("verify.json")
			if util.S(verify["outcome"]) != c.Outcome {
				t.Errorf("outcome %v, want %q: %v", verify["outcome"], c.Outcome, verify["checks"])
			}
			if c.Kept != "" {
				at := util.S(util.Get(state, "archived", "workspace"))
				if (at != r.RunDir+"/workspace") != c.Stays {
					t.Errorf("the workspace is at %s", at)
				}
				if out, err := sh("cd '" + at + "' && " + c.Kept); err != nil {
					t.Errorf("the kept workspace: %v %s", err, out)
				}
			}
			if after, _ := sh(snapshot); after != before {
				t.Errorf("the person's own changed.\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
