package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What each attempt knows of docker is noted a second time, outside of its reports: another trial does not see these, and a person can delete them. So
// a volume that was the person's before one attempt is not taken for the leftover of that attempt by the next one. Digests only. (Python: docker_notes.py.)

// noteDays: of an attempt that is over; without a note what it left counts as the person's. A guard folder is of an ajx that was killed: its command can
// still work, so no later ajx removes it at once.
const noteDays, guardPrefix = 30, "guard-"

// dockerHome is the folder of these notes; "" when there is none, and with makes when there can be none.
func dockerHome(makes bool) string {
	kept := spec.KeptHome()
	if kept == "" {
		return ""
	}
	home := filepath.Join(filepath.Dir(kept), "docker")
	for above := home; makes; above = filepath.Dir(above) {
		if !lexists(above) {
			continue
		}
		if info, err := os.Stat(above); err != nil || !ownOrRoots(info) || os.MkdirAll(home, 0o700) != nil { // with sudo it would be root's folder in the person's home
			return ""
		}
		if ignore := filepath.Join(home, ".gitignore"); !exists(ignore) {
			_ = os.WriteFile(ignore, []byte("*\n"), 0o600) // the home can be a repository
		}
		break
	}
	if info, err := os.Lstat(home); err != nil || !info.IsDir() || !ownOrRoots(info) {
		return ""
	}
	return home
}

// notesFail says that this attempt cannot keep its note where the others look, or cannot read theirs; "". Then nobody can tell it that a thing is the person's.
func (r *Run) notesFail() string {
	home := dockerHome(true)
	if home == "" || r.noteLost || syscall.Access(home, 7) != nil {
		if home = spec.KeptHome(); home == "" {
			return "HOME is no full path, so there is no folder for ajx's notes on docker (set it)"
		}
		home = filepath.Join(filepath.Dir(home), "docker")
		return "the notes folder " + home + " cannot be written (make room when the disk is full, else make it and each folder above it one that you can write in: look with `ls -ld " + util.ShellQuote(home) + "`)"
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if path := filepath.Join(home, e.Name()); attemptFolder.MatchString("/"+e.Name()) && len(util.ReadMap(path)) == 0 && lexists(path) {
			return "the note " + path + " cannot be read (make it readable, or delete it)"
		}
	}
	return ""
}

func ownOrRoots(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == 0 || int(st.Uid) == os.Geteuid())
}

// noteDocker writes the note of this attempt. over: its commands are.
func (r *Run) noteDocker(over bool) {
	name, home := util.S(r.State["compose_project"]), dockerHome(!over)
	if home == "" || !attemptFolder.MatchString("/"+name) {
		r.noteLost = r.noteLost || home == "" && !over
		return
	}
	path, seen := filepath.Join(home, name), util.Map(r.State["docker_seen"])
	if !exists(path) {
		if over || seen == nil || !r.dockerNoted && seen["used"] != true {
			return
		}
		entries, _ := os.ReadDir(home)
		for _, e := range entries {
			days := noteDays
			if strings.HasPrefix(e.Name(), guardPrefix) {
				days = 7
			} else if e.Name() == ".gitignore" {
				continue
			}
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Duration(days)*24*time.Hour {
				removeGuard(filepath.Join(home, e.Name()))
			}
		}
	}
	started, _ := util.ProcessStart(os.Getpid())
	theirs := slices.DeleteFunc(util.Strings(seen["theirs"]), func(key string) bool { return slices.Contains(util.Strings(seen["met"]), key) }) // see lookAtDocker
	r.noteLost = r.noteLost || nil != util.WriteJSON(path, M{"theirs": anyList(theirs), "ours": seen["ours"], "late": seen["late"] == true, "over": over, "pid": os.Getpid(), "started": started, "at": util.Now()})
}

// dockerNotes are those of all attempts, by the name of the workspace. The reports beside this one's count where no note is. "same": they are of this very
// trial. The plan does not tell: a second trial file and a copy of the project write their own into it.
func (r *Run) dockerNotes(reports bool) map[string]M {
	notes, home := map[string]M{}, dockerHome(false)
	if reports || home == "" {
		for _, folder := range util.GlobIn(filepath.Dir(util.S(util.Get(r.Spec, "trial", "output_dir"))), "*") {
			for _, a := range spec.AllAttempts(folder) {
				if seen := util.Map(a.State["docker_seen"]); seen != nil {
					notes[util.OrStr(util.S(a.State["compose_project"]), a.Dir)] = M{"theirs": seen["theirs"], "ours": seen["ours"], "late": seen["late"], "over": true, "same": seen["trial"] == r.trialKey()}
				}
			}
		}
	}
	if home != "" {
		entries, _ := os.ReadDir(home)
		for _, e := range entries {
			if attemptFolder.MatchString("/" + e.Name()) {
				if note := util.ReadMap(filepath.Join(home, e.Name())); len(note) > 0 {
					note["same"] = notes[e.Name()]["same"] == true
					notes[e.Name()] = note
				}
			}
		}
	}
	return notes
}

func (r *Run) trialKey() string {
	return guardKey("trial", util.S(r.Spec["path"]), spec.PyStr(util.Get(r.Spec, "trial", "id")), spec.PyStr(util.Get(r.Spec, "trial", "product")))
}

// atWork: the attempt of this note can have made what came after its first list.
func atWork(note M) bool {
	return note != nil && note["over"] != true && note["late"] != true && util.SameProcess(util.Int(note["pid"], 0), util.S(note["started"]), util.S(note["at"]))
}

// guardPlaces are the two folders with the script before docker: the one in the reports can be deleted while a command works.
func (r *Run) guardPlaces() (places []string) {
	for _, place := range []string{r.guardFolder, r.guardAlso} {
		if place != "" {
			places = append(places, place)
		}
	}
	return places
}

func (r *Run) guardPath() string {
	return strings.Join(r.guardPlaces(), string(os.PathListSeparator))
}

// guardDid: a command left this note in one of them.
func (r *Run) guardDid(name string) bool {
	for _, place := range r.guardPlaces() {
		if exists(filepath.Join(place, name)) {
			return true
		}
	}
	return false
}

func (r *Run) guardForget(names ...string) {
	for _, place := range r.guardPlaces() {
		for _, name := range names {
			_ = os.Remove(filepath.Join(place, name))
		}
	}
}

// makeAlso writes the second folder: beside the notes, or in TMPDIR. The error says why it can lie in neither.
func (r *Run) makeAlso() error {
	places := []string{filepath.Join(tempFolder(), "ajx-"+guardName+"-"+randHex())}
	if home := dockerHome(true); home != "" {
		places = append([]string{filepath.Join(home, guardPrefix+randHex())}, places...)
	}
	var err error
	for _, place := range places {
		removeGuard(r.guardAlso)
		if r.guardAlso, err = place, os.Mkdir(place, 0o700); err == nil {
			err = r.writeGuard(place, r.guardFolder)
		}
		if err == nil {
			return nil
		}
	}
	removeGuard(r.guardAlso)
	r.guardAlso = ""
	return fmt.Errorf("in a second folder, which stays when the reports are deleted: %w", err)
}
