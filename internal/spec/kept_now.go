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
// of attempts that hold something which is not back.
type Now struct {
	Lines   []string
	Command string
	Left    []string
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
			if head := readList(folder + "/to"); len(head) == 4 && util.S(head[3]) == encoded(Resolve(project)) {
				folders, at[folder], outs[folder] = append(folders, folder), util.S(head[1]), out
			}
		}
	})
	slices.SortFunc(folders, func(a, b string) int { return cmp.Or(cmp.Compare(at[b], at[a]), cmp.Compare(a, b)) })
	return folders, outs
}

// LooksOwed are the first looks at this project of attempts that an ajx was killed in, by their files.
func LooksOwed(project string) (paths []string) {
	eachStore(func(_, out string) {
		for _, path := range util.GlobIn(out, "runs/*/project-files") {
			if look, err := ReadProjectFiles(path); err == nil && look.Folder == Resolve(project) {
				paths = append(paths, path)
			}
		}
	})
	return paths
}

// Orphan are copies of a project that no report tells of: an ajx was killed, and then the reports were removed.
type Orphan struct {
	Store, Out string
	Places     []string // where the copies lie
}

// Orphans of this project.
func Orphans(project string) (found []Orphan) {
	eachStore(func(store, out string) {
		one := Orphan{Store: store, Out: out}
		for _, name := range allsIn(store) {
			head, _, err := readRecords(store + "/" + name + "/marks")
			if of, ok := storedPath(head, 1); err == nil && ok && of == Resolve(project) {
				one.Places = append(one.Places, "`"+store+"/"+name+"/f`")
			}
		}
		if len(one.Places) > 0 && !isDir(out+"/runs") {
			found = append(found, one)
		}
	})
	return found
}
