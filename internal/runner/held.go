package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/util"
)

// When the person's own Codex sign-in is not as it was before the agent ran
// (util.SignInPlace), it can be in any folder the agent wrote to. ajx does not
// look for it: it archives nothing and deletes nothing of that attempt, and says
// so in a file in the attempt's folder. That holds until the person deletes the
// file. A sign-in that is back in its place does not end it: another one can
// still lie in the workspace. Python: skills/ajx/lib/ajx/held_sign_in.py.

const heldFile = "SIGN-IN-MOVED.txt"

var errHeld = errors.New("your Codex sign-in was moved or changed")

// watchSignIns notes the person's sign-ins for an attempt that begins now.
func (r *Run) watchSignIns() error {
	places, away := util.WatchSignIns(r.Spec)
	if away != "" {
		return runtimeErr("no attempt was started: your Codex sign-in was there when ajx started, and is not now: %s", away)
	}
	r.noteSignIns(places)
	delete(r.State, "sign_in_copy_of")
	return nil
}

func (r *Run) noteSignIns(places []util.SignInPlace) {
	r.signIns = places
	r.State["sign_in_places"], r.State["sign_ins_checked"] = util.PlacesRecord(places), false
}

// takeUpSignIns is for a process that goes on with an attempt. What it finds now
// is what the agent had, when the last process checked it at its end.
func (r *Run) takeUpSignIns() {
	if len(r.paths()) == 0 || r.copied || r.done("archive") || r.State["sign_ins_checked"] != true {
		return
	}
	if places, away := util.WatchSignIns(r.Spec); away == "" && util.SignInAway(util.PlacesFrom(r.State["sign_in_places"]), "", "") == "" {
		r.noteSignIns(places)
	}
}

// signInsChecked writes down at the end of a process that all is as it was.
func (r *Run) signInsChecked() {
	if _, noted := r.State["sign_in_places"]; noted && r.State["sign_ins_checked"] != true && !util.WorkerMayRun(r.State) && r.signInHeld() == nil {
		r.State["sign_ins_checked"] = true
		_ = r.save()
	}
}

// signInHeld is an errHeld when nothing of this attempt may go.
func (r *Run) signInHeld() error {
	if len(r.paths()) == 0 || r.copied || r.done("archive") {
		return nil
	}
	note := filepath.Join(r.RunDir, heldFile)
	if r.State["sign_in_held"] == true {
		if _, err := os.Lstat(note); !errors.Is(err, os.ErrNotExist) {
			text, _ := os.ReadFile(note)
			util.TellSignIn(util.OrStr(strings.TrimSpace(string(text)), errHeld.Error()+": see "+note))
			return fmt.Errorf("%w: see %s", errHeld, note)
		}
		// The person has looked: what is there now is as it should be.
		places, _ := util.WatchSignIns(r.Spec)
		delete(r.State, "sign_in_held")
		r.noteSignIns(places)
		r.State["sign_ins_checked"] = true
		return r.save()
	}
	why := r.signInAway()
	if why == "" {
		return nil
	}
	folders := []string{}
	for _, key := range []string{"workspace", "config_dir", "home_dir", "cache_dir"} {
		if path := r.liveRoot(key); path != "" && exists(path) {
			folders = append(folders, path)
		}
	}
	text := fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of %s ran: %s. ajx does not know where it is now, so it took nothing "+
		"of this attempt into the reports and deleted nothing. Look for it in %s. Put it back, or sign in again, and take every sign-in out of these folders. "+
		"Then delete %s: the next `ajx run` goes on with this attempt, takes the folders into the reports and removes them.", r.RunID, why, strings.Join(folders, ", "), note)
	if workspace := r.liveRoot("workspace"); util.InRepository(workspace) {
		text += " " + workspace + " lies in a git repository: do not commit it before."
	}
	util.TellSignIn(text)
	_ = os.Remove(note) // an agent can have put a link there
	if err := os.WriteFile(note, []byte(text+"\n"), 0o600); err != nil {
		return fmt.Errorf("%w: %s", errHeld, why) // the next look finds the same
	}
	r.State["sign_in_held"] = true
	_ = r.save()
	r.Log(fmt.Sprintf("[%s] SIGN-IN: %s", r.RunID, text))
	return fmt.Errorf("%w: see %s", errHeld, note)
}

