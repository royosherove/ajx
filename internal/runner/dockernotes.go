package runner

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What each attempt knows of docker is noted a second time, outside of its reports: another trial does not see these, and a person can delete them. So
// a volume that was the person's before one attempt is not taken for the leftover of that attempt by the next one. Digests only. (Python: docker_notes.py.)

const noteDays = 30 // of an attempt that is over; without a note what it left counts as the person's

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
		break
	}
	if info, err := os.Lstat(home); err != nil || !info.IsDir() || !ownOrRoots(info) {
		return ""
	}
	return home
}

func ownOrRoots(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == 0 || int(st.Uid) == os.Geteuid())
}

// noteDocker writes the note of this attempt. over: its commands are.
func (r *Run) noteDocker(over bool) {
	name, home := util.S(r.State["compose_project"]), dockerHome(!over)
	if home == "" || !attemptFolder.MatchString("/"+name) {
		return
	}
	path, seen := filepath.Join(home, name), util.Map(r.State["docker_seen"])
	if !exists(path) {
		if over || seen == nil || !r.dockerNoted && seen["used"] != true {
			return
		}
		entries, _ := os.ReadDir(home)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > noteDays*24*time.Hour {
				removeGuard(filepath.Join(home, e.Name())) // also the folder of an ajx that was killed
			}
		}
	}
	started, _ := util.ProcessStart(os.Getpid())
	_ = util.WriteJSON(path, M{"theirs": seen["theirs"], "ours": seen["ours"], "late": seen["late"] == true, "over": over, "pid": os.Getpid(), "started": started, "at": util.Now()})
}

// dockerNotes are those of all attempts, by the name of the workspace. The reports beside this one's ("beside") count where no note is.
func (r *Run) dockerNotes(first bool) map[string]M {
	notes, home := map[string]M{}, dockerHome(false)
	if first || home == "" {
		for _, folder := range util.GlobIn(filepath.Dir(util.S(util.Get(r.Spec, "trial", "output_dir"))), "*") {
			for _, a := range spec.AllAttempts(folder) {
				if seen := util.Map(a.State["docker_seen"]); seen != nil {
					notes[util.OrStr(util.S(a.State["compose_project"]), a.Dir)] = M{"theirs": seen["theirs"], "ours": seen["ours"], "late": seen["late"], "over": true, "beside": true}
				}
			}
		}
	}
	if home != "" {
		entries, _ := os.ReadDir(home)
		for _, e := range entries {
			if attemptFolder.MatchString("/" + e.Name()) {
				if note := util.ReadMap(filepath.Join(home, e.Name())); len(note) > 0 {
					note["beside"] = notes[e.Name()] != nil
					notes[e.Name()] = note
				}
			}
		}
	}
	return notes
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

// makeAlso writes the second folder; without it the first one stands alone.
func (r *Run) makeAlso() {
	if home := dockerHome(true); home != "" {
		if r.guardAlso = r.alsoIn(home); r.writeGuard(r.guardAlso, r.guardFolder) != nil {
			removeGuard(r.guardAlso)
			r.guardAlso = ""
		}
	}
}

func (r *Run) alsoIn(home string) string {
	return filepath.Join(home, "guard-"+guardKey(resolvePath(r.RunDir)))
}
