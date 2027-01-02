package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/agentconfig"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/environments"
	"github.com/royosherove/ajx/internal/evidence"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// StageFunc replaces a stage implementation (tests stub the reporter's LLM
// call this way, like assigning run.stage_extract in Python).
type StageFunc func(r *Run) error

// StageOverrides replaces stages for every Run (Python patches on the Run
// class). Tests only; guarded by no lock, so set it before running.
var StageOverrides = map[string]StageFunc{}

// Run is one (cell, repetition) attempt (Python runner.Run).
type Run struct {
	Spec, Cell M
	Rep        int
	Log        func(string)
	RunID      string
	token      string // the run_token that it is to get
	OutDir     string
	RunDir     string
	StatePath  string
	State      M

	Harness              plugin.Harness
	Auth                 plugin.Auth
	Runner               plugin.Runner
	EnvironmentProfile   M
	ConfigurationProfile M
	ContractSHA256       string

	// Override replaces stages of this run only (Python run.stage_<name> = fn).
	Override map[string]StageFunc

	explicitRelease bool
	olderOwes       bool     // an older ajx left the mark preflight_made to this one
	workerRan       bool     // by this process
	beganHere       bool     // this process prepared the attempt or ran its worker, so this cleanup is not one that was owed
	stopped         bool     // this run was interrupted: what follows is clean-up
	besideBefore    []string // what lay in a closed workspace_root before this attempt; nil: not known
	heldBack        M        // see protect
	guardFolder     string   // see guardDocker, and the next eleven
	guardAlso       string   // see guardPlaces
	guardAlone      error    // why there is none
	dockerNoted     bool
	noteLost        bool   // it could not be written
	notesOff        string // see notesFail
	guardFiles      map[string]string
	guardAsked      bool
	guardTold       bool
	guardMissing    M
	dockerKnown     map[string]bool
	dockerFrom      string // the first command of this ajx
	preparedHere    bool   // by this ajx
	dockerGap       bool   // something came into docker before this ajx, while none worked on the attempt
	dockerHangs     bool
	dockerIs        string // the server at the last look
	afterDocker     func()
	cleanedByHand   bool   // MatrixOpts.CleanedByHand
	waits           string // what a plain run must leave to the person: see useFirstPlace
	waiting         map[string]bool
	copiedHere      bool   // this process copied the starting files: nobody else was in the copy
	keptNamed       bool   // keeps has said where the workspace of an earlier run stays
	compared        bool   // with the note of the last command: see compareWorkspace
	toldOpen        bool   // that others can read the workspace now: see openHome
	firstPlace      string // where the person put an archived workspace back: see useFirstPlace
	owedInside      bool   // a cleanup command that is still owed runs in the attempt's environment
	goctx           context.Context
	signInGone      func()             // ends holdsSignIn
	looks           bool               // looksAgain made it: a renamed attempt keeps the place that it was made in, for placeProblem
	gitAsked        bool               // whether git leaves the run folder out is settled
	ignored         []string           // the folders of the reports with a .gitignore of ajx
	authCleaned     bool               // the auth plugin's own cleanup was called: once per copy
	checkLeftovers  []*util.Leftover   // what the checks left running
	checksRan       bool               // checks of this attempt ran since their processes were last ended
	dockerSilent    bool               // docker gave no answer about a check
	cut, told       []string           // the containers that commands stopped by this process may have left; those of an earlier cleanup's record
	gone            []string           // those of them that docker said do not run
	dockerTook      time.Duration      // what the questions of dockerList took
	wanted          []string           // the stages of this call
	projectOpen     bool               // see projectOpens
	lookOwed        *spec.Left         // how it was before a [[setup]] that ended well, when the look after that was stopped
	lookAt          int                // the number of that [[setup]]
	left            M                  // what setup-left.json has, for a command of the trial can remove that
	notBegun        bool               // a stop came before the first command of the stage
	projectBefore   *spec.ProjectFiles // the first look, for a command of the trial can remove its file
	crowd           *crowd             // the attempts of this call; nil: this one runs outside RunMatrix
	reports         *spec.Reports      // keeps the reports of this call, or nil
	hadOutput       bool               // what the worker printed was there
	hadRoom         bool               // disk space was set aside; when it is gone, the disk was full
	keeping         bool               // the folders stay where they are in this run: see keeps
	unsaved         error              // why state.json is older than State; nil when it is not
	changed         string             // recovery: what changed since the attempt, so its checks cannot be asked
	pages           func()             // makes the report pages again, offline
	shellTold       string             // how the shell differs where askShell does not ask
	endsOnly        bool               // Go only ends what a killed ajx left at work: see endCut
	settingsKey     string             // of the marks that this process made
	saidRight       bool               // the file that askShell named was made
	saidOnce        string             // that file, when ajx cannot use its own folder: it is removed
	saidLost        bool               // the same, where the marks could not be compared: it is for the files, too
	toldGone        bool               // the line of keepBack was said
	extracted       bool               // this call got asks from the reporter
	retold          bool               // this call wrote a journey
	remade          bool               // this call did narrate or extract again
	madeIn          string             // the run folder the attempt was made in, when it is not this one now (place.go)
	signIns         []util.SignInPlace // where the person's sign-ins were when this process took up the attempt
	found           *foundInWorkspace  // what the last look before the end of ajx's own copy found
	cellGone        bool               // the trial file has its cell no more; it is the one on record
	copied          bool               // this folder is a copy: the worker, folders and resources belong to madeIn
}

// NewRun loads (or starts) the state of one attempt.
func NewRun(sp, cell M, rep int, log func(string)) (*Run, error) {
	return loadRun(sp, cell, rep, log, false)
}

// stateMissing refuses a nonempty attempt folder without state.json. A missing
// state file is not permission to replay a partially recorded attempt, or to
// write over files ajx did not make. Asked before anything is created.
func stateMissing(dir, id string) error {
	if spec.NothingBegan(dir) {
		return nil
	}
	_, err := os.Stat(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return spec.Errorf("%s: state.json is missing from a nonempty run directory; %s", id, spec.NoState(dir))
	}
	return err
}

// asRan is the trial and the cell for the cleanup of a recorded attempt: the cell
// is the one it ran with, by its own record (an older ajx: by the plan's). What the
// trial says of the cell today is only compared, also when the cell is gone.
// What cannot be made any more, a sign-in, an adapter or a plugin that is gone,
// stays today's. With other values no cleanup command runs (valuesProblem), and no
// check (Run.changed).
func asRan(sp, cell M, runID, runDir string, state M) (M, M, error) {
	plan := util.ReadMap(filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "matrix-plan.json"))
	made := util.MapOr(spec.AsToday(sp, madeWith(state, util.MapOr(util.Get(plan, "cells_contract", "cells", util.Str(cell["id"]))))))
	if made["harness"] == nil { // nothing is on record
		return sp, cell, nil
	}
	cells, gone, ran := []any{}, !hasCell(sp, util.Str(cell["id"])), util.Copy(cell)
	for _, k := range spec.ContractKeys {
		if v, recorded := made[k]; v != nil {
			ran[k] = v
		} else if recorded {
			delete(ran, k)
			if !strings.HasPrefix(k, "permission_") { // these two are only there when they are written
				ran[k] = nil
			}
		}
	}
	for _, c := range util.Maps(sp["cells"]) {
		if util.Str(c["id"]) != util.Str(ran["id"]) {
			cells = append(cells, c)
		}
	}
	if name := util.S(util.Get(state, "environment", "id")); ran["environment"] == nil && ran["agent_configuration"] == nil &&
		util.MapOr(sp["environments"])[name] != nil { // the plan of an older ajx has lost the cell
		ran["environment"] = name
	}
	_, noAuth := spec.AuthFor(sp, ran, "")
	_, noRunner := spec.RunnerFor(sp, ran)
	if err := cmp.Or(noAuth, noRunner); err != nil {
		if gone {
			return nil, nil, spec.Errorf("%s: the trial file has neither its cell nor what that ran with any more (%s), so nothing was cleaned up. "+
				"Put them back as they were, and repeat this command.%s", runID, err, endOnlyWorker(sp, runDir))
		}
		if noAuth != nil {
			ran["harness"], ran["auth"] = cell["harness"], cell["auth"]
		}
		if noRunner != nil {
			ran["runner"] = cell["runner"]
		}
	}
	// The trial's own [runner] table is not in the cell. Only the docker runner finds its container.
	did := util.Map(util.ReadMap(filepath.Join(runDir, "environment.json"))["runner"])
	if did["type"] != "docker" && exists(filepath.Join(runDir, "runner.container.json")) {
		did = M{"type": "docker"}
	}
	if did["type"] == "docker" && spec.EnvironmentFor(sp, ran) == nil {
		if now, err := spec.RunnerFor(sp, ran); err != nil || now.Name() != "docker" {
			ran["runner"] = did
		}
	}
	sp = util.Copy(sp)
	sp["cells"] = append(cells, ran)
	return sp, ran, nil
}

func hasCell(sp M, id string) bool {
	return slices.ContainsFunc(util.Maps(sp["cells"]), func(c M) bool { return util.Str(c["id"]) == id })
}

// endOnlyWorker is the way that needs nothing of the trial; "" when it knows of no
// worker of this attempt: it has ended, or an older ajx kept no note of it.
func endOnlyWorker(sp M, runDir string) string {
	token := util.S(util.ReadMap(filepath.Join(runDir, "execute.process.json"))["token"])
	if token == "" || len(util.LeftFiles("", token)) == 0 {
		return ""
	}
	command, out, own := "ajx run <trial> --end-left-worker", util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_own_output_dir"])
	if own != "" && own != out {
		command += " --output " + util.ShellQuote(out)
	}
	return " To end only its worker: `" + command + "`"
}

// environmentProblem: the cleanup would work with another environment profile
// than the attempt ran in, because neither the plan nor the trial has that one.
func (r *Run) environmentProblem() error {
	made := util.MapOr(r.State["environment"])
	if len(made) == 0 || r.EnvironmentProfile != nil && environments.MadeWith(made, r.EnvironmentProfile, spec.EnvironmentFor(util.MapOr(spec.Older(r.Spec)), r.Cell)) {
		return nil
	}
	name := util.S(made["id"])
	return spec.Errorf("%s", spec.NameOutput(r.Spec, fmt.Sprintf("%s ran in the environment profile %s, and that one is neither saved in %s nor in %s as it was, "+
		"so nothing was cleaned up. Put [environments.%s] and the cell's line `environment = \"%s\"` back as they were, and repeat this command.%s",
		r.RunID, PyRepr(name), filepath.Join(r.OutDir, "matrix-plan.json"), filepath.Base(util.S(r.Spec["path"])), name, name, endOnlyWorker(r.Spec, r.RunDir))))
}

// loadRun also supports input validation without creating directories,
// constructing plugins, or persisting a legacy fingerprint upgrade.
func loadRun(sp, cell M, rep int, log func(string), readOnly bool) (*Run, error) {
	if log == nil {
		log = func(m string) { fmt.Println(m) }
	}
	r := &Run{Spec: sp, Cell: cell, Rep: rep, Log: log, Override: map[string]StageFunc{}, goctx: context.Background(), signInGone: func() {}}
	r.RunID = fmt.Sprintf("%s-r%d", util.Str(cell["id"]), rep)
	r.Log = func(m string) {
		m = spec.NameOutput(sp, m)
		if held := HeldNote(r.RunDir); held != "" { // no command comes before that
			m = strings.ReplaceAll(m, "`ajx run <trial>", "(first do what "+held+" says) `ajx run <trial>")
		}
		log(m)
	}
	r.OutDir = util.S(util.Get(sp, "trial", "output_dir"))
	r.RunDir = filepath.Join(r.OutDir, "runs", r.RunID)
	if err := stateMissing(r.RunDir, r.RunID); err != nil {
		return nil, err
	}
	if !readOnly {
		if err := os.MkdirAll(r.RunDir, 0o755); err != nil {
			return nil, err
		}
	}
	r.StatePath = filepath.Join(r.RunDir, "state.json")
	st, err := ReadJSON(r.StatePath, nil)
	var file *os.PathError
	if errors.As(err, &file) {
		return nil, spec.Errorf("cannot read %s: %v", r.StatePath, file.Err)
	}
	if err != nil || st == nil {
		if exists(r.StatePath) {
			return nil, spec.Errorf("%s: state.json contains no run state; preserve the evidence and use a new output directory", r.RunID)
		}
		st = M{"stages": M{}}
	}
	state, ok := st.(M)
	if !ok {
		return nil, spec.Errorf("%s: state.json contains no run state; preserve the evidence and use a new output directory", r.RunID)
	}
	stages := util.Map(state["stages"])
	if stages == nil {
		return nil, spec.Errorf("%s: state.json has no valid stages object; refusing to treat it as an unstarted attempt", r.RunID)
	}
	for name, record := range stages {
		status := util.S(util.Get(record, "status"))
		if status != "running" && !isTerminal(status) {
			return nil, spec.Errorf("%s: state.json has an invalid %s stage record; preserve the original attempt", r.RunID, name)
		}
	}
	if util.Truthy(state["execute"]) && stages["execute"] == nil ||
		util.Truthy(state["paths"]) && stages["prepare"] == nil {
		return nil, spec.Errorf("%s: state.json is missing stage history for an existing attempt; refusing to replay it", r.RunID)
	}
	r.State = state
	if state["setup_started"] == false && !util.OlderKeyKnown(state, "setup_started") {
		delete(state, "setup_started") // of a try before an older ajx prepared the attempt again: that one wrote none
		util.DropOlderTeardown(state, r.RunDir)
	}
	if util.OlderSetupBegan(state, sp, r.RunDir) {
		state["setup_started"], state["setup_by_older"] = true, true
		util.DropOlderTeardown(state, r.RunDir)
	} else if spec.EnvironmentFor(sp, cell) == nil && olderPreflightOwes(state, sp, r.RunDir) { // a named environment has its own way
		delete(state, "teardown") // of an earlier prepare, or one that did not end well
		delete(stages, "teardown")
		state["setup_started"], state["preflight_made"], r.olderOwes = true, true, true
	}
	util.NoteOlderCut(state, r.RunDir)
	r.settlePlace()
	if util.Truthy(sp["_cleanup_only"]) && util.Truthy(state["paths"]) {
		r.cellGone = !hasCell(sp, util.S(cell["id"]))
		if sp, cell, err = asRan(sp, cell, r.RunID, r.RunDir, state); err != nil {
			return nil, err
		}
		r.Spec, r.Cell = sp, cell
	}
	if !readOnly {
		if r.Harness, err = spec.HarnessFor(sp, util.S(cell["harness"])); err != nil {
			return nil, err
		}
		if r.Auth, err = spec.AuthFor(sp, cell, ""); err != nil {
			return nil, err
		}
		if r.Runner, err = spec.RunnerFor(sp, cell); err != nil {
			return nil, err
		}
	}
	r.EnvironmentProfile = spec.EnvironmentFor(sp, cell)
	r.ConfigurationProfile = spec.AgentConfigurationFor(sp, cell)
	contractOf := func(sp, cell M) M {
		return M{"environment": nilIfEmpty(spec.EnvironmentFor(sp, cell)),
			"agent_configuration": nilIfEmpty(agentconfig.ResumeContract(spec.AgentConfigurationFor(sp, cell))),
			"cell":                cell, "prompt_sha256": util.Get(sp, "task", "prompt_sha256")}
	}
	contract := contractOf(sp, cell)
	saved, key := util.S(r.State["environment_contract_sha256"]), ""
	if util.Truthy(cell["env"]) && (saved != "" || r.EnvironmentProfile != nil) {
		key = spec.SettingsKey(spec.Resolve(util.S(sp["path"])), !readOnly)
	}
	r.ContractSHA256 = contractMark(PyDumps, contract, key)
	if saved != "" {
		if !contractMatches(saved, contract, key) {
			// Upgrade old fingerprints only when every original field still matches.
			legacy := util.Copy(contract)
			legacy["agent_configuration"] = nilIfEmpty(r.ConfigurationProfile)
			matches := contractMatches(saved, legacy, key)
			if older := spec.Older(sp); older != nil && !matches {
				for _, c := range util.Maps(older["cells"]) {
					matches = matches || c["id"] == cell["id"] && contractMatches(saved, contractOf(older, c), key)
				}
			}
			if !matches && util.Truthy(sp["_cleanup_only"]) {
				return r, r.environmentProblem() // it starts nothing; valuesProblem asks about the values
			}
			if !matches {
				return nil, spec.Errorf("%s: environment, agent configuration, or task changed; "+
					"use a new trial output directory for a new comparison", r.RunID)
			}
		}
		if saved != r.ContractSHA256 && !readOnly && !strings.HasPrefix(r.ContractSHA256, "names ") {
			r.State["environment_contract_sha256"] = r.ContractSHA256
			if err := r.save(); err != nil {
				return nil, err
			}
		}
	} else if r.EnvironmentProfile != nil && util.Truthy(r.State["paths"]) {
		return nil, spec.Errorf("%s: cannot add environment profiles to an existing attempt; "+
			"use a new trial output directory", r.RunID)
	}
	return r, nil
}

// contractMark is what state.json keeps of the conditions an attempt was made
// with. The output folder is shared and holds all of them but the values of the
// cell's `env`, so with a plain digest a short password could be guessed. With
// such values the digest is made with the key of input-files.json ("keyed <the
// key's own digest> <digest> <digest without the values>"); without a key
// ("names <digest without the values>") only the names count.
func contractMark(dump func(any) string, contract M, key string) string {
	text, cell := dump(contract), util.MapOr(contract["cell"])
	env := util.MapOr(cell["env"])
	if len(env) == 0 {
		return util.Sha256Bytes([]byte(text))
	}
	bare, without := util.Copy(cell), util.Copy(contract)
	bare["env"] = anyList(util.SortedKeys(env))
	without["cell"] = bare
	names := util.Sha256Bytes([]byte(dump(without)))
	if key == "" {
		return "names " + names
	}
	return strings.Join([]string{"keyed", spec.KeyedDigest(key, "key"), spec.KeyedDigest(key, "contract\x00"+text), names}, " ")
}

// contractMatches compares a saved fingerprint with the exact Python bytes,
// then with integral numbers normalized (profiles reloaded from JSON). When the
// key is another one, the values cannot be compared here; the matrix refuses
// then, through input-files.json, when the trial file changed.
func contractMatches(saved string, contract M, key string) bool {
	for _, dump := range []func(any) string{PyDumps, func(v any) string { return CanonicalJSON(v, true) }} {
		if !strings.HasPrefix(saved, "keyed ") && !strings.HasPrefix(saved, "names ") { // an older ajx
			if saved == util.Sha256Bytes([]byte(dump(contract))) {
				return true
			}
			continue
		}
		then, today := strings.Fields(saved), strings.Fields(contractMark(dump, contract, key))
		if then[len(then)-1] != today[len(today)-1] {
			continue
		}
		if len(then) != 4 || len(today) != 4 || then[1] != today[1] || then[2] == today[2] {
			return true
		}
	}
	return false
}

func nilIfEmpty(m M) any {
	if m == nil {
		return nil
	}
	return m
}

// ------------------------------------------------------------------ state

func (r *Run) save() error {
	r.oursBack()
	if err := r.ownFolder(); err != nil {
		r.unsaved = err
		return err
	}
	if r.reports != nil {
		r.reports.Own(r.RunID) // before it is written over
	}
	r.unsaved = util.WriteRecord(r.StatePath, r.State)
	if r.unsaved == nil && r.reports != nil && !r.done("archive") {
		r.reports.KeepOutput(r.RunID, true) // before the next command: an old state would do a stage again
	}
	if r.unsaved != nil || r.gitAsked {
		return r.unsaved
	}
	r.gitAsked = true // after the state: a folder with another file and no state is a damaged attempt
	_, err := util.OwnFolder{Ours: true, Top: r.OutDir, Siblings: true}.Make(r.RunDir)
	for _, folder := range []string{r.OutDir, r.RunDir} {
		if util.IgnoreMarked(folder) {
			r.ignored = append(r.ignored, folder)
		}
	}
	return err
}

// oursBack: a command that ran can have deleted the key of the marks, and the reports: their .gitignore comes back before ajx writes anything there.
func (r *Run) oursBack() {
	if path := spec.Resolve(util.S(r.Spec["path"])); r.settingsKey != "" && exists(path) {
		spec.KeyBack(path, r.settingsKey)
	}
	if r.reports != nil {
		r.reports.OutOfGit(r.RunID)
	}
	for _, folder := range r.ignored {
		if !lexists(filepath.Join(folder, ".gitignore")) { // no second name of it, as in a home that nobody can write
			_, _ = util.OwnFolder{Ours: true, Siblings: true}.Make(folder)
		}
	}
}

func (r *Run) stages() M {
	st := util.Map(r.State["stages"])
	if st == nil {
		st = M{}
		r.State["stages"] = st
	}
	return st
}

