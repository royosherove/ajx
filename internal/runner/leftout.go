package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What of a workspace is not kept with the reports: what git ignores, copies of
// such files, and git folders, whose settings, hooks and history can hold a
// sign-in. An output folder is uploaded, zipped and shared, and a .gitignore
// stops none of that. The worker, the checks and the teardown had these files;
// only the kept copy lacks them. Python: skills/ajx/lib/ajx/leftout.py.

// notForUs is what a git hook sets for its own repository, and what changes how
// names are read. The person's own settings stay.
var notForUs = regexp.MustCompile(`^(LC_ALL|GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|` +
	`NAMESPACE|IMPLICIT_WORK_TREE|SHALLOW_FILE|GRAFT_FILE|CEILING_DIRECTORIES|[A-Z]+_PATHSPECS))=`)

// googleSignIn: Google's sign-in step for GitHub leaves this file untracked.
var googleSignIn = regexp.MustCompile(`^gha-creds-.*\.json$`)

// gitSilent: git could not be asked, so it is not known what it ignores.
type gitSilent struct{ why string }

func (e *gitSilent) Error() string { return e.why }

func saidByGit(said []byte) error {
	line, _, _ := strings.Cut(strings.TrimSpace(string(said)), "\n")
	return &gitSilent{util.OrStr(line, "git gave no answer")}
}

// gitAsker asks git until ctx ends.
type gitAsker struct{ ctx context.Context }

func (g gitAsker) ask(dir string, input []byte, env []string, args ...string) (code int, out, said []byte, err error) {
	ctx, cancel := context.WithTimeout(g.ctx, 60*time.Second)
	defer cancel()
	// The rules are read whoever owns the folder (a CI container often runs as another user); nothing in it runs.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "safe.directory=*"}, args...)...)
	util.OwnGroup(cmd) // a terminal's Ctrl-C reaches ajx, which then ends git
	cmd.Dir, cmd.WaitDelay, cmd.Stdin = dir, time.Second, bytes.NewReader(input)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), notForUs.MatchString), append(env, "LC_ALL=C")...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if errors.Is(err, exec.ErrNotFound) {
		return 0, nil, nil, &gitSilent{"git is not installed"}
	}
	var exit *exec.ExitError
	if ctx.Err() != nil || err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 0) {
		return 0, nil, nil, &gitSilent{"git gave no answer"}
	}
	return cmd.ProcessState.ExitCode(), stdout.Bytes(), stderr.Bytes(), nil
}

// ignoreRules asks git about names in one work tree. A file git tracks is not
// ignored, nor is a folder that holds one.
type ignoreRules struct {
	git     gitAsker
	top     string
	env     []string
	tracked map[string]bool // the names and every folder that leads to one
}

func (g gitAsker) rules(top string, env ...string) (*ignoreRules, error) {
	code, out, said, err := g.ask(top, nil, env, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, saidByGit(said)
	}
	r := &ignoreRules{g, top, env, map[string]bool{}}
	for _, name := range strings.Split(string(out), "\x00") {
		for name != "" && name != "." && !r.tracked[name] {
			r.tracked[name] = true
			name = path.Dir(name)
		}
	}
	return r, nil
}

func (r *ignoreRules) ignores(names []string) (map[string]bool, error) {
	var input []byte
	for _, name := range names {
		if !r.tracked[name] {
			input = append(append(append(input, "./"...), name...), 0) // a name can begin with git's own signs
		}
	}
	if len(input) == 0 {
		return nil, nil
	}
	code, out, said, err := r.git.ask(r.top, input, r.env, "check-ignore", "--no-index", "-z", "--stdin")
	if err != nil {
		return nil, err
	}
	if code > 1 {
		return nil, saidByGit(said)
	}
	hit := map[string]bool{}
	for _, name := range strings.Split(string(out), "\x00") {
		hit[strings.TrimPrefix(name, "./")] = name != ""
	}
	return hit, nil
}

// repositories holds the rules of the repository a folder belongs to, read once.
type repositories struct {
	git   gitAsker
	known map[string]*ignoreRules
	rules map[string]*ignoreRules
}

