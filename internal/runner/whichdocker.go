package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Which docker: `docker context use` leads the same words to another server, and a cleanup there misses what the attempt made and can remove the
// person's own. The attempt keeps the id that docker gives itself. No variable or context decides, they are only named. (Python: docker_guard.py.)

const elsewhere = "elsewhere"

var notInID = regexp.MustCompile(`[^A-Za-z0-9]+`)

// whichDocker is the server that the commands reach, "" when docker does not say, or says another one each time (podman behind docker's client).
func (r *Run) whichDocker(docker string, env []string) (id string) {
	for i := 0; i < 2 && !r.dockerHangs; i++ {
		began, before := time.Now(), id
		lines, _ := util.AskDocker(dockerWaits, docker, env, "info", "--format", "{{.ID}}")
		id = notInID.ReplaceAllString(strings.Join(lines, ""), "")
		if r.dockerHangs = r.dockerHangs || time.Since(began) >= dockerWaits; r.dockerHangs || id == "" || before != "" && id != before {
			return ""
		} else if id == util.Map(r.State["docker_seen"])["server"] {
			break
		}
	}
	return id
}

// dockerNow is dockerHere for an attempt that nobody works on.
func (r *Run) dockerNow() (docker string, env []string) {
	ctx := &plugin.Ctx{}
	if auth, err := spec.AuthFor(r.Spec, r.Cell, ""); err == nil {
		ctx.CheckEnv, ctx.UnsetEnv = spec.WorkerEnv(r.Spec, r.Cell, auth), auth.Unset()
	}
	docker, env, _ = r.dockerHere(ctx)
	return docker, env
}

// whereDocker names it for the person: context (address, server).
func (r *Run) whereDocker(docker string, env []string, id string) string {
	name, address := "default", "address unknown"
	if lines, _ := util.AskDocker(dockerWaits, docker, env, "context", "inspect", "--format", "{{.Name}}\t{{.Endpoints.docker.Host}}"); len(lines) == 1 {
		name, address, _ = strings.Cut(lines[0], "\t")
	}
	return fmt.Sprintf("%s (%s, server %.8s)", name, address, id)
}

func (r *Run) dockerMoved(docker string, env []string, id string) string {
	return fmt.Sprintf("docker led to another server than when this attempt began: %s, and not %s", r.whereDocker(docker, env, id), util.S(util.Map(r.State["docker_seen"])["at"]))
}

// dockerUsual is what leads a command to its docker, as the script writes it.
func dockerUsual(env []string) string {
	of := map[string]string{}
	for _, each := range env {
		name, value, _ := strings.Cut(each, "=")
		of[name] = value
	}
	return of["DOCKER_HOST"] + " " + of["DOCKER_CONTEXT"] + " " + util.OrStr(of["DOCKER_CONFIG"], of["HOME"]+"/.docker")
}

// rightDocker is the file that says yes to this docker, for each attempt of the trial that began before it.
func (r *Run) rightDocker(id string) string {
	return filepath.Join(filepath.Dir(spec.Resolve(util.S(r.Spec["path"]))), ".ajx-console", "right-docker-"+id)
}

func (r *Run) saidYes(id string) bool {
	st, err := os.Stat(r.rightDocker(id))
	prepare := util.MapOr(util.Get(r.State, "stages", "prepare"))
	began, bad := util.ParseTS(util.OrStr(util.S(prepare["started_at"]), util.S(prepare["at"])))
	return err == nil && bad == nil && !st.ModTime().Before(began.Truncate(time.Second))
}

// saidDocker: the person said yes to a shell that leads to another docker. That is the same question.
func (r *Run) saidDocker() bool {
	found := map[string]string{}
	if r.saidRight {
		found, _, _, _ = r.otherShell(true, nil)
	}
	return r.State["docker_right"] == true || found["DOCKER_HOST"]+found["DOCKER_CONTEXT"]+found["DOCKER_CONFIG"] != ""
}

// usesDocker: something of the attempt was in docker, or a command of the trial names it. Else no question.
func (r *Run) usesDocker() bool {
	seen := util.Map(r.State["docker_seen"])
	return seen["named"] == nil && (seen["used"] == true || r.trialSays(saysDocker, "setup", "preflight", "verify", "teardown"))
}

// askDocker is askShell for the docker of an attempt that uses one.
func (r *Run) askDocker() string {
	was := util.S(util.Map(r.State["docker_seen"])["server"])
	if was == "" || !r.usesDocker() || r.saidDocker() || !isDir(r.workspaceNow()) {
		return ""
	}
	docker, env := r.dockerNow()
	if docker == "" || dockerHung.Load() { // waited for once
		return ""
	}
	now := r.whichDocker(docker, env)
	dockerHung.Store(r.dockerHangs)
	if now == was || now == "" || r.saidYes(now) {
		return ""
	}
	held := r.heldDocker(elsewhere)
	return fmt.Sprintf("%s. The attempt stays as it is. %s and repeat this command. %s", held["why"], held["step"], held["or"])
}

// dockerIsRight: after a yes today's docker is that of the attempt, and nothing that the first one had says what is the person's here.
func (r *Run) dockerIsRight(docker string, env []string) {
	was := util.S(util.Map(r.State["docker_seen"])["server"])
	if said := r.State["docker_right"] == true; was == "" || !said && len(util.GlobIn(filepath.Dir(r.rightDocker("")), "right-docker-*")) == 0 {
		delete(r.State, "docker_right")
	} else if now := r.whichDocker(docker, env); now == was {
		delete(r.State, "docker_right")
	} else if now != "" && said || r.saidYes(util.OrStr(now, "unknown")) {
		r.Log(fmt.Sprintf("[%s] WARNING %s. You said that this is right: what this attempt made there stays, remove it yourself", r.RunID, r.dockerMoved(docker, env, now)))
		r.State["docker_seen"], r.dockerKnown = M{"late": true, "server": now, "at": r.whereDocker(docker, env, now), "used": true, "theirs": []any{}, "ours": []any{}}, nil
		delete(r.State, "docker_right")
		_ = r.save()
	}
}
