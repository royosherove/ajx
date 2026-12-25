package spec

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// The worker, the checks and the cleanup start in a folder below
// trial.workspace_root, and many tools look for their project in the folders
// above the one they start in. With a root inside the person's project they
// find that one: a cleanup `docker compose down -v` takes the person's own
// containers and volumes. So no new attempt starts there. The rule asks for no
// tool by name: the root lies in the starting files, in a git repository, or
// in a folder that holds the trial or the starting files beside files of the
// person. Loose files are ordinary in a home folder, in a shared one and in
// the trial's own folder: there they get a warning that names them, and a home
// folder may be a repository. The Python CLI does the same (root_inside.py).

const finds = ": a tool that the worker, a check or the cleanup starts there (docker compose, npm, cargo) would find "

// RootInside is why no new attempt of these cells may start: trial.workspace_root
// lies in the person's project; "" when it does not.
func RootInside(sp M, cells ...M) string {
	if !slices.ContainsFunc(cells, func(cell M) bool { return StartsHere(sp, cell) }) {
		return ""
	}
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	project, outside, _ := around(sp, root)
	if project == "" {
		return ""
	}
	return refusal(root, project, outside)
}

func refusal(root, project, outside string) string {
	return fmt.Sprintf("trial.workspace_root (%s) is inside %s%syour own project and change it. Set workspace_root = \"/tmp\", or a folder "+
		"outside %s. Attempts made before keep their folder", root, project, finds, outside)
}

// besideFiles warns of a workspace root below folders with files that are no
// project by the rule above. The refusal itself is for attempts that were made
// before, and for doctor.
func besideFiles(sp M) string {
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	project, outside, files := around(sp, root)
	if project != "" {
		return refusal(root, project, outside)
	}
	if files != "" {
		return fmt.Sprintf("trial.workspace_root (%s) is inside %s%sa project of yours among them and change it. Is there one? Then set "+
			"workspace_root to a folder outside", root, files, finds)
	}
	return ""
}

// PlaceInside says what of the person's is around the workspace of an attempt that
// was made before: a project, or folders with files; both "" for nothing, and when no command
// of the cell starts on this machine.
func PlaceInside(sp, cell M, workspace string) (project, files string) {
	if !StartsHere(sp, cell) {
		return "", ""
	}
	project, _, files = around(sp, Resolve(filepath.Dir(workspace)))
	return project, files
}

// PreparedInside says that an attempt was prepared before in a folder inside the
// person's project, where its worker does not start (stops), or below folders with
// files; "" for neither, and when the warning about trial.workspace_root says it.
func PreparedInside(sp, cell M, id, workspace string) (text string, stops bool) {
	if workspace == "" {
		return "", false
	}
	project, files := PlaceInside(sp, cell, workspace)
	if project != "" {
		return fmt.Sprintf("%s was prepared in %s, inside %s%syour own project and change it. So its worker does not start there. For another "+
			"attempt set a new trial.output_dir", id, workspace, project, finds), true
	}
	if _, _, beside := around(sp, Resolve(util.S(util.Get(sp, "trial", "workspace_root")))); files == "" || files == beside {
		return "", false
	}
	return fmt.Sprintf("%s was prepared in %s, and its worker starts there. That is inside %s%sa project of yours among them and change it. Is "+
		"there one? Then set a new trial.output_dir", id, workspace, files, finds), false
}

// StartsHere reports whether a command of the cell starts in the workspace on
// this machine. In a container nothing of the person's is above the workspace.
func StartsHere(sp, cell M) bool {
	if util.S(EnvironmentFor(sp, cell)["backend"]) != "container" {
		return true
	}
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		for _, cmd := range util.Maps(sp[key]) {
			if cmd["location"] == "host" && !(key == "verify" && (cmd["type"] == "http" || cmd["type"] == "file_exists")) {
				return true
			}
		}
	}
	return false
}

// around looks at root and every folder above it. project is the one furthest
// out that is the person's project, and outside its path: a folder outside it is
// outside all. files names the folders that only hold files.
func around(sp M, root string) (project, outside, files string) {
	trial, fixture := Resolve(filepath.Dir(util.S(sp["path"]))), util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		fixture = Resolve(fixture)
	}
	output := Resolve(util.S(util.Get(sp, "trial", "output_dir")))
	var beside []string
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if sameFile(dir, "/tmp") || sameFile(dir, "/var/tmp") || sameFile(dir, Resolve("/home")) || sameFile(dir, Resolve("/Users")) || macTemp.MatchString(dir) {
			continue
		}
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		home, about := isHome(dir), holds(dir, trial) || fixture != "" && holds(dir, fixture)
		var names []string
		if !aboveTemp(dir, root, trial, fixture) {
			names = yourFiles(sp, dir, trial, output, root)
		}
		switch {
		case fixture != "" && sameFile(dir, fixture):
			project, outside = "the folder of the starting files, "+dir, dir
		case err == nil && !home:
			project, outside = "the git repository "+dir, dir
		case len(names) == 0:
		case about && !home && !loose(dir) && !aroundHome(dir, root, trial, fixture) && !sameFile(dir, trial) && !sameFile(dir, output):
			project, outside = dir+", which holds this trial or its starting files beside other files ("+strings.Join(names, ", ")+")", dir
		default:
			beside = append(beside, dir+", which holds files ("+strings.Join(names, ", ")+")")
		}
	}
	return project, outside, strings.Join(beside, ", and ")
}

