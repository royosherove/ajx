package runner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	mode, group := util.ClosedMode(root, other != "")
	return util.MakeClosed(parent, mode, group)
}

// closeHome closes a workspace that stays at its first place without a closed folder around
// it: the folders above are closed now, and a person can open them later. What runs there
// again opens it. A folder that was put back gets the mode back that it had.
func (r *Run) closeHome() {
	home := util.S(r.paths()["workspace"])
	if st, err := os.Lstat(home); err != nil || !st.IsDir() || r.copied {
		return
	}
	if mode, opened := r.State["first_place_mode"]; opened {
		if syscall.Chmod(home, uint32(util.Int(mode, 0o700))&0o7777) == nil {
			delete(r.State, "first_place_mode")
			_ = r.save()
		}
		return
	}
	if r.EnvironmentProfile != nil || util.S(r.paths()["workspace_parent"]) != "" || r.Status("prepare") == "" ||
		!r.ownedPath(home) || util.WorkerMayRun(r.State) {
		return
	}
	mode, group := util.ClosedMode(filepath.Dir(home), false)
	var st syscall.Stat_t
	if syscall.Lstat(home, &st) != nil || r.State["home_closed"] != nil && util.Int(r.State["home_closed"], 0) == int(st.Mode&0o777) {
		return
	}
	delete(r.State, "home_closed")
	r.State["workspace_mode"] = int64(st.Mode & 0o7777)
	open := uint32(st.Mode)&0o077&^uint32(mode) != 0
	if mode &= fs.FileMode(st.Mode & 0o777); open {
		r.State["home_closed"] = int64(mode)
	}
	_ = r.save() // first: a cut in between must not lose it
	if !open {
		return
	}
	if util.MakeClosed(home, mode, group) != nil {
		delete(r.State, "home_closed")
		r.Log(fmt.Sprintf("[%s] %s belongs to another user, so ajx cannot close it: who can get to the folder above it can read it. "+
			"To close it: `%s`, then `chmod 700 %s`", r.RunID, home, r.takeBack(home), util.ShellQuote(home)))
	} else if syscall.Lstat(home, &st) == nil {
		r.State["home_closed"] = int64(st.Mode & 0o777) // less than asked for with a group that the caller is not in
	}
	_ = r.save()
}

// dropWorkspaceParent removes that folder once nothing is in it.
func (r *Run) dropWorkspaceParent() {
	if parent := util.S(r.paths()["workspace_parent"]); parent != "" && r.ownedPath(parent) {
		_ = os.Remove(parent)
	}
}