// Status is the recorded status of a stage ("" when it never ran).
func (r *Run) Status(stage string) string {
	return util.S(util.Get(r.stages(), stage, "status"))
}

func (r *Run) statusRepr(stage string) string {
	if s := r.Status(stage); s != "" {
		return s
	}
	return "None"
}

func (r *Run) done(stage string) bool { return r.Status(stage) == "done" }

func (r *Run) mark(stage, status string, extra M) error {
	if status == "running" && r.crowd != nil {
		r.crowd.starts(r, stage)
	}
	rec := M{"status": status, "at": util.Now()}
	if before := util.MapOr(r.stages()[stage]); before["status"] == "running" {
		rec["started_at"] = before["at"]
	}
	for k, v := range extra {
		rec[k] = v
	}
	r.stages()[stage] = rec
	if err := r.save(); err != nil {
		return err
	}
	r.Log(fmt.Sprintf("[%s] stage %s: %s", r.RunID, stage, status))
	return nil
}

// syncRunRecord updates derived metadata after all stage and cleanup work.
// A failed metadata write must not prevent teardown or archival.
func (r *Run) syncRunRecord() error {
	path := filepath.Join(r.RunDir, "run.json")
	if !exists(path) {
		return nil
	}
	value, err := ReadJSON(path, nil)
	if err != nil {
		return err
	}
	record := util.Map(value)
	if record == nil {
		return runtimeErr("cannot update invalid run.json")
	}
	stages := M{}
	for name, value := range r.stages() {
		stages[name] = util.MapOr(value)["status"]
	}
	record["stages"] = stages
	// The cleanup result can change after the last render (a redo that was cut, a redo
	// without render): `ajx report` and the pages it rebuilds read it from here.
	record["teardown"] = render.TeardownRecord(r.State, r.Spec)
	if r.State["project_folder"] != nil {
		record["project_folder"] = r.State["project_folder"]
	}
	if render.ReviewStatus(r.RunDir, r.State) != "ready" { // only a report that is written again makes it ready
		record["review_status"] = "incomplete"
	}
	return util.WriteRecord(path, record)
}

func (r *Run) execState() M { return util.Map(r.State["execute"]) }

func (r *Run) paths() M    { return util.MapOr(r.State["paths"]) }
func (r *Run) archived() M { return util.MapOr(r.State["archived"]) }

// Ctx builds the plugin run context (Python Run.ctx()).
func (r *Run) Ctx() *plugin.Ctx {
	paths, archived := r.paths(), r.archived()
	env := spec.WorkerEnv(r.Spec, r.Cell, r.Auth)
	if env == nil {
		env = map[string]string{}
	}
	spec.OwnCompose(r.Spec, r.Cell, env, util.S(paths["workspace"]))
	var unset []string
	if r.Auth != nil {
		unset = append(unset, r.Auth.Unset()...)
	}
	if r.EnvironmentProfile == nil && util.S(r.Cell["shell_startup"]) == "skip" {
		quiet := filepath.Join(r.RunDir, "no-shell-startup")
		_ = os.MkdirAll(quiet, 0o755)
		for k, v := range spec.ShellStartupSkipEnv {
			env[k] = v
		}
		env["ZDOTDIR"] = quiet
		unset = append(unset, spec.ShellStartupDrop...)
	}
	trial := util.MapOr(r.Spec["trial"])
	if util.S(trial["cache"]) == "isolated" && util.S(paths["cache_dir"]) != "" {
		for _, v := range spec.CacheVars {
			env[v] = filepath.Join(util.S(paths["cache_dir"]), strings.ToLower(v))
		}
	}
	workspace := util.OrStr(r.firstPlace, util.S(archived["workspace"]), util.S(paths["workspace"]), filepath.Join(r.RunDir, "workspace"))
	drop := append(append([]string{}, unset...), r.Harness.Base().StripEnv...)
	spec.OwnEnv(r.Spec, workspace, env, r.EnvironmentProfile == nil && r.Runner.Name() != "docker", drop)
	configDir := util.OrStr(util.S(archived["config_dir"]), util.S(paths["config_dir"]))
	if _, ok := r.Auth.(plugin.SignInCopier); ok && configDir != "" { // ajx's copy, which a stopped run can have left
		util.SignInFile(filepath.Join(configDir, "auth.json"))
	}
	runToken := util.S(r.State["run_token"])
	if runToken != "" { // what the worker tags with it, a teardown finds by it
		env[envcheck.RunTokenVar] = runToken
	}
	ctx := &plugin.Ctx{
		Go: r.goctx, Spec: r.Spec, Cell: r.Cell, RunDir: r.RunDir, Workspace: workspace,
		ConfigDir: configDir, CacheDir: util.S(paths["cache_dir"]),
		HomeDir:  util.OrStr(util.S(archived["home_dir"]), util.S(paths["home_dir"])),
		RunToken: runToken,
		Timeout:  util.Int(trial["timeout_seconds"], 0), NarrateTimeout: util.Int(trial["narrate_timeout_seconds"], 0),
		PromptText: util.S(util.Get(r.Spec, "task", "prompt_text")), State: r.State, Env: env,
		UnsetEnv: unset, Runner: r.Runner, Auth: r.Auth,
		CheckEnv:                  util.MergeEnv(env, envcheck.CheckVars(r.Spec, runToken)),
		EnvironmentProfile:        r.EnvironmentProfile,
		AgentConfigurationProfile: r.ConfigurationProfile,
		Stray:                     r.noteStray,
		Pulled:                    r.imagePulled,
		EndsAll:                   r.endsAll,
		Log:                       func(text string) { r.Log(fmt.Sprintf("[%s] %s", r.RunID, text)) },
	}
	ctx.DockerGuard = func(map[string]string) string { return r.guardNow(ctx) }
	if r.EnvironmentProfile == nil { // with the docker runner these run on the host
		spec.OwnEnv(r.Spec, workspace, ctx.CheckEnv, true, drop)
	}
	if r.EnvironmentProfile != nil && ctx.HomeDir != "" && len(archived) == 0 {
		if mr, ok := r.Runner.(plugin.ManagedRunner); ok {
			declared, hasPath := env["PATH"]
			for k, v := range mr.EnvironmentEnv(ctx) {
				env[k] = v
			}
			if hasPath {
				env["PATH"] = declared
			}
			ctx.Env = env
			ctx.CheckEnv = util.MergeEnv(env, envcheck.CheckVars(r.Spec, runToken))
		}
	}
	return ctx
}

func (r *Run) managed() plugin.ManagedRunner {
	mr, _ := r.Runner.(plugin.ManagedRunner)
	return mr
}

func (r *Run) needManaged() (plugin.ManagedRunner, error) {
	if mr := r.managed(); mr != nil {
		return mr, nil
	}
	return nil, runtimeErr("environment profile %s needs an environment runner, got %s",
		util.Str(r.Cell["environment"]), r.Runner.Name())
}

func (r *Run) shellEnv(ctx *plugin.Ctx) map[string]string {
	if r.EnvironmentProfile != nil {
		if mr := r.managed(); mr != nil {
			return mr.ChildEnv(ctx.CheckEnv, ctx.CommandsUnset())
		}
	}
	return envcheck.CommandEnv(ctx.Env, ctx.CommandsUnset(), ctx.RunToken, ctx.Spec)
}

// interrupted reports whether the run's context was cancelled.
func (r *Run) interrupted() bool { return r.goctx != nil && r.goctx.Err() != nil }

// checkInterrupt turns a cancelled context into Python's KeyboardInterrupt.
func (r *Run) checkInterrupt() error {
	if r.interrupted() {
		return util.ErrInterrupted
	}
	return nil
}

// commandHook replaces lifecycle commands in tests (Python patches Run._command).
var commandHook func(r *Run, cmd M) error

// command runs a lifecycle command at its declared location (Python _command).
func (r *Run) command(cmd M, ctx *plugin.Ctx, defaultLocation string) (M, error) {
	if commandHook != nil {
		if err := commandHook(r, cmd); err != nil {
			return M{"cmd": cmd["run"], "exit_code": nil, "timed_out": false, "stdout": "", "stderr": ""}, err
		}
	}
	location := util.S(cmd["location"])
	if _, ok := cmd["location"]; !ok || cmd["location"] == nil {
		location = defaultLocation
	}
	spec.NoteWorkspace(ctx.Spec, ctx.Workspace)
	r.addGiven()
	res := plugin.ContextShell(util.S(cmd["run"]), ctx, util.Int(cmd["timeout"], 600), location)
	r.oursBack()
	if util.Truthy(res["interrupted"]) || ctx.Context().Err() != nil {
		return res, util.ErrInterrupted
	}
	return res, nil
}

func (r *Run) contextShell(command string, ctx *plugin.Ctx, timeout int, location string) (M, error) {
	res := plugin.ContextShell(command, ctx, timeout, location)
	if util.Truthy(res["interrupted"]) || ctx.Context().Err() != nil {
		return res, util.ErrInterrupted
	}
	return res, nil
}

func (r *Run) readMap(name string) (M, error) {
	v, err := ReadJSON(filepath.Join(r.RunDir, name), nil)
	if err != nil {
		return nil, err
	}
	return util.MapOr(v), nil
}

func (r *Run) writeJSON(name string, data any) error {
	return util.WriteRecord(filepath.Join(r.RunDir, name), data)
}

const nothingToCheck = "A check has nothing to look at, so none is recorded as failed and the attempt gets no verdict"

// filesGone is the error of a stage that needs the worker's files when they
// are lost; nil when they are not.
func (r *Run) filesGone(ctx *plugin.Ctx, so string) error {
	if !r.lost(ctx.Workspace) {
		return nil
	}
	return runtimeErr("the worker's files are gone: %s did not exist any more (a temporary folder that was emptied, a restart, "+
		"or a command that removed it). %s. For a new attempt at the task, use a new output_dir", ctx.Workspace, so)
}

// lost reports whether the worker's folder is not there, or was not once: an
// empty folder made in its place, for the teardown, does not bring the files
// back. A folder that comes back with something in it does (a disk that was
// not mounted), unless a teardown ran in it since.
func (r *Run) lost(workspace string) bool {
	entries, err := os.ReadDir(workspace)
	switch {
	case errors.Is(err, os.ErrNotExist) && r.State["files_gone"] == nil:
		r.State["files_gone"] = "away"
	case len(entries) > 0 && r.State["files_gone"] == "away":
		delete(r.State, "files_gone")
		if r.archived()["workspace"] == nil {
			delete(r.stages(), "archive") // it had nothing to keep then
		}
	}
	return r.State["files_gone"] != nil
}

// swept: the worker's folder is gone and so is its neighbour, which no worker
// knows of: something emptied the place they are in.
func (r *Run) swept(workspace string) bool {
	beside := util.S(r.paths()["cache_dir"])
	return !exists(workspace) && beside != "" && !exists(beside)
}

// teardownNotRun says it aloud when the [[teardown]] commands cannot be run
// because nothing can be recorded: started anyway, a rerun would check the
// result after what it needs was removed.
func (r *Run) teardownNotRun(err error) error {
	if err != nil && len(util.Maps(r.Spec["teardown"])) > 0 && !util.Interrupted(err) {
		r.Log(fmt.Sprintf("[%s] TEARDOWN WAS NOT RUN: %s cannot be written (%v). Resources the task created may still exist. "+
			"Once it can be written again, run the same command: it goes on where this run stopped, teardown included",
			r.RunID, r.RunDir, err))
	}
	return err
}

// ------------------------------------------------------------------ stages

func (r *Run) callStage(stage string) error {
	// A stop ends a version or identity command of this stage that still runs.
	if r.Harness != nil {
		r.Harness.Base().Stop = r.goctx
	}
	if r.Auth != nil {
		r.Auth.Base().Stop = r.goctx
	}
	if f := r.Override[stage]; f != nil {
		return f(r)
	}
	if f := StageOverrides[stage]; f != nil {
		return f(r)
	}
	switch stage {
	case "prepare":
		return r.stagePrepare()
	case "execute":
		return r.stageExecute()
	case "verify":
		return r.stageVerify()
	case "teardown":
		return r.stageTeardown()
	case "normalize":
		return r.stageNormalize()
	case "narrate":
		return r.stageNarrate()
	case "release":
		return r.stageRelease()
	case "extract":
		return r.stageExtract()
	case "measure":
		return r.stageMeasure()
	case "render":
		return r.stageRender()
	case "archive":
		return r.stageArchive()
	}
	return valueErr("unknown stage %s", pyStrRepr(stage))
}

func binaryRepr(h plugin.Harness) string {
	if b := h.Base().BinaryName; b != "" {
		return pyStrRepr(b)
	}
	return "None"
}

// BrokenLink is a link among the starting files that leads nowhere; "" for
// none. The copy follows links, so no attempt can start with it.
func BrokenLink(sp M) (broken string) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	leaveOut, err := spec.FixtureFilter(sp, filepath.Join(util.S(util.Get(sp, "trial", "workspace_root")), "attempt"))
	if err != nil {
		return ""
	}
	seen := map[string]bool{} // linked folders, so a link that leads back ends
	var look func(dir string)
	look = func(dir string) {
		if real, err := filepath.EvalSymlinks(dir); err != nil || seen[real] {
			return
		} else {
			seen[real] = true
		}
		entries, _ := os.ReadDir(dir)
		for _, d := range entries {
			p := filepath.Join(dir, d.Name())
			if broken != "" || leaveOut(p) {
				continue
			}
			st, err := os.Stat(p)
			if err != nil && d.Type()&os.ModeSymlink != 0 {
				broken, _ = filepath.Rel(fixture, p)
			} else if err == nil && st.IsDir() {
				look(p)
			}
		}
	}
	look(fixture)
	return broken
}

// EnvironmentFixture is why the starting files cannot go into an environment:
// a special file, or a link. A link to a file inside the starting files is fine:
// the copy holds that file, as it does without an environment profile.
func EnvironmentFixture(sp M, workspace string) error {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	leaveOut, err := spec.FixtureFilter(sp, workspace)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(fixture)
	if err != nil {
		return err
	}
	return filepath.WalkDir(fixture, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == fixture {
			return nil
		}
		if d.IsDir() && leaveOut(p) {
			return filepath.SkipDir
		}
		if t := d.Type(); t.IsRegular() || t.IsDir() {
			return nil
		} else if t&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if err == nil && strings.HasPrefix(target, root+string(filepath.Separator)) {
				if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() {
					return nil
				}
			}
		}
		rel, _ := filepath.Rel(fixture, p)
		return runtimeErr("environment fixtures must contain only regular files and directories; "+
			"symlinks must lead to a file among them, and special files are not copied: %s", rel)
	})
}

// copyBegun, in the cache folder, is the workspace of a named environment until all starting files are in it. A kill leaves it there.
const copyBegun = ".ajx-starting-files"

// leadsBack is spec.LeadsBack that a stop ends.
func (r *Run) leadsBack(workspace, next string) (string, error) {
	return util.While(r.goctx, func() string { return spec.LeadsBack(r.Spec, workspace, next) })
}

