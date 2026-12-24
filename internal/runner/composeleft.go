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

// trialSays: one of these commands of the trial, or a compose file at the top of
// its files, speaks of it. shortcut: a script behind a command is not read.
func (r *Run) trialSays(it *regexp.Regexp, ctx *plugin.Ctx, keys ...string) bool {
	for _, key := range keys {
		for _, cmd := range util.Maps(r.Spec[key]) {
			if it.MatchString(util.S(cmd["run"])) {
				return true
			}
		}
	}
	files, _ := os.ReadDir(ctx.Workspace)
	return slices.ContainsFunc(files, func(f os.DirEntry) bool { return composeFile.MatchString(f.Name()) })
}

// dockerDoubt: a failed check in the saved folder says nothing about the work when
// it, or the trial, speaks of docker.
func (r *Run) dockerDoubt(check M, ctx *plugin.Ctx) bool {
	worker := strings.Join(util.Strings(util.Get(r.Spec, "adapters", util.S(r.Cell["harness"]), "execute")), " ")
	return r.inSavedFolder(ctx) && (saysDocker.MatchString(worker) || r.trialSays(saysDocker, ctx, "setup", "preflight", "verify", "teardown"))
}

// composeLeft says what docker still has of this attempt after a cleanup in the
// saved folder; "" when it has nothing. It only asks.
func (r *Run) composeLeft(ctx *plugin.Ctx) string {
	if !r.inSavedFolder(ctx) {
		return ""
	}
	home, env := util.S(r.paths()["workspace"]), []string{}
	for name, value := range util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv) {
		env = append(env, name+"="+value)
	}
	project, answered := filepath.Base(home), true
	ask := func(args ...string) (lines []string) {
		if !answered {
			return nil
		}
		limit, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		cmd := exec.CommandContext(limit, "docker", args...)
		cmd.Env = env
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
	case !answered && r.trialSays(saysCompose, ctx, "teardown"):
		return "docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when docker answers"
	case !answered:
		return ""
	case containers+networks+volumes > 0:
		return fmt.Sprintf("docker still has what this attempt made with docker compose (containers: %d, networks: %d, volumes: %d); remove it with "+
			"`docker compose -p %s down -v`, then run the teardown again", containers, networks, volumes, project)
	case len(others) > 0:
		return "docker still has containers that docker compose started in this attempt's folder, of the project " + strings.Join(slices.Compact(others), ", ") +
			"; others can use that project too, so look before you remove them, then run the teardown again"
	}
	return ""
}

// askedAgain: all commands of a cleanup ended well, and only what docker still had
// kept it from being confirmed. Docker is asked again, and no command is repeated.
func (r *Run) askedAgain(teardown []M) (bool, error) {
	before := util.MapOr(r.State["teardown"])
	if !util.Truthy(before["left_behind"]) || util.Truthy(before["failed"]) || util.Truthy(before["auth_errors"]) || util.Truthy(before["still_running"]) || util.Truthy(before["owed"]) {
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
	if left := r.composeLeft(r.Ctx()); left != "" {
		before["left_behind"] = left
		r.Log(fmt.Sprintf("[%s] cleanup is not confirmed: %s", r.RunID, left))
	} else {
		before["status"] = "ok"
		delete(before, "left_behind")
		r.Log(fmt.Sprintf("[%s] cleanup is confirmed: docker has nothing of it any more. No command ran", r.RunID))
	}
	return true, r.save()
}
