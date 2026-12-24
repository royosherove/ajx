package spec

import (
	"bytes"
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

// Some starting files hold the full path of the person's own folder, and the
// copy of such a file still leads there: a check would judge the person's
// source in place of the worker's, and a build may write into the person's
// folder. OwnCopy settles what can be settled without guessing (git, Python
// environments, links). A folder that a build tool set up for one place, and a
// module that is named by its full path, only a person can settle: they are
// named before a start, and no worker starts while they lead back. The Python
// CLI does the same (waysback.py).

// StartingFile is a starting file that leads back, and what ajx says of it.
type StartingFile struct {
	File  string // as seen from the starting files
	Text  string
	Stops bool // no worker starts while the workspace's copy leads there
	Cured bool // a [[setup]] command seems to settle it; the run looks again
	Early bool // a command before that uses the folder: no start, also with a [[setup]]

	build, cure string         // the build folder, and what to do
	begin       string         // how the command starts that sets it up again
	uses        *regexp.Regexp // in a command: the tool or the folder
}

// builds are the build tools that write down, in full, where the source is and
// where the build folder was made.
var builds = []struct {
	file         string // in the build folder
	source, made *regexp.Regexp
	words        string // the programs that use such a folder
}{
	{"CMakeCache.txt", regexp.MustCompile(`(?m)^CMAKE_HOME_DIRECTORY:INTERNAL=(.*?)\r?$`), regexp.MustCompile(`(?m)^CMAKE_CACHEFILE_DIR:INTERNAL=(.*?)\r?$`), cmakeWords},
	// Without the cache, what CMake wrote for make and ninja still leads to the source.
	{"Makefile", regexp.MustCompile(`(?m)\A# CMAKE generated file(?s:.*?)^CMAKE_SOURCE_DIR = "?(.*?)"?\r?$`), regexp.MustCompile(`(?m)\A# CMAKE generated file(?s:.*?)^CMAKE_BINARY_DIR = "?(.*?)"?\r?$`), cmakeWords},
	// shortcut: not for a folder with a space in its name, which ninja's file quotes
	{"build.ninja", regexp.MustCompile(`--regenerate-during-build -S(\S+) -B`), regexp.MustCompile(`--regenerate-during-build -S\S+ -B(\S+)`), cmakeWords},
	{mesonInfo, regexp.MustCompile(`"source": *"([^"]*)"`), regexp.MustCompile(`"build": *"([^"]*)"`), "meson|ninja|samu"},
	{"config.status", regexp.MustCompile(`(?m)^srcdir='?(.*?)'?$`), regexp.MustCompile(`(?m)^ac_pwd='?(.*?)'?$`), "configure|make"},
}

const (
	mesonInfo  = "meson-info/meson-info.json"
	cmakeWords = "cmake|ctest|cpack|make|ninja|samu"
	// Each cure removes only what the tool wrote: the person can have files of their own there, and the source can be there.
	onlyTools = "It removes only what the tool wrote"
	makeClean = "It removes only what a build writes there; `make clean` takes each .o file"
)

var (
	cmakeGenerator = regexp.MustCompile(`(?m)^CMAKE_GENERATOR:INTERNAL=(.*?)\r?$`)
	cmakeParts     = regexp.MustCompile(`^_deps(?:/|$)`)                                                                           // FetchContent makes it, and makes it again with the build
	cmakeMade      = regexp.MustCompile(`\.dir$|^(?:CMakeDirectoryInformation\.cmake|TargetDirectories\.txt|cmake\.check_cache)$`) // in each of its CMakeFiles
	// Makefiles of configure name their folder in full (abs_builddir = ...); this is a use of that name.
	fullInMake = regexp.MustCompile(`(?m)^[^#\n]*\$[({]abs_(?:top_)?(?:builddir|srcdir)[)}]`)
	// A run_target of a Meson project: Meson runs it with this variable.
	runTarget = regexp.MustCompile(`(?m)^build meson-internal__([^:\n]+):.*\n(?: .*\n)*? COMMAND = .*MESON_SOURCE_ROOT=`)
)

var (
	// sourceFiles say where a tool takes source from.
	sourceFiles = regexp.MustCompile(`(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)$`)
	// A full path that nothing follows: in what people read, in a log, in an editor's settings, in a trial of ajx, and in
	// what the build tools above write for themselves.
	idleFiles = regexp.MustCompile(`(?i)(?:\.(?:md|markdown|rst|adoc|html?|log|map|ipynb|svg)|(?:^|/)(?:\.vscode|\.idea|\.git[a-z]*|\.hgignore|trial\.toml|compile_commands\.json|` +
		`(?:readme|changelog|license|notes|todo)[^/]*|config\.(?:log|status)|libtool|potfiles)(?:/.*)?)$|cache`)
	comments = regexp.MustCompile(`(?m)^[ \t]*(?:#|//).*$|[ \t]//.*$`)
)

// At most this much text is read to look for full paths before a start.
const maxLooked = 256 << 20

// StartingFiles names the starting files that lead back to the person's own
// folder, before anything is copied.
func StartingFiles(sp M) []StartingFile {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(fixture), leaveOut: FixtureLeavesOut(sp)}
	b.besides = besides([]string{b.fixture, filepath.Clean(fixture)})
	b.reads(sp)
	b.look()
	b.settle()
	b.tell()
	b.commandsOnPath()
	b.variables(sp)
	for _, name := range []string{"VIRTUAL_ENV", "CONDA_PREFIX"} {
		venv := os.Getenv(name)
		if !filepath.IsAbs(venv) || inside(Resolve(venv), b.fixture) || inside(filepath.Clean(venv), filepath.Clean(fixture)) {
			continue // the workspace uses its own copy (OwnEnv)
		}
		for _, place := range editablePlaces(Resolve(venv)) {
			if inside(Resolve(place), b.fixture) {
				b.found = append(b.found, StartingFile{File: venv, Text: fmt.Sprintf("the active Python environment %s has an editable install that leads to "+
					"%s: a worker or a check that uses it imports your source, not the workspace's. Deactivate it before you start ajx, "+
					"or keep the environment among the starting files (the workspace then gets its own)", venv, place)})
				break
			}
		}
	}
	return b.found
}

