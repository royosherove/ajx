package spec

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// What ajx keeps outside a project belongs to the very folder that holds the trial file, never to the path: folders get other names, and another one comes to
// that path. Here is the one record of a folder, the one question whose it is, and the one way to the store of an output folder (KeptFor). The Python CLI
// does the same (kept.py).

// ownerFile lies in a store and says for which trial's folder and which output folder it is, in the words of reports/place.json, which an older ajx writes too.
const ownerFile = "owner.json"

// hereFile is the word of a person: the folder whose path it holds is the one that the store is of.
const hereFile = "here"

// Folder is the record of the folder at path: a rename keeps its number and its time of birth, and no copy has them.
func Folder(path string) M {
	dev, ino := util.FileID(path)
	folder := M{"path": Resolve(path), "dev": dev, "ino": ino}
	if born := util.Born(path); !born.IsZero() {
		folder["born"] = strconv.FormatInt(born.UnixNano(), 10)
	}
	return folder
}

// SameFolder: folder is the very one of this record, whatever path it had then. written: the files that ajx wrote with a record without a birth (an older
// one): a number is given again after a delete, so the folder has to be older than these. Where the disk tells no birth, something in it has to be.
func SameFolder(then M, folder string, written ...string) bool {
	return sameRecord(then, Folder(folder), written...)
}

func sameRecord(then, now M, written ...string) bool {
	at, disk := util.OrStr(util.S(then["path"]), util.S(then["run_dir"])), then["dev"] == now["dev"]
	if util.S(now["ino"]) == "" || now["ino"] != util.S(then["ino"]) {
		return false
	} else if was, err := strconv.ParseInt(util.S(then["born"]), 10, 64); err == nil && now["born"] != nil {
		is, _ := strconv.ParseInt(util.S(now["born"]), 10, 64)
		first := Folder(at) // a snapshot of a disk has the numbers and births of the first one. Else a disk can get another number with a restart
		return (disk || at == now["path"] || first["ino"] != then["ino"] || first["born"] != then["born"]) &&
			(max(is-was, was-is) < int64(time.Millisecond) || runtime.GOOS == "darwin" && disk && is < was) // `touch -t` does that there
	} else if !disk && at != now["path"] {
		return false
	} else if len(written) == 0 {
		return true
	}
	var last time.Time
	for _, path := range written {
		if is, err := os.Stat(path); err == nil && is.ModTime().After(last) {
			last = is.ModTime()
		}
	}
	if is, err := strconv.ParseInt(util.S(now["born"]), 10, 64); err == nil {
		return time.Unix(0, is).Before(last) && !last.After(time.Now()) // the clock went back since
	}
	return at == now["path"] || !last.After(time.Now()) && HoldsOlder(util.S(now["path"]), written...)
}

// trials are the folders of the trials that this process works for, by their paths: the record, `outs` (their output folders), id and product.
var trials = struct {
	sync.Mutex
	at    map[string]M
	found map[string]foundStore // what KeptFor found, for a moment: a walk through a project asks for each folder
}{at: map[string]M{}, found: map[string]foundStore{}}

type foundStore struct {
	kept  *Kept
	until time.Time
}

// NoteTrial notes the folder of a loaded trial and its output folder. While this process holds an output folder the first record stays: the folder can be renamed
// now, and another one come to its path.
func NoteTrial(sp M) {
	path, out := util.S(sp["path"]), util.S(util.Get(sp, "trial", "output_dir"))
	dir := filepath.Dir(path)
	trials.Lock()
	defer trials.Unlock()
	outs := map[string]bool{Resolve(out): true}
	now := util.Copy(trials.at[dir]) // who has the first one reads it without the lock
	if was, _ := now["outs"].(map[string]bool); was != nil {
		maps.Copy(outs, was)
	}
	if now["path"] == nil || !util.HoldsOutput() {
		now = Folder(dir)
	}
	now["outs"], now["id"], now["product"] = outs, util.Get(sp, "trial", "id"), util.Get(sp, "trial", "product")
	trials.at[dir] = now
	clear(trials.found)
}

// Store is one of ajx's, the output folder that it is for, and its record of the trial's folder: nil in one of an older ajx that noted none.
type Store struct {
	Dir, Of string
	Owner   M
	written string
	here    string // hereFile
	Beside  string // Strangers: the trial file that has the same output folder, and stands where it stood
	plain   bool   // by the hash of its path, as an older ajx finds it
}

