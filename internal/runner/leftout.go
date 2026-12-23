package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/util"
)

// What of a workspace is not kept with the reports: files the person's git
// ignores, and the settings of its git repositories, which can hold a sign-in.
// An output folder is uploaded, zipped and shared, and a .gitignore stops none
// of that. The worker and the checks had these files; only the kept copy lacks
// them. Python: skills/ajx/lib/ajx/leftout.py.

// gitSilent: git could not be asked, so it is not known what it ignores.
type gitSilent struct{ why string }

func (e *gitSilent) Error() string { return e.why }

// askGit returns the exit code and what git said.
func askGit(dir string, input []byte, args ...string) (code int, out, said []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// The rules are read whoever owns the folder (a CI container often runs as another user); nothing in it runs.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "safe.directory=*"}, args...)...)
	cmd.Dir, cmd.WaitDelay, cmd.Stdin = dir, time.Second, bytes.NewReader(input)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "LC_ALL=") { // a git hook sets the first for its own use
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if ctx.Err() != nil || err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 0) {
		return 0, nil, nil, &gitSilent{"git gave no answer"}
	}
	return cmd.ProcessState.ExitCode(), stdout.Bytes(), stderr.Bytes(), nil
}

func gitRefused(said []byte) error {
	line, _, _ := strings.Cut(strings.TrimSpace(string(said)), "\n")
	return &gitSilent{line}
}

// repositories holds the work tree a folder belongs to, asked once per folder
// that holds a .git; "" for none.
type repositories map[string]string

