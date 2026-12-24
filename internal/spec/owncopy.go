package spec

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// A copied folder can hold the full address of where it came from: the .git
// file of a git worktree or submodule, core.worktree in a git config, the
// scripts of a Python virtual environment. A worker that uses git or pip in
// such a copy works on the person's own repository or environment. OwnCopy
// makes the workspace stand alone right after the fixture was copied; it
// writes in the workspace only. The Python CLI does the same (owncopy.py).

// OwnCopy gives the workspace a git repository and Python environments of its
// own wherever the copied ones lead back to where they came from, and makes a
// link from one starting file to another a link inside the workspace. After an
// error the workspace may still lead there: no worker may start in it.
//
// An environment profile takes no link in its starting folder: there links is
// false, and OwnLinks makes them once the environment is prepared.
func OwnCopy(sp M, workspace string, links bool) error {
	if err := takeOut(sp, workspace); err != nil {
		return err
	}
	return ownCopy{links: links, rest: true}.of(sp, workspace)
}

// OwnLinks makes only the links that OwnCopy left out.
func OwnLinks(sp M, workspace string) error { return ownCopy{links: true}.of(sp, workspace) }

func (c ownCopy) of(sp M, workspace string) error {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	c.fixture, c.workspace, c.typed = Resolve(fixture), Resolve(workspace), filepath.Clean(fixture)
	c.follow()
	return c.walk(c.fixture, c.workspace)
}

type ownCopy struct {
	fixture, workspace string        // resolved
	typed              string        // the fixture as the trial names it
	outside            []outsideCopy // see follow; none is in another one
	targets            []string      // where each link leads, once per link
	links, rest        bool          // what to settle: links; repositories and Python environments
}

// outsideCopy is a file or folder that links lead to and that was not copied at
// its own place, and the one place in the workspace that keeps a copy of it.
type outsideCopy struct{ real, at string }

// counterpart is the workspace's copy of the resolved path, "" for what was not copied.
func (c ownCopy) counterpart(path string) string {
	for _, o := range c.outside {
		if o.at != "" && inside(path, o.real) {
			return filepath.Join(o.at, strings.TrimPrefix(path, o.real))
		}
	}
	if inside(path, c.fixture) {
		return filepath.Join(c.workspace, strings.TrimPrefix(path, c.fixture))
	}
	return ""
}

// follow finds what links lead out to. The first link's place, by name, keeps
// the copy, and relink makes each other link lead there: what is one for the
// person is one in the workspace. Of a folder and one in it, the outer is the copy.
//
// shortcut: files with two names (hard links), a folder mounted at two places
// and links that differ only in case on a Mac are not seen as one.
func (c *ownCopy) follow() {
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	var out []string
	seen := map[string]bool{}
	c.eachLink(c.fixture, c.workspace, func(from, to string) string {
		real := Resolve(from)
		c.targets = append(c.targets, real)
		if inside(real, c.fixture) && exists(filepath.Join(c.workspace, strings.TrimPrefix(real, c.fixture))) || seen[real] {
			return ""
		}
		seen[real], out = true, append(out, real)
		return real
	})
	sort.Strings(out) // an outer folder before what is in it
	for _, real := range out {
		if c.around(real) == nil {
			c.outside = append(c.outside, outsideCopy{real: real})
		}
	}
	c.eachLink(c.fixture, c.workspace, func(from, to string) string {
		real := Resolve(from)
		o := c.around(real)
		if o == nil || o.real != real || o.at != "" {
			return ""
		}
		if step := linkStep(from); inside(step, c.fixture) || c.around(step) != nil {
			if st, err := os.Lstat(step); err == nil && st.Mode()&os.ModeSymlink != 0 && step != from {
				return "" // a link to another link of the starting files: that one keeps the copy
			}
		}
		o.at = to
		return real
	})
}

func (c *ownCopy) around(path string) *outsideCopy {
	for i := range c.outside {
		if inside(path, c.outside[i].real) {
			return &c.outside[i]
		}
	}
	return nil
}

// linkStep is where one step of the link leads, its folder resolved.
func linkStep(link string) string {
	step, _ := os.Readlink(link)
	if !filepath.IsAbs(step) {
		step = filepath.Join(filepath.Dir(link), step)
	}
	return filepath.Join(Resolve(filepath.Dir(step)), filepath.Base(step))
}

