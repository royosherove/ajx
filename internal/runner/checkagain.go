package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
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
// of a Python venv do). The checks themselves run in the saved folder: a tool
// that is told to start at a link can see an empty folder. back takes the link
// away.
func (r *Run) workspaceAtHome() (back func(), err error) {
	home, moved := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if home == "" || moved == "" || home == moved || !r.ownedPath(home) {
		return func() {}, nil
	}
	if err := r.makeWorkspaceParent(); err != nil {
		return nil, err
	}
	if err := os.Symlink(moved, home); err != nil && !lexists(home) { // else the archive could not remove it: it is still there
		return nil, runtimeErr("the checks need the workspace at its old place, and it cannot be put there: %v", err)
	}
	return r.dropWorkspaceLink, nil
}

// makeWorkspaceParent makes the folder that keeps other users of the machine out
// of the workspace. (There is none where nobody else can get to workspace_root, with
// an environment profile, which closes the workspace itself, and in an attempt of an older ajx.)
func (r *Run) makeWorkspaceParent() error {
	parent := util.S(r.paths()["workspace_parent"])
	if parent == "" {
		return os.MkdirAll(filepath.Dir(util.S(r.paths()["workspace"])), 0o755)
	}
	root := filepath.Dir(parent)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	other, _ := spec.OtherUser(r.Spec, r.Cell)
	return util.MakeClosed(parent, util.ClosedMode(root, other != ""))
}

// dropWorkspaceParent removes that folder once nothing is in it.
func (r *Run) dropWorkspaceParent() {
	if parent := util.S(r.paths()["workspace_parent"]); parent != "" && r.ownedPath(parent) {
		_ = os.Remove(parent)
	}
}

func (r *Run) closesSaved() bool {
	_, more := util.Admits(filepath.Dir(r.RunDir)) // else the output folder itself says who gets in
	return more
}

// closeWorkspace closes the folder of a workspace that goes into the reports,
// where no closed folder is above it. openWorkspace gives it its mode back.
func (r *Run) closeWorkspace(path string) {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 == 0 || !r.closesSaved() {
		return
	}
	r.State["workspace_mode"] = int64(st.Mode().Perm())
	_ = r.save() // first: a cut in between must not lose it
	if os.Chmod(path, st.Mode().Perm()&^0o077) != nil && strings.HasPrefix(path, r.RunDir) {
		r.Log(fmt.Sprintf("[%s] %s belongs to another user, so ajx cannot close it to other users of this machine. "+
			"To close it: `%s`, then `chmod 700 %s`", r.RunID, path, r.takeBack(path), util.ShellQuote(path)))
	}
}

func (r *Run) openWorkspace(path string) {
	if mode := util.Int(r.State["workspace_mode"], 0); mode != 0 {
		_ = os.Chmod(path, os.FileMode(mode)&0o777)
	}
}

// openArchived gives the saved workspace the modes of the starting files again while
// checks or a cleanup that are still owed run in it: a container of another user can
// need them. Its run folder is closed meanwhile, or, for a trial that plainly works as
// another user, not: that one must get in. back ends it, also what a killed ajx left.
func (r *Run) openArchived() (back func()) {
	saved := util.S(r.archived()["workspace"])
	if util.Int(r.State["workspace_mode"], 0) == 0 || !strings.HasPrefix(saved, r.RunDir) || !isDir(saved) {
		return func() {}
	}
	if other, _ := spec.OtherUser(r.Spec, r.Cell); other == "" {
		var st syscall.Stat_t // the setgid bit stays
		err := syscall.Stat(r.RunDir, &st)
		if err == nil && r.State["run_dir_mode"] == nil {
			r.State["run_dir_mode"] = int64(st.Mode & 0o7777)
			err = r.save() // first: a cut in between must not lose it
		}
		if err == nil {
			err = syscall.Chmod(r.RunDir, uint32(st.Mode)&0o7700)
		}
		if err != nil {
			return func() {}
		}
	}
	r.openWorkspace(saved)
	return func() {
		r.closeWorkspace(saved)
		if mode := util.Int(r.State["run_dir_mode"], 0); mode != 0 && syscall.Chmod(r.RunDir, uint32(mode)&0o7777) == nil {
			delete(r.State, "run_dir_mode")
			_ = r.save()
		}
	}
}

func (r *Run) dropWorkspaceLink() {
	home, moved := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if to, err := os.Readlink(home); err == nil && to == moved && r.ownedPath(home) {
		_ = os.Remove(home)
		r.dropWorkspaceParent()
	}
}

// worldChanged reports whether ajx may have ended or removed something since
// the worker stopped, that a check asked now would look for;
// cleaned: a [[teardown]] command was started too.
func (r *Run) worldChanged() (changed, cleaned bool) {
	left, known := r.State["worker_left_running"]
	if r.cleanupBegan() {
		ran, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
		cleaned = len(util.List(ran)) > 0
	}
	return cleaned || left == true || r.cleanupBegan() && (util.Truthy(r.State["environment_cleanup"]) && util.S(r.EnvironmentProfile["backend"]) != "local" ||
		!known && r.done("execute") && util.S(util.Get(r.State, "worker_cleanup", "status")) != "not_started"), cleaned
}

// answersForNothing: in a changed world a failed check does not show that the
// worker failed, and one that wants something gone does not show that the
// worker left it so. A file is what it was, unless a cleanup command was
// started.
// shortcut: that is a "!" before a command, or any "!" once a cleanup command
// was started (test ! -e x); read the command as a shell does if that marks
// too many checks.
func answersForNothing(check, res M, cleaned bool) bool {
	if util.S(check["type"]) == "file_exists" && !cleaned || util.Truthy(res["not_made"]) {
		return false
	}
	return !util.Truthy(res["passed"]) || negated.MatchString(util.S(check["run"])) || cleaned && strings.Contains(util.S(check["run"]), "!") || util.Int(check["expect_exit"], 0) != 0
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
	checks := util.Maps(r.Spec["verify"])
	if len(first) > 0 && len(first) != len(checks) {
		return refuse("verify.json holds other checks")
	}
	if len(checks) == 0 {
		return nil, ""
	}
	open, possible := 0, 0
	for i, check := range checks {
		if len(first) == 0 || noVerdict(first[i]) {
			open++
			if !r.needsReleased(check) {
				possible++
			}
		}
	}
	switch {
	case open == 0:
		return refuse("each has its verdict from before the cleanup")
	case possible == 0:
		return refuse("they run inside the attempt's environment, and that is released")
	}
	return first, ""
}

// needsReleased: the check runs inside an environment that is gone.
func (r *Run) needsReleased(check M) bool {
	return r.EnvironmentProfile != nil && util.S(check["location"]) == "environment" && util.Truthy(r.State["environment_cleanup"])
}

var negated = regexp.MustCompile(`(^|[;&|({\n]|\b(if|while|until|then|do|else)\b)\s*!\s|\btest\s+-z\s|\[\s+-z\s`)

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
