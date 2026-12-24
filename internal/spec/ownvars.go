package spec

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// The person's shell can hold full paths into the starting files: PYTHONPATH
// or NODE_PATH, the project's bin on the PATH, an option in CFLAGS or
// NODE_OPTIONS (direnv and Makefiles set them). A command in the workspace that
// inherits them works with the person's files. No name of a variable matters
// here: a path into the starting files becomes the same path in the workspace.
// The Python CLI does the same (ownvars.py).

// keptVars are not touched: ajx's own, the shell's own, where a person's home
// and sign-in are, and what other parts of ajx settle.
var keptVars = regexp.MustCompile(`^(?:AJX_.*|_|PWD|OLDPWD|SHELL|HOME|SSH_.*|GPG_.*|AWS_.*|GOOGLE_.*|AZURE_.*|CLAUDE.*|ANTHROPIC.*|` +
	`CODEX.*|OPENAI.*|KIRO.*|COPILOT.*|GEMINI.*|CURSOR.*|GH_.*|GITHUB_.*|GIT_.*)$`)

// kept: GITHUB_WORKSPACE is the checkout itself, the other names of an Action are not.
func kept(name string) bool { return keptVars.MatchString(name) && name != "GITHUB_WORKSPACE" }

type pathMap struct {
	folders   []string // the starting files' folder: resolved, and as the trial names it
	besides   []string // other folders whose path starts with the same letters: "/p/app tools" beside /p/app
	workspace string
	leaveOut  func(path string) bool
	temp      string // the temporary folder: not copied, but the workspace has its own
}

func newPathMap(folders []string, workspace string, leaveOut func(path string) bool) pathMap {
	return pathMap{util.Uniq(folders), besides(folders), workspace, leaveOut, Resolve(os.TempDir())}
}

// besides are the files and folders beside each folder whose name starts with its name.
func besides(folders []string) []string {
	var out []string
	for _, folder := range util.Uniq(folders) {
		dir, _ := os.Open(filepath.Dir(folder))
		names, _ := dir.Readdirnames(-1) // what cannot be listed is not known
		_ = dir.Close()
		for _, name := range names {
			if base := filepath.Base(folder); name != base && strings.HasPrefix(name, base) {
				path := filepath.Join(filepath.Dir(folder), name)
				out = append(out, path, strings.ReplaceAll(path, " ", `\ `))
			}
		}
	}
	return out
}

// otherPath reports whether text starts with a path beside the starting files, not with one into them.
func otherPath(text string, besides []string) bool {
	for _, path := range besides {
		if rest, ok := strings.CutPrefix(text, path); ok && pathEnd.MatchString(rest) {
			return true
		}
	}
	return false
}

// below is what follows the starting files' folder in path, false for a path that is not in it.
func (m pathMap) below(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	clean := filepath.Clean(path)
	// As it is written, then by way of the links in it, and of the last part too.
	for _, place := range []string{clean, filepath.Join(Resolve(filepath.Dir(clean)), filepath.Base(clean)), Resolve(clean)} {
		if m.workspace != "" && inside(place, m.workspace) {
			return "", false // the copy itself, when the workspace is inside the starting files
		}
		for _, folder := range m.folders {
			if folder != "/" && inside(place, folder) {
				return strings.TrimPrefix(place, folder), true
			}
		}
	}
	return "", false
}

// copied is the workspace's place for path, "" when it is not among what is copied.
func (m pathMap) copied(path string) string {
	rel, ok := m.below(path)
	if !ok {
		return ""
	}
	// Every folder on the way: what ajx leaves out, it leaves out whole.
	for at := rel; at != "" && at != "/" && at != "."; at = filepath.Dir(at) {
		if place := m.folders[0] + at; m.leaveOut(place) && !inside(m.temp, Resolve(place)) && !inside(Resolve(place), m.temp) {
			return ""
		}
	}
	own := m.workspace + rel
	if strings.HasSuffix(path, "/") && !strings.HasSuffix(own, "/") {
		own += "/"
	}
	return own
}

var (
	pathEnd   = regexp.MustCompile(`^(?:[^\w.-]|$)`)
	pathRest  = regexp.MustCompile("^(?:/[^\\s\"'`,;:|()<>]*)?")
	pathStart = regexp.MustCompile(`(?:^|[^\w./-]|:/+|^/+|(?:^|[^\w./-])--?[A-Za-z][\w-]*)$`)
	// A full path in a text, and what stands before it.
	fullPath = regexp.MustCompile("(^|[^\\w./:-]|(?:^|[^\\w./-])--?[A-Za-z][\\w-]*)(/[^/\\s\"'`,;:|()<>][^\\s\"'`,;:|()<>]*)")
)

// value gives the text of a variable with each path into the starting files as
// the workspace's own.
func (m pathMap) value(text string) string {
	if !strings.Contains(text, "/") {
		return text
	}
	parts := strings.Split(text, ":")
	for i, part := range parts {
		if own := m.copied(part); own != "" && !strings.HasPrefix(part, "//") && !m.several(part) {
			parts[i] = own
			continue
		}
		parts[i] = m.within(part, i > 0)
	}
	return strings.Join(parts, ":")
}

