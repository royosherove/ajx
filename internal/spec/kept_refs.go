package spec

import (
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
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

// seenRefs are those of a repository when ajx looked first, where its files do not tell them later. top: the folder of its files.
type seenRefs struct {
	top  string
	refs map[string]lostRef
}

var (
	packedRef = regexp.MustCompile(`(?m)^([0-9a-f]{40,64}) (refs/(?:heads|tags)/[^\n]+)$`)
	cameFrom  = regexp.MustCompile(`(?m)^\w+ checkout: moving from (\S+) to (\S+)$`)
	stashLine = regexp.MustCompile(`(?m)^[0-9a-f]+ ([0-9a-f]{40,64}) [^\t\n]*\t?(.*)$`)
	wholeID   = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
)

// findRefs: the repository is there, but for a branch, a tag or a stash.
func (l *lostFiles) findRefs(torn map[string]bool) {
	repos := maps.Clone(l.gitRepos)
	for repo := range l.before.refs {
		repos[repo] = true
	}
	for _, repo := range util.SortedKeys(repos) {
		at := l.place(repo)
		place := at[0] + "/" + at[1]
		if torn[repo] || !isRepo(place) || l.gitRepos[repo] && l.inRepos[repo+"/objects"] == "" {
			continue
		}
		files := map[string]string{}
		for name, state := range l.repos {
			if rel, is := strings.CutPrefix(name, repo+"/"); is && (rel != "packed-refs" || l.there(name)) { // else that file brings them back
				files["/"+rel] = l.k.have[[2]string{name, state}]
			}
		}
		was, is, top := refsIn(files), refsAt(place), filepath.Dir(place)
		if seen, more := l.before.refs[repo]; more {
			top = seen.top
			maps.Copy(was, seen.refs)
		}
		for _, ref := range util.SortedKeys(was) {
			one := was[ref]
			if leadsTo(place, ref, one.id, is) != 0 || one.text != "" && l.popped(place, top, one.id) {
				continue
			}
			one.repo = repo
			if l.refs = append(l.refs, one); repo[0] == '/' {
				continue
			}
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
	if isDir(repo + "/reftable") {
		refs, _ := askedRefs(repo)
		return refs
	}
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

// askedRefs are the same from git itself, and the commit that each leads to.
func askedRefs(repo string) (refs map[string]lostRef, commits map[string]string) {
	refs, commits = map[string]lostRef{}, map[string]string{}
	said, _ := askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=%(objectname) %(*objectname) %(refname)", "refs/heads", "refs/tags")
	for _, line := range strings.Split(strings.TrimSpace(said), "\n") {
		if one := strings.SplitN(line, " ", 3); len(one) == 3 {
			refs[one[2]], commits[one[2]] = lostRef{ref: one[2], id: one[0]}, cmp.Or(one[1], one[0])
		}
	}
	said, _ = askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "reflog", "show", "--format=%H %gs", "refs/stash", "--")
	lines := strings.Split(strings.TrimSpace(said), "\n")
	slices.Reverse(lines) // the oldest first
	for i, line := range lines {
		if id, text, _ := strings.Cut(line, " "); wholeID.MatchString(id) {
			ref := fmt.Sprintf("refs/stash-%05d-%s", i, id[:12])
			refs[ref], commits[ref] = lostRef{ref: ref, id: id, text: cmp.Or(text, "stash")}, id
		}
	}
	return refs, commits
}

// refsOfFolder are, by repository, the branches, tags and stashes that were made or checked out in the folder, for `git worktree`
// lets many people and programs work on one repository at once. gitdirs: the folder that git has for the files in a folder, and that one.
func refsOfFolder(gitdirs map[string]string) map[string]seenRefs {
	found := map[string]seenRefs{}
	for _, gitdir := range util.SortedKeys(gitdirs) {
		repo := Resolve(gitCommon(gitdir))
		said, _ := askGit(gitdir, time.Now().Add(20*time.Second), "", "--git-dir="+gitdir, "--work-tree=.", "reflog", "show", "--format=%H %gs", "HEAD", "--")
		ids, names := map[string]bool{}, map[string]bool{strings.TrimPrefix(strings.TrimSpace(smallText(gitdir+"/HEAD")), "ref: refs/heads/"): true}
		for _, line := range strings.Split(said, "\n") {
			id, _, _ := strings.Cut(line, " ")
			ids[id] = true
		}
		for _, one := range cameFrom.FindAllStringSubmatch(said, -1) {
			names[one[1]], names[one[2]] = true, true
		}
		seen, more := found[repo]
		if !more {
			seen = seenRefs{gitdirs[gitdir], map[string]lostRef{}}
		}
		refs, commits := askedRefs(repo)
		for ref, one := range refs {
			first, _, _ := strings.Cut(one.text, ":") // WIP on NAME, On NAME
			if one.text != "" && names[first[strings.LastIndex(first, "n ")+1:]] || one.text == "" && (ids[commits[ref]] || names[strings.TrimPrefix(ref, "refs/heads/")]) {
				seen.refs[ref] = one
			}
		}
		found[repo] = seen
	}
	return found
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

// keepCommits packs what nothing leads to any more, for git can clean it up before the person looks, and gives the name of the
// folder in tmp. The person's repository is only read.
func (l *lostFiles) keepCommits(tmp string, one lostRef) string {
	var repos []string
	ids := ""
	for _, other := range l.refs {
		repos = append(repos, other.repo)
		if other.repo == one.repo {
			ids += other.id + "\n"
		}
	}
	name := fmt.Sprintf("commits-%d", slices.Index(slices.Compact(slices.Sorted(slices.Values(repos))), one.repo))
	if os.Mkdir(tmp+"/"+name, 0o700) == nil {
		at := l.place(one.repo)
		there, _ := askGit(at[0]+"/"+at[1], time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=^%(objectname)")
		_, _ = askGit(at[0]+"/"+at[1], time.Now().Add(20*time.Second), ids+there, "--git-dir=.", "--work-tree=.", "pack-objects", "-q", "--revs", tmp+"/"+name+"/pack")
	}
	return name
}

// popped: each file of the stash stands in the project as it was stashed, or was written since: `git stash pop` did that. The
// third parent has the files that git did not know.
func (l *lostFiles) popped(repo, top, id string) bool {
	count := 0
	for _, of := range [][]string{{id + "^1", id}, {"--root", "--no-commit-id", id + "^3"}} {
		args := append([]string{"--git-dir=.", "--work-tree=.", "diff-tree", "-r", "-z", "--no-renames"}, of...)
		said, _ := askGit(repo, time.Now().Add(20*time.Second), "", args...)
		parts := strings.Split(said, "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			head, path := strings.Split(parts[i], " "), top+"/"+parts[i+1]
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
		pack := ""
		if entries, err := os.ReadDir(u.own); err == nil {
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".pack") {
					pack = u.own + "/" + e.Name()
				}
			}
		}
		if pack == "" {
			return ""
		}
		git += " unpack-objects -q < " + util.ShellQuote(pack) + " && " + git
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
