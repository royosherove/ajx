package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// Some starting files hold the full path of the person's own folder, and the
// copy of such a file still leads there: a check would judge the person's
// source in place of the worker's, and a build may write into the person's
// folder. OwnCopy settles what can be settled without guessing (git, Python
// environments, links). What a build tool made for one place, only a person can
// make again: ajx names it, and no worker starts while it leads back. A build
// folder of its own starts empty in the copy. ajx never says how to build:
// whatever it said would be wrong for somebody. The Python CLI does the same (waysback.py).

// StartingFile is a starting file that leads back, and what ajx says of it.
type StartingFile struct {
	File  string // as seen from the starting files
	Text  string
	Stops bool   // no worker starts while the workspace's copy leads there
	Cured bool   // a [[setup]] command seems to settle it; the run looks again
	own   string // a build folder of its own, or a record: the copy starts without what is in it
}

// records are where a tool writes down where it worked: the file, and patterns
// for its source, for the folder it worked in and for more places that it uses.
// configure writes its folder down always, so that alone says nothing.
var records = []struct {
	file               string
	source, made, more *regexp.Regexp
}{
	{"CMakeCache.txt", regexp.MustCompile(`(?m)^CMAKE_HOME_DIRECTORY:\w+=(.*?)\r?$`), regexp.MustCompile(`(?m)^CMAKE_CACHEFILE_DIR:\w+=(.*?)\r?$`),
		regexp.MustCompile(`(?m)^CMAKE_INSTALL_PREFIX:\w+=(.*?)\r?$`)},
	{"meson-info/meson-info.json", regexp.MustCompile(`"source": *"([^"]*)"`), regexp.MustCompile(`"build": *"([^"]*)"`), never},
	{"config.status", regexp.MustCompile(`(?m)^srcdir='?(.*?)'?$`), regexp.MustCompile(`(?m)^ac_pwd='?(.*?)'?$`), regexp.MustCompile(`(?m)^S\["\w*(?:prefix|dir)"\]="(.*?)"$`)},
	{".ninja_deps", never, never, regexp.MustCompile(`(/[^\x00-\x1f]+)`)},
	{"build.ninja", never, never, regexp.MustCompile(`(?:^|[\s=:'"]|-[A-Za-z])(/[^\s:$'"]+)`)},
	{"CMakePresets.json", never, never, presetPlace},
	{"CMakeUserPresets.json", never, never, presetPlace},
}

var (
	never         = regexp.MustCompile(`$^()`)
	presetPlace   = regexp.MustCompile(`"(?:binary|install)Dir"\s*:\s*"([^"]*)"`)
	presetInclude = regexp.MustCompile(`"include"\s*:\s*\[([^\]]*)`)
	jsonText      = regexp.MustCompile(`"([^"]*)"`)
	// What cargo keeps of the project's path: in a program (env!), in a build script's word to the linker, in a CMake build of its source.
	cargoPlace = regexp.MustCompile(`(?m)^(?:# env-dep:\w+=|cargo::?([\w-]+)=[^/\n]*|CMAKE_HOME_DIRECTORY:INTERNAL=)(/.*?)\r?$`)
	gypPlace   = regexp.MustCompile(`\$\(srcdir\)/((?:\.\./)+\S+)`)
	buildTool  = regexp.MustCompile(`\b(?:rm|cmake|configure|meson|ninja|make|cargo)\b`)
)

const leadsThere = ": a build, a test or an install in a copy would use or change files there, not the worker's"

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
	b.look(b.root, false)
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
// before: and what takeOut emptied and nobody set up again.
func LeadsBack(sp M, workspace string, before bool) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, leaveOut: func(string) bool { return false }}
	b.look(b.root, false)
	var out []string
	for _, f := range b.found {
		if f.Stops {
			out = append(out, f.Text)
		}
	}
	if before {
		for _, f := range StartingFiles(sp) {
			if entries, err := os.ReadDir(filepath.Join(b.root, f.own)); f.own != "" && err == nil && len(entries) == 0 {
				out = append(out, f.own+" in the workspace is empty: "+strings.TrimPrefix(f.Text, "starting files: "))
			}
		}
	}
	return strings.Join(out, "; ")
}

