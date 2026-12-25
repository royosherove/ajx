package render

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/envcheck"
)

// The cases are shared with the Python suite (test_check_location.py).
func TestTheSideOfTheChecksStandsBesideTheVerdictOfAContainer(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/check_places.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Sides []struct {
			Backend      any
			Locations    []any
			Verify, Said string
			Defined      string
			NotMade      string `json:"not_made"`
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Sides) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Sides {
		checks := []any{}
		for _, location := range c.Locations {
			checks = append(checks, M{"name": "tests", "location": location})
		}
		if c.Defined+c.NotMade != "" {
			checks = append(checks, M{"name": "tests", "not_made": c.NotMade != "", "definition": M{"location": c.Defined + c.NotMade}})
		}
		verify := M{"checks": checks, "outcome": "failed", "passed": int64(0), "total": int64(len(checks))}
		state := M{"environment": M{"backend": c.Backend}, "stages": M{"verify": M{"status": c.Verify}}}
		if side := envcheck.CheckSide(verify, state); side != c.Said {
			t.Errorf("%v: said %q", c, side)
		}
		if scope := verificationScope(verify, state); c.Said != "" && !strings.Contains(scope, " ajx checks passed; "+c.Said+"; tests") || c.Said == "" && strings.Contains(scope, "container") {
			t.Errorf("%v: scope %q", c, scope)
		}
	}
}
