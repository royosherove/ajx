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
func composeWarnings(sp, cell M, fixedNames func() (names, volumes []string, texts [][2]string, used bool)) (out []string) {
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
		out = append(out, util.AsksFirst("COMPOSE_FILE of your shell leads out of the starting files: docker compose takes that file and the folders that it names, not the workspace's. "+
			"Type `unset COMPOSE_FILE` first, or set it in [env]"))
	}
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if name, set := env[ComposeName]; !set || name != "" { // "": the person chose what is fixed
		if fixes, _, _, used := fixedNames(); len(fixes) > 0 {
			gets, needs := "another name", "A command that needs your running stack does not find it: set "+ComposeName+" = \"<its name>\" in [env], and the whole trial works on that stack, its cleanup too. "
			if set {
				gets, needs = "the one in [env]", ""
			}
			line := "the name of a docker compose project is fixed in " + strings.Join(fixes[:min(3, len(fixes))], ", ") + ". Every command gets " + gets + ". A command that drops that (sudo without -E, " +
				"a script or Makefile that sets its own, -p) reaches your own stack of the fixed name, and `down -v` deletes its data: write sudo -E, and set no name in the script. " + needs + "Else all is well"
			if used {
				util.AsksFirst(line)
			}
			out = append(out, line)
		}
	}
	_, volumes, texts, _ := fixedNames()
	if len(volumes) > 0 {
		out = append(out, util.AsksFirst("a docker volume has a name of its own in "+strings.Join(volumes[2:min(5, len(volumes))], ", ")+", so an attempt that starts it works on your own data. Give each attempt another one, and keep yours: "+
			"write name: \"${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}"+volumes[0]+"\""+volumes[1]+". The same for each such volume; one without a name: has its key as name. If a variable in the name gets another value than yours in [env], all is well"))
	}
	if things := localThings(sp, env, texts); things != "" && len(volumes) > 0 {
		out[len(out)-1] += ". Also, " + things
	} else if things != "" {
		out = append(out, things)
	}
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

// usesFixedName: a script, a Makefile or a command of the trial can use the fixed name in place of the one that ajx gives. So
// can `docker compose -p` in any file, and a .env that a script reads. Else it does nothing in a compose file or .env, so nobody
// is asked about that.
var usesFixedName = regexp.MustCompile(`(?i)(?:^|/)(?:[^./]+|[^/]+\.(?:\w*sh|mk|mak|just|jsonc?|toml)|\.justfile|\.?taskfile[^/]*)$`)

const givesName = `(?i:compose|\bdc\b)[ \t\r\n\\"',)}]+(?:[-$][^ \t\r\n\\"',)}]+[ \t\r\n\\"',)}]+(?:[^-$ \t\r\n\\"',)}][^ \t\r\n\\"',)}]*[ \t\r\n\\"',)}]+)?)*(?:-p|--project-name)` // docker compose -p

var (
	settingFile = regexp.MustCompile(`(?i)^\.?[^.]+$|\.env|makefile|\.(?:ya?ml(?:\..*)?|(?:ba|z|k|fi)?sh|mk|mak|just|jsonc?|toml|ini|cfg|properties)$`)
	hashLine    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	fixesName   = regexp.MustCompile(`(?m)(?:^|[^\w$])COMPOSE_PROJECT_NAME["']?[ \t]*(?:[:?+]{0,2}=|:)[ \t]*["']?[^ \t\r\n"'#)-]|\{COMPOSE_PROJECT_NAME:?[-=][^}]|\bset(?:[ \t]+-[^ \t\r\n]+)+[ \t]+COMPOSE_PROJECT_NAME[ \t]+[^ \t\r\n]|` + givesName)
	topName     = regexp.MustCompile(`(?m)^["']?name["']?[ \t]*:`)
	topInclude  = regexp.MustCompile(`(?m)^["']?include["']?[ \t]*:`)
	topServices = regexp.MustCompile(`(?m)^["']?services["']?[ \t]*:[ \t\r]*(?:#.*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])`) // a list of services is of another tool
	topVolumes  = regexp.MustCompile(`(?m)^["']?volumes["']?[ \t]*:[ \t\r]*(?:#[^\n]*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])[^\n]*(?:\n(?:[ \t\r][^\n]*)?)*`)
	ownVolume   = regexp.MustCompile(`(?:^|[\s{,"'])(?:external["']?[ \t]*:(?:[ \t]*["']?(?:[Tt]rue\b|TRUE\b|yes\b|on\b|\$\{OWN_VOLUME)|[ \t\r]*(?:\n|\{[ \t]*name["']?[ \t]*:[^\n}]*))|name["']?[ \t]*:(?:\$\{[^{}\n]*\}|[^\n#},])*)`)
	endComment  = regexp.MustCompile(`[ \t]#[^\n]*`)
	isExternal  = regexp.MustCompile(`\bexternal["']?[ \t]*:`)
	hasLabels   = regexp.MustCompile(`(?:labels|driver_opts)["']?[ \t]*:`)
	volumeName  = regexp.MustCompile(`(?m)name["']?[ \t]*:[ \t]*["']?([\w.-]+)["']?[ \t\r]*$`)
	ofService   = regexp.MustCompile(`["']?\b(?:image|build|extends)["']?[ \t]*:`)
)

