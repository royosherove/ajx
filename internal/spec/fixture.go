package spec

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// The fixture copy. task.fixture_dir is copied into every fresh workspace, and
// a trial may live inside its own fixture (`ajx init trials/x --fixture .`).
// The folders ajx itself writes are then inside the fixture too, and a copy
// that took them along would hold every earlier attempt, grow with each run
// and show one attempt the reports of another. So the copy leaves ajx's own
// folders out, and refuses the two layouts that cannot be copied at all: a
// fixture that is one of ajx's folders, and a link that leads back to a folder
// that holds it.
//
// ajx's own folders are: this trial's output folder, workspace root and temp
// folder; the ajx-reports folder beside trial.toml; any folder named
// .ajx-console (a console's state, with its page key) or .ajx-workspaces (the
// workspaces of a console demo); and any output folder
// of a trial that is itself inside the fixture (another trial of the same
// repo, an earlier `ajx ci --output`), known by its matrix-plan.json. Folders
// named __pycache__ are left out too: Python rebuilds them, and it writes them
// beside a trial's plugins and checks while a run is going. Only what git tracks
// in them is brought afterwards (trackedCaches), and does not count in the plan id.
//
// The plan id (console.PlanInfo) covers what is copied, by this same rule.

// inside reports whether path is dir or below it. Both are resolved paths.
func inside(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// ownFolders are the folders ajx writes for this trial, resolved: the output
// folder, the default report folder and the console's state folder beside the
// trial file, the workspace root and the temp folder.
func ownFolders(sp M) (output, reports, console, workspaces, temp string) {
	output = Resolve(util.S(util.Get(sp, "trial", "output_dir")))
	base := filepath.Dir(util.S(sp["path"]))
	reports, console = Resolve(filepath.Join(base, "ajx-reports")), Resolve(filepath.Join(base, ".ajx-console"))
	workspaces = Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	return output, reports, console, workspaces, Resolve(os.TempDir())
}

// consoleState is the name of a console's state folder (console.StateDirName).
const consoleState = ".ajx-console"

// demoWorkspaces is the name of a console demo's workspace root (console.CopyDemo).
const demoWorkspaces = ".ajx-workspaces"

// pythonCache is the name of the folders Python keeps compiled files in.
const pythonCache = "__pycache__"

// outputOfTrialIn reports whether dir is the output folder of a trial whose
// trial.toml is inside the fixture: ajx's own reports, not the person's files.
// An output folder kept as data (its trial is elsewhere) is the person's.
func outputOfTrialIn(dir, fixture string) bool {
	path := filepath.Join(dir, "matrix-plan.json")
	// ajx writes a small regular file; a pipe or a huge file of that name is not one of its plans.
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() > maxPlanBytes {
		return false
	}
	plan, err := util.ReadJSON(path, nil)
	if err != nil {
		return false
	}
	trial := util.S(util.Get(util.Map(plan), "trial_file"))
	return filepath.IsAbs(trial) && inside(Resolve(trial), fixture) // ajx records the full path
}

const maxPlanBytes = 16 << 20

// ownAbove reports whether a link's target is inside a console's state folder,
// a demo's workspaces or inside the output folder of a trial in the fixture. The walk itself never
// enters those; only a link can lead into the middle of one. The folders that
// hold the fixture do not count: a fixture inside such a folder is the
// person's choice.
func ownAbove(real, fixture string) bool {
	for dir := filepath.Dir(real); dir != filepath.Dir(dir) && !inside(fixture, dir); dir = filepath.Dir(dir) {
		if name := filepath.Base(dir); name == consoleState || name == demoWorkspaces || outputOfTrialIn(dir, fixture) {
			return true
		}
	}
	return false
}

// FixtureProblem names the setting to change when task.fixture_dir is itself
// the trial's output folder or workspace root; "" when the trial has no such
// fault. It reads no folder and depends on the trial file alone, so every
// command can ask.
func FixtureProblem(sp M) string {
	return fixtureProblem(sp, false)
}

// FixtureCopyProblem is FixtureProblem for a command that copies the fixture:
// the temp folder of this process counts too.
func FixtureCopyProblem(sp M) string {
	return fixtureProblem(sp, true)
}

func fixtureProblem(sp M, copying bool) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	fixture = Resolve(fixture)
	output, _, _, workspaces, temp := ownFolders(sp)
	if !copying {
		temp = ""
	}
	switch fixture {
	case output:
		return "task.fixture_dir and trial.output_dir are the same folder (" + fixture + "): reports would be written " +
			"into the files every workspace starts from; set trial.output_dir to another folder"
	case workspaces:
		return "task.fixture_dir and trial.workspace_root are the same folder (" + fixture + "): workspaces would be " +
			"made inside the files they are copied from; set trial.workspace_root to another folder"
	case temp:
		return "task.fixture_dir is the temp folder (" + fixture + "): ajx keeps its own temporary files there; " +
			"set TMPDIR to another folder, or task.fixture_dir to a folder inside it"
	}
	return ""
}

