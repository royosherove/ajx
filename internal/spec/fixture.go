package spec

import (
	"os"
	"path/filepath"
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

// FixtureProblem names the setting to change when task.fixture_dir is itself
// a folder ajx writes into; "" when the trial has no such fault. It reads no
// folder, so every command can ask.
func FixtureProblem(sp M) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	fixture = Resolve(fixture)
	output, _, _, workspaces, temp := ownFolders(sp)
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

// FixtureFilter checks that task.fixture_dir can be copied and returns the
// test the copy uses to leave a folder or link out. Left out: ajx's own
// folders when they are inside the fixture or a link in it leads to them, and
// dst, the copy's own target. A link that leads back to a folder that holds
// it is a spec.Error: the copy follows links and would never end. The check
// reads names only and writes nothing.
func FixtureFilter(sp M, dst string) (func(path string) bool, error) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return func(string) bool { return false }, nil
	}
	if problem := FixtureProblem(sp); problem != "" {
		return nil, Errorf("%s", problem)
	}
	fixture = Resolve(fixture)
	output, reports, console, workspaces, temp := ownFolders(sp)
	var own []string
	for _, dir := range []string{output, reports, console} {
		// A fixture inside one of these (an archived workspace used as the next
		// starting point) is the person's choice and is copied whole.
		if !inside(fixture, dir) {
			own = append(own, dir)
		}
	}
	for _, dir := range []string{workspaces, temp} {
		// Shared folders: left out only where the fixture holds them.
		if dir != fixture && inside(dir, fixture) {
			own = append(own, dir)
		}
	}
	if dst != "" {
		own = append(own, Resolve(dst))
	}
	leftOut := func(real string) bool {
		for _, dir := range own {
			if inside(real, dir) {
				return true
			}
		}
		return false
	}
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
			if e.Type()&os.ModeSymlink != 0 {
				st, err := os.Stat(path)
				if err != nil || !st.IsDir() {
					continue
				}
				if target, err = filepath.EvalSymlinks(path); err != nil {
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
	return func(path string) bool {
		real, err := filepath.EvalSymlinks(path)
		return err == nil && leftOut(real)
	}, nil
}
