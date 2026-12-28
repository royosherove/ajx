package runner

import (
	"maps"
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
		(isTerminal(r.Status("execute")) || !util.Contains(stages, "execute")) && r.addsTeardown(stages) && r.Status("teardown") != "interrupted" ||
		cut && util.S(util.Get(r.State, "teardown", "status")) != "ok" ||
		len(stages) == 0 && r.EnvironmentProfile != nil && r.Status("prepare") == "error" && !r.skip("teardown") // it is never prepared again
}

// checksRun: these stages (none: a plain run) ask the checks of an attempt whose worker ended, named or before the cleanup (inOrder).
func (r *Run) checksRun(stages []string) bool {
	return util.Contains(stages, "verify") || isTerminal(r.Status("execute")) && !r.skip("verify") &&
		(len(stages) == 0 || util.Contains(stages, "teardown") || r.addsTeardown(stages))
}

// runsNow is what these stages (none: a plain run) do with an attempt that began: they run its [[teardown]], and ask these of its [[verify]]
// checks. The question about another shell and the line that names the commands before the first one are both made from it.
func (r *Run) runsNow(stages []string) (cleans bool, checks []M) {
	ran := isTerminal(r.Status("execute"))
	if r.done("prepare") && ran && (util.Contains(stages, "prepare") || util.Contains(stages, "execute")) {
		return false, nil // such stages are refused for an attempt that ran
	}
	cleans = (isTerminal(r.Status("prepare")) || r.setupStarted()) && r.teardownRuns(stages) && !r.cleanedByHand && !r.teardownSettled() && !r.nothingStarted()
	first, refusal := r.checkAgain()
	if ran && refusal == "" && r.checksRun(stages) && !(CleanupOnly(stages) && changedSince(r.Spec, false) != "") { // else the cleanup goes on without them
		checks = r.stillAsked(first)
	}
	return cleans, checks
}

// namedNow is the trial with only the commands that this call can still run, and the attempts that run one.
func namedNow(sp M, plan []spec.PlanItem, runs []*Run, stages []string) (M, []spec.PlanItem) {
	left, items, asked := maps.Clone(sp), []spec.PlanItem{}, []any{}
	left["setup"], left["preflight"], left["teardown"] = nil, nil, nil
	for i, r := range runs {
		cleans, checks := r.runsNow(stages)
		if r.canStart(stages) {
			cleans, checks = true, util.Maps(sp["verify"])
			if !r.done("prepare") {
				left["setup"], left["preflight"] = sp["setup"], sp["preflight"]
			}
		}
		if cleans {
			left["teardown"] = sp["teardown"]
		}
		for _, check := range checks {
			asked = append(asked, check)
		}
		if cleans || len(checks) > 0 {
			items = append(items, plan[i])
		}
	}
	left["verify"] = asked
	return left, items
}

// canStart: the worker of this attempt can still start with these stages. After a [[setup]] or an environment that did not end well only the cleanup is owed.
func (r *Run) canStart(stages []string) bool {
	return !isTerminal(r.Status("execute")) && (len(stages) == 0 || util.Contains(stages, "prepare") || util.Contains(stages, "execute")) &&
		(r.done("prepare") || !r.setupStarted() && r.EnvironmentProfile == nil || !isTerminal(r.Status("prepare")))
}

// madeNothing: no [[setup]], no [[preflight]] and no environment of this attempt was started yet.
func (r *Run) madeNothing() bool {
	return !r.done("prepare") && !r.setupStarted() && r.State["commands_started"] != true
}

