package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/environments"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// While the commands of a trial run on this machine, a script of ajx (assets/docker-guard.sh) stands before docker in PATH. It does not run what
// would remove or stop a container or volume that is not of the attempt. Whose it is comes from lists of what docker has, taken before the first
// command and before the checks and the cleanup. Not covered, and told in the docs: a full path to docker, a command that sets PATH anew, a docker
// library, a container that has docker's socket, another machine's docker, podman. (Python: docker_guard.py.)

var attemptFolder = regexp.MustCompile(`/[0-9a-f]{10}(?:/|$)`)

// guardKey keeps the names of the person's things out of the reports.
func guardKey(words ...string) string {
	sum := sha256.Sum256([]byte(strings.ToValidUTF8(strings.Join(words, "\x00"), "?")))
	return hex.EncodeToString(sum[:])[:16]
}

// guardDocker makes the script stand before docker for the commands of a stage; the func ends their stage. at: prepare, verify or teardown. The folder
// stays until guardEnds: a setup can keep the path of docker, and a command goes on in the background. Ctx.Guarded puts it into the PATH of each command.
func (r *Run) guardDocker(ctx *plugin.Ctx, at string) func() {
	here := r.EnvironmentProfile == nil || util.S(r.EnvironmentProfile["backend"]) == "local"
	commands := here && commandsOfAjx(r.Spec)
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		commands = commands || slices.ContainsFunc(util.Maps(r.Spec[key]), func(cmd M) bool {
			return util.Truthy(cmd["run"]) && (here || util.S(cmd["location"]) == "host")
		})
	}
	r.afterDocker, r.guardAsked, r.guardMissing = func() {}, true, nil
	docker, env, path := r.dockerHere(ctx)
	if !commands || docker == "" {
		return func() {}
	}
	if at == "teardown" { // one that was only slow before is asked once more: without an answer nothing is removed
		r.dockerHangs = false
	}
	r.dockerIs = ""
	r.dockerIsRight(docker, env)
	r.dockerFrom, r.preparedHere = util.OrStr(r.dockerFrom, util.Now()), r.preparedHere || at == "prepare"
	theirs, answered := r.lookAtDocker(docker, env, at == "prepare")
	if !answered && !r.dockerHangs {
		if says, _ := util.AskDocker(2*time.Second, docker, env, "--version"); strings.Contains(strings.Join(says, " "), "podman") { // it does not know these questions
			if at == "prepare" && r.trialSays(saysDocker, "setup", "preflight", "verify", "teardown") {
				r.Log(fmt.Sprintf("[%s] NOTE docker is podman here, and ajx does not stand before podman: a command that removes your own container or volume is not stopped", r.RunID))
			}
			return func() {}
		}
	}
	if r.guardFolder == "" {
		r.dropGuards() // of an ajx that was killed
		r.guardFolder = filepath.Join(resolvePath(r.RunDir), guardName)
	}
	since := ""
	if prepare := util.MapOr(util.Get(r.State, "stages", "prepare")); r.EnvironmentProfile != nil && r.State["docker_seen"] == nil { // its commands cannot be given another docker: they name it themselves, and ajx asked the usual one, in vain
		since = min(util.OrStr(util.S(prepare["started_at"]), util.S(prepare["at"]), firstGuard), firstGuard) // of this run: its attempts can share a stack
	}
	server := util.S(util.Map(r.State["docker_seen"])["server"])
	moved := server != "" && r.dockerIs != "" && r.dockerIs != server
	stands := map[bool]string{true: "teardown", false: at}[moved]
	if moved { // the age of each thing tells there, and a check removes nothing older either
		if since = r.begins(); at != "teardown" && r.usesDocker() {
			r.Log(fmt.Sprintf("[%s] WARNING %s. The commands of this stage reach that one", r.RunID, r.dockerMoved(docker, env, r.dockerIs)))
		}
	}
	if at != "teardown" && (moved || r.dockerHangs) { // there the script holds each command that names no docker itself
		server = ""
	} else if server != "" && r.dockerHangs { // the script would wait for it too
		server = "slow"
	}
	list := ""
	for _, line := range theirs {
		list += line + "\n"
	}
	r.guardFiles = map[string]string{"theirs": list}
	if r.guardForget("silent"); !answered {
		r.guardFiles["silent"] = ""
	}
	for _, name := range []string{"docker", "docker-compose"} {
		if util.WhichIn(name, map[string]string{"PATH": path}) != "" {
			r.guardFiles[name] = " ajx_at=" + stands + " ajx_own=" + util.ShellQuote(util.OrStr(util.S(r.State["compose_project"]), "?")) + " ajx_since=" + util.ShellQuote(since) +
				" ajx_began=" + util.ShellQuote(r.begins()) + " ajx_server=" + util.ShellQuote(server) + " ajx_usual=" + util.ShellQuote(dockerUsual(env)) + "\n" + res.MustText("assets/docker-guard.sh")
		}
	}
	err := r.makeGuard()
	alone := err == nil && r.guardAlone != nil // the one in the reports can be deleted while the cleanup works
	if alone {
		err = r.guardAlone
	}
	if at == "prepare" && r.dockerNoted && r.notesFail() != "" { // before the first worker
		r.Log(fmt.Sprintf("[%s] WARNING %s. Until that is right the cleanup holds each docker container, volume and network that a worker makes under a fixed name, and you remove it yourself", r.RunID, r.notesFail()))
	}
	if err != nil && at == "teardown" && moved && !alone {
		r.guardMissing = r.heldDocker(elsewhere)
	} else if err != nil && at == "teardown" && (!answered || len(theirs) > 0) { // the one place where a docker command can take what is not the attempt's: the person looks first
		what := "docker gave ajx no whole answer"
		if answered {
			if what = "docker has what this attempt did not make: " + strings.Join(theirs[:min(3, len(theirs))], ", "); len(theirs) > 3 {
				what += fmt.Sprintf(" and %d more", len(theirs)-3)
			}
		}
		r.guardMissing = M{"why": fmt.Sprintf("ajx cannot stand before docker (%v), and %s. So the cleanup could remove your own containers or volumes", err, what),
			"step": fmt.Sprintf("Look what the cleanup would remove. If that is only the attempt's own, type `%s %s`", spec.Stays, util.ShellQuote(ctx.Workspace))}
	} else if err != nil && !alone {
		r.tellNoGuard(err)
	}
	if err != nil && !alone {
		return func() {}
	}
	r.afterDocker = func() { // after a command of a setup or a check: what it brought is the attempt's, and what was not run is told, also when the command hid it
		if names := r.guardHeld(); names == elsewhere {
			r.Log(fmt.Sprintf("[%s] WARNING a docker command was not run: docker leads to another server than before, so it can reach what is yours there", r.RunID))
		} else if names != "" {
			r.Log(fmt.Sprintf("[%s] WARNING %s", r.RunID, strings.Replace(util.S(r.heldDocker(names)["why"]), " of the cleanup", "", 1)))
		}
		r.setupSwitched(docker, env)
		if seen := util.Map(r.State["docker_seen"]); seen != nil && seen["named"] == nil && r.guardDid("named") {
			seen["named"] = true // commands of the trial say themselves which docker: nothing is asked before them
			_ = r.save()
		}
		if r.guardDid("brought") {
			r.lookAtDocker(docker, env, false)
		}
	}
	return func() {
		r.afterDocker()
		r.guardForget("switched") // the worker's switch is another matter
	}
}

