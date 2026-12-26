package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A check that asks git what changed says nothing where git finds no repository:
// `test -z "$(git status --porcelain tests)"` passes whatever the worker did.
// The workspace has none when the starting files are one folder of a larger
// repository. What git itself answered counts, not how the check is written:
// git tells it in its own event log, also when the check hides the error.
// The Python CLI does the same (git_checks.py).

var (
	gitFor       = regexp.MustCompile(`(?:^|[^\w.-])git\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*([a-z][a-z-]*)`)
	gitElsewhere = regexp.MustCompile(`--no-index|--git-dir|\bGIT_DIR=|\bgit\s+(?:init|clone)\b`)
	gitMade      = regexp.MustCompile(`\bgit\s+(?:init|clone)\b`)
	goesTo       = regexp.MustCompile(`(?:\bcd|\s-C)\s+["']?([\w./-]+)`)
	noRepository = regexp.MustCompile(`(?i)not a git repository|Could not access '(?:HEAD|@|main|master|origin/|[0-9a-f]{7,40}')`)
	compares     = []string{"status", "diff", "diff-index", "diff-files"}
	asksChange   = append(slices.Clone(compares), "ls-files", "ls-tree", "grep", "log", "show", "blame")
	aboutVersion = []string{"describe", "rev-parse", "config", "remote", "symbolic-ref"} // a build asks these, and goes on without an answer
	stepEnds     = regexp.MustCompile(`[;\n]`)
	stopsAtOnce  = regexp.MustCompile(`(?m)^\s*set\s+-\w*e|\bexit\s+[1-9]|\bfalse\b`)
	// Git's answer decides: it is tested, asked for by an exit code, negated or searched.
	decides = regexp.MustCompile(`(?:\btest\s|\[|\bcase\s)[^;\n]*\$\([^;\n)]*\bgit\s|\bgit\s[^;\n|&]*(?:--quiet|--exit-code|--error-unmatch|\s-q\b)|!\s*git\s|\bgit\s+grep\b|\bgit\s[^;\n&|]*\|\s*(?:grep|awk|cmp|diff)\b`)
	keeps   = regexp.MustCompile(`\b(\w+)=["']?\$\([^;\n)]*\bgit\s`)
	aCommit = regexp.MustCompile(`^(?:HEAD|@|main|master|origin/.*|[0-9a-f]{7,40})(?:[~^:.].*)?$`)
	// Where git's answer is only shown, or may be none.
	onlyShown = regexp.MustCompile(`(?:echo|printf)\s+"[^"]*"|[^;&|\n]*\|\s*(?:cat|head|tail|tee)\b[^;&|\n]*|[^;&|\n]*\|\|\s*(?:true|:|echo|printf)(?:\s[^;&\n]*|[;&\n]|$)`)
)

// longCheck: a longer command is not looked at for what decides it.
const longCheck = 10000

// hangsOnGit: the check passes or fails by what git answers. ends: git's own exit code can also be the check's.
func hangsOnGit(run string) (hangs, ends bool) {
	if len(run) > longCheck {
		return false, false
	}
	rest := onlyShown.ReplaceAllString(run, " ")
	if !oneOf(gitCommands(rest), asksChange) {
		return false, false
	}
	steps := stepEnds.Split(strings.TrimSpace(rest), -1)
	last, stops := steps[len(steps)-1], stopsAtOnce.MatchString(rest)
	hangs = decides.MatchString(last) || stops && decides.MatchString(rest)
	for _, m := range keeps.FindAllStringSubmatch(rest, -1) {
		hangs = hangs || regexp.MustCompile(`(?:\btest\s|\[|\bcase\s)[^;\n]*\$\{?`+m[1]+`\b`).MatchString(rest)
	}
	return hangs, stops || oneOf(gitCommands(last), asksChange)
}

func gitCommands(run string) (names []string) {
	for _, m := range gitFor.FindAllStringSubmatch(run, -1) {
		names = append(names, m[1])
	}
	return names
}

func oneOf(names, of []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(of, name) })
}

// AsksWhatChanged are the shell checks whose own text asks git about the files in the workspace.
func AsksWhatChanged(sp M) (checks []M) {
	for _, c := range util.Maps(sp["verify"]) {
		if run := util.S(c["run"]); c["type"] == "shell" && oneOf(gitCommands(run), asksChange) && !gitElsewhere.MatchString(run) {
			checks = append(checks, c)
		}
	}
	return checks
}