// StartingFileWarnings are the texts that validate and a run print as warnings.
func StartingFileWarnings(sp M) []string {
	var out []string
	for _, f := range StartingFiles(sp) {
		if !f.Cured {
			out = append(out, f.Text)
		}
	}
	return out
}

// LeadsBack is why no worker may start in the prepared workspace, and why no
// check can judge it after the worker, "" for none: what leads to the person's own folder.
func LeadsBack(sp M, workspace string) string {
	var out []string
	for _, f := range lookBack(sp, workspace).found {
		if f.Stops {
			out = append(out, f.Text)
		}
	}
	return strings.Join(out, "; ")
}

func lookBack(sp M, workspace string) (b waysBack) {
	if fixture := util.S(util.Get(sp, "task", "fixture_dir")); fixture != "" {
		b = waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, leaveOut: func(string) bool { return false }}
		b.besides = besides([]string{b.fixture, filepath.Clean(fixture)})
		b.reads(sp)
		b.look()
	}
	return b
}

type waysBack struct {
	fixture, typed   string // the person's folder, resolved and as the trial names it
	root             string // the folder looked at: the same, or a workspace
	copied           bool
	leaveOut         func(path string) bool
	preflight, setup []string
	commands         []string // every command of the trial, and the worker's own
	built            []string
	quiet            []string          // folders that a tool made for itself
	relative         map[string]string // folders of a configure that are named already, and the source of each
	apart            []string          // builds inside one of built that are named for themselves
	waiting          []string          // Meson build folders of a workspace that no command of the trial names
	besides          []string          // see pathMap
	generated        map[string]bool   // what a config.status writes: it is looked at for itself
	naming           []string          // files that name the folder in full, and what the first one names
	named            string
	looked           int64
	found            []StartingFile
}

func (b *waysBack) reads(sp M) {
	runs := func(key string) (out []string) {
		for _, cmd := range util.Maps(sp[key]) {
			out = append(out, util.S(cmd["run"]))
		}
		return out
	}
	b.preflight, b.setup = runs("preflight"), runs("setup")
	b.commands = slices.Concat(b.preflight, b.setup, runs("verify"), runs("teardown"), texts(sp["adapters"]))
}

// texts are all texts in the values of v.
func texts(v any) (out []string) {
	if text, ok := v.(string); ok {
		return []string{text}
	}
	for _, x := range util.List(v) {
		out = append(out, texts(x)...)
	}
	table := util.MapOr(v)
	for _, name := range util.SortedKeys(table) {
		out = append(out, texts(table[name])...)
	}
	return out
}

