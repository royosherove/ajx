package spec

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The workspace has a copy at the place of each link that leads out of the
// project. Two links to one place are two copies there: what is changed through
// one is not seen through the other. ajx says so before a worker starts, and at
// the checks when the copies differ. The Python CLI does the same (outside_links.py).

type outsideLink struct{ name, path, real string }

type outsideLinks struct {
	fixture string
	leave   func(string) bool
	found   []outsideLink // each has a copy of a place outside
	repos   []outsideLink // the folders with a repository that the workspace has a copy of
	others  []outsideLink // and those with one of jj or Mercurial
	open    map[string]bool
}

var (
	envPython   = regexp.MustCompile(`(?:^|/)(?:bin|Scripts)/python[0-9.]*$`)
	linkInGit   = regexp.MustCompile(`(?s)^120000 (?:blob )?([0-9a-f]+)[^\t]*\t(.+)$`) // of ls-files and ls-tree
	envPrograms = regexp.MustCompile(`^(?:bin|Scripts|include)$`)                      // of a Python environment: links to its Python
	moreCaches  = regexp.MustCompile(`(?:^|/)(?:\.vite|\.parcel-cache|\.coverage)$`)
	gitHook     = regexp.MustCompile(`^GIT_(?:DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)=`)
)

const linksNamed = 3 // so many are named, the rest is counted

func linksOut(sp M) *outsideLinks {
	l := &outsideLinks{open: map[string]bool{}}
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" {
		l.fixture, l.leave = Resolve(fixture), FixtureLeavesOut(sp)
		l.look(l.fixture, "", "")
	}
	return l
}

// look walks dir as the copy does. linked: the folder outside that a link on the way here leads to.
func (l *outsideLinks) look(dir, rel, linked string) {
	real := Resolve(dir)
	if l.open[real] {
		return
	}
	l.open[real] = true
	defer delete(l.open, real)
	entries, _ := os.ReadDir(dir) // the copy reports what it cannot read
	env := isVenv(dir)
	for _, e := range entries {
		link := outsideLink{filepath.Join(rel, e.Name()), filepath.Join(dir, e.Name()), ""}
		if e.Name() == ".git" && !l.leave(link.path) {
			l.repos = append(l.repos, outsideLink{rel, dir, ""})
		}
		if (e.Name() == ".jj" || e.Name() == ".hg") && isDir(link.path) {
			l.others = append(l.others, outsideLink{rel, dir, e.Name()})
		}
		if e.Name() == ".git" || env && envPrograms.MatchString(e.Name()) || l.leave(link.path) {
			continue
		} else if e.IsDir() {
			l.look(link.path, link.name, linked)
			continue
		}
		st, err := os.Stat(link.path)
		if e.Type()&os.ModeSymlink == 0 || err != nil || !st.IsDir() && !st.Mode().IsRegular() {
			continue
		}
		link.real = Resolve(link.path)
		step, _ := os.Readlink(link.path)
		if !filepath.IsAbs(step) {
			step = filepath.Join(real, step)
		}
		if l.stays(link, step, linked, st) {
			continue
		}
		l.found = append(l.found, link)
		if st.IsDir() {
			l.look(link.path, link.name, link.real)
		}
	}
}

// stays: the workspace has a link there too (ownCopy.relink), by which it reaches a copy that has another place.
func (l *outsideLinks) stays(link outsideLink, step, linked string, st os.FileInfo) bool {
	if inside(link.real, l.fixture) || linked != "" && inside(link.real, linked) {
		return true
	}
	for _, target := range []string{filepath.Join(Resolve(filepath.Dir(step)), filepath.Base(step)), step} {
		if there, err := os.Stat(target); err == nil && os.SameFile(st, there) && !isVenv(link.path) &&
			(inside(target, l.fixture) || linked != "" && inside(target, linked)) {
			return true
		}
	}
	return false
}