// fixtureRule is the one rule for what a copy of the resolved fixture leaves
// out: ajx's own folders when they are inside the fixture or a link in it
// leads to them or into them, Python's caches, Nx's record of the daemon that
// runs for the person (nx in the copy would ask that one, and `nx reset` end
// it), what Mill builds (its notes name the person's folder in full, and a build in the copy would
// remove the classes there), Gradle's configuration cache (gradleCache), the links that Bazel makes, and dst, the copy's own target.
// leftOut takes the resolved path of a folder or of a link's target; leaveOut
// takes a folder or link as the copy meets it.
func fixtureRule(sp M, fixture, dst string) (leftOut, leaveOut func(path string) bool) {
	output, reports, console, workspaces, temp := ownFolders(sp)
	var own, shared []string
	for _, dir := range []string{output, reports, console} {
		// A fixture inside one of these (an archived workspace used as the next
		// starting point) is the person's choice and is copied whole.
		if !inside(fixture, dir) {
			own = append(own, dir)
		}
	}
	for _, dir := range []string{workspaces, temp} {
		// Shared folders: left out whole only where the fixture holds them. A
		// link to one of them is left out; a link to the person's folder in
		// one of them (/tmp/data) is followed.
		if inside(dir, fixture) {
			own = append(own, dir)
		} else {
			shared = append(shared, dir)
		}
	}
	if dst != "" {
		own = append(own, Resolve(dst))
	}
	if copies := KeptHome(); copies != "" && !inside(fixture, copies) { // what ajx keeps of the person's files
		own = append(own, copies)
	}
	leftOut = func(real string) bool {
		for _, dir := range own {
			if inside(real, dir) {
				return true
			}
		}
		for _, dir := range shared {
			if real == dir {
				return true
			}
		}
		name := filepath.Base(real)
		return name == consoleState || name == demoWorkspaces || name == pythonCache ||
			name == "d" && isFile(filepath.Join(real, "server-process.json")) || millOutput(real) || gradleCache(real) && !tracked(real) || outputOfTrialIn(real, fixture)
	}
	return leftOut, func(path string) bool {
		if bazelLink(path) || linkedCache(path) || special(path) != "" {
			return true
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return false
		}
		if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 && ownAbove(real, fixture) {
			return true
		}
		return leftOut(real)
	}
}

// millOutput: Mill builds the project beside dir in it. One that git tracks stays.
func millOutput(dir string) bool {
	return isFile(dir+"/mill-runner-state.json") && slices.ContainsFunc([]string{"build.mill", "build.sc", "build.mill.scala", "build.mill.yaml"},
		func(name string) bool { return isFile(filepath.Join(filepath.Dir(dir), name)) }) && !tracked(dir)
}

// gradleCache: Gradle keeps its configuration cache in dir, with the full paths of the project: a build in a copy that has it can work in
// the person's folder. Gradle makes it anew. One that git tracks stays, for git would call it deleted: StartingFiles names it.
func gradleCache(dir string) bool {
	return isFile(dir+"/configuration-cache.lock") || strings.HasSuffix(dir, "/.gradle/configuration-cache")
}

// linkedCache: path is a link in the place of Gradle's configuration cache. The lock has the name of the folder it leads to then.
func linkedCache(path string) bool {
	to, _ := os.Readlink(path)
	return to != "" && gradleCache(path) && !listed(path)
}

// bazelPlace is where bazel-out, bazel-bin, bazel-testlogs and bazel-<project> lead: into the folder where Bazel works for this one project folder.
var bazelPlace = regexp.MustCompile(`\A(/.+)/execroot/[^/]+(?:/bazel-out(?:/[^/]+/(?:bin|testlogs|genfiles))?)?/?\z`)