func (r *Run) stagePrepare() error {
	if util.Truthy(r.Spec["_cleanup_only"]) {
		return spec.Errorf("saved cleanup profiles cannot prepare a new attempt; reload the trial normally")
	}
	if r.EnvironmentProfile == nil && r.Runner.Name() == "local" && !r.Harness.Available() {
		return runtimeErr("harness binary %s not found on PATH", binaryRepr(r.Harness))
	}
	if inside := spec.RootInside(r.Spec, r.Cell); inside != "" { // it can have come while other attempts ran
		return spec.Errorf("%s", inside)
	}
	root := util.S(util.Get(r.Spec, "trial", "workspace_root"))
	if err := util.AgentFolders(root, nil); err != nil {
		return err
	}
	if util.Truthy(r.State["paths"]) { // ajx was killed in an earlier prepare: its folders are about to be forgotten
		if err := r.signInHeld(); err != nil {
			return err
		}
		r.leaveNoSignIn()
		r.closeHome()
	}
	if err := r.watchSignIns(); err != nil {
		return err
	}
	if _, known := r.State["setup_started"]; !known {
		r.State["commands_started"] = false // its absence marks an older ajx
	}
	if !r.setupStarted() {
		r.State["setup_started"] = false // on record: until it is true, this attempt can be prepared again
	}
	// Unnamed random dirs: nothing in the path reveals an evaluation, a cell, or a sibling run.
	keys := []string{"config_dir", "cache_dir", "workspace"}
	if !r.liesDirectly(root) {
		keys = append([]string{"workspace_parent"}, keys...)
	}
	signInRoot := root // of the two folders that a copy of the sign-in can lie in
	if r.Auth != nil && r.Auth.Base().StagesSignIn {
		var err error
		if signInRoot, err = util.SignInRoot(r.Spec); err != nil {
			return err
		}
	}
	paths := M{}
	for _, k := range keys {
		paths[k] = resolvePath(filepath.Join(root, randHex()))
	}
	if parent := util.S(paths["workspace_parent"]); parent != "" {
		paths["workspace"] = filepath.Join(parent, randHex())
	}
	paths["config_dir"] = resolvePath(filepath.Join(signInRoot, randHex()))
	if r.EnvironmentProfile != nil {
		keys = append(keys, "home_dir")
		paths["home_dir"] = resolvePath(filepath.Join(signInRoot, randHex()))
		r.State["environment_contract_sha256"] = r.ContractSHA256
	}
	var agents []string
	for _, k := range keys {
		if !strings.HasPrefix(k, "workspace") {
			agents = append(agents, util.S(paths[k]))
		}
	}
	r.State["host_dir"] = resolvePath(filepath.Join(signInRoot, randHex())) // made when a host command first needs it
	if err := util.AgentFolders(root, append(agents, util.S(r.State["host_dir"]))); err != nil {
		return err
	}
	if gone := util.S(r.paths()["workspace"]); util.S(util.Get(r.State, "teardown", "status")) == "ok" && util.Get(r.State, "teardown", "of_earlier") != true {
		delete(r.State, "earlier_workspaces")
		util.MapOr(r.State["teardown"])["of_earlier"] = true // it does not answer for what a preflight makes from now on
	} else if gone != "" && len(util.List(r.Spec["preflight"])) > 0 { // what that made is still the attempt's: see composeLeft
		r.State["earlier_workspaces"] = append(util.List(r.State["earlier_workspaces"]), gone)
	}
	if gone := util.S(r.paths()["workspace"]); holdsFiles(gone) && !r.copied && !r.savedApart() && !r.keptNamed { // else keeps names it
		r.Log(fmt.Sprintf("[%s] this attempt is prepared again, in a new folder. The one of the try before stays at %s, with all "+
			"that you changed there. It can hold secrets; keep what you need of it, then delete it", r.RunID, gone))
	}
	r.State["paths"] = paths
	r.State["cell_contract"] = util.MapOr(CellsContract(r.Spec)["cells"])[util.Str(r.Cell["id"])]
	r.State["command_values"] = spec.CommandValues(r.Spec, r.Cell) // see valuesProblem
	r.madeIn, r.copied = "", false                                 // a new attempt, made here
	owned := []any{}
	r.State["owned_paths"] = owned
	if err := r.save(); err != nil {
		return err
	}
	for _, k := range keys {
		p := util.S(paths[k])
		if err := os.Mkdir(p, 0o700); err != nil {
			return err
		}
		if k == "workspace_parent" {
			if err := r.makeWorkspaceParent(); err != nil {
				return err
			}
		}
		owned = append(owned, p)
		r.State["owned_paths"] = owned
		if err := r.save(); err != nil {
			return err
		}
	}
	// A retry after a failed prepare (say, a preflight) must not reuse the first attempt's archive:
	// Ctx() prefers archived paths (this worker would land inside the report dir), and a done
	// archive stage would leave these new dirs, and any copied credentials, in workspace_root.
	delete(r.State, "archived")
	delete(r.State, "first_place")
	delete(r.State, "first_place_mode")
	delete(r.State, "workspace_left")
	r.firstPlace, r.State["root_asked"] = "", spec.StartsHere(r.Spec, r.Cell) // see inProject: nobody asks for a container
	delete(r.State, "workspace_mode")
	delete(r.State, "home_closed")
	delete(r.State, "workspace_seen")
	delete(r.State, "workspace_changed")
	delete(r.State, "workspace_promised")
	delete(r.State, "files_gone")
	delete(r.stages(), "archive")
	r.State["archive_tried"] = false
	if _, known := r.State["setup_started"]; !known {
		r.State["setup_started"] = false // its absence marks an older ajx (util.OlderSetupBegan)
	}
	if len(r.goneValues()) > 0 { // given to the [[preflight]] of a try before; its marks are made with that token
		r.State["given_before"] = pick(r.State, "run_token", "given", "given_before")
	}
	r.State["run_token"], r.token = cmp.Or(r.token, randHex()), ""
	r.State["prepare_token"] = r.State["run_token"] // see util.OlderKeyKnown
	r.State["given"] = M{}
	r.State["compose_project"] = strings.ToLower(filepath.Base(util.S(paths["workspace"]))) // its absence marks an older ajx (olderCompose)
	r.notePorts()
	if err := r.save(); err != nil {
		return err
	}
	workspace := util.S(paths["workspace"])
	if fixture := util.S(util.Get(r.Spec, "task", "fixture_dir")); fixture != "" {
		// ajx's own folders inside the fixture (reports, earlier workspaces) are not the person's files.
		leaveOut, err := spec.FixtureFilter(r.Spec, workspace)
		if err != nil {
			return err
		}
		if r.EnvironmentProfile != nil {
			if err := EnvironmentFixture(r.Spec, workspace); err != nil {
				return err
			}
		}
		into := workspace
		if r.EnvironmentProfile != nil { // it is closed itself then, and never open before that
			into = filepath.Join(util.S(paths["cache_dir"]), copyBegun)
		}
		r.copiedHere = true
		before := spec.CheckInputs(r.Spec).StartedFrom(r.Spec)
		done := util.SayWhenSlow()
		if err := copyTree(r.goctx, fixture, into, leaveOut); err != nil {
			return err
		}
		if delete(r.State, "starting_files"); before != nil {
			if got := spec.CheckInputs(r.Spec).StartedFrom(r.Spec); util.Compact(got) == util.Compact(before) { // else one changed while it was copied: not known
				r.State["starting_files"] = got
			}
		}
		if into != workspace {
			if err := errors.Join(os.Chmod(into, 0o700), os.Remove(workspace), os.Rename(into, workspace)); err != nil {
				return err
			}
		}
		left, err := spec.OwnCopyUntil(r.goctx, r.Spec, workspace, r.EnvironmentProfile == nil)
		done()
		if err != nil {
			return err
		}
		if delete(r.State, "helpers_left_out"); len(left) > 0 {
			r.State["helpers_left_out"] = anyList(left) // only for who wonders where they are
		}
		r.State["fixture_in_git"] = util.InRepository(fixture)
		r.State["link_copies"] = spec.LinkCopies(r.Spec)
		if r.EnvironmentProfile == nil { // else its links come later
			r.linksChanged(workspace)
		}
	}
	fixture := util.S(util.Get(r.Spec, "task", "fixture_dir"))
	setups := M{"ended": 0, "of": len(util.Maps(r.Spec["setup"]))} // see protect
	r.State["setups"] = setups
	if delete(r.State, "trial_files"); util.Int(setups["of"], 0) > 0 {
		r.noteTrialFiles("before_setup", spec.CheckInputs(r.Spec).TrialFiles())
	}
	r.asksAgain(workspace)
	if why, err := r.leadsBack(workspace, "setup"); err != nil {
		return err
	} else if why != "" {
		return runtimeErr("%s; no [[setup]] and no worker was started", why)
	}
	ctx := r.Ctx()
	var problems []string
	if r.Auth != nil {
		problems = r.Auth.Problems(nil)
	}
	if len(problems) > 0 && r.EnvironmentProfile != nil {
		return runtimeErr("environment authentication configuration is not ready: %s", strings.Join(problems, "; "))
	}
	r.recordShell()
	r.addGiven()
	if r.EnvironmentProfile != nil {
		mr, err := r.needManaged()
		if err != nil {
			return err
		}
		planned, err := mr.Plan(ctx)
		if err != nil {
			return err
		}
		r.State["environment"], r.State["commands_started"] = planned, true
		if err := r.save(); err != nil { // Durable ownership intent precedes any backend side effect.
			return err
		}
		ctx = r.Ctx()
		report, err := mr.Prepare(ctx)
		if err != nil {
			return err
		}
		if err := spec.OwnLinks(r.Spec, workspace); err != nil {
			return err
		}
		r.linksChanged(workspace)
		for _, tool := range util.Maps(util.Get(report, "inventory", "tools")) {
			for _, key := range []string{"stdout", "stderr"} {
				if text := util.S(tool[key]); text != "" {
					tool[key] = r.ProgramVersion(text, nil)
				}
			}
		}
		r.State["environment_report"] = report
		if err := r.writeJSON("environment.json", M{"execution_environment": report,
			"agent_configuration": r.State["agent_configuration"]}); err != nil {
			return err
		}
		if err := r.save(); err != nil {
			return err
		}
	}
	if r.ConfigurationProfile != nil {
		manifest, err := agentconfig.Prepare(r.ConfigurationProfile, ctx, r.Harness)
		if err != nil {
			return err
		}
		r.State["agent_configuration"] = manifest
		if err := r.writeJSON("agent-configuration.json", manifest); err != nil {
			return err
		}
		if err := r.save(); err != nil {
			return err
		}
		ctx = r.Ctx()
	}
	if r.Auth != nil {
		r.holdsSignIn()
		r.authCleaned = false
		delete(r.State, "sign_in_copied") // unknown until it is done
		if err := r.save(); err != nil {
			return err
		}
		before := filesUnder(ctx.ConfigDir, ctx.HomeDir)
		if err := r.Auth.Prepare(ctx); err != nil {
			return err
		}
		r.State["sign_in_copied"] = len(filesUnder(ctx.ConfigDir, ctx.HomeDir)) > len(before)
		if copier, ok := r.Auth.(plugin.SignInCopier); ok && lexists(filepath.Join(util.S(paths["config_dir"]), "auth.json")) {
			r.State["sign_in_copy_of"] = copier.SignInSource()
			r.State["sign_in_copy_mark"] = util.FileMark(filepath.Join(util.S(paths["config_dir"]), "auth.json"))
		}
	}
	if r.EnvironmentProfile != nil {
		if _, err := r.managed().RestoreWorkerOwnership(ctx); err != nil {
			return err
		}
	}
	if err := r.checkInterrupt(); err != nil {
		return err
	}
	r.State["shell_led"] = true // this ajx points variables into the starting files at the workspace: see noteOlderShell
	ctx.CheckEnv = util.MergeEnv(ctx.CheckEnv, map[string]string{util.CheckMark: util.SetupMark})
	defer r.guardDocker(ctx, "prepare")()
	if pre := util.Maps(r.Spec["preflight"]); len(pre) > 0 {
		// Same shell and env as verify/teardown: a run that cannot clean up never starts.
		r.State["commands_started"] = true
		if err := r.save(); err != nil {
			return err
		}
		var interruptedCmd bool
		var unsaved error
		preflight, err := envcheck.RunPreflight(ctx.Context(), pre, ctx.Workspace, r.shellEnv(ctx), envcheck.PreflightOpts{
			StopOnFailure: true,
			Executor: func(cmd M) M {
				if unsaved = r.preflightOwes(cmd, ctx.Workspace); unsaved != nil {
					return M{"interrupted": true}
				}
				res, err := r.command(cmd, ctx, "environment")
				if err != nil {
					interruptedCmd = true
				}
				r.afterDocker() // on record before the next one: a kill in that one, and this attempt is prepared again
				return res
			},
		})
		if unsaved != nil {
			return unsaved
		}
		if err != nil {
			return err
		}
		if interruptedCmd || r.interrupted() {
			return util.ErrInterrupted
		}
		for _, rec := range preflight {
			rec["auth_errors"] = util.List(r.keepBack(rec, util.Strings(rec["auth_errors"])))
		}
		if err := r.writeJSON("preflight.json", mapsList(preflight)); err != nil {
			return err
		}
		for _, c := range preflight {
			if !util.Truthy(c["passed"]) {
				return runtimeErr("preflight %s failed (%s); the worker was not started",
					PyRepr(c["name"]), envcheck.PreflightFailure(c))
			}
		}
	}
	if util.Truthy(r.State["teardown"]) {
		// A teardown asked for after an earlier failed prepare does not answer for what this attempt makes now.
		delete(r.State, "teardown")
		delete(r.stages(), "teardown")
		if err := r.save(); err != nil {
			return err
		}
	}
	setupResults := []any{}
	var left *spec.Left
	salt, _ := r.salt(true)
	if len(util.Maps(r.Spec["teardown"])) > 0 || slices.ContainsFunc(util.Maps(r.Spec["verify"]), func(check M) bool { return spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) }) {
		var err error
		if left, err = util.While(r.goctx, func() *spec.Left { return spec.NewLeft(ctx.Workspace, fixture, ctx.RunToken, salt) }); err != nil {
			return err
		}
	}
	setupDone := func(done func()) func() {
		return func() {
			done()
			if places, away := util.WatchSignIns(r.Spec); away == "" {
				r.noteSignIns(places)
			}
		}
	}(r.trialCommands())
	setupEnded := false
	defer func() {
		if !setupEnded { // a command failed
			setupDone()
		}
	}()
	for i, cmd := range util.Maps(r.Spec["setup"]) {
		// A setup command can mutate resources before it fails or AJX dies.
		// Persist that cleanup is owed before invoking the first command.
		r.State["setup_started"], r.State["commands_started"] = true, true
		delete(r.State, "preflight_made") // from here on it is never prepared again
		if err := r.save(); err != nil {
			return err
		}
		res, err := r.command(cmd, ctx, "environment")
		if err != nil {
			return err
		}
		r.afterDocker()
		r.keepBack(res, nil)
		setupResults = append(setupResults, pick(res, "cmd", "exit_code", "timed_out", "started_at",
			"stopped_at", "stdout", "stderr", "location"))
		if err := r.writeJSON("setup.json", setupResults); err != nil {
			return err
		}
		if !exitZero(res) {
			why := "exit=" + pyStr(res["exit_code"])
			if problem := util.S(res["error"]); problem != "" {
				why = problem
			}
			if left, _ := r.leadsBack(ctx.Workspace, "worker"); left != "" { // it may have asked for what was taken out
				why += "; " + left
			}
			return runtimeErr("setup command failed: %s %s", PyRepr(cmd["run"]), why)
		}
		if left != nil {
			r.lookOwed, r.lookAt = left, i+1 // a stop leaves the look after this [[setup]] to the cleanup, see protect
			if left, err = util.While(r.goctx, left.After); err != nil {
				return err
			}
			r.lookOwed = nil
		}
		setups["ended"] = i + 1
		if err := r.save(); err != nil {
			return err
		}
		if r.EnvironmentProfile != nil && util.S(cmd["location"]) == "host" {
			if _, err := r.managed().RestoreWorkerOwnership(ctx); err != nil {
				return err
			}
		}
	}
	if err := r.writeJSON("setup.json", setupResults); err != nil {
		return err
	}
	if left != nil {
		if err := r.noteLeft(left); err != nil {
			return err
		}
		if said := spec.OwnSettingsLeft(r.Spec, r.Cell, left, ctx.Workspace, fixture); said != "" {
			r.Log(fmt.Sprintf("[%s] WARNING %s", r.RunID, said))
		}
	}
	setupEnded = true
	if len(setupResults) > 0 {
		setupDone()
	}
	if why, err := r.leadsBack(ctx.Workspace, "worker"); err != nil {
		return err
	} else if why != "" {
		return runtimeErr("%s; the worker was not started", why)
	}
	var probes M
	var harnessFacts M
	if r.EnvironmentProfile != nil {
		report := util.MapOr(r.State["environment_report"])
		actual := util.MapOr(report["platform"])
		var parts []string
		for _, key := range []string{"system", "release", "machine"} {
			parts = append(parts, pyOrEmpty(actual[key]))
		}
		probes = M{"os": strings.TrimSpace(strings.Join(parts, " "))}
		for _, tool := range util.Maps(util.Get(report, "inventory", "tools")) {
			if util.S(tool["status"]) == "observed" {
				text := util.OrStr(util.S(tool["stdout"]), util.S(tool["stderr"]))
				probes[util.Str(tool["name"])] = util.Clip(strings.TrimSpace(text), 160)
			}
		}
		var err error
		if harnessFacts, err = r.harnessFacts(ctx, false); err != nil {
			return err
		}
		if !util.Truthy(harnessFacts["available"]) {
			return runtimeErr("harness %s is unavailable in the selected environment", binaryRepr(r.Harness))
		}
	} else {
		probes = M{}
		for _, k := range util.SortedKeys(DefaultProbes) {
			probes[k] = probe(ctx.Context(), DefaultProbes[k])
		}
		probes["os"] = platformText()
		harnessFacts = M{"version_before": r.ProgramVersion(r.Harness.Version(), nil), "available": r.Harness.Available()}
	}
	spec.NoteWorkspace(r.Spec, ctx.Workspace) // a [[setup]] can have brought it
	checks, view := envcheck.InspectCell(r.Spec, r.Cell, r.Harness, r.Auth, r.Runner, ctx.Workspace, ctx,
		envcheck.InspectOpts{Identities: true})
	checks, view = util.MapOr(checks), util.MapOr(view)
	if err := r.checkInterrupt(); err != nil {
		return err
	}
	defaultIdentity := envcheck.DefaultIdentityWarning(checks, r.Answer)
	for _, key := range []string{"task_identity", "default_aws_identity"} {
		checks[key] = r.identityGiven(checks[key])
	}
	if text := util.S(checks["auth_identity"]); text != "" {
		checks["auth_identity"] = r.Answer(text)
	}
	productVersion, err := r.productVersion(ctx, nil)
	if err != nil {
		return err
	}
	// Asked again as a later run will ask it: only the two answers outside an attempt can be compared.
	var outside any
	if v := util.S(productVersion); v != "" && !strings.HasPrefix(v, noVersion) {
		o, line, err := versionOutside(r.goctx, r.Spec, r.Cell)
		if err != nil {
			return err
		}
		if o != "" {
			outside = r.versionGiven(o, line, nil)
		}
	}
	hb := r.Harness.Base()
	harnessRec := M{"name": r.Harness.Name()}
	for k, v := range harnessFacts {
		harnessRec[k] = v
	}
	harnessRec["verified_live"] = hb.VerifiedLive
	harnessRec["clean_supported"] = hb.CleanSupported
	harnessRec["can_resume"] = hb.CanResume
	harnessRec["telemetry"] = hb.TelemetrySummary()
	authRec := M{}
	if r.Auth != nil {
		for k, v := range r.Auth.Describe() {
			authRec[k] = v
		}
		authRec["profile"] = r.Auth.Base().Profile
	}
	authRec["problems"] = anyList(problems)
	authRec["identity"] = checks["auth_identity"]
	if hinter, ok := r.Auth.(envcheck.ProviderHinter); ok && r.Auth != nil {
		authRec["provider_hint"] = hinter.ProviderHint(envMap(view["effective"]))
	}
	var callerNames []string
	for k := range util.Environ() {
		for _, h := range SensitiveNameHints {
			if strings.Contains(k, h) {
				callerNames = append(callerNames, k)
				break
			}
		}
	}
	sort.Strings(callerNames)
	cacheState := "shared caller caches (may be warm)"
	if util.S(util.Get(r.Spec, "trial", "cache")) == "isolated" {
		cacheState = "isolated empty per-run package caches"
	}
	snapshot := M{
		"taken_at": util.Now(), "probes": probes, "harness": harnessRec,
		"product_version_before":  productVersion,
		"product_version_outside": outside,
		"auth":                    authRec,
		"task_identity":           checks["task_identity"],
		"default_aws_identity":    checks["default_aws_identity"],
		"env_checks":              envcheck.Record(checks),
		"runner":                  r.Runner.Describe(),
		"worker_env_names":        anyList(util.SortedKeys(ctx.Env)),
		"caller_env_names":        anyList(callerNames),
		"cache_state":             cacheState,
		"config":                  r.Cell["config"],
		"execution_environment":   r.State["environment_report"],
		"agent_configuration":     r.State["agent_configuration"],
	}
	if err := r.writeJSON("environment.json", snapshot); err != nil {
		return err
	}
	if len(problems) > 0 {
		r.Log(fmt.Sprintf("[%s] auth warnings: %s", r.RunID, pyList(problems)))
	}
	for _, warning := range append(envcheck.Warnings(checks, r.Auth, view), defaultIdentity,
		r.imageUser(ctx)) {
		if warning != "" {
			r.Log(fmt.Sprintf("[%s] env warning: %s", r.RunID, warning))
		}
	}
	if err := r.hasRoom(); err != nil { // the paid worker's transcript would be lost
		if r.setupStarted() && r.State["preflight_made"] != true || r.EnvironmentProfile != nil {
			return runtimeErr("the worker was not started: the disk that holds %s is full. This attempt cannot be prepared again: "+
				"make room there, then use a new output_dir", r.RunDir)
		}
		return err
	}
	if ti := util.Map(checks["task_identity"]); len(ti) > 0 && !util.Truthy(ti["ok"]) {
		r.Log(fmt.Sprintf("[%s] task identity check failed in the worker's tool shell: %s", r.RunID, pyStr(ti["output"])))
	}
	return nil
}

// imageUser records whether the user of the docker runner's image can work in
// the workspace, and gives the words for it. Before the first pull of the image
// nobody can tell: then it is asked again after the pull (plugin.Ctx.Pulled).
func (r *Run) imageUser(ctx *plugin.Ctx) string {
	if r.EnvironmentProfile != nil || r.Runner.Name() != "docker" {
		return ""
	}
	warning, beside, known := envcheck.ImageUserProblem(ctx.Context(), r.Spec, r.Cell, ctx.Workspace)
	delete(r.State, "image_user_problem")
	if known {
		r.State["image_user_problem"] = beside
	}
	return warning
}

func (r *Run) imagePulled() {
	if _, asked := r.State["image_user_problem"]; !asked && r.Status("execute") == "running" { // not when it tells its journey
		if warning := r.imageUser(r.Ctx()); warning != "" {
			r.Log(fmt.Sprintf("[%s] env warning: %s", r.RunID, warning))
		}
	}
}

// pyOrEmpty is str(value or "").
func pyOrEmpty(v any) string {
	if !util.Truthy(v) {
		return ""
	}
	return pyStr(v)
}

func (r *Run) productVersion(ctx *plugin.Ctx, before any) (any, error) {
	cmd := util.S(util.Get(r.Spec, "trial", "product_version_cmd"))
	if cmd == "" {
		return nil, nil
	}
	open := *ctx
	open.Raw = true
	r.addGiven()
	res, err := r.contextShell(cmd, &open, 60, "environment")
	r.oursBack()
	if err != nil {
		return nil, err
	}
	shown, line := printedVersion(r.Spec, res, true)
	return r.versionGiven(shown, line, before), nil
}

// printedVersion is the version in the result of product_version_cmd, in which
// nothing is hidden yet: for a record, and its line as it stands, for sameVersion
// alone. When a part of the line is a value that ajx hides, a commit say, a mark
// tells two versions apart: made with the settings' key, so that nobody can test
// guesses against it. create: make that key.
func printedVersion(sp, res M, create bool) (shown, line string) {
	text := util.OrStr(util.S(res["stdout"]), util.S(res["stderr"]))
	shown, line = firstLine(strings.TrimSpace(util.HideTail(text, 8000)), 8000), firstLine(strings.TrimSpace(text), len(text))
	cut := util.Clip(shown, 160+len(util.Redacted)-1)
	end := strings.LastIndex(cut, util.Redacted) + len(util.Redacted)
	if whole := util.Clip(shown, 160); !strings.Contains(cut, util.Redacted) || len(whole) > end {
		shown = whole
	} else {
		shown = cut[:end] // no mark for a hidden part is cut
	}
	if !exitZero(res) || shown == "" {
		return fmt.Sprintf("unavailable (exit %s)", pyStr(res["exit_code"])), ""
	}
	if strings.Contains(shown, util.Redacted) {
		shown += hiddenVersion(sp, line, create)
	}
	return shown, line
}

func hiddenVersion(sp M, line string, create bool) string {
	mark := "unknown"
	if own, key := versionMark(sp, line, create); key != "" {
		mark = own + "-" + key
	}
	return " [hidden part " + mark + "]"
}

// versionMark is what stands for a version's line, and for the key; "" without a key.
func versionMark(sp M, line string, create bool) (string, string) {
	key := spec.SettingsKey(spec.Resolve(util.S(sp["path"])), create)
	if key == "" {
		return "", ""
	}
	return spec.KeyedDigest(key, "version\x00"+line)[:12], spec.KeyedDigest(key, "key")[:4]
}

var hiddenPart = regexp.MustCompile(` \[hidden part (?:([0-9a-f]{12})-([0-9a-f]{4})|unknown)\]$`)

// sameVersion tells whether recorded is the version whose line
// product_version_cmd prints today. Not known: a part of it is hidden, and it has
// no mark that can be compared here (an older ajx, another checkout).
func sameVersion(sp M, recorded, line string) (same, isKnown bool) {
	if !strings.Contains(recorded, util.Redacted) {
		return recorded == util.Clip(line, 160), true
	}
	if m := hiddenPart.FindStringSubmatch(recorded); m != nil {
		if own, key := versionMark(sp, line, false); key != "" && key == m[2] {
			return own == m[1], true
		}
		recorded = strings.TrimSuffix(recorded, m[0])
	}
	shape := "^" + strings.ReplaceAll(regexp.QuoteMeta(recorded), regexp.QuoteMeta(util.Redacted), ".*")
	if util.RuneLen(recorded) < 160 {
		shape += "$"
	}
	return false, !regexp.MustCompile(shape).MatchString(line)
}

