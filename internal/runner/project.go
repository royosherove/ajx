package runner

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ajx looks at the project's folder before the first command of an attempt and
// after its last one, and says what changed there (spec/project.go). The Python
// CLI does the same (project_files.py).

// projectFile holds the first look until the second one. It outlives a stop, and the next ajx goes on with it.
const projectFile = "project-files"

const maxProjectNames = 100

// commandStages are those whose commands can change the project.
var commandStages = []string{"prepare", "execute", "verify", "teardown"}

const stoppedBefore = spec.StoppedBeforeLook

// projectOpens is the first look, mark what begins the stage meanwhile. Nothing that goes wrong here stops an attempt: it is said.
func (r *Run) projectOpens(mark func() error) error {
	path := filepath.Join(r.RunDir, projectFile)
	if r.projectOpen || util.S(util.Get(r.Spec, "task", "fixture_dir")) == "" {
		return mark()
	}
	was, stopped, store := util.Map(r.State["project_folder"]), exists(path), spec.KeptFor(r.OutDir)
	older := was == nil && !stopped && r.State["paths"] != nil && slices.ContainsFunc(commandStages, func(s string) bool { return r.Status(s) != "" })
	if err := mark(); err != nil { // the state is on disk before any other file
		return err
	}
	if stopped { // an ajx that was: what changed until now is told apart, and the look is taken anew, with what the person did since
		if was == nil {
			was = M{"since": util.Now(), "count": int64(0), "files": []any{}, "not_looked": stoppedBefore}
			r.State["project_folder"] = was
		}
		if was["not_looked"] == stoppedBefore {
			was["paused"] = true
		}
		store.Opens(r.RunID)
		r.projectBefore, r.projectOpen = nil, true
		if r.projectCloses(); exists(path) { // its worker still runs
			r.projectOpen = true
			return nil
		}
	}
	var err error
	if r.projectBefore, err = r.lookAtProject(); util.Interrupted(err) {
		return err // a stop, before any command
	} else if err == nil {
		if err := store.Keep(r.projectBefore, r.RunID, r.Log, r.interrupted); err != nil {
			return err // a stop, before any command
		}
		err = r.projectBefore.Save(path)
	}
	r.projectOpen = true
	record := M{"since": util.Now(), "count": int64(0), "files": []any{}, "not_looked": stoppedBefore}
	if err != nil {
		record["not_looked"] = pyMessage(err)
	} else {
		record["dev"], record["ino"], record["born"], record["store"] = r.projectBefore.Dev, r.projectBefore.Ino, r.projectBefore.Born, filepath.Dir(store.Reports())
	}
	if was != nil { // an earlier command of the person ran a part of this attempt
		record["earlier"] = M{"count": was["count"], "files": was["files"], "not_looked": was["not_looked"], "paused": was["paused"]}
		record["since"], record["count"], record["files"] = was["since"], was["count"], was["files"]
		for _, key := range []string{"kept", "no_copy", "stays"} {
			if was[key] != nil {
				record[key], util.Map(record["earlier"])[key] = was[key], was[key]
			}
		}
	}
	if older {
		record["earlier"] = M{"not_looked": "an older ajx ran a part of it"}
	}
	r.State["project_folder"] = record
	return r.save()
}

func (r *Run) lookAtProject() (*spec.ProjectFiles, error) {
	type looked struct {
		files *spec.ProjectFiles
		err   error
	}
	seen, err := util.While(r.goctx, func() (l looked) {
		l.files, l.err = spec.LookAtProject(r.Spec, true)
		return l
	})
	return seen.files, cmp.Or(err, seen.err)
}

// projectCloses is the second look.
func (r *Run) projectCloses() {
	record, path := util.Map(r.State["project_folder"]), filepath.Join(r.RunDir, projectFile)
	if !r.projectOpen || record == nil {
		return
	}
	r.projectOpen = false
	before, store := r.projectBefore, spec.KeptFor(r.OutDir)
	if before == nil && !exists(path) {
		_ = r.save() // the first look failed, and the record says why
		return
	}
	var files, unread, noCopy, aside []string
	var now *spec.ProjectFiles
	var err error
	copies, why, stays, in, quiet, another := "", "", "", "", 0, false
	if before == nil {
		if before, err = spec.ReadProjectFiles(path); err == nil {
			before.Dev, before.Ino, before.Born = util.S(record["dev"]), util.S(record["ino"]), record["born"]
		}
	}
	today := spec.Resolve(util.S(util.Get(r.Spec, "task", "fixture_dir")))
	if from := spec.ApartFrom(r.OutDir); from != "" { // ajx's copy of the reports: the store that this copy lies in
		store = spec.KeptFor(from)
	}
	if err == nil && r.projectBefore == nil {
		if before.Folder != today && spec.SameFolder(record, today, path) {
			before.Folder = today // that very project has another path now
		} else if another = before.Folder == today && spec.IsAnother(record, today, path); another {
			err = spec.Errorf("another folder stands at %s now", today)
		}
	}
	if err == nil {
		if spec.Resolve(before.Folder) != before.Folder || !isDir(before.Folder) { // a link is in its place, or nothing
			why, now = before.Folder+" is not there", spec.ProjectGone(before.Folder)
		} else if before.Folder != spec.Resolve(util.S(util.Get(r.Spec, "task", "fixture_dir"))) {
			err = spec.Errorf("the first look was at %s", before.Folder)
		} else {
			now, err = spec.LookAtProject(r.Spec, false)
		}
	}
	if err == nil {
		files, quiet, unread = now.Since(before)
		if len(unread) > 0 {
			why = "ajx may not read " + spec.InputList(unread)
			if before.ReadSome(unread) {
				stays = why
			}
		}
		var full error
		if copies, noCopy, full = store.Lost(before, now, r.RunID); full != nil { // the disk, for one
			stays = spec.KeptWhy(full)
		}
		aside, noCopy = store.SetAside(r.RunID, before.Folder, noCopy)
		if made := util.S(record["store"]); len(noCopy) > 0 && made != filepath.Dir(store.Reports()) { // of a copied folder, or with another HOME
			in = made
		}
		files = append(files, now.Beside...)
		slices.Sort(files)
		files = slices.Compact(files)
	}
	if err != nil {
		why, stays = pyMessage(err), pyMessage(err)
	} else if len(now.Lacks) > 0 {
		stays = "Commits, or files in them, are gone from " + spec.InputList(now.Lacks)
	}
	left := LeftRunning(r.State, r.RunDir) != ""
	if left {
		why = "something that its worker started still runs, so ajx looks again when it goes on with this attempt"
	}
	earlier := util.MapOr(record["earlier"])
	had := util.Strings(earlier["files"])
	files = spec.MergeProjectChanges(had, files)
	count := len(files) + max(0, util.Int(earlier["count"], 0)-len(had)) // more than it kept the names of
	if len(files) > maxProjectNames {
		files = files[:maxProjectNames]
	}
	record["count"], record["files"], record["quiet"], record["until"] = int64(count), anyList(files), int64(quiet), util.Now()
	if record["paused"] = util.Truthy(record["paused"]) || util.Truthy(earlier["paused"]); record["paused"] == false {
		delete(record, "paused")
	}
	if why = util.OrStr(why, util.S(earlier["not_looked"])); why != "" {
		record["not_looked"] = why
	} else {
		delete(record, "not_looked")
	}
	if !left {
		delete(record, "earlier")
		delete(record, "store")
	}
	old, was, all := util.Strings(record["kept"]), util.MapOr(earlier["no_copy"]), util.Strings(earlier["kept"])
	if copies != "" {
		all = append(all, copies)
	} else if stays != "" {
		all = append(all, slices.DeleteFunc(old, func(folder string) bool { return slices.Contains(all, folder) })...) // of a look that came to its end
	}
	for _, folder := range aside {
		if !slices.Contains(all, folder) {
			all = append(all, folder)
		}
	}
	names := util.Strings(was["files"])
	more := max(0, util.Int(was["count"], 0)-len(names))
	for _, name := range noCopy {
		names = append(names, spec.ProjectName(name))
	}
	names = util.Uniq(names)
	delete(record, "kept")
	delete(record, "no_copy")
	delete(record, "stays")
	if earlier["stays"] != nil {
		record["stays"] = earlier["stays"]
	}
	if stays != "" && !left && !another { // else these copies are not those of the first look
		if in := store.Hold(); in != "" {
			record["stays"] = M{"why": stays, "in": in}
		}
	}
	if len(all) > 0 {
		record["kept"] = anyList(all)
	}
	if len(names) > 0 {
		record["no_copy"] = M{"count": int64(len(names) + more), "files": anyList(names[:min(maxProjectNames, len(names))])}
		if in = util.OrStr(in, util.S(was["in"])); in != "" {
			util.Map(record["no_copy"])["in"] = in
		}
	}
	if err := r.save(); err == nil { // on record first
		for _, folder := range old { // of a look that was not the last one
			if !slices.Contains(all, folder) {
				store.DropRun(folder)
			}
		}
		if !left {
			store.Closes(r.RunID)
			spec.KeptFor(r.OutDir).Closes(r.RunID) // another one when ajx's copy of the reports was looked at
			_ = os.Remove(path)
		} else if before != nil && !exists(path) {
			_ = before.Save(path) // a command of the trial removed it
		}
	}
}

