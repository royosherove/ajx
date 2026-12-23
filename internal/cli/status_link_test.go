package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// status and doctor name a run after the link to its reports was removed.
func TestStatusNamesTheRunWhoseReportsLinkWasRemoved(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	path, real, link := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "real"), filepath.Join(dir, "ajx-reports")
	for name, text := range map[string]string{path: `[trial]
id = "t"
product = "p"
[task]
prompt_file = "task-prompt.md"
[adapters.shtool]
execute = ["sh", "-c", "true"]
[[cells]]
id = "s"
harness = "shtool"
`, filepath.Join(dir, "task-prompt.md"): "x\n"} {
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", link); err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(path, spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	out := util.S(util.Get(sp, "trial", "output_dir"))
	l, err := runner.AcquireMatrixLock(out, util.S(sp["_output_name"]))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, text, errText := run(t, "status", path); !strings.Contains(text, "in "+out+": a link that led there") {
		t.Fatalf("%s\n%s", text, errText)
	}
	_, text, _ := run(t, "status", path, "--json")
	if doc := util.Map(decode(t, text)["runner"]); doc["state"] != "running" || doc["output_dir"] != out {
		t.Fatal(text)
	}
	if code, text, _ := run(t, "doctor", path, "--offline"); code == 0 || !strings.Contains(text, "a link that led there") {
		t.Fatalf("doctor calls the folder free: %d %s", code, text)
	}
}
