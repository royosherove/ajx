package spec

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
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
// person. A home folder and a shared temporary folder are no project, also when
// they are a repository. The Python CLI does the same (root_inside.py).

// RootInside is why no new attempt of these cells may start: trial.workspace_root
// lies in the person's project; "" when it does not.
func RootInside(sp M, cells ...M) string {
	if !slices.ContainsFunc(cells, func(cell M) bool { return startsHere(sp, cell) }) {
		return ""
	}
	refusal, _ := rootInside(sp)
	return refusal
}

// besideFiles warns of a workspace root below a folder with files that is no
// project by the rule above: a home folder, or one that has nothing of the trial.
func besideFiles(sp, cell M) string {
	if !startsHere(sp, cell) {
		return ""
	}
	refusal, warning := rootInside(sp)
	if refusal != "" { // only an attempt that was made before gets here
		return refusal
	}
	return warning
}

// startsHere reports whether a command of the cell starts in the workspace on
// this machine. In a container nothing of the person's is above the workspace.
func startsHere(sp, cell M) bool {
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

func rootInside(sp M) (refusal, warning string) {
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	trial, fixture := Resolve(filepath.Dir(util.S(sp["path"]))), util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		fixture = Resolve(fixture)
	}
	output := Resolve(util.S(util.Get(sp, "trial", "output_dir")))
	for dir := root; ; dir = filepath.Dir(dir) {
		what := ""
		shared, home := sharedFolder(dir), homeFolder(dir)
		files := []string{}
		if !shared && !aboveHome(dir) && !sameFile(dir, output) && !sameFile(dir, Resolve(os.TempDir())) {
			files = yourFiles(sp, dir, trial)
		}
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		switch {
		case fixture != "" && sameFile(dir, fixture):
			what = "the folder of the starting files, " + dir
		case err == nil && !shared && !home && !aboveHome(dir):
			what = "the git repository " + dir
		case len(files) > 0 && !home && (holds(dir, trial) || fixture != "" && holds(dir, fixture)):
			what = dir + ", which holds this trial or its starting files beside other files (" + strings.Join(files, ", ") + ")"
		case len(files) > 0 && warning == "":
			warning = fmt.Sprintf("trial.workspace_root (%s) is inside %s, which holds files (%s): a tool that the worker, a check or the "+
				"cleanup starts there (docker compose, npm, cargo) would find a project of yours among them and change it. Is there one? "+
				"Then set workspace_root to a folder outside", root, dir, strings.Join(files, ", "))
		}
		if what != "" { // the last one is the one furthest out: a root outside it is outside all
			refusal = fmt.Sprintf("trial.workspace_root (%s) is inside %s: a tool that the worker, a check or the cleanup starts there "+
				"(docker compose, npm, cargo) would find your own project and change it. Set workspace_root = \"/tmp\", or a folder outside "+
				"%s. Attempts made before keep their folder", root, what, dir)
		}
		if dir == filepath.Dir(dir) {
			return refusal, warning
		}
	}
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

// sharedFolder: a temporary folder, which many programs use.
func sharedFolder(dir string) bool {
	st, err := os.Stat(dir)
	return err == nil && st.Mode()&os.ModeSticky != 0 || sameFile(dir, "/tmp") || sameFile(dir, "/var/tmp")
}

func homes() []string {
	found := []string{util.Home()}
	if me, err := user.Current(); err == nil && me.HomeDir != "" { // sudo and a test change HOME
		found = append(found, me.HomeDir)
	}
	return found
}

// homeFolder: the person's home folder, or the one of another person.
func homeFolder(dir string) bool {
	above := filepath.Dir(dir)
	return slices.ContainsFunc(homes(), func(home string) bool { return sameFile(dir, Resolve(home)) }) ||
		above != dir && (sameFile(above, Resolve("/home")) || sameFile(above, Resolve("/Users")))
}

func aboveHome(dir string) bool {
	return dir == filepath.Dir(dir) || sameFile(dir, Resolve("/home")) || sameFile(dir, Resolve("/Users")) ||
		slices.ContainsFunc(homes(), func(home string) bool { return !sameFile(dir, Resolve(home)) && holds(dir, Resolve(home)) })
}

var trialTable = regexp.MustCompile(`(?m)^[ \t]*\[trial\]`)

// yourFiles names up to three files in dir that can be a tool's project file:
// not hidden, not text for people (.md, .txt) and, in the trial's own folder,
// not a trial file or a file that one names.
func yourFiles(sp M, dir, trial string) []string {
	found := []string{}
	entries, _ := os.ReadDir(dir) // sorted
	own, text := sameFile(dir, trial), ""
	if own {
		for _, e := range entries {
			if data := smallText(filepath.Join(dir, e.Name())); strings.HasSuffix(e.Name(), ".toml") && trialTable.MatchString(data) {
				text += data + "\n"
			}
		}
	}
	for _, e := range entries {
		name, path := e.Name(), filepath.Join(dir, e.Name())
		if ext := strings.ToLower(filepath.Ext(name)); strings.HasPrefix(name, ".") || ext == ".md" || ext == ".txt" {
			continue
		}
		if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if own && (sameFile(path, util.S(sp["path"])) || sameFile(path, util.S(util.Get(sp, "task", "prompt_path"))) ||
			strings.HasSuffix(name, ".toml") && trialTable.MatchString(smallText(path)) ||
			regexp.MustCompile(`(?:(?:AJX_TRIAL_DIR\}?["']?|`+regexp.QuoteMeta(trial)+`|`+regexp.QuoteMeta(filepath.Dir(util.S(sp["path"])))+`)/|_file[ \t]*=[ \t]*["'](?:\./)?)`+regexp.QuoteMeta(name)+`(?:[^\w.-]|$)`).MatchString(text)) {
			continue
		}
		if len(found) == 3 {
			return append(found, "...")
		}
		found = append(found, name)
	}
	return found
}
