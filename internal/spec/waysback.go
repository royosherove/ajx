package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
}

// builds are the build tools that write down, in full, where the source is and
// where the build folder was made.
var builds = []struct {
	file             string // in the build folder
	source, made     *regexp.Regexp
	setup            *regexp.Regexp // a [[setup]] command that may set it up again
	again, againHere string         // the command: again takes the build folder and the source, againHere has both in one
	later            *regexp.Regexp // in build.ninja: the files that must change before a build goes back to the source; nil: each build does
}{
	{"CMakeCache.txt", regexp.MustCompile(`(?m)^CMAKE_HOME_DIRECTORY:INTERNAL=(.*?)\r?$`), regexp.MustCompile(`(?m)^CMAKE_CACHEFILE_DIR:INTERNAL=(.*?)\r?$`),
		regexp.MustCompile(`\bcmake\b`), "rm -rf %[1]s && cmake -S %[2]s -B %[1]s", "rm -rf CMakeCache.txt CMakeFiles && cmake .", nil},
	{"meson-info/meson-info.json", regexp.MustCompile(`"source": *"([^"]*)"`), regexp.MustCompile(`"build": *"([^"]*)"`),
		regexp.MustCompile(`\bmeson\b`), "rm -rf %[1]s && meson setup %[1]s %[2]s", "", regexp.MustCompile(`(?m)^build build\.ninja: REGENERATE_BUILD (.*)$`)},
	{"config.status", regexp.MustCompile(`(?m)^srcdir='?(.*?)'?$`), regexp.MustCompile(`(?m)^ac_pwd='?(.*?)'?$`),
		regexp.MustCompile(`\bconfigure\b`), "rm -rf %[1]s && mkdir %[1]s && cd %[1]s && %[3]s/configure", "./configure", nil},
}

var (
	// sourceFiles say where a tool takes source from.
	sourceFiles = regexp.MustCompile(`(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)$`)
	// settingFiles can name a folder for a tool, a service or a test.
	settingFiles = regexp.MustCompile(`(?:^|/)(?:\.env(?:\.[\w.-]+)?|\.envrc|(?:GNUm|[Mm])akefile|(?:docker-)?compose[\w.-]*\.ya?ml|requirements[\w.-]*\.txt|` +
		`pyproject\.toml|setup\.cfg|tox\.ini|pytest\.ini|CMakeLists\.txt|CMake(?:User)?Presets\.json|(?:build|settings)\.gradle(?:\.kts)?|pom\.xml|tsconfig\.json|\.npmrc)$`)
)

// StartingFiles names the starting files that lead back to the person's own
// folder, before anything is copied.
func StartingFiles(sp M) []StartingFile {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(fixture), leaveOut: FixtureLeavesOut(sp)}
	for _, cmd := range util.Maps(sp["setup"]) {
		b.setup = append(b.setup, util.S(cmd["run"]))
	}
	b.look()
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
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, leaveOut: func(string) bool { return false }}
	b.look()
	var out []string
	for _, f := range b.found {
		if f.Stops {
			out = append(out, f.Text)
		}
	}
	return strings.Join(out, "; ")
}

type waysBack struct {
	fixture, typed string // the person's folder, resolved and as the trial names it
	root           string // the folder looked at: the same, or a workspace
	copied         bool
	leaveOut       func(path string) bool
	setup          []string
	built          []string
	found          []StartingFile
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
			if isVenv(path) {
				if !b.copied {
					b.environment(path, rel)
				}
				return filepath.SkipDir
			}
			b.build(path, rel)
			return nil
		}
		if d.Type().IsRegular() && (sourceFiles.MatchString(rel) || !b.copied && settingFiles.MatchString(rel)) {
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
		if above == "." || strings.HasPrefix(rel, above+"/") {
			return // a part of a build folder that is named already
		}
	}
	for _, tool := range builds {
		text := smallText(filepath.Join(dir, tool.file))
		source, at := tool.source.FindStringSubmatch(text), tool.made.FindStringSubmatch(text)
		if source == nil || at == nil {
			continue
		}
		first := at[1]
		if b.copied { // where the person's was made: the copy may be set up again since
			if theirs := tool.made.FindStringSubmatch(smallText(filepath.Join(b.fixture, rel, tool.file))); theirs != nil {
				first = theirs[1]
			}
		}
		made := madeAt(first, rel)
		if !b.persons(source[1], made) {
			continue
		}
		later := tool.later != nil && at[1] == first && !newerThanBuild(dir, tool.later)
		if later && b.copied {
			continue
		}
		b.built = append(b.built, rel)
		top := b.fixture
		if made != "" && !inside(Resolve(source[1]), top) {
			top = Resolve(made)
		}
		from, err := filepath.Rel(top, Resolve(source[1]))
		if err != nil {
			from = "."
		}
		quoted := util.ShellQuote(rel)
		command, drop := tool.againHere, "what "+tool.file+" belongs to"
		if rel != "." {
			up, err := filepath.Rel(rel, from)
			if err != nil {
				up = ".."
			}
			command, drop = fmt.Sprintf(tool.again+"%.0[3]s", quoted, util.ShellQuote(from), util.ShellQuote(up)), rel
		}
		file := filepath.ToSlash(filepath.Join(rel, tool.file))
		if later {
			b.found = append(b.found, StartingFile{File: file, Cured: b.cures(tool.setup), Text: fmt.Sprintf("starting files: %s was made for %s: a build in the copy is right "+
				"until meson.build or an option changes, and then takes its source from that folder. ajx looks after the worker, and says \"could not check\" in place of "+
				"a verdict when that happened. To be safe, set it up again in the copy, with the options you use: add a [[setup]] with run = %s. Or remove %s from the starting files",
				file, source[1], tomlText(command), drop)})
			return
		}
		b.add(file, tool.setup, fmt.Sprintf("was made for %s: a build there takes its source from that folder and "+
			"may write into it, so a check would judge your source, not the worker's", source[1]),
			fmt.Sprintf("Set it up again in the copy, with the options you use: add a [[setup]] with run = %s. Or remove %s from the starting files", tomlText(command), drop))
		return
	}
}