// together are the links that lead to one place, or into it, the outermost first.
func (l *outsideLinks) together() (out [][]outsideLink) {
	sort.SliceStable(l.found, func(i, j int) bool {
		a, b := l.found[i], l.found[j]
		return len(a.real) < len(b.real) || len(a.real) == len(b.real) && a.name < b.name
	})
	groups := map[string][]outsideLink{}
	for _, link := range l.found {
		at := link.real
		for groups[at] == nil && at != filepath.Dir(at) {
			at = filepath.Dir(at)
		}
		if groups[at] == nil {
			at = link.real
		}
		groups[at] = append(groups[at], link)
	}
	for _, g := range groups {
		if len(g) > 1 {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0].name < out[j][0].name })
	return out
}

// sameAs is where the first link of a group has what link leads to.
func sameAs(first, link outsideLink) string {
	below, _ := filepath.Rel(first.real, link.real)
	return filepath.Join(first.name, below)
}

func firstOf(items []string) []string {
	if more := len(items) - linksNamed; more > 0 {
		return append(slices.Clone(items[:linksNamed]), fmt.Sprintf("%d more", more))
	}
	return items
}

// OutsideLinkWarnings are for validate, doctor and a run before its worker starts.
func OutsideLinkWarnings(sp M) []string {
	l := linksOut(sp)
	var shared, tracked []string
	for _, g := range l.together() {
		names, cure := []string{}, " To have one, put that place in the project and let the links lead to it there."
		for _, link := range g {
			names = append(names, link.name)
			if st, err := os.Stat(link.path); isVenv(link.path) || err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				cure = "" // a link to a Python environment is a copy in any case, and a program can need what lies beside it
			}
		}
		shared = append(shared, fmt.Sprintf("starting files: links lead to one place outside your project (%s): %s. Each gets its own copy in the workspace: what is changed through one is not seen through the other.%s",
			g[0].real, strings.Join(firstOf(names), ", "), cure))
	}
	var hooks []string
	way := "With `git config core.hooksPath .githooks` your project has a hooks folder of its own, and these hooks no longer run in it."
	unseen := map[string][]string{} // why: the repositories
	for _, repo := range l.repos {
		told := map[string]bool{}
		links, why := fullLinksInGit(repo.path)
		if why != "" {
			unseen[why] = append(unseen[why], repo.path)
		}
		gitdir := gitDirOf(repo.path)
		if place, origin := hooksPath(gitdir); place != "" && isDir(place) && !util.Contains(hooks, place) {
			if what, _ := (ownCopy{fixture: l.fixture}).hooksIn(place, gitdir); what == "" || origin == inShell {
				inIt, _ := os.ReadDir(place)
				if changeable(place) || slices.ContainsFunc(inIt, func(e os.DirEntry) bool { return changeable(filepath.Join(place, e.Name())) }) {
					if hooks = append(hooks, place); origin == inShell {
						way = "GIT_CONFIG_COUNT or GIT_CONFIG_PARAMETERS in your shell says so: without it the workspace has hooks of its own."
					}
				}
			}
		}
		for _, link := range links {
			if told[link.name] || !changeable(link.text) {
				continue
			}
			if at := filepath.Dir(filepath.Join(repo.path, link.name)); envPrograms.MatchString(filepath.Base(at)) && isVenv(filepath.Dir(at)) ||
				link.branch != "" && envPython.MatchString(link.name) {
				continue
			}
			told[link.name] = true
			here, _ := os.Readlink(filepath.Join(repo.path, link.name))
			name, when := filepath.Join(repo.name, link.name), "In the workspace it leads to a copy, but after `git reset --hard` or `git checkout .` in it"
			cure := "Make it a relative link and commit that, or take it out of git."
			if tag, ok := strings.CutPrefix(link.branch, "refs/tags/"); ok {
				when = "It is in the tag " + tag + ": after `git checkout` of that tag in the workspace"
				cure = "`git tag -d` takes the tag away."
			} else if stash, ok := strings.CutPrefix(link.branch, "refs/stash@"); ok {
				when = "It is in stash@" + stash + ": after `git stash pop stash@" + stash + "` in the workspace"
				cure = "`git stash drop stash@" + stash + "` takes that stash away; begin with the highest number, as the others move up."
			} else if link.branch != "" {
				when = "It is on the branch " + link.branch + ": after `git checkout` or `git merge` of that branch in the workspace"
			} else if here != link.text {
				when = "Your folder does not have it now, but after `git reset --hard` or `git checkout .` in the workspace"
			}
			tracked = append(tracked, util.AsksFirst(fmt.Sprintf("starting files: git tracks the link %s with a full path (%s). %s the link leads to your own files, "+
				"and the worker can change them. %s", name, link.text, when, cure)))
		}
	}
	var out []string
	for _, kind := range [][]string{shared, tracked} {
		if kind = firstOf(kind); len(kind) > linksNamed {
			kind[linksNamed] = "starting files: " + kind[linksNamed] + " of these links"
		}
		out = append(out, kind...)
	}
	for _, why := range []string{"owner", "time", "unread"} {
		if at := unseen[why]; len(at) > 0 {
			out = append(out, util.AsksFirst(fmt.Sprintf("starting files: ajx could not look for all links with a full path in the git repository %s: %s. "+
				"When the worker checks such a link out, it leads to your own files, and the worker can change them. %s", strings.Join(firstOf(at), ", "), unseenWhy[why][0], unseenWhy[why][1])))
		}
	}
	if len(hooks) > 0 {
		out = append(out, util.AsksFirst(fmt.Sprintf("starting files: git takes its hooks from %s (core.hooksPath), outside the workspace. A worker that installs or changes a hook writes there, "+
			"and it then runs for you too. %s", strings.Join(firstOf(hooks), ", "), way)))
	}
	return append(out, l.sharedRepositories(sp)...)
}