// variableGone refuses the checks and the cleanup of an attempt while a variable that its sign-in names for them has no value here, or one of the
// shell is not as it was when the attempt began (othershell.go): they could act on something else. Nothing of the attempt changes, so the same command goes on when it is back.
func (r *Run) variableGone(stages []string) error {
	if r.cleanedByHand || r.madeNothing() {
		return nil
	}
	auth, err := spec.AuthFor(r.Spec, r.Cell, "") // an attempt that is only looked at has none
	if err != nil {
		return nil // whoever needs it says the error
	}
	cleans, due := r.runsNow(stages)
	cleans = cleans && r.cleansWithCommand()
	commands := slices.ContainsFunc(due, r.startsCommand)
	checks := commands || len(addressNames(due)) > 0
	missing := ""
	if cleans || checks && commands { // no sign-in reaches an address
		missing = strings.Join(plugin.CommandsMiss(auth, spec.WorkerEnv(r.Spec, r.Cell, auth)), ", ")
	}
	goesOn := !cleans && !checks // to the worker, and then to all of them
	if goesOn && (!r.done("prepare") || isTerminal(r.Status("execute")) || len(stages) > 0 && !util.Contains(stages, "execute")) {
		return nil
	}
	why := "auth " + auth.Base().Profile + " has no value for " + missing + ", so the commands could act in another account. The attempt stays as it is. Set " + missing + " and repeat this command"
	if missing == "" {
		if cleans && r.marksLost() && r.otherValues() != "" {
			return nil // valuesProblem says it: the lost key is needed for more
		}
		if goesOn {
			due = util.Maps(r.Spec["verify"])
		} else if !checks {
			due = nil
		}
		due = slices.DeleteFunc(slices.Clone(due), func(check M) bool { return !canReach(check) })
		if why = r.askShell(cleans || goesOn && len(util.List(r.Spec["teardown"])) > 0, due); why == "" {
			why = r.askDocker()
		}
		if why == "" {
			return nil
		}
	}
	what, hand, lost := "its cleanup was not run", "", ""
	if checks && cleans {
		what, lost = "its checks and its cleanup were not run", " (its checks are not asked then)"
	}
	if cleans && (isTerminal(r.Status("execute")) || !r.done("prepare")) { // one whose worker can still start has nothing to confirm
		hand = ". Or remove what it made yourself, and say so: `ajx run <trial> --runs " + r.RunID + " --stages " + strings.TrimPrefix(cleanupStages(r.State), "verify,") + " --cleaned-by-hand`" + lost
	} else if !cleans {
		what = map[bool]string{true: "its worker was not run", false: "its checks were not run"}[goesOn]
	}
	return &waits{spec.Errorf("%s", spec.NameOutput(r.Spec, r.RunID+": "+what+": "+why+hand))}
}

// waits: nothing changed since the attempt, it goes on when the variable is there (TrialRefused).
type waits struct{ error }

func (w *waits) Unwrap() error { return w.error }

// WaitsForVariable is what variableGone says of an attempt that nobody works on, for a plain run now.
func WaitsForVariable(sp M, id string) string {
	plan, _ := spec.RunPlan(sp, nil)
	if r := attemptOf(sp, plan, id); r != nil {
		if err := r.variableGone(nil); err != nil {
			return strings.NewReplacer(" was not run: ", " waits: ", " were not run: ", " wait: ", "repeat this command", "type `ajx run <trial>` again").Replace(err.Error())
		}
	}
	return ""
}

// valuesProblem refuses a cleanup whose commands would get other variables than
// the attempt ran with: they could remove something else, and leave what the
// attempt made. The values themselves are kept nowhere: they can be secret.
func (r *Run) valuesProblem(stages []string) error {
	if err := r.variableGone(stages); err != nil {
		return err
	}
	if r.cleanedByHand || len(util.List(r.Spec["teardown"])) == 0 ||
		r.madeNothing() || // and it is prepared with today's values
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
	} else if r.cellGone {
		put = "Put it back as it was when the attempt ran"
	}
	put += ", and repeat this command; then change them again. Or remove"
	if !spec.CanPutBack(why) {
		put = "Remove"
	}
	return spec.Errorf("%s", spec.NameOutput(r.Spec, r.RunID+": its cleanup was not run: "+why+
		", so its commands could remove something else and leave what this attempt made. "+first+put+" what it made yourself, and say so: `ajx run <trial> --runs "+
		r.RunID+" --stages "+strings.TrimPrefix(cleanupStages(r.State), "verify,")+" --cleaned-by-hand`"))
}