// commandsOfAjx: the trial has a command that ajx starts by itself, where the worker runs.
func commandsOfAjx(sp M) bool {
	return util.Truthy(util.Get(sp, "trial", "product_version_cmd")) || util.Truthy(util.Get(sp, "task", "identity_cmd"))
}

// dockerHere is the docker that the commands on this machine find, "" for none, what it gets, and all their places for programs.
func (r *Run) dockerHere(ctx *plugin.Ctx) (docker string, env []string, path string) {
	if r.EnvironmentProfile != nil { // its commands have one of two PATHs, and nothing of the person's that leads to another docker (environments.HostEnvChecked)
		ways := []string{util.OrStr(ctx.CheckEnv["PATH"], environments.ContainerPath), os.Getenv("PATH"), environments.ContainerPath}
		for _, key := range []string{"teardown", "setup", "preflight", "verify"} {
			if cmds := util.Maps(r.Spec[key]); len(cmds) > 0 && !(key == "verify" && commandsOfAjx(r.Spec)) {
				if util.S(cmds[0]["location"]) == "host" || util.S(r.EnvironmentProfile["backend"]) != "local" {
					ways[0], ways[1] = ways[1], ways[0]
				}
				break // when the two have another docker each, that of the cleanup is asked
			}
		}
		path = strings.Join(slices.DeleteFunc(ways, func(way string) bool { return way == "" }), ":")
		return dockerIn(path), []string{"PATH=" + path, "HOME=/nonexistent"}, path
	}
	vars := util.ChildEnv(ctx.CheckEnv, ctx.CommandsUnset())
	if _, set := vars["PATH"]; !set {
		vars["PATH"] = util.ShellPath
	}
	return dockerIn(vars["PATH"]), util.EnvList(vars), vars["PATH"]
}

