package spec

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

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
func composeWarnings(sp, cell M, fixedNames func() (names, volumes []string, texts [][2]string, users []string, there string)) (out []string) {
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
		if fixes, _, _, users, _ := fixedNames(); len(fixes) > 0 {
			gets, needs := "another name", "A command that needs your running stack does not find it: set "+ComposeName+" = \"<its name>\" in [env], and the whole trial works on that stack, its cleanup too. "
			if set {
				gets, needs = "the one in [env]", ""
			}
			look := ""
			if len(users) > 0 {
				look = "Look at " + strings.Join(users[:min(3, len(users))], ", ") + ": docker is used there, or the name is set, and ajx cannot tell whether your stack is reached. A script that reads a .env with the name reaches it too. "
			}
			line := "the name of a docker compose project is fixed in " + strings.Join(fixes[:min(3, len(fixes))], ", ") + ". Every command gets " + gets + ". A command that drops that (sudo without -E, " +
				"a script or Makefile that sets its own, -p) reaches your own stack of the fixed name, and `down -v` deletes its data: write sudo -E, and set no name in the script. " + look + needs + "Else all is well"
			if len(users) > 0 {
				util.AsksFirst(line)
			}
			out = append(out, line)
		}
	}
	_, volumes, texts, _, inReach := fixedNames()
	if files, silent := strings.CutPrefix(inReach, dockerSilent); silent {
		out = append(out, util.AsksFirst("docker did not answer in two seconds, so ajx cannot tell whether your own stack of a compose project that your code names is there: look at "+files+". If it is, an attempt that runs such "+
			"a command works on it, and `down -v` deletes its data. Check again when docker answers, or take the name out of the code: each attempt has one of its own"))
	} else if inReach != "" {
		out = append(out, util.AsksFirst("docker has containers or volumes now of a compose project that your code names: "+inReach+". If an attempt runs such a command, it works on them, not on its own, and `down -v` deletes "+
			"their data. ajx cannot tell whether one does. Take the name out of the code: each attempt has one of its own. If nothing of yours is in that project, all is well"))
	}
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

// usesFixedName: a script, a Makefile or a command of the trial has the name, and can use it in place of the one that ajx
// gives. In a compose file or .env alone it does nothing in an attempt. But where the person fixed a name there, whatever works
// with docker can drop ajx's: it reads the .env, or sudo clears the variables. How has no end of spellings, so ajx does not
// guess: it asks, except when only compose files and plain commands of the trial are there.
var usesFixedName = regexp.MustCompile(`(?i)(?:^|/)(?:[^./]+|[^/]+\.(?:\w*sh|mk|mak|just|jsonc?|toml)|\.justfile|\.?taskfile[^/]*)$`)