// tell says once which files name the folder in full: whether a tool follows such a path, ajx cannot know.
func (b *waysBack) tell() {
	if len(b.naming) == 0 {
		return
	}
	shown, rest, verb := b.naming, "", "names"
	if len(shown) > 5 {
		rest, shown = fmt.Sprintf(" and %d more", len(shown)-5), shown[:5]
	}
	if len(b.naming) > 1 {
		verb = "name"
	}
	b.found = append(b.found, StartingFile{File: b.naming[0], Text: fmt.Sprintf("starting files: %s%s %s %s in full, and so does each copy: what uses it works "+
		"in your folder, not in the workspace, and may change it there. Write the path as seen from the project, or change it in the copy with [[setup]]",
		strings.Join(shown, ", "), rest, verb, b.named)})
}

// variables names the variables of the trial that hold a path into the
// starting files. They stay as the trial says; those of the person's shell lead to the workspace (ownVars).
func (b *waysBack) variables(sp M) {
	tables := []M{util.MapOr(sp["env"])}
	for _, cell := range util.Maps(sp["cells"]) {
		tables = append(tables, util.MapOr(cell["env"]))
	}
	m, seen := newPathMap([]string{b.fixture, filepath.Clean(b.typed)}, "/workspace", b.leaveOut), map[string]bool{}
	for _, table := range tables {
		for _, name := range util.SortedKeys(table) {
			value := util.S(table[name])
			if seen[name+"="+value] || kept(name) || m.value(value) == value {
				continue
			}
			seen[name+"="+value] = true
			b.found = append(b.found, StartingFile{File: name, Text: fmt.Sprintf("the trial sets %s to a path in your own folder of starting files: worker and checks "+
				"use that folder, not the workspace. Write the path as seen from the workspace", name)})
		}
	}
}

// commandsOnPath names the commands on the person's PATH that are links into the starting files, as `npm link` makes them.
func (b *waysBack) commandsOnPath() {
	var names []string
	first := ""
	for _, dir := range util.Uniq(filepath.SplitList(os.Getenv("PATH"))) {
		if !filepath.IsAbs(dir) || inside(Resolve(dir), b.fixture) {
			continue // the workspace uses its own (ownVars)
		}
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if entry.Type()&os.ModeSymlink == 0 || !inside(Resolve(path), b.fixture) || util.Contains(names, entry.Name()) {
				continue
			}
			if names = append(names, entry.Name()); first == "" {
				first = path
			}
		}
	}
	if len(names) == 0 {
		return
	}
	more := ""
	if len(names) > 1 {
		more = fmt.Sprintf(" (and %d more)", len(names)-1)
	}
	b.found = append(b.found, StartingFile{File: first, Text: fmt.Sprintf("the command %s on your PATH%s is a link into your own folder of starting files: a worker or a check that "+
		"calls it by name runs your file, not the workspace's. Call it by its path in the project", names[0], more)})
}

func (b *waysBack) look() {
	_ = filepath.WalkDir(b.root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil // the copy reports what it cannot read
		}
		rel, err := filepath.Rel(b.root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if name := d.Name(); path != b.root && (name == ".git" || name == "node_modules" || b.leaveOut(path)) {
				return filepath.SkipDir
			}
			if isFile(filepath.Join(path, "HEAD")) && isDir(filepath.Join(path, "objects")) && isDir(filepath.Join(path, "refs")) {
				return filepath.SkipDir // a repository: OwnCopy settles it
			}
			if isVenv(path) {
				if !b.copied {
					b.environment(path, rel)
				}
				return filepath.SkipDir
			}
			b.build(path, rel)
			return nil
		}
		if d.Type().IsRegular() && (sourceFiles.MatchString(rel) || !b.copied && !idleFiles.MatchString(rel) && !listName.MatchString(d.Name()) && !b.settled(path, rel)) {
			b.names(path, rel)
		}
		return nil
	})
}

