package console

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ---------------------------------------------------------------- one yes, what it starts

// CheckQuote refuses an approval without words: `--quote ""` (an unset variable in a script), or one
// that holds only spaces or characters nobody sees, is not the user's yes.
func CheckQuote(quote string) error {
	for _, r := range quote {
		if !unicode.IsSpace(r) && !unicode.In(r, unicode.Z, unicode.Cc, unicode.Cf) {
			return nil
		}
	}
	return Errorf("--quote is empty, so nothing was started. Ask the user, then pass their own words.")
}

// AttemptList names attempts in a sentence: at most six, then how many more.
func AttemptList(ids []string) string {
	if len(ids) > 6 {
		return strings.Join(ids[:6], ", ") + fmt.Sprintf(" and %d more", len(ids)-6)
	}
	return strings.Join(ids, ", ")
}

// Agents is "1 agent (a-r4)" or "2 agents (a-r4, b-r4)".
func Agents(ids []string) string {
	switch len(ids) {
	case 0:
		return "no agent"
	case 1:
		return "1 agent (" + ids[0] + ")"
	}
	return fmt.Sprintf("%d agents (%s)", len(ids), AttemptList(ids))
}

func repetitions(sp M) int { return util.Int(util.Get(sp, "trial", "repetitions"), 1) }

// plannedReps is the number of attempts the person planned. Run again raises `repetitions` for each
// attempt it adds; a fresh folder starts over with what was planned, unless somebody set the number
// after that.
func plannedReps(sp M, entries []M) int {
	now, undone := repetitions(sp), 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		kind := util.S(e["kind"])
		if undone > 0 && (kind == "attempt_added" || kind == "fresh_output") {
			undone-- // AJX took this edit back
			continue
		}
		switch kind {
		case "again_undone":
			undone++
		case "attempt_added":
			if n, ok := intOf(e["planned"]); ok && n > 0 && util.Int(e["repetitions"], 0) == now {
				return n
			}
			return now
		case "trial_edited", "fresh_output":
			return now
		case "settings_changed", "plan_changed":
			for _, c := range util.List(e["changes"]) {
				if strings.Contains(pstr(c), "attempts") {
					return now
				}
			}
		}
	}
	return now
}

// againRuns is what run again starts a worker for, one attempt for each worker of the plan, and the
// `repetitions` it writes. A new attempt in the same folder takes the first number above the plan that is
// free for every worker: each number that it leaves out is planned from then on, see laterRuns.
func againRuns(sp M, out, mode string, entries []M) (int, []string) {
	if sp == nil {
		return 0, []string{}
	}
	if mode != "same-folder" {
		reps := plannedReps(sp, entries)
		return reps, orNone(plannedIDs(withReps(sp, reps)))
	}
	for n := repetitions(sp) + 1; n <= maxAttempts; n++ {
		if ids := numbered(sp, n); !slices.ContainsFunc(ids, func(id string) bool { return !isFree(sp, out, id) }) {
			return n, orNone(ids)
		}
	}
	return maxAttempts + 1, []string{}
}

// numbered names the attempt n of each worker.
func numbered(sp M, n int) []string {
	return slices.DeleteFunc(plannedIDs(withReps(sp, n)), func(id string) bool { return !strings.HasSuffix(id, fmt.Sprintf("-r%d", n)) })
}

// isFree: no worker began the attempt id, and its folder, when there is one, has nothing of the person.
func isFree(sp M, out, id string) bool {
	dir := filepath.Join(out, "runs", id)
	if entries, _ := os.ReadDir(dir); !isFile(filepath.Join(dir, "state.json")) &&
		slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != ".gitignore" || !util.IgnoreMarked(dir) }) {
		return false
	}
	return util.Truthy(runView(sp, out, id, false, 0)["to_start"])
}

// laterRuns is what run again here plans beside its own attempts, for its `repetitions` is a count: the
// attempts below their number that nobody planned and that are not done. It starts none of them, and the next
// run does. agents: those get a worker. reports: only their report calls a model, also after its last try failed.
func laterRuns(sp M, out string, reps int) (agents, reports []string) {
	for n := repetitions(sp) + 1; sp != nil && n < min(reps, maxAttempts+1); n++ {
		for _, id := range numbered(sp, n) {
			if isFree(sp, out, id) {
				agents = append(agents, id)
			} else if r := runView(withReps(sp, n), out, id, true, 0); !util.Truthy(r["to_start"]) && util.Truthy(r["report_calls"]) {
				reports = append(reports, id)
			}
		}
	}
	return agents, reports
}

