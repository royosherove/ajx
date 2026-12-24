package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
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

// ProjectFiles is a look at the project's folder: what each path was, without
// any content.
type ProjectFiles struct {
	Folder  string
	At      string
	marks   map[string]string
	missing []string // folders that could not be read
	own     []string // folders of ajx's own, of this trial or of another one in the project
}

// quietFiles are written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
var quietFiles = regexp.MustCompile(`(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|\.(?:cache|parcel-cache|ccls-cache|turbo|gradle|hypothesis|direnv|nyc_output|ipynb_checkpoints|history)|\.(?:nx|angular)/cache|node_modules/\.(?:cache|vite[\w-]*)|\.idea/shelf|\.tox|\.nox|htmlcov|\.next/cache|\.aider\.tags[^/]*|\.vscode/ipch)(?:/|$)|` +
	`^tags$|(?:^|/)(?:\.(?:eslint|stylelint)cache|\.coverage(?:\.[^/]*)?|[^/]*\.tsbuildinfo|\.aider\.(?:chat|input|llm)\.history[^/]*|\.idea/(?:workspace|usage\.statistics)\.xml|\.vscode/browse\.vc\.db[^/]*|[^/]*\.sublime-workspace|\.DS_Store|\._[^/]*|Thumbs\.db|TAGS|GTAGS|GRTAGS|GPATH|cscope\.out|desktop\.ini|\.directory|\.netrwhist|4913|\.#[^/]*|#[^/]*#|~\$[^/]*|[^/]*~|\.[^/]*\.sw[a-z]|\.[^/]*\.kate-swp|\.goutputstream-[^/]*|\.~lock\.[^/]*#)$`)

// LookAtProject looks at what the copy of the starting files takes, and at what
// can make git start a command. nil without starting files.
func LookAtProject(sp M) (*ProjectFiles, error) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil, nil
	}
	p := &ProjectFiles{Folder: Resolve(fixture), At: util.Now(), marks: map[string]string{}}
	if !isDir(p.Folder) {
		return nil, Errorf("%s is not there", p.Folder)
	}
	leaveOut, seen := FixtureLeavesOut(sp), map[string]bool{p.Folder: true}
	var visit func(path, name string, all bool)
	walk := func(dir, rel string, all bool) {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			p.missing = append(p.missing, util.OrStr(strings.TrimSuffix(rel, "/"), "."))
		}
		for _, e := range entries {
			visit(filepath.Join(dir, e.Name()), rel+e.Name(), all)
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
		for _, part := range []string{"HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(dir, part)); err == nil {
				p.marks[name+"/"+part] = "x"
			}
		}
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
			if base == ".git" {
				git(real, name)
			} else if st.IsDir() && !seen[real] && (all || !p.leaves(path, name, leaveOut)) {
				seen[real] = true
				walk(path, name+"/", all)
			}
		case !mode.IsDir():
			p.marks[name] = "o"
		case base == ".git":
			git(path, name)
		case base == ".hg":
			visit(filepath.Join(path, "hgrc"), name+"/hgrc", true)
		case base == ".svn" || base == ".jj" || !all && p.leaves(path, name, leaveOut):
		default:
			p.marks[name] = fileState(info)
			walk(path, name+"/", all)
		}
	}
	if st, err := os.Stat(p.Folder); err == nil {
		p.marks["."] = fileState(st)
	}
	walk(p.Folder, "", false)
	return p, nil
}

// leaves: the copy takes no folder of ajx's own. What another trial in the project has in its workspaces is known by its reports.
func (p *ProjectFiles) leaves(path, name string, leaveOut func(string) bool) bool {
	if !leaveOut(path) {
		return false
	}
	p.own = append(p.own, name)
	var states []string
	_ = filepath.WalkDir(path, func(at string, d os.DirEntry, err error) error {
		deep := strings.Count(at[len(path):], "/")
		if err == nil && d.IsDir() && d.Name() == "runs" && (deep == 1 || deep == 3) { // of one trial, or of all that lie beside it
			runs, _ := os.ReadDir(at)
			for _, e := range runs {
				states = append(states, filepath.Join(at, e.Name(), "state.json"))
			}
		}
		if err != nil || d.IsDir() && (d.Name() == "runs" || deep > 2) {
			return filepath.SkipDir
		}
		return nil
	})
	for _, state := range states {
		for _, at := range util.MapOr(util.ReadMap(state)["paths"]) {
			if rel, err := filepath.Rel(p.Folder, util.S(at)); util.S(at) != "" && err == nil && rel != "." && !strings.HasPrefix(rel, "../") {
				p.own = append(p.own, rel, filepath.Join(filepath.Dir(rel), ".gitignore")) // ajx writes that beside them
			}
		}
	}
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

// Save writes the look down, with NUL between the records: a name can hold anything else.
func (p *ProjectFiles) Save(path string) error {
	head, err := json.Marshal([]any{1, []byte(p.Folder), p.At, len(p.marks)})
	if err != nil {
		return err
	}
	b := bytes.NewBuffer(append(head, 0))
	for name, mark := range p.marks {
		b.WriteString(mark + "\x00" + name + "\x00")
	}
	err = os.WriteFile(path+".tmp", b.Bytes(), 0o600)
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		_ = os.Remove(path + ".tmp") // the attempt needs that room
	}
	return err
}

// ReadProjectFiles reads what Save wrote, in either CLI.
func ReadProjectFiles(path string) (*ProjectFiles, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(data), "\x00")
	var head []any
	p := &ProjectFiles{marks: map[string]string{}}
	if json.Unmarshal([]byte(parts[0]), &head) == nil && len(head) == 4 {
		var folder []byte
		_ = json.Unmarshal([]byte(`"`+util.S(head[1])+`"`), &folder)
		p.Folder, p.At = string(folder), util.S(head[2])
		if n, _ := util.Num(head[3]); head[0] == any(1.0) && len(parts) == int(n)*2+2 {
			for i := 1; i+1 < len(parts); i += 2 {
				p.marks[parts[i+1]] = parts[i]
			}
			return p, nil
		}
	}
	return nil, Errorf("what ajx wrote down of it before is damaged")
}

// Since names what was added, changed or gone since before, sorted; quiet is how
// many more there are that say nothing. unread: folders that hold more, maybe.
func (p *ProjectFiles) Since(before *ProjectFiles) (files []string, quiet int, unread []string) {
	unread = util.Uniq(append(slices.Clone(before.missing), p.missing...))
	own := append(slices.Clone(before.own), p.own...)
	hidden := func(name string) bool { // or ajx's own
		return slices.ContainsFunc(unread, func(dir string) bool { return dir == "." || inside(name, dir) && name != dir }) ||
			slices.ContainsFunc(own, func(dir string) bool { return inside(name, dir) || inside(dir, name) })
	}
	say := func(name, what string) {
		if name == "." {
			name = "the folder itself"
		}
		if quietFiles.MatchString(name) {
			quiet++
		} else {
			files = append(files, strings.Map(func(r rune) rune {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return '?'
				}
				return r
			}, name)+" ("+what+")")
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
			} else if is != was {
				say(name, whatChanged(was, is))
			}
			continue
		}
		if _, err := os.Lstat(filepath.Join(p.Folder, name)); err == nil || hidden(name) {
			continue // what the copy leaves out now, or cannot be seen
		}
		if !under[name] {
			say(name, "gone")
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
		if skip || hidden(name) {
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
	if files, count := util.Strings(rec["files"]), util.Int(rec["count"], 0); count > 0 {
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
		out = append(out, "ajx could not see whether your project's folder changed while "+while+" ran: "+why+".")
	}
	return strings.Join(out, " ")
}
