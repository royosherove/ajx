package spec

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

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
// false, and OwnLinks makes them once the environment is prepared. left: the records of the person's running helpers, which it left out.
func OwnCopy(sp M, workspace string, links bool) (left []string, err error) {
	return OwnCopyUntil(context.Background(), sp, workspace, links)
}

// OwnCopyUntil is OwnCopy that a stop ends.
func OwnCopyUntil(ctx context.Context, sp M, workspace string, links bool) (left []string, err error) {
	if err := takeOut(sp, workspace); err != nil {
		return nil, err
	}
	made := &madeInCopy{}
	err = ownCopy{stop: ctx, links: links, rest: true, made: made, leaveOut: FixtureLeavesOut(sp)}.of(sp, workspace)
	sort.Strings(made.left)
	return made.left, err
}

// OwnLinks makes only the links that OwnCopy left out.
func OwnLinks(sp M, workspace string) error {
	return ownCopy{stop: context.Background(), links: true, made: &madeInCopy{}}.of(sp, workspace)
}

func (c ownCopy) of(sp M, workspace string) error {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	c.fixture, c.workspace, c.typed = Resolve(fixture), Resolve(workspace), filepath.Clean(fixture)
	if err := c.walk(c.fixture, c.workspace); err != nil {
		return err
	}
	return c.settled()
}

// soon is when a git command in a workspace is given up.
func soon() time.Time { return time.Now().Add(20 * time.Second) }

// settled is done when every link is in its place. A link gets the text it has in the
// starting files where that leads to the same thing, and git's index the times
// of the copied files: else git calls untouched files changed.
func (c ownCopy) settled() error {
	for _, l := range c.made.links {
		now, err := os.Stat(l.at)
		if err != nil || filepath.IsAbs(l.text) {
			continue
		}
		if there, err := os.Stat(filepath.Dir(l.at) + "/" + l.text); err == nil && os.SameFile(now, there) {
			if err := c.replaceByLink(l.at, l.text); err != nil {
				return err
			}
		}
	}
	for _, repo := range c.made.repos {
		if c.links && isFile(filepath.Join(repo.from, ".git")) {
			if err := c.linkedHooks(repo.from, repo.at); err != nil {
				return err
			}
		}
	}
	if c.rest {
		for _, repo := range c.made.repos {
			c.trackedCaches(repo.from, repo.at)
		}
		if err := c.keepTimes(); err != nil { // before git notes them
			return err
		}
	}
	for _, repo := range c.made.repos {
		top := repo.at
		if c.links {
			args := []string{"-c", "core.hooksPath=" + os.DevNull}
			// No program of the project starts for this. shortcut: files with a filter (Git LFS) still look changed to `git diff-index`.
			named, _ := askGit(top, soon(), "", "config", "-z", "--name-only", "--get-regexp", `^filter\..*\.(clean|process|required)$`)
			for _, name := range strings.Split(named, "\x00") {
				if strings.HasSuffix(name, ".required") {
					name += "=false"
				} else if name != "" {
					name += "="
				}
				if name != "" {
					args = append(args, "-c", name)
				}
			}
			said, _ := askGit(top, soon(), "", "rev-parse", "--git-path", "index.lock")
			lock, index := strings.TrimSpace(said), ""
			if lock != "" {
				lock = resolveFrom(top, lock)
				index = strings.TrimSuffix(lock, ".lock")
			}
			ofIndex, none := os.Stat(index)
			ofFolder, gone := os.Stat(filepath.Dir(index))
			askGit(top, soon(), "", append(args, "update-index", "-q", "--refresh")...)
			if lock != "" { // it took too long
				_ = os.Remove(lock)
			}
			if none == nil && gone == nil {
				setTime(index, ofIndex)
				setTime(filepath.Dir(index), ofFolder)
			}
		}
	}
	return nil
}

// trackedCaches brings the files in __pycache__ that git tracks: the copy leaves those folders out, and git would call them deleted.
// What cannot be brought is said by ChangedByTheCopy.
func (c ownCopy) trackedCaches(from, top string) {
	missing, _ := askGit(top, soon(), "", "ls-files", "-d", "-z")
	for _, name := range strings.Split(missing, "\x00") {
		cache, other := false, false // on the way to it: a folder of that name, another one that the copy leaves out
		for dir := filepath.Dir(name); name != "" && dir != "."; dir = filepath.Dir(dir) {
			if filepath.Base(dir) == pythonCache {
				cache = true
			} else if c.leaveOut(filepath.Join(from, dir)) {
				other = true
			}
		}
		if st, err := os.Lstat(filepath.Join(from, name)); err == nil && st.Mode().IsRegular() && cache && !other {
			_ = os.MkdirAll(filepath.Join(top, filepath.Dir(name)), 0o755)
			_ = copyOne(filepath.Join(from, name), filepath.Join(top, name), st)
		}
	}
}

