package console

import (
	"os"
	"path/filepath"
	"testing"
)

// A failed [[setup]] is never run again in its attempt, so the page says "never
// ran" instead of offering to resume; a failed preflight can still be retried.
func TestAttemptWhoseSetupFailedNeverRan(t *testing.T) {
	for state, want := range map[string]bool{
		`{"stages":{"prepare":{"status":"error"}},"setup_started":true}`: true,
		`{"stages":{"prepare":{"status":"error"}}}`:                      false,
	} {
		out := t.TempDir()
		dir := filepath.Join(out, "runs", "a-r1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
		if view := runView(M{}, out, "a-r1", true, 0); view["never_ran"] != want || view["complete"] != want {
			t.Errorf("%s: never_ran %v, complete %v, want %v", state, view["never_ran"], view["complete"], want)
		}
	}
}
