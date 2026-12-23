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
// own wherever the copied ones lead back to where they came from. After an
// error the workspace may still lead there: no worker may start in it.
func OwnCopy(sp M, workspace string) error {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	c := ownCopy{fixture: Resolve(fixture), workspace: Resolve(workspace)}
	return c.walk(c.fixture, c.workspace)
}

type ownCopy struct{ fixture, workspace string } // resolved

// walk visits dst, the copy of the resolved folder src. The copy follows links, so dst holds none.
func (c ownCopy) walk(src, dst string) error {
	if isFile(filepath.Join(dst, "pyvenv.cfg")) || isDir(filepath.Join(dst, "conda-meta")) {
		if err := c.venv(src, dst); err != nil {
			return fmt.Errorf("the starting files hold a Python environment (%s) that ajx cannot give the workspace "+
				"a copy of its own of: %w", src, err)
		}
		return nil
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.Name() == ".git" {
			if e.IsDir() {
				err = c.settleGit(Resolve(from), to, "..", false)
			} else {
				err = c.gitFile(src, dst)
			}
			if err != nil {
				return fmt.Errorf("the starting files hold a git repository (%s) that ajx cannot give the workspace a copy "+
					"of its own of; without one the worker's git commands would change yours: %w", from, err)
			}
		} else if e.IsDir() {
			if st, err := os.Lstat(from); err == nil && st.Mode()&os.ModeSymlink != 0 {
				from = Resolve(from)
			}
			if err := c.walk(from, to); err != nil {
				return err
			}
		}
	}
	return nil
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

// gitShared are the parts of a repository that all its worktrees share (git's
// own list, in its path.c), without "worktrees": the copy has one worktree.
var gitShared = []string{"HEAD", "annex", "branches", "config", "description", "hooks", "info", "lfs", "logs", "objects",
	"packed-refs", "refs", "reftable", "remotes", "rr-cache", "shallow", "svn"}

// gitPrivate are the parts below those that each worktree has for itself.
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
			return c.gitInside(gitdir, copied, dst)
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
		if err := copyInto(gitdir, file, "", func(rel string) bool { return rel == "worktrees" }); err != nil {
			return err
		}
		return c.settleGit(gitdir, file, "..", true)
	}
	base, worktree := file, ".."
	if isDir(filepath.Join(common, "reftable")) {
		// Branches and each worktree's HEAD are in binary tables that cannot be merged: keep both, as git does.
		base, worktree = filepath.Join(file, "common"), "../.."
	}
	if err := copyInto(common, base, "", func(rel string) bool {
		top, _, _ := strings.Cut(rel, "/")
		return !util.Contains(gitShared, top) || util.Contains(gitPrivate, rel)
	}); err != nil {
		return err
	}
	// A submodule of the worktree is copied where it is checked out.
	if err := copyInto(gitdir, file, "", func(rel string) bool {
		return util.Contains([]string{"commondir", "gitdir", "locked", "modules"}, rel)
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

// gitInside points dst/.git at copied, the workspace's own copy of the repository gitdir.
func (c ownCopy) gitInside(gitdir, copied, dst string) error {
	file := filepath.Join(dst, ".git")
	rel, err := filepath.Rel(dst, copied)
	if err != nil {
		return err
	}
	if err := rewrite(file, "gitdir: "+rel+"\n"); err != nil {
		return err
	}
	if back := filepath.Join(copied, "gitdir"); isFile(back) { // a worktree: git keeps the way back too
		return rewrite(back, file+"\n")
	}
	worktree, err := filepath.Rel(copied, dst)
	if err != nil {
		return err
	}
	return c.settleGit(gitdir, copied, worktree, false)
}

var (
	gitWorktreeKey = regexp.MustCompile(`(?im)^[^#;\n]*\bworktree[ \t]*=([^\n]*)$`)
	gitBareKey     = regexp.MustCompile(`(?im)^[^#;\n]*\bbare\b[ \t]*(?:=([^\n]*))?$`)
)

// settleGit makes the settings of dst, the copy of the repository src, describe
// the copy: its files are in the folder worktree (seen from dst), and an object
// store it borrows from is still found. moved: dst has another place in the
// workspace than src has in the fixture. Where no setting leads elsewhere, as in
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
		add := ""
		for _, m := range gitWorktreeKey.FindAllStringSubmatch(string(text), -1) {
			value := strings.Trim(strings.TrimSpace(m[1]), `"`)
			place := filepath.Clean(value)
			if !filepath.IsAbs(place) {
				place = filepath.Join(dst, place)
			}
			if place != filepath.Join(dst, worktree) && (moved || !inside(place, c.workspace)) || strings.ContainsAny(value, `\"#;`) {
				add = "\tworktree = " + worktree + "\n"
			}
		}
		for _, m := range gitBareKey.FindAllStringSubmatch(string(text), -1) {
			if moved && !strings.EqualFold(strings.TrimSpace(m[1]), "false") {
				add += "\tbare = false\n"
				break
			}
		}
		if add != "" { // the last value of a setting counts
			if err := rewrite(path, string(text)+"\n[core]\n"+add); err != nil {
				return err
			}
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
		if line != "" && !strings.ContainsAny(line[:1], `/#"`) && (moved || !isDir(filepath.Join(dst, "objects", line))) {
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
	for _, e := range entries {
		name := strings.TrimPrefix(rel+"/"+e.Name(), "/")
		if leaveOut(name) {
			continue
		}
		st, err := os.Stat(filepath.Join(src, name))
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

// venv makes the programs and activate scripts in dst/bin use dst: they hold the
// full path of the environment they were made for. A program finds its Python
// beside itself and activate looks for the environment, so both still work
// where the workspace is archived or mounted.
func (c ownCopy) venv(src, dst string) error {
	bin := filepath.Join(dst, "bin")
	entries, err := os.ReadDir(bin)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	rel := strings.TrimPrefix(dst, c.workspace+"/")
	roots := []string{src, filepath.Join(c.fixture, rel)} // the names the scripts have for the environment they were made for
	texts := map[string]string{}
	for _, e := range entries {
		path := filepath.Join(bin, e.Name())
		st, err := e.Info()
		if err != nil {
			return err
		}
		if link, err := os.Readlink(filepath.Join(src, "bin", e.Name())); err == nil && strings.HasPrefix(e.Name(), "python") {
			// The interpreter as a link again, as the environment has it: a copied one does not always find its library.
			if filepath.Base(link) != link {
				if link = resolveFrom(filepath.Join(src, "bin"), filepath.Dir(link)) + "/" + filepath.Base(link); inside(link, c.fixture) {
					link = filepath.Join(c.workspace, strings.TrimPrefix(link, c.fixture))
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
		if m := venvAssign.FindAllStringSubmatch(text, -1); e.Name() == "activate" && len(m) > 0 {
			moved := false
			for _, assign := range m {
				if filepath.IsAbs(assign[2]) {
					roots, moved = append(roots, assign[2]), true
				}
			}
			if moved {
				quoted := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
				text = "# Written by ajx: this copy does not lead to the environment it was copied from.\n" +
					"_ajx_venv=" + quoted(dst) + "; _ajx_dir=$PWD\n" +
					`while [ ! -f "$_ajx_venv/bin/activate" ] && [ -n "$_ajx_dir" ]; do _ajx_venv=$_ajx_dir/` + quoted(rel) +
					"; _ajx_dir=${_ajx_dir%/*}; done\n" + venvAssign.ReplaceAllString(text, `${1}"$$_ajx_venv"`)
			}
		}
		texts[path] = text
		m, rest := venvShebang.FindStringSubmatch(text), " \"$0\" \"$@\"\n' '''\n"
		if m == nil {
			m, rest = venvExec.FindStringSubmatch(text), "\n"
		}
		if m == nil || !(isFile(filepath.Join(m[1], "pyvenv.cfg")) || isDir(filepath.Join(m[1], "conda-meta"))) {
			continue
		}
		python := m[2]
		if !isFile(filepath.Join(bin, python)) {
			python = "python"
		}
		roots = append(roots, m[1])
		texts[path] = venvBeside + python + m[3] + rest + text[len(m[0]):]
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for i, root := range roots {
		roots[i] = regexp.QuoteMeta(root)
	}
	old := regexp.MustCompile(`(?:` + strings.Join(roots, "|") + `)([^\w.-]|$)`)
	for path, text := range texts {
		// What is left (activate.csh, activate.fish) is named in full: these cannot look for themselves.
		text = old.ReplaceAllString(text, strings.ReplaceAll(dst, "$", "$$")+"${1}")
		if data, err := os.ReadFile(path); err != nil {
			return err
		} else if string(data) != text {
			if err := rewrite(path, text); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- the worker's variables

// OwnEnv adds to env, the variables of a command that works in workspace, what
// keeps git and pip there. Git does not look for a repository above the
// workspace: with a workspace_root inside a repository it would take the
// person's. A Python environment that is active for the person and was copied
// along is the copy; inherits says that the command gets the person's variables.
func OwnEnv(sp M, workspace string, env map[string]string, inherits bool) {
	value := func(name string) string {
		if v, ok := env[name]; ok || !inherits {
			return v
		}
		return os.Getenv(name)
	}
	above := filepath.Dir(workspace)
	ceilings := above + ":" + filepath.Dir(above)
	if more := value("GIT_CEILING_DIRECTORIES"); more != "" {
		ceilings += ":" + more
	}
	fixture, venv := util.S(util.Get(sp, "task", "fixture_dir")), value("VIRTUAL_ENV")
	env["GIT_CEILING_DIRECTORIES"] = ceilings
	if fixture == "" || !filepath.IsAbs(venv) {
		return
	}
	// The environment itself may be a link: the copy follows it.
	place, fixture := filepath.Join(Resolve(filepath.Dir(venv)), filepath.Base(venv)), Resolve(fixture)
	if _, own := env["VIRTUAL_ENV"]; own || !inside(place, fixture) {
		return
	}
	copied, bin := filepath.Join(workspace, strings.TrimPrefix(place, fixture)), Resolve(filepath.Join(venv, "bin"))
	if !isFile(filepath.Join(copied, "pyvenv.cfg")) {
		return
	}
	dirs := strings.Split(value("PATH"), ":")
	for i, dir := range dirs {
		if dir != "" && Resolve(dir) == bin {
			dirs[i] = filepath.Join(copied, "bin")
		}
	}
	env["VIRTUAL_ENV"], env["PATH"] = copied, strings.Join(dirs, ":")
}
