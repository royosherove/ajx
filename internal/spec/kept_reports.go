package spec

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them: `git clean
// -fdx` does, when the trial lies in the project. So while ajx runs attempts, each file of the finished ones has a second name
// in the store, and at the end what is gone comes back. Then these names go: a person who deletes a report means all of it.
// A second name has the same bytes, so it helps against a deletion only. The Python CLI does the same (kept_reports.py).

// Reports are those of one output folder, for one ajx run.
type Reports struct {
	kept *Kept
	say  func(string)
	ids  []string // the attempts that had reports
	back []string // those of which something came back before the end
	room int64    // for bytes that have to be copied
}

const reportsRoom = int64(100 << 20) // on another disk each file is copied: that is to cost less than a second

// holdsSignIns: in these folders of an attempt a killed ajx can have left a copy of the person's sign-in. ajx takes it away, so it
// never gets a second name and never comes back.
var holdsSignIns = regexp.MustCompile(`/(?:[a-z]+\.reporter|host-environment)$`)

// outFiles stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
var outFiles = []string{".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json"}

// ReportsOf is how a run begins: what an ajx that was killed still had comes back first. back: these attempts.
func ReportsOf(out string, say func(string)) (r *Reports, back []string) {
	r = &Reports{kept: KeptFor(out), say: say, room: reportsRoom, ids: ReportsLeft(out)}
	if len(r.ids) > 0 {
		r.ids = append(r.ids, outFiles...)
		back, _ = r.End()
	}
	for _, id := range back {
		path := r.kept.out + "/runs/" + id + "/state.json"
		state := util.ReadMap(path)
		if st := util.Get(state, "stages", "execute", "status"); st == "running" || st == "interrupted" {
			state["came_back"] = true // no worker starts for it; what tells it is runner.GoneReports
			_ = util.WriteJSON(path, state)
		}
	}
	return r, back
}

