package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/royosherove/ajx/internal/util"
)

// What stood in the project's folder before an attempt and after it. No list of
// ways can name each one that leads a command back to the person's own folder
// (waysback.go), but what changed there can be seen. The Python CLI does the
// same (project_files.py), and each reads what the other wrote.

// ProjectFiles is a look at the project's folder: what each path was. The bytes
// are kept by kept.go.
type ProjectFiles struct {
	Folder    string
	Dev, Ino  string // its number on the disk, and its birth: another folder can come to that path, and it can get another path
	Born      any
	At        string
	marks     map[string]string
	real      map[string]string             // where each link that leads out leads to
	repos     map[string]map[string]string  // each repository: its files, to be kept; Since says nothing of them
	lost      []string                      // what Since found changed or gone
	refs      map[string]map[string]lostRef // of repositories: branches, tags and stashes
	quietGone []string                      // and folders of tools that say nothing
	Beside    []string                      // what is gone from below a repository
	Lacks     []string                      // the repositories that miss commits
	missing   []string                      // folders that could not be read
	own       []string                      // folders of ajx's own, of this trial or of another one in the project
	outs      []string                      // and those that hold the person's files too: what comes there says nothing
	reports   map[string]string             // what ajx wrote for other trials and runs, to be kept; only that it is gone is said
	more      int                           // of these, how many are no reports: a workspace
	notes     int                           // and how many ajx only names
}

// quietFiles are written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
var quietFiles = regexp.MustCompile(`(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|\.(?:cache|parcel-cache|ccls-cache|turbo|gradle|hypothesis|direnv|nyc_output|ipynb_checkpoints|history)|\.(?:nx|angular)/cache|node_modules/\.(?:cache|vite[\w-]*)|\.idea/shelf|\.tox|\.nox|htmlcov|\.next/cache|\.aider\.tags[^/]*|\.vscode/ipch)(?:/|$)|` +
	`^tags$|(?:^|/)(?:\.(?:eslint|stylelint)cache|\.coverage(?:\.[^/]*)?|[^/]*\.tsbuildinfo|\.aider\.(?:chat|input|llm)\.history[^/]*|\.idea/(?:workspace|usage\.statistics)\.xml|\.vscode/browse\.vc\.db[^/]*|[^/]*\.sublime-workspace|\.DS_Store|\._[^/]*|Thumbs\.db|TAGS|GTAGS|GRTAGS|GPATH|cscope\.out|desktop\.ini|\.directory|\.netrwhist|4913|\.#[^/]*|#[^/]*#|~\$[^/]*|[^/]*~|\.[^/]*\.sw[a-z]|\.[^/]*\.kate-swp|\.goutputstream-[^/]*|\.~lock\.[^/]*#)$`)

