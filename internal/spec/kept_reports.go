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
// in the store, and at the end what is gone comes back. The Python CLI does the same (kept_reports.py).

// Reports are those of one output folder, for one ajx run.
type Reports struct {
	kept *Kept
	say  func(string)
	ids  []string // the attempts that had reports
	room int64    // for bytes that have to be copied, on another disk
}

// outFiles stand beside the attempts: without the first git would take the reports in, without the second `ajx status` has no prompt.
var outFiles = []string{".gitignore", "task-prompt.md"}

// ReportsOf is how a run begins: what an ajx that was killed still had comes back first. back: these attempts.
func ReportsOf(out string, say func(string)) (r *Reports, back []string) {
	r = &Reports{kept: KeptFor(out), say: say, ids: ReportsLeft(out)}
	if len(r.ids) > 0 {
		back, _ = r.End()
	}
	return r, back
}

// ReportsLeft names the attempts whose reports are gone, when an ajx that was killed still has them.
func ReportsLeft(out string) (ids []string) {
	k := KeptFor(out)
	entries, _ := os.ReadDir(k.dir + "/reports/runs")
	for _, e := range entries {
		if at := "/runs/" + e.Name() + "/state.json"; lexistsThere(k.dir+"/reports"+at) && !lexistsThere(k.out+at) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// Begin keeps what is there before the first command. but: the attempts that are not finished; Keep comes after them.
func (r *Reports) Begin(but []string) {
	var space syscall.Statfs_t
	if syscall.Statfs(filepath.Dir(r.kept.out), &space) == nil {
		r.room = min(keptLimit, int64(space.Bavail)*int64(space.Bsize)/4)
	}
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
	if place := r.kept.dir + "/reports" + reportsAt(id); copies && KeptHome() != "" && r.kept.begin(r.say) == nil {
		_ = util.RemoveOwnTree(place)
		if r.second(r.kept.out+reportsAt(id), place) != nil {
			_ = util.RemoveOwnTree(place)
		}
	}
}

// End brings back the reports that are gone. lost: these attempts have none, and ajx has no copy.
func (r *Reports) End() (back, lost []string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	for _, id := range r.ids {
		at, mark := reportsAt(id), "/state.json"
		if at == "/"+id {
			mark = ""
		}
		if lexistsThere(r.kept.out + at + mark) {
			continue
		}
		// a link that came in the place of the folder leads elsewhere
		ok := Resolve(r.kept.out) == r.kept.out && lexistsThere(r.kept.dir+"/reports"+at+mark) && r.second(r.kept.dir+"/reports"+at, r.kept.out+at) == nil
		if mark != "" && ok {
			back = append(back, id)
		} else if mark != "" {
			lost = append(lost, id)
		}
	}
	if KeptHome() != "" {
		dropKept(r.kept.dir + "/reports")
		if !r.kept.begun { // else Finish does it
			dropEmptyKept(r.kept.dir)
		}
	}
	return back, lost
}

// second gives each file in from a second name in to, where nothing has that name. The state is the last: with it all is there.
func (r *Reports) second(from, to string) error {
	give := func(path string) error {
		at := to + path[len(from):]
		st, err := os.Lstat(path)
		switch {
		case err != nil || lexistsThere(at):
			return err
		case st.IsDir():
			return os.MkdirAll(at, st.Mode().Perm()|0o700)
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
	return err
}

// WayBack is what a person is told of a file or folder that is gone, when a command of a trial took it: where ajx has it. "" for nothing.
func WayBack(path string) string {
	path = Resolve(path)
	var folders, places []string
	at := map[string]string{}
	eachStore(func(store, _ string) {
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
	if len(said) == 0 {
		return ""
	}
	return ". " + strings.TrimSuffix(strings.Join(said, " "), ".")
}
