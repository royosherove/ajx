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
		record["dev"], record["ino"], record["store"] = r.projectBefore.Dev, r.projectBefore.Ino, filepath.Dir(store.Reports())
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
	copies, why, stays, in, quiet := "", "", "", "", 0
	if before == nil {
		if before, err = spec.ReadProjectFiles(path); err == nil {
			before.Dev, before.Ino = util.S(record["dev"]), util.S(record["ino"])
		}
	}
	place, former := r.projectWas()
	today := spec.Resolve(util.S(util.Get(r.Spec, "task", "fixture_dir")))
	if err == nil && former != nil && (before.Folder == place || before.Folder == today) && r.projectBefore == nil { // the copies lie in the store of the old path
		before.Folder, store = today, former
	} else {
		former = nil
	}
	if err == nil && r.looks && before.Folder != today && spec.SameFolder(record, today, path) {
		before.Folder = today // that very project has another path now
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
	if stays != "" && !left {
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
			_ = os.Remove(path)
			if former != nil {
				spec.KeptFor(r.OutDir).Closes(r.RunID)
				if copied := former.Reports() + "/runs/" + r.RunID; !exists(copied + "/state.json") { // spec.Settle left it for this look
					spec.DropCopy(copied)
				}
				former.Finish()
			}
		} else if before != nil && !exists(path) {
			_ = before.Save(path) // a command of the trial removed it
		}
	}
}

// projectWas is where the project of an attempt lay when it was made, and the store of its output folder then: since then a folder was renamed. nil when none was.
// In ajx's copy of the reports it is the store that this copy lies in, and no place.
func (r *Run) projectWas() (string, *spec.Kept) {
	if from := spec.ApartFrom(r.OutDir); from != "" {
		return "", spec.KeptFor(from)
	}
	made := wasIn(r.RunDir, r.State, r.madeIn)
	if made == "" || r.copied {
		return "", nil
	}
	project := spec.Resolve(util.S(util.Get(r.Spec, "task", "fixture_dir")))
	was, is := apartAt(resolvePath(made), resolvePath(r.RunDir))
	if project == is || strings.HasPrefix(project, is+"/") {
		project = was + project[len(is):]
	}
	return project, spec.KeptFor(filepath.Dir(filepath.Dir(made)))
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
		for _, line := range laterThere(here) {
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
			if len(spec.ReportsLeft(one.Out))+len(spec.ApartOf(one.Out)) > 0 {
				done.Left = nil // nobody may delete these; `ajx status` of that trial asks
			}
			parts = append(parts, partOf(earlierAttempts([]string{"in " + one.Out}), "ajx was stopped before it looked again, and the reports are gone."+lie,
				done, nil, true, true))
		}
	}
	return parts
}

// KilledElsewhere are the other output folders of this trial in which an ajx was killed: nobody may go back to them. Each by the path that it has now, when
// the project was renamed since.
func KilledElsewhere(trial, here string) (outs []string) {
	for _, of := range spec.KilledIn() {
		store := filepath.Dir(spec.KeptFor(of).Reports())
		for _, plan := range append(util.GlobIn(store, "apart/*/matrix-plan.json"), store+"/reports/matrix-plan.json") {
			out, made := of, util.S(util.ReadMap(plan)["trial_file"])
			if made == "" || trial == "" {
				continue
			} else if made != trial {
				out = movedTo(filepath.Dir(plan), made, trial, of)
			}
			if out != "" && out != here && !slices.Contains(outs, out) && LockError(of) == nil && LockError(out) == nil {
				outs = append(outs, out)
			}
		}
	}
	return outs
}

// trialPlace is the folder of the trial file, by its number on the disk: from there the output folder is found, whatever path it all has.
func trialPlace(sp M) M {
	folder := spec.Resolve(filepath.Dir(util.S(sp["path"])))
	dev, ino := util.FileID(folder)
	return M{"path": folder, "dev": dev, "ino": ino}
}

// movedTo is where path lies now, when what stood at was stands at is, renamed together with the trial of the copies in place. "" when that is not so: then it is
// a copy, another folder, or nothing was renamed.
func movedTo(place, was, is, path string) string {
	then := util.Map(util.ReadMap(filepath.Join(place, placeFile))["trial"])
	was, is = spec.Resolve(was), spec.Resolve(is)
	trial := util.S(then["path"])
	if now := spec.Moved(was, is, trial); trial == "" || now == trial || !spec.SameFolder(then, now, filepath.Join(place, placeFile)) { // a later look writes to the states, never to this file
		return ""
	}
	return spec.Moved(was, is, path)
}

