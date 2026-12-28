package runner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The archive puts the workspace into the reports, as <run folder>/workspace. That
// folder has another name than the first one, and it lies in the person's project:
// docker compose, npm, cargo and others take their project from the name of the folder
// or from the folders above it, and would work on the person's own things. So no
// command of a trial runs there. A check or a cleanup that is still owed runs at the
// first place of the workspace, when the person has put the files back there: ajx
// names the command, and moves, copies and removes nothing itself. (Python: first_place.py.)

// savedApart: the workspace is in the reports, and not where the worker had it.
func (r *Run) savedApart() bool {
	saved := util.S(r.archived()["workspace"])
	return saved != "" && saved != util.S(r.paths()["workspace"])
}

// TheirFolder: the worker's files are in the reports, and what is at their first place is not
// the original that ajx could not remove then ("workspace_left"). So the person made it, or
// ajx cannot tell, and no command of ajx takes, changes or removes it.
func TheirFolder(state M) bool {
	home, saved := util.S(util.Get(state, "paths", "workspace")), util.S(util.Get(state, "archived", "workspace"))
	if st, err := os.Lstat(home); saved == "" || saved == home || err != nil || !st.IsDir() {
		return false
	}
	dev, ino := util.FileID(home)
	left := util.Map(state["workspace_left"])
	return ino == "" || left["ino"] != ino || left["dev"] != dev
}

// around is what of the person's the first place of the workspace lies in. No new attempt
// starts below what stops there (spec.RootInside), and no command of one that an older ajx
// made. One of this ajx was asked before it began: there only a compose file that came later
// counts.
func (r *Run) around() spec.Place {
	home := util.S(r.paths()["workspace"])
	if r.copied || home == "" {
		return spec.Place{}
	}
	return spec.PlaceInside(r.Spec, r.Cell, home, util.S(r.archived()["workspace"]), r.State["root_asked"] == true)
}

func (r *Run) inProject() string { return r.around().Project() }

// asksCommand: a check of these runs a command of the trial (or a plugin, which can).
// first: the recorded checks, where one with a verdict is not asked again.
func (r *Run) asksCommand(first []M) bool {
	return slices.ContainsFunc(r.stillAsked(first), r.startsCommand)
}

func (r *Run) startsCommand(check M) bool {
	return check["type"] != "file_exists" && check["type"] != "http" && !r.needsReleased(check)
}

func (r *Run) stillAsked(first []M) (checks []M) {
	for i, check := range util.Maps(r.Spec["verify"]) {
		if len(first) == 0 || noVerdict(first[i]) || util.Truthy(first[i]["left_running"]) {
			checks = append(checks, check)
		}
	}
	return checks
}

// confirmed: the cleanup is confirmed, the trial has no command that this attempt never ran, and
// no preflight has made something since (of_earlier).
func (r *Run) confirmed() bool {
	done := util.MapOr(r.State["teardown"])
	byHand := util.Strings(done["by_hand_for"])
	return done["status"] == "ok" && done["of_earlier"] != true && r.allRan(slices.DeleteFunc(slices.Clone(util.Maps(r.Spec["teardown"])), func(cmd M) bool {
		return slices.ContainsFunc(byHand, func(run string) bool { return spec.AsToday(r.Spec, run) == cmd["run"] })
	}))
}

// cleansWithCommand: a teardown now runs a command on this machine.
func (r *Run) cleansWithCommand() bool {
	return !r.cleanedByHand && !r.teardownSettled() && !r.nothingStarted() && !r.asksDockerOnly(util.Maps(r.Spec["teardown"])) &&
		slices.ContainsFunc(util.Maps(r.Spec["teardown"]), func(cmd M) bool {
			return !r.commandGone(cmd) && (r.EnvironmentProfile == nil || util.S(r.EnvironmentProfile["backend"]) == "local" || util.S(cmd["location"]) != "environment")
		})
}