var (
	worksWithDocker = regexp.MustCompile(`(?i)docker|podman|nerdctl|\bcompose\b|\bsail\b|\bdc\b`)
	runsNothing     = regexp.MustCompile(`(?i)(?:^|/)(?:\.[^./]+|\.env[^/]*|[^/]*(?:docker|container)file[^/]*|(?:readme|licen[cs]e|changelog|authors|contributing|notice|codeowners)[^/]*|[^/]*compose[^/]*\.ya?ml[^/]*|[^/]*[.-]lock[^/]*)$`)
	ofCI            = regexp.MustCompile(`(?i)(?:^|/)(?:\.(?:github|gitlab|circleci|buildkite|travis|drone|woodpecker|azure|semaphore|cirrus)|azure-pipelines|bitbucket-pipelines|cloudbuild|jenkinsfile|buildspec|appveyor|codefresh)`)
	// sudoCompose: then also the name that compose takes from a subfolder is the person's.
	sudoCompose  = regexp.MustCompile(`\bsudo(?:[ \t]|\\\r?\n)+(?:(?:-u(?:[ \t]|\\\r?\n)+\S+|--user[= \t]\S+|-[nHSkb]+|\w+=\S*|env)(?:[ \t]|\\\r?\n)+)*(?:[\w./-]*/)?(?:docker|podman)(?:-compose\b|(?:[ \t]|\\\r?\n)+compose\b)`)
	inSource     = regexp.MustCompile(`(?i)docker|podman`)
	noCode       = regexp.MustCompile(`(?i)\.(?:mdx?|rst|adoc|txt|html?|s?css|less|svg|csv|tsv|log|map|ipynb|png|jpe?g|gif|ico|webp|woff2?|pdf|zip|gz|jar|so|pyc|class|sql)$`) // read by people, or data
	ownAgain     = regexp.MustCompile(`(?:COMPOSE_PROJECT_NAME["']?[ \t]*[:=]|-p\b|--project-name\b)[ \t=]*["']?\$(?:COMPOSE_PROJECT_NAME\b|\{COMPOSE_PROJECT_NAME\})`)        // passes ajx's name on
	namesEnv     = regexp.MustCompile(`\.env\b|dotenv`)
	literalName  = regexp.MustCompile(`(?i)(?:(?:compose|\bdc\b)((?:[^\n;|&]|[,()\[\]\x60^\\][ \t\r]*\n|\r?\n[ \t]*-){0,200}?)(?:[\s"'\x60,\[(]|["'][ \t\r]*\n[ \t]*["'])(?:-p|--project-name)(?:[\s=,"'\x60\\]|\)\s*\.\w+\(|\n[ \t]*-[ \t])+|((?:get|getenv|fetch|default)\(\s*\\?["'])?COMPOSE_PROJECT_NAME[\\"'\])]*\s*(?:[?+:|]*=>?|:|,|->|to\b)[\s"'\x60\\]*)([a-z0-9][\w-]*)([$\{%.(\[#]|["'\x60]?[ \t]*\+)?`) // the name that code gives to docker compose; what follows it tells that it is only a part of one
	composeVerb  = regexp.MustCompile(`(?i)[\s"'\x60,(](?:exec|run|up|down|build|pull|push|logs|ps|start|stop|restart|rm|kill|create|config|cp|images|ls)[\s"'\x60,)]`)                                                                                                                                                                                                                                              // a -p after it is not the name
	composeWord  = regexp.MustCompile(`(?i)compose`)
	inAttempt    = regexp.MustCompile(`/[0-9a-f]{10}(?:/|$)`) // a workspace, of this trial or of another
	commandEnd   = regexp.MustCompile(`&&|\|\||[;|\n]|&(?:[ \t]|$)`)
	plainCommand = regexp.MustCompile("^[ \\t]*(?:(?:until|while|do|done|then|if|fi|!|\\()[ \\t]*)*(?:(?:docker|podman|docker-compose|cd|curl|wget|sleep|echo|true|test|cat|grep|head|tail|wc|ls|mkdir|rm|cp|jq|psql|nc|exit)\\b(?:[^$`]|\\$[^(])*|\\[(?:[^$`]|\\$[^(])*|\\)?[ \\t]*)$")
)