var (
	givesNameTo = regexp.MustCompile(givesName)
	keepsName   = regexp.MustCompile(`\$\{COMPOSE_PROJECT_NAME(?::?[-=][^{}]*)?\}|\$COMPOSE_PROJECT_NAME\b`) // ajx's own, for that is set
	ofCI        = regexp.MustCompile(`^\.(?:github|gitlab|circleci|buildkite|travis)|(?:^|/)(?:azure-pipelines|bitbucket-pipelines|cloudbuild)[^/]*$`)
	// readsEnv: a script or a makefile takes the variables of a .env, which then win over those of ajx. What follows can name it.
	readsEnv = regexp.MustCompile("(?m)(?:^|[;&|({\"'`:]|\\b(?:then|do|else)\\b)[ \t@-]*(?:\\.|source)[ \t]+((?:[$<]\\([^\n]*\\)|[^\n;&|])*)|^[ \t]*-?s?include[ \t]+([^\n]*)|\\b(?:export|eval|env)[ \t]+[\"']?(?:\\$?\\$\\(|`)([^\n]*)")
	// dropsName: ajx's name does not reach docker compose, so any fixed one counts. Not when sudo is told to keep it.
	dropsName = regexp.MustCompile(`\bsudo[ \t]+[^\n;&|]*\bcompose\b|\benv[ \t]+-i[ \t][^\n;&|]*\bcompose\b|\b(?:unset|env[ \t]+-u)[ \t]+COMPOSE_PROJECT_NAME\b`)
	keepsIt   = regexp.MustCompile(`[ \t](?:-\w*E\w*|--preserve-env)\b|COMPOSE_PROJECT_NAME=`)
	envFile   = regexp.MustCompile("([^\\s\"'`;|&()<>=]{0,200}\\.env(?:\\.[\\w-]+)*)(?:[^\\w./-]|$)")
	envInVar  = regexp.MustCompile("(?m)^[ \t]*(?:(?:export|local|readonly)[ \t]+)?\\w+[ \t]*[:?]?=[ \t]*([^\n]*)")
	fromHere  = regexp.MustCompile(`^(?:.*/)?(?:\.{0,2}|[^/]*[$})][^/]*)/`)
)

// canUse: something in the text gives the name itself. Not `-p "$COMPOSE_PROJECT_NAME"`, nor the port of `compose --x run -p`.
func canUse(name, text string) bool {
	text = keepsName.ReplaceAllString(text, "\x00")
	for _, at := range givesNameTo.FindAllStringIndex(text, -1) {
		if strings.Contains(" "+strings.Join(strings.Fields(text[at[0]:at[1]]), " ")+" ", " run ") || strings.HasPrefix(strings.TrimLeft(text[at[1]:], " \t=\"'"), "\x00") {
			text = text[:at[0]] + strings.Repeat("\x00", at[1]-at[0]) + text[at[1]:]
		}
	}
	return usesFixedName.MatchString(name) && fixesName.MatchString(text) || givesNameTo.MatchString(text) && !ofCI.MatchString(name)
}

// drops: see dropsName.
func drops(text string) bool {
	return slices.ContainsFunc(dropsName.FindAllString(lineComment.ReplaceAllString(text, "$1"), -1), func(said string) bool { return !keepsIt.MatchString(said) })
}