// ReportsLeft names the attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back.
func ReportsLeft(out string) (ids []string) {
	k := KeptFor(out)
	entries, _ := os.ReadDir(k.Reports() + "/runs")
	for _, e := range entries {
		if at := "/runs/" + e.Name(); reportsMiss(k.Reports()+at, k.out+at) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// reportsMiss: a file of the copy is not there. Of an attempt that was worked on since, as its state says, ajx took some away itself.
func reportsMiss(copied, there string) bool {
	if state := copied + "/state.json"; !lexistsThere(state) || archived(copied) && lexistsThere(there+"/state.json") && !sameBytes(state, there+"/state.json") {
		return false
	}
	return filepath.WalkDir(copied, func(path string, _ fs.DirEntry, _ error) error {
		if !lexistsThere(there + path[len(copied):]) {
			return fs.ErrNotExist
		}
		return nil
	}) != nil
}

// archived: the attempt is finished.
func archived(folder string) bool {
	return util.Get(util.ReadMap(folder+"/state.json"), "stages", "archive", "status") == "done"
}

// ownFiles are what ajx itself writes of an attempt. In the folder of one that is not finished a sign-in can lie (auth.json, a home,
// host-environment), so only these files have a second name. ajx never takes one of them away, so they are missed at any time.
var ownFiles = strings.Fields(`environment.json preflight.json setup.json setup-left.json execute.process.json verify.json teardown.json
	telemetry.execute.json telemetry.narrate.json events.jsonl final-message.txt digest.md digest.narrator.md narrate.prompt.md extract.prompt.md
	journey.md pretty-journey.html asks.json asks.md measurements.json measure.manifest.json measure.events.jsonl run.json report.html
	execute.raw.jsonl execute.stderr.txt reconstruct.raw.jsonl reconstruct.stderr.txt narrate.raw.jsonl narrate.stderr.txt extract.raw.jsonl extract.stderr.txt
	state.json`)

// KeepOutput is for an attempt that is not finished: what is gone of its ownFiles comes back, and all have a second name then. begins:
// the raw output grows from now on, so a copy of it is no use.
func (r *Reports) KeepOutput(id string, begins bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	from, to := r.kept.out+reportsAt(id), r.kept.Reports()+reportsAt(id)
	r.ids = util.Uniq(append(r.ids, id))
	if KeptHome() == "" || Resolve(from) != from || r.kept.begin(r.say) != nil || os.MkdirAll(to, 0o700) != nil {
		return
	}
	give := func(source, target string, room bool) (linked, copied bool) {
		if os.Link(source, target) == nil || !room {
			return lexistsThere(target), false
		}
		err := copyKept(source, target)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			_ = os.Remove(target) // half of it is worse than none
		}
		return false, err == nil
	}
	for _, name := range ownFiles {
		is, gone := os.Lstat(from + "/" + name)
		was, none := os.Lstat(to + "/" + name)
		switch {
		case gone != nil && none == nil && name != "state.json" && os.MkdirAll(from, 0o755) == nil:
			if linked, copied := give(to+"/"+name, from+"/"+name, true); linked || copied {
				r.back = append(r.back, id)
			}
		case gone == nil && is.Mode().IsRegular() && (none != nil || !os.SameFile(is, was) && (is.Size() != was.Size() || !is.ModTime().Equal(was.ModTime()))):
			_ = os.Remove(to + "/" + name)
			if _, copied := give(from+"/"+name, to+"/"+name, r.room >= is.Size() && !(begins && strings.HasPrefix(name, "execute."))); copied {
				r.room -= is.Size()
			}
		}
	}
}

// KeepState renews the second name of state.json, when there is one: what comes back after a kill has to know of each command that began.
func (r *Reports) KeepState(id string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	from, to, next := r.kept.out+reportsAt(id)+"/state.json", r.kept.Reports()+reportsAt(id)+"/state.json", r.kept.Reports()+"/state-"+id
	if KeptHome() == "" || !lexistsThere(to) || Resolve(from) != from {
		return
	}
	_ = os.Remove(next)
	if os.Link(from, next) == nil || copyKept(from, next) == nil {
		_ = os.Rename(next, to)
	}
}

// StillHas: ajx has a second name of this file of an attempt.
func (r *Reports) StillHas(id, name string) bool {
	return KeptHome() != "" && lexistsThere(r.kept.Reports()+reportsAt(id)+"/"+name)
}

// Reports is where the second names lie.
func (k *Kept) Reports() string { return k.dir + "/reports" }

// DropReports: the reports are all there, so what an ajx that was killed still has of them goes. The caller holds the lock of out.
func DropReports(out string) {
	if k := KeptFor(out); KeptHome() != "" && len(ReportsLeft(out)) == 0 && isDir(k.Reports()) {
		dropKept(k.Reports())
		dropEmptyKept(k.dir)
	}
}

// Begin keeps what is there before the first command.
func (r *Reports) Begin() {
	runs, _ := os.ReadDir(r.kept.out + "/runs")
	for began := time.Now(); len(runs) > 0; runs = runs[1:] {
		if id := runs[0].Name(); !lexistsThere(r.kept.out + "/runs/" + id + "/state.json") {
			continue
		} else if !archived(r.kept.out + "/runs/" + id) {
			r.KeepOutput(id, false)
		} else {
			// shortcut: five seconds for those of earlier runs, some 200,000 files; what comes after has no copy, and its loss is told
			r.keep(id, time.Since(began) < 5*time.Second)
		}
	}
	for _, name := range outFiles {
		r.keep(name, true)
	}
}

// Keep is for an attempt that this run is done with.
func (r *Reports) Keep(id string) { r.keep(id, true) }

func reportsAt(id string) string {
	if slices.Contains(outFiles, id) {
		return "/" + id
	}
	return "/runs/" + id
}

func (r *Reports) keep(id string, copies bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	r.ids = util.Uniq(append(r.ids, id))
	place, from := r.kept.Reports()+reportsAt(id), r.kept.out+reportsAt(id)
	if copies && KeptHome() != "" && r.kept.begin(r.say) == nil {
		if at := place + "/state.json"; lexistsThere(at) && archived(place) && (!lexistsThere(from+"/state.json") || sameBytes(at, from+"/state.json")) {
			return // nothing was done for it, so the first copy is the good one: some of the reports can be gone already
		}
		_ = util.RemoveOwnTree(place)
		if _, err := r.second(from, place); err != nil {
			_ = util.RemoveOwnTree(place)
		}
	}
}

// End brings back what is gone of the reports. gone: these attempts have none now, and where ajx still has them, as after a full
// disk or when something stands in their place; "": no copy.
func (r *Reports) End() (back []string, gone map[string]string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	r.room, gone = reportsRoom, map[string]string{}
	stays := false
	for _, id := range r.ids {
		at, mark := reportsAt(id), "/state.json"
		if at == "/"+id {
			mark = ""
		}
		there, copied := r.kept.out+at, r.kept.Reports()+at
		missed := !lexistsThere(there + mark)
		has := KeptHome() != "" && lexistsThere(copied+mark)
		made, err := 0, error(syscall.ENOENT)
		if has && (mark == "" || reportsMiss(copied, there)) && Resolve(there) == there { // else a link that came in the place of the folder leads elsewhere
			made, err = r.second(copied, there)
		}
		switch {
		case mark == "":
		case err == nil && made > 0:
			back = append(back, id)
			state := util.ReadMap(there + mark)
			if place := util.Map(state["place"]); missed && util.S(place["run_dir"]) == there { // no copy of an attempt that was made elsewhere
				place["dev"], place["ino"] = util.FileID(there)
				_ = util.WriteJSON(there+mark, state)
			}
		case has && reportsMiss(copied, there):
			stays, gone[id] = true, copied
		case missed:
			gone[id] = ""
		}
	}
	if KeptHome() != "" && !stays {
		dropKept(r.kept.Reports())
		if !r.kept.begun { // else Finish does it
			dropEmptyKept(r.kept.dir)
		}
	}
	return util.Uniq(append(back, r.back...)), gone
}

// second gives each file in from a second name in to, where nothing has that name. The state is the last: with it all is there.
// made: how many. When it cannot give all, it takes its own away again.
func (r *Reports) second(from, to string) (int, error) {
	var made []string
	give := func(path string) error {
		at := to + path[len(from):]
		st, err := os.Lstat(path)
		is, no := os.Lstat(at)
		switch {
		case err != nil:
			return err
		case no == nil && st.IsDir() && !is.IsDir():
			return syscall.ENOTDIR // or a link that leads elsewhere
		case no == nil || !st.IsDir() && st.Mode()&os.ModeSymlink == 0 && !st.Mode().IsRegular():
			return nil
		}
		made = append(made, path)
		switch {
		case st.IsDir():
			return os.Mkdir(at, 0o700)
		case st.Mode()&os.ModeSymlink != 0:
			text, _ := os.Readlink(path)
			return os.Symlink(text, at)
		case os.Link(path, at) == nil:
			return nil
		}
		if r.room -= st.Size(); r.room < 0 {
			return syscall.ENOSPC
		}
		return copyKept(path, at)
	}
	err := os.MkdirAll(filepath.Dir(to), 0o700)
	if err == nil {
		err = filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == from+"/state.json" {
				return err
			}
			if filepath.Dir(path) == from && holdsSignIns.MatchString(path) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return give(path)
		})
	}
	if state := from + "/state.json"; err == nil && lexistsThere(state) {
		err = give(state)
	}
	for _, path := range slices.Backward(made) { // now that they are filled
		if st, no := os.Lstat(path); err != nil {
			_ = os.Remove(to + path[len(from):])
		} else if no == nil && st.IsDir() {
			err = os.Chmod(to+path[len(from):], st.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky))
		}
	}
	return len(made), err
}