// persons reports whether place is in the person's own folder. made: the
// folder the starting files were in when the tool ran, when they were copied by
// hand since; "" when they still are there.
func (b *waysBack) persons(place, made string) bool {
	if !filepath.IsAbs(place) {
		return false
	}
	real := Resolve(place)
	if _, err := os.Stat(real); err != nil || b.copied && inside(real, b.root) {
		return false
	}
	return inside(real, b.fixture) || made != "" && inside(real, Resolve(made))
}

// madeAt is the project's folder at the time when its part rel was at place.
func madeAt(place, rel string) string {
	if rel == "." {
		return filepath.Clean(place)
	}
	made, ok := strings.CutSuffix(filepath.Clean(place), "/"+rel)
	if !ok || !filepath.IsAbs(made) {
		return ""
	}
	return made
}

// venvMadeAt is madeAt for the Python environment dir, which names its place in its activate script.
func venvMadeAt(dir, rel string) string {
	for _, m := range venvAssign.FindAllStringSubmatch(smallText(filepath.Join(dir, "bin", "activate")), -1) {
		if made := madeAt(m[2], rel); filepath.IsAbs(m[2]) && made != "" {
			return made
		}
	}
	return ""
}

func smallText(path string) string {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
		return ""
	}
	data, _ := os.ReadFile(path)
	return string(data)
}

func (b *waysBack) build(dir, rel string) {
	for _, above := range b.built {
		own := false
		for _, other := range b.apart {
			own = own || (above == "." || strings.HasPrefix(other, above+"/")) && (rel == other || strings.HasPrefix(rel, other+"/"))
		}
		if !own && (above == "." || strings.HasPrefix(rel, above+"/")) {
			return // a part of a build folder that is named already
		}
	}
	for _, tool := range builds {
		read := func(re *regexp.Regexp, root string) string {
			if m := re.FindStringSubmatch(smallText(filepath.Join(root, tool.file))); m != nil {
				return strings.ReplaceAll(m[1], `\ `, " ")
			}
			return ""
		}
		source, at := read(tool.source, dir), read(tool.made, dir)
		if source == "" || at == "" {
			continue
		}
		first := at
		if b.copied { // where the person's was made: the copy may be set up again since
			first = util.OrStr(read(tool.made, filepath.Join(b.fixture, rel)), at)
		}
		made := madeAt(first, rel)
		if tool.file == "config.status" && !filepath.IsAbs(source) {
			b.configured(dir, rel, source, at)
			continue
		}
		if !b.persons(source, made) || (tool.file == "Makefile" || tool.file == "build.ninja") && (made == "" || isFile(filepath.Join(dir, "CMakeCache.txt"))) {
			continue // CMake writes a Makefile in each folder: the topmost one is looked at, and what is there beside a cache of its own is not used
		}
		b.built = append(b.built, rel)
		words := tool.words
		if tool.file == mesonInfo {
			for _, m := range runTarget.FindAllStringSubmatch(smallText(filepath.Join(dir, "build.ninja")), -1) {
				words += "|" + regexp.QuoteMeta(m[1])
			}
		}
		f := StartingFile{File: filepath.ToSlash(filepath.Join(rel, tool.file)), build: rel, uses: word(words + "|" + regexp.QuoteMeta(filepath.Base(rel)))}
		// Meson again wrote the person's source into the copy, or a command can use the folder: whether it does, no text tells.
		f.Stops = tool.file != mesonInfo || at != first || slices.ContainsFunc(b.commands, f.uses.MatchString)
		if !f.Stops && b.copied {
			b.waiting = append(b.waiting, rel)
			return
		}
		top := b.fixture
		if made != "" && !inside(Resolve(source), top) {
			top = Resolve(made)
		}
		from, up := relative(top, Resolve(source)), ""
		rest, removes := shellPath(rel)+" "+shellPath(from), onlyTools
		switch tool.file {
		case mesonInfo:
			f.begin = "rm -rf"
			for _, name := range []string{"meson-private", "meson-info", "build.ninja", ".ninja_log", ".ninja_deps"} {
				f.begin += " " + shellPath(rel+"/"+name)
			}
			f.begin += " && meson setup "
		case "config.status":
			up = relative(rel, from)
			f.begin, rest, removes = "cd "+shellPath(rel)+" && "+shellPath(up)+"/configure", " && make clean", makeClean
		default:
			f.begin, rest = b.cmakeAgain(dir, rel, from)
		}
		f.cure = "Set it up again in the copy, with the options you use: add a [[setup]] with run = " + tomlText(f.begin+rest) + ". " + removes + ". Or build in a folder outside the starting files"
		f.Text = "was made for " + source + ": a build or test there uses that folder and may write into it, so a check would judge your source, not the worker's"
		if !f.Stops {
			f.Text = "starting files: " + f.File + " was made for " + source + ": meson and ninja use that folder, not the workspace, and can write into it. No command of the trial names them, so ajx starts. " +
				"When a script runs their tests or an install, ajx says \"could not check\" after it; but `meson configure` in a script can change your folder. " + f.cure
		}
		b.add(f)
		return
	}
}