// commandGone: the teardown command ran inside an environment that is gone. One that only waits
// for its teardown is there; and in the person's project the cleanup is theirs in any case.
func (r *Run) commandGone(cmd M) bool {
	return r.needsReleased(cmd) && cleanupConfirmed(r.State) && r.inProject() == ""
}

// byHandWay is the command with which the person says that the cleanup is done.
func (r *Run) byHandWay() string {
	return spec.NameOutput(r.Spec, "`ajx run <trial> --runs "+r.RunID+" --stages "+cleanupStages(r.State)+" --cleaned-by-hand`")
}

// LeftToPerson is the way on for the owed cleanup of an attempt whose folder lies in the
// person's project, as it follows "cleanup not confirmed"; "" for every other attempt.
func LeftToPerson(sp M, id string) string {
	plan, _ := spec.RunPlan(sp, nil)
	if r := attemptOf(sp, plan, id); r != nil && r.inProject() != "" && r.cleansWithCommand() {
		return ". Its folder lies inside " + r.inProject() + ", where ajx starts no cleanup." + orByHand(r.move(), r.byHandWay())
	}
	return ""
}

// BeforeCleanup is the step that comes before the named cleanup of an attempt, which is refused
// until then; "" when it runs at once.
func BeforeCleanup(sp M, id string) string {
	plan, _ := spec.RunPlan(sp, nil)
	r := attemptOf(sp, append(plan, Unplanned(sp, util.S(util.Get(sp, "trial", "output_dir")))...), id)
	if r == nil {
		return ""
	}
	stages := strings.Split(cleanupStages(r.State), ",")
	why := r.mustPutBack(stages)
	if err := r.valuesProblem(stages); err != nil { // refused first
		why = err.Error()
	}
	return strings.Replace(why, "its cleanup was not run", "its cleanup does not run now", 1)
}

// attemptOf is an attempt of this plan, to look at only; nil when it is not in it or cannot be read.
func attemptOf(sp M, plan []spec.PlanItem, id string) *Run {
	for _, it := range plan {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == id {
			if r, err := loadRun(sp, it.Cell, it.Rep, func(string) {}, true); err == nil {
				return r
			}
		}
	}
	return nil
}

// owed says what these stages (none: a plain run) would run with commands of the trial, of an
// attempt whose files are in the reports.
func (r *Run) owed(stages []string) (asks, cleans bool) {
	apart, project := r.savedApart(), r.inProject()
	if !apart && project == "" || slices.ContainsFunc(NotRedoable, func(s string) bool { return util.Contains(stages, s) && isTerminal(r.Status(s)) }) {
		return false, false // such stages pass over a finished attempt
	}
	cleans = r.teardownRuns(stages) && r.cleansWithCommand() && !(r.confirmed() && (project != "" || !r.atFirstPlace()))
	first, _ := r.checkAgain()
	asks = r.checksRun(stages) && r.checksRefused() == "" && r.asksCommand(first) && util.S(util.Get(r.State, "execute", "runner_problem")) == "" && exists(util.OrStr(util.S(r.archived()["workspace"]), util.S(r.paths()["workspace"])))
	return asks, cleans
}

// move is the first way on, when nothing but files that can be moved stops the commands.
func (r *Run) move() string {
	if files := r.around().Movable(); files != "" {
		return " Move " + files + " away and run the same command again."
	}
	return ""
}

// orByHand adds the last way on, for an owed cleanup, to the other ones.
func orByHand(ways, byHand string) string {
	if byHand == "" {
		return ways
	}
	if ways != "" {
		return ways + " Or remove yourself what the task made, and say so (no teardown runs then): " + byHand
	}
	return " Remove yourself what the task made, and say so (no teardown runs then): " + byHand
}

