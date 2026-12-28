package spec

import (
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// lostRef is a branch, a tag or a stash of a repository that is gone, and nothing leads to its commit now. text: of a stash.
type lostRef struct{ repo, ref, id, text string }

var (
	packedRef = regexp.MustCompile(`(?m)^([0-9a-f]{40,64}) (refs/(?:heads|tags)/[^\n]+)$`)
	stashLine = regexp.MustCompile(`(?m)^[0-9a-f]+ ([0-9a-f]{40,64}) [^\t\n]*\t?(.*)$`)
	wholeID   = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
)

// findRefs: the repository is there, but for a branch, a tag or a stash.
func (l *lostFiles) findRefs(torn map[string]bool) {
	for _, repo := range util.SortedKeys(l.gitRepos) {
		at := l.place(repo)
		place := at[0] + "/" + at[1]
		if l.inRepos[repo+"/objects"] == "" || torn[repo] || !isRepo(place) {
			continue
		}
		files := map[string]string{}
		for name, state := range l.repos {
			if rel, is := strings.CutPrefix(name, repo+"/"); is && (rel != "packed-refs" || l.there(name)) { // else that file brings them back
				files["/"+rel] = l.k.have[[2]string{name, state}]
			}
		}
		was, is := refsIn(files), refsAt(place)
		for _, ref := range util.SortedKeys(was) {
			one := was[ref]
			if leadsTo(place, ref, one.id, is) != 0 || one.text != "" && l.popped(place, one.id) {
				continue
			}
			one.repo = repo
			l.refs = append(l.refs, one)
			name, what := repo+"/"+ref, "gone"
			if one.text != "" {
				name, what = repo+"/refs/stash", "changed"
			} else if is[ref].id != "" {
				what = "changed"
			}
			l.now.Beside = append(l.now.Beside, ProjectName(name)+" ("+what+")")
		}
	}
}

// refsIn reads the branches, tags and stashes from the files that hold them: their names in the repository, and where they are.
func refsIn(files map[string]string) map[string]lostRef {
	found := map[string]lostRef{}
	for _, one := range packedRef.FindAllStringSubmatch(smallText(files["/packed-refs"]), -1) {
		found[one[2]] = lostRef{ref: one[2], id: one[1]}
	}
	for name, path := range files { // a file of its own counts more
		if strings.HasPrefix(name, "/refs/heads/") || strings.HasPrefix(name, "/refs/tags/") {
			if id := strings.TrimSpace(smallText(path)); wholeID.MatchString(id) {
				found[name[1:]] = lostRef{ref: name[1:], id: id}
			}
		}
	}
	for i, one := range stashLine.FindAllStringSubmatch(smallText(files["/logs/refs/stash"]), -1) { // the oldest first
		ref := fmt.Sprintf("refs/stash-%05d-%s", i, one[1][:12])
		found[ref] = lostRef{ref: ref, id: one[1], text: cmp.Or(one[2], "stash")}
	}
	return found
}

func refsAt(repo string) map[string]lostRef {
	files := map[string]string{"/packed-refs": repo + "/packed-refs", "/logs/refs/stash": repo + "/logs/refs/stash"}
	for _, part := range []string{"heads", "tags"} {
		_ = filepath.WalkDir(repo+"/refs/"+part, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files[path[len(repo):]] = path
			}
			return nil
		})
	}
	return refsIn(files)
}

// leadsTo: 1 when something leads to the commit now, 0 for nothing, -1 when git does not know the commit. While the branch is
// there, its own log does, too: that is how an amend or a rebase leaves the old one.
func leadsTo(repo, ref, id string, is map[string]lostRef) int {
	for _, one := range is {
		if one.id == id {
			return 1
		}
	}
	args := []string{"--git-dir=.", "--work-tree=.", "rev-list", "-1", id, "--not", "--all"}
	if is[ref].id != "" {
		args = append(args, "--reflog")
	}
	said, problem := askGit(repo, time.Now().Add(20*time.Second), "", args...)
	if problem != "" {
		return -1
	} else if strings.TrimSpace(said) != "" {
		return 0
	}
	return 1
}