// guardNow gives the folders for the command that starts now, "" when it needs none. An earlier one can have removed the reports, and the folder in them.
func (r *Run) guardNow(ctx *plugin.Ctx) string {
	if !r.guardAsked { // no stage has asked: a version command after a cleanup that was held
		r.guardDocker(ctx, "verify")
	}
	if slices.ContainsFunc(r.guardPlaces(), func(place string) bool {
		return !exists(filepath.Join(place, "docker")) || !exists(filepath.Join(place, "theirs"))
	}) {
		if err := r.makeGuard(); err != nil {
			r.tellNoGuard(err)
		}
	}
	return r.guardPath()
}

var firstGuard = util.Now() // no command of this process began before

const guardName, lostList, dockerWaits = "docker-guard", "lost", 5 * time.Second

// makeGuard writes the folder: in the reports, or in a folder of its own where that one cannot serve. Without any the commands run as ever: the caller says it.
func (r *Run) makeGuard() error {
	err := r.writeGuard(r.guardFolder, r.guardAlso)
	if err != nil {
		if made, failed := os.MkdirTemp(tempFolder(), "ajx-"+guardName+"-"); failed == nil {
			r.State["docker_guard"], r.guardFolder = made, made
			_ = os.Chmod(made, 0o755)
			if r.StatePath != "" {
				_ = r.save()
			}
			err = r.writeGuard(made, r.guardAlso)
		}
	}
	if err != nil {
		r.dropGuards()
		r.guardFolder, r.guardAlso = "", ""
	} else if r.guardAlso == "" || r.writeGuard(r.guardAlso, r.guardFolder) != nil {
		if r.guardAlone = r.makeAlso(); r.guardAlone == nil {
			err = r.writeGuard(r.guardFolder, r.guardAlso) // each knows the other
		}
	}
	return err
}

func (r *Run) tellNoGuard(err error) {
	if !r.guardTold {
		r.guardTold = true
		r.Log(fmt.Sprintf("[%s] WARNING ajx cannot stand before docker in this attempt, so a command that removes your own container or volume is not stopped: %v", r.RunID, err))
	}
}

func (r *Run) writeGuard(folder, also string) error {
	if strings.ContainsRune(folder, os.PathListSeparator) {
		return fmt.Errorf("no folder with a : in its name can stand in PATH: %s", folder)
	}
	if info, err := os.Lstat(folder); err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(folder) // never into another folder
	}
	err := os.MkdirAll(folder, 0o777)
	fresh := filepath.Join(folder, "new")
	for name, text := range r.guardFiles {
		if strings.HasPrefix(name, "docker") {
			text = "#!/bin/sh\nset +eu\najx_dir=" + util.ShellQuote(folder) + " ajx_also=" + util.ShellQuote(also) + text
		}
		if err == nil {
			err = os.WriteFile(fresh, []byte(text), 0o755)
		}
		if err == nil {
			err = os.Rename(fresh, filepath.Join(folder, name)) // a command in the background can ask now
		}
	}
	if err == nil && syscall.Access(filepath.Join(folder, "docker"), 1) != nil {
		err = fmt.Errorf("no program can be started from %s", folder) // a disk mounted with noexec: a shell goes on to the next docker
	}
	return err
}

// Outside stands before docker for the commands that a trial starts outside an attempt: those of doctor, and the version command. No attempt made
// anything there, so all that docker has before the first of them is the person's.
type Outside struct {
	Tmp   string            // a folder that the caller removes
	Say   func(text string) // tells the person, before the command, that it cannot stand
	runs  map[string]*Run
	since string // the first command
}

var dockerHung atomic.Bool

