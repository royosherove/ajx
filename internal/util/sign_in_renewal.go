package util

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Codex renews a ChatGPT sign-in while it runs, about 8 days after the last
// renewal, and a renewal uses up the sign-in it started from. In a clean run it
// renews the copy that ajx makes and removes: the person's own file is then
// used up. ajx never changes that file, so it can only say so: doctor before
// the run (RenewalDue), and every command after it (NoteRenewal). Only the date
// of the last renewal is read, and it is not printed or kept.

// renewalNear is a day less than Codex's 8, so that a run that takes hours is
// told too.
const renewalNear = 7 * 24 * time.Hour

var renewalDate = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$`)

// lastRenewal reads the date of the last renewal in a sign-in file, and when
// the file was written. dated is false for a file without a date.
func lastRenewal(path string, flags int) (date, written time.Time, dated bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|flags, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return
	}
	written = info.ModTime()
	if !info.Mode().IsRegular() {
		return
	}
	fields := map[string]json.RawMessage{} // a struct would take LAST_REFRESH too
	data, readErr := io.ReadAll(io.LimitReader(f, 1<<20))
	if readErr != nil || json.Unmarshal(data, &fields) != nil {
		return
	}
	text := ""
	_ = json.Unmarshal(fields["last_refresh"], &text)
	if renewalDate.MatchString(text) {
		if at, parseErr := time.Parse(time.RFC3339Nano, text); parseErr == nil {
			return at, written, true, nil
		}
	}
	return
}

// SignInCure is the command that signs in again where the file lies.
func SignInCure(file string) string {
	home := filepath.Dir(file)
	if home == filepath.Join(Home(), ".codex") && OwnCodexHome() == home {
		return "`codex login`"
	}
	return "`CODEX_HOME='" + strings.ReplaceAll(home, "'", `'"'"'`) + "' codex login`"
}

// RenewalDue says why a run may renew the sign-in in file; "" when that is not
// expected, or when there is no such file.
func RenewalDue(file string) string {
	date, _, dated, err := lastRenewal(file, 0)
	const then = "A run gives Codex a copy and removes it afterwards, so a renewal there leaves your own Codex signed out. "
	switch {
	case os.IsNotExist(err):
		return ""
	case !dated:
		return fmt.Sprintf("%s has no date of its last renewal that ajx can read, so ajx does not know whether Codex will renew it "+
			"during the run. %sIf that happens, run %s", file, then, SignInCure(file))
	case time.Since(date) >= renewalNear:
		return fmt.Sprintf("The sign-in in %s was last renewed more than 7 days ago, and Codex renews it after about 8 days, "+
			"so it will likely do that during the run. %sRun %s first, then start the run", file, then, SignInCure(file))
	}
	return ""
}

var renewals = struct {
	mu    sync.Mutex
	made  map[string]string  // ajx's copy: the person's file it was made from
	notes map[string]renewal // the person's file: what happened to it
}{made: map[string]string{}, notes: map[string]renewal{}}

type renewal struct {
	note string
	at   time.Time // of the copy; zero when it has no date
}

// cured: the person signed in again after that renewal.
func (r renewal) cured(theirs time.Time) bool { return !r.at.IsZero() && theirs.After(r.at) }

// NoteRenewal looks at ajx's copy before it is removed. It returns what to tell
// the person the first time that a copy of file turns out to be renewed.
func NoteRenewal(file, copied string) string {
	theirs, theirWritten, theirDated, err := lastRenewal(file, 0)
	if err != nil {
		return ""
	}
	ours, ourWritten, ourDated, err := lastRenewal(copied, syscall.O_NOFOLLOW)
	if err != nil {
		return ""
	}
	if data, _, err := ReadSignIn(file); !theirDated && err == nil && Contains(MarkedSignIns(), file) {
		known := false
		for _, mark := range SignInMarks() {
			known = known || mark.File == file && mark.Sum == sha256.Sum256(data)
		}
		if !known {
			return "" // what lies there now is not the sign-in the copy was made from
		}
	}
	note := ""
	switch {
	case ourDated && (!theirDated || ours.After(theirs)):
		note = fmt.Sprintf("Codex renewed your sign-in during this run, in ajx's copy, which does not stay. ajx never changes your own file, "+
			"%s, and what it holds is now used up: Codex can say that its refresh token was already used, also in attempts "+
			"and reports that are still to come. To sign in again, run %s.", file, SignInCure(file))
	case !ourDated && ourWritten.Sub(theirWritten) > 2*time.Second: // the copy has the time of the original
		note = fmt.Sprintf("ajx's copy of your sign-in was changed during this run, and it has no date that tells whether Codex renewed it. "+
			"ajx never changes your own file, %s. If Codex now says that you are signed out, run %s.", file, SignInCure(file))
	default:
		return ""
	}
	renewals.mu.Lock()
	defer renewals.mu.Unlock()
	if last, told := renewals.notes[file]; told && !last.cured(theirs) {
		return ""
	}
	renewals.notes[file] = renewal{note, ours}
	return note
}

// NoteRenewalsNow looks at every copy this process made and has not removed.
func NoteRenewalsNow() {
	renewals.mu.Lock()
	made := maps.Clone(renewals.made)
	renewals.mu.Unlock()
	for copied, file := range made {
		NoteRenewal(file, copied)
	}
}

// RenewalNotes is what NoteRenewal found in this process and what still holds.
func RenewalNotes() []string {
	renewals.mu.Lock()
	defer renewals.mu.Unlock()
	var all []string
	for file, r := range renewals.notes {
		if theirs, _, _, _ := lastRenewal(file, 0); !r.cured(theirs) {
			all = append(all, r.note)
		}
	}
	sort.Strings(all)
	return all
}