func (r *repositories) of(dir string) (*ignoreRules, error) {
	for !isDir(dir) { // the worker made it; its rules are those of the folder above
		dir = filepath.Dir(dir)
	}
	var seen []string
	var found *ignoreRules
	for {
		if have, ok := r.known[dir]; ok {
			found = have
			break
		}
		seen = append(seen, dir)
		if lexists(filepath.Join(dir, ".git")) {
			code, out, said, err := r.git.ask(dir, nil, nil, "rev-parse", "--show-toplevel")
			if err != nil {
				return nil, err
			}
			if code == 0 {
				top := strings.TrimSuffix(string(out), "\n")
				if r.rules[top] == nil {
					if r.rules[top], err = r.git.rules(top); err != nil {
						return nil, err
					}
				}
				found = r.rules[top]
				break
			}
			if !bytes.Contains(said, []byte("not a git repository")) && !bytes.Contains(said, []byte("must be run in a work tree")) {
				return nil, saidByGit(said)
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	for _, one := range seen {
		r.known[one] = found
	}
	return found, nil
}

func ruleMatches(rule, part string) bool {
	ok, _ := path.Match(strings.ReplaceAll(rule, "[!", "[^"), part)
	return ok
}

// ruleHides: a rule with a slash names the folder parts or one above it.
func ruleHides(rule, parts []string) bool {
	switch {
	case len(rule) == 0:
		return true
	case len(parts) == 0:
		return false
	case rule[0] == "**":
		return len(rule) == 1 || ruleHides(rule[1:], parts) || ruleHides(rule, parts[1:])
	}
	return ruleMatches(rule[0], parts[0]) && ruleHides(rule[1:], parts[1:])
}

// rulesBelow is what a rule with a slash says about the names below path; both
// are the parts of a name.
func rulesBelow(rule, parts []string) [][]string {
	if len(parts) == 0 {
		return [][]string{rule}
	}
	if len(rule) == 0 {
		return nil
	}
	if rule[0] == "**" {
		return append(rulesBelow(rule[1:], parts), rulesBelow(rule, parts[1:])...)
	}
	if ruleMatches(rule[0], parts[0]) {
		return rulesBelow(rule[1:], parts[1:])
	}
	return nil
}

// rulesFromAbove are the rules of the repository at top for a folder below it
// that git ignores as a whole, as that folder's own rules: `.env`, `**/.env` and
// `/trials/x/keys/`, but not the rule that hides the folder itself.
func (g gitAsker) rulesFromAbove(top, below string) (string, error) {
	parts, out := strings.Split(below, "/"), ""
	_, named, _, err := g.ask(top, nil, nil, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return "", err
	}
	exclude := strings.TrimSuffix(string(named), "\n")
	if !filepath.IsAbs(exclude) {
		exclude = filepath.Join(top, exclude)
	}
	read := func(file string, n int) {
		text, _ := os.ReadFile(file)
		for _, line := range strings.Split(string(text), "\n") {
			rule, sign, folder := strings.TrimSpace(line), "", ""
			if rule == "" || rule[0] == '#' {
				continue
			}
			if rule[0] == '!' {
				sign, rule = "!", rule[1:]
			}
			if strings.HasSuffix(rule, "/") {
				rule, folder = strings.TrimRight(rule, "/"), "/"
			}
			if !strings.Contains(rule, "/") {
				if !slices.ContainsFunc(parts[n:], func(part string) bool { return ruleMatches(rule, part) }) {
					out += sign + rule + folder + "\n"
				}
				continue
			}
			long := strings.Split(strings.TrimLeft(rule, "/"), "/")
			if ruleHides(long, parts[n:]) {
				continue
			}
			for _, rest := range rulesBelow(long, parts[n:]) {
				if rest[0] != "**" {
					sign += "/"
				}
				out += sign + strings.Join(rest, "/") + folder + "\n"
				sign = strings.TrimSuffix(sign, "/")
			}
		}
	}
	read(exclude, 0) // the weakest rules first, as git reads them
	for n := range parts {
		read(filepath.Join(top, filepath.Join(parts[:n]...), ".gitignore"), n)
	}
	return out, nil
}

func under(name, folder string) (string, bool) {
	return strings.CutPrefix(name, strings.TrimSuffix(folder, "/")+"/")
}

// look returns the paths in tree, folders whole, that are not kept, and those
// the person's git tracks.
func (g gitAsker) look(tree string, origins map[string]string, scratch string, skip func(path string) bool) (found, tracked map[string]bool, err error) {
	type place struct{ rel, origin string }
	known := &repositories{g, map[string]*ignoreRules{}, map[string]*ignoreRules{}}
	found, tracked = map[string]bool{}, map[string]bool{}
	var level []place
	var whole []string
	more, root := "", false
	for rel, origin := range origins {
		origin = resolvePath(origin)
		rules, err := known.of(origin)
		if err != nil {
			return nil, nil, err
		}
		if rules == nil {
			whole = append(whole, origin)
		} else {
			if name, below := under(origin, rules.top); below {
				hit, err := rules.ignores([]string{name})
				if err != nil {
					return nil, nil, err
				}
				if hit[name] {
					whole = append(whole, origin) // a folder of the person's choice; the rule that hides it says nothing about its files
					above, err := g.rulesFromAbove(rules.top, name)
					if err != nil {
						return nil, nil, err
					}
					more += above
				}
			}
		}
		if isDir(filepath.Join(tree, rel)) {
			level = append(level, place{rel, origin})
			root = root || rel == ""
		}
	}
	if !root {
		level = append(level, place{})
	}
	// The rules in the tree itself: a repository that a command cloned there, a folder the worker renamed. Its own git
	// settings are the worker's to write, so they are not read.
	if err := os.WriteFile(filepath.Join(scratch, "info", "exclude"), []byte(more), 0o600); err != nil {
		return nil, nil, err
	}
	env := []string{"GIT_DIR=" + scratch, "GIT_WORK_TREE=" + tree}
	var own *ignoreRules
	if index := filepath.Join(tree, ".git", "index"); isFile(index) {
		own, _ = g.rules(tree, append(slices.Clone(env), "GIT_INDEX_FILE="+index)...)
	}
	if own == nil { // an index that cannot be read tracks nothing
		if own, err = g.rules(tree, env...); err != nil {
			return nil, nil, err
		}
	}
	inside := map[string]*ignoreRules{}
	for _, origin := range whole {
		if isDir(origin) {
			if inside[origin], err = g.rules(origin, "GIT_DIR="+scratch, "GIT_WORK_TREE="+origin); err != nil {
				return nil, nil, err
			}
		}
	}
	for len(level) > 0 {
		asked, hit := map[*ignoreRules]map[string][]string{}, map[string]bool{}
		var folders []place
		ask := func(rules *ignoreRules, name, rel string) {
			if asked[rules] == nil {
				asked[rules] = map[string][]string{}
			}
			asked[rules][name] = append(asked[rules][name], rel)
		}
		for _, at := range level {
			entries, err := os.ReadDir(filepath.Join(tree, at.rel))
			if err != nil {
				return nil, nil, err
			}
			bare := 0
			for _, e := range entries {
				rel := filepath.Join(at.rel, e.Name())
				if e.Name() == "HEAD" || e.Name() == "objects" || e.Name() == "refs" {
					bare++
				}
				if _, apart := origins[rel]; apart || (e.IsDir() || e.Type()&os.ModeSymlink != 0) && skip(filepath.Join(tree, rel)) {
					continue
				}
				if e.Name() == ".git" || googleSignIn.MatchString(e.Name()) {
					hit[rel] = true
					continue
				}
				leads := false
				for mount := range origins {
					_, below := under(mount, rel)
					leads = leads || below
				}
				if leads {
					folders = append(folders, place{rel, ""})
					continue
				}
				ask(own, rel, rel)
				real := ""
				if at.origin != "" {
					there := filepath.Join(at.origin, e.Name())
					names := []string{there}
					real = there
					if st, err := os.Lstat(there); err == nil && st.Mode()&os.ModeSymlink != 0 { // the copy followed it
						real = resolvePath(there)
						names = append(names, real)
					}
					for _, name := range names {
						rules, err := known.of(filepath.Dir(name))
						if err != nil {
							return nil, nil, err
						}
						for outer, own := range inside { // by the rules inside that folder alone
							if short, below := under(name, outer); below {
								ask(own, short, rel)
								if rules != nil && rules.top != outer && !strings.HasPrefix(rules.top, outer+"/") {
									rules = nil
								}
							}
						}
						if rules == nil {
							continue
						}
						if short, below := under(name, rules.top); below {
							ask(rules, short, rel)
							if rules.tracked[short] {
								tracked[rel] = true
							}
						}
					}
				}
				if e.IsDir() {
					folders = append(folders, place{rel, real})
				}
			}
			if at.rel != "" && bare == 3 {
				hit[at.rel] = true // a repository without a work tree
			}
		}
		for rules, names := range asked {
			ignored, err := rules.ignores(util.SortedKeys(names))
			if err != nil {
				return nil, nil, err
			}
			for name := range ignored {
				for _, rel := range names[name] { // what the person's git tracks is kept, whatever the rules in the tree say
					hit[rel] = hit[rel] || rules != own || !tracked[rel]
				}
			}
		}
		for rel, out := range hit {
			if out {
				found[rel] = true
			}
		}
		level = nil
		for _, folder := range folders {
			if !hit[folder.rel] && !hit[filepath.Dir(folder.rel)] {
				level = append(level, folder)
			}
		}
	}
	return found, tracked, nil
}

// fewFiles, shortcut: an ignored folder with more files (node_modules, a
// build) is not searched for copies; raise it when a folder of keys is larger.
const fewFiles = 200

// copySize: a file this long is looked for under another name.
func copySize(st fs.FileInfo) bool {
	return st.Mode().IsRegular() && st.Size() >= 8 && st.Size() < 1<<20
}

func digest(path string) (sum [32]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	copy(sum[:], h.Sum(nil))
	return sum, err
}

// filesOf is a file, or the files of a folder with no more than fewFiles of them.
func filesOf(path string) (files []string, err error) {
	if !isDir(path) {
		return []string{path}, nil
	}
	err = filepath.WalkDir(resolvePath(path), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		if len(files) > fewFiles {
			files = nil
			return filepath.SkipAll
		}
		return nil
	})
	return files, err
}

// findCopies adds to found the files of the workspace with the content of one of
// theirs, the person's files that git ignores: the worker can have copied or
// moved one. What one of public, the files git tracks, says too is no secret.
func findCopies(workspace string, found map[string]bool, theirs, public []string) error {
	sizes := map[int64][]string{}
	err := filepath.WalkDir(workspace, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(workspace, path)
		if found[rel] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if st, err := d.Info(); err == nil && copySize(st) {
			sizes[st.Size()] = append(sizes[st.Size()], rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	secret := map[[32]byte]bool{}
	for _, path := range theirs {
		if st, err := os.Stat(path); err == nil && copySize(st) && sizes[st.Size()] != nil {
			sum, err := digest(path)
			if err != nil {
				return err
			}
			secret[sum] = true
		}
	}
	for _, path := range public {
		if st, err := os.Stat(path); err == nil && len(secret) > 0 && copySize(st) && sizes[st.Size()] != nil {
			sum, err := digest(path)
			if err != nil {
				return err
			}
			delete(secret, sum)
		}
	}
	if len(secret) == 0 {
		return nil
	}
	for _, names := range sizes {
		for _, rel := range names {
			sum, err := digest(filepath.Join(workspace, rel))
			if err != nil {
				return err
			}
			if secret[sum] {
				found[rel] = true
			}
		}
	}
	return nil
}

// leftOut returns the paths of the workspace, folders whole, that are not kept
// with the reports. origins maps a folder of the workspace ("" for all of it)
// to the person's folder it is a copy of; skip tells what of that was not copied.
func leftOut(ctx context.Context, workspace string, origins map[string]string, skip func(path string) bool) ([]string, error) {
	if entries, err := os.ReadDir(workspace); err != nil || len(origins) == 0 && len(entries) == 0 {
		return nil, err
	}
	for _, origin := range origins {
		if !isDir(origin) {
			return nil, &gitSilent{origin + " is gone, and with it what git says about its files"}
		}
	}
	scratch, err := os.MkdirTemp("", "ajx-git-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	g := gitAsker{ctx}
	if code, _, said, err := g.ask(scratch, nil, nil, "init", "-q", "--template=", scratch); err != nil {
		return nil, err
	} else if code != 0 {
		return nil, saidByGit(said)
	}
	scratch = filepath.Join(scratch, ".git")
	if err := os.MkdirAll(filepath.Join(scratch, "info"), 0o755); err != nil {
		return nil, err
	}
	found, _, err := g.look(workspace, origins, scratch, func(string) bool { return false })
	if err != nil {
		return nil, err
	}
	var theirs, public []string
	for _, origin := range origins {
		ignored, tracked, err := g.look(origin, map[string]string{"": origin}, scratch, skip)
		if err != nil {
			return nil, err
		}
		for rel := range ignored {
			if filepath.Base(rel) != ".git" {
				files, err := filesOf(filepath.Join(origin, rel))
				if err != nil {
					return nil, err
				}
				theirs = append(theirs, files...)
			}
		}
		for rel := range tracked {
			if !ignored[rel] {
				public = append(public, filepath.Join(origin, rel))
			}
		}
	}
	if err := findCopies(workspace, found, theirs, public); err != nil {
		return nil, err
	}
	return util.SortedKeys(found), nil
}

// drop removes a file or a folder the kept copy does not hold, by the rules of
// pruneTree.
func drop(path string) (err error) {
	parent := filepath.Dir(path)
	st, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if st.Mode()&0o300 != 0o300 {
		if err := os.Chmod(parent, 0o700); err != nil {
			return err
		}
		defer func() {
			if back := os.Chmod(parent, st.Mode().Perm()); err == nil {
				err = back
			}
		}()
	}
	dir, err := openDirectoryNofollow(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	_, err = pruneEntry(dir.root, filepath.Base(path), nil, filepath.Base(path))
	return err
}

func leftOutListing(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], ", ") + fmt.Sprintf(" and %d more", len(names)-5)
	}
	return strings.Join(names, ", ")
}

// stillNeeded is what has not finished yet and runs in the workspace: it can
// need what is not kept with the reports.
func (r *Run) stillNeeded() (waits []string) {
	ran := isTerminal(r.Status("execute"))
	// A check that is not asked again, because its cleanup ran, needs nothing.
	if len(util.List(r.Spec["verify"])) > 0 && ran && r.Status("verify") != "done" && r.checksRefused() == "" {
		waits = append(waits, "verify")
	}
	if (r.setupStarted() || ran) && util.Get(r.State, "teardown", "status") != "ok" && r.cleansUp() &&
		(!render.TeardownGone(r.State) || r.State["workspace_promised"] == true) {
		waits = append(waits, "teardown")
	}
	return waits
}

// cleansUp: the trial has a [[teardown]], or it had one when the attempt ran, and that is not confirmed.
func (r *Run) cleansUp() bool {
	now := util.Maps(r.Spec["teardown"])
	carry, owed := r.owedTeardown(now)
	return len(now)+len(carry)+len(owed) > 0
}

// notKept are the paths of the workspace that leftOut finds for this attempt.
func (r *Run) notKept(ctx context.Context, workspace string) ([]string, error) {
	origins := map[string]string{}
	for i, mount := range util.Maps(util.Get(r.State, "environment", "mounts")) {
		if mount["access"] == "write" {
			origins[filepath.Join(".ajx-mounts", fmt.Sprint(i))] = util.S(mount["source"])
		}
	}
	skip := func(string) bool { return false }
	if fixture := util.S(util.Get(r.Spec, "task", "fixture_dir")); fixture != "" && (isDir(fixture) || r.State["fixture_in_git"] != false) { // gone, it had no git to ask
		origins[""] = fixture
		skip = spec.FixtureLeavesOut(r.Spec)
	}
	return leftOut(ctx, workspace, origins, skip)
}

// What the person changes in a workspace that waits between two commands, and that the reports
// leave out (a mended .env, a commit), is not deleted at the archive: it goes into the folder
// ChangedFolder names. So at the end of each command ajx notes how these files look, and the next
// one compares before it runs anything: what a cleanup command changes is not taken for the
// person's. Without a note (an older ajx, a kill at any moment) all of it counts as changed.

// ChangedFolder is where that goes, beside the workspace: the first name that is free, or that
// is a folder of the person's own, closed to others. In a shared workspace_root another user can
// have made one of that name.
func ChangedFolder(workspace string) string {
	at := workspace + "-changed"
	for n := 1; lexists(at) && !ownClosed(at); n++ {
		at = fmt.Sprintf("%s-changed-%d", workspace, n)
	}
	return at
}

func ownClosed(folder string) bool {
	st, err := os.Lstat(folder)
	return err == nil && util.CallersFolder(folder) && st.Mode().Perm()&0o077 == 0
}

// ChangedFolders are the folders that hold what was changed in this attempt.
func ChangedFolders(state M) []string {
	used := util.Strings(state["workspace_changed_in"])
	if len(used) == 0 { // an older ajx did not note it, and used any folder of that name
		at := util.S(util.Get(state, "paths", "workspace")) + "-changed"
		if state["workspace_changed"] == nil && !util.CallersFolder(at) {
			return nil
		}
		used = []string{at}
	}
	return slices.DeleteFunc(used, func(at string) bool { return !isDir(at) })
}

// changedFolder makes the folder, or takes the one of an earlier cleanup, and notes it first.
func (r *Run) changedFolder(workspace string) (string, error) {
	at := ChangedFolder(workspace)
	if err := os.Mkdir(at, 0o700); err != nil && !ownClosed(at) {
		return "", err
	}
	used := util.Strings(r.State["workspace_changed_in"])
	first := workspace + "-changed"
	if st, err := os.Lstat(first); len(used) == 0 && first != at && err == nil && st.IsDir() {
		if there, _ := os.ReadDir(first); len(there) > 0 {
			used = []string{first} // an older ajx that was killed can have begun there, whoever owns it
		}
	}
	if !util.Contains(used, at) {
		r.State["workspace_changed_in"] = anyList(append(used, at))
		return at, r.save()
	}
	return at, nil
}

// ByHandStages finishes an attempt whose container is gone before its teardown ended well.
const ByHandStages = "teardown,release,render,archive --cleaned-by-hand"

// inState is a file name as state.json holds it.
func inState(name string) string { return string([]rune(name)) }

// look tells one state of a file or folder from another by names, sizes and times. The content is
// not read: that is slow, and a digest of a short secret gives it away. What only looking at a
// folder changes (git's index, .DS_Store) does not count.
func look(workspace, name string) string {
	var lines []string
	_ = filepath.WalkDir(filepath.Join(workspace, name), func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(workspace, path)
		if err != nil {
			lines = append(lines, rel+"\x00?")
			return nil
		}
		st, err := d.Info()
		switch {
		case d.Name() == ".DS_Store" || d.Name() == "index" && strings.Contains("/"+rel, "/.git/"):
		case err != nil:
			lines = append(lines, rel+"\x00?")
		case d.IsDir():
			lines = append(lines, rel+"\x00d")
		case st.Mode()&os.ModeSymlink != 0:
			to, _ := os.Readlink(path)
			lines = append(lines, rel+"\x00l"+to)
		default:
			lines = append(lines, fmt.Sprintf("%s\x00f%d %d", rel, st.Size(), st.ModTime().UnixNano()))
		}
		return nil
	})
	sort.Strings(lines)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, "\x00\n"))))
}

