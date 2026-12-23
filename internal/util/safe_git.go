package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A repository that a worker could write can name programs which git starts:
// filters, an external diff, a file monitor, hooks. SafeGitEnv switches them
// off for the git commands of a host check, through git's own environment
// variables; the repository is not changed. The Python CLI has the same rules
// (skills/ajx/lib/ajx/safe_git.py). Needs git 2.31 or newer.

// ownDiff stands in for a diff program of the repository. Git has no value
// that switches one off; an empty one makes `git diff` fail.
const ownDiff = `f() { diff -u -L "a/$1" -L "b/$1" "$2" "$5"; :; }; f`

const gitWalkLimit = 60 * time.Second

// SafeGitEnv returns env with those settings added. onlyForeign: for the
// person's own environment (no profile), where only a repository that another
// user owns is touched. Git refuses to read that one at all, so nothing that
// worked before changes.
func SafeGitEnv(ctx context.Context, env map[string]string, workspace string, onlyForeign bool) (map[string]string, error) {
	repos, foreign, err := repositories(workspace)
	if err != nil {
		return nil, err
	}
	if onlyForeign && len(foreign) == 0 {
		return env, nil
	}
	settings := [][2]string{{"core.fsmonitor", "false"}, {"core.hooksPath", "/dev/null"},
		{"log.showSignature", "false"}, {"diff.trustExitCode", "false"}}
	for _, dir := range foreign {
		settings = append(settings, [2]string{"safe.directory", dir})
	}
	git := WhichIn("git", env)
	if git == "" {
		return env, nil
	}
	drivers, external := map[string]bool{}, false
	end := time.Now().Add(gitWalkLimit)
	for _, repo := range repos {
		left := time.Until(end)
		if left <= 0 {
			return nil, fmt.Errorf("the workspace holds too many git repositories (%d) to make git safe for a check", len(repos))
		}
		names, err := configNames(ctx, git, with(env, settings), repo, left)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			kind, rest, _ := strings.Cut(name, ".")
			dot := strings.LastIndexByte(rest, '.')
			switch {
			case name == "diff.external":
				external = true
			case dot > 0 && (kind == "filter" || kind == "diff"):
				drivers[kind+"."+rest[:dot]] = true
			}
		}
	}
	if external {
		settings = append(settings, [2]string{"diff.external", ownDiff})
	}
	for _, driver := range SortedKeys(drivers) {
		switch {
		case strings.HasPrefix(driver, "filter."):
			settings = append(settings, [2]string{driver + ".clean", ""}, [2]string{driver + ".smudge", ""},
				[2]string{driver + ".process", ""}, [2]string{driver + ".required", "false"})
		default:
			settings = append(settings, [2]string{driver + ".command", ownDiff}, [2]string{driver + ".textconv", "cat"},
				[2]string{driver + ".trustExitCode", "false"})
		}
	}
	return with(env, settings), nil
}

// with adds settings after those that env has already.
func with(env map[string]string, settings [][2]string) map[string]string {
	out := MergeEnv(env)
	n, _ := strconv.Atoi(env["GIT_CONFIG_COUNT"])
	n = max(n, 0)
	for _, s := range settings {
		out["GIT_CONFIG_KEY_"+strconv.Itoa(n)], out["GIT_CONFIG_VALUE_"+strconv.Itoa(n)] = s[0], s[1]
		n++
	}
	out["GIT_CONFIG_COUNT"] = strconv.Itoa(n)
	out["GIT_NO_LAZY_FETCH"] = "1" // a partial clone fetches what it lacks, through a program it can name
	return out
}

// repositories finds every work tree under dir, and which of them git would
// not read because another user owns them (as real paths, which git compares).
func repositories(dir string) (repos, foreign []string, err error) {
	end := time.Now().Add(gitWalkLimit)
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a folder that cannot be read holds nothing that git could read
		}
		if time.Now().After(end) {
			return errors.New("the workspace is too large to look for git repositories before a check")
		}
		if d.Name() != ".git" {
			return nil
		}
		repo := filepath.Dir(path)
		repos = append(repos, repo)
		_, treeForeign := ForeignOwner(repo)
		_, gitForeign := ForeignOwner(path)
		if treeForeign || gitForeign {
			if real, err := filepath.EvalSymlinks(repo); err == nil {
				foreign = append(foreign, real)
			}
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return repos, foreign, err
}

// configNames asks git itself, so that included files and a work tree's own
// configuration count too. `git config --list` starts no program.
func configNames(ctx context.Context, git string, env map[string]string, repo string, limit time.Duration) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, min(limit, 10*time.Second))
	defer cancel()
	cmd := exec.CommandContext(ctx, git, "config", "--list", "--name-only", "-z")
	OwnGroup(cmd)
	cmd.Dir = repo
	cmd.Env = EnvList(MergeEnv(env, map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}))
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("git did not list the settings of %s in time", repo)
	}
	if err != nil { // settings git cannot read stop its other commands too
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\x00"), "\x00"), nil
}