// putBack says why these stages (none: a plain run) must wait until the person has put the
// files of the workspace back at their first place, and with which command; "": they need not.
// asks, cleans: the checks wait, the cleanup waits.
func (r *Run) putBack(stages []string) (text string, asks, cleans bool) {
	asks, cleans = r.owed(stages)
	if !cleans && !asks {
		return "", false, false
	}
	saved, home := util.S(r.archived()["workspace"]), util.S(r.paths()["workspace"])
	project, files := r.inProject(), r.around().Files()
	if !r.copied && project == "" && r.atFirstPlace() {
		return "", false, false
	}
	what := "its checks were not asked"
	if cleans && asks {
		what = "its checks were not asked and its cleanup was not run"
	} else if cleans {
		what = "its cleanup was not run"
	}
	why := r.RunID + ": " + what + ". The worker's files are in the reports now (" + saved + "), and a command that runs there can reach your own " +
		"things: the folder has another name, and tools like docker compose or npm look in the folders above it. "
	byHand, verdict := "", ""
	if asks {
		verdict = " For a verdict elsewhere use a new output_dir and another workspace_root."
	}
	if cleans {
		byHand = r.byHandWay()
	}
	if !r.savedApart() {
		return r.RunID + ": " + what + ". The attempt has its folder (" + home + ") inside " + project + ", where a command can reach your own things: " +
			"tools like docker compose or npm look in the folders above it. So ajx runs none there." + orByHand(r.move()+verdict, byHand), asks, cleans
	}
	if r.copied {
		return why + "This is a copy, and the first place of the files belongs to the folder it was copied from: ask there, or use a new " +
			"output_dir. Only if this folder took its place: set \"place\" to \"here\" in " + r.StatePath + " and run again", asks, cleans
	}
	if home == "" || filepath.Dir(home) == home {
		return why + "Their first place is not on record, so ajx cannot name it." + orByHand(" For a verdict use a new output_dir.", byHand), asks, cleans
	}
	if project != "" {
		return why + "Their first place (" + home + ") is inside " + project + ", so a command there can reach them too, and ajx runs none." +
			orByHand(r.move()+verdict, byHand), asks, cleans
	}
	if r.anothers(home) {
		return why + "The folder at their first place (" + home + ") belongs to another user of this machine, or a container gave it away, so ajx runs nothing there." +
			orByHand(" When its owner or root has removed it, run the same command again: ajx then names the command that puts the files back. "+
				"If the folder is yours, `sudo chown "+r.person()+" "+util.ShellQuote(home)+"` gives it back to you."+verdict, byHand), asks, cleans
	}
	if files != "" {
		why += "Look first: their first place is inside " + files + ". When a project of yours is among them, a command there can reach it too. "
	}
	return why + r.notUsed(home, saved) + "Put them back at their first place with this command, then try again:\n  " + backCommand(saved, home, util.S(r.paths()["workspace_parent"])) + "\n" +
		orByHand("ajx works there then, and leaves that folder to you.", byHand), asks, cleans
}

// notUsed says why a folder at the first place does not do, and what the command does with it.
func (r *Run) notUsed(home, saved string) string {
	if st, err := os.Lstat(home); err != nil || !st.IsDir() {
		return ""
	}
	why := lacks(home, saved) + " is missing there, or is not as it was saved (a copy that was cut looks the same; a change of yours counts after the first try there)"
	if _, ino := util.FileID(home); util.Get(r.State, "first_place", "ino") == ino {
		why = "it has fewer files than the last command left there"
	}
	return "The folder that is there now is not used: " + why + ". The command renames it to " + freeName(home+".old-") + ", with all that is in it. "
}