// repositoryAbove is the top of the repository that the starting files are a part of; "" when they have their own, or none.
func repositoryAbove(sp M) (above string, own bool) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return "", false
	}
	fixture = Resolve(fixture)
	for dir := fixture; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			if home, _ := os.UserHomeDir(); dir == Resolve(home) || dir == "/" {
				return "", dir == fixture // of dotfiles: no project
			}
			if dir == fixture {
				return "", true
			}
			return dir, false
		}
		if dir == filepath.Dir(dir) {
			return "", false
		}
	}
}

// noRepositoryCure says why there is none, and the way out.
func noRepositoryCure(sp M) string {
	above, own := repositoryAbove(sp)
	if own {
		return "the starting files have one, so it was removed or damaged since"
	}
	why, or, make := "the starting files (task.fixture_dir) have none of their own", "", "Unless the work is to make one, make it"
	if util.S(util.Get(sp, "task", "fixture_dir")) == "" {
		why = "the trial has no starting files (task.fixture_dir)"
	}
	if above != "" {
		rel, _ := filepath.Rel(above, Resolve(util.S(util.Get(sp, "task", "fixture_dir"))))
		why, make = why+", they are a part of the one in "+above, "Make one"
		or = fmt.Sprintf(", or set task.fixture_dir to %s and let the task and the checks work in %s", above, rel)
	}
	return why + ". " + make + " before the worker starts, with [[setup]] run = 'git init -q && git add -A && git -c user.name=ajx -c user.email=ajx@localhost " +
		"commit -q --no-verify --no-gpg-sign -m start'" + or
}

// GitCheckWarnings are for validate, doctor and a run before its worker starts.
func GitCheckWarnings(sp M) []string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if _, own := repositoryAbove(sp); fixture == "" || own || gitMade.MatchString(util.S(util.Get(sp, "task", "prompt_text"))) ||
		slices.ContainsFunc(util.Maps(sp["setup"]), func(c M) bool { return gitMade.MatchString(util.S(c["run"])) }) {
		return nil
	}
	for _, c := range AsksWhatChanged(sp) {
		inOne := func(m []string) bool { // a repository in a folder of the starting files
			at := m[1]
			if !filepath.IsAbs(at) {
				at = filepath.Join(fixture, at)
			}
			_, err := os.Lstat(filepath.Join(at, ".git"))
			return err == nil
		}
		if !slices.ContainsFunc(goesTo.FindAllStringSubmatch(util.S(c["run"]), -1), inOne) {
			return []string{fmt.Sprintf("the check %s asks git about the files, but the workspace has no git repository, so its answer says nothing about the work: %s",
				Repr(util.Str(c["name"])), noRepositoryCure(sp))}
		}
	}
	return nil
}

