package spec

import (
	"encoding/json"
	"os"
	"testing"
)

// ajx gives a compose project a name of its own. Only a script or a command can use the fixed one all the same.
func TestAComposeProjectWithANameAsksOnlyWhenAScriptHasIt(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/compose_name.json") // the Python CLI has the same cases
	var cases struct {
		Uses map[string]bool `json:"uses_fixed_name"`
	}
	if err != nil || json.Unmarshal(data, &cases) != nil || len(cases.Uses) == 0 {
		t.Fatal(err)
	}
	for place, want := range cases.Uses {
		if got := usesFixedName.MatchString(place); got != want {
			t.Errorf("%s: asks %v", place, got)
		}
	}
}
