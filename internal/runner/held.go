package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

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
	delete(r.State, "sign_in_copy_mark")
	delete(r.State, "sign_ins_gone")
	delete(r.State, "sign_in_copies")
	return nil
}

func (r *Run) noteSignIns(places []util.SignInPlace) {
	r.signIns = places
	r.State["sign_in_places"], r.State["sign_ins_checked"] = util.PlacesRecord(places), false
}

// trialCommands is called before the trial's own commands run, and what it
// returns after them: util.TrialCommands.
func (r *Run) trialCommands() func() {
	done := util.TrialCommands(r.Spec)
	return func() {
		own, removed, made := done()
		if len(own) > 0 {
			r.State["trial_sign_ins"] = anyList(own)
		}
		if delete(r.State, "sign_ins_made"); len(made) > 0 {
			r.State["sign_ins_made"] = anyList(made)
		}
		drop := func(p util.SignInPlace) bool {
			return util.Contains(removed, p.Path) || util.Contains(removed, filepath.Dir(p.Path))
		}
		if len(removed) > 0 {
			r.signIns = slices.DeleteFunc(slices.Clone(r.signIns), drop)
			r.State["sign_in_places"] = util.PlacesRecord(slices.DeleteFunc(util.PlacesFrom(r.State["sign_in_places"]), drop))
		}
	}
}

// takeUpSignIns is for a process that goes on with an attempt, before any agent
// of it runs. When the last process checked all at its end, or the person ended a
// hold, what is new is the person's doing.
func (r *Run) takeUpSignIns() {
	if len(r.paths()) == 0 || r.copied || r.done("archive") {
		return
	}
	util.TrialSignIns(util.Strings(r.State["trial_sign_ins"]), util.Strings(r.State["sign_ins_made"]))
	held := r.State["sign_in_held"] == true
	if !held && r.State["sign_ins_checked"] != true || lexists(filepath.Join(r.RunDir, heldFile)) {
		return
	}
	before := util.PlacesFrom(r.State["sign_in_places"])
	places, away := util.WatchSignIns(r.Spec)
	if away != "" {
		return // it was there when this process began: an agent of another attempt may have it
	}
	delete(r.State, "sign_in_held")
	r.noteSignIns(places)
	gone := util.List(r.State["sign_ins_gone"]) // see signInCopies
	for _, p := range before {
		if p.Number == "" && !lexists(p.Path) && !util.Contains(util.Strings(gone), p.Path) && !util.Contains(util.Strings(r.State["trial_sign_ins"]), p.Path) {
			gone = append(gone, p.Path)
		}
	}
	if len(gone) > 0 {
		r.State["sign_ins_gone"] = gone
	}
}

// signInsChecked writes down at the end of a process that all is as it was.
func (r *Run) signInsChecked() {
	if util.WorkerMayRun(r.State) {
		return
	}
	err := r.signInHeld()
	if err == nil {
		err = r.lookForCopies()
	}
	if r.keeping && errors.Is(err, errHeld) { // no archive says it: the run counts as failed until the sign-in is back
		r.State["workspace_kept"], r.State["archive_tried"] = true, r.State["archive_tried"] == true
		_ = r.mark("archive", "error", M{"error": err.Error()})
	}
}

// lookForCopies is called when all is as it was, before ajx's own copy goes. Only
// now is it known what a copy in the workspace holds: a later ajx can archive that
// workspace long after a new sign-in.
func (r *Run) lookForCopies() error {
	if _, noted := r.State["sign_in_places"]; !noted || r.State["sign_ins_checked"] == true || len(r.paths()) == 0 || r.done("archive") {
		return nil
	}
	found, err := r.signInCopies(util.SignInContent(filepath.Join(r.liveRoot("config_dir"), "auth.json")))
	if err != nil {
		return err
	}
	r.found = &found
	if !util.WorkerMayRun(r.State) {
		r.State["sign_ins_checked"] = true // before the copy goes: a later ajx must not miss it
	}
	_ = r.save() // the copy goes also when the disk is full
	return nil
}