// eachLink calls visit for each link below the resolved folder src that was
// copied to dst, by name, and goes on in the folder that visit returns.
func (c ownCopy) eachLink(src, dst string, visit func(from, to string) string) {
	entries, _ := os.ReadDir(src) // what cannot be read was not copied either
	repository := isRepository(dst)
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if _, err := os.Lstat(to); err != nil || e.Name() == ".git" && !isDir(to) {
			continue // left out of the copy; gitFile
		}
		next := ""
		if e.Type()&os.ModeSymlink != 0 {
			next = visit(from, to)
		} else if e.IsDir() {
			next = from
		}
		if next != "" && isDir(next) && !(repository && util.Contains(gitInner, e.Name())) {
			c.eachLink(next, to, visit)
		}
	}
}

// gitInner are the folders of a repository in which no link is looked for.
var gitInner = []string{"objects", "refs", "worktrees"}

func isRepository(dir string) bool {
	return isFile(filepath.Join(dir, "HEAD")) && isDir(filepath.Join(dir, "objects")) && isDir(filepath.Join(dir, "refs"))
}

// reached reports whether a link leads to the folder src, or to one that holds
// it, beside the place of its copy: a program can then see it at another place.
func (c ownCopy) reached(src string) bool {
	ways := 0
	for _, target := range c.targets {
		if inside(src, target) {
			ways++
		}
	}
	if !inside(src, c.fixture) {
		ways-- // the place of the copy
	}
	return ways > 0
}

// LostCopy is why a link of the starting files leads nowhere in the workspace
// while the person's still would, "" for none: the one copy of what several
// links lead to went with the first link's place (`rm -rf a/node_modules`).
func LostCopy(sp M, workspace string) (why string) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	fixture, workspace = Resolve(fixture), Resolve(workspace)
	_ = filepath.WalkDir(workspace, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return nil
		}
		rel, _ := filepath.Rel(workspace, path)
		from := filepath.Join(fixture, rel)
		first := linkStep(path)
		if st, err := os.Lstat(from); err != nil || st.Mode()&os.ModeSymlink == 0 || !inside(first, workspace) {
			return nil
		}
		// One that led to another starting file, or link, leads nowhere for the person too when that goes.
		if _, err := os.Stat(from); err != nil || inside(linkStep(from), fixture) {
			return nil
		}
		at, _ := filepath.Rel(workspace, first)
		why = fmt.Sprintf("%s and %s are links to one place outside your project (%s). The workspace has one copy of it, at %s, and a command there "+
			"removed that, so %s leads nowhere; in your project it still would lead there", at, rel, Resolve(from), at, rel)
		return filepath.SkipAll
	})
	return why
}