func (r *Run) signInAway() string {
	copied := filepath.Join(r.liveRoot("config_dir"), "auth.json")
	if r.signIns != nil {
		return util.SignInAway(r.signIns, "", "")
	}
	record, noted := r.State["sign_in_places"]
	copyOf := util.S(r.State["sign_in_copy_of"])
	if r.State["sign_ins_checked"] == true { // the last process removed the copy, if it had to
		copyOf = ""
	}
	if !noted { // an attempt of an older ajx
		copier, ok := r.Auth.(plugin.SignInCopier)
		if !ok || !lexists(copied) {
			return ""
		}
		copyOf = copier.SignInSource()
		record = []any{M{"path": copyOf}}
	}
	return util.SignInAway(util.PlacesFrom(record), copyOf, copied)
}

// leaveOutCopies takes copies of the sign-in that is in its place out of the
// workspace, before that goes into the reports.
func (r *Run) leaveOutCopies() error {
	places := r.signIns
	if places == nil {
		places = util.PlacesFrom(r.State["sign_in_places"])
	}
	workspace := r.liveRoot("workspace")
	if workspace == "" || r.copied {
		return nil
	}
	removed, err := util.RemoveCopies(workspace, places)
	for _, path := range removed {
		r.Log(fmt.Sprintf("[%s] left out of the reports, as it is a copy of your Codex sign-in: %s", r.RunID, path))
	}
	if err != nil {
		return runtimeErr("%s", err)
	}
	return nil
}

// holdCall moves the folders of a report call out of the output folder, whole.
func holdCall(sp M, scratch, config, why string) error {
	root, err := util.SignInRoot(sp)
	if err != nil {
		root = filepath.Dir(scratch)
	}
	kept, err := os.MkdirTemp(root, "kept-report-call-")
	for name, from := range map[string]string{"config": config, "call": scratch} {
		if err == nil && from != "" && lexists(from) {
			var copied bool
			if copied, err = moveTree(from, filepath.Join(kept, name)); err == nil && copied {
				err = removeOwnTree(from)
			}
		}
	}
	text := fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of a report call ran: %s. ajx does not know where it is now. It took the folders "+
		"of that call out of the reports, whole, and deleted nothing: look for it in %s. ajx does not touch that folder again: delete it when you are done.", why, kept)
	if err != nil {
		text = fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of a report call ran: %s. ajx could not take the folders of that call out of the "+
			"reports (%s): look for it in %s, %s and %s.", why, pyMessage(err), scratch, config, kept)
	}
	util.TellSignIn(text)
	return fmt.Errorf("%w: %s", reporter.ErrHeld, why)
}

// holdLeftCall does that for a call that a killed ajx left.
func holdLeftCall(sp M, scratch string) bool {
	path := filepath.Join(scratch, reporter.AtWork)
	if st, err := os.Lstat(scratch); err != nil || !st.IsDir() || !lexists(path) {
		return false
	}
	value, _ := ReadJSON(path, nil)
	record := util.MapOr(value)
	left := util.LeftReporterFolders(sp, scratch)
	config, copyOf := "", util.S(record["copy_of"])
	for _, folder := range left {
		defer folder.Close()
		config = folder.Path
	}
	if private := util.S(record["config"]); config == "" && copyOf != "" {
		if lexists(private) {
			return false // the call is at work
		}
		copyOf = "" // a restart emptied that folder
	}
	why := util.SignInAway(util.PlacesFrom(record["places"]), copyOf, filepath.Join(config, "auth.json"))
	if why == "" {
		_ = os.Remove(path)
		return false
	}
	_ = holdCall(sp, scratch, config, why)
	return true
}

func init() { reporter.HoldCall = holdCall }