// waitsAt is the workspace when it is still at its first place and an archive can take it.
func (r *Run) waitsAt() string {
	home, saved := r.liveRoot("workspace"), util.S(r.archived()["workspace"])
	if st, err := os.Lstat(home); home == "" || err != nil || !st.IsDir() || r.copied || saved != "" && saved != home {
		return ""
	}
	return home
}

// compareWorkspace finds what the person changed since the last command.
func (r *Run) compareWorkspace(stages []string) {
	r.compared = true
	if util.Get(r.State, "environment_cleanup", "status") == "deferred_teardown" { // ajx said that it stays until the teardown ended well: also when a retry finds the container gone
		r.State["workspace_promised"] = true
	}
	if !util.Contains(stages, "teardown") && (util.Contains(stages, "archive") || util.Contains(stages, "release")) { // the person gives that teardown up
		delete(r.State, "workspace_promised")
	}
	seen, noted := r.State["workspace_seen"].(M)
	delete(r.State, "workspace_seen")
	home := r.waitsAt()
	if home == "" || r.State["workspace_changed"] == true {
		return
	}
	names, err := []string(nil), error(nil)
	if noted {
		names, err = r.notKept(r.goctx, home)
	}
	if err != nil || !noted {
		r.State["workspace_changed"] = true
		_ = r.save()
		return
	}
	changed := util.Strings(r.State["workspace_changed"])
	had := setOf(changed)
	for _, name := range names {
		if key := inState(name); filepath.Base(name) != ".DS_Store" && !had[key] && seen[key] != look(home, name) {
			changed = append(changed, key)
		}
	}
	if len(changed) > 0 {
		r.State["workspace_changed"] = anyList(changed)
		_ = r.save()
	}
}