// names: a file that names the person's folder by its full path.
func (b *waysBack) names(path, rel string) {
	for dir := filepath.Dir(path); strings.EqualFold(filepath.Base(rel), "makefile") && inside(dir, b.root); dir = filepath.Dir(dir) {
		if isFile(filepath.Join(dir, "CMakeCache.txt")) || isFile(filepath.Join(dir, "config.status")) {
			return // written by the build tool, which is looked at for itself
		}
	}
	text := smallText(path)
	for _, folder := range util.Uniq([]string{b.fixture, filepath.Clean(b.typed)}) {
		if folder == "/" || !strings.Contains(text, folder) {
			continue
		}
		// shortcut: only a path that is written out in the file; one put together from variables is not seen.
		found := regexp.MustCompile(`(?m)(?:^|[^\w./-]|://)(` + regexp.QuoteMeta(folder) + "(?:/[^\\s\"'`,;:()<>]*)?)(?:[^\\w.-]|$)")
		for _, m := range found.FindAllStringSubmatch(text, -1) {
			if b.copied && inside(Resolve(m[1]), b.root) {
				continue
			}
			if !sourceFiles.MatchString(rel) {
				b.found = append(b.found, StartingFile{File: rel, Text: fmt.Sprintf("starting files: %s names %s in full, and so does each copy: what uses it works "+
					"in your folder, not in the workspace, and may change it there. Write the path as seen from the project, or change it in the copy with [[setup]]", rel, m[1])})
				return
			}
			b.add(rel, regexp.MustCompile(regexp.QuoteMeta(filepath.Base(rel))), fmt.Sprintf("names %s in full: the tool takes its source from there, so a check "+
				"would judge your source, not the worker's", m[1]),
				"Write the path as seen from "+rel+", or change it in the copy with [[setup]]")
			return
		}
	}
}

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

// newerThanBuild reports whether ninja would first make build.ninja again: a
// file that its own rule needs is newer. later finds these files.
func newerThanBuild(dir string, later *regexp.Regexp) bool {
	build := filepath.Join(dir, "build.ninja")
	st, err := os.Stat(build)
	needs := later.FindStringSubmatch(smallText(build))
	if err != nil || needs == nil {
		return false
	}
	for _, name := range strings.Fields(strings.ReplaceAll(needs[1], "$ ", "\x00")) {
		if name = strings.ReplaceAll(name, "\x00", " "); !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		if need, err := os.Stat(name); err == nil && need.ModTime().After(st.ModTime()) {
			return true
		}
	}
	return false
}

func (b *waysBack) add(file string, cures *regexp.Regexp, why, cure string) {
	f := StartingFile{File: file, Stops: true}
	if b.copied {
		f.Text = file + " in the workspace " + why + ". " + cure
		b.found = append(b.found, f)
		return
	}
	then := "ajx starts no worker with it"
	if len(b.setup) > 0 {
		then = "ajx looks again after [[setup]], and stops before the worker starts if it still leads there"
	}
	f.Cured = b.cures(cures)
	f.Text = "starting files: " + file + " " + why + ". " + then + ". " + cure
	b.found = append(b.found, f)
}

func tomlText(s string) string {
	data, _ := json.Marshal(s)
	return strings.NewReplacer(`\u0026`, "&", `\u003c`, "<", `\u003e`, ">").Replace(string(data))
}