func (r *Run) harnessFacts(ctx *plugin.Ctx, refresh bool) (M, error) {
	manifest := util.Map(r.State["agent_configuration"])
	if len(manifest) > 0 && !refresh {
		return M{"available": true, "version_before": util.Get(manifest, "capabilities", "version"),
			"checked_in": "agent environment during profile capability checks"}, nil
	}
	binary := r.Harness.Base().BinaryName
	if len(manifest) > 0 {
		binary = util.S(util.Get(manifest, "capabilities", "binary"))
	}
	if binary == "" {
		return M{"available": false, "version_before": nil}, nil
	}
	available, err := r.contextShell("command -v "+util.ShellQuote(binary), ctx, 20, "environment")
	if err != nil {
		return nil, err
	}
	var version any
	if va := r.Harness.Base().VersionArgv; exitZero(available) && len(va) > 0 {
		// The worker's own program is asked where it was found. Another one is run as it is written, outside the
		// workspace: never the worker's program with its arguments, which it could take for a task.
		command := "cd / && " + util.ShellJoin(va)
		if va[0] == r.Harness.Base().BinaryName {
			command = util.ShellJoin(append([]string{binary}, va[1:]...))
		}
		result, err := r.contextShell(command, ctx, 20, "environment")
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(util.OrStr(util.S(result["stdout"]), util.S(result["stderr"])))
		if exitZero(result) && text != "" {
			version = r.ProgramVersion(firstLine(text, 160), nil)
		}
	}
	return M{"available": exitZero(available), "version_before": version, "checked_in": "agent environment"}, nil
}

func (r *Run) stageExecute() error {
	r.openHome()
	ctx := r.Ctx()
	if err := r.filesGone(ctx, "The worker was not started"); err != nil {
		r.State["worker_cleanup"] = M{"status": "not_started", "confirmed": true, "reason": "the workspace was gone before the worker started"}
		return err
	}
	r.asksAgain(ctx.Workspace)
	model := "harness default"
	if util.Truthy(r.Cell["model"]) {
		model = pyStr(r.Cell["model"])
	}
	r.Log(fmt.Sprintf("[%s] executing task with %s model=%s", r.RunID, r.Harness.Name(), model))
	// Record what we can before launching so a crash mid-run still leaves a findable session.
	planned := r.Harness.Plan(ctx)
	requested := M{}
	for _, k := range []string{"harness", "model", "effort", "config", "auth"} {
		requested[k] = r.Cell[k]
	}
	exec := M{}
	for k, v := range planned {
		exec[k] = v
	}
	exec["requested"] = requested
	r.workerRan = true
	exec["started_at"] = util.Now()
	exec["stopped_at"] = nil
	exec["stop_reason"] = "running"
	exec["process_record"] = r.processRecordPath()
	if r.crowd != nil {
		exec["attempts_at_once"] = int64(r.crowd.limit) // until the task ends and it is known
	}
	exec["output_note"] = r.Harness.Base().SaysInPieces // its words are in util.StreamNote
	exec["runner_stop"] = nil // tells an ajx that records a runner's container from an older one (util.OlderWorker)
	r.State["execute"] = exec
	r.State["own_compose_worker"] = true // so its checks have the name too, also when an older ajx prepared the attempt
	r.State["agent_folders"] = spec.AgentFolders(r.Spec, r.Cell)
	r.State["link_copies_before"] = spec.LinkCopiesDiffer(ctx.Workspace, util.List(r.State["link_copies"]), time.Now())
	if err := r.save(); err != nil {
		return err
	}
	ctx = r.Ctx()
	r.addGiven()
	ctx.Go = util.WithProcessRecord(ctx.Context(), r.processRecordPath())
	var proc M
	var executeErr error
	if problems := spec.SettingProblems(r.Spec, r.Cell); len(problems) > 0 {
		executeErr = runtimeErr("%s", strings.Join(problems, "; ")) // CheckStart let the attempt in, to clean up what it began
	} else {
		for _, name := range []string{"runner.printed.execute.json", "execute.raw.jsonl", "execute.stderr.txt"} { // a second name from the first line on: the worker can delete them
			if r.reports == nil {
				break
			} else if f, err := os.OpenFile(filepath.Join(r.RunDir, name), os.O_CREATE|os.O_WRONLY, 0o666); err == nil {
				_ = f.Close()
				util.Wrote(filepath.Join(r.RunDir, name), true)
			}
		}
		r.keepOutput(true)
		proc, executeErr = r.Harness.Execute(ctx)
		pages := util.MapOr(r.State["pages"])
		raw := filepath.Join(r.RunDir, "execute.raw.jsonl")
		pages["execute.raw.jsonl"] = spec.PageSums(raw)
		if printed, ok := util.Streams.Load(raw); ok { // not what lies there: a person can have changed it
			pages["execute.raw.jsonl"] = []any{printed}
		}
		r.State["pages"] = pages
	}
	if proc == nil {
		proc = M{}
	}
	stop := "exit"
	if util.Truthy(proc["timed_out"]) {
		stop = "timeout"
	} else if !exitZero(proc) {
		stop = "exit_" + pyStr(proc["exit_code"])
	}
	merged := util.Copy(r.execState())
	for k, v := range proc {
		merged[k] = v
	}
	if util.S(proc["runner_problem"]) != "" {
		stop = "unknown"
	}
	merged["stop_reason"] = stop
	if r.crowd != nil {
		merged["attempts_at_once"] = int64(r.crowd.taskEnded(r))
	}
	r.State["execute"] = merged
	r.noteWorkerError(nil)
	if util.Truthy(proc["argument_problem"]) {
		r.Log(fmt.Sprintf("[%s] %s", r.RunID, envcheck.WorkerProblem(r.State)))
	}
	if !util.Launched(r.processRecordPath()) {
		// The live call returned without entering the process launcher.
		delete(merged, "process_record")
		r.State["worker_cleanup"] = M{"status": "not_started", "confirmed": true,
			"reason": "harness returned without launching a tracked process"}
	}
	if executeErr == nil && !exists(ctx.Workspace) && !r.swept(ctx.Workspace) {
		merged["removed_workspace"] = true // by the worker itself: nothing of its work holds
	}
	if executeErr == nil {
		r.noteWorkerLeft()
	}
	if lost := envcheck.OutputLost(r.State); lost != "" {
		r.Log(fmt.Sprintf("[%s] %s", r.RunID, lost))
	}
	if err := r.save(); err != nil {
		return err
	}
	if util.S(merged["runner_problem"]) != "" {
		r.Log(fmt.Sprintf("[%s] this attempt has no end of the worker, so its checks are not made. For a new attempt raise "+
			"repetitions, or use a new output_dir", r.RunID))
	}
	return executeErr
}

// stopCheckLeftovers ends what the checks left running: a later check or a
// teardown command may still need it, nothing else.
func (r *Run) stopCheckLeftovers() {
	for _, left := range r.checkLeftovers {
		for _, s := range left.Stop() {
			r.noteStray(s)
		}
	}
	r.checkLeftovers = nil
	r.endCheckServers()
}

// noteStray keeps what a stopped command left running, for the teardown's answer.
func (r *Run) noteStray(s util.Stray) {
	row := M{"pid": int64(s.PID), "id": s.ID, "name": s.Name}
	if s.PID == 0 {
		if row["of"] = s.Of; slices.ContainsFunc(util.Maps(r.State["still_running"]), func(known M) bool { return known["name"] == s.Name }) {
			return
		}
	}
	r.State["still_running"] = append(util.List(r.State["still_running"]), row)
	if s.PID == 0 { // a container: util.EndCommand
		r.cut = append(r.cut, s.Name)
		r.Log(fmt.Sprintf("[%s] a command was stopped, but this may still run: %s. End it yourself", r.RunID, s.Name))
		if td := util.Map(r.State["teardown"]); td != nil { // a stop that cuts the cleanup writes no other record
			td["still_running"] = append(util.List(td["still_running"]), s.Name)
			if td["status"] == "ok" { // a check that ran again after it
				td["status"] = "failed"
			}
		}
		_ = r.save() // a second Ctrl-C may not come back from here
		return
	}
	r.Log(fmt.Sprintf("[%s] a command was stopped, but ajx could not end this process of it: %s. End it yourself", r.RunID, s.Name))
}

// strays names those of them that run now, and forgets the others. Nobody can ask about the
// container of a `docker run`, nor about a command inside a container, and a cleanup that ended
// well says nothing about them: only the person does (--cleaned-by-hand), or docker where it
// can tell. Of docker compose it can: what it never showed is forgotten when an earlier cleanup named it.
func (r *Run) strays() []any {
	if r.told == nil && util.Get(r.State, "teardown", "status") == "unfinished" { // cut itself: this one tells it
		r.told = []string{""}
	} else if r.told == nil {
		r.told = slices.DeleteFunc(util.Strings(util.Get(r.State, "teardown", "still_running")), func(name string) bool { return slices.Contains(r.cut, name) })
		r.told = append(r.told, "")
	}
	kept, names := []any{}, []any{}
	var list []string
	var asked, answered bool
	for _, s := range util.Maps(r.State["still_running"]) {
		name, of := util.S(s["name"]), util.S(s["of"])
		runs := util.Stray{PID: util.Int(s["pid"], 0), ID: util.S(s["id"])}.Runs()
		if util.Int(s["pid"], 0) == 0 {
			open := of == "" || strings.HasPrefix(of, "exec")
			if of != "" && of != "exec " && of != "looks" { // docker can be asked. Only what it showed once can be gone: else it is elsewhere
				if !asked {
					list, answered = r.dockerList()
					asked = true
				}
				seen := util.S(s["seen"])
				there := r.inDocker(list, of, seen)
				if answered && there == "" && seen != "" {
					r.gone = append(r.gone, name)
					continue
				}
				if there != "" {
					s["seen"] = there
				}
				open = open || there != "" || !answered
			}
			runs = !slices.Contains(r.told, name) || open
			if r.cleanedByHand { // what this very call cut, the person does not know yet
				runs = slices.Contains(r.cut, name)
			}
		}
		if runs {
			kept, names = append(kept, s), append(names, name)
		}
	}
	delete(r.State, "still_running")
	if len(kept) > 0 {
		r.State["still_running"] = kept
	}
	return names
}

// noteTrialFiles keeps how the files of the trial folder were at one moment, for `ajx compare`; nil: not known.
func (r *Run) noteTrialFiles(when string, files M) {
	notes := util.Copy(util.MapOr(r.State["trial_files"]))
	if delete(notes, when); files != nil {
		notes[when] = files
	}
	r.State["trial_files"] = notes
}

func (r *Run) stageVerify() (err error) {
	defer func() {
		// Without a teardown, what a server writes as it ends belongs to this stage. An interruption runs it itself.
		if err == nil && !util.Contains(r.wanted, "teardown") || r.skip("teardown") {
			r.stopCheckLeftovers()
		}
	}()
	r.openArchived()
	defer func() { r.closeArchived(err != nil || r.interrupted()) }()
	if place := r.firstPlace; r.savedApart() && !exists(util.S(r.archived()["workspace"])) {
		r.firstPlace = "" // with the saved files gone, a folder there can serve a cleanup, but proves nothing about the work
		defer func() { r.firstPlace = place }()
	}
	ctx := r.Ctx()
	ctx.LeftRunning = func(left *util.Leftover) { r.checkLeftovers = append(r.checkLeftovers, left) }
	first, refusal := r.checkAgain()
	if refusal != "" {
		return runtimeErr("%s", refusal)
	}
	if verify, _ := r.readMap("verify.json"); util.Truthy(verify["outcome"]) && isFile(filepath.Join(r.RunDir, "run.json")) && r.pages != nil {
		r.pages() // from here on no page shows the older verdict, also when these checks are cut
	}
	if err := r.neverInReports(r.asksCommand(first) && exists(ctx.Workspace)); err != nil {
		return err
	}
	defer r.inFirstPlace()()
	ctx.CheckEnv = util.MergeEnv(ctx.CheckEnv, map[string]string{util.CheckMark: util.S(r.State["run_token"])})
	if r.olderCompose() && r.State["own_compose_worker"] != true { // what the worker of an older ajx started has the other name
		delete(ctx.CheckEnv, spec.ComposeName)
	}
	r.checksRan = true
	defer r.guardDocker(ctx, "verify")()
	if mr := r.managed(); r.EnvironmentProfile != nil && mr != nil {
		// The worker was there, and git would start what it left in its repository.
		ctx.Git = util.NewGitRules(ctx.Context(), mr.HostEnv(ctx, ctx.CheckEnv, ctx.CommandsUnset()), ctx.Workspace,
			util.S(util.Get(r.Spec, "task", "fixture_dir")))
	}
	r.missesWorld(ctx)
	if pairs := util.List(r.State["link_copies"]); len(pairs) > 0 && r.State["link_copies_before"] != nil && r.State["link_copies_note"] == nil && exists(ctx.Workspace) {
		// Once, before the first check: a check can change files, and the reports leave some out.
		began, _ := util.ParseTS(util.S(r.execState()["started_at"]))
		r.State["link_copies_note"] = spec.LinkCopiesNote(util.MapOr(r.State["link_copies_before"]), spec.LinkCopiesDiffer(ctx.Workspace, pairs, began))
		if err := r.save(); err != nil {
			return err
		}
	}
	gitSaid, logEnds := gitLog(ctx.CheckEnv)
	defer logEnds()
	results := []M{}
	read, settledOne := spec.CheckInputs(r.Spec).TrialFiles(), false
	started := util.Now()
	unknown := util.S(util.Get(r.State, "execute", "runner_problem")) // no end of the worker: nothing to judge
	if unknown == "" {
		unknown = spec.LeadsBack(r.Spec, ctx.Workspace, "check")
	}
	waits := sync.OnceValue(func() string { return r.checksWait(ctx) }) // one look before the first: a check can change files
	delete(r.State, "checks_wait")
	for i, check := range util.Maps(r.Spec["verify"]) {
		settled := len(first) > 0 && !noVerdict(first[i])
		settledOne = settledOne || settled
		if settled && !util.Truthy(first[i]["left_running"]) {
			results = append(results, first[i]) // it judged the world the worker left; that is gone
			continue
		}
		plug, err := plugin.NewCheck(util.S(check["type"]))
		if err != nil {
			return err // Python: plugins.get raises outside the check's own error handling
		}
		definition := util.MapOr(spec.DatesAsText(check)) // as in TaskInputs, and before the check could change it
		name := definition["name"]
		delete(definition, "name")
		changed, cleaned := r.worldChanged() // before it is asked: its own time limit can end the rest
		var res M
		var before map[int]util.PortServer
		var own map[int]int
		asked := false
		servers := len(r.checkLeftovers)
		removed := unknown == "" && util.Truthy(r.execState()["removed_workspace"])
		if unknown != "" {
			res = M{"passed": false, "not_made": true, "detail": "could not check: " + unknown}
		} else if removed {
			res = M{"passed": false, "detail": "not run: the worker removed its workspace"}
		} else if r.needsReleased(check) {
			res = M{"passed": false, "not_made": true, "detail": "could not check: the attempt's environment is released"}
		} else if why := ""; spec.CheckReaches(r.Spec, r.Cell, ctx.Workspace, check) && func() bool { why = waits(); return why != "" }() {
			res = M{"passed": false, "not_made": true, "detail": "could not check: " + why}
			r.Log(fmt.Sprintf("[%s] could not check %s: %s", r.RunID, PyRepr(check["name"]), why))
		} else {
			if err := r.filesGone(ctx, nothingToCheck); err != nil {
				return err
			}
			before, asked = r.ports(check), true
			own = spec.OwnServersBefore(r.Spec, check, r.Cell)
			gitSaid()
			res, err = r.runCheck(plug, check, ctx)
			r.oursBack()
			if util.Interrupted(err) || r.interrupted() {
				return util.ErrInterrupted
			}
			unstarted := res["exit_code"] == nil && !util.Truthy(res["timed_out"])
			if !util.Truthy(res["passed"]) && (unstarted || r.swept(ctx.Workspace)) {
				if err := r.filesGone(ctx, nothingToCheck); err != nil { // they went before it could start, or while it ran
					return err
				}
			}
		}
		if r.interrupted() {
			return util.ErrInterrupted
		}
		if err != nil {
			res = M{"passed": false, "detail": "check crashed: " + pyErrString(err)}
		}
		if asked && res != nil {
			res = r.foundGiven(check, res)
		}
		if res == nil {
			res = M{}
		}
		note := ""
		if asked {
			r.afterDocker()
			said := r.judge(check, res, before, ctx)
			notes := []string{said, spec.OwnServerNote(r.Spec, check, r.Cell, res, own, said), util.S(r.State["link_copies_note"]), r.besideNote(), r.gitNote(check, res, gitSaid())}
			note = strings.Join(slices.DeleteFunc(notes, func(text string) bool { return text == "" }), "; ")
		}
		if r.interrupted() {
			return util.ErrInterrupted
		}
		if settled { // asked only for the server it starts, which a later check may need
			results = append(results, first[i])
			continue
		}
		if len(r.checkLeftovers) > servers {
			res["left_running"] = true
		}
		if why := r.couldNotCheck(check, res, ctx); why != "" && !util.Truthy(res["not_made"]) {
			res["passed"], res["not_made"], res["detail"] = false, true, "could not check: "+why
			r.Log(fmt.Sprintf("[%s] could not check %s: %s", r.RunID, PyRepr(check["name"]), why))
		}
		if missing := spec.ProgramMissing(check, res); asked && missing != "" && !util.Truthy(res["not_made"]) {
			res["detail"], res["no_program"] = util.S(res["detail"])+"; "+missing, missing
			r.Log(fmt.Sprintf("[%s] check %s: %s", r.RunID, util.Str(check["name"]), util.HideAll(missing)))
		}
		if note != "" && !util.Truthy(res["not_made"]) {
			res["detail"], res["note"] = util.S(res["detail"])+"; "+note, note
			r.Log(fmt.Sprintf("[%s] check %s: %s", r.RunID, util.Str(check["name"]), note))
		}
		// A check that could not authenticate says nothing about the agent's work, pass or fail
		// (`! aws ... | grep -q i-` passes when aws has no credentials). stdout is often the
		// product's own output (a 401 page, CloudTrail records, lint codes): it counts only
		// where the command sends its errors there.
		var errs []string
		if !util.Truthy(check["allow_auth_errors"]) {
			errs = envcheck.CheckAuthErrors(check, res)
		}
		if asked && !util.Truthy(res["passed"]) && !util.Truthy(res["not_made"]) && len(errs) == 0 {
			if keys := r.keysMissing(ctx, check); len(keys) > 0 {
				names := strings.Join(keys, ", ")
				way := names + " is missing. Set it, then `ajx run <trial> --runs " + r.RunID + " --stages verify,render`"
				if len(util.List(r.Spec["teardown"])) > 0 && (len(r.wanted) == 0 || util.Contains(r.wanted, "teardown")) {
					way = "The cleanup comes next, so this check cannot be asked again: for a verdict make a new attempt"
				} else {
					r.State["checks_wait"] = way
				}
				res["not_made"], res["detail"] = true, fmt.Sprintf("could not check: %s was missing, and the attempt began with it (%s). %s", names, util.Str(res["detail"]), way)
				r.Log(fmt.Sprintf("[%s] check %s: %s", r.RunID, util.Str(check["name"]), util.S(res["detail"])))
			}
		}
		if changed && !removed && len(errs) == 0 && answersForNothing(check, res, cleaned) {
			said := "failed"
			if util.Truthy(res["passed"]) {
				said = "passed"
			}
			res["passed"], res["not_made"] = false, true
			res["detail"] = "could not check: before it was asked, what the worker or its setup left had been ended or cleaned up (by ajx, or by a restart), " +
				"so it means nothing that it " + said + " (" + util.Str(res["detail"]) + ")"
		}
		if asked && !util.Truthy(res["not_made"]) && len(errs) == 0 && (!util.Truthy(res["passed"]) && r.dockerDoubt(check, ctx) ||
			answersForNothing(check, res, false) && r.keepsGoneFolder(check, ctx)) {
			said := "failed"
			if util.Truthy(res["passed"]) {
				said = "passed"
			}
			res["detail"] = "could not check: it was asked after the files went into the reports, and a container can miss them there, so it means nothing that it " + said + " (" + util.Str(res["detail"]) + ")"
			res["passed"], res["not_made"] = false, true
		}
		if asked {
			errs = r.keepBack(res, errs)
		}
		rec := M{"type": check["type"], "scope": check["scope"]}
		for k, v := range res {
			rec[k] = util.HideAll(v)
		}
		rec["name"], rec["definition"] = name, definition
		delete(rec, util.AuthSeen)
		if len(errs) > 0 {
			rec["auth_errors"] = anyList(errs)
		}
		results = append(results, rec)
	}
	if !settledOne { // else the note of those that judged first stays
		r.noteTrialFiles("before_checks", read)
	}
	r.noteTrialFiles("after_checks", spec.CheckInputs(r.Spec).TrialFiles())
	passed := 0
	withAuthErrors, notMade, notes, noProgram := []any{}, []any{}, []any{}, []any{}
	for _, rec := range results {
		if util.Truthy(rec["passed"]) {
			passed++
		}
		if util.Truthy(rec["auth_errors"]) {
			withAuthErrors = append(withAuthErrors, rec["name"])
		}
		if util.Truthy(rec["not_made"]) {
			notMade = append(notMade, rec["name"])
		}
		if util.Truthy(rec["no_program"]) {
			noProgram = append(noProgram, rec["name"])
			notes = append(notes, fmt.Sprintf("%s: %s", util.Str(rec["name"]), util.S(rec["no_program"])))
		}
		if util.Truthy(rec["note"]) {
			notes = append(notes, fmt.Sprintf("%s: %s", util.Str(rec["name"]), util.S(rec["note"])))
		}
	}
	total := len(results)
	outcome := "failed"
	switch {
	case total == 0 || len(notMade) > 0 && passed+len(notMade) == total:
		outcome = "not_run" // no check failed, and not every one could be made
	case passed == total:
		outcome = "succeeded"
	case passed > 0:
		outcome = "partial"
	}
	return r.writeJSON("verify.json", M{
		"window": M{"start": started, "end": util.Now()}, "passed": int64(passed), "total": int64(total),
		"outcome":                 envcheck.CheckedOutcome(outcome, r.State),
		"worker_problem":          util.Or(envcheck.WorkerProblem(r.State), nil),
		"note":                    "ajx reporter verification, run after the task agent stopped; not part of the task",
		"checks_with_auth_errors": withAuthErrors, "checks_not_made": notMade, "check_notes": notes, "checks_without_program": noProgram,
		"checks": mapsList(results)})
}