func holdsPath(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, folder+"/")
}

func apartAt(was, is string) (string, string) { return spec.ApartAt(was, is) }

// stoppedSays: the summary that would tell what changed does not come.
func stoppedSays(sp M, runs []*Run, log func(string)) {
	ids, states := make([]string, len(runs)), make([]M, len(runs))
	for i, run := range runs {
		ids[i], states[i] = run.RunID, run.State
	}
	lines := ProjectLines(sp, ids, states, false)
	if err := Question(util.S(util.Get(sp, "trial", "output_dir")), true); err != nil {
		lines = append(lines, err.Error())
	}
	for _, line := range lines {
		log(line)
	}
	if len(lines) > 0 {
		again, trial := fmt.Sprintf("`ajx status %s` says this again.", util.ShellQuote(util.S(util.Get(sp, "trial", "output_dir")))), util.S(sp["path"])
		if !exists(trial) {
			again += fmt.Sprintf(" %s is gone too: `ajx run` goes on only when it is back.", trial)
		}
		log(again)
	}
}

// ProjectLines are what a person is told of what happened to their own folder: NotBack in lines.
func ProjectLines(sp M, ids []string, states []M, live bool) (lines []string) {
	for _, part := range NotBack(sp, ids, states, live) {
		lines = append(lines, ProjectLine(part))
	}
	return lines
}

// ProjectLine is one of the parts of NotBack in one line.
func ProjectLine(part M) string {
	words := util.S(part["who"]) + ": " + strings.TrimSpace(util.S(part["note"])+" "+util.S(part["kept"]))
	if part["earlier"] == true {
		words += " " + util.S(part["end"])
	}
	return strings.TrimSpace(words)
}

// NotBack answers what changed in the project's folder during these attempts, and what ajx keeps of it that is not back now:
// also what other attempts on this project took, of another output folder or without reports. All places that tell of it print
// this answer. sp: nil asks for these attempts only. live: an ajx works on them, and looks again.
// who, note (what changed), kept (how to bring it back, "" when all is), things (the same, one for each thing to do), command (the one
// in the first of them), end (how the person says that it is well as it is), files, unseen (an ajx was killed before it looked), earlier.
func NotBack(sp M, ids []string, states []M, live bool) []M {
	return notBack(sp, ids, states, live, askedOf(sp))
}

func askedOf(sp M) *spec.Asked {
	asked := &spec.Asked{}
	if project := util.S(util.Get(sp, "task", "fixture_dir")); project != "" {
		asked.Project = spec.Resolve(project)
	}
	return asked
}

// NotBackEach is NotBack for each of these attempts alone, and for all, asked at once.
func NotBackEach(sp M, ids []string, states []M, live bool) (each map[string]M, all []M) {
	asked := askedOf(sp)
	each = map[string]M{}
	for i, id := range ids {
		if parts := notBack(nil, ids[i:i+1], states[i:i+1], live, asked); len(parts) > 0 {
			each[id] = parts[0]
		}
	}
	return each, notBack(sp, ids, states, live, asked)
}

func notBack(sp M, ids []string, states []M, live bool, asked *spec.Asked) []M {
	parts, places := attemptParts(ids, states, live, asked)
	if sp != nil {
		out := util.S(util.Get(sp, "trial", "output_dir"))
		parts = append(parts, GoneReports(out)...)
		parts = append(parts, ApartParts(out)...)
		parts = append(parts, UndoneParts(out, false)...)
	}
	project, here, told := util.S(util.Get(sp, "task", "fixture_dir")), spec.Resolve(util.S(util.Get(sp, "trial", "output_dir"))), []string{}
	if sp != nil {
		parts = append(parts, owedElsewhere(util.S(sp["path"]), here)...)
		for _, line := range heldThere(sp, here, true) {
			parts = append(parts, partOf("NOTE", "", spec.Now{Lines: []string{line}}, nil, false, false))
		}
	}
	if project == "" {
		return parts
	}
	for _, state := range states {
		told = append(told, util.Strings(util.Get(state, "project_folder", "kept"))...)
	}
	folders, outs := spec.KeptOf(project)
	if now := spec.NotBack(slices.DeleteFunc(folders, func(folder string) bool { return slices.Contains(told, folder) }), places, asked); len(now.Left)+len(now.Away) > 0 {
		var names []string
		for _, folder := range slices.Concat(now.Left, now.Away) {
			name := filepath.Base(folder)
			names = append(names, name[:len(name)-9]+" in "+outs[folder]) // the name ends with a random part
		}
		parts = append(parts, partOf(earlierAttempts(names), "", now, nil, false, true))
	}
	owed := spec.LooksOwed(project)
	for _, path := range util.SortedKeys(owed) {
		out, record := owed[path], util.ReadMap(filepath.Join(filepath.Dir(path), "state.json"))["project_folder"]
		id, away := earlierAttempts([]string{filepath.Base(filepath.Dir(path)) + " in " + out}), spec.AwayAt(out, util.S(util.Get(record, "ino")), project)
		if gone := !strings.HasPrefix(path, out+"/"); away != "" && (gone && isDir(out+"/runs") || !gone && out != here) {
			parts = append(parts, partOf(id, "ajx was stopped before it looked again.", spec.Now{Lines: []string{away}}, nil, false, true))
			continue
		}
		if out == here || LockError(out) != nil || !strings.HasPrefix(path, out+"/") && !isDir(out+"/runs") { // the last is an orphan, below
			continue
		}
		if util.Get(record, "not_looked") == stoppedBefore {
			parts = append(parts, partOf(id, spec.ProjectNote(record, false), spec.Now{}, nil, true, true))
		}
	}
	for _, one := range spec.Orphans(project) {
		if LockError(one.Out) == nil {
			done, lie := spec.Now{Left: []string{one.Store}}, " Your files as they were before lie in "+strings.Join(one.Places, ", ")+"."
			if one.Away != "" {
				done, lie = spec.Now{Lines: []string{one.Away}}, ""
			}
			if len(spec.ReportsLeft(one.Out))+len(spec.ApartOf(one.Out)) > 0 || spec.Resolve(one.Out) != one.Out && len(util.GlobIn(one.Store, "reports/runs/*"))+len(util.GlobIn(one.Store, "apart/*")) > 0 {
				done.Left = nil // nobody may delete these; `ajx status` of that trial asks, or, with a link at the old path, a line of its own tells
			}
			parts = append(parts, partOf(earlierAttempts([]string{"in " + one.Out}), "ajx was stopped before it looked again, and "+map[bool]string{true: "another folder went on with it, or this one after it was made anew.", false: "its reports are not there any more."}[one.Went]+lie,
				done, nil, true, true))
		}
	}
	return parts
}

