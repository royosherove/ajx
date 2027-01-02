package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// MatrixOpts are RunMatrix's optional arguments (Python run_matrix keywords).
// Synthesize mirrors Python's synthesize=True default only when set: callers
// pass Synthesize: !noSynthesis.
type MatrixOpts struct {
	OnlyCells     []string
	OnlyRuns      []string // attempt ids (`<cell>-r<N>`); set = only these attempts of the plan
	Stages        []string
	KeepWorkspace bool
	DryRun        bool
	Anew          bool // new attempts are ordered: what a killed ajx still has is not asked about
	CleanedByHand bool // the person says the named attempts are cleaned up: teardown runs no command
	Synthesize    bool
	Log           func(string) // nil = print to stdout
}

// RunMatrix runs (or resumes) every planned attempt of a trial and renders the
// matrix report. It returns matrix-plan.json's content. Cancelling ctx
// interrupts the runs (worker stopped, teardown, release, credential purge,
// archive) and returns an error satisfying util.Interrupted; the lock is
// always released.
func RunMatrix(ctx context.Context, sp M, o MatrixOpts) (M, error) {
	if dead := spec.DeadOutput(sp); dead != "" { // before anything makes that folder
		if left, _ := LeftProblem(sp); left != "" {
			return nil, &LockedError{left}
		} else if err := LockError(util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_output_name"])); err != nil {
			return nil, err
		}
		return nil, spec.Errorf("%s", dead)
	}
	out, tell := util.S(util.Get(sp, "trial", "output_dir")), o.Log
	if tell == nil {
		tell = func(m string) { fmt.Println(m) }
	}
	if util.Truthy(sp["_cleanup_only"]) && !isDir(out) {
		return nil, cmp.Or(Question(out, false), error(spec.Errorf("cleanup requires an existing matrix output directory")))
	}
	if err := CheckFixture(sp, o); err != nil {
		return nil, err
	}
	if problem, err := util.While(ctx, func() error { return CheckStart(sp, o) }); err != nil {
		return nil, &interruptError{}
	} else if problem != nil {
		return nil, problem
	}
	if !o.DryRun && (len(o.Stages) == 0 || util.Contains(o.Stages, "prepare") || util.Contains(o.Stages, "execute")) { // it can start a worker
		// Asked before the folder is made, which would stand in the way of one that a person puts back.
		if left, _ := LeftProblem(sp); left != "" {
			return nil, &LockedError{left}
		}
		refused, note := SecondRun(out, util.S(sp["_output_name"]))
		if refused != nil {
			return nil, refused
		} else if note != "" {
			tell(note)
		}
	}
	l, err := AcquireMatrixLock(util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_output_name"]))
	if err != nil {
		return nil, err
	}
	defer l.Close()
	if from := spec.ApartFrom(out); isDir(from) { // the cleanup of an attempt that is gone there: it can reach what a newer one works with
		of, err := AcquireMatrixLock(from)
		if err != nil {
			return nil, err
		}
		defer of.Close()
		for _, id := range AttemptsOf(out) {
			mine, there := filepath.Join(out, "runs", id), filepath.Join(from, "runs", id)
			if (len(o.OnlyRuns) == 0 || slices.Contains(o.OnlyRuns, id)) && spec.TokenOf(there) != spec.TokenOf(mine) && owesIn(there) {
				return nil, spec.Errorf("a newer %s stands in `%s`, and its own cleanup is not confirmed. Finish that first: `ajx status %s`", id, from, util.ShellQuote(from))
			}
		}
	}
	return RunMatrixLocked(ctx, sp, o, l)
}

// CheckFixture refuses a fixture that cannot be copied before a run makes its
// output folder, so the refusal leaves nothing behind. Cleanup copies nothing.
func CheckFixture(sp M, o MatrixOpts) error {
	if util.Truthy(sp["_cleanup_only"]) || CleanupOnly(o.Stages) {
		return nil
	}
	_, err := spec.FixtureFilter(sp, "")
	return err
}

// CheckStart refuses to start an attempt whose cell asks for something ajx
// would drop, lacks the key that it names, or mounts a folder that is not there, or whose
// starting files lead back to the person's folder, or a new one whose folder
// would lie in the person's project. An attempt whose worker,
// setup or environment profile began is not asked: a rerun only cleans it up. One
// whose worker would still start is. A folder that [[setup]] or [[preflight]] may
// still make is asked for right before the worker starts.
func CheckStart(sp M, o MatrixOpts) error {
	starts := len(o.Stages) == 0 || util.Contains(o.Stages, "execute") || util.Contains(o.Stages, "prepare")
	if util.Truthy(sp["_cleanup_only"]) || !starts {
		return nil
	}
	plan, err := spec.RunPlan(sp, o.OnlyCells)
	if err == nil && o.OnlyRuns != nil {
		plan, err = onlyRuns(plan, o.OnlyRuns)
	}
	if err != nil {
		return err
	}
	var found, began []string
	begins := false
	for _, it := range plan {
		id := util.Str(it.Cell["id"])
		state := savedState(sp, fmt.Sprintf("%s-r%d", id, it.Rep))
		prepare := util.S(util.Get(state, "stages", "prepare", "status"))
		if hasBegun(sp, state) {
			if !isTerminal(util.S(util.Get(state, "stages", "archive", "status"))) {
				began = append(began, fmt.Sprintf("%s-r%d", id, it.Rep))
			}
			continue
		}
		begins = true
		problems := spec.SettingProblems(sp, it.Cell)
		if !o.DryRun {
			problems = append(problems, spec.MissingKeys(sp, it.Cell, o.Stages)...)
		}
		if prepare == "done" || len(util.List(sp["setup"]))+len(util.List(sp["preflight"])) == 0 {
			problems = append(problems, spec.MissingMounts(sp, it.Cell)...)
		}
		if len(problems) > 0 {
			found = append(found, "cell "+id+": "+strings.Join(problems, "; "))
		}
	}
	if begins {
		if why, _ := spec.ReporterKeyProblem(sp, o.Stages); why != "" {
			found = append(found, why)
		}
		for _, f := range spec.StartingFiles(sp) {
			if f.Early || f.Stops && len(util.List(sp["setup"])) == 0 { // else asked again after it, in prepare
				found = append(found, f.Text)
			}
		}
	}
	inside := RootProblem(sp, plan)
	if inside != "" {
		found = append([]string{inside}, found...)
	}
	if len(found) > 0 {
		found = util.Uniq(found)
		if len(began) > 0 && inside == "" {
			found = append(found, "to clean up what began, run with --runs "+strings.Join(began, ","))
		}
		return spec.Errorf("%s", strings.Join(found, "; "))
	}
	return nil
}

// savedState is the record of an attempt, with the [[setup]] that an older ajx did not note.
func savedState(sp M, id string) M {
	dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", id)
	state := util.ReadMap(filepath.Join(dir, "state.json"))
	if util.OlderSetupBegan(state, sp, dir) {
		state["setup_started"] = true
	}
	return state
}

// hasBegun: the worker, the setup or the environment profile of the attempt began.
// One that was cut before that is prepared again, in a new folder (Run.skip).
func hasBegun(sp, state M) bool {
	prepare, execute := util.S(util.Get(state, "stages", "prepare", "status")), util.S(util.Get(state, "stages", "execute", "status"))
	return isTerminal(execute) || execute == "running" || prepare == "interrupted" && SetupMayHaveRun(sp, state) || prepare != "done" &&
		(util.Truthy(state["setup_started"]) || util.Truthy(state["environment_contract_sha256"]))
}

// preparedInside asks spec.PreparedInside for each attempt of the plan whose worker
// would start for the first time in a folder that is there already.
func preparedInside(sp M, plan []spec.PlanItem) (stops, warnings []string) {
	for _, it := range plan {
		id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		state := savedState(sp, id)
		if len(state) > 0 && state["compose_project"] == nil {
			if r, err := loadRun(sp, it.Cell, it.Rep, func(string) {}, true); err == nil && r.olderChecks() != "" {
				warnings = append(warnings, r.olderChecks())
			}
		}
		if util.S(util.Get(state, "stages", "prepare", "status")) != "done" || hasBegun(sp, state) {
			continue
		}
		if text, stop := spec.PreparedInside(sp, it.Cell, id, util.S(util.Get(state, "paths", "workspace")), state["root_asked"] == true); stop {
			stops = append(stops, text)
		} else if text != "" {
			warnings = append(warnings, text)
		}
	}
	return stops, warnings
}

// PreparedInside are its warnings; RootProblem names the others.
func PreparedInside(sp M, plan []spec.PlanItem) []string {
	_, warnings := preparedInside(sp, plan)
	return warnings
}

// RootProblem is why no new attempt of the plan may start in trial.workspace_root
// (spec.RootInside), nor in one of its folders that is there already. It also says what has
// to be ended first: a refused run looks for no worker that was left.
func RootProblem(sp M, plan []spec.PlanItem) string {
	var fresh []M
	var open []string
	running := ""
	for _, it := range plan {
		id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		state := savedState(sp, id)
		if !hasBegun(sp, state) {
			if util.S(util.Get(state, "stages", "prepare", "status")) != "done" {
				fresh = append(fresh, it.Cell)
			}
		} else if util.S(util.Get(state, "stages", "archive", "status")) != "done" &&
			util.S(util.Get(state, "teardown", "status")) != "ok" && // else its folder was kept
			!(util.S(util.Get(state, "stages", "prepare", "status")) == "done" && util.S(util.Get(state, "stages", "teardown", "status")) == "done") { // a failed cleanup is repeated by name only
			open = append(open, id)
			if util.S(util.Get(state, "stages", "execute", "status")) == "running" {
				running = "; a worker may still run"
			}
		}
	}
	found, _ := preparedInside(sp, plan)
	if inside := spec.RootInside(sp, fresh...); inside != "" {
		found = append([]string{inside}, found...)
	}
	if len(found) == 0 {
		return ""
	}
	inside := strings.Join(found, "; ")
	if len(open) > 0 {
		inside += ". First, before you change the trial file, finish what was begun (" + strings.Join(open, ", ") + running + "): " +
			strings.Replace(spec.NameOutput(sp, "ajx run <trial> --runs "+strings.Join(open, ",")), "<trial>", util.ShellQuote(util.S(sp["path"])), 1)
	}
	problem, call := LeftProblem(sp)
	for _, left := range []string{problem, call} {
		if left != "" {
			inside += ". Also: " + left
		}
	}
	return inside
}

// matrixInspection is a read-only snapshot taken while the caller holds the
// output lock. Both validation and execution use this same contract check.
type matrixInspection struct {
	trial, meta, profiles M
	out                   string
	plan                  []spec.PlanItem
	parallel              int
	recovery              bool
	inputs                *spec.InputCheck // nil during recovery
}

// CheckedOtherwise names the attempts that were checked with other checks than
// the trial has now. Each keeps the full definition of its checks in
// verify.json, so this holds also where matrix-plan.json was written anew: the
// Python CLI of v1.2.3 did that after a changed check.
func CheckedOtherwise(sp M) []string {
	var found []string
	now := util.List(TaskInputs(sp)["verify"])
	var written []any // the CLI of v1.2.3 wrote dates in another form there
	if data, err := util.MarshalIndent(M{"verify": sp["verify"]}); err == nil {
		if again, err := util.DecodeJSON(data); err == nil {
			written = util.List(util.Get(again, "verify"))
		}
	}
	runs := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs")
	entries, _ := os.ReadDir(runs) // sorted; the path can hold a pattern sign
	for _, entry := range entries {
		saved, ok := util.ReadMap(filepath.Join(runs, entry.Name(), "verify.json"))["checks"].([]any)
		if !ok {
			continue
		}
		differs := len(saved) != len(now)
		for i, check := range util.Maps(saved) {
			then := util.Copy(util.Map(check["definition"]))
			if ok = ok && util.Map(check["definition"]) != nil; !ok || differs || i >= len(now) {
				continue
			}
			then["name"] = check["name"]
			if _, err := plugin.NewCheck(util.S(then["type"])); err != nil {
				// A Python check plugin could write into its definition and give the result another name.
				then["name"] = util.Get(now[i], "name")
				for k := range then {
					if _, today := util.Map(now[i])[k]; !today {
						delete(then, k)
					}
				}
			}
			differs = !PyEqual(spec.AsToday(sp, then), now[i]) && !(i < len(written) && PyEqual(then, written[i]))
		}
		if ok && differs { // not ok: a check without a definition, nothing to compare
			found = append(found, entry.Name())
		}
	}
	return found
}

// changedCondition is something that the trial says otherwise now than when the
// attempts of its output folder were made: what, for a person, and the words
// with which a run refuses to go on there.
type changedCondition struct{ what, refusal string }

// changedConditions compares today's trial with the record in the output folder
// (meta), apart from the files, which spec.CheckInputs compares. A run refuses
// for the first; what starts nothing names them all: the two cannot disagree.
func changedConditions(sp, meta M, out string, skills bool) []changedCondition {
	var found []changedCondition
	add := func(what, refusal string) { found = append(found, changedCondition{what, refusal}) }
	commands := "the checks, commands or task inputs in " + filepath.Base(util.S(sp["path"])) + " (changed)"
	if saved, recorded := meta["task_inputs"]; !recorded {
		add("the checks, commands and task inputs (matrix-plan.json has no record of them)", "the existing attempts have no recorded task-input contract; "+
			"use a new output directory, or request only cleanup stages")
	} else if !PyEqual(spec.AsToday(sp, saved), TaskInputs(sp)) {
		add(commands, "verification, setup, preflight, teardown or task inputs changed; "+
			"use a new output directory, or request only cleanup stages to recover the original attempts")
	}
	if others := CheckedOtherwise(sp); len(others) > 0 {
		add(commands, "verification changed: "+spec.InputList(others)+" had other checks (see verify.json there), so the recorded results "+
			"do not answer today's checks; use a new output directory, or request only cleanup stages to recover the original attempts")
	}
	if util.Truthy(meta["normalized_profiles"]) {
		for _, what := range changedProfiles(util.MapOr(spec.AsToday(sp, meta["normalized_profiles"])), spec.Today(sp, skills), util.S(meta["task_prompt_sha256"]), filepath.Dir(util.S(sp["path"]))) {
			add(what, "matrix profiles or task changed; use a new trial output directory "+
				"or request only cleanup stages to recover the original attempts")
		}
	}
	if other := otherTrial(out, meta, sp); other != "" {
		add("the trial folder: "+PyRepr(other)+" -> "+PyRepr(filepath.Dir(util.S(sp["path"]))),
			fmt.Sprintf("this output folder holds the attempts of another trial (%s); give each trial its own trial.output_dir", other))
	}
	changes := ContractChanges(SavedContract(out, meta, sp), CellsContract(sp))
	for _, change := range changes {
		add(change, "this output folder holds attempts made with other settings ("+joinSemi(changes[:min(6, len(changes))])+"); use a new trial "+
			"output directory so the attempts stay comparable, or request only cleanup stages")
	}
	return found
}

// changedProfiles names the task prompt and each named profile that is another one now.
func changedProfiles(saved, now M, prompt, base string) []string {
	var found []string
	if sum := util.S(now["prompt_sha256"]); sum != prompt {
		file, word := util.S(now["prompt"]), "changed"
		if rel, err := filepath.Rel(base, file); err == nil && file != "" {
			file = rel
		}
		if file != "" {
			file = " " + file
		}
		if sum == "" {
			word = "gone, or cannot be read"
		}
		found = append(found, "the task prompt"+file+" ("+word+")")
	}
	for _, key := range []string{"environments", "agent_configurations"} {
		if problem := util.S(now[key+"_problem"]); problem != "" {
			found = append(found, "["+key+"] (cannot be used now: "+problem+")")
			continue
		}
		if now[key] == nil {
			continue // not asked
		}
		then, today := util.MapOr(saved[key]), util.MapOr(now[key])
		names := map[string]any{}
		maps.Copy(names, then)
		maps.Copy(names, today)
		for _, name := range util.SortedKeys(names) {
			_, was := then[name]
			_, is := today[name]
			switch {
			case !was:
				found = append(found, "["+key+"."+name+"] (new)")
			case !is:
				found = append(found, "["+key+"."+name+"] (gone)")
			case ProfileContract(M{key: M{name: then[name]}}) != ProfileContract(M{key: M{name: today[name]}}):
				found = append(found, "["+key+"."+name+"] (changed)")
			}
		}
	}
	return found
}

// InputsSince compares the files a check can read, and what the trial file says
// about checks and conditions, with those the recorded attempts were made with.
func InputsSince(sp M) *spec.InputCheck { return InputsSinceFor(sp, true) }

// InputsSinceFor: a run that only cleans up asks without skills (spec.Today).
func InputsSinceFor(sp M, skills bool) *spec.InputCheck {
	c := spec.CheckInputs(sp)
	if !c.Started {
		return c
	}
	out := util.S(util.Get(sp, "trial", "output_dir"))
	files := slices.Clone(c.Changed)
	var first, rest []string
	for _, changed := range changedConditions(sp, util.ReadMap(filepath.Join(out, "matrix-plan.json")), out, skills) {
		what := changed.what
		if file, isPrompt := strings.CutPrefix(what, "the task prompt "); isPrompt && strings.Contains(file, " (") && slices.ContainsFunc(files, func(f string) bool {
			return strings.HasPrefix(f, file[:strings.LastIndex(file, " (")+2])
		}) {
			continue // the comparison of the files names it
		}
		if strings.HasPrefix(what, "the checks, commands") {
			if c.Record == nil && strings.HasSuffix(what, "no record of them)") {
				continue // an older ajx: Older says that nothing is known
			}
			first = append(first, what)
		} else {
			rest = append(rest, what)
		}
	}
	c.Changed = append(append(util.Uniq(first), files...), rest...)
	return c
}

// howBack points at the way back when ajx kept files of the person that are not as before.
func howBack(sp M, out string, paths []string) string {
	states := make([]M, len(paths))
	for i, path := range paths {
		states[i] = util.ReadMap(path)
		dir := filepath.Dir(path)
		from, _ := locate(dir, states[i], sp)
		was := filepath.Dir(filepath.Dir(util.OrStr(wasIn(dir, states[i], from), dir)))
		if left, _ := LeftTexts(was, "", util.S(sp["path"]), false); left != "" && util.Get(states[i], "project_folder", "not_looked") == stoppedBefore &&
			len(util.GlobIn(filepath.Dir(spec.KeptFor(out).Reports()), "all-*/f")) > 0 {
			return ". ajx has a copy of your project from before " + filepath.Base(dir) + ", and can look what is gone only when nothing of that attempt runs any more: " + left + " Then type this command again"
		}
	}
	if !slices.ContainsFunc(NotBack(sp, make([]string, len(states)), states, false), func(part M) bool { return part["kept"] != "" && part["reports"] != true }) {
		return ""
	}
	return ". ajx kept files of yours that a command of the trial may have changed: `ajx status " + util.ShellQuote(out) + "` says how to bring them back"
}

func inspectMatrix(sp M, o MatrixOpts) (*matrixInspection, error) {
	recovery := util.Truthy(sp["_cleanup_only"])
	if recovery && !CleanupOnly(o.Stages) {
		return nil, spec.Errorf("saved cleanup profiles allow only teardown, release, render and archive")
	}
	trial := util.MapOr(sp["trial"])
	out := util.S(trial["output_dir"])
	if dead := spec.DeadOutput(sp); dead != "" {
		return nil, spec.Errorf("%s", dead)
	}
	if recovery && !isDir(out) {
		return nil, spec.Errorf("cleanup requires an existing matrix output directory")
	}
	var unknown []string
	for _, s := range o.Stages {
		if !util.Contains(Stages, s) {
			unknown = append(unknown, s)
		}
	}
	if len(unknown) > 0 {
		return nil, spec.Errorf("unknown stage(s) %s; stages are %s", pyList(unknown), pyList(Stages))
	}
	plan, err := spec.RunPlan(sp, o.OnlyCells)
	if err != nil {
		return nil, err
	}
	if o.OnlyRuns != nil {
		if recovery { // an attempt that is no longer planned can still owe its cleanup
			for _, it := range Unplanned(sp, out) {
				if it.Cell["harness"] != nil && (len(o.OnlyCells) == 0 || util.Contains(o.OnlyCells, util.Str(it.Cell["id"]))) {
					plan = append(plan, it)
				}
			}
		}
		if plan, err = onlyRuns(plan, o.OnlyRuns); err != nil {
			return nil, err
		}
	}
	parallel := util.Int(trial["parallel"], 1)
	// Cleanup of recorded attempts is not held up by a report file.
	if found := render.ForeignFiles(out, util.S(util.Get(sp, "task", "prompt_sha256"))); !recovery && len(found) > 0 {
		return nil, &render.ForeignError{Paths: found}
	}
	if saved := filepath.Join(out, "task-prompt.md"); !recovery && isDir(saved) {
		return nil, spec.Errorf("cannot save a copy of the task prompt as %s: a folder has that name; "+
			"use another output folder, or move it away", saved)
	}
	metaV, err := ReadJSON(filepath.Join(out, "matrix-plan.json"), nil)
	if err != nil {
		return nil, err
	}
	meta := util.MapOr(metaV)
	profiles := M{"schema_version": int64(1), "environments": valueOr(sp, "environments", M{}),
		"agent_configurations": valueOr(sp, "agent_configurations", M{})}
	states := util.GlobIn(out, "runs/*/state.json")
	hasStates := len(states) > 0
	if !recovery && hasStates {
		if changed := changedConditions(sp, meta, out, true); len(changed) > 0 {
			return nil, spec.Errorf("%s%s", changed[0].refusal, howBack(sp, out, states))
		}
	}
	var inputs *spec.InputCheck
	if !recovery {
		inputs = spec.CheckInputs(sp)
		finishes := Finishes(sp, inputs, plan, o.Stages)
		if len(inputs.Changed) > 0 && !finishes {
			return nil, spec.Errorf("the attempts in this output folder are older than these changes: %s. A check, a command or "+
				"the worker may depend on them, so the recorded results are not today's, and nothing was run or checked again; use a new "+
				"output directory, undo the changes (put a changed or missing file back, move a new file or a saved output away), or request only cleanup stages to recover the original attempts%s%s",
				spec.InputList(inputs.Changed), CanFinish(sp, inputs, plan), howBack(sp, out, states))
		}
		if len(inputs.Doubt) > 0 && !finishes {
			return nil, spec.Errorf("it is not known whether the attempts in this output folder are about today's files: an older ajx made them "+
				"and recorded none, and now this is other: %s. Nothing was run or checked again; use a new output directory, put back what was "+
				"there when this ajx first ran here, or request only cleanup stages to recover the original attempts%s", spec.InputList(inputs.Doubt), CanFinish(sp, inputs, plan))
		}
	}
	if recovery {
		// Unstarted repetitions own nothing; never create new attempts during recovery.
		var kept []spec.PlanItem
		for _, it := range plan {
			if isFile(filepath.Join(out, "runs", fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep), "state.json")) {
				kept = append(kept, it)
			}
		}
		plan = kept
		if len(plan) == 0 {
			return nil, spec.Errorf("no recorded attempts were found for cleanup")
		}
	}
	// A worker that may still run is asked about before anything is written or started.
	var ids, reasons, back []string
	for _, it := range plan {
		run, err := loadRun(sp, it.Cell, it.Rep, nil, true)
		if err != nil {
			return nil, err
		}
		if err := run.placeProblem(o.Stages); err != nil { // first: a copy's worker belongs to another folder
			return nil, err
		}
		if run.cleanedByHand = o.CleanedByHand; run.Status("execute") != "running" { // else its worker is ended first
			if err := run.valuesProblem(o.Stages); err != nil {
				var variable *waits
				if left := leftBeside(sp, plan); left != "" && errors.As(err, &variable) { // this refusal comes before their end
					err = &waits{spec.Errorf("%s%s", err.Error(), left)}
				}
				return nil, err
			}
			if why := run.mustPutBack(o.Stages); why != "" {
				back = append(back, why)
			}
		}
		if reason := util.OlderWorker(run.State, run.RunDir); reason != "" && !run.copied {
			if len(ids) > 0 {
				reason = run.RunID + ": " + reason
			}
			ids, reasons = append(ids, run.RunID), append(reasons, reason)
		}
	}
	if len(ids) > 0 {
		return nil, &ProcessRecoveryError{RunID: ids[0], Reason: strings.Join(reasons, "\n")}
	}
	if len(back) > 0 { // all at once, so that one look and one paste do
		return nil, spec.Errorf("%s", strings.Join(back, "\n"))
	}
	// Refuse the entire explicit replay request before updating provenance or
	// starting any newly added cells/repetitions in the same matrix.
	for _, it := range plan {
		run, err := loadRun(sp, it.Cell, it.Rep, nil, true)
		if err != nil {
			return nil, err
		}
		if o.DryRun {
			continue
		}
		var blocked []string
		for _, stage := range o.Stages {
			if util.Contains(NotRedoable, stage) && isTerminal(run.Status(stage)) &&
				!(run.setupStarted() && !run.done("prepare")) {
				blocked = append(blocked, stage)
			}
		}
		if len(blocked) > 0 {
			return nil, &StageRefusalError{RunID: run.RunID, Stages: blocked}
		}
		if util.Contains(o.Stages, "verify") {
			if _, refusal := run.checkAgain(); refusal != "" {
				if len(plan) > 1 {
					refusal += ". Nothing was done for the other attempts: name those you mean with --runs"
				}
				return nil, &StageRefusalError{RunID: run.RunID, Stages: []string{"verify"}, Reason: refusal}
			}
		}
	}
	return &matrixInspection{trial: trial, meta: meta, profiles: profiles,
		out: out, plan: plan, parallel: parallel, recovery: recovery, inputs: inputs}, nil
}

