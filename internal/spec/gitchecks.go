package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	// A [[setup]] as ajx printed it once, or like it: one that git then sees, and one without what the project ignores.
	changedID     = regexp.MustCompile(`\bsed\s+(?:-[A-Za-z]+\s+)*(?:-\w*i|--in-place)[^\n]*?project_id[^\n]*?[\s"']((?:[\w.-]+/)*supabase/config\.(?:toml|jsonc?))\b`)
	settles       = regexp.MustCompile(`\bgit\s+(?:-[cC]\s+\S+\s+)*(?:commit|update-index)\b`)
	bareInit      = regexp.MustCompile(`\bgit(?:\s+-c\s+\S+)*\s+init(?:\s+(?:(?:-b|--initial-branch)\s+[^\s-]\S*|-\S+|\.)|\s*[\d&]*>+\s*[^\s;&|<>]+)*\s*(?:&&|;|\n)[\s\S]*?\bgit\s+(?:-[cC]\s+\S+\s+)*add\s`)
	bringsIgnored = regexp.MustCompile(`\.gitignore|info/exclude`)
	compareCall   = regexp.MustCompile(`\bgit\s+(?:-[cC]\s+\S+\s+|-\S+\s+)*(?:status|diff|diff-index|diff-files|ls-files\s+(?:-\S+\s+)*(?:-[a-z]*[mo]|--modified|--others))\b((?:\([a-z,]+\)|[^|;&()\n` + "`" + `])*)`)
	redirect      = regexp.MustCompile(`\d*[<>]+\s*\S*`)
	pathMagic     = regexp.MustCompile(`(?s)^:(?:([!^/]+)|\(([a-z,]+)\))(.*)`) // of a path that git gets
	plainPath     = regexp.MustCompile(`^[\w./@ +-]+$`)                        // fits between the quotes of a printed line
	plainPart     = regexp.MustCompile(`^[\w.*?@+\[\]-]+$`)
	inBrackets    = regexp.MustCompile(`[.+*?\[]`)
)

const startCommit = "git -c core.hooksPath=/dev/null -c user.name=ajx -c user.email=ajx@localhost commit -q --no-verify --no-gpg-sign -m start"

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

// whereRun is how the inside of a printed [[setup]] begins. A container may have no git, and does not have the person's folders.
func whereRun(sp M) string {
	for _, profile := range util.MapOr(sp["environments"]) {
		if util.MapOr(profile)["backend"] == "container" {
			return `location = "host", run = `
		}
	}
	return "run = "
}

// counts is the first check in whose answer git counts a change of the file at path that the worker did not make, or nil.
func counts(sp M, path string) M {
	for _, check := range AsksWhatChanged(sp) {
		run, folder := unquoted.Replace(strings.ReplaceAll(util.S(check["run"]), "\\\n", "")), ""
		if m := goesTo.FindStringSubmatch(run); m != nil {
			folder = m[1]
		}
		for _, asked := range compareCall.FindAllStringSubmatch(run, -1) {
			left, named, whole := false, false, false
			about, _, _ := strings.Cut(asked[1], " #")
			for _, word := range strings.Fields(redirect.ReplaceAllString(about, " ")) {
				kind, name, there := "", word, folder
				if m := pathMagic.FindStringSubmatch(word); m != nil {
					kind, name = m[1]+m[2], m[3]
				}
				if strings.Contains(kind, "/") || strings.Contains(kind, "top") {
					there = ""
				}
				there = filepath.Clean(filepath.Join(there, name))
				if strings.ContainsAny(kind, "!^") || strings.Contains(kind, "exclude") {
					left = left || strings.HasPrefix(path+"/", there+"/") || strings.HasSuffix(there, "*") && strings.HasPrefix(path, strings.TrimRight(there, "*"))
					continue
				}
				for _, name := range []string{there, filepath.Clean(name)} { // a `cd` before it may not hold there
					start, _, _ := strings.Cut(strings.NewReplacer("?", "*", "[", "*").Replace(name), "*")
					if _, err := os.Lstat(filepath.Join(util.OrStr(util.S(util.Get(sp, "task", "fixture_dir")), "/"), name)); start != name || err == nil {
						named, whole = true, whole || name == "." || strings.HasPrefix(path+"/", name+"/") || start != name && strings.HasPrefix(path, start)
					}
				}
			}
			if !left && (whole || !named) {
				return check
			}
		}
	}
	return nil
}

