package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/reportui"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// TeardownMarks are the status-table marks for unconfirmed cleanup.
var TeardownMarks = map[string]string{"auth_errors": "AUTH", "failed": "FAIL", "skipped": "SKIP", "unfinished": "INT"}

var stageMarks = map[string]string{"done": "ok", "error": "ERR", "running": "run", "interrupted": "INT"}

func cmdStatus(ns *Namespace) (int, error) {
	tail := ns.Int("tail", 0)
	if ns.Bool("json") {
		code, doc, err := statusDoc(ns.Str("trial"), &tail, true)
		if err != nil {
			return 2, err
		}
		emitJSON(doc)
		return code, nil
	}
	return status(ns.Str("trial"), tail, true)
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// outputOf resolves a trial file (loaded read-only) or a matrix directory.
// A trial directory (holding trial.toml) is read as its trial file, the way
// `ajx console` accepts either, also with a runs/ of the person or of output_dir
// in it. ajx 1.2.3 could write its plan and runs/ right into it: that stays an output.
func outputOf(path string) (string, util.M, error) {
	if isFile(filepath.Join(path, "trial.toml")) && !(isDir(filepath.Join(path, "runs")) && isFile(filepath.Join(path, "matrix-plan.json"))) {
		path = filepath.Join(path, "trial.toml")
	}
	if isFile(path) {
		sp, err := spec.Load(path, spec.LoadOpts{CleanupOnly: true})
		if err != nil {
			return "", nil, err
		}
		out := util.S(util.Get(sp, "trial", "output_dir"))
		if dead := spec.DeadOutput(sp); dead != "" && leftWorkers(out, sp) == "" && statusRunner(out, sp)["state"] != "running" { // else that comes first
			return "", nil, spec.Errorf("%s", dead)
		}
		return out, sp, nil
	}
	if !isDir(path) && runner.Unsettled(path) { // the folder is gone, and ajx still has something of it
		return path, nil, nil
	} else if !isDir(path) {
		return "", nil, spec.Errorf("status input does not exist or is not readable: %s; pass a trial.toml or matrix output directory%s", path, spec.WayBack(path))
	}
	if !isDir(filepath.Join(path, "runs")) && !isFile(filepath.Join(path, "matrix-plan.json")) && !isFile(filepath.Join(path, "matrix.json")) {
		return "", nil, spec.Errorf("not a trial or matrix output directory: %s; pass the trial.toml for a trial that has not started", path)
	}
	return path, nil, nil
}

// trialOf is the trial of an output folder: the one given, else the one
// recorded in the folder; nil when that trial file is gone or has an error.
func trialOf(out string, sp util.M) util.M {
	if sp == nil {
		path := util.S(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["trial_file"])
		if path == "" || !isFile(path) {
			return nil
		}
		var err error
		if sp, err = spec.Load(path, spec.LoadOpts{CleanupOnly: true}); err != nil {
			return nil
		}
		util.MapOr(sp["trial"])["output_dir"] = out
	}
	return sp
}

// inputsSince is runner.InputsSince for a saved output folder; nil when its trial is not known.
func inputsSince(out string, sp util.M, skills bool) *spec.InputCheck {
	if sp = trialOf(out, sp); sp == nil {
		return nil
	}
	return runner.InputsSinceFor(sp, skills)
}

func changedLine(changed string) string {
	if strings.HasPrefix(changed, spec.NotKnown) {
		return changed
	}
	return "CHANGED SINCE THESE RUNS: " + changed + "\n" + reportui.ChangedSinceHelp
}

// statusRunDirs distinguishes a valid, unstarted trial from unreadable output.
func statusRunDirs(out string, sp util.M) ([]string, error) {
	ids, err := spec.AttemptsIn(out, sp)
	if os.IsNotExist(err) && (sp != nil || isFile(filepath.Join(out, "matrix-plan.json")) || !isDir(out)) {
		return nil, nil
	}
	if err != nil && runsElsewhere(out, statusRunner(out, sp)) != "" { // a link that leads to itself now
		return nil, nil
	}
	if err != nil {
		return nil, spec.Errorf("cannot read matrix runs in %s: %v", out, err)
	}
	return under(out, ids), nil
}

// statusRunner reports only observable liveness. A lock on another host or
// running stages without a lock are unknown, never proof that a worker is dead.
func statusRunner(out string, sp util.M) util.M {
	info, err := runner.LockRecord(out, util.S(sp["_output_name"]))
	if err != nil {
		return util.M{"state": "unknown", "problem": "The lock file cannot be read, so it is not known whether an ajx is at work here: " + err.Error()}
	}
	if info == nil {
		doc := util.M{"state": "unlocked"}
		if problem := runner.LockUnusable(out); problem != "" {
			doc["problem"] = problem
		}
		return doc
	}
	host, _ := os.Hostname()
	state := "unknown"
	if info["host"] == host && util.Int(info["pid"], 0) > 0 {
		state = "stale"
		if runner.RecordRuns(info) {
			state = "running"
		}
	}
	doc := util.M{"state": state, "pid": info["pid"], "host": info["host"], "since": info["at"]}
	if at := util.S(info["output"]); at != "" { // the second lock: out, or a link that led there, was changed
		doc["output_dir"] = at
	}
	return doc
}

// runDirs lists the attempts in <out>/runs/, sorted by name.
func runDirs(out string) []string {
	ids, _ := spec.AttemptsIn(out, nil)
	return under(out, ids)
}

func under(out string, ids []string) (dirs []string) {
	for _, id := range ids {
		dirs = append(dirs, filepath.Join(out, "runs", id))
	}
	return dirs
}

type runRow struct {
	dir      string
	state    util.M
	marks    []string
	stages   util.M
	verified string
	outcome  any
	problem  string // why the worker did not end well ("" = it did)
	doubt    string // what must stand beside the outcome
	side     string // where the checks of a container's attempt ran
	authErrs []string
	notes    []string // what envcheck.CheckNotes says
	lacking  []string // checks that did not find a program they need
	teardown string
	bad      bool
	note     string // why it is bad, when no mark says so
	changed  string // where the archive put what the person changed in the workspace
	older    bool   // a worker that an older ajx started may still run
	first    bool   // its line names that command, and another one after it
	redo     bool   // its cleanup problem can be redone with --stages teardown
	liveness string
	started  bool              // a stage has a status, or the state records an attempt
	owed     bool              // no ajx is at work, and a clean-up has no recorded end
	left     *runner.Abandoned // its ajx is gone in the middle of a stage
	servers  string            // what its worker started and still runs, for the checks to come
}

// reportCut: an interruption was cleaned up, and the report still waits for a run.
func reportCut(row runRow) bool {
	for _, status := range row.stages {
		if status == "running" {
			return false
		}
	}
	return util.Truthy(row.state["interruption_cleanup"]) && row.stages["execute"] != nil && row.stages["render"] != "done"
}

// damagedRun is the refusal for a run folder that started and lost its state.
func damagedRun(path string, sp util.M) error {
	out, id := filepath.Dir(filepath.Dir(filepath.Dir(path))), filepath.Base(filepath.Dir(path))
	if err := runner.Question(out, false); err != nil {
		return err
	}
	if !spec.InPlan(out, sp, id) {
		return spec.Errorf("missing or invalid run state: %s; the plan has no %s, and the folder holds files with names that ajx gives. Keep it, but move `%s` out of `runs/` and repeat this: "+
			"the other attempts stay as they are, and none is run again for it", path, id, filepath.Dir(path))
	}
	return spec.Errorf("missing or invalid run state: %s; %s", path, spec.NoState(filepath.Dir(path)))
}

// lastWord is the run folder d, or where ajx still has what it wrote last of that run while older reports stand in d.
func lastWord(d string) string {
	out, id := filepath.Dir(filepath.Dir(d)), filepath.Base(d)
	if at := filepath.Dir(runner.StateOf(out, id)); at != filepath.Join(out, "runs", id) {
		return at
	}
	return d
}

// lostOutside is the error with which a run of sp would end after its workers were paid: a folder outside the plan is an attempt
// without its state. Of one in the plan the runner says it, and one that ajx has a copy of comes back first.
func lostOutside(sp util.M) error {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	ids, _ := spec.AttemptsIn(out, sp)
	for _, d := range under(out, ids) {
		if _, err := runStateOf(d, sp); err != nil && !spec.InPlan(out, sp, filepath.Base(d)) &&
			!slices.Contains(spec.ReportsLeft(out), filepath.Base(d)) && leftWorkers(out, sp) == "" { // the runner says that first
			return err
		}
	}
	return nil
}

// runStateOf reads the state of one run folder. Runners make every planned
// run folder before the first run starts, so an empty folder is a run that
// has not started (spec.NothingBegan). A folder that holds anything but no usable state.json did
// start and lost its state: that is damaged evidence, as it is for `ajx run`.
func runStateOf(d string, sp util.M) (util.M, error) {
	path := filepath.Join(d, "state.json")
	for try := 0; ; try++ {
		// List first, read second: a runner saves the state before any other
		// file, so a folder listed with other files had its state by then.
		entries, dirErr := os.ReadDir(d)
		if dirErr != nil {
			return nil, spec.Errorf("cannot read the run folder %s: %v", d, dirErr)
		}
		st, err := util.ReadJSON(path, nil)
		if now := lastWord(d); st != nil && now != d {
			st, err = util.ReadJSON(filepath.Join(now, "state.json"), nil)
		}
		if state := util.Map(st); err == nil && state != nil && util.Map(state["stages"]) != nil {
			return state, nil
		}
		if err != nil || st != nil {
			return nil, damagedRun(path, sp)
		}
		if spec.NothingBegan(d) {
			return util.M{"stages": util.M{}}, nil
		}
		// A runner saves state.json as state.json.tmp and renames it: the
		// first save of a run is under way.
		saving := try < 5
		for _, e := range entries {
			saving = saving && slices.Contains([]string{"state.json", "state.json.tmp", ".gitignore"}, e.Name())
		}
		if !saving {
			return nil, damagedRun(path, sp)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const theImage = "The docker image"

const goesOn = ". Run `ajx run <trial> --runs %s`: it goes on where it stopped, clean-up included"

// onlyCleansUp corrects such lines once a run refuses to go on: the trial, or the docker runner's image, changed since,
// or the trial no longer plans the attempt.
func onlyCleansUp(line, dir string, trial util.M, refused func() string) string {
	if !strings.Contains(line, "`ajx run <trial> --runs ") {
		return line
	}
	if plain := fmt.Sprintf(goesOn, filepath.Base(dir)); strings.Contains(line, plain) {
		if hand := runner.LeftToPerson(trial, filepath.Base(dir)); hand != "" {
			return strings.Replace(line, plain, hand, 1)
		}
	}
	what := ""
	for _, it := range runner.Unplanned(trial, filepath.Dir(filepath.Dir(dir))) {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) == filepath.Base(dir) {
			what = "The trial"
		}
	}
	if what == "" {
		what = refused()
	}
	if what == "" && trial != nil {
		full, err := spec.Load(util.S(trial["path"]), spec.LoadOpts{SkipReadiness: true})
		if err == nil {
			util.MapOr(full["trial"])["output_dir"] = filepath.Dir(filepath.Dir(dir))
			if runner.MadeOtherwise(full, filepath.Base(dir)) {
				what = "The trial"
			}
		}
	}
	if what == "" {
		return line
	}
	plain := "`ajx run <trial> --runs " + filepath.Base(dir)
	ends := what + " changed since, so it gets no verdict: " + plain + " --stages teardown` ends it"
	if what == theImage { // the checks do not run in it
		ends = what + " changed since, so it cannot be finished: " + plain + " --stages teardown` checks and ends it"
	}
	return strings.NewReplacer(
		fmt.Sprintf(goesOn, filepath.Base(dir)), ". "+what+" changed since, so it cannot be finished: clean up with "+plain+" --stages "+runner.StopStages+"`",
		"move them into the run folder with "+plain+"`", "move them into the run folder with "+plain+" --stages archive`",
		"finish it with "+plain+"`", strings.ToLower(what[:1])+what[1:]+" changed since, so it cannot be finished",
		plain+"` checks, ends it and finishes the report; "+plain+" --stages teardown` only checks and ends it",
		ends).Replace(line)
}

// runRefuses is what changed since the attempts, so that `ajx run` refuses to go
// on with the attempt in dir: "The trial", "The docker image", or "" for nothing. The image is asked
// once, and only when a command that is printed hangs on it.
func runRefuses(trial util.M, since *spec.InputCheck) (image func() string, any func(dir string) func() string) {
	image = sync.OnceValue(func() string {
		if trial != nil && runner.ImageRefused(trial) {
			return theImage
		}
		return ""
	})
	return image, func(dir string) func() string {
		return func() string {
			if since != nil && len(since.Refused()) > 0 && !runner.FinishesAttempt(trial, since, filepath.Base(dir)) {
				return "The trial"
			}
			return image()
		}
	}
}

// goesTo is what becomes then of the files that the reports leave out.
func goesTo(workspace string) string {
	return ". What git ignores there and .git are deleted then, but what you change or add of them first goes to " + runner.ChangedFolder(workspace)
}

func readRun(d string) (runRow, []string, error) {
	row, out := runRow{dir: d}, filepath.Dir(filepath.Dir(d))
	inputs := util.MapOr(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["task_inputs"])
	read := func() (util.M, error) {
		state, err := runStateOf(d, nil)
		if err == nil && util.OlderSetupBegan(state, inputs, d) {
			state["setup_started"] = true
		}
		return state, err
	}
	state, err := read()
	if err != nil {
		return row, nil, err
	}
	row.state = state
	if row.left = runner.AbandonedAttempt(d, state); row.left == nil {
		if again, err := read(); err == nil { // it can have ended since
			row.state = again
			state = again
		}
	}
	row.liveness = util.S(statusRunner(out, nil)["state"])
	stopped := row.left != nil || nobodys(d, state, row.liveness) // asked of the state as it was read
	older, copied := "", runner.CopiedAttempt(d, state)
	if copied == "" {
		older = util.NoteOlderWorker(state, d, runner.LockError(out) != nil)
	}
	// a state that records anything, or evidence beside it, is an attempt
	row.started = len(state) > 1 || len(util.Map(state["stages"])) > 0
	entries, _ := os.ReadDir(d)
	for _, e := range entries {
		row.started = row.started || !slices.Contains([]string{"state.json", "state.json.tmp", ".gitignore"}, e.Name())
	}
	stages := util.MapOr(row.state["stages"])
	row.stages = util.M{}
	if older != "" { // not noted while an ajx is at work: a stage that "runs" was cut
		row.liveness = "stale"
	}
	var cleanup []string
	td := util.S(util.Get(row.state, "teardown", "status"))
	row.teardown = td
	for _, s := range runner.Stages {
		v := util.S(util.Get(stages, s, "status"))
		recorded := v
		if v == "running" && row.left != nil {
			v = "interrupted"
		}
		row.stages[s] = nilIfEmpty(v)
		row.started = row.started || v != ""
		mark, known := stageMarks[v]
		if !known {
			mark = util.OrStr(v, "-")
		}
		// A cleanup whose runner died while it ran is not named here: a rerun repeats it.
		if s == "teardown" && (recorded == "done" || recorded == "interrupted") {
			if m, problem := TeardownMarks[td]; problem {
				mark = m
				if why, _ := render.Held(row.state); why != "" {
					mark = "HELD"
				}
				row.bad = true
				// With an environment, a folder made again is not the one its commands may run in.
				row.redo = !render.TeardownGone(row.state) && !(td == "skipped" && util.Truthy(state["files_gone"]) && util.Truthy(state["environment"]))
				line := filepath.Base(d) + ": " + render.TeardownProblem(td, row.state)
				if file := filepath.Join(d, "teardown.json"); isFile(file) { // an older ajx that was cut wrote none
					line += "; see " + file
				}
				if held := runner.HeldNote(d); held != "" {
					line, row.redo = line+". First do what "+held+" says", false
				} else if render.Steps(row.state) && row.redo && !util.WorkerMayRun(row.state) {
					line, row.redo, row.first = line+". "+runner.CleanupAgain(row.state, d), false, render.ByHand(row.state) == ""
				}
				cleanup = append(cleanup, line)
			}
		}
		row.marks = append(row.marks, mark)
		if v == "error" || v == "interrupted" || mark == "AUTH" || mark == "FAIL" || mark == "SKIP" || mark == "HELD" {
			row.bad = true
		}
	}
	named := false     // the line about the files in the workspace stands
	elsewhere := false // what its records name belongs to the folder it was copied from
	owed := ""
	if stopped { // else nothing is owed yet, and docker is not asked
		owed = runner.CleanupOwed(d, state)
	}
	if owed != "" {
		row.owed = copied == ""
		how := ""
		if held := runner.HeldNote(d); row.left == nil && held != "" {
			how = ". First do what " + held + " says"
		} else if row.left == nil { // else its own line has the command
			how = fmt.Sprintf(goesOn, filepath.Base(d))
		}
		if elsewhere = copied != ""; !elsewhere {
			cleanup = append(cleanup, filepath.Base(d)+": "+owed+how)
		}
	}
	if src := util.S(util.Get(state, "paths", "workspace")); isDir(src) && row.stages["execute"] != nil && src != util.Get(state, "archived", "workspace") && !runner.TheirFolder(state) && !util.Truthy(state["files_gone"]) {
		if s := row.stages["archive"]; s == "interrupted" || s == "error" && util.Get(state, "archived", "workspace") == nil {
			elsewhere, named = elsewhere || copied != "", true
			row.note = filepath.Base(d) + ": the worker's files are still in " + src + "; move them into the run folder with `ajx run <trial> --runs " + filepath.Base(d) + "`"
			if util.Get(state, "environment_cleanup", "status") == "deferred_teardown" {
				row.note = filepath.Base(d) + ": the worker's files stay in " + src + " until its teardown ended well, which may need them" + render.AfterStep(state) + ": `ajx run <trial> --runs " +
					filepath.Base(d) + " --stages teardown,release,render,archive" + render.ByHand(state) + "`" + goesTo(src)
			} else if state["workspace_kept"] == true {
				row.note = filepath.Base(d) + ": the worker's files stay in " + src + ", as asked with --keep-workspace"
			} else if util.Truthy(state["workspace_waits"]) && render.TeardownGone(state) {
				row.note = filepath.Base(d) + ": the worker's files stay in " + src + ": its teardown did not end well, and its container is gone. Once you removed yourself " +
					"what it made: `ajx run <trial> --runs " + filepath.Base(d) + " --stages " + runner.ByHandStages + "`" + goesTo(src)
			} else if util.Truthy(state["workspace_waits"]) { // a plain rerun leaves them there again
				waits := util.OrStr(strings.Join(util.Strings(state["workspace_waits"]), ","), "teardown") // an older ajx kept no names
				by := ""
				if waits == "teardown" { // the flag goes with no checks
					by = render.ByHand(state)
				}
				row.note = filepath.Base(d) + ": the worker's files stay in " + src + " until its " + strings.ReplaceAll(waits, ",", " and ") +
					" ended well, which may need them" + render.AfterStep(state) + ": `ajx run <trial> --runs " + filepath.Base(d) + " --stages " + waits + ",render" + by + "`" + goesTo(src)
			}
		}
	}
	if held := runner.HeldNote(d); held != "" && row.note != "" { // no command comes before that
		row.note = filepath.Base(d) + ": the worker's files are held: your sign-in was moved or changed. First do what " + held + " says"
	}
	if !row.bad && reportCut(row) && runner.HeldNote(d) == "" {
		row.bad = true
		row.note = filepath.Base(d) + ": stopped before its report was written; finish it with `ajx run <trial> --runs " + filepath.Base(d) + "`"
	}
	if older != "" { // one advice: what else is not confirmed follows from it
		row.older, row.bad, row.redo, row.note, cleanup = true, true, false, "", nil
		if row.left == nil { // else that line says it
			cleanup = []string{filepath.Base(d) + ": " + older}
		}
	}
	if left := render.LeftContainer(row.state, filepath.Base(d)); left != "" && copied != "" {
		elsewhere = true
	} else if left != "" {
		row.redo = false // one advice: this line has the command
		cleanup = append(cleanup, filepath.Base(d)+": "+left)
	}
	if !named && copied == "" && older == "" {
		home := util.S(util.Get(state, "paths", "workspace"))
		var in []string
		if isDir(home) && state["workspace_changed"] != nil && util.Get(state, "archived", "workspace") == home { // it could not be moved
			in = append(in, home)
		}
		in = append(in, runner.ChangedFolders(state)...)
		if len(in) > 0 {
			row.changed = filepath.Base(d) + ": what changed, or may have changed, in its workspace after ajx had worked there is in "
			if in[0] == home {
				row.changed = filepath.Base(d) + ": its workspace is not in the reports. To try that again: `ajx run <trial> --runs " + filepath.Base(d) + " --stages archive,render`. All that is left of it is in "
			}
			row.changed += strings.Join(in, " and ") + "; keep what you need of it, then delete that folder"
		}
	}
	if row.liveness != "running" {
		row.servers = runner.LeftRunning(row.state, d)
	}
	if copied != "" {
		row.redo = false
		if elsewhere || row.left != nil || row.servers != "" { // one line says it, instead of advice that is refused here
			row.bad, row.servers, row.note, cleanup = true, "", "", nil
			if row.left == nil {
				row.note = copied
			}
		}
	}
	seen := lastWord(d)
	verify := util.ReadMap(filepath.Join(seen, "verify.json"))
	outcome := verify["outcome"]
	if !util.Truthy(outcome) {
		outcome = util.ReadMap(filepath.Join(seen, "run.json"))["task_outcome_verified"]
	}
	row.outcome, row.problem = envcheck.TaskOutcome(outcome, state), envcheck.WorkerProblem(state)
	if util.Truthy(outcome) {
		row.verified = spec.PyStr(row.outcome)
	}
	judged := row.outcome
	if row.outcome == "worker_failed" {
		row.verified += ": " + row.problem + "; " + envcheck.ChecksProveNothing
	} else if row.verified != "" && util.Truthy(util.Get(state, "execute", "argument_problem")) {
		row.verified += ": " + row.problem
		judged = nil // the worker's problem is said once
	}
	if row.outcome == "check_cut" {
		row.verified += ": " + spec.NameOutputOf(filepath.Dir(filepath.Dir(d)), envcheck.CheckCut)
	}
	if row.outcome != "check_cut" { // the earlier checks do not count, nor does what they met
		row.authErrs = util.Strings(verify["checks_with_auth_errors"])
	}
	if row.outcome != "check_cut" {
		row.lacking = util.Strings(verify["checks_without_program"])
	}
	row.notes = envcheck.CheckNotes(verify, state)
	row.doubt = envcheck.VerdictDoubt(row.outcome, len(row.authErrs), verify, state)
	if beside := envcheck.VerdictDoubt(judged, len(row.authErrs), nil, state); beside != "" {
		row.verified += " (" + beside + ")"
	}
	if n := len(util.List(verify["checks_not_made"])); n > 0 && row.outcome != "check_cut" {
		row.verified += fmt.Sprintf(" (%d check(s) could not be made)", n)
	}
	if row.side = envcheck.CheckSide(verify, state); row.side != "" {
		row.verified += " [" + row.side + "]"
	}
	var gone []string
	for _, c := range util.Maps(verify["checks"]) {
		if util.Truthy(c["no_program"]) && row.outcome != "check_cut" {
			gone = append(gone, util.Str(c["name"])+": "+util.Str(c["no_program"]))
		}
	}
	for _, told := range []struct {
		words string
		notes []string
	}{{"; in doubt: check ", row.notes}, {"; check ", gone}} {
		if len(told.notes) > 0 {
			row.verified += told.words + util.Clip(told.notes[0], 400)
		}
		if len(told.notes) > 1 {
			row.verified += fmt.Sprintf(" (and %d more: verify.json)", len(told.notes)-1)
		}
	}
	return row, cleanup, nil
}

// nobodys: no ajx is at work in the output folder, and none was when state was
// read. A run holds the lock from before its first mark to after its last, so
// marks that are the same before and after the lock was seen free (liveness)
// are nobody's any more.
func nobodys(dir string, state util.M, liveness string) bool {
	if liveness != "unlocked" && liveness != "stale" {
		return false
	}
	again, err := runStateOf(dir, nil)
	return err == nil && util.PyJSON(again["stages"]) == util.PyJSON(state["stages"])
}

// projectLines say what changed in the project's folder while the attempts ran, and what of it is not back.
func projectLines(rows []runRow, out string, sp util.M) []string {
	var ids []string
	var states []util.M
	live := false
	for _, row := range rows {
		ids, states, live = append(ids, filepath.Base(row.dir)), append(states, row.state), live || row.liveness == "running"
	}
	if sp == nil {
		sp = runner.TrialOnRecord(out)
	}
	return runner.ProjectLines(sp, ids, states, live)
}

func countBad(rows []runRow) int {
	n := 0
	for _, r := range rows {
		if r.note != "" || r.owed || r.older {
			n++
		}
		for i, s := range runner.Stages {
			v := util.S(r.stages[s])
			if v == "error" || v == "interrupted" || (r.marks[i] == "AUTH" || r.marks[i] == "FAIL" || r.marks[i] == "SKIP" || r.marks[i] == "HELD") ||
				(s == "teardown" && r.marks[i] == "INT") {
				n++
			}
		}
	}
	return n
}

// repair is Abandoned.Repair for a command that pastes from any folder.
func repair(left *runner.Abandoned, path, out, runID string, sp util.M, image func() string) string {
	if sp == nil {
		path = util.S(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["trial_file"])
		if isFile(path) {
			sp, _ = spec.Load(path, spec.LoadOpts{CleanupOnly: true})
		}
	} else if isDir(path) {
		path = filepath.Join(path, "trial.toml")
	}
	abs := func(p string) string {
		if full, err := filepath.Abs(p); err == nil {
			return full
		}
		return p
	}
	if !isFile(path) {
		return left.Repair(nil, "", abs(out), runID, false, "")
	}
	own := realDir(util.S(util.Get(sp, "trial", "output_dir"))) == realDir(out)
	full, err := spec.Load(path, spec.LoadOpts{})
	if err != nil { // no change of the trial: the file, or what it needs here, has to be put right first
		return err.Error() + ". " + left.Repair(nil, abs(path), abs(out), runID, own, "")
	}
	util.MapOr(full["trial"])["output_dir"] = abs(out)
	err = runner.DoctorOutputError(full)
	refused := ""
	if runner.TrialRefused(err) && !runner.FinishesAttempt(full, runner.InputsSince(full), runID) {
		refused = "The trial"
	} else if err == nil {
		refused = image()
	}
	return left.Repair(sp, abs(path), abs(out), runID, own, refused)
}

// neverStarted is what WhyNotStarted says of the attempt of a row; "" beside a
// line that says more: it was abandoned, or its older worker may still run.
func neverStarted(sp util.M, row runRow, refused func() string) string {
	if sp == nil || row.left != nil || row.older || row.liveness == "running" || row.liveness == "unknown" {
		return ""
	}
	plan, err := spec.RunPlan(sp, nil)
	if err != nil {
		return ""
	}
	for _, it := range plan {
		if fmt.Sprintf("%s-r%d", util.Str(it.Cell["id"]), it.Rep) != filepath.Base(row.dir) {
			continue
		}
		n := runner.WhyNotStarted(sp, it.Cell, it.Rep)
		if n == nil {
			return ""
		}
		if refused() != "" { // a run refuses this folder, also without that attempt
			return n.RunID + ": its worker never starts: " + n.Why + ". For a fresh attempt, use a new output_dir"
		}
		return n.Text()
	}
	return ""
}

func clip7(s string) string { return util.Clip(s, 7) }

// runsElsewhere names a run of this trial that works in another folder than out,
// because a link that led there was removed or changed under it; "": none.
func runsElsewhere(out string, live util.M) string {
	at := util.S(live["output_dir"])
	if live["state"] != "running" || at == "" || at == spec.Resolve(out) {
		return ""
	}
	return fmt.Sprintf("ajx (pid %s) is running this matrix now%s while it ran. Stop it or wait before you start another.",
		util.Str(live["pid"]), runner.BesideWhy(out, util.M{"output": at}))
}

// otherRuns names the runs of this trial file that work in another output folder now.
func otherRuns(out string, sp util.M) string {
	var lines []string
	for _, run := range runner.TrialRuns(out, util.S(sp["_output_name"])) {
		text := runner.TrialRunText(run)
		lines = append(lines, strings.ToUpper(text[:1])+text[1:]+".")
	}
	return strings.Join(lines, "\n")
}

// namer completes the commands in a line; a trial file that was given names out itself.
func namer(out string, sp util.M) func(string) string {
	if sp != nil {
		return func(text string) string { return text }
	}
	return func(text string) string { return spec.NameOutputOf(out, text) }
}

// leftWorkers says that an agent of a killed ajx may still run and that no attempt
// here tells of it; "": none is known.
func leftWorkers(out string, sp util.M) string {
	problem, call := "", ""
	if sp == nil {
		problem, call = runner.LeftTexts(out, "", "", false)
	} else {
		problem, call = runner.LeftProblem(sp)
	}
	return strings.TrimSpace(problem + " " + call)
}

// noRunsYet explains an empty table and, for a trial file, names the next commands.
func noRunsYet(path, out string, sp util.M) string {
	if live := statusRunner(out, sp); live["state"] == "running" {
		if line := runsElsewhere(out, live); line != "" {
			return line
		}
		return fmt.Sprintf("No runs recorded here, but ajx (pid %s) is running this matrix now: it has just started, or its output "+
			"folder was removed or replaced while it ran. Stop it or wait before you start another.", util.Str(live["pid"]))
	}
	if sp == nil {
		return "No runs yet."
	}
	if other := otherRuns(out, sp); other != "" {
		return "No runs recorded here. " + other
	}
	if isDir(path) {
		path = filepath.Join(path, "trial.toml")
	}
	// absolute, so the commands paste from any folder
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return "No runs yet. Check the plan with: " + initCommand("validate", path) +
		"\nWhen ready and authorized, start with: " + initCommand("run", path)
}

// status prints the table; after a cleanup it does not look at the agent profiles' skills (spec.Today).
func status(path string, tail int, skills bool) (int, error) {
	out, sp, err := outputOf(path)
	if err != nil {
		return 2, err
	}
	dirs, err := statusRunDirs(out, sp)
	if err != nil {
		return 2, err
	}
	header := fmt.Sprintf("%-20s ", "run")
	var cols []string
	for _, s := range runner.Stages {
		cols = append(cols, fmt.Sprintf("%7s", clip7(s)))
	}
	outln(header + strings.Join(cols, " ") + "  verified")
	left := leftWorkers(out, sp)
	if left != "" && len(dirs) == 0 {
		outln("No runs recorded here, but " + left)
	} else if left != "" {
		outln(left)
	} else if len(dirs) == 0 {
		outln(noRunsYet(path, out, sp))
	} else if line := runsElsewhere(out, statusRunner(out, sp)); line != "" {
		outln(line)
	}
	if other := otherRuns(out, sp); other != "" && (len(dirs) > 0 || left != "") {
		outln(other)
	}
	if problem := util.S(statusRunner(out, sp)["problem"]); problem != "" {
		outln(problem + ".")
	}
	var rows []runRow
	var cleanup []string
	name := namer(out, sp)
	trial := trialOf(out, sp)
	since := inputsSince(out, trial, skills)
	image, refuses := runRefuses(trial, since)
	asked := runner.InQuestion(out)
	for _, d := range dirs {
		refused := refuses(d)
		row, c, err := readRun(d)
		if err != nil {
			return 1, err
		}
		if slices.Contains(asked, filepath.Base(d)) {
			row.verified = "in question"
		}
		rows = append(rows, row)
		for _, line := range c {
			cleanup = append(cleanup, onlyCleansUp(line, d, trial, refused))
		}
		var marks []string
		for _, m := range row.marks {
			marks = append(marks, fmt.Sprintf("%7s", m))
		}
		outln(fmt.Sprintf("%-20s ", filepath.Base(d)) + strings.Join(marks, " ") + "  " + row.verified)
		for _, active := range activeStages(row, time.Now()) {
			elapsed := "unknown"
			if seconds, ok := util.Num(active["elapsed_seconds"]); ok {
				elapsed = fmt.Sprintf("%.1fs", seconds)
			}
			outf("  %s: started %s; elapsed %s (runner: %s)\n",
				util.S(active["stage"]), util.Str(util.Or(active["started_at"], "unknown")), elapsed, row.liveness)
		}
		if row.changed != "" {
			outln("  " + name(row.changed))
		}
		if row.note != "" {
			outln("  " + name(onlyCleansUp(row.note, d, trial, refused)))
		}
		if trial != nil && row.liveness != "running" && row.liveness != "unknown" {
			if text := runner.WaitsForVariable(trial, filepath.Base(d)); text != "" {
				outln("  WAITS " + name(text))
			}
		}
		if text := neverStarted(trial, row, refused); text != "" {
			outln("  " + text)
		}
		if note := envcheck.NotRun(util.MapOr(row.state["teardown"])); note != "" {
			outln("  " + filepath.Base(d) + ": " + note)
		}
		if waits := util.S(row.state["checks_wait"]); waits != "" && util.Get(row.state, "teardown", "held_back") == nil { // else the line about the cleanup has it
			outln("  CHECK WAITS " + name(filepath.Base(d)+": "+waits))
		}
		if lost := envcheck.OutputLost(row.state); lost != "" {
			outln("  " + filepath.Base(d) + ": " + lost)
		}
		if row.left != nil {
			outln("  " + row.left.Text(filepath.Base(d), repair(row.left, path, out, filepath.Base(d), sp, image)))
		} else if row.servers != "" {
			outln("  " + name(onlyCleansUp(filepath.Base(d)+": "+row.servers, d, trial, refused)))
		}
	}
	for _, line := range projectLines(rows, out, trial) {
		outln(line)
	}
	for _, line := range cleanup {
		outln("CLEANUP NOT CONFIRMED " + name(line))
	}
	owed := 0
	for i, r := range rows {
		if r.owed {
			owed++
		}
		waits := func() bool { return trial != nil && runner.WaitsForVariable(trial, filepath.Base(dirs[i])) != "" } // and its line has said so
		if r.redo || r.first || r.owed && r.left == nil && !waits() {                                                // the command is refused before this
			if first := runner.BeforeCleanup(trial, filepath.Base(dirs[i])); first != "" {
				outln("First: " + name(first))
			}
		}
	}
	if len(cleanup) == owed {
		// none, or each line says what to do
	} else if !slices.ContainsFunc(rows, func(r runRow) bool { return r.redo }) {
		outln("Resources the task created may still exist: check for them by hand.")
	} else {
		outln(name("Resources the task created may still exist. A plain rerun repeats this cleanup only when the worker never started. After fixing the cause: " +
			"ajx run <trial> --runs <attempt> --stages teardown,render " +
			"(with an environment profile: --stages teardown,release,render,archive)"))
	}
	if c := since; c != nil {
		if len(c.Changed) > 0 {
			outln(changedLine(spec.InputList(c.Changed)))
		}
		for _, line := range c.UnsureLines() {
			outln(line)
		}
		for _, line := range []string{runner.VersionLine(runner.ProductVersions(trialOf(out, sp))), runner.ImageLine(runner.Images(trialOf(out, sp)))} {
			if line != "" {
				outln(line)
			}
		}
	}
	if tail > 0 {
		statusTail(sp, rows, tail)
	}
	if countBad(rows) > 0 || left != "" || runner.Unsettled(out) {
		return 1, nil
	}
	return 0, nil
}

// statusDoc is the --json form of status (tail nil = no events).
func statusDoc(path string, tail *int, skills bool) (int, util.M, error) {
	out, sp, err := outputOf(path)
	if err != nil {
		return 2, nil, err
	}
	dirs, err := statusRunDirs(out, sp)
	if err != nil {
		return 2, nil, err
	}
	doc := util.M{"schema_version": SchemaVersion, "command": "status", "output_dir": out, "stages": strs(runner.Stages),
		"runner": statusRunner(out, sp)}
	if other := otherRuns(out, sp); other != "" {
		doc["other_runs"] = other
	}
	var runs []any
	var cleanup []any
	var rows []runRow
	name := namer(out, sp)
	trial := trialOf(out, sp)
	since := inputsSince(out, trial, skills)
	image, refuses := runRefuses(trial, since)
	asked := runner.InQuestion(out)
	for _, d := range dirs {
		refused := refuses(d)
		row, c, err := readRun(d)
		if err != nil {
			return 1, nil, err
		}
		if slices.Contains(asked, filepath.Base(d)) {
			row.outcome = nil
		}
		rows = append(rows, row)
		for _, line := range c {
			cleanup = append(cleanup, name(onlyCleansUp(line, d, trial, refused)))
		}
		confirmed := row.teardown == "ok" && row.stages["teardown"] == "done" &&
			row.stages["execute"] != "running" &&
			(row.stages["execute"] != "interrupted" || util.WorkerSettled(row.state))
		if util.WorkerMayRun(row.state) || row.owed {
			confirmed = false
		}
		if util.Truthy(row.state["environment"]) && util.Get(row.state, "environment_cleanup", "confirmed") != true {
			confirmed = false
		}
		rec := util.M{"run_id": filepath.Base(d), "dir": d, "stages": row.stages, "marks": strs(row.marks),
			"verified": row.outcome, "check_side": nilIfEmpty(row.side), "worker_problem": nilIfEmpty(row.problem), "checks_with_auth_errors": strs(row.authErrs), "checks_without_program": strs(row.lacking), "check_notes": strs(row.notes), "teardown_status": nilIfEmpty(row.teardown),
			"cleanup_confirmed": confirmed, "cleanup_note": nilIfEmpty(envcheck.NotRun(util.MapOr(row.state["teardown"]))), "started": row.started, "runner_state": row.liveness, "left_running": nilIfEmpty(name(onlyCleansUp(row.servers, d, trial, refused))), "stage_errors": stageErrors(row.state),
			"active_stages": activeStages(row, time.Now()), "output_lost": nilIfEmpty(envcheck.OutputLost(row.state)), "never_started": nilIfEmpty(neverStarted(trial, row, refused)), "abandoned": nil, "project_folder": nil}
		if record := util.Map(row.state["project_folder"]); record != nil {
			rec["project_folder"] = record
		}
		if row.left != nil {
			rec["abandoned"] = util.M{"stage": row.left.Stage, "worker": row.left.Worker, "left": strs(row.left.Left), "cleanup": row.left.Cleanup,
				"text": row.left.Text(filepath.Base(d), repair(row.left, path, out, filepath.Base(d), sp, image))}
		}
		if tail != nil && *tail > 0 {
			rec["events"] = tailEvents(sp, row, *tail)
		}
		runs = append(runs, rec)
	}
	if runs == nil {
		runs = []any{}
	}
	if cleanup == nil {
		cleanup = []any{}
	}
	code := 0
	left := leftWorkers(out, sp)
	if countBad(rows) > 0 || left != "" || runner.Unsettled(out) {
		code = 1
	}
	doc["left_worker"] = nilIfEmpty(left)
	// null: this folder has no record to compare with, or its trial file is gone
	doc["changed_since"], doc["unsure_since"] = nil, nil
	if c := since; c != nil && (c.Record != nil || c.Older || len(c.Changed) > 0) {
		doc["changed_since"], doc["unsure_since"] = changedList(c), strs(c.UnsureLines())
		if versions := runner.ProductVersions(trialOf(out, sp)); len(versions) > 0 {
			doc["product_versions"] = strs(versions)
		}
		if images := runner.Images(trialOf(out, sp)); len(images) > 0 {
			doc["images"] = strs(images)
		}
	}
	doc["project_changed"] = strs(projectLines(rows, out, trial))
	doc["runs"] = runs
	doc["cleanup_not_confirmed"] = cleanup
	doc["ok"] = code == 0
	doc["exit_code"] = code
	return code, doc, nil
}

// The stage marker is the only progress signal shared by every adapter.
// Elapsed time measures that marker's age, not model progress or completion.
// Liveness is reported separately; a stale lock is never shown as active.
func activeStages(row runRow, now time.Time) []util.M {
	active := []util.M{}
	for _, stage := range runner.Stages {
		if row.stages[stage] != "running" {
			continue
		}
		record := util.MapOr(util.Get(row.state, "stages", stage))
		start := util.Or(record["started_at"], record["at"])
		item := util.M{"stage": stage, "started_at": start, "elapsed_seconds": nil}
		if at, err := util.ParseTS(util.S(start)); err == nil && !at.After(now) {
			item["elapsed_seconds"] = float64(now.Sub(at).Milliseconds()) / 1000
		}
		active = append(active, item)
	}
	return active
}

func stageErrors(state util.M) []any {
	out := []any{}
	stages := util.MapOr(state["stages"])
	for _, s := range runner.Stages {
		rec := util.MapOr(stages[s])
		if util.S(rec["status"]) == "error" {
			out = append(out, util.M{"stage": s, "error": rec["error"]})
		}
	}
	return out
}

// runHarness is the run's harness adapter: the trial cell's when a trial
// file was given, else the name the run recorded.
func runHarness(sp util.M, runDir string) (plugin.Harness, string) {
	name := ""
	base := filepath.Base(runDir)
	if sp != nil {
		for _, cell := range util.Maps(sp["cells"]) {
			prefix := util.Str(cell["id"]) + "-r"
			if rest, ok := strings.CutPrefix(base, prefix); ok && isDigits(rest) {
				h, err := spec.HarnessFor(sp, util.S(cell["harness"]))
				if err != nil {
					return nil, fmt.Sprintf("harness %s unavailable: %s", spec.Repr(util.S(cell["harness"])), err)
				}
				return h, ""
			}
		}
	}
	name = util.S(util.Get(util.ReadMap(filepath.Join(runDir, "run.json")), "agent", "harness_name"))
	if name == "" {
		name = util.S(util.Get(util.ReadMap(filepath.Join(runDir, "environment.json")), "harness", "name"))
	}
	if name == "" {
		return nil, "harness unknown: no trial cell matches this run and it records no harness yet"
	}
	h, err := plugin.NewHarness(name)
	if err != nil {
		return nil, fmt.Sprintf("harness %s unavailable: KeyError: %s", spec.Repr(name), err)
	}
	return h, ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	_, err := strconv.Atoi(s)
	return err == nil && !strings.ContainsAny(s, "+- ")
}

func clock(at any) string {
	s := util.Str(at)
	if s == "" {
		return "--:--:--"
	}
	t, err := util.ParseTS(s)
	if err != nil {
		return "--:--:--"
	}
	return t.Local().Format("15:04:05")
}

func progress(h plugin.Harness, runDir string, limit int) (events []util.M, problem string) {
	defer func() {
		if r := recover(); r != nil {
			events, problem = nil, fmt.Sprintf("progress unavailable: %v", r)
		}
	}()
	evs := h.Progress(runDir, "execute", limit)
	if len(evs) > limit {
		evs = evs[len(evs)-limit:]
	}
	return evs, ""
}

func tailTargets(rows []runRow) []runRow {
	var running []runRow
	for _, r := range rows {
		if util.S(util.Get(r.state, "stages", "execute", "status")) == "running" {
			running = append(running, r)
		}
	}
	if len(running) > 0 {
		return running
	}
	return rows
}

func statusTail(sp util.M, rows []runRow, limit int) {
	for _, r := range tailTargets(rows) {
		outf("\n%s: last %d worker events (execute)\n", filepath.Base(r.dir), limit)
		h, why := runHarness(sp, r.dir)
		if h == nil {
			outf("  (%s)\n", why)
			continue
		}
		events, problem := progress(h, r.dir, limit)
		if problem != "" {
			outf("  (%s)\n", problem)
			continue
		}
		if len(events) == 0 {
			outln("  (no worker events recorded)")
		}
		for _, ev := range events {
			kind := util.Clip(util.Str(util.Or(ev["kind"], "")), 5)
			outf("  %s %-5s %s\n", clock(ev["at"]), kind, util.OneLine(util.Str(ev["text"]), 200))
		}
	}
}

func tailEvents(sp util.M, r runRow, limit int) any {
	h, why := runHarness(sp, r.dir)
	if h == nil {
		return util.M{"unavailable": why}
	}
	events, problem := progress(h, r.dir, limit)
	if problem != "" {
		return util.M{"unavailable": problem}
	}
	out := []any{}
	for _, ev := range events {
		out = append(out, util.M{"at": ev["at"], "kind": ev["kind"], "text": ev["text"]})
	}
	return out
}
