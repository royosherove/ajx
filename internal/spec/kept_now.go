package spec

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// What an attempt took from the person's folder outlives its output folder: a run in a fresh one gets the project as it
// is now, and no report there tells of it. So who asks what ajx keeps of a project asks the store, not the reports, and
// NotBack compares anew each time. The Python CLI does the same (kept.py).

// Now is what NotBack found: lines for the person, the command that is in the first of them ("" for none), and the folders
// of attempts that hold something which is not back, or that ajx cannot read.
type Now struct {
	Lines     []string
	Command   string
	Left      []string
	Away      []string          // and of those that came from another folder than the one at that path now
	Told      map[string]bool   // the places that it tells of
	never     map[string]string // what is gone and never had a copy, and the same with the number of its files
	onlyNever bool              // nothing else is told
}

// End is how the person says that their folder is as they want it.
func (n Now) End() string {
	if len(n.Left) == 0 {
		return ""
	}
	return "When your folder is as you want it, or it was you, delete `" + strings.Join(n.Left, "` and `") + "`, and ajx says no more of this."
}

// eachStore calls with the folder of each store and the output folder that it is for.
func eachStore(with func(store, out string)) {
	place := KeptHome()
	if place == "" {
		return
	}
	stores, _ := os.ReadDir(place)
	for _, e := range stores {
		store := filepath.Join(place, e.Name())
		if out, ok := storedPath(readList(store+"/of"), 1); e.IsDir() && ok && e.Name() == keptID(out) {
			with(store, out)
		}
	}
}

// KeptOf are the folders of all attempts on this project, the newest first, and the output folder of each.
func KeptOf(project string) (folders []string, outs map[string]string) {
	at, outs := map[string]string{}, map[string]string{}
	eachStore(func(store, out string) {
		for _, folder := range keptRuns(store) {
			if head := keptHead(folder); len(head) > 3 && (util.S(head[3]) == encoded(Resolve(project)) || isOfFolder(folder, Resolve(project))) {
				folders, at[folder], outs[folder] = append(folders, folder), util.S(head[1]), out
			}
		}
	})
	slices.SortFunc(folders, func(a, b string) int { return cmp.Or(cmp.Compare(at[b], at[a]), cmp.Compare(a, b)) })
	return folders, outs
}

// SameFolder: project is the very folder that place names by its number on the disk, whatever path it had then. A number is given again after a delete, so
// the folder has to be made before ajx wrote then. Where the disk does not tell that, something in it has to be older: a clone or an unpacked folder is newer
// as a whole. written: these files.
func SameFolder(place M, project string, written ...string) bool {
	var last time.Time
	for _, path := range written {
		if is, err := os.Stat(path); err == nil && is.ModTime().After(last) {
			last = is.ModTime()
		}
	}
	dev, ino := util.FileID(project)
	if ino == "" || ino != util.S(place["ino"]) || dev != util.S(place["dev"]) || last.After(time.Now()) { // the clock went back since
		return false
	} else if born := util.Born(project); !born.IsZero() {
		return born.Before(last)
	}
	return HoldsOlder(project, written...)
}

// HoldsOlder: something in the folder is older than these files.
func HoldsOlder(folder string, written ...string) bool {
	entries, _ := os.ReadDir(folder)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return slices.ContainsFunc(written, func(path string) bool {
			is, err := os.Stat(path)
			return err == nil && util.ChangedBefore(filepath.Join(folder, e.Name()), is.ModTime())
		})
	})
}

// ApartAt are the folders of two paths that have another name; what is below them is the same.
func ApartAt(was, is string) (string, string) {
	for filepath.Base(was) == filepath.Base(is) && filepath.Dir(was) != was && filepath.Dir(is) != is {
		was, is = filepath.Dir(was), filepath.Dir(is)
	}
	return was, is
}

// Moved is the path that a folder has since was got the path is.
func Moved(was, is, path string) string {
	was, is = ApartAt(was, is)
	if rest, in := strings.CutPrefix(path+"/", was+"/"); in {
		return filepath.Clean(is + "/" + rest)
	}
	return path
}

// isOfFolder: these copies of own files are of that folder.
func isOfFolder(copies, project string) bool {
	return SameFolder(util.ReadMap(copies+"/"+folderFile), project, copies+"/"+folderFile)
}

