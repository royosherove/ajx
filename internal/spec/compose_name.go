package spec

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// docker compose works on the project of one name. In a workspace that is the name of
// its folder, which nobody else has, unless something fixes another: the person's shell, a
// .env, a "name:" in the compose file, the subfolder that this lies in. Then a cleanup
// `docker compose down -v` takes the person's own containers and volumes. So each attempt
// gets the name that it has when nothing is fixed. (Python: compose_name.py.)

// ComposeName is the variable that wins over all of these.
const ComposeName = "COMPOSE_PROJECT_NAME"

// OwnCompose sets it in env, the variables of an attempt with this first workspace. One of the
// trial's own stays.
func OwnCompose(sp, cell M, env map[string]string, workspace string) {
	if _, set := env[ComposeName]; !set && workspace != "" && StartsHere(sp, cell) {
		env[ComposeName] = strings.ToLower(filepath.Base(workspace))
	}
}

// composeOfShell tells what the compose variables of the person's shell do to the trial.
func composeOfShell(sp, cell M) (out []string) {
	auth, _ := AuthFor(sp, cell, "")
	env := WorkerEnv(sp, cell, auth)
	shell := func(name string) string {
		if _, set := env[name]; set || EnvironmentFor(sp, cell) != nil {
			return ""
		}
		return os.Getenv(name)
	}
	if shell(ComposeName) != "" {
		out = append(out, ComposeName+" of your shell is not used: each attempt has a docker compose project of its own. To use it, set it in [env]")
	}
	files, there := shell("COMPOSE_FILE"), "/ajx-workspace" // a path into the starting files becomes one into the workspace (ownVars)
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" && files != "" {
		files = newPathMap([]string{Resolve(fixture), filepath.Clean(fixture)}, there, FixtureLeavesOut(sp)).value(files)
	}
	if slices.ContainsFunc(strings.Split(files, cmp.Or(shell("COMPOSE_PATH_SEPARATOR"), ":")), func(path string) bool { return filepath.IsAbs(path) && !inside(path, there) }) {
		out = append(out, "COMPOSE_FILE of your shell leads out of the starting files: docker compose takes that file and the folders that it names, not the workspace's. "+
			"Type `unset COMPOSE_FILE` first, or set it in [env]")
	}
	return out
}