// noteWorkspace writes down how what is not kept looks when a command ends.
func (r *Run) noteWorkspace() {
	home := r.waitsAt()
	if !r.compared || home == "" || r.Status("prepare") == "" || r.State["workspace_changed"] == true {
		return
	}
	names, err := r.notKept(context.WithoutCancel(r.goctx), home)
	if err != nil {
		return
	}
	seen := M{}
	for _, name := range names {
		seen[inState(name)] = look(home, name)
	}
	r.State["workspace_seen"] = seen
	_ = r.save()
}

// holdsFiles: a folder that is not empty, or that cannot be read.
func holdsFiles(at string) bool {
	in, err := os.ReadDir(at)
	return isDir(at) && (err != nil || len(in) > 0)
}

func setOf(names []string) map[string]bool {
	set := map[string]bool{}
	for _, name := range names {
		set[name] = true
	}
	return set
}

// moveOut renames from to at, also from a folder, or a folder, that nobody may write in (a package cache).
func moveOut(from, at string) error {
	err := os.Rename(from, at)
	if !errors.Is(err, os.ErrPermission) {
		return err
	}
	parent := filepath.Dir(from)
	up, _ := os.Stat(parent)
	st, statErr := os.Lstat(from)
	if up == nil || statErr != nil || os.Chmod(parent, up.Mode()|0o300) != nil {
		return err
	}
	defer func() { _ = os.Chmod(parent, up.Mode()) }()
	if !st.IsDir() {
		return os.Rename(from, at)
	}
	if os.Chmod(from, st.Mode()|0o300) != nil {
		return err
	}
	if err = os.Rename(from, at); err != nil {
		at = from
	}
	_ = os.Chmod(at, st.Mode())
	return err
}

