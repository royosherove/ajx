package console

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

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
	now := repetitions(sp)
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch util.S(e["kind"]) {
		case "run_again", "again_undone":
			if n, ok := intOf(e["planned"]); ok && n > 0 && util.Int(e["repetitions"], 0) == now {
				return n
			}
			return now
		case "trial_edited":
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
// `repetitions` it writes. A new attempt in the same folder takes a number no attempt there has had.
func againRuns(sp M, out, mode string, entries []M) (int, []string) {
	if sp == nil {
		return 0, []string{}
	}
	if mode != "same-folder" {
		reps := plannedReps(sp, entries)
		return reps, orNone(plannedIDs(withReps(sp, reps)))
	}
	cells, top := map[string]bool{}, repetitions(sp)
	for _, c := range util.Maps(sp["cells"]) {
		cells[pstr(c["id"])] = true
	}
	for _, id := range runDirs(out) {
		if n, ok := intOf(attemptOf(id)); ok && cells[id[:strings.LastIndex(id, "-r")]] {
			top = max(top, n)
		}
	}
	ids, last := []string{}, fmt.Sprintf("-r%d", top+1)
	for _, id := range plannedIDs(withReps(sp, top+1)) {
		if strings.HasSuffix(id, last) {
			ids = append(ids, id)
		}
	}
	return top + 1, ids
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

// ---------------------------------------------------------------- a new attempt that did not start

// Run again edits the trial file first, because the readiness check and the run read it from disk.
// again.json holds the file as it was, until a run starts. A refusal puts it back, and so does the
// next look at the trial when the process that edited it is gone.
func againPath(trial string) string { return filepath.Join(StateDir(trial), "again.json") }

// settingUp is whether another living process has a new attempt under way in this trial: its edit is not ours to touch.
func settingUp(trial string) bool {
	pid := readMap(againPath(trial))["pid"]
	return pid != nil && !eq(pid, os.Getpid()) && alive(pid)
}

func undoAgain(trial, actor string) bool {
	saved := readMap(againPath(trial))
	if len(saved) == 0 || settingUp(trial) {
		return false
	}
	defer os.Remove(againPath(trial))
	entries, _ := readEntries(trial, util.Int(saved["cursor"], 0))
	data, err := os.ReadFile(trial)
	if err != nil || sha256Hex(data) != util.S(saved["after"]) || last(entries, "job_started") != nil {
		return false // started after all, or somebody changed the file since: it is theirs now
	}
	sp, _ := load(trial)
	edited := planSha(trial, sp)
	tmp := filepath.Join(filepath.Dir(trial), fmt.Sprintf(".%s.console-%s.tmp", filepath.Base(trial), tmpTag()))
	defer os.Remove(tmp)
	if os.WriteFile(tmp, []byte(util.S(saved["text"])), 0o644) != nil || os.Rename(tmp, trial) != nil {
		return false
	}
	// What the check found holds for the plan before AJX's own edit too: the page shows it, with the warnings to accept.
	sp, _ = load(trial)
	before := planSha(trial, sp)
	if r := readMap(readinessPath(trial)); r["status"] != "checking" && util.S(r["plan"]) == edited && before == util.S(saved["plan"]) {
		r["plan"] = before
		_ = writePrivate(readinessPath(trial), r)
	}
	record(trial, actor, "again_undone", M{"mode": saved["mode"], "repetitions": saved["repetitions"], "planned": saved["planned"]})
	return true
}

// ---------------------------------------------------------------- a start that its process did not live to make

const dropped = "%s while the setup was still being checked, so nothing was started"

// droppedStart is a start somebody asked for that neither ran nor was refused: its process, `pid` in
// the entry, has to say which it was before it ends.
func droppedStart(entries []M) M {
	req := last(entries, "start_requested", "restart_requested", "run_again")
	if req == nil || req["pid"] == nil {
		return nil
	}
	for _, e := range entries {
		if entryN(e) > entryN(req) && (e["kind"] == "job_started" ||
			e["kind"] == "start_blocked" && (eq(e["actor"], req["actor"]) || e["actor"] == "console")) { // not a refusal of somebody else's start
			return nil
		}
	}
	return req
}

// ownStart is whether this process still owes such a start.
func ownStart(entries []M) bool {
	req := droppedStart(entries)
	return req != nil && eq(req["pid"], os.Getpid())
}

func recordDropped(trial, how string) {
	record(trial, "console", "start_blocked", M{"reason": fmt.Sprintf(dropped, how), "dropped": true})
}

// startWaits is whether the console of this trial still owes a start: closing it would drop that.
func startWaits(trial string, entries []M) bool {
	req := droppedStart(entries)
	return req != nil && eq(req["pid"], readMap(serverPath(trial))["pid"])
}

// startDropped is the last start when it was dropped, until somebody asks for another; else nil.
func startDropped(entries []M) any {
	e := last(entries, "start_blocked", "start_requested", "restart_requested", "run_again", "job_started")
	if e == nil || e["dropped"] != true {
		return nil
	}
	return M{"at": e["at"], "reason": e["reason"]}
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

// gate keeps a closing console from starting anything: a start passes it to edit the trial or to launch.
type gate struct {
	mu     sync.Mutex
	closed bool
}

// errClosing ends a start of a console that is closing; the closing console writes the line that says so.
var errClosing = errors.New("the console is closing")

func (g *gate) enter() (leave func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, errClosing
	}
	return g.mu.Unlock, nil
}

func (g *gate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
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