func relative(from, to string) string {
	rel, err := filepath.Rel(from, to)
	if err != nil {
		return "."
	}
	return rel
}

// word finds one of the words in a command, in whatever way it is written.
func word(words string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|\W)(?:` + words + `)(?:$|\W)`)
}

// settle finds the [[setup]] command that sets each build folder up again: the
// cure as ajx prints it, or one that removes the folder. A command before it
// that can use the folder stops the start: it could write into the person's.
func (b *waysBack) settle() {
	for i := range b.found {
		f := &b.found[i]
		cure := regexp.MustCompile(regexp.QuoteMeta(f.begin) + `|\brm -rf ` + regexp.QuoteMeta(shellPath(f.build)) + `/?(?:$|[\s;&|)])`)
		for n, run := range slices.Concat(b.preflight, b.setup) {
			if f.begin == "" {
				break
			}
			at := cure.FindStringIndex(run)
			if n >= len(b.preflight) && at != nil && !strings.Contains(run[:at[0]], "#") && !f.uses.MatchString(run[:at[0]]) {
				f.Cured = true
				break
			}
			for _, g := range b.found { // the cure of another folder: only what follows it counts
				if g.begin != "" && strings.HasPrefix(run, g.begin) {
					run = strings.TrimSuffix(strings.TrimSpace(run), " && make clean")
					run = run[min(len(run), len(g.begin)+strings.IndexAny(run[len(g.begin):]+";", ";&|\n")):]
				}
			}
			if f.uses.MatchString(run) {
				f.Early = f.Stops
				break
			}
		}
	}
	for i := range b.found {
		if f := &b.found[i]; f.Stops {
			then := "ajx starts no worker with it"
			if f.Early {
				then += ", for a command of the trial can use it before a [[setup]] sets it up again"
			} else if len(b.setup) > 0 {
				then = "ajx looks again after [[setup]], and stops before the worker starts if it still leads there"
			}
			f.Text = "starting files: " + f.File + " " + f.Text + ". " + then + ". " + f.cure
		}
	}
}

// cmakeAgain is the command that sets the CMake build folder rel up again for
// the source from, in two parts. `cmake --fresh` cannot: it keeps the caches of the parts inside, and stops at them. What CMake keeps of the parts it fetched goes too. It passes
// by what is not of this build: a file of the person with the same name, and
// another build inside (build/ in a source folder that is built too, an
// ExternalProject), which this one does not set up again: it is named for itself.
func (b *waysBack) cmakeAgain(dir, rel, from string) (begin, rest string) {
	generator := ""
	if m := cmakeGenerator.FindStringSubmatch(smallText(filepath.Join(dir, "CMakeCache.txt"))); m != nil && m[1] != "Unix Makefiles" {
		generator = "-G " + util.ShellQuote(m[1]) + " "
	} else if m == nil && isFile(filepath.Join(dir, "build.ninja")) {
		generator = "-G Ninja "
	}
	begin = "find " + shellPath(rel)
	pass := func(own string) { begin += " -path " + util.ShellQuote(globText(asPath(rel)+"/"+own)) + " -prune -o" }
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == dir {
			return nil
		}
		own, cache := filepath.ToSlash(relative(dir, path)), filepath.Join(path, "CMakeCache.txt")
		if d.Name() == "CMakeFiles" {
			if entries, _ := os.ReadDir(path); !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return cmakeMade.MatchString(e.Name()) }) {
				pass(own)
			}
			return filepath.SkipDir
		} else if !isFile(cache) || cmakeParts.MatchString(own) {
			return nil
		} else if !builds[0].source.MatchString(smallText(cache)) {
			pass(own + "/CMakeCache.txt")
			return nil
		}
		pass(own)
		b.apart = append(b.apart, filepath.ToSlash(filepath.Join(rel, own)))
		return filepath.SkipDir
	})
	return begin + " -name CMakeCache.txt -exec rm -f {} + -o -name CMakeFiles -prune -exec rm -rf {} + && cmake ", generator + "-S " + shellPath(from) + " -B " + shellPath(rel)
}

// configured: configure was started by a path as seen from the build folder,
// and its Makefiles still name that folder in full. That matters when one of
// them uses that name, as a test that starts $(abs_builddir)/program does.
func (b *waysBack) configured(dir, rel, source, at string) {
	if b.copied || !b.persons(at, madeAt(at, rel)) {
		return
	}
	from := Resolve(filepath.Join(dir, source))
	for above, its := range b.relative {
		if part, err := filepath.Rel(above, rel); err == nil && from == filepath.Join(its, part) {
			return // a part of the source with its own configure: the one above sets it up again too
		}
	}
	used := ""
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "Makefile" && d.Type().IsRegular() && fullInMake.MatchString(smallText(path)) {
			used = path
			return filepath.SkipAll
		}
		return nil
	})
	if used == "" {
		return
	}
	if b.relative == nil {
		b.relative = map[string]string{}
	}
	b.relative[rel] = from
	begin := shellPath("./" + filepath.Join(source, "configure"))
	if strings.HasPrefix(filepath.Clean(source), "..") {
		begin = shellPath(filepath.Join(source, "configure"))
	}
	if rel != "." {
		begin = "cd " + shellPath(rel) + " && " + begin
	}
	file := filepath.ToSlash(relative(b.root, used))
	b.found = append(b.found, StartingFile{File: file, begin: begin, build: rel, uses: word("configure|make"), Text: fmt.Sprintf("starting files: %s was made by configure in %s and uses that folder "+
		"by its full path ($(abs_builddir) or the like): a test there can run your program, not the worker's. Set it up again in the copy, with the options you use: "+
		"add a [[setup]] with run = %s. %s", file, at, tomlText(begin+" && make clean"), makeClean)})
}

// shellPath is a relative path as a command takes it: not as an option, and quoted.
func shellPath(rel string) string { return util.ShellQuote(asPath(rel)) }

func asPath(rel string) string {
	if strings.HasPrefix(rel, "-") {
		return "./" + rel
	}
	return rel
}

// settled: the file belongs to a build folder that is named already, to a
// folder that a tool made for itself (it has a CACHEDIR.TAG, or a .gitignore that leaves everything out), or is written by a config.status that is looked at for itself.
func (b *waysBack) settled(path, rel string) bool {
	for _, above := range append(b.quiet[:len(b.quiet):len(b.quiet)], b.built...) {
		if above == "." || strings.HasPrefix(rel, above+"/") {
			return true
		}
	}
	for dir := filepath.Dir(path); inside(dir, b.root); dir = filepath.Dir(dir) {
		if known, ok := b.generated[dir]; ok && !known {
			continue
		} else if !ok {
			tag := dir != b.root && (isFile(filepath.Join(dir, "CACHEDIR.TAG")) || strings.TrimSpace(comments.ReplaceAllString(smallText(filepath.Join(dir, ".gitignore")), "")) == "*")
			status := isFile(filepath.Join(dir, "config.status"))
			if b.generated == nil {
				b.generated = map[string]bool{}
			}
			b.generated[dir] = tag || status
			if tag {
				b.rust(dir)
				b.quiet = append(b.quiet, filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(dir, b.root), "/")))
				return true
			} else if !status {
				continue
			}
		}
		if written.MatchString(rel) { // below a config.status
			return true
		}
	}
	return false
}

var (
	// rustDep is what rustc writes in a dependency list for env!("CARGO_MANIFEST_DIR"): the value that is in the program.
	rustDep    = regexp.MustCompile(`^# env-dep:\w+=(/.*?)\r?$`)
	rustScript = regexp.MustCompile(`^cargo::?([\w-]+)=[^/]*(/.*?)\r?$`) // a build script's word to cargo
)