// keepTimes gives what ajx wrote, removed or linked in the workspace the time that it has in the starting files, as a plain copy
// has it: make and the like compare times, also those of folders. What is newer in the starting files was changed there since.
func (c ownCopy) keepTimes() error {
	return filepath.WalkDir(c.workspace, func(path string, d os.DirEntry, err error) error {
		if c.stop.Err() != nil {
			return util.ErrInterrupted
		} else if err != nil {
			return nil // a folder that cannot be listed
		}
		look := os.Stat // the copy followed links
		if d.Type()&os.ModeSymlink != 0 {
			look = os.Lstat
		}
		is, err := d.Info()
		if was, gone := look(c.fixture + path[len(c.workspace):]); err == nil && gone == nil && was.ModTime().Before(is.ModTime()) {
			setTime(path, was)
		}
		return nil
	})
}

// setTime gives path, a link itself too, the time of st.
func setTime(path string, st os.FileInfo) {
	at := unix.NsecToTimespec(st.ModTime().UnixNano())
	_ = unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{at, at}, unix.AT_SYMLINK_NOFOLLOW)
}

type madeInCopy struct {
	links []struct{ at, text string } // with the text of the link that it is a copy of
	repos []struct{ from, at string } // the folders with a .git
	left  []string                    // see OwnCopy
}

type ownCopy struct {
	fixture, workspace string // resolved
	typed              string // the fixture as the trial names it
	linked, at         string // a folder outside the fixture that a link leads to, and its copy
	links, rest        bool   // what to settle: links; repositories and Python environments
	leaveOut           func(path string) bool
	made               *madeInCopy
	stop               context.Context
}