// The hooks that can refuse a commit, and how a script or a Python program asks for its real place.
// shortcut: a hook that asks in another way, or that starts a program which asks, is not seen; so is a single hook that is a link.
var (
	commitHook = regexp.MustCompile(`^(?:pre-commit|pre-merge-commit|prepare-commit-msg|commit-msg)$`)
	realPlace  = regexp.MustCompile(`\b(?:readlink|realpath)\b|\b(?:pwd|cd) -P\b|\.resolve\(`)
)

// hookNotes tell of a worktree whose main clone has its hooks folder as a link into the project's own files (.git/hooks -> ../.githooks).
// The workspace has a copy of that folder in .git/hooks. A link to its own .githooks would be no cure: the hooks would come and go
// with the branch, and what a tool installs would land among the tracked files.
func hookNotes(sp M) (out []string) {
	l := linksOut(sp)
	for _, repo := range l.repos {
		gitdir := gitDirOf(repo.path)
		if common := gitCommon(gitdir); isFile(filepath.Join(repo.path, ".git")) && gitdir != "" && common != gitdir && !inside(common, l.fixture) {
			link := filepath.Join(common, "hooks")
			text, err := os.Readlink(link)
			place := Resolve(link)
			what, rel := (ownCopy{fixture: l.fixture}).hooksIn(place, gitdir)
			if top := Resolve(repo.path); what == "fixture" {
				rel = strings.TrimPrefix(place, top)
			}
			if rel = strings.TrimPrefix(rel, "/"); err != nil || what != "checkout" && !inside(place, Resolve(repo.path)) || rel == "" || rel[0] == '-' {
				continue // the last: a shell takes the hook that git then starts for an option, so there is no way out to name
			}
			var asks []string
			hooks, _ := os.ReadDir(place)
			for _, e := range hooks {
				path := filepath.Join(place, e.Name())
				if commitHook.MatchString(e.Name()) && syscall.Access(path, 1) == nil && realPlace.MatchString(smallText(path)) {
					asks = append(asks, e.Name())
				}
			}
			if set, _ := askGit(repo.path, soon(), "", "config", "-z", "--get", "core.hooksPath"); set != "" || len(asks) == 0 {
				continue
			}
			git := "git "
			if repo.name != "" {
				git += "-C " + util.ShellQuote(repo.name) + " "
			}
			way, now := rel, ""
			if rel[0] == '~' { // else git takes it for a home folder
				way = "./" + rel
			}
			if !isDir(filepath.Join(repo.path, rel)) {
				now = ", as in your project now"
			}
			out = append(out, fmt.Sprintf("this git worktree shares the hooks of its main repository, and %s is a link to %s. The workspace has a copy of that folder "+
				"in .git/hooks. A hook that looks for its real place (%s) can miss its files there and refuse commits, so right work can read failed. To avoid that, type "+
				"`%sconfig core.hooksPath %s` in your project. That setting counts for the main repository and all its worktrees, for they share one git config: "+
				"each then runs the hooks of its own %s with its own files, and none where it has no such folder%s. Try a commit after it; `%sconfig --unset core.hooksPath` takes it back",
				link, text, strings.Join(asks, ", "), git, util.ShellQuote(way), rel, now, git))
		}
	}
	return out
}