func (known repositories) of(dir string) (string, error) {
	for !isDir(dir) { // the worker made it; its rules are those of the folder above
		dir = filepath.Dir(dir)
	}
	var seen []string
	top := ""
	for {
		if found, ok := known[dir]; ok {
			top = found
			break
		}
		seen = append(seen, dir)
		if lexists(filepath.Join(dir, ".git")) {
			code, out, said, err := askGit(dir, nil, "rev-parse", "--show-toplevel")
			if err != nil {
				return "", err
			}
			if code == 0 {
				top = strings.TrimSuffix(string(out), "\n")
				break
			}
			if !bytes.Contains(said, []byte("not a git repository")) && !bytes.Contains(said, []byte("must be run in a work tree")) {
				return "", gitRefused(said)
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	for _, one := range seen {
		known[one] = top
	}
	return top, nil
}

func inGitRepository(dir string) bool {
	top, err := repositories{}.of(resolvePath(dir))
	return top != "" || err != nil
}

// gitIgnored returns the paths in the workspace, folders whole, that git
// ignores where the workspace came from. origins maps a folder of the workspace
// ("" for all of it) to the person's folder it is a copy of. Asked by name, so
// a file the worker or a setup command made counts too; a file git tracks does
// not. The copy followed links, so what a link leads to is asked as well. The
// rules are the person's, not those the worker may have changed in its copy.
func gitIgnored(workspace string, origins map[string]string) ([]string, error) {
	type place struct{ rel, origin string }
	known, level, found := repositories{}, []place{}, []string{}
	for rel, origin := range origins {
		if isDir(filepath.Join(workspace, rel)) {
			level = append(level, place{rel, resolvePath(origin)})
		}
	}
	for len(level) > 0 {
		asked, folders, hit := map[string]map[string][]string{}, []place{}, map[string]bool{}
		for _, at := range level {
			entries, err := os.ReadDir(filepath.Join(workspace, at.rel))
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				path := filepath.Join(at.rel, e.Name())
				if _, apart := origins[path]; apart || e.Name() == ".git" {
					continue
				}
				if googleSignIn.MatchString(e.Name()) {
					hit[path] = true
				}
				there := filepath.Join(at.origin, e.Name())
				names := []string{there}
				if st, err := os.Lstat(there); err == nil && st.Mode()&os.ModeSymlink != 0 {
					names = append(names, resolvePath(there))
				}
				for _, name := range names {
					top, err := known.of(filepath.Dir(name))
					if err != nil {
						return nil, err
					}
					rel, below := strings.CutPrefix(name, strings.TrimSuffix(top, "/")+"/")
					if top == "" || !below {
						continue
					}
					if asked[top] == nil {
						asked[top] = map[string][]string{}
					}
					asked[top][rel] = append(asked[top][rel], path)
				}
				if e.IsDir() {
					folders = append(folders, place{path, names[len(names)-1]})
				}
			}
		}
		for top, names := range asked {
			var input []byte
			for name := range names {
				input = append(append(input, name...), 0)
			}
			code, out, said, err := askGit(top, input, "check-ignore", "-z", "--stdin")
			if err != nil {
				return nil, err
			}
			if code > 1 {
				return nil, gitRefused(said)
			}
			for _, name := range strings.Split(string(out), "\x00") {
				for _, path := range names[name] {
					hit[path] = true
				}
			}
		}
		level = nil
		for path := range hit {
			found = append(found, path)
		}
		for _, folder := range folders {
			if !hit[folder.rel] {
				level = append(level, folder)
			}
		}
	}
	sort.Strings(found)
	return found, nil
}

// keptInGit is what is kept of a git folder: its history and where the work
// stands. Not hooks, not a credential file.
var keptInGit = []string{"objects", "refs", "reftable", "packed-refs", "HEAD", "index", "logs", "shallow", "info", "description",
	"modules", "worktrees", "COMMIT_EDITMSG", "MERGE_MSG", "MERGE_MODE", "SQUASH_MSG", "AUTO_MERGE",
	"rebase-merge", "rebase-apply", "sequencer", "BISECT_LOG", "BISECT_START"}

var keptSettings = map[string][]string{
	"core": {"repositoryformatversion", "filemode", "bare", "ignorecase", "precomposeunicode", "symlinks",
		"logallrefupdates", "autocrlf", "eol", "safecrlf", "worktree"},
	"extensions": {"objectformat", "compatobjectformat", "refstorage", "preciousobjects", "noop"},
}

// googleSignIn: Google's sign-in step for GitHub leaves this file untracked.
var googleSignIn = regexp.MustCompile(`^gha-creds-.*\.json$`)

var (
	settingContinues = regexp.MustCompile(`\\\r?\n`)
	settingHead      = regexp.MustCompile(`^\[\s*([A-Za-z0-9-]+)\s*\]\s*(.*)$`)
	settingPair      = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*)\s*=\s*([A-Za-z0-9_./+-]*)$`)
)

// plainSettings is a git config with only what git needs to read the
// repository: no remote, no header, no helper, no name. more: it held more.
func plainSettings(text string) (plain string, more bool) {
	section := ""
	for _, line := range strings.FieldsFunc(settingContinues.ReplaceAllString(text, " "), func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = ""
			head := settingHead.FindStringSubmatch(line)
			line = ""
			if head != nil {
				section, line = strings.ToLower(head[1]), head[2]
			}
		}
		if pair := settingPair.FindStringSubmatch(line); pair != nil && util.Contains(keptSettings[section], strings.ToLower(pair[1])) {
			plain += "[" + section + "]\n\t" + pair[1] + " = " + pair[2] + "\n"
		} else if line != "" {
			more = true
		}
	}
	return plain, more
}

// cutGitSettings cuts every git folder in the workspace down to what is kept of
// it. It returns whether settings went.
func cutGitSettings(workspace string) (cut bool, err error) {
	realDir := func(path string) bool {
		st, err := os.Lstat(path)
		return err == nil && st.IsDir()
	}
	folders := []string{workspace}
	for len(folders) > 0 {
		dir := folders[len(folders)-1]
		folders = folders[:len(folders)-1]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return cut, err
		}
		has := func(name string) bool {
			return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name })
		}
		if filepath.Base(dir) != ".git" && !(has("HEAD") && has("objects") && has("config")) {
			for _, e := range entries {
				if e.IsDir() {
					folders = append(folders, filepath.Join(dir, e.Name()))
				}
			}
			continue
		}
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			if e.Name() == "config" && e.Type().IsRegular() {
				text, err := os.ReadFile(path)
				if err != nil {
					return cut, err
				}
				plain, more := plainSettings(string(text))
				if !more {
					continue
				}
				if err := drop(path); err != nil {
					return cut, err
				}
				if err := os.WriteFile(path, []byte(plain), 0o644); err != nil {
					return cut, err
				}
				cut = true
			} else if !util.Contains(keptInGit, e.Name()) && !strings.HasSuffix(e.Name(), "_HEAD") {
				if err := drop(path); err != nil {
					return cut, err
				}
			}
		}
		if modules := filepath.Join(dir, "modules"); realDir(modules) {
			inner, err := os.ReadDir(modules)
			if err != nil {
				return cut, err
			}
			for _, e := range inner {
				if e.IsDir() {
					folders = append(folders, filepath.Join(modules, e.Name()))
				}
			}
		}
		if trees := filepath.Join(dir, "worktrees"); realDir(trees) {
			inner, err := os.ReadDir(trees)
			if err != nil {
				return cut, err
			}
			for _, e := range inner {
				if own := filepath.Join(trees, e.Name(), "config.worktree"); e.IsDir() && lexists(own) {
					if err := drop(own); err != nil {
						return cut, err
					}
				}
			}
		}
	}
	return cut, nil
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

// leaveOut takes out of the workspace what is not kept with the reports, and
// says so once. stays: that could not be done, so the whole workspace stays
// where it is, outside the reports.
func (r *Run) leaveOut() (stays bool, err error) {
	workspace := util.S(r.paths()["workspace"])
	if st, err := os.Lstat(workspace); workspace == "" || err != nil || !st.IsDir() || !r.ownedPath(workspace) {
		return false, nil
	}
	origins := map[string]string{}
	for i, mount := range util.Maps(util.Get(r.State, "environment", "mounts")) {
		if mount["access"] == "write" {
			origins[filepath.Join(".ajx-mounts", fmt.Sprint(i))] = util.S(mount["source"])
		}
	}
	fixture := util.S(util.Get(r.Spec, "task", "fixture_dir"))
	if fixture != "" {
		origins[""] = fixture
	}
	var names []string
	if util.Truthy(r.State["fixture_in_git"]) && !inGitRepository(fixture) {
		err = &gitSilent{fixture + " is in no git repository any more"}
	} else {
		names, err = gitIgnored(workspace, origins)
	}
	if err == nil && len(names) > 0 && len(util.List(r.Spec["teardown"])) > 0 && util.Get(r.State, "teardown", "status") != "ok" && !render.TeardownGone(r.State) {
		return false, runtimeErr("the teardown is not confirmed and may need files your git ignores (%s), which are not "+
			"kept with the reports; the workspace stays at %s. Run the trial again with `--runs %s --stages teardown,render,archive`",
			leftOutListing(names), workspace, r.RunID)
	}
	settings := false
	for _, name := range names {
		if err == nil {
			err = drop(filepath.Join(workspace, name))
		}
	}
	if err == nil {
		settings, err = cutGitSettings(workspace)
	}
	if err != nil {
		var pe *fs.PathError
		why := err.Error()
		if errors.As(err, &pe) {
			why = pe.Path + ": " + pe.Err.Error()
		}
		r.Log(fmt.Sprintf("[%s] the workspace is not kept with the reports, because ajx could not take out what your git ignores (%s). "+
			"It stays at %s and can hold secrets; delete it when you do not need it", r.RunID, why, workspace))
		return true, nil
	}
	var said []string
	if len(names) > 0 {
		all := append(util.Strings(r.State["left_out"]), names...)
		sort.Strings(all)
		r.State["left_out"] = anyList(slices.Compact(all))
		if err := r.save(); err != nil {
			return false, err
		}
		said = append(said, leftOutListing(names)+" (ignored by your git, or a sign-in)")
	}
	if settings {
		said = append(said, "remotes and sign-ins in the settings of .git")
	}
	if len(said) > 0 {
		r.Log(fmt.Sprintf("[%s] not kept with the reports: %s. The worker and the checks had all of it", r.RunID, strings.Join(said, "; ")))
	}
	return false, nil
}
