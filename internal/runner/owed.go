package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a later command must know before it asks the checks of an attempt, or
// runs its cleanup, in the place of the ajx that made it.

// teardownRuns: these stages (none: a plain run) start the [[teardown]] commands
// of this attempt, named or owed.
func (r *Run) teardownRuns(stages []string) bool {
	cut := r.setupStarted() && !r.done("prepare")
	return util.Contains(stages, "teardown") ||
		isTerminal(r.Status("execute")) && !r.done("teardown") && r.Status("teardown") != "interrupted" ||
		cut && util.S(util.Get(r.State, "teardown", "status")) != "ok"
}

// valuesProblem refuses a cleanup whose commands would get other variables than
// the attempt ran with: they could remove something else, and leave what the
// attempt made. The values themselves are kept nowhere: they can be secret.
func (r *Run) valuesProblem(stages []string) error {
	if r.cleanedByHand || len(util.List(r.Spec["teardown"])) == 0 ||
		!r.done("prepare") && !r.setupStarted() || // nothing was made yet, and it is prepared with today's values
		!r.teardownRuns(stages) || r.teardownSettled() {
		return nil
	}
	first := ""
	if note := HeldNote(r.RunDir); note != "" {
		first = "First do what " + note + " says. "
	}
	why := r.otherValues()
	if why == "" {
		return nil
	}
	put := "Put the values back as they were when the attempt ran"
	if spec.CannotTell(why) {
		put = "Put " + filepath.Base(util.S(r.Spec["path"])) + " back exactly as it was when the attempt ran"
	}
	put += ", and repeat this command; then change them again. Or remove"
	if !spec.CanPutBack(why) {
		put = "Remove"
	}
	return spec.Errorf("%s", spec.NameOutput(r.Spec, r.RunID+": its cleanup was not run: "+why+
		", so its commands could remove something else and leave what this attempt made. "+first+put+" what it made yourself, and say so: `ajx run <trial> --runs "+
		r.RunID+" --stages "+cleanupStages(r.State)+" --cleaned-by-hand`"))
}

var (
	shellName = regexp.MustCompile(`\\.|\$\{?!?([A-Za-z_][A-Za-z0-9_]*)`)
	setsName  = regexp.MustCompile(`(?:^|[\s;&|({])(?:([A-Za-z_][A-Za-z0-9_]*)=([^\s;&|)]*)|for\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\s|read\s+(?:-\w+\s+)*([A-Za-z_][A-Za-z0-9_]*))`)
	shellsOwn = []string{"PATH", "PWD", "OLDPWD", "SHLVL", "_"}
)

