package spec

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/util"
)

// The worker, the checks and the cleanup start in a folder below
// trial.workspace_root, and many tools look for their project in the folders
// above the one they start in. A cleanup `docker compose down -v` below the
// person's compose.yml takes the person's own containers and volumes. So each
// folder from the root up to / is asked, /tmp too. No new attempt starts in the
// starting files, in a git repository (a home folder, a temporary one and / may
// be one: git itself looks no higher than the workspace), below a compose file,
// or below a project file in a folder that holds the trial, unless the starting
// files have their own (or, for a compose file, any). Any other project file gets a
// warning, and any other file means nothing. The Python CLI does the same (root_inside.py).

// composeFiles are the names that docker compose looks for by itself.
var composeFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}

// projectFiles are names by which an everyday tool finds its project from a folder below.
var projectFiles = []string{"package.json", "node_modules", "pnpm-workspace.yaml", "Cargo.toml", "go.work", "go.mod", "pyproject.toml", "pytest.ini",
	"justfile", "Taskfile.yml", "Rakefile", "Vagrantfile", "Pulumi.yaml"}

// above is a reason that lies in one folder above a workspace: files are the ones
// that make it, none for a repository and for the starting files.
type above struct {
	dir, text string
	files     []string
	compose   bool
}

// Place is what of the person's is around a folder where commands of a trial start.
type Place struct{ stops, warns []above }

// Project names what stops a command there, "" for nothing.
func (p Place) Project() string { return named(p.stops) }

// Files names the project files that only warn.
func (p Place) Files() string { return named(p.warns) }

// Movable are the files without which nothing stops there; "" when they are not all.
func (p Place) Movable() string { return movable(p.stops) }

func named(all []above) string {
	var texts []string
	for _, a := range all {
		texts = append(texts, a.text)
	}
	return strings.Join(texts, " and inside ")
}

func movable(all []above) string {
	var files []string
	for _, a := range all {
		if a.files == nil {
			return ""
		}
		files = append(files, a.files...)
	}
	return strings.Join(files, " and ")
}

func harm(all []above) string {
	switch {
	case slices.ContainsFunc(all, func(a above) bool { return a.compose }):
		return ": in a workspace without a compose file docker compose takes the one above, and a cleanup `docker compose down -v` removes its containers and volumes"
	case slices.ContainsFunc(all, func(a above) bool { return a.files != nil }):
		return ": in a workspace without such a file a tool (npm, cargo, vagrant) takes the one above. It can change that, and right work can then read failed"
	}
	return ": a tool that looks for its project in the folders above finds yours there, and can change it"
}

// RootInside is why no new attempt of these cells may start in trial.workspace_root; "" when they may.
func RootInside(sp M, cells ...M) string {
	if !slices.ContainsFunc(cells, func(cell M) bool { return StartsHere(sp, cell) }) {
		return ""
	}
	return rootSays(sp, true)
}

// rootSays is the refusal of trial.workspace_root, or else, without stopsOnly, the warning about it.
func rootSays(sp M, stopsOnly bool) string {
	root := Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	place := ForNew(sp, root)
	all := place.stops
	if len(all) == 0 && !stopsOnly {
		all = place.warns
	}
	if len(all) == 0 {
		return ""
	}
	var ways []string
	if free := FreeRoot(sp); free != "" {
		ways = append(ways, fmt.Sprintf("set workspace_root = %q", free))
	}
	if last := all[len(all)-1].dir; last != filepath.Dir(last) {
		ways = append(ways, "set it to a folder outside "+last)
	}
	if files := movable(all); files != "" {
		ways = append(ways, "move "+files+" away")
	} else if len(ways) == 0 { // a file in / and more below it
		ways = append(ways, "first move "+movable(all[len(all)-1:])+" away")
	}
	return util.AsksFirst(fmt.Sprintf("trial.workspace_root (%s) is inside %s%s. To go on, %s. Attempts made before keep their folder", root, named(all), harm(all),
		strings.Join(ways, ", or ")))
}

// FreeRoot is a workspace root that a run can use, about which there is nothing to say; "" when none of the usual ones is.
func FreeRoot(sp M) string {
	for _, root := range []string{"/tmp", "/var/tmp", filepath.Join(util.Home(), "ajx-workspaces")} {
		if place := ForNew(sp, Resolve(root)); len(place.stops)+len(place.warns) == 0 && writable(root) {
			return root
		}
	}
	return ""
}

// ForNew is what a new attempt finds: with a compose file in the starting files docker compose
// looks no higher. Should the worker remove it, no check and no cleanup starts (PlaceInside).
func ForNew(sp M, root string) Place {
	place := Around(sp, root)
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" && len(ComposeIn(fixture)) > 0 {
		place.stops = slices.DeleteFunc(place.stops, func(a above) bool { return a.compose })
	}
	return place
}