// runCheck runs a check plugin, turning a panic into a crash record (Python
// catches every exception a check raises).
func (r *Run) runCheck(plug plugin.Check, check M, ctx *plugin.Ctx) (res M, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = runtimeErr("%v", p)
		}
	}()
	spec.NoteWorkspace(ctx.Spec, ctx.Workspace)
	r.addGiven()
	return plug.Run(check, ctx)
}

// teardownSettled: every [[teardown]] command the trial has now ran and passed,
// and the environment it ran in is released (such an attempt is prepared only
// once). It cannot be repeated, and trying would turn a confirmed cleanup into
// a failed one. A command added or changed since is not settled; host commands
// can be repeated.
func (r *Run) teardownSettled() bool {
	if r.EnvironmentProfile == nil || util.S(util.Get(r.State, "teardown", "status")) != "ok" ||
		!cleanupConfirmed(r.State) || util.WorkerMayRun(r.State) {
		return false
	}
	if util.Truthy(util.Get(r.State, "teardown", "by_hand")) {
		return true
	}
	saved, err := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	ran, commands := util.Maps(saved), util.Maps(r.Spec["teardown"])
	if err != nil {
		return false
	}
	inside := len(commands) == 0
	for _, cmd := range commands { // the record can also hold commands that the trial no longer has
		found := false
		for _, rec := range ran {
			if spec.AsToday(r.Spec, rec["cmd"]) != cmd["run"] || rec["location"] != cmd["location"] {
				continue
			}
			found = true
			if !util.Truthy(cmd["allow_auth_errors"]) &&
				(util.Truthy(rec["allowed_auth_errors"]) || len(util.AuthErrorsOf(rec, "stdout", "stderr")) > 0) {
				return false
			}
		}
		if !found {
			return false
		}
		inside = inside || util.S(cmd["location"]) == "environment"
	}
	return inside
}

// owedTeardown compares a cleanup that is not confirmed with the commands the
// trial names now. The attempt's own commands, as recorded when it was made,
// count: owed are those that did not end well yet and that the trial no longer
// has. carry is what teardown.json holds about its commands that do not run now.
func (r *Run) owedTeardown(now []M) (carry []M, owed []string) {
	carry = []M{}
	status := util.S(util.Get(r.State, "teardown", "status"))
	if status == "ok" || status == "" && r.done("teardown") || r.ownCleanupDone() {
		return carry, nil
	}
	key := func(run, location any) string {
		run = spec.AsToday(r.Spec, run)
		if r.EnvironmentProfile == nil { // every command runs on this machine, whatever it says
			return util.S(run)
		}
		return util.S(run) + "\x00" + util.S(location)
	}
	// What ended well beside a stopped command that still ran proves nothing: that one could go on making things.
	unsure := util.Truthy(util.Get(r.State, "teardown", "still_running")) || util.Truthy(r.State["still_running"])
	owes := util.Strings(util.Get(r.State, "teardown", "owed"))
	runs := map[string]bool{}
	for _, cmd := range now {
		runs[key(cmd["run"], cmd["location"])] = true
	}
	saved, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	records := util.Maps(saved)
	plan := util.ReadMap(filepath.Join(filepath.Dir(filepath.Dir(r.RunDir)), "matrix-plan.json"))
	wrote := util.Maps(util.Get(plan, "task_inputs", "teardown"))
	if _, known := plan["task_inputs"]; !known { // an older ajx made the attempt
		for _, rec := range records {
			wrote = append(wrote, M{"run": rec["cmd"], "location": rec["location"]})
		}
	}
	for _, cmd := range wrote {
		k := key(cmd["run"], cmd["location"])
		if runs[k] {
			continue
		}
		runs[k] = true // the same command twice counts once
		well := false
		for _, rec := range slices.Backward(records) {
			if key(rec["cmd"], rec["location"]) == k {
				carry = append(carry, rec)
				well = !unsure && !slices.Contains(owes, util.S(cmd["run"])) && exitZero(rec) && !util.Truthy(rec["timed_out"]) && !util.Truthy(rec["auth_errors"])
				break
			}
		}
		if !well {
			owed = append(owed, util.S(cmd["run"]))
			r.owedInside = r.owedInside || util.S(cmd["location"]) == "environment"
		}
	}
	return carry, owed
}

// endedWellOnce are the commands that ended well at some run of this cleanup: a removal that is repeated can fail
// because it had worked.
func (r *Run) endedWellOnce() []string {
	before := util.MapOr(r.State["teardown"])
	if before["status"] == "ok" { // the next one is about something else
		return nil
	}
	saved, _ := ReadJSON(filepath.Join(r.RunDir, "teardown.json"), nil)
	began := spec.PreparedAt(r.State)
	var well, bad []string
	for _, rec := range util.Maps(saved) {
		if util.S(rec["started_at"]) < began {
			continue // of an earlier prepare: a preflight has made something since
		}
		if run := util.S(spec.AsToday(r.Spec, rec["cmd"])); exitZero(rec) && !util.Truthy(rec["timed_out"]) && !util.Truthy(rec["auth_errors"]) {
			well = append(well, run)
		} else {
			bad = append(bad, run)
		}
	}
	well = append(slices.DeleteFunc(well, func(run string) bool { return slices.Contains(bad, run) }), util.Strings(before["ended_well"])...)
	slices.Sort(well)
	return slices.Compact(well)
}

// notEndedWell are the commands of a cleanup that never ended well, or never ran.
func (r *Run) notEndedWell(now []M, owed []string) []any {
	if r.nothingStarted() {
		return []any{}
	}
	before, well := util.MapOr(r.State["teardown"]), r.endedWellOnce()
	open := append(util.Strings(before["not_run"]), owed...)
	byHand := util.Strings(before["by_hand_for"])
	for _, cmd := range now {
		run := util.S(cmd["run"])
		if before["status"] != "ok" && !slices.Contains(well, run) || before["status"] == "ok" && !slices.Contains(byHand, run) && !r.allRan([]M{cmd}) {
			open = append(open, run)
		}
	}
	slices.Sort(open)
	return anyList(slices.Compact(open))
}

// ownCleanupDone: the attempt's own commands had ended well once, or the person
// said so. What later runs of other commands do is told, but nothing is owed.
func (r *Run) ownCleanupDone() bool {
	state := util.MapOr(r.State["teardown"])
	return state["status"] == "ok" || util.Truthy(state["own_done"])
}

func runsOf(commands []M) []any {
	runs := []any{}
	for _, cmd := range commands {
		runs = append(runs, cmd["run"])
	}
	return runs
}

// nothingStarted: no command of the trial was started, so a cleanup has nothing to do.
func (r *Run) nothingStarted() bool {
	return len(util.Maps(r.Spec["teardown"])) > 0 && r.State["commands_started"] == false && r.Status("prepare") == "error" &&
		!r.setupStarted() && !exists(filepath.Join(r.RunDir, "preflight.json")) // by an older ajx since
}

// asksAgain: what runs in the workspace now ends what the person said of it (see protect).
func (r *Run) asksAgain(workspace string) {
	delete(r.State, "teardown_may_run")
	delete(r.State, "files_right")
	spec.AsksAgain(workspace)
}

// salt is what the marks of setup-left.json are made with, and a sign of the key: the folder is shared, and a weak password could be
// guessed from a mark.
func (r *Run) salt(create bool) (salt, sign string) {
	token := util.S(r.State["run_token"])
	key := util.OrStr(r.settingsKey, spec.SettingsKey(spec.Resolve(util.S(r.Spec["path"])), create))
	if create { // the marks of this process are read with their key, also when its file goes meanwhile
		r.settingsKey = key
	}
	if key != "" {
		sign = spec.KeyedDigest(key, "key")
		givenElsewhere.Lock()
		givenElsewhere.keys[sign] = key
		givenElsewhere.Unlock()
		return spec.KeyedDigest(key, token), sign
	}
	return token, ""
}

// leftSalt is the salt to read setup-left.json with. Notes made without a key stay readable when there is one now.
func (r *Run) leftSalt() (salt, sign string) {
	if r.notesLeft()["key"] == "" {
		return util.S(r.State["run_token"]), ""
	}
	return r.salt(false)
}

func (r *Run) noteLeft(left *spec.Left) error {
	record := left.Record()
	_, record["key"] = r.salt(true)
	r.left = record
	return r.writeJSON("setup-left.json", record)
}

// protect is why no [[teardown]] command may run, "" when they may. It works on whatever the workspace leads to. That is as the trial
// wants it only when every [[setup]] ended well and what they left there is there still. ajx runs no [[setup]] in a cleanup.
func (r *Run) protect(ctx *plugin.Ctx) string {
	setups, left := util.MapOr(r.State["setups"]), r.notesLeft()
	if spec.StaysAsItIs(ctx.Workspace) {
		r.State["teardown_may_run"] = true // its own commands can write in the folder
	}
	if r.lookOwed != nil { // a stop came after this [[setup]] had ended well. Only this process knows: until a later one, the workspace can change
		look := r.lookOwed.After()
		r.lookOwed, setups["ended"] = nil, r.lookAt
		if r.lookAt == util.Int(setups["of"], 0) && r.noteLeft(look) == nil {
			left = util.ReadMap(filepath.Join(r.RunDir, "setup-left.json"))
		}
	}
	waits := r.checkWaits()
	if r.State["teardown_may_run"] == true || !waits && spec.OnlyItsOwn(r.Spec, r.Cell, ctx.Workspace) {
		return ""
	}
	touch := "`" + spec.Stays + " " + util.ShellQuote(ctx.Workspace) + "`"
	look := fmt.Sprintf("Look what the cleanup would reach from %s. If that is only the attempt's own, type %s", ctx.Workspace, touch)
	salt, key := r.leftSalt()
	ended, of := util.Int(setups["ended"], 0), util.Int(setups["of"], 0)
	switch {
	case ended < of:
		r.heldBack = M{"why": fmt.Sprintf("[[setup]] %d of %d did not end well, so the workspace can still lead to your own databases or servers", ended+1, of), "step": look}
	case spec.HasNotes(left) && left["key"] == key:
		told, err := util.While(r.goctx, func() []string {
			return spec.Changed(left, ctx.Workspace, util.S(util.Get(r.Spec, "task", "fixture_dir")), ctx.RunToken, salt)
		})
		fixture := util.S(util.Get(r.Spec, "task", "fixture_dir"))
		if err == nil && len(told) == 0 && util.Truthy(r.State["interruption_cleanup"]) && !util.Truthy(r.execState()["started_at"]) && fixture != "" && spec.StillOwn(util.MapOr(left["files"]), ctx.Workspace, fixture) {
			r.heldBack = M{"why": "the worker never started, and ajx sees no [[setup]] that leads away from your project's own settings, so the cleanup can work on what they lead to", "step": look}
			break
		}
		if err != nil || len(told) == 0 { // a stop: the caller sees it, and starts nothing
			return ""
		}
		since, step := r.sinceSetup(told, ctx)
		r.heldBack = M{"why": since + ", so the workspace can lead to your own databases or servers now", "step": step,
			"or": "If the change is right and the cleanup may use the workspace as it is, type " + touch + " in place of the first step"}
		if waits {
			r.heldBack = M{"why": util.S(r.heldBack["why"]) + ", and a check waits for that too", "step": r.lookFirst(step, ctx)}
		}
	case len(setups) > 0 && of == 0 && r.Status("execute") == "": // it ended before the worker
		return ""
	case r.State["files_right"] == true: // the notes cannot be compared, and the person looked
		return ""
	default:
		r.heldBack = M{"why": "ajx has no notes of how the [[setup]] commands left the workspace (an older ajx made this attempt, or they are lost), so it can lead to your own databases or servers", "step": look}
	}
	return "ajx did not run this command: " + util.S(r.heldBack["why"]) + ". " + util.S(r.heldBack["step"])
}

// checkWaits: a check of this attempt waits for the person. Who then asks for the cleanup alone gave its verdict up.
func (r *Run) checkWaits() bool {
	return util.Truthy(r.State["checks_wait"]) && util.Contains(r.wanted, "verify")
}

// noCheckWaits: no waiting check can be made any more, so nothing may name the way to it.
func (r *Run) noCheckWaits() {
	if util.Truthy(r.State["checks_wait"]) && r.State["workspace_waits"] != nil {
		r.State["workspace_waits"] = anyList(slices.DeleteFunc(util.Strings(r.State["workspace_waits"]), func(stage string) bool { return stage == "verify" }))
	}
	delete(r.State, "checks_wait")
}

func (r *Run) notesLeft() M {
	if r.left != nil { // this process wrote it
		return r.left
	}
	return util.ReadMap(filepath.Join(r.RunDir, "setup-left.json"))
}

// sinceSetup are the words for what Changed told, and the first way on.
func (r *Run) sinceSetup(told []string, ctx *plugin.Ctx) (since, step string) {
	if len(told) > 3 {
		told = append(told[:3], fmt.Sprintf("%d more files differ", len(told)-3))
	}
	since, step = "since the last [[setup]], ", "Put back what the [[setup]] commands had there, in "
	if util.Int(util.Get(r.State, "setups", "of"), 0) == 0 {
		since, step = "since the start, ", "Take out what was put there again, in "
	}
	return since + strings.Join(told, "; "), step + ctx.Workspace
}

// checksWait is why a check that can reach more than the attempt's own is not started, "" when it is: the workspace is not as the
// [[setup]] commands left it, so it can lead to the person's own. Without whole notes (an older ajx) the checks are asked as ever.
func (r *Run) checksWait(ctx *plugin.Ctx) string {
	delete(r.State, "checks_wait")
	if spec.StaysAsItIs(ctx.Workspace) {
		r.State["teardown_may_run"] = true
	}
	left := r.notesLeft()
	salt, key := r.leftSalt()
	if r.State["teardown_may_run"] == true || !spec.HasNotes(left) || left["key"] != key && (r.State["files_right"] == true || !util.Truthy(left["key"])) {
		return ""
	}
	stages := "verify,render"
	if len(util.Maps(r.Spec["teardown"])) > 0 {
		stages = cleanupStages(M{"checks_wait": true, "environment": r.State["environment"]})
	}
	again := fmt.Sprintf(", then `ajx run <trial> --runs %s --stages %s`", r.RunID, stages)
	if left["key"] != key {
		r.State["checks_wait"] = keyLost + "changed in " + ctx.Workspace + ", so this check could reach your own databases or servers. Look where it leads. If that is only the attempt's own, type `" +
			spec.Stays + " " + util.ShellQuote(ctx.Workspace) + "`" + again
		return util.S(r.State["checks_wait"])
	}
	told, err := util.While(r.goctx, func() []string {
		return spec.Changed(left, ctx.Workspace, util.S(util.Get(r.Spec, "task", "fixture_dir")), ctx.RunToken, salt)
	})
	if err != nil || len(told) == 0 {
		return ""
	}
	since, step := r.sinceSetup(told, ctx)
	said := since + ", so this check could reach your own databases or servers. " + r.lookFirst(step, ctx) + again
	r.State["checks_wait"] = said
	return said
}

// lookFirst: while a check waits, who puts the setup's text back in right work makes it wrong.
func (r *Run) lookFirst(step string, ctx *plugin.Ctx) string {
	return fmt.Sprintf("Look at that change. Either type `%s %s` (it is the worker's right work and leads to nothing of yours), or %s%s",
		spec.Stays, util.ShellQuote(ctx.Workspace), strings.ToLower(step[:1]), step[1:])
}

// othersStack is why no [[teardown]] command of an owed cleanup may run, "" when they may: docker has something
// that they name and that this attempt may not have made. The person can have started it since. The script before docker
// holds that too (lookAtDocker), but it does not see `sudo docker` or a full path: there only these words tell.
func (r *Run) othersStack(ctx *plugin.Ctx) string {
	if r.beganHere && !r.dockerGap && (r.preparedHere || r.dockerKnown != nil || !r.usesDocker()) || !spec.StartsHere(r.Spec, r.Cell) {
		return ""
	}
	began := util.S(util.Get(r.State, "stages", "prepare", "started_at"))
	for _, cut := range util.List(r.State["cut"]) { // a kill in the preparation leaves its start only here
		if cut := util.List(cut); began == "" && len(cut) > 0 {
			began = util.S(cut[0])
		}
	}
	since, _ := util.ParseTS(began)
	found, silent := spec.NotTheAttempts(r.Spec, r.Cell, ctx.Workspace, since)
	var what, remove []string
	for _, f := range found {
		what, remove = append(what, f.What+" ("+f.File+")"), append(remove, "`"+f.Remove+"`")
	}
	held := r.heldDocker("silent")
	if !silent && len(found) == 0 {
		return ""
	} else if !silent {
		held = r.heldDocker("")
		held["why"], held["or"] = "docker has what this attempt may not have made, and the cleanup can delete it: "+strings.Join(what, ", "), "remove it with "+strings.Join(remove, " and ")
	}
	r.heldBack = held
	return "ajx did not run this command: " + util.S(held["why"]) + ". " + util.S(held["step"])
}

