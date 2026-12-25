package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// LocalRunner runs the worker directly on this machine (default).
type LocalRunner struct{ plugin.RunnerBase }

// DockerRunner runs the worker inside a container. The workspace is
// bind-mounted at the same path so paths in transcripts stay meaningful. Env
// vars are forwarded by name (values never logged).
//
//	[runner]                      # or per cell: runner = { type = "docker", image = "..." }
//	type = "docker"
//	image = "my-agent-image:latest"
//	mounts = ["~/.claude:/root/.claude"]   # optional extra mounts: ./x and ../x are beside trial.toml, a bare name is a docker volume
//	args = ["--network", "bridge"]
//	local_transcripts = false               # set true if transcripts are mounted back to the host
//
// Stopping a docker client does not stop its container. So AJX creates the
// container itself (`docker create` with the options above), records the id
// docker returns in the run folder, and streams `docker start -a -i <id>`.
// When the client ends, AJX asks Docker how the container ended: a lost
// connection is not the worker's end (docker_settle.go). When the worker ends,
// hits the time limit or is cancelled, AJX removes that one container by its id
// and checks that it is gone.
type DockerRunner struct {
	plugin.RunnerBase
	launchEnv map[string]string // the environment docker create ran with: the stop must reach the same daemon
	container string            // the one this ajx made and has not removed: its record can go with the run folder
	unstopped M                 // an unconfirmed stop, kept so one `ajx run` waits for docker once, not at every step
}

// WrapperRunner is any argv prefix: ssh, a CI sandbox, firejail,
// `sandbox-exec`, a devcontainer exec...
//
//	[runner]
//	type = "wrapper"
//	prefix = ["ssh", "builder@host", "cd {workspace} &&"]
//	local_transcripts = false
//
// A program that keeps its arguments apart (sudo -u x, docker exec c) gets
// the worker's words as they are; ssh and `sh -c` get one quoted line.
// shell_join = true or false says which, for a program ajx does not know:
// see wrapper.go.
//
// AJX stops only the local prefix process (TERM, then KILL, to its process
// group). What the prefix started elsewhere (a remote shell behind ssh, a
// job in a sandbox service) ends only if the prefix program ends it when it
// is signaled; AJX cannot see or stop it.
type WrapperRunner struct{ plugin.RunnerBase }

func runnerBase(conf M) plugin.RunnerBase {
	return plugin.RunnerBase{Conf: util.Copy(util.MapOr(conf))}
}

func registerRunners() {
	plugin.RegisterRunner("local", "builtin", func(conf M) plugin.Runner {
		return &LocalRunner{RunnerBase: runnerBase(conf)}
	})
	plugin.RegisterRunner("docker", "builtin", func(conf M) plugin.Runner {
		r := &DockerRunner{RunnerBase: runnerBase(conf)}
		r.NoLocalTranscripts = !util.Truthy(r.Conf["local_transcripts"])
		return r
	})
	plugin.RegisterRunner("wrapper", "builtin", func(conf M) plugin.Runner {
		r := &WrapperRunner{RunnerBase: runnerBase(conf)}
		r.NoLocalTranscripts = !util.Truthy(r.Conf["local_transcripts"])
		return r
	})
}

// givesView is an option that hands folders to a box: --bind, -v, --mount.
var givesView = regexp.MustCompile(`(?i)^-v$|bind|mount|volume`)

// ShowsOnly is the word of the prefix that can give the worker a view of the
// workspace without what lies beside it, "" for none.
func (r *WrapperRunner) ShowsOnly() string {
	words := util.Strings(r.Conf["prefix"])
	for i, word := range words {
		mounts := strings.Contains(word, "{workspace}") && (strings.Contains(word, "{workspace}:") || givesView.MatchString(word) || i > 0 && givesView.MatchString(words[i-1]))
		if name := filepath.Base(word); mounts || sandboxes[name] || name == "devcontainer" {
			return word
		}
	}
	return ""
}

// MayShowOnly is a program in the prefix that ajx does not know and that is
// given the workspace, "" for none: it can be a script that mounts it.
func (r *WrapperRunner) MayShowOnly() string {
	program := ""
	for i, word := range util.Strings(r.Conf["prefix"]) {
		name := filepath.Base(word)
		if known := keepsApart[name] || onlyStarts[name] || joinsArgs[name] || shellNames[name]; !known && (i == 0 || strings.Contains(word, "/") && !strings.Contains(word, "{workspace}")) {
			program = word
		} else if program != "" && strings.Contains(word, "{workspace}") {
			return program
		}
	}
	return ""
}