func leaveOut(path string) string {
	return "Leave that file out of each such check: `git diff --exit-code -- . ':!/" + path + "*'`, `git status --porcelain -- . ':!/" + path + "*'`. " +
		"They then do not see what the worker changes in it: test that by the text of the file"
}

// holdsUntil is what brings the person's own project_id back into the file at path after a [[setup]] changed it, and what does not; "" where git never saw it.
func holdsUntil(sp M, path, project string) string {
	setup, way, own := "", "", false
	for dir := path; dir != "."; { // a repository can also begin in a folder on the way to the file
		dir = filepath.Dir(dir)
		_, err := os.Lstat(filepath.Join(util.OrStr(util.S(util.Get(sp, "task", "fixture_dir")), "/nowhere"), dir, ".git"))
		own = own || err == nil
	}
	for _, c := range util.Maps(sp["setup"]) {
		setup += util.S(c["run"]) + "\n"
	}
	if own {
		way = "take as task.fixture_dir a copy of the project without any .git in it and with another project_id in that file"
	} else if at := changedID.FindStringIndex(setup); at != nil && gitMade.MatchString(setup[:at[0]]) {
		way = "write that [[setup]] before the one with `git init`"
	} else {
		return ""
	}
	return "the new name in " + path + " holds only until something takes the file back from git (`git checkout`, `git restore`, `git stash`, `git reset --hard`, another branch). " +
		"After that a `supabase db reset` empties your own local database, also a stopped one that a `supabase start` there has started again. " +
		"To be sure, " + way + ". If you go on without that, copy the docker volume supabase_db_" + project + " first"
}

type ignoreFile struct {
	path  string
	parts []string // the folders from there to the starting files
}

// ignoredAbove are the .gitignore files between the top of the repository and the starting files.
func ignoredAbove(sp M, above string) (files []ignoreFile, names string) {
	if above == "" {
		return nil, ""
	}
	rel, _ := filepath.Rel(above, Resolve(util.S(util.Get(sp, "task", "fixture_dir"))))
	parts, paths := strings.Split(rel, "/"), []string{}
	for i := range parts {
		path := filepath.Join(above, filepath.Join(parts[:i]...), ".gitignore")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			files, paths = append(files, ignoreFile{path, parts[i:]}), append(paths, path)
		}
	}
	return files, strings.Join(paths, ", ")
}

// namesOf is what a line of the .gitignore file at path can call this folder with, i folders down: its name, * and the like of a* and [Aa]pi.
func namesOf(path string, i int, folder string) []string {
	names := []string{folder, "*"}
	data, _ := os.ReadFile(path)
	for _, line := range strings.Split(strings.ReplaceAll(string(data[:min(len(data), 1<<20)]), "\r", ""), "\n") {
		parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(line, "!"), "/"), "/")
		if i < len(parts) && strings.ContainsAny(parts[i], "*?[") && !strings.Contains(parts[i], "**") && plainPart.MatchString(parts[i]) && !slices.Contains(names, parts[i]) {
			if like, err := filepath.Match(parts[i], folder); err == nil && like {
				names = append(names, parts[i])
			}
		}
	}
	return names
}