// laterSays is laterRuns in words, "" when there is none.
func laterSays(sp M, out string, reps int) string {
	agents, reports := laterRuns(sp, out, reps)
	if len(agents)+len(reports) == 0 || reps > maxAttempts {
		return ""
	}
	does := []string{}
	if len(agents) > 0 {
		does = append(does, "starts "+Agents(agents))
	}
	if len(reports) > 0 {
		does = append(does, "finishes the report for "+AttemptList(reports))
	}
	return fmt.Sprintf("Later, the next Resume, `ajx run` or `ajx ci` also %s, because the plan then goes up to attempt %d.", strings.Join(does, " and "), reps)
}

// Later is what `ajx console again --same-folder` plans beside what it starts, in words; "" when there is nothing.
func Later(trial string) string {
	trial, err := TrialFile(trial)
	if err != nil {
		return ""
	}
	sp, _ := load(trial)
	out := outputDir(trial, sp)
	reps, _ := againRuns(sp, out, "same-folder", nil)
	return laterSays(sp, out, reps)
}

// maxAttempts is the most attempts a worker can have in one output folder.
const maxAttempts = 50

// wouldStart is what the page's button starts when it is pressed now: "" is Start, else a mode of run again.
// restart: the run is stopped first.
func wouldStart(trial, mode string, restart bool) []string {
	sp, _ := load(trial)
	out := outputDir(trial, sp)
	entries, _ := readEntries(trial, 0)
	ids := []string{}
	if mode != "" {
		_, ids = againRuns(sp, out, mode, entries)
	}
	if mode == "" || restart && mode == "same-folder" {
		key, left := "to_start", []string{}
		if restart {
			key = "after_stop"
		}
		for _, r := range runViews(sp, out, 0) {
			if util.Truthy(r["planned"]) && util.Truthy(r[key]) {
				left = append(left, pstr(r["id"]))
			}
		}
		ids = append(left, ids...)
	}
	return ids
}

// toldOther refuses a press on a button whose page named other agents than it would start by now.
// No `starts` in body: the caller named none. later: laterSays now. kept: what did not happen.
func toldOther(body M, now []string, later, kept string) error {
	told, says := body["starts"], body["later"]
	if (told == nil || util.PyJSON(told) == util.PyJSON(now)) && (says == nil || says == later) {
		return nil
	}
	if later != "" {
		later += " "
	}
	return &Error{Status: 409, Extra: M{"starts": now}, Msg: kept + "the attempts moved on since the page showed what this starts. " +
		"It is now " + Agents(now) + ". " + later + "Look at the numbers, then press again."}
}

func tooMany() error {
	return Errorf("this output folder has no room for another attempt: %d per worker is the most. Run again in a fresh folder.", maxAttempts)
}