// EndLeftBefore ends the workers that a killed ajx left for this very output folder when it had another path: those that ajx's copies name by their token, for
// another folder can have come to that path.
func EndLeftBefore(out string) {
	tokens := map[string][]string{}
	for copied, of := range spec.Elsewhere(out) {
		if token := util.S(util.ReadMap(filepath.Join(copied, "execute.process.json"))["token"]); token != "" && movedTo(filepath.Dir(filepath.Dir(copied)), of, out, of) != "" {
			tokens[of] = append(tokens[of], token)
		}
	}
	for of, mine := range tokens {
		endLeft(slices.DeleteFunc(allLeftWorkers(of, false, false, ""), func(l LeftWorker) bool { return !slices.Contains(mine, l.Token) }), func(string) {})
	}
}

// askElsewhere asks about attempts that were made in this folder under another path, or in the one that it is a copy of: ajx knows its copies by the path, and
// has one, or an owed cleanup, of an attempt that neither folder holds. It cannot take it over, for a copy (`cp -r`) whose original is away looks the same.
// left: what a killed ajx left at work there.
func askElsewhere(out string) []M { return waitElsewhere(out, true) }

// waitElsewhere: asks is false for who works in another output folder and is only told.
func waitElsewhere(out string, asks bool) (parts []M) {
	plan, waits, owed, drop := util.ReadMap(filepath.Join(out, "matrix-plan.json")), map[string][]string{}, map[string][]string{}, map[string][]string{}
	made, stands, workers := util.Strings(plan["run_tokens"]), map[string]bool{}, map[string][]string{}
	for copied, of := range spec.Elsewhere(out) {
		id, token, place := filepath.Base(copied), spec.TokenOf(copied), filepath.Dir(filepath.Dir(copied))
		apart, owes, then := filepath.Base(place) != "reports", owesIn(copied), util.ReadMap(filepath.Join(place, placeFile))
		if token == "" || !slices.Contains(made, token) && (apart && !owes || movedTo(place, of, out, of) == "" ||
			!spec.SameFolder(then, out, filepath.Join(place, placeFile)) && lexists(filepath.Join(spec.AttemptAt(out, id), "state.json"))) { // a whole folder was put there, and nothing in it would be paid again
			continue
		} else if len(plan) == 0 { // it went with the folder
			plan = util.ReadMap(filepath.Join(place, "matrix-plan.json"))
		}
		here, whole, own := holds(out, copied)
		there, all, theirs := holds(of, copied)
		if there == token && LockError(of) != nil || all && theirs && !copyOf(then, of) {
			continue // an ajx works on it, or the first folder has it: that very folder, and none that `ajx put-back` or a clone made there since
		} else if here == token && (whole || !own || apart) || !owes && here != token && here != "" && !spec.OlderAttempt(spec.AttemptAt(out, id), copied) {
			continue // it is here, or was made anew
		}
		stands[of] = isDir(of) && !copyOf(then, of)
		workers[of] = append(workers[of], util.S(util.ReadMap(filepath.Join(copied, "execute.process.json"))["token"]))
		if waits[of] = append(waits[of], id); owes {
			owed[of] = append(owed[of], id)
		} else if copyOf(then, of) && !exists(filepath.Join(copied, projectFile)) { // the first folder stands and can have it back, or with that look ajx still finds the person's own files
			drop[of] = append(drop[of], "`rm -r "+util.ShellQuote(copied)+"`")
		}
	}
	list := func(ids []string) string { return spec.InputList(slices.Compact(slices.Sorted(slices.Values(ids)))) }
	for _, of := range util.SortedKeys(waits) {
		trial, has, settle := util.S(plan["trial_file"]), "its reports", "Settle it there"
		was, is := of, spec.Resolve(out)
		tops := []string{} // the folder of the trial, and that of the starting files around it, when they moved along
		if rel, err := filepath.Rel(util.S(plan["output_dir"]), trial); err == nil && isFile(filepath.Join(is, rel)) && filepath.Join(is, rel) != trial {
			files, first := util.S(util.Get(plan, "task_inputs", "fixture_dir")), filepath.Dir(trial)
			trial = filepath.Join(is, rel)
			tops = append(tops, filepath.Dir(trial))
			if around := filepath.Join(tops[0], files); around != filepath.Join(first, files) && holdsPath(around, trial) {
				tops = append(tops, around)
			}
		}
		for filepath.Base(was) == filepath.Base(is) && was != "/" && is != "/" && (!isDir(filepath.Dir(was)) || slices.ContainsFunc(tops, func(top string) bool { return top != is && holdsPath(top, is) })) {
			was, is = filepath.Dir(was), filepath.Dir(is)
		}
		first := spec.Moved(spec.Resolve(out), of, trial)                             // where the trial was then
		left := LeftText(slices.DeleteFunc(LeftWorkers(of), func(l LeftWorker) bool { // when another folder came to that path, a worker can be of that one
			return l.comparison() || first != trial && lexists(first) && !stands[of] && !slices.Contains(workers[of], l.Token)
		}), trial, false)
		look := of
		if there := map[bool]string{true: of, false: out}[stands[of]]; trial != "" && !isDir(filepath.Join(there, "runs")) && !exists(filepath.Join(there, "matrix-plan.json")) {
			look = first // the output folder is gone, and `ajx status` cannot be asked about it
		}
		if len(owed[of]) > 0 {
			has = "its reports, and the cleanup of " + list(owed[of]) + " is not confirmed"
		}
		if slices.Sort(drop[of]); len(drop[of]) > 0 && left == "" {
			has, settle = has+". When you do not need them, this deletes them for good, and a run pays for new ones: "+strings.Join(drop[of], " and "), map[bool]string{true: "Settle the rest there", false: "Else settle it there"}[len(owed[of]) > 0]
		}
		lacks, starts, anew := "this folder does not have all of it, so nothing is started or handed out here.", ", and then ajx starts here again", " If this folder is a copy, you can also set a new output_dir, where all attempts are paid again."
		if !asks {
			lacks, starts, anew = "`"+spec.Resolve(out)+"` does not have all of it.", "", ""
		}
		says := fmt.Sprintf("made in `%s`, and %s ajx still has %s. "+
			"%s: if `%s` was renamed, moved or deleted since, first move `%s` to that path (and what stands there now aside). Then type `ajx status %s`, do what it says of %s, and move the folder here again.%s %s",
			of, lacks, has, settle, was, is, util.ShellQuote(look), list(waits[of]), anew, left)
		if stands[of] {
			says = fmt.Sprintf("made in `%s`, and %s That folder still stands, and ajx has the only copy of %s. "+
				"Type `ajx status %s` and do what it says of %s: `ajx put-back` brings the reports back there%s.%s %s",
				of, lacks, has, util.ShellQuote(look), list(waits[of]), starts, anew, left)
		}
		part := partOf(list(waits[of]), "", spec.Now{Lines: []string{strings.TrimSpace(says)}}, nil, false, false)
		part["reports"], part["left"] = true, left
		parts = append(parts, part)
	}
	return parts
}

