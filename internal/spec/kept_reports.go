package spec

import (
	"io/fs"
	"os"
	"path/filepath"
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
	room int64    // for bytes that have to be copied
}

const reportsRoom = int64(100 << 20) // on another disk each file is copied: that is to cost less than a second

// outFiles stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
var outFiles = []string{".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json"}

// ReportsOf is how a run begins: what an ajx that was killed still had comes back first. back: these attempts.
func ReportsOf(out string, say func(string)) (r *Reports, back []string) {
	r = &Reports{kept: KeptFor(out), say: say, room: reportsRoom, ids: ReportsLeft(out)}
	if len(r.ids) > 0 {
		r.ids = append(r.ids, outFiles...)
		back, _ = r.End()
	}
	return r, back
}

// ReportsLeft names the attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back.
func ReportsLeft(out string) (ids []string) {
	k := KeptFor(out)
	entries, _ := os.ReadDir(k.Reports() + "/runs")
	for _, e := range entries {
		if at := "/runs/" + e.Name() + "/state.json"; lexistsThere(k.Reports()+at) && !lexistsThere(k.out+at) {
			ids = append(ids, e.Name())
		}
	}
	return ids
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

// Begin keeps what is there before the first command. but: the attempts that are not finished; Keep comes after them.
func (r *Reports) Begin(but []string) {
	runs, _ := os.ReadDir(r.kept.out + "/runs")
	for began := time.Now(); len(runs) > 0; runs = runs[1:] {
		if id := runs[0].Name(); !slices.Contains(but, id) && lexistsThere(r.kept.out+"/runs/"+id+"/state.json") {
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
	if place := r.kept.Reports() + reportsAt(id); copies && KeptHome() != "" && r.kept.begin(r.say) == nil {
		_ = util.RemoveOwnTree(place)
		if r.second(r.kept.out+reportsAt(id), place) != nil {
			_ = util.RemoveOwnTree(place)
		}
	}
}

// End brings back the reports that are gone. lost: these attempts have none, and ajx has no copy. What has one and cannot come
// back now, as on a full disk, stays in the store: ReportsLeft names it.
func (r *Reports) End() (back, lost []string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	stays := false
	for _, id := range r.ids {
		at, mark := reportsAt(id), "/state.json"
		if at == "/"+id {
			mark = ""
		}
		if lexistsThere(r.kept.out + at + mark) {
			continue
		}
		has := KeptHome() != "" && lexistsThere(r.kept.Reports()+at+mark)
		// a link that came in the place of the folder leads elsewhere
		ok := has && Resolve(r.kept.out+at) == r.kept.out+at && r.second(r.kept.Reports()+at, r.kept.out+at) == nil
		switch {
		case mark == "":
		case ok:
			back = append(back, id)
			state := util.ReadMap(r.kept.out + at + mark)
			if place := util.Map(state["place"]); util.S(place["run_dir"]) == r.kept.out+at { // no copy of an attempt that was made elsewhere
				place["dev"], place["ino"] = util.FileID(r.kept.out + at)
				_ = util.WriteJSON(r.kept.out+at+mark, state)
			}
		case has:
			stays = true
		default:
			lost = append(lost, id)
		}
	}
	if KeptHome() != "" && !stays {
		dropKept(r.kept.Reports())
		if !r.kept.begun { // else Finish does it
			dropEmptyKept(r.kept.dir)
		}
	}
	return back, lost
}

// second gives each file in from a second name in to, where nothing has that name. The state is the last: with it all is there.
func (r *Reports) second(from, to string) error {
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
		case no == nil:
			return nil
		case st.IsDir():
			made = append(made, path)
			return os.Mkdir(at, 0o700)
		case st.Mode()&os.ModeSymlink != 0:
			text, _ := os.Readlink(path)
			return os.Symlink(text, at)
		case !st.Mode().IsRegular() || os.Link(path, at) == nil:
			return nil
		}
		if r.room -= st.Size(); r.room < 0 {
			return syscall.ENOSPC
		}
		return copyKept(path, at)
	}
	err := os.MkdirAll(filepath.Dir(to), 0o700)
	if err == nil {
		err = filepath.WalkDir(from, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || path == from+"/state.json" {
				return err
			}
			return give(path)
		})
	}
	if state := from + "/state.json"; err == nil && lexistsThere(state) {
		err = give(state)
	}
	for _, path := range slices.Backward(made) { // now that they are filled
		if st, no := os.Lstat(path); err == nil && no == nil {
			err = os.Chmod(to+path[len(from):], st.Mode().Perm())
		}
	}
	return err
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
