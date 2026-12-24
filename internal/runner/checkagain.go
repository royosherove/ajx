package runner

import (
	"fmt"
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

// workspaceAtHome gives an archived workspace its old path back, as a link,
// while owed checks and cleanup commands run: what the worker made can hold that
// path (the programs of a Python venv do). They run in the saved folder: a tool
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

// throughLink tells a command with compose in its text that it came to the saved
// folder by that link, as after a `cd` to it: docker compose names its project after
// $PWD. By the saved folder's own name it would find nothing, and say that all is well.
// The slash at the end: a tool that starts at a bare link sees nothing (find "$PWD").
// No other command gets it: a Go program, or a script that asks for its own folder,
// drops the slash and works on the link alone. tellOtherProject says what that leaves.
func (r *Run) throughLink(cmd M, ctx *plugin.Ctx) *plugin.Ctx {
	home := util.S(r.paths()["workspace"])
	if to, err := os.Readlink(home); err != nil || to != ctx.Workspace || !strings.Contains(util.S(cmd["run"]), "compose") || r.EnvironmentProfile != nil && util.S(r.EnvironmentProfile["backend"]) != "local" {
		return ctx
	}
	env, linked := ctx.CheckEnv, *ctx
	if len(env) == 0 {
		env = ctx.Env
	}
	linked.CheckEnv = util.MergeEnv(env, map[string]string{"PWD": home + "/"})
	return &linked
}

// tellOtherProject: a cleanup in the saved folder whose text does not say compose, where
// a compose file is. Behind a script or make it would look for another project.
func (r *Run) tellOtherProject(ctx *plugin.Ctx) {
	home := util.S(r.paths()["workspace"])
	hidden := slices.ContainsFunc(util.Maps(r.Spec["teardown"]), func(cmd M) bool { return !strings.Contains(util.S(cmd["run"]), "compose") })
	files, _ := os.ReadDir(ctx.Workspace)
	if home == "" || home == ctx.Workspace || !hidden || !slices.ContainsFunc(files, func(f os.DirEntry) bool { return composeFile.MatchString(f.Name()) }) {
		return
	}
	name := filepath.Base(home)
	r.Log(fmt.Sprintf("[%s] NOTE this cleanup runs in the saved folder. If a script or make in it starts docker compose, that looks for a project "+
		"named workspace, finds nothing and says that all is well. Unless its file gives a name, this attempt's project is %s: "+
		"look with `docker compose -p %s ps -a`, and remove it with `docker compose -p %s down`", r.RunID, name, name, name))
}

var composeFile = regexp.MustCompile(`compose.*\.ya?ml$`)

var execsInContainer = regexp.MustCompile(`\b(docker|podman|nerdctl)([\s-]compose)?(\s+-\S+(\s+[^-\s]\S*)?)*\s+exec\s`)

// mountGone: a check that looks into a container, after the archive took the
// workspace to another disk: what the container has mounted is the first folder,
// and that is removed. (On one disk it is the saved folder, by another name.)
func (r *Run) mountGone(check M, ctx *plugin.Ctx) bool {
	home := util.S(r.paths()["workspace"])
	if home == "" || home == ctx.Workspace || !execsInContainer.MatchString(util.S(check["run"])) {
		return false
	}
	was, err := os.Stat(filepath.Dir(home))
	is, err2 := os.Stat(ctx.Workspace)
	return err == nil && err2 == nil && was.Sys().(*syscall.Stat_t).Dev != is.Sys().(*syscall.Stat_t).Dev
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
	var st syscall.Stat_t // the setgid bit is part of the mode
	if syscall.Lstat(path, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR || st.Mode&0o077 == 0 || !r.closesSaved() {
		return
	}
	r.State["workspace_mode"] = int64(st.Mode & 0o7777)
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

// openArchived gives the workspace the modes of the starting files again while checks or
// a cleanup that are still owed run in it, when another user needs them there: one in a
// container that a command starts, or one that the trial plainly works as. For a container
// the run folder is closed meanwhile. closeArchived ends it.
// shortcut: only the text of the commands is read, not a script that they start.
func (r *Run) openArchived() {
	saved := util.S(r.archived()["workspace"])
	if saved == "" { // an ajx was killed while it moved it: it is still in its closed folder
		r.openWorkspace(util.S(r.paths()["workspace"]))
		return
	}
	if util.Int(r.State["workspace_mode"], 0) == 0 || !strings.HasPrefix(saved, r.RunDir) || !isDir(saved) {
		return
	}
	other, _ := spec.OtherUser(r.Spec, r.Cell)
	if other == "" && !slices.ContainsFunc(append(util.Maps(r.Spec["verify"]), util.Maps(r.Spec["teardown"])...), func(cmd M) bool {
		return asksContainer.MatchString(util.S(cmd["run"]))
	}) {
		return
	}
	var st syscall.Stat_t
	if syscall.Stat(r.RunDir, &st) != nil {
		return
	}
	if r.State["run_dir_mode"] == nil {
		r.State["run_dir_mode"] = int64(st.Mode & 0o7777)
		if r.save() != nil { // first: a cut in between must not lose it
			delete(r.State, "run_dir_mode")
			return
		}
	}
	if other == "" && syscall.Chmod(r.RunDir, uint32(st.Mode)&0o7700) != nil {
		return
	}
	r.openWorkspace(saved)
}

var asksContainer = regexp.MustCompile(`\b(docker|podman|nerdctl|devcontainer)\b`)

// closeArchived ends openArchived, also that of an ajx that was killed. A command can
// have opened the workspace itself (chmod -R a+rX .).
func (r *Run) closeArchived() {
	if saved := util.S(r.archived()["workspace"]); r.State["workspace_mode"] != nil && strings.HasPrefix(saved, r.RunDir) {
		first := r.State["workspace_mode"]
		r.closeWorkspace(saved)
		r.State["workspace_mode"] = first
	}
	if mode := util.Int(r.State["run_dir_mode"], 0); mode != 0 && syscall.Chmod(r.RunDir, uint32(mode)&0o7777) == nil {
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