// bazelLink: Bazel made the link path (with --symlink_prefix it has another name). It makes new ones for each folder it builds in, but not where
// a real folder has the name: with a copy of what the link leads to, `./bazel-bin/app` in the workspace would run the person's old build.
func bazelLink(path string) bool {
	to, _ := os.Readlink(path)
	m := bazelPlace.FindStringSubmatch(to)
	return m != nil && (strings.HasPrefix(filepath.Base(path), "bazel-") || isFile(m[1]+"/DO_NOT_BUILD_HERE"))
}

// GitLock: path, a file of the starting files, is the lock of a git command that is at
// work there. In a copy it would stop the worker's git for ever.
func GitLock(path string) bool {
	for dir := path; strings.HasSuffix(path, ".lock") && dir != filepath.Dir(dir); {
		if dir = filepath.Dir(dir); filepath.Base(dir) == ".git" {
			return isFile(filepath.Join(dir, "HEAD"))
		} else if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			break // a file of a work tree, also of one that a tool keeps in .git
		}
	}
	return false
}

// FixtureLeavesOut is the test the copy uses to leave a folder or link out,
// for a caller that copies nothing and only needs to know what would be copied.
func FixtureLeavesOut(sp M) func(path string) bool {
	_, leaveOut := fixtureRule(sp, Resolve(util.S(util.Get(sp, "task", "fixture_dir"))), "")
	return leaveOut
}

// FixtureFilter checks that task.fixture_dir can be copied and returns the
// test the copy uses to leave a folder or link out (fixtureRule). A link that
// leads back to a folder that holds it is a spec.Error: the copy follows links
// and would never end. The check reads folder names and plan files and writes
// nothing.
func FixtureFilter(sp M, dst string) (func(path string) bool, error) {
	return fixtureFilter(sp, dst, func(string) {})
}

// special is what path is, or leads to, when that is no file and no folder: such a thing holds nothing to copy, or never ends.
func special(path string) string {
	st, err := os.Stat(path)
	switch {
	case err != nil || st.IsDir() || st.Mode().IsRegular():
		return ""
	case st.Mode()&os.ModeNamedPipe != 0:
		return "a named pipe"
	case st.Mode()&os.ModeSocket != 0:
		return "a socket"
	}
	return "a device"
}

// LeftOutNotes are for what the workspace has not as the project has it: the starting files that no copy can hold, and hookNotes.
func LeftOutNotes(sp M) []string {
	var found []string
	if _, err := fixtureFilter(sp, "", func(name string) { found = append(found, name) }); err != nil {
		return nil // said elsewhere, and nothing is copied
	} else if len(found) == 0 {
		return hookNotes(sp)
	}
	return append([]string{"the workspace gets a copy of files and folders only, so these of your starting files are not in it: " + InputList(found)}, hookNotes(sp)...)
}

// fixtureFilter gives note the names of what is no file and no folder.
func fixtureFilter(sp M, dst string, note func(name string)) (func(path string) bool, error) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return func(string) bool { return false }, nil
	}
	if problem := FixtureCopyProblem(sp); problem != "" {
		return nil, Errorf("%s", problem)
	}
	fixture = Resolve(fixture)
	leftOut, leaveOut := fixtureRule(sp, fixture, dst)
	open := map[string]bool{}
	var walk func(dir, real, rel string) error
	walk = func(dir, real, rel string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil // the copy reports what it cannot read
		}
		open[real] = true
		defer delete(open, real)
		for _, e := range entries {
			path, target := filepath.Join(dir, e.Name()), filepath.Join(real, e.Name())
			if !e.IsDir() && !e.Type().IsRegular() {
				if what := special(path); what != "" {
					note(filepath.ToSlash(filepath.Join(rel, e.Name())) + " (" + what + ")")
					continue
				}
			}
			if e.Type()&os.ModeSymlink != 0 {
				st, err := os.Stat(path)
				if err != nil || !st.IsDir() {
					continue
				}
				if target, err = filepath.EvalSymlinks(path); err != nil || ownAbove(target, fixture) || bazelLink(path) || linkedCache(path) {
					continue
				}
			} else if !e.IsDir() {
				continue
			}
			if leftOut(target) {
				continue
			}
			name := filepath.ToSlash(filepath.Join(rel, e.Name()))
			if open[target] {
				return Errorf("task.fixture_dir has a link that leads back to a folder that holds it: %s in %s. "+
					"ajx copies what a link points at, so this copy would never end; remove the link or choose "+
					"another task.fixture_dir", name, fixture)
			}
			if err := walk(path, target, name); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(fixture, fixture, ""); err != nil {
		return nil, err
	}
	return leaveOut, nil
}
