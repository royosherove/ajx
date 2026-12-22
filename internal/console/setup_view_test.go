package console

import (
	"os"
	"path/filepath"
	"testing"
)

// A failed [[setup]] is never run again in its attempt, so the page says "never
// ran"; a resume is offered only while its cleanup is owed. A failed preflight
// can still be retried.
func TestAttemptWhoseSetupFailedNeverRan(t *testing.T) {
	for state, want := range map[string][2]bool{ // never_ran, complete
		`{"stages":{"prepare":{"status":"error"},"teardown":{"status":"done"}},"setup_started":true,"teardown":{"status":"ok"}}`:                                                                   {true, true},
		`{"stages":{"prepare":{"status":"error"},"teardown":{"status":"done"}},"setup_started":true,"teardown":{"status":"failed"}}`:                                                               {true, false},
		`{"stages":{"prepare":{"status":"error"},"teardown":{"status":"running"}},"setup_started":true,"teardown":{"status":"ok"}}`:                                                                {true, false},
		`{"stages":{"prepare":{"status":"error"},"teardown":{"status":"done"}},"setup_started":true,"teardown":{"status":"ok"},"environment":{"id":"e"}}`:                                          {true, false},
		`{"stages":{"prepare":{"status":"error"},"teardown":{"status":"done"}},"setup_started":true,"teardown":{"status":"ok"},"environment":{"id":"e"},"environment_cleanup":{"confirmed":true}}`: {true, true},
		`{"stages":{"prepare":{"status":"interrupted"},"teardown":{"status":"running"}},"setup_started":true,"teardown":{"status":"unfinished"}}`:                                                  {true, false},
		`{"stages":{"prepare":{"status":"error"}},"setup_started":true}`:                                                                                                                           {true, false},
		`{"stages":{"prepare":{"status":"error"}}}`: {false, false},
	} {
		out := t.TempDir()
		dir := filepath.Join(out, "runs", "a-r1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
		if view := runView(M{}, out, "a-r1", true, 0); view["never_ran"] != want[0] || view["complete"] != want[1] {
			t.Errorf("%s: never_ran %v, complete %v, want %v", state, view["never_ran"], view["complete"], want)
		}
	}
}