// Guard is a plugin.GuardFunc.
func (o *Outside) Guard(env map[string]string) string {
	if o.since == "" {
		o.since = util.Now()
	}
	key := env["DOCKER_HOST"] // which docker answers: two homes without docker's settings lead to one
	if key == "" {
		settings := util.ReadMap(filepath.Join(util.OrStr(env["DOCKER_CONFIG"], filepath.Join(env["HOME"], ".docker")), "config.json"))
		key = "context " + util.OrStr(env["DOCKER_CONTEXT"], util.S(settings["currentContext"]), "default")
	}
	r, asked := o.runs[key]
	if !asked {
		docker, list := dockerIn(env["PATH"]), util.EnvList(env)
		var theirs []string
		answered := docker != "" && !dockerHung.Load() // once is enough for a process
		if docker == "" {
			return ""
		}
		for _, words := range [][]string{{"ps", "-a", "--format", "container {{.Names}}"}, {"volume", "ls", "--format", "volume {{.Name}}"}, {"network", "ls", "--format", "network {{.Name}}"}, {"--version"}} {
			if began := time.Now(); answered {
				lines, whole := util.AskDocker(10*time.Second, docker, list, words...)
				if time.Since(began) >= 10*time.Second {
					dockerHung.Store(true)
				}
				if words[0] == "--version" && strings.Contains(strings.Join(lines, " "), "podman") {
					return ""
				} else if words[0] != "--version" {
					for _, line := range lines {
						if !dockersOwn(strings.TrimPrefix(line, "network ")) {
							theirs = append(theirs, line)
						}
					}
					answered = whole
				}
			}
		}
		tmp, _ := filepath.Abs(o.Tmp)
		r = &Run{RunDir: filepath.Join(tmp, fmt.Sprint("docker", len(o.runs))), State: M{}}
		r.guardFolder, r.guardFiles = filepath.Join(r.RunDir, guardName), map[string]string{"theirs": strings.Join(append(theirs, ""), "\n")}
		if !answered {
			r.guardFiles["silent"] = ""
		}
		script := " ajx_at=prepare ajx_own='?' ajx_since=" + util.ShellQuote(o.since) + "\n" + res.MustText("assets/docker-guard.sh")
		r.guardFiles["docker"], r.guardFiles["docker-compose"] = script, script
		if err := r.makeGuard(); err != nil && len(theirs) > 0 {
			o.Say(fmt.Sprintf("WARNING ajx cannot stand before docker here, so a command that removes your own container or volume is not stopped: %v", err))
		}
		if o.runs == nil {
			o.runs = map[string]*Run{}
		}
		o.runs[key] = r
	}
	return r.guardPath()
}

// Guarded is Ctx.Guarded for a command without a Ctx.
func (o *Outside) Guarded(env map[string]string) map[string]string {
	return (&plugin.Ctx{DockerGuard: o.Guard}).Guarded(env)
}

// Held says what commands since the last call would have removed; "".
func (o *Outside) Held() string {
	for _, r := range o.runs {
		if names := r.guardHeld(); names == "silent" {
			return "a docker command was not run: docker gave ajx no whole answer before it, so ajx cannot tell what is yours"
		} else if names == lostList {
			return "a docker command was not run: the list of what docker had before is gone, so ajx cannot tell what is yours"
		} else if names != "" {
			return "a docker command was not run, because it would remove or stop what was there before: " + names + ". An earlier doctor or attempt can have left it: look, and remove it yourself if so"
		}
	}
	return ""
}

func (o *Outside) Ends() {
	for _, r := range o.runs {
		r.dropGuards()
	}
}

// guardEnds stands at the end of all that a run does with an attempt.
func (r *Run) guardEnds() {
	if r.guardFolder != "" {
		r.afterDocker()
	}
	if r.done("prepare") && r.Status("teardown") == "" { // the next ajx goes on from here. A preparation that failed is done anew, with a list of its own
		r.seeDocker()
	}
	r.dropGuards() // also those of an ajx that was killed
	r.guardFolder, r.guardAlso = "", ""
	r.noteDocker(true)
}

// tempFolder: TMPDIR may be relative, and the commands work elsewhere.
func tempFolder() string {
	folder, _ := filepath.Abs(os.TempDir())
	return folder
}

func (r *Run) dropGuards() {
	removeGuard(filepath.Join(r.RunDir, guardName))
	if r.guardAlso != "" {
		removeGuard(r.guardAlso)
		if home := dockerHome(false); home != "" { // a trial without docker leaves nothing in the home
			if entries, err := os.ReadDir(home); err == nil && len(entries) == 1 && entries[0].Name() == ".gitignore" {
				_, _ = os.Remove(filepath.Join(home, ".gitignore")), os.Remove(home)
			}
		}
	}
	if made := util.S(r.State["docker_guard"]); filepath.Dir(made) == tempFolder() && strings.HasPrefix(filepath.Base(made), "ajx-"+guardName+"-") {
		removeGuard(made)
	}
}