var (
	settingFile = regexp.MustCompile(`(?i)^\.?[^.]+$|\.env|makefile|\.(?:ya?ml(?:\..*)?|(?:ba|z|k|fi)?sh|mk|mak|just|jsonc?|toml|ini|cfg|properties)$`)
	hashLine    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	fixesName   = regexp.MustCompile(`(?m)(?:^|[^\w$])COMPOSE_PROJECT_NAME["']?[ \t]*(?:[:?+]{0,2}=|:)[ \t]*["']?[^ \t\r\n"'#)-]|\{COMPOSE_PROJECT_NAME:?[-=][^}]|\bset(?:[ \t]+-[^ \t\r\n]+)+[ \t]+COMPOSE_PROJECT_NAME[ \t]+[^ \t\r\n]|(?i:compose|\bdc\b)[ \t\r\n\\"',)}]+(?:[-$][^ \t\r\n\\"',)}]+[ \t\r\n\\"',)}]+(?:[^-$ \t\r\n\\"',)}][^ \t\r\n\\"',)}]*[ \t\r\n\\"',)}]+)?)*(?:-p|--project-name)`)
	topName     = regexp.MustCompile(`(?m)^["']?name["']?[ \t]*:`)
	nameInText  = regexp.MustCompile(`[A-Za-z0-9][\w.-]*`)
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

var yamlEnd = regexp.MustCompile(`\.ya?ml$`)

// fixedNames are the places that give a compose project a name of their own: files of settings and scripts, a compose file in a
// subfolder (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of spellings.
// volumes: the name of a volume that is the same for every project, more for an external one, then the compose files with such a one.
// texts: path and text of the files that localThings looks into.
// users: what can use the name in an attempt, none when nothing does.
// shortcut: three folders down; of the files of other kinds, and down to six, only the first that names docker. A config of Supabase
// at any depth, but not behind a link that lies deeper than three.
// code: the names that code gives, each with its file. read gets each text that a script can lead to; it can be nil.
func fixedNames(sp M, read func(file, text string)) (found, volumes []string, texts [][2]string, users []string, code [][2]string) {
	var asDocker, sources []string // the files that work with docker, and source code
	named, aside, readsEnv, sudo, local := false, false, false, false, false
	uses := func(name, text string) {
		if worksWithDocker.MatchString(text) {
			asDocker = append(asDocker, name)
			sudo = sudo || sudoCompose.MatchString(text)
		}
		readsEnv = readsEnv || namesEnv.MatchString(text)
	}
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
				if (depth < 3 || e.IsDir()) && e.Name() != ".git" && e.Name() != "node_modules" && !leaveOut(path) {
					look(path, rel+e.Name()+"/", depth+1)
				}
			} else if (depth <= 3 || stackFile.MatchString(rel+e.Name())) && st.Size() <= 1<<18 && settingFile.MatchString(e.Name()) {
				text := hashLine.ReplaceAllString(smallText(path), "")
				if canHoldLocal(rel + e.Name()) {
					texts = append(texts, [2]string{rel + e.Name(), text})
				}
				if read != nil {
					read(rel+e.Name(), text)
				}
				services := topServices.MatchString(text) && ofService.MatchString(text)
				if fixesName.MatchString(text) || rel != "" && (services || slices.Contains(ComposeIn(dir), path)) || topName.MatchString(text) && (services || topInclude.MatchString(text)) {
					found = append(found, rel+e.Name())
					if usesFixedName.MatchString(rel + e.Name()) {
						users = append(users, rel+e.Name())
					}
					// compose reads the .env beside its file, or in the folder where it starts
					alone := rel != "" && strings.Contains(e.Name(), ".env") && len(ComposeIn(dir)) == 0
					sets := !ofCI.MatchString(rel+e.Name()) && (fixesName.MatchString(ownAgain.ReplaceAllString(text, "")) || topName.MatchString(text))
					local = local || !ofCI.MatchString(rel+e.Name())
					named, aside = named || sets && !alone, aside || sets && alone
				}
				if !services && (e.Name() == ".justfile" || !runsNothing.MatchString(rel+e.Name())) && !ofCI.MatchString(rel+e.Name()) {
					uses(rel+e.Name(), text)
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
			} else if depth <= 6 && st.Mode().IsRegular() && st.Size() <= 1<<18 && !noCode.MatchString(e.Name()) && !runsNothing.MatchString(rel+e.Name()) && !ofCI.MatchString(rel+e.Name()) {
				sources = append(sources, rel+e.Name())
			}
		}
	}
	if fixture != "" {
		look(Resolve(fixture), "", 0)
	}
	for _, cmd := range slices.Concat(util.Maps(sp["setup"]), util.Maps(sp["preflight"]), util.Maps(sp["verify"]), util.Maps(sp["teardown"])) {
		run := hashLine.ReplaceAllString(util.S(cmd["run"]), "")
		if fixesName.MatchString(run) {
			found, users, named = append(found, "a command of the trial"), append(users, "a command of the trial"), true
		}
		if slices.ContainsFunc(commandEnd.Split(run, -1), func(part string) bool { return !plainCommand.MatchString(part) }) {
			uses("a command of the trial", run)
		}
		folder := filepath.Dir(util.S(sp["path"])) // a script beside the trial file
		for _, file := range filesRun(cmp.Or(fixture, folder), strings.NewReplacer("$AJX_TRIAL_DIR", folder, "${AJX_TRIAL_DIR}", folder).Replace(run)) {
			if fixture == "" || !inside(Resolve(file), Resolve(fixture)) {
				text := hashLine.ReplaceAllString(smallText(file), "")
				if read != nil {
					read(filepath.Base(file), text)
				}
				if fixesName.MatchString(text) {
					found, users, named = append(found, filepath.Base(file)), append(users, filepath.Base(file)), true
				}
				uses(filepath.Base(file), text)
			}
		}
	}
	for _, name := range sources { // text and code look the same there, so a name in them tells only what to ask docker for
		text := smallText(filepath.Join(fixture, name))
		if asks := named && len(asDocker) == 0 || !named && aside && !(readsEnv && len(asDocker) > 0); asks && inSource.MatchString(text) {
			uses(name, text)
		}
		code = append(code, literalNames(text, name)...)
		if read != nil {
			read(name, hashLine.ReplaceAllString(text, ""))
		}
	}
	if named || aside && readsEnv || sudo && local {
		users = append(users, asDocker...)
	}
	found, users = firstOnce(found), firstOnce(users)
	slices.SortStableFunc(found, func(a, b string) int { // a script that can use the name comes first: three are told
		return min(1, len(yamlEnd.FindString(a))) - min(1, len(yamlEnd.FindString(b)))
	})
	return found, volumes, texts, users, code
}