// rust names cargo's folder when a program in it holds the path of the
// person's folder, or a build script told cargo to link from there: cargo takes both as they are in the copy.
func (b *waysBack) rust(dir string) {
	if b.copied || !strings.Contains(smallText(filepath.Join(dir, "CACHEDIR.TAG")), "created by cargo") {
		return
	}
	_ = filepath.WalkDir(dir, func(file string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // the copy reports what it cannot read
		}
		script := d.Name() == "output" || d.Name() == "stdout" // what a build script said: its place differs between versions of cargo
		if d.IsDir() && d.Name() == "incremental" {
			return filepath.SkipDir
		} else if !d.Type().IsRegular() || !script && !strings.HasSuffix(d.Name(), ".d") {
			return nil
		}
		for _, line := range strings.Split(smallText(file), "\n") {
			place := ""
			if m := rustDep.FindStringSubmatch(line); m != nil {
				place = m[1]
			} else if m := rustScript.FindStringSubmatch(line); script && m != nil && m[1] != "warning" {
				place = m[2]
			}
			if place == "" || !inside(Resolve(place), b.fixture) || inside(Resolve(place), dir) {
				continue
			}
			rel := filepath.ToSlash(strings.TrimPrefix(dir, b.root+"/"))
			b.found = append(b.found, StartingFile{File: rel, Cured: b.cures(regexp.MustCompile(`\bcargo\s+clean\b`)), Text: fmt.Sprintf("starting files: %s was built in your folder, and "+
				"a program or a build script there holds %s: cargo does not build it again in the copy, so a test can read your files in place of the worker's. "+
				"Let cargo build it again in the copy: add a [[setup]] with run = \"cargo clean\"", rel, place)})
			return filepath.SkipAll
		}
		return nil
	})
}

