package render

import (
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// What can be the person's own stays: that way comes before the one that removes it, in a line and on the page.
func TestAHeldDockerCleanupNamesTheWayThatLeavesYoursFirst(t *testing.T) {
	state := util.M{"teardown": util.M{"held_back": util.M{"why": "docker has more", "step": "Look at it", "own": "`docker compose -p x down -v`", "or": "remove it with `docker rm -f y`"}}}
	first, others := HeldSteps(state, "ajx run t")
	want := []string{"Look at it", "If it is yours, leave it there: remove only what the attempt made (`docker compose -p x down -v` removes what has the attempt's own name), and type `ajx run t --cleaned-by-hand`: no teardown runs then",
		"Only if nothing in it is yours, remove it with `docker rm -f y`"}
	if strings.Join(first, "|") != strings.Join(want, "|") || others != nil {
		t.Errorf("%q %q", first, others)
	}
	if way := CleanupWay(state, "ajx run t"); way != strings.Join(want, ". ")+", then `ajx run t`. When a command fails there because it is gone, add --cleaned-by-hand" {
		t.Error(way)
	}
}