// madeOwn: a [[setup]] that gives the workspace its own repository, or takes the copied way to the person's away.
var madeOwn = map[string]*regexp.Regexp{".jj": regexp.MustCompile(`\brm\s[^;&|\n]*\.jj(?:/repo)?/?(?:["'\s;&|]|$)`),
	".hg": regexp.MustCompile(`\bhg\s[^;&|\n]*\bunshare\b|\brm\s[^;&|\n]*\.hg/?(?:["'\s;&|]|$)`)}

// sharedRepositories are lines for a second jj workspace, a jj repository with its commits in a git repository elsewhere, and
// `hg share`: only the way to the person's repository is copied. ajx makes no copy of these itself.
func (l *outsideLinks) sharedRepositories(sp M) (out []string) {
	for _, at := range l.others {
		dir, own := filepath.Join(at.path, at.real), []string{l.fixture, Resolve(at.path)}
		// leads: where the text of file, seen from its folder, leads to; "" when a copy has that too, for it is in one of own. full: the worker gets there.
		leads := func(from, file string) (place string, full bool) {
			from = Resolve(from)
			text := strings.TrimSpace(smallText(filepath.Join(from, file)))
			if text == "" || strings.Contains(text, "\x00") {
				return "", false
			}
			full, place = filepath.IsAbs(text), resolveFrom(from, text)
			inOwn := !full && slices.ContainsFunc(own, func(dir string) bool { return inside(place, dir) })
			if isFile(place) { // the .git file of a worktree or submodule
				place = gitDirOf(filepath.Dir(place))
			}
			if inOwn || !isDir(place) {
				return "", false
			}
			return gitCommon(place), full
		}
		var steps []string
		into := ""
		if at.name != "" {
			into = "cd " + util.ShellQuote(at.name) + " && "
		}
		kind, program, place, full := "jj", "jj", "", false
		if at.real == ".hg" {
			kind, program = "Mercurial", "hg"
			unshare := "hg --config extensions.share= unshare"
			if place, full = leads(dir, "sharedpath"); place != "" && !full {
				unshare = "printf %s " + util.ShellQuote(place) + " > .hg/sharedpath && " + unshare
			}
			if into != "" { // a subrepository goes with the one around it
				unshare = "if [ -e .hg/sharedpath ]; then " + unshare + "; fi"
			}
			steps = append(steps, unshare, "rm -rf .hg/store", "cp -a "+util.ShellQuote(place+"/store")+" .hg/store") // unshare makes hard links, and forgets which commits are drafts
		} else {
			store := filepath.Join(dir, "repo", "store")
			if place, full = leads(dir, "repo"); place != "" {
				own, store = []string{place}, filepath.Join(place, "store")
				steps = append(steps, "rm .jj/repo", "cp -a "+util.ShellQuote(place)+" .jj/repo")
			}
			if git, fullGit := leads(store, "git_target"); git != "" {
				if place == "" {
					place, full = git, fullGit
				}
				steps = append(steps, "cp -a "+util.ShellQuote(git)+" .jj/repo/store/git", "printf git > .jj/repo/store/git_target")
			}
		}
		cure := strings.Join(steps, " && ")
		uses, settled := regexp.MustCompile(`\b`+program+`\s`), false
		for _, c := range util.Maps(sp["setup"]) {
			run, here := strings.CutPrefix(strings.TrimSpace(util.S(c["run"])), into)
			own := madeOwn[at.real].MatchString(run)
			if settled = here && (run == cure || own && !strings.HasPrefix(run, "cd ")); settled || !own && uses.MatchString(run) {
				break // a cure after a command that uses the person's comes too late
			}
		}
		if place == "" || settled {
			continue
		}
		what := "In the workspace " + program + " does not find it."
		if full {
			what = util.AsksFirst("What the worker commits with " + program + " lands in it, so in your own, and other attempts can meet it there.")
		}
		out = append(out, fmt.Sprintf(`starting files: the %s repository of %s lies elsewhere (%s). %s To give each workspace its own, add before any other [[setup]]: run = "%s"`,
			kind, at.path, place, what, strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(into+cure)))
	}
	return out
}