// backCommand puts the files back, closed to other users of the machine from the first moment to
// the last. It never writes into a folder that is there: another user can have made it. parent:
// the folder of ajx that keeps others out, "" when there is none (see makeWorkspaceParent).
func backCommand(saved, home, parent string) string {
	quote, first := util.ShellQuote, ""
	if st, err := os.Lstat(home); err == nil && st.Mode()&os.ModeSymlink != 0 { // by an older ajx that was killed
		first = "rm " + quote(home) + " && "
	} else if err == nil {
		first = "mv " + quote(home) + " " + quote(freeName(home+".old-")) + " && "
	}
	above := ""
	for dir := filepath.Dir(home); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		mode := "755"
		if dir == parent {
			if mode = "700"; util.CallersFolder(dir) {
				break
			}
		} else if exists(dir) {
			break
		}
		above = "mkdir -m " + mode + " " + quote(dir) + " && " + above
	}
	first += above + "mkdir -m 700 " + quote(home)
	st, err := os.Stat(saved)
	if err != nil || !st.IsDir() {
		return first
	}
	sudo := ""
	_ = filepath.WalkDir(saved, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			var file *os.File
			if file, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0); err == nil {
				_ = file.Close()
			}
		}
		if err != nil { // a container's user made it
			sudo = "sudo "
			return filepath.SkipAll
		}
		return nil
	})
	around, err := os.Stat(parent)
	if parent == "" || err == nil && around.Mode().Perm()&0o007 != 0 { // "cp -a saved/." would give its mode and group to the new folder
		return first + " && " + sudo + "find " + quote(saved) + ` -mindepth 1 -maxdepth 1 -exec sh -c 'cp -a "$@" "$0"' ` + quote(home) + "/ {} +"
	}
	return first + " && " + sudo + "cp -a " + quote(saved) + "/. " + quote(home) + "/"
}

// atFirstPlace: a real folder is there that holds all that the reports have of the
// workspace. Once it was used, it is known by its inode, and must not have fewer files
// than the last command left (a cleaner of temporary folders takes old ones).
func (r *Run) atFirstPlace() bool {
	home := util.S(r.paths()["workspace"])
	if st, err := os.Lstat(home); err != nil || !st.IsDir() {
		return false
	}
	known := util.Map(r.State["first_place"])
	if dev, ino := util.FileID(home); ino != "" && known["ino"] == ino && known["dev"] == dev {
		return known["entries"] == nil || entries(home) >= util.Int(known["entries"], 0)
	}
	saved := util.S(r.archived()["workspace"])
	return !r.anothers(home) && (!exists(saved) || lacks(home, saved) == "")
}

// anothers: the folder at the first place is another user's. A closed folder of ajx around it lets
// nobody do that. The original, and a folder where commands ran, can have been given away by a
// container (chown): these are known by their inode.
func (r *Run) anothers(home string) bool {
	st, err := os.Lstat(home)
	if err != nil || !st.IsDir() || util.S(r.paths()["workspace_parent"]) != "" {
		return false
	}
	own, _ := st.Sys().(*syscall.Stat_t)
	if own == nil || util.Contains([]string{"0", r.person(), ownerOf(r.RunDir)}, fmt.Sprint(own.Uid)) || !TheirFolder(r.State) {
		return false
	}
	dev, ino := util.FileID(home)
	known := util.Map(r.State["first_place"])
	return known["ino"] != ino || known["dev"] != dev
}

// person is the user number of the person, also when ajx runs with sudo.
func (r *Run) person() string {
	if os.Geteuid() != 0 {
		return fmt.Sprint(os.Geteuid())
	}
	return util.OrStr(os.Getenv("SUDO_UID"), ownerOf(r.RunDir))
}

func ownerOf(folder string) string {
	var st syscall.Stat_t
	if syscall.Stat(folder, &st) != nil {
		return ""
	}
	return fmt.Sprint(st.Uid)
}

func entries(folder string) (n int) {
	_ = filepath.WalkDir(folder, func(_ string, _ fs.DirEntry, err error) error {
		if err == nil { // else it is the second call for a folder that cannot be listed
			n++
		}
		return nil
	})
	return n
}

// lacks is the first name under old that is not under src as the same kind of thing and as
// large; "": all are. What the person may not list is taken as copied: cp says when it was not.
func lacks(src, old string) string {
	st, err := os.Lstat(old)
	if err != nil {
		return src
	}
	in, err := os.Lstat(src)
	if err != nil && holdsNothing(st) {
		return ""
	}
	if err != nil || in.Mode().Type() != st.Mode().Type() || st.Mode().IsRegular() && in.Size() != st.Size() {
		return src
	}
	if !st.IsDir() {
		return ""
	}
	files, _ := os.ReadDir(old)
	for _, f := range files {
		if name := lacks(filepath.Join(src, f.Name()), filepath.Join(old, f.Name())); name != "" {
			return name
		}
	}
	return ""
}