// LookAtProject looks at what the copy of the starting files takes, and at what
// can make git start a command. nil without starting files. repos: also at all
// files of the repositories in it.
func LookAtProject(sp M, repos bool) (*ProjectFiles, error) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil, nil
	}
	p := &ProjectFiles{Folder: Resolve(fixture), At: util.Now(), marks: map[string]string{}, real: map[string]string{}, repos: map[string]map[string]string{}, reports: map[string]string{}}
	if !isDir(p.Folder) {
		return nil, Errorf("%s is not there", p.Folder)
	}
	now := Folder(p.Folder)
	p.Dev, p.Ino, p.Born = util.S(now["dev"]), util.S(now["ino"]), now["born"]
	leaveOut, seen := FixtureLeavesOut(sp), map[string]bool{p.Folder: true}
	gitdirs := map[string]string{} // of files here, for repositories that lie elsewhere
	var visit func(path, name string, all bool)
	walk := func(dir, rel string, all bool) {
		for _, e := range p.list(dir, rel) {
			visit(filepath.Join(dir, e.Name()), rel+e.Name(), all)
		}
	}
	whole := func(dir, name, kind string) {
		for _, part := range repoParts[kind] {
			if lexistsThere(dir + "/" + part) {
				p.marks[name+"/"+part] = "x"
			}
		}
	}
	// git: of a repository only what can make git start a command, and whether it is whole: each commit changes the rest.
	var git func(dir, name string)
	git = func(dir, name string) {
		for _, part := range []string{"info/attributes", "hooks"} {
			visit(filepath.Join(dir, part), name+"/"+part, true)
		}
		for _, part := range []string{"config", "config.worktree"} {
			if isFile(filepath.Join(dir, part)) {
				p.marks[name+"/"+part] = gitConfigState(smallText(filepath.Join(dir, part)))
			}
		}
		whole(dir, name, ".git")
		_ = filepath.WalkDir(filepath.Join(dir, "modules"), func(path string, d os.DirEntry, err error) error { // submodules
			if err != nil || !d.IsDir() || !isFile(filepath.Join(path, "config")) && !isFile(filepath.Join(path, "HEAD")) {
				return nil
			}
			git(path, name+path[len(dir):])
			return filepath.SkipDir
		})
	}
	visit = func(path, name string, all bool) {
		info, err := os.Lstat(path)
		if err != nil {
			return // gone since
		}
		switch mode, base := info.Mode(), filepath.Base(path); {
		case mode.IsRegular():
			p.marks[name] = fileState(info)
			if base == ".git" {
				if repo := repositoryNamed(path); isRepo(repo) && !inside(repo, p.Folder) { // a worktree, or a submodule: ajx keeps no copy of that
					p.repos[name], gitdirs[repo] = map[string]string{repo: noCopy}, filepath.Dir(path)
				}
			}
		case mode&os.ModeSymlink != 0:
			text, _ := os.Readlink(path)
			p.marks[name] = "l " + text
			real, err := filepath.EvalSymlinks(path)
			if err != nil || inside(real, p.Folder) {
				return
			}
			st, err := os.Stat(real)
			if err != nil || !st.IsDir() && !st.Mode().IsRegular() {
				return
			}
			p.marks[name] += " " + fileState(st)
			p.real[name] = real
			if base == ".git" {
				git(real, name)
				gitdirs[real] = filepath.Dir(path)
			} else if st.IsDir() && !seen[real] && (all || !p.leaves(sp, path, name, repos, leaveOut, visit)) {
				seen[real] = true
				walk(path, name+"/", all)
			}
		case !mode.IsDir():
			p.marks[name] = "o"
		case repoParts[base] != nil:
			if base == ".git" {
				git(path, name)
			} else {
				whole(path, name, base)
				visit(path+"/hgrc", name+"/hgrc", true)
			}
			files := map[string]string{name: fileState(info)}
			p.repos[name] = files
			_ = filepath.WalkDir(path, func(at string, d os.DirEntry, err error) error {
				if !repos {
					return filepath.SkipAll
				}
				if err == nil && d.Type()&os.ModeSymlink != 0 {
					text, _ := os.Readlink(at)
					files[name+at[len(path):]] = "l " + text
					return nil
				}
				if err != nil || !d.IsDir() && (!d.Type().IsRegular() || strings.HasSuffix(at, ".lock")) {
					return nil
				}
				if st, err := d.Info(); err == nil {
					files[name+at[len(path):]] = fileState(st)
				}
				return nil
			})
		case !all && p.leaves(sp, path, name, repos, leaveOut, visit):
		default:
			p.marks[name] = fileState(info)
			walk(path, name+"/", all)
		}
	}
	if st, err := os.Stat(p.Folder); err == nil {
		p.marks["."] = fileState(st)
	}
	walk(p.Folder, "", false)
	if !repos {
		return p, nil
	}
	for top := filepath.Dir(p.Folder); top != filepath.Dir(top) && !lexistsThere(p.Folder+"/.git"); top = filepath.Dir(top) { // the project is a part of a repository
		at := Resolve(top + "/.git")
		if isFile(at) {
			at = repositoryNamed(top + "/.git")
		}
		if isRepo(at) {
			gitdirs[at] = top
			break
		}
	}
	maps.DeleteFunc(gitdirs, func(at, _ string) bool { return !isRepo(at) })
	p.refs = refsOfFolder(gitdirs)
	for name := range p.repos { // git keeps its branches in tables
		if at := p.Folder + "/" + name; isDir(at + "/reftable") {
			p.refs[name] = refsAt(at)
			for ref, one := range p.refs[name] {
				one.top = filepath.Dir(at)
				p.refs[name][ref] = one
			}
		}
	}
	return p, nil
}