var (
	shellName = regexp.MustCompile(`\\.|\$\{?!?([A-Za-z_][A-Za-z0-9_]*)`)
	setsName  = regexp.MustCompile(`(?:^|[\s;&|({])(?:([A-Za-z_][A-Za-z0-9_]*)=([^\s;&|)]*)|for\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\s|read\s+(?:-\w+\s+)*([A-Za-z_][A-Za-z0-9_]*))`)
	shellsOwn = []string{"PATH", "PWD", "OLDPWD", "SHLVL", "_", "VIRTUAL_ENV", "GIT_CEILING_DIRECTORIES"} // the last two by ajx, too
)

// shellNames are the variables that the text of these commands names
// and does not set. An environment profile says itself which ones they get.
// shortcut: a name that only a script behind the command reads is not seen.
func (r *Run) shellNames(commands []M) (names []string) {
	names = addressNames(commands)
	for _, cmd := range commands {
		if r.EnvironmentProfile != nil {
			break
		}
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

// addressNames are the variables in the addresses of these checks. ajx itself fills them in, always from the shell.
func addressNames(checks []M) (names []string) {
	for _, check := range checks {
		if check["type"] == "http" {
			names = append(names, plugin.EnvRefs(util.S(check["url"]))...)
		}
	}
	return names
}

// canReach: it can reach another place in another shell: a command, a plugin's check, an address with a variable in it.
func canReach(check M) bool {
	return check["type"] != "file_exists" && (check["type"] != "http" || len(addressNames([]M{check})) > 0)
}

// addressChanged: a check would ask another server than when the attempt began.
func (r *Run) addressChanged() bool {
	web := slices.DeleteFunc(util.Maps(r.Spec["verify"]), func(check M) bool { return check["type"] != "http" })
	found, _, _, _ := r.otherShell(false, web)
	return len(found) > 0
}

// noteOlderShell marks an attempt that an older ajx began and whose cleanup is owed, when
// this shell holds a variable with a path into the starting files: the older one gave it to
// the attempt's commands as it is, this one points it at the workspace. What they made can
// then be where the cleanup does not look. The mark stays until --cleaned-by-hand.
func (r *Run) noteOlderShell() error {
	if r.State["shell_led"] == true || r.copied || r.EnvironmentProfile != nil || !util.Truthy(r.State["paths"]) ||
		len(util.List(r.Spec["teardown"])) == 0 || util.S(util.Get(r.State, "teardown", "status")) == "ok" ||
		r.Status("execute") == "" && len(util.List(r.Spec["setup"]))+len(util.List(r.Spec["preflight"])) == 0 { // nothing of the trial's ran
		return nil
	}
	ctx, names := r.Ctx(), util.Strings(r.State["older_shell"])
	known := len(names)
	for _, name := range spec.ShellLeadsBack(r.Spec, ctx.Workspace, util.ChildEnv(nil, ctx.UnsetEnv)) {
		if strings.Contains(ctx.CheckEnv[name], ctx.Workspace) && !slices.Contains(names, name) { // else the trial sets it
			names = append(names, name)
		}
	}
	if len(names) == known {
		return nil
	}
	r.State["older_shell"] = anyList(names)
	return r.save()
}

// leftBehind says why a cleanup whose commands ended well is not confirmed: what docker
// still has, and the mark of noteOlderShell. answered: docker did.
func (r *Run) leftBehind(ctx *plugin.Ctx) (left string, answered bool) {
	left, answered = r.composeLeft(ctx)
	names := strings.Join(util.Strings(r.State["older_shell"]), ", ")
	if names == "" {
		return left, answered
	}
	if left != "" {
		left += ". Also, "
	}
	return left + "an older ajx began this attempt; " + names + " led its commands to your project's folder then, and leads to the workspace now: " +
		"look whether what it made is gone, then repeat this with --cleaned-by-hand", answered
}

func (r *Run) otherValues() string {
	why := spec.ValuesChange(r.Spec, r.Cell, util.Map(r.State["command_values"]), r.RunDir)
	if why != "" && r.cellGone && !spec.CannotTell(why) { // not which value it is: that of its own env went with it
		return "its cell is gone from " + filepath.Base(util.S(r.Spec["path"])) + ", and without it its variables are not the same"
	}
	return why
}

func cleanupStages(state M) string {
	first := ""
	if util.Truthy(state["checks_wait"]) { // they are asked before the cleanup takes their world away
		first = "verify,"
	}
	if util.Truthy(state["environment"]) {
		return first + "teardown,release,render,archive"
	}
	return first + "teardown,render"
}

// HeldNote is the file that a person must follow before anything else is done
// with an attempt whose agent moved their sign-in; "" when there is none.
func HeldNote(runDir string) string {
	if note := filepath.Join(runDir, heldFile); lexists(note) { // gone: they did, and the next run finds it so
		return note
	}
	return ""
}

// CleanupAgain is the way on (render.CleanupWay) for a cleanup which is on record as not
// confirmed; "" when there is none: nothing is recorded, or something else comes first.
func CleanupAgain(state M, runDir string) string {
	runID := filepath.Base(runDir)
	_, problem := render.TeardownProblems[util.S(util.Get(state, "teardown", "status"))]
	ended := util.S(util.Get(state, "stages", "teardown", "status"))
	if !problem || ended != "done" && ended != "interrupted" || util.WorkerMayRun(state) || HeldNote(runDir) != "" {
		return ""
	}
	return render.CleanupWay(state, "ajx run <trial> --runs "+runID+" --stages "+cleanupStages(state))
}

// HeldSteps are the steps before a held cleanup is repeated and the other ways, nil when CleanupAgain names no such way.
func HeldSteps(state M, runDir string) (first, others []string) {
	if CleanupAgain(state, runDir) == "" {
		return nil, nil
	}
	return render.HeldSteps(state, "ajx run <trial> --runs "+filepath.Base(runDir)+" --stages "+cleanupStages(state))
}

const teardownFirst = ". Its own teardown commands did not end well: repeat them first"

// LeftCleanup says why the cleanup of an attempt that nobody works on is not confirmed, and
// names the command that goes on with it: none when these words have it, or when they name a
// step that comes first. "" for a cleanup that is confirmed.
func LeftCleanup(state M, runDir string) (why, again string) {
	runID, ended := filepath.Base(runDir), util.S(util.Get(state, "stages", "teardown", "status"))
	if CopiedAttempt(runDir, state) != "" { // that is the first folder's
		return "", ""
	}
	util.NoteOlderCut(state, runDir)
	status := util.S(util.Get(state, "teardown", "status"))
	if _, problem := render.TeardownProblems[status]; problem && (ended == "done" || ended == "interrupted") {
		why = render.TeardownProblem(status, state)
		if way := CleanupAgain(state, runDir); way != "" && !render.TeardownGone(state) {
			hand := render.ByHand(state)
			again = "ajx run <trial> --runs " + runID + " --stages " + cleanupStages(state) + hand
			if render.Steps(state) && (hand == "" || util.Truthy(util.Get(state, "teardown", "failed")) || util.Truthy(util.Get(state, "teardown", "auth_errors"))) { // more than one step
				why += ". " + way
			}
		}
	} else if problem && ended == "running" && AbandonedAttempt(runDir, state) == nil {
		return "its cleanup is running now, says the lock " + filepath.Join(filepath.Dir(filepath.Dir(runDir)), ".lock"), ""
	} else if why = cleanupLeft(runDir, state); why != "" && util.OlderWorker(state, runDir) == "" {
		again = "ajx run <trial> --runs " + runID + " --stages " + StopStages
		if render.ClientCut(state) {
			why += teardownFirst
		}
	}
	if box := render.LeftContainer(state, runID); box != "" {
		if why != "" {
			why += ". Its "
		}
		why += box
		if !render.Steps(state) { // else those words have no command
			again = ""
		}
	}
	if note := HeldNote(runDir); note != "" && why != "" {
		return why + ". First do what " + note + " says", ""
	}
	return why, again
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
