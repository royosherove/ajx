package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A repository that a worker could write can name programs which git starts.
// GitRules switches off, for the host checks of an environment profile, those
// that `git status`, `git diff` and `git log` would start, through git's own
// environment variables; the repository is not changed, and what the
// repository does not name is not touched. The Python CLI has the same rules
// (skills/ajx/lib/ajx/check_truth.py). Needs git 2.31 or newer.
type GitRules struct {
	settings [][2]string // for every command that is not only `git config`
	hooks    [][2]string // not for a command that asks for a hook
	Off      []string    // what is switched off and can change git's answer
	Unknown  string      // why ajx cannot know all that git would start
}

// ownDiff stands in for a diff program of the repository. Git has no value
// that switches one off; an empty one makes `git diff` fail.
const ownDiff = `f() { diff -u -L "a/$1" -L "b/$1" "$2" "$5"; :; }; f`

// gpgPrograms are git's own defaults: the person's programs, not the repository's.
var gpgPrograms = map[string]string{"gpg.program": "gpg", "gpg.openpgp.program": "gpg", "gpg.ssh.program": "ssh-keygen",
	"gpg.x509.program": "gpgsm"}

const gitWalkLimit = 60 * time.Second

// NewGitRules looks at the repositories of a workspace after the worker.
// fixture is the trial's folder of starting files: Git LFS that its repository has
// too stays on while the worker changed no setting.
func NewGitRules(ctx context.Context, env map[string]string, workspace, fixture string) *GitRules {
	rules := &GitRules{settings: [][2]string{{"core.fsmonitor", "false"}}, hooks: [][2]string{{"core.hooksPath", os.DevNull}}}
	git := WhichIn("git", env)
	if git == "" {
		return rules
	}
	end := time.Now().Add(gitWalkLimit)
	places, err := gitPlaces(workspace, end)
	if err != nil {
		rules.Unknown = err.Error()
	}
	asking := MergeEnv(with(env, rules.settings), map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull})
	named := map[string]bool{}
	for _, place := range places {
		entries, err := gitConfig(ctx, git, asking, place, end)
		if err != nil {
			rules.Unknown = err.Error()
			continue
		}
		own := fixture != "" && ownLFS(ctx, git, asking, fixture, entries, end)
		for _, entry := range entries {
			name, _, _ := strings.Cut(entry, "\n")
			kind, rest, _ := strings.Cut(name, ".")
			dot := strings.LastIndexByte(rest, '.') // 0 for a driver whose name is empty
			switch {
			case name == "diff.external" || gpgPrograms[name] != "":
				named[name] = true
			case kind == "includeif" && strings.HasPrefix(rest, "onbranch:"):
				rules.Unknown = fmt.Sprintf("the repository in %s includes settings for some branches only", place)
			case dot < 0:
			case kind == "filter" && !own && slices.Contains([]string{"clean", "smudge", "process"}, rest[dot+1:]),
				kind == "hook":
				named[kind+"."+rest[:dot]+"."] = true
			case kind == "diff" && (rest[dot+1:] == "command" || rest[dot+1:] == "textconv"):
				named[name] = true
			}
		}
	}
	add := func(key, value string) { rules.settings = append(rules.settings, [2]string{key, value}) }
	for _, name := range SortedKeys(named) {
		switch {
		case gpgPrograms[name] != "":
			add(name, gpgPrograms[name])
			continue
		case strings.HasPrefix(name, "hook."):
			rules.hooks = append(rules.hooks, [2]string{name + "enabled", "false"})
			continue
		case strings.HasPrefix(name, "filter."):
			for _, key := range []string{"clean", "smudge", "process"} {
				add(name+key, "")
			}
			add(name+"required", "false")
		case strings.HasSuffix(name, ".textconv"):
			add(name, "cat")
		default: // diff.external, diff.<driver>.command
			add(name, ownDiff)
			add(strings.TrimSuffix(strings.TrimSuffix(name, "command"), "external")+"trustExitCode", "false")
		}
		rules.Off = append(rules.Off, strings.TrimSuffix(name, "."))
	}
	return rules
}

// lfs is what `git lfs install` writes. No other filter stays on: the text of
// a command does not show what of the workspace it would run or read.
var lfs = map[string]string{"clean": "git-lfs clean -- %f", "smudge": "git-lfs smudge -- %f", "process": "git-lfs filter-process", "required": "true"}

// ownLFS: the worker changed no setting of the repository it was given, and
// every filter in it is Git LFS, as installed.
func ownLFS(ctx context.Context, git string, env map[string]string, fixture string, entries []string, end time.Time) bool {
	for _, entry := range entries {
		name, value, _ := strings.Cut(entry, "\n")
		if key, filter := strings.CutPrefix(name, "filter.lfs."); strings.HasPrefix(name, "filter.") && (!filter || lfs[key] != value) {
			return false
		}
		// Git LFS has settings of its own that name programs (lfs.extension.*).
		if strings.HasPrefix(name, "lfs.") && name != "lfs.repositoryformatversion" && !strings.HasSuffix(name, ".access") {
			return false
		}
	}
	if _, err := os.Lstat(filepath.Join(fixture, ".git")); err != nil {
		return false
	}
	before, err := gitConfig(ctx, git, env, fixture, end)
	return err == nil && slices.Equal(before, entries)
}

