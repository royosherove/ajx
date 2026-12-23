package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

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

// heldCallsFile is beside the folder of a report call that was moved out: where
// it is now, one path in a line.
const heldCallsFile = "SIGN-IN-MOVED-REPORT-CALLS.txt"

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

// takeUpSignIns is for a process that goes on with an attempt. When the last
// process checked all at its end, no agent ran since: what is new is the person's
// doing.
func (r *Run) takeUpSignIns() {
	if len(r.paths()) == 0 || r.copied || r.done("archive") || r.State["sign_ins_checked"] != true {
		return
	}
	places, _ := util.WatchSignIns(r.Spec)
	r.noteSignIns(places)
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
	calls, _ := os.ReadFile(filepath.Join(r.RunDir, heldCallsFile))
	for _, path := range strings.Split(string(calls), "\n") {
		if filepath.IsAbs(path) && lexists(path) {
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
	if !noted { // an attempt of an older ajx: only a missing file tells something
		copier, ok := r.Auth.(plugin.SignInCopier)
		if !ok || !lexists(copied) {
			return ""
		}
		record = []any{M{"path": copier.SignInSource()}}
	}
	return util.SignInAway(util.PlacesFrom(record), copyOf, copied)
}

// leaveOutCopies takes copies of the sign-in that is in its place, and of ajx's
// copy, which Codex can have renewed, out of the workspace, before that goes into
// the reports.
func (r *Run) leaveOutCopies() error {
	places := r.signIns
	if places == nil {
		places = util.PlacesFrom(r.State["sign_in_places"])
	}
	workspace := r.liveRoot("workspace")
	if workspace == "" || r.copied {
		return nil
	}
	removed, err := util.RemoveCopies(workspace, places, filepath.Join(r.liveRoot("config_dir"), "auth.json"))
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
	if err == nil { // before anything moves: a kill can come
		var list *os.File
		if list, err = os.OpenFile(filepath.Join(filepath.Dir(scratch), heldCallsFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
			_, err = list.WriteString(kept + "\n")
			err = errors.Join(err, list.Close())
		}
	}
	for _, move := range [][2]string{{"config", config}, {"call", scratch}} {
		if err == nil && move[1] != "" && lexists(move[1]) {
			var copied bool
			if copied, err = moveTree(move[1], filepath.Join(kept, move[0])); err == nil && copied {
				err = removeOwnTree(move[1])
			}
		}
	}
	util.TellSignIn(fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of a report call ran: %s. ajx does not know where it is now.", why))
	if err != nil {
		util.TellSignIn(fmt.Sprintf("ajx could not take the folders of that report call out of the reports (%s): look for your sign-in in %s, %s and %s.",
			pyMessage(err), scratch, config, kept))
	}
	tellHeldCalls(filepath.Dir(scratch))
	return fmt.Errorf("%w: %s", reporter.ErrHeld, why)
}

// tellHeldCalls says where the folders of report calls are, as long as they are
// there.
func tellHeldCalls(dir string) {
	calls, _ := os.ReadFile(filepath.Join(dir, heldCallsFile))
	for _, path := range strings.Split(string(calls), "\n") {
		if filepath.IsAbs(path) && lexists(path) {
			util.TellSignIn("The folders of a report call, whose agent may have moved your Codex sign-in, are in " + path + ". ajx took them out of the reports, whole, " +
				"and deleted nothing. Look for your sign-in there, and delete that folder when you are done.")
		}
	}
}

// holdLeftCall does that for a call that a killed ajx left. It is true when
// nothing of the call may go, also as it is still at work.
func holdLeftCall(sp M, scratch string) bool {
	path := filepath.Join(scratch, reporter.AtWork)
	if st, err := os.Lstat(scratch); err != nil || !st.IsDir() || !lexists(path) {
		return false
	}
	value, _ := ReadJSON(path, nil)
	record := util.MapOr(value)
	if pid := util.Int(record["pid"], 0); pid > 0 && pid != os.Getpid() && syscall.Kill(pid, 0) != syscall.ESRCH {
		return true
	}
	left := util.LeftReporterFolders(sp, scratch)
	config, copyOf := "", util.S(record["copy_of"])
	for _, folder := range left {
		defer folder.Close()
		config = folder.Path
	}
	if config == "" { // a restart emptied that folder
		copyOf = ""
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