// takeOut empties the workspace's copy of each build folder that leads back: no
// command there can then use or change the person's.
func takeOut(sp M, workspace string) error {
	for _, f := range StartingFiles(sp) {
		at := filepath.Join(workspace, f.own)
		st, err := os.Stat(at)
		if f.own == "" || err != nil {
			continue
		}
		_ = os.Chmod(filepath.Dir(at), 0o755)
		_ = filepath.WalkDir(at, func(in string, d os.DirEntry, err error) error { // one that nobody may write in, as a module cache has them
			if d != nil && d.IsDir() {
				_ = os.Chmod(in, 0o755)
			}
			return nil
		})
		if err = os.RemoveAll(at); err == nil && st.IsDir() {
			err = os.Mkdir(at, 0o755)
		}
		if err != nil {
			return err
		}
	}
	return nil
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

// look walks dir. linked: a link in the starting files leads there. The copy has what is there as its own.
func (b *waysBack) look(dir string, linked bool) {
	_ = filepath.WalkDir(dir+"/", func(path string, d os.DirEntry, err error) error {
		path = filepath.Clean(path)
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
				if !b.copied && !linked {
					b.environment(path, rel)
				}
				return filepath.SkipDir
			}
			if b.build(path, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if to := Resolve(path); d.Type()&os.ModeSymlink != 0 && !b.copied && !linked && isDir(path) && !b.leaveOut(path) && !inside(to, b.fixture) && !inside(b.fixture, to) {
			b.look(path, true)
		}
		if !linked && d.Type().IsRegular() && (sourceFiles.MatchString(rel) || !b.copied && settingFiles.MatchString(rel)) {
			b.names(path, rel)
		}
		return nil
	})
}

// persons reports whether place is in the person's own folder. made: the
// folder the starting files were in when the tool ran, when they were copied by
// hand since. rel: where it says so, which can lie behind a link.
func (b *waysBack) persons(place, made, rel string) bool {
	if !filepath.IsAbs(place) || b.copied && inside(Resolve(place), b.root) {
		return false
	}
	for _, root := range []string{b.fixture, filepath.Join(b.fixture, rel), made} {
		if _, err := os.Stat(root); root != "" && err == nil && inside(Resolve(place), Resolve(root)) {
			return true
		}
	}
	return false
}

// madeWith is the folder at or above place that holds this record too: where the
// starting files were copied from by hand, with the record.
func madeWith(place, record string) string {
	for ; filepath.IsAbs(place) && place != "/"; place = filepath.Dir(place) {
		if isFile(filepath.Join(place, record)) {
			return place
		}
	}
	return ""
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

// build names what a build tool made in dir, or wrote down there, when it leads back. True: look no further in it.
func (b *waysBack) build(dir, rel string) bool {
	if strings.Contains(smallText(filepath.Join(dir, "CACHEDIR.TAG")), "created by cargo") {
		b.cargo(dir, rel)
		return true
	}
	if isFile(filepath.Join(dir, "config.gypi")) && !b.copied {
		for _, m := range gypPlace.FindAllStringSubmatch(smallText(filepath.Join(dir, "Makefile")), -1) {
			real := Resolve(filepath.Join(filepath.Dir(dir), m[1]))
			if _, err := os.Stat(real); err == nil && !inside(real, b.fixture) {
				b.own(rel, rel+"/Makefile", m[1], dir)
				return true
			}
		}
	}
	for _, tool := range records {
		text := strings.ToValidUTF8(smallText(filepath.Join(dir, tool.file)), "\n") // ninja puts a number behind each path
		preset := strings.HasSuffix(tool.file, "Presets.json")
		if m := presetInclude.FindStringSubmatch(text); preset && m != nil {
			for _, name := range jsonText.FindAllStringSubmatch(m[1], -1) {
				if path := filepath.Join(dir, name[1]); inside(Resolve(path), b.root) {
					text += smallText(path)
				}
			}
		}
		all := func(re *regexp.Regexp) (out []string) {
			for _, m := range re.FindAllStringSubmatch(text, -1) {
				plain := m[1]
				if strings.HasSuffix(tool.file, ".json") { // as Meson and CMake write it
					_ = json.Unmarshal([]byte(`"`+m[1]+`"`), &plain)
				}
				out = append(out, plain)
			}
			return out
		}
		source, at, more := all(tool.source), all(tool.made), all(tool.more)
		made := ""
		if len(at) > 0 {
			made = madeAt(at[0], rel)
		}
		for i := 0; i < len(more) && len(at) == 0 && made == ""; i++ {
			made = madeWith(more[i], filepath.Join(rel, tool.file))
		}
		places := slices.Concat(source, at, more)
		if tool.file == "config.status" {
			places = slices.Concat(source, more)
		}
		n := slices.IndexFunc(places, func(place string) bool { return b.persons(place, made, rel) })
		if n < 0 {
			continue
		}
		place, file := places[n], filepath.ToSlash(filepath.Join(rel, tool.file))
		if tool.file == ".ninja_deps" {
			b.own(file, file, place, "")
			continue
		} else if !preset && slices.ContainsFunc(b.built, func(above string) bool { return above == "." || above == rel || strings.HasPrefix(rel, above+"/") }) {
			continue // a part of a build that is named already
		} else if preset || tool.file == "build.ninja" {
			b.add(file, regexp.MustCompile(regexp.QuoteMeta(tool.file)), "or a file that it includes names "+place+" in full: what is built or installed with it uses your folder",
				"Write the path as seen from the project (${sourceDir}/... in a preset), or change it in the copy with [[setup]]")
			continue
		}
		start := "" // the source as seen from the project
		for _, root := range []string{b.fixture, filepath.Clean(b.typed), made} {
			for _, from := range source {
				if !filepath.IsAbs(from) {
					from = filepath.Join(b.fixture, rel, from)
				}
				if root != "" && start == "" && inside(filepath.Clean(from), root) {
					start, _ = filepath.Rel(root, from)
				}
			}
		}
		if rel != "." && start != "" && !inside(filepath.Join("/", start), "/"+rel) {
			b.own(rel, file, place, dir)
			return true
		}
		b.built = append(b.built, rel)
		clone := ""
		if _, err := os.Stat(filepath.Join(b.typed, ".git")); err == nil {
			clone = " (git clone " + util.ShellQuote(filepath.Clean(b.typed)) + " <new folder> makes one, of what is committed)"
		}
		b.add(file, buildTool, "leads to "+place+leadsThere, "What belongs to this build lies among your source, or its source is not in the project, so ajx cannot take it out. "+
			"Set task.fixture_dir to a clean copy of the project"+clone+", or clean the project first. A plain cp -r is not clean: it takes the old build along, and that still leads there")
	}
	return false
}

func (b *waysBack) cargo(dir, rel string) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if name := filepath.Base(path); err != nil || !strings.HasSuffix(name, ".d") && !util.Contains([]string{"output", "stdout", "CMakeCache.txt"}, name) {
			return nil
		}
		for _, m := range cargoPlace.FindAllStringSubmatch(smallText(path), -1) {
			made := madeWith(m[2], filepath.Join(rel, "CACHEDIR.TAG"))
			if m[1] != "warning" && b.persons(m[2], made, ".") && !inside(Resolve(m[2]), Resolve(filepath.Join(b.fixture, rel))) && (made == "" || !inside(Resolve(m[2]), Resolve(filepath.Join(made, rel)))) {
				b.own(rel, rel, m[2], dir)
				return filepath.SkipAll
			}
		}
		return nil
	})
}

