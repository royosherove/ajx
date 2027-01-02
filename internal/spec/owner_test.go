package spec

import (
	"os"
	"path/filepath"
	"testing"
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
