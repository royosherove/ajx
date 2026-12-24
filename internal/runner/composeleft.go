package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// docker compose names its project after the folder it works in. Owed checks and
// cleanups run in the saved folder, which has another name than the first one, so
// compose finds nothing there and says that all is well. ajx changes no command
// for it: it asks docker what is left. The same rules as compose_left.py.

var (
	saysDocker  = regexp.MustCompile(`\b(docker|compose)\b`)
	saysCompose = regexp.MustCompile(`\bcompose\b`)
	composeFile = regexp.MustCompile(`^(.*[.-])?compose([.-].*)?\.ya?ml$`)
)

const composeProject = "com.docker.compose.project"

// inSavedFolder: the commands run where the archive put the workspace.
func (r *Run) inSavedFolder(ctx *plugin.Ctx) bool {
	home := util.S(r.paths()["workspace"])
	return home != "" && home != ctx.Workspace && util.S(r.archived()["workspace"]) == ctx.Workspace &&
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

// dockerDoubt: a failed check in the saved folder says nothing about the work when
// it, or another command of the trial, speaks of docker. A file is there or not.
func (r *Run) dockerDoubt(check M, ctx *plugin.Ctx) bool {
	if !r.inSavedFolder(ctx) || check["type"] == "file_exists" {
		return false
	}
	worker := strings.Join(util.Strings(util.Get(r.Spec, "adapters", util.S(r.Cell["harness"]), "execute")), " ")
	return saysDocker.MatchString(worker) || r.trialSays(saysDocker, "setup", "preflight", "verify", "teardown")
}

// composeLeft says what docker still has of this attempt after a cleanup in the
// saved folder; "" when it has nothing. It only asks. answered: docker did.
func (r *Run) composeLeft(ctx *plugin.Ctx) (left string, answered bool) {
	if !r.inSavedFolder(ctx) {
		return "", true
	}
	home, vars, env := util.S(r.paths()["workspace"]), util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv), []string{}
	for name, value := range vars {
		env = append(env, name+"="+value)
	}
	project, docker := filepath.Base(home), dockerIn(vars["PATH"])
	answered = docker != ""
	ask := func(args ...string) (lines []string) {
		if !answered {
			return nil
		}
		limit, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		cmd := exec.CommandContext(limit, docker, args...)
		cmd.Env, cmd.WaitDelay = env, time.Second // a wrapper can leave its child behind
		out, err := cmd.Output()
		answered = err == nil
		return strings.FieldsFunc(string(out), func(c rune) bool { return c == '\n' })
	}
	containers, others := 0, []string{}
	for _, line := range ask("ps", "-a", "--filter", "label="+composeProject, "--format", `{{.Label "`+composeProject+`"}} {{.Label "`+composeProject+`.working_dir"}}`) {
		name, folder, _ := strings.Cut(line, " ")
		if name == project {
			containers++
		} else if folder == home || strings.HasPrefix(folder, home+"/") {
			others = append(others, name)
		}
	}
	networks := len(ask("network", "ls", "-q", "--filter", "label="+composeProject+"="+project))
	volumes := len(ask("volume", "ls", "-q", "--filter", "label="+composeProject+"="+project))
	slices.Sort(others)
	switch {
	case !answered && (r.trialSays(saysCompose, "teardown") || docker != "" && hasComposeFile(ctx.Workspace)):
		return "docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when docker answers, or look yourself and then add --cleaned-by-hand", false
	case !answered:
		return "", false
	case containers+networks+volumes > 0:
		return fmt.Sprintf("docker still has what this attempt made with docker compose (containers: %d, networks: %d, volumes: %d); remove it with "+
			"`docker compose -p %s down -v`, then run the teardown again", containers, networks, volumes, project), true
	case len(others) > 0:
		return "docker still has containers that docker compose started in this attempt's folder, of the project " + strings.Join(slices.Compact(others), ", ") +
			"; others can use that project too, so look before you remove them, then run the teardown again", true
	}
	return "", true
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
	before := util.MapOr(r.State["teardown"])
	if known := util.S(before["left_behind"]); known == "" || strings.HasPrefix(known, "docker did not answer") || util.Truthy(before["failed"]) || util.Truthy(before["auth_errors"]) || util.Truthy(before["still_running"]) || util.Truthy(before["owed"]) {
		return false, nil
	}
	saved, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	for _, cmd := range teardown {
		if !slices.ContainsFunc(util.Maps(saved), func(rec M) bool { return spec.AsToday(r.Spec, rec["cmd"]) == cmd["run"] }) {
			return false, nil
		}
	}
	if err := r.ensureWorkerStopped(); err != nil {
		return true, err
	}
	if left, answered := r.composeLeft(r.Ctx()); !answered {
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