// moveChanged takes what the person changed out of the workspace before the rest of names goes.
// Not with the copies of a sign-in that the worker made there: they go first.
func (r *Run) moveChanged(workspace string, names, copies []string) (rest []string, err error) {
	changed, to := setOf(util.Strings(r.State["workspace_changed"])), ""
	if r.State["workspace_changed"] == nil {
		return names, nil
	}
	for _, name := range copies {
		if at := filepath.Join(workspace, name); lexists(at) {
			if err := drop(at); err != nil {
				return nil, err
			}
		}
	}
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(copies, name) })
	var moved []string
	for _, name := range names {
		if r.State["workspace_changed"] != true && !changed[inState(name)] {
			rest = append(rest, name)
			continue
		}
		if to == "" {
			if to, err = r.changedFolder(workspace); err != nil {
				return nil, err
			}
		}
		at := filepath.Join(to, name)
		if there, _ := os.ReadFile(at); lexists(at) && (name != ".gitignore" || string(there) != util.IgnoreAll) {
			return nil, &fs.PathError{Path: at, Err: errors.New("is there already")}
		}
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			return nil, err
		}
		if err := moveOut(filepath.Join(workspace, name), at); err != nil {
			_ = os.Remove(to) // when nothing is in it
			return nil, &fs.PathError{Path: filepath.Join(workspace, name), Err: errors.Unwrap(err)}
		}
		moved = append(moved, name)
		if _, err := (util.OwnFolder{Ours: true}).Make(to); err != nil { // git leaves it out: a .env can be in it
			return nil, err
		}
	}
	if len(moved) > 0 {
		why := "you or a program changed it there since ajx last worked in it"
		if r.State["workspace_changed"] == true {
			why = "ajx cannot tell whether you changed it"
		}
		r.Log(fmt.Sprintf("[%s] not deleted, as %s: %s. It is now in %s and can hold secrets; keep what you need of it, then delete that folder",
			r.RunID, why, leftOutListing(moved), to))
	}
	return rest, nil
}