func removeGuard(folder string) {
	if info, err := os.Lstat(folder); err == nil && info.IsDir() {
		_ = os.Chmod(folder, 0o700) // a command can have closed it
	}
	_ = os.RemoveAll(folder)
}

// guardHeld is what a command since the last call would have removed and was not run: names, "silent" when docker had not answered; "".
func (r *Run) guardHeld() string {
	asks := func(place string) bool { return len(util.GlobIn(place, "[0-9]*")) > 0 }
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && slices.ContainsFunc(r.guardPlaces(), asks); { // one in the background still asks docker
		time.Sleep(20 * time.Millisecond)
	}
	if !r.guardDid("held") {
		return ""
	}
	var text []byte
	for _, place := range r.guardPlaces() {
		part, _ := os.ReadFile(filepath.Join(place, "held"))
		text = append(text, part...)
	}
	r.guardForget("held")
	if len(text) == 0 { // no room on the disk
		return lostList
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		if line == "silent" || line == lostList || line == elsewhere {
			return line
		} else if !slices.Contains(names, line) {
			names = append(names, line)
		}
	}
	return strings.Join(names, ", ")
}

// heldDocker says why a cleanup is not confirmed when docker, or the script before it, holds what this attempt may not have made.
func (r *Run) heldDocker(names string) M {
	if names == "silent" {
		return M{"why": "docker gave ajx no whole answer, so ajx cannot tell whether the cleanup would delete your own containers or volumes", "step": "Wait until docker answers"}
	}
	if names == lostList {
		return M{"why": "the list of what docker had before this attempt was gone while the cleanup ran, or the disk was full, so ajx cannot tell whether the cleanup would delete your own containers or volumes",
			"step": "Look at what is left with `docker ps -a` and `docker volume ls`"}
	}
	if names == elsewhere {
		docker, env := r.dockerNow()
		now := util.OrStr(r.whichDocker(docker, env), "unknown")
		back, then := "Lead docker back to that server", util.WithoutPassword(util.S(util.Map(r.State["docker_seen"])["at"]))
		if name, _, _ := strings.Cut(then, " ("); name != "" && !strings.HasPrefix(r.whereDocker(docker, env, now), name+" (") {
			back += " (`docker context use " + util.ShellQuote(name) + "`)"
		}
		return M{"why": r.dockerMoved(docker, env, now) + ". So the cleanup would miss what this attempt made there, and could remove your own things here", "step": back,
			"or": "If it is right as it is today, first type `touch " + util.ShellQuote(r.rightDocker(now)) + "`: the cleanup works here then, and what this attempt made there stays"}
	}
	own := util.S(r.State["compose_project"])
	if own != "" {
		own = "`docker compose -p " + own + " down -v`"
	}
	of, uses := map[string]string{}, map[string]string{}
	for _, each := range strings.Split(names, ", ") {
		kind, name, _ := strings.Cut(each, " ")
		of[kind], uses[kind] = of[kind]+" "+name, uses[kind]+" --filter "+kind+"="+name
	}
	look, containers, rest := "", of["container"], ""
	for _, kind := range []string{"volume", "network"} { // docker removes none that a container uses
		if of[kind] != "" {
			look += "look with `docker ps -a" + uses[kind] + "` what uses it, then "
			containers, rest = containers+" $(docker ps -aq"+uses[kind]+")", rest+"; docker "+kind+" rm"+of[kind]
		}
	}
	why := "a docker command of the cleanup was not run, because it would remove or stop what this attempt did not make: " + names
	if r.notesOff != "" {
		why += ". It may be the attempt's: " + r.notesOff + ", so ajx holds all that has neither its run token nor its workspace's name"
	}
	if r.guardDid("named") {
		look = "give each docker command here the `--context`, `-H` or variable that the cleanup command which names this runs with, if any, " + look
	}
	return M{"why": why,
		"step": "Look at it with `docker ps -a`, `docker volume ls` and `docker network ls`: it can be yours, or left by `ajx doctor`, by the worker of an earlier attempt of this trial, or by this one itself (in an earlier try, before ajx was killed, or by work in the background)", "own": own,
		"or": look + "remove it with `docker rm -f" + containers + rest + "`"}
}