// counterpart is the workspace's copy of the resolved path, "" for what was not copied.
func (c ownCopy) counterpart(path string) string {
	if c.linked != "" && inside(path, c.linked) {
		return filepath.Join(c.at, strings.TrimPrefix(path, c.linked))
	} else if inside(path, c.fixture) {
		return filepath.Join(c.workspace, strings.TrimPrefix(path, c.fixture))
	}
	return ""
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
	if isFile(filepath.Join(dst, "HEAD")) && isDir(filepath.Join(dst, "objects")) && isDir(filepath.Join(dst, "refs")) {
		parts, err := os.ReadDir(dst)
		if err != nil {
			return err
		}
		parts = slices.DeleteFunc(parts, func(e os.DirEntry) bool { return util.Contains([]string{"objects", "refs", "worktrees"}, e.Name()) })
		linked := map[string]bool{} // .git/hooks -> ../.githooks. Files and info stay copies: ajx writes in config and info/exclude, and not in a file of the project
		for _, e := range parts {
			if !e.IsDir() || e.Name() == "info" {
				continue
			}
			if linked[e.Name()], err = c.relink(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		if c.rest {
			if err := c.settleGit(src, dst, "", false); err != nil { // a .git folder, a bare repository
				return unsafe(src, err)
			}
			if err := c.ownHooks(src, dst, filepath.Dir(dst)); err != nil {
				return unsafe(src, err)
			}
		}
		// Below it: single hooks, the repositories of submodules, also those not checked out, and worktrees that a tool keeps there.
		for _, e := range parts {
			if !e.IsDir() || linked[e.Name()] {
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
	var record os.FileInfo // of a process of the person's, in this folder
	for _, e := range entries {
		if c.stop.Err() != nil {
			return util.ErrInterrupted
		}
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.Name() == ".git" {
			c.made.repos = append(c.made.repos, struct{ from, at string }{src, dst})
		}
		if e.Name() == ".git" && !e.IsDir() {
			if !c.rest {
				continue
			}
			gitdir := gitDirOf(src)
			err := c.gitFile(src, dst)
			if err == nil {
				err = c.ownHooks(gitdir, gitDirOf(dst), dst)
			}
			if err != nil {
				return unsafe(from, err)
			}
		} else if linked, err := c.relink(from, to); err != nil {
			return err
		} else if e.IsDir() && !linked {
			inner := c
			if st, err := os.Lstat(from); err == nil && st.Mode()&os.ModeSymlink != 0 {
				if from = Resolve(from); !inside(from, c.fixture) {
					inner.linked, inner.at = from, to
				}
			}
			if err := inner.walk(from, to); err != nil {
				return err
			}
		} else if c.rest && !linked && e.Name() == ".pdm-python" {
			if err := c.pdmPython(src, dst, to); err != nil {
				return err
			}
		} else if c.rest && !e.IsDir() && (strings.HasSuffix(to, "/project/target/active.json") || e.Name() == ".nrepl-port" && !tracked(from)) {
			if err := c.leave(dst, to); err != nil { // sbt's client, and what talks to a Clojure REPL, goes to the server that it names
				return err
			}
		} else if c.rest && !linked && e.Name() == "kernel.json" {
			if err := c.kernel(src, dst, to); err != nil {
				return err
			}
		} else if pid := helperOf(to); c.rest && !linked && pid > 0 && !tracked(from) {
			record, _ = os.Stat(to)
			if err := c.leave(dst, to); err != nil {
				return err
			}
		} else if pid := serverOf(to, ""); c.rest && !linked && pid > 0 && !inGit(from) {
			record, _ = os.Stat(to)
			if err := rewrite(to, map[bool]string{true: "pid: "}[e.Name() == "puma.state"]+noProcess+"\n"); err != nil { // there still, for a [[setup]] that removes it
				return err
			}
		} else if c.rest && !linked && listName.MatchString(e.Name()) {
			if err := c.ownList(to); err != nil {
				return err
			}
		}
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if st, err := os.Lstat(to); record != nil && dst != c.workspace && portName.MatchString(e.Name()) && err == nil && st.Mode().IsRegular() &&
			st.ModTime().Sub(record.ModTime()).Abs() < time.Minute && helperPort.MatchString(smallText(to)) && !tracked(from) {
			if err := c.leave(dst, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// leave removes path, a file in dir, which may be read-only, and notes it.
func (c ownCopy) leave(dir, path string) error {
	c.made.left = append(c.made.left, path[len(c.workspace)+1:])
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, st.Mode().Perm()|0o700); err != nil {
		return err
	}
	defer os.Chmod(dir, st.Mode().Perm())
	return os.Remove(path)
}

// relink makes to, the copy of what the link from leads to, a link again when
// the workspace has its own copy of that. Two copies are not one: a program in
// node_modules/.bin finds its files only through the link, and a package of the
// same project that is linked into node_modules would stay as it was before the
// worker's change. A link to a Python environment stays a copy: Python takes
// the paths in it as seen from the link.
func (c ownCopy) relink(from, to string) (bool, error) {
	text, err := os.Readlink(from)
	if err != nil || !c.links {
		return false, nil
	}
	st, err := os.Lstat(to)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || isVenv(to) {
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
	for at := filepath.Clean(step); at != c.fixture && inside(at, c.fixture); at = filepath.Dir(at) {
		if bazelLink(at) || millOutput(at) { // dist -> bazel-bin/dist: it leads nowhere until the tool builds here
			link, _ := filepath.Rel(filepath.Dir(from), step)
			return true, c.replaceByLink(to, link)
		}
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
		c.made.links = append(c.made.links, struct{ at, text string }{to, text})
		return true, c.replaceByLink(to, link)
	}
	return false, nil
}

// replaceByLink puts a link in the place of path, also where the copied folders are read-only. The link has the time of the one that it
// is a copy of, and its folder keeps its own.
func (c ownCopy) replaceByLink(path, link string) error {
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
	if err := os.Symlink(link, path); err != nil {
		return err
	}
	if was, err := os.Lstat(c.fixture + path[len(c.workspace):]); err == nil {
		setTime(path, was)
	}
	setTime(parent, st)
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

// pdmPython points the Python that each pdm command works with at the
// workspace's environment: also when the file names that by the place that a
// link leads to, or by the one where it was before somebody copied the project.
func (c ownCopy) pdmPython(src, dst, path string) error {
	python := filepath.Clean(strings.TrimSpace(smallText(path)))
	if !filepath.IsAbs(python) || strings.Contains(python, "\x00") {
		return nil
	}
	if rel, ok := newPathMap([]string{c.fixture, c.typed}, c.workspace, nil).below(python); ok {
		return rewrite(path, c.workspace+rel)
	}
	env := filepath.Dir(filepath.Dir(python))
	for ; ; src, dst = filepath.Dir(src), filepath.Dir(dst) {
		if name := sameVenv(src, env); name != "" && isVenv(filepath.Join(dst, name)) {
			return rewrite(path, filepath.Join(dst, name, "bin", filepath.Base(python)))
		}
		if dst == c.workspace || src == c.linked {
			return nil
		}
	}
}

// kernel points a Jupyter kernel that was made from the project's environment at the workspace's: a notebook would run the person's source.
// shortcut: such a kernel stops working when the workspace is archived.
func (c ownCopy) kernel(src, dst, path string) error {
	text := smallText(path)
	paths := newPathMap([]string{c.fixture, c.typed}, c.workspace, func(string) bool { return false })
	old, own := kernelEnv(text), ""
	if old == "" || tracked(filepath.Join(src, "kernel.json")) {
		return nil
	}
	if _, ok := paths.below(old); !ok { // the place that a link leads to, or one from before a copy by hand
		own = c.counterpart(Resolve(old))
		for at, to := src, dst; to != c.workspace && at != c.linked && own == ""; {
			at, to = filepath.Dir(at), filepath.Dir(to)
			if name := sameVenv(at, old); name != "" && isVenv(filepath.Join(to, name)) {
				own = filepath.Join(to, name)
			}
		}
	}
	settled := jsonString.ReplaceAllStringFunc(text, func(quoted string) string {
		var said string
		if json.Unmarshal([]byte(quoted), &said) != nil {
			return quoted
		}
		now := paths.value(said)
		if own != "" && inside(now, old) {
			now = own + now[len(old):]
		}
		if now != said {
			out, _ := json.Marshal(now)
			quoted = string(out)
		}
		return quoted
	})
	return rewrite(path, settled)
}

var jsonString = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)

// kernelEnv is the Python environment that the text of a kernel.json names, "" for none.
func kernelEnv(text string) string {
	var spec struct {
		Argv []string `json:"argv"`
	}
	_ = json.Unmarshal([]byte(text), &spec)
	for _, word := range spec.Argv {
		if filepath.IsAbs(word) && envPython.MatchString(word) {
			return filepath.Dir(filepath.Dir(filepath.Clean(word)))
		} else if m := kernelHome.FindStringSubmatch(word); m != nil && isVenv(m[1]) {
			return filepath.Clean(m[1])
		}
	}
	return ""
}

// pidFile: a server that runs keeps its process id in such a file: a start in
// the copy would say that it runs already, and a stop there would end the person's.
var (
	pidFile = regexp.MustCompile(`(?:(?:\A|\.)(?i:pid)(?:\.oldbin|\.\d+)?|\Amongod\.lock|\Apuma\.state|\ARUNNING_PID)\z`)
	pidLine = regexp.MustCompile(`\A(?:(?:---\n)?pid:)?[ \t]*([0-9]{1,9})[ \t\r]*(?:\n|\z)`)
)

const noProcess = "999999999" // no system gives such a number

// serverOf is the living process that the file names, 0 for none. at: when the file was written, for the one that wrote it.
// shortcut: a number of the person's own in such a file counts too, when a process has it by chance.
func serverOf(path, at string) int {
	if pidFile.MatchString(filepath.Base(path)) {
		m := append(pidLine.FindStringSubmatch(smallText(path)), "", "0") // "0" when it does not match
		if pid, _ := strconv.Atoi(m[1]); pid > 1 && util.SameProcess(pid, "", at) {
			return pid
		}
	}
	return 0
}

// A helper that a tool keeps running for the project (mypy's daemon, eslint_d, shadow-cljs, Mill) writes down how it is
// reached. With a copy of that record the tool in the workspace asks the person's helper, which works in the person's folder: broken
// work passes there. No tool needs a name here: the record holds the number of a process that lived when it was written and lives still.
var (
	helperKey = regexp.MustCompile(`"(?:(?:\w*(?:_p|P)|p)(?:id|ID)|PID|(?:\w*_)?[pP]rocess_?[iI]d|\w+ProcessId)"\s*:\s*"?([0-9]{1,9})"?\s*[,}]`)
	// where it is reached; an object with a pid alone is a record too, other JSON with a pid can be the person's own notes
	helperPlace = regexp.MustCompile(`[_"](?:port|sock|socket|socketPath|socket_path|address|connection|connection_\w+|endpoint|pipe)"\s*:|[a-z](?:Port|Socket|Address|Endpoint)"\s*:|\A\{[^,]*\}\z`)
	helperPort  = regexp.MustCompile(`\A(?:\S*:)?(?:[1-9][0-9]{3}|[1-5][0-9]{4}|6[0-5][0-9]{3})\s*\z`) // all that a file beside it holds
	portName    = regexp.MustCompile(`(?:\A|[^A-Za-z])(?i:port)\z|[a-z]Port\z`)
	helperName  = regexp.MustCompile(`(?i)pid|process|daemon|server|lock`)
	kernelHome  = regexp.MustCompile(`(/[^\s"'` + "`" + `;]*?)/bin/(?:python[0-9.]*|activate)(?:[\s"'` + "`" + `;]|$)`) // in a command
)

// helperOf is the process whose record the file at path is, 0 for none: one small JSON object that names its id, or a line of at most four words
// with a port among them or in a file whose name tells,
// its id among them, from the time when it began: another number is that of a living process by chance too.
// shortcut: a record of another form, one written anew later, or with a port alone, is not seen; add its file name beside .nrepl-port when a tool has one.
func helperOf(path string) int {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > 4096 {
		return 0
	}
	text := strings.Trim(smallText(path), " \t\r\n")
	if strings.HasPrefix(text, "{") {
		if !helperPlace.MatchString(text) {
			return 0
		}
		for _, m := range helperKey.FindAllStringSubmatch(text, -1) {
			if pid, _ := strconv.Atoi(m[1]); beganWith(pid, st) && json.Valid([]byte(text)) {
				return pid
			}
		}
		return 0
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '\t' })
	named := helperName.MatchString(filepath.Base(path))
	if len(words) > 4 || strings.Contains(text, "\n") || pidFile.MatchString(filepath.Base(path)) || !named && !slices.ContainsFunc(words, helperPort.MatchString) {
		return 0 // a number alone can be anything
	}
	for _, word := range words {
		if pid, err := strconv.Atoi(word); err == nil && pid > 100 && strings.Trim(word, "0123456789") == "" && beganWith(pid, st) { // in a container each small number is a process
			if named || len(words) > 2 {
				return pid
			}
		}
	}
	return 0
}

// A start script of the person's own notes its servers in a form of its own: .pids with a line for each, run/api with a bare number,
// api_PID=123, {"api": 123, "web": 456}. Its stop script in the copy would end them. Only a process that works in the project tells
// such a number from any other. shortcut: the copy keeps such a note as it is, for small numbers are those of processes by chance too; StartingFiles names it.
var (
	saidPid    = regexp.MustCompile(`(?:(?:\A|[^A-Za-z])pids?|[a-z]P(?:id|ID)s?|PID[sS]?|[pP]rocess_?[iI]ds?)[^\w\n]{1,5}(?:[0-9]+[^\w\n]{1,5})*\z`) // before the number
	namesPids  = regexp.MustCompile(`(?i)(?:\A|[^a-z])pids?(?:\.(?:txt|json|ya?ml|toml|env|list))?\z`)
	number     = regexp.MustCompile(`[0-9]+`)
	partOfWord = regexp.MustCompile(`[\w.]`)
	goesOn     = regexp.MustCompile(`\A(?:\.?\w|-)`) // after the number
)

// workingIn has the numbers of the processes that work in folder, the project, and of their groups (`kill -- -123`), each with one such process.
// shortcut: a server that works outside the project, or that left it (a daemon in "/"), is not seen.
func workingIn(folder string) map[int]int {
	working := map[int]int{}
	pids := slices.DeleteFunc(util.ProcessesIn(folder), func(pid int) bool { return pid < 2 || pid == os.Getpid() })
	for _, pid := range pids {
		if group, err := syscall.Getpgid(pid); err == nil && group > 1 && group != syscall.Getpgrp() && !util.PidAlive(group) { // who began it has ended
			_, since := util.ProcessStart(pid)
			if _, first := util.ProcessStart(working[group]); working[group] == 0 || since.Before(first) { // a server starts its children anew
				working[group] = pid
			}
		}
	}
	for _, pid := range pids {
		working[pid] = pid
	}
	return working
}

// serversIn is the first number of a process that works in the project in the small file rel at path, 0 for none. The file must call one a pid,
// hold nothing but such numbers, or few with one that is too large for a port or whose process had just begun.
func serversIn(path, rel string, working map[int]int) (first int) {
	st, err := os.Stat(path)
	if len(working) == 0 || err != nil || !st.Mode().IsRegular() || st.Size() > 4096 || pastFiles.MatchString(rel) || strings.Contains("/"+rel, "/node_modules/") {
		return 0
	}
	text, wrote := smallText(path), util.FormatTS(st.ModTime())
	digits := strings.FieldsFunc(text, func(r rune) bool { return r < '0' || r > '9' })
	if !slices.ContainsFunc(digits, func(one string) bool { pid, _ := strconv.Atoi(one); return working[pid] != 0 }) {
		return 0 // most files: the rest is slow
	}
	numbers := number.FindAllStringIndex(text, -1)
	sure, all := false, true
	for _, at := range numbers {
		if partOfWord.MatchString(text[max(0, at[0]-1):at[0]]) || goesOn.MatchString(text[at[1]:min(len(text), at[1]+2)]) {
			continue
		}
		pid, err := strconv.Atoi(text[at[0]:at[1]])
		said := namesPids.MatchString(filepath.Base(path)) || saidPid.MatchString(text[strings.LastIndex(text[:at[0]], "\n")+1:at[0]])
		if err != nil || working[pid] == 0 || text[at[0]] == '0' || pid <= 100 && !said || !util.SameProcess(working[pid], "", wrote) {
			all = false // in a container each small number is a process
			continue
		}
		first = cmp.Or(first, pid)
		sure = sure || said || len(numbers) <= 40 && (pid > 65535 || beganWith(working[pid], st))
	}
	if !sure && !all || strings.Contains(text, "\x00") {
		return 0
	}
	return first
}

// beganWith: the file is from the first minutes of the process pid, which still runs and which the person may end: none of the system, whose
// numbers are low, and not ajx itself.
func beganWith(pid int, st os.FileInfo) bool {
	if pid < 2 || pid == os.Getpid() || syscall.Kill(pid, 0) != nil || !util.SameProcess(pid, "", util.FormatTS(st.ModTime())) {
		return false
	}
	_, since := util.ProcessStart(pid)
	return !since.IsZero() && st.ModTime().After(since.Add(-2*time.Second)) && st.ModTime().Before(since.Add(5*time.Minute))
}

// tracked reports whether git has the file, changed or not, or cannot tell.
func tracked(path string) bool { return listed(Resolve(path)) }

// listed is tracked for a link itself.
func listed(path string) bool {
	said, problem := askGit("/", time.Now().Add(20*time.Second), "", "-C", filepath.Dir(path), "--literal-pathspecs", "ls-files", "--", filepath.Base(path))
	return said != "" || problem == "owner" || problem == "time"
}

// inGit reports whether the last commit has the file just as it is: the index can hide a change. From "/", for askGit looks for no repository above its folder.
func inGit(path string) bool {
	path = Resolve(path)
	said, _ := askGit("/", time.Now().Add(20*time.Second), "", "-C", filepath.Dir(path), "cat-file", "blob", "HEAD:./"+filepath.Base(path))
	return said == smallText(path)
}

// sameVenv is the name in folder of the Python environment env, or of the copy
// of env that was made with the folder by hand; "" for none.
func sameVenv(folder, env string) string {
	names := []string{filepath.Base(env)}
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			names = append(names, e.Name())
		}
	}
	for _, name := range names {
		if path := filepath.Join(folder, name); name != "/" && isVenv(path) && (Resolve(env) == Resolve(path) || name == names[0] && venvMadeAt(path, name) == filepath.Dir(env)) {
			return name
		}
	}
	return ""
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
	if !isRepo(gitdir) { // `gitdir: /` would bring the whole disk
		// Broken for the person too. Written in full: seen from the workspace a relative path may lead to another repository.
		return rewrite(file, "gitdir: "+gitdir+"\n")
	}
	if inside(gitdir, c.fixture) {
		if copied := filepath.Join(c.workspace, strings.TrimPrefix(gitdir, c.fixture)); isDir(copied) {
			return gitInside(copied, dst)
		}
	}
	common := gitCommon(gitdir)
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

// gitCommon is the repository that the worktree's own folder gitdir belongs to; any other is its own.
func gitCommon(gitdir string) string {
	if text, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		return resolveFrom(gitdir, strings.TrimSpace(string(text)))
	}
	return gitdir
}

// gitDirOf is the folder of the repository that has its files in top, "" for none.
func gitDirOf(top string) string {
	repo := filepath.Join(top, ".git")
	if text, err := os.ReadFile(repo); err == nil {
		named, ok := strings.CutPrefix(string(text), "gitdir:")
		if repo = resolveFrom(top, strings.TrimSpace(named)); !ok {
			return ""
		}
	}
	if !isDir(repo) {
		return ""
	}
	return Resolve(repo)
}

const inShell = "command line:" // the origin of a setting in GIT_CONFIG_COUNT: it wins over each file

// hooksPath is the full path that git takes core.hooksPath for in the repository gitdir, "" for none, and the file that sets it.
func hooksPath(gitdir string) (place, origin string) {
	if gitdir == "" {
		return "", ""
	}
	said, _ := askGit(gitdir, time.Now().Add(20*time.Second), "", "--git-dir="+gitdir, "config", "--show-origin", "-z", "--path", "--get", "core.hooksPath")
	origin, place, _ = strings.Cut(strings.TrimSuffix(said, "\x00"), "\x00")
	if !filepath.IsAbs(place) {
		return "", ""
	}
	return filepath.Clean(place), strings.TrimPrefix(origin, "file:")
}

// hooksIn says in what the hooks folder place of the repository gitdir lies that the workspace has a copy of: "git", the
// repository; "fixture"; "checkout", a folder that the repository has its files in, a worktree's too. rel is the path in it.
func (c ownCopy) hooksIn(place, gitdir string) (what, rel string) {
	for _, place := range []string{place, Resolve(place)} { // the folder, or the way to it, may be a link
		if inside(place, gitCommon(gitdir)) {
			return "git", strings.TrimPrefix(place, gitCommon(gitdir))
		} else if inside(place, c.fixture) {
			return "fixture", strings.TrimPrefix(place, c.fixture)
		}
		for top := place; top != filepath.Dir(top); top = filepath.Dir(top) {
			if repo := gitDirOf(top); repo != "" {
				if gitCommon(repo) == gitCommon(gitdir) {
					return "checkout", strings.TrimPrefix(place, top)
				}
				break
			}
		}
	}
	return "", ""
}

// ownHooks makes core.hooksPath in dst, the copy of the repository gitdir with its files in top, lead to the workspace's own
// folder. Git says what the setting is: it can stand in any file. A hooks folder that is elsewhere stays (OutsideLinkWarnings).
func (c ownCopy) ownHooks(gitdir, dst, top string) error {
	place, origin := hooksPath(dst)
	what, rel := c.hooksIn(place, gitdir)
	if place == "" || what == "" || origin == inShell || inside(Resolve(place), c.workspace) {
		return nil
	}
	common := gitCommon(dst)
	_, problem := askGit(dst, time.Now().Add(20*time.Second), "", "--git-dir="+dst, "rev-parse", "--git-dir")
	if problem != "" || !inside(Resolve(dst), c.workspace) || !inside(common, c.workspace) {
		return nil // git takes it for no repository, or a file in it (commondir) names one of the person's: nothing is written there
	}
	own := filepath.Join(map[string]string{"git": common, "fixture": c.workspace, "checkout": top}[what], rel)
	if !inside(Resolve(own), c.workspace) { // a bare repository has no files around it
		own = filepath.Join(common, "hooks")
	} else if what == "checkout" && !isDir(own) && isDir(place) { // not in this checkout: the hooks still run, from a copy that git does not list
		hooksFolder(place, own, rel, filepath.Join(common, "info", "exclude"))
	}
	if !inside(Resolve(origin), common) && !inside(Resolve(origin), Resolve(dst)) { // the person's own file, or one of the project: a setting that comes after it
		origin = filepath.Join(common, "config")
		text, err := os.ReadFile(origin)
		if os.IsNotExist(err) {
			_ = os.WriteFile(origin, nil, 0o644)
		}
		if err := rewrite(origin, string(text)+"\n[core]\n\thooksPath = x\n"); err != nil {
			return err
		}
	}
	_ = os.Remove(origin + ".lock") // of a git that was at work in the starting files
	askGit(dst, time.Now().Add(20*time.Second), "", "config", "-f", origin, "--replace-all", "core.hooksPath", own)
	return nil
}

// linkedHooks is for a worktree or submodule src whose repository, elsewhere, has its hooks folder or a hook as a link to a folder that
// the repository has its files in (.git/hooks -> ../.githooks). In top, its copy, the link leads to the workspace's own: a hook finds
// its scripts from there. It stays a copy where a hook would no longer run, for the workspace's own is not there or not executable, and as
// what is elsewhere does. walk has done this for a repository inside the starting files.
func (c ownCopy) linkedHooks(src, top string) error {
	gitdir, copied := gitDirOf(src), gitDirOf(top)
	if gitdir == "" || copied == "" || inside(gitCommon(gitdir), c.fixture) || !inside(gitCommon(copied), c.workspace) {
		return nil
	}
	names := []string{"hooks"}
	hooks, _ := os.ReadDir(filepath.Join(gitCommon(gitdir), "hooks"))
	for _, e := range hooks {
		names = append(names, "hooks/"+e.Name())
	}
	for _, name := range names {
		from, at := filepath.Join(gitCommon(gitdir), name), filepath.Join(gitCommon(copied), name)
		if _, err := os.Readlink(from); err != nil {
			continue
		}
		what, rel := c.hooksIn(Resolve(from), gitdir)
		folder := map[string]string{"fixture": c.workspace, "checkout": top}[what]
		own := filepath.Join(folder, rel)
		is, err := os.Lstat(at)
		if st, none := os.Stat(own); folder == "" || err != nil || none != nil || st.IsDir() != is.IsDir() || !inside(Resolve(own), c.workspace) || !is.IsDir() && !runs(from, own) {
			continue
		}
		if is.IsDir() && slices.ContainsFunc(hooks, func(e os.DirEntry) bool { return !runs(filepath.Join(from, e.Name()), filepath.Join(own, e.Name())) }) {
			continue
		}
		link, err := filepath.Rel(filepath.Dir(at), own)
		if err != nil {
			return err
		}
		if err := c.replaceByLink(at, link); err != nil || is.IsDir() {
			return err
		}
	}
	return nil
}

// runs reports whether git runs the hook own wherever it runs the person's: it skips one that is not executable.
func runs(persons, own string) bool {
	was, _ := os.Stat(persons)
	is, err := os.Stat(own)
	return err == nil && (was == nil || was.Mode()&0o111 == 0 || is.Mode()&0o111 != 0)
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
	gitCore    = regexp.MustCompile(`(?im)^(\x{FEFF}?[ \t]*(?:\[[^\]\n]*\][ \t]*)?)(worktree|bare)[ \t]*(?:=((?:\\\r?\n|\\.|[^\\\n])*))?$`)
)

// settleCore gives core.worktree and core.bare in the text of a git config the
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
// the copy: its files are in the workspace, and an object store it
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

// hooksFolder copies the hooks folder place to own and names it (rel, in the repository) in exclude. Without what the person
// cannot read, and without a link to a folder around it. What fails here stops no attempt: a hook does not run then.
func hooksFolder(place, own, rel, exclude string) {
	_ = copyInto(place, own, "", func(rel string) bool {
		path := filepath.Join(place, rel)
		return inside(Resolve(place), Resolve(path)) || syscall.Access(path, 4) != nil
	})
	text, _ := os.ReadFile(exclude)
	line := string(text) + "\n" + rel + "/\n"
	if rewrite(exclude, line) != nil && os.MkdirAll(filepath.Dir(exclude), 0o755) == nil {
		_ = os.WriteFile(exclude, []byte(line), 0o644)
	}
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
	st, err := os.Stat(filepath.Join(src, rel))
	if err != nil {
		return err
	}
	_ = os.Chmod(filepath.Join(dst, rel), st.Mode().Perm()|0o700)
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
	setTime(filepath.Join(dst, rel), st)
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
	if err := util.CopyBytes(nil, out, in, st.Size()); err != nil {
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
					roots = append(roots, assign[2], strings.ReplaceAll(assign[2], `'"'"'`, "'"))
				}
			}
		}
		if m := venvProgram(text); m != nil && (Resolve(m[1]) == src || filepath.Clean(m[1]) == own) {
			roots = append(roots, m[1])
		}
	}
	for _, root := range roots { // as a shell takes it between '
		roots = append(roots, strings.ReplaceAll(root, "'", `'"'"'`))
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for i, root := range roots {
		roots[i] = literal(root)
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
			if _, err := os.Stat(copied); err == nil || imported(copied) != "" {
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
				return "__import__('os').path.abspath(__file__ + " + Repr("/../"+rel) + ")"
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
	for _, site := range siteFolders(venv) {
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

// siteLinks are where links in an environment's site-packages lead (`flit install --symlink`).
func siteLinks(venv string) []string {
	var out []string
	for _, site := range siteFolders(venv) {
		files, _ := os.ReadDir(site)
		for _, f := range files {
			if to := linkTarget(filepath.Join(site, f.Name())); to != "" && imported(to) != "" {
				out = append(out, to)
			}
		}
	}
	return out
}

// linkTarget is where a link leads, one step; "" for what is no link.
func linkTarget(path string) string {
	to, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(Resolve(filepath.Dir(path)), to)
	}
	return filepath.Clean(to)
}

func siteFolders(venv string) []string {
	var out []string
	versions, _ := os.ReadDir(filepath.Join(venv, "lib"))
	for _, v := range versions {
		if strings.HasPrefix(v.Name(), "python") || strings.HasPrefix(v.Name(), "pypy") {
			for _, name := range []string{"site-packages", "dist-packages"} { // the second is Debian's
				out = append(out, filepath.Join(venv, "lib", v.Name(), name))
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
