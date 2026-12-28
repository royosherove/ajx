package spec

import (
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A version of a file that is only staged stands in the index of git and nowhere else: `git reset` drops it without a word. Each is a
// lostRef: ref is staged/<mode>/<what the commit has>/<size of the log of HEAD>/<number>, id the content, text the folder of the
// repository's files and the path in it. The Python CLI does the same (kept.py).

const (
	staged = "staged/"
	unborn = "unborn" // before the first commit
)

func isStaged(ref string) bool { return strings.HasPrefix(ref, staged) }

func askNow(top string, args ...string) (said, problem string) {
	return askGit(top, time.Now().Add(20*time.Second), "", args...)
}

// stagedIn are the contents in the index that the commit head does not have. index: a copy of it, "" for the one that is there.
func stagedIn(top, index, head string, log int64) map[string]lostRef {
	found, args := map[string]lostRef{}, []string{"diff-index", "--cached", "-z", "--no-renames", "--ignore-submodules", cmp.Or(head, "HEAD"), "--"}
	if index != "" {
		args = append([]string{"GIT_INDEX_FILE=" + index}, args...)
	}
	said, problem := "", "unread"
	if head != unborn {
		said, problem = askNow(top, args...)
	}
	if problem == "unread" {
		empty, _ := askNow(top, "hash-object", "-t", "tree", "--stdin")
		args[len(args)-2] = strings.TrimSpace(empty)
		said, _ = askNow(top, args...)
	}
	parts := strings.Split(said, "\x00")
	for i := 0; i+1 < len(parts); i += 2 { // :mode mode was is letter
		if one := strings.Fields(parts[i]); len(one) == 5 && strings.Trim(one[3], "0") != "" && one[4] != "U" && one[3] != blobID(nil, one[3]) {
			ref := fmt.Sprintf("%s%s/%s/%d/%05d", staged, one[1], one[2], log, i/2)
			found[ref] = lostRef{ref: ref, id: one[3], text: top + "\n" + parts[i+1]}
		}
	}
	return found
}

// blobID is what git calls this content, as long as like.
func blobID(data []byte, like string) string {
	whole := append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...)
	if len(like) == 64 {
		return fmt.Sprintf("%x", sha256.Sum256(whole))
	}
	return fmt.Sprintf("%x", sha1.Sum(whole))
}

// fileHas: the file has the content, as git wrote it there: with other line ends, or a large one that git keeps beside its own.
func fileHas(path, id string, content func() string) bool {
	data, err := os.ReadFile(path)
	if to, linked := os.Readlink(path); linked == nil {
		data, err = []byte(to), nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	return err == nil && (blobID(data, id) == id || blobID([]byte(text), id) == id || strings.Contains(content(), fmt.Sprintf("oid sha256:%x\n", sha256.Sum256(data))))
}

// stands: the content of a lostRef that was only staged is in an index, in the file, or in a commit that something leads to.
func (one lostRef) stands(copied string) bool {
	top, path, _ := strings.Cut(one.text, "\n")
	content := func() string { said, _ := askNow(top, "cat-file", "blob", one.id); return said }
	if said, _ := askNow(top, "ls-files", "-s", "-z"); strings.Contains(said, " "+one.id+" ") || fileHas(top+"/"+path, one.id, content) || copied != "" && fileHas(copied, one.id, content) {
		return true
	}
	said, _ := askNow(top, "rev-list", "--objects", "--all", "--reflog", "--indexed-objects")
	return strings.Contains("\n"+said, "\n"+one.id)
}

var headLog = regexp.MustCompile(`(?m)> \d+ [+-]\d+\t(?:(commit)|(reset: moving to HEAD$))`)

// staged are the contents that were only in the index at the first look, and are gone. A newer version that was staged or committed in
// their place, of a file that is there, is everyday work and says nothing, while nothing else is gone.
func (l *lostFiles) staged(repo, place string, files map[string]string, was map[string]lostRef) (gone []lostRef) {
	index := l.repos[repo+"/index"]
	if repo[0] != '/' && (files["/index"] == "" || untouched(place+"/index", index)) {
		return nil
	} else if repo[0] != '/' {
		top, head := filepath.Dir(place), strings.TrimSpace(smallText(files["/HEAD"]))
		if gitdir := place + "/gitdir"; lexistsThere(gitdir) {
			top = filepath.Dir(worktreeOf(gitdir, place))
		} else if filepath.Base(place) != ".git" {
			said, _ := askNow(place, "--git-dir=.", "rev-parse", "--show-toplevel")
			top = strings.TrimSpace(said)
		}
		if ref, is := strings.CutPrefix(head, "ref: "); is && strings.HasSuffix(ref, "/.invalid") { // they are in tables
			head = ""
		} else if is {
			head = cmp.Or(was[ref].id, unborn)
		}
		if !isDir(top) {
			return nil
		}
		was = stagedIn(top, files["/index"], head, stateSize(l.repos[repo+"/logs/HEAD"]))
	}
	moreGone := false
	for _, item := range l.items {
		moreGone = moreGone || item.name[0] != '/' && repoOf(item.name) == "" && !l.there(item.name)
	}
	for _, ref := range util.SortedKeys(was) {
		one := was[ref]
		top, path, _ := strings.Cut(one.text, "\n")
		name, here := strings.CutPrefix(top+"/"+path, l.before.Folder+"/")
		if !isStaged(ref) || !here || one.stands(l.k.have[[2]string{name, contentState(l.before.marks[name])}]) { // a copy: the file had it too, and tells
			continue
		}
		parts, committed, dropped := strings.Split(ref, "/"), false, false
		log := smallText(place + "/logs/HEAD")
		size, _ := strconv.Atoi(parts[3])
		for _, line := range headLog.FindAllStringSubmatch(log[min(size, len(log)):], -1) {
			committed, dropped = committed || line[1] != "", dropped || line[2] != ""
		}
		is, head := one.now()
		if moreGone || dropped || is == "" || is == parts[2] || is == head && !committed && log != "" || !lexistsThere(top+"/"+path) {
			gone = append(gone, one)
		}
	}
	return gone
}

// now: the content that is staged at its place, and the one that the commit has there.
func (one lostRef) now() (is, head string) {
	top, path, _ := strings.Cut(one.text, "\n")
	said, _ := askNow(top, "--literal-pathspecs", "ls-files", "-s", "-z", "--", path)
	if parts := strings.Fields(said); len(parts) > 1 {
		is = parts[1]
	}
	said, _ = askNow(top, "rev-parse", "--verify", "-q", "HEAD:"+path)
	return is, strings.TrimSpace(said)
}

// stagesAgain is the end of the command that brings it back: a tag has it when what is staged there now can stand nowhere else.
func (one lostRef) stagesAgain(taken bool) string {
	top, path, _ := strings.Cut(one.text, "\n")
	if is, head := one.now(); !taken && ProjectName(path) == path && (is == "" || is == head || fileHas(top+"/"+path, is, func() string { return "" })) {
		return " update-index --add --cacheinfo " + util.ShellQuote(strings.Split(one.ref, "/")[1]+","+one.id+","+path)
	}
	return " tag staged-" + one.id[:7] + " " + one.id
}