// leaves: the copy takes no folder of ajx's own. What another trial in the project has in its workspaces is known by its reports.
func (p *ProjectFiles) leaves(sp M, path, name string, keep bool, leaveOut func(string) bool, visit func(path, name string, all bool)) bool {
	output, reports, _, workspaces, temp := ownFolders(sp)
	runs := KeptFor(output).linkedRuns() // the attempts can be seen by another way
	if real := Resolve(path); real != temp && (real == output || real == reports || real == workspaces || outputOfTrialIn(real, p.Folder) || filepath.Dir(real) != runs && isAttempt(real)) {
		p.among(sp, path, name, keep, visit)
		return true
	} else if !leaveOut(path) {
		return false
	}
	if runs != "" {
		real := Resolve(path)
		attempts := []string{""}
		if real == runs {
			attempts = nil
			for _, e := range p.list(path, name) {
				attempts = append(attempts, "/"+e.Name())
			}
		} else if filepath.Dir(real) != runs {
			attempts = nil
		}
		for _, one := range attempts {
			if state := attemptIn(path + one); state != nil {
				p.attempt(path+one, name+one, state, keep, true)
			}
		}
		if len(attempts) > 0 {
			return true
		}
	}
	p.own = append(p.own, name)
	return true
}

// gitConfigState leaves out which branch follows which: git and editors write that all day.
func gitConfigState(text string) string {
	var kept []string
	branch := false
	for _, line := range strings.Split(text, "\n") {
		if line = strings.Trim(line, " \t\r\v\f"); strings.HasPrefix(line, "[") {
			branch = strings.HasPrefix(strings.ToLower(line), "[branch")
		}
		if line != "" && !branch {
			kept = append(kept, line)
		}
	}
	return fmt.Sprintf("g %x", sha256.Sum256([]byte(strings.Join(kept, "\n"))))
}

// whatChanged: only the attributes when size and time are as before: another mode, or someone put the time back.
func whatChanged(was, is string) string {
	a, b := strings.Split(was, " "), strings.Split(is, " ")
	if a[0] == "d" && b[0] == "d" || a[0] == "f" && b[0] == "f" && slices.Equal(a[2:4], b[2:4]) {
		return "attributes changed"
	}
	return "changed"
}

// fileState moves with each change of a file, also one that puts its size and time back. The time of a folder moves with
// each temporary file in it, so only its mode counts.
func fileState(info fs.FileInfo) string {
	mode, changed, links := uint32(info.Mode().Perm()), info.ModTime().UnixNano(), uint64(1)
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		at := changeTime(st)
		mode, changed, links = uint32(st.Mode)&0o7777, at.Nano(), uint64(st.Nlink)
	}
	if info.IsDir() {
		return fmt.Sprintf("d %o", mode)
	}
	return fmt.Sprintf("f %o %d %d %d %d", mode, info.Size(), info.ModTime().UnixNano(), changed, links)
}

// linkedOnly: another name was made for the file, or taken away: package managers do it with every install (uv, pnpm).
func linkedOnly(was, is string) bool {
	a, b := strings.Split(was, " "), strings.Split(is, " ")
	return len(a) == 6 && len(b) == 6 && slices.Equal(a[:4], b[:4]) && (a[5] != "1" || b[5] != "1")
}

