package runner

import (
	"errors"
	"fmt"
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

// workspaceHome moves an archived workspace back to its first path, for checks
// and a cleanup that are still owed: a tool can know what it made by that folder
// (docker compose names its project after it), and what the worker made can hold
// the path (the programs of a Python venv do). A link does not do: a tool that
// resolves it sees the saved folder. workspaceBack ends it.
//
// To another disk the files are copied, and the saved ones stay: the first path
// is often in a temporary folder, which a restart empties.
func (r *Run) workspaceHome() error {
	home, kept := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if r.isHere("workspace_first") && exists(home) { // it never went
		r.State["workspace_home"] = r.State["workspace_first"]
		delete(r.State, "workspace_first")
		return r.save()
	}
	if r.atHome() || home == "" || kept == "" || home == kept || !r.ownedPath(home) || !exists(kept) {
		return nil
	}
	r.dropWorkspaceLink()
	why := func(err error) error {
		return fmt.Errorf("the saved files cannot be put back to %s, where the attempt worked (%s)", home, pyMessage(err))
	}
	if isDir(home) && treeCovers(kept, home, true) { // what the archive could not remove
		if err := dropWhole(home); err != nil && !lexists(home) {
			r.Log(fmt.Sprintf("[%s] a second copy of files of the workspace could not be removed: %s", r.RunID, pyMessage(err)))
		}
	}
	if lexists(home) {
		foreign := ""
		if holdsForeign(home) {
			foreign = fmt.Sprintf(" (`%s` makes it yours)", r.takeBack(home))
		}
		return why(fmt.Errorf("something is there%s: when another ajx works there now, wait for it; else move it away, or delete it when you do not need it", foreign))
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return why(err)
	}
	r.State["workspace_home"] = resolvePath(r.RunDir)
	delete(r.State, "workspace_first")
	err := r.save()
	if err == nil && r.copied { // the first folder can want the path meanwhile, and its person clear it
		err = copyWhole(kept, home)
	} else if err == nil {
		r.homeCopied, err = moveWhole(kept, home)
	}
	if err != nil {
		delete(r.State, "workspace_home")
		_ = r.save()
		return why(err)
	}
	return nil
}

// atHome: the workspace of this run folder is at its first path.
func (r *Run) atHome() bool { return r.isHere("workspace_home") }

// isHere: the record is of this run folder. A copy of the folder has it too, and
// the files at the first path are not its own.
func (r *Run) isHere(record string) bool {
	of := util.S(r.State[record])
	return of != "" && (!r.copied || of == resolvePath(r.RunDir))
}

// workspaceBack moves the workspace into the run folder again, also after an
// ajx that was killed in between. Each folder appears whole and goes whole, so
// what is there says how far it came: ".back" is whole and the newest, and then
// what is at the first path.
//
// On another disk the first folder stays too while checks or a cleanup are owed
// ("workspace_first"): a container that mounts it would see nothing in a new one.
func (r *Run) workspaceBack() {
	owed := len(r.stillNeeded()) > 0
	if r.isHere("workspace_first") && !owed {
		r.State["workspace_home"] = r.State["workspace_first"]
	}
	if !owed || !r.isHere("workspace_first") {
		delete(r.State, "workspace_first")
	}
	if !r.atHome() {
		delete(r.State, "workspace_home")
		return
	}
	if r.awayFor != nil {
		return // told already
	}
	home, kept := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	back, old := kept+".back", kept+movedAway
	if !lexists(back) && exists(home) && !(treeCovers(kept, home, true) && treeCovers(home, kept, true)) {
		if _, err := moveWhole(home, back); err != nil {
			r.awayFor = err
			r.Log(fmt.Sprintf("[%s] the workspace could not be moved into the run folder again: %s. It is at %s; once that is put right, "+
				"`ajx run <trial> --runs %s` moves it", r.RunID, pyMessage(err), home, r.RunID))
			return
		}
	}
	var err error
	if lexists(back) {
		if lexists(kept) {
			old = aside(kept)
			err = renameOwnTree(kept, old)
		}
		if err == nil {
			err = renameOwnTree(back, kept)
		}
	}
	if err == nil && !lexists(kept) {
		return // neither is there now: a disk that is not mounted
	}
	if err == nil {
		if exists(home) && owed && !r.copied {
			r.State["workspace_first"] = r.State["workspace_home"]
		} else if exists(home) {
			err = dropWhole(home)
		}
		for _, rest := range []string{home + ".partial", home + movedAway, back + ".partial", old} {
			err = errors.Join(err, removeOwnTree(rest))
		}
	}
	if err != nil {
		r.Log(fmt.Sprintf("[%s] a second copy of files of the workspace could not be removed: %s", r.RunID, pyMessage(err)))
	}
	if !lexists(back) {
		delete(r.State, "workspace_home")
		_ = r.save()
	}
}

// moveWhole moves src to dst, which is not there. copied: src is still there, whole.
func moveWhole(src, dst string) (copied bool, err error) {
	copied, err = moveTree(src, dst)
	if errors.Is(err, os.ErrPermission) && unlockTree(src) {
		copied, err = moveTree(src, dst) // a file the worker itself closed to everybody
	}
	if err == nil && copied && !treeCovers(dst, src, true) {
		err = errors.Join(fmt.Errorf("%s changed while it was copied", src), removeOwnTree(dst))
	}
	return copied, err
}

// copyWhole copies src to dst, which is not there and only appears whole.
func copyWhole(src, dst string) error {
	partial := dst + ".partial"
	err := removeOwnTree(partial)
	if err == nil {
		err = copyTreeLinks(src, partial)
	}
	if err == nil {
		err = renameOwnTree(partial, dst)
	}
	if err != nil {
		_ = removeOwnTree(partial)
	}
	return err
}

const movedAway = ".moved"

// asksContainer: what a container has mounted of a folder that was copied since is the old one.
var asksContainer = regexp.MustCompile(`\b(docker|podman|nerdctl)\b`)

// aside is a free name beside path. Another user's files can hold the first one.
func aside(path string) string {
	if removeOwnTree(path+movedAway) == nil {
		return path + movedAway
	}
	return freeName(path + movedAway + "-")
}

// dropWhole removes a folder under another name, so that no part of it stands under its own.
func dropWhole(path string) error {
	gone := aside(path)
	if err := renameOwnTree(path, gone); err != nil {
		return err
	}
	return removeOwnTree(gone)
}

// dropWorkspaceLink removes the link that an older ajx put at the first path
// while it asked checks again, and left when it was killed.
func (r *Run) dropWorkspaceLink() {
	home, moved := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if to, err := os.Readlink(home); err == nil && to == moved && r.ownedPath(home) {
		_ = os.Remove(home)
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
