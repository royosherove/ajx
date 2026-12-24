package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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

// workspaceHome moves an archived workspace back to its first path, for checks
// and a cleanup that are still owed: a tool can know what it made by that folder
// (docker compose names its project after it), and what the worker made can hold
// the path (the programs of a Python venv do). A link does not do: a tool that
// resolves it sees the saved folder. workspaceBack ends it.
//
// A saved copy stays meanwhile, on the same disk one of hard links: the first path
// is often in a temporary folder, which a restart empties.
func (r *Run) workspaceHome() error {
	home, kept := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	if r.atHome() || home == "" || kept == "" || home == kept || !r.ownedPath(home) || !exists(kept) {
		return nil
	}
	r.dropWorkspaceLink()
	why := func(err error) error {
		return fmt.Errorf("the saved files cannot be put back to %s, where the attempt worked (%s)", home, pyMessage(err))
	}
	if r.leftBehind && isDir(home) && treeCovers(kept, home, true) {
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
	if err := r.makeWorkspaceParent(); err != nil {
		return why(err)
	}
	r.State["workspace_home"] = resolvePath(r.RunDir)
	err := r.save()
	if err == nil && r.copied { // the first folder can want the path meanwhile, and its person clear it
		err = copyWhole(kept, home)
	} else if err == nil {
		links := kept + ".partial"
		if removeOwnTree(links) == nil {
			linkTree(kept, links)
		}
		if r.homeCopied, err = moveWhole(kept, home); err == nil && !lexists(kept) && lexists(links) {
			_ = renameOwnTree(links, kept)
		} else {
			_ = removeOwnTree(links)
		}
	}
	if err != nil {
		delete(r.State, "workspace_home")
		_ = r.save()
		return why(err)
	}
	r.openWorkspace(home)
	r.keptMarks = treeMarks(kept)
	return nil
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

// closeWorkspace closes the folder of a workspace that goes into the reports,
// where no closed folder is above it. openWorkspace gives it its mode back.
func (r *Run) closeWorkspace(path string) {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 == 0 {
		return
	}
	if _, more := util.Admits(filepath.Dir(r.RunDir)); !more { // the output folder itself says who gets in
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

// atHome: the workspace of this run folder is at its first path. A copy of the
// folder has the same record, and the files there are not its own.
func (r *Run) atHome() bool {
	of := util.S(r.State["workspace_home"])
	return of != "" && (!r.copied || of == resolvePath(r.RunDir))
}

// workspaceBack moves the workspace into the run folder again, also after an
// ajx that was killed in between. Each folder appears whole and goes whole, so
// what is there says how far it came: ".back" is whole and the newest, and then
// what is at the first path.
//
// Between the two the person can have changed files in either, and somebody can
// have emptied a temporary folder. So no copy goes that holds something which the
// one that stays lacks, unless it is as ajx left it: it is kept beside.
func (r *Run) workspaceBack() {
	if !r.atHome() {
		delete(r.State, "workspace_home")
		return
	}
	if r.awayFor != nil {
		return // told already
	}
	home, kept := util.S(r.paths()["workspace"]), util.S(r.archived()["workspace"])
	back, old := kept+".back", kept+movedAway
	beside := func(path string) error {
		name := freeName(kept + ".previous-")
		err := renameOwnTree(path, name)
		if err == nil {
			r.State["archive_kept"] = append(util.List(r.State["archive_kept"]), name)
			r.Log(fmt.Sprintf("[%s] files of the workspace were changed or removed while it was at %s; the other copy is kept as %s", r.RunID, home, name))
		}
		return err
	}
	if lexists(back) && exists(home) && !treeCovers(back, home, true) { // changed since a move that was cut
		if err := beside(back); err != nil {
			r.Log(fmt.Sprintf("[%s] the workspace is still at %s: %s", r.RunID, home, pyMessage(err)))
			r.awayFor = err
			return
		}
	}
	same := r.homeCopied && treeCovers(kept, home, true) && treeCovers(home, kept, true) // on one disk the folder itself comes back: a container can have it mounted
	if !lexists(back) && exists(home) && !same {
		r.closeWorkspace(home)
		if _, err := moveWhole(home, back); err != nil {
			r.openWorkspace(home)
			r.awayFor = err
			r.Log(fmt.Sprintf("[%s] the workspace could not be moved into the run folder again: %s. It is at %s; once that is put right, "+
				"`ajx run <trial> --runs %s` moves it", r.RunID, pyMessage(err), home, r.RunID))
			return
		}
	}
	var err error
	if lexists(back) {
		if lexists(kept) {
			if untouched(kept, r.keptMarks, back) {
				old = aside(kept)
				err = renameOwnTree(kept, old)
			} else {
				err = beside(kept)
			}
		}
		if err == nil {
			err = renameOwnTree(back, kept)
			r.closeWorkspace(kept)
		}
	}
	if err == nil && !lexists(kept) {
		return // neither is there now: a disk that is not mounted
	}
	if err == nil {
		if exists(home) {
			err = dropWhole(home)
		}
		for _, rest := range []string{home + ".partial", home + movedAway, kept + ".partial", back + ".partial", old} {
			err = errors.Join(err, removeOwnTree(rest))
		}
		r.dropWorkspaceParent()
	}
	if err != nil {
		r.Log(fmt.Sprintf("[%s] a second copy of files of the workspace could not be removed: %s", r.RunID, pyMessage(err)))
	}
	if !lexists(back) {
		delete(r.State, "workspace_home")
		r.keptMarks = nil
		_ = r.save()
	}
}

// linkTree makes dst a copy of src of hard links. What cannot be linked is left
// out: src stays the one that counts.
func linkTree(src, dst string) {
	modes := map[string]fs.FileMode{}
	_ = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, path)
		to := filepath.Join(dst, rel)
		if d == nil || err != nil {
			return nil
		}
		if d.IsDir() {
			if info, err := d.Info(); err == nil {
				modes[to] = info.Mode().Perm()
			}
			return os.Mkdir(to, 0o700)
		}
		if target, err := os.Readlink(path); err == nil {
			_ = os.Symlink(target, to)
		} else {
			_ = os.Link(path, to)
		}
		return nil
	})
	for path, mode := range modes {
		_ = os.Chmod(path, mode)
	}
}

// treeMarks tells of each file below root what a change of it would change.
func treeMarks(root string) map[string]string {
	marks := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				target, _ := os.Readlink(path)
				marks[path] = fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano(), target)
			}
		}
		return nil
	})
	return marks
}

// untouched: each file below root is as marks has it, or newer holds it too.
func untouched(root string, marks map[string]string, newer string) bool {
	if marks == nil {
		return treeCovers(newer, root, true)
	}
	for path, mark := range treeMarks(root) {
		if marks[path] != mark && !treeCovers(newer+strings.TrimPrefix(path, root), path, true) {
			return false
		}
	}
	return true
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

// asksContainer: a container has the first folder mounted, not its copy.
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