// walk visits dst, the copy of the resolved folder src. The copy followed links: relink puts them back.
func (c ownCopy) walk(src, dst string) error {
	if c.rest && isVenv(dst) {
		if err := c.venv(src, dst); err != nil {
			return fmt.Errorf("the starting files hold a Python environment (%s) that ajx cannot give the workspace "+
				"a copy of its own of: %w", src, err)
		}
	}
	unsafe := func(repo string, err error) error {
		return fmt.Errorf("the starting files hold a git repository (%s) that ajx cannot give the workspace a copy "+
			"of its own of; without one the worker's git commands would change yours: %w", repo, err)
	}
	if isRepository(dst) {
		if !c.rest {
			return nil
		}
		if err := c.settleGit(src, dst, "", false); err != nil { // a .git folder, a bare repository
			return unsafe(src, err)
		}
		// Below it: the repositories of submodules, also those not checked out, and worktrees that a tool keeps there.
		parts, err := os.ReadDir(dst)
		if err != nil {
			return err
		}
		for _, e := range parts {
			linked, err := c.relink(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()))
			if err != nil {
				return err
			}
			if linked || !e.IsDir() || util.Contains(gitInner, e.Name()) {
				continue
			}
			if err := c.walk(Resolve(filepath.Join(src, e.Name())), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.Name() == ".git" && !e.IsDir() {
			if !c.rest {
				continue
			}
			if err := c.gitFile(src, dst); err != nil {
				return unsafe(from, err)
			}
		} else if linked, err := c.relink(from, to); err != nil {
			return err
		} else if e.IsDir() && !linked {
			if st, err := os.Lstat(from); err == nil && st.Mode()&os.ModeSymlink != 0 {
				from = Resolve(from)
			}
			if err := c.walk(from, to); err != nil {
				return err
			}
		} else if c.rest && !linked && listName.MatchString(e.Name()) {
			if err := c.ownList(to); err != nil {
				return err
			}
		}
	}
	return nil
}

// relink makes to, the copy of what the link from leads to, a link again when
// the workspace has its own copy of that. Two copies are not one: a program in
// node_modules/.bin finds its files only through the link, and a package of the
// same project that is linked into node_modules would stay as it was before the
// worker's change. Where it cannot be one again, no worker may start.
func (c ownCopy) relink(from, to string) (bool, error) {
	text, err := os.Readlink(from)
	if err != nil || !c.links {
		return false, nil
	}
	st, err := os.Lstat(to)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	was, err := os.Stat(from)
	if err != nil {
		return false, nil
	}
	// The last place first. One step alone leads into a folder outside the fixture that was copied (npm link).
	step := text
	if !filepath.IsAbs(step) {
		step = filepath.Join(filepath.Dir(from), step)
	}
	for _, target := range []string{Resolve(from), filepath.Join(Resolve(filepath.Dir(step)), filepath.Base(step)), step} {
		own := c.counterpart(target)
		if own == "" || inside(to, own) {
			continue
		}
		if there, err := os.Stat(target); err != nil || !os.SameFile(was, there) {
			continue // ".." after a link: another place than it reads
		}
		if now, err := os.Stat(own); err != nil || now.IsDir() != st.IsDir() {
			continue // left out of the copy
		}
		link, err := filepath.Rel(filepath.Dir(to), own)
		if err != nil {
			return false, err
		}
		return true, replaceByLink(to, link)
	}
	if own := c.counterpart(Resolve(from)); own != "" && !inside(to, own) {
		return false, fmt.Errorf("%s in the starting files leads to %s, and so does another link or folder there. ajx cannot make them one "+
			"in the workspace too: a change through one would not be seen through the other", from, Resolve(from))
	}
	return false, nil
}

// replaceByLink puts a link in the place of path, also where the copied folders are read-only.
func replaceByLink(path, link string) error {
	parent := filepath.Dir(path)
	st, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if err := os.Chmod(parent, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	defer os.Chmod(parent, st.Mode().Perm())
	if err := filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			err = os.Chmod(p, 0o700)
		}
		return err
	}); err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	return os.Symlink(link, path)
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// rewrite replaces the text of a copied file, which may be read-only, and keeps its mode.
func rewrite(path, text string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, st.Mode().Perm()|0o200); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, st.Mode().Perm())
}

// ---------------------------------------------------------------- git

// gitOwn reports whether the entry name of a repository belongs to one worktree
// (its index, a merge or rebase at work) or lists others. A worktree's copy takes
// the rest, also what other tools keep there; git's own list is in its path.c.
func gitOwn(name string) bool {
	return name != "HEAD" && gitOwnName.MatchString(name)
}

var gitOwnName = regexp.MustCompile(`^(?:[A-Z_]+|index|sharedindex\..*|config\.worktree|worktrees|modules|rebase-.*|sequencer|fsmonitor--daemon.*)$`)

// gitShared are the parts of a repository that its worktrees share. Only these
// are taken from a bare repository's folder: people keep worktrees, trials and notes beside them.
var gitShared = []string{"HEAD", "annex", "branches", "config", "description", "git-crypt", "hooks", "info", "lfs", "logs", "objects",
	"packed-refs", "refs", "reftable", "remotes", "rr-cache", "shallow", "svn"}

// gitPrivate are the parts below the shared ones that each worktree has for itself.
var gitPrivate = []string{"info/sparse-checkout", "logs/HEAD", "logs/refs/bisect", "logs/refs/rewritten",
	"logs/refs/worktree", "refs/bisect", "refs/rewritten", "refs/worktree"}