// keepCommits makes a repository in tmp of what was kept of the objects of this one's, for git can clean the commits up before
// the person looks, and gives its name.
func (l *lostFiles) keepCommits(tmp string, one lostRef) string {
	var repos []string
	for _, other := range l.refs {
		repos = append(repos, other.repo)
	}
	name := fmt.Sprintf("commits-%d", slices.Index(slices.Compact(slices.Sorted(slices.Values(repos))), one.repo))
	own := tmp + "/" + name
	if !isDir(own) {
		for path, state := range l.repos {
			rel, is := strings.CutPrefix(path, one.repo+"/")
			copied := l.k.have[[2]string{path, state}]
			if !is || !strings.HasPrefix(rel, "objects/") && rel != "shallow" || !lexistsThere(copied) {
				continue
			}
			if os.MkdirAll(filepath.Dir(own+"/"+rel), 0o755) == nil && os.Link(copied, own+"/"+rel) != nil {
				_ = copyKept(copied, own+"/"+rel)
			}
		}
		if !isDir(own + "/objects") {
			return name // it was too large
		}
		_ = os.WriteFile(own+"/HEAD", []byte("ref: refs/heads/none\n"), 0o644)
	}
	_ = os.MkdirAll(own+"/refs/kept", 0o755)
	_ = os.WriteFile(own+"/refs/kept/"+one.id, []byte(one.id+"\n"), 0o644)
	return name
}

// popped: each file of the stash stands in the project as it was stashed, or was written since: `git stash pop` did that. The
// third parent has the files that git did not know.
func (l *lostFiles) popped(repo, id string) bool {
	count := 0
	for _, of := range [][]string{{id + "^1", id}, {"--root", "--no-commit-id", id + "^3"}} {
		args := append([]string{"--git-dir=.", "--work-tree=.", "diff-tree", "-r", "-z", "--no-renames"}, of...)
		said, _ := askGit(repo, time.Now().Add(20*time.Second), "", args...)
		parts := strings.Split(said, "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			head, path := strings.Split(parts[i], " "), filepath.Dir(repo)+"/"+parts[i+1]
			if count++; len(head) < 5 {
				return false
			}
			st, err := os.Lstat(path)
			if err == nil && fileState(st) != l.before.marks[strings.TrimPrefix(path, l.before.Folder+"/")] {
				continue
			}
			data, err := os.ReadFile(path)
			if text, linked := os.Readlink(path); linked == nil {
				data, err = []byte(text), nil
			}
			if gone := strings.Trim(head[3], "0") == ""; gone != (err != nil) {
				return false
			} else if gone {
				continue
			}
			data = append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...)
			sum := fmt.Sprintf("%x", sha1.Sum(data))
			if len(head[3]) == 64 {
				sum = fmt.Sprintf("%x", sha256.Sum256(data))
			}
			if sum != head[3] {
				return false
			}
		}
	}
	return count > 0
}

// bringsRef is the command that names the commit again, "" when there is none. A name that is taken now, or that a screen cannot
// show, gets another form.
func (u keptUnit) bringsRef() string {
	git := "git --git-dir=" + util.ShellQuote(u.repo)
	if filepath.Base(u.repo) == ".git" {
		git = "git -C " + util.ShellQuote(filepath.Dir(u.repo))
	}
	there, short := refsAt(u.repo), u.kept[:7]
	if leadsTo(u.repo, u.ref, u.kept, there) < 0 { // git cleaned it up since
		if !isDir(u.own) {
			return ""
		}
		git += " fetch --no-tags " + util.ShellQuote(u.own) + " refs/kept/" + u.kept + " && " + git
	}
	if u.text != "" {
		return git + " stash store -m " + util.ShellQuote(ProjectName(u.text)) + " " + u.kept
	}
	parts := strings.SplitN(u.ref, "/", 3)
	kind, name := parts[1], parts[2]
	if ProjectName(name) != name {
		name = "unnamed-" + short
	}
	for ref := range there {
		if whole := "refs/" + kind + "/" + name + "/"; strings.HasPrefix(ref+"/", whole) || strings.HasPrefix(whole, ref+"/") {
			name = strings.ReplaceAll(name, "/", "-") + "-before-" + short
			break
		}
	}
	switch {
	case name[0] == '-': // git would take it for an option; '': only when there is none
		return git + " update-ref " + util.ShellQuote("refs/"+kind+"/"+name) + " " + u.kept + " ''"
	case kind == "tags":
		return git + " tag " + util.ShellQuote(name) + " " + u.kept
	}
	return git + " branch " + util.ShellQuote(name) + " " + u.kept
}