func (r *Run) stageTeardown() error {
	defer r.stopCheckLeftovers() // also when it is cut: the archive moves the workspace next
	r.openArchived()
	defer r.closeArchived(false)
	if r.teardownSettled() {
		r.Log(fmt.Sprintf("[%s] teardown is confirmed and its environment is released; nothing is repeated", r.RunID))
		return nil
	}
	teardown := util.Maps(r.Spec["teardown"])
	if !r.cleanedByHand {
		if asked, err := r.askedAgain(teardown); asked {
			return err
		}
		if r.firstPlace == "" && (r.savedApart() || r.inProject() != "") && r.confirmed() {
			r.Log(fmt.Sprintf("[%s] teardown is confirmed: no command ran again", r.RunID))
			return nil
		}
		if err := r.neverInReports(r.cleansWithCommand()); err != nil {
			return err
		}
		defer r.inFirstPlace()()
		if r.olderCompose() && r.trialSays(saysCompose, "teardown") {
			r.Log(fmt.Sprintf("[%s] WARNING an older ajx began this attempt without a docker compose project of its own. This cleanup uses its own, so what "+
				"was made can be left under the name that your files or your shell give: look with `docker compose ls -a` and `docker volume ls`", r.RunID))
		}
	}
	results, owed := r.owedTeardown(teardown)
	before := util.OrStr(util.S(util.Get(r.State, "teardown", "status")), "skipped")
	known := util.S(util.Get(r.State, "teardown", "left_behind"))
	ownDone := r.ownCleanupDone()
	again := func() string {
		return render.CleanupWay(r.State, "ajx run <trial> --runs "+r.RunID+" --stages "+cleanupStages(r.State))
	}
	if r.cleanedByHand {
		open := r.notEndedWell(teardown, owed)
		if !isTerminal(r.Status("execute")) && r.done("prepare") && r.inProject() == "" { // there no worker starts any more
			return runtimeErr("the worker of this attempt has not run yet, so there is nothing to confirm")
		}
		if err := r.ensureWorkerStopped(); err != nil {
			return err
		}
		if left := r.strays(); len(left) > 0 {
			rec := util.MapOr(r.State["teardown"])
			if status := util.S(rec["status"]); status == "" || status == "ok" || status == "skipped" {
				if len(teardown) == 0 || status == "ok" {
					status = "failed"
				} else {
					status = "skipped" // its commands never ran
				}
				rec = M{"status": status, "commands": int64(0), "failed": []any{}, "auth_errors": []any{}}
			}
			rec["still_running"], r.State["teardown"] = left, rec
			r.Log(fmt.Sprintf("[%s] cleanup is not confirmed: %s may still run, of a command that ajx stopped, and can still make things. "+
				"End it, look again at what it made, then repeat this", r.RunID, strings.Join(util.Strings(left), ", ")))
			return r.save()
		}
		r.State["teardown"] = M{"status": "ok", "commands": int64(0), "failed": []any{}, "auth_errors": []any{}, "by_hand": util.Now(), "by_hand_for": runsOf(teardown)}
		r.noCheckWaits()
		delete(r.State, "older_shell")
		r.Log(fmt.Sprintf("[%s] cleanup is confirmed by hand (--cleaned-by-hand): no command ran", r.RunID))
		if len(open) > 0 {
			util.Map(r.State["teardown"])["not_run"] = open
			r.Log(fmt.Sprintf("[%s] %s", r.RunID, envcheck.NotRun(util.Map(r.State["teardown"]))))
		}
		return r.save()
	}
	if r.nothingStarted() {
		r.State["teardown"] = M{"status": "ok", "commands": int64(0), "failed": []any{}, "auth_errors": []any{}}
		r.Log(fmt.Sprintf("[%s] no command of this attempt was started, so there is nothing to clean up: no [[teardown]] command ran", r.RunID))
		return r.save()
	}
	beside := r.strays() // the stopped commands that run beside this cleanup
	note := func() {
		if len(owed) > 0 {
			util.MapOr(r.State["teardown"])["owed"] = anyList(owed)
		}
		if ownDone && util.Get(r.State, "teardown", "status") != "ok" {
			util.MapOr(r.State["teardown"])["own_done"] = true
		}
	}
	if len(teardown) > 0 {
		well := r.endedWellOnce()
		if r.State["teardown"] == nil || r.State["cleanup_ran"] == nil && !exists(filepath.Join(r.RunDir, "teardown.json")) {
			r.State["cleanup_ran"] = false // the first cleanup of this prepare
		}
		// Until every command has finished, the cleanup is unfinished. A stop that cuts it
		// (a second Ctrl-C, a signal) leaves this record, so nothing reads it as confirmed:
		// a rerun does not repeat a cleanup that a signal interrupted. (After a kill of ajx
		// the stage is still "running", and a rerun does repeat it.)
		r.State["teardown"] = M{"status": "unfinished", "commands": int64(0), "failed": []any{}, "auth_errors": []any{}}
		if len(beside) > 0 {
			util.Map(r.State["teardown"])["still_running"] = slices.Clone(beside)
		}
		if len(well) > 0 {
			util.Map(r.State["teardown"])["ended_well"] = anyList(well)
		}
		note()
		if !exists(filepath.Join(r.RunDir, "teardown.json")) { // the notices link to it
			if err := r.writeJSON("teardown.json", mapsList(results)); err != nil {
				return r.teardownNotRun(err)
			}
		}
		if err := r.save(); err != nil {
			return r.teardownNotRun(err)
		}
	}
	rerun := "does not repeat"
	if r.setupStarted() && !r.done("prepare") {
		rerun = "repeats"
	}
	cut := func(err error) error {
		if len(teardown) > 0 && util.Interrupted(err) {
			if r.teardownRunsInContainer() {
				r.Log(fmt.Sprintf("[%s] teardown unfinished: it was interrupted. ajx now removes its container, so the "+
					"commands that ran in it cannot be repeated; resources the task created outside the container "+
					"may still exist: see teardown.json", r.RunID))
				return err
			}
			r.Log(fmt.Sprintf("[%s] teardown unfinished: it was interrupted and a rerun %s it; "+
				"resources the task created may still exist%s", r.RunID, rerun, render.Follows("; finish it with ", again())))
		}
		return err
	}
	if err := r.ensureWorkerStopped(); err != nil {
		var recovery *ProcessRecoveryError
		if !errors.As(err, &recovery) {
			_ = r.teardownNotRun(err)
		}
		return cut(err)
	}
	if len(util.List(r.State["still_running"])) > len(beside) { // told just now by a repair: docker is asked before the commands too
		r.strays()
	}
	if len(teardown) > 0 {
		_ = r.signInHeld() // before these commands: what they change is no agent's doing
		defer r.trialCommands()()
	}
	ctx := r.Ctx()
	unrun := "" // why a command did not run after a stop: Docker gave no answer
	ran := exists(ctx.Workspace)
	if r.lost(ctx.Workspace) && ran {
		r.State["files_gone"] = "for good" // what is in the folder from now on is not the worker's
	}
	why := "" // the cleanup that belongs to a run goes on as ever: nobody is there to ask
	if ran && len(teardown) > 0 && CleanupOnly(r.wanted) {
		why = spec.LeadsBack(r.Spec, ctx.Workspace, "teardown", util.S(util.Get(r.State, "paths", "workspace")))
	}
	if why != "" {
		return runtimeErr("%s; no [[teardown]] command was started, and what the task created may still exist. Set that right in %s, then "+
			"`ajx run <trial> --runs %s --stages %s`. Or remove yourself what was made, and add --cleaned-by-hand to that command",
			why, ctx.Workspace, r.RunID, cleanupStages(r.State))
	}
	if ran {
		// the record of an earlier attempt is replaced only once this one really starts
		if err := r.writeJSON("teardown.json", mapsList(results)); err != nil {
			return r.teardownNotRun(err)
		}
		stays := r.protect(ctx)
		if stays == "" && !r.interrupted() {
			stays = r.othersStack(ctx)
		}
		if err := r.checkInterrupt(); err != nil { // these looks take time in a big project
			return cut(err)
		}
		if stays == "" {
			defer r.guardDocker(ctx, "teardown")()
			if r.guardMissing != nil && r.State["teardown_may_run"] != true {
				r.heldBack = r.guardMissing
				stays = "ajx did not run this command: " + util.S(r.heldBack["why"]) + ". " + util.S(r.heldBack["step"])
			}
		}
		if stays == "" {
			if len(teardown) > 0 {
				r.noCheckWaits() // the cleanup begins: no check is asked after it, also when a later one is held
				r.State["cleanup_ran"] = true
			}
			if err := r.save(); err != nil {
				return r.teardownNotRun(err)
			}
		}
		for _, cmd := range teardown {
			var res M
			var err error
			why := stays
			if ctx.RunToken == "" && strings.Contains(util.S(cmd["run"]), envcheck.RunTokenVar) {
				why = "ajx did not run this command: the attempt has no run token on record, so it could only delete by a wrong tag"
			}
			if why != "" {
				at := util.Now()
				res = M{"cmd": cmd["run"], "exit_code": nil, "timed_out": false, "started_at": at, "stopped_at": at, "stdout": "",
					"stderr":   why,
					"location": cmd["location"]}
			} else if res, err = r.command(cmd, ctx, "environment"); err != nil {
				return cut(err)
			} else if names := r.guardHeld(); names != "" { // also when the command hid it
				if exitZero(res) {
					res["exit_code"] = 1
				}
				r.heldBack = r.heldDocker(names)
				r.heldBack["part"] = true
			}
			if r.stopped && unrun == "" { // go on: a command on this machine can still run
				unrun = util.S(res["error"])
			}
			said := util.AuthErrorsOf(res, "stdout", "stderr")
			if why == "" {
				said = r.keepBack(res, said)
			}
			rec := pick(res, "cmd", "exit_code", "timed_out", "started_at", "stopped_at", "stdout", "stderr", "location")
			errs := anyList(said)
			if util.Truthy(cmd["allow_auth_errors"]) {
				if len(errs) > 0 {
					rec["allowed_auth_errors"] = errs // without the permission this cleanup is not settled
				}
				errs = []any{}
			}
			rec["auth_errors"] = errs
			results = append(results, rec)
			// Each finished command is on record before the next starts. One that cannot
			// be written does not hold up the rest: the write below decides.
			_ = r.writeJSON("teardown.json", mapsList(results))
		}
	}
	err := r.writeJSON("teardown.json", mapsList(results))
	summary := envcheck.TeardownSummary(results, len(teardown), ran)
	if len(owed) > 0 && summary["status"] == "ok" {
		summary["status"] = before
	}
	if ran && !ownDone && len(teardown) > 0 {
		left, answered := r.leftBehind(ctx)
		if !answered && left == "" {
			left = known // no answer is no "gone"
		}
		if left != "" {
			if summary["left_behind"] = left; summary["status"] == "ok" {
				summary["status"] = "failed"
			}
			r.Log(fmt.Sprintf("[%s] cleanup is not confirmed: %s", r.RunID, left))
		}
	}
	if summary["status"] != "ok" {
		if r.heldBack != nil {
			summary["held_back"] = r.heldBack // its way on is in the workspace: that stays
		}
		summary["ended_well"], summary["each_ended_well"] = anyList(r.endedWellOnce()), len(teardown) > 0 && len(r.notEndedWell(teardown, nil)) == 0
	}
	r.State["teardown"] = summary
	stillRuns := func() (more bool) { // it can still make what the teardown was to remove, and so could one that ended meanwhile
		now := r.strays()
		beside = slices.DeleteFunc(beside, func(name any) bool { return util.Contains(r.gone, util.S(name)) })
		for _, name := range now {
			if !util.Contains(util.Strings(beside), util.S(name)) {
				beside, more = append(beside, name), true
			}
		}
		if len(beside) > 0 {
			if summary["still_running"] = beside; summary["status"] == "ok" {
				summary["status"] = "failed"
			}
		}
		note()
		return more
	}
	stillRuns()
	err = errors.Join(err, r.save()) // before the wait below: an end of ajx in it does not undo what has passed
	r.stopCheckLeftovers()
	if stillRuns() {
		err = errors.Join(err, r.save())
	}
	if err != nil {
		return runtimeErr("%d of %d teardown command(s) ran, but that could not be recorded (a rerun runs them again): %v", len(results), len(teardown), err)
	}
	if status := util.S(util.Get(r.State, "teardown", "status")); status == "skipped" && !ran && r.EnvironmentProfile != nil {
		r.Log(fmt.Sprintf("[%s] teardown skipped: its commands run in %s, and that folder is gone, so they cannot be run any more. "+
			"Resources the task created may still exist: look for them and remove them yourself. Then `ajx run <trial> --runs %s --stages "+
			"release,render,archive` gives up the environment", r.RunID, ctx.Workspace, r.RunID))
	} else if status == "skipped" && !ran {
		r.Log(fmt.Sprintf("[%s] teardown skipped: its commands run in %s, and that folder is gone. Resources the task created may still "+
			"exist. If the files can come back (a disk that is not mounted), bring them back first. Else make the folder again (`mkdir -p %s`), then `ajx run <trial> --runs %s --stages %s`%s", r.RunID, ctx.Workspace,
			util.ShellQuote(ctx.Workspace), r.RunID, cleanupStages(r.State), render.TeardownOwed(r.State)))
	} else if why, _ := render.Held(r.State); why != "" {
		if render.NotBegun(r.State) != "" {
			why = "no [[teardown]] command was started: " + why
		}
		r.Log(fmt.Sprintf("[%s] WARNING %s. %s%s", r.RunID, why, again(), render.TeardownOwed(r.State)))
	} else if status := util.S(util.Get(r.State, "teardown", "status")); status != "ok" {
		r.Log(fmt.Sprintf("[%s] teardown %s: resources the task created may still exist; see teardown.json%s%s", r.RunID,
			pyStr(util.Get(r.State, "teardown", "status")), render.Follows(", then ", again()), render.TeardownOwed(r.State)))
	}
	if unrun != "" {
		return runtimeErr("%s", unrun) // an error, not done: the container is named, and a rerun runs the teardown
	}
	r.keepOutput(false) // else a cleanup that deleted the file leaves one with only these versions
	env, err := r.readMap("environment.json")
	if err != nil {
		return err
	}
	if r.EnvironmentProfile != nil {
		facts, err := r.harnessFacts(ctx, true)
		if util.Interrupted(err) {
			return err
		}
		if err != nil {
			env["harness_version_after"] = nil
		} else {
			env["harness_version_after"] = facts["version_before"]
		}
	} else {
		env["harness_version_after"] = r.ProgramVersion(r.Harness.Version(), util.Get(env, "harness", "version_before"))
	}
	if r.workerRan { // a cleanup that comes later says nothing about the product the worker had
		env["product_version_after"] = nil
		if exists(ctx.Workspace) {
			pv, err := r.productVersion(ctx, env["product_version_before"])
			if err != nil {
				return err
			}
			env["product_version_after"] = pv
		}
	}
	if err := r.writeJSON("environment.json", env); err != nil && !util.DiskFull(err) {
		return err
	} else if err != nil { // the teardown itself is done and on record
		r.Log(fmt.Sprintf("[%s] the versions after the run are not on record: %v", r.RunID, err))
	}
	return nil
}

func (r *Run) stageNormalize() error {
	ctx := r.Ctx()
	tel, err := r.Harness.Normalize(ctx, "execute", nil)
	if err != nil {
		return err
	}
	if tel == nil {
		tel = M{}
	}
	if out := evidence.AssignIDs(tel); out != nil {
		tel = out
	}
	if lost := envcheck.OutputLost(r.State); lost != "" {
		tel["limitations"] = append(append([]any{}, util.List(tel["limitations"])...), lost)
		for _, count := range []string{"tool_status", "usage_status"} {
			if tel[count] == "complete" {
				tel[count] = "partial"
			}
		}
	}
	flags := evidence.IsolationScan(tel, r.Spec, r.State)
	if flags == nil {
		flags = []any{}
	}
	tel["isolation_flags"] = flags
	if r.Status("execute") != "done" {
		lim := util.List(tel["limitations"])
		tel["limitations"] = append(append([]any{}, lim...),
			fmt.Sprintf("execute stage status %s: evidence may be partial", r.statusRepr("execute")))
	}
	if err := util.WriteJSON(filepath.Join(r.RunDir, "telemetry.execute.json"), tel); err != nil {
		return err
	}
	r.noteWorkerError(tel)
	still := r.canHaveIt("This stage did not make %s anew: they can still have what was taken out", "journey.md", "asks.json", "asks.md", "final-message.txt", "report.html", "pretty-journey.html")
	if util.Truthy(tel["left_out"]) {
		still = fmt.Sprintf(", and %s texts of the agent's own log were left out. That log still has them, and ajx does not clean it. To delete it: "+
			"`rm %s`. Keep telemetry.execute.json, events.jsonl and the digests then: without that log ajx cannot make them whole again%s", pyStr(tel["left_out"]), util.ShellQuote(util.S(tel["transcript_path"])), still)
	}
	if file := util.OutputChanged(r.RunDir, r.State); still != "" && file != "" {
		r.Log(fmt.Sprintf("[%s] NOTE %s%s. So the events and the digest have only what stands there now%s", r.RunID, file, util.WasChanged, still))
		r.reports.Goes(r.RunID, "journey.md", "asks.json")
	}
	var b strings.Builder
	for _, ev := range util.Maps(tel["events"]) {
		row := M{}
		for k, v := range ev {
			if k != "input_raw" {
				row[k] = v
			}
		}
		b.WriteString(util.PyJSON(row))
		b.WriteString("\n")
	}
	if err := writeText(filepath.Join(r.RunDir, "events.jsonl"), b.String()); err != nil {
		return err
	}
	verify, err := r.readMap("verify.json")
	if err != nil {
		return err
	}
	environment, err := r.readMap("environment.json")
	if err != nil {
		return err
	}
	if err := r.writePlain("digest.md",
		evidence.BuildDigest(r.Spec, r.Cell, r.State, tel, verify, environment, evidence.DigestOpts{})); err != nil {
		return err
	}
	return r.writePlain("digest.narrator.md",
		evidence.BuildDigest(r.Spec, r.Cell, r.State, tel, verify, environment, evidence.DigestOpts{OmitVerification: true}))
}

// canHaveIt: of these files, those that are there can have what a person took out of the recorded output. ajx does not look for it.
func (r *Run) canHaveIt(said string, names ...string) string {
	names = slices.DeleteFunc(names, func(name string) bool { return !lexists(filepath.Join(r.RunDir, name)) })
	if len(names) == 0 {
		return ""
	}
	in := util.ShellQuote(r.OutDir)
	if _, err := os.Readlink(filepath.Join(r.OutDir, "runs")); err == nil { // grep passes by a link in it
		in += " " + util.ShellQuote(r.OutDir+"/runs/")
	}
	return fmt.Sprintf(". "+said+", and so can an export. `grep -rlF 'part-of-it' %s` (a part of it in the place of `part-of-it`) names each file of these reports that has it. Take it out there first, then %s makes the pages anew",
		strings.Join(names, ", "), in, spec.NameOutput(r.Spec, "`ajx run <trial> --runs "+r.RunID+" --stages render --no-synthesis`"))
}

// writePlain writes a page without a mark. What a person wrote in the one of before is kept beside it.
func (r *Run) writePlain(name, text string) error {
	if err := spec.WritePlain(filepath.Join(r.RunDir, name), text, r.State["pages"]); err != nil {
		return err
	}
	r.wrotePage(name)
	return nil
}

// wrotePage notes in the state how ajx wrote this page: the person can write in it later.
func (r *Run) wrotePage(name string) {
	pages, path := util.MapOr(r.State["pages"]), filepath.Join(r.RunDir, name)
	if is, err := os.Lstat(path); err == nil && util.WroteIt(is) {
		pages[name] = spec.PageSums(path)
	}
	r.State["pages"] = pages
}

func (r *Run) writeJourney(text, provenance string) error {
	header := "<!-- provenance: " + provenance + " -->\n"
	if err := r.writePlain("journey.md", header+strings.TrimSpace(text)+"\n"); err != nil {
		return err
	}
	r.State["journey_provenance"], r.retold = provenance, true
	return r.save()
}