// KilledElsewhere are the other output folders of this trial in which an ajx was killed: nobody may go back to them. Each by the path that it has now, when
// the project was renamed since.
func KilledElsewhere(trial, here string) (outs []string) {
	for _, s := range killedElsewhere(trial, here) {
		outs = append(outs, s.Of)
	}
	return outs
}

// killedElsewhere are their stores, each Of the path that it has now.
func killedElsewhere(trial, here string) (found []spec.Store) {
	mine := spec.KeptFor(here)
	for _, s := range spec.Stores() {
		out, asked := s.At(), false
		for _, plan := range append(util.GlobIn(s.Dir, "apart/*/matrix-plan.json"), s.Dir+"/reports/matrix-plan.json") {
			made := util.S(util.ReadMap(plan)["trial_file"])
			asked = asked || made != "" && (made == trial || s.Mine(mine) && filepath.Base(made) == filepath.Base(trial))
		}
		if asked && s.Dir+"/reports" != mine.Reports() && !s.Anothers(mine) && LockError(s.Of) == nil && LockError(out) == nil {
			s.Of = out
			found = append(found, s)
		}
	}
	return found
}

// askElsewhere asks about attempts that were made in this folder under another path, or in the one that it is a copy of: ajx knows its copies by the path, and
// has one, or an owed cleanup, of an attempt that neither folder holds. It cannot take it over, for a copy (`cp -r`) whose original is away looks the same.
// left: what a killed ajx left at work there.
func askElsewhere(out string) []M { return waitElsewhere(out, true) }

// waitElsewhere: asks is false for who works in another output folder and is only told.
func waitElsewhere(out string, asks bool) (parts []M) {
	plan, waits, owed, drop := util.ReadMap(filepath.Join(out, "matrix-plan.json")), map[string][]string{}, map[string][]string{}, map[string][]string{}
	made, there, workers, plans, busy, dirs := util.Strings(plan["run_tokens"]), map[string]bool{}, map[string][]string{}, map[string]M{}, map[string]bool{}, map[string]string{}
	for copied, of := range spec.Elsewhere(out) {
		id, token, place := filepath.Base(copied), spec.TokenOf(copied), filepath.Dir(filepath.Dir(copied))
		apart, owes, then := filepath.Base(place) != "reports", owesIn(copied), util.ReadMap(filepath.Join(place, placeFile))
		if token == "" || !slices.Contains(made, token) {
			continue
		}
		here, whole, own := holds(out, copied)
		at, all, theirs := holds(of, copied)
		if at == token && LockError(of) != nil || all && theirs && !copyOf(then, of) {
			continue // an ajx works on it, or the first folder has it: that very folder, and none that `ajx put-back` or a clone made there since
		} else if here == token && (whole || !own || apart) || !owes && here != token && here != "" && !spec.OlderAttempt(spec.AttemptAt(out, id), copied) {
			continue // it is here, or was made anew
		}
		plans[of], dirs[of] = util.ReadMap(filepath.Join(place, "matrix-plan.json")), spec.StoreOf(copied)
		there[of], busy[of] = isDir(of) && stands(then, of, out, place), busy[of] || others(place, of, out)
		workers[of] = append(workers[of], util.S(util.ReadMap(filepath.Join(copied, "execute.process.json"))["token"]))
		if waits[of] = append(waits[of], id); owes {
			owed[of] = append(owed[of], id)
		} else if copyOf(then, of) && !exists(filepath.Join(copied, projectFile)) { // the first folder stands and can have it back, or with that look ajx still finds the person's own files
			drop[of] = append(drop[of], "`rm -r "+util.ShellQuote(copied)+"`")
		}
	}
	list := func(ids []string) string { return spec.InputList(slices.Compact(slices.Sorted(slices.Values(ids)))) }
	for _, of := range util.SortedKeys(waits) {
		trial, has, settle := spec.TrialOfPlan(out, out), "its reports", "Settle it there"
		left := leftThen(of, trial, func(l LeftWorker) bool { return !l.comparison() }, workers[of])
		if len(owed[of]) > 0 {
			has = "its reports, and the cleanup of " + list(owed[of]) + " is not confirmed"
		}
		if slices.Sort(drop[of]); len(drop[of]) > 0 && left == "" {
			has, settle = has+". When you do not need them, this deletes them for good, and a run pays for new ones: "+strings.Join(drop[of], " and "), map[bool]string{true: "Settle the rest there", false: "Else settle it there"}[len(owed[of]) > 0]
		}
		lacks, starts, anew := "this folder does not have all of it, so nothing is started or handed out here.", ", and then ajx starts here again", " If this folder is a copy, you can also set a new output_dir, where all attempts are paid again."
		if !asks {
			lacks, starts, anew = "`"+spec.Resolve(out)+"` does not have all of it.", "", " To go on with it, set output_dir to that folder again."
		}
		says := fmt.Sprintf("made in `%s`, and %s ajx still has %s. What ajx has lies in `%s`. More than one folder was renamed or moved since, or its old place is gone, so ajx cannot name one move that brings all back.%s %s",
			of, lacks, has, dirs[of], anew, left)
		if busy[of] {
			says = fmt.Sprintf("made in `%s`, and %s ajx still has %s. What ajx has lies in `%s`. %s%s %s", of, lacks, has, dirs[of], othersFirst, anew, left)
		} else if is, was := wayBack(plans[of], of, out, trial); is != "" {
			says = fmt.Sprintf("made in `%s`, and %s ajx still has %s. "+
				"%s: if `%s` was renamed, moved or deleted since, first move `%s` to that path%s. Then type `ajx status %s`, do what it says of %s, and move the folder here again.%s %s",
				of, lacks, has, settle, was, is, taken(was, " (before that, what stands there now aside)"), util.ShellQuote(of), list(waits[of]), anew, left)
		}
		if there[of] {
			says = fmt.Sprintf("made in `%s`, and %s That folder still stands, and ajx has the only copy of %s. "+
				"Type `ajx status %s` and do what it says of %s: `ajx put-back` brings the reports back there%s.%s %s",
				of, lacks, has, util.ShellQuote(of), list(waits[of]), starts, anew, left)
		}
		part := partOf(list(waits[of]), "", spec.Now{Lines: []string{strings.TrimSpace(says)}}, nil, false, false)
		part["reports"], part["left"], part["trial"] = true, left, trial
		parts = append(parts, part)
	}
	return parts
}

// leftThen is what to say of the workers that were left for the output folder of, where the folder of this trial can have been then: of its own ones (wanted), and of
// the attempts told of (workers) also when they are of another folder.
func leftThen(of, trial string, wanted func(LeftWorker) bool, workers []string) string {
	own, others := ownLeft(allLeftWorkers(of, false, false), trial)
	own = slices.DeleteFunc(own, func(l LeftWorker) bool { return !wanted(l) })
	others = slices.DeleteFunc(others, func(l LeftWorker) bool { return !slices.Contains(workers, l.Token) })
	return strings.TrimSpace(LeftText(own, trial, false) + " " + LeaveText(others))
}

