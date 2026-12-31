package runner

import (
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// util.Hide hides what this process knows. An attempt that began with a key, and goes
// on in a terminal without it, can have it in its files, and a check or a [[teardown]]
// can print it. So the attempt keeps a mark of each value that it was given, made with
// .ajx-console/settings.key, and while one of them is not found here, what its commands
// print is not written down. They run all the same, and their verdict counts. The value,
// its length and a digest that a guess can be tested with are kept nowhere. What one
// attempt was given, a check of the next one can print too (a log, a file in the home),
// so the marks of all attempts in the output folder count. given.py is the same code.

// onlyHere makes the marks where there is no key: only this process can read them again.
var onlyHere = rand.Text()

// keyless begins their sign.
const keyless = "no key "

var toldOlder, toldKeyless, toldBeside sync.Once

// marks is how a value is marked, and a sign of the key.
func (r *Run) marks(create bool) (mark func(string) string, sign string) {
	salt, sign := r.salt(create)
	if sign == "" {
		salt, sign = onlyHere, keyless+spec.KeyedDigest(onlyHere, "key")
	}
	return func(value string) string { return spec.KeyedDigest(salt, value)[:16] }, sign
}

// addGiven comes before a command or the worker starts: it marks what it can get.
func (r *Run) addGiven() {
	given, ok := r.State["given"].(M)
	if !ok {
		given = M{}
		r.State["given"] = given
		toldOlder.Do(func() {
			r.Log(fmt.Sprintf("[%s] WARNING an older ajx began this attempt and did not note which keys and passwords it was given. If one of them is not "+
				"in this terminal, ajx cannot hide it in what the checks and the cleanup print: look at verify.json and teardown.json before you share "+
				"them. This is so for each attempt that an older ajx began", r.RunID))
		})
	}
	r.goneElsewhere() // the command can delete those reports
	if slices.ContainsFunc(r.lookedElsewhere(), func(g givenThere) bool { return g.keyless }) {
		toldKeyless.Do(func() {
			r.Log(fmt.Sprintf("[%s] WARNING ajx could not write .ajx-console/settings.key beside the trial file when another attempt began, so it cannot tell whether that one was "+
				"given a key or password that is missing or another one in this terminal. If so, a log or a file that still holds it shows it in what the commands print: "+
				"look at verify.json and teardown.json before you share them", r.RunID))
		})
	}
	values := util.Given()
	if len(values) == 0 {
		return
	}
	mark, sign := r.marks(true)
	have, more := util.Copy(util.MapOr(given[sign])), false
	for value, name := range values {
		if _, there := have[mark(value)]; !there {
			have[mark(value)], more = name, true
		}
	}
	if more {
		given[sign] = have
		_ = r.save() // the end of the stage says that it failed
	}
}

// goneValues names the variables whose value the attempt was given and this process
// does not have. One that the shell has under any name is hidden from now on.
func (r *Run) goneValues() []string {
	given := util.MapOr(r.State["given"])
	if len(given) == 0 {
		return nil
	}
	mark, sign := r.marks(false)
	mine, here := util.MapOr(given[sign]), map[string]bool{}
	for _, value := range util.Environ() {
		m := mark(value)
		if name, there := mine[m]; there {
			util.Give(util.S(name), value, 1)
		}
		here[m] = true
	}
	for value := range util.Given() {
		here[mark(value)] = true
	}
	var names []string
	for key, marks := range given {
		for m, name := range util.MapOr(marks) {
			if key != sign || !here[m] {
				names = append(names, util.OrStr(util.S(name), "a variable"))
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// givenElsewhere holds what the other attempts were given, by their state.json, and each settings.key that this process had, by its sign.
var givenElsewhere = struct {
	sync.Mutex
	keys map[string]string
	runs map[string]givenThere
	sets map[string]bool // values in the settings of an attempt's workspace: the next attempt brings the same ones
}{keys: map[string]string{}, runs: map[string]givenThere{}, sets: map[string]bool{}}

type givenThere struct {
	stamp   string   // of its state.json, and how many values were known
	tokens  []string // of the attempt and its tries before
	names   []string // of the variables whose value is gone
	unread  bool     // its marks need a settings.key that is not there
	keyless bool     // there was no settings.key: nobody can read them
}

// goneElsewhere is goneValues for the other attempts of this output folder, and for this one before it was prepared again.
// unread: the marks of one cannot be read.
func (r *Run) goneElsewhere() (names []string, unread bool) {
	r.salt(false) // givenElsewhere.keys has today's then
	known := map[string]bool{}
	for value := range util.Given() {
		known[value] = true
	}
	for _, value := range util.Environ() {
		known[value] = true
	}
	runs := filepath.Dir(r.RunDir)
	givenElsewhere.Lock()
	files := map[string]string{}
	store := filepath.Dir(spec.KeptFor(filepath.Dir(runs)).Reports())
	for _, path := range append(util.GlobIn(store, "reports/runs/*/state.json"), util.GlobIn(store, "apart/*/runs/*/state.json")...) { // ajx still has it
		files[filepath.Join(runs, strings.ReplaceAll("copy of "+strings.TrimPrefix(path, store+"/"), "/", " "), "state.json")] = path
	}
	for _, path := range util.GlobIn(runs, "*/state.json") {
		files[path] = path
	}
	for at, path := range files {
		st, err := os.Stat(path)
		id := filepath.Base(filepath.Dir(path))
		if err != nil || filepath.Dir(path) == r.RunDir {
			continue
		}
		dev, ino := util.FileID(path)
		stamp := fmt.Sprint(dev, ino, st.Size(), st.ModTime().UnixNano(), len(known), len(givenElsewhere.keys))
		if givenElsewhere.runs[at].stamp != stamp {
			state, found := util.ReadMap(path), givenThere{} // a damaged one is told elsewhere
			if at != path { // with settings.key gone, nobody can tell whether it is another key, and nothing would ever end that
				state, _ = readable(state, givenElsewhere.keys)
			}
			if at != path || !spec.OfPerson(filepath.Dir(runs), r.Spec, id) {
				found = lookGiven(state, known, filepath.Join(runs, id))
				found.tokens = tokensOf(state)
			}
			found.stamp = stamp
			givenElsewhere.runs[at] = found
		}
	}
	before := lookGiven(util.MapOr(r.State["given_before"]), known, "")
	r.lookPlan(runs, known)
	givenElsewhere.Unlock()
	for _, found := range append(r.lookedElsewhere(), before) {
		names, unread = append(names, found.names...), unread || found.unread
	}
	slices.Sort(names)
	return slices.Compact(names), unread
}

// tokensOf are the attempt, its tries before, and each of their marks: with them unseen tells what another record adds.
func tokensOf(state M) (seen []string) {
	for ; len(state) > 0; state = util.MapOr(state["given_before"]) {
		token := util.S(state["run_token"])
		if given := util.Map(state["given"]); given != nil {
			seen = append(seen, token)
			for _, marks := range given {
				for mark := range util.MapOr(marks) {
					seen = append(seen, token+" "+mark)
				}
			}
		}
	}
	return seen
}

// unseen is the record without the marks that are in seen, nil when nothing is left. A state.json can be an older one than the plan.
func unseen(record M, seen []string) M {
	token, left := util.S(record["run_token"]), M{}
	for sign, marks := range util.MapOr(record["given"]) {
		for mark, name := range util.MapOr(marks) {
			if !slices.Contains(seen, token+" "+mark) {
				of := util.MapOr(left[sign])
				of[mark] = name
				left[sign] = of
			}
		}
	}
	rest := M{"attempt": record["attempt"], "run_token": token, "given": left}
	if before := util.MapOr(record["given_before"]); len(before) > 0 {
		if before = unseen(before, seen); before != nil {
			delete(before, "attempt")
			rest["given_before"] = before
		}
	}
	if len(left) == 0 && rest["given_before"] == nil && slices.Contains(seen, token) {
		return nil
	}
	return rest
}

// lookPlan is lookGiven for the marks that are only in matrix-plan.json (marksToKeep) by now. The caller holds the lock.
func (r *Run) lookPlan(runs string, known map[string]bool) {
	seen := tokensOf(r.State)
	for path, found := range givenElsewhere.runs {
		if filepath.Dir(filepath.Dir(path)) == runs {
			seen = append(seen, found.tokens...)
		}
	}
	plan, at, stamp := filepath.Join(filepath.Dir(runs), "matrix-plan.json"), filepath.Join(runs, "in the plan", "state.json"), ""
	if st, err := os.Stat(plan); err == nil {
		dev, ino := util.FileID(plan)
		stamp = fmt.Sprint(dev, ino, st.Size(), st.ModTime().UnixNano(), len(known), len(givenElsewhere.keys), len(givenElsewhere.sets), len(seen))
	} // a command can delete it: then what it said holds
	if stamp == "" || givenElsewhere.runs[at].stamp == stamp {
		return
	}
	all, known := givenThere{stamp: stamp}, maps.Clone(known)
	maps.Copy(known, givenElsewhere.sets)
	for _, kept := range keptMarks(plan) {
		folder := filepath.Join(runs, util.OrStr(util.S(kept["attempt"]), "-"))
		if kept = unseen(kept, seen); kept != nil && !holdsAttempt(folder) {
			kept, _ = readable(kept, givenElsewhere.keys) // the others are told once (MarksLost)
		}
		if kept == nil {
			continue
		}
		found := lookGiven(kept, known, folder)
		all.names, all.unread, all.keyless = append(all.names, found.names...), all.unread || found.unread, all.keyless || found.keyless
	}
	givenElsewhere.runs[at] = all
}

// readable is the record of a deleted attempt without the marks whose settings.key is gone, nil when none is left. lost: there were such.
func readable(record M, keys map[string]string) (left M, lost bool) {
	left = util.Copy(record)
	given := M{}
	for sign, marks := range util.MapOr(record["given"]) {
		if keys[sign] != "" || strings.HasPrefix(sign, keyless) {
			given[sign] = marks
		} else {
			lost = true
		}
	}
	left["given"] = given
	delete(left, "given_before")
	delete(left, "attempt")
	if before := util.MapOr(record["given_before"]); len(before) > 0 {
		before, gone := readable(before, keys)
		if lost = lost || gone; before != nil {
			left["given_before"] = before
		}
	}
	if len(given) == 0 && left["given_before"] == nil {
		return nil, lost
	}
	return left, lost
}

// keysNow is givenElsewhere.keys with today's in it.
func keysNow(sp M) map[string]string {
	(&Run{Spec: sp, State: M{}}).salt(false)
	givenElsewhere.Lock()
	defer givenElsewhere.Unlock()
	return maps.Clone(givenElsewhere.keys)
}

func keptMarks(plan string) []M {
	return util.Maps(util.Get(util.ReadMap(plan), "met", "given"))
}

// holdsAttempt: something of a started attempt is in the folder, or it cannot be read.
func holdsAttempt(at string) bool {
	return isDir(at) && !spec.NothingBegan(at)
}

// marksToKeep are the marks of all attempts for matrix-plan.json: one can lose its state.json or its folder before the next run.
// One without a folder has no name there any more: another attempt can get it. Marks that nobody can read are told before (MarksLost).
func marksToKeep(sp M, out string) []any {
	kept, seen, keys, tries := []any{}, []string{}, keysNow(sp), map[string][]string{}
	for _, a := range spec.AllAttempts(out) {
		if id := filepath.Base(a.Dir); util.Map(a.State["given"]) != nil && !spec.OfPerson(out, sp, id) {
			marks := M{"attempt": id}
			for _, key := range []string{"run_token", "given", "given_before"} {
				if a.State[key] != nil {
					marks[key] = a.State[key]
				}
			}
			tries[id] = tokensOf(a.State)
			kept, seen = append(kept, marks), append(seen, tries[id]...)
		}
	}
	for _, marks := range keptMarks(filepath.Join(out, "matrix-plan.json")) {
		id := util.S(marks["attempt"])
		there := id != "" && holdsAttempt(filepath.Join(out, "runs", id)) && (tries[id] == nil || slices.Contains(tries[id], util.S(marks["run_token"])))
		if marks = unseen(marks, seen); marks != nil && !there {
			marks, _ = readable(marks, keys)
		}
		if marks != nil {
			kept = append(kept, marks)
		}
	}
	return kept
}

// MarksLost is what a person must know before the first command when nothing can tell what an attempt was given; "" else.
func MarksLost(sp M) string {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	ids, _ := spec.AttemptsIn(out, sp)
	kept, lost, keys, why := keptMarks(filepath.Join(out, "matrix-plan.json")), []string{}, keysNow(sp), "its state.json is gone or damaged"
	for _, id := range ids {
		state := util.ReadMap(filepath.Join(out, "runs", id, "state.json"))
		if holdsAttempt(filepath.Join(out, "runs", id)) && util.Map(state["given"]) == nil && util.Map(state["stages"]) == nil &&
			!slices.ContainsFunc(kept, func(marks M) bool { return marks["attempt"] == id }) {
			lost = append(lost, id)
		}
	}
	if len(lost) == 0 {
		why = "it was deleted, and so was the .ajx-console/settings.key that its marks were made with"
		if slices.ContainsFunc(kept, func(marks M) bool {
			_, gone := readable(marks, keys)
			return gone && !holdsAttempt(filepath.Join(out, "runs", util.OrStr(util.S(marks["attempt"]), "-")))
		}) {
			lost = append(lost, "an earlier attempt")
		}
	}
	if len(lost) == 0 {
		return ""
	}
	return fmt.Sprintf("ajx cannot read which keys and passwords %s was given: %s. If one of them is missing or another one in this terminal, a log or a file that "+
		"still holds it shows it in what the commands print: look at verify.json, teardown.json and the reports before you share them", strings.Join(lost, ", "), why)
}

func (r *Run) lookedElsewhere() (all []givenThere) {
	givenElsewhere.Lock()
	defer givenElsewhere.Unlock()
	for path, found := range givenElsewhere.runs {
		if dir := filepath.Dir(path); filepath.Dir(dir) == filepath.Dir(r.RunDir) && dir != r.RunDir {
			all = append(all, found)
		}
	}
	return all
}

func lookGiven(state M, known map[string]bool, runDir string) (found givenThere) {
	if copied := util.S(util.Get(state, "paths", "config_dir")) + "/auth.json"; isFile(copied) { // that worker can have renewed its sign-in just before ajx was killed or stopped
		util.SignInFile(copied)
		known = maps.Clone(known)
		for value := range util.Given() {
			known[value] = true
		}
	}
	for _, workspace := range []string{util.S(util.Get(state, "paths", "workspace")), util.S(util.Get(state, "archived", "workspace")), filepath.Join(runDir, "workspace")} {
		if !filepath.IsAbs(workspace) {
			continue
		}
		// A [[setup]] brings the settings of the project, and with them the value: nothing here has it before that.
		known = maps.Clone(known)
		for _, layer := range (&builtin.ClaudeCode{}).SettingsEnv(nil, workspace) {
			for _, value := range layer.Env {
				known[value], givenElsewhere.sets[value] = true, true
			}
		}
	}
	for sign, marks := range util.MapOr(state["given"]) {
		if strings.HasPrefix(sign, keyless) { // of this process, or nobody can read them
			found.keyless = found.keyless || !strings.HasSuffix(sign, spec.KeyedDigest(onlyHere, "key"))
			continue
		}
		here := map[string]string{}
		if key := givenElsewhere.keys[sign]; key == "" {
			found.unread = true
		} else {
			salt := spec.KeyedDigest(key, util.S(state["run_token"]))
			for value := range known {
				here[spec.KeyedDigest(salt, value)[:16]] = value
			}
		}
		for mark, name := range util.MapOr(marks) {
			if value, there := here[mark]; there {
				util.NoteSecret(util.S(name), value, 1) // hidden from now on, and not given to this attempt
			} else {
				found.names = append(found.names, util.OrStr(util.S(name), "a variable"))
			}
		}
	}
	if before := util.MapOr(state["given_before"]); len(before) > 0 { // the tries before, see stagePrepare
		older := lookGiven(before, known, "")
		found.names, found.unread, found.keyless = append(found.names, older.names...), found.unread || older.unread, found.keyless || older.keyless
	}
	return found
}

// whyNotKept is why what a command prints now is not written down, "" when it is; and what else the terminal says of it.
func (r *Run) whyNotKept() (why, more string) {
	names, whose, way, unread := r.goneValues(), "this attempt", "", false
	if len(names) > 0 {
		_, sign := r.marks(false)
		for each := range util.MapOr(r.State["given"]) {
			unread = unread || each != sign
		}
	} else if names, unread = r.goneElsewhere(); len(names) > 0 {
		whose, way = "an earlier run of this trial", " (under any name). When the reports of that run are deleted and its cleanup is still owed, this ends once that cleanup is confirmed: `ajx status` names the command"
	} else {
		return "", ""
	}
	if unread {
		more = " (ajx cannot read its marks without the .ajx-console/settings.key that they were made with)"
	}
	return fmt.Sprintf(util.NotKept+"%s was given a value of %s that ajx does not find here, so it cannot hide it in this text", whose, strings.Join(names, ", ")),
		more + ". Their verdicts count as always. To read it, run the command yourself in the workspace. Another time, go on in a terminal that has that value" + way
}

var (
	signInError  = regexp.MustCompile("(?:" + strings.Join(append(slices.Clone(util.CredentialPatterns), util.PermissionPatterns...), ")|(?:") + ")")
	inBrackets   = regexp.MustCompile(`\(.+\)`)
	aboutSession = regexp.MustCompile(`(?i)(session)\b.*\b(expired|invalid)`)
)

// errorWords is what says that a sign-in failed, without the rest of the line: the verdict needs it.
func errorWords(line, why string) string {
	words := inBrackets.ReplaceAllString(aboutSession.ReplaceAllString(signInError.FindString(line), "$1 ... $2"), "(...)")
	return fmt.Sprintf("%s (the rest is %s)", words, why)
}

// foundGiven is for what a check found, at once when it answered: its detail can name
// a file or repeat an answer. Only the exit code of a shell command and the status of
// an http answer are ajx's own words.
func (r *Run) foundGiven(check, res M) M {
	why, more := r.whyNotKept()
	if why == "" || check["type"] == "shell" || check["type"] == "http" && strings.HasPrefix(util.S(res["detail"]), "status=") ||
		check["type"] == "file_exists" && (res["detail"] == "0 match(es): []" || strings.HasPrefix(util.S(res["detail"]), "0 match(es): []"+builtin.LookedFor)) {
		return res
	}
	r.tellGone(why, more)
	for _, words := range []string{"check crashed", "request failed"} {
		if strings.HasPrefix(util.S(res["detail"]), words) {
			why = words + "; " + why
		}
	}
	return M{"passed": util.Truthy(res["passed"]), "detail": why}
}

// keepBack takes out of a command's result, and of its sign-in errors, what it printed when a value is gone.
func (r *Run) keepBack(res M, errs []string) []string {
	why, more := r.whyNotKept()
	if why == "" {
		return errs
	}
	out := []string{}
	for _, key := range []string{"stdout", "stderr"} {
		if util.Truthy(res[key]) {
			res[key] = why
			r.tellGone(why, more)
		}
	}
	for _, line := range errs {
		out = append(out, errorWords(line, why))
	}
	return out
}

func (r *Run) tellGone(why, more string) {
	if r.RunID == "" {
		toldBeside.Do(func() { r.Log("what the trial's commands print is " + why + more) })
	} else if !r.toldGone {
		r.toldGone = true
		r.Log(fmt.Sprintf("[%s] what its commands print is %s%s", r.RunID, why, more))
	}
}

// Beside stands for the attempt where none is at work (doctor, the question for
// the product's version, the console), so that whyNotKept asks the marks of all
// attempts of the output folder. Made before the first command: what the shell
// has under another name is hidden from then on.
func Beside(sp M, log func(string)) *Run {
	return beside(sp, filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "-"), M{}, log)
}

func beside(sp M, dir string, state M, log func(string)) *Run {
	r := &Run{Spec: sp, State: state, RunDir: dir, Log: log}
	r.whyNotKept()
	return r
}

// Answer is what an identity command, a tool or the worker's error output said,
// by the same rule as a check's output.
func (r *Run) Answer(text string) string {
	if text == "" {
		return ""
	}
	why, more := r.whyNotKept()
	if why == "" {
		return util.Hide(text) // an environment has hidden nothing yet
	}
	r.tellGone(why, more)
	return ourIdentityWords.FindString(text) + withheld(text, why)
}

// ourIdentityWords begin what BaseAuth.IdentityOf says of a command that failed.
var ourIdentityWords = regexp.MustCompile(`^identity check failed \([^()\n]*\)(?:: )?`)

func withheld(text, why string) string {
	var out []string
	for _, line := range util.PlainLines(text) { // whole: AuthErrorLines cuts a line, and the verdict needs the words
		if len(out) < 5 && len(util.AuthErrorLines(line)) > 0 {
			out = append(out, errorWords(line, why))
		}
	}
	return util.OrStr(strings.Join(out, "\n"), why)
}

// identityGiven is an envcheck.IdentityResult for a record.
func (r *Run) identityGiven(v any) any {
	res := util.Map(v)
	if res == nil {
		return v
	}
	res = util.Copy(res)
	res["output"] = r.Answer(util.S(res["output"]))
	errs := []any{}
	for _, line := range util.Strings(res["auth_errors"]) {
		errs = append(errs, r.Answer(line))
	}
	res["auth_errors"] = errs
	return res
}

// ourUnavailable is what VersionOf says where it got no version.
var ourUnavailable = regexp.MustCompile(`^unavailable \((?:timed out|exit -?\d+|[*\w.]*Error)\)$`)

// ProgramVersion is what an agent or a tool says of its version: the number stays.
// before: what this attempt has on record.
func (r *Run) ProgramVersion(text string, before any) string {
	if text == "" || text == before || ourUnavailable.MatchString(text) {
		return util.Hide(text)
	}
	why, more := r.whyNotKept()
	if why == "" {
		return util.Hide(text)
	}
	if number := util.VersionNumber(text); number != "" {
		return number + util.RestNotKept
	}
	r.tellGone(why, more)
	return why
}

// KeepBack is keepBack for a record that has its sign-in errors.
func (r *Run) KeepBack(rec M) {
	rec["auth_errors"] = util.List(r.keepBack(rec, util.Strings(rec["auth_errors"])))
}

// workerError is how a worker began to say why it failed, for the console: its
// last message, else the first line of its error output. It is recorded while the
// values are known (state.json, execute.error_text), and read out by who never
// opens the raw files, which stay as they are.
func (r *Run) workerError(h plugin.Harness, tel M) string {
	why, _ := r.whyNotKept()
	type part struct{ file, text string }
	texts := []part{{"execute.raw.jsonl", util.S(tel["final_text"])}}
	if HasProgress(h) {
		var items []M
		func() {
			defer func() { _ = recover() }() // a summary must not fail on a half-written stream
			items = h.Progress(r.RunDir, "execute", 0)
		}()
		for _, i := range slices.Backward(items) {
			if i != nil && i["kind"] == "text" {
				texts = append(texts, part{"execute.raw.jsonl", util.S(i["text"])})
				break
			}
		}
	}
	if f, err := os.Open(filepath.Join(r.RunDir, "execute.stderr.txt")); err == nil {
		data, _ := io.ReadAll(io.LimitReader(f, 1<<16))
		_ = f.Close()
		texts = append(texts, part{"execute.stderr.txt", strings.ToValidUTF8(string(data), "\uFFFD")})
	}
	for _, p := range texts {
		text, dots := strings.CutSuffix(p.text, "...") // each can end inside a value: Progress cuts, and so does a worker that was ended
		if text = util.HideCut(text); dots {
			text += "..."
		}
		if p.file == "execute.stderr.txt" {
			for _, line := range util.SplitLines(text) {
				if line = strings.TrimSpace(line); line != "" {
					text = util.WithoutSaid(line)
					break
				}
			}
		}
		if text = strings.Join(strings.Fields(text), " "); text == "" {
			continue
		}
		if why != "" {
			first, _, _ := strings.Cut(withheld(text, why), "\n")
			return first + "; it is in " + p.file
		}
		if p.file != "execute.stderr.txt" && util.RuneLen(text) > 300 {
			return util.Clip(text, 100) + " […] " + util.Tail(text, 195)
		}
		return util.Clip(text, 301)
	}
	return ""
}

// noteWorkerError records it for a worker that ended with an error, unless this shell knows less than the one that did.
func (r *Run) noteWorkerError(tel M) {
	ex := r.execState()
	if ex["exit_code"] == nil || exitZero(ex) || util.Truthy(ex["timed_out"]) {
		return
	}
	if why, _ := r.whyNotKept(); why == "" || ex["error_text"] == nil {
		ex["error_text"] = r.workerError(r.Harness, tel)
	}
}

// WorkerError is what the console says of a worker that an ajx ran which recorded no such words.
func WorkerError(sp M, dir string, state M, h plugin.Harness, tel M) string {
	return beside(sp, dir, state, func(string) {}).workerError(h, tel)
}

// versionGiven is for the product's version, which a command prints too, and its line. One that is on record already, of before or of another
// attempt, is no news. Another one is hidden as a whole, with the mark that tells whether a later one is the same (sameVersion).
func (r *Run) versionGiven(version, line string, before any) any {
	return r.versionKept(version, line, before, true)
}

func (r *Run) versionKept(version, line string, before any, create bool) any {
	if line == "" || version == before {
		return version
	}
	why, more := r.whyNotKept()
	if why == "" {
		return version
	}
	for _, attempts := range spec.RecordedVersions(r.Spec) {
		for _, was := range attempts {
			if version == was.Before || version == was.After || version == was.Outside {
				return version
			}
		}
	}
	r.tellGone(why, more)
	return util.Redacted + hiddenVersion(r.Spec, line, create)
}