// Save writes the look down. 2: with the files of the repositories, which an older ajx would take for new ones. 3: with branches. 4: with reports.
func (p *ProjectFiles) Save(path string) error {
	version, pairs := 1, make([][2]string, 0, len(p.marks))
	for name, mark := range p.marks {
		pairs = append(pairs, [2]string{name, mark})
	}
	for name, real := range p.real {
		version, pairs = 2, append(pairs, [2]string{name, "t " + real})
	}
	for _, files := range p.repos {
		for name, state := range files {
			version, pairs = 2, append(pairs, [2]string{name, "r " + state})
		}
	}
	for repo, refs := range p.refs {
		for ref, one := range refs {
			text, err := json.Marshal([]string{ref, one.id, one.text, one.top})
			if err != nil {
				return err
			}
			version, pairs = 3, append(pairs, [2]string{repo, "c " + string(text)})
		}
	}
	for name, state := range p.reports {
		version, pairs = 4, append(pairs, [2]string{name, "k " + state})
	}
	return writeRecords(path, []any{version, []byte(p.Folder), p.At, len(pairs)}, pairs)
}

// writeRecords puts NUL between the names and marks: a name can hold anything else.
func writeRecords(path string, head []any, pairs [][2]string) error {
	first, err := json.Marshal(head)
	if err != nil {
		return err
	}
	b := bytes.NewBuffer(append(first, 0))
	for _, pair := range pairs {
		b.WriteString(pair[1] + "\x00" + pair[0] + "\x00")
	}
	err = os.WriteFile(path+".tmp", b.Bytes(), 0o600)
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		_ = os.Remove(path + ".tmp") // the attempt needs that room
	} else {
		util.Wrote(path, false)
	}
	return err
}

// readRecords gives the head, which ends with the number of the pairs, and these.
func readRecords(path string) (head []any, pairs [][2]string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(string(data), "\x00")
	if json.Unmarshal([]byte(parts[0]), &head) == nil && len(head) > 0 {
		if n, _ := util.Num(head[len(head)-1]); len(parts) == int(n)*2+2 {
			for i := 1; i+1 < len(parts); i += 2 {
				pairs = append(pairs, [2]string{parts[i+1], parts[i]})
			}
			return head, pairs, nil
		}
	}
	return nil, nil, Errorf("what ajx wrote down of it before is damaged")
}

// ReadProjectFiles reads what Save wrote, in either CLI.
func ReadProjectFiles(path string) (*ProjectFiles, error) {
	head, pairs, err := readRecords(path)
	if err != nil {
		return nil, err
	}
	if len(head) != 4 || head[0] != any(1.0) && head[0] != any(2.0) && head[0] != any(3.0) && head[0] != any(4.0) {
		return nil, Errorf("what ajx wrote down of it before is damaged")
	}
	var folder []byte
	_ = json.Unmarshal([]byte(`"`+util.S(head[1])+`"`), &folder)
	files := map[string]string{}
	p := &ProjectFiles{Folder: string(folder), At: util.S(head[2]), marks: map[string]string{}, real: map[string]string{}, repos: map[string]map[string]string{"": files}, reports: map[string]string{}, refs: map[string]map[string]lostRef{}}
	for _, pair := range pairs {
		if state, ok := strings.CutPrefix(pair[1], "r "); ok {
			files[pair[0]] = state
		} else if state, ok := strings.CutPrefix(pair[1], "k "); ok {
			p.reports[pair[0]] = state
		} else if text, ok := strings.CutPrefix(pair[1], "c "); ok {
			var one []string
			if json.Unmarshal([]byte(text), &one) != nil || len(one) != 4 {
				return nil, Errorf("what ajx wrote down of it before is damaged")
			} else if p.refs[pair[0]] == nil {
				p.refs[pair[0]] = map[string]lostRef{}
			}
			p.refs[pair[0]][one[0]] = lostRef{ref: one[0], id: one[1], text: one[2], top: one[3]}
		} else if real, ok := strings.CutPrefix(pair[1], "t "); ok {
			p.real[pair[0]] = real
		} else {
			p.marks[pair[0]] = pair[1]
		}
	}
	return p, nil
}