// heldThere has a line for each attempt of this trial that ajx holds from another place, when this folder can be the one that it was made in: its cleanup is owed, or
// (starts) a start here would pay for it a second time. It looks at all copies, whatever was renamed since, and asks nothing: where it is sure, askElsewhere refuses.
func heldThere(sp M, out string, starts bool) (lines []string) {
	plan := util.ReadMap(filepath.Join(out, "matrix-plan.json"))
	if len(askElsewhere(out)) > 0 {
		return nil
	}
	trial, project := util.OrStr(util.S(sp["path"]), util.S(plan["trial_file"])), util.S(util.Get(sp, "task", "fixture_dir"))
	told := owedElsewhere(util.S(sp["path"]), spec.Resolve(out))
	named := func(id, of string, pays bool) bool { // the cleanup alone, or also that ajx has the reports
		return slices.ContainsFunc(told, func(part M) bool {
			line := ProjectLine(part)
			return (strings.Contains(line, id+" in ") || strings.Contains(line, id+",")) && strings.Contains(line, of) && (!pays || part["left"] != nil)
		})
	}
	starts = starts && (len(plan) > 0 || util.OrStr(util.S(sp["_own_output_dir"]), out) == out) // `ajx ci --output` with a new folder orders new attempts
	copies := spec.Elsewhere(out)
	for _, copied := range util.GlobIn(filepath.Dir(spec.KeptFor(out).Reports()), "apart/*/runs/*") { // another trial worked here in between
		copies[copied] = spec.Resolve(out)
	}
	for _, copied := range util.SortedKeys(copies) {
		id, of, place := filepath.Base(copied), copies[copied], filepath.Dir(filepath.Dir(copied))
		here, there, made := spec.AttemptAt(out, id), util.ReadMap(filepath.Join(place, placeFile)), util.ReadMap(filepath.Join(place, "matrix-plan.json"))
		token, owes, file := spec.TokenOf(copied), owesIn(copied), util.S(made["trial_file"])
		apart := filepath.Base(place) != "reports"
		pays := starts && (!apart || spec.SameFolder(util.MapOr(there["trial"]), filepath.Dir(trial), filepath.Join(place, placeFile))) && util.Get(util.ReadMap(filepath.Join(copied, "state.json")), "stages", "execute", "status") != nil && sameTask(made, sp) && !isTerminal(util.S(util.Get(util.ReadMap(filepath.Join(here, "state.json")), "stages", "execute", "status"))) && spec.InPlan(out, sp, id)
		sure := apart && pays // this is the very folder of its trial, whoever works at the old path now
		if token == "" || token == spec.TokenOf(here) || !pays && (!owes || of == spec.Resolve(out)) || named(id, of, pays) || !sure && spec.Resolve(of) != spec.Resolve(out) && LockError(of) != nil ||
			made["trial_id"] != util.Or(util.Get(sp, "trial", "id"), plan["trial_id"]) || made["product"] != util.Or(util.Get(sp, "trial", "product"), plan["product"]) {
			continue
		} else if sameTrial := util.Map(there["trial"]); !sure && stands(there, of, out, place) && !(pays && trial == file) || trial != file && (stands(sameTrial, filepath.Dir(file), filepath.Dir(trial), place) || stillBeside(filepath.Join(filepath.Dir(trial), filepath.Base(file)), trial, made, sure)) ||
			spec.TokenOf(spec.AttemptAt(spec.Moved(file, trial, of), id)) == token {
			continue // the folder or the trial that it is of stands, or holds it
		} else if written := filepath.Join(place, placeFile); !sure && !spec.SameFolder(sameTrial, filepath.Dir(trial), written) && !spec.SameFolder(there, out, written) &&
			!spec.SameFolder(util.MapOr(util.ReadMap(filepath.Join(copied, "state.json"))["project_folder"]), project, written) &&
			!(sameTrial["dev"] != spec.Folder(filepath.Dir(trial))["dev"] && slices.ContainsFunc(changeTimes(trial, util.S(util.Get(sp, "task", "prompt_path"))), func(at any) bool { return slices.Contains(util.List(sameTrial["changed"]), at) })) &&
			!(owes && plan["output_dir"] == of && !lexists(of)) {
			continue
		}
		when, what, way, comes := "", "its cleanup is not confirmed", "Else there is nothing to do here.", owes || !apart // no command brings back what was set apart
		if exists(filepath.Join(here, "state.json")) {
			if when = "earlier "; spec.OlderAttempt(here, copied) {
				when = "later "
			}
		}
		if pays {
			if what = "ajx still has its reports: a start here pays for it a second time"; owes {
				what += ", and its cleanup is not confirmed"
			}
		}
		if files := util.GlobIn(filepath.Dir(place), "all-*/f"); len(files) > 0 && exists(filepath.Join(copied, projectFile)) {
			way += " ajx was stopped before it looked at your project again. Your files as they were before that attempt lie in `" + strings.Join(files, "`, `") + "`."
		}
		is, was := wayBack(made, of, out, trial)
		if comes && others(place, of, out) {
			way = othersFirst + " " + way
		} else if comes && is != "" && (trial != file || spec.SameFolder(there, out, filepath.Join(place, placeFile))) {
			if now := spec.Moved(file, trial, of); now != of && now != spec.Resolve(out) {
				way = "To go on with it, set output_dir to `" + now + "` again. " + way
			}
			way = fmt.Sprintf("If this folder is the one that stood there, let no ajx work here, %smove `%s` back to `%s`, type `ajx status %s`, do what it says of %s, and move the folder here again. ",
				taken(was, "move what stands at `"+was+"` now aside, then "), is, was, util.ShellQuote(of), id) + way
		} else if comes && (trial == file || spec.SameFolder(util.MapOr(there["trial"]), filepath.Dir(trial), filepath.Join(place, placeFile))) && of != spec.Resolve(out) && isDir(filepath.Dir(of)) {
			way = fmt.Sprintf("To go on with it, type `ajx status %s`, do what it says of %s, and set output_dir to that folder again. ", util.ShellQuote(of), id) + way
		} else {
			way = "If this folder is not the one that stood there, there" + strings.TrimPrefix(way, "Else there")
		}
		worker := util.S(util.ReadMap(filepath.Join(copied, "execute.process.json"))["token"])
		left := leftThen(of, trial, func(l LeftWorker) bool { return l.Token == worker }, []string{worker})
		lines = append(lines, strings.TrimSpace(fmt.Sprintf("%s was made %sin `%s`, and %s. What ajx has of it lies in `%s`. %s %s", id, when, of, what, copied, way, left)))
	}
	return lines
}

// HeldElsewhere is all that a start would say of what ajx holds from another place, for who only looks. dryRun: also what it would ask first.
func HeldElsewhere(sp M, dryRun bool) (lines []string) {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	if dryRun && LockError(out) == nil {
		for _, part := range asks(out) {
			lines = append(lines, ProjectLine(part))
		}
	}
	for _, part := range owedElsewhere(util.S(sp["path"]), spec.Resolve(out)) {
		lines = append(lines, ProjectLine(part))
	}
	return append(lines, heldThere(sp, out, true)...)
}

// stillBeside: the first trial file is another one than mine, and stands beside it. strict: it is that trial still.
func stillBeside(first, mine string, made M, strict bool) bool {
	if filepath.Base(first) == filepath.Base(mine) || !strict {
		return filepath.Base(first) != filepath.Base(mine) && exists(first)
	}
	sp, err := spec.Load(first, spec.LoadOpts{CleanupOnly: true})
	return err == nil && util.Get(sp, "trial", "id") == made["trial_id"]
}

// sameTask: the same prompt and settings, so a new attempt would be that one a second time.
func sameTask(made, sp M) bool {
	prompt := util.S(util.Get(sp, "task", "prompt_sha256"))
	return (prompt == "" || made["task_prompt_sha256"] == prompt) && (sp["cells"] == nil || len(ContractChanges(util.MapOr(made["cells_contract"]), CellsContract(sp))) == 0)
}

// stands: at that path is still the very folder that a record in place names, not another one that got its number, no link to one, and not mine under a second path.
func stands(folder M, path, mine, place string) bool {
	dev, ino := util.FileID(path)
	d, i := util.FileID(mine)
	return ino != "" && (d != dev || i != ino) && spec.Resolve(path) == path && (folder["ino"] == nil || spec.SameFolder(folder, path, filepath.Join(place, placeFile)))
}