// gitFile replaces dst/.git, a file that names a repository elsewhere, by a
// copy of that repository: what the copy of a normal clone has.
func (c ownCopy) gitFile(src, dst string) error {
	file := filepath.Join(dst, ".git")
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	named, ok := strings.CutPrefix(string(text), "gitdir:")
	if !ok {
		return nil
	}
	gitdir := resolveFrom(src, strings.TrimSpace(named))
	if !isDir(gitdir) {
		// Broken for the person too. Written in full: seen from the workspace a relative path may lead to another repository.
		return rewrite(file, "gitdir: "+gitdir+"\n")
	}
	if inside(gitdir, c.fixture) {
		if copied := filepath.Join(c.workspace, strings.TrimPrefix(gitdir, c.fixture)); isDir(copied) {
			return gitInside(copied, dst)
		}
	}
	common := gitdir
	if text, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		common = resolveFrom(gitdir, strings.TrimSpace(string(text)))
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	if common == gitdir { // a submodule, or `git init --separate-git-dir`
		if err := copyRepo(gitdir, "", file, file, func(rel string) bool {
			return rel == "worktrees" || rel == "modules" // copied where they are checked out
		}); err != nil {
			return err
		}
		return c.settleGit(gitdir, file, "..", true)
	}
	base, worktree := file, ".."
	if isDir(filepath.Join(common, "reftable")) {
		// Branches and each worktree's HEAD are in binary tables that cannot be merged: keep both, as git does.
		base, worktree = filepath.Join(file, "common"), "../.."
	}
	if err := copyRepo(common, gitdir, base, file, func(rel string) bool {
		top, _, _ := strings.Cut(rel, "/")
		return gitOwn(rel) || util.Contains(gitPrivate, rel) ||
			!strings.HasPrefix(filepath.Base(common), ".") && !util.Contains(gitShared, top)
	}); err != nil {
		return err
	}
	if base != file {
		if err := os.WriteFile(filepath.Join(file, "commondir"), []byte("common\n"), 0o644); err != nil {
			return err
		}
		if err := c.settleGit(gitdir, file, "..", true); err != nil { // its own config.worktree
			return err
		}
	}
	return c.settleGit(common, base, worktree, true)
}

func resolveFrom(dir, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return Resolve(path)
}

// gitInside points dst/.git at copied, the workspace's own copy of the repository it named.
func gitInside(copied, dst string) error {
	file := filepath.Join(dst, ".git")
	rel, err := filepath.Rel(dst, copied)
	if err != nil {
		return err
	}
	if back := filepath.Join(copied, "gitdir"); isFile(back) { // a worktree: git keeps the way back too
		if err := rewrite(back, file+"\n"); err != nil {
			return err
		}
	}
	return rewrite(file, "gitdir: "+rel+"\n")
}

// copyRepo copies the repository common to base and, for a worktree, its own
// part gitdir to file. The person may commit meanwhile, so what names objects is
// copied before the objects, and a file that went away (a repack) means one more try.
func copyRepo(common, gitdir, base, file string, leaveOut func(rel string) bool) error {
	passing := func(rel string) bool { // files of a git command that is at work
		name := filepath.Base(rel)
		return strings.HasPrefix(name, "tmp_obj_") || strings.HasSuffix(name, ".lock")
	}
	var err error
	for try := 0; try < 3; try++ {
		if err = copyInto(common, base, "", func(rel string) bool {
			// A folder with a .git of its own is one more worktree, put there by a tool.
			_, err := os.Lstat(filepath.Join(common, rel, ".git"))
			return err == nil || rel == "objects" || passing(rel) || leaveOut(rel)
		}); err == nil && gitdir != "" {
			// A submodule of the worktree is copied where it is checked out.
			err = copyInto(gitdir, file, "", func(rel string) bool {
				return util.Contains([]string{"commondir", "gitdir", "locked", "modules"}, rel) || passing(rel)
			})
		}
		if err == nil {
			err = copyInto(common, base, "objects", passing)
		}
		if err == nil {
			return nil
		}
	}
	return err
}

var (
	gitSection = regexp.MustCompile(`(?m)^\x{FEFF}?[ \t]*\[([^\]\n]*)\]`)
	gitCore    = regexp.MustCompile(`(?im)^(\x{FEFF}?[ \t]*(?:\[[^\]\n]*\][ \t]*)?)(worktree|bare|hooksPath)[ \t]*(?:=((?:\\\r?\n|\\.|[^\\\n])*))?$`)
)

// settleCore gives core.worktree, core.bare and core.hooksPath in the text of a git config the
// values that change returns; "" leaves one as it is.
func settleCore(text string, change func(key, value string) string) string {
	out, last := "", 0
	for _, m := range gitCore.FindAllStringSubmatchIndex(text, -1) {
		sections := gitSection.FindAllStringSubmatch(text[:m[3]], -1)
		if len(sections) == 0 || !strings.EqualFold(strings.TrimSpace(sections[len(sections)-1][1]), "core") {
			continue
		}
		key, value := strings.ToLower(text[m[4]:m[5]]), ""
		if m[6] >= 0 {
			value = strings.TrimSpace(text[m[6]:m[7]])
		}
		if to := change(key, value); to != "" {
			out, last = out+text[last:m[3]]+key+" = "+to, m[1]
		}
	}
	return out + text[last:]
}

