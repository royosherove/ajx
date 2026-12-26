package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// docker compose names its project after the folder it works in. A cleanup that is
// owed can miss what the attempt made (an older ajx ran it in the saved folder), and
// compose says then that all is well. ajx changes no command for it: it asks docker
// what is left. The same rules as compose_left.py.

var (
	saysDocker  = regexp.MustCompile(`\b(docker|compose)\b`)
	saysCompose = regexp.MustCompile(`\bcompose\b`)
	composeFile = regexp.MustCompile(`^(.*[.-])?compose([.-].*)?\.ya?ml$`)
)

// reachesOut: the text of a check asks a server or a container.
var reachesOut = regexp.MustCompile(`\b(?:docker|podman|nerdctl|devcontainer|curl|wget|localhost|127\.0\.0\.1)\b|\[::1\]`)

const composeProject = "com.docker.compose.project"

// afterArchive: the workspace went into the reports; the commands run where the person put it back.
func (r *Run) afterArchive() bool {
	return util.S(r.paths()["workspace"]) != "" && r.savedApart() &&
		(r.EnvironmentProfile == nil || util.S(r.EnvironmentProfile["backend"]) == "local")
}

// trialSays: one of these commands of the trial speaks of it. shortcut: a script
// behind a command is not read.
func (r *Run) trialSays(it *regexp.Regexp, keys ...string) bool {
	for _, key := range keys {
		for _, cmd := range util.Maps(r.Spec[key]) {
			if it.MatchString(util.S(cmd["run"])) {
				return true
			}
		}
	}
	return false
}

// dockerDoubt: a failed check after the archive says nothing about the work when
// it, or another command of the trial, speaks of docker. A file is there or not.
func (r *Run) dockerDoubt(check M, ctx *plugin.Ctx) bool {
	if !r.afterArchive() || check["type"] == "file_exists" {
		return false
	}
	worker := strings.Join(util.Strings(util.Get(r.Spec, "adapters", util.S(r.Cell["harness"]), "execute")), " ")
	return saysDocker.MatchString(worker) || r.trialSays(saysDocker, "setup", "preflight", "verify", "teardown")
}

var composeContainers = []string{"ps", "-a", "--filter", "label=" + composeProject, "--format", `{{.Label "` + composeProject + `"}} {{.Label "` + composeProject + `.working_dir"}}`}

// askDocker gives the lines of docker's answer; false when it gives none.
func askDocker(docker string, env []string, args ...string) ([]string, bool) {
	return askDockerFor(10*time.Second, docker, env, args...)
}

func askDockerFor(most time.Duration, docker string, env []string, args ...string) ([]string, bool) {
	limit, stop := context.WithTimeout(context.Background(), most)
	defer stop()
	cmd := exec.CommandContext(limit, docker, args...)
	cmd.Env, cmd.WaitDelay = env, time.Second // a wrapper can leave its child behind
	out, err := cmd.Output()
	return strings.FieldsFunc(string(out), func(c rune) bool { return c == '\n' }), err == nil
}

// ofHome sorts the lines of composeContainers: how many containers are of a project that
// has its name from one of the folders, and which other projects started some in there, or in
// saved ("": none), where an older ajx ran commands. The name of that one proves nothing.
func ofHome(lines, homes []string, saved string) (own int, others []string) {
	for _, line := range lines {
		name, folder, _ := strings.Cut(line, " ")
		if slices.ContainsFunc(homes, func(home string) bool { return name == filepath.Base(home) }) {
			own++
		} else if slices.ContainsFunc(homes, func(home string) bool { return within(folder, home) }) || saved != "" && within(folder, saved) {
			others = append(others, name)
		}
	}
	slices.Sort(others)
	return own, slices.Compact(others)
}

// keepsGoneFolder: the check asks a server or a container, and a container still has the
// workspace that was copied to another disk, or put back since: it keeps the folder that was there first.
// shortcut: a server that only a script behind the check asks is not seen.
func (r *Run) keepsGoneFolder(check M, ctx *plugin.Ctx) bool {
	home := util.S(r.paths()["workspace"])
	if r.dockerSilent || !r.afterArchive() || check["type"] != "http" && !reachesOut.MatchString(util.S(check["run"])) || r.firstPlace == "" && !otherDisk(filepath.Dir(home), ctx.Workspace) {
		return false
	}
	docker, env := r.dockerOf(ctx)
	if docker == "" {
		return false
	}
	ids, answered := askDocker(docker, env, "ps", "-q")
	var mounts []string
	if len(ids) > 0 { // one can go meanwhile: then docker answers for the others and fails
		mounts, _ = askDocker(docker, env, append([]string{"inspect", "--format", `{{range .Mounts}}{{println .Source}}{{end}}{{println "-"}}`}, ids...)...)
		answered = len(mounts) > 0
	}
	r.dockerSilent = !answered // it is not waited for at each check
	return slices.ContainsFunc(mounts, func(source string) bool { return within(strings.TrimPrefix(source, "/host_mnt"), home) })
}

