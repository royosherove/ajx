package spec

import (
	"fmt"

	"github.com/royosherove/ajx/internal/util"
)

// CheckWarnings reports success checks that cannot judge a run. The trial
// loads and runs, but its result says nothing about the task. `validate` and
// the dry run print these; the Python CLI's check_warnings says the same.
func CheckWarnings(sp util.M) []string {
	if len(util.List(sp["verify"])) == 0 {
		return []string{fmt.Sprintf("the trial has no success check, so no run can be verified and ajx ci can only end "+
			"inconclusive: add a [[verify]] check of the requested outcome to %s", util.Str(sp["path"]))}
	}
	return nil
}