// mustPutBack is putBack for stages that stop here: those that were asked for by name and need
// a command of the trial. A plain run does what needs none, and so does a cleanup by hand.
func (r *Run) mustPutBack(stages []string) string {
	why, asks, cleans := r.putBack(stages)
	if len(stages) == 0 || !cleans && !(asks && util.Contains(stages, "verify")) {
		return ""
	}
	return why
}

// useFirstPlace lets this run work in the folder that was put back. From then on it is the
// person's: no archive, of an older ajx either, takes it for the original and removes it.
// A plain run does what needs no command of the trial, and says at its end what waits.
func (r *Run) useFirstPlace(stages []string) error {
	if why := r.mustPutBack(stages); why != "" {
		return spec.Errorf("%s", why)
	}
	if why, asks, cleans := r.putBack(stages); why != "" {
		r.waits, r.waiting = why, map[string]bool{"verify": asks, "teardown": cleans}
		return nil
	}
	if asks, cleans := r.owed(stages); !asks && !cleans {
		return nil
	}
	home := util.S(r.paths()["workspace"])
	if err := r.makeWorkspaceParent(); err != nil {
		return err
	}
	owned := util.Strings(r.State["owned_paths"])
	if r.State["owned_paths"] == nil {
		for _, path := range r.paths() {
			owned = append(owned, util.S(path))
		}
		slices.Sort(owned)
	}
	r.State["owned_paths"] = anyList(without(owned, home))
	if err := r.openFirstPlace(home); err != nil {
		return err
	}
	r.firstPlace = home
	return r.save()
}

// openFirstPlace: a container of another user can need the folder open, as the first time. Without
// a closed folder around it that ends with closeHome, and where others can get to it ajx opens nothing.
func (r *Run) openFirstPlace(home string) error {
	was, saved := syscall.Stat_t{}, syscall.Stat_t{}
	if syscall.Stat(home, &was) != nil {
		return nil
	}
	_, more := util.Admits(filepath.Dir(home))
	if util.S(r.paths()["workspace_parent"]) == "" {
		r.State["first_place_mode"] = int64(was.Mode & 0o7777)
		if err := r.save(); err != nil || more {
			return err
		}
	}
	_ = syscall.Stat(util.S(r.archived()["workspace"]), &saved)
	_ = syscall.Chmod(home, uint32(was.Mode)&0o7777|uint32(util.Int(r.State["workspace_mode"], int(saved.Mode)))&0o7777)
	return nil
}

// inFirstPlace notes what the commands of a stage leave in the folder that was put back.
func (r *Run) inFirstPlace() (ended func()) {
	if r.firstPlace == "" {
		return func() {}
	}
	dev, ino := util.FileID(r.firstPlace)
	r.State["first_place"] = M{"dev": dev, "ino": ino} // no number: it can be cut
	delete(r.State, "workspace_left")                  // also when it is the original: it is the person's now
	_ = r.save()
	return func() {
		if isDir(r.firstPlace) {
			r.State["first_place"] = M{"dev": dev, "ino": ino, "entries": entries(r.firstPlace)}
		}
		_ = r.save()
		r.Log(fmt.Sprintf("[%s] the commands ran in %s, and what they wrote is there. ajx leaves that folder to you: delete it when you need it no more",
			r.RunID, r.firstPlace))
	}
}

// neverInReports is the last guard: a stage that would run a command of the trial in the
// reports, or in the person's project.
func (r *Run) neverInReports(commands bool) error {
	if commands && (r.firstPlace == "" && r.savedApart() || r.inProject() != "") {
		if why, _, _ := r.putBack([]string{"verify", "teardown"}); why != "" {
			return spec.Errorf("%s", why)
		}
		return runtimeErr("no command of the trial runs there; run the same command again")
	}
	return nil
}