// settleGit makes the settings of dst, the copy of the repository src, describe
// the copy: its files and hooks are in the workspace, and an object store it
// borrows from is still found. moved: dst has another place in the workspace
// than src has in the fixture, and its files are in worktree (seen from dst). Where no setting leads elsewhere, as in
// a normal clone, nothing is written.
func (c ownCopy) settleGit(src, dst, worktree string, moved bool) error {
	for _, name := range []string{"config", "config.worktree"} {
		path := filepath.Join(dst, name)
		text, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		settled := settleCore(string(text), func(key, value string) string {
			if key == "bare" {
				if moved && !strings.EqualFold(value, "false") {
					return "false"
				}
				return ""
			}
			value = strings.Trim(value, `"`)
			place := filepath.Clean(value)
			if key == "hookspath" {
				if !filepath.IsAbs(place) {
					return ""
				}
				for _, place := range []string{place, Resolve(place)} { // the folder, or the way to it, may be a link
					if inside(place, src) {
						return filepath.Join(dst, strings.TrimPrefix(place, src))
					} else if inside(place, c.fixture) {
						return filepath.Join(c.workspace, strings.TrimPrefix(place, c.fixture))
					}
				}
				return ""
			}
			if !moved {
				if worktree = ".."; inside(place, c.fixture) {
					if rel, err := filepath.Rel(dst, filepath.Join(c.workspace, strings.TrimPrefix(place, c.fixture))); err == nil {
						worktree = rel
					}
				}
			}
			if !filepath.IsAbs(place) {
				place = filepath.Join(dst, place)
			}
			if _, err := os.Stat(place); err != nil && !moved && !strings.ContainsAny(value, `\"#;`) {
				return "" // git cannot work there either: a repository kept as test data stays as it is
			}
			if place != filepath.Join(dst, worktree) && (moved || !inside(place, c.workspace)) || strings.ContainsAny(value, `\"#;`) {
				return worktree
			}
			return ""
		})
		if settled != string(text) {
			if err := rewrite(path, settled); err != nil {
				return err
			}
		}
	}
	// A worktree that is not in the workspace is the person's: `git worktree repair` would take it over.
	trees := filepath.Join(dst, "worktrees")
	entries, err := os.ReadDir(trees)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		back, err := os.ReadFile(filepath.Join(src, "worktrees", e.Name(), "gitdir"))
		if err == nil {
			place := filepath.Dir(resolveFrom(filepath.Join(src, "worktrees", e.Name()), strings.TrimSpace(string(back))))
			if inside(place, c.fixture) && isFile(filepath.Join(c.workspace, strings.TrimPrefix(place, c.fixture), ".git")) {
				continue
			}
			if !isDir(place) {
				continue // of nobody: a repository kept as test data stays as it is
			}
		}
		if err := os.RemoveAll(filepath.Join(trees, e.Name())); err != nil {
			return err
		}
	}
	path := filepath.Join(dst, "objects", "info", "alternates")
	text, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	lines := strings.Split(string(text), "\n")
	for i, line := range lines {
		if line != "" && !strings.ContainsAny(line[:1], `/#"`) && (moved || !isDir(filepath.Join(dst, "objects", line))) &&
			isDir(filepath.Join(src, "objects", line)) {
			lines[i] = filepath.Join(src, "objects", line)
		}
	}
	if settled := strings.Join(lines, "\n"); settled != string(text) {
		return rewrite(path, settled)
	}
	return nil
}