// several: part is more than one path (LUA_PATH="/p/?.lua;/p/lib/?.lua"), unless a file has that name.
func (m pathMap) several(part string) bool {
	if _, err := os.Lstat(part); err == nil {
		return false
	}
	return len(fullPath.FindAllString(part, 2)) > 1
}

// within maps the paths inside one text: -I/home/me/project/include. later: a ":" stands before the text.
func (m pathMap) within(text string, later bool) string {
	for _, folder := range m.folders {
		if folder == "/" {
			continue
		}
		out, last := "", 0
		for at := 0; ; {
			i := strings.Index(text[at:], folder)
			if i < 0 {
				break
			}
			i += at
			end := i + len(folder)
			at = end
			before := text[:i]
			if !pathEnd.MatchString(text[end:]) || !pathStart.MatchString(before) || strings.HasPrefix(before, "/") && strings.Trim(before, "/") == "" && !later || otherPath(text[i:], m.besides) {
				continue
			}
			if own := m.copied(folder + pathRest.FindString(text[end:])); own != "" {
				out, last = out+text[last:i]+m.workspace, end
			}
		}
		text = out + text[last:]
	}
	// By way of a link: another name of the same folder.
	out, last := "", 0
	for _, at := range fullPath.FindAllStringSubmatchIndex(text, -1) {
		settled := false
		for _, folder := range m.folders {
			rest, ok := strings.CutPrefix(text[at[4]:], folder)
			settled = settled || ok && pathEnd.MatchString(rest)
		}
		if own := m.copied(text[at[4]:at[5]]); own != "" && !settled {
			out, last = out+text[last:at[4]]+own, at[5]
		}
	}
	return out + text[last:]
}

// ownVars points the variables that a command inherits at the workspace. drop: those that it does not get.
func ownVars(sp M, fixture, workspace string, env map[string]string, drop []string) {
	m := newPathMap([]string{Resolve(fixture), filepath.Clean(fixture)}, workspace, FixtureLeavesOut(sp))
	for name, value := range util.Environ() {
		if _, set := env[name]; set || kept(name) || util.Dropped(name, drop) {
			continue
		}
		if own := m.value(value); own != value {
			env[name] = own
			if rel, ok := m.below(m.temp); ok && isDir(workspace) { // who makes a workspace also closes it
				_ = os.MkdirAll(workspace+rel, 0o755) // a tool fails without it, and says so
			}
		}
	}
}

// ShellLeadsBack are the variables of env that hold a path into the starting files.
func ShellLeadsBack(sp M, workspace string, env map[string]string) []string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	m, out := newPathMap([]string{Resolve(fixture), filepath.Clean(fixture)}, workspace, FixtureLeavesOut(sp)), []string{}
	for _, name := range util.SortedKeys(env) {
		if !kept(name) && m.value(env[name]) != env[name] {
			out = append(out, name)
		}
	}
	return out
}

// ---------------------------------------------------------------- dependency lists

// A compiler writes down which files an object was made from (gcc -MMD), and
// make reads it: with full paths, make in the workspace looks at the person's
// headers and says "up to date" after the worker changed one.

var (
	listName = regexp.MustCompile(`(?:\.(?:d|dd|dep|deps|depend|P|Po|Plo|Tpo)|^\.?dep(?:s|end(?:s|encies)?)(?:\.mk)?)$`)
	listRule = regexp.MustCompile(`^[^\s:=#][^:=]*:(?:[ \t][^=]*)?$`)
)

// dependencyList reports whether text holds rules without commands only, as compilers write them.
func dependencyList(text string) bool {
	rules := false
	for _, line := range strings.Split(strings.NewReplacer("\\\r\n", " ", "\\\n", " ").Replace(text), "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !listRule.MatchString(line) {
			return false
		}
		rules = true
	}
	return rules
}

// ownList points a copied dependency list at the workspace and keeps its time, which make compares.
func (c ownCopy) ownList(path string) error {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := string(data)
	escaped := strings.NewReplacer(" ", `\ `, "#", `\#`, "$", "$$").Replace
	own := text
	for _, folder := range util.Uniq([]string{c.fixture, c.typed}) {
		if folder != "/" {
			own = replacePath(own, escaped(folder), escaped(c.workspace))
		}
	}
	if own == text || !dependencyList(text) {
		return nil
	}
	// As a new file: there can be thousands, and XFS waits for the disk when one is emptied and written again.
	if os.Remove(path) != nil { // in a folder that nobody may write in
		err = rewrite(path, own)
	} else {
		err = os.WriteFile(path, []byte(own), st.Mode().Perm())
	}
	if err != nil {
		return err
	}
	return os.Chtimes(path, st.ModTime(), st.ModTime())
}

func replacePath(text, from, to string) string {
	out, last := "", 0
	for at := 0; ; {
		i := strings.Index(text[at:], from)
		if i < 0 {
			return out + text[last:]
		}
		i, at = i+at, i+at+len(from)
		if (at == len(text) || strings.ContainsRune("/ \t\n\r:", rune(text[at]))) && (i == 0 || strings.ContainsRune(" \t\n\r:", rune(text[i-1]))) {
			out, last = out+text[last:i]+to, at
		}
	}
}