// othersFirst stands for the way back while others is true.
const othersFirst = "Another folder stands at that path now, and ajx still has attempts of that one. When those are settled there, this line says how to bring this one back."

// others: what ajx has for that path is by now of another trial's folder, which stands there. So each command for that path is about the attempts of that one. The
// output folder does not tell: it can be deleted, and then its number on the disk goes to a new one.
func others(place, of, mine string) bool {
	first := util.Get(util.ReadMap(filepath.Join(place, placeFile)), "trial", "ino")
	return slices.ContainsFunc(spec.Stores(), func(s spec.Store) bool {
		is := util.MapOr(util.Get(s.Owner, "trial"))
		return s.Of == of && s.Dir != spec.StoreOf(place) && len(util.GlobIn(s.Dir, "reports/runs/*")) > 0 && is["ino"] != first && stands(is, util.S(is["path"]), mine, s.Dir+"/reports")
	})
}

// changeTimes: a move to another disk keeps them, and so does `cp -a`, so they count only on another disk. Whole seconds can come from an archive of a commit.
func changeTimes(files ...string) []any {
	times := []any{}
	for _, file := range files {
		if is, err := os.Stat(file); err == nil && is.ModTime().Nanosecond() != 0 {
			times = append(times, fmt.Sprint(is.ModTime().UnixNano()))
		}
	}
	return times
}

// wayBack are the folder to move and its path then, when that one move brings the output folder, the trial file and the starting files back to where they were when this
// plan was made. "" when no single move does.
func wayBack(plan M, of, out, trial string) (is, was string) {
	then, files := util.S(plan["trial_file"]), util.S(util.Get(plan, "task_inputs", "fixture_dir"))
	is = spec.Resolve(out)
	if now := spec.Moved(then, trial, of); now != of { // it went along with the trial, whatever the trial names now
		is = now
	}
	for was = of; then != "" && isFile(trial); is, was = filepath.Dir(is), filepath.Dir(was) {
		back := func(path string) string {
			if holdsPath(is, path) {
				return was + path[len(is):]
			}
			return path
		}
		if above := filepath.Dir(was); lexists(is) && isDir(above) && spec.Resolve(above) == above && // else a link above it makes the old path this very folder
			!holdsPath(was, is) && !holdsPath(is, was) && back(trial) == then &&
			(files == "" || back(filepath.Join(filepath.Dir(trial), files)) == filepath.Join(filepath.Dir(then), files)) {
			return is, was
		} else if filepath.Base(is) != filepath.Base(was) || filepath.Dir(is) == is || filepath.Dir(was) == was {
			break
		}
	}
	return "", ""
}

// taken are the words for when something stands at the path that a folder is to go back to: `mv` would put it INTO that.
func taken(path, words string) string {
	if lexists(path) {
		return words
	}
	return ""
}

// LeftElsewhere is what a killed ajx left at work for this folder under another path, "" for nothing. named: as
// spec.OutputName says. At this path another trial's folder can stand now, and nobody here is told how to end its worker: when nothing was
// ended, for it can be of this trial under another name, only that it runs.
func LeftElsewhere(out, named string, ended bool) string {
	var left []string
	_, mine := trialPath([]string{named})
	for _, part := range askElsewhere(out) {
		words := util.S(part["left"])
		if trial := util.S(part["trial"]); trial == "" || spec.Resolve(trial) == mine {
			left = append(left, words)
		} else if !ended {
			if before, _, cut := strings.Cut(words, " End it with: "); cut {
				words = before + " It can be the worker of another folder, so look whose it is before you end it."
			}
			left = append(left, words)
		}
	}
	return strings.TrimSpace(strings.Join(left, "\n"))
}

// holds: the token of the attempt in out that has the name of this copy, whether that is the copied one with all its files, and whether it was made there.
func holds(out, copied string) (token string, whole, own bool) {
	dir := spec.AttemptAt(out, filepath.Base(copied))
	token = spec.TokenOf(dir)
	return token, token != "" && token == spec.TokenOf(copied) && !spec.ReportsMiss(copied, dir), !MadeElsewhere(dir, util.ReadMap(filepath.Join(dir, "state.json")))
}

// settles drops the copies of attempts that this folder holds and looked after from the stores that nobody can tell to be its own: it was made anew, and went on with them.
func settles(out string) {
	for copied := range spec.Elsewhere(out) {
		if _, whole, own := holds(out, copied); whole && own && filepath.Base(filepath.Dir(filepath.Dir(copied))) == "reports" && !lexists(filepath.Join(spec.AttemptAt(out, filepath.Base(copied)), projectFile)) {
			spec.DropCopy(copied) // and no copy of a file of the project: the first folder can stand elsewhere
		}
	}
}