// SpeaksOfDocker: a command of the trial or its worker, or a file of the project that can lead a command, works with docker.
func SpeaksOfDocker(sp M) (says bool) {
	read := func(file, text string) { says = says || worksWithDocker.MatchString(file+"\n"+text) }
	commands := fmt.Sprint(sp["setup"], sp["preflight"], sp["verify"], sp["teardown"], sp["adapters"])
	if read("", commands); says {
		return true
	}
	key := fmt.Sprint(sp["path"], util.Get(sp, "task", "fixture_dir"), commands)
	if was, ok := docksRead.Load(key); ok && time.Since(was.(docks).at) < time.Minute {
		return was.(docks).says
	}
	fixedNames(sp, read)
	docksRead.Store(key, docks{says, time.Now()})
	return says
}

// docksRead: the page asks every few seconds, and a project can have thousands of files.
var docksRead sync.Map

type docks struct {
	says bool
	at   time.Time
}

// CountsAsWorkers stands before the cleanup of an attempt whose ajx was killed; "" for a trial without docker.
func CountsAsWorkers(sp M) string {
	if !SpeaksOfDocker(sp) {
		return ""
	}
	return "What came into docker while its worker worked can count as the worker's: then the cleanup removes it. "
}

// literalNames are the names that the text of this file gives to docker compose, as it looks. Whose -p it is has no end of spellings, and one that is
// missed costs the person their stack. So one can be another program's password, and is only told when docker has a project of that name.
func literalNames(text, file string) (names [][2]string) {
	if strings.Contains(text, "compose") || strings.Contains(text, "COMPOSE") {
		for _, m := range literalName.FindAllStringSubmatch(hashLine.ReplaceAllString(text, ""), -1) {
			words := composeWord.Split(m[1], -1)
			if m[2] == "" && m[4] == "" && !strings.Contains(m[0], "?=") && !composeVerb.MatchString(words[len(words)-1]) { // the default of a variable that ajx sets is not used
				names = append(names, [2]string{strings.ToLower(m[3]), file})
			}
		}
	}
	return names
}

// readByCleanup is what the [[teardown]] of an attempt in this workspace can read: the compose projects that a script or code names for sure,
// and each word, with its file. A plain command reads no file, and gets ajx's compose name.
func readByCleanup(sp, cell M, workspace string) (sure [][2]string, words map[string]string) {
	words, plain := map[string]string{}, true
	read := func(file, text string) {
		if strings.Contains(file, "/") { // compose takes the name of a subfolder
			text += "\n" + file
		}
		for _, word := range nameInText.FindAllString(text, -1) {
			if word = strings.ToLower(strings.TrimRight(word, ".-")); words[word] == "" {
				words[word] = file
			}
		}
		if !strings.Contains(filepath.Base(file), ".env") && !ofCI.MatchString(file) { // what those give does not win over ajx's name
			sure = append(sure, literalNames(text, file)...)
		}
	}
	auth, _ := AuthFor(sp, cell, "")
	for name, value := range WorkerEnv(sp, cell, auth) {
		if name != "PATH" && !strings.HasPrefix(name, "AJX_") {
			read("[env]", value)
		}
	}
	for _, cmd := range util.Maps(sp["teardown"]) {
		run := hashLine.ReplaceAllString(util.S(cmd["run"]), "")
		read("a teardown command", run)
		plain = plain && !slices.ContainsFunc(commandEnd.Split(run, -1), func(part string) bool { return !plainCommand.MatchString(part) })
	}
	if !plain {
		for _, cmd := range slices.Concat(util.Maps(sp["setup"]), util.Maps(sp["preflight"])) { // docker ps --filter name=shop | xargs docker rm
			read("a setup command", hashLine.ReplaceAllString(util.S(cmd["run"]), ""))
		}
		there, task := util.Copy(sp), util.Copy(util.MapOr(sp["task"]))
		there["task"], task["fixture_dir"] = task, workspace // what the worker or an edit changed counts
		fixedNames(there, read)
	}
	return sure, words
}