// Asked is what the store and the project answered already, for questions that are asked at once: each card of a page asks for its
// own attempt, and all look at the same folders. Never keep one for later.
type Asked struct {
	Project string // where it stands now: copies of it from an earlier path are compared there
	units   map[string]keptRead
	backs   map[[2]string]bool
	others  map[string][]string // by project
	stands  map[string][]string // of a stash that only files can hold now: the places of these
}

type keptRead struct {
	units  map[string]keptUnit
	away   map[string]string
	err    error
	places []string
	moved  bool // they are from an earlier path of the project
}

func (a *Asked) read(folder string) (map[string]keptUnit, map[string]string, error) {
	one, known := a.units[folder]
	if !known {
		if a.units == nil {
			a.units = map[string]keptRead{}
		}
		at := ""
		was, _ := projectIn(folder)
		one.moved = a.Project != "" && was != "" && was != a.Project && isOfFolder(folder, a.Project)
		if one.moved {
			at = a.Project
		}
		one.units, one.away, one.err = readKept(folder, at)
		one.places = util.SortedKeys(one.units)
		a.units[folder] = one
	}
	return one.units, one.away, one.err
}

func (a *Asked) places(folder string) []string { return a.units[folder].places }

func (a *Asked) isBack(unit keptUnit, place string) bool {
	key := [2]string{unit.kind + unit.kept, place}
	is, known := a.backs[key]
	if !known {
		if a.backs == nil {
			a.backs = map[[2]string]bool{}
		}
		if unit.kind == "c" && !isStaged(unit.ref) && isRepo(unit.repo) { // all of it at once: a large repository takes a second
			at, refs := map[[2]string][][2]string{}, []lostRef{}
			for _, read := range a.units {
				for place, one := range read.units {
					if one.kind == "c" && one.repo == unit.repo && !isStaged(one.ref) {
						ref := [2]string{one.ref, one.kept}
						at[ref], refs = append(at[ref], [2]string{one.kind + one.kept, place}), append(refs, one.lost())
					}
				}
			}
			loose := looseRefs(unit.repo, refs)
			for ref, keys := range at {
				for _, key := range keys {
					a.backs[key] = loose[ref] == ""
				}
			}
			return a.backs[key]
		}
		is = unit.isBack(place, false)
		a.backs[key] = is
	}
	return is
}

// takesOut: a file of the stash is among those that ajx tells an earlier version of, and the work of the stash stands in no commit: who
// copies that version back takes the work out of the last place that has it.
func (a *Asked) takesOut(unit keptUnit, told ...map[string]bool) bool {
	if unit.text == "" || isStaged(unit.ref) {
		return false
	}
	places, known := a.stands[unit.kept]
	if !known {
		if a.stands == nil {
			a.stands = map[string][]string{}
		}
		if isRepo(unit.repo) && len(looseRefs(unit.repo, []lostRef{{ref: unit.ref, id: unit.kept, text: unit.text}})) > 0 {
			places = unit.stashFiles()
		}
		a.stands[unit.kept] = places
	}
	return slices.ContainsFunc(places, func(place string) bool {
		return slices.ContainsFunc(told, func(told map[string]bool) bool { return told[place] })
	})
}

// withOthers: these folders and those of other attempts on the project that hold one of the missed places, or a stash with one, the newest first.
func (a *Asked) withOthers(folders []string, missed map[string]bool) (all []string) {
	if len(missed) == 0 {
		return nil
	}
	project := ""
	for _, folder := range folders {
		if at, ok := storedPath(keptHead(folder), 3); ok {
			if project = at; a.units[folder].moved {
				project = a.Project
			}
			break
		}
	}
	others, known := a.others[project]
	if !known && project != "" {
		others, _ = KeptOf(project)
		if a.others == nil {
			a.others = map[string][]string{}
		}
		a.others[project] = others
	}
	for _, folder := range others {
		_, _, _ = a.read(folder)
		if slices.Contains(folders, folder) || slices.ContainsFunc(a.places(folder), func(place string) bool {
			return missed[place] || a.takesOut(a.units[folder].units[place], missed)
		}) {
			all = append(all, folder)
		}
	}
	for _, folder := range folders { // an older ajx did not write down the project
		if !slices.Contains(all, folder) {
			all = append(all, folder)
		}
	}
	return all
}