// ReadSome: this look could read some of the folders.
func (p *ProjectFiles) ReadSome(folders []string) bool {
	return slices.ContainsFunc(folders, func(dir string) bool { return !slices.Contains(p.missing, dir) })
}

// ProjectGone is the look at a project whose folder is not there any more.
func ProjectGone(folder string) *ProjectFiles {
	return &ProjectFiles{Folder: folder, At: util.Now(), marks: map[string]string{}}
}

// ProjectName is a name that any screen and any JSON reader takes, the same in both CLIs.
func ProjectName(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, name)
}

// Since names what was added, changed or gone since before, sorted; quiet is how
// many more there are that say nothing. unread: folders that hold more, maybe.
func (p *ProjectFiles) Since(before *ProjectFiles) (files []string, quiet int, unread []string) {
	unread = util.Uniq(append(slices.Clone(before.missing), p.missing...))
	own, outs := append(slices.Clone(before.own), p.own...), append(slices.Clone(before.outs), p.outs...)
	hidden := func(name string) bool { // or ajx's own
		return slices.ContainsFunc(unread, func(dir string) bool { return dir == "." || inside(name, dir) && name != dir }) ||
			slices.ContainsFunc(own, func(dir string) bool { return inside(name, dir) || inside(dir, name) }) ||
			slices.ContainsFunc(outs, func(dir string) bool {
				return inside(dir, name) || inside(name, dir) && passing.MatchString(filepath.Base(name))
			})
	}
	say := func(name, what string) {
		if name == "." {
			name = "the folder itself"
		}
		if quietFiles.MatchString(name) {
			quiet++
		} else {
			files = append(files, ProjectName(name)+" ("+what+")")
		}
	}
	under := map[string]bool{} // folders that hold a path that is gone: that says it
	for _, name := range slices.Backward(util.SortedKeys(before.marks)) {
		was := before.marks[name]
		is, there := p.marks[name]
		if there {
			if slices.ContainsFunc(own, func(dir string) bool { return inside(name, dir) }) {
				continue // another trial's workspace
			}
			if is != was && linkedOnly(was, is) {
				quiet++
				p.lose(name) // or it was written over, and its time put back: the bytes tell
			} else if is != was {
				say(name, whatChanged(was, is))
				p.lose(name)
			}
			continue
		}
		if len(p.marks) > 0 && lexistsThere(filepath.Join(p.Folder, name)) || hidden(name) { // else another folder is in its place
			continue // what the copy leaves out now, or cannot be seen
		}
		if !under[name] {
			say(name, "gone")
		}
		if p.lose(name); was[0] == 'd' && quietFiles.MatchString(name) && !quietFiles.MatchString(filepath.Dir(name)) {
			p.quietGone = append(p.quietGone, name)
		}
		for dir := filepath.Dir(name); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			under[dir] = true
		}
	}
	links := map[string]bool{}
	for name, is := range p.marks {
		if _, there := before.marks[name]; !there && strings.HasPrefix(is, "l ") {
			links[name] = true
		}
	}
	for name, is := range p.marks {
		_, skip := before.marks[name]
		for dir := filepath.Dir(name); !skip && dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			skip = links[dir] // a new link is one new thing
		}
		if skip || hidden(name) || slices.ContainsFunc(outs, func(dir string) bool { return inside(name, dir) }) {
			continue
		}
		if strings.HasPrefix(is, "d ") {
			if inner, err := os.ReadDir(filepath.Join(p.Folder, name)); err != nil || len(inner) > 0 {
				continue // what is in it is named, or is ajx's own
			}
		}
		say(name, "new")
	}
	slices.Sort(files)
	return files, quiet, unread
}

func (p *ProjectFiles) lose(name string) {
	if !quietFiles.MatchString(name) {
		p.lost = append(p.lost, name)
	}
}