var unseenWhy = map[string][2]string{ // and the way out
	"owner":  {"it belongs to another user, and git does not read it for you", "If you trust it, add it to safe.directory in your git settings."},
	"time":   {"20 seconds were not enough", "A clone made with `git clone --single-branch --no-tags` has less."},
	"unread": {"some of its branches, tags or stashes are not here in full, as in a partial clone", "Take a full clone as the starting files."},
}

// changeable: path is there, and the person, so the worker too, can change it.
func changeable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && (st.IsDir() || st.Mode().IsRegular()) && syscall.Access(path, 2) == nil
}

type gitLink struct{ name, text, branch string } // branch: also refs/tags/... or refs/stash@{...}; "" for the index and HEAD

// fullLinksInGit are the links with a full path that the index of the repository at top or its HEAD holds, then those of its
// branches, tags and stashes. Older commits are not looked at. why: what kept ajx from seeing them all, a key of unseenWhy.
func fullLinksInGit(top string) (out []gitLink, why string) {
	var found []gitLink // text: the object that holds it
	add := func(listed, branch string) {
		for _, line := range strings.Split(listed, "\x00") {
			if m := linkInGit.FindStringSubmatch(line); m != nil {
				found = append(found, gitLink{m[2], m[1], branch})
			}
		}
	}
	until, optional := time.Now().Add(20*time.Second), false
	ask := func(input string, args ...string) string {
		said, problem := askGit(top, until, input, args...)
		if why == "" && (problem != "unread" || !optional) {
			why = problem
		}
		return said
	}
	add(ask("", "ls-files", "-s", "-z"), "")
	if why == "owner" || why == "none" { // none: in the workspace neither
		return nil, strings.TrimSuffix(why, "none")
	}
	optional = true // before the first commit there is no HEAD
	add(ask("", "ls-tree", "-r", "-z", "HEAD"), "")
	optional = false
	branch, last, pairs := map[string]string{}, "", []string{} // branch: by its files
	kinds := [][]string{{"%T %S", "--no-walk", "--branches", "--exclude=*/HEAD", "--remotes"}, {"%T refs/tags/%S", "--no-walk", "--tags"}, {"%T refs/%gd %P", "-g", "refs/stash"}, {"%T refs/stash@{0} %P", "--no-walk", "refs/stash"}}
	for k := 0; k < len(kinds); k++ {
		stash := strings.HasSuffix(kinds[k][0], "%P")
		optional = stash // there may be none
		for _, line := range strings.Split(ask("", append([]string{"-c", "log.showSignature=false", "-c", "log.date=default", "-c", "i18n.logOutputEncoding=UTF-8", "log", "--ignore-missing",
			"--format=" + kinds[k][0]}, append(kinds[k][1:], "--")...)...), "\n") {
			words := strings.Split(line, " ") // not at any other space: a name can hold one
			if len(words) < 2 {
				continue
			} else if len(words) == 5 && stash { // `git stash -u` keeps the files that git did not track in a third parent
				kinds = append(kinds, []string{"%T " + words[1], "--no-walk", words[4]})
			}
			tree := words[0]
			if branch[tree] != "" {
				continue
			}
			if branch[tree] = words[1]; last == "" {
				add(ask("", "ls-tree", "-r", "-z", tree), branch[tree])
			} else {
				pairs = append(pairs, last+" "+tree+"\n")
			}
			last = tree
		}
		optional = false
	}
	for ; len(pairs) > 0; pairs = pairs[min(10, len(pairs)):] { // what each has that the one before it has not, ten at a time: it can be much
		name, parts := "", strings.Split(ask(strings.Join(pairs[:min(10, len(pairs))], ""), "diff-tree", "--stdin", "-r", "-z", "--no-renames"), "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			lines := strings.Split(parts[i], "\n") // the pairs that begin here, and what changed
			if n := len(lines); n > 1 {
				name = branch[lines[n-2][strings.Index(lines[n-2], " ")+1:]]
			}
			if about := strings.Fields(lines[len(lines)-1]); len(about) == 5 && about[1] == "120000" {
				add("120000 "+about[3]+"\t"+parts[i+1], name)
			}
		}
	}
	if len(found) == 0 {
		return nil, why
	}
	var ids strings.Builder
	for _, link := range found {
		ids.WriteString(link.text + "\n")
	}
	until = time.Now().Add(20 * time.Second)
	texts := ask(ids.String(), "cat-file", "--batch")
	for _, link := range found {
		about, rest, _ := strings.Cut(texts, "\n")
		words, text := strings.Fields(about), ""
		if len(words) == 3 && words[0] == link.text {
			if size, _ := strconv.Atoi(words[2]); size < len(rest) {
				text, rest = rest[:size], rest[size+1:]
			}
		} else if link.branch == "" { // git does not have it here, the folder can
			text, _ = os.Readlink(filepath.Join(top, link.name))
		}
		if texts = rest; filepath.IsAbs(text) {
			out = append(out, gitLink{link.name, text, link.branch})
		} else if text == "" && why == "" {
			why = "unread"
		}
	}
	return out, why
}