var errUnread = errors.New("cannot be read")

// leaveOut takes out of the workspace what is not kept with the reports, and
// says so once. stays: that could not be done, so the whole workspace stays
// where it is, outside the reports.
func (r *Run) leaveOut(found foundInWorkspace) (stays bool, err error) {
	workspace := util.S(r.paths()["workspace"])
	delete(r.State, "workspace_waits")
	if st, err := os.Lstat(workspace); workspace == "" || err != nil || !st.IsDir() || !r.ownedPath(workspace) {
		return false, nil
	}
	ctx := r.goctx
	if r.interrupted() { // a stop is being answered: this is part of the clean-up
		ctx = context.WithoutCancel(ctx)
	}
	names, err := r.notKept(ctx, workspace)
	if errors.Is(err, os.ErrPermission) && unlockTree(workspace) { // perhaps a file the worker itself closed to everybody
		names, err = r.notKept(ctx, workspace)
	}
	goes := func(path string) bool {
		return slices.ContainsFunc(names, func(name string) bool {
			return path == name || strings.HasPrefix(path, strings.TrimSuffix(name, "/")+"/")
		})
	}
	for _, path := range found.copies {
		if !goes(path) {
			names = append(names, path)
		}
	}
	back := util.Truthy(util.Get(r.State, "teardown", "held_back")) || r.checkWaits()
	waits := r.stillNeeded()
	if r.checkWaits() && !slices.Contains(waits, "verify") {
		waits = append([]string{"verify"}, waits...)
	}
	if err == nil && (len(names) > 0 || back) && len(waits) > 0 {
		r.State["workspace_waits"] = anyList(waits)
		if err := r.save(); err != nil {
			return false, err
		}
		if r.checkWaits() {
			return false, runtimeErr("the workspace stays at %s until the waiting check is made: %s", workspace, util.S(r.State["checks_wait"]))
		}
		if len(names) == 0 {
			return false, runtimeErr("the workspace stays at %s until its teardown ended well", workspace)
		}
		if render.TeardownGone(r.State) {
			return false, runtimeErr("%s did not finish well, and the container is gone, so it cannot be repeated. The workspace stays at %s, with the files "+
				"that are not kept with the reports (%s). Remove yourself what the attempt made, then run `ajx run <trial> --runs %s --stages %s`. "+
				"These files are deleted then, but those that you change or add first go to %s",
				strings.Join(waits, " and "), workspace, leftOutListing(names), r.RunID, ByHandStages, ChangedFolder(workspace))
		}
		return false, runtimeErr("%s did not finish well and may need files that are not kept with the reports (%s), so the "+
			"workspace stays at %s until then. Run `ajx run <trial> --runs %s --stages %s,render`. These files are deleted then, but "+
			"those that you change or add first go to %s",
			strings.Join(waits, " and "), leftOutListing(names), workspace, r.RunID, strings.Join(waits, ","), ChangedFolder(workspace))
	}
	r.noCheckWaits() // the workspace goes
	not, then := "take out what your git ignores", ""
	unsure := func(paths []string, why error) {
		not = "rule out that a Codex sign-in is in it"
		err = &fs.PathError{Path: workspace, Err: fmt.Errorf("%s %w", leftOutListing(paths), why)}
	}
	if err == nil && len(found.alike) > 0 {
		unsure(found.alike, errors.New("looks like one that ajx does not know"))
		first := ""
		if holdsForeign(workspace) { // the person cannot move a file out of root's folder
			first = fmt.Sprintf(" run `%s`,", r.takeBack(workspace))
		}
		then = fmt.Sprintf(". To keep the rest,%s take that out and run `ajx run <trial> --runs %s --stages archive,render`", first, r.RunID)
	} else if err == nil && len(found.unread) > 0 { // also what git ignores: it would be deleted
		unsure(found.unread, errUnread)
	}
	rest := names
	if err == nil {
		rest, err = r.moveChanged(workspace, names, found.copies)
	}
	for _, name := range rest {
		if err == nil {
			err = drop(filepath.Join(workspace, name))
		}
	}
	if err != nil && (ctx != r.goctx || !r.interrupted()) {
		var pe *fs.PathError
		why := err.Error()
		if errors.As(err, &pe) {
			why = pe.Path + ": " + pe.Err.Error()
		}
		if errors.Is(err, os.ErrPermission) || errors.Is(err, errUnread) {
			then = fmt.Sprintf(". To keep it after all: `%s`, then run `ajx run <trial> --runs %s --stages archive,render`", r.takeBack(workspace), r.RunID)
		}
		r.Log(fmt.Sprintf("[%s] the workspace is not kept with the reports, because ajx could not %s (%s). "+
			"It stays at %s and can hold secrets; delete it when you do not need it%s", r.RunID, not, why, workspace, then))
		return true, nil
	}
	if err != nil {
		return false, util.ErrInterrupted
	}
	if len(names) > 0 {
		all := append(util.Strings(r.State["left_out"]), names...)
		sort.Strings(all)
		r.State["left_out"] = anyList(slices.Compact(all))
		if err := r.save(); err != nil {
			return false, err
		}
		r.Log(fmt.Sprintf("[%s] not kept with the reports, as it can hold secrets: %s. The worker and the checks had all of it; "+
			"--keep-workspace keeps it, outside the reports", r.RunID, leftOutListing(names)))
	}
	return false, nil
}
