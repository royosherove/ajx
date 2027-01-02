package spec

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// A person takes a secret out of the reports while ajx works on them. ajx cannot tell that from a `git checkout`, so it puts its own files back and
// says so once. That line can be lost: a closed terminal, `| head`, a run that the page began. So the names of these files stay on record in the
// output folder, and CutAgain tells of them until the person deletes the record. ajx does not look whether they were changed again: what it made from
// them meanwhile can have the secret too. The record has names only, never what was taken out. The Python CLI does the same (cut_again.py).

// CutFile is that record.
const CutFile = "cut-again.json"

// goesBack notes files of an attempt, or beside the attempts ("" for id), that somebody changed, before they are put back: on a full disk nothing comes back unsaid.
// from has them. all: they were gone with the whole `runs/`, most likely by a command of the trial (cleaned), so only a command that hands the reports on
// says it. The caller holds the lock.
func (r *Reports) goesBack(id, from string, all bool, names ...string) error {
	attempts := util.Copy(util.MapOr(r.cuts()["attempts"]))
	one, token := util.MapOr(attempts[id]), TokenOf(from)
	files := util.Copy(util.MapOr(one["files"]))
	if anotherToken(token, one) {
		files = M{} // those of an attempt that is gone
	}
	for _, name := range names {
		if is, err := os.Lstat(from + "/" + name); err == nil && is.Mode().IsRegular() && name != ".gitignore" && !strings.HasPrefix(name, "docker-guard/") {
			files[name] = M{"all": all && (files[name] == nil || util.Get(files, name, "all") == true)}
		}
	}
	if len(files) == 0 {
		return nil
	}
	attempts[id] = M{"run_token": token, "files": files}
	r.undone = M{"about": "Files that somebody changed or deleted while ajx worked, and that ajx put back or made from what it had read before. ajx names them until you delete this file.", "attempts": attempts}
	util.Wrote(r.kept.out+"/"+CutFile, false) // the hook of util.Outputs would ask for the lock again
	return util.WriteJSON(r.kept.out+"/"+CutFile, r.undone)
}

func anotherToken(token string, one M) bool {
	was := util.S(one["run_token"])
	return token != "" && was != "" && token != was
}

// cuts is the record now. When it went while ajx works, a command of the trial can have deleted it: one line too many is better than none.
func (r *Reports) cuts() M {
	if doc := util.ReadMap(r.kept.out + "/" + CutFile); len(doc) > 0 {
		return doc
	}
	return r.undone
}

// Goes is goesBack for files that ajx made from what it had read before the change.
func (r *Reports) Goes(id string, names ...string) {
	if r != nil {
		r.kept.mu.Lock()
		defer r.kept.mu.Unlock()
		_ = r.goesBack(id, r.kept.at(id), false, names...)
	}
}

// cutsHold: the record comes back with the reports. The caller holds the lock.
func (r *Reports) cutsHold() {
	if doc, path := r.cuts(), r.kept.out+"/"+CutFile; len(doc) > 0 && !lexistsThere(path) && lexistsThere(r.kept.out) {
		_ = util.WriteJSON(path, doc)
	}
}

// CutAgain is what a person is told of the files on that record, of attempts that are still there, "" for none. handsOn: for a command that hands them on.
func CutAgain(out string, handsOn bool) string {
	var said []string
	r := &Reports{kept: KeptFor(out)}
	attempts := util.MapOr(r.cuts()["attempts"])
	for _, id := range util.SortedKeys(attempts) {
		folder, names := r.kept.at(id), []string(nil)
		if !lexistsThere(folder) || anotherToken(TokenOf(folder), util.MapOr(attempts[id])) {
			continue // another attempt
		}
		files := util.MapOr(util.Get(attempts, id, "files"))
		for _, name := range util.SortedKeys(files) {
			if handsOn || util.Get(files, name, "all") != true {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			said = append(said, InputList(names)+" of "+cmp.Or(InputList([]string{id}), "the output folder"))
		}
	}
	if len(said) == 0 {
		return ""
	}
	if full, err := filepath.Abs(out); err == nil {
		out = full // the line is typed from any folder
	}
	in := util.ShellQuote(out)
	if _, err := os.Readlink(out + "/runs"); err == nil { // grep passes by a link in it
		in += " " + util.ShellQuote(out+"/runs/")
	}
	return fmt.Sprintf("somebody changed or deleted these files while ajx worked, and ajx put its own back, or made them from what it had read before: %s. If you took a secret out, it came back, and what was made from them can have it too: "+
		"take it out again before you hand anything on. `grep -rlF 'part-of-it' %s` (a part of it in the place of `part-of-it`) names each file that has it. When it names none, or when nothing was to go: `rm %s`. Until then ajx says this again.",
		strings.Join(said, "; "), in, util.ShellQuote(out+"/"+CutFile))
}
