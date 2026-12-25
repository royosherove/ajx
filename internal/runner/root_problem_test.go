package runner

import "testing"

// An attempt that was cut before its setup is prepared again in a new folder, so
// it is asked where that lies. The Python suite has the same cases.
func TestAnAttemptCutBeforeItsSetupIsANewOne(t *testing.T) {
	for _, c := range []struct {
		state M
		begun bool
	}{
		{M{"setup_started": false}, false}, {M{"setup_started": true}, true},
		{M{"setup_started": false, "environment_contract_sha256": "x"}, true},
	} {
		c.state["stages"] = M{"prepare": M{"status": "interrupted"}}
		if got := hasBegun(M{"setup": []any{M{}}}, c.state); got != c.begun {
			t.Errorf("%v: %v", c.state, got)
		}
	}
}
