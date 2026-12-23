package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// An attempt in an environment profile that an older Go CLI made from a file
// with Windows line ends is still this trial's: its cleanup is not refused.
func TestAnOlderAttemptWithWindowsLineEndsIsStillTheTrials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trial.toml")
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	text := `[trial]
id = "t"
product = "p"
workspace_root = "` + dir + `/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["true"]
[environments.e]
backend = "local"
[auth.a]
type = "env"
isolates_config = true
[reporter]
harness = "codex"
[[cells]]
id = "s"
harness = "quick"
environment = "e"
auth = "a"
args = ["""
one
two"""]
`
	load := func(text string) M {
		os.WriteFile(path, []byte(strings.ReplaceAll(text, "\n", "\r\n")), 0o644)
		sp, err := spec.Load(path, spec.LoadOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return sp
	}
	sp := load(text)
	older := spec.Older(sp)
	if older == nil {
		t.Fatal("no older reading")
	}
	made, err := loadRun(older, util.Maps(older["cells"])[0], 1, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(made.RunDir, "state.json")
	os.MkdirAll(made.RunDir, 0o755)
	util.WriteJSON(state, M{"stages": M{"prepare": M{"status": "done"}}, "paths": M{"workspace": dir}, "environment_contract_sha256": made.ContractSHA256})
	now, err := loadRun(sp, util.Maps(sp["cells"])[0], 1, nil, true)
	if err != nil || now.ContractSHA256 == made.ContractSHA256 {
		t.Fatalf("refused, or the test proves nothing: %v", err)
	}
	changed := load(strings.Replace(text, "two", "three", 1))
	if _, err := loadRun(changed, util.Maps(changed["cells"])[0], 1, nil, true); err == nil {
		t.Fatal("a real change is not noticed")
	}
}