// written is what configure and automake write for themselves in each folder.
var written = regexp.MustCompile(`(?:^|/)(?:(?:GNUm|[Mm])akefile(?:\.in)?|stamp-[^/]*|[^/]*\.(?:la|lo|lai|pc|sh))$`)

// names: a file that names the person's folder by its full path.
func (b *waysBack) names(path, rel string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() > 1<<20 && !sourceFiles.MatchString(rel) || b.looked > maxLooked {
		return
	}
	b.looked += st.Size()
	data, err := os.ReadFile(path)
	if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return // object code names its source for a debugger
	}
	folders := util.Uniq([]string{b.fixture, filepath.Clean(b.typed)})
	if !bytes.Contains(data, []byte(folders[0])) && !bytes.Contains(data, []byte(folders[len(folders)-1])) {
		return
	}
	most := 50 // one is enough to name the file
	if sourceFiles.MatchString(rel) {
		most = -1
	}
	text := comments.ReplaceAllString(linesWith(data, folders, most), "")
	for _, folder := range folders {
		if folder == "/" || !strings.Contains(text, folder) {
			continue
		}
		// shortcut: only a path that is written out in the file; one put together from variables is not seen.
		found := regexp.MustCompile(`(?m)(?:^|[^\w./-]|:/+|-[A-Za-z])(` + regexp.QuoteMeta(folder) + "(?:/[^\\s\"'`,;:()<>]*)?)(?:[^\\w.-]|$)")
		for _, m := range found.FindAllStringSubmatchIndex(text, -1) {
			place := text[m[2]:m[3]]
			if b.copied && inside(Resolve(place), b.root) || otherPath(text[m[2]:], b.besides) {
				continue
			}
			from := !strings.HasSuffix(rel, "package.json") || sourceLink.MatchString(text[:m[2]])
			if sourceFiles.MatchString(rel) && from {
				b.add(StartingFile{File: rel, Stops: true, Cured: b.cures(regexp.MustCompile(regexp.QuoteMeta(filepath.Base(rel)))),
					Text: "names " + place + " in full: the tool takes its source from there, so a check would judge your source, not the worker's",
					cure: "Write the path as seen from " + rel + ", or change it in the copy with [[setup]]"})
				return
			} else if !b.copied && !util.Contains(b.naming, rel) {
				if b.naming = append(b.naming, rel); b.named == "" {
					b.named = place
				}
				return
			}
		}
	}
}

// linesWith are the lines of data that hold one of the folders, at most that many; -1: all.
func linesWith(data []byte, folders []string, most int) string {
	var out []byte
	for len(data) > 0 && most != 0 {
		at := -1
		for _, folder := range folders {
			if i := bytes.Index(data, []byte(folder)); i >= 0 && (at < 0 || i < at) {
				at = i
			}
		}
		if at < 0 {
			break
		}
		end := len(data)
		if i := bytes.IndexByte(data[at:], '\n'); i >= 0 {
			end = at + i + 1
		}
		out = append(out, data[bytes.LastIndexByte(data[:at], '\n')+1:end]...)
		data = data[end:]
		most--
	}
	return string(out)
}