// CleanupDeletes says that a cleanup in this workspace can delete a compose project that code or a script names, and where; "" for none.
// Not the name: docker is not asked here, so it can be another program's password.
func CleanupDeletes(sp M, workspace string) string {
	sure, _ := readByCleanup(sp, M{}, workspace)
	if len(sure) == 0 {
		return ""
	}
	var names, files []string
	for _, name := range sure { // the first can be the one with the password
		if !slices.Contains(names, name[0]) {
			names, files = append(names, name[0]), append(files, name[1])
		}
	}
	files = firstOnce(files)
	return fmt.Sprintf("If docker still runs a compose project that is named in %s, the cleanup deletes what is in it, also what you put there. ", strings.Join(files[:min(3, len(files))], ", "))
}

// dockerSilent stands before the files that give the names when docker gave no answer about them in time.
const dockerSilent = "?"

// Found is a compose project, a container, a volume or a network that docker has, the file that names it, and the command that removes it.
type Found struct{ What, File, Remove string }

// NotTheAttempts is what the [[teardown]] of an attempt can delete and no attempt made for sure. since: when the attempt began.
// silent: docker is on and gave no whole answer in 10 seconds, or only root may ask it.
func NotTheAttempts(sp, cell M, workspace string, since time.Time) (found []Found, silent bool) {
	sure, words := readByCleanup(sp, cell, workspace)
	return askDockerFor(sp, sure, words, 10*time.Second, since)
}

