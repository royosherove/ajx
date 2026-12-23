package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A worker that could not read its task text as text: its problem stands beside the verdict once.
func TestStatusSaysTheWorkersProblemOnce(t *testing.T) {
	d := filepath.Join(t.TempDir(), "c-r1")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"state.json":  `{"stages": {"execute": {"status": "done"}}, "execute": {"exit_code": 2, "argument_problem": "the cause"}}`,
		"verify.json": `{"outcome": "failed", "checks_with_auth_errors": ["a"]}`,
	} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	row, _, err := readRun(d)
	if err != nil {
		t.Fatal(err)
	}
	if want := "failed: the worker exited with an error (exit 2); the cause (1 check(s) hit credential errors)"; row.verified != want {
		t.Errorf("status says %q, want %q", row.verified, want)
	}
}
