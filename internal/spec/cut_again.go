package spec

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// A person takes a secret out of the reports while ajx works on them. ajx cannot tell that from a `git checkout`, so it puts its own files back and
// says so once. That line can be lost: a closed terminal, `| head`, a run that the page began. So the names of these files stay on record in the
// output folder, and CutAgain tells of them until each was changed again or is gone, or the person deletes the record. It has names and digests
// only, never what was taken out. The Python CLI does the same (cut_again.py).

// CutFile is that record.
const CutFile = "cut-again.json"

// goesBack notes files of an attempt, or beside the attempts ("" for id), that hold again what somebody changed. from has them as they are then. It is written before
// they are put back: on a full disk nothing comes back unsaid. all: they were
// gone with the whole `runs/`, most likely by a command of the trial (cleaned), so only a command that hands the reports on says it. The caller holds the lock.
func (r *Reports) goesBack(id, from string, all bool, names ...string) error {
	doc := r.cuts()
	attempts := util.Copy(util.MapOr(doc["attempts"]))
	one := util.Copy(util.MapOr(attempts[id]))
	files, token := util.Copy(util.MapOr(one["files"])), TokenOf(from)
	if anotherToken(token, one) {
		files = M{} // those of an attempt that is gone
	}
	for _, name := range names {
		if name == ".gitignore" {
			continue
		}
		if is, err := os.Lstat(from + "/" + name); err == nil && is.Mode().IsRegular() && is.Size() > 0 {
			r.ours[id+"/"+name] = true
			files[name] = M{"bytes": is.Size(), "sha256": sumUpTo(from+"/"+name, is.Size()), "all": all && (files[name] == nil || util.Get(files, name, "all") == true)}
		}
	}
	if len(files) == 0 {
		return nil
	}
	attempts[id] = M{"run_token": token, "files": files}
	r.undone = M{"about": "Files that somebody changed while ajx worked, and that ajx put back or made from what it had read before. ajx names them until each was changed again, or this file is deleted.", "attempts": attempts}
	return util.WriteJSON(r.kept.out+"/"+CutFile, r.undone)
}

func anotherToken(token string, one M) bool {
	was := util.S(one["run_token"])
	return token != "" && was != "" && token != was
}

// cuts is the record now. When a command of the trial cleaned the whole output folder, it went with it: else the person deleted it.
func (r *Reports) cuts() M {
	if doc := util.ReadMap(r.kept.out + "/" + CutFile); len(doc) > 0 || !r.swept {
		return doc
	}
	return r.undone
}

// Goes is goesBack for files that ajx made.
func (r *Reports) Goes(id string, names ...string) {
	if r != nil {
		r.kept.mu.Lock()
		defer r.kept.mu.Unlock()
		_ = r.goesBack(id, r.kept.at(id), false, names...)
		for _, name := range names {
			delete(r.ours, id+"/"+name) // it can be made anew from what stands there now
		}
	}
}

// cutsHold: ajx itself wrote some of these files anew since, from the same words. The caller holds the lock.
func (r *Reports) cutsHold() {
	attempts, path := util.MapOr(r.cuts()["attempts"]), r.kept.out+"/"+CutFile
	if len(attempts) > 0 && !lexistsThere(path) {
		_ = util.WriteJSON(path, r.cuts())
	}
	for _, id := range util.SortedKeys(attempts) {
		folder, names := r.kept.at(id), []string(nil)
		files := util.MapOr(util.Get(attempts, id, "files"))
		for _, name := range util.SortedKeys(files) {
			if is, err := os.Lstat(folder + "/" + name); err == nil && r.ours[id+"/"+name] && !grows(name) && util.WroteIt(is) && !isStill(folder+"/"+name, files[name]) {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			_ = r.goesBack(id, folder, true, names...) // the mark stays as it was
		}
	}
}

// CutAgain is what a person is told of the files on that record that are still as ajx put them back, "" for none. handsOn: for a command that hands them on.
func CutAgain(out string, handsOn bool) string {
	var said []string
	r := &Reports{kept: KeptFor(out)}
	attempts := util.MapOr(r.cuts()["attempts"])
	for _, id := range util.SortedKeys(attempts) {
		folder, names := r.kept.at(id), []string(nil)
		if anotherToken(TokenOf(folder), util.MapOr(attempts[id])) {
			continue // another attempt
		}
		files := util.MapOr(util.Get(attempts, id, "files"))
		for _, name := range util.SortedKeys(files) {
			if (handsOn || util.Get(files, name, "all") != true) && isStill(folder+"/"+name, files[name]) {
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
	return fmt.Sprintf("somebody changed or deleted these files while ajx worked, and ajx put its own back, or made them from what it had read before: %s. If you took a secret out, it is there again, and in what was made from them: "+
		"take it out again before you hand anything on. `grep -rlF 'part-of-it' %s` (a part of it in the place of `part-of-it`) names each file that has it. When that is done, or when nothing was to go: `rm %s`. Until then ajx says this again.",
		strings.Join(said, "; "), in, util.ShellQuote(out+"/"+CutFile))
}

// isStill: the file begins as it did when it was noted. More can have been printed into it since.
func isStill(path string, noted any) bool {
	size := int64(util.Int(util.Get(noted, "bytes"), 0))
	return size > 0 && sumUpTo(path, size) == util.S(util.Get(noted, "sha256"))
}

// sumUpTo is the digest of so many bytes of a file, "" when it has fewer.
func sumUpTo(path string, size int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sum := sha256.New()
	if n, err := io.CopyN(sum, f, size); err != nil || n != size {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}
