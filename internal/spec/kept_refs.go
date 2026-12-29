package spec

import (
	"cmp"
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
// top: the folder of the repository's files. told: when ajx saw that a stash is gone, zero while it looks.
type lostRef struct {
	repo, ref, id, text, top string
	told                     time.Time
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
		was, is, top := refsIn(files), refsAt(place), topOf(place)
		for ref, one := range was {
			one.top = top
			was[ref] = one
		}
		maps.Copy(was, l.before.refs[repo])
		for _, one := range l.staged(repo, place, files, was) {
			_, path, _ := strings.Cut(one.text, "\n")
			one.repo = repo
			l.refs, l.now.Beside = append(l.refs, one), append(l.now.Beside, ProjectName(path)+", as it was staged (gone)")
		}
		maps.DeleteFunc(was, func(ref string, _ lostRef) bool { return isStaged(ref) })
		loose := looseRefs(place, slices.Collect(maps.Values(was)))
		for _, ref := range util.SortedKeys(was) {
			one := was[ref]
			state := loose[[2]string{ref, one.id}]
			if state == "" || state == "gone" && (repo[0] != '/' || is[ref].id != "") { // gone from a repository in the project: Lacks says it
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

// topOf is the folder of the files of a repository, or of the entry of a worktree.
func topOf(place string) string {
	if gitdir := place + "/gitdir"; lexistsThere(gitdir) {
		return filepath.Dir(worktreeOf(gitdir, place))
	} else if filepath.Base(place) != ".git" {
		said, _ := askNow(place, "--git-dir=.", "rev-parse", "--show-toplevel")
		return strings.TrimSpace(said)
	}
	return filepath.Dir(place)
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

// askedRefs are the same from git itself, and the commit that a branch or a tag leads to, or that a stash was made on.
func askedRefs(repo string) (refs map[string]lostRef, commits map[string]string) {
	refs, commits = map[string]lostRef{}, map[string]string{}
	said, _ := askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=%(objectname) %(*objectname) %(refname)", "refs/heads", "refs/tags")
	for _, line := range strings.Split(strings.TrimSpace(said), "\n") {
		if one := strings.SplitN(line, " ", 3); len(one) == 3 {
			refs[one[2]], commits[one[2]] = lostRef{ref: one[2], id: one[0]}, cmp.Or(one[1], one[0])
		}
	}
	said, _ = askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "reflog", "show", "--format=%H %P\t%gs", "refs/stash", "--")
	lines := strings.Split(strings.TrimSpace(said), "\n")
	slices.Reverse(lines) // the oldest first
	for i, line := range lines {
		first, text, _ := strings.Cut(line, "\t")
		if of := strings.Split(first+" ", " "); wholeID.MatchString(of[0]) {
			id := of[0]
			ref := fmt.Sprintf("refs/stash-%05d-%s", i, id[:12])
			refs[ref], commits[ref] = lostRef{ref: ref, id: id, text: cmp.Or(text, "stash")}, of[1]
		}
	}
	return refs, commits
}

// refsOfFolder are, by repository, the branches, tags and stashes that were made or checked out in the folder, for `git worktree`
// lets many people and programs work on one repository at once. gitdirs: the folder that git has for the files in a folder, and that one.
func refsOfFolder(gitdirs map[string]string) map[string]map[string]lostRef {
	found := map[string]map[string]lostRef{}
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
		for _, at := range []string{repo, gitdir} { // a worktree has an index of its own
			if found[at] == nil {
				found[at] = map[string]lostRef{}
			}
		}
		maps.Copy(found[gitdir], stagedIn(gitdirs[gitdir], "", "", int64(len(smallText(gitdir+"/logs/HEAD")))))
		refs, commits := askedRefs(repo)
		for ref, one := range refs {
			on, _, _ := strings.Cut(one.text, ": ")
			on = strings.TrimPrefix(strings.TrimPrefix(on, "WIP on "), "On ")
			own := ids[commits[ref]] || names[strings.TrimPrefix(ref, "refs/heads/")]
			if one.text != "" {
				own = names[on] || on == "(no branch)" && ids[commits[ref]]
			}
			if _, there := found[repo][ref]; own && !there {
				one.top = gitdirs[gitdir]
				found[repo][ref] = one
			}
		}
	}
	return found
}

// looseRefs are those of the refs that nothing leads to now, by ref and commit: "loose", or "gone" when git does not know the commit.
// While a branch is there, its own log leads to them, too: that is how an amend or a rebase leaves the old one. The log of HEAD does
// not count: it goes on when a branch is deleted and made anew. A stash is not among them while what it changed stands in a commit, or in
// files that were all written after ajx told of it: the person popped it. takesOut knows of the copies that would take it out again.
func looseRefs(repo string, refs []lostRef) map[[2]string]string {
	is, there := refsAt(repo), map[string]bool{}
	for _, one := range is {
		there[one.id] = true
	}
	said := map[[2]string]string{}
	refs = slices.DeleteFunc(slices.Clone(refs), func(one lostRef) bool { return there[one.id] })
	if len(refs) == 0 {
		return said
	}
	ids := ""
	for _, one := range refs {
		ids += one.id + "^{commit}\n"
	}
	ask := func(given string, args ...string) (string, string) {
		return askGit(repo, time.Now().Add(20*time.Second), given, append([]string{"--git-dir=.", "--work-tree=."}, args...)...)
	}
	out, _ := ask(ids, "cat-file", "--batch-check=%(objectname)")
	lines := append(strings.Split(out, "\n"), make([]string, len(refs))...)
	commit := map[[2]string]string{}
	for i, one := range refs {
		if key := [2]string{one.ref, one.id}; wholeID.MatchString(lines[i]) {
			commit[key] = lines[i]
		} else {
			said[key] = "gone"
		}
	}
	given := ""
	for _, id := range commit {
		given += id + "\n"
	}
	if given == "" {
		return said
	}
	out, problem := ask(given, "rev-list", "--stdin", "--not", "--all")
	loose := map[string]bool{}
	for _, id := range strings.Split(out, "\n") {
		loose[id] = true
	}
	until := time.Now().Add(20 * time.Second) // for all of the stashes
	for _, one := range refs {
		key := [2]string{one.ref, one.id}
		if id := commit[key]; id == "" || problem == "" && !loose[id] || is[one.ref].id != "" && (inOwnLog(repo, one.ref, one.id) || strings.HasPrefix(one.ref, "refs/tags/") && inBranchLog(repo, id, is)) {
			continue
		} else if one.text == "" || !stands(repo, lostRef{id: one.id}, until) && (one.told.IsZero() || !stands(repo, one, until)) {
			said[key] = "loose"
		}
	}
	return said
}

// inOwnLog: a branch that is made anew begins a new log. Without a log nobody can tell that from an amend; a tag has none.
func inOwnLog(repo, ref, id string) bool {
	if isDir(repo + "/reftable") {
		said, _ := askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "reflog", "show", "--format=%H", ref, "--")
		return strings.Contains(said, id)
	}
	log := repo + "/logs/" + ref
	return strings.Contains(smallText(log), id) || strings.HasPrefix(ref, "refs/heads/") && !lexistsThere(log)
}

// inBranchLog: a tag was moved along after an amend or a rebase, and the log of that branch leads to the old commit.
func inBranchLog(repo, id string, is map[string]lostRef) bool {
	for ref := range is {
		if strings.HasPrefix(ref, "refs/heads/") && (isDir(repo+"/reftable") || lexistsThere(repo+"/logs/"+ref)) && inOwnLog(repo, ref, id) {
			return true
		}
	}
	return false
}

const few = int64(200 << 20) // bytes of commits, for a disk without links to them

// keepCommits makes a repository in tmp with the same objects, for git can clean these commits up before the person looks, and
// gives its name. Links cost nothing; on another disk they are copied when they are few.
func (l *lostFiles) keepCommits(tmp, repo string) string {
	var repos []string
	for _, other := range l.refs {
		repos = append(repos, other.repo)
	}
	name := fmt.Sprintf("commits-%d", slices.Index(slices.Compact(slices.Sorted(slices.Values(repos))), repo))
	own, at := tmp+"/"+name, l.place(repo)
	if isDir(own) {
		return name
	}
	files := map[string]string{}
	if l.gitRepos[repo] { // what was kept of it
		for path, state := range l.repos {
			if rel, is := strings.CutPrefix(path, repo+"/"); is && (strings.HasPrefix(rel, "objects/") || rel == "shallow") {
				files[rel] = l.k.have[[2]string{path, state}]
			}
		}
	} else {
		place := gitCommon(at[0] + "/" + at[1])
		files["shallow"] = place + "/shallow"
		_ = filepath.WalkDir(place+"/objects", func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files[path[len(place)+1:]] = path
			}
			return nil
		})
	}
	_ = os.MkdirAll(own+"/refs/kept", 0o700)
	copied := int64(0)
	for rel, path := range files {
		st, err := os.Lstat(path)
		if err != nil || st.IsDir() {
			continue
		}
		if err = os.MkdirAll(filepath.Dir(own+"/"+rel), 0o700); err == nil && os.Link(path, own+"/"+rel) != nil {
			if copied += st.Size(); copied > few {
				return name
			}
			err = copyKept(path, own+"/"+rel)
		}
		if err != nil {
			return name
		}
	}
	for _, one := range l.refs {
		if one.repo == repo {
			_ = os.WriteFile(own+"/refs/kept/"+one.id, []byte(one.id+"\n"), 0o600)
		}
	}
	_ = os.WriteFile(own+"/HEAD", []byte("ref: refs/heads/none\n"), 0o600) // last: only now it counts
	return name
}