// endCut ends what a killed ajx left at work in these attempts, and returns them. Until then nobody can ask about their checks and
// their cleanup, and a worker that does not end refuses the call: both come before anything of the call starts.
func endCut(ctx context.Context, sp M, checked *matrixInspection, o MatrixOpts, reports *spec.Reports, log func(string)) (cut []*Run, err error) {
	for _, it := range checked.plan {
		run, err := loadRun(sp, it.Cell, it.Rep, log, true)
		if err == nil && run.workerLeft() {
			if run, err = loadRun(sp, it.Cell, it.Rep, log, false); err == nil {
				run.endsOnly, run.cleanedByHand, run.reports = true, o.CleanedByHand, reports // else what comes back later says that it still runs
				cut = append(cut, run)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return cut, runAll(ctx, cut, checked.parallel, o.Stages, o.KeepWorkspace)
}

// workerLeft: detectInterrupted has a worker of this attempt to end, or its container.
func (r *Run) workerLeft() bool {
	execute, cleanup := r.Status("execute"), r.State["worker_cleanup"]
	if r.copied || execute == "done" && !isTerminal(r.Status("teardown")) && cleanup == nil { // what it left stays up for the checks
		return false
	}
	return execute == "running" || (isTerminal(execute) || util.Get(r.State, "worker_cleanup", "confirmed") == false) &&
		(!util.WorkerSettled(r.State) || exists(filepath.Join(r.RunDir, "runner.container.json")))
}

// changedSince is why the checks of a recorded attempt cannot judge it any more; "" when they can.
func changedSince(sp M, note bool) string {
	since := InputsSinceFor(sp, false)
	if note { // a look writes nothing
		since.NoteStart(sp)
	}
	changed := spec.InputList(since.Refused())
	if changed == "" || since.OnlyStarting() && !since.StartingReadBy(sp, "verify") { // the checks look at the copy
		return ""
	}
	return "these changed since the attempt was made: " + changed
}

// leftBeside names the attempts of the plan whose worker still runs without an ajx, and the command that ends it.
func leftBeside(sp M, plan []spec.PlanItem) string {
	var ids []string
	way := ""
	for _, it := range plan {
		id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		if end := endOnlyWorker(sp, filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", id)); end != "" &&
			util.Get(savedState(sp, id), "stages", "execute", "status") == "running" { // else it is a server that the checks still need
			ids, way = append(ids, id), end
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return ". The worker of " + strings.Join(ids, ", ") + " still runs." + way
}

// Unplanned are the recorded attempts that the trial file no longer plans:
// `repetitions` was lowered, or the cell is gone. Then it is the one on record,
// without the values of its env; with nothing on record it has only its id.
func Unplanned(sp M, out string) []spec.PlanItem {
	full, err := spec.RunPlan(sp, nil)
	if sp == nil || err != nil {
		return nil
	}
	planned := map[string]bool{}
	for _, it := range full {
		planned[fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)] = true
	}
	folders, _ := os.ReadDir(filepath.Join(out, "runs"))
	var found []spec.PlanItem
	for _, folder := range folders {
		id := folder.Name()
		at := strings.LastIndex(id, "-r")
		if planned[id] || at < 1 || !isFile(filepath.Join(out, "runs", id, "state.json")) {
			continue
		}
		rep, err := strconv.Atoi(id[at+2:])
		if err != nil || rep < 1 || strconv.Itoa(rep) != id[at+2:] {
			continue
		}
		cell, meta := M{}, util.ReadMap(filepath.Join(out, "matrix-plan.json"))
		if made := madeWith(util.ReadMap(filepath.Join(out, "runs", id, "state.json")), util.MapOr(util.Get(meta, "cells_contract", "cells", id[:at]))); made["harness"] != nil {
			cell = util.Copy(made)
			cell["env"] = M{}
		}
		cell["id"] = id[:at]
		for _, c := range util.Maps(sp["cells"]) {
			if util.Str(c["id"]) == id[:at] {
				cell = c
			}
		}
		found = append(found, spec.PlanItem{Cell: cell, Rep: rep})
	}
	return found
}

// OutputError is why `ajx run` of the whole trial would refuse its output
// folder, in the run's own words; nil: it would not. It is the run's own
// inspection and writes nothing. doctor and the console ask it before a start.
// Whether another ajx is at work there is LockError's answer.
func OutputError(sp M) error {
	if err := CheckStart(sp, MatrixOpts{}); err != nil {
		return err
	}
	_, err := inspectMatrix(sp, MatrixOpts{})
	return err
}

// TrialRefused: err says that the trial changed, not that an attempt waits for
// a person to look for the worker of an older ajx.
func TrialRefused(err error) bool {
	var worker *ProcessRecoveryError
	var variable *waits
	return err != nil && !errors.As(err, &worker) && !errors.As(err, &variable)
}

// MadeOtherwise: a run would refuse this attempt because its cell, profile or prompt is
// another one now, by the digest that the attempt keeps. An older ajx kept no other
// record of the values of the cell's env. sp is the whole trial, not its cleanup.
func MadeOtherwise(sp M, runID string) bool {
	plan, _ := spec.RunPlan(sp, nil)
	for _, it := range plan {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == runID {
			_, err := loadRun(sp, it.Cell, it.Rep, nil, true)
			return err != nil
		}
	}
	return false
}

// DoctorOutputError is OutputError without CheckStart, which doctor asks by itself.
func DoctorOutputError(sp M) error {
	_, err := inspectMatrix(sp, MatrixOpts{})
	return err
}

func runMatrixLocked(ctx context.Context, sp M, o MatrixOpts) (M, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	log := o.Log
	if log == nil {
		log = func(m string) { fmt.Println(m) }
	}
	var reports *spec.Reports
	another := false
	if !o.DryRun {
		out := util.S(util.Get(sp, "trial", "output_dir"))
		_ = spec.KeptFor(out).Follow(func(path string) bool { return LockError(path) != nil })
		for _, line := range heldThere(sp, out, !o.Anew && !util.Truthy(sp["_cleanup_only"])) {
			log("NOTE " + line)
		}
		reports = spec.ReportsOf(out, log)
		reports.Owed = func(id string) bool { return owes(out, id) }
		if another = o.Anew || spec.AnotherTrials(out); o.Anew {
			if err := questionOf(askElsewhere(out)); err != nil {
				return nil, err
			}
		} else {
			if err := Question(out, true); err != nil {
				own, _ := ownLeft(allLeftWorkers(out, true, false, util.S(sp["_output_name"])), util.S(sp["path"]))
				endLeft(slices.DeleteFunc(own, func(l LeftWorker) bool { // it has no time limit, whatever the answer is
					return l.comparison() || l.OnRecord == "" || o.OnlyRuns != nil && !slices.Contains(o.OnlyRuns, l.Run) ||
						len(o.OnlyCells) > 0 && !slices.Contains(o.OnlyCells, l.Run[:max(0, strings.LastIndex(l.Run, "-r"))]) || util.Get(savedState(sp, l.Run), "stages", "execute", "status") != "running"
				}), log)
				return nil, err
			}
		}
		if !another {
			looksAgain(sp, out, log)
		}
	}
	var checked *matrixInspection
	problem, err := util.While(ctx, func() (err error) { checked, err = inspectMatrix(sp, o); return err })
	if err != nil {
		return nil, &interruptError{}
	} else if problem != nil {
		return nil, problem
	}
	if !checked.recovery && !o.DryRun && sp["_version_asked"] == nil {
		if err := RefuseToday(ctx, sp, log); err != nil {
			return nil, err
		}
	}
	trial, out, plan := checked.trial, checked.out, checked.plan
	meta, profiles := checked.meta, checked.profiles
	parallel, recovery := checked.parallel, checked.recovery
	if recovery {
		log("Recovering original attempts with cleanup and offline rendering only.")
	} else if len(checked.inputs.Refused()) > 0 {
		log("NOTE " + FinishedAsBegun(checked.inputs) + strings.TrimPrefix(howBack(sp, checked.out, util.GlobIn(checked.out, "runs/*/state.json")), "."))
	}
	logf := log
	if parallel > 1 {
		var mu sync.Mutex
		logf = func(m string) {
			mu.Lock()
			defer mu.Unlock()
			log(m)
		}
	}
	if !o.DryRun {
		cut, err := endCut(ctx, sp, checked, o, reports, logf)
		if err == nil && len(cut) > 0 { // each can be asked now: before a new attempt begins
			if problem, stopped := util.While(ctx, func() (err error) { checked, err = inspectMatrix(sp, o); return err }); stopped != nil {
				err = &interruptError{}
			} else {
				err = problem
			}
		}
		if err != nil {
			for _, run := range cut {
				run.signInEnds(o.Stages, false, err)
			}
			if len(cut) > 0 { // the killed ajx's copy has done its work: who deletes the reports now begins anew, but for what is owed
				reports.End()
				spec.KeptFor(out).Finish()
			}
			stoppedSays(sp, cut, log)
			return nil, err
		}
	}
	if another { // not before: a refusal leaves all as it was
		looksAgain(sp, util.S(util.Get(sp, "trial", "output_dir")), log)
		reports.Leaves(func(string) bool { return true })
	}
	plan = checked.plan
	var runs []*Run
	if !o.DryRun {
		for _, it := range plan {
			run, err := NewRun(sp, it.Cell, it.Rep, logf)
			if err != nil {
				return nil, err
			}
			if !lexists(run.StatePath) && reports.StillHas(run.RunID, "state.json") { // else its worker would start again
				return nil, spec.Errorf("the reports of %s were deleted while ajx got ready. Nothing new was started. ajx still has them: the next `ajx run` says how they come back", run.RunID)
			}
			run.cleanedByHand = o.CleanedByHand
			runs = append(runs, run)
		}
		var mu sync.Mutex
		changed := ""
		if recovery {
			changed = changedSince(sp, true)
		}
		for _, run := range runs {
			run.changed = changed
			if recovery && changed == "" && run.cellGone { // no change above, but the values of its env are on no record
				run.changed = run.otherValues()
			}
			if recovery && run.changed == "" && run.Auth != nil {
				if problems := run.Auth.Problems(nil); len(problems) > 0 {
					run.changed = "its sign-in is not ready here: " + strings.Join(problems, "; ")
				}
			}
			run.pages = func() {
				mu.Lock()
				defer mu.Unlock()
				if err := render.MatrixReport(sp, render.MatrixOpts{Synthesize: true, KeptOnly: true, Log: func(string) {}, Ctx: ctx}); err != nil {
					logf(fmt.Sprintf("[%s] the pages still show the verdict from before these checks: %v", run.RunID, err))
				}
			}
		}
	}
	if len(o.Stages) == 0 || util.Contains(o.Stages, "execute") || util.Contains(o.Stages, "verify") { // said before a worker starts, as in validate and doctor
		var starts []spec.PlanItem
		for i, run := range runs {
			if !isTerminal(run.Status("execute")) {
				starts = append(starts, plan[i])
			}
		}
		warnings, err := util.While(ctx, func() []string { return spec.RunnerWarnings(sp, starts) })
		if err != nil {
			return nil, &interruptError{}
		}
		var calm []string
		more, err := util.While(ctx, func() (more []string) {
			if len(starts) > 0 {
				more, calm = spec.StartingFileWords(sp)
				more = slices.Concat(more, spec.OutsideLinkWarnings(sp), spec.GitCheckWarnings(sp), spec.OwnServerWarnings(sp, starts), spec.CargoWarnings(sp, starts))
			}
			if !o.DryRun {
				more = append(more, PreparedInside(sp, plan)...)
			}
			return more
		})
		if err != nil {
			return nil, &interruptError{}
		}
		warnings = append(warnings, more...)
		for _, w := range warnings {
			log("WARNING " + w)
		}
		if !o.DryRun {
			notes := append(calm, spec.CheckPlaceNotes(sp, starts)...)
			if len(starts) > 0 {
				notes = append(append(notes, spec.LeftOutNotes(sp)...), spec.FileCheckNotes(sp)...)
			}
			for _, n := range notes {
				log("NOTE " + n)
			}
			ids, states := make([]string, len(runs)), make([]M, len(runs))
			for i, run := range runs {
				ids[i], states[i] = run.RunID, run.State
			}
			for _, part := range NotBack(sp, ids, states, true) {
				if (part["earlier"] == true || part["owed"] == true) && len(starts) > 0 { // the worker gets the folder, and what still runs, as it is now
					log("NOTE " + ProjectLine(part))
				}
			}
		}
	}
	reported := []spec.PlanItem{} // the attempts whose report calls are still to be made
	if !o.DryRun {
		due, items := namedNow(sp, plan, runs, o.Stages)
		newer := slices.DeleteFunc(slices.Clone(items), func(it spec.PlanItem) bool {
			return slices.ContainsFunc(runs, func(r *Run) bool {
				return r.RunID == fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) && r.done("prepare") && plugin.OlderCommands(r.State)
			})
		})
		for i, r := range runs {
			if (len(o.Stages) == 0 || util.Contains(o.Stages, "narrate") || util.Contains(o.Stages, "extract")) && ReportCalls(r.Harness, r.State, r.RunDir, r.canStart(o.Stages)) > 0 {
				reported = append(reported, plan[i])
			}
		}
		for _, n := range append(spec.OwnNotes(due, items), spec.PayerNotes(due, newer, reported)...) {
			log("NOTE " + n)
		}
		if slices.ContainsFunc(runs, func(r *Run) bool { return r.canStart(o.Stages) && !r.done("prepare") }) {
			if why := noMarks(sp); why != "" {
				log("WARNING " + why)
			}
		}
		if why := MarksLost(sp); why != "" {
			log("WARNING " + why)
		}
	}
	if !recovery {
		order := make([]any, len(plan))
		for i, it := range plan {
			order[i] = fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		}
		configurations := []any{}
		for _, c := range util.Maps(sp["cells"]) {
			envProfile := spec.EnvironmentFor(sp, c)
			confProfile := spec.AgentConfigurationFor(sp, c)
			rec := M{"cell": c["id"], "environment": c["environment"], "agent_configuration": c["agent_configuration"],
				"environment_profile_sha256": nil, "agent_configuration_sha256": nil}
			if len(envProfile) > 0 {
				rec["environment_profile_sha256"] = util.Sha256Bytes([]byte(PyDumps(envProfile)))
			}
			if len(confProfile) > 0 {
				rec["agent_configuration_sha256"] = util.Sha256Bytes([]byte(PyDumps(confProfile)))
			}
			configurations = append(configurations, rec)
		}
		task := util.MapOr(sp["task"])
		contract, before := CellsContract(sp), util.MapOr(meta["cells_contract"])
		cells := util.MapOr(contract["cells"])
		for id, cell := range util.MapOr(before["cells"]) { // a cell that is out of the plan today can come back
			if _, ok := cells[id]; !ok {
				cells[id] = cell
			}
		}
		update := M{
			"trial_id": trial["id"], "product": trial["product"], "trial_file": sp["path"], "output_dir": out,
			"trial_sha256": sp["sha256"], "task_prompt_sha256": task["prompt_sha256"],
			"skill_revision": res.Fingerprint(), "order_seed": trial["order_seed"],
			"order": savedOrder(meta, order, o.OnlyRuns), "parallel": int64(parallel),
			"cells_contract":      contract,
			"met":                 metIn(sp).record(),
			"task_inputs":         TaskInputs(sp),
			"planned_at":          util.Now(),
			"normalized_profiles": profiles,
			"configurations":      configurations,
		}
		savedPrompt := util.S(meta["task_prompt_sha256"])
		if checked.inputs.Started && checked.inputs.Record == nil && meta[spec.OlderTrial] == nil {
			meta[spec.OlderTrial], meta[spec.OlderPlan] = meta["trial_sha256"], meta["planned_at"]
		}
		if o.DryRun { // it says nothing of marks that it would drop
			util.Map(update["met"])["given"] = util.List(util.Get(meta, "met", "given"))
		}
		if !o.DryRun { // of all attempts made here, for askElsewhere: a rename or a copy takes them along
			var made []string
			for _, copied := range spec.AllApart() { // what no folder and no owed cleanup holds is settled
				if token := spec.TokenOf(copied); slices.Contains(util.Strings(meta["run_tokens"]), token) && owesIn(copied) {
					made = append(made, token)
				}
			}
			for _, id := range AttemptsOf(out) {
				made = append(made, spec.TokenOf(spec.AttemptAt(out, id)))
			}
			for _, run := range runs {
				if run.canStart(o.Stages) && !run.done("prepare") {
					run.token = randHex()
					made = append(made, run.token)
				}
			}
			update["run_tokens"] = anyList(slices.DeleteFunc(util.Uniq(made), func(token string) bool { return token == "" }))
		}
		delete(meta, "wall_clock_comparable") // an older ajx's word for the whole folder; each attempt keeps its own
		before = util.Copy(meta)
		for k, v := range update {
			meta[k] = v
		}
		record := util.Copy(meta)
		for _, k := range []string{"trial_file", "output_dir"} { // a look does not say that a renamed folder was made here
			if o.DryRun && before[k] != nil {
				record[k] = before[k]
			}
		}
		if err := util.WriteJSON(filepath.Join(out, "matrix-plan.json"), record); err != nil {
			return nil, err
		}
		if !o.DryRun {
			if err := recordInputs(sp, checked, log); err != nil {
				return nil, err
			}
			checked.inputs.NoteStart(sp)
		}
		// The saved copy is replaced, never written through: a link or a hard
		// link left under its name must not lead the copy onto another file.
		saved := filepath.Join(out, "task-prompt.md")
		if old, err := os.ReadFile(saved); err == nil && strings.TrimSpace(string(old)) != "" {
			if sum := util.Sha256Bytes(old); sum != savedPrompt && sum != util.S(task["prompt_sha256"]) {
				if err := util.KeepPage(saved, "was changed after ajx wrote it"); err != nil {
					return nil, err
				}
			}
		}
		tmp, err := os.CreateTemp(out, ".task-prompt-*")
		if err == nil {
			// The text the worker gets and the plan's hash names, not what the file may hold by now.
			_, err = tmp.WriteString(util.S(task["prompt_text"]))
			// As open to others as the prompt itself, never more.
			if info, statErr := os.Stat(util.S(task["prompt_path"])); statErr == nil {
				err = errors.Join(err, tmp.Chmod(info.Mode().Perm()))
			}
			if err = errors.Join(err, tmp.Close()); err == nil {
				err = os.Rename(tmp.Name(), saved)
			}
			if err != nil {
				os.Remove(tmp.Name())
			}
		}
		if err != nil {
			return nil, spec.Errorf("cannot save a copy of the task prompt as %s: %v", saved, err)
		}
	}
	if o.DryRun {
		return meta, nil
	}
	together := newCrowd(min(parallel, len(runs)))
	for _, run := range runs {
		run.crowd, run.reports, run.hadOutput = together, reports, lexists(filepath.Join(run.RunDir, "execute.raw.jsonl"))
	}
	reports.Begin()
	spec.NoteOwner(out, M{"changed": changeTimes(util.S(sp["path"]), util.S(util.Get(sp, "task", "prompt_path")))})
	settles(out)
	err = runAll(ctx, runs, parallel, o.Stages, o.KeepWorkspace)
	for _, run := range runs { // a stop can come before the turn of some
		reports.Starts(run.RunID, len(run.stages()) > 0)
	}
	ended := false
	look := func(last bool) {
		if ended {
			return
		}
		back, lost := []string(nil), map[string]string(nil)
		if ended = last; last {
			back, lost = reports.End()
		} else {
			back, lost = reports.Look()
		}
		if len(back) > 0 {
			log(fmt.Sprintf("NOTE reports of %s were gone: something deleted them while ajx was at work, maybe a command of a later attempt. ajx put back the files that it knew. What a person or a command wrote there meanwhile can be lost: look at your own notes and changes. If you took a secret out of them meanwhile, do it again.", spec.InputList(back)))
		}
		for _, run := range runs {
			run.outputThere()
		}
		for _, id := range util.SortedKeys(lost) {
			if last && lost[id] == "" {
				log(fmt.Sprintf("NOTE the reports of %s are gone: something removed them while ajx was at work, and ajx has no copy. The next `ajx run` makes the attempt anew, and that is paid again. What its [[setup]] or its worker had made can still be there: look for that by hand.", id))
			}
		}
	}
	look(false)
	defer look(true) // what ajx wrote last holds until it has read all of it: the report of all attempts can take a paid call
	spec.KeptFor(out).Finish()
	for _, run := range runs {
		if setups := util.MapOr(run.State["setups"]); util.Interrupted(err) && run.heldBack != nil && util.Int(setups["ended"], 0) < util.Int(setups["of"], 0) {
			run.Log(fmt.Sprintf("[%s] what its [[setup]] commands had started can still be there, for no [[teardown]] command ran. %s", run.RunID, CleanupAgain(run.State, run.RunDir)))
		}
		if left := LeftRunning(run.State, run.RunDir); left != "" && err != nil { // else the status after the run says it
			run.Log(fmt.Sprintf("[%s] %s", run.RunID, left))
		}
	}
	if err != nil {
		stoppedSays(sp, runs, log)
	}
	util.Outputs.Store(filepath.Clean(out), reports.Hold) // the report of all attempts can take a paid call, and another project come here
	defer util.Outputs.Delete(filepath.Clean(out))
	since := InputsSinceFor(sp, !recovery)
	if !recovery || slices.ContainsFunc(runs, func(r *Run) bool { return util.Contains(r.wanted, "verify") }) { // cleanup makes no verdict
		since.NoteEnd(sp)
		meta["met"] = metIn(sp).record() // a person can delete a failed attempt's folder before the next run
		_ = util.WriteJSON(filepath.Join(out, "matrix-plan.json"), meta)
	} else if len(meta) > 0 { // a cleanup can have been given another key
		meta["met"] = util.Copy(util.MapOr(meta["met"]))
		util.Map(meta["met"])["given"] = marksToKeep(sp, out)
		_ = util.WriteJSON(filepath.Join(out, "matrix-plan.json"), meta)
	}
	reports.Hold()
	if err != nil {
		return meta, err
	}
	if ctx.Err() != nil {
		return meta, &interruptError{}
	}
	// Named stages start what they name: the asks are grouped again only when one of them extracted asks.
	extracted := slices.ContainsFunc(runs, func(r *Run) bool { return r.extracted })
	calls := func(m string) {
		if said := spec.ReportPayer(sp, plan); strings.HasPrefix(m, "synthesis: one reporter model call") && said != "" && spec.ReportPayer(sp, reported) == "" {
			log("NOTE " + said)
		}
		log(m)
	}
	opts := render.MatrixOpts{Synthesize: o.Synthesize && !recovery, KeptOnly: len(o.Stages) > 0 && !extracted, Log: calls, Ctx: ctx, ChangedSince: since.Since()}
	err = render.MatrixReport(sp, opts)
	if look(true); reports.Again { // no model call, and after Ctrl-C too
		opts.KeptOnly, opts.Ctx = true, context.Background()
		err = cmp.Or(err, render.MatrixReport(sp, opts))
	}
	if err != nil {
		stoppedSays(sp, runs, log)
		if util.Interrupted(err) || ctx.Err() != nil {
			return meta, &interruptError{}
		}
		return meta, err
	}
	if ctx.Err() != nil {
		stoppedSays(sp, runs, log)
		return meta, &interruptError{}
	}
	return meta, nil
}

// recordInputs keeps what the attempts are made with for later comparisons, and
// says once what cannot be compared.
func recordInputs(sp M, checked *matrixInspection, log func(string)) error {
	c := checked.inputs
	if c.Started {
		if c.Record == nil {
			log("This output folder has no record of the files and settings its attempts were made with (an older ajx made it), so " +
				"ajx cannot tell whether a file, an [env] value, the worker's command, its permissions or its sign-in changed since. " +
				"The commands go on saying so; changes from now on are named.")
		} else if c.Unrecorded(sp) {
			log("This output folder has no record of the permissions, the [auth] tables and the product version command its attempts " +
				"were made with (an older ajx made it), so ajx cannot tell whether one of them changed since. From now on it can.")
		}
	}
	return c.Save(sp)
}

// runAll runs attempts in plan order, or with up to parallel at once
// (Python ThreadPoolExecutor.map). An interruption stops new attempts from
// starting; started ones clean up and finish. The first error in plan order is
// returned, an interruption first.
func runAll(ctx context.Context, runs []*Run, parallel int, stages []string, keep bool) error {
	defer endOwedCheckServers()
	if parallel <= 1 {
		for _, run := range runs {
			if ctx.Err() != nil {
				return &interruptError{}
			}
			if err := run.goes(ctx, stages, keep); err != nil {
				return err
			}
		}
		return nil
	}
	errs := make([]error, len(runs))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, run := range runs {
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(i int, run *Run) {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = run.goes(ctx, stages, keep)
		}(i, run)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil && util.Interrupted(err) {
			return err
		}
	}
	if ctx.Err() != nil {
		return &interruptError{}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// goes is Go, and keeps the reports then: a command of a later attempt can remove them.
func (r *Run) goes(ctx context.Context, stages []string, keep bool) error {
	archived := r.done("archive")
	if r.reports != nil {
		r.reports.Starts(r.RunID, len(r.stages()) > 0)
		util.Outputs.Store(r.RunDir, func() { // a paid call printed, and ajx reads it next
			if archived {
				r.reports.Own(r.RunID)
			} else {
				r.reports.KeepOutput(r.RunID, true)
			}
		})
		defer util.Outputs.Delete(r.RunDir)
	}
	_, err := r.Go(ctx, stages, keep)
	r.keepOutput(false)
	if r.reports != nil && r.done("archive") {
		if !archived || !lexists(r.StatePath) {
			_ = r.save() // a command of another attempt can have deleted it just now, or brought an older one
		}
		r.reports.Keep(r.RunID)
	}
	return err
}

// keepOutput: what a paid call printed cannot be made again. A command that ran can have deleted it, so it comes back before a
// stage reads it, and has a second name again before the next command runs (spec.KeepOutput).
func (r *Run) keepOutput(begins bool) {
	if r.reports != nil && r.Status("prepare") != "" && !r.done("archive") {
		r.reports.KeepOutput(r.RunID, begins)
		r.outputThere()
	}
}

// outputThere notes that the worker's output is gone for good. GoneReports tells it.
func (r *Run) outputThere() {
	there := lexists(filepath.Join(r.RunDir, "execute.raw.jsonl"))
	if gone := r.hadOutput && !there && !r.reports.StillHas(r.RunID, "execute.raw.jsonl"); gone && lexists(r.StatePath) || there && r.State["output_gone"] != nil {
		if delete(r.State, "output_gone"); gone {
			r.State["output_gone"] = true
		}
		_ = r.save()
	}
	r.hadOutput = there
}

// savedOrder is the order to record: a request for named attempts is not a
// new plan, so it keeps the order an earlier run recorded.
func savedOrder(meta M, order []any, onlyRuns []string) any {
	if saved := util.List(meta["order"]); onlyRuns != nil && len(saved) > 0 {
		return saved
	}
	return order
}

// onlyRuns keeps the named attempts of plan, in plan order. A name that is
// not an attempt of the plan refuses the whole request: nothing runs.
func onlyRuns(plan []spec.PlanItem, ids []string) ([]spec.PlanItem, error) {
	var known []string
	var kept []spec.PlanItem
	for _, it := range plan {
		id := fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep)
		known = append(known, id)
		if util.Contains(ids, id) {
			kept = append(kept, it)
		}
	}
	var unknown []string
	for _, id := range ids {
		if !util.Contains(known, id) {
			unknown = append(unknown, id)
		}
	}
	if len(ids) == 0 {
		return nil, spec.Errorf("no attempt id was given; attempts are %s", pyList(known))
	}
	if len(unknown) > 0 {
		return nil, spec.Errorf("unknown attempt id(s) %s; attempts are %s", pyList(unknown), pyList(known))
	}
	return kept, nil
}

func valueOr(m M, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

func joinSemi(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += "; "
		}
		out += s
	}
	return out
}