// WayBack is what a person is told of a file or folder that is gone, when a command of a trial took it: where ajx has it. "" for nothing.
func WayBack(path string) string {
	path = Resolve(path)
	var folders, places, reports []string
	at := map[string]string{}
	eachStore(func(store, out string) {
		if left := ReportsLeft(out); len(left) > 0 && strings.HasPrefix(out, filepath.Dir(path)+"/") {
			reports = append(reports, "The reports of "+InputList(left)+" are gone from `"+out+"` too. ajx still has them: once the trial is back, the next `ajx run` of it puts them back.")
		}
		for _, folder := range keptRuns(store) {
			units, _, err := readKept(folder)
			if err == nil && slices.ContainsFunc(util.SortedKeys(units), func(place string) bool { return place == path || strings.HasPrefix(place, path+"/") }) {
				folders, at[folder] = append(folders, folder), util.S(keptHead(folder)[1])
			}
		}
		for _, name := range allsIn(store) { // an ajx was killed before it looked again
			head, _, err := readRecords(store + "/" + name + "/marks")
			if project, ok := storedPath(head, 1); err == nil && ok && strings.HasPrefix(path, project+"/") && lexistsThere(store+"/"+name+"/f"+path[len(project):]) {
				places = append(places, "`"+store+"/"+name+"/f`")
			}
		}
	})
	slices.SortStableFunc(folders, func(a, b string) int { return strings.Compare(at[b], at[a]) })
	said := NotBack(folders, nil, nil).Lines
	if len(said) == 0 && len(places) > 0 {
		said = []string{"ajx was stopped before it looked again. Your files as they were before lie in " + strings.Join(places, ", ") + "."}
	}
	if said = append(said, reports...); len(said) == 0 {
		return ""
	}
	return ". " + strings.TrimSuffix(strings.Join(said, " "), ".")
}
