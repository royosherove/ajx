package spec

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSwitchesUser(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/other-user.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct{ Prefix, Command, Program string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		if got := switchesUser(c.Prefix+c.Command, "me", c.Prefix != ""); got != c.Program {
			t.Errorf("%q: %q, want %q", c.Prefix+c.Command, got, c.Program)
		}
	}
}

// A workspace that another user of the trial must enter stays open, and that is
// said; not when the folder around it lets only a chosen group in.
func TestOpenWorkspaceIsSaid(t *testing.T) {
	dir := t.TempDir()
	root, err := os.MkdirTemp("/var/tmp", "ajx-test-") // every user can get there; TMPDIR on a Mac is closed
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	warned := func(mode os.FileMode, rest string) bool {
		if err := os.Chmod(root, mode); err != nil {
			t.Fatal(err)
		}
		sp := mustLoad(t, write(t, dir, rest))
		sp["trial"].(M)["workspace_root"] = root
		plan, err := RunPlan(sp, nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(RunnerWarnings(sp, plan), "\n"), "works as another user")
	}
	const other = "[[setup]]\nrun = \"sudo -u postgres psql -f a.sql\"\n"
	if !warned(0o755, other) || warned(0o755, "[[setup]]\nrun = \"make\"\n") || warned(0o750, other) {
		t.Fatal("the warning does not follow who can enter")
	}
}