// askGit is what a git command prints in the repository at top, and what kept it from its end: "" for nothing, "none" for no repository,
// "owner", "time" or "unread". In the person's repository it only reads. It fetches nothing for a partial clone. Before the
// command can stand GIT_INDEX_FILE=<another index>.
func askGit(top string, until time.Time, input string, args ...string) (said, problem string) {
	ctx, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	index := ""
	if strings.HasPrefix(args[0], "GIT_INDEX_FILE=") {
		index, args = args[0], args[1:]
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir, cmd.WaitDelay, cmd.Stdin = top, time.Second, strings.NewReader(input)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), gitHook.MatchString), "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=none", "GIT_CEILING_DIRECTORIES="+filepath.Dir(top), "LC_ALL=C")
	if index != "" {
		cmd.Env = append(cmd.Env, index)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || strings.Contains(stderr.String(), "error: Could not read") { // diff-tree goes on without a tree that is not here
		if problem = "unread"; ctx.Err() != nil {
			problem = "time"
		} else if strings.Contains(stderr.String(), "dubious ownership") || strings.Contains(stderr.String(), "unsafe repository") {
			problem = "owner"
		} else if strings.Contains(stderr.String(), "not a git repository") || strings.Contains(stderr.String(), "invalid gitfile") {
			problem = "none"
		}
	}
	return string(out), problem
}

// LinkCopies are the pairs of places in a workspace that are copies of one place: each with its two names.
func LinkCopies(sp M) []any {
	out := []any{}
	for _, g := range linksOut(sp).together() {
		for _, link := range g[1:] {
			out = append(out, []any{sameAs(g[0], link), link.name})
		}
	}
	return out
}

