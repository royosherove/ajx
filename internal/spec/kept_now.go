package spec

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
			if head := keptHead(folder); len(head) > 3 && util.S(head[3]) == encoded(Resolve(project)) {
				folders, at[folder], outs[folder] = append(folders, folder), util.S(head[1]), out
			}
		}
	})
	slices.SortFunc(folders, func(a, b string) int { return cmp.Or(cmp.Compare(at[b], at[a]), cmp.Compare(a, b)) })
	return folders, outs
}

// Asked is what the store and the project answered already, for questions that are asked at once: each card of a page asks for its
// own attempt, and all look at the same folders. Never keep one for later.
type Asked struct {
	units  map[string]keptRead
	backs  map[[2]string]bool
	others map[string][]string // by project
	stands map[string][]string // of a stash that only files can hold now: the places of these
}

type keptRead struct {
	units  map[string]keptUnit
	away   map[string]string
	err    error
	places []string
}

func (a *Asked) read(folder string) (map[string]keptUnit, map[string]string, error) {
	one, known := a.units[folder]
	if !known {
		if a.units == nil {
			a.units = map[string]keptRead{}
		}
		one.units, one.away, one.err = readKept(folder)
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
			project = at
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
		if !lexistsThere(k.out + filepath.Dir(path)[len(k.Reports()):] + "/state.json") {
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
		for _, path := range KeptFor(out).looks() {
			if look, err := ReadProjectFiles(path); err == nil && look.Folder == Resolve(project) {
				outs[path] = out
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
		one := Orphan{Store: store, Out: out}
		for _, name := range allsIn(store) {
			head, _, err := readRecords(store + "/" + name + "/marks")
			if of, ok := storedPath(head, 1); err == nil && ok && of == Resolve(project) {
				one.Places = append(one.Places, "`"+store+"/"+name+"/f`")
				one.Away = util.OrStr(one.Away, inAnother(store+"/"+name, of, "f"))
			}
		}
		if len(one.Places) > 0 && !isDir(out+"/runs") && (!isDir(store+"/reports/runs") || len(KeptFor(out).looks()) > 0) { // else it was looked at since
			found = append(found, one)
		}
	})
	return found
}