func isFolder(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func (r *DockerRunner) Wrap(argv []string, ctx *plugin.Ctx, env map[string]string) ([]string, error) {
	ws := ctx.Workspace
	out := []string{"docker", "run", "--rm", "-i", "-v", ws + ":" + ws, "-w", ws}
	if shared := util.SharedLinks(ws); isFolder(shared) {
		out = append(out, "-v", shared+":"+shared)
	}
	if parent := util.S(util.Get(ctx.State, "paths", "workspace_parent")); parent != "" && filepath.Dir(ws) == parent {
		// Docker makes that folder for root alone. A worker can write beside its folder (`../x`), as in /tmp itself.
		out = append(out, "--tmpfs", parent+":exec,mode=1777")
	}
	for _, extra := range []string{ctx.ConfigDir, ctx.CacheDir} { // keep transcripts/caches on the host
		if extra != "" {
			if _, err := os.Stat(extra); err == nil {
				out = append(out, "-v", extra+":"+extra)
			}
		}
	}
	base := trialDir(ctx)
	missing := missingMounts(r.Conf, base)
	// The worker tells its journey after [[teardown]], which may have removed a folder again, and also when
	// an older ajx let it work with a setting that is refused today: it goes on without that mount.
	worked := util.Contains([]string{"done", "error", "interrupted"}, util.S(util.Get(ctx.State, "stages", "execute", "status")))
	if problems := append(DockerProblems(r.Conf, base), MissingMounts(r.Conf, base)...); !worked && len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	for _, m := range util.Strings(r.Conf["mounts"]) {
		source, _, err := mountSource(m, base)
		if err != nil || missing[m] != "" {
			continue
		}
		out = append(out, "-v", source+m[strings.Index(m, ":"):])
	}
	for _, name := range util.SortedKeys(env) {
		out = append(out, "-e", name)
	}
	out = append(out, util.Strings(r.Conf["args"])...)
	out = append(out, util.Str(r.Conf["image"]))
	return append(out, argv...), nil
}

// Bounds for the docker calls AJX makes itself (variables for tests).
var (
	dockerCreateWait = 2 * time.Minute
	DockerStopWait   = 20 * time.Second
)

var dockerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// dockerPlace are the variables that choose the docker a command talks to.
var dockerPlace = []string{"DOCKER_HOST", "DOCKER_CONTEXT"}

func dockerRecordPath(ctx *plugin.Ctx) string {
	return filepath.Join(ctx.RunDir, "runner.container.json")
}

// dockerCall runs one docker command in its own session, so a Ctrl-C typed
// at the terminal does not reach it. A nil c gives it a time limit of its own.
func dockerCall(c context.Context, limit time.Duration, env map[string]string, args ...string) (stdout, stderr string, err error) {
	if c == nil {
		c = context.Background()
	}
	c, cancel := context.WithTimeout(c, limit)
	defer cancel()
	cmd := exec.CommandContext(c, "docker", args...)
	cmd.Env = util.EnvList(env)
	util.OwnGroup(cmd) // `docker` can be a script, and has helpers of its own
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if err = util.Answered(cmd.Run()); err != nil && c.Err() == context.DeadlineExceeded {
		e.Reset() // its text can hold the whole command line: the worker's arguments stay out
		fmt.Fprintf(&e, "docker %s did not finish in %.0f seconds", args[0], limit.Seconds())
	} else if err != nil && e.Len() == 0 {
		e.WriteString(err.Error())
	}
	return strings.TrimSpace(o.String()), util.Tail(strings.TrimSpace(e.String()), 600), err
}

// ImageRecord is the file in the run folder that names the worker's image.
const ImageRecord = "runner.image.json"

// ImageID is the id of the image that a name leads to now, or "" and why.
func ImageID(c context.Context, env map[string]string, image string) (id, why string) {
	out, errText, err := dockerCall(c, 10*time.Second, env, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || out == "" {
		return "", util.OrStr(errText, "no answer")
	}
	return out, ""
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// PrepareWorker turns Wrap's `docker run ...` into a created container and
// the command that runs it. The id comes from docker itself and is saved
// before the container starts, so a cancel at any instant finds it.
func (r *DockerRunner) PrepareWorker(ctx *plugin.Ctx, argv []string, env map[string]string) ([]string, error) {
	if len(argv) < 3 || argv[0] != "docker" || argv[1] != "run" {
		return argv, nil
	}
	if ctx.RunDir == "" {
		return nil, errors.New("the docker runner needs a run folder to record the container it starts")
	}
	if stopped := r.StopWorker(ctx); stopped != nil && stopped["confirmed"] != true {
		return nil, fmt.Errorf("refusing to start another container: %s", util.S(stopped["reason"]))
	}
	image := util.Str(r.Conf["image"])
	options, err := withoutRemoval(argv[2:], util.Strings(r.Conf["args"]), image)
	if err != nil {
		return nil, err
	}
	if id, _ := ImageID(nil, env, image); id == "" {
		// Pull first, where a cancel can end the docker client and leave
		// nothing behind. A failed pull is reported by create below.
		limit := time.Duration(ctx.Timeout) * time.Second
		if limit <= 0 {
			limit = time.Hour
		}
		_, _, _ = dockerCall(ctx.Context(), limit, env, "pull", image)
		if ctx.Context().Err() != nil {
			return nil, util.ErrInterrupted
		}
	}
	if ctx.Pulled != nil {
		ctx.Pulled()
	}
	where := M{} // which docker: the trial can name another one by the time the container is ended
	for _, name := range dockerPlace {
		if env[name] != "" {
			where[name] = env[name]
		}
	}
	if len(where) == 0 { // then docker's own choice counts, and `docker context use` changes it
		if name, _, err := dockerCall(nil, 5*time.Second, env, "context", "show"); err == nil && len(strings.Fields(name)) == 1 {
			where["DOCKER_CONTEXT"] = name
		}
	}
	// Not cancelled part way: a docker client killed while the daemon creates
	// the container would leave one that nothing knows about.
	began := time.Now()
	out, errText, err := dockerCall(nil, dockerCreateWait, env, append([]string{"create"}, options...)...)
	lines := strings.Fields(out)
	if err != nil || len(lines) == 0 || !dockerID.MatchString(lines[len(lines)-1]) {
		why := util.OrStr(errText, out, "no output")
		if err != nil && time.Since(began) >= dockerCreateWait {
			why = fmt.Sprintf("docker create did not finish in %s. If docker still makes the container, nothing "+
				"starts it: look for one with status Created in `docker ps -a` and remove it", dockerCreateWait)
		} else if err != nil && !strings.Contains(why, err.Error()) {
			why += " (" + err.Error() + ")"
		}
		return nil, fmt.Errorf("docker create did not give a container: %s", why)
	}
	id := lines[len(lines)-1]
	r.launchEnv = env
	data, _ := json.Marshal(M{"id": id, "env": where})
	if err := os.WriteFile(dockerRecordPath(ctx), append(data, '\n'), 0o600); err != nil {
		_, _, _ = dockerCall(nil, 10*time.Second, env, "rm", "-f", "-v", id)
		return nil, err
	}
	r.container = id
	// The worker's: a later call in this folder (its own narration) may find another.
	if record := filepath.Join(ctx.RunDir, ImageRecord); !pathExists(record) {
		// Asked of the container: `docker create` can have pulled another image than the name led to before.
		ran := ""
		if own, _, err := dockerCall(nil, 10*time.Second, env, "container", "inspect", "--format", "{{.Image}}", id); err == nil && own != "" {
			ran, _ = ImageID(nil, env, own)
		}
		if ran == "" {
			ran, _ = ImageID(nil, env, image)
		}
		known := any(nil)
		if ran != "" {
			known = ran
		}
		if err := util.WriteJSON(record, M{"image": image, "id": known}); err != nil {
			return nil, err
		}
	}
	return []string{"docker", "start", "-a", "-i", id}, nil
}

// StopWorker removes the container this run recorded, by its id, and proves
// it is gone. nil: no container is recorded. Safe to call again.
func (r *DockerRunner) StopWorker(ctx *plugin.Ctx) M {
	if r.unstopped != nil {
		return r.unstopped
	}
	path := dockerRecordPath(ctx)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && r.container == "" {
		return nil
	}
	var rec struct {
		ID  string            `json:"id"`
		Env map[string]string `json:"env"`
	}
	if r.container != "" {
		rec.ID, err = r.container, nil
	} else if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil || !dockerID.MatchString(rec.ID) {
		return M{"confirmed": false, "reason": "the docker runner cannot read its container record " + path +
			"; the worker's container may still be running: check `docker ps -a`, remove it by hand, then delete that file"}
	}
	env := r.launchEnv
	if env == nil { // a resume: the launch environment is rebuilt from the trial
		env = util.ChildEnv(ctx.Env, ctx.UnsetEnv)
		if rec.Env != nil {
			for _, name := range dockerPlace {
				if delete(env, name); rec.Env[name] != "" {
					env[name] = rec.Env[name]
				}
			}
		}
	}
	deadline := time.Now().Add(DockerStopWait)
	status, last := "gone", ""
	for {
		_, errText, err := dockerCall(nil, 5*time.Second, env, "container", "inspect", "--format", "{{.Id}}", rec.ID)
		switch {
		case err == nil:
			status = "removed"
			if _, rmText, rmErr := dockerCall(nil, 10*time.Second, env, "rm", "-f", "-v", rec.ID); rmErr != nil {
				last = rmText
			}
		case strings.Contains(strings.ToLower(errText), "no such container"):
			_ = os.Remove(path)
			r.container = ""
			return M{"confirmed": true, "container": rec.ID, "status": status}
		default:
			last = errText
		}
		if time.Now().After(deadline) {
			r.unstopped = M{"confirmed": false, "container": rec.ID, "reason": fmt.Sprintf(
				"the docker runner could not confirm that the worker's container %s is gone (%s); it may still be "+
					"running: check `docker ps -a` and remove it with `docker rm -f %s`", rec.ID[:12], last, rec.ID[:12])}
			return r.unstopped
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *WrapperRunner) Wrap(argv []string, ctx *plugin.Ctx, env map[string]string) ([]string, error) {
	return r.prefix().Command(argv, map[string]string{"workspace": ctx.Workspace, "run_token": ctx.RunToken})
}

// expandUser is Path.expanduser for "~" and "~/...".
func expandUser(p string) string {
	if p == "~" {
		return util.Home()
	}
	if strings.HasPrefix(p, "~/") {
		return util.Home() + p[1:]
	}
	return p
}
