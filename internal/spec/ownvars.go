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

// keptVars are not touched: ajx's own, the shell's own, where a person's home,
// sign-in and temporary files are, and what other parts of ajx settle.
var keptVars = regexp.MustCompile(`^(?:AJX_.*|_|PWD|OLDPWD|SHELL|HOME|TMPDIR|TMP|TEMP|ZDOTDIR|XDG_.*|SSH_.*|GPG_.*|AWS_.*|GOOGLE_.*|AZURE_.*|CLAUDE.*|ANTHROPIC.*|` +
	`CODEX.*|OPENAI.*|KIRO.*|COPILOT.*|GEMINI.*|CURSOR.*|GH_.*|GITHUB_.*|GIT_.*)$`)

type pathMap struct {
	folders   []string // the starting files' folder: resolved, and as the trial names it
	workspace string
	leaveOut  func(path string) bool
}

func newPathMap(sp M, fixture, workspace string) pathMap {
	return pathMap{util.Uniq([]string{Resolve(fixture), filepath.Clean(fixture)}), workspace, FixtureLeavesOut(sp)}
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
		if m.leaveOut(m.folders[0] + at) {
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
	pathRest  = regexp.MustCompile("^(?:/[^\\s\"'`,;:()<>]*)?")
	pathStart = regexp.MustCompile(`(?:^|[^\w./-]|:/+|^/+|(?:^|[^\w./-])--?[A-Za-z][\w-]*)$`)
)

// value gives the text of a variable, or of a line in a file, with each path
// into the starting files as the workspace's own.
func (m pathMap) value(text string) string {
	if !strings.Contains(text, "/") {
		return text
	}
	parts := strings.Split(text, ":")
	for i, part := range parts {
		if own := m.copied(part); own != "" && !strings.HasPrefix(part, "//") {
			parts[i] = own
			continue
		}
		parts[i] = m.within(part, i > 0)
	}
	return strings.Join(parts, ":")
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
			if !pathEnd.MatchString(text[end:]) || !pathStart.MatchString(before) || strings.HasPrefix(before, "/") && strings.Trim(before, "/") == "" && !later {
				continue
			}
			if own := m.copied(folder + pathRest.FindString(text[end:])); own != "" {
				out, last = out+text[last:i]+m.workspace, end
			}
		}
		text = out + text[last:]
	}
	return text
}

// ownVars points the variables that a command inherits at the workspace. drop: those that it does not get.
func ownVars(sp M, fixture, workspace string, env map[string]string, drop []string) {
	m := newPathMap(sp, fixture, workspace)
	for name, value := range util.Environ() {
		if _, set := env[name]; set || keptVars.MatchString(name) || util.Dropped(name, drop) {
			continue
		}
		if own := m.value(value); own != value {
			env[name] = own
		}
	}
}

// ShellLeadsBack are the variables of env that hold a path into the starting files.
func ShellLeadsBack(sp M, workspace string, env map[string]string) []string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	m, out := newPathMap(sp, fixture, workspace), []string{}
	for _, name := range util.SortedKeys(env) {
		if !keptVars.MatchString(name) && m.value(env[name]) != env[name] {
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
	listName = regexp.MustCompile(`(?:\.(?:d|dep|deps|depend|P|Po|Plo|Tpo)|^\.?depend(?:s|encies)?(?:\.mk)?)$`)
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
	if err := rewrite(path, own); err != nil {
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
		if pathEnd.MatchString(text[at:]) && (i == 0 || strings.ContainsRune(" \t\n\r:", rune(text[i-1]))) {
			out, last = out+text[last:i]+to, at
		}
	}
}