func orNone(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// namedOnly is the journal's note that a run takes only these attempts; nil when it takes all that are left.
func namedOnly(ids []string) any {
	if len(ids) == 0 {
		return nil
	}
	return ids
}

func withReps(sp M, reps int) M {
	next, trial := util.Copy(sp), util.Copy(util.MapOr(sp["trial"]))
	trial["repetitions"] = int64(reps)
	next["trial"] = trial
	return next
}

// Starts says what a yes would start now: the attempts a start runs, those run again adds in this
// folder, those a fresh folder gets, and the attempts whose report a start finishes. Empty when the
// trial cannot be read; the start itself then says why.
func Starts(trial string) (start, same, fresh, reports []string) {
	trial, err := TrialFile(trial)
	if err != nil {
		return nil, nil, nil, nil
	}
	sp, _ := load(trial)
	if sp == nil {
		return nil, nil, nil, nil
	}
	out := outputDir(trial, sp)
	entries, _ := readEntries(trial, 0)
	view := outputView(sp, out, runViews(sp, out, 0))
	_, same = againRuns(sp, out, "same-folder", entries)
	_, fresh = againRuns(sp, out, "fresh-folder", entries)
	return util.Strings(view["to_start"]), same, fresh, util.Strings(view["pending_reports"])
}

// EndOutput is the output folder, and its other name, of a trial whose left
// worker is to be ended. The trial need not load for that: its prompt or its
// files can be gone with the reports.
func EndOutput(trial, output string) (out, name string, err error) {
	if trial, err = TrialFile(trial); err != nil {
		return "", "", err
	}
	if len(rawTOML(trial)) == 0 {
		if _, err := spec.Load(trial, spec.LoadOpts{}); err != nil { // it says why the file cannot be read
			return "", "", err
		}
	}
	if output == "" {
		return configuredOutput(trial, nil), lockName(trial), nil
	}
	out, err = filepath.Abs(output)
	return out, spec.OutputName(trial, out), err
}

// StartSays is what `ajx console start` says before it starts: the agents, and
// every model call that the start can make.
func StartSays(trial string) string {
	runs, _, _, reports := Starts(trial)
	line := "this starts " + Agents(runs)
	if len(reports) > 0 {
		line += " and finishes the report for " + AttemptList(reports)
	}
	if trial, err := TrialFile(trial); err == nil {
		if sp, _ := load(trial); sp != nil {
			out := outputDir(trial, sp)
			if calls := util.S(util.Get(outputView(sp, out, runViews(sp, out, 0)), "start_calls", "text")); calls != "" {
				line += ". " + strings.TrimSuffix(calls, ".")
			}
		}
	}
	return line
}

// ---------------------------------------------------------------- a start that its process did not live to make

const dropped = "%s before the run began, so nothing was started"

// droppedStart is a start somebody asked for that neither ran nor was refused: its process, `pid` in
// the entry, has to say which it was before it ends. With a pid: the last one that process owes.
func droppedStart(entries []M, pid any) M {
	var req M
	for _, e := range entries {
		switch util.S(e["kind"]) {
		case "start_requested", "restart_requested", "run_again":
			if e["pid"] != nil && (pid == nil || eq(e["pid"], pid)) {
				req = e
			} else if pid == nil {
				req = nil
			}
		case "approved": // written right before the launch: from there on the run speaks for itself
			req = nil
		case "job_started":
			if e["job"] == "run" {
				req = nil
			}
		case "start_blocked": // not a refusal of somebody else's start
			if req != nil && (eq(e["actor"], req["actor"]) || e["actor"] == "console" && (e["pid"] == nil || eq(e["pid"], req["pid"]))) {
				req = nil
			}
		}
	}
	return req
}

// ownStart is whether this process still owes such a start.
func ownStart(entries []M) bool { return droppedStart(entries, os.Getpid()) != nil }

// recordDropped writes the line for a start that process pid did not make, and removes the text it still checked.
func recordDropped(trial, how string, pid any) {
	record(trial, "console", "start_blocked", M{"reason": fmt.Sprintf(dropped, how), "dropped": true, "pid": pid})
	left, _ := filepath.Glob(filepath.Join(StateDir(trial), "again-"+py(pid)+"-*"))
	for _, path := range left {
		os.Remove(path)
	}
}

// startWaits is whether the console of this trial still owes a start: closing it would drop that.
func startWaits(trial string, entries []M) bool {
	pid := readMap(serverPath(trial))["pid"]
	return pid != nil && droppedStart(entries, pid) != nil
}

// startDropped is the last start when it was dropped, until somebody asks for another; else nil.
func startDropped(entries []M) any {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch util.S(e["kind"]) {
		case "start_blocked":
			if e["dropped"] == true {
				return M{"at": e["at"], "reason": e["reason"]}
			}
			return nil
		case "start_requested", "restart_requested", "run_again":
			return nil
		case "job_started":
			if e["job"] == "run" {
				return nil
			}
		}
	}
	return nil
}

// DroppedSince says whether a start was dropped after the journal's line cursor (`ajx console stop` says so).
func DroppedSince(trial string, cursor int) bool {
	trial, err := watchedTrial(trial)
	if err != nil {
		return false
	}
	entries, _ := readEntries(trial, cursor)
	return startDropped(entries) != nil
}

// JournalCursor is the number of the journal's last line.
func JournalCursor(trial string) int {
	trial, err := watchedTrial(trial)
	if err != nil {
		return 0
	}
	_, n := readEntries(trial, 0)
	return n
}

// gate keeps a closing console from starting anything: a start passes it to edit the trial and launch.
// outer is a gate it has to pass too.
type gate struct {
	mu     sync.Mutex
	closed bool
	passed bool
	outer  *gate
}

// errClosing ends a start of a console that is closing; the closing console writes the line that says so.
var errClosing = errors.New("the console is closing")

func (g *gate) enter() (leave func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	g.mu.Lock()
	leaveOuter, err := func() {}, errClosing
	if !g.closed {
		leaveOuter, err = g.outer.enter()
	}
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	g.passed = true
	return func() { leaveOuter(); g.mu.Unlock() }, nil
}

// close lets nothing through from now on. It reports whether nothing went through before.
func (g *gate) close() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	return !g.passed
}

// restarting is a restart whose new attempt has not begun: it waits for the old run's end, then for the
// setup check. The person can take it back until then.
type restarting struct {
	gate gate            // closed when it is taken back
	ctx  context.Context // ends then, or when the console closes, and the setup check with it
	end  context.CancelFunc
	over chan struct{}
}

func newRestart(a *app) *restarting {
	r := &restarting{gate: gate{outer: &a.gate}, over: make(chan struct{})}
	r.ctx, r.end = context.WithCancel(a.ctx)
	return r
}

func (r *restarting) takenBack() bool {
	r.gate.mu.Lock()
	defer r.gate.mu.Unlock()
	return r.gate.closed && !r.gate.passed
}

// takeBack takes the restart that waits back. It reports whether there was one, and its new attempt had not begun.
func (a *app) takeBack() bool {
	r := a.restart.Load()
	if r == nil || !r.gate.close() {
		return false
	}
	r.end()
	select { // the journal has the line then
	case <-r.over:
	case <-time.After(10 * time.Second):
	}
	return true
}