// signInHeld is an errHeld when nothing of this attempt may go.
func (r *Run) signInHeld() error {
	if len(r.paths()) == 0 || r.copied || r.done("archive") {
		return nil
	}
	note := filepath.Join(r.RunDir, heldFile)
	if r.State["sign_in_held"] == true || lexists(note) { // until takeUpSignIns finds that the person deleted it
		data, _ := os.ReadFile(note)
		text := util.OrStr(strings.TrimSpace(string(data)), errHeld.Error()+": see "+note)
		if !strings.Contains(text, note) {
			text += " The file to delete is now " + note + "."
		}
		util.TellSignIn(text)
		return fmt.Errorf("%w: see %s", errHeld, note)
	}
	if why := r.signInAway(); why != "" {
		return r.holdAttempt(why)
	}
	return nil
}

// holdAttempt tells the person, here and in the note. The error is an errHeld.
func (r *Run) holdAttempt(why string) error {
	note := filepath.Join(r.RunDir, heldFile)
	folders := []string{}
	for _, key := range []string{"workspace", "config_dir", "home_dir", "cache_dir"} {
		if path := r.liveRoot(key); path != "" && exists(path) {
			folders = append(folders, path)
		}
	}
	if host := util.S(r.State["host_dir"]); host != "" && exists(host) {
		folders = append(folders, host)
	}
	folders = append(folders, heldCalls(r.RunDir)...)
	text := fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of %s ran: %s. ajx does not know where it is now, so it took nothing "+
		"of this attempt into the reports and deleted nothing. Look for it in %s. Put it back, with all that was moved with it, such as the rest of your .codex folder. If you sign in again instead, "+
		"still take every old sign-in and every file of yours out of these folders: what stays there goes into the reports or is deleted. "+
		"Then delete %s: the next `ajx run` goes on with this attempt.", r.RunID, why, strings.Join(folders, ", "), note)
	if workspace := r.liveRoot("workspace"); util.InRepository(workspace) {
		text += " " + workspace + " lies in a git repository: do not commit it before."
	}
	if len(util.List(r.Spec["teardown"])) > 0 {
		text += " The trial's own teardown commands run all the same, and can delete files in the workspace."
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
		if why := util.SignInAway(r.signIns, "", ""); why != "" {
			return why
		}
		ours := ""
		if mark := util.S(r.State["sign_in_copy_mark"]); mark != "" && mark == util.FileMark(copied) {
			ours = copied
		}
		return util.LastCopyIn(r.signIns, ours, r.liveRoot("workspace"), r.liveRoot("config_dir"), r.liveRoot("home_dir"),
			r.liveRoot("cache_dir"), util.S(r.State["host_dir"]))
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
	places, ours := util.PlacesFrom(record), ""
	if mark := util.S(r.State["sign_in_copy_mark"]); mark != "" && mark == util.FileMark(copied) && util.RenewedSince(copyOf, copied) {
		copyOf, ours = "", copied
	}
	if why := util.SignInAway(places, copyOf, copied); why != "" || r.State["sign_ins_checked"] == true || r.apart(places) || !util.HasFile(places) {
		return why
	}
	folders := []string{} // these would be deleted
	for _, key := range []string{"config_dir", "home_dir", "cache_dir"} {
		if folder := r.liveRoot(key); folder != "" && noted {
			folders = append(folders, folder)
		}
	}
	if host := util.S(r.State["host_dir"]); host != "" && noted {
		folders = append(folders, host)
	}
	return util.OtherSignIn(folders, false, ours, places)
}

// apart: the worker is in a container that has no folder of this machine in which
// one of places lies.
func (r *Run) apart(places []util.SignInPlace) bool {
	var words []string
	switch {
	case r.inContainer():
		for _, mount := range util.Maps(r.EnvironmentProfile["mounts"]) {
			words = append(words, util.S(mount["source"]))
		}
	case r.Runner.Name() == "docker":
		conf := r.Runner.Base().Conf
		words = append(util.Strings(conf["mounts"]), util.Strings(conf["args"])...)
	default:
		return false
	}
	return !util.MountsReach(words, filepath.Dir(util.S(r.Spec["path"])), places)
}