// stands: what the stash changed stands in a commit that a branch or a tag leads to, or, with top, in the project now, as after `git
// stash pop`, in files that were all written after told. That a file has more in it says nothing. The second parent has the staged part, which only `git stash pop --index` stages again,
// and the third the files that git did not know.
func stands(repo string, one lostRef, until time.Time) bool {
	top, id := one.top, one.id
	ask := func(args ...string) string {
		said, _ := askGit(repo, until, "", append([]string{"--git-dir=.", "--work-tree=."}, args...)...)
		return said
	}
	count, held, working := 0, "", map[string]bool{}
	for part, of := range [][]string{{id + "^1", id}, {id + "^1", id + "^2"}, {"--root", "--no-commit-id", id + "^3"}} {
		parts := strings.Split(ask(append([]string{"diff-tree", "-r", "-z", "--no-renames"}, of...)...), "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			head, name := strings.Split(parts[i], " "), parts[i+1]
			path := top + "/" + name
			if count++; len(head) < 5 {
				return false
			} else if head[1] == "160000" || part == 1 && (working[name+head[3]] || strings.Trim(head[3], "0") == "") { // a submodule: a pop leaves its files alone; staged: only what the first part has not
				continue
			}
			working[name+head[3]] = true
			st, _ := os.Stat(path)
			data, err := os.ReadFile(path)
			if text, linked := os.Readlink(path); linked == nil {
				data, err = []byte(text), nil
			}
			own, gone := os.Lstat(path)
			if gone != nil { // the folder tells when
				own, gone = os.Lstat(filepath.Dir(path))
			}
			if top == "" {
				data, err = nil, fs.ErrNotExist
			} else if gone == nil && !own.ModTime().After(one.told) {
				return false
			}
			if strings.Trim(head[3], "0") == "" { // the stash deleted it
				if (err == nil || top == "") && ask("log", "-1", "--format=%H", "--all", "--not", id+"^1", "--full-history", "--no-renames", "--diff-filter=D", "--", ":(top,literal)"+name) == "" {
					return false
				}
				continue
			}
			if err == nil && blobID(data, head[3]) == head[3] {
				continue
			}
			if held == "" {
				held = "\n" + ask("rev-list", "--objects", "--all", "--not", id+"^1")
			}
			if strings.Contains(held, "\n"+head[3]) {
				continue
			}
			base, stash := ask("cat-file", "blob", head[2]), ask("cat-file", "blob", head[3])
			there := err == nil && (bringsNothing(base, stash, string(data)) || head[2] == head[3] && st != nil && (st.Mode()&0o100 != 0) == (head[1] == "100755")) // chmod alone
			if top != "" && !there && head[2] != head[3] {
				index, problem := askGit(top, until, "", "cat-file", "blob", ":"+name)
				there = problem == "" && (index == stash || bringsNothing(base, stash, index))
			}
			for tries, rest := 0, held; !there && tries < 20; tries++ { // the file as it was in the newest commits
				at := strings.Index(rest, " "+name+"\n")
				if at < 0 {
					break
				}
				there = bringsNothing(base, stash, ask("cat-file", "blob", rest[strings.LastIndex(rest[:at], "\n")+1:at]))
				rest = rest[at+len(name)+1:]
			}
			if !there {
				return false
			}
		}
	}
	return count > 0 && time.Now().Before(until) // else an answer can be missing
}

