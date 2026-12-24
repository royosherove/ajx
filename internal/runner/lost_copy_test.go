package runner

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What several links lead to has one copy, at the first link's place. When a
// command removes that place, the others lead nowhere, as they would not in the
// person's project: no worker starts, and a check that fails gives no verdict.
// The Python suite has the same table (test_own_workspace.py).
func TestTheOneCopyOfASharedFolderIsRemoved(t *testing.T) {
	const said = "a/lib and b/lib are links to one place outside your project"
	for _, c := range []struct{ name, setup, worker, check, prepare, detail, outcome string }{
		{"by the setup", "rm -rf a", "true", "cat b/lib/f", said, "", ""},
		{"by the worker", "true", "rm -rf a", "cat b/lib/f", "", "could not check: " + said, "not_run"},
		{"by the worker for a check that passes", "true", "rm -rf a", "test ! -e a", "", "exit=0", "succeeded"},
		{"both are removed", "true", "rm -rf a b", "cat b/lib/f", "", "exit=1", "failed"},
		{"the second alone", "rm -rf b", "echo 2 > a/lib/f", "grep 2 a/lib/f", "", "exit=0", "succeeded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := spec.Resolve(t.TempDir())
			for _, dir := range []string{"far", "proj/a", "proj/b"} {
				if err := os.MkdirAll(root+"/"+dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(root+"/far/f", []byte("1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{"a", "b"} {
				if err := os.Symlink("../../far", root+"/proj/"+dir+"/lib"); err != nil {
					t.Fatal(err)
				}
			}
			sp := loadSpec(t, writeTrial(t, root, "fixture_dir = \"proj\"\n[[setup]]\nrun = \""+c.setup+"\"\n[[verify]]\nname = \"c\"\nrun = \""+c.check+"\"\n"+
				"[adapters.sh1]\nversion = [\"true\"]\nexecute = [\"/bin/sh\", \"-c\", \""+c.worker+"\"]\n", "[[cells]]\nid = \"a\"\nharness = \"sh1\"\n"))
			r := newRun(t, sp, nil)
			state, _ := r.Go(context.Background(), []string{"prepare", "execute", "verify"}, false)
			why := util.S(util.Get(state, "stages", "prepare", "error"))
			if !strings.Contains(why, c.prepare) || (why == "") != (c.prepare == "") {
				t.Errorf("prepare: %q", why)
			}
			verify, _ := r.readMap("verify.json")
			if util.S(verify["outcome"]) != c.outcome {
				t.Errorf("outcome %v, want %q", verify["outcome"], c.outcome)
			}
			if checks := util.Maps(verify["checks"]); c.outcome != "" && (len(checks) != 1 || !strings.Contains(util.S(checks[0]["detail"]), c.detail)) {
				t.Errorf("checks: %v", checks)
			}
			if text, err := os.ReadFile(root + "/far/f"); err != nil || string(text) != "1\n" {
				t.Errorf("the person's file: %q %v", text, err)
			}
		})
	}
}
