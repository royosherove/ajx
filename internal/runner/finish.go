package runner

import (
	"fmt"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Finishes: only starting files changed since (c), and these attempts are finished without them. Each began, so it has its
// copy and no worker starts; one of them at least has something left to do. A finished one is refused as ever: who changes
// a file and runs again wants to hear about today's.
func Finishes(sp M, c *spec.InputCheck, plan []spec.PlanItem, stages []string) bool {
	if !c.OnlyStarting() {
		return false
	}
	open := false
	for _, it := range plan {
		if !hasBegun(sp, savedState(sp, fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep))) {
			if len(stages) == 0 || util.Contains(stages, "prepare") || util.Contains(stages, "execute") {
				return false
			}
			continue
		}
		run, err := loadRun(sp, it.Cell, it.Rep, func(string) {}, true)
		if err != nil {
			return false
		}
		left := run.leftToDo()
		_, asks, cleans := run.putBack(nil) // these wait for the person: no command runs now
		for stage, waits := range map[string]bool{"verify": asks, "teardown": cleans} {
			if util.Contains(left, stage) && !waits && c.StartingReadBy(sp, stage) {
				return false
			}
		}
		open = open || len(left) > 0
	}
	return open
}

// FinishesAttempt is Finishes for one attempt of the trial, by its name.
func FinishesAttempt(sp M, c *spec.InputCheck, id string) bool {
	plan, _ := spec.RunPlan(sp, nil)
	plan, err := onlyRuns(plan, []string{id})
	return err == nil && Finishes(sp, c, plan, nil)
}

// leftToDo are the stages that a plain rerun of this attempt, which began, still does.
func (r *Run) leftToDo() (left []string) {
	ran := r.Status("execute") != ""
	for _, stage := range Stages {
		switch {
		case r.skip(stage):
		case !ran && stage != "teardown" && stage != "archive": // no worker comes any more, only the cleanup
		case stage == "verify" && r.checksRefused() != "":
		case stage == "archive" && r.Status(stage) == "" && r.State["workspace_kept"] != false: // --keep-workspace
		default:
			left = append(left, stage)
		}
	}
	return left
}

// FinishedAsBegun says it before that is done.
func FinishedAsBegun(c *spec.InputCheck) string {
	return "Starting files changed since: " + spec.InputList(c.Refused()) + ". No worker starts: each attempt is finished with the copy that it " +
		"began with. Only a program of a check or a cleanup that looks for your own folder by itself gets today's."
}

// CanFinish names the attempts of a refused plan that are finished without the changed starting files, and the command.
func CanFinish(sp M, c *spec.InputCheck, plan []spec.PlanItem) string {
	var ids []string
	for _, it := range plan {
		if Finishes(sp, c, []spec.PlanItem{it}, nil) {
			ids = append(ids, fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep))
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return ". What has begun has its own copy of the starting files and can be finished as it is: `" +
		strings.Replace(spec.NameOutput(sp, "ajx run <trial> --runs "+strings.Join(ids, ",")), "<trial>", util.ShellQuote(util.S(sp["path"])), 1) + "`"
}