// Stores are all of them.
func Stores() (all []Store) {
	entries, _ := os.ReadDir(KeptHome())
	for _, e := range entries {
		s := Store{Dir: filepath.Join(KeptHome(), e.Name())}
		of, ok := storedPath(readList(s.Dir+"/of"), 1)
		if s.Of = of; !e.IsDir() || !ok {
			continue
		}
		for _, file := range []string{s.Dir + "/reports/" + folderFile, s.Dir + "/" + ownerFile} { // the first one is newer, when an older ajx wrote it
			if s.Owner == nil && util.S(util.Get(util.ReadMap(file), "trial", "ino")) != "" {
				s.Owner, s.written = util.ReadMap(file), file
			}
		}
		here, _ := os.ReadFile(s.Dir + "/" + hereFile)
		s.here = strings.TrimRight(string(here), "\r\n")
		if s.plain = e.Name() == keptID(of); s.plain || lexistsThere(s.Dir+"/"+ownerFile) {
			all = append(all, s)
		}
	}
	return all
}

// Mine: the store is of the folder of the trial that this output folder is of. A page works for more trials than one.
func (s Store) Mine(out *Kept) bool {
	return out.owner != nil && sameRecord(util.MapOr(util.Get(s.Owner, "trial")), out.owner, s.written)
}

// Strangers are the stores for this very path of which nobody can tell whether they are of the folder that stands there now: a clone looks the same as a folder that
// git made anew. Surely another one is the folder of another trial. One that stands where it was has the same output folder (Beside).
func Strangers(out string) (found []Store) {
	mine, out := KeptFor(out), Resolve(out)
	for _, s := range Stores() {
		then, plan := util.MapOr(util.Get(s.Owner, "trial")), util.ReadMap(s.Dir+"/reports/matrix-plan.json")
		if SameFolder(then, util.S(then["path"]), s.written) && isFile(util.S(plan["trial_file"])) {
			s.Beside = util.S(plan["trial_file"])
		}
		if s.Of != out || s.Dir == mine.dir || s.Mine(mine) || s.Beside == "" && s.Anothers(mine) || mine.owner != nil && (plan["trial_id"] != mine.owner["id"] || plan["product"] != mine.owner["product"]) {
			continue
		}
		found = append(found, s)
	}
	return found
}

// At is where the output folder of the store lies now: it moved along with the folder of a trial that this process works for.
func (s Store) At() string {
	trials.Lock()
	defer trials.Unlock()
	for _, now := range trials.at {
		if then := util.MapOr(util.Get(s.Owner, "trial")); sameRecord(then, now, s.written) {
			return Moved(util.S(then["path"]), util.S(now["path"]), s.Of)
		}
	}
	return s.Of
}

// Anothers: surely of another folder than that of this output folder's trial (surelyAnother).
func (s Store) Anothers(out *Kept) bool {
	return out.owner != nil && !s.Mine(out) && olderThan(out.owner, s.written)
}

// surelyAnother: the folder is not the one of this record, and it was there when ajx wrote that. Else nobody can tell: a clone looks the same as a folder that git
// made anew since.
func surelyAnother(then M, folder, written string) bool {
	return IsAnother(then, folder, written) && olderThan(Folder(folder), written)
}

func olderThan(folder M, written string) bool {
	born, err := strconv.ParseInt(util.S(folder["born"]), 10, 64)
	is, no := os.Stat(written)
	return err == nil && no == nil && time.Unix(0, born).Before(is.ModTime()) && !is.ModTime().After(time.Now()) // else the clock went back
}

// TrialFolder is where the folder of the trial that this process works for lies, for its output folder; "" when none is known.
func TrialFolder(out string) string { return util.S(util.MapOr(KeptFor(out).owner)["path"]) }

// TrialOfPlan is the trial file of the attempts in out: where it lies from there, for both can have been renamed, and another folder stand at the path of then. place:
// where that plan lies, out or ajx's own copies of it.
func TrialOfPlan(place, out string) string {
	plan := util.ReadMap(filepath.Join(place, "matrix-plan.json"))
	trial := util.S(plan["trial_file"])
	if way, err := filepath.Rel(util.S(plan["output_dir"]), trial); err == nil && isFile(filepath.Join(Resolve(out), way)) {
		return filepath.Join(Resolve(out), way)
	}
	return trial
}

// fits says how surely the store is the one of this output folder, for the trial's folder now: 0 not at all. The very output folder, or the same way to it from
// the trial's folder, or the same path outside of both.
func (s Store) fits(out string, now M) int {
	then := util.Map(s.Owner["trial"])
	outs, _ := now["outs"].(map[string]bool)
	if s.Owner == nil {
		return map[bool]int{true: 1}[s.plain && s.Of == out]
	} else if s.here != now["path"] && !sameRecord(then, now, s.written) {
		return 0
	} else if util.S(s.Owner["ino"]) != "" && SameFolder(M{"dev": s.Owner["dev"], "ino": s.Owner["ino"], "born": s.Owner["born"], "path": s.Of}, out, s.written) {
		return 4
	} else if way, err := filepath.Rel(util.S(then["path"]), s.Of); err == nil && filepath.Join(util.S(now["path"]), way) == out {
		return 3
	} else if s.Of == out && outs[out] {
		return 2
	}
	return 0
}

