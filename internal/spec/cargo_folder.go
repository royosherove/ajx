package spec

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// One Cargo build folder for all projects (CARGO_TARGET_DIR, or target-dir in the person's Cargo settings). Cargo looks at the times of
// the sources there, not at which folder they are in: after one attempt's build it tells the next "Finished", and that one's tests are the
// other's. ajx changes nothing, for a folder of its own costs the warm cache: it tells before the start. (Python: cargo_folder.py.)

// CargoWarnings are for validate, doctor and a run before its worker starts.
// shortcut: not for a cell with an environment profile, which gets no variable and no Cargo settings of the person's, nor for a --target-dir in a command,
// nor for settings in a folder above trial.workspace_root.
func CargoWarnings(sp M, plan []PlanItem) []string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	for _, item := range plan {
		if EnvironmentFor(sp, item.Cell) != nil {
			continue
		}
		env := util.Environ()
		maps.Copy(env, trialEnv(sp, item.Cell))
		if folder, from, name := cargoFolder(Resolve(fixture), env); folder != "" && hasCrate(fixture) {
			return []string{fmt.Sprintf("Cargo puts what it builds into %s (%s), one folder for every copy of your project, so an attempt can get what another one, or you, built there: "+
				"wrong work can pass, and right work can fail. Give each attempt its own: write %s = \"target\" under [env] in trial.toml, and target/ in .gitignore. Each then builds everything anew", folder, from, name)}
		}
	}
	return nil
}

// cargoFolder is the folder outside the workspace where Cargo keeps what it knows of its builds, what says so, and the variable that wins over
// that; "" for one in the workspace. build-dir is where that is; without it, target-dir.
func cargoFolder(fixture string, env map[string]string) (folder, from, name string) {
	home := util.OrStr(env["CARGO_HOME"], env["HOME"]+"/.cargo")
	files := []string{fixture + "/.cargo/config", fixture + "/.cargo/config.toml", home + "/config", home + "/config.toml"} // the first one wins
	for _, one := range [][]string{{"build-dir", "CARGO_BUILD_BUILD_DIR"}, {"target-dir", "CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR"}} {
		for _, variable := range one[1:] {
			if value := env[variable]; value != "" {
				return outsideCopy(value, fixture, fixture), variable, one[1]
			}
		}
		for _, file := range files {
			settings := M{}
			if _, err := util.DecodeTOMLFile(file, &settings); err != nil {
				continue
			}
			if value := util.S(util.Get(settings, "build", one[0])); value != "" {
				return outsideCopy(value, filepath.Dir(filepath.Dir(file)), fixture), one[0] + " in " + file, one[1]
			}
		}
	}
	return "", "", ""
}

// outsideCopy is the folder that value names when each copy of the project has the same one.
func outsideCopy(value, base, fixture string) string {
	if strings.Contains(value, "{workspace-") { // Cargo's word for the project's own place
		return ""
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(base, value)
	}
	if inside(Resolve(value), fixture) {
		return "" // a variable that leads there leads into the workspace (ownVars); of a full path in a file StartingFiles tells
	}
	return value
}

// hasCrate: the starting files hold a Cargo project, not deeper than three folders.
func hasCrate(fixture string) bool {
	return slices.ContainsFunc([]string{"Cargo.toml", "*/Cargo.toml", "*/*/Cargo.toml", "*/*/*/Cargo.toml"}, func(at string) bool {
		return slices.ContainsFunc(util.GlobIn(fixture, at), func(path string) bool { return !strings.Contains(path[len(fixture):], "/node_modules/") })
	})
}