// closeWorkspace closes the folder of a workspace that goes into the reports, also where a
// folder above is closed now: a person can open or copy that later. openWorkspace gives it
// its mode back.
func (r *Run) closeWorkspace(path string) {
	var st syscall.Stat_t // the setgid bit is part of the mode
	if syscall.Lstat(path, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR || st.Mode&0o077 == 0 {
		return
	}
	home := path == util.S(r.paths()["workspace"])
	closed, known := r.State["home_closed"]
	known = home && known && util.Int(closed, 0) == int(st.Mode&0o777) || util.S(r.archived()["workspace"]) == path
	if !known || r.State["workspace_mode"] == nil { // else ajx gave it this mode, or a command did since the archive
		r.State["workspace_mode"] = int64(st.Mode & 0o7777)
	}
	if home { // see openHome
		r.State["home_closed"] = int64(st.Mode & 0o700)
	}
	_ = r.save() // first: a cut in between must not lose it
	if syscall.Chmod(path, uint32(st.Mode)&0o7700) != nil && strings.HasPrefix(path, r.RunDir) {
		r.Log(fmt.Sprintf("[%s] %s belongs to another user, so ajx cannot close it to other users of this machine. "+
			"To close it: `%s`, then `chmod 700 %s`", r.RunID, path, r.takeBack(path), util.ShellQuote(path)))
	}
}

func (r *Run) openWorkspace(path string) {
	if mode := util.Int(r.State["workspace_mode"], 0); mode != 0 {
		_ = syscall.Chmod(path, uint32(mode)&0o7777)
	}
}

// openHome opens a workspace at its first place again that closeHome closed (or an archive that
// was cut), before the worker or a command runs there: it can work as another
// user, and would fail for that alone. Another mode than ajx gave it is the person's or the worker's.
func (r *Run) openHome() {
	home := util.S(r.paths()["workspace"])
	st, err := os.Lstat(home)
	if err != nil || !st.IsDir() || r.copied || r.savedApart() {
		return
	}
	if closed, known := r.State["home_closed"]; known {
		if int(st.Mode().Perm()) == util.Int(closed, 0) {
			r.openWorkspace(home)
		}
		delete(r.State, "home_closed") // after the change: cut in between, closeHome finds the mode that it has
		_ = r.save()
	}
	above := filepath.Dir(home)
	if _, more := util.Admits(above); !more || r.toldOpen || util.S(r.paths()["workspace_parent"]) != "" {
		return
	}
	if st, err = os.Lstat(home); err == nil && st.Mode().Perm()&0o077 != 0 {
		how := ""
		if util.CallersFolder(above) {
			how = fmt.Sprintf(". To keep them out: `chmod o-rwx,g-rwx %s`", util.ShellQuote(above))
		}
		r.toldOpen = true
		r.Log(fmt.Sprintf("[%s] WARNING other users of this machine can read %s until this command ends: %s is open to them, and what the trial runs "+
			"there can need it open (a container of another user)%s", r.RunID, home, above, how))
	}
}

// checksOwed: this attempt goes into the reports before its checks were made, and a later
// command makes them in the saved folder. (A cut cleanup is repeated only when somebody asks
// for it by name, perhaps never.)
func (r *Run) checksOwed() bool { return util.Contains(r.stillNeeded(), "verify") }

// holdRunDir closes the run folder before an attempt with owed checks goes into it, until
// they are made. So nobody else can get hold of the saved workspace before openArchived
// opens it: who holds a closed folder can read it as soon as it is open.
func (r *Run) holdRunDir() {
	if other, _ := spec.OtherUser(r.Spec, r.Cell); other == "" && r.EnvironmentProfile == nil && r.checksOwed() && r.closeRunDir() == nil {
		if _, more := util.Admits(filepath.Dir(r.RunDir)); !more && slices.Contains([]int{-1, os.Geteuid()}, util.ChosenGroup(filepath.Dir(r.RunDir))) {
			return // they cannot now either
		}
		r.Log(fmt.Sprintf("[%s] other users of this machine cannot open %s until the checks of this attempt are made", r.RunID, r.RunDir))
	}
}

// closeRunDir closes the run folder to other users; closeArchived gives it its mode back.
func (r *Run) closeRunDir() error {
	var st syscall.Stat_t
	if err := syscall.Stat(r.RunDir, &st); err != nil {
		return err
	}
	if r.State["run_dir_mode"] == nil {
		r.State["run_dir_mode"] = int64(st.Mode & 0o7777)
		if err := r.save(); err != nil { // first: a cut in between must not lose it
			delete(r.State, "run_dir_mode")
			return err
		}
	}
	return syscall.Chmod(r.RunDir, uint32(st.Mode)&0o7700)
}

// openArchived gives the workspace the modes of the starting files again while checks or
// a cleanup that are still owed run: no command runs in it, but a container of another user can
// still hold it, and one that a script or the worker started is in no text that ajx reads. The run folder is
// closed meanwhile, but not for a user that the trial plainly works as. closeArchived ends it.
// Only when a command names a container program or the run folder was closed all along
// (holdRunDir), or nobody else gets to the reports: else another user can hold the folder already.
func (r *Run) openArchived() {
	saved := util.S(r.archived()["workspace"])
	if saved == "" || saved == util.S(r.paths()["workspace"]) { // it is still where it was: see closeHome, or an ajx was killed while it moved it
		r.openHome()
		return
	}
	if util.Int(r.State["workspace_mode"], 0) == 0 || !strings.HasPrefix(saved, r.RunDir) || !isDir(saved) {
		return
	}
	other, _ := spec.OtherUser(r.Spec, r.Cell)
	_, more := util.Admits(filepath.Dir(r.RunDir))
	if other == "" && more && r.State["run_dir_mode"] == nil && !slices.ContainsFunc(append(util.Maps(r.Spec["verify"]), util.Maps(r.Spec["teardown"])...), func(cmd M) bool {
		return asksContainer.MatchString(util.S(cmd["run"]))
	}) {
		return
	}
	if other == "" && r.closeRunDir() != nil {
		return
	}
	r.openWorkspace(saved)
}

var asksContainer = regexp.MustCompile(`\b(docker|podman|nerdctl|devcontainer)\b`)

// closeArchived ends openArchived, also that of an ajx that was killed. A command can
// have opened the workspace itself (chmod -R a+rX .). owed: the run folder stays closed.
func (r *Run) closeArchived(owed bool) {
	if saved := util.S(r.archived()["workspace"]); r.State["workspace_mode"] != nil && strings.HasPrefix(saved, r.RunDir) {
		r.closeWorkspace(saved)
	}
	if mode := util.Int(r.State["run_dir_mode"], 0); mode != 0 && !owed && syscall.Chmod(r.RunDir, uint32(mode)&0o7777) == nil {
		delete(r.State, "run_dir_mode")
		_ = r.save()
	}
}

func (r *Run) dropWorkspaceLink() {
	home, moved := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if to, err := os.Readlink(home); err == nil && to == moved && r.ownedPath(home) {
		_ = os.Remove(home)
		r.dropWorkspaceParent()
	}
}

// notStarted: this [[teardown]] command waits for the person, and none was started in an earlier cleanup. Without the mark (an older ajx
// began the cleanup) nobody knows.
func (r *Run) notStarted(cmd M) bool {
	return r.State["cleanup_ran"] == false && cmd["exit_code"] == nil && strings.HasPrefix(util.S(cmd["stderr"]), "ajx did not run this command")
}

// worldChanged reports whether ajx may have ended or removed something since
// the worker stopped, that a check asked now would look for;
// cleaned: a [[teardown]] command was started too.
func (r *Run) worldChanged() (changed, cleaned bool) {
	left, known := r.State["worker_left_running"]
	if r.cleanupBegan() {
		ran, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
		cleaned = r.State["cleanup_ran"] == true || slices.ContainsFunc(util.Maps(ran), func(cmd M) bool { return !r.notStarted(cmd) })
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
	byHand := r.cleanedByHand || util.Truthy(util.Get(r.State, "teardown", "by_hand"))
	if !r.cleanupBegan() && !byHand {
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
	if len(ran) == 0 && r.State["cleanup_ran"] == true { // its record is lost
		return refuse("its [[teardown]] ran")
	}
	for _, cmd := range ran {
		if r.notStarted(cmd) {
			continue // the cleanup waits for the person
		}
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
	case byHand && (r.asksCommand(first) || r.addressChanged()): // a file is what it was
		return refuse("you cleaned up by hand")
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