// inNewer: it is of a repository of any name that newer folders make whole again; nothing goes into that one then.
func inNewer(brought map[string]bool, unit keptUnit, place string) bool {
	for up := filepath.Dir(place); up != unit.root && up != "/"; up = filepath.Dir(up) {
		if brought[up] && !slices.ContainsFunc(repoParts[".git"], func(part string) bool { return !brought[up+"/"+part] && !lexistsThere(up+"/"+part) }) {
			return true
		}
	}
	return false
}

// looks are the first looks of attempts that have not looked again, by their files: in the reports, or in the store when these are gone.
func (k *Kept) looks() []string {
	paths := util.GlobIn(k.out, "runs/*/project-files")
	for _, path := range util.GlobIn(k.Reports(), "runs/*/project-files") {
		if there := k.out + filepath.Dir(path)[len(k.Reports()):]; !lexistsThere(there+"/state.json") || TokenOf(there) != TokenOf(filepath.Dir(path)) { // or one of another project
			paths = append(paths, path)
		}
	}
	return paths
}

// LooksOwed are the first looks at this project of attempts that an ajx was killed in: the output folder of each file.
func LooksOwed(project string) map[string]string {
	outs := map[string]string{}
	if project == "" { // no starting files; that is not the current folder
		return outs
	}
	eachStore(func(_, out string) {
		for _, path := range KeptAt(out).looks() {
			look, err := ReadProjectFiles(path)
			if err != nil {
				continue
			}
			state := util.ReadMap(filepath.Dir(path) + "/state.json")
			if look.Folder == Resolve(project) {
				outs[path] = out
			} else if SameFolder(util.MapOr(state["project_folder"]), Resolve(project), path) {
				now := Moved(look.Folder, Resolve(project), out)
				there := now + "/runs/" + filepath.Base(filepath.Dir(path))
				if token := TokenOf(there); token != "" && token == util.S(state["run_token"]) && lexistsThere(there+"/project-files") {
					outs[there+"/project-files"] = now // the reports went along. Else Orphans tells: a look at the copy here would make it newer than the reports that a person puts back
				}
			}
		}
	})
	return outs
}

// AwayAt is what to say of an attempt that did not look again and began in the folder with this number, when another one stands there now.
func AwayAt(out, ino, project string) string {
	for _, copies := range util.GlobIn(filepath.Dir(KeptFor(out).Reports()), "all-*") {
		if inoOf(copies) == ino {
			return inAnother(copies, Resolve(project), "f")
		}
	}
	return ""
}

// KilledIn are the output folders in which an ajx was killed or a cleanup is owed, by what lies in the store.
func KilledIn() (outs []string) {
	eachStore(func(store, out string) {
		if isDir(store+"/reports/runs") || isDir(store+"/apart") {
			outs = append(outs, out)
		}
	})
	return outs
}

// Orphan are copies of a project that no report tells of: an ajx was killed, and then the reports were removed.
type Orphan struct {
	Store, Out string
	Places     []string // where the copies lie
	Away       string   // what to say when they came from another folder
}

// Orphans of this project.
func Orphans(project string) (found []Orphan) {
	eachStore(func(store, out string) {
		one, now := Orphan{Store: store, Out: out}, out
		for _, name := range allsIn(store) {
			head, _, err := readRecords(store + "/" + name + "/marks")
			if of, ok := storedPath(head, 1); err == nil && ok && (of == Resolve(project) || isOfFolder(store+"/"+name, Resolve(project))) {
				now = Moved(of, Resolve(project), out)
				one.Places = append(one.Places, "`"+store+"/"+name+"/f`")
				one.Away = util.OrStr(one.Away, inAnother(store+"/"+name, Resolve(project), "f"))
			}
		}
		looks := KeptAt(out).looks()
		if now != out { // what went along with the project is looked at there
			looks = slices.DeleteFunc(looks, func(path string) bool {
				return TokenOf(filepath.Dir(path)) == TokenOf(now+"/runs/"+filepath.Base(filepath.Dir(path)))
			})
		}
		if len(one.Places) > 0 && !isDir(out+"/runs") && (now == out || len(looks) > 0 || !isDir(now+"/runs")) && (len(util.GlobIn(store, "reports/runs/*")) == 0 || len(looks) > 0) { // else it was looked at since
			found = append(found, one)
		}
	})
	return found
}