// dockersOwn: docker has this network by itself.
func dockersOwn(name string) bool {
	return slices.Contains([]string{"bridge", "host", "none", "docker_gwbridge", "ingress"}, name)
}

// seeDocker looks where no command of a stage does: before a worker, and at the end. A trial without docker is asked nothing.
func (r *Run) seeDocker() {
	if seen := util.Map(r.State["docker_seen"]); util.S(seen["server"]) != "" {
		docker, env := r.dockerNow()
		if docker != "" {
			r.lookAtDocker(docker, env, false)
		}
	}
}

// lookAtDocker lists what docker has and gives what of it is not of the attempt: "container NAME", "volume NAME", "network NAME". first: before the first command
// of the attempt. What came after the last look of the ajx before this one, while none worked on the attempt, is not of it either. When a command since the last look has made something ("brought"), what is new is the attempt's. answered: docker did.
func (r *Run) lookAtDocker(docker string, env []string, first bool) (found []string, answered bool) {
	if r.dockerHangs {
		return nil, false
	}
	began, whole := time.Now(), true
	ask := func(args ...string) (rows [][]string) {
		if !whole {
			return nil
		}
		var lines []string
		lines, whole = util.AskDocker(dockerWaits, docker, env, args...)
		for _, line := range lines {
			rows = append(rows, append(strings.Split(line, "\t"), "", "", "", ""))
		}
		return rows
	}
	containers := ask("ps", "-a", "--no-trunc", "--format", "{{.ID}}\t{{.Names}}\t"+`{{.Label "`+composeProject+`"}}`+"\t"+`{{.Label "`+composeProject+`.working_dir"}}`+"\t{{.CreatedAt}}")
	volumes := ask("volume", "ls", "-q")
	if whole && len(volumes) > 0 {
		words := []string{"volume", "inspect", "--format", "{{.Name}}\t" + `{{index .Labels "` + composeProject + `"}}` + "\t{{.CreatedAt}}"}
		for _, row := range volumes {
			words = append(words, row[0])
		}
		volumes = ask(words...)
		whole = len(volumes) > 0 // one can be gone by now: the answer has the others. Whose it is nobody knows
		for _, name := range words[4:] {
			if !slices.ContainsFunc(volumes, func(row []string) bool { return row[0] == name }) {
				found = append(found, "volume "+name)
			}
		}
	}
	answers := whole
	networks := ask("network", "ls", "--no-trunc", "--format", "{{.ID}}\t{{.Name}}\t"+`{{.Label "`+composeProject+`"}}`+"\t{{.CreatedAt}}")
	if answers && !whole && time.Since(began) < dockerWaits { // a proxy before docker can keep them away, and then nobody removes one
		networks, whole = nil, true
	}
	if !whole {
		r.dockerHangs = time.Since(began) >= dockerWaits // not waited for at each stage
		return nil, false
	}
	seen := util.Map(r.State["docker_seen"])
	if was := util.S(seen["server"]); was != "" {
		if r.dockerIs = r.whichDocker(docker, env); r.dockerIs != was { // the lists of the first one say nothing here
			return nil, false
		}
	}
	brought, grown := r.guardDid("brought"), false
	last, listed := seen["last"]
	again := r.dockerKnown == nil && (listed || !r.preparedHere) // the first look of this ajx at an attempt of the one before. That one can have got no list: docker was off
	late := !first && (seen == nil || seen["late"] == true)      // no list from before the first command: docker was off then, so only the age of a thing tells
	prepare := util.MapOr(util.Get(r.State, "stages", "prepare"))
	begins, err := util.ParseTS(util.OrStr(util.S(prepare["started_at"]), util.S(prepare["at"])))
	old := func(made time.Time, bad error) bool {
		return late && err == nil && bad == nil && made.Add(time.Second).Before(begins)
	}
	known := r.dockerKnown
	start, err1 := util.ParseTS(util.S(util.Get(r.State, "execute", "started_at")))
	stop, err2 := util.ParseTS(util.S(util.Get(r.State, "execute", "stopped_at"))) // not known when ajx was killed and the worker did not end by itself: what came then can be the person's
	byWorker := func(made time.Time, bad error) bool {                             // docker tells whole seconds
		return err1 == nil && err2 == nil && bad == nil && made.Add(time.Second).After(start) && !made.After(stop)
	}
	from, _ := util.ParseTS(r.dockerFrom) // of the commands of this ajx: docker can have been off before them
	fresh := func(key string, made time.Time, bad error) bool {
		if known != nil {
			return brought && !known[key]
		} else if again {
			return brought && bad == nil && made.Add(time.Second).After(from)
		}
		return brought && late && err == nil && bad == nil && !old(made, bad)
	}
	set := func(into map[string]bool, keys any) map[string]bool {
		for _, key := range util.Strings(keys) {
			into[key] = true
		}
		return into
	}
	met := set(map[string]bool{}, seen["met"]) // in the stack of another attempt: not this one's, but its note says nothing against that one
	theirs, ours := set(map[string]bool{}, seen["theirs"]), set(map[string]bool{}, seen["ours"])
	r.noteDocker(false)                                           // a disk that is full by now shows only so
	r.notesOff = util.OrStr(util.S(seen["notes"]), r.notesFail()) // what was missed meanwhile stays unknown when it is right again
	blind := r.notesOff != ""                                     // then only what is surely the attempt's is not held
	notes := r.dockerNotes(first || again || blind)               // of all attempts, also of other trials
	before := set(set(set(map[string]bool{}, last), seen["theirs"]), seen["ours"])
	// earlier: what those of this trial made; left: what any made; notIts: what was there before another one
	earlier, left, notIts := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for name, each := range notes {
		if set(left, each["ours"]); each["same"] == true {
			set(earlier, each["ours"])
		}
		if name != util.S(r.State["compose_project"]) {
			set(notIts, each["theirs"])
		}
	}
	own, root := util.S(r.State["compose_project"]), resolvePath(util.S(util.Get(r.Spec, "trial", "workspace_root")))
	used := false                                      // something of the attempt is there
	whose, now := map[string]bool{}, map[string]bool{} // whose: a compose project that is there; true: not the attempt's
	killed := map[string]bool{}                        // the attempt that has it did not come to its end: whose a thing in it is nobody can say for it
	mine, busy := map[string]bool{}, map[string]bool{} // of these: this attempt has a container in it, or another one that is at work now
	homes := []string{own}                             // the names of its workspaces
	for _, folder := range util.Strings(r.State["earlier_workspaces"]) {
		homes = append(homes, strings.ToLower(filepath.Base(folder)))
	}
	names := append(slices.Clone(homes), util.S(r.State["run_token"]))
	named := func(name string) bool {
		return slices.ContainsFunc(names, func(each string) bool { return each != "" && strings.Contains(name, each) })
	}
	gap := func(name, key string, made time.Time, bad error) bool { // it came while no ajx worked on the attempt
		since := again && !before[key] && !fresh(key, made, bad) && !byWorker(made, bad) && !named(name)
		r.dockerGap = r.dockerGap || since
		return since
	}
	tell := func(thing string, key string, isTheirs bool) {
		if isTheirs {
			theirs[key], found = true, append(found, thing)
		}
	}
	for _, row := range containers {
		names := strings.Split(row[1], ",")
		name := names[max(0, slices.IndexFunc(names, func(each string) bool { return !strings.Contains(each, "/") }))]
		id, where := guardKey("container", row[0]), ""
		key := id
		if row[2] != "" { // compose makes the person's container anew under its name and project; one of `docker run` is another one then
			key = guardKey("container", name, row[2])
		}
		if row[3] != "" {
			where = resolvePath(row[3])
		}
		now[id] = true
		inAttempt, its := row[2] != "" && row[2] == own, row[2] != "" && row[2] == own
		var note M // of the attempt that started it
		if strings.HasPrefix(where, root+"/") && attemptFolder.MatchString(where) {
			inAttempt = true
			for _, part := range strings.Split(strings.ToLower(where[len(root)+1:]), "/") {
				its = its || slices.Contains(homes, part)
				if note == nil {
					note = notes[part]
				}
			}
		}
		used = used || inAttempt
		made, bad := spec.DockerTime(row[4])
		grown = grown || !known[id]
		if fresh(id, made, bad) && !theirs[key] && !inAttempt {
			ours[id] = true
		}
		isTheirs := gap(name, id, made, bad) || first || where != "" || old(made, bad) || blind && !named(name)
		if inAttempt { // compose makes a container anew: under this name the person had one when that attempt began, or nobody knows
			isTheirs = !its && (note == nil || note["late"] == true || slices.Contains(util.Strings(note["theirs"]), key))
		}
		isTheirs = theirs[key] || isTheirs && !ours[id] && !earlier[id]
		tell("container "+name, key, isTheirs)
		if row[2] != "" {
			whose[row[2]] = whose[row[2]] || isTheirs
			killed[row[2]] = killed[row[2]] || !its && note["over"] != true && !atWork(note)
			mine[row[2]], busy[row[2]] = mine[row[2]] || its, busy[row[2]] || !its && atWork(note)
		}
	}
	look := func(kind, name, project, key string, made time.Time, err error) {
		if now[key] = true; project != "" && project == own {
			used = true
			return
		}
		others, there := whose[project]
		if !there || others || killed[project] {
			delete(met, key)
		}
		if fresh(key, made, err) && !theirs[key] && !others { // also when another attempt saw it first, half made: its next look sees whose it is
			ours[key] = true
		}
		since := gap(name, key, made, err)
		if there && !others && mine[project] && !first && !since && !blind && !theirs[key] && !notIts[key] && !old(made, err) { // the worker can have made it, or the person: only this attempt takes it for its own
			return
		}
		if (byWorker(made, err) || blind && !notIts[key]) && !theirs[key] && !others && named(name) {
			return // its worker named it after its workspace or run token: another attempt that began meanwhile can have met it
		}
		// An attempt made it. A volume that was there without a container the person can have used since.
		if ours[key] || earlier[key] || !blind && left[key] && !notIts[key] && (kind == "network" || there && !others && !theirs[key]) {
			delete(theirs, key)
			return
		}
		isTheirs := first || since || old(made, err)
		if project != "" && there { // a container of an attempt says nothing about data that was there before it
			if isTheirs = isTheirs || others || !busy[project]; (first || since) && !others && !killed[project] && !theirs[key] {
				met[key] = true
			}
		} else if project != "" {
			isTheirs = first || !byWorker(made, err)
		}
		tell(kind+" "+name, key, theirs[key] || isTheirs || notIts[key] || blind) // more than one attempt met it, and ajx did not see this one make it
	}
	for _, row := range volumes {
		made, err := util.ParseTS(row[2])
		look("volume", row[0], row[1], guardKey("volume", row[0], row[2]), made, err) // one that was removed and made again is another one
	}
	for _, row := range networks {
		if !dockersOwn(row[1]) {
			made, err := spec.DockerTime(row[3])
			look("network", row[1], row[2], guardKey("network", row[1], row[0]), made, err)
		}
	}
	if brought && (known == nil || grown || !r.guardDid("later")) { // an `up` in the background can have made no container yet
		r.guardForget("brought", "later")
	}
	r.dockerKnown = maps.Clone(now)
	record := util.Copy(seen)
	if seen == nil {
		record = M{"trial": r.trialKey()}
	}
	if late {
		record["late"] = true
	}
	if blind {
		record["notes"] = r.notesOff
	}
	if used = used || brought; used {
		record["used"] = true
	}
	r.dockerNoted = r.dockerNoted || used || first && spec.SpeaksOfDocker(r.Spec)
	if seen["server"] == nil && r.EnvironmentProfile == nil && (used || first && r.dockerNoted) { // a trial without docker is asked nothing
		began := time.Now()
		if r.dockerIs = r.whichDocker(docker, env); time.Since(began) > dockerQuick { // it would be waited for again and again
			r.dockerIs, r.dockerHangs = "", false
		}
		record["server"], record["at"] = r.dockerIs, r.whereDocker(docker, env, r.dockerIs)
	}
	for _, keys := range []map[string]bool{theirs, ours} { // on record already
		maps.DeleteFunc(now, func(key string, _ bool) bool { return keys[key] })
	}
	for name, keys := range map[string]map[string]bool{"theirs": theirs, "ours": ours, "met": met, "last": now} {
		record[name] = anyList(slices.Sorted(maps.Keys(keys)))
	}
	if seen == nil || record["server"] != seen["server"] || record["used"] != seen["used"] || record["notes"] != seen["notes"] || util.Compact(record["last"]) != util.Compact(last) || len(met) != len(util.List(seen["met"])) || len(theirs) != len(util.List(seen["theirs"])) || len(ours) != len(util.List(seen["ours"])) {
		r.State["docker_seen"] = record
		_ = r.save()
	}
	r.noteDocker(false)
	return found, true
}