// askDockerFor finds what docker has now that no attempt made for sure: under the compose projects of sure, and what came after since
// with a name in words. Docker is only asked, and only when there is a name.
func askDockerFor(sp M, sure [][2]string, words map[string]string, within time.Duration, since time.Time) (found []Found, silent bool) {
	docker := util.Which("docker")
	if len(sure)+len(words) == 0 || docker == "" {
		return nil, false
	}
	const project = "com.docker.compose.project"
	end, ours, told := time.Now().Add(within), map[string]bool{}, map[string]bool{}
	ask := func(args ...string) []string {
		if words == nil && args[1] != "inspect" {
			args = append(args, "--filter", "label="+project)
		}
		lines, whole := util.AskDocker(time.Until(end), docker, os.Environ(), args...)
		if !whole { // one that is off refuses at once, and deletes nothing either
			limit, stop := context.WithDeadline(context.Background(), end)
			defer stop()
			version := exec.CommandContext(limit, docker, "version", "--format", "{{.Server.MinAPIVersion}}") // podman has none, and answers other questions
			version.WaitDelay = time.Second
			said, err := version.CombinedOutput()
			silent = silent || err == nil || !time.Now().Before(end) || words["sudo"] != "" && strings.Contains(string(said), "permission denied")
			return nil
		}
		return lines
	}
	named := map[string]string{} // the file that names this project for sure
	for _, name := range slices.Backward(sure) {
		named[name[0]] = name[1]
	}
	tell := func(name, kind, item, remove string, late bool) { // of this project
		what, file := "compose project "+name, named[name]
		if file == "" && late {
			file = words[name]
		}
		if remove, item = remove+item, kind+item; file != "" {
			remove = "docker compose -p " + name + " down -v"
		} else if what = item; late {
			file = words[strings.ToLower(strings.TrimPrefix(item, kind))]
		}
		if file != "" && !told[what] && !told["compose project "+name] {
			told[what], found = true, append(found, Found{what, file, remove})
		}
	}
	ran := attemptTimes(util.S(util.Get(sp, "trial", "output_dir")))
	trial, fixture := Resolve(filepath.Dir(util.S(sp["path"]))), Resolve(util.S(util.Get(sp, "task", "fixture_dir")))
	for _, line := range ask("ps", "-a", "--format", `{{.Label "`+project+`"}} {{.Label "`+project+`.working_dir"}}`+"\t{{.CreatedAt}}\t{{.Names}}") {
		part := append(strings.Split(line, "\t"), "", "")
		name, folder, _ := strings.Cut(part[0], " ")
		made, err := DockerTime(part[1])
		// a compose file of the trial gives its own folder, not the workspace, and `docker run` none
		beside := folder == "" || util.S(util.Get(sp, "task", "fixture_dir")) == "" || !inside(Resolve(folder), fixture) || inside(Resolve(folder), trial) && inside(trial, fixture) && trial != fixture
		if inAttempt.MatchString(folder) || beside && err == nil && ran(made, false) {
			ours[name] = name != ""
		} else {
			tell(name, "container ", part[2], "docker rm -f ", err != nil || made.Add(time.Second).After(since)) // docker tells whole seconds
		}
	}
	var volumes []string
	for _, line := range ask("volume", "ls", "--format", `{{.Label "`+project+`"}} {{.Name}}`) {
		if name, volume, _ := strings.Cut(line, " "); named[name] != "" || words[name] != "" || words[strings.ToLower(volume)] != "" {
			volumes = append(volumes, volume)
		}
	}
	if len(volumes) > 0 {
		for _, line := range ask(append([]string{"volume", "inspect", "--format", `{{index .Labels "` + project + `"}} {{.CreatedAt}} {{.Name}}`}, volumes...)...) {
			part := append(strings.Split(line, " "), "", "")
			if made, err := util.ParseTS(part[1]); err != nil || !ran(made, ours[part[0]]) {
				tell(part[0], "volume ", part[2], "docker volume rm ", err != nil || made.Add(time.Second).After(since))
			}
		}
	}
	if words != nil { // a proxy before docker can keep the networks away, and then nobody removes one
		lines, whole := util.AskDocker(time.Until(end), docker, os.Environ(), "network", "ls", "--filter", "type=custom", "--format", "{{.ID}}\t{{.Name}}\t"+`{{.Label "`+project+`"}}`+"\t{{.CreatedAt}}")
		silent = silent || !whole && !time.Now().Before(end)
		for _, line := range lines {
			part := append(strings.Split(line, "\t"), "", "", "")
			if made, err := DockerTime(part[3]); err != nil || !ran(made, ours[part[2]]) {
				tell(part[2], "network ", part[1], "docker network rm ", err != nil || made.Add(time.Second).After(since))
			}
		}
	}
	return found[:min(3, len(found))], silent && len(found) == 0
}

// DockerTime reads the time that docker tells of a container or a network.
func DockerTime(text string) (time.Time, error) {
	return time.Parse("2006-01-02 15:04:05 -0700", strings.Join(append(strings.Fields(text), "", "", "")[:3], " "))
}

// attemptTimes tells whether a command or the worker of an attempt of the trial ran at a time, not only a report on it. A fresh start has an
// output folder beside the one before. Until when a killed one ran is not known, so that counts only with cut: a container of an attempt is there.
func attemptTimes(out string) func(made time.Time, cut bool) bool {
	windows := sync.OnceValues(func() (ran, cuts [][2]time.Time) {
		for _, folder := range util.GlobIn(filepath.Dir(out), "*") {
			times := readCommandTimes(folder, M{})
			ran, cuts = append(ran, times.ran...), append(cuts, times.cuts...)
			for _, a := range AllAttempts(folder) {
				from, err := util.ParseTS(util.S(util.Get(a.State, "execute", "started_at")))
				if to, open := util.ParseTS(util.S(util.Get(a.State, "execute", "stopped_at"))); err == nil && open == nil {
					ran = append(ran, [2]time.Time{from, to})
				} else if err == nil {
					cuts = append(cuts, [2]time.Time{from, time.Now()})
				}
			}
		}
		return ran, cuts
	})
	return func(made time.Time, cut bool) bool {
		ran, cuts := windows()
		in := func(w [2]time.Time) bool { return made.Add(time.Second).After(w[0]) && !made.After(w[1]) }
		return slices.ContainsFunc(ran, in) || cut && slices.ContainsFunc(cuts, in)
	}
}

// firstOnce keeps each name once, where it stood first.
func firstOnce(names []string) (out []string) {
	for _, name := range names {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
