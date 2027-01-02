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

const elsewhere, dockerQuick = "elsewhere", 2 * time.Second

var notInID = regexp.MustCompile(`[^A-Za-z0-9]+`)

// whichDocker is the server that the commands reach, "" when docker does not say, or says another one each time (podman behind docker's client).
func (r *Run) whichDocker(docker string, env []string) (id string) {
	for i := 0; i < 2 && !r.dockerHangs; i++ {
		began, before := time.Now(), id
		lines, _ := util.AskDocker(dockerWaits, docker, env, "info", "--format", "{{.ID}}")
		id = notInID.ReplaceAllString(strings.Join(lines, ""), "")
		if r.dockerHangs = r.dockerHangs || time.Since(began) >= dockerWaits; r.dockerHangs || id == "" || before != "" && id != before {
			return ""
		} else if was := util.Map(r.State["docker_seen"])["server"]; id == was || was == nil && time.Since(began) > dockerQuick { // a slow one is not kept: no second question
			break
		}
	}
	return id
}

// dockerNow is dockerHere for an attempt that nobody works on.
func (r *Run) dockerNow() (docker string, env []string) {
	ctx := &plugin.Ctx{State: r.State}
	if auth, err := spec.AuthFor(r.Spec, r.Cell, ""); err == nil {
		ctx.Auth, ctx.CheckEnv, ctx.UnsetEnv = auth, spec.WorkerEnv(r.Spec, r.Cell, auth), auth.Unset()
	}
	docker, env, _ = r.dockerHere(ctx)
	return docker, env
}

// pathOfHost: what follows the host in an address can be a secret. A socket has no host.
var pathOfHost = regexp.MustCompile(`^(\w+://[^/?#]+)[/?#].+`)

// whereDocker names it for the person: context (address, server).
func (r *Run) whereDocker(docker string, env []string, id string) string {
	name, address := "default", "address unknown"
	if lines, _ := util.AskDocker(dockerWaits, docker, env, "context", "inspect", "--format", "{{.Name}}\t{{.Endpoints.docker.Host}}"); len(lines) == 1 {
		name, address, _ = strings.Cut(lines[0], "\t")
		address = pathOfHost.ReplaceAllString(util.WithoutPassword(address), "$1/...")
	}
	return fmt.Sprintf("%s (%s, server %.8s)", name, address, id)
}

func (r *Run) dockerMoved(docker string, env []string, id string) string {
	return fmt.Sprintf("docker led to another server than when this attempt began: %s, and not %s", r.whereDocker(docker, env, id), util.WithoutPassword(util.S(util.Map(r.State["docker_seen"])["at"]))) // an older ajx kept it
}

// dockerUsual is what leads a command to its docker, as the script writes it.
func dockerUsual(env []string) string {
	of := map[string]string{}
	for _, each := range env {
		name, value, _ := strings.Cut(each, "=")
		of[name] = value
	}
	return util.WithoutPassword(of["DOCKER_HOST"]) + " " + of["DOCKER_CONTEXT"] + " " + util.OrStr(of["DOCKER_CONFIG"], of["HOME"]+"/.docker")
}

// rightDocker is the file that says yes to this docker, for each attempt of the trial that began before it.
func (r *Run) rightDocker(id string) string {
	return r.yesFile("right-docker-" + id)
}

// begins is when the attempt began. A kill in the preparation leaves it only in cut.
func (r *Run) begins() string {
	prepare, cut := util.MapOr(util.Get(r.State, "stages", "prepare")), append(util.List(r.State["cut"]), nil)
	return util.OrStr(util.S(prepare["started_at"]), util.S(append(util.List(cut[0]), nil)[0]), util.S(prepare["at"]), firstGuard)
}

func (r *Run) saidYes(id string) bool {
	st, err := os.Stat(r.rightDocker(id))
	began, bad := util.ParseTS(r.begins())
	return err == nil && bad == nil && !st.ModTime().Before(began.Truncate(time.Second))
}

// usesDocker: something of the attempt was in docker, or a command of the trial names it. Else no question.
func (r *Run) usesDocker() bool {
	seen := util.Map(r.State["docker_seen"])
	return seen["named"] == nil && (seen["used"] == true || r.trialSays(saysDocker, "setup", "preflight", "verify", "teardown"))
}

// askDocker is askShell for the docker of an attempt that uses one.
func (r *Run) askDocker() string {
	was := util.S(util.Map(r.State["docker_seen"])["server"])
	if was == "" || !r.usesDocker() || !isDir(r.workspaceNow()) {
		return ""
	}
	docker, env := r.dockerNow()
	if docker == "" || dockerHung.Load() { // waited for once
		return ""
	}
	r.setupSwitched(docker, env) // and was killed
	was = util.S(util.Map(r.State["docker_seen"])["server"])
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
	r.setupSwitched(docker, env)
	was := util.S(util.Map(r.State["docker_seen"])["server"])
	if was == "" || len(util.GlobIn(filepath.Dir(r.rightDocker("")), "right-docker-*")) == 0 {
		return
	}
	if now := util.OrStr(r.whichDocker(docker, env), "unknown"); now != was && r.saidYes(now) {
		r.Log(fmt.Sprintf("[%s] WARNING %s. You said that this is right: what this attempt made there stays, remove it yourself", r.RunID, r.dockerMoved(docker, env, now)))
		r.takeDocker(docker, env, strings.TrimSuffix(now, "unknown"))
		_ = r.save()
	}
}

// setupSwitched: a setup typed `docker context use`. That server is the attempt's, by the script's note of it, also after a kill.
func (r *Run) setupSwitched(docker string, env []string) {
	var note []byte
	for _, place := range append(r.guardPlaces(), filepath.Join(r.RunDir, guardName)) {
		if text, err := os.ReadFile(filepath.Join(place, "switched")); err == nil {
			note = text
			break
		}
	}
	was := util.S(util.Map(r.State["docker_seen"])["server"])
	if id := strings.TrimSpace(string(note)); id != "" && was != "" && id != was {
		r.takeDocker(docker, env, id)
	}
}

func (r *Run) takeDocker(docker string, env []string, id string) {
	r.State["docker_seen"], r.dockerKnown = M{"trial": r.trialKey(), "late": true, "server": id, "at": r.whereDocker(docker, env, id), "used": true, "theirs": []any{}, "ours": []any{}}, nil
}
