package envcheck

import "testing"

// TestTaskOutcomeOfAWorkerThatDidNotEndWell: checks can hold on the starting
// files, so they never make a run "succeeded" when its worker did not end well.
func TestTaskOutcomeOfAWorkerThatDidNotEndWell(t *testing.T) {
	done := M{"execute": M{"status": "done"}}
	for _, c := range []struct {
		what, problem string
		state         M
	}{
		{"exit 0", "", M{"stages": done, "execute": M{"exit_code": int64(0), "stop_reason": "exit"}}},
		{"nothing recorded", "", M{}},
		{"still running", "", M{"stages": M{"execute": M{"status": "running"}}, "execute": M{"stop_reason": "running"}}},
		{"records that are no objects", "", M{"stages": M{"execute": "x"}, "execute": "x"}},
		{"stages that are no object", "", M{"stages": "x", "execute": M{"exit_code": true}}},
		{"error exit", "the worker exited with an error (exit 1)", M{"stages": done, "execute": M{"exit_code": int64(1), "stop_reason": "exit_1"}}},
		{"time limit", "the worker reached the time limit", M{"stages": done, "execute": M{"exit_code": int64(-9), "timed_out": true, "stop_reason": "timeout"}}},
		{"time limit, exit 0", "the worker reached the time limit", M{"stages": done, "execute": M{"exit_code": int64(0), "timed_out": true}}},
		{"signal", "the worker was ended by signal 9", M{"stages": done, "execute": M{"exit_code": int64(-9), "stop_reason": "exit_-9"}}},
		{"no exit code", "the worker ended without an exit code", M{"stages": done, "execute": M{"exit_code": nil, "stop_reason": "exit_None"}}},
		{"interrupted", "the worker was interrupted", M{"stages": M{"execute": M{"status": "interrupted"}}, "execute": M{"stop_reason": "interrupted", "interrupted": true}}},
		{"failed stage", "running the worker failed", M{"stages": M{"execute": M{"status": "error", "error": "x"}}}},
	} {
		if got := WorkerProblem(c.state); got != c.problem {
			t.Errorf("%s: problem %q, want %q", c.what, got, c.problem)
		}
		want := any("succeeded")
		if c.problem != "" {
			want = "worker_failed"
		}
		if got := TaskOutcome("succeeded", c.state); got != want {
			t.Errorf("%s: outcome %v, want %v", c.what, got, want)
		}
		for _, kept := range []any{"failed", "partial", "not_run", nil} {
			if got := TaskOutcome(kept, c.state); got != kept {
				t.Errorf("%s: outcome %v became %v", c.what, kept, got)
			}
		}
	}
}