// FoundNoRepository are the git commands that found no repository, by git's event
// log (GIT_TRACE2_EVENT), or where it wrote none by the check's text and error output.
func FoundNoRepository(log []byte, run, stderr string) (names []string) {
	type call struct {
		name                          string
		found, failed, none, isCommit bool
		code                          int
	}
	calls, order := map[string]*call{}, []*call{}
	for _, line := range strings.Split(string(log), "\n") {
		var e struct {
			Event, Sid, Msg string
			Argv            []string
			Code            int
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		c := calls[e.Sid]
		if c == nil {
			c = &call{}
			calls[e.Sid], order = c, append(order, c)
		}
		switch e.Event {
		case "start":
			if m := gitFor.FindStringSubmatch("git " + strings.Join(e.Argv[min(1, len(e.Argv)):], " ")); m != nil {
				c.name = m[1]
			}
			c.isCommit = slices.ContainsFunc(e.Argv, aCommit.MatchString)
		case "def_repo":
			c.found = true
		case "error":
			c.failed, c.none = true, c.none || noRepository.MatchString(e.Msg)
		case "exit":
			c.code = e.Code
		}
	}
	for _, c := range order {
		// Git says it in the person's language: how it ended counts too. (`git diff a b` compares two files anywhere.)
		c.none = c.none || c.failed && (oneOf([]string{c.name}, asksChange) || oneOf([]string{c.name}, aboutVersion[:2])) && (c.code >= 128 || c.isCommit)
		if c.none && !c.found {
			names = append(names, c.name)
		}
	}
	if len(order) == 0 && noRepository.MatchString(stderr) {
		return gitCommands(run)
	}
	return names
}

// JudgeNoRepository says what it means for a check that these git commands found
// no repository. void: the check hangs on such an answer, so it means nothing that it passed or failed.
func JudgeNoRepository(sp M, run string, passed bool, names []string) (note string, void bool) {
	if len(names) == 0 {
		return "", false
	}
	own := gitCommands(run)
	note = "git found no repository in the workspace, and this check asked it (git " + names[0] + "): " + noRepositoryCure(sp)
	if hangs, ends := hangsOnGit(run); oneOf(names, asksChange) && (hangs || ends) { // else another command can have answered
		above, _ := repositoryAbove(sp)
		// The work can have been to make one: then a failure is one.
		wasAsked := above == "" || gitMade.MatchString(util.S(util.Get(sp, "task", "prompt_text"))) || !oneOf(names, compares)
		void = passed && hangs || !passed && !wasAsked
	}
	if void || !passed && slices.ContainsFunc(names, func(name string) bool { return slices.Contains(compares, name) && slices.Contains(own, name) }) || passed && (len(own) > 0 || slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(aboutVersion, name) })) {
		return note, void
	}
	return "", false
}

// ChangedByTheCopy are the files and folders that git calls changed in a new workspace: they could not stay as they are, or
// the copy leaves them out. Git only lists what it tracks: a command that compares writes the index of a repository, and starts its filters.
func ChangedByTheCopy(sp M, workspace string) []any {
	out := []any{}
	fixture := Resolve(util.S(util.Get(sp, "task", "fixture_dir")))
	if _, own := repositoryAbove(sp); !own || len(AsksWhatChanged(sp)) == 0 {
		return out
	}
	for _, name := range changedIn(fixture, workspace) {
		out = append(out, name)
	}
	return out
}

func changedIn(fixture, workspace string) (out []string) {
	inGit, _ := askGit(workspace, soon(), "", "ls-files", "-s", "-z")
	for _, listed := range strings.Split(inGit, "\x00") {
		about, name, _ := strings.Cut(listed, "\t")
		was, err := os.Lstat(filepath.Join(fixture, name))
		if name == "" || err != nil {
			continue
		}
		is, err := os.Lstat(filepath.Join(workspace, name))
		if strings.HasPrefix(about, "160000") { // a submodule
			_, none := os.Lstat(filepath.Join(workspace, name, ".git"))
			if none != nil || len(changedIn(filepath.Join(fixture, name), filepath.Join(workspace, name))) == 0 {
				continue
			}
		} else if err == nil && was.Mode().Type() == is.Mode().Type() && (was.Mode().IsRegular() && was.Size() == is.Size() && was.ModTime().Equal(is.ModTime()) ||
			sameThing(filepath.Join(fixture, name), filepath.Join(workspace, name), was, is, time.Time{})) {
			continue
		}
		for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) { // one name for a folder that is not there, or a Python environment
			if _, err := os.Lstat(filepath.Join(workspace, dir)); err != nil || isVenv(filepath.Join(workspace, dir)) {
				name = dir
			}
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// ChangedByTheCopySays is the line before the worker, and the note on a check that asks git.
func ChangedByTheCopySays(names []string) string {
	leave := ""
	for _, name := range names[:min(len(names), linksNamed)] {
		leave += " ':!" + name + "'"
	}
	if len(names) > linksNamed {
		leave += " ..."
	}
	return fmt.Sprintf("git calls %s changed in the workspace before the worker starts: a link with a full path, or one that "+
		"leads out of the project, cannot stay as it is in a copy, a Python environment gets the paths of the workspace, and reports of ajx and what leads "+
		"a tool to your own folder are left out. A check that asks git what changed sees that too. Commit a relative link to a place in "+
		"the project instead, take the rest out of git (`git rm -r --cached`), or leave it out of the check (`git diff --exit-code -- .%s`)", strings.Join(firstOf(names), ", "), leave)
}
