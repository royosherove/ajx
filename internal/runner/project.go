package runner

import (
	"fmt"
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
	if r.projectBefore, err = spec.LookAtProject(r.Spec, true); err == nil {
		if err := store.Keep(r.projectBefore, r.RunID, r.Log, r.interrupted); err != nil {
			return err // a stop, before any command
		}
		err = r.projectBefore.Save(path)
	}
	r.projectOpen = true
	record := M{"since": util.Now(), "count": int64(0), "files": []any{}, "not_looked": stoppedBefore}
	if err != nil {
		record["not_looked"] = pyMessage(err)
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
	var files, unread, noCopy []string
	var now *spec.ProjectFiles
	var err error
	copies, why, stays, quiet := "", "", "", 0
	if before == nil {
		before, err = spec.ReadProjectFiles(path)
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
	}
	if err != nil {
		why, stays = pyMessage(err), pyMessage(err)
	} else if gone := store.CommitsGone(before, now); len(gone) > 0 {
		stays = "Commits, or files in them, are gone from " + spec.InputList(gone)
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
	}
	old, was, all := util.Strings(record["kept"]), util.MapOr(earlier["no_copy"]), util.Strings(earlier["kept"])
	if copies != "" {
		all = append(all, copies)
	} else if stays != "" {
		all = append(all, slices.DeleteFunc(old, func(folder string) bool { return slices.Contains(all, folder) })...) // of a look that came to its end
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
	}
	if err := r.save(); err == nil { // on record first
		for _, folder := range old { // of a look that was not the last one
			if !slices.Contains(all, folder) {
				store.DropRun(folder)
			}
		}
		if !left {
			_ = os.Remove(path)
			store.Closes(r.RunID)
		} else if before != nil && !exists(path) {
			_ = before.Save(path) // a command of the trial removed it
		}
	}
}

// stoppedSays: the summary that would tell what changed does not come.
func stoppedSays(sp M, runs []*Run, log func(string)) {
	ids, states := make([]string, len(runs)), make([]M, len(runs))
	for i, run := range runs {
		ids[i], states[i] = run.RunID, run.State
	}
	lines := ProjectLines(ids, states, make([]bool, len(runs)))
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

// ProjectLines are what a person is told of several attempts, the same words once.
// live: an ajx works on it, and looks again.
func ProjectLines(ids []string, states []M, live []bool) (lines []string) {
	who := map[string][]string{}
	var order []string
	for i, state := range states {
		record := util.Map(state["project_folder"])
		if live[i] && util.S(util.Get(record, "not_looked")) == stoppedBefore {
			record = util.Copy(record)
			delete(record, "not_looked")
		}
		if note := spec.ProjectNote(record, false); note != "" || spec.KeptWords(record) != "" {
			if who[note] == nil {
				order = append(order, note)
			}
			who[note] = append(who[note], ids[i])
		}
	}
	if len(order) > 2 { // a watcher writes other files each time: said once, and each attempt's own list is on its record
		var changed []string
		var lists [][]string
		more := 0 // than are kept by name
		for i, state := range states {
			if record := util.Map(state["project_folder"]); util.Int(record["count"], 0) > 0 {
				names := util.Strings(record["files"])
				changed, lists, more = append(changed, ids[i]), append(lists, names), more+util.Int(record["count"], 0)-len(names)
			}
		}
		if len(changed) > 2 {
			files := spec.JoinProjectChanges(lists...)
			lines = append(lines, spec.InputList(changed)+": "+spec.ProjectNote(M{"count": int64(len(files) + more), "files": anyList(files)}, true)+keptWords(states, ids, changed))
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
		lines = append(lines, spec.InputList(same)+": "+strings.TrimSpace(note+keptWords(states, ids, same)))
	}
	return lines
}

func keptWords(states []M, ids, of []string) string {
	var records []any
	for i, state := range states {
		if slices.Contains(of, ids[i]) {
			records = append(records, state["project_folder"])
		}
	}
	return strings.TrimRight(" "+spec.KeptWords(records...), " ")
}
