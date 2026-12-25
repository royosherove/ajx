package spec

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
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

// composeWarnings tell what the person's shell and several compose folders do to the trial.
func composeWarnings(sp, cell M) (out []string) {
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
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	out = append(out, composeNameLost(sp, cell, fixture)...)
	if _, set := env[ComposeName]; set || fixture == "" {
		return out
	}
	folders := []string{}
	if len(ComposeIn(fixture)) > 0 {
		folders = append(folders, "the top folder")
	}
	entries, _ := os.ReadDir(fixture) // shortcut: one folder down; what lies deeper is in the docs
	for _, e := range entries {
		if e.IsDir() && len(ComposeIn(filepath.Join(fixture, e.Name()))) > 0 {
			folders = append(folders, e.Name())
		}
	}
	if len(folders) > 1 {
		out = append(out, "the starting files have docker compose files in several folders ("+strings.Join(folders, ", ")+"). In an attempt they share one project name, and services "+
			"of the same name replace each other. If that is wrong, set "+ComposeName+" = \"\" in [env]: compose then takes the name from each folder or file again, and a project of yours with "+
			"the same name is in reach")
	}
	return out
}

var (
	sudoRuns    = regexp.MustCompile("\\bsudo\\b(?:\"[^\"]*\"|'[^']*'|[^\\n;|&\"'])*")
	composeRuns = regexp.MustCompile(`\bcompose\s(?:[^\n]*\s)?(?:up|down|rm|stop|kill|restart|start|run|exec|create)\b`)
	innerText   = regexp.MustCompile(`'[^']*'`) // what the shell behind sudo reads
	composeWord = regexp.MustCompile(`\bcompose\b`)
	keepsName   = regexp.MustCompile(`\s-[a-zA-Z]*E\b|\s--preserve-env(?:\s|$)|\bCOMPOSE_PROJECT_NAME\b`)
	readsDotEnv = regexp.MustCompile(`(?m)(?:^\s*[-s]?include\s[^\n]*|(?:^|[\s;&|({"'])(?:\.\s+(?:[^\s-]\S*)?|source\s[^\n;&|]*)|\b(?:export|env|eval)\s[^\n;&]*)\.env(?:[^.\w-]|$)`)
	setsCompose = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?COMPOSE_PROJECT_NAME[ \t]*=[ \t]*["']?[^\s#"']`)
)

// composeNameLost tells of commands that use docker compose without the name that ajx sets.
// shortcut: a file behind sudo is looked for from the top of the starting files, also after a cd.
func composeNameLost(sp, cell M, fixture string) (out []string) {
	const lost = ": docker compose then works on a project that can be yours, and `down -v` removes that. "
	root := Resolve(fixture)
	plain := func(text string) string {
		return lineComment.ReplaceAllString(strings.ReplaceAll(text, "\\\n", " "), "$1")
	}
	text := plain(commandTexts(sp, cell, root))
	says, runs := composeWord.MatchString(text), sudoRuns.FindAllString(text, -1)
	if prefix := util.Strings(util.Get(util.Or(cell["runner"], sp["runner"]), "prefix")); says || fixture != "" && len(ComposeIn(fixture)) > 0 {
		runs = append(runs, sudoRuns.FindAllString(strings.Join(prefix, " ")+" docker compose up", -1)...)
	}
	if slices.ContainsFunc(runs, func(run string) bool {
		return !keepsName.MatchString(innerText.ReplaceAllString(run, "")) && (composeRuns.MatchString(run) ||
			slices.ContainsFunc(filesRun(root, run), func(file string) bool { return composeRuns.MatchString(plain(smallText(file))) }))
	}) {
		out = append(out, "sudo drops "+ComposeName+lost+"Write sudo --preserve-env="+ComposeName+", or sudo -E")
	}
	if says && fixture != "" && readsDotEnv.MatchString(text) && setsCompose.MatchString(smallText(filepath.Join(fixture, ".env"))) {
		out = append(out, "a command of the trial, or a file that it runs, reads a .env that sets "+ComposeName+lost+"Take the name out of that file")
	}
	return out
}