// sourceLink stands before a folder that a package is taken from; elsewhere in a package.json a path is a script's.
var sourceLink = regexp.MustCompile(`(?:file|link|portal):/*$`)

// environment: a Python environment whose editable install leads out of the
// starting files. One that leads into them, OwnCopy settles.
func (b *waysBack) environment(dir, rel string) {
	made := venvMadeAt(dir, rel)
	for _, place := range editablePlaces(dir) {
		real, own := Resolve(place), ""
		if clean := filepath.Clean(place); made != "" && inside(clean, made) {
			own = filepath.Join(b.fixture, strings.TrimPrefix(clean, made))
		}
		if _, err := os.Stat(own); inside(real, b.fixture) || inside(real, dir) || own != "" && err == nil {
			continue
		}
		b.found = append(b.found, StartingFile{File: rel, Text: fmt.Sprintf("starting files: the Python environment %s has an editable install that leads to %s, "+
			"which is not among the starting files: worker and checks use that folder itself, not a copy. Put it among the starting files if the task is about it", rel, place)})
	}
}

// editablePlaces are the folders outside it that a Python environment imports from.
func editablePlaces(venv string) []string {
	var out []string
	add := func(path string) {
		if st, err := os.Stat(path); err == nil && filepath.IsAbs(path) && path != "/" && (st.IsDir() || strings.HasSuffix(path, ".py")) && !util.Contains(out, path) {
			out = append(out, path)
		}
	}
	for _, file := range siteFiles(venv) {
		for _, line := range strings.Split(smallText(file), "\n") {
			if strings.HasSuffix(file, ".py") || strings.HasPrefix(line, "import ") || strings.HasPrefix(line, "import\t") {
				for _, m := range absLiteral.FindAllStringSubmatch(line, -1) {
					add(m[1] + m[2])
				}
			} else {
				add(strings.TrimRight(line, " \t\r"))
			}
		}
	}
	return out
}

func (b *waysBack) cures(command *regexp.Regexp) bool {
	for _, run := range b.setup {
		if command.MatchString(run) {
			return true
		}
	}
	return false
}

func (b *waysBack) add(f StartingFile) {
	if b.copied {
		f.Text = f.File + " in the workspace " + f.Text + ". " + f.cure
	}
	// A build inside another one comes first: setting up the outer one can run the inner one.
	at := slices.IndexFunc(b.found, func(g StartingFile) bool {
		return f.build != "" && (g.build == "." || g.build != "" && strings.HasPrefix(f.build, g.build+"/"))
	})
	if at < 0 {
		at = len(b.found)
	}
	b.found = slices.Insert(b.found, at, f)
}

func tomlText(s string) string {
	data, _ := json.Marshal(s)
	return strings.NewReplacer(`\u0026`, "&", `\u003c`, "<", `\u003e`, ">").Replace(string(data))
}

// UsedPersons says that a check used the person's folder, "" when nothing shows
// it: since then it wrote a log of tests or of an install (meson-log.txt is that of the setup) in a Meson build folder
// that was made for the person's folder. `meson test` and `meson install` take the programs from there.
// Or a file leads back since a check: Meson set its build up again for the person's source.
func UsedPersons(sp M, workspace string, since time.Time) string {
	since = since.Add(-20 * time.Millisecond) // a file's time is that of the last tick of the clock
	b := lookBack(sp, workspace)
	for _, f := range b.found { // nothing did before the checks
		if f.Stops {
			return "a check changed it: " + f.Text
		}
	}
	for _, dir := range b.waiting {
		logs, _ := os.ReadDir(filepath.Join(b.root, dir, "meson-logs"))
		for _, log := range logs {
			if st, err := log.Info(); err == nil && strings.HasSuffix(log.Name(), ".txt") && log.Name() != "meson-log.txt" && !util.ChangeTime(st).Before(since) {
				return fmt.Sprintf("the check ran `meson test` or `meson install` in %s, which was made for your folder: it used the programs there, not the workspace's", dir)
			}
		}
	}
	return ""
}

func globText(path string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path)
}
