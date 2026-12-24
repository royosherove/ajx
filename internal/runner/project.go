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

const stoppedBefore = "it was stopped before it looked again"

// projectOpens is the first look, mark what begins the stage meanwhile. Nothing that goes wrong here stops an attempt: it is said.
func (r *Run) projectOpens(mark func() error) error {
	path := filepath.Join(r.RunDir, projectFile)
	if r.projectOpen || util.S(util.Get(r.Spec, "task", "fixture_dir")) == "" {
		return mark()
	}
	r.projectOpen = true
	was := util.Map(r.State["project_folder"])
	if exists(path) { // an ajx that was stopped
		if was != nil && was["not_looked"] == stoppedBefore {
			was["paused"] = true
		}
		return mark()
	}
	record := M{"since": util.Now(), "count": int64(0), "files": []any{}, "not_looked": stoppedBefore}
	if was != nil { // an earlier command of the person ran a part of this attempt
		record["earlier"] = M{"count": was["count"], "files": was["files"], "not_looked": was["not_looked"], "paused": was["paused"]}
		record["since"], record["count"], record["files"] = was["since"], was["count"], was["files"]
	}
	if was == nil && slices.ContainsFunc(commandStages, func(s string) bool { return r.Status(s) != "" }) {
		record["earlier"] = M{"not_looked": "an older ajx ran a part of it"}
	}
	r.State["project_folder"] = record
	if err := mark(); err != nil { // the state is on disk before any other file
		return err
	}
	now, err := spec.LookAtProject(r.Spec)
	if err == nil {
		err = now.Save(path)
	}
	if err != nil {
		record["not_looked"] = pyMessage(err)
		return r.save()
	}
	return nil
}

// projectCloses is the second look.
func (r *Run) projectCloses() {
	record, path := util.Map(r.State["project_folder"]), filepath.Join(r.RunDir, projectFile)
	if !r.projectOpen || record == nil {
		return
	}
	r.projectOpen = false
	if !exists(path) {
		_ = r.save() // the first look failed, and the record says why
		return
	}
	var files, unread []string
	quiet := 0
	before, err := spec.ReadProjectFiles(path)
	if err == nil && before.Folder != spec.Resolve(util.S(util.Get(r.Spec, "task", "fixture_dir"))) {
		err = spec.Errorf("the first look was at %s", before.Folder)
	}
	if err == nil {
		var now *spec.ProjectFiles
		if now, err = spec.LookAtProject(r.Spec); err == nil {
			files, quiet, unread = now.Since(before)
		}
	}
	why := ""
	if err != nil {
		why = pyMessage(err)
	} else if len(unread) > 0 {
		why = "ajx may not read " + spec.InputList(unread)
	}
	left := LeftRunning(r.State, r.RunDir) != ""
	if left {
		why = "something that its worker started still runs, so ajx looks again at the next `ajx run` of this attempt"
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
	if err := r.save(); err == nil && !left { // on record first
		_ = os.Remove(path)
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
		if note := spec.ProjectNote(record, false); note != "" {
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
			lines = append(lines, spec.InputList(changed)+": "+spec.ProjectNote(M{"count": int64(len(files) + more), "files": anyList(files)}, true))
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
		lines = append(lines, fmt.Sprintf("%s: %s", spec.InputList(same), note))
	}
	return lines
}
