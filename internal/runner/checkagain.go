package runner

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// noVerdict: a recorded check that could not sign in, or could not be made. It
// says nothing about the worker's result.
func noVerdict(check M) bool {
	return util.Truthy(check["auth_errors"]) || util.Truthy(check["not_made"])
}

var signInFailed = regexp.MustCompile("(" + strings.Join(util.CredentialPatterns, ")|(") + ")")

func (r *Run) cleanupBegan() bool {
	return r.Status("teardown") != "" || util.Truthy(r.State["teardown"])
}

// workspaceAtHome gives an archived workspace its old path back, as a link,
// while the checks run: what the worker made can hold that path (the programs
// of a Python venv do). back takes the link away.
func (r *Run) workspaceAtHome() (home string, back func(), err error) {
	home, moved := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if home == "" || moved == "" || home == moved || !r.ownedPath(home) {
		return "", func() {}, nil
	}
	isOurs := func() bool {
		to, err := os.Readlink(home)
		return err == nil && to == moved
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return "", nil, err
	}
	if err := os.Symlink(moved, home); err != nil && !isOurs() {
		return "", nil, runtimeErr("the checks need the workspace at its old place, and it cannot be put there: %v", err)
	}
	return home, func() {
		if isOurs() {
			_ = os.Remove(home)
		}
	}, nil
}

// checkAgain says whether the checks of this attempt can still be asked. They
// judge the world the worker left, and the cleanup takes that away: servers
// end, [[teardown]] removes what was made, the environment is released. So
// once the cleanup began, only a check that gave no verdict may be repeated,
// and only when no cleanup command can have done its work.
//
// first is then the recorded checks: those with a verdict stay as they are.
// Without a first record (nil) every check is asked. refusal is why nothing
// can be asked, with the way on. (Python: Run._check_again.)
func (r *Run) checkAgain() (first []M, refusal string) {
	if !r.cleanupBegan() {
		return nil, ""
	}
	refuse := func(why string) ([]M, string) {
		return nil, "the checks are not run: " + why + "; they would now judge a world that ajx has cleaned up, " +
			"not the worker's result. What is recorded stays. For another verdict make a new attempt: raise " +
			"repetitions, or use a new output directory"
	}
	if util.Truthy(r.State["environment_cleanup"]) {
		return refuse("the attempt's environment is released")
	}
	saved, err := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	ran := util.Maps(saved)
	if err != nil || util.S(util.Get(r.State, "teardown", "status")) == "unfinished" || len(ran) != len(util.List(saved)) {
		return refuse("its [[teardown]] began")
	}
	for _, cmd := range ran {
		if !signInFailed.MatchString(strings.Join(append(util.Strings(cmd["auth_errors"]), util.Strings(cmd["allowed_auth_errors"])...), "\n")) {
			return refuse("its [[teardown]] ran")
		}
	}
	verify, err := r.readMap("verify.json")
	if err != nil {
		return refuse("verify.json cannot be read, and the cleanup began")
	}
	first = util.Maps(verify["checks"])
	if len(first) == 0 {
		return nil, ""
	}
	open := false
	for _, check := range first {
		open = open || noVerdict(check)
	}
	if !open || len(first) != len(util.List(r.Spec["verify"])) {
		return refuse("each has its verdict from before the cleanup")
	}
	return first, ""
}

// couldNotCheck says why a check inside a managed environment was not made at
// all, or was cut by the end of the container; "" for a check that gave an
// answer. That is no failure of the worker's result.
func (r *Run) couldNotCheck(check, res M, ctx *plugin.Ctx) string {
	if r.EnvironmentProfile == nil || util.S(check["location"]) != "environment" {
		return ""
	}
	if problem := util.S(res["error"]); problem != "" {
		return problem
	}
	if exitZero(res) || util.Truthy(res["timed_out"]) {
		return ""
	}
	if runner, ok := r.Runner.(interface{ Ended(*plugin.Ctx) string }); ok {
		return runner.Ended(ctx)
	}
	return ""
}