var (
	gitWord   = regexp.MustCompile(`(?:^|[^\w.-])git(?:$|[^\w.-])`)
	gitAsks   = regexp.MustCompile(`(?:^|[^\w.-])git\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*([a-z][a-z-]*)`)
	usesHooks = []string{"commit", "push", "merge", "am", "rebase", "hook", "config", "checkout", "switch", "pull"}
)

var (
	redirects  = regexp.MustCompile(`\d*>>?\s*(?:&\d|[\w./-]+)`)
	shellParts = regexp.MustCompile("[|;&()`\n]")
	readsOnly  = regexp.MustCompile(`^[\s"'!${]*(?:(?:if|then|else|elif)\s+)*[!\s]*(?:\w+=)?[\s"'$]*(?:git\s+(?:-[cC]\s+[\w./=-]+\s+)*config\s` +
		`|(?:test|\[|grep|echo|printf|cat|wc|head|tail|sort|uniq|cut|tr|exit|fi|true|false)(?:\s|$)|[=\]}-]|$)`)
)

// gitSubcommands are the git commands that a shell line names, and whether it
// speaks of git at all.
func gitSubcommands(command string) (names []string, any bool) {
	for _, m := range gitAsks.FindAllStringSubmatch(command, -1) {
		names = append(names, m[1])
	}
	return names, gitWord.MatchString(command)
}

// readsSettingsOnly: all that the line does is to look at git's settings.
// Then git starts nothing, and the settings are to be seen as they are.
func readsSettingsOnly(command string) bool {
	names, _ := gitSubcommands(command)
	return slices.Contains(names, "config") && !slices.ContainsFunc(names, func(name string) bool { return name != "config" }) &&
		!slices.ContainsFunc(shellParts.Split(redirects.ReplaceAllString(command, " "), -1), func(part string) bool { return !readsOnly.MatchString(part) })
}

// Env is env for one check. It fails when the command speaks of git and ajx
// cannot know what git would start.
func (g *GitRules) Env(command string, env map[string]string) (map[string]string, error) {
	names, speaks := gitSubcommands(command)
	if readsSettingsOnly(command) {
		return env, nil
	}
	if speaks && g.Unknown != "" {
		return nil, fmt.Errorf("ajx did not run this check, for it cannot know which programs of the worker git would start on "+
			"your machine: %s", g.Unknown)
	}
	settings := slices.Clone(g.settings)
	if !slices.ContainsFunc(names, func(name string) bool { return slices.Contains(usesHooks, name) }) {
		settings = append(settings, g.hooks...)
	}
	return with(env, settings), nil
}

// Note says beside a check's verdict what was off, when that can matter.
func (g *GitRules) Note(command string, passed bool) string {
	if g == nil || len(g.Off) == 0 {
		return ""
	}
	if _, speaks := gitSubcommands(command); passed && !speaks || readsSettingsOnly(command) {
		return ""
	}
	return fmt.Sprintf("%s of the worker's repository was switched off for this check on your machine, so git can say something else "+
		"about its files than in the repository itself; location = \"environment\" runs the check with it", strings.Join(g.Off, ", "))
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
func gitPlaces(root string, end time.Time) (places []string, err error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil
	}
	var walk func(dir string)
	walk = func(dir string) {
		if time.Now().After(end) {
			err = errors.New("the workspace is too large to look for git repositories")
			return
		}
		entries, closed := os.ReadDir(dir)
		if closed != nil {
			if _, enter := os.Lstat(dir + "/."); enter == nil { // git can go in there
				err = fmt.Errorf("the folder %s cannot be listed", dir)
			}
			return
		}
		here := false
		for _, e := range entries {
			name, path := strings.ToLower(e.Name()), filepath.Join(dir, e.Name()) // macOS finds .GIT too
			here = here || name == ".git" || name == "head"
			if e.Type()&os.ModeSymlink != 0 {
				target, broken := filepath.EvalSymlinks(path)
				if broken != nil {
					continue
				}
				inside := target == real || strings.HasPrefix(target, real+string(filepath.Separator))
				if st, serr := os.Stat(target + "/."); serr == nil && st.IsDir() && (!inside || strings.Contains(strings.ToLower(target), "/.git/")) {
					places = append(places, target)
				}
			} else if e.IsDir() && name != ".git" {
				walk(path)
			}
		}
		if here {
			places = append(places, dir)
		}
	}
	walk(real)
	return places, err
}

// gitConfig asks git itself, so that included files and a work tree's own
// configuration count too: "name\nvalue" each. `git config --list` starts no program.
func gitConfig(ctx context.Context, git string, env map[string]string, place string, end time.Time) ([]string, error) {
	left := time.Until(end)
	if left <= 0 {
		return nil, errors.New("the workspace holds too many git repositories")
	}
	ctx, cancel := context.WithTimeout(ctx, min(left, 10*time.Second))
	defer cancel()
	cmd := exec.CommandContext(ctx, git, "config", "--list", "-z")
	OwnGroup(cmd)
	cmd.Dir, cmd.Env = place, EnvList(env)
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