// AttemptsOf are the attempts in out.
func AttemptsOf(out string) (ids []string) {
	for _, path := range util.GlobIn(out, "runs/*/") {
		ids = append(ids, filepath.Base(path))
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// CleanupLeftIn is LeftCleanup for one of them.
func CleanupLeftIn(out, id string) (why, again string) {
	path := StateOf(out, id)
	state := util.ReadMap(path)
	return LeftCleanup(state, filepath.Dir(path))
}

// cleanupOwed says what the cleanup of one of them owes, with the command; "" for nothing.
func cleanupOwed(trial, out, id string) string {
	why, again := CleanupLeftIn(out, id)
	if why == "" {
		return ""
	} else if again != "" {
		why += ". This goes on with it: `" + again + "`"
	}
	text := spec.NameOutput(M{"trial": M{"output_dir": out}, "_own_output_dir": "?"}, why)
	return "its cleanup is not confirmed: " + strings.ReplaceAll(text, "<trial>", util.ShellQuote(trial)) + "."
}

// owes: the cleanup of this attempt in out is not confirmed. A run asks it at its end too, also when it was refused or stopped: then
// it is no longer to come.
func owes(out, id string) bool { return owesIn(filepath.Dir(StateOf(out, id))) }

func owesIn(dir string) bool {
	state := util.ReadMap(filepath.Join(dir, "state.json"))
	why, _ := LeftCleanup(util.ReadMap(filepath.Join(dir, "state.json")), dir) // it notes in what it gets
	return why != "" || CopiedAttempt(dir, state) == "" && notCleaned(dir, state, nil) != ""
}

// RenamedFrom is the path at which the attempts in out were made, when the folder got another one since; "" when not.
func RenamedFrom(out string) string {
	if was := util.S(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["output_dir"]); was != "" && spec.Resolve(was) != spec.Resolve(out) && spec.ApartFrom(out) == "" {
		return was
	}
	return ""
}

// owedElsewhere are parts of NotBack for the cleanups that they owe.
func owedElsewhere(trial, here string) (parts []M) {
	for _, s := range killedElsewhere(trial, here) {
		out, then := s.Of, util.MapOr(util.Get(s.Owner, "trial"))
		another := then["path"] == filepath.Dir(trial) && !s.Mine(spec.KeptFor(here))
		tell := func(id, folder string) {
			if owed := cleanupOwed(trial, folder, id); owed != "" {
				if was := RenamedFrom(folder); another { // no command of this trial reaches into the attempt of that one
					owed = fmt.Sprintf("its cleanup is not confirmed, and another folder than this one stood at `%s` then. If that one was renamed, `ajx status` of its trial says how to go on. If it is gone, what ajx has of the attempt lies in `%s`.", filepath.Dir(trial), folder)
				} else if folder == out && was != "" {
					owed = owedAfterRename(trial, out, out, was, id)
				}
				part := partOf(earlierAttempts([]string{id + " in " + out}), owed, spec.Now{}, nil, false, true)
				if parts = append(parts, part); folder != out || RenamedFrom(out) != "" {
					alsoInConsole(part)
				}
			}
		}
		if another {
			for _, dir := range append(util.GlobIn(s.Dir, "reports/runs/*"), util.GlobIn(s.Dir, "apart/*/runs/*")...) {
				tell(filepath.Base(dir), filepath.Dir(filepath.Dir(dir)))
			}
			continue
		}
		for _, id := range AttemptsOf(out) {
			tell(id, out)
		}
		for _, id := range spec.ReportsLeft(out) { // in question there
			tell(id, spec.KeptFor(out).Reports())
		}
		for _, part := range waitElsewhere(out, false) {
			part["who"], part["owed"], part["earlier"] = earlierAttempts([]string{util.S(part["who"]) + " in " + out}), true, true
			parts = append(parts, part)
		}
		parts = append(parts, slices.DeleteFunc(ApartParts(out), func(part M) bool { return part["owed"] == false })...)
	}
	return parts
}

// owedAfterRename is what the cleanup of an attempt in folder owes that was made at was, when the output folder is out now: no command works there before it is back.
func owedAfterRename(trial, out, folder, was, id string) string {
	why, again := CleanupLeftIn(folder, id)
	if why == "" {
		return ""
	}
	again = util.OrStr(again, "ajx status "+util.ShellQuote(was))
	owed := fmt.Sprintf("its cleanup is not confirmed: %s. It was made in `%s`, and ajx cannot name one move that brings all back. Its reports lie in `%s`.", why, was, filepath.Join(folder, "runs", id))
	if now, old := wayBack(util.ReadMap(filepath.Join(folder, "matrix-plan.json")), was, out, trial); now != "" {
		owed = fmt.Sprintf("its cleanup is not confirmed: %s. It was made in `%s`. %sMove `%s` back to `%s`, type `%s`, and give the folder its new name again.", why, was, taken(old, "Move what stands at `"+old+"` now aside. "), now, old, again)
	}
	return strings.ReplaceAll(spec.NameOutput(M{"trial": M{"output_dir": map[bool]string{true: was, false: folder}[folder == out]}, "_own_output_dir": "?"}, owed), "<trial>", util.ShellQuote(spec.Moved(spec.Resolve(out), was, trial)))
}

// storedCleanup is cleanupOwed for an attempt in ajx's own copies of out, also after a rename.
func storedCleanup(out, folder, id string) string {
	trial, plan := spec.TrialOfPlan(folder, out), util.ReadMap(filepath.Join(folder, "matrix-plan.json"))
	if trial != plan["trial_file"] { // both were renamed
		return owedAfterRename(trial, out, folder, util.S(plan["output_dir"]), id)
	}
	return cleanupOwed(trial, folder, id)
}

// StateOf is the state file of an attempt, or the one that ajx still has while others stand in the place of what it wrote last: at work it
// puts that back, and after a kill it asks. Of an attempt that is not there nothing counts.
func StateOf(out, id string) string {
	path := filepath.Join(out, "runs", id, "state.json")
	if kept := filepath.Join(spec.KeptFor(out).Reports(), "runs", id, "state.json"); isFile(kept) && lexists(path) && spec.OtherReports(filepath.Dir(path), filepath.Dir(kept)) {
		return kept
	}
	return path
}

// GoneReports are parts of NotBack for attempts whose reports went while ajx ran, or before it was killed.
func GoneReports(out string) (parts []M) {
	tell := func(id, text string) {
		parts = append(parts, partOf(id, "", spec.Now{Lines: []string{text}}, nil, false, false))
		parts[len(parts)-1]["reports"] = true
	}
	order := util.List(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["order"])
	for _, path := range util.GlobIn(out, "runs/*/state.json") {
		state, dir := util.ReadMap(path), filepath.Dir(path)
		if len(order) > 0 && !slices.Contains(util.Strings(order), filepath.Base(dir)) {
			continue // the trial does not plan it any more
		}
		way := "For a fresh attempt, which is paid again, use a new output_dir"
		if util.Get(state, "stages", "archive", "status") == "done" && util.Get(state, "teardown", "status") == "ok" { // else a cleanup needs the folder
			way += ", or delete `" + dir + "` and run again"
		}
		if state["output_gone"] == true {
			tell(filepath.Base(dir), "what its worker printed is gone from `"+dir+"`: something removed it while `ajx run` was at work, and ajx has no copy. Its checks were made; its report has a hole. "+way+".")
		}
	}
	if LockError(out) != nil { // it is at work, and looks itself
		return parts
	}
	return append(parts, asks(out)...)
}

// asks are the questions after a kill, or when ajx could not put back: something of what it wrote last is gone, or something else stands
// there. Nobody knows who did that, so nothing starts, counts or is handed out until a person chose.
func asks(out string) (parts []M) {
	followed := spec.KeptFor(out).Follow(func(path string) bool { return LockError(path) != nil })
	store := spec.KeptFor(out).Reports()
	ask := func(who, how, owed string) {
		copied := util.ShellQuote(filepath.Join(store, who))
		if followed != nil {
			how += fmt.Sprintf(" ajx could not note the new path of this folder (%v), so nothing comes back before that.", followed)
		}
		part := partOf(filepath.Base(who), "", spec.Now{Lines: []string{how + " An ajx was killed, or could not put it back, and still has its own. If you do not need that: " + util.OrStr(owed, "`rm -r "+copied+"`.") +
			" This puts back all that you did not remove, and moves what stands in the place to `replaced/`: `ajx put-back " + util.ShellQuote(store) + "`. Until then nothing is started, counted or handed out."}}, nil, false, false)
		part["reports"] = true
		parts = append(parts, part)
	}
	for _, id := range spec.ReportsLeft(out) {
		at, copied := filepath.Join(out, "runs", id), filepath.Join(store, "runs", id)
		how := "reports of it are gone from `" + out + "`: " + spec.InputList(spec.Missing(copied, at)) + "."
		if spec.OtherReports(at, copied) {
			how = fmt.Sprintf("another attempt stands in its place in `%s`, of %s; the one of ajx is of %s.", at, madeAt(at), madeAt(copied))
		}
		owed := storedCleanup(out, store, id)
		if lexists(at+"/state.json") && !spec.OtherReports(at, copied) {
			owed = "" // the folder holds that attempt, and names its cleanup itself
		} else if owed != "" { // who deletes the copy now would lose that
			owed += " Until then the cleanup waits, and after it this question says how to delete the copy."
		}
		ask("runs/"+id, how, owed)
	}
	for _, name := range spec.OlderBeside(out) {
		ask(name, "it is gone from `"+out+"`, or an older one stands there.", "")
	}
	return append(append(parts, askStrangers(out)...), askElsewhere(out)...)
}

// askStrangers asks about attempts that were made at this very path, when nobody can tell whether it was in this folder. So no line brings them in or deletes them.
func askStrangers(out string) (parts []M) {
	for _, s := range spec.Strangers(out) {
		var ids []string
		for _, copied := range util.GlobIn(s.Dir, "reports/runs/*") {
			if !exists(spec.AttemptAt(out, filepath.Base(copied)) + "/state.json") { // else nothing would be paid again
				ids = append(ids, filepath.Base(copied))
			}
		}
		if len(ids) > 0 {
			was := filepath.Dir(util.S(util.ReadMap(s.Dir + "/reports/matrix-plan.json")["trial_file"]))
			here, word := util.OrStr(spec.TrialFolder(out), was), util.ShellQuote(s.Dir+"/here")
			part := partOf(spec.InputList(ids), "", spec.Now{Lines: []string{fmt.Sprintf("made in `%s`, in a folder that stood at `%s` before this one. This one is a copy or a clone, or it was made anew since (by git, or from a backup), "+
				"and it does not have these reports, so nothing is started or handed out here. What ajx has of them lies in `%s`. If this is a copy or a clone, set a new output_dir: its own attempts are made there, and paid. "+
				"If this folder is the one that the reports are of, only made anew, say so with `echo %s > %s`, and type your command again. "+
				"Said in the wrong folder, this one gets the reports and the cleanup of the other one, and that one hears of them no more. Nothing is deleted, and until your next command `rm %s` takes it back.",
				out, was, s.Dir, util.ShellQuote(here), word, word)}}, nil, false, false)
			if s.Beside != "" {
				part = partOf(spec.InputList(ids), "", spec.Now{Lines: []string{fmt.Sprintf("made in `%s` with `%s`, which has the same output_dir, and ajx was stopped there. These reports are gone from there, and ajx still has its own in `%s`, "+
					"so nothing is started or handed out here. `ajx status %s` says how that one goes on. Set a new output_dir here: this one's own attempts are made there, and paid.", out, s.Beside, s.Dir, util.ShellQuote(s.Beside))}}, nil, false, false)
			}
			part["reports"] = true
			parts = append(parts, part)
		}
	}
	return parts
}

// madeAt is when the attempt in this folder was begun.
func madeAt(dir string) string {
	return util.OrStr(spec.PreparedAt(util.ReadMap(filepath.Join(dir, "state.json"))), "an unknown time")
}

// Question is that for a command that would start, count or hand out something; nil for none. mine: this process has the lock.
func Question(out string, mine bool) error {
	if !mine && LockError(out) != nil {
		return nil
	}
	return questionOf(asks(out))
}

func questionOf(parts []M) error {
	var lines []string
	for _, part := range parts {
		lines = append(lines, ProjectLine(part))
	}
	if len(lines) == 0 {
		return nil
	}
	return spec.Errorf("%s", strings.Join(lines, "\n"))
}

// InQuestion names the attempts that Question asks about. They have no verdict until a person chose.
func InQuestion(out string) []string {
	if LockError(out) != nil {
		return nil
	}
	return spec.ReportsLeft(out)
}

// ApartParts are parts of NotBack for the attempts of out that have a copy apart. owed: their cleanup is.
func ApartParts(out string) (parts []M) {
	for _, dir := range spec.ApartOf(out) {
		id, place := filepath.Base(dir), filepath.Dir(filepath.Dir(dir))
		owed := storedCleanup(out, place, id)
		part := partOf(fmt.Sprintf("The attempt %s of %s, which is not in `%s` any more", id, madeAt(dir), out),
			"ajx keeps its reports in `"+place+"` for 90 days. They count nowhere.", spec.Now{}, nil, false, false)
		if part["owed"] = owed != ""; owed != "" {
			part["note"] = owed + " When that is confirmed, this copy goes, and its reports with it."
			alsoInConsole(part)
		}
		parts = append(parts, part)
	}
	return parts
}

// UndoneParts tell of the files that a person changed while ajx worked, and that ajx put back (spec.CutAgain). None, or one.
func UndoneParts(out string, handsOn bool) (parts []M) {
	if line := spec.CutAgain(out, handsOn); line != "" {
		parts = append(parts, partOf("What was taken out can be back", "", spec.Now{Lines: []string{line}}, nil, false, false))
		parts[0]["owed"], parts[0]["reports"] = true, true
	}
	return parts
}

// SayUndone is for a command that makes pages or a file of these reports: before it does.
func SayUndone(out string, handsOn bool, log func(string)) {
	for _, part := range UndoneParts(out, handsOn) {
		log("NOTE " + ProjectLine(part))
	}
}

// alsoInConsole: this part names an owed cleanup, and nothing else in the console does.
func alsoInConsole(part M) {
	part["note"], part["kept"], part["things"], part["owed"], part["reports"] = "", part["note"], []any{part["note"]}, true, true
}

// Unsettled: something of that waits for a person.
func Unsettled(out string) bool {
	return len(GoneReports(out)) > 0 || slices.ContainsFunc(ApartParts(out), func(part M) bool { return part["owed"] == true })
}

// PutBackReports is `ajx put-back` for what asks names. said: "" when folder is not that.
func PutBackReports(folder string) (said string, err error) {
	folder = resolvePath(folder)
	out := spec.ApartFrom(folder)
	if out == "" || filepath.Base(folder) != "reports" {
		return "", nil
	} else if folder != spec.KeptFor(out).Reports() {
		return "", spec.Errorf("nothing was put back: ajx made the reports in `%s` in another folder than the one that stands at `%s` now. If that one was renamed, type `ajx status <its trial file>` there, and this command again", folder, filepath.Dir(out))
	} else if spec.AnotherTrials(out) {
		return "", spec.Errorf("the reports in `%s` are of another trial than the one that its trial file names now. Put trial.id and trial.product back as they were, or, when another trial's results stand in `%s`, move that folder aside. Then repeat this command", folder, out)
	}
	lock, err := AcquireMatrixLock(out)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	_, others := ownLeft(allLeftWorkers(out, true, false), "") // a run ends the worker of what is put back
	if others = slices.DeleteFunc(others, func(l LeftWorker) bool {
		return util.S(util.ReadMap(filepath.Join(folder, "runs", l.Run, "execute.process.json"))["token"]) != l.Token
	}); len(others) > 0 {
		return "", spec.Errorf("nothing was put back: %s", LeaveText(others))
	}
	back, gone := spec.ReportsOf(out, func(line string) { said += line + "\n" }).PutBack()
	for _, left := range LeftWorkers(out) { // its launch record came after the last second name: with it the worker can be ended
		if path := filepath.Join(out, "runs", left.Run, left.Stage+".process.json"); slices.Contains(back, left.Run) && !lexists(path) {
			if data, err := os.ReadFile(left.Path); err == nil {
				_ = util.WriteFileAtomic(path, data, 0o600)
			}
		}
	}
	if len(gone) > 0 {
		return said + "Not all is back.", spec.Errorf("%s cannot be put back: something else stands in the place, the disk is full, or the trial was moved. ajx still has it in `%s`", spec.InputList(util.SortedKeys(gone)), folder)
	}
	return said + "All that ajx had is back in `" + out + "`, as it was then. If you took a secret out of it since, do it again.", nil
}

// CleansUp is for a command that can clean up in out, before it begins. done, when all is said: a copy apart that owed a cleanup is not needed when
// that is confirmed in out now. No other command deletes a copy apart, whatever it looks at, and one that owes nothing stays.
func CleansUp(out string) (done func()) {
	owed := map[string]bool{}
	for _, copied := range spec.AllApart() {
		owed[spec.TokenOf(copied)] = owed[spec.TokenOf(copied)] || owesIn(copied)
	}
	return func() {
		for _, id := range AttemptsOf(out) {
			state := util.ReadMap(StateOf(out, id))
			if token := util.S(state["run_token"]); owed[token] && !owes(out, id) && !MadeElsewhere(filepath.Join(out, "runs", id), state) { // a copy that a person made says nothing of that
				spec.DropApart(token)
			}
		}
	}
}

// TrialOnRecord stands for the trial of an output folder whose trial file is gone, as far as NotBack asks for it.
func TrialOnRecord(out string) M {
	plan := util.ReadMap(filepath.Join(out, "matrix-plan.json"))
	project := util.S(util.Get(plan, "task_inputs", "fixture_dir"))
	if project != "" && !filepath.IsAbs(project) {
		project = filepath.Join(filepath.Dir(util.S(plan["trial_file"])), project)
	}
	if now := spec.Moved(util.S(plan["output_dir"]), spec.Resolve(out), project); isDir(now) { // renamed together
		project = now
	}
	return M{"task": M{"fixture_dir": project}, "trial": M{"output_dir": out}}
}

func earlierAttempts(names []string) string {
	if len(names) == 1 {
		return "An earlier attempt on this project, " + spec.ProjectName(names[0])
	}
	return "Earlier attempts on this project, " + spec.ProjectName(spec.InputList(names))
}

func partOf(who, note string, now spec.Now, files []any, unseen, earlier bool) M {
	return M{"who": who, "note": note, "kept": strings.Join(now.Lines, " "), "things": anyList(now.Lines), "command": now.Command, "end": now.End(),
		"files": append([]any{}, files...), "unseen": unseen, "earlier": earlier}
}

func attemptParts(ids []string, states []M, live bool, asked *spec.Asked) (parts []M, places map[string]bool) {
	places = map[string]bool{}
	part := func(who []string, note string) M {
		var records, files []any
		unseen := false
		for i, state := range states {
			if slices.Contains(who, ids[i]) {
				files = append(files, util.List(util.Get(state, "project_folder", "files"))...)
				unseen = unseen || !live && util.Get(state, "project_folder", "not_looked") == stoppedBefore
				records = append(records, state["project_folder"])
			}
		}
		now := spec.KeptNowAsked(asked, records...)
		maps.Copy(places, now.Told)
		return partOf(spec.InputList(who), note, now, files, unseen, false)
	}
	who, records := map[string][]string{}, map[string][]any{}
	var order []string
	for i, state := range states {
		record := util.Map(state["project_folder"])
		if live && util.S(util.Get(record, "not_looked")) == stoppedBefore {
			record = util.Copy(record)
			delete(record, "not_looked")
		}
		if note := spec.ProjectNote(record, false); note != "" || len(spec.KeptNowAsked(asked, record).Lines) > 0 {
			if who[note] == nil {
				order = append(order, note)
			}
			who[note], records[note] = append(who[note], ids[i]), append(records[note], record)
		}
	}
	open := 0 // of those with other words, how many took what is not back
	for _, note := range order {
		if len(order) > 1 && strings.HasPrefix(note, "Your project") && len(spec.KeptNowAsked(asked, records[note]...).Lines) > 0 {
			open++
		}
	}
	// said once: a watcher writes other files each time, and of what is not back the steps are one set. Each attempt's own list is on its record.
	if len(order) > 2 || open > 1 {
		var changed []string
		var lists [][]string
		more := 0 // than are kept by name
		for i, state := range states {
			if record := util.Map(state["project_folder"]); util.Int(record["count"], 0) > 0 {
				names := util.Strings(record["files"])
				changed, lists, more = append(changed, ids[i]), append(lists, names), more+util.Int(record["count"], 0)-len(names)
			}
		}
		if len(changed) > 2 || open > 1 {
			files := spec.JoinProjectChanges(lists...)
			parts = append(parts, part(changed, spec.ProjectNote(M{"count": int64(len(files) + more), "files": anyList(files)}, true)))
			order = slices.DeleteFunc(order, func(note string) bool {
				return strings.HasPrefix(note, "Your project") && !strings.Contains(note, "ajx could not see")
			})
		}
	}
	for _, note := range order {
		same := who[note]
		if len(same) > 1 {
			for i, state := range states {
				if ids[i] == same[0] {
					note = spec.ProjectNote(state["project_folder"], true)
				}
			}
		}
		parts = append(parts, part(same, note))
	}
	return parts, places
}

// looksAgain takes the second look of attempts on this project that an ajx was killed before, in every output folder. Their own
// stages would do it, but may be over, or be refused because of the very change, or nobody goes back to them. The caller holds
// the lock of out.
func looksAgain(sp M, out string, log func(string)) {
	locked := map[string]bool{spec.Resolve(out): true, spec.ApartFrom(out): true} // of a copy: RunMatrix has both
	owed, madeIn := spec.LooksOwed(util.S(util.Get(sp, "task", "fixture_dir"))), map[string]string{}
	for _, path := range util.GlobIn(out, "runs/*/"+projectFile) { // of a folder that was renamed since
		state := util.ReadMap(filepath.Join(filepath.Dir(path), "state.json"))
		from, copied := locate(filepath.Dir(path), state, sp)
		if from = wasIn(filepath.Dir(path), state, from); from == "" || copied {
			continue
		}
		for stored := range owed { // once for each attempt
			if token := util.S(state["run_token"]); token != "" && spec.TokenOf(filepath.Dir(stored)) == token {
				delete(owed, stored)
			}
		}
		owed[path], madeIn[path] = spec.Resolve(out), from
	}
	for _, path := range util.SortedKeys(owed) {
		dir, of := filepath.Dir(path), owed[path]
		if state := util.ReadMap(filepath.Join(dir, "state.json")); madeIn[path] == "" && strings.HasPrefix(dir, of+"/") {
			from, _ := locate(dir, state, sp)
			madeIn[path] = wasIn(dir, state, from)
		}
		stored := !strings.HasPrefix(dir, of+"/") // the reports are gone, and the look is made with what ajx has of them
		if stored && !isDir(of) {
			if LockError(of) != nil { // the lock itself would make the folder again
				continue
			}
		} else if !locked[of] {
			lock, err := AcquireMatrixLock(of)
			if err != nil {
				continue // an ajx is at work there
			}
			defer lock.Close()
			locked[of] = true
		}
		state := util.ReadMap(filepath.Join(dir, "state.json"))
		place := state["place"]
		if stored {
			delete(state, "place") // it is no copy that a person made
		}
		record := util.Map(state["project_folder"])
		if (stored || of != spec.Resolve(out)) && spec.IsAnother(record, util.S(util.Get(sp, "task", "fixture_dir")), path) {
			continue // that attempt began in another folder: what it lost is not lost here
		}
		if left := AbandonedAttempt(dir, state); record == nil || left != nil && left.MayRun() || LeftRunning(state, dir) != "" || CopiedAttempt(dir, state) != "" ||
			!stored && slices.Contains(spec.ReportsLeft(of), filepath.Base(dir)) {
			continue // its worker may be at work, or a person is still to say whose reports these are
		}
		if state["place"] = place; record["not_looked"] == stoppedBefore {
			record["paused"] = true
		}
		sp := util.Copy(sp)
		sp["trial"] = util.Copy(util.MapOr(sp["trial"]))
		util.Map(sp["trial"])["output_dir"] = of
		run := &Run{Spec: sp, RunID: filepath.Base(dir), OutDir: of, RunDir: dir, StatePath: filepath.Join(dir, "state.json"), State: state, Log: log, projectOpen: true, copied: stored, gitAsked: stored, looks: true, madeIn: madeIn[path]}
		if !stored {
			run.reports = spec.ReportsHeld(of, run.RunID) // else the state from before this look could come back
		}
		run.projectCloses()
		spec.KeptFor(of).Finish() // the copy of all has done its work, unless another one still has to look
	}
	for _, path := range util.GlobIn(out, "runs/*/state.json") {
		state := util.ReadMap(path)
		if record := util.Map(state["project_folder"]); util.Get(record, "not_looked") == stoppedBefore && !exists(filepath.Join(filepath.Dir(path), projectFile)) {
			record["not_looked"] = "it was stopped before it looked again, and what it had written down of the folder is gone"
			_ = util.WriteRecord(path, state)
		}
	}
}

// ProjectGone: a trial does not load without the folder of its starting files. When a command of an attempt took that folder,
// this says what ajx has of it; "" for nothing.
func ProjectGone(trial string) string {
	sp, err := spec.Load(trial, spec.LoadOpts{CleanupOnly: true})
	if project := util.S(util.Get(sp, "task", "fixture_dir")); err != nil || project == "" || exists(project) {
		return ""
	}
	if lock, err := AcquireMatrixLock(util.S(util.Get(sp, "trial", "output_dir"))); err == nil {
		defer lock.Close()
		looksAgain(sp, util.S(util.Get(sp, "trial", "output_dir")), func(string) {})
	}
	return strings.Join(ProjectLines(sp, nil, nil, false), " ")
}