// makeOne is the command that makes a repository of the workspace, and what to know about it.
func makeOne(sp M, above string) (command, know string) {
	files, names := ignoredAbove(sp, above)
	fixture, brings, more := Resolve(util.OrStr(util.S(util.Get(sp, "task", "fixture_dir")), "/")), "", ""
	if len(files) > 0 && plainPath.MatchString(fixture) && len(files[0].parts) < 8 { // sed counts to nine
		var reads []string
		trial := filepath.Dir(Resolve(util.S(sp["path"])))
		at := func(path string) string {
			if strings.HasPrefix(trial+"/", above+"/") { // a trial in the same repository, which another person has elsewhere
				rel, _ := filepath.Rel(trial, path)
				return "$AJX_TRIAL_DIR/" + rel
			}
			return path
		}
		for _, file := range files { // a line without a path means every folder; one with a path means this one, or goes
			here, deep, last := "", "", ""
			for i, folder := range slices.Backward(file.parts) {
				name := "(" + inBrackets.ReplaceAllString(strings.Join(namesOf(file.path, i, folder), "|"), "[$0]") + ")/"
				here, deep = name+here, "("+name+deep+")?"
			}
			for _, folder := range file.parts {
				if last != "" {
					last = "(" + last + ")?"
				}
				last += inBrackets.ReplaceAllString(folder, "[$0]") + "/"
			}
			reads = append(reads, `sed -E -e "s,^(!?)/?\*\*/`+last+`([^[:space:]]),\1/\`+strconv.Itoa(len(file.parts)+1)+`," -e t -e "s,^(!?)/?`+here+`([^[:space:]]),\1/\`+strconv.Itoa(len(file.parts)+2)+`," -e t -e "s,^(!?)/?`+deep+`\*\*,\1**," -e t -e "/\/[^[:space:]]/d" "`+at(file.path)+`"`)
		}
		// What is ignored and tracked all the same stays tracked.
		brings = "mkdir -p .git/info && { " + strings.Join(reads, " && echo && ") + "; } > .git/info/exclude && " +
			`git -C "` + at(fixture) + `" -c core.fsmonitor=false ls-files -z | git check-ignore -z --stdin | git update-index --add --remove -z --stdin && `
	} else if len(files) > 0 {
		more = " Before its `git add`, write what " + names + " ignores there into .git/info/exclude: else git counts what the tests leave as work."
	} else if info, err := os.Stat(filepath.Join(fixture, ".gitignore")); err != nil || !info.Mode().IsRegular() {
		more = " Nothing is ignored there: name what the tests leave (`__pycache__`, `coverage`) in a .gitignore, else git counts it as work."
	}
	return "git init -q && " + brings + "git add -A && " + startCommit,
		" It holds one commit: a check against another one (`git diff origin/main`) finds none there, so ask for HEAD." + more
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
	command, know := makeOne(sp, above)
	return why + ". " + make + " before the worker starts, with [[setup]] " + whereRun(sp) + "'" + command + "'" + or + "." + know
}

// GitCheckWarnings are for validate, doctor and a run before its worker starts.
func GitCheckWarnings(sp M) (out []string) {
	fixture, checks, setup := util.S(util.Get(sp, "task", "fixture_dir")), AsksWhatChanged(sp), ""
	if fixture == "" || len(checks) == 0 {
		return nil
	}
	for _, c := range util.Maps(sp["setup"]) {
		setup += util.S(c["run"]) + "\n"
	}
	above, own := repositoryAbove(sp)
	for _, at := range changedID.FindAllStringSubmatchIndex(setup, -1) {
		path := setup[at[2]:at[3]]
		if check := counts(sp, path); check != nil && (own || gitMade.MatchString(setup[:at[0]])) && !settles.MatchString(setup[at[0]:]) {
			out = append(out, "the check "+Repr(util.Str(check["name"]))+" asks git what changed, and git counts what a [[setup]] changes in "+path+" as work: right work can fail, and no work can pass. "+leaveOut(path))
		}
	}
	if files, names := ignoredAbove(sp, above); len(files) > 0 && bareInit.MatchString(setup) && !bringsIgnored.MatchString(setup) {
		command, know := makeOne(sp, above)
		out = append(out, "the check "+Repr(util.Str(checks[0]["name"]))+" asks git about the files, and the [[setup]] that makes a repository does not know "+names+": what the tests leave and what you have built count as work, "+
			"so right work can fail, and no work can pass. Write it as [[setup]] "+whereRun(sp)+"'"+command+"'."+know)
	}
	if own || gitMade.MatchString(util.S(util.Get(sp, "task", "prompt_text"))) || gitMade.MatchString(setup) {
		return out
	}
	for _, c := range checks {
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
	return out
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
	inGit, _ := askGit(workspace, soon(), "", "ls-files", "-s", "-t", "-z")
	for _, listed := range strings.Split(inGit, "\x00") {
		about, name, _ := strings.Cut(listed, "\t")
		state, about, _ := strings.Cut(about, " ")
		was, err := os.Lstat(filepath.Join(fixture, name))
		if name == "" || err != nil || state == "S" { // S: git does not look for it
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