// PlaceInside says what of the person's is around the workspace of an attempt that was made
// before; nothing when no command of the cell starts on this machine. asked: this ajx asked for
// its place before it began. Of what came later only a compose file counts: a stack can be lost.
// None does when the workspace, or when that is gone what was saved of it, has its own at the top.
func PlaceInside(sp, cell M, workspace, saved string, asked bool) Place {
	if !StartsHere(sp, cell) {
		return Place{}
	}
	place := Around(sp, Resolve(filepath.Dir(workspace)))
	if _, err := os.Stat(workspace); err != nil {
		workspace = saved
	}
	own := workspace != "" && len(ComposeIn(workspace)) > 0
	place.stops = slices.DeleteFunc(place.stops, func(a above) bool { return asked && !a.compose || own && a.compose })
	if asked {
		place.warns = nil
	}
	return place
}

// PreparedInside says that an attempt was prepared before in a folder where its worker
// does not start (stops), or below a project file; "" for neither, and when the warning
// about trial.workspace_root says it.
func PreparedInside(sp, cell M, id, workspace string, asked bool) (text string, stops bool) {
	if workspace == "" {
		return "", false
	}
	place := PlaceInside(sp, cell, workspace, "", asked)
	if len(place.stops) > 0 {
		text = fmt.Sprintf("%s was prepared in %s, inside %s%s. So its worker does not start there. For another attempt set a new trial.output_dir",
			id, workspace, place.Project(), harm(place.stops))
		if files := place.Movable(); files != "" {
			text += ", or move " + files + " away"
		}
		return text, true
	}
	if files := place.Files(); files != "" && files != Around(sp, Resolve(util.S(util.Get(sp, "trial", "workspace_root")))).Files() {
		return util.AsksFirst(fmt.Sprintf("%s was prepared in %s, and its worker starts there. That is inside %s%s. To go on without that, set a new trial.output_dir",
			id, workspace, files, harm(place.warns))), false
	}
	return "", false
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

// Around looks at root and every folder above it, the innermost first.
func Around(sp M, root string) (place Place) {
	trial, fixture := Resolve(filepath.Dir(util.S(sp["path"]))), util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture != "" {
		fixture = Resolve(fixture)
	}
	for dir, below := root, ""; dir != below; dir, below = filepath.Dir(dir), dir {
		_, git := os.Lstat(filepath.Join(dir, ".git"))
		own := true
		if fixture != "" && sameFile(dir, fixture) {
			place.stops = append(place.stops, above{dir: dir, text: "the folder of the starting files, " + dir})
		} else if git == nil && !isHome(dir) && !temporary(dir) && dir != "/" {
			place.stops = append(place.stops, above{dir: dir, text: "the git repository " + dir})
		} else {
			own = false
		}
		if files := ComposeIn(dir); len(files) > 0 {
			place.stops = append(place.stops, above{dir, "the folder of " + strings.Join(files, " and "), files, true})
		}
		if files := there(dir, projectFiles); files == nil || own {
			continue
		} else if a := (above{dir, "the folder of " + strings.Join(files, " and "), files, false}); (holds(dir, trial) || fixture != "" && holds(dir, fixture)) && !sharedFolder(dir) &&
			(fixture == "" || len(there(fixture, baseNames(files))) < len(files)) {
			place.stops = append(place.stops, a)
		} else {
			place.warns = append(place.warns, a)
		}
	}
	return place
}

// ComposeIn are the compose files in dir that hold something.
func ComposeIn(dir string) []string {
	return slices.DeleteFunc(there(dir, composeFiles), func(path string) bool { st, err := os.Stat(path); return err != nil || st.Size() == 0 })
}

func baseNames(files []string) (names []string) {
	for _, file := range files {
		names = append(names, filepath.Base(file))
	}
	return names
}

// writable: a run can make its folders in path, or can make path.
func writable(path string) bool {
	if _, err := os.Stat(path); err != nil {
		path = filepath.Dir(path)
	}
	return filepath.IsAbs(path) && syscall.Access(path, 2) == nil
}

func there(dir string, names []string) (found []string) {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if st, err := os.Stat(path); err == nil && st.IsDir() == (name == "node_modules") {
			found = append(found, path)
		}
	}
	return found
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

// sharedFolder: many programs or people put files there, so a project file in it says
// nothing about the trials below.
func sharedFolder(dir string) bool {
	st, err := os.Stat(dir)
	return dir == "/" || err == nil && st.Mode()&os.ModeSticky != 0 || temporary(dir) || isHome(dir)
}

func temporary(dir string) bool {
	return sameFile(dir, Resolve("/tmp")) || sameFile(dir, Resolve("/var/tmp")) || sameFile(dir, Resolve(os.TempDir()))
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
