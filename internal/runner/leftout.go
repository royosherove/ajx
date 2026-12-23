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

// rulesByName are the rules of the repository at top that name files wherever
// they lie, for a folder below it that git ignores as a whole: `.env`, not
// `/trials/` and not the rule that hides the folder itself.
func rulesByName(top, below string) string {
	parts, out := strings.Split(below, "/"), ""
	files := []string{}
	for n := range parts {
		files = append(files, filepath.Join(top, filepath.Join(parts[:n]...), ".gitignore"))
	}
	for _, file := range append(files, filepath.Join(top, ".git", "info", "exclude")) {
		text, _ := os.ReadFile(file)
		for _, line := range strings.Split(string(text), "\n") {
			rule := strings.TrimRight(strings.TrimSpace(line), "/")
			hides := func(part string) bool { ok, _ := path.Match(rule, part); return ok }
			if rule != "" && !strings.ContainsAny(rule[:1], "#!") && !strings.Contains(rule, "/") && !slices.ContainsFunc(parts, hides) {
				out += line + "\n"
			}
		}
	}
	return out
}

func under(name, folder string) (string, bool) {
	return strings.CutPrefix(name, strings.TrimSuffix(folder, "/")+"/")
}

// look returns the paths in tree, folders whole, that are not kept, and those git tracks.
func (g gitAsker) look(tree string, origins map[string]string, scratch string) (found, tracked map[string]bool, err error) {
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
					more += rulesByName(rules.top, name)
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
	for name := range own.tracked {
		tracked[name] = true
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
				if _, apart := origins[rel]; apart {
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
				for _, rel := range names[name] {
					hit[rel] = true
				}
			}
		}
		for rel := range hit {
			found[rel] = true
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

// digest is the hash of a plain file that is neither tiny nor large; ok is
// false for all else.
func digest(path string, sizes map[int64]bool) (sum [32]byte, size int64, ok bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 8 || st.Size() >= 1<<20 || sizes != nil && !sizes[st.Size()] {
		return sum, 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return sum, 0, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, 0, false
	}
	copy(sum[:], h.Sum(nil))
	return sum, st.Size(), true
}

// leftOut returns the paths of the workspace, folders whole, that are not kept
// with the reports. origins maps a folder of the workspace ("" for all of it)
// to the person's folder it is a copy of.
func leftOut(ctx context.Context, workspace string, origins map[string]string) ([]string, error) {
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
	found, tracked, err := g.look(workspace, origins, scratch)
	if err != nil {
		return nil, err
	}
	// A copy, or a moved file: the worker can have given it another name.
	secret, sizes := map[[32]byte]bool{}, map[int64]bool{}
	for _, origin := range origins {
		there, _, err := g.look(origin, map[string]string{"": origin}, scratch)
		if err != nil {
			return nil, err
		}
		for rel := range there {
			if sum, size, ok := digest(filepath.Join(origin, rel), nil); ok {
				secret[sum], sizes[size] = true, true
			}
		}
	}
	if len(secret) > 0 {
		err = filepath.WalkDir(workspace, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(workspace, path)
			if found[rel] && d.IsDir() {
				return filepath.SkipDir
			}
			if !found[rel] && !tracked[rel] {
				if sum, _, ok := digest(path, sizes); ok && secret[sum] {
					found[rel] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	names := util.SortedKeys(found)
	sort.Strings(names)
	return names, nil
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
	if len(util.List(r.Spec["verify"])) > 0 && ran && r.Status("verify") != "done" {
		waits = append(waits, "verify")
	}
	if len(util.List(r.Spec["teardown"])) > 0 && (r.setupStarted() || ran) && util.Get(r.State, "teardown", "status") != "ok" && !render.TeardownGone(r.State) {
		waits = append(waits, "teardown")
	}
	return waits
}

// leaveOut takes out of the workspace what is not kept with the reports, and
// says so once. stays: that could not be done, so the whole workspace stays
// where it is, outside the reports.
func (r *Run) leaveOut() (stays bool, err error) {
	workspace := util.S(r.paths()["workspace"])
	delete(r.State, "workspace_waits")
	if st, err := os.Lstat(workspace); workspace == "" || err != nil || !st.IsDir() || !r.ownedPath(workspace) {
		return false, nil
	}
	origins := map[string]string{}
	for i, mount := range util.Maps(util.Get(r.State, "environment", "mounts")) {
		if mount["access"] == "write" {
			origins[filepath.Join(".ajx-mounts", fmt.Sprint(i))] = util.S(mount["source"])
		}
	}
	if fixture := util.S(util.Get(r.Spec, "task", "fixture_dir")); fixture != "" {
		origins[""] = fixture
	}
	ctx := r.goctx
	if r.interrupted() { // a stop is being answered: this is part of the clean-up
		ctx = context.WithoutCancel(ctx)
	}
	names, err := leftOut(ctx, workspace, origins)
	if waits := r.stillNeeded(); err == nil && len(names) > 0 && len(waits) > 0 {
		r.State["workspace_waits"] = true
		if err := r.save(); err != nil {
			return false, err
		}
		return false, runtimeErr("%s did not finish well and may need files that are not kept with the reports (%s), so the "+
			"workspace stays at %s until then. Run the trial again with `--runs %s --stages %s,render`",
			strings.Join(waits, " and "), leftOutListing(names), workspace, r.RunID, strings.Join(waits, ","))
	}
	for _, name := range names {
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
		r.Log(fmt.Sprintf("[%s] the workspace is not kept with the reports, because ajx could not take out what your git ignores (%s). "+
			"It stays at %s and can hold secrets; delete it when you do not need it", r.RunID, why, workspace))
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