// shellNames are the variables that the text of the [[teardown]] commands names
// and does not set. An environment profile says itself which ones they get.
// shortcut: a name that only a script behind the command reads is not seen.
func (r *Run) shellNames() (names []string) {
	if r.EnvironmentProfile != nil {
		return nil
	}
	for _, cmd := range util.Maps(r.Spec["teardown"]) {
		text := util.S(cmd["run"])
		skip := slices.Clone(shellsOwn)
		for _, found := range setsName.FindAllStringSubmatch(text, -1) {
			own := false // NAME=${NAME:-x} is the person's, too
			for _, used := range shellName.FindAllStringSubmatch(found[2], -1) {
				own = own || used[1] == found[1]
			}
			if !own {
				skip = append(skip, found[1], found[3], found[4])
			}
		}
		for _, found := range shellName.FindAllStringSubmatch(text, -1) {
			if name := found[1]; name != "" && !strings.HasPrefix(name, "AJX_") && !slices.Contains(skip, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// shellValues are keyed digests of their values; nil for one that is not set. The
// trial's own values are compared by valuesProblem: these can also come from the
// person's shell.
func (r *Run) shellValues(ctx *plugin.Ctx, create bool) M {
	names := r.shellNames()
	if len(names) == 0 {
		return nil
	}
	key := spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), create)
	if key == "" {
		return nil
	}
	env, values := util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv), M{}
	for _, name := range names {
		values[name] = nil
		if value, set := env[name]; set {
			values[name] = spec.KeyedDigest(key, name+"\x00"+value)
		}
	}
	return M{"key": spec.KeyedDigest(key, "key"), "values": values}
}

// tellOtherShell names the variables that the cleanup gets otherwise than the
// attempt did. It is told, not refused: a session token is another one each day.
func (r *Run) tellOtherShell(ctx *plugin.Ctx) {
	before := util.Map(r.State["shell_values"])
	if before == nil {
		return
	}
	now, was := r.shellValues(ctx, false), util.MapOr(before["values"])
	unknown := now == nil || now["key"] != before["key"]
	var names []string
	for _, name := range r.shellNames() {
		if old, known := was[name]; known && (unknown || old != util.Get(now, "values", name)) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	what := "the cleanup uses variables that had another value when this attempt was made"
	if unknown {
		what = "the cleanup uses variables, and ajx cannot tell whether they had the same value when this attempt was made (its key is gone from .ajx-console)"
	}
	r.Log(fmt.Sprintf("[%s] WARNING %s: %s. If one names what is removed, what this attempt made can stay, also when the cleanup ends well: "+
		"look for it, and remove it yourself", r.RunID, what, strings.Join(names, ", ")))
}

func (r *Run) otherValues() string {
	return spec.ValuesChange(r.Spec, r.Cell, util.Map(r.State["command_values"]), r.RunDir)
}

func cleanupStages(state M) string {
	if util.Truthy(state["environment"]) {
		return "teardown,release,render,archive"
	}
	return "teardown,render"
}

// HeldNote is the file that a person must follow before anything else is done
// with an attempt whose agent moved their sign-in; "" when there is none.
func HeldNote(runDir string) string {
	if note := filepath.Join(runDir, heldFile); lexists(note) { // gone: they did, and the next run finds it so
		return note
	}
	return ""
}

// CleanupAgain is the command that repeats a cleanup which is on record as not
// confirmed; "" when none can: nothing is recorded, or something else comes first.
func CleanupAgain(state M, runDir string) string {
	runID := filepath.Base(runDir)
	_, problem := render.TeardownProblems[util.S(util.Get(state, "teardown", "status"))]
	ended := util.S(util.Get(state, "stages", "teardown", "status"))
	if !problem || ended != "done" && ended != "interrupted" || render.TeardownGone(state) || util.WorkerMayRun(state) || HeldNote(runDir) != "" {
		return ""
	}
	return "ajx run <trial> --runs " + runID + " --stages " + cleanupStages(state)
}

// noteWorkerLeft records what the worker left running for the checks, so that a
// later ajx can tell whether it still does.
func (r *Run) noteWorkerLeft() {
	r.State["worker_left"] = anyList(util.RecordedWorkerLeft(r.processRecordPath()))
	if runner, ok := r.Runner.(interface{ Began(*plugin.Ctx) string }); ok && r.inContainer() {
		r.State["container_began"] = runner.Began(r.Ctx())
	}
	if runner, ok := r.Runner.(interface{ WorkersLeft(*plugin.Ctx) bool }); ok && r.inContainer() {
		r.State["container_left"] = runner.WorkersLeft(r.Ctx())
	}
}

// endsAll notes, before everything in the attempt's container is ended (a check
// at its time limit, a stop), that the checks still to come miss what the worker left.
func (r *Run) endsAll() {
	if r.done("execute") && !r.done("verify") && r.State["container_left"] != false {
		r.State["worker_left_running"] = true
		_ = r.save() // a stop of ajx may not come back from here
	}
}

// missesWorld notes, for checks that another ajx left unasked, that what they
// look at is not there as the worker left it: ajx ended it as it gave up
// waiting, or the machine or the container was started again meanwhile.
func (r *Run) missesWorld(ctx *plugin.Ctx) {
	if r.workerRan {
		r.noteWorkerLeft() // what ended by itself meanwhile is no loss
		_ = r.save()
		return
	}
	if !r.done("execute") || r.cleanupBegan() {
		return
	}
	left, known := r.State["worker_left"]
	gone := util.LostSince(r.processRecordPath(), util.Strings(left), known)
	if runner, ok := r.Runner.(interface{ Ended(*plugin.Ctx) string }); ok && r.inContainer() && r.State["container_left"] != false {
		gone = gone || runner.Ended(ctx) != ""
	}
	began := util.S(r.State["container_began"])
	if runner, ok := r.Runner.(interface{ Began(*plugin.Ctx) string }); ok && !gone && began != "" && r.inContainer() { // its /tmp is empty then, too
		now := runner.Began(ctx)
		gone = now != "" && now != began
	}
	if gone {
		r.State["worker_left_running"] = true
	}
}

var (
	// what an owed command says itself about where compose looks, or another program behind it
	composeOption = regexp.MustCompile(`\bdocker[- ]compose\b[^;&|\n]*?\s(-f|--file|--project-directory|--env-file)(?:=|\s+)["']?(?:\$\{?PWD\}?/)?([^\s"';&|]+)`)
	movesFolder   = regexp.MustCompile(`(?:^|[\s;&|(])(?:cd|pushd)\s`)
	namesProject  = regexp.MustCompile(`(?m)^(?:name\s*:|\s*(?:export\s+)?COMPOSE_(?:PROJECT_NAME|FILE)\s*=)`)
	notInProject  = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// withProject gives an owed cleanup command the project name that docker compose
// made of the first folder: the saved one has another name, under which compose
// finds nothing and says that all is well. ctx stays as it is when the name comes
// from elsewhere, as compose has it: the variable would beat a compose file's own
// name, .env, and the folder of a file that -f names.
// shortcut: what a script behind the command does (another folder, -f) is not seen.
func (r *Run) withProject(cmd M, ctx *plugin.Ctx) *plugin.Ctx {
	home, text := util.S(r.paths()["workspace"]), util.S(cmd["run"])
	env := util.ChildEnv(ctx.CheckEnv, ctx.UnsetEnv)
	if r.EnvironmentProfile != nil || home == "" || home == ctx.Workspace || env["COMPOSE_PROJECT_NAME"] != "" || env["COMPOSE_FILE"] != "" || movesFolder.MatchString(text) {
		return ctx
	}
	settings, own := []string{".env"}, []string{}
	for _, option := range composeOption.FindAllStringSubmatch(text, -1) {
		switch path := filepath.Clean(option[2]); {
		case option[1] == "--env-file":
			settings = append(settings, path)
		case option[1] == "--project-directory" && path != ".", option[1] != "--project-directory" && len(own) == 0 && filepath.Dir(path) != ".":
			return ctx
		case isFile(filepath.Join(ctx.Workspace, path)):
			own = append(own, path)
		}
	}
	if len(own) == 0 {
		own = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}
	}
	found := false
	for i, name := range append(settings, own...) {
		data, err := os.ReadFile(filepath.Join(ctx.Workspace, name))
		if err == nil && namesProject.Match(data) {
			return ctx
		}
		found = found || err == nil && i >= len(settings)
	}
	project := strings.TrimLeft(notInProject.ReplaceAllString(strings.ToLower(filepath.Base(home)), ""), "_-")
	if !found || project == "" {
		return ctx
	}
	named := *ctx
	named.CheckEnv = util.MergeEnv(ctx.CheckEnv, map[string]string{"COMPOSE_PROJECT_NAME": project})
	return &named
}

// asksDocker: a check that is asked again after the archive, and that talks to a
// container: what that has mounted was the first folder.
func (r *Run) asksDocker(check M, ctx *plugin.Ctx) bool {
	home := util.S(r.paths()["workspace"])
	return r.EnvironmentProfile == nil && home != "" && home != ctx.Workspace && talksToDocker.MatchString(util.S(check["run"]))
}

var talksToDocker = regexp.MustCompile(`\b(docker|podman|nerdctl)\b`)