// MergeProjectChanges is what two looks one after the other come to: a file that was made and is gone again is no change.
func MergeProjectChanges(before, after []string) []string {
	all := map[string]string{}
	for _, list := range [][]string{before, after} {
		for _, item := range list {
			at := strings.LastIndex(item, " (")
			if at < 0 {
				continue
			}
			name, what := item[:at], strings.Trim(item[at:], " ()")
			switch was := all[name]; {
			case was == "new" && what == "gone":
				delete(all, name)
			case was == "new" || was == "changed" && what != "gone":
			case was == "gone" && what == "new":
				all[name] = "changed"
			default:
				all[name] = what
			}
		}
	}
	out := []string{}
	for name, what := range all {
		out = append(out, name+" ("+what+")")
	}
	slices.Sort(out)
	return out
}

// JoinProjectChanges puts the changes of several attempts together, each name once.
func JoinProjectChanges(lists ...[]string) []string {
	all := map[string]string{}
	for _, list := range lists {
		for _, item := range list {
			at := max(0, strings.LastIndex(item, " ("))
			if was, there := all[item[:at]]; there && was != item[at:] {
				all[item[:at]] = " (changed)"
			} else {
				all[item[:at]] = item[at:]
			}
		}
	}
	out := []string{}
	for name, what := range all {
		out = append(out, name+what)
	}
	slices.Sort(out)
	return out
}

// StoppedBeforeLook is why ajx did not look, on the record from the start of an attempt on.
const StoppedBeforeLook = "it was stopped before it looked again"

// reposAsOne names a repository that is gone as one thing, after the person's own files: its many files say nothing.
func reposAsOne(files []string, count int) ([]string, int) {
	var own, repos []string
	gone := map[string]bool{}
	for _, item := range files {
		if name, is := strings.CutSuffix(item, " (gone)"); is {
			gone[name] = true
		}
	}
	whole := func(name string) string { // the outermost one that the name lies in and that is gone; what it is, its parts tell
		for i := range len(name) {
			if repo := name[:i]; name[i] == '/' && repoOf(repo) != "" {
				parts := repoParts[filepath.Base(repo)]
				if parts == nil {
					parts = repoParts[".git"]
				}
				if !slices.ContainsFunc(parts, func(part string) bool { return !gone[repo+"/"+part] }) {
					return repo
				}
			}
		}
		return ""
	}
	for _, item := range files {
		repo := ""
		if name, is := strings.CutSuffix(item, " (gone)"); is {
			repo = whole(name)
		}
		if repo == "" {
			own = append(own, item)
		} else if repo += " (gone)"; !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	return append(own, repos...), count - len(files) + len(own) + len(repos)
}

// ProjectNote is what a person is told of an attempt's record (state.json,
// project_folder); "" for nothing. several: for more attempts that say the same. A
// record that is still open says that ajx did not look, when no ajx works on it.
func ProjectNote(record any, several bool) string {
	rec, while := util.Map(record), "this attempt"
	if rec == nil {
		return ""
	}
	if several {
		while = "these attempts"
	}
	var out []string
	if files, count := reposAsOne(util.Strings(rec["files"]), util.Int(rec["count"], 0)); count > 0 {
		shown := files[:min(5, len(files))]
		list := strings.Join(shown, ", ")
		if more := count - len(shown); more > 0 {
			list += fmt.Sprintf(" and %d more", more)
		}
		text := "Your project's folder changed while " + while + " ran: " + list + ". If that was not you or a program of yours, a command of the trial worked in your folder and not in the workspace."
		if util.Truthy(rec["paused"]) {
			text += " ajx was stopped in between, so this counts what changed in the pause too."
		}
		out = append(out, text)
	}
	if why := util.S(rec["not_looked"]); why != "" {
		finish := ""
		if why == StoppedBeforeLook {
			finish = " The next `ajx run` of this trial looks, and names what changed and how to put it back."
		}
		out = append(out, "ajx could not see whether your project's folder changed while "+while+" ran: "+why+"."+finish)
	}
	return strings.Join(out, " ")
}