// holds reports whether path is dir or below it, also in another spelling (a
// disk that ignores case).
func holds(dir, path string) bool {
	for ; ; path = filepath.Dir(path) {
		if sameFile(dir, path) {
			return true
		}
		if path == filepath.Dir(path) {
			return false
		}
	}
}

// loose: a folder that many programs or people put files in.
func loose(dir string) bool {
	st, err := os.Stat(dir)
	return err == nil && st.Mode()&os.ModeSticky != 0 || sameFile(dir, Resolve(os.TempDir()))
}

// aboveTemp: dir is above the temporary folder, and the root and all of the trial
// are in that: files there are no reason (a CI machine keeps its scripts there).
func aboveTemp(dir, root, trial, fixture string) bool {
	temp := Resolve(os.TempDir())
	return !sameFile(dir, temp) && holds(dir, temp) && holds(temp, root) && holds(temp, trial) && (fixture == "" || holds(temp, fixture))
}

// aroundHome: dir is above the home folder, and the root or all of the trial is
// in there: what lies loose beside home folders is not the person's.
func aroundHome(dir, root, trial, fixture string) bool {
	if util.Home() == "" {
		return false
	}
	home := Resolve(util.Home())
	return !sameFile(dir, home) && holds(dir, home) && (holds(home, root) || holds(home, trial) && (fixture == "" || holds(home, fixture)))
}

// isHome: the person's home folder, or the one of another person. A folder
// below /home that is nobody's home (a container's /home/app) is none.
func isHome(dir string) bool {
	homes := []string{util.Home()}
	if me, err := user.Current(); err == nil { // sudo and a test change HOME
		homes = append(homes, me.HomeDir)
	}
	above := filepath.Dir(dir)
	if sameFile(above, Resolve("/home")) {
		for _, line := range strings.Split(smallText("/etc/passwd"), "\n") {
			if fields := strings.Split(line, ":"); len(fields) == 7 {
				homes = append(homes, fields[5])
			}
		}
	}
	return runtime.GOOS == "darwin" && sameFile(above, "/Users") ||
		slices.ContainsFunc(homes, func(home string) bool { return home != "" && sameFile(dir, Resolve(home)) })
}

// macTemp is the temporary folder that a Mac gives each person.
var macTemp = regexp.MustCompile(`^(?:/private)?/var/folders/[^/]+/[^/]+/T$`)

// ownReport are the files that ajx writes into an output folder.
var ownReport = regexp.MustCompile(`^(?:index\.html|matrix(?:-plan)?\.json|ci-[\w-]+\.json|junit\.xml|input-files\.json)$`)

var trialTable = regexp.MustCompile(`(?m)^[ \t]*\[trial\]`)

// yourFiles names up to three files in dir that can be a tool's project file:
// not hidden, not empty, not text for people (.md, .txt, .log, .out), not a trial
// file, and not this trial's prompt.
func yourFiles(sp M, dir, trial, output, root string) []string {
	_, err := os.Stat(filepath.Join(dir, "matrix-plan.json"))
	reports := err == nil || sameFile(dir, output) // also those of an earlier output folder
	own := func(name string) bool {
		return reports && ownReport.MatchString(name) ||
			name == "expected.csv" && sameFile(dir, trial) && root == filepath.Join(dir, demoWorkspaces) // the console demo's
	}
	var found []string
	entries, _ := os.ReadDir(dir) // sorted
	for _, e := range entries {
		name, path := e.Name(), filepath.Join(dir, e.Name())
		if strings.HasPrefix(name, ".") || util.Contains([]string{".md", ".txt", ".log", ".out"}, strings.ToLower(filepath.Ext(name))) || own(name) {
			continue
		}
		if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() <= 4 { // Python tries a temp folder with a file of 4 bytes
			continue
		}
		if sameFile(dir, trial) && (sameFile(path, util.S(sp["path"])) || sameFile(path, util.S(util.Get(sp, "task", "prompt_path")))) {
			continue
		}
		if strings.HasSuffix(name, ".toml") && trialTable.MatchString(smallText(path)) { // another trial
			continue
		}
		if len(found) == 3 {
			return append(found, "...")
		}
		found = append(found, strings.ReplaceAll(name, "\n", " "))
	}
	return found
}