func (r *Run) stageNarrate() error {
	r.openHome()
	r.remade = true
	ctx := r.Ctx()
	telV, err := ReadJSON(filepath.Join(r.RunDir, "telemetry.execute.json"), nil)
	if err != nil {
		return err
	}
	tel := util.Map(telV)
	if st := r.Status("execute"); (st != "done" && st != "interrupted") || telV == nil {
		if r.hasJourney() {
			return runtimeErr("telemetry.execute.json is missing; the journey of before is kept")
		}
		return r.writeJourney(fmt.Sprintf("# Journey unavailable\n\nThe task never ran to a recordable stopping point "+
			"(execute stage status: %s). There is no agent experience to narrate; see state.json and digest.md.",
			r.statusRepr("execute")), JourneyUnavailable)
	}
	// A good journey is replaced only by a better or an equal one: the worker's own account only by a new own account.
	own := r.hasJourney() && strings.HasPrefix(util.S(r.State["journey_provenance"]), "self-narrated")
	if own && (util.Truthy(r.State["archived"]) || util.Truthy(r.State["environment_cleanup"])) {
		r.Log(fmt.Sprintf("[%s] the worker's session is gone, so its own account of before is kept; no model call", r.RunID))
		return nil
	}
	earlier, earlierTel := r.State["narrate"], any(nil)
	if earlierTel, err = ReadJSON(filepath.Join(r.RunDir, "telemetry.narrate.json"), nil); err != nil {
		return err
	}
	keep := func(why string) error {
		r.State["narrate"] = earlier
		if earlierTel != nil {
			if err := r.writeJSON("telemetry.narrate.json", earlierTel); err != nil {
				return err
			}
		}
		if err := r.save(); err != nil {
			return err
		}
		return runtimeErr("%s; the journey of before is kept", why)
	}
	digestPath := filepath.Join(r.RunDir, "digest.narrator.md")
	if !exists(digestPath) {
		digestPath = filepath.Join(r.RunDir, "digest.md")
	}
	digest, err := readText(digestPath)
	if err != nil {
		return err
	}
	prompt, err := reporter.NarratePrompt(r.Spec, r.Cell, r.RunID, digest)
	if err != nil {
		return err
	}
	if err := cmp.Or(r.writePlain("narrate.prompt.md", prompt), r.save()); err != nil { // a kill can come in the call
		return err
	}
	var proc M
	text := ""
	narrateTel := M{}
	delete(r.State, "narration_failure")
	failure := M{"category": "resume_unsupported", "message": "the harness does not support session resumption"}
	if r.Harness.Base().CanResume {
		failure = M{"category": "session_unavailable", "message": "the execution has no resumable session identifier"}
	}
	resumes := r.Harness.Base().CanResume && util.Truthy(util.Get(r.State, "execute", "session_id"))
	taken, pages := "", util.MapOr(r.State["pages"])
	if file := util.OutputChanged(r.RunDir, r.State); resumes && file != "" {
		taken = file + util.WasChanged
	} else if pages["digest.narrator.md"] != nil && spec.WhyKept(filepath.Join(r.RunDir, "digest.narrator.md"), pages) != "" {
		taken = "digest.narrator.md was changed after ajx wrote it"
	}
	if resumes && taken != "" {
		resumes = false
		failure["message"] = taken + ", and the agent's own session can still have what was taken out"
		r.Log(fmt.Sprintf("[%s] the worker is not asked for its journey: %s", r.RunID, failure["message"]))
	}
	if resumes {
		failure = M{"category": "resume_no_result", "message": "the resumed harness returned no narration result"}
		r.addGiven()
		p, err := r.Harness.Narrate(ctx, prompt)
		if util.Interrupted(err) || r.interrupted() {
			return util.ErrInterrupted
		}
		if err != nil {
			r.Log(fmt.Sprintf("[%s] self-narration failed: %s", r.RunID, pyMessage(err)))
			failure = M{"category": "resume_error", "message": pyErrString(err)}
			p = nil
		}
		proc = p
		if len(proc) > 0 {
			r.State["narrate"] = proc
			if err := r.save(); err != nil {
				return err
			}
			ntel, err := r.Harness.Normalize(ctx, "narrate", util.Strings(tel["message_ids"]))
			if err != nil {
				return err
			}
			if ntel == nil {
				ntel = M{}
			}
			if err := util.WriteJSON(filepath.Join(r.RunDir, "telemetry.narrate.json"), ntel); err != nil {
				return err
			}
			narrateTel = ntel
			text = strings.TrimSpace(util.S(ntel["final_text"]))
			if file := util.OutputChanged(r.RunDir, r.State); file != "" {
				r.Log(fmt.Sprintf("[%s] NOTE %s was changed while the agent told its journey, and its session still had all of it%s", r.RunID, file,
					r.canHaveIt("The journey, the pages made from it, and %s can have what was taken out", "narrate.raw.jsonl", "telemetry.narrate.json")))
				r.reports.Goes(r.RunID, "narrate.raw.jsonl", "telemetry.narrate.json")
			}
		}
	}
	rejected := ""
	if len(proc) > 0 {
		rejected = NarrationRejection(text, narrateTel)
	}
	if len(proc) > 0 && rejected == "" {
		restriction := "tool restrictions unrecorded"
		if proc != nil {
			switch v := proc["tools_disabled"].(type) {
			case bool:
				if v {
					restriction = "tools disabled"
				}
			default:
				if util.Truthy(v) {
					restriction = pyStr(v)
				}
			}
		}
		return r.writeJourney(JourneyText(text), "self-narrated: the original task agent, resumed after the task; "+restriction)
	}
	if own {
		why := util.S(failure["message"])
		if rejected != "" {
			why = NarrationRejected[rejected]
		}
		return keep("the worker could not tell its journey again (" + why + "), and no reporter was asked")
	}
	if len(proc) > 0 {
		r.Log(fmt.Sprintf("[%s] %s; falling back to a labeled reconstruction", r.RunID, NarrationRejected[rejected]))
		failure = M{"category": rejected, "message": NarrationRejected[rejected]}
		if reason := narrateTel["stop_reason"]; reason != nil {
			failure["stop_reason"] = reason
		}
	}
	r.State["narration_failure"] = failure
	if err := r.save(); err != nil {
		return err
	}
	result, err := reporter.Reconstruct(ctx.Context(), r.Spec, r.RunDir)
	if util.Interrupted(err) || r.interrupted() {
		return util.ErrInterrupted
	}
	if err != nil {
		if r.hasJourney() {
			return keep("the reporter could not tell the journey again (" + pyErrString(err) + ")")
		}
		if jerr := r.writeJourney(fmt.Sprintf("# Journey unavailable\n\nSelf-narration was not possible and the reporter "+
			"reconstruction failed: %s. The evidence digest is in digest.md.", pyErrString(err)), JourneyUnavailable); jerr != nil {
			return jerr
		}
		return err
	}
	silent := strings.TrimSpace(util.S(result["text"])) == ""
	if silent && r.hasJourney() {
		return keep("the reporter returned no text")
	}
	narrate := util.Copy(util.MapOr(result["proc"]))
	narrate["reconstruction"] = true
	if rejected != "" {
		narrate["self_narration_rejected"] = rejected
	}
	r.State["narrate"] = narrate
	if !silent {
		// The full message remains structured in state/run.json. Keep the
		// provenance comment on one line and prevent closing its HTML comment.
		reason := narrationFailureSummary(util.S(failure["message"]))
		return r.writeJourney(util.S(result["text"]),
			"EDITORIAL RECONSTRUCTION by the reporter agent from recorded evidence; the original "+
				"agent could not narrate ("+util.S(failure["category"])+": "+reason+"). No recollection is claimed.")
	}
	if err := r.writeJourney("# Journey unavailable\n\nThe reporter returned no text.", JourneyUnavailable); err != nil {
		return err
	}
	return runtimeErr("the reporter returned no text")
}

func narrationFailureSummary(message string) string {
	const maxCharacters = 320
	const truncated = "… [truncated; see narration_failure.message]"
	reason := strings.ReplaceAll(strings.Join(strings.Fields(message), " "), "--", "—")
	chars := []rune(reason)
	if len(chars) > maxCharacters {
		return string(chars[:maxCharacters-len([]rune(truncated))]) + truncated
	}
	return reason
}

func (r *Run) stageExtract() error {
	r.remade = true
	if util.S(r.State["journey_provenance"]) == JourneyUnavailable {
		return reporter.SkipAsks(r.RunDir, "no journey to extract from")
	}
	var missing []string
	for _, n := range []string{"journey.md", "digest.md"} {
		if !isFile(filepath.Join(r.RunDir, n)) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return reporter.SkipAsks(r.RunDir, strings.Join(missing, " and ")+" missing (narration did not finish)")
	}
	told := spec.WhyKept(filepath.Join(r.RunDir, "journey.md"), r.State["pages"]) == ""
	result, err := reporter.Extract(r.goctx, r.Spec, r.RunDir, func() error {
		r.wrotePage("extract.prompt.md")
		return r.save() // a kill can come in the call
	})
	if told { // it can have corrections now
		r.wrotePage("journey.md")
	}
	if util.Interrupted(err) && util.Truthy(util.ReadMap(filepath.Join(r.RunDir, "asks.json"))["later_extraction"]) {
		r.Log(fmt.Sprintf("[%s] the extraction was stopped; the asks of the earlier one are kept", r.RunID))
	}
	if err != nil {
		return err
	}
	r.State["extract"] = util.MapOr(result)["proc"]
	if err := r.save(); err != nil {
		return err
	}
	if failed := util.S(result["failed"]); failed != "" {
		return runtimeErr("%s", failed)
	}
	r.extracted = true
	return nil
}

// teardownNeedsEnvironment: a teardown retry repeats every command, including
// previously successful environment steps.
func (r *Run) teardownNeedsEnvironment() bool {
	if r.EnvironmentProfile == nil || (!r.done("prepare") && !r.setupStarted()) || !isTerminal(r.Status("teardown")) {
		return false
	}
	if !r.teardownInEnvironment() {
		return false
	}
	return r.Status("teardown") != "done" || util.S(util.Get(r.State, "teardown", "status")) != "ok"
}

func (r *Run) teardownInEnvironment() bool {
	if r.owedInside {
		return true
	}
	for _, cmd := range util.Maps(r.Spec["teardown"]) {
		if util.S(cmd["location"]) == "environment" {
			return true
		}
	}
	return false
}

func (r *Run) inContainer() bool {
	return r.EnvironmentProfile != nil && util.S(r.EnvironmentProfile["backend"]) == "container"
}

func (r *Run) teardownRunsInContainer() bool { return r.inContainer() && r.teardownInEnvironment() }

// teardownCut: a signal cut a teardown that ran in a container. It is not
// repeated: the container is removed, or was not confirmed removed.
func (r *Run) teardownCut() bool {
	return r.teardownRunsInContainer() && r.Status("teardown") == "interrupted"
}

// staysCut: a cut teardown is not repeated. The exception is an attempt whose
// setup did not finish: its reruns repeat it, unless its container goes.
func (r *Run) staysCut() bool {
	return r.Status("teardown") == "interrupted" && (r.done("prepare") || r.teardownCut())
}

// containerOwed: an interrupted run could not confirm that its container is
// gone, and nothing else is left to clean up. A teardown that never ran or was
// killed with ajx comes first. A container that is kept on purpose, for a
// teardown that failed by itself, is not owed.
func (r *Run) containerOwed() bool {
	return r.inContainer() && util.Truthy(r.State["environment"]) && !cleanupConfirmed(r.State) &&
		util.Truthy(r.State["interruption_cleanup"]) &&
		(r.Status("teardown") == "interrupted" || r.done("teardown") && !r.teardownNeedsEnvironment())
}

// logContainer says what became of the container after an interruption.
func (r *Run) logContainer() {
	if !r.inContainer() || !util.Truthy(r.State["environment"]) {
		return
	}
	cleanup := util.Map(r.State["environment_cleanup"])
	if len(cleanup) == 0 || cleanup["status"] == "deferred_teardown" && !r.done("teardown") {
		// The removal never began. Without a record nothing would name the container.
		r.State["environment_cleanup"] = M{"status": "interrupted", "confirmed": false, "backend": "container",
			"name": util.Get(r.State, "environment", "name"), "error": "stopped before the container was removed"}
		if err := r.save(); err != nil {
			r.Log(fmt.Sprintf("[%s] %v", r.RunID, err))
		}
	}
	if cleanupConfirmed(r.State) {
		r.Log(fmt.Sprintf("[%s] container %s is removed", r.RunID, util.S(util.Get(r.State, "environment", "name"))))
	} else if left := render.LeftContainer(r.State, r.RunID); left != "" {
		r.Log(fmt.Sprintf("[%s] %s", r.RunID, left))
	}
}

func cleanupConfirmed(state M) bool {
	v, ok := util.Get(state, "environment_cleanup", "confirmed").(bool)
	return ok && v
}

// stageRelease releases the worker after narration; reporting consumes exported evidence.
func (r *Run) stageRelease() error {
	if err := r.ensureWorkerStopped(); err != nil {
		return err
	}
	if r.EnvironmentProfile == nil || !util.Truthy(r.State["environment"]) {
		return nil
	}
	if cleanupConfirmed(r.State) {
		return nil
	}
	var result M
	needed := r.teardownNeedsEnvironment()
	// Someone stopped the teardown: a container kept for a retry would only idle until its lifetime ends.
	cut := r.inContainer() && r.Status("teardown") == "interrupted"
	asker, _ := r.Runner.(interface{ Gone(*plugin.Ctx) bool })
	if needed && !cut && !r.explicitRelease && !(asker != nil && asker.Gone(r.Ctx())) { // nothing to keep when it is gone
		result = M{
			"status": "deferred_teardown", "confirmed": false, "backend": r.EnvironmentProfile["backend"],
			"reason": "Task teardown needs its original environment. Retry teardown,release,render,archive; " +
				"explicit release,render,archive discards the environment without confirming task cleanup.",
			"expires_at": util.Get(r.State, "environment", "expires_at"),
		}
		if r.inContainer() {
			result["name"] = util.Get(r.State, "environment", "name")
		}
	} else {
		mr, err := r.needManaged()
		if err != nil {
			return err
		}
		if result, err = mr.Release(r.Ctx()); err != nil {
			return err
		}
		if result == nil {
			result = M{}
		}
		if r.inContainer() && result["confirmed"] != true && result["name"] == nil {
			result["name"] = util.Get(r.State, "environment", "name")
		} else if r.inContainer() && result["confirmed"] == true && needed {
			result["teardown_repeatable"] = false
		}
	}
	r.State["environment_cleanup"] = result
	if err := r.save(); err != nil {
		return err
	}
	environment, err := r.readMap("environment.json")
	if err != nil {
		return err
	}
	environment["environment_cleanup"] = result
	if err := r.writeJSON("environment.json", environment); err != nil {
		return err
	}
	if c, ok := result["confirmed"].(bool); !ok || !c {
		status := "unknown"
		if v, present := result["status"]; present {
			status = pyStr(v)
		}
		return runtimeErr("environment cleanup was not confirmed: %s", status)
	}
	return nil
}

func (r *Run) stageMeasure() error {
	_, err := evidence.MeasureRun(r.Spec, r.Cell, r.RunDir, r.State)
	return err
}

func (r *Run) stageRender() error {
	if _, err := render.WriteRunJSON(r.Spec, r.Cell, r.Rep, r.RunDir, r.State, r.Harness, r.Auth, r.Runner); err != nil {
		return err
	}
	made, err := os.Lstat(filepath.Join(r.RunDir, "events.jsonl"))
	for _, name := range []string{"execute.raw.jsonl", "runner.printed.execute.json"} {
		if is, no := os.Lstat(filepath.Join(r.RunDir, name)); err == nil && no == nil && is.ModTime().After(made.ModTime()) && util.OutputChanged(r.RunDir, r.State) == name {
			r.Log(fmt.Sprintf("[%s] NOTE %s%s, after the events were made from it%s", r.RunID, name, util.WasChanged, r.canHaveIt("report.html and pretty-journey.html, which are made now, and %s can have what was taken out", "events.jsonl", "digest.md", "journey.md", "asks.json")))
			r.reports.Goes(r.RunID, "events.jsonl", "journey.md", "asks.json")
		}
	}
	return render.RunReport(r.RunDir)
}

// ownedPath reports whether p may be touched: owned_paths absent (old
// states) or listing it. The folder that a person put back at the first place of the
// workspace is not ajx's any more, whatever the list says.
func (r *Run) ownedPath(p string) bool {
	if p != "" && p == util.S(r.paths()["workspace"]) && TheirFolder(r.State) {
		return false
	}
	owned, present := r.State["owned_paths"]
	if !present || owned == nil {
		return true
	}
	return util.Contains(util.Strings(owned), p)
}

// purgeCredentials purges known files through owned directory descriptors;
// auth cleanup hooks are deferred until a confirmed release. again: do not
// call the auth plugin's own cleanup a second time.
func (r *Run) purgeCredentials(again bool) error {
	if err := r.signInHeld(); err != nil {
		return err
	}
	if err := r.lookForCopies(); err != nil {
		return err
	}
	paths, archived := r.paths(), r.archived()
	confirmed := (r.EnvironmentProfile == nil || !util.Truthy(r.State["environment"]) || cleanupConfirmed(r.State)) &&
		!util.WorkerMayRun(r.State)
	type rootRec struct {
		path string
		dir  *pinnedDir
	}
	roots := map[string]rootRec{}
	var errs, blocked []string
	defer func() {
		for _, rr := range roots {
			rr.dir.Close()
		}
	}()
	for _, key := range []string{"config_dir", "home_dir"} {
		original := util.S(paths[key])
		if original == "" || !r.ownedPath(original) {
			continue
		}
		root := util.OrStr(util.S(archived[key]), original)
		dir, err := openDirectoryNofollow(root)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			var pe *pyError
			if errors.As(err, &pe) {
				return err // Python raises RuntimeError here, outside the OSError handler.
			}
			errs = append(errs, key+": "+pyTypeName(err))
			if errors.Is(err, os.ErrPermission) {
				blocked = append(blocked, root)
			}
			continue
		}
		roots[key] = rootRec{root, dir}
	}
	if cfg, ok := roots["config_dir"]; ok {
		r.noteRenewal(cfg.path)
		if _, ok := r.State["given"].(M); ok { // the last look at the copy: a renewal is known to a later ajx
			r.addGiven()
		}
	}
	var hookErr error
	// Hooks take filesystem paths, not fds. Never give a still-active worker
	// the opportunity to redirect those paths during unconfirmed release.
	if cfg, ok := roots["config_dir"]; confirmed && ok && len(errs) == 0 && r.Auth != nil && !again {
		r.authCleaned = true
		ctx := r.Ctx()
		ctx.ConfigDir = cfg.path
		ctx.HomeDir = ""
		if home, ok := roots["home_dir"]; ok {
			ctx.HomeDir = home.path
		}
		if err := callCleanup(r.Auth, ctx); err != nil {
			if util.Interrupted(err) || r.interrupted() {
				hookErr = util.ErrInterrupted
			} else {
				r.Log(fmt.Sprintf("[%s] auth cleanup failed: %s", r.RunID, pyMessage(err)))
			}
		}
	}
	// Also runs if an auth hook is interrupted; descriptors stay pinned if a
	// worker replaces a root, ancestor, or descendant with a symlink.
	for _, key := range []string{"config_dir", "home_dir"} {
		rr, ok := roots[key]
		if !ok {
			continue
		}
		if err := purgeCredentialTree(rr.dir.root); err != nil {
			errs = append(errs, key+": "+pyTypeName(err))
			if errors.Is(err, os.ErrPermission) {
				blocked = append(blocked, rr.path)
			}
		}
	}
	if hookErr != nil {
		return hookErr
	}
	if len(errs) > 0 {
		message := "credential purge could not safely complete: " + strings.Join(errs, "; ")
		if len(blocked) > 0 {
			message = fmt.Sprintf("ajx looks for sign-in files in the worker's folders before it stores them, and is refused in %s "+
				"(permission denied). To finish: `%s`, then run the trial again (what the agent wrote there is read again "+
				"with `--stages normalize,measure,render,archive`)", strings.Join(blocked, ", "), r.takeBack(blocked...))
		}
		return runtimeErr("%s", message)
	}
	return nil
}

// holdsForeign: something in this folder belongs to somebody else.
func holdsForeign(folder string) (foreign bool) {
	_ = filepath.WalkDir(folder, func(path string, _ fs.DirEntry, _ error) error {
		if _, theirs := util.ForeignOwner(path); theirs {
			foreign = true
			return filepath.SkipAll
		}
		return nil
	})
	return foreign
}

// takeBack is the command that lets the caller change and remove these folders.
func (r *Run) takeBack(paths ...string) string {
	quoted := []string{}
	for _, p := range paths {
		quoted = append(quoted, util.ShellQuote(p))
	}
	if !slices.ContainsFunc(paths, holdsForeign) {
		return "chmod -R u+rwX " + strings.Join(quoted, " ")
	}
	if r.Runner.Name() == "docker" { // whoever can use Docker can do this without sudo
		mounts := ""
		for _, p := range quoted {
			mounts += " -v " + p + ":" + p
		}
		conf := util.Map(util.Or(r.Cell["runner"], r.Spec["runner"]))
		return fmt.Sprintf("docker run --rm --user 0 --entrypoint chown%s %s -R %d:%d %s", mounts, util.ShellQuote(util.S(conf["image"])),
			os.Getuid(), os.Getgid(), strings.Join(quoted, " "))
	}
	return fmt.Sprintf("sudo chown -R %d %s", os.Getuid(), strings.Join(quoted, " "))
}

// leaveNoSignIn is the last act of a run, however it ends: also after an
// error of ajx's own, a failed archive, or with --keep-workspace. The stages
// remove the copy in good order; this is for all the ways past them.
func (r *Run) leaveNoSignIn() {
	err := r.purgeCredentials(r.authCleaned || util.Truthy(r.State["archived"]))
	held := errors.Is(err, errHeld)
	if copied, known := r.State["sign_in_copied"].(bool); err == nil || held {
	} else if !known || copied {
		r.Log(fmt.Sprintf("[%s] a copy of the sign-in may still be in %s; delete it there: %s", r.RunID, util.S(r.paths()["config_dir"]), pyMessage(err)))
	} else if r.Status("archive") != "error" { // that one has said it
		r.Log(fmt.Sprintf("[%s] ajx copied no sign-in, but could not look for one that the worker may have left: %s", r.RunID, pyMessage(err)))
	}
	if !held && (util.Get(r.State, "teardown", "status") == "ok" || r.done("teardown") && !r.cleansUp()) {
		// With --keep-workspace no archive does it; a failed teardown needs it again.
		if err := r.removeHostContext(); err != nil {
			r.Log(fmt.Sprintf("[%s] a sign-in made by a host command may still be in %s; delete it there: %v",
				r.RunID, util.OrStr(util.S(r.State["host_dir"]), filepath.Join(r.RunDir, "host-environment")), err))
		}
	}
	// A killed ajx left it; this run holds the lock.
	tellHeldCalls(r.RunDir)
	for _, dir := range reporterFolders(r.RunDir) {
		log := func(m string) { r.Log(fmt.Sprintf("[%s] %s", r.RunID, m)) }
		if holdLeftCall(r.Spec, dir) {
			continue
		}
		noteReporterRenewal(r.Spec, filepath.Join(dir, "config"))
		purgeReporterCopy(dir, log)
		purgeLeftReporterFolders(r.Spec, dir, log)
	}
}