// ---------------------------------------------------------------- what the plan holds

// planContents is what the page compares to say what changed: the text of the trial file and of the
// task, and a short digest for each starting file and plugin.
func planContents(trial string) (M, error) {
	for try := 0; try < 3; try++ {
		sp, _ := load(trial)
		info, err := PlanInfo(trial, sp)
		if err != nil {
			return nil, err
		}
		text, err := os.ReadFile(trial)
		if err != nil {
			return nil, err
		}
		var prompt []byte
		if pp := promptPath(trial, sp); pp != "" {
			prompt, _ = os.ReadFile(pp)
		}
		res := M{"sha": info["sha"], "trial": strings.ToValidUTF8(string(text), "�"), "prompt": strings.ToValidUTF8(string(prompt), "�"),
			"files": M{}, "plugins": M{}}
		if info["complete"] == true {
			for key, root := range planRoots(trial, sp) {
				res[key] = treeFiles(root)
			}
		}
		if planSha(trial, sp) == util.S(info["sha"]) {
			return res, nil
		}
	}
	return nil, Conflict("the plan is changing right now; look again in a moment")
}

// treeFiles is name -> short digest for the files treeDigest counted in root on its last walk.
func treeFiles(root string) M {
	digestsMu.Lock()
	entries := digests[root].stats
	digestsMu.Unlock()
	out := M{}
	for _, e := range entries {
		name := strings.ToValidUTF8(e.rel, "�")
		if e.link {
			out[name] = "-> " + strings.ToValidUTF8(e.target, "�")
			continue
		}
		data, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(e.rel)))
		out[name] = util.Clip(sha256Hex(data), 12)
	}
	return out
}

// ---------------------------------------------------------------- run again's own edit

// againEdit is the trial file as run again wants it. It is written only when the run starts: the setup
// check before that reads this text from a file of its own, so a refusal has nothing to take back.
type againEdit struct {
	text, kind string
	fields     M
}

// newAttempt adds one attempt for each worker to this output folder.
func newAttempt(trial string, sp M, text string, entries []M) (againEdit, error) {
	before := repetitions(sp)
	out := outputDir(trial, sp)
	reps, _ := againRuns(sp, out, "same-folder", entries)
	if reps > maxAttempts {
		return againEdit{}, tooMany()
	}
	text, err := SetValue(text, "trial", "repetitions", int64(reps), 0)
	changes := []any{fmt.Sprintf("attempts %d -> %d", before, reps)}
	if later := laterSays(sp, out, reps); later != "" {
		changes = append(changes, later)
	}
	return againEdit{text: text, kind: "attempt_added", fields: M{"changes": changes,
		"repetitions": reps, "planned": plannedReps(sp, entries)}}, err
}

// newFolder points output_dir at a new, empty folder next to the current one, with the attempts that
// were planned: those run again added to the old folder are not repeated.
func newFolder(trial string, sp M, text string, entries []M) (againEdit, error) {
	current := outputDir(trial, sp)
	name := stampRe.ReplaceAllString(filepath.Base(current), "") + time.Now().Format("-20060102-150405")
	target := filepath.Join(filepath.Dir(current), name)
	value, err := filepath.Rel(filepath.Dir(trial), target)
	if err != nil {
		value = target
	}
	if text, err = SetValue(text, "trial", "output_dir", value, 0); err != nil {
		return againEdit{}, err
	}
	fields := M{"output_dir": value, "from": leftFolder(trial, current)}
	if reps := plannedReps(sp, entries); reps != repetitions(sp) {
		if text, err = SetValue(text, "trial", "repetitions", int64(reps), 0); err != nil {
			return againEdit{}, err
		}
		fields["attempts"] = reps
	}
	return againEdit{text: text, kind: "fresh_output", fields: fields}, nil
}

func buildAgain(trial, mode string, sp M, text string, entries []M) (againEdit, error) {
	if mode == "same-folder" {
		return newAttempt(trial, sp, text, entries)
	}
	return newFolder(trial, sp, text, entries)
}

// checkAgain runs the setup check for the trial as the edit makes it. What it finds is kept for the plan
// the person named, so the page shows it and its warnings can be accepted.
func checkAgain(ctx context.Context, trial, actor, plan string, edit againEdit) (M, error) {
	candidate := filepath.Join(StateDir(trial), fmt.Sprintf("again-%s-%s", tmpTag(), filepath.Base(trial)))
	defer os.Remove(candidate)
	if err := os.WriteFile(candidate, []byte(edit.text), 0o600); err != nil {
		return nil, err
	}
	return checkPlan(ctx, trial, actor, plan, nil, spec.CandidateEnv+"="+candidate)
}
