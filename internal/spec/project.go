package spec

import (
	"bytes"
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
}

// quietFiles are written all the time by an editor, a watcher or a test tool, and hold nothing of the person's.
var quietFiles = regexp.MustCompile(`(?:^|/)(?:\.(?:pytest|mypy|ruff)_cache|node_modules/\.cache)(?:/|$)|(?:^|/)(?:\.eslintcache|\.DS_Store|Thumbs\.db|4913|\.#[^/]*|#[^/]*#|[^/]*~|\.[^/]*\.sw[a-z]|\.goutputstream-[^/]*|\.~lock\.[^/]*#)$`)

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
	var walk func(dir, rel string, all bool)
	walk = func(dir, rel string, all bool) {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			p.missing = append(p.missing, util.OrStr(strings.TrimSuffix(rel, "/"), "."))
		}
		for _, e := range entries {
			path, name := filepath.Join(dir, e.Name()), rel+e.Name()
			info, err := os.Lstat(path)
			if err != nil {
				continue // gone since
			}
			switch mode := info.Mode(); {
			case mode.IsRegular():
				p.marks[name] = fileState(info)
			case mode&os.ModeSymlink != 0:
				text, _ := os.Readlink(path)
				p.marks[name] = "l " + text
				real, err := filepath.EvalSymlinks(path)
				if err != nil || inside(real, p.Folder) {
					continue
				}
				if st, err := os.Stat(real); err == nil && st.Mode().IsRegular() {
					p.marks[name] += " " + fileState(st)
				} else if err == nil && st.IsDir() && !seen[real] && (all || !leaveOut(path)) {
					seen[real] = true
					walk(path, name+"/", all)
				}
			case !mode.IsDir():
				p.marks[name] = "o"
			case e.Name() == ".git": // each commit changes the rest of it
				if st, err := os.Lstat(filepath.Join(path, "config")); err == nil && st.Mode().IsRegular() {
					p.marks[name+"/config"] = fileState(st)
				}
				if isDir(filepath.Join(path, "hooks")) {
					walk(filepath.Join(path, "hooks"), name+"/hooks/", true)
				}
			case e.Name() == ".hg" || e.Name() == ".svn" || e.Name() == ".jj" || !all && leaveOut(path):
			default:
				p.marks[name] = fmt.Sprintf("d %o", mode.Perm())
				walk(path, name+"/", all)
			}
		}
	}
	walk(p.Folder, "", false)
	return p, nil
}

// fileState moves with each change of a file, also one that puts its size and time back.
func fileState(info fs.FileInfo) string {
	changed := info.ModTime().UnixNano()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		at := changeTime(st)
		changed = at.Nano()
	}
	return fmt.Sprintf("f %o %d %d %d", info.Mode().Perm(), info.Size(), info.ModTime().UnixNano(), changed)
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
	if err := os.WriteFile(path+".tmp", b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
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
	hidden := func(name string) bool {
		return slices.ContainsFunc(unread, func(dir string) bool { return dir == "." || inside(name, dir) && name != dir })
	}
	say := func(name, what string) {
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
			if is != was {
				say(name, "changed")
			}
			continue
		}
		if _, err := os.Lstat(filepath.Join(p.Folder, name)); err == nil || hidden(name) {
			continue // what the copy leaves out now, or cannot be seen
		}
		if !under[name] {
			say(name, "gone")
		}
		for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
			under[dir] = true
		}
	}
	for name, is := range p.marks {
		if _, there := before.marks[name]; there || hidden(name) {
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
		text := "Your project's folder changed while " + while + " ran: " + list + ". If that was not you, a command of the trial worked in your folder and not in the workspace."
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