// copyInto adds the files below src/rel to dst/rel. leaveOut takes a path below
// src, with "/". A socket or a pipe (git's file monitor keeps one) is not copied.
func copyInto(src, dst, rel string, leaveOut func(rel string) bool) error {
	entries, err := os.ReadDir(filepath.Join(src, rel))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dst, rel), 0o755); err != nil {
		return err
	}
	if st, err := os.Stat(filepath.Join(src, rel)); err == nil {
		_ = os.Chmod(filepath.Join(dst, rel), st.Mode().Perm()|0o700)
	}
	for _, e := range entries {
		name := strings.TrimPrefix(rel+"/"+e.Name(), "/")
		if leaveOut(name) {
			continue
		}
		st, err := os.Stat(filepath.Join(src, name))
		if _, linked := os.Readlink(filepath.Join(src, name)); err != nil && linked == nil {
			continue // a link that leads nowhere, for example to a hook that is gone
		}
		if err != nil {
			return err
		}
		if st.IsDir() {
			err = copyInto(src, dst, name, leaveOut)
		} else if st.Mode().IsRegular() {
			err = copyOne(filepath.Join(src, name), filepath.Join(dst, name), st)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func copyOne(src, dst string, st os.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	_ = os.Remove(dst) // the shared HEAD, when the worktree's own follows
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
	return os.Chmod(dst, st.Mode().Perm())
}

// ---------------------------------------------------------------- Python environments

var (
	// The two first lines pip and uv write into a program in bin/; the second kind is for a long path.
	venvShebang = regexp.MustCompile(`\A#!(/[^\n]*?)/bin/(python[\w.]*)([^\n]*)\n`)
	venvExec    = regexp.MustCompile(`\A#!/bin/sh\n'''exec' "?(/[^\n"]*?)/bin/(python[\w.]*)"?([^\n]*)\n`)
	// VIRTUAL_ENV in the activate script of venv, virtualenv and uv.
	venvAssign = regexp.MustCompile(`(?m)^([ \t]*(?:export[ \t]+)?VIRTUAL_ENV=)["']?(.*?)["']?[ \t]*$`)
)

const venvBeside = "#!/bin/sh\n'''exec' \"$(dirname -- \"$(realpath -- \"$0\")\")\"/"

// venvTextFirst is a program that needs its first line or its docstring where it is: venvBeside is a text to Python.
var venvTextFirst = regexp.MustCompile(`\A(?:[ \t\f]*#[^\n]*coding[:=]|(?:[ \t\f]*(?:#[^\n]*)?\r?\n)*[rRuU]?["'])`)

func isVenv(dir string) bool {
	return isFile(filepath.Join(dir, "pyvenv.cfg")) || isDir(filepath.Join(dir, "conda-meta"))
}

// venv makes the programs and activate scripts in dst/bin use dst: they hold the
// full path of the environment they were made for. A program finds its Python
// beside itself and activate looks for the environment, so both still work
// where the workspace is archived or mounted.
func (c ownCopy) venv(src, dst string) error {
	if err := c.editable(src, dst); err != nil {
		return err
	}
	bin := filepath.Join(dst, "bin")
	st, err := os.Stat(bin)
	if err != nil || !st.IsDir() {
		return nil
	}
	if err := os.Chmod(bin, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	defer os.Chmod(bin, st.Mode().Perm())
	entries, err := os.ReadDir(bin)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(c.workspace, dst)
	if err != nil {
		return err
	}
	quoted := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	mark := "# ajx: the environment of workspace " + filepath.Base(c.workspace)
	own := filepath.Join(c.fixture, rel)
	roots := []string{src, own} // the names the scripts have for the environment they were made for
	texts := map[string]string{}
	for _, e := range entries {
		path := filepath.Join(bin, e.Name())
		st, err := e.Info()
		if err != nil {
			return err
		}
		if link, err := os.Readlink(filepath.Join(src, "bin", e.Name())); err == nil && strings.HasPrefix(e.Name(), "python") && !e.IsDir() {
			// The interpreter as a link again, as the environment has it: a copied one does not always find its library.
			if filepath.Base(link) != link {
				if link = resolveFrom(filepath.Join(src, "bin"), filepath.Dir(link)) + "/" + filepath.Base(link); inside(link, c.fixture) {
					if link, err = filepath.Rel(bin, filepath.Join(c.workspace, strings.TrimPrefix(link, c.fixture))); err != nil {
						return err
					}
				}
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			if err := os.Symlink(link, path); err != nil {
				return err
			}
			continue
		}
		if !st.Mode().IsRegular() || st.Size() > 1<<20 {
			continue // a compiled program
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		text := string(data)
		texts[path] = text
		if e.Name() == "activate" {
			for _, assign := range venvAssign.FindAllStringSubmatch(text, -1) {
				if filepath.IsAbs(assign[2]) {
					roots = append(roots, assign[2])
				}
			}
		}
		if m := venvProgram(text); m != nil && (Resolve(m[1]) == src || filepath.Clean(m[1]) == own) {
			roots = append(roots, m[1])
		}
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for i, root := range roots {
		roots[i] = regexp.QuoteMeta(root)
	}
	old := regexp.MustCompile(`(?:` + strings.Join(roots, "|") + `)([^\w.-]|$)`)
	named := func(text string) string {
		return old.ReplaceAllString(text, strings.ReplaceAll(dst, "$", "$$")+"${1}")
	}
	for path, before := range texts {
		// What is only named (activate.csh, activate.fish) is named in full: these cannot look for themselves.
		text := named(before)
		if filepath.Base(path) == "activate" && text != before {
			text = mark + "\n" + `if [ -n "${BASH_SOURCE:-}" ]; then _ajx_venv=$(CDPATH= cd -- "$(dirname -- "$BASH_SOURCE")/.." && pwd)
elif [ -n "${ZSH_VERSION:-}" ]; then eval '_ajx_venv=${(%):-%x}'; _ajx_venv=$(CDPATH= cd -- "$(dirname -- "$_ajx_venv")/.." && pwd)
else
    _ajx_venv=` + quoted(dst) + `; _ajx_dir=$PWD
    while ! grep -qsF ` + quoted(mark) + ` "$_ajx_venv/bin/activate"; do
        if [ -z "$_ajx_dir" ]; then echo "activate: change to the workspace of this environment first" >&2; return 1; fi
        _ajx_venv=$_ajx_dir/` + quoted(rel) + `; _ajx_dir=${_ajx_dir%/*}
    done
fi
` + venvAssign.ReplaceAllString(text, `${1}"$$_ajx_venv"`)
		}
		if m := venvProgram(before); m != nil && isVenv(m[1]) {
			made := Resolve(m[1])
			if made == src || filepath.Clean(m[1]) == own {
				made = own
			}
			if inside(made, c.fixture) { // else a program of an environment elsewhere, as pipx makes
				python := filepath.Join(c.workspace, strings.TrimPrefix(made, c.fixture), "bin", m[2])
				if !isFile(python) {
					python = filepath.Join(filepath.Dir(python), "python")
				}
				body := before[len(m[0]):]
				if m[4] == "" && venvTextFirst.MatchString(body) && !strings.Contains(python, " ") && len(python) < 250 {
					// shortcut: such a program stops working when the workspace is archived.
					text = "#!" + python + m[3] + "\n" + named(body)
				} else {
					if python, err = filepath.Rel(bin, python); err != nil {
						return err
					}
					if m[4] == "" {
						m[3] += " \"$0\" \"$@\"\n' '''"
					}
					text = venvBeside + python + m[3] + "\n" + named(body)
				}
			}
		}
		if text != before {
			if err := rewrite(path, text); err != nil {
				return err
			}
		}
	}
	return nil
}

// absLiteral is a full path as Python writes it into a program.
var absLiteral = regexp.MustCompile(`'(/[^'\\\n]*)'|"(/[^"\\\n]*)"`)

// editable makes a package that was installed to be edited (`pip install -e .`,
// `uv sync`) come from the workspace. Such an install is the full path of the
// project's source in site-packages: a check would import the person's own code
// and never the worker's. The path is written as seen from the file, so it
// holds where the workspace is archived.
func (c ownCopy) editable(src, dst string) error {
	// An environment that was copied by hand into the starting files names the project it was made in.
	rel, err := filepath.Rel(c.workspace, dst)
	if err != nil {
		return err
	}
	made := venvMadeAt(src, rel)
	own := func(path string) string {
		if !filepath.IsAbs(path) {
			return ""
		}
		if copied := c.counterpart(Resolve(path)); copied != "" {
			return copied
		}
		if path = filepath.Clean(path); made != "" && inside(path, made) {
			copied := filepath.Join(c.workspace, strings.TrimPrefix(path, made))
			if _, err := os.Stat(copied); err == nil {
				return copied
			}
		}
		return ""
	}
	for _, file := range siteFiles(dst) {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		site, code := filepath.Dir(file), strings.HasSuffix(file, ".py")
		literal := func(line string) string {
			return absLiteral.ReplaceAllStringFunc(line, func(quoted string) string {
				copied := own(quoted[1 : len(quoted)-1])
				if copied == "" {
					return quoted
				}
				rel, err := filepath.Rel(site, copied)
				if !code || err != nil {
					// shortcut: a line of code in a .pth file does not know its file, so it holds only until the archive.
					return Repr(copied)
				}
				return "__import__('os').path.realpath(__file__ + " + Repr("/../"+rel) + ")"
			})
		}
		lines := strings.SplitAfter(string(data), "\n")
		for i, line := range lines {
			path := strings.TrimRight(line, " \t\r\n")
			if code || strings.HasPrefix(line, "import ") || strings.HasPrefix(line, "import\t") {
				lines[i] = literal(line)
			} else if copied := own(path); copied != "" {
				rel, err := filepath.Rel(site, copied)
				if err != nil {
					return err
				}
				if strings.HasSuffix(file, ".egg-link") {
					rel = copied // pip compares it, as text, with the full path of what is installed
				} else if c.reached(src) {
					// Python would read ".." as seen from the link.
					rel = "import os, sys; sys.path.append(os.path.realpath(os.path.join(sys._getframe(1).f_locals['sitedir'], " + Repr(rel) + ")))"
				}
				lines[i] = rel + line[len(path):]
			}
		}
		if text := strings.Join(lines, ""); text != string(data) {
			if err := rewrite(file, text); err != nil {
				return err
			}
		}
	}
	return nil
}

// siteFiles are the files in an environment's site-packages that say where an
// editable install has its source: path files, and the finders that setuptools,
// hatch, pdm, meson-python and scikit-build write.
func siteFiles(venv string) []string {
	var out []string
	versions, _ := os.ReadDir(filepath.Join(venv, "lib"))
	for _, v := range versions {
		if !strings.HasPrefix(v.Name(), "python") && !strings.HasPrefix(v.Name(), "pypy") {
			continue
		}
		site := filepath.Join(venv, "lib", v.Name(), "site-packages")
		files, _ := os.ReadDir(site)
		for _, f := range files {
			name := f.Name()
			if ext := filepath.Ext(name); f.Type().IsRegular() && (ext == ".pth" || ext == ".egg-link" || ext == ".py" && strings.Contains(name, "editable")) {
				out = append(out, filepath.Join(site, name))
			}
		}
	}
	return out
}

// venvProgram reads the first lines of a program made for an environment: all of
// them, the environment, its Python, the rest of the line, and "exec" for the second kind.
func venvProgram(text string) []string {
	if m := venvShebang.FindStringSubmatch(text); m != nil {
		return append(m, "")
	}
	if m := venvExec.FindStringSubmatch(text); m != nil {
		return append(m, "exec")
	}
	return nil
}

// ---------------------------------------------------------------- the worker's variables

// OwnEnv adds to env, the variables of a command that works in workspace, what
// keeps git and pip there. Git does not look for a repository above the
// workspace: with a workspace_root inside a repository it would take the
// person's. A Python environment on the PATH that was copied along is the copy;
// inherits says that the command gets the person's variables, but for those in
// drop: what they name in the starting files is the copy too (ownVars).
func OwnEnv(sp M, workspace string, env map[string]string, inherits bool, drop []string) {
	value := func(name string) string {
		if v, ok := env[name]; ok || !inherits {
			return v
		}
		return os.Getenv(name)
	}
	above := filepath.Dir(workspace)
	ceilings := above + ":" + filepath.Dir(above)
	if more := value("GIT_CEILING_DIRECTORIES"); more != "" && more != ceilings {
		ceilings += ":" + more
	}
	env["GIT_CEILING_DIRECTORIES"] = ceilings
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return
	}
	if inherits {
		ownVars(sp, fixture, workspace, env, drop)
	}
	fixture = Resolve(fixture)
	// copied is the workspace's copy of an environment in the fixture, "" for any other
	// folder. The environment itself may be a link: the copy follows it. made: uv
	// makes the environment there when there is none.
	copied := func(venv string, made bool) string {
		if !filepath.IsAbs(venv) {
			return ""
		}
		place := filepath.Join(Resolve(filepath.Dir(venv)), filepath.Base(venv))
		if inside(place, workspace) {
			return "" // the copy itself, when the workspace is inside the fixture
		}
		if !inside(place, fixture) {
			// activate gives the real place of an environment that is a link in the fixture.
			// shortcut: only links directly in the fixture are looked at; walk it when deeper ones matter.
			real := Resolve(venv)
			entries, _ := os.ReadDir(fixture)
			for _, e := range entries {
				if link := filepath.Join(fixture, e.Name()); e.Type()&os.ModeSymlink != 0 && Resolve(link) == real {
					place = link
					break
				}
			}
		}
		// The worker may have removed the copy: that is no way back to the person's.
		if own := filepath.Join(workspace, strings.TrimPrefix(place, fixture)); inside(place, fixture) && (made || isVenv(own) || isVenv(place)) {
			return own
		}
		return ""
	}
	for _, name := range []string{"VIRTUAL_ENV", "CONDA_PREFIX", "UV_PROJECT_ENVIRONMENT"} {
		if own := copied(value(name), name == "UV_PROJECT_ENVIRONMENT"); own != "" {
			env[name] = own
		}
	}
	dirs, changed := strings.Split(value("PATH"), ":"), false
	for i, dir := range dirs {
		dir = strings.TrimRight(dir, "/")
		if own := copied(filepath.Dir(dir), false); own != "" && filepath.Base(dir) == "bin" {
			dirs[i], changed = filepath.Join(own, "bin"), true
		}
	}
	if changed {
		env["PATH"] = strings.Join(dirs, ":")
	}
}
