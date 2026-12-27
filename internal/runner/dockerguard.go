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
	"time"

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

// guardDocker puts the script first in the PATH of these commands; the func ends their stage. at: prepare, verify or teardown. The folder stays until
// guardEnds: a setup can keep the path of docker, and a command goes on in the background.
func (r *Run) guardDocker(ctx *plugin.Ctx, at string) func() {
	commands := false
	for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
		commands = commands || slices.ContainsFunc(util.Maps(r.Spec[key]), func(cmd M) bool { return util.Truthy(cmd["run"]) })
	}
	path, set := ctx.CheckEnv["PATH"]
	if !set || path == "" {
		path = os.Getenv("PATH")
	}
	r.afterDocker = func() {}
	docker, folder := dockerIn(path), filepath.Join(resolvePath(r.RunDir), "docker-guard")
	if r.EnvironmentProfile != nil || !commands || docker == "" || strings.ContainsRune(folder, os.PathListSeparator) { // no such folder can stand in PATH
		return func() {}
	}
	_, env := r.dockerOf(ctx)
	r.dockerWaits = 2 * time.Second
	if at == "teardown" { // one that was only slow before is asked once more, and longer: without an answer nothing is removed
		r.dockerHangs, r.dockerWaits = false, 5*time.Second
	}
	theirs, answered := r.lookAtDocker(docker, env, at == "prepare")
	if !answered && !r.dockerHangs {
		if says, _ := util.AskDocker(2*time.Second, docker, env, "--version"); strings.Contains(strings.Join(says, " "), "podman") { // it does not know these questions
			return func() {}
		}
	}
	if r.guardFolder == "" {
		removeGuard(folder) // of an ajx that was killed
	}
	list := ""
	for _, line := range theirs {
		list += line + "\n"
	}
	r.guardFolder, r.guardFiles = folder, map[string]string{"theirs": list}
	if _ = os.Remove(filepath.Join(folder, "silent")); !answered {
		r.guardFiles["silent"] = ""
	}
	text := "#!/bin/sh\nG=" + util.ShellQuote(folder) + " AT=" + at + " OWN=" + util.ShellQuote(util.OrStr(util.S(r.State["compose_project"]), "?")) + "\n" + res.MustText("assets/docker-guard.sh")
	for _, name := range []string{"docker", "docker-compose"} {
		if util.WhichIn(name, map[string]string{"PATH": path}) != "" {
			r.guardFiles[name] = text
		}
	}
	if !r.makeGuard() {
		return func() {}
	}
	ctx.CheckEnv = util.MergeEnv(ctx.CheckEnv, map[string]string{"PATH": folder + string(os.PathListSeparator) + path})
	r.afterDocker = func() { // after a command of a setup or a check: what it brought is the attempt's, and what was not run is told, also when the command hid it
		if names := r.guardHeld(); names != "" {
			r.Log(fmt.Sprintf("[%s] WARNING %s", r.RunID, strings.Replace(util.S(r.heldDocker(names)["why"]), " of the cleanup", "", 1)))
		}
		if r.guardFolder != "" && exists(filepath.Join(folder, "brought")) {
			r.lookAtDocker(docker, env, false)
		}
	}
	return r.afterDocker
}

// makeGuard writes the folder. Where that cannot be done the commands run as ever: what this ajx knows without it decides.
func (r *Run) makeGuard() bool {
	if info, err := os.Lstat(r.guardFolder); err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(r.guardFolder) // never into another folder
	}
	err := os.MkdirAll(r.guardFolder, 0o777)
	fresh := filepath.Join(r.guardFolder, "new")
	for name, text := range r.guardFiles {
		if err == nil {
			err = os.WriteFile(fresh, []byte(text), 0o755)
		}
		if err == nil {
			err = os.Rename(fresh, filepath.Join(r.guardFolder, name)) // a command in the background can ask now
		}
	}
	if err != nil {
		r.Log(fmt.Sprintf("[%s] WARNING ajx cannot stand before docker in this attempt, so a command that removes your own container or volume is not stopped: %v", r.RunID, err))
		r.guardFolder = ""
	}
	return err == nil
}