// foundInWorkspace is what signInCopies found, as paths below the workspace.
type foundInWorkspace struct {
	copies []string // leaveOut takes them out
	alike  []string // can be a sign-in: the workspace stays where it is
	unread []string // the same, when an agent could reach a sign-in
}

// signInCopies looks for copies in the workspace of the sign-in that is in its
// place and of what ajx's own copy held (copied). When a sign-in that was there is
// gone, such a copy can be the last one.
func (r *Run) signInCopies(copied []byte) (found foundInWorkspace, err error) {
	places := r.signIns
	recorded, noted := r.State["sign_in_places"]
	if places == nil {
		places = util.PlacesFrom(recorded)
	}
	workspace := r.liveRoot("workspace")
	if workspace == "" || r.copied {
		return found, nil
	}
	copies, alike, unread := util.CopiesIn(workspace, util.S(util.Get(r.Spec, "task", "fixture_dir")), places, copied)
	if r.signIns == nil { // after a kill: a file that the agent moved can hold the same as ajx's own copy
		var others []string
		copies, others = util.SameAsInPlace(copies, places)
		alike = append(alike, others...)
	}
	told := map[string]bool{}
	for _, one := range util.Maps(r.State["sign_in_copies"]) { // found by an earlier look: what they hold may be known no more
		path := filepath.Join(workspace, util.S(one["path"]))
		if mark := util.FileMark(path); mark != "" && mark == util.S(one["mark"]) {
			told[path] = true
			if !util.Contains(copies, path) {
				copies = append(copies, path)
			}
		}
	}
	gone := util.Strings(r.State["sign_ins_gone"])
	for _, path := range gone {
		if len(copies) > 0 && !lexists(path) {
			return found, r.holdAttempt(path + " is gone, and a copy of a sign-in is in the workspace")
		}
	}
	if copyOf := util.S(r.State["sign_in_copy_of"]); len(copies) > 0 && copyOf != "" && len(copied) > 0 && util.OtherContent(copyOf, copied) {
		return found, r.holdAttempt(copyOf + " does not hold any more what it held, and a copy of that is in the workspace")
	}
	_, copier := r.Auth.(plugin.SignInCopier) // an older ajx did not note the places
	if util.S(r.State["sign_in_copy_of"]) == "" && (noted || !copier) {
		if noted && len(gone) == 0 && !util.HasFile(places) || r.apart(places) {
			alike, unread = nil, nil
		}
	}
	names := func(paths []string, but []string) (names []string) {
		for _, path := range paths {
			if name, err := filepath.Rel(workspace, path); err == nil && !util.Contains(but, path) {
				names = append(names, name)
			}
		}
		return names
	}
	found = foundInWorkspace{names(copies, nil), names(alike, copies), names(unread, copies)}
	marks := []any{}
	for i, path := range copies {
		if utf8.ValidString(found.copies[i]) { // state.json holds no broken text
			marks = append(marks, M{"path": found.copies[i], "mark": util.FileMark(path)})
		}
	}
	if slices.ContainsFunc(copies, func(path string) bool { return !told[path] }) {
		r.Log(fmt.Sprintf("[%s] copies of your Codex sign-in in the workspace, which stay out of the reports: %s", r.RunID, leftOutListing(found.copies)))
	}
	delete(r.State, "sign_in_copies")
	if len(marks) > 0 {
		r.State["sign_in_copies"] = marks
	}
	return found, nil
}

func holdCall(sp M, scratch, config, why string) error {
	return holdCalls(sp, scratch, []string{config}, why)
}

