package spec

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A page works for more trials than one. What ajx keeps for the first one is not the second one's, though both files have one name.
func TestAStoreIsOfTheTrialThatIsAskedAbout(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	outs, root := []string{}, Resolve(t.TempDir())
	for _, name := range []string{"one", "two"} {
		out := filepath.Join(root, name, "out")
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		NoteTrial(M{"path": filepath.Join(root, name, "trial.toml"), "trial": M{"output_dir": out, "id": "t", "product": "p"}})
		outs = append(outs, out)
	}
	if err := KeptFor(outs[0]).begin(func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, s := range Stores() {
		if s.Of != outs[0] || !s.Mine(KeptFor(outs[0])) || s.Mine(KeptFor(outs[1])) || s.At() != outs[0] {
			t.Fatal(s)
		}
	}
	if len(Stores()) != 1 || KeptFor(outs[0]).dir == KeptFor(outs[1]).dir {
		t.Fatal(Stores())
	}
}

// The record of what came back (CutFile) lies in the folder whose hook asks for the same lock: an older one there, and an older plan, hang nothing.
func TestARecordFromBeforeHangsNoReport(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	out := Resolve(t.TempDir())
	plan := func(at string) {
		if err := os.WriteFile(out+"/matrix-plan.json", []byte(`{"trial_id": "t", "output_dir": "`+out+`", "at": "`+at+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan("2027-01-01T00:00:00Z")
	if err := os.WriteFile(out+"/"+CutFile, []byte(`{"attempts": {"a-r1": {"files": {}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := ReportsOf(out, func(string) {})
	r.Begin()
	util.Outputs.Store(out, r.Hold)
	defer util.Outputs.Delete(out)
	if err := os.Remove(out + "/matrix-plan.json"); err != nil {
		t.Fatal(err)
	}
	plan("2019-01-01T00:00:00Z")
	if err := os.WriteFile(out+"/matrix.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	go func() { _ = util.WriteJSON(out+"/matrix.json", M{}); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("it waits for itself")
	}
	if at := util.ReadMap(out + "/matrix-plan.json")["at"]; at != "2027-01-01T00:00:00Z" {
		t.Error(at)
	}
}
