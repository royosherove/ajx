package parity

import (
	"os"
	"path/filepath"
	"testing"
)

// TestParityStatusOfPlannedAndDamagedRunFolders: both runners make every
// planned run folder before the first run starts. Both CLIs show an empty one
// as a run that has not started, and both refuse a folder that has files but
// no usable state.
func TestParityStatusOfPlannedAndDamagedRunFolders(t *testing.T) {
	base := t.TempDir()
	py, gov := filepath.Join(base, "py"), filepath.Join(base, "go")
	copyTree(t, filepath.Join(root, "docs", "example-report"), py)
	copyTree(t, filepath.Join(root, "docs", "example-report"), gov)
	dirs := marks("OUT", py, gov)
	each := func(change func(next string) error) {
		t.Helper()
		for _, d := range []string{py, gov} {
			next := filepath.Join(d, "runs", "zz-planned-r2")
			if err := os.RemoveAll(next); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(next, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := change(next); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(name, text string) func(string) error {
		return func(next string) error { return os.WriteFile(filepath.Join(next, name), []byte(text), 0o644) }
	}
	for _, c := range []struct {
		what   string
		change func(string) error
		code   int
	}{
		{"a planned run that has not started", func(string) error { return nil }, 0},
		{"a state with no stage yet", write("state.json", `{"stages": {}}`), 0},
		{"files but no state", write("verify.json", `{"outcome": "succeeded"}`), 2},
		{"an empty state file", write("state.json", ""), 2},
		{"a half-written state file", write("state.json", `{"stages": {"prepare": {"sta`), 2},
		{"only the temporary file of a first save", write("state.json.tmp", `{"stages": {}}`), 2},
		{"a state that is a folder", func(next string) error { return os.Mkdir(filepath.Join(next, "state.json"), 0o755) }, 2},
		{"only a folder left", func(next string) error { return os.Mkdir(filepath.Join(next, "workspace"), 0o755) }, 2},
		{"a state without stages", write("state.json", `{}`), 2},
		{"a state that is a list", write("state.json", `[]`), 2},
		{"stages that are a list", write("state.json", `{"stages": []}`), 2},
	} {
		each(c.change)
		rp, rg := runCLI(t, "py", base, "status", py), runCLI(t, "go", base, "status", gov)
		if rg.code != c.code {
			t.Errorf("%s: go exit %d, want %d\n%s%s", c.what, rg.code, c.code, rg.stdout, rg.stderr)
		}
		same(t, "status with "+c.what, rp, rg, dirs)
		same(t, "status --tail with "+c.what, runCLI(t, "py", base, "status", py, "--tail", "2"),
			runCLI(t, "go", base, "status", gov, "--tail", "2"), dirs)
	}
}