// dockerList is every container that is not over: its id, names, and compose project and folder, for inDocker.
// All questions of a run together take 10 seconds at most. answered: docker gave a whole answer.
func (r *Run) dockerList() (lines []string, answered bool) {
	docker, env := r.dockerOf(r.Ctx())
	if left := 10*time.Second - r.dockerTook; docker != "" && !r.dockerSilent && left > 0 {
		began := time.Now()
		lines, answered = askDockerFor(left, docker, env, "ps", "-a", "--no-trunc", "--filter", "status=created", "--filter", "status=restarting", "--filter", "status=running",
			"--filter", "status=paused", "--format", `{{.ID}} {{.Names}} {{.Label "`+composeProject+`"}} {{.Label "`+composeProject+`.working_dir"}}`)
		r.dockerTook += time.Since(began)
		r.dockerSilent = !answered
	}
	return lines, answered
}

// inDocker gives the id of a container that a cut docker client may have left (util.Stray.Of), "" for none: one that compose
// started in the workspace or under this attempt's project name, or that of an exec. seen: what it gave before.
func (r *Run) inDocker(lines []string, of, seen string) string {
	name, home, byID := strings.TrimPrefix(of, "exec "), util.S(r.paths()["workspace"]), ""
	for _, line := range lines {
		part := strings.SplitN(line, " ", 4)
		if len(part) < 4 {
			continue
		}
		if name == "compose:" {
			if own, others := ofHome([]string{part[2] + " " + part[3]}, []string{home, resolvePath(home)}, ""); own+len(others) > 0 {
				return part[0]
			}
		} else if seen == part[0] || seen == "" && slices.Contains(strings.Split(part[1], ","), name) {
			return part[0]
		} else if seen == "" && strings.HasPrefix(part[0], name) { // as docker: a name goes before the start of an id
			byID = part[0]
		}
	}
	return byID
}

// runLeft gives the ids of the containers that a cut `docker run` can have left, with a space between; "" for none.
// seen: what it gave before. Else they are found by what the client was asked: see Fits.
// sure: it is one, and this attempt's own.
// shortcut: one that a repair or another docker client left is not found, then only the person knows.
func (r *Run) runLeft(lines []string, name, seen string) (fits string, sure bool) {
	var ids, found []string
	for _, line := range lines {
		id, _, _ := strings.Cut(line, " ")
		if ids = append(ids, id); slices.Contains(strings.Fields(seen), id) {
			found = append(found, id)
		}
	}
	asked, left := util.CutAsked(name), 10*time.Second-r.dockerTook
	if seen != "" || len(ids) == 0 || len(asked) == 0 || left <= 0 {
		return strings.Join(found, " "), false
	}
	docker, env := r.dockerOf(r.Ctx())
	began := time.Now()
	told, _ := askDockerFor(left, docker, env, append([]string{"inspect", "--type", "container", "--format", util.DockerBoxFormat}, ids...)...)
	r.dockerTook += time.Since(began)
	var boxes []util.DockerBox
	for _, line := range told { // one can go meanwhile: then docker tells the others and fails
		var box util.DockerBox
		if json.Unmarshal([]byte(line), &box) == nil {
			boxes = append(boxes, box)
		}
	}
	for _, client := range asked {
		best := 1
		for _, box := range boxes {
			best = max(best, client.Fits(box))
		}
		for _, box := range boxes {
			if client.Fits(box) == best && !slices.Contains(found, box.ID) {
				found = append(found, box.ID)
				sure = sure || client.Owns(box, util.S(r.State["run_token"]), util.S(r.paths()["workspace"]))
			}
		}
	}
	return strings.Join(found, " "), sure && len(found) == 1
}

func within(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, folder+"/")
}

func otherDisk(a, b string) bool {
	var one, other syscall.Stat_t
	return syscall.Stat(a, &one) == nil && syscall.Stat(b, &other) == nil && one.Dev != other.Dev
}

func (r *Run) dockerOf(ctx *plugin.Ctx) (docker string, env []string) {
	vars := util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv)
	for name, value := range vars {
		env = append(env, name+"="+value)
	}
	return dockerIn(vars["PATH"]), env
}

