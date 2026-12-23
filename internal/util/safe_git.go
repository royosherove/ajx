package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
// (skills/ajx/lib/ajx/check_truth.py). Needs git 2.31 or newer.

// ownDiff stands in for a diff program of the repository. Git has no value
// that switches one off; an empty one makes `git diff` fail.
const ownDiff = `f() { diff -u -L "a/$1" -L "b/$1" "$2" "$5"; :; }; f`

// gpgPrograms are git's own defaults: the person's programs, not the repository's.
var gpgPrograms = map[string]string{"gpg.program": "gpg", "gpg.openpgp.program": "gpg", "gpg.ssh.program": "ssh-keygen",
	"gpg.x509.program": "gpgsm"}

const gitWalkLimit = 60 * time.Second

// SafeGitEnv returns env with those settings added. It fails when it cannot
// know what a repository names: the check is then not run.
func SafeGitEnv(ctx context.Context, env map[string]string, workspace string) (map[string]string, error) {
	git := WhichIn("git", env)
	if git == "" {
		return env, nil
	}
	end := time.Now().Add(gitWalkLimit)
	places, err := gitPlaces(workspace, end)
	if err != nil {
		return nil, err
	}
	settings := [][2]string{{"core.fsmonitor", "false"}, {"core.hooksPath", "/dev/null"},
		{"log.showSignature", "false"}, {"diff.trustExitCode", "false"}}
	asking := with(env, settings)
	named := map[string]bool{}
	for _, place := range places {
		left := time.Until(end)
		if left <= 0 {
			return nil, fmt.Errorf("the workspace holds too many git repositories (%d) to make git safe for a check", len(places))
		}
		names, err := configNames(ctx, git, asking, place, left)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			kind, rest, _ := strings.Cut(name, ".")
			dot := strings.LastIndexByte(rest, '.') // 0 for a driver whose name is empty
			switch {
			case name == "diff.external" || gpgPrograms[name] != "":
				named[name] = true
			case dot >= 0 && (kind == "filter" || kind == "diff"):
				named[kind+"."+rest[:dot]+"."] = true
			case kind == "includeif" && strings.HasPrefix(rest, "onbranch:"):
				return nil, fmt.Errorf("the repository in %s includes settings for some branches only, so ajx cannot make git safe for a check", place)
			}
		}
	}
	for _, name := range SortedKeys(named) {
		switch {
		case name == "diff.external":
			settings = append(settings, [2]string{name, ownDiff})
		case gpgPrograms[name] != "":
			settings = append(settings, [2]string{name, gpgPrograms[name]})
		case strings.HasPrefix(name, "filter."):
			settings = append(settings, [2]string{name + "clean", ""}, [2]string{name + "smudge", ""},
				[2]string{name + "process", ""}, [2]string{name + "required", "false"})
		default:
			settings = append(settings, [2]string{name + "command", ownDiff}, [2]string{name + "textconv", "cat"},
				[2]string{name + "trustExitCode", "false"})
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

// gitPlaces are the folders of a tree from which git can find a repository:
// one with .git, one that is laid out as a repository itself (it has a HEAD), also inside
// .git, and one that a link in the tree leads to.
func gitPlaces(root string, end time.Time) (places []string, err error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil
	}
	var walk func(dir string) error
	walk = func(dir string) error {
		if time.Now().After(end) {
			return errors.New("the workspace is too large to look for git repositories before a check")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if _, enter := os.Lstat(dir + "/."); enter == nil { // git can go in there
				return fmt.Errorf("the folder %s cannot be listed, so ajx cannot make git safe for a check", dir)
			}
			return nil
		}
		here := false
		for _, e := range entries {
			name, path := strings.ToLower(e.Name()), filepath.Join(dir, e.Name()) // macOS finds .GIT too
			here = here || name == ".git" || name == "head"
			if e.Type()&os.ModeSymlink != 0 {
				target, err := filepath.EvalSymlinks(path)
				if st, serr := os.Stat(path); err == nil && serr == nil && st.IsDir() &&
					target != real && !strings.HasPrefix(target, real+string(filepath.Separator)) {
					places = append(places, path)
				}
			} else if e.IsDir() {
				if err := walk(path); err != nil {
					return err
				}
			}
		}
		if here {
			places = append(places, dir)
		}
		return nil
	}
	err = walk(real)
	return places, err
}

// configNames asks git itself, so that included files and a work tree's own
// configuration count too. `git config --list` starts no program.
func configNames(ctx context.Context, git string, env map[string]string, place string, limit time.Duration) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, min(limit, 10*time.Second))
	defer cancel()
	cmd := exec.CommandContext(ctx, git, "config", "--list", "--name-only", "-z")
	OwnGroup(cmd)
	cmd.Dir = place
	cmd.Env = EnvList(MergeEnv(env, map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}))
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("git did not list the settings of %s in time", place)
	}
	if err != nil { // settings git cannot read stop its other commands too
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\x00"), "\x00"), nil
}
