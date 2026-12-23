package envcheck

import "testing"

// A check that was begun again and cut: neither the older verdict counts, nor
// what the older checks met. test_abandoned.py has the same table.
func TestACutCheckTakesTheOlderDoubtAlong(t *testing.T) {
	for status, want := range map[string][2]string{
		"done":        {"failed", "2 check(s) hit credential errors; 1 check(s) have a note on what they saw; the worker reached the time limit"},
		"running":     {"check_cut", ""},
		"interrupted": {"check_cut", ""},
		"error":       {"check_cut", ""},
	} {
		state := M{"execute": M{"timed_out": true}, "stages": M{"verify": M{"status": status}}}
		if got := TaskOutcome("failed", state); got != want[0] || VerdictDoubt("failed", 2, M{"check_notes": []any{"n"}}, state) != want[1] || WasCut(state) != (want[0] == "check_cut") {
			t.Errorf("%s: %v (%s), want %q", status, got, VerdictDoubt("failed", 2, M{"check_notes": []any{"n"}}, state), want)
		}
	}
}