// laterThere tells of attempts whose cleanup is owed and that were made at the path where this folder was before, after its own or before: a backup can have been
// copied over them since, the folder was made anew, or this is a copy. Nothing here would be paid again, so it is no question.
func laterThere(out string) (lines []string) {
	plan, copies := util.ReadMap(filepath.Join(out, "matrix-plan.json")), spec.Elsewhere(out)
	was := util.S(plan["output_dir"])
	if was == "" || len(askElsewhere(out)) > 0 {
		return nil
	}
	for _, copied := range util.SortedKeys(copies) {
		if was, when := copies[copied], "earlier"; (was == util.S(plan["output_dir"]) && !lexists(was) || movedTo(filepath.Dir(filepath.Dir(copied)), was, out, was) != "") &&
			owesIn(copied) && !slices.Contains(util.Strings(plan["run_tokens"]), spec.TokenOf(copied)) {
			if spec.OlderAttempt(spec.AttemptAt(out, filepath.Base(copied)), copied) {
				when = "later"
			}
			lines = append(lines, fmt.Sprintf("%s was made %s in `%s`, and its cleanup is not confirmed. What ajx has of it lies in `%s`. If this folder is the one that stood there, move it back and type `ajx status %s`. "+
				"Else there is nothing to do here.", filepath.Base(copied), when, was, copied, util.ShellQuote(was)))
		}
	}
	return lines
}