// holdCalls moves the folders of a report call out of the output folder, whole.
// configs are its private ones: calls that were killed earlier can have left some.
func holdCalls(sp M, scratch string, configs []string, why string) error {
	kept, root := "", ""
	root, err := util.SignInRoot(sp)
	if near := util.NearestFolders(sp, scratch); err != nil && len(near) > 0 {
		root, err = near[0], nil
	}
	if err == nil {
		kept, err = os.MkdirTemp(root, "kept-report-call-")
	}
	if err == nil { // before anything moves: a kill can come
		err = noteHeldCall(filepath.Dir(scratch), kept)
	}
	for i, config := range configs {
		if err == nil && config != "" && lexists(config) {
			name, copied := "config", false
			if i > 0 {
				name = fmt.Sprintf("config-%d", i+1)
			}
			if copied, err = moveTree(config, filepath.Join(kept, name), false); err == nil && copied {
				err = removeOwnTree(config)
			}
		}
	}
	if err == nil {
		err = moveCall(sp, scratch, kept)
	}
	if strings.HasPrefix(why, util.UnsureCall) {
		util.TellSignIn(fmt.Sprintf("The agent of a report call can have left a copy of your Codex sign-in, or another one: %s.", why))
	} else {
		util.TellSignIn(fmt.Sprintf("Your Codex sign-in was moved or changed while the agent of a report call ran: %s. ajx does not know where it is now. "+
			"Look in %s too: that agent could write there.", why, filepath.Dir(scratch)))
	}
	if err != nil {
		util.TellSignIn(fmt.Sprintf("ajx could not take the folders of that report call out of the reports (%s): look for your sign-in in %s, %s and %s.",
			pyMessage(err), scratch, strings.Join(configs, ", "), kept))
	}
	tellHeldCalls(filepath.Dir(scratch))
	return fmt.Errorf("%w: %s", reporter.ErrHeld, why)
}

// moveCall moves the own folder of a report call to kept, or, when that is on
// another disk and a file cannot be read, beside the reports: there a rename will do.
func moveCall(sp M, scratch, kept string) error {
	if !lexists(scratch) { // the agent removed it
		return os.Mkdir(filepath.Join(kept, "call"), 0o700)
	}
	copied, err := moveTree(scratch, filepath.Join(kept, "call"), false)
	if err == nil && copied {
		err = removeOwnTree(scratch)
	}
	if err == nil {
		return nil
	}
	for _, root := range util.NearestFolders(sp, scratch) {
		near, nearErr := os.MkdirTemp(root, "kept-report-call-")
		if nearErr != nil {
			continue
		}
		if nearErr = noteHeldCall(filepath.Dir(scratch), near); nearErr == nil {
			nearErr = os.Rename(scratch, filepath.Join(near, "call"))
		}
		if nearErr == nil {
			_ = os.Symlink(filepath.Join(near, "call"), filepath.Join(kept, "call"))
			return nil
		}
		_ = os.Remove(near)
	}
	return err
}