// holdsSignIn notes the folders of this run for PurgeSignInsNow.
func (r *Run) holdsSignIn() {
	r.signInGone()
	config, home := util.HoldsSignIn(r.liveRoot("config_dir")), util.HoldsSignIn(r.liveRoot("home_dir"))
	r.signInGone = func() { config(); home() }
}

func (r *Run) liveRoot(key string) string {
	path := util.S(r.paths()[key])
	if path == "" || !r.ownedPath(path) {
		return ""
	}
	return path
}

// PurgeSignInsNow is for an end of the process that waits for nothing: it
// removes the copies of the sign-in that runs and reporter calls still hold.
func PurgeSignInsNow() {
	util.NoteRenewalsNow()
	if why := util.KnownSignInAway(); why != "" {
		util.TellSignIn("Your Codex sign-in was moved or changed: " + why + ". ajx had no time to do more, and deleted nothing: the next `ajx run` of this trial says where to look.")
		return
	}
	for _, path := range util.SignInRoots() { // resolved when they were noted: a link on the way now is not ajx's
		if pinned, err := openDirectoryNofollow(path); err == nil {
			_ = purgeCredentialTree(pinned.root)
			pinned.Close()
		}
	}
}

// reporterFolders are the folders ajx makes for its report calls, by its own
// names only.
func reporterFolders(folder string) []string {
	var found []string
	for _, stage := range []string{"extract", "reconstruct", "synthesize"} {
		found = append(found, filepath.Join(folder, stage+".reporter"))
	}
	return found
}

// noteRenewal says it at once when Codex renewed the sign-in in the worker's copy.
func (r *Run) noteRenewal(configDir string) {
	if note := plugin.NoteRenewal(r.Auth, configDir); note != "" {
		r.Log(fmt.Sprintf("[%s] SIGN-IN: %s", r.RunID, note))
	}
}

// noteReporterRenewal: Codex may have renewed the copy a killed ajx left there.
func noteReporterRenewal(sp M, config string) {
	rep := util.MapOr(sp["reporter"])
	if auth, err := spec.AuthFor(sp, M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}, ""); err == nil {
		plugin.NoteRenewal(auth, config)
	}
}

func init() {
	reporter.PurgeLeft = func(sp M, scratch string) { purgeLeftReporterFolders(sp, scratch, func(string) {}) }
}

// purgeLeftReporterFolders removes the private folders that a killed ajx left
// of the report call whose own folder is scratch.
func purgeLeftReporterFolders(sp M, scratch string, log func(string)) {
	if holdLeftCall(sp, scratch) {
		return
	}
	for _, left := range util.LeftReporterFolders(sp, scratch) {
		noteReporterRenewal(sp, left.Path)
		purgeReporterCopy(left.Path, log)
		left.RemoveLeft()
	}
}

// purgeReporterCopy: a link in its place is not ajx's folder. What it leads to
// can be the person's own sign-in.
func purgeReporterCopy(dir string, log func(string)) {
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err == nil {
		var pinned *pinnedDir
		if pinned, err = openDirectoryNofollow(filepath.Join(parent, filepath.Base(dir))); err == nil {
			err = purgeCredentialTree(pinned.root)
			pinned.Close()
		}
	}
	if err != nil {
		log(fmt.Sprintf("a copy of the sign-in may still be in %s; delete it there: %v", dir, err))
	}
}

// purgeOldSynthesisCopy: a killed ajx can leave the reporter's sign-in copy in
// <out>/synthesis. `ajx report` holds no lock on the output folder, so of the
// copies in it only one older than any call may last is taken away.
func purgeOldSynthesisCopy(sp M, out string, log func(string)) {
	limit := util.Int(util.Get(sp, "trial", "narrate_timeout_seconds"), 0)
	if limit == 0 {
		limit = 900
	}
	if st, err := os.Lstat(filepath.Join(out, "synthesis")); err == nil && !st.IsDir() {
		return // a link leads to a person's folder; the run refuses it next
	}
	tellHeldCalls(filepath.Join(out, "synthesis"))
	for _, dir := range reporterFolders(filepath.Join(out, "synthesis")) {
		if holdLeftCall(sp, dir) {
			continue
		}
		purgeLeftReporterFolders(sp, dir, log)
		// Up to version 1.2.3 the copy lay in the output folder.
		info, err := os.Stat(filepath.Join(dir, "config")) // the copy's own time is that of the original
		if err == nil && time.Since(info.ModTime()) > time.Duration(limit+60)*time.Second {
			noteReporterRenewal(sp, filepath.Join(dir, "config"))
			purgeReporterCopy(dir, log)
		}
	}
}

func callCleanup(a plugin.Auth, ctx *plugin.Ctx) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = runtimeErr("%v", p)
		}
	}()
	return a.Cleanup(ctx)
}

// removeHostContext removes the home and config folders of the commands that
// ran on the host (HostEnv).
func (r *Run) removeHostContext() error {
	for _, hostContext := range []string{filepath.Join(r.RunDir, "host-environment"), util.S(r.State["host_dir"])} { // the first is that of an older ajx
		if r.EnvironmentProfile == nil || hostContext == "" || r.copied && hostContext == r.State["host_dir"] || !exists(hostContext) {
			continue
		}
		if st, err := os.Lstat(hostContext); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return runtimeErr("host check context was replaced by a symlink; refusing to archive it")
		}
		if err := removeOwnTree(hostContext); err != nil {
			return runtimeErr("could not remove %s, the private home of your checks: %s. Everything else is in place. "+
				"To finish: `%s`, then run the trial again", hostContext, pyMessage(err), r.takeBack(hostContext))
		}
	}
	return nil
}

// keptFiles are the files of the agent's home and config folder that a report
// is made from, per folder and relative to it. A harness names what its
// Normalize reads (Transcripts), or the transcript_path it returned.
func (r *Run) keptFiles() (map[string]map[string]bool, error) {
	var named []string
	if h, ok := r.Harness.(interface{ Transcripts(*plugin.Ctx) []string }); ok {
		named = h.Transcripts(r.Ctx())
	}
	for _, name := range []string{"telemetry.execute.json", "telemetry.narrate.json"} {
		tel, err := ReadJSON(filepath.Join(r.RunDir, name), nil)
		if err != nil {
			return nil, err
		}
		named = append(named, util.S(util.Map(tel)["transcript_path"]))
	}
	kept := map[string]map[string]bool{}
	for _, key := range []string{"config_dir", "home_dir"} {
		kept[key] = map[string]bool{}
		for _, root := range []string{util.S(r.paths()[key]), util.S(r.archived()[key])} {
			for _, path := range named {
				if rel, below := strings.CutPrefix(path, root+"/"); below && root != "" {
					kept[key][rel] = true
				}
			}
		}
	}
	return kept, nil
}

// prune removes from src all but the files in keep, and src itself when none
// is left.
func prune(src string, keep map[string]bool) (kept bool, err error) {
	dir, err := openDirectoryNofollow(src)
	if err != nil {
		return false, err
	}
	kept, err = pruneTree(dir.root, keep, "")
	dir.Close()
	if err != nil || kept {
		return kept, err
	}
	return false, os.Remove(src)
}

// stageArchive moves the workspace, and what a report is made from of the
// agent's home and config folder, under the run dir so later workers cannot
// discover them; removes the rest of both, which can hold any sign-in; drops
// package caches; repoints evidence paths.
func (r *Run) stageArchive() error {
	r.stopCheckLeftovers() // a stop can come before the teardown began
	r.dropWorkspaceLink()  // left by an ajx that was killed while it asked checks again
	if err := r.ensureWorkerStopped(); err != nil {
		return err
	}
	if r.setupStarted() && !r.done("prepare") && util.Get(r.State, "teardown", "status") != "ok" && !render.TeardownGone(r.State) {
		_ = r.purgeCredentials(false)
		return runtimeErr("setup may have changed resources and teardown is not confirmed; retaining original paths for cleanup")
	}
	paths := r.paths()
	moved := util.Copy(r.archived())
	// A confirmed release is durable; archiving no longer needs the backend to be available.
	if r.EnvironmentProfile != nil && util.Truthy(r.State["environment"]) && !cleanupConfirmed(r.State) {
		if err := r.callStage("release"); err != nil {
			// Keep the original ownership and paths for retry, but never retain known
			// staged credentials just because the backend cannot confirm release.
			_ = r.purgeCredentials(false)
			return err
		}
	}
	copied := util.SignInContent(filepath.Join(r.liveRoot("config_dir"), "auth.json")) // Codex can have renewed it
	r.found = nil
	if err := r.purgeCredentials(false); err != nil {
		return err
	}
	r.State["workspace_kept"] = false // see keeps
	if _, known := r.State["archive_tried"]; !known {
		r.State["archive_tried"] = false // see takeOverOlder
	}
	older := r.State["archive_tried"] == true
	// The older ajx copied first and then removed the original piece by piece.
	holds := func(target, src string) bool { return older && treeCovers(target, src, true) }
	var left, differs, unpruned []string
	keptFiles, err := r.keptFiles()
	if err != nil {
		return err
	}
	stays := false
	oldCopy := filepath.Join(r.RunDir, "workspace") // stays as it is; what changed in the original since is told, not taken out
	st, _ := os.Lstat(oldCopy)
	if !(util.S(moved["workspace"]) == oldCopy && st != nil && st.IsDir()) && !holds(oldCopy, util.S(paths["workspace"])) {
		found := r.found // just now, before ajx's own copy went
		if found == nil {
			now, err := r.signInCopies(copied)
			if err != nil {
				return err
			}
			found = &now
		}
		if stays, err = r.leaveOut(*found); err != nil {
			return err
		}
	}
	for _, pair := range [][2]string{{"workspace", "workspace"}, {"config_dir", "harness-config"}, {"home_dir", "agent-home"}} {
		key, dest := pair[0], pair[1]
		src := util.S(paths[key])
		if key == "workspace" && src != "" && moved[key] == nil && !lexists(filepath.Join(r.RunDir, dest)) && r.lost(src) {
			r.Log(fmt.Sprintf("[%s] archive: the worker's files are gone, nothing was kept: %s did not exist any more", r.RunID, src))
		}
		if key == "workspace" && (TheirFolder(r.State) || holdsFiles(src) && !r.ownedPath(src)) { // or killed before it was noted as ajx's
			r.Log(fmt.Sprintf("[%s] archive: %s stays as it is. It is not the folder that ajx took into the reports, or ajx cannot tell, so it is "+
				"yours. Keep what you need of it, then delete it", r.RunID, src))
		}
		if src == "" || !r.ownedPath(src) {
			continue
		}
		target := filepath.Join(r.RunDir, dest)
		if !exists(src) {
			if st, err := os.Lstat(target); older && util.S(moved[key]) == "" && err == nil && st.IsDir() &&
				util.OlderCopied(util.S(r.State["archive_error"]), src, r.RunDir) {
				moved[key] = target // the person removed what the older ajx could not
				r.Log(fmt.Sprintf("[%s] archive: %s is gone; the copy that an older ajx made of it is in %s", r.RunID, src, target))
			}
			continue
		}
		if key == "workspace" && stays {
			moved[key] = src
			continue
		}
		if keep, ok := keptFiles[key]; ok {
			kept, err := prune(src, keep)
			if err != nil {
				reason := err.Error()
				if pe := (*os.PathError)(nil); errors.As(err, &pe) {
					reason = pe.Path + ": " + pe.Err.Error()
				}
				unpruned = append(unpruned, fmt.Sprintf("%s (%s)", src, reason))
			}
			if err != nil || !kept {
				continue
			}
		}
		// A recorded copy is complete: an earlier archive made it and then could not
		// remove the original. What is left of that original must never replace it.
		// (prepare clears the record, so it always belongs to these originals.)
		st, statErr := os.Lstat(target)
		copied := util.S(moved[key]) != "" && statErr == nil && st.IsDir()
		if !copied {
			copied = holds(target, src)
			if key == "workspace" { // before it is there: from now on it lies in the open folder of the reports
				r.holdRunDir()
				r.closeWorkspace(src)
			}
			if !copied && lexists(target) {
				// A copy the state does not know. Remove it only when nothing is in it
				// that the folder coming in lacks (a retried prepare); else keep it. A name
				// is not enough: it can be the result of another worker.
				if treeCovers(src, target, false) {
					if err := removeOwnTree(target); err != nil {
						return err
					}
				} else {
					aside := freeName(target + ".previous-")
					if err := renameOwnTree(target, aside); err != nil {
						return err
					}
					r.State["archive_kept"] = append(util.List(r.State["archive_kept"]), aside)
					if err := r.save(); err != nil {
						return err
					}
					r.Log(fmt.Sprintf("[%s] archive: an earlier copy holds files the folder coming in lacks or has otherwise; kept it as %s", r.RunID, aside))
				}
			}
			var err error
			if copied {
				r.Log(fmt.Sprintf("[%s] archive: %s holds all that is left in %s; kept it", r.RunID, target, src))
			} else if copied, err = moveTree(src, target, key == "workspace"); errors.Is(err, os.ErrPermission) && unlockTree(src) {
				copied, err = moveTree(src, target, key == "workspace") // a file the worker itself closed to everybody
			}
			if err != nil {
				if key == "workspace" {
					r.openWorkspace(src)
				}
				message := fmt.Sprintf("could not move %s into the run folder: %s. That folder is untouched.", src, pyMessage(err))
				if errors.Is(err, os.ErrPermission) {
					message += fmt.Sprintf(" To finish: `%s`, then run the trial again.", r.takeBack(src))
				}
				if len(left)+len(differs)+len(unpruned) > 0 {
					message += " Also: " + archiveLeftMessage(r.RunID, left, differs, unpruned, older)
				}
				return runtimeErr("%s", message)
			}
		}
		if key == "workspace" { // a copy of one that belongs to another user now, who alone could close it
			r.closeWorkspace(target)
		}
		if util.S(moved[key]) != target {
			moved[key] = target
			r.State["archived"] = util.Copy(moved)
			if dev, ino := util.FileID(src); key == "workspace" && copied { // see TheirFolder
				r.State["workspace_left"] = M{"dev": dev, "ino": ino}
			}
			if err := r.save(); err != nil { // Keep moved evidence findable even if a later cleanup step fails.
				return err
			}
		}
		if copied {
			if !treeCovers(target, src, true) {
				differs = append(differs, fmt.Sprintf("%s (copy: %s)", src, target))
			} else if err := os.RemoveAll(src); err != nil {
				reason := err.Error()
				if errors.Is(err, os.ErrPermission) {
					reason = "permission denied"
				}
				left = append(left, fmt.Sprintf("%s (%s; copy: %s)", src, reason, target))
			}
		}
	}
	if cache := util.S(paths["cache_dir"]); cache != "" && exists(cache) && r.ownedPath(cache) {
		half := filepath.Join(cache, copyBegun)
		if !isDir(half) && r.Status("prepare") == "interrupted" {
			half = filepath.Join(cache, "workspace") // as an older ajx named it
		}
		if holdsFiles(half) && !r.copiedHere {
			r.Log(fmt.Sprintf("[%s] ajx did not finish the copy of your starting files. What it had copied stays at %s, with all "+
				"that you changed there. It can hold secrets; keep what you need of it, then delete it", r.RunID, half))
		} else {
			_ = removeOwnTree(cache) // a Go module cache is read-only
		}
	}
	r.dropWorkspaceParent()
	if err := r.removeHostContext(); err != nil {
		return err
	}
	if !lexists(util.S(paths["workspace"])) { // what comes there now is the person's
		delete(r.State, "workspace_left")
	}
	r.State["archived"] = moved
	if err := r.save(); err != nil {
		return err
	}
	// evidence pointers recorded before the move
	for _, name := range []string{"telemetry.execute.json", "telemetry.narrate.json", "run.json"} {
		v, err := ReadJSON(filepath.Join(r.RunDir, name), nil)
		if err != nil {
			return err
		}
		data := util.Map(v)
		if len(data) == 0 {
			continue
		}
		changed := false
		holders := []M{data}
		if ev := util.Map(data["evidence"]); len(ev) > 0 {
			holders = append(holders, ev)
		}
		for _, holder := range holders {
			old := util.S(holder["transcript_path"])
			for _, key := range []string{"config_dir", "home_dir"} {
				from, to := util.S(paths[key]), util.S(moved[key])
				if old != "" && from != "" && strings.HasPrefix(old, from) && to != "" {
					holder["transcript_path"] = to + old[len(from):]
					changed = true
				}
			}
		}
		if changed {
			if err := r.writeJSON(name, data); err != nil {
				return err
			}
		}
	}
	if len(left)+len(differs)+len(unpruned) > 0 {
		return runtimeErr("%s", archiveLeftMessage(r.RunID, left, differs, unpruned, older))
	}
	return nil
}

// archiveLeftMessage says what a finished copy left behind (Python
// runner._archive_left_message).
func archiveLeftMessage(runID string, left, differs, unpruned []string, older bool) string {
	var parts []string
	if len(unpruned) > 0 {
		parts = append(parts, "ajx keeps nothing of the agent's own home and config folder but the transcript a report is made "+
			"from, and could not remove the rest: "+strings.Join(unpruned, ", ")+". It stays there, outside the reports, and "+
			"can hold a sign-in. Take out what is yours; then remove it, or make it removable (files made by another user, "+
			"such as root in a container, need that user) and run `ajx run <trial> --runs "+runID+" --stages archive`.")
	}
	if len(left) > 0 {
		has := "a complete copy is in the run folder, but the original could not be removed: " + strings.Join(left, ", ") + ". Nothing is lost."
		if older {
			has = "the copy in the run folder holds all that is left of the original, which could not be removed: " + strings.Join(left, ", ") +
				". An older ajx tried to archive it before: if it tried more than once, files may be missing in both."
		}
		parts = append(parts, has+" To finish, make the original removable (`chmod -R u+w` for "+
			"read-only folders; files made by another user, such as root in a container, need that user) and run "+
			"`ajx run <trial> --runs "+runID+" --stages archive`: ajx compares the original with the copy first and removes it only "+
			"when the copy holds all of it. That run is always safe to repeat.")
	}
	if len(differs) > 0 {
		parts = append(parts, "the original differs from its copy in the run folder (a name is missing in the copy, or "+
			"a file's size, time or link target is not the same), so ajx removed neither: "+strings.Join(differs, ", ")+
			". Something wrote to one of them during or after the copy, or the copy could not keep a file's time. "+
			"Compare the two and keep what you need before you remove the original; ajx will not remove it while it differs.")
	}
	return strings.Join(parts, " Also: ")
}

// freeName returns prefix plus the first number no file has yet.
func freeName(prefix string) string {
	for n := 1; ; n++ {
		if name := fmt.Sprintf("%s%d", prefix, n); !lexists(name) {
			return name
		}
	}
}

// journeyHeading finds the `# Journey` heading the narration prompt asks for.
var journeyHeading = regexp.MustCompile(`(?m)^# Journey\b`)

// NarrationRejected maps a rejection reason to its log text (Python
// runner.NARRATION_REJECTED).
var NarrationRejected = map[string]string{
	"safety_stop":        "self-narration was stopped by the model's safeguards",
	"no_journey_heading": "self-narration did not include the # Journey account",
	"empty_or_short":     "self-narration empty or short",
	"cut_short":          "self-narration was cut by its adapter, so its end is missing",
}

// cutText matches how an excerpt ends that a text event holds.
var cutText = regexp.MustCompile(`\.\.\. \[\d+ more chars\]$`)

// NarrationRejection says why a self-narration cannot stand as the journey,
// or "" when it can. A safeguard stop can leave a refusal in place of the
// account, and an answer without the requested `# Journey` document is not one.
// Nor is a text made of text events, which hold only the beginning of a long
// message.
func NarrationRejection(text string, ntel M) string {
	if util.Truthy(util.Get(ntel, "harness_reported", "safety_stops")) {
		return "safety_stop"
	}
	account := JourneyText(text)
	for _, e := range util.Maps(ntel["events"]) {
		t := util.S(e["text"])
		mark := cutText.FindStringIndex(t)
		if e["kind"] == "text" && mark != nil && util.RuneLen(t[:mark[0]]) == plugin.TextEventMax && strings.Contains(account, util.Tail(t, 100)) {
			return "cut_short"
		}
	}
	if !journeyHeading.MatchString(text) {
		if util.RuneLen(text) >= 200 {
			return "no_journey_heading"
		}
		return "empty_or_short"
	}
	if util.RuneLen(account) < 200 {
		return "empty_or_short"
	}
	return ""
}

// JourneyText is the account from its `# Journey` heading on, without any
// preamble before it.
func JourneyText(text string) string {
	if loc := journeyHeading.FindStringIndex(text); loc != nil {
		return text[loc[0]:]
	}
	return text
}