// KeptFor is the store of an output folder for the trial that this process works for, whatever paths both have now. One of another folder that had this path
// before is never given: who has none gets a new one, under a name that no older ajx would look for.
func KeptFor(out string) *Kept {
	out = Resolve(out)
	trials.Lock()
	defer trials.Unlock()
	if one := trials.found[KeptHome()+"\x00"+out]; one.kept != nil && time.Now().Before(one.until) {
		return one.kept
	}
	best, most, owner, known := Store{}, 0, M(nil), false
	all := Stores()
	for _, now := range trials.at {
		if outs, _ := now["outs"].(map[string]bool); outs[out] {
			owner, known = now, true
		}
	}
	for _, now := range trials.at {
		if outs, _ := now["outs"].(map[string]bool); known && !outs[out] {
			continue // a page works for more trials than one
		}
		for _, s := range all {
			if fits := 2 * s.fits(out, now); fits > 0 {
				if len(util.GlobIn(s.Dir, "reports/runs/*")) > 0 {
					fits++ // of two of one folder the one with something in question
				}
				if fits > most {
					best, most, owner = s, fits, now
				}
			}
		}
	}
	for i := 0; i < len(all) && !known && most == 0; i++ { // nobody named a trial: the store says where its own one lies
		now := Folder(util.S(util.Get(all[i].Owner, "trial", "path")))
		now["outs"] = map[string]bool{out: true}
		if most = all[i].fits(out, now); most > 0 {
			best = all[i]
		}
	}
	if best.Dir == "" {
		best.Dir = filepath.Join(KeptHome(), keptID(out))
		if owner != nil || lexistsThere(best.Dir) {
			best.Dir = filepath.Join(KeptHome(), keptID(out+"\x00"+util.S(owner["ino"])+"\x00"+util.S(owner["born"])))
		}
	}
	k := keptAt(out, best.Dir)
	k.owner = owner
	trials.found[KeptHome()+"\x00"+out] = foundStore{k, time.Now().Add(200 * time.Millisecond)}
	return k
}

// Follow has the store on record as it is found now: after a rename under its new path, and with the word of a person (hereFile) by the number of that folder. The
// caller holds the lock of the output folder, or nobody does. One with a plain name gets one of its own: an older ajx could write into it for another folder.
// busy: an ajx works at that path.
func (k *Kept) Follow(busy func(path string) bool) error {
	owner := k.ownerNow()
	for _, s := range Stores() {
		if s.Dir != k.dir || owner == nil || s.Owner == nil || s.Of == k.out && util.Get(s.Owner, "trial", "path") == util.Get(owner, "trial", "path") && !lexistsThere(s.Dir+"/"+hereFile) {
			continue
		}
		util.Map(owner["trial"])["changed"] = util.Get(s.Owner, "trial", "changed")
		dir := k.dir
		if s.plain {
			if s.Of != k.out && busy(s.Of) {
				continue
			}
			dir = filepath.Join(KeptHome(), keptID(k.out+"\x00"+util.S(util.Get(owner, "trial", "ino"))+"\x00"+util.S(util.Get(owner, "trial", "born"))))
			if err := os.Rename(k.dir, dir); err != nil {
				return err
			}
		}
		for _, file := range []string{"/reports/" + folderFile, "/" + ownerFile, "/of"} {
			data := any(owner)
			if file == "/of" {
				data = []any{1, encoded(k.out)}
			} else if !isDir(filepath.Dir(dir + file)) {
				continue
			}
			if err := util.WriteJSON(dir+file, data); err != nil {
				return err
			}
		}
		_ = os.Remove(dir + "/" + hereFile)
		forgetFound()
	}
	return nil
}

func forgetFound() {
	trials.Lock()
	clear(trials.found)
	trials.Unlock()
}

// ownerNow is what the two records of a store say; nil when this process works for no trial there.
func (k *Kept) ownerNow() M {
	if k.owner == nil {
		return nil
	}
	record, trial := Folder(k.out), util.Copy(k.owner)
	delete(trial, "outs")
	record["run_dir"], record["trial"] = record["path"], trial
	return record
}

// NoteOwner writes that beside the copies of the reports, with more about the trial.
func NoteOwner(out string, more M) {
	k := KeptFor(out)
	if record := k.ownerNow(); record != nil && isDir(k.Reports()) { // not in the plan: `cp` over that one writes into its copy too
		for key, value := range more {
			util.Map(record["trial"])[key] = value
		}
		_ = util.WriteJSON(k.Reports()+"/"+folderFile, record)
	}
}