func noteHeldCall(dir, kept string) error {
	list, err := os.OpenFile(filepath.Join(dir, heldCallsFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = list.WriteString(kept + "\n")
	return errors.Join(err, list.Close())
}

// heldCalls is where the folders of report calls are, as long as they are there.
func heldCalls(dir string) (paths []string) {
	calls, _ := os.ReadFile(filepath.Join(dir, heldCallsFile))
	for _, path := range strings.Split(string(calls), "\n") {
		if filepath.IsAbs(path) && lexists(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

func tellHeldCalls(dir string) {
	cut := slices.ContainsFunc(reporterFolders(dir), func(scratch string) bool { return lexists(filepath.Join(scratch, reporter.AtWork)) })
	for _, path := range heldCalls(dir) {
		if strings.HasPrefix(filepath.Base(path), "kept-report-call-") && syscall.Rmdir(path) == nil { // nothing came into it
			continue
		}
		if cut && !lexists(filepath.Join(path, "call")) {
			util.TellSignIn("ajx could take only a part of the folders of a report call, whose agent may have moved or copied your Codex sign-in, out of the reports, to " + path + ". " +
				"The rest is still in " + dir + ". Look for your sign-in in both, before you share the reports.")
			continue
		}
		util.TellSignIn("The folders of a report call, whose agent may have moved or copied your Codex sign-in, are in " + path + ". ajx took them out of the reports, whole, " +
			"and deleted nothing. Look for your sign-in there, and delete that folder when you are done.")
	}
}

// holdLeftCall does that for a call that a killed ajx left. It is true when
// nothing of the call may go, also as it is still at work.
func holdLeftCall(sp M, scratch string) bool {
	busy, free := reporter.LockCall(scratch)
	if busy {
		return true
	}
	free()
	path := filepath.Join(scratch, reporter.AtWork)
	if st, err := os.Lstat(scratch); err != nil || !st.IsDir() || !lexists(path) { // no call was cut, or its agent removed the note too
		return holdUnnotedCall(sp, scratch)
	}
	lock, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer lock.Close()
		if errors.Is(syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK) {
			return true
		}
	}
	for _, kept := range heldCalls(filepath.Dir(scratch)) {
		if !lexists(filepath.Join(kept, "call")) { // a kill came between the two moves of holdCall
			_ = moveCall(sp, scratch, kept)
			tellHeldCalls(filepath.Dir(scratch))
			return true
		}
	}
	reporter.EndCall(scratch)
	value, _ := ReadJSON(path, nil)
	record := util.MapOr(value)
	left := util.LeftReporterFolders(sp, scratch)
	var configs []string // one for each call that was killed
	var copied [][]byte
	for _, folder := range left {
		defer folder.Close()
		configs = append(configs, folder.Path)
		copied = append(copied, util.SignInContent(filepath.Join(folder.Path, "auth.json")))
	}
	places := util.PlacesFrom(record["places"])
	if len(places) == 0 { // none was there, or the agent wrote over the note
		for _, folder := range left {
			folder.Close()
		}
		if holdUnnotedCall(sp, scratch) {
			return true
		}
		_ = os.Remove(path)
		return false
	}
	why := util.SignInAway(places, "", "")
	if why == "" {
		ours := ""
		for _, config := range configs {
			path := filepath.Join(config, "auth.json")
			if mark := util.S(record["copy_mark"]); mark != "" && mark == util.FileMark(path) && util.RenewedSince(util.S(record["copy_of"]), path) {
				ours = path
			}
		}
		why = util.OtherSignIn(append(slices.Clone(configs), scratch), util.S(record["copy_of"]) != "", ours, places)
	}
	if why == "" {
		why = util.TakeCopiesOut(scratch, places, copied...)
	}
	if why == "" {
		_ = os.Remove(path)
		return false
	}
	_ = holdCalls(sp, scratch, configs, why)
	return true
}

// holdUnnotedCall: what the sign-in was as that call began is not known, so ajx
// deletes only what is the same as the one in its place. True also when that call
// is still at work.
func holdUnnotedCall(sp M, scratch string) bool {
	left := util.LeftReporterFolders(sp, scratch)
	why := ""
	var configs []string // one for each call that was killed
	for _, folder := range left {
		defer folder.Close()
		configs = append(configs, folder.Path)
		if !folder.HasNote() && lexists(scratch) {
			why = util.UnsureCall + "the agent removed ajx's own notes in " + scratch
		}
	}
	if util.ReporterAtWork(sp, scratch, left) {
		return true
	}
	reporter.EndCall(scratch)
	places, _ := util.WatchSignIns(sp)
	if why == "" && len(configs) > 0 && !util.HasFile(places) {
		why = util.UnsureCall + "your own is not in its place, and that call left " + leftOutListing(configs)
	}
	if why == "" {
		copies, _, _ := util.CopiesIn(scratch, "", places)
		if why = util.OtherSignIn(append(slices.Clone(configs), scratch), true, "", places); why == "" {
			copies = slices.DeleteFunc(copies, func(path string) bool { return path == filepath.Join(scratch, "config", "auth.json") }) // of version 1.2.3, which goes
			if len(copies) > 0 {
				why = util.UnsureCall + leftOutListing(copies)
			}
		}
	}
	if why == "" {
		return false
	}
	_ = holdCalls(sp, scratch, configs, why)
	return true
}

func init() { reporter.HoldCall = holdCall }