// LeftElsewhere is what a killed ajx left at work for this folder under another path, "" for nothing.
func LeftElsewhere(out string) string {
	var left []string
	for _, part := range askElsewhere(out) {
		left = append(left, util.S(part["left"]))
	}
	return strings.TrimSpace(strings.Join(left, "\n"))
}

// holds: the token of the attempt in out that has the name of this copy, whether that is the copied one with all its files, and whether it was made there.
func holds(out, copied string) (token string, whole, own bool) {
	dir := spec.AttemptAt(out, filepath.Base(copied))
	token = spec.TokenOf(dir)
	return token, token != "" && token == spec.TokenOf(copied) && !spec.ReportsMiss(copied, dir), !MadeElsewhere(dir, util.ReadMap(filepath.Join(dir, "state.json")))
}

// settles drops the copies for other paths of attempts that this folder holds: it was renamed, and goes on with them.
func settles(out string) {
	for copied := range spec.Elsewhere(out) {
		if _, whole, own := holds(out, copied); whole && own && filepath.Base(filepath.Dir(filepath.Dir(copied))) == "reports" {
			spec.Settle(copied)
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
	for _, out := range KilledElsewhere(trial, here) {
		tell := func(id, folder string) {
			if owed := cleanupOwed(trial, folder, id); owed != "" {
				if was := RenamedFrom(folder); folder == out && was != "" { // no command works there before it is back
					why, again := CleanupLeftIn(out, id)
					old, now := spec.ApartAt(was, spec.Resolve(out))
					again = util.OrStr(again, "ajx status "+util.ShellQuote(was))
					owed = fmt.Sprintf("its cleanup is not confirmed: %s. It was made in `%s`. Move `%s` back to `%s`, type `%s`, and give the folder its new name again.", why, was, now, old, again)
					owed = strings.ReplaceAll(spec.NameOutput(M{"trial": M{"output_dir": was}, "_own_output_dir": "?"}, owed), "<trial>", util.ShellQuote(spec.Moved(spec.Resolve(out), was, trial)))
				}
				part := partOf(earlierAttempts([]string{id + " in " + out}), owed, spec.Now{}, nil, false, true)
				if parts = append(parts, part); folder != out || RenamedFrom(out) != "" {
					alsoInConsole(part)
				}
			}
		}
		for _, id := range AttemptsOf(out) {
			tell(id, out)
		}
		for _, id := range spec.ReportsLeft(out) { // in question there
			tell(id, spec.KeptFor(out).Reports())
		}
		for _, line := range laterThere(out) {
			parts = append(parts, partOf("NOTE", "", spec.Now{Lines: []string{line}}, nil, false, false))
		}
		for _, part := range waitElsewhere(out, false) {
			part["who"], part["owed"], part["earlier"] = earlierAttempts([]string{util.S(part["who"]) + " in " + out}), true, true
			parts = append(parts, part)
		}
		parts = append(parts, slices.DeleteFunc(ApartParts(out), func(part M) bool { return part["owed"] == false })...)
	}
	return parts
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
	store := spec.KeptFor(out).Reports()
	ask := func(who, how, owed string) {
		copied := util.ShellQuote(filepath.Join(store, who))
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
		owed := cleanupOwed(util.S(util.ReadMap(store + "/matrix-plan.json")["trial_file"]), store, id)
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
	return append(parts, askElsewhere(out)...)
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
		owed := cleanupOwed(util.S(util.ReadMap(filepath.Join(place, "matrix-plan.json"))["trial_file"]), place, id)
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
	if out == "" || folder != spec.KeptFor(out).Reports() {
		return "", nil
	} else if spec.AnotherTrials(out) {
		return "", spec.Errorf("the reports in `%s` are of another trial than the one that its trial file names now. Put trial.id and trial.product back as they were, and repeat this command", folder)
	}
	lock, err := AcquireMatrixLock(out)
	if err != nil {
		return "", err
	}
	defer lock.Close()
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
		if (stored || of != spec.Resolve(out)) && spec.IsAnother(util.S(record["ino"]), util.S(util.Get(sp, "task", "fixture_dir"))) {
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