// beforeCommand: an earlier one can have removed the reports, and the folder in them.
func (r *Run) beforeCommand() {
	if r.guardFolder != "" && !exists(filepath.Join(r.guardFolder, "docker")) {
		r.makeGuard()
	}
}

// guardEnds stands at the end of all that a run does with an attempt.
func (r *Run) guardEnds() {
	if r.guardFolder != "" {
		r.afterDocker()
		r.guardFolder = ""
	}
	removeGuard(filepath.Join(r.RunDir, "docker-guard")) // also that of an ajx that was killed
}

func removeGuard(folder string) {
	if info, err := os.Lstat(folder); err == nil && info.IsDir() {
		_ = os.Chmod(folder, 0o700) // a command can have closed it
	}
	_ = os.RemoveAll(folder)
}

// guardHeld is what a command since the last call would have removed and was not run: names, "silent" when docker had not answered; "".
func (r *Run) guardHeld() string {
	note := filepath.Join(r.guardFolder, "held")
	for end := time.Now().Add(2 * time.Second); r.guardFolder != "" && time.Now().Before(end) && len(util.GlobIn(r.guardFolder, "[0-9]*")) > 0; { // one in the background still asks docker
		time.Sleep(20 * time.Millisecond)
	}
	if r.guardFolder == "" || !exists(note) {
		return ""
	}
	text, _ := os.ReadFile(note)
	_ = os.Remove(note)
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		if line == "silent" {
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
	own := util.S(r.State["compose_project"])
	if own != "" {
		own = "`docker compose -p " + own + " down -v`"
	}
	var remove []string
	for _, each := range strings.Split(names, ", ") {
		remove = append(remove, "`docker "+strings.NewReplacer("container ", "rm -f ", "volume ", "volume rm ").Replace(each)+"`")
	}
	return M{"why": "a docker command of the cleanup was not run, because it would remove or stop what this attempt did not make: " + names,
		"step": "Look at it with `docker ps -a` and `docker volume ls`", "own": own, "or": "remove it with " + strings.Join(remove, " and ")}
}

// lookAtDocker lists what docker has and gives what of it is not of the attempt: "container NAME", "volume NAME". first: before the first command
// of the attempt. When a command since the last look has made something ("brought"), what is new is the attempt's. answered: docker did.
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
		lines, whole = util.AskDocker(r.dockerWaits, docker, env, args...)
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
		whole = len(volumes) > 0 // one can be gone by now: the answer has the others
	}
	if !whole {
		r.dockerHangs = time.Since(began) >= r.dockerWaits // not waited for at each stage
		return nil, false
	}
	note, later := filepath.Join(r.guardFolder, "brought"), filepath.Join(r.guardFolder, "later")
	brought, grown := r.guardFolder != "" && exists(note), false
	seen := util.Map(r.State["docker_seen"])
	first = first && seen == nil
	late := !first && (seen == nil || seen["late"] == true) // no list from before the first command
	prepare := util.MapOr(util.Get(r.State, "stages", "prepare"))
	begins, err := util.ParseTS(util.OrStr(util.S(prepare["started_at"]), util.S(prepare["at"])))
	old := func(made time.Time, bad error) bool {
		return late && err == nil && bad == nil && made.Add(time.Second).Before(begins)
	}
	known := r.dockerKnown
	fresh := func(key string, made time.Time, bad error) bool {
		if known != nil {
			return brought && !known[key]
		}
		return brought && late && err == nil && bad == nil && !old(made, bad)
	}
	set := func(into map[string]bool, keys any) map[string]bool {
		for _, key := range util.Strings(keys) {
			into[key] = true
		}
		return into
	}
	theirs, ours := set(map[string]bool{}, seen["theirs"]), set(map[string]bool{}, seen["ours"])
	earlier, notIts := map[string]bool{}, map[string]bool{} // of the trial's other attempts; a fresh start has an output folder of its own
	if first {
		for _, folder := range util.GlobIn(filepath.Dir(util.S(util.Get(r.Spec, "trial", "output_dir"))), "*") {
			for _, a := range spec.AllAttempts(folder) {
				set(earlier, util.Get(a.State, "docker_seen", "ours"))
				set(notIts, util.Get(a.State, "docker_seen", "theirs"))
			}
		}
	}
	own, root := util.S(r.State["compose_project"]), resolvePath(util.S(util.Get(r.Spec, "trial", "workspace_root")))
	whose, now := map[string]bool{}, map[string]bool{} // whose: a compose project that is there; true: not the attempt's
	tell := func(thing string, key string, isTheirs bool) {
		if isTheirs {
			theirs[key], found = true, append(found, thing)
		}
	}
	for _, row := range containers {
		names := strings.Split(row[1], ",")
		name := names[max(0, slices.IndexFunc(names, func(each string) bool { return !strings.Contains(each, "/") }))]
		mine, where := guardKey("container", row[0]), ""
		key := mine
		if row[2] != "" { // compose makes the person's container anew under its name and project; one of `docker run` is another one then
			key = guardKey("container", name, row[2])
		}
		if row[3] != "" {
			where = resolvePath(row[3])
		}
		now[mine] = true
		inAttempt := row[2] != "" && row[2] == own || strings.HasPrefix(where, root+"/") && attemptFolder.MatchString(where)
		made, bad := time.Parse("2006-01-02 15:04:05 -0700", strings.Join(append(strings.Fields(row[4]), "", "", "")[:3], " "))
		grown = grown || !known[mine]
		if fresh(mine, made, bad) && !theirs[key] && !inAttempt {
			ours[mine] = true
		}
		isTheirs := theirs[key] || !inAttempt && !ours[mine] && !earlier[mine] && (first || where != "" || old(made, bad))
		tell("container "+name, key, isTheirs)
		if row[2] != "" {
			whose[row[2]] = whose[row[2]] || isTheirs
		}
	}
	start, err1 := util.ParseTS(util.S(util.Get(r.State, "execute", "started_at")))
	stop, err2 := util.ParseTS(util.S(util.Get(r.State, "execute", "stopped_at")))
	for _, row := range volumes {
		key, project := guardKey("volume", row[0], row[2]), row[1] // one that was removed and made again is another one
		if now[key] = true; project != "" && project == own {
			continue
		}
		others, there := whose[project]
		made, err := util.ParseTS(row[2])
		if fresh(key, made, err) && !theirs[key] && !others {
			ours[key] = true
		}
		byWorker := err1 == nil && err2 == nil && err == nil && made.Add(time.Second).After(start) && !made.After(stop) // docker tells whole seconds
		isTheirs := project != "" && (others || !there && !byWorker) || project == "" && old(made, err)
		if first {
			isTheirs = project == "" || others || !there || notIts[key]
		}
		tell("volume "+row[0], key, theirs[key] || isTheirs && !ours[key] && !earlier[key])
	}
	if brought && (known == nil || grown || !exists(later)) { // an `up` in the background can have made no container yet
		_, _ = os.Remove(note), os.Remove(later)
	}
	r.dockerKnown = now
	record := M{}
	if late {
		record["late"] = true
	}
	for name, keys := range map[string]map[string]bool{"theirs": theirs, "ours": ours} {
		record[name] = anyList(slices.Sorted(maps.Keys(keys)))
	}
	if seen == nil || len(theirs) != len(util.List(seen["theirs"])) || len(ours) != len(util.List(seen["ours"])) { // both only grow
		r.State["docker_seen"] = record
		_ = r.save()
	}
	return found, true
}
