package builtin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/royosherove/ajx/internal/agentconfig"
	"github.com/royosherove/ajx/internal/plugin"
)

// A harness added without a program the guard can shadow fails here: name its
// program in VersionArgv, or list it below as one that starts no agent program.
func TestEveryHarnessProgramIsBehindTheGuard(t *testing.T) {
	noAgent := map[string]string{"console-demo": "simulated: runs sh"}
	guard := os.Getenv("AJX_TEST_GUARD")
	if guard == "" {
		t.Fatal("the suite did not start behind testenv's guard")
	}
	names := plugin.Names("harness")
	if len(names) < 6 {
		t.Fatalf("harnesses: %v", names)
	}
	for _, name := range names {
		if _, ok := noAgent[name]; ok {
			continue
		}
		h, err := plugin.NewHarness(name)
		if err != nil {
			t.Fatal(err)
		}
		program := h.Base().BinaryName
		path, err := exec.LookPath(program)
		if program == "" || err != nil || filepath.Dir(path) != guard {
			t.Errorf("harness %s: its program %q resolves to %q, not to a stand-in of the guard", name, program, path)
		}
	}
	// The capability check of an agent configuration names its programs itself.
	if len(agentconfig.Programs()) != len(agentconfig.Harnesses) {
		t.Fatalf("capability check programs: %v for %v", agentconfig.Programs(), agentconfig.Harnesses)
	}
	for _, program := range agentconfig.Programs() {
		if path, err := exec.LookPath(program); err != nil || filepath.Dir(path) != guard {
			t.Errorf("capability check: its program %q resolves to %q, not to a stand-in of the guard", program, path)
		}
	}
}