// own: the build folder or record thing leads to place. The copy starts without what is in it.
func (b *waysBack) own(thing, file, place, dir string) {
	said, also := "", ""
	for _, name := range []string{"Makefile", "build.ninja", "CMakeFiles/Makefile.cmake"} {
		said += smallText(filepath.Join(dir, name))
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		text := smallText(filepath.Join(dir, e.Name()))
		if said != "" && text != "" && !strings.HasPrefix(e.Name(), ".") && !strings.Contains(said, e.Name()) && !strings.Contains(text, "\x00") && !strings.Contains(text, b.fixture) && strings.Count(also, ", ") < 8 {
			also += ", " + e.Name()
		}
	}
	if also != "" {
		also = ", so also without " + also[2:] + " (if one is yours, keep it elsewhere in the project)"
	}
	named := thing
	if strings.HasPrefix(thing, "-") { // no option
		named = "./" + thing
	}
	b.add(file, buildTool, "leads to "+place+leadsThere, "The copy starts without what is in "+thing+also+". Add a [[setup]] with run = "+
		tomlText("rm -rf "+util.ShellQuote(named))+", then set it up the way you do it yourself, in the same [[setup]] or in the check")
	b.found[len(b.found)-1].own = thing
}

// names: a file that names the person's folder by its full path.
func (b *waysBack) names(path, rel string) {
	for dir := filepath.Dir(path); (strings.EqualFold(filepath.Base(rel), "makefile") || filepath.Base(rel) == "build.ninja") && inside(dir, b.root); dir = filepath.Dir(dir) {
		if isFile(filepath.Join(dir, "CMakeCache.txt")) || isFile(filepath.Join(dir, "config.status")) {
			return // written by the build tool, which is looked at for itself
		}
	}
	if slices.ContainsFunc(b.found, func(f StartingFile) bool { return f.File == rel }) {
		return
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