// envsRead are the .env files that a script reads, as seen from a folder that it can be in.
func envsRead(text string) (out []string) {
	text, more := lineComment.ReplaceAllString(text, "$1"), false
	add := func(said string) {
		for _, file := range envFile.FindAllStringSubmatch(said, -1) {
			out = append(out, fromHere.ReplaceAllString(file[1], ""))
		}
	}
	for _, read := range readsEnv.FindAllStringSubmatch(text, -1) {
		add(read[1] + read[2] + read[3])
		more = more || strings.Contains(read[1]+read[2]+read[3], "$")
	}
	if more { // ENV_FILE=.env; source "$ENV_FILE"
		for _, set := range envInVar.FindAllStringSubmatch(text, -1) {
			add(set[1])
		}
	}
	return out
}

var yamlEnd = regexp.MustCompile(`\.ya?ml$`)

// fixedNames are the places that give a compose project a name of their own: files of settings and scripts, a compose file in a
// subfolder (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of spellings.
// volumes: the name of a volume that is the same for every project, more for an external one, then the compose files with such a one.
// texts: path and text of the files that localThings looks into.
// used: see usesFixedName.
// shortcut: three folders down, no source code.
func fixedNames(sp M) (found, volumes []string, texts [][2]string, used bool) {
	var envNames, read []string
	dropped := false
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	leaveOut := FixtureLeavesOut(sp)
	var look func(dir, rel string, depth int)
	look = func(dir, rel string, depth int) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			if st, err := os.Stat(path); err != nil {
				continue
			} else if st.IsDir() { // also through a link, as the copy
				if depth < 3 && e.Name() != ".git" && e.Name() != "node_modules" && !leaveOut(path) {
					look(path, rel+e.Name()+"/", depth+1)
				}
			} else if st.Size() <= 1<<18 && settingFile.MatchString(e.Name()) {
				text := hashLine.ReplaceAllString(smallText(path), "")
				if !ofCI.MatchString(rel + e.Name()) {
					read, dropped = append(read, envsRead(text)...), dropped || drops(text)
				}
				if canHoldLocal(rel + e.Name()) {
					texts = append(texts, [2]string{rel + e.Name(), text})
				}
				services := topServices.MatchString(text) && ofService.MatchString(text)
				if fixesName.MatchString(text) || rel != "" && (services || slices.Contains(ComposeIn(dir), path)) || topName.MatchString(text) && (services || topInclude.MatchString(text)) {
					found = append(found, rel+e.Name())
					used = used || canUse(rel+e.Name(), text)
					envNames = append(envNames, "/"+rel+e.Name())
				}
				if topServices.MatchString(text) || strings.Contains(e.Name(), "compose") {
					block := endComment.ReplaceAllString(topVolumes.FindString(text), "")
					own := slices.DeleteFunc(ownVolume.FindAllString(block, -1), func(own string) bool { // the half of the cure without a name is none
						return strings.Contains(own, ComposeName) || strings.Contains(own, "OWN_VOLUME") && strings.Contains(block, ComposeName)
					})
					if len(own) > 0 {
						if len(volumes) == 0 {
							name := append(volumeName.FindStringSubmatch(strings.Join(own, "\n")), "", "<its name, or its key if it has none>")
							if hasLabels.MatchString(block) { // a name there is another one
								name = name[len(name)-2:]
							}
							volumes = append(volumes, name[1], "")
						}
						if isExternal.MatchString(strings.Join(own, "")) { // it stays that for the person: their `down -v` spares it
							volumes[1] = `. In place of its external: write external: "${OWN_VOLUME:-true}", and set OWN_VOLUME = "false" under [env] of trial.toml, not in .env`
						}
						volumes = append(volumes, rel+e.Name())
					}
				}
			}
		}
	}
	if fixture != "" {
		look(Resolve(fixture), "", 0)
	}
	for _, cmd := range slices.Concat(util.Maps(sp["setup"]), util.Maps(sp["preflight"]), util.Maps(sp["verify"]), util.Maps(sp["teardown"])) {
		run := hashLine.ReplaceAllString(util.S(cmd["run"]), "")
		read, dropped = append(read, envsRead(run)...), dropped || drops(run)
		if fixesName.MatchString(run) {
			found, used = append(found, "a command of the trial"), used || canUse("a command of the trial", run)
		}
	}
	found = slices.Compact(found) // several commands
	used = used || dropped || slices.ContainsFunc(envNames, func(file string) bool {
		return slices.ContainsFunc(read, func(at string) bool { return strings.HasSuffix(file, "/"+at) })
	})
	slices.SortStableFunc(found, func(a, b string) int { // a script that can use the name comes first: three are told
		return min(1, len(yamlEnd.FindString(a))) - min(1, len(yamlEnd.FindString(b)))
	})
	return found, volumes, texts, used
}