// composeLeft says what docker still has of this attempt after a cleanup; "" when it has
// nothing. It asks for the first folder's project when the cleanup ran in the saved one, and
// for those of the folders that a failed preflight had. It only asks. answered: docker did.
func (r *Run) composeLeft(ctx *plugin.Ctx) (left string, answered bool) {
	var homes []string
	if r.EnvironmentProfile == nil || util.S(r.EnvironmentProfile["backend"]) == "local" {
		homes = util.Strings(r.State["earlier_workspaces"])
	}
	saved := ""
	if r.olderCompose() && !r.afterArchive() {
		homes = append(homes, util.S(r.paths()["workspace"]))
	}
	if r.afterArchive() {
		saved = resolvePath(util.S(r.archived()["workspace"]))
		homes = append(homes, util.S(r.paths()["workspace"]))
	}
	if len(homes) == 0 {
		return "", true
	}
	docker, env := r.dockerOf(ctx)
	if docker == "" && !r.afterArchive() { // the cleanup ran in its own place, and without docker no preflight used it
		return "", true
	}
	answered = docker != ""
	ask := func(args ...string) (lines []string) {
		if answered {
			lines, answered = askDocker(docker, env, args...)
		}
		return lines
	}
	var remove []string
	lines, networks, volumes := ask(composeContainers...), 0, 0
	containers, others := ofHome(lines, homes, saved)
	for _, home := range homes {
		project := filepath.Base(home)
		of := "label=" + composeProject + "=" + project
		own, _ := ofHome(lines, []string{home}, "")
		nets, vols := len(ask("network", "ls", "-q", "--filter", of)), len(ask("volume", "ls", "-q", "--filter", of))
		if networks, volumes = networks+nets, volumes+vols; own+nets+vols > 0 {
			remove = append(remove, "`docker compose -p "+project+" down -v`")
		}
	}
	switch {
	case !answered && (r.trialSays(saysCompose, "teardown") || docker != "" && hasComposeFile(ctx.Workspace)):
		return "docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when docker answers, or look yourself and then add --cleaned-by-hand", false
	case !answered:
		return "", false
	case len(remove) > 0:
		return fmt.Sprintf("docker still has what this attempt made with docker compose (containers: %d, networks: %d, volumes: %d); remove it with "+
			"%s, then run the teardown again", containers, networks, volumes, strings.Join(remove, " and ")), true
	case len(others) > 0:
		return "docker still has containers that docker compose started in this attempt's folder, of the project " + strings.Join(others, ", ") +
			"; others can use that project too, so look before you remove them, then run the teardown again", true
	}
	return "", true
}

// olderCompose: an older ajx began this attempt. Its commands had no spec.OwnCompose, so their project
// can have had another name.
func (r *Run) olderCompose() bool {
	_, known := r.State["compose_project"]
	env := spec.WorkerEnv(r.Spec, r.Cell, r.Auth)
	spec.OwnCompose(r.Spec, r.Cell, env, util.S(r.paths()["workspace"]))
	return !known && env[spec.ComposeName] == strings.ToLower(filepath.Base(util.S(r.paths()["workspace"])))
}

// olderChecks says before a start where the compose checks of such an attempt work; "" when none is asked there.
func (r *Run) olderChecks() string {
	if r.State["own_compose_worker"] == true || r.Status("execute") == "" || r.Status("verify") == "done" || r.checksRefused() != "" || !r.trialSays(saysCompose, "verify") || !r.olderCompose() {
		return ""
	}
	return r.RunID + ": an older ajx ran its worker without a docker compose project of its own, so its checks use the name that your files or your shell give. " +
		"A check that stops or removes that project reaches your own stack of the same name: look with `docker compose ls -a` first"
}

func hasComposeFile(folder string) bool {
	files, _ := os.ReadDir(folder)
	return slices.ContainsFunc(files, func(f os.DirEntry) bool { return composeFile.MatchString(f.Name()) })
}

// dockerIn finds docker as the commands do: on their PATH.
func dockerIn(path string) string {
	for _, dir := range filepath.SplitList(path) {
		file := filepath.Join(dir, "docker")
		if st, err := os.Stat(file); err == nil && !st.IsDir() && st.Mode().Perm()&0o111 != 0 {
			return file
		}
	}
	return ""
}

// askedAgain: all commands of a cleanup ended well, and only what docker still had
// kept it from being confirmed. Docker is asked again, and no command is repeated.
// (Not after a cleanup beside a silent docker: what it was to remove can be there still.)
func (r *Run) askedAgain(teardown []M) (bool, error) {
	if !r.asksDockerOnly(teardown) {
		return false, nil
	}
	before := util.MapOr(r.State["teardown"])
	if err := r.ensureWorkerStopped(); err != nil {
		return true, err
	}
	if left, answered := r.leftBehind(r.Ctx()); !answered {
		r.Log(fmt.Sprintf("[%s] cleanup is not confirmed: docker does not answer now. Before, %s", r.RunID, util.S(before["left_behind"])))
	} else if left != "" {
		before["left_behind"] = left
		r.Log(fmt.Sprintf("[%s] cleanup is not confirmed: %s", r.RunID, left))
	} else {
		before["status"] = "ok"
		delete(before, "left_behind")
		r.Log(fmt.Sprintf("[%s] cleanup is confirmed: docker has nothing of it any more. No command ran", r.RunID))
	}
	return true, r.save()
}

func (r *Run) asksDockerOnly(teardown []M) bool {
	before := util.MapOr(r.State["teardown"])
	if known := util.S(before["left_behind"]); known == "" || strings.HasPrefix(known, "docker did not answer") || util.Truthy(before["failed"]) || util.Truthy(before["auth_errors"]) || util.Truthy(before["still_running"]) || util.Truthy(before["owed"]) {
		return false
	}
	return r.allRan(teardown)
}

// allRan: each of these commands is on record.
func (r *Run) allRan(teardown []M) bool {
	saved, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	return !slices.ContainsFunc(teardown, func(cmd M) bool {
		return !slices.ContainsFunc(util.Maps(saved), func(rec M) bool { return spec.AsToday(r.Spec, rec["cmd"]) == cmd["run"] })
	})
}