// stashTops are the folders that the files of a stash can stand in: all worktrees of a repository share its stashes.
func (u keptUnit) stashTops() []string {
	tops := []string{u.files}
	entries, _ := os.ReadDir(u.repo + "/worktrees")
	for _, e := range entries {
		entry := u.repo + "/worktrees/" + e.Name()
		tops = append(tops, filepath.Dir(worktreeOf(entry+"/gitdir", entry)))
	}
	return tops
}

// stashFiles are the places of the files of a stash.
func (u keptUnit) stashFiles() (places []string) {
	tops := u.stashTops()
	for _, repo := range []string{u.own, u.repo} {
		for _, of := range [][]string{{u.kept + "^1", u.kept}, {u.kept + "^1", u.kept + "^2"}, {"--root", "--no-commit-id", u.kept + "^3"}} {
			said, _ := askGit(repo, time.Now().Add(20*time.Second), "", append([]string{"--git-dir=.", "--work-tree=.", "diff-tree", "-r", "-z", "--no-renames", "--name-only"}, of...)...)
			for _, name := range strings.Split(strings.TrimSuffix(said, "\x00"), "\x00") {
				for _, top := range tops {
					if name != "" {
						places = append(places, top+"/"+name)
					}
				}
			}
		}
		if len(places) > 0 {
			break
		}
	}
	return places
}