// LinkCopiesDiffer is where they differ, by the pair and the name below it: what
// both have there. The worker is no cause of what was so before it. since: a file
// changed before is the same as one of the same size and time; later, two can be written in one tick of the clock.
func LinkCopiesDiffer(workspace string, pairs []any, since time.Time) M {
	out := M{}
	for _, p := range pairs {
		if two := util.Strings(p); len(two) == 2 {
			differ(filepath.Join(workspace, two[0]), filepath.Join(workspace, two[1]), "", two[0]+" and "+two[1], since, out)
		}
	}
	return out
}

func differ(a, b, rel, pair string, since time.Time, out M) {
	if rel != "" && (filepath.Base(rel) == ".git" || pastFiles.MatchString(rel) || pastFiles.MatchString(rel+"/") || moreCaches.MatchString(rel)) {
		return // what git and tools keep for themselves
	}
	sa, sb := statAt(a, rel), statAt(b, rel)
	if sa == nil && sb == nil || sa != nil && sb != nil && os.SameFile(sa, sb) {
		return
	}
	if sa != nil && sb != nil && sa.IsDir() && sb.IsDir() {
		names := map[string]bool{}
		for _, dir := range []string{a, b} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				names[e.Name()] = true
			}
		}
		for name := range names {
			differ(filepath.Join(a, name), filepath.Join(b, name), filepath.Join(rel, name), pair, since, out)
		}
		return
	}
	if sa == nil || sb == nil || !sameThing(a, b, sa, sb, since) {
		if rel != "" {
			pair += " in " + rel
		}
		out[pair] = stamp(sa) + " " + stamp(sb)
	}
}

// statAt: the place itself can be a link by now.
func statAt(path, rel string) os.FileInfo {
	stat := os.Lstat
	if rel == "" {
		stat = os.Stat
	}
	st, err := stat(path)
	if err != nil {
		return nil
	}
	return st
}

func stamp(st os.FileInfo) string {
	if st == nil {
		return "-"
	} else if st.IsDir() {
		return "folder" // a cache in it changes its time
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
}

func sameThing(a, b string, sa, sb os.FileInfo, since time.Time) bool {
	if sa.Mode().Type() != sb.Mode().Type() || sa.Mode()&0o111 != sb.Mode()&0o111 || sa.Size() != sb.Size() {
		return false
	} else if sa.Mode()&os.ModeSymlink != 0 {
		x, _ := os.Readlink(a)
		y, _ := os.Readlink(b)
		return x == y
	} else if !sa.Mode().IsRegular() || sa.ModTime().Equal(sb.ModTime()) && changedBefore(sa, since) && changedBefore(sb, since) {
		return true
	}
	return sameContent(a, b)
}

func changedBefore(st os.FileInfo, since time.Time) bool {
	return changedAt(st).Before(since.Add(-time.Second)) // the disk's clock is a little behind
}

func sameContent(a, b string) bool {
	x, errA := os.Open(a)
	y, errB := os.Open(b)
	if errA == nil {
		defer x.Close()
	}
	if errB == nil {
		defer y.Close()
	}
	if errA != nil || errB != nil {
		return true // nothing is known
	}
	p, q := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		n, _ := x.Read(p)
		m, _ := y.Read(q)
		if !bytes.Equal(p[:n], q[:m]) {
			return false
		} else if n == 0 {
			return true
		}
	}
}

// LinkCopiesNote is for each check, "" when the worker changed no such copy. before: LinkCopiesDiffer as it began.
func LinkCopiesNote(before, after M) string {
	var where []string
	for _, name := range util.SortedKeys(after) {
		if after[name] != before[name] {
			where = append(where, name)
		}
	}
	if len(where) == 0 {
		return ""
	}
	return "links to one place outside the project are copies in the workspace, and they differ after the worker (" + strings.Join(firstOf(where), "; ") +
		"): the check can have judged the copy that the worker did not change"
}