var hasWord = regexp.MustCompile(`\w|[^\x00-\x7f]`)

// bringsNothing: each line that the stash brought to a file is in it now, and each that it took away is away. Lines that stand in the
// file more than once, brackets and empty lines come and go with other work, so they count only when nothing else tells. Of a stash
// that only took lines away, one that it left must be there: else the file is another one. Or the stash has only the name of a large
// file that git keeps beside its own.
func bringsNothing(base, stash, now string) bool {
	lines := func(text string) map[string]int {
		count := map[string]int{}
		for line := range strings.Lines(text) {
			count[strings.TrimRight(line, "\r\n")]++
		}
		return count
	}
	telling := func(one, other map[string]int) (found []string, best int) { // of the lines that one has more of, those that tell most
		for line, count := range one {
			tells := 1
			if hasWord.MatchString(line) {
				tells = 2
				if other[line] == 0 {
					tells = 3
				}
			}
			if count <= other[line] || tells < best {
				continue
			} else if tells > best {
				found, best = nil, tells
			}
			found = append(found, line)
		}
		return found, best
	}
	was, has, is := lines(base), lines(stash), lines(now)
	more, brought := telling(has, was)
	less, took := telling(was, has)
	if brought > 1 || took < 2 {
		if slices.ContainsFunc(more, func(line string) bool { return is[line] < has[line] }) {
			return strings.Contains(stash, fmt.Sprintf("oid sha256:%x\n", sha256.Sum256([]byte(now))))
		}
	}
	if took > 1 || brought < 2 {
		if slices.ContainsFunc(less, func(line string) bool { return is[line] > has[line] }) {
			return false
		}
	}
	if brought > 0 || len(has) == 0 {
		return true
	}
	if took == 0 { // it only moved lines: they stand in its order
		inOrder := func(text string) bool {
			order := strings.Split(strings.TrimSpace(stash), "\n")
			for line := range strings.Lines(text) {
				if len(order) > 0 && strings.TrimSpace(line) == strings.TrimSpace(order[0]) {
					order = order[1:]
				}
			}
			return len(order) == 0
		}
		return inOrder(now) && !inOrder(base)
	}
	for line := range has {
		if is[line] > 0 && hasWord.MatchString(line) {
			return true
		}
	}
	return false
}

// hasStaged: the stash has a staged part of its own, which a plain `git stash pop` drops.
func (u keptUnit) hasStaged() bool {
	for _, repo := range []string{u.repo, u.own} {
		if said, problem := askGit(repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "rev-parse", u.kept+"^{tree}", u.kept+"^2^{tree}", u.kept+"^1^{tree}"); problem == "" {
			trees := strings.Fields(said)
			return len(trees) == 3 && trees[1] != trees[0] && trees[1] != trees[2]
		}
	}
	return false
}

// git begins a command for the repository. The folder of its files can be moved or gone when it is typed.
func (u keptUnit) git() string {
	if filepath.Base(u.repo) == ".git" {
		return "git -C " + util.ShellQuote(filepath.Dir(u.repo))
	}
	git := "git --git-dir=" + util.ShellQuote(u.repo)
	if u.text != "" {
		git += " --work-tree=." // a stash asks for one, and that of a submodule can be gone
	}
	return git
}

// bringsRef is the command that names the commit again, "" when there is none. A name that is taken now, or that a screen cannot
// show, gets another form.
func (u keptUnit) bringsRef(there map[string]lostRef) string {
	git, short := u.git(), u.kept[:7]
	if _, problem := askGit(u.repo, time.Now().Add(20*time.Second), "", "--git-dir=.", "--work-tree=.", "cat-file", "-e", u.kept); problem != "" { // git cleaned it up since
		if _, problem = askGit(u.own, time.Now().Add(20*time.Second), "", "--git-dir=.", "cat-file", "-e", u.kept); problem != "" {
			return ""
		}
		git += " fetch --no-tags " + util.ShellQuote(u.own) + " refs/kept/" + u.kept + " && " + git
	}
	if isStaged(u.ref) {
		return git + " -c tag.gpgSign=false tag " + stagedTag(u.kept) + " " + u.kept // to sign it git would ask for a message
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
		return git + " -c tag.gpgSign=false tag " + util.ShellQuote(name) + " " + u.kept
	}
	return git + " branch " + util.ShellQuote(name) + " " + u.kept
}
