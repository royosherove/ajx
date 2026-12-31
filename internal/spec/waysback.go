package spec

import (
	"bytes"
	"cmp"
	"debug/elf"
	"debug/macho"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// Some starting files hold the full path of the person's own folder, and the
// copy of such a file still leads there: a check would judge the person's
// source in place of the worker's, and a build may write into the person's
// folder. OwnCopy settles what can be settled without guessing (git, Python
// environments, links). What a build tool made for one place, only a person can
// make again: ajx names it, and no worker starts while it leads back. A build
// folder of its own starts empty in the copy. What is written to (a place to
// install in, a preset's build folder) stops the start before [[setup]], which
// would write there already. ajx never says how to build:
// whatever it said would be wrong for somebody. The Python CLI does the same (waysback.py).

// StartingFile is a starting file that leads back, and what ajx says of it.
type StartingFile struct {
	File  string // as seen from the starting files
	Text  string
	Stops bool   // no worker starts while the workspace's copy leads there
	Cured bool   // a [[setup]] command seems to settle it; the run looks again
	Early bool   // no [[setup]] starts either: it would write there already
	Calm  bool   // to know: a NOTE, no warning
	own   string // a build folder of its own, or a record: the copy starts without what is in it
	note  string // the one file that is left in it, which says so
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
	{".ninja_deps", never, never, regexp.MustCompile(`(/[^\x00-\x1f]+?)(?:[\x00-\x1f]|\x{FFFD}{3}|$)`)},
	{"build.ninja", never, never, regexp.MustCompile(`(?:^|[\s=:'"]|-[A-Za-z])(/[^\s:$'"]+)`)},
	{"CMakePresets.json", never, never, presetPlace},
	{"CMakeUserPresets.json", never, never, presetPlace},
}

var (
	never         = regexp.MustCompile(`$^()`)
	presetPlace   = regexp.MustCompile(`"(?:binaryDir|installDir|CMAKE_INSTALL_PREFIX)"\s*:\s*(?:\{[^{}]*"value"\s*:\s*)?"([^"]*)"`)
	presetInclude = regexp.MustCompile(`"include"\s*:\s*\[([^\]]*)`)
	jsonText      = regexp.MustCompile(`"([^"]*)"`)
	// What a cargo target keeps of the project's path: in a program (env!), in a build script's word to the linker, as the source
	// of a build that a build script made.
	cargoPlace  = regexp.MustCompile(`(?m)^(?:# env-dep:(CARGO_BIN_EXE_)?\w+=|cargo::?([\w-]+)=[^/\n]*|CMAKE_HOME_DIRECTORY:INTERNAL=|srcdir='?|.*?"source": *")(/[^'"\r\n]*)`)
	cargoFile   = regexp.MustCompile(`(?:\.d|^output|^stdout|^CMakeCache\.txt|^config\.status|^meson-info\.json)$`)
	gypPlace    = regexp.MustCompile(`\$\(srcdir\)/((?:\.\./)+\S+)`)
	configFiles = regexp.MustCompile(`(?m)^config_files="([^"]*)"`)
	pathFlag    = regexp.MustCompile(`(?:^|[\s"'=])-(?:L|(?:I|isystem|iquote|idirafter|include)\s*)["']?(?:\$[({](\w+)[)}]|(/[^\s"'\\]+))`)
	noCompiler  = regexp.MustCompile(`^\s*#|(?:^|[\s=/])perl\s|\bPERL\b|\bTEST_LOG_DRIVER\b`)
	subConfigs  = regexp.MustCompile(`(?m)^S\["subdirs"\]="(.*)"$`)
	pathName    = regexp.MustCompile(`(?m)^(\w+)[ \t]*[:?]?=[ \t]*["']?(?:\$[({](\w+)[)}]|(/[^\s"'\\]+))\S*[ \t]*(?:#.*)?$`)
	buildTool   = regexp.MustCompile(`\b(?:rm|cmake|configure|meson|cargo)\b`)

	// A cache of Gradle outside the project that keeps the full paths of the project.
	gradlePlace = regexp.MustCompile(`(?m)^[ \t]*(?:systemProp\.)?org\.gradle\.projectcachedir[ \t]*[=:][ \t]*(/.*?)[ \t\r]*$`)

	// A package of Yarn's Plug'n'Play in a cache outside the project, and the commands that look all of them up anew.
	pnpPlace = regexp.MustCompile(`"packageLocation": *"((?:\.\./)+(?:[^"/]+/)*?)[^"/]*\.zip/`)
	pdmCure  = regexp.MustCompile(`\.pdm-python|\bpdm (?:use|venv)\b`)
	pnpCure  = regexp.MustCompile(`(?m)\byarn(?:pkg|-berry|[@-]?[\d.]+|@\w+)?(?:\.c?js)?(?:[ \t]+(?:--cwd[ \t]+[^\s-]\S*|-\S+|workspaces|workspace[ \t]+[^\s-]\S*))*[ \t]+(?:install|add|up|remove|rebuild|dedupe|focus)(?:[\s;&|)}>'"]|$)|(?:^|[;&({]|\|\||[ \t]-\w*c[ \t]+['"]|\b(?:corepack|npx(?:[ \t]+-y)?|then|do|else|env|exec|command|sudo|nohup|time|node)[ \t])[ \t]*(?:\w+=\S*[ \t]+)*(?:[\w./-]*/)?yarn(?:pkg|-berry|[@-]?[\d.]+|@\w+)?(?:\.c?js)?(?:[ \t]+(?:--cwd[ \t]+[^\s-]\S*|--[a-gi-uw-z]\S*))*[ \t]*(?:$|[;&|)}#>'"\r]|\d>)`)
)

const (
	emptied      = "# ajx took out what was in"
	distclean    = "as make distclean does; make clean is not enough"
	pathTo       = "^(/[^\\x00-\\x20\\x7f\"'`:;,()<>]*?\\.(?:"
	compiledFrom = `[chsdmlSCH]|cc|cpp|cxx|c\+\+|hh|hpp|hxx|inl|inc|ipp|tcc|mm|asm|f\d*|rs|go|pyx|pxd|swift|hs|mli?|zig|y|yy|ll|cu|nim|cr|ad[bs]|pas|odin`
)

const leadsThere = ": a build, a test or an install in a copy would use or change files there, not the worker's"

var (
	// sourceFiles say where a tool takes source from.
	sourceFiles = regexp.MustCompile(`(?:^|/)(?:go\.mod|go\.work|Cargo\.toml|\.cargo/config(?:\.toml)?|package\.json)$`)
	// pastFiles only tell what was, or are ajx's or git's own (OwnCopy): nothing works with a path in them.
	pastFiles = regexp.MustCompile(`(?:^|/)(?:__pycache__|\.(?:pytest|mypy|ruff)_cache|\.cache|\.hypothesis|\.next|\.nuxt|\.nx/(?:workspace-data|cache/terminalOutputs)|\.pdm-build|\.nyc_output|\.idea|htmlcov|lcov-report|test-results|[\w.-]+\.egg-info|\.gocache|\.zig-cache|bootsnap|storage/framework/views)/|` +
		`(?:\.(?:log(?:\.\d+)?|map|tsbuildinfo|lcov|sarif|prof)|(?:^|/)(?:CMakeConfigureLog\.yaml|nohup\.out|terminalOutput|\.git|\.pdm-python|trial\.toml|\.\w+_history|\.[\w.]+cache|tags|TAGS|clover\.xml|l?cov(?:erage)?(?:[._-][\w.-]*)?\.(?:json|xml|info|out)|(?:TEST-|junit)[^/]*\.xml))$`)
	// nextServer is what a Next.js build runs. Each one has the full names of its sources for itself; what a program looks up beside them has file:// before it, and a folder can stand there as the settings give it.
	nextServer = regexp.MustCompile(`^((?:.*?/)?\.next)/(?:.*/)?server/.*\.js$`)
	turboPack  = regexp.MustCompile(`(?:^|/)[0-9a-f]{16}\.tar\.zst$`)
	library    = regexp.MustCompile(`^(lib)?([^.]+).*\.(?:so|a|dylib)(?:\.[\d.]+)?$`)
	makes      = regexp.MustCompile(`(?i)\.(?:c|cc|cpp|cxx|mm?|s|asm|f\d*|go|pyx|swift|hs|ml|zig|ll|nim|cr|pas|odin|l?o)$`)
	buildFiles = regexp.MustCompile(`(?i)^(?:(?:gnu)?makefile.*|.*\.(?:mk|gyp|gemspec|cabal|pro|sh|zig|nimble)|justfile|go\.mod|taskfile.*|rakefile|extconf\.rb|setup\.(?:py|cfg)|pyproject\.toml|(?:cargo|package|dune)[^/]*|build(?:\..*)?|meson\.build|cmakelists\.txt|sconstruct|\.?tup.*|wscript|.*_build\.py)$`)
	// knownCache is a folder that a tool makes anew, and so is target beside a madeBy. A folder that is only called cache can hold source.
	knownCache = regexp.MustCompile(`(?:^|/)(?:\.(?:cp|parcel-|sass-|babel-|webpack-|rpt2_|phpunit\.|php-cs-fixer\.)cache|(?:var|bootstrap|framework)/cache|target)$`)
	madeBy     = []string{"dbt_project.yml", "pom.xml", "build.sbt", "project.clj", "Cargo.toml"}
	keepsIt    = regexp.MustCompile(`(?:^|/)\.(?:gitignore|gitkeep|keep)$`) // so that git has the empty folder
	comment    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	hivePlace  = regexp.MustCompile(`(Default Hive database[\s\S]{1,8}?)?file:(/[^\x00-\x1f"]{1,1000}?) ?(?:[\x00-\x1f]|$)`)
	// onlyRemoves is a command that only takes things out of the workspace, or a cure that ajx prints beside those. onlyLooks is one of a [[preflight]].
	onlyRemoves = regexp.MustCompile(`^(?:(?:rm|sed -i\S*|git ls-files|git update-index)[ \t](?:[^\x60$]|\$[^(])*|find[ \t].* -delete)$`)
	onlyLooks   = regexp.MustCompile(`^(?:(?:command -v|which|test|\[)[ \t][^\x60(]*|[\w./-]+ --version|(?:java|javac) -version|(?:docker|podman|go) (?:info|version)|true)$`)
	longerPath  = regexp.MustCompile(`[\w./-][\w.-]$`) // com/app is not /app. One such byte can be the length of the path
	// quietStores are databases of tools that only read a path in them.
	quietStores  = regexp.MustCompile(`(?:^|/)(?:\.coverage(?:\.[^/]*)?|\.testmondata|\.(?:dvc|vs|vscode)/.*)$`)
	coverageData = regexp.MustCompile(`(?:^|/)\.coverage(?:\.[^/]+)?$`) // .coverage.<machine>.<process>.<random>
	// quietBinaries are binary files that nobody works with a path from: pictures, documents, packed files, records to look at, what a debugger reads.
	quietBinaries = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|webp|ico|bmp|tiff?|psd|heic|mp[34]|mov|wav|webm|avi|mkv|ogg|flac|ttf|otf|woff2?|eot|pdf|docx?|xlsx?|pptx?|od[tsp]|zip|t?gz|bz2|xz|zst|7z|rar|tar|jar|war|whl|egg|gem|nupkg|deb|rpm|dmg|iso` +
		`|pyc|pyo|elc|class|beam|hprof|heapsnapshot|trace|sw[op]|pdb|dwo|dwp|gcno|gcda|dll|exe|wasm|wandb|doctree)$|-(?:wal|shm|journal)$|(?:^|/)(?:labels\.cache|(?:\.?doctrees|\.gradle|\.kotlin)/.*|events\.out\.tfevents\.[^/]*|perf\.data[^/]*|core(?:\.\d+)?)$`)
	// sourceName is the name of a source file: assert() and the traces of an error have it in what they build or keep. shortcut: one that a program writes is not seen.
	sourceName    = regexp.MustCompile(pathTo + compiledFrom + `|pyi?|java|kts?|scala|clj|rb|php|exs?|[eh]rl|cs|fs|vb|jl|lua|[cm]?jsx?|[cm]?tsx?|vue|svelte))(?:[^\w./-]|$)`)
	compiledName  = regexp.MustCompile(pathTo + compiledFrom + `))(?:[^\w./-]|$)`) // a program can start the script that it names
	journal       = regexp.MustCompile(`(?:^|/)\d{6}\.log$`)                       // of a database of the kind of LevelDB, not a log for people
	nextflow      = regexp.MustCompile(`^((?:.*/)?\.nextflow)/|^((?:.*/)?[^/]+)/[0-9a-f]{2}/[0-9a-f]{30}/\.command\.`)
	rustSource    = regexp.MustCompile(`/rustc/[0-9a-f]{40}/|/\.cargo/registry/|[^/]library/(?:std|core|alloc)/`)
	startsText    = regexp.MustCompile(`^[A-Za-z]`)
	takesFolder   = regexp.MustCompile(`\.Dir\(|path\.Split\(|"/?\.\.["/]`)
	callsItself   = regexp.MustCompile(`(?m)^(?:[^/\n]|/[^/\n])*\bruntime\.Caller\(0\)`) // not in a comment
	wordPart      = regexp.MustCompile(`[A-Za-z0-9]+`)
	member        = regexp.MustCompile(`^[0-9]+ *\x60\n$`)
	longerName    = regexp.MustCompile(`^[\w.-]+(/?)`)
	nextflowMakes = regexp.MustCompile(`^(?:[0-9a-f]{2}|stage-.*|tmp|collect-file|conda|singularity)$`)
	combines      = regexp.MustCompile(`\bcoverage[ \t]+combine\b|--cov-append\b`)
	inParallel    = regexp.MustCompile(`(?mi)^[ \t]*parallel[ \t]*=[ \t]*(?:true|1|yes|on)\b`)
	appends       = regexp.MustCompile(`--cov-append\b|\bcoverage[ \t]+(?:run|combine)[ \t](?:[^\n;&|]*[ \t])?(?:-a|--append)\b`)
	erases        = regexp.MustCompile(`\bcoverage[ \t]+erase\b`)
	oneTask       = regexp.MustCompile(`(?m)^\S[^\n]*(?:\n+[ \t][^\n]*)*`)
	measures      = regexp.MustCompile(`\bcoverage[ \t]+(?:run|combine)\b|--cov\b`)
	// madeFiles are what CMake and configure write among the source when they build there.
	madeFiles = regexp.MustCompile(`(?:^|/)(?:CMakeFiles|_deps|[\w.-]+-prefix|\.deps|\.libs)/|(?:\.(?:l?a|lo|pc|ninja)|(?:^|/)(?:GNUm|[Mm])akefile(?:\.in)?|(?:^|/)(?:libtool|configmake\.h|config\.status|CMakeCache\.txt|compile_commands\.json|install_manifest\.txt|DartConfiguration\.tcl|(?:cmake_install|CTestTestfile|CPack\w*Config)\.cmake))$`)
	// proseFiles are read by people, who do not follow a "cd ~/work/app" in them; an agent follows one in its instructions.
	proseFiles  = regexp.MustCompile(`(?:\.(?:md|mdx|markdown|rst|adoc|asciidoc|org|rdoc|html?)|(?:^|/)(?:README|[Rr]eadme|CHANGE[A-Z]*|HISTORY|NEWS|LICEN[CS]E|COPYING|CONTRIBUTING|AUTHORS|INSTALL|TODO|NOTES|HACKING)(?:\.txt)?)$`)
	agentFiles  = regexp.MustCompile(`(?i)(?:^|/)(?:(?:AGENTS?|CLAUDE|GEMINI|SKILL|copilot-instructions)(?:[.-]\w+)*\.md$|\.(?:agents|claude|codex|cursor|gemini|kiro)/)`)
	aliasFiles  = regexp.MustCompile(`(?:\.(?:[cm]?[jt]sx?|vue|svelte|astro|css|s[ac]ss|less)|(?:^|/)[jt]sconfig[^/]*\.json)$`) // there "~/server/db" is the source folder of the project (Nuxt, Remix)
	pnpmProgram = regexp.MustCompile(`\$basedir\w*"?/'?([^"'\n]+)`)
	madeText    = regexp.MustCompile(`(?i)generated (?:automatically )?(?:by|from)[^\n]*(?:config|cmake|\.in\b)`)
)

// StartingFiles names the starting files that lead back to the person's own
// folder, before anything is copied.
func StartingFiles(sp M) []StartingFile { return startingFiles(sp, true) }

// startingFiles: texts: also the files that only name the folder, for which each file is read, and the Python environments outside.
func startingFiles(sp M, texts bool) []StartingFile {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return nil
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(fixture), leaveOut: FixtureLeavesOut(sp), texts: texts, early: firstCommands(sp), sp: sp, caches: map[string]string{}, binary: map[string]string{}, stems: map[string]bool{}, asking: map[string]bool{}, packs: map[string]string{}, folders: map[string]bool{}, configured: map[string]bool{}}
	for _, cmd := range util.Maps(sp["setup"]) {
		b.setup += util.S(cmd["run"]) + "\n"
	}
	for _, person := range util.Uniq([]string{b.fixture, filepath.Clean(fixture)}) {
		for _, home := range util.Uniq([]string{filepath.Clean(os.Getenv("HOME")), Resolve(util.OrStr(os.Getenv("HOME"), "/"))}) {
			if texts && len(home) > 1 && person != home && inside(person, home) {
				for _, name := range []string{"~", "$HOME", "${HOME}", "$(HOME)", `~"`, `$HOME"`, `${HOME}"`, `$(HOME)"`} { // "$HOME"/work/app
					b.fromHome = append(b.fromHome, name+person[len(home):])
				}
			}
		}
		plain := strings.Trim(strconv.QuoteToASCII(person), `"`) // as JSON has it, but for what is beyond \uffff
		for _, name := range util.Uniq([]string{person, plain, strings.ReplaceAll(person, "/", `\/`), strings.ReplaceAll(plain, "/", `\/`), (&url.URL{Path: person}).EscapedPath(), strings.NewReplacer("%", "%25", " ", "%20").Replace(person)}) {
			if texts && person != "/" {
				b.spelled = append(b.spelled, [2]string{name, person})
			}
		}
		b.keys = append(b.keys, slices.MaxFunc(append(wordPart.FindAllString(filepath.Base(person), -1), ""), func(x, y string) int { return len(x) - len(y) }))
	}
	if len(b.early) > 1 {
		b.also = " and begin your first [[preflight]] with the same command, for that runs earlier"
	}
	if texts {
		b.working, b.process = workingIn(b.fixture), map[string]int{}
	}
	b.look(b.root)
	b.askedWhere()
	b.sayNames()
	b.sayConfigured()
	b.sayRunning()
	if texts {
		b.sayCoverage()
		b.oldBuild(sp)
		b.pythons(sp)
	}
	return b.found
}

// firstCommands are those that only remove, above every other one in [[setup]]: after another one it can be too late. And those of [[preflight]],
// which runs before, when one there does more than look. A removal counts only when it stands in each.
func firstCommands(sp M) (texts []string) {
	for _, stage := range []string{"setup", "preflight"} {
		first, others, looks := "", false, true
		for _, cmd := range util.Maps(sp[stage]) {
			for _, part := range strings.FieldsFunc(comment.ReplaceAllString(util.S(cmd["run"]), ""), func(r rune) bool { return strings.ContainsRune(";&|\n", r) }) {
				part = strings.TrimSpace(part)
				if others = others || part != "" && !onlyRemoves.MatchString(part); !others {
					first += part + "\n"
				}
				looks = looks && (part == "" || onlyLooks.MatchString(part))
			}
		}
		if stage == "setup" || !looks {
			texts = append(texts, first)
		}
	}
	return texts
}

// StartingFileWords are the texts that validate and a run print as warnings, and as notes.
func StartingFileWords(sp M) (warnings, notes []string) {
	for _, f := range StartingFiles(sp) {
		if f.Calm {
			notes = append(notes, f.Text)
		} else if !f.Cured {
			warnings = append(warnings, f.Text)
		}
	}
	return warnings, notes
}

func StartingFileWarnings(sp M) []string {
	warnings, _ := StartingFileWords(sp)
	return warnings
}

// LeadsBack is why nothing may start in the prepared workspace, "" for none: what
// leads to the person's own folder. next: "setup": only what a command there would
// write to; "worker": and what takeOut emptied and nobody set up again; "check";
// "teardown": not where a tool only takes source from. was: where the workspace was before it was archived.
func LeadsBack(sp M, workspace, next string, was ...string) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	b := waysBack{fixture: Resolve(fixture), typed: fixture, root: Resolve(workspace), copied: true, was: was, leaveOut: func(string) bool { return false }}
	b.look(b.root)
	var out []string
	for _, f := range b.found {
		if f.Early || f.Stops && next != "setup" && (next != "teardown" || !sourceFiles.MatchString(f.File)) {
			out = append(out, f.Text)
		}
	}
	if next == "worker" {
		for _, f := range startingFiles(sp, false) {
			if f.note != "" && strings.HasPrefix(smallText(filepath.Join(b.root, f.note)), emptied) {
				out = append(out, f.own+" in the workspace is empty: "+strings.TrimPrefix(f.Text, "starting files: "))
			}
		}
	}
	return strings.Join(out, "; ")
}

// takeOut empties the workspace's copy of each build folder that leads back: no
// command there can then use or change the person's.
func takeOut(sp M, workspace string) error {
	for _, f := range startingFiles(sp, false) {
		at := filepath.Join(workspace, f.own)
		if _, err := os.Stat(at); f.own == "" || err != nil {
			continue
		}
		_ = os.Chmod(filepath.Dir(at), 0o755)
		_ = filepath.WalkDir(at, func(in string, d os.DirEntry, err error) error { // one that nobody may write in, as a module cache has them
			if d != nil && d.IsDir() {
				_ = os.Chmod(in, 0o755)
			}
			return nil
		})
		err := os.RemoveAll(at)
		if filepath.Base(at) != ".ninja_deps" {
			err = errors.Join(err, os.Mkdir(at, 0o755))
		}
		if note := filepath.Join(workspace, f.note); f.note != "" { // with a name that the tool writes anew when it sets up from nothing
			err = errors.Join(err, os.MkdirAll(filepath.Dir(note), 0o755), os.WriteFile(note, []byte(emptied+" "+f.own+": it leads to your own folder. Set it up again.\n"), 0o644))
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
	was            []string // see LeadsBack
	leaveOut       func(path string) bool
	setup          string
	texts          bool     // see startingFiles
	links          []string // the folders outside the project that the links on the way here lead to
	built          []string
	told           []string            // what a preset that is named includes
	called         map[string][]string // see projectNames
	notebook       string              // the first Jupyter notebook
	fromHome       []string            // the person's folder as seen from the home folder
	running        [2][]string         // the files with the number of a process of the person's that runs: left out of the copy, and as they are
	working        map[int]int         // see workingIn
	process        map[string]int      // the number in each of those
	naming         [][2]string         // the files that name the person's folder, and the path they name
	found          []StartingFile
	seen           func(path, rel string) // gets each file, for RealThings
	inner          func(rel string) bool  // with copied: also what a link in the workspace leads to in it, by the link's name, where this says so
	sp             M
	early          []string          // see firstCommands
	also           string            // what to do beside a [[setup]]
	spelled        [][2]string       // the person's folder as a tool can write it (a\/b in JSON, a%20b in an address), and as it is
	caches         map[string]string // see cacheOf
	stems          map[string]bool   // the names of the sources and objects that are there
	packs          map[string]string // the folders where Turborepo keeps what it built, and one of its packs
	asking         map[string]bool   // the Go sources that ask where they lie
	folders        map[string]bool   // the folders with a Go source that takes the folder of a path
	unnamed        [][2]string       // compiled files that name no folder so far: see askedWhere
	keys           []string          // each way to write the folder has one of these
	binary         map[string]string // of the files that name the person's folder, the binary ones, and what to remove in the workspace: see wayOut
	counted        []string          // the data that coverage.py left
	configured     map[string]bool   // the folders where autoconf's configure worked
	healthy        []configure       // of those where nothing leads back for sure
}

type configure struct {
	rel, place, source, status, options, build string   // the folder in the project, its place then, and the rest as seen from there
	parts                                      []string // the folders that its configure sets up too
}

// look walks dir. The copy has what is behind a link as its own.
func (b *waysBack) look(dir string) {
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
				if name == "node_modules" && b.texts && !b.leaveOut(path) {
					b.packages(path, rel)
				}
				return filepath.SkipDir
			}
			if b.texts && path != b.root && gradleCache(path) {
				b.trackedGradle(rel)
				return filepath.SkipDir
			}
			if isVenv(path) && !(b.inner != nil && !isVenv(filepath.Join(b.fixture, rel))) { // `python3 -m venv .` in a folder of the project
				if !b.copied && len(b.links) == 0 {
					b.environment(path, rel)
				}
				return filepath.SkipDir
			}
			if b.inner == nil && b.build(path, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if b.copied || !b.leaveOut(path) {
				b.names(path, rel, "")
			}
		} else if to := Resolve(path); b.inner != nil && d.Type()&os.ModeSymlink != 0 && inside(to, b.root) && !inside(path, to) && len(b.links) < 3 && b.inner(rel) {
			if isDir(path) {
				b.links = append(b.links, to)
				b.look(path)
				b.links = b.links[:len(b.links)-1]
			} else if isFile(path) {
				b.seen(path, rel)
			}
		} else if d.Type()&os.ModeSymlink != 0 && !b.copied && !b.leaveOut(path) {
			if b.texts && gradleCache(path) {
				b.trackedGradle(rel)
			}
			to := Resolve(path)
			around := func(folder string) bool { return inside(to, folder) || inside(folder, to) }
			if around(b.fixture) || slices.ContainsFunc(b.links, around) {
				return nil
			}
			if isDir(path) {
				b.links = append(b.links, to)
				b.look(path)
				b.links = b.links[:len(b.links)-1]
			} else {
				b.names(path, rel, "")
			}
		}
		return nil
	})
}

// trackedGradle: git rm runs in the folder that holds the cache, for that can lie in a repository of its own.
func (b *waysBack) trackedGradle(rel string) {
	b.found = append(b.found, StartingFile{File: rel, Text: util.AsksFirst(fmt.Sprintf("starting files: git tracks %s, where Gradle keeps the full paths of your project, so each workspace has it too."+
		" A build there that has your Gradle home too (with cache = \"shared\", or a script or login shell that sets GRADLE_USER_HOME) works in your folder: it overwrites and deletes files there. "+
		"Take it out of git and commit that (in your project folder: `git -C %s rm -r -f --cached -- %s`): a copy then starts without it", rel, util.ShellQuote(filepath.Dir(rel)), util.ShellQuote(filepath.Base(rel))))})
}

// packages names each link in node_modules (npm link) to a folder outside the project that holds a build. Only a word:
// most packages are used as they are.
func (b *waysBack) packages(dir, rel string) {
	entries, _ := os.ReadDir(dir)
	var links, scoped []string
	for _, e := range entries {
		links = append(links, filepath.Join(dir, e.Name()))
		if strings.HasPrefix(e.Name(), "@") && e.IsDir() {
			inner, _ := os.ReadDir(filepath.Join(dir, e.Name()))
			for _, i := range inner {
				scoped = append(scoped, filepath.Join(dir, e.Name(), i.Name()))
			}
		}
	}
	for _, link := range append(links, scoped...) {
		to := Resolve(link)
		if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 || !isDir(link) || inside(to, b.fixture) || inside(b.fixture, to) {
			continue
		}
		there := waysBack{fixture: b.fixture, typed: b.typed, root: b.root, leaveOut: b.leaveOut, links: []string{to}}
		there.look(link)
		for _, f := range there.found {
			if !strings.HasSuffix(f.File, "/Makefile") { // node-gyp's, which works as it is
				b.found = append(b.found, StartingFile{File: rel + link[len(dir):], Text: util.AsksFirst(fmt.Sprintf("starting files: the link %s leads to %s, outside your project, and a build is there "+
					"(%s): what builds, tests or installs through the link can work in that folder, not in a copy", rel+link[len(dir):], to, f.File))})
				break
			}
		}
	}
}

var placeEnds = regexp.MustCompile(`^[^\x00-*,:-?\[-^\x60{-\x7f]*`)

// toldPlace is a place for a sentence: it ends where a file's name seldom goes
// on, for a password can stand behind it (/home/me/app/shop.db?key=...). What is
// there stays whole, and so does the name of the person's own folder.
func (b *waysBack) toldPlace(place string, folders ...string) string {
	if _, err := os.Stat(place); err == nil {
		return place
	}
	own := ""
	for _, folder := range append(folders, b.fixture, filepath.Clean(b.typed)) {
		if strings.HasPrefix(place, folder) && len(folder) > len(own) {
			own = folder
		}
	}
	return own + placeEnds.FindString(place[len(own):])
}

// persons reports whether place is in the person's own folder. made: the
// folder that the build was in when the tool ran: another one when a link leads
// there, or when it was copied by hand since.
func (b *waysBack) persons(place, made string) bool {
	if !filepath.IsAbs(place) || b.itsOwn(place) {
		return false
	}
	for _, root := range append([]string{b.fixture, made}, b.links...) {
		if _, err := os.Stat(root); root != "" && err == nil && inside(Resolve(place), Resolve(root)) {
			return true
		}
	}
	return false
}

// itsOwn: place is in this workspace, or where it was before it was archived.
func (b *waysBack) itsOwn(place string) bool {
	return b.copied && (inside(Resolve(place), b.root) || slices.ContainsFunc(b.was, func(was string) bool { return was != "" && inside(Resolve(place), Resolve(was)) }))
}

// buildMadeAt is the folder that a build was in, when it was at place and is at
// rel now: what is left without the names that both end in. here is that folder
// as seen from the starting files.
func buildMadeAt(place, rel string) (made, here string) {
	made, here = filepath.Clean(place), rel
	for here != "." && made != "/" && filepath.Base(here) == filepath.Base(made) {
		made, here = filepath.Dir(made), filepath.Dir(here)
	}
	if made == "/" { // of a container, say
		made = ""
	}
	return made, here
}

// madeWith is the folder at or above place that holds this same record: where the
// starting files were copied from by hand. A neighbour's own build has another one.
// seen: the folders that were asked already.
func madeWith(place, record, text string, seen map[string]bool) string {
	for ; filepath.IsAbs(place) && place != "/" && !seen[place]; place = filepath.Dir(place) {
		seen[place] = true
		if smallText(filepath.Join(place, record)) == text {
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
		if made := madeAt(strings.ReplaceAll(m[2], `'"'"'`, "'"), rel); filepath.IsAbs(m[2]) && made != "" {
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
	if strings.Contains(smallText(filepath.Join(dir, "CACHEDIR.TAG")), "created by cargo") || // no tag in a folder that was there before cargo
		isFile(filepath.Join(dir, "debug", ".cargo-lock")) || isFile(filepath.Join(dir, "release", ".cargo-lock")) {
		b.cargo(dir, rel)
		return true
	}
	if b.texts && isFile(filepath.Join(dir, "service.properties")) && isDir(filepath.Join(dir, "seg0")) && b.derby(dir, rel) {
		return true
	}
	if isFile(filepath.Join(dir, "config.gypi")) && !b.copied {
		for _, m := range gypPlace.FindAllStringSubmatch(smallText(filepath.Join(dir, "Makefile")), -1) {
			real := Resolve(filepath.Join(filepath.Dir(dir), m[1]))
			if _, err := os.Stat(real); err == nil && !inside(real, b.fixture) {
				b.own(rel, rel+"/Makefile", "Node's files by counting folders up from your project ("+m[1]+"): in a copy that leads nowhere, so a build there fails", dir, rel+"/Makefile")
				return true
			}
		}
	}
	if b.texts && len(b.links) == 0 && !pnpCure.MatchString(lineComment.ReplaceAllString(strings.ReplaceAll(b.setup, "\\\n", " "), "$1")) {
		b.pnp(dir, rel)
	}
	for _, tool := range records {
		raw := smallText(filepath.Join(dir, tool.file))
		text := strings.ReplaceAll(raw, "\"\\\n\"", "") // configure cuts long lines
		preset := strings.HasSuffix(tool.file, "Presets.json")
		part := slices.ContainsFunc(b.built, func(above string) bool { return above == "." || above == rel || strings.HasPrefix(rel, above+"/") })
		if raw == "" || tool.file == "build.ninja" && part { // of a build that is named already
			continue
		}
		var included []string
		if m := presetInclude.FindStringSubmatch(text); preset && m != nil {
			for _, name := range jsonText.FindAllStringSubmatch(m[1], -1) {
				if path := filepath.Join(dir, name[1]); inside(Resolve(path), b.root) {
					text += smallText(path)
					included = append(included, filepath.ToSlash(filepath.Join(rel, name[1])))
				}
			}
		}
		all := func(re *regexp.Regexp) (out []string) {
			had := map[string]bool{}
			for _, m := range re.FindAllStringSubmatch(text, -1) {
				plain := m[1]
				if strings.HasSuffix(tool.file, ".json") { // as Meson and CMake write it
					_ = json.Unmarshal([]byte(`"`+m[1]+`"`), &plain)
				}
				if plain = strings.TrimRight(plain, "\ufffd"); !had[plain] { // ninja puts a number behind each path
					out, had[plain] = append(out, plain), true
				}
			}
			return out
		}
		source, at, more := all(tool.source), all(tool.made), all(tool.more)
		made, here := "", "."
		if len(at) > 0 {
			made, here = buildMadeAt(at[0], rel)
		}
		seen := map[string]bool{}
		for i := 0; i < len(more) && len(at) == 0 && made == ""; i++ {
			made = madeWith(more[i], filepath.Join(rel, tool.file), raw, seen)
		}
		places := slices.Concat(more, source, at)
		if tool.file == "config.status" {
			places = slices.Concat(more, source)
		}
		n := slices.IndexFunc(places, func(place string) bool {
			if here != "." && slices.Contains(more, place) { // beside a library lies what is not its own
				return b.persons(place, at[0])
			}
			return b.persons(place, made)
		})
		if n < 0 && tool.file == "config.status" && len(at) > 0 {
			if place := b.usedInFlags(dir, text, at[0], made); place != "" {
				places, n = []string{place}, 0
				more = nil
			}
		}
		if b.texts && tool.file == "config.status" && (len(at) > 0 || strings.Contains(text, "CONFIG_FILES")) { // an autoconf of before 2006 does not write its place
			b.configured[dir] = true
			c := configure{rel, append(at, dir)[0], append(source, ".")[0], "./config.status", "", "", nil}
			for _, root := range []string{b.fixture, filepath.Clean(b.typed)} {
				if place, err := filepath.Rel(root, c.place); err == nil && inside(dir, filepath.Join(b.root, place)) && !isFile(filepath.Join(b.root, place, tool.file)) && !isFile(filepath.Join(dir, "Makefile")) { // CONFIG_STATUS=auto/config.status, not a build that was copied to here
					status, _ := filepath.Rel(c.place, filepath.Join(root, rel, tool.file))
					c.rel, c.status = place, "./"+status
				}
			}
			if strings.Contains(text, "--config ") {
				c.options = " $(" + c.status + " --config)"
			}
			if isFile(filepath.Join(b.root, c.rel, "Makefile")) {
				c.build = " && make clean && make"
			}
			for _, m := range subConfigs.FindAllStringSubmatch(text, -1) {
				for _, name := range strings.Fields(m[1]) {
					c.parts = append(c.parts, filepath.Join("/", c.rel, name))
				}
			}
			nested := slices.ContainsFunc(b.healthy, func(above configure) bool {
				return slices.ContainsFunc(above.parts, func(part string) bool { return inside(filepath.Join("/", c.rel), part) })
			})
			if n < 0 && !part && !nested && b.persons(c.place, made) && (len(at) > 0 || strings.Contains(smallText(filepath.Join(dir, "Makefile")), dir)) {
				b.healthy = append(b.healthy, c)
			}
		}
		if n < 0 {
			continue
		}
		place, file := places[n], filepath.ToSlash(filepath.Join(rel, tool.file))
		if tool.file == ".ninja_deps" {
			b.own(file, file, b.toldPlace(place)+leadsThere, "", "")
			continue
		}
		if preset || tool.file == "build.ninja" {
			b.told = append(b.told, included...)
			includes, how := "", ", or remove the file first if a tool makes it"
			if preset {
				includes, how = "or a file that it includes ", " (${sourceDir}/...)"
			}
			b.add(file, nil, includes+"names "+b.toldPlace(place)+" in full: what is built or installed with it uses your folder",
				"Write the path as seen from the project"+how)
			continue
		}
		start, top := "", filepath.Clean(b.typed) // the source as seen from the project
		for _, root := range [][2]string{{b.fixture, "."}, {top, "."}, {made, here}} {
			for _, from := range source {
				if !filepath.IsAbs(from) {
					from = filepath.Join(b.fixture, rel, from)
				}
				if root[0] != "" && start == "" && inside(filepath.Clean(from), root[0]) {
					start = filepath.Join("/", root[1], strings.TrimPrefix(filepath.Clean(from), root[0]))
				}
				if inside(b.fixture, filepath.Clean(from)) { // a source above the project
					top = filepath.Clean(from)
				}
			}
		}
		linked := here != "." && made != b.fixture // a library behind a link
		cures := buildTool
		if n < len(more) || start == "" || linked { // a place to install in, or a source that is not in the project
			cures = nil
		}
		if rel != "." && start != "" && !inside(start, "/"+rel) {
			b.own(rel, file, place+leadsThere, dir, strings.Replace(file, "meson-info/meson-info.json", "meson-private/cmd_line.txt", 1))
			return true
		}
		if part && (cures != nil || slices.ContainsFunc(b.found, func(f StartingFile) bool { return f.Early })) {
			continue // of a build that is named already
		}
		b.built = append(b.built, rel)
		if linked {
			b.add(file, cures, "leads to "+place+leadsThere, "Remove what the build made in "+at[0]+" first ("+distclean+")")
			continue
		}
		b.add(file, cures, "leads to "+place+leadsThere, "What belongs to this build lies among your source, or its source is not in the project, so ajx cannot take it out. "+
			"Set task.fixture_dir to a clean copy of "+top+", or to your folder in one"+cloneOf(top)+", or remove what the build made first ("+distclean+"). "+
			"A plain cp -r is not clean: it takes the old build along, and that still leads there")
	}
	return false
}

func cloneOf(top string) string {
	if _, err := os.Stat(filepath.Join(top, ".git")); err != nil {
		return ""
	}
	return " (git clone " + util.ShellQuote(top) + " <new folder> makes one, of what is committed. Its origin is your repository, so a push from there goes to it: git -C <new folder> remote remove origin cuts that)"
}

// sayConfigured: how a Makefile or a test hands on the path that configure gave it, ajx does not try to know: each project has a way of its own.
func (b *waysBack) sayConfigured() {
	wrapper := func(n [2]string) bool { return isDir(filepath.Join(b.root, filepath.Dir(n[0]), ".libs")) } // libtool's: that is a warning already
	if slices.ContainsFunc(b.naming, wrapper) {
		return
	}
	var commands, files, places, runs []string
	for _, cmd := range append(util.Maps(b.sp["setup"]), util.Maps(b.sp["preflight"])...) {
		commands = append(commands, strings.Join(strings.Fields(util.S(cmd["run"])), " "))
	}
	with := "with your own options"
	for _, h := range b.healthy {
		run := `eval "` + h.source + `/configure` + h.options + `"` + h.build
		if h.options == "" {
			run, with = h.source+"/configure"+h.build, "once you add the options that `"+h.status+" --version` tells"
		}
		if h.rel != "." {
			run = "(cd " + shellPath(h.rel) + " && " + run + ")"
		}
		there := false // only a command that begins with this one: nothing else is read out of a setup, for each reading of a shell's text can be fooled
		for i, command := range commands {
			if rest, begins := strings.CutPrefix(command, strings.Join(strings.Fields(run), " ")); begins {
				there, commands[i] = true, strings.TrimPrefix(rest, " && ") // the one for the next folder
			}
		}
		if !there {
			files, places, runs = append(files, filepath.Join(h.rel, h.status)), append(places, h.place), append(runs, run)
		}
	}
	if len(files) > 0 {
		b.found = append(b.found, StartingFile{File: files[0], Calm: true, Text: fmt.Sprintf("starting files: configure worked in %s (%s), and what it wrote there knows that path. In the copy a check can then run or read what is built there, "+
			"not what the worker built: right work can fail, and broken work can pass. To end that, add a [[setup]] with run = %s: it configures the copy %s. Or set task.fixture_dir to a clean copy of %s%s, and configure and build it in a [[setup]]. If your [[setup]] configures this folder anew in the copy already, this is cured",
			strings.Join(places, ", "), someOf(files), tomlText(strings.Join(runs, " && ")), with, b.fixture, cloneOf(b.fixture))})
	}
}

// pnp: Yarn's Plug'n'Play counts folders up from the project to its cache. Only a word, for Yarn alone knows its cache.
func (b *waysBack) pnp(dir, rel string) {
	for _, name := range []string{".pnp.cjs", ".pnp.data.json"} {
		for _, m := range pnpPlace.FindAllStringSubmatch(smallText(filepath.Join(dir, name)), -1) {
			if inside(Resolve(filepath.Join(dir, m[1])), b.fixture) {
				continue
			}
			file, run := filepath.ToSlash(filepath.Join(rel, name)), "yarn install --immutable"
			if strings.HasPrefix(rel, "-") { // no option
				run = "cd " + util.ShellQuote("./"+rel) + " && " + run
			} else if rel != "." {
				run = "cd " + util.ShellQuote(rel) + " && " + run
			}
			b.found = append(b.found, StartingFile{File: file, Text: fmt.Sprintf("starting files: %s looks up packages outside your project, by counting folders "+
				"up from it (%s). A copy lies in another place, and from there that can lead nowhere: yarn then fails, and right work reads as failed. Add a [[setup]] with run = %s", file, m[1], tomlText(run))})
			return
		}
	}
}

// usedInFlags is the full path that a Makefile of an otherwise healthy configure gives to the compiler: one that it only
// defines, as each does, leads nowhere.
func (b *waysBack) usedInFlags(dir, status, at, made string) string {
	files := []string{"Makefile"}
	for _, m := range configFiles.FindAllStringSubmatch(status, -1) {
		files = append(files, strings.Fields(m[1])...)
	}
	for _, file := range util.Uniq(files) {
		name, _, _ := strings.Cut(file, ":")
		if !strings.HasSuffix(strings.ToLower(filepath.Base(name)), "makefile") {
			continue
		}
		text := smallText(filepath.Join(dir, name))
		places := map[string]string{"abs_srcdir": at, "abs_top_srcdir": at, "abs_builddir": at, "abs_top_builddir": at}
		for range 4 { // one can be made of another one
			for _, m := range pathName.FindAllStringSubmatch(text, -1) {
				if place := util.OrStr(m[3], places[m[2]]); place != "" && places[m[1]] == "" {
					places[m[1]] = place
				}
			}
		}
		for _, line := range strings.Split(text, "\n") {
			for _, m := range pathFlag.FindAllStringSubmatch(line, -1) {
				if place := util.OrStr(m[2], places[m[1]]); !noCompiler.MatchString(line) && b.persons(place, made) {
					return place
				}
			}
		}
	}
	return ""
}

func (b *waysBack) cargo(dir, rel string) {
	had := len(b.naming)
	_ = filepath.WalkDir(dir+"/", func(path string, d os.DirEntry, err error) error { // it may be a link
		if err == nil && d.Type().IsRegular() && strings.Contains(path[len(dir):], "/out/") && !strings.HasSuffix(path, ".d") { // the source that a build script wrote
			b.names(path, rel+path[len(dir):], dir)
		}
		if err != nil || !cargoFile.MatchString(filepath.Base(path)) {
			return nil
		}
		text := smallText(path)
		for _, m := range cargoPlace.FindAllStringSubmatch(text, -1) {
			made := madeWith(m[3], filepath.Join(rel, strings.TrimPrefix(path, dir)), text, map[string]bool{})
			its := inside(Resolve(m[3]), Resolve(filepath.Join(b.fixture, rel))) || made != "" && inside(Resolve(m[3]), Resolve(filepath.Join(made, rel)))
			if m[2] != "warning" && b.persons(m[3], made) && (m[1] != "" || !its) {
				b.naming = b.naming[:had]
				b.own(rel, rel, b.toldPlace(m[3])+leadsThere, dir, "")
				return filepath.SkipAll
			}
		}
		return nil
	})
}

// own: the build folder or record thing leads to place, and why that matters.
// The copy starts without what is in it, but for note.
func (b *waysBack) own(thing, file, place, dir, note string) {
	said, also := "", ""
	for _, name := range []string{"Makefile", "build.ninja", "CMakeFiles/Makefile.cmake"} {
		said += smallText(filepath.Join(dir, name))
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		text, name := smallText(filepath.Join(dir, e.Name())), e.Name()
		if said != "" && text != "" && !strings.HasPrefix(name, ".") && !strings.HasSuffix(name, ".TAG") && !strings.HasSuffix(name, "Makefile") && !strings.Contains(said, name) &&
			!strings.Contains(text, "\x00") && !strings.Contains(text, b.fixture) && strings.Count(also, ", ") < 8 {
			also += ", " + name
		}
	}
	if also != "" {
		also = ", so also without " + also[2:] + " (if one is yours, keep it elsewhere in the project)"
	}
	then := "the tool makes it again by itself"
	if note != "" {
		then = "set it up the way you do it yourself, in the same [[setup]] or in the check. If your source lies in there too, set task.fixture_dir to a clean copy of the project instead"
	}
	// Who removes it all before anything else misses nothing; to anybody else it is said.
	b.add(file, regexp.MustCompile(`\A\s*rm[ \t]+-\w*[rR][^;&|\n]*[ \t]["']?(?:\./)?`+literal(thing)+`/?["']?(?:\s|[;&|]|$)`), "leads to "+place, "The copy starts without what is in "+thing+also+". Add a [[setup]] with run = "+
		tomlText("rm -rf "+shellPath(thing))+", then "+then)
	f := &b.found[len(b.found)-1]
	f.own, f.note = thing, note
}

// names: a file that names the person's folder by its full path, or from the home folder. own: a folder whose own paths say nothing.
func (b *waysBack) names(path, rel, own string) {
	if b.seen != nil {
		b.seen(path, rel)
	}
	if b.texts && turboPack.MatchString(rel) && isFile(strings.TrimSuffix(path, ".tar.zst")+"-meta.json") {
		b.packs[filepath.Dir(rel)] = rel
	}
	if b.texts && makes.MatchString(rel) {
		stem, _, _ := strings.Cut(filepath.Base(rel), ".")
		b.stems[underscored(stem)] = true
	}
	if b.texts && coverageData.MatchString(rel) && !pastFiles.MatchString(rel) {
		b.counted = append(b.counted, rel)
	}
	source, next := sourceFiles.MatchString(rel) && len(b.links) == 0, nextServer.MatchString(rel) && !strings.HasSuffix(rel, "manifest.js")
	if !source && (!b.texts || pastFiles.MatchString(journal.ReplaceAllString(rel, "/")) && !next) || slices.Contains(b.told, rel) || slices.ContainsFunc(b.found, func(f StartingFile) bool { return f.File == rel }) {
		return
	}
	helper := helperOf(path)
	if serverOf(path, "") > 0 && !inGit(path) || (helper > 0 || strings.HasSuffix(rel, "/kernel.json") && kernelEnv(smallText(path)) != "") && !tracked(path) { // OwnCopy settles it
		b.runs(0, path, rel, helper)
		b.database(path, rel)
		return
	} else if pid := serversIn(path, rel, b.working); pid > 0 && !inGit(path) { // the last commit has most numbers that are none of a process
		b.runs(1, path, rel, pid)
	}
	text := smallText(path)
	if text == "" {
		text = bigDatabase(path)
	}
	if strings.HasPrefix(text, sqlite) {
		b.stored(path, rel, text)
		return
	}
	var m []string
	if filepath.Base(rel) == "gradle.properties" {
		m = gradlePlace.FindStringSubmatch(text)
	}
	if m != nil && isFile(m[1]+"/configuration-cache/configuration-cache.lock") {
		b.found = append(b.found, StartingFile{File: rel, Text: util.AsksFirst(fmt.Sprintf("starting files: %s puts Gradle's project cache in %s by the full path, so a workspace uses yours."+
			" A build there that has your Gradle home too (with cache = \"shared\", or a script or login shell that sets GRADLE_USER_HOME) works in your folder: it overwrites and deletes files there. "+
			"Take org.gradle.projectcachedir out of the file, or give a path as seen from the project", rel, m[1]))})
		return
	}
	if b.notebook == "" && (strings.HasSuffix(rel, ".ipynb") && !strings.Contains(rel, ".ipynb_checkpoints/") || textName.MatchString(rel) && textNotebook.MatchString(text)) {
		b.notebook = rel
	}
	if text == "" || strings.Contains(text, "\x00") || b.maybe(text) && strings.ContainsFunc(text, control) {
		if b.texts && own == "" { // nobody can write another path into it
			b.binaries(path, rel, text)
		}
		return
	}
	if b.texts && strings.HasSuffix(rel, ".go") && !strings.Contains("/"+rel, "/vendor/") {
		if callsItself.MatchString(text) {
			b.asking[rel] = true
		}
		if takesFolder.MatchString(text) { // a log takes the name alone
			b.folders[filepath.Dir(rel)] = true
		}
	}

	for i := 0; i < len(b.spelled) && !source; i++ {
		text = strings.ReplaceAll(text, b.spelled[i][0], b.spelled[i][1])
	}
	if strings.HasSuffix(rel, ".ninja") {
		text = strings.ReplaceAll(text, "$ ", " ") // as ninja writes a space in a name
	}
	folders := util.Uniq([]string{b.fixture, filepath.Clean(b.typed)})
	if own == "" && (!proseFiles.MatchString(rel) || agentFiles.MatchString(rel)) {
		folders = append(folders, b.fromHome...)
	}
	for _, folder := range folders {
		if folder == "/" || !strings.Contains(text, folder) {
			continue
		}
		// shortcut: only a path that is written out in the file; one put together from variables is not seen.
		found := regexp.MustCompile(`(?m)(?:^|[^\w./-]|:///?|\\[nrt]|(-[A-Za-z]+))(` + literal(folder) + "(?:/[^\\s\"'`,;:()<>]*)?)(?:[^\\w.-]|$)")
		for _, m := range found.FindAllStringSubmatch(text, -1) {
			if b.itsOwn(m[2]) || own != "" && inside(Resolve(m[2]), Resolve(own)) || folder[0] == '~' && strings.ContainsAny(m[0][:1], "\"'`") && aliasFiles.MatchString(rel) ||
				next && (m[0][0] != ':' && !(strings.HasSuffix(m[0], m[0][:1]) && isDir(m[2])) || strings.Contains(m[2], "/node_modules/")) {
				continue
			}
			if !source || m[1] != "" || !filepath.IsAbs(folder) {
				if b.texts && !b.toolMade(path, rel, text) {
					b.naming = append(b.naming, [2]string{rel, strings.ReplaceAll(b.toldPlace(m[2], folder), `"`, "")})
				}
				return
			}
			b.add(rel, regexp.MustCompile(literal(filepath.Base(rel))), fmt.Sprintf("names %s in full: the tool takes its source from there, so a check "+
				"would judge your source, not the worker's", b.toldPlace(m[2], folder)),
				"Write the path as seen from "+rel+", or change it in the copy with [[setup]]")
			return
		}
	}
}

func (b *waysBack) runs(how int, path, rel string, pid int) {
	if dir := filepath.Dir(path); isFile(filepath.Join(dir, "HEAD")) && isDir(filepath.Join(dir, "objects")) && isDir(filepath.Join(dir, "refs")) {
		how = 1 // the copy leaves what lies in a bare repository as it is
	}
	if pid > 0 && (how == 0 || !b.removed(rel)) {
		b.running[how] = append(b.running[how], rel)
		if b.process == nil {
			b.process = map[string]int{}
		}
		b.process[rel] = pid
	}
}

// sayRunning says it once for all the files that the copy starts without, for one of them can be the person's own, and once for the others.
func (b *waysBack) sayRunning() {
	left, kept := b.running[0], b.running[1]
	slices.Sort(left)
	slices.Sort(kept)
	say := func(files []string, then string) {
		in := ""
		if len(files) > 1 {
			in = " in the first"
		}
		b.found = append(b.found, StartingFile{File: files[0], Text: fmt.Sprintf("starting files: the number of a process of yours that runs now is in %s (%d%s). %s", someOf(files), b.process[files[0]], in, then)})
	}
	if len(left) > 0 {
		say(left, "The copy starts without that, so that a stop in a workspace does not end yours. If you need such a file as it is, stop what runs before you start ajx, or commit it (`git add -f` when git ignores it): then a stop script that reads it in a workspace ends yours")
	}
	if len(kept) > 0 {
		remove := "rm -f"
		for _, file := range kept {
			remove += " " + shellPath(file)
		}
		say(kept, util.AsksFirst("The copy has it too. If that is a note of your servers, a stop script that reads it in a workspace ends them: add a first [[setup]] of its own with run = "+tomlText(remove)+", or stop them before you start ajx"))
	}
}

// shellPath is a relative path as a command takes it: not as an option, and quoted.
func shellPath(rel string) string {
	if strings.HasPrefix(rel, "-") {
		rel = "./" + rel
	}
	return util.ShellQuote(rel)
}

// someOf names the first files.
func someOf(files []string) string {
	last := ""
	if len(files) > 3 {
		files, last = files[:3], fmt.Sprintf(" and %d more files", len(files)-3)
	} else if len(files) > 1 {
		files, last = files[:len(files)-1], " and "+files[len(files)-1]
	}
	return strings.Join(files, ", ") + last
}

const sqlite = "SQLite format 3\x00" // what such a database begins with

// bigDatabase is the first 8 MB of an SQLite database, "" for another file. MLflow's paths are among the first that it writes.
func bigDatabase(path string) string {
	if startOf(path, int64(len(sqlite))) != sqlite {
		return ""
	}
	return startOf(path, 8<<20)
}

func startOf(path string, size int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, size))
	return string(data)
}

// stored: an SQLite database that names the person's folder, or a store of MLflow that keeps the files of its runs in one of the
// person's: a run that goes on in the copy overwrites them there.
func (b *waysBack) stored(path, rel, text string) {
	if !b.texts || quietStores.MatchString(rel) {
		return
	}
	parts, done := opened(path)
	defer done()
	wal, close := opened(path + "-wal")
	defer close()
	text += smallText(path + "-wal")
	if strings.Contains(text, "artifact_location") && strings.Contains(text, "artifact_uri") {
		if place := b.artifacts(text); place != "" && !b.gone("-f", rel) {
			b.found = append(b.found, StartingFile{File: rel, Text: util.AsksFirst(fmt.Sprintf("starting files: %s, a store of MLflow, keeps the files of its runs in %s by the full path, and so does each copy: "+
				"a worker or a check that goes on with one of these runs overwrites your files, `mlflow gc` deletes them, and a new run adds its own there. Add a first [[setup]] of its own with %s: MLflow then makes a new store in the workspace. "+
				"If the task needs the old runs, change the paths in the copy with [[setup]] instead (ajx says this all the same)", rel, place, b.removal("-f", rel)))})
		}
		return
	}
	b.holds(rel, append(parts, wal...), false, nil, false)
}

// opened is all of a file, nothing when it cannot be read.
func opened(path string) (parts []*io.SectionReader, done func()) {
	done = func() {}
	if f, err := os.Open(path); err == nil {
		if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
			parts = append(parts, io.NewSectionReader(f, 0, st.Size()))
		}
		done = func() { _ = f.Close() }
	}
	return parts, done
}

// pieces gives use all of the parts, 4 MB at a time, with 2 bytes before it and some after it: new is what begins between from and to. True ends it.
func pieces(parts []*io.SectionReader, use func(piece []byte, from, to int) bool) bool {
	const size = 4 << 20
	var room []byte
	for _, part := range parts {
		if need := int(min(part.Size(), size+4<<10)); len(room) < need {
			room = make([]byte, need)
		}
		for at := int64(0); at < part.Size(); at += size {
			from := int(min(at, 2))
			n, _ := part.ReadAt(room, at-int64(from))
			if n <= from { // it became shorter
				break
			}
			if use(room[:n], from, from+size) {
				return true
			}
		}
	}
	return false
}

func has(parts []*io.SectionReader, word string) bool {
	return pieces(parts, func(piece []byte, _, _ int) bool { return bytes.Contains(piece, []byte(word)) })
}

// holds: a file with these parts names the person's folder. strict: a longer path that ends so is another one; SQLite puts two texts together with nothing between.
// sources: such a name of a source file says nothing. compiled: Rust puts two texts together too, as the folder and data/x; a longer name of a folder goes on with 2 or -old mostly.
func (b *waysBack) holds(rel string, parts []*io.SectionReader, strict bool, sources *regexp.Regexp, compiled bool) {
	inParts := map[string]*regexp.Regexp{}
	aPathIn := func(data, person string) bool { // looks only around the last part, for that is far faster
		last := filepath.Base(person)
		for at, room := 0, len(person)+9*strings.Count(person, "/"); ; at += len(last) {
			if next := strings.Index(data[at:], last); next < 0 {
				return false
			} else if at += next; inParts[person].MatchString(data[max(0, at-room):min(len(data), at+len(last)+1)]) {
				return true
			}
		}
	}
	pickled := false
	pieces(parts, func(piece []byte, from, to int) bool {
		pickled = pickled || bytes.Contains(piece, []byte("pathlib"))
		if !slices.ContainsFunc(b.keys, func(key string) bool { return bytes.Contains(piece, []byte(key)) }) {
			return false
		}
		data := string(piece)
		for _, name := range b.spelled {
			for at := from; at < to; {
				next := strings.Index(data[min(at, len(data)):], name[0])
				if next < 0 || at+next >= to {
					break
				}
				before := data[max(0, at+next-2) : at+next]
				at += next + len(name[0])
				after := data[at:min(at+1000, len(data))]
				if longer := longerName.FindStringSubmatch(after); longer != nil { // app2/x is another folder; in app and a letter that can be the next thing in the file
					if _, err := os.Lstat(name[1] + longer[0]); err == nil {
						continue
					} else if longer[1] != "" && !(compiled && startsText.MatchString(longer[0])) {
						continue
					}
				}
				source := []string(nil)
				if sources != nil {
					source = sources.FindStringSubmatch(after)
				}
				if source != nil && !isDir(name[1]+source[1]) && !(compiled && glued(name[1], source[1])) || sources != nil && (before == "-I" || before == "-L") || strict && strings.Count(name[1], "/") < 3 && longerPath.MatchString(before) {
					continue
				}
				b.naming = append(b.naming, [2]string{rel, name[1]})
				return true
			}
		}
		for i := 0; i < len(b.spelled) && pickled; i++ { // a pickle has a Path in parts. shortcut: a part that stands there a second time is only a number then
			person := b.spelled[i][1]
			if inParts[person] == nil {
				inParts[person] = regexp.MustCompile(strings.ReplaceAll(literal(person[1:]), "/", `[\s\S]{1,9}`) + `(?:[^\w.-]|q|$)`)
			}
			if strings.Count(person, "/") > 2 && aPathIn(data, person) {
				b.naming = append(b.naming, [2]string{rel, person})
				return true
			}
		}
		return false
	})
}

// glued: name, which stands behind the folder person, is no source file but the name of another one and the next text right behind it, as Rust puts them: data.txt and src/main.rs.
func glued(person, name string) bool {
	if _, err := os.Lstat(person + name); err == nil {
		return false
	}
	for from := range len(name) {
		for i := from + 1; i < len(name) && isDir(person+name[:from]); i++ { // Rust names a source as seen from the folder of its package
			if name[i-1] != '/' && name[i] != '/' && isFile(person+name[:from]+"/"+name[i:]) {
				return true
			}
		}
	}
	return rustSource.MatchString(name)
}

// askedWhere names the Go programs that look for something beside one of their sources. Each has the full names of all its sources, so that alone says nothing.
func (b *waysBack) askedWhere() {
	for i := 0; i < len(b.unnamed) && len(b.asking) > 0; i++ {
		path, rel := b.unnamed[i][0], b.unnamed[i][1]
		parts, _, done := compiled(path, true)
		if pieces(parts, func(piece []byte, from, to int) bool {
			for _, person := range util.Uniq([]string{b.fixture, filepath.Clean(b.typed)}) {
				for at := bytes.Index(piece, []byte(person+"/")); at >= 0 && at < to; {
					rest := piece[at+len(person)+1:]
					if end := bytes.IndexByte(rest, 0); end > 0 && b.asking[string(rest[:end])] && b.folders[filepath.Dir(string(rest[:end]))] {
						return true
					}
					next := bytes.Index(rest, []byte(person+"/"))
					if next < 0 {
						break
					}
					at += len(person) + 1 + next
				}
			}
			return false
		}) {
			b.naming, b.binary[rel] = append(b.naming, [2]string{rel, b.fixture}), b.wayOut(rel, parts, true)
		}
		done()
	}
}

// control is a letter of a small binary file with no zero in it.
func control(r rune) bool { return r <= 8 || 0x0e <= r && r <= 0x1a }

func (b *waysBack) maybe(text string) bool {
	return slices.ContainsFunc(b.keys, func(key string) bool { return strings.Contains(text, key) })
}

// binaries: a binary or a large file. Of a compiled one only what its program works with counts: debug information names the folder in each.
func (b *waysBack) binaries(path, rel, text string) {
	_, remove := b.cacheOf(rel)
	if !isFile(path) || remove == "" && (quietBinaries.MatchString(rel) || quietStores.MatchString(rel) || text != "" && !b.maybe(text)) {
		return
	}
	sources, isCompiled, had := sourceName, false, len(b.naming)
	parts, done := opened(path)
	defer func() { done() }()
	if remove != "" || text != "" && !strings.Contains(text, "\x00") { // a text with an odd character: what it names, it can start
		sources = nil
	}
	if remove == "" {
		if inner, is, close := compiled(path, false); is {
			done()
			parts, sources, isCompiled, done = inner, compiledName, true, close
		} else {
			close()
		}
	}
	if isCompiled && len(b.built) > 0 { // that build is named, and nothing starts with it
		return
	}
	b.holds(rel, parts, true, sources, isCompiled)
	if len(b.naming) == had {
		if isCompiled {
			b.unnamed = append(b.unnamed, [2]string{path, rel})
		}
	} else if b.toolMade(path, rel, text) && !(isCompiled && has(parts, ".gcda\x00")) {
		b.naming = b.naming[:had]
	} else {
		b.binary[rel] = b.wayOut(rel, parts, isCompiled)
	}
}

// compiled is what a compiled program, library or object of this machine has in memory when it runs, false for another file. lines: with Go's line table.
// shortcut: 64 bits, as all machines have that ajx runs on; what else is compiled says nothing.
func compiled(path string, lines bool) (parts []*io.SectionReader, is bool, done func()) {
	f, err := os.Open(path)
	if err != nil {
		return nil, true, func() {}
	}
	parts, is = loaded(io.NewSectionReader(f, 0, 1<<62), true, lines)
	return parts, is, func() { _ = f.Close() }
}

func loaded(f *io.SectionReader, alone, lines bool) (out []*io.SectionReader, is bool) {
	read := func(at, size int64) []byte {
		data := make([]byte, size)
		n, _ := f.ReadAt(data, at)
		return data[:n]
	}
	head := string(read(0, 20))
	switch {
	case alone && strings.HasPrefix(head, "!<arch>\n"):
		for at, about := int64(8), read(8, 60); len(about) == 60 && member.Match(about[48:]); about = read(at, 60) {
			var length, name int64
			if _, _ = fmt.Sscan(string(about[48:58]), &length); bytes.HasPrefix(about, []byte("#1/")) { // on a Mac the name stands before the file
				_, _ = fmt.Sscan(string(about[3:16]), &name)
			}
			parts, _ := loaded(io.NewSectionReader(f, at+60+name, length-name), false, lines)
			out = append(out, parts...)
			at += 60 + length + length%2
		}
	case strings.HasPrefix(head, "\x7fELF"):
		file, err := elf.NewFile(f)
		if err != nil || file.Class != elf.ELFCLASS64 || file.Data != elf.ELFDATA2LSB || file.Type == elf.ET_CORE {
			return nil, true
		}
		for _, s := range file.Sections {
			if s.Flags&(elf.SHF_ALLOC|elf.SHF_EXECINSTR) == elf.SHF_ALLOC && s.Type != elf.SHT_NOBITS && (lines || s.Name != ".gopclntab") && !strings.HasPrefix(s.Name, ".stab") {
				out = append(out, io.NewSectionReader(f, int64(s.Offset), int64(s.FileSize)))
			}
		}
	case strings.HasPrefix(head, "\xcf\xfa\xed\xfe"): // on a Mac
		file, err := macho.NewFile(f)
		if err != nil {
			return nil, true
		}
		for _, l := range file.Loads { // they name the folders of its libraries
			out = append(out, io.NewSectionReader(bytes.NewReader(l.Raw()), 0, int64(len(l.Raw()))))
		}
		for _, s := range file.Sections {
			if s.Offset > 0 && s.Seg != "__DWARF" && (lines || !strings.HasPrefix(s.Name, "__gopclntab")) {
				out = append(out, io.NewSectionReader(f, int64(s.Offset), int64(s.Size)))
			}
		}
	default:
		return nil, false
	}
	return out, true
}

// wayOut is the first [[setup]] that takes a binary file out of the way, "" when only a person can tell.
func (b *waysBack) wayOut(rel string, parts []*io.SectionReader, compiled bool) string {
	above := func(at string) bool { return isFile(filepath.Join(b.fixture, rel, at, "feature_store.yaml")) }
	feast := filepath.Base(rel) == "registry.db" && slices.ContainsFunc([]string{"..", "../..", "../../.."}, above)
	if !compiled && isDir(filepath.Join(b.fixture, rel)+".files") && has(parts, "ducklake_") && !b.tracks(rel+".files") {
		return "rm -rf " + shellPath(rel) + " " + shellPath(rel+".files")
	} else if compiled || feast {
		return "rm -f " + shellPath(rel)
	}
	return ""
}

// way is the first [[setup]] that takes a file that names the person's folder out of the way, "" for none, and what goes with it.
func (b *waysBack) way(rel string) (way, thing string) {
	if dir, remove := b.cacheOf(rel); dir != "" {
		return remove, dir
	}
	if m := nextServer.FindStringSubmatch(rel); m != nil {
		if _, asked := b.caches[m[1]]; !asked {
			if b.caches[m[1]] = ""; !b.tracks(m[1]) {
				b.caches[m[1]] = "rm -rf " + shellPath(m[1])
			}
		}
		return b.caches[m[1]], m[1]
	}
	if m := nextflow.FindStringSubmatch(rel); m != nil {
		dir := m[1] + m[2]
		if _, asked := b.caches[dir]; !asked {
			b.caches[dir] = ""
			entries, _ := os.ReadDir(filepath.Join(b.fixture, dir)) // with -w it can be any folder
			if (m[1] != "" || !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !nextflowMakes.MatchString(e.Name()) })) && !b.tracks(dir) {
				b.caches[dir] = "rm -rf " + shellPath(dir)
			}
		}
		return b.caches[dir], dir
	}
	return b.binary[rel], rel
}

// made: a build of the project makes this library: a source or an object of that name is there, or a build file on the way to it has the name.
func (b *waysBack) made(rel string) bool {
	m := library.FindStringSubmatch(underscored(filepath.Base(rel)))
	if m == nil || b.stems[m[2]] || b.stems[m[1]+m[2]] {
		return true
	}
	for at := filepath.Dir(rel); ; at = filepath.Dir(at) {
		entries, _ := os.ReadDir(filepath.Join(b.fixture, at))
		for _, e := range entries {
			if buildFiles.MatchString(e.Name()) && strings.Contains(underscored(smallText(filepath.Join(b.fixture, at, e.Name()))), m[1]+m[2]) {
				return true
			}
		}
		if at == "." {
			return false
		}
	}
}

func underscored(name string) string { return strings.ReplaceAll(name, "-", "_") } // the package fast-math makes fast_math.so

// derby: this database of Derby is the metastore of Spark or Hive, not one of a program. It has the full path of each table, in binary files.
func (b *waysBack) derby(dir, rel string) (hive bool) {
	home, all, other := "", []string{}, ""
	_ = filepath.WalkDir(dir, func(path string, _ os.DirEntry, _ error) error {
		if part := filepath.Base(filepath.Dir(path)); part == "log" || part == "seg0" {
			parts, done := opened(path)
			pieces(parts, func(piece []byte, _, to int) bool {
				hive = hive || bytes.Contains(piece, []byte("Default Hive database"))
				for _, m := range hivePlace.FindAllSubmatchIndex(piece[:min(len(piece), to+1100)], -1) {
					if place := filepath.Clean(string(piece[m[4]:m[5]])); m[0] < to {
						if all = append(all, place); m[2] >= 0 { // of the default database, where each table without a place of its own lies
							home = place
						}
					}
				}
				return false
			})
			done()
		}
		return nil
	})
	for _, place := range util.Uniq(all) {
		if (home == "" || !inside(place, home)) && other == "" && isDir(place) && inside(Resolve(place), b.fixture) {
			other = strings.TrimPrefix(Resolve(place)[len(b.fixture):], "/") // "" for the project folder itself: nobody may remove that
		}
	}
	paths, own, there := []string{rel}, false, isDir(home)
	for _, name := range b.spelled { // Spark makes the folder my%20app beside "my app"
		if in, ok := strings.CutPrefix(home+"/", name[0]+"/"); ok && !own {
			if own = true; filepath.Clean(in) != "." && isDir(filepath.Join(b.fixture, in)) {
				paths = append(paths, filepath.Clean(in))
			}
		}
	}
	cure := "That lies outside your project, so no removal helps: let the task use another spark.sql.warehouse.dir with a new metastore (ajx says this all the same)"
	if !hive || !own && !there && other == "" || (own || !there) && b.gone("-rf", paths...) {
		return hive
	} else if own || !there {
		cure = "Add a first [[setup]] of its own with " + b.removal("-rf", paths...) + ": Spark then makes new ones in the workspace, without your tables. If the task needs those, load them again in a [[setup]] after it"
	}
	if other != "" && (own || !there) {
		home = cmp.Or(home, filepath.Join(b.fixture, other))
		cure += ". " + other + " has a place of its own: remove it there too if Spark made it, else a new table of that name fails"
	}
	b.found = append(b.found, StartingFile{File: rel, Text: util.AsksFirst(fmt.Sprintf("starting files: %s, a metastore of Spark or Hive, has its tables in %s by the full path, and so does each copy: a worker or a check that writes a table works in your folder and may change it there "+
		"(an overwrite and `drop table` delete your files), so right work can fail and broken work can pass. %s", rel, home, cure))})
	return hive
}

// removedBy: the commands remove the file, by its name, with a folder that it is in, or with all that is in that (`dir/*`, `dir/*.php`).
func removedBy(commands, rel string) bool {
	setup := otherFolder.ReplaceAllString(commands, "") // `cd sub && rm mlflow.db` removes another one
	for at := rel; strings.Contains(at, "/"); at = filepath.Dir(at) {
		if strings.Contains(setup, emptyFolder(filepath.Dir(at))) {
			return true
		}
		end, flag := "", `(?:-\w*[rR]|--recursive)(?:[^;&|\n]*[ \t])?` // else a folder in it stays
		if at == rel {
			end, flag = "(?:"+literal(filepath.Ext(rel))+")?", ""
		}
		all := `(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?` + flag + `["']?(?:\./)?` + literal(filepath.Dir(at)) + `["']?/\*` + end + `(?:[\s;&|]|$)`
		if strings.Contains(setup, "*") && !strings.HasPrefix(filepath.Base(at), ".") && regexp.MustCompile(all).MatchString(setup) { // * leaves a hidden one
			return true
		}
	}
	return (strings.Contains(setup, "rm") || strings.Contains(setup, "backend")) && settledIn(setup, rel)
}

// emptyFolder is the command that leaves the folders, and what git keeps them with.
func emptyFolder(dir string) string {
	return "find " + shellPath(dir) + " ! -type d ! -name .gitignore ! -name .gitkeep ! -name .keep -delete"
}

// removed: a [[setup]] removes the file.
func (b *waysBack) removed(rel string) bool {
	setup := ""
	for _, line := range strings.Split(b.setup, "\n") {
		if otherFolder.MatchString(line) { // `cd sub && rm mlflow.db` removes another one
			continue
		}
		for _, part := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(";&|", r) }) {
			if stopsServers.MatchString(part) { // it reads the note, if that is not gone by now
				return removedBy(setup, rel)
			}
			setup += part + "\n"
		}
	}
	return removedBy(setup, rel)
}

// cured: the removal of path stands before everything else.
func (b *waysBack) cured(path string) bool {
	return removedBy(b.early[0], path) && removedBy(b.early[len(b.early)-1], path)
}

// removal is the inside of the [[setup]] that takes these out of the workspace. What git tracks there it marks first: then git does not count that as work.
func (b *waysBack) removal(how string, paths ...string) string {
	names, first, where := "", "", "run = "
	if cache := b.caches[paths[0]]; cache != "" {
		return where + tomlText(cache) + b.also
	}
	for _, path := range paths {
		names += " " + shellPath(path)
	}
	if b.tracks(paths...) {
		first, where = "git ls-files -z --"+names+" | git update-index -z --skip-worktree --stdin && ", whereRun(b.sp)
	}
	return where + tomlText(first+"rm "+how+names) + b.also
}

// tracks: the project's own repository tracks one of these. shortcut: a repository in a folder of the project is not asked.
func (b *waysBack) tracks(paths ...string) bool {
	said, _ := askGit(b.fixture, time.Now().Add(20*time.Second), "", append([]string{"--literal-pathspecs", "ls-files", "--"}, paths...)...)
	return said != ""
}

// gone: a [[setup]] removes them all. When git counts that as work and a check asks git what changed, that is said.
func (b *waysBack) gone(how string, paths ...string) bool {
	if slices.ContainsFunc(paths, func(path string) bool { return !b.cured(path) }) {
		return false
	}
	for _, path := range paths {
		if check := counts(b.sp, path); check != nil && !settles.MatchString(b.setup) && b.tracks(path) {
			b.found = append(b.found, StartingFile{File: path, Text: fmt.Sprintf("starting files: a [[setup]] removes %s, and the check %s asks git what changed: git counts that as work, so right work can fail, and no work can pass. "+
				"Write it as a first [[setup]] of its own with %s", path, Repr(util.Str(check["name"])), b.removal(how, paths...))})
			break
		}
	}
	return true
}

// cacheOf is the outermost folder on the way to the file that a tool makes anew, "" for none, and the command that empties it, "" when git, that of a
// repository inside the project too, tracks more in it than what keeps the folder.
func (b *waysBack) cacheOf(rel string) (dir, remove string) {
	for at := filepath.Dir(rel); at != "."; at = filepath.Dir(at) {
		beside := func(name string) bool { return isFile(filepath.Join(b.fixture, filepath.Dir(at), name)) }
		if knownCache.MatchString(at) && (filepath.Base(at) != "target" || slices.ContainsFunc(madeBy, beside)) {
			dir = at
		}
	}
	remove, asked := b.caches[dir]
	if dir == "" || asked {
		return dir, remove
	}
	said, problem := askGit("/", time.Now().Add(20*time.Second), "", "-C", filepath.Join(b.fixture, dir), "ls-files", "-z")
	for _, name := range []string{".gitignore", ".gitkeep", ".keep"} {
		if isFile(filepath.Join(b.fixture, dir, name)) {
			said += name + "\x00"
		}
	}
	if names := strings.FieldsFunc(said, func(r rune) bool { return r == 0 }); (problem == "" || problem == "none") && !slices.ContainsFunc(names, func(name string) bool { return !keepsIt.MatchString(name) }) {
		if remove = emptyFolder(dir); len(names) == 0 {
			remove = "rm -rf " + shellPath(dir)
		}
	}
	b.caches[dir] = remove
	return dir, remove
}

// artifacts is the folder of the person's that an experiment in MLflow's store has its files in, "" for none. A row has the name of
// the experiment, that place and the word active or deleted one after the other, with nothing between them.
func (b *waysBack) artifacts(text string) string {
	asked := map[string]bool{}
	for _, at := range lifecycle.FindAllStringIndex(text, -1) {
		row := text[max(0, at[0]-2000):at[0]]
		row = row[strings.LastIndexFunc(row, func(r rune) bool { return r < ' ' })+1:]
		if asked[row] || !strings.Contains(row, "/") {
			continue
		}
		asked[row] = true
		if i := strings.LastIndex(row, "file://"); i >= 0 {
			if row, _ = url.PathUnescape(row[i+len("file://"):]); row == "" {
				continue
			}
		} else if strings.Contains(row, ":/") { // s3://, mlflow-artifacts:/
			continue
		}
		for i := range len(row) { // the name can hold a slash too
			if row[i] != '/' {
				continue
			}
			place, there := row[i:], isDir(row[i:])
			if root := experiment.ReplaceAllString(place, ""); root != "" && root != place { // its folder is made with its first run
				place, there = root, there || isDir(root)
			}
			if len(place) > 1 && (there || inside(filepath.Clean(place), b.fixture)) {
				return place
			}
		}
	}
	return ""
}

var (
	stopsServers = regexp.MustCompile(`(?:^|[;&|(])[ \t]*(?:(?:sudo|exec|xargs|if|then|else|do|source|\.|(?:ba|z)?sh|g?make|just|task|(?:npm|pnpm|yarn|bun)(?:[ \t]+run)?)[ \t]+(?:-\S+[ \t]+)*)?(?:[\w./-]*/)?(?:(?:p|fuser[ \t]+-)?kill|[\w-]*stop[\w-]*(?:\.\w+)?)(?:[\s;&|)]|$)`) // ./stop.sh, sh bin/stop, make stop
	lifecycle    = regexp.MustCompile(`(?s)(?:active|deleted)(?:default|.?[\x00-\x1f]|.?\z)`)                                                                                                                                                                                         // and the end of the row, or of its value: a path can have the word too
	experiment   = regexp.MustCompile(`/[0-9]+$`)
)

// database: a copy of the files that a database writes to is no good one.
func (b *waysBack) database(path, rel string) {
	st, err := os.Stat(path)
	if name := filepath.Base(path); err != nil || name != "postmaster.pid" && name != "mongod.lock" && !isFile(filepath.Join(filepath.Dir(path), "ibdata1")) {
		return
	}
	dir := filepath.ToSlash(filepath.Dir(rel))
	if pid := serverOf(path, util.FormatTS(st.ModTime())); pid > 0 && (dir == "." || !settledIn(b.setup, dir)) {
		b.found = append(b.found, StartingFile{File: rel, Text: fmt.Sprintf("starting files: a database works in %s right now (process %d). A copy that is made while it writes can be broken: then it does not start in the workspace, and right work reads as failed. "+
			"Stop it before you start ajx, or let a [[setup]] remove %s and make a new one. In the copy %s names no process, so a stop there does not end yours", dir, pid, dir, rel)})
	}
}

// toolMade: a build tool wrote it, which is looked at for itself.
func (b *waysBack) toolMade(path, rel, text string) bool {
	made := madeFiles.MatchString(rel) || madeText.MatchString(text[:min(len(text), 2000)])
	for dir := path; dir != b.root && dir != "/"; {
		dir = filepath.Dir(dir)
		top, _, _ := strings.Cut(strings.TrimPrefix(path[len(dir):], "/"), "/")
		if (top == "config" || gitOwn(top)) && isFile(filepath.Join(dir, "HEAD")) && isDir(filepath.Join(dir, "objects")) {
			return true // OwnCopy settles it
		}
		if made && (isFile(filepath.Join(dir, "CMakeCache.txt")) || b.configured[dir]) { // another tool's config.status is looked at by nobody
			return true
		}
	}
	return false
}

// sayNames says it once for all the files that name the person's folder.
func (b *waysBack) sayNames() {
	slices.SortFunc(b.naming, func(x, y [2]string) int { return strings.Compare(x[0], y[0]) })
	made := slices.Sorted(maps.Keys(b.binary))
	if len(made) > 0 && b.tracks(made[:min(len(made), 1000)]...) { // git would count that as work
		for rel := range b.binary {
			b.binary[rel] = ""
		}
	}
	for rel, way := range b.binary {
		if strings.HasPrefix(way, "rm -f ") && filepath.Base(rel) != "registry.db" && !b.made(rel) {
			b.binary[rel] = ""
		}
	}
	gone, packed := map[string]bool{}, []string(nil)
	for _, dir := range slices.Sorted(maps.Keys(b.packs)) {
		if dir != "." && !b.cured(b.packs[dir]) && !b.tracks(dir) {
			packed = append(packed, shellPath(dir)+"/*.zst")
		}
	}
	packedAgain := func(rel string) bool { return !b.tracks(rel) } // Turborepo keeps what a build made, and puts it back; that is not in git
	b.naming = slices.DeleteFunc(b.naming, func(n [2]string) bool {
		_, thing := b.way(n[0])
		for _, part := range []string{thing, n[0]} {
			if _, asked := gone[part]; !asked && !gone[thing] {
				gone[part] = b.gone("-rf", part)
			}
		}
		return (gone[thing] || gone[n[0]]) && (packed == nil || !packedAgain(n[0]))
	})
	if len(b.naming) == 0 {
		return
	}
	var files, named, ways, single, others []string
	how, place, model, change := "in full", map[bool]string{true: b.naming[0][1], false: b.fixture}[len(b.naming) == 1], "", "let a first [[setup]] of its own remove there what can be made anew, and make again what the task needs of it"
	for _, n := range b.naming {
		files, named = append(files, n[0]), append(named, n[0])
		way, thing := b.way(n[0])
		if nextflow.MatchString(n[0]) {
			named[len(named)-1] = thing
		}
		if name, file := strings.CutPrefix(way, "rm -f "); file {
			single = append(single, name)
		} else if way != "" {
			ways = append(ways, way)
		} else {
			others = append(others, n[0])
			if _, is := b.binary[n[0]]; !is {
				change = "write the path as seen from the project, change it in the copy with [[setup]] (this line then stays), or remove there what a tool makes anew"
			}
			if at := filepath.Dir(filepath.Dir(n[0])); model == "" && strings.HasSuffix(n[0], ".pt") && isFile(filepath.Join(b.fixture, at, "args.yaml")) {
				model = at
			}
		}
		if !filepath.IsAbs(n[1]) { // ~/work/app
			how = "as a fixed place"
		}
	}
	who := " name "
	if named = util.Uniq(named); len(named) == 1 {
		who = " names "
	}
	cure := ""
	if len(single) > 40 { // nobody would type so many
		single, others = nil, append(others, single...)
	}
	if packed != nil && slices.ContainsFunc(files, packedAgain) { // else the build puts the same files back
		single = append(single, packed...)
	}

	slices.Sort(ways)
	if ways = slices.Compact(ways); len(single) > 0 {
		ways = append(ways, "rm -f "+strings.Join(single, " "))
	}
	if len(ways) > 0 {
		cure = "Add a first [[setup]] of its own with run = " + tomlText(strings.Join(ways, " && ")) + b.also + ": the tool then makes that anew (build or load again what the task needs of it)"
	}
	if len(ways) > 0 && len(others) > 0 {
		cure += ". For the other files: " + change
	} else if len(others) > 0 {
		cure = strings.ToUpper(change[:1]) + change[1:]
	}
	if model != "" {
		cure += ". A YOLO training that goes on from the weights in " + model + " writes in the workspace with save_dir=" + shellPath(model) + " in its command"
	}
	if slices.ContainsFunc(files, func(file string) bool { return strings.HasSuffix(file, ".metadata.json") }) {
		cure += ". The *.avro files of an Iceberg table have the path too, packed, so a changed path in the other files is not enough. Remove the table in the copy and load it again"
	}
	b.found = append(b.found, StartingFile{File: files[0], Text: util.AsksFirst(fmt.Sprintf("starting files: %s%s%s %s, and so does each copy: what uses that path works "+
		"in your folder, not in the workspace, and may change or delete files there. Right work can then fail, and broken work can pass. %s", someOf(named), who, place, how, cure))})
}

// sayCoverage: coverage.py adds what it left before to what it measures: with parallel = true or -p at `coverage combine`, else with -a.
func (b *waysBack) sayCoverage() {
	texts, folders := []string{b.setup}, []string{"."}
	for _, cmd := range util.Maps(b.sp["verify"]) {
		texts[0] += util.S(cmd["run"]) + "\n"
	}
	texts[0] = comment.ReplaceAllString(strings.ReplaceAll(texts[0], "\\\n", " "), "")
	for _, rel := range b.counted {
		folders = append(folders, filepath.Dir(rel))
	}
	for _, at := range util.Uniq(folders) {
		for i, name := range []string{"Makefile", "justfile", "noxfile.py", ".coveragerc", "pyproject.toml", "setup.cfg", "tox.ini", "pytest.ini"} {
			text := strings.ReplaceAll(smallText(filepath.Join(b.fixture, at, name)), "\\\n", " ")
			if i < 3 { // each task by itself
				texts = append(texts, oneTask.FindAllString(text, -1)...)
				continue
			} else if erases.MatchString(text) { // tox runs its environments one after the other
				text = "coverage erase\n" + text
			}
			texts = append(texts, text)
		}
	}
	first := func(text string, cure *regexp.Regexp) bool { // before it measures
		at, from := cure.FindStringIndex(text), measures.FindStringIndex(text)
		return at != nil && (from == nil || at[0] < from[0])
	}
	all, files, remove := strings.Join(texts, "\n"), []string{}, []string{}
	parallel := inParallel.MatchString(all)
	for _, rel := range b.counted {
		folder, own := strings.TrimSuffix(rel, filepath.Base(rel)), filepath.Base(rel) == ".coverage"
		how, name, ends := combines, shellPath(folder+".coverage")+".*", `\.?\*`
		if own {
			how, name, ends = appends, shellPath(rel), `(?:\*|[\s;&|)]|$)`
		}
		there := `(?:\./)?` + literal(folder) + `\.coverage`
		gone := regexp.MustCompile(`(?m)(?:^|[;&|(])[ \t]*rm[ \t](?:[^\n;&|]*[ \t])?(?:["']` + there + `["']|` + there + `)` + ends)
		adds := func(text string) bool { return how.MatchString(text) && !((own || parallel) && first(text, erases)) }
		alone := !own && parallel && !strings.Contains(all, "--cov") && !combines.MatchString(all) // pytest-cov erases it first
		if (alone || slices.ContainsFunc(texts, adds)) && !((own || parallel) && first(texts[0], erases)) && !first(otherFolder.ReplaceAllString(texts[0], ""), gone) {
			files, remove = append(files, rel), append(remove, name)
		}
	}
	if len(files) > 0 {
		b.found = append(b.found, StartingFile{File: files[0], Text: fmt.Sprintf("starting files: your own test runs left %s, and coverage.py adds that to what it measures in the workspace: "+
			"right work can miss the bar, and code without a test can pass it. Add a [[setup]] with run = %s (`coverage erase` does the same where your settings say parallel = true)", someOf(files), tomlText("rm -f "+strings.Join(util.Uniq(remove), " ")))})
	}
}

// environment: a Python environment whose editable install leads out of the
// starting files. One that leads into them, OwnCopy settles.
func (b *waysBack) environment(dir, rel string) {
	made, links := venvMadeAt(dir, rel), siteLinks(dir)
	for _, place := range editablePlaces(dir) {
		real, own := Resolve(place), ""
		if clean := filepath.Clean(place); made != "" && inside(clean, made) {
			own = filepath.Join(b.fixture, strings.TrimPrefix(clean, made))
		}
		if own != "" && strings.HasPrefix(filepath.Base(own), "__editable__") { // setuptools' editable_mode=strict: a folder of links
			_ = filepath.WalkDir(own, func(path string, _ os.DirEntry, _ error) error {
				links = append(links, linkTarget(path))
				return nil
			})
		}
		if _, err := os.Stat(own); inside(real, b.fixture) || inside(real, dir) || own != "" && (err == nil || imported(own) != "") {
			continue
		}
		cure := "Put it among the starting files if the task is about it"
		if slices.ContainsFunc(editableInstalls(dir), func(i install) bool { return inside(real, Resolve(i.root)) && b.copyOf(i) }) { // copied by hand, and the environment does not name its place
			cure = "If it is another copy of your project, install your project again in this folder"
		}
		b.found = append(b.found, StartingFile{File: rel, Text: util.AsksFirst(fmt.Sprintf("starting files: the Python environment %s has an editable install that leads to %s, "+
			"which is not among the starting files: worker and checks use that folder itself, not a copy. %s", rel, imported(place), cure))})
	}
	for _, to := range links {
		if made != "" && to != "" && inside(to, made) && !b.among(to) {
			b.found = append(b.found, StartingFile{File: rel, Text: fmt.Sprintf("starting files: the Python environment %s was copied from another folder, and its editable install is "+
				"links to there (%s): the workspace gets a copy of what they lead to, so a check would not see the worker's change. Install your project again in this folder", rel, to)})
			return
		}
	}
}

// pythons names the Python environments outside the starting files that a worker or a check can use and that import the
// person's source: the active one, those with a program on the PATH, those that a command of the trial or a file that it
// runs names by a path. Then in one line those where tools keep them, however a command calls them. Files alone tell: no Python, no conda and no shim is asked.
func (b *waysBack) pythons(sp M) {
	typed, had, linked := filepath.Clean(b.typed), map[string]bool{}, map[string]bool{}
	entries, _ := os.ReadDir(b.fixture)
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 { // the workspace has its own copy of an environment behind a link (OwnEnv)
			linked[Resolve(filepath.Join(b.fixture, e.Name()))] = true
		}
	}
	within := func(path string) bool { return inside(Resolve(path), b.fixture) || inside(filepath.Clean(path), typed) }
	own := func(venv string) bool { return linked[Resolve(venv)] || within(venv) }
	leads := func(venv string) (at, copied string) { // where its editable install of the project leads, "" for none, and the name of another copy
		if real := Resolve(venv); real == "/" || had[real] { // "/" where /bin is a link: that is /usr
			return "", ""
		} else {
			had[real] = true
		}
		made := editableInstalls(venv)
		places := append(editablePlaces(venv), siteLinks(venv)...)
		for _, i := range made {
			places = append(places, i.root)
		}
		if i := slices.IndexFunc(places, b.among); i >= 0 {
			return imported(places[i]), ""
		} else if i := slices.IndexFunc(made, b.copyOf); i >= 0 {
			return made[i].root, made[i].name
		}
		return "", ""
	}
	look := func(venv, who, cure string) {
		if at, copied := leads(venv); at != "" {
			whose := "your source"
			if copied != "" {
				at, whose = at+", another copy of your project "+copied+" or one of the same name", "that one"
			}
			b.found = append(b.found, StartingFile{File: venv, Text: fmt.Sprintf("the %s has an editable install that leads to %s: a worker or a check "+
				"that uses it can import %s, not the workspace's. %s", fmt.Sprintf(who, venv), at, whose, cure)})
		}
	}
	checks, cells := util.Maps(sp["verify"]), util.Maps(sp["cells"])
	if len(cells) == 0 {
		cells = []M{{}}
	}
	container := func(cell M) bool { return util.S(util.Get(EnvironmentFor(sp, cell), "backend")) == "container" }
	contained := !slices.ContainsFunc(cells, func(cell M) bool { return !container(cell) })
	// here reports whether the command runs on this machine.
	here := func(cmd M, byDefault string) bool {
		return !contained || util.OrStr(util.S(cmd["location"]), byDefault) == "host"
	}
	// What the worker's and the checks' shells have: with an environment profile the worker has only what the trial declares,
	// and a check on this machine the PATH that ajx has.
	type shell struct {
		cell            M
		inherits, users bool // the person's variables; what pip installed for the user
	}
	var shells []shell
	for _, cell := range cells {
		if profile := EnvironmentFor(sp, cell); profile == nil {
			shells = append(shells, shell{cell, true, true})
		} else {
			if !container(cell) {
				shells = append(shells, shell{cell, false, false})
			}
			if slices.ContainsFunc(checks, func(cmd M) bool { return util.OrStr(util.S(cmd["location"]), "host") == "host" }) {
				shells = append(shells, shell{nil, true, false})
			}
		}
	}
	valueOf := func(sh shell, name string) string {
		for _, declared := range []M{util.Map(sh.cell["env"]), util.Map(sp["env"])} {
			if v, ok := declared[name]; ok && sh.cell != nil {
				return PyStr(v)
			}
		}
		if !sh.inherits {
			return ""
		}
		return os.Getenv(name)
	}
	var named []string // each Python that is named, or lies in an environment of the project
	for _, e := range entries {
		if venv := filepath.Join(b.fixture, e.Name()); isVenv(venv) {
			named = append(named, filepath.Join(venv, "bin/python3"))
		}
	}
	python := filepath.Clean(strings.TrimSpace(smallText(filepath.Join(b.fixture, ".pdm-python"))))
	if env := filepath.Dir(filepath.Dir(python)); len(shells) > 0 && filepath.IsAbs(python) && !own(env) && sameVenv(b.fixture, env) == "" && !pdmCure.MatchString(b.setup) {
		look(env, "Python environment %s, which .pdm-python names for each pdm command,", "Give the project an environment of its own inside its folder (.venv) and install it there with pdm: the workspace then gets its own")
	}
	used := map[string]bool{}
	var later []func() // after the active ones and those on the PATH, which every command has
	const cure = "Install your project in an environment among the starting files (the workspace then gets its own), and write its path as seen from the project"
	// use looks at what a command, or a file that it runs, names, with the values of variables in its text.
	use := func(text, by string) {
		if used[by+text] {
			return
		}
		used[by+text] = true
		venvs, pythons := namedPythons(text)
		named = append(named, pythons...)
		for _, venv := range venvs {
			if !within(venv) { // a file that names the project itself has a warning of its own; a variable leads into the workspace there
				later = append(later, func() { look(venv, "Python environment %s, which "+strings.ReplaceAll(by, "%", "%%")+",", cure) })
			}
		}
	}
	asked := shells
	if len(asked) == 0 && slices.ContainsFunc(util.Maps(sp["setup"]), func(cmd M) bool { return here(cmd, "environment") }) { // beside a container
		asked = []shell{{nil, true, false}}
	}
	for _, step := range []struct {
		commands  []M
		byDefault string
	}{{util.Maps(sp["setup"]), "environment"}, {checks, "host"}} {
		for _, cmd := range step.commands {
			if !here(cmd, step.byDefault) {
				continue
			}
			run := util.S(cmd["run"])
			venvs, pythons := namedPythons(run)
			named = append(named, pythons...)
			for _, venv := range venvs {
				look(venv, "Python environment %s, which a command of the trial names in full,", cure)
			}
			for _, sh := range asked {
				if same := fmt.Sprint(run, "\x00", sh.cell["env"], sh.inherits, sh.cell == nil); used[same] { // most cells have the same variables
					continue
				} else {
					used[same] = true
				}
				get := func(name string) string {
					if name == "AJX_TRIAL_DIR" {
						return filepath.Dir(util.S(sp["path"]))
					} else if otherVars[name] {
						return ""
					}
					return valueOf(sh, name)
				}
				text, set := withValues(lineComment.ReplaceAllString(run, "$1"), false, get, nil)
				use(text, "a command of the trial names with a variable")
				for _, file := range filesRun(b.fixture, text) {
					raw := lineComment.ReplaceAllString(smallText(file), "$1")
					if len(raw) > 1<<18 || strings.Contains(raw, "\x00") || isVenv(filepath.Dir(filepath.Dir(file))) { // an environment's own programs name it
						continue
					}
					text, _ := withValues(raw, makeName.MatchString(file), get, set)
					use(text, strings.TrimPrefix(file, b.fixture+"/")+", which a command of the trial runs, names")
				}
			}
		}
	}
	var places []string // after the person's own variables, which a command can have beside the declared ones
	for _, sh := range append(asked, shell{nil, true, false})[:len(asked)+min(len(asked), 1)] {
		if same := fmt.Sprint(sh.cell["env"], sh.inherits, sh.cell == nil); !used[same] {
			used[same] = true
			places = append(places, knownPlaces(b.fixture, func(name string) string { return valueOf(sh, name) })...)
		}
	}
	for _, venv := range places {
		if isDir(filepath.Join(venv, "conda-meta")) && isFile(filepath.Join(venv, "bin/python3")) { // it looks where pip installs for the user, too
			named = append(named, filepath.Join(venv, "bin/python3"))
		}
	}
	const instead = ". If the task needs your project installed, install it in an environment among the starting files and use that one (the workspace then gets its own)"
	read := map[string]bool{}
	var programs [][2]string
	for _, sh := range shells {
		value := func(name string) string { return valueOf(sh, name) }
		for _, name := range []string{"VIRTUAL_ENV", "CONDA_PREFIX"} {
			if venv := value(name); filepath.IsAbs(venv) && !own(venv) {
				look(venv, "active Python environment %s", "Deactivate it before you start ajx"+instead)
			}
		}
		if venv := value("UV_PROJECT_ENVIRONMENT"); filepath.IsAbs(venv) && !own(venv) {
			look(venv, "Python environment %s, which UV_PROJECT_ENVIRONMENT names,", "Unset that variable before you start ajx"+instead)
		}
		runs := ""
		for _, cmd := range append(util.Maps(sp["setup"]), checks...) {
			runs += strings.ReplaceAll(util.S(cmd["run"]), "\\\n", " ") + "\n"
		}
		for _, k := range userKernels(value) {
			// The environment's own goes before the one in the home folder, for a jupyter that is in the environment too.
			settled := (isFile(filepath.Join(k.env, "share/jupyter/kernels", k.name, "kernel.json")) || madeKernel(runs, k.name)) &&
				(isFile(filepath.Join(k.env, "bin/jupyter")) || strings.Contains(runs, "JUPYTER_PATH=") || strings.Contains(runs, b.nameOf(k.env)+"/bin/jupyter"))
			if b.notebook == "" && !usesNotebooks.MatchString(runs) || read[k.file] || !own(k.env) || settled {
				continue
			}
			read[k.file] = true
			env := b.nameOf(k.env)
			install := util.ShellQuote(env+"/bin/python") + " -m ipykernel install --sys-prefix --name " + util.ShellQuote(k.name)
			b.found = append(b.found, StartingFile{File: k.file, Text: util.AsksFirst(fmt.Sprintf("the Jupyter kernel %s (%s) runs the Python of your project's own environment (%s). A notebook that asks for it runs your files in the workspace too, not the worker's: "+
				"right work can fail and broken work can pass, and a %%pip install changes your environment. Add a [[setup]] with run = %s. A jupyter that is not in %s finds that kernel with JUPYTER_PATH=%s before its command",
				k.name, k.file, k.env, tomlText(install), env, util.ShellQuote(env+"/share/jupyter")))})
		}
		bins := slices.DeleteFunc(strings.Split(value("PATH"), ":"), func(bin string) bool { return !filepath.IsAbs(bin) })
		pythons := named
		for _, bin := range bins {
			if i := slices.IndexFunc([]string{"python3", "python"}, func(name string) bool { return isFile(filepath.Join(bin, name)) }); i >= 0 {
				pythons = append(slices.Clone(named), filepath.Join(bin, []string{"python3", "python"}[i]))
				break
			}
		}
		if home := value("HOME"); sh.users && value("PYTHONNOUSERSITE") == "" && filepath.IsAbs(home) {
			for _, python := range pythons {
				for _, venv := range userPythons(home, python) {
					look(venv, "folder %s, where pip installs for your user,", "Uninstall your project there before you start ajx (python3 -m pip uninstall)"+instead)
				}
			}
		}
		for _, bin := range bins {
			if read[bin] || within(bin) {
				continue
			}
			read[bin] = true
			if real := "\x00" + Resolve(bin); !read[real] { // else on the PATH under two names
				read[real] = true
				programs = append(programs, b.programs(bin)...)
			}
			for i, venv := range pythonsOf(bin) {
				if i == 0 && own(venv) { // behind a link in bin lies the person's own, also when the workspace has a copy
					continue
				}
				look(venv, "Python environment %s, whose programs are on your PATH,", "Take it off the PATH, or uninstall your project from it, before you start ajx"+instead)
			}
		}
	}
	for _, look := range later {
		look()
	}
	if len(programs) > 0 {
		var all []string
		for _, p := range programs {
			all = append(all, p[0]+" (to "+p[1]+")")
		}
		b.found = append(b.found, StartingFile{File: programs[0][0], Text: util.AsksFirst(fmt.Sprintf("programs on your PATH lead into your own project: %s. A worker, a check or a script of the project "+
			"that calls one by its name runs your files, not the workspace's, and can change them. Call it by its path as seen from the project (%s), in the project's scripts too. "+
			"If nothing calls it by its name, all is well", strings.Join(firstOf(all), ", "), util.ShellQuote("./"+programs[0][1])))})
	}
	var known []string
	for _, venv := range util.Uniq(places) {
		if at, copied := leads(venv); copied != "" && inside(Resolve(filepath.Dir(venv)), Resolve(at)) { // an attempt made it in its own copy; a link can still give it a name
			delete(had, Resolve(venv))
		} else if at != "" && !within(venv) {
			known = append(known, venv)
		}
	}
	if len(known) > 0 {
		all := strings.Join(known[:min(len(known), 5)], ", ")
		if len(known) > 5 {
			all += fmt.Sprintf(" and %d more", len(known)-5)
		}
		b.found = append(b.found, StartingFile{File: known[0], Text: fmt.Sprintf("your project (or another copy of it, or one of the same name) is installed in editable mode (pip install -e) "+
			"in Python environments outside it: %s. A worker or a check that uses one, by its name too, tests the files that it leads to, not the workspace's. If none is used, all is well. "+
			"Else install your project in an environment inside the project folder and give its path (.venv/bin/pytest, conda run -p ./env pytest): each workspace then gets its own", all)})
	}
}

var (
	oldOutput = regexp.MustCompile(`(?:^|[\s"'=;&|(]|\./)((bazel-(?:bin|out|testlogs)|out)/[^\s"';&|)]*)`)
	builds    = regexp.MustCompile(`(?i)build\b|\b(?:bazel|bazelisk|mill|millw|make|just|task|rm)(?:[\s;]|$)|\.sh\b|[$!>]`) // or may do so, or takes it away
)

// oldBuild names a command that uses what Bazel or Mill built before, when no command of the trial builds: the copy is without it.
func (b *waysBack) oldBuild(sp M) {
	runs := ""
	for _, cmd := range append(util.Maps(sp["setup"]), util.Maps(sp["verify"])...) {
		runs += util.S(cmd["run"]) + "\n"
	}
	for _, m := range oldOutput.FindAllStringSubmatch(runs, -1) {
		if at := filepath.Join(b.fixture, m[2]); !builds.MatchString(runs) && (bazelLink(at) || millOutput(at)) {
			b.found = append(b.found, StartingFile{File: m[2], Text: fmt.Sprintf("starting files: a command of the trial uses %s, which Bazel or Mill built in your folder. The workspace starts without %s, for an old build would hide what the worker changed. "+
				"If the worker does not build it, the command fails: add a [[setup]] that builds it", m[1], m[2])})
			return
		}
	}
}

// nameOf is the environment venv, one of the project, as seen from there.
func (b *waysBack) nameOf(venv string) string {
	for _, root := range [][2]string{{filepath.Clean(venv), filepath.Clean(b.typed)}, {Resolve(venv), b.fixture}} {
		if rel, err := filepath.Rel(root[1], root[0]); err == nil && inside(root[0], root[1]) {
			return rel
		}
	}
	return sameVenv(b.fixture, venv) // behind a link
}

var (
	kernelInstall = regexp.MustCompile(`\b(?:ipykernel|ipython[ \t]+kernel)[ \t]+install[^\n;&|]*`)
	usesNotebooks = regexp.MustCompile(`\b(?:jupyter|jupytext|nbconvert|nbmake|nbval|papermill|quarto)\b`)
	textName      = regexp.MustCompile(`\.(?:q?md|Rmd|py)$`)
	textNotebook  = regexp.MustCompile(`\A(?:# )?---\r?\n(?:[^\n]*\n){0,30}?(?:# )?[ \t]*(?:kernelspec|jupyter):`) // as jupytext and Quarto keep one
)

// madeKernel: the command makes that kernel in the environment that it runs.
func madeKernel(command, name string) bool {
	named := regexp.MustCompile(`(?i)--name[ \t=]+["']?` + literal(name) + `(?:["'\s)]|$)`)
	return slices.ContainsFunc(kernelInstall.FindAllString(command, -1), func(install string) bool { return strings.Contains(install, "prefix") && named.MatchString(install) })
}

type jupyterKernel struct{ name, file, env string }

// userKernels are the Jupyter kernels outside the project that name a Python environment, as a shell with these variables finds them.
func userKernels(value func(string) string) (out []jupyterKernel) {
	home := value("HOME")
	folders := append(strings.Split(value("JUPYTER_PATH"), ":"), value("JUPYTER_DATA_DIR"))
	if value("JUPYTER_DATA_DIR") == "" {
		folders = append(folders, home+"/Library/Jupyter", util.OrStr(value("XDG_DATA_HOME"), home+"/.local/share")+"/jupyter")
	}
	had := map[string]bool{}
	for _, folder := range append(folders, "/usr/local/share/jupyter", "/usr/share/jupyter") {
		entries, _ := os.ReadDir(filepath.Join(folder, "kernels"))
		for _, e := range entries {
			file := filepath.Join(folder, "kernels", e.Name(), "kernel.json")
			if env := kernelEnv(smallText(file)); filepath.IsAbs(folder) && isFile(file) && !had[e.Name()] {
				if had[e.Name()] = true; env != "" {
					out = append(out, jupyterKernel{e.Name(), file, env})
				}
			}
		}
	}
	return out
}

// programs are the programs in a folder of the PATH that lead into the starting files, and where: links (npm link, yarn link,
// a link by hand), and the scripts that pnpm writes in their place. Those of an environment are looked at with it.
func (b *waysBack) programs(bin string) (out [][2]string) {
	pnpm := isDir(filepath.Join(bin, "global")) || isDir(filepath.Join(Resolve(bin), "../global"))
	entries, _ := os.ReadDir(bin)
	for _, e := range entries {
		path, places := filepath.Join(bin, e.Name()), []string{}
		if e.Type()&os.ModeSymlink != 0 {
			places = []string{path}
		} else if pnpm {
			for _, m := range pnpmProgram.FindAllStringSubmatch(smallText(path), -1) {
				places = append(places, filepath.Join(Resolve(bin), m[1]))
			}
		}
		for _, place := range places {
			if to := Resolve(place); inside(to, b.fixture) && isFile(to) && syscall.Access(path, 1) == nil && !isVenv(filepath.Dir(filepath.Dir(to))) {
				out = append(out, [2]string{path, to[len(b.fixture)+1:]})
				break
			}
		}
	}
	return out
}

// among reports whether path is one of the starting files, also when it is a link that leads on: the workspace has a copy of it.
func (b *waysBack) among(path string) bool {
	return inside(Resolve(path), b.fixture) || inside(filepath.Join(Resolve(filepath.Dir(path)), filepath.Base(path)), b.fixture)
}

// install is one editable install: the name of the project as the installer wrote it down, and its folder.
type install struct{ name, root string }

// editableInstalls are the editable installs of an environment.
func editableInstalls(venv string) []install {
	var out []install
	for _, site := range siteFolders(venv) {
		entries, _ := os.ReadDir(site)
		for _, e := range entries {
			path := filepath.Join(site, e.Name())
			if name, old := strings.CutSuffix(e.Name(), ".egg-link"); old { // setup.py develop
				root, _, _ := strings.Cut(smallText(path), "\n")
				out = append(out, install{name, strings.TrimSpace(root)})
			} else if strings.HasSuffix(e.Name(), ".dist-info") {
				var from struct {
					URL string                  `json:"url"`
					Dir struct{ Editable bool } `json:"dir_info"`
				}
				if json.Unmarshal([]byte(smallText(filepath.Join(path, "direct_url.json"))), &from) != nil || !from.Dir.Editable {
					continue
				}
				place, err := url.Parse(from.URL)
				if name := metadataName.FindStringSubmatch(smallText(filepath.Join(path, "METADATA"))); name != nil && err == nil && place.Scheme == "file" {
					out = append(out, install{name[1], place.Path})
				}
			}
		}
	}
	return slices.DeleteFunc(out, func(i install) bool { return !filepath.IsAbs(i.root) || !isDir(i.root) })
}

// copyOf reports whether i is an install of another copy of the project (a git worktree, a copy by hand), or of a part of
// it: the project file at the same place among the starting files has the name that the installer wrote down.
func (b *waysBack) copyOf(i install) bool {
	for at, tail := Resolve(i.root), ""; ; at, tail = filepath.Dir(at), filepath.Join(filepath.Base(at), tail) {
		if slices.Contains(b.projectNames(tail), plainName(i.name)) {
			return true
		} else if at == "/" {
			return false
		}
	}
}

// projectNames are the names that the Python project in the folder rel of the starting files gives itself.
func (b *waysBack) projectNames(rel string) []string {
	if names, ok := b.called[rel]; ok {
		return names
	}
	names := []string{}
	for _, file := range []string{"pyproject.toml", "setup.cfg"} {
		table, next := "", false
		for _, line := range strings.Split(strings.TrimPrefix(smallText(filepath.Join(b.fixture, rel, file)), "\ufeff"), "\n") {
			value := ""
			if m := tableLine.FindStringSubmatch(line); m != nil {
				table, next = strings.Trim(m[1], " \t\"'"), false
			} else if m := nameLine.FindStringSubmatch(line); m != nil && ownName[strings.TrimPrefix(table+"."+m[1], ".")] {
				value = m[2]
				next = strings.TrimSpace(value) == ""
			} else if next { // setup.cfg can have it on the line below
				value, next = line, strings.TrimSpace(line) == ""
			}
			if m := nameValue.FindStringSubmatch(value); m != nil {
				names = append(names, plainName(m[1]))
			}
		}
	}
	text := smallText(filepath.Join(b.fixture, rel, "setup.py"))
	asked := map[string]bool{"": true}
	for _, m := range nameArgument.FindAllStringSubmatch(text, -1) {
		if m[1] != "" { // Extension(name=...) names another thing
			continue
		}
		names = append(names, plainName(m[2]))
		if !asked[m[3]] {
			asked[m[3]] = true
			for _, set := range regexp.MustCompile(`(?m)^[ \t]*`+m[3]+`\b[^=\n]*=[ \t]*\(?[ \t\r\n]*[ur]?["']([\w.-]+)`).FindAllStringSubmatch(text, -1) {
				names = append(names, plainName(set[1]))
			}
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool { return name == "" })
	if b.called == nil {
		b.called = map[string][]string{}
	}
	b.called[rel] = names
	return names
}

// plainName is the name of a Python project as installers compare it.
func plainName(name string) string {
	return strings.ToLower(nameParts.ReplaceAllString(name, "-"))
}

// pythonsOf are the folders that a program in bin can have its Python packages in: the one above bin, those above the
// programs that links in bin lead to (pipx, uv tool), and behind pyenv's, asdf's and mise's shims each version.
func pythonsOf(bin string) []string {
	bin = filepath.Clean(bin)
	out := []string{filepath.Dir(bin)}
	if isVenv(out[0]) {
		return out
	}
	entries, _ := os.ReadDir(bin)
	for _, e := range entries {
		if link := linkTarget(filepath.Join(bin, e.Name())); link != "" {
			out = append(out, filepath.Dir(filepath.Dir(link)), filepath.Dir(filepath.Dir(Resolve(link))))
		}
	}
	out = append(out, filepath.Dir(Resolve(bin)))
	if filepath.Base(bin) == "shims" {
		for _, folder := range []string{"versions", "installs/python"} {
			versions, _ := os.ReadDir(filepath.Join(out[0], folder))
			for _, v := range versions {
				out = append(out, filepath.Join(out[0], folder, v.Name()))
			}
		}
	}
	return out
}

// userPythons are the folders where pip installs for the user (`pip install --user`) that this Python looks in.
func userPythons(home, python string) []string {
	if file := filepath.Join(filepath.Dir(filepath.Dir(python)), "pyvenv.cfg"); isFile(file) { // only with --system-site-packages: as the Python that it was made with
		cfg := smallText(file)
		base := cfgHome.FindStringSubmatch(cfg)
		if base == nil || !cfgSystem.MatchString(cfg) {
			return nil
		}
		python = filepath.Join(base[1], filepath.Base(python))
	}
	local, mac := filepath.Join(home, ".local"), filepath.Join(home, "Library/Python")
	if m := pythonVersion.FindStringSubmatch(filepath.Base(Resolve(python))); m != nil {
		out := []string{filepath.Join(mac, m[1])}
		if isDir(filepath.Join(local, "lib/python"+m[1])) {
			out = append(out, local)
		}
		return out
	}
	out := []string{local}
	versions, _ := os.ReadDir(mac)
	for _, v := range versions {
		out = append(out, filepath.Join(mac, v.Name()))
	}
	return out
}

// namedPythons are the folders above each program in a folder bin that a command names by a full path, or as seen from the
// home folder, and above what a link there leads to; environments that it names; and each such program that is a Python.
func namedPythons(command string) (out, pythons []string) {
	command = homeFolder.ReplaceAllString(command, "${1}"+strings.ReplaceAll(os.Getenv("HOME"), "$", "$$")+"/")
	for _, program := range binProgram.FindAllStringSubmatchIndex(command, -1) {
		line := command[max(strings.LastIndex(command[:program[0]], "\n")+1, program[0]-4096):program[0]] // no path is longer
		starts := binStart.FindAllStringSubmatchIndex(line, -1)
		for _, start := range starts[max(len(starts)-8, 0):] { // a name can hold a blank, so each of the last is tried
			venv := unquoted.Replace(line[start[2]:])
			if !isDir(venv + "/bin") {
				continue
			}
			out = append(out, venv)
			link := venv + "/bin/" + command[max(program[2], 0):max(program[3], 0)]
			if strings.HasPrefix(filepath.Base(link), "python") {
				pythons = append(pythons, link)
			}
			if !isVenv(venv) && linkTarget(link) != "" {
				out = append(out, filepath.Dir(filepath.Dir(linkTarget(link))), filepath.Dir(filepath.Dir(Resolve(link))))
			}
		}
	}
	for _, word := range fullWord.FindAllStringSubmatch(command, -1) { // cd /x/env && bin/pytest; V=/x/env
		if isVenv(word[1]) {
			out = append(out, word[1])
		}
	}
	return out, pythons
}

// withValues is text with each variable as its value: one that the text sets, else what get says; fixed: what the command
// that runs this file sets. A text that sets one more than once (for another system, for another target) comes once
// with the first values, once with the second, up to the fourth. Then the first values that the text sets itself.
func withValues(text string, makefile bool, get func(string) string, fixed map[string]string) (string, map[string]string) {
	var set map[string]string
	room := 1 << 20 // a value can hold others many times over
	fill := func(text string) string {
		return varUse.ReplaceAllStringFunc(text, func(use string) string {
			m := varUse.FindStringSubmatch(use)
			name := m[1] + m[2] + m[4]
			value := cmp.Or(fixed[name], set[name], get(name), m[3])
			if room -= len(value); value == "" || room < 0 || strings.Contains(value, use) {
				return use
			}
			return value
		})
	}
	text = strings.ReplaceAll(text, "\\\n", " ")
	pass := func(n int) (filled string, more bool) { // with the value n of each name, or its last
		set = map[string]string{}
		times := map[string]int{}
		for _, line := range strings.Split(text, "\n") {
			found := varSet.FindAllStringSubmatch(line, -1)
			if m := makeSet.FindStringSubmatch(line); makefile && m != nil { // the whole line, with its blanks
				found = [][]string{m}
			}
			for _, m := range found {
				had := times[m[1]]
				if m[3] == "" || otherVars[m[1]] || strings.Contains(m[2], "?") && (had > 0 || get(m[1]) != "") { // V ?= x
					continue
				}
				times[m[1]]++
				if had <= n {
					set[m[1]] = fill(fill(unquoted.Replace(m[3])))
				}
				more = more || had > n
			}
		}
		filled = varSet.ReplaceAllStringFunc(text, func(all string) string { // a path that a variable gets counts where it is used
			m := varSet.FindStringSubmatch(all)
			if value := unquoted.Replace(m[3]); otherVars[m[1]] || value == "" || !strings.ContainsAny(value[:1], "/~$") || strings.Contains(value, " ") { // out=$(conda run ...)
				return all
			}
			return "\n"
		})
		return homeFolder.ReplaceAllString(fill(fill(fill(filled))), "${1}"+strings.ReplaceAll(os.Getenv("HOME"), "$", "$$")+"/"), more
	}
	with, more := pass(0)
	first := set
	for n := 1; more && n < 4; n++ {
		var next string
		next, more = pass(n)
		with += "\n" + next
	}
	return with, first
}

// UsesRunToken: a command of the trial, or a file that it runs in this workspace, names $AJX_RUN_TOKEN.
// A path counts whatever variable, folder or program stands before it. shortcut: what that file runs in turn is not read,
// nor a program without its path, nor a path that the command puts together itself (a loop, a $(...)).
func UsesRunToken(sp M, command, workspace string) bool {
	const name = "AJX_RUN_TOKEN"
	if strings.Contains(command, name) {
		return true
	} else if OnlyLooks.MatchString(command) {
		return false // it runs none of the files that it names
	}
	trial := util.S(sp["path"])
	dir := filepath.Dir(trial)
	seen := map[string]bool{trial: true}
	names := func(file string) bool {
		file = filepath.Clean(file)
		had := seen[file]
		seen[file] = true
		return !had && filepath.IsAbs(file) && strings.Contains(smallText(file), name)
	}
	in := func(text string) bool { // each path in it, as seen from each folder in it
		words, folders := pathWord.FindAllString(text, -1), []string{dir, workspace}
		for _, word := range words { // cd tools && ...
			places := []string{word}
			for _, folder := range folders {
				places = append(places, filepath.Join(folder, word))
			}
			for _, place := range places {
				if len(folders) < 64 && filepath.IsAbs(place) && place != "/" && isDir(place) && !slices.Contains(folders, place) {
					folders = append(folders, place)
				}
			}
		}
		return slices.ContainsFunc(words, func(word string) bool {
			return names(word) || slices.ContainsFunc(folders, func(folder string) bool { return names(filepath.Join(folder, word)) })
		})
	}
	if in(variableOrQuote.ReplaceAllString(command, "")) {
		return true
	}
	texts := map[string]bool{}
	for _, cell := range append(util.Maps(sp["cells"]), nil) { // each cell can have other variables
		text, _ := withValues(homeAlone.ReplaceAllString(command, "${1}$$HOME${2}"), false, func(name string) string {
			if name == "AJX_TRIAL_DIR" {
				return dir
			} else if otherVars[name] {
				return ""
			}
			return cmp.Or(util.S(util.Get(cell, "env", name)), util.S(util.Get(sp, "env", name)), os.Getenv(name))
		}, nil)
		if texts[text] {
			continue
		}
		texts[text] = true
		if strings.Contains(text, name) || in(unquoted.Replace(text)) || slices.ContainsFunc(filesRun(workspace, text), names) {
			return true
		}
	}
	return false
}

const look = "\\s*(?:true|(?:test|\\[|command -v|cd) (?:[^;&|<`(\\\\\\n]|>&)*)\\s*"

// OnlyLooks: commands that start no program and no file of the trial.
var OnlyLooks = regexp.MustCompile("^" + look + "(?:&&" + look + ")*$")

var variableOrQuote, pathWord, homeAlone = regexp.MustCompile(`["']|\$\{?\w+\}?`), regexp.MustCompile(`[\w./@%+-]+`), regexp.MustCompile(`(^|\s)~(\s|[;&|)]|$)`)

// filesRun are the files that a command runs, one step down: the makefile of make, what a shell or Python is given, and
// programs named by their path.
func filesRun(root, command string) []string {
	var out, words []string
	var split func(text string)
	split = func(text string) {
		for _, word := range commandWord.FindAllString(text, -1) {
			words = append(words, unquoted.Replace(word))
			if strings.ContainsAny(word[:1], `"'`) && strings.Contains(word, " ") { // bash -c 'make test'
				split(unquoted.Replace(word))
			}
		}
	}
	split(command)
	here := root
	at := func(path string) string {
		if filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
		return filepath.Join(here, path)
	}
	for i, word := range words {
		rest := words[i+1:]
		if end := slices.IndexFunc(rest, func(w string) bool { return w != "" && strings.Contains(";&|()\n", w[:1]) }); end >= 0 {
			rest = rest[:end]
		}
		switch name := word[strings.LastIndex(word, "/")+1:]; {
		case word == ")":
			here = root
		case (word == "cd" || word == "pushd") && len(rest) > 0:
			here = at(rest[0])
		case name == "make" || name == "gmake":
			before, files := here, []string{"GNUmakefile", "Makefile", "makefile"} // a Mac finds the last under both names
			for _, m := range makeOption.FindAllStringSubmatch(strings.Join(rest, "\n"), -1) {
				if strings.HasSuffix(m[1], "file") || m[1] == "-f" {
					files = []string{m[2]}
				} else {
					here = at(m[2])
				}
			}
			if i := slices.IndexFunc(files, func(file string) bool { return isFile(at(file)) }); i >= 0 {
				out = append(out, at(files[i]))
			}
			here = before
		case runsFile.MatchString(name):
			for _, file := range rest {
				if flag := strings.HasPrefix(file, "-"); flag && strings.ContainsAny(file[len(file)-1:], "cm") {
					break // a text or a module, not a file
				} else if !flag && isFile(at(file)) {
					out = append(out, at(file))
					break
				}
			}
		case strings.Contains(word, "/"):
			if st, err := os.Stat(at(word)); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
				out = append(out, at(word))
			}
		}
	}
	return out
}

// knownPlaces are the folders where people and their tools keep Python environments: conda, virtualenvwrapper, pyenv, mise, asdf,
// and folders of the usual names in the home folder and beside the project. Not every one is an environment. poetry, pipenv
// and hatch make another environment for each project folder, so a workspace does not get the person's: theirs are not here.
func knownPlaces(project string, value func(string) string) (out []string) {
	under := func(dir string) (out []string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			out = append(out, filepath.Join(dir, e.Name()))
		}
		return out
	}
	above := func(path string) string { return filepath.Dir(filepath.Dir(filepath.Clean(path))) }
	home, programs, roots := value("HOME"), []string{value("CONDA_EXE"), value("MAMBA_EXE")}, []string{} // roots can have more environments in envs
	for _, venv := range strings.Split(smallText(home+"/.conda/environments.txt"), "\n") {
		venv = filepath.Clean(strings.Trim(venv, " \t\r"))
		roots = append(roots, venv, above(venv))
	}
	for _, bin := range strings.Split(value("PATH"), ":") {
		programs = append(programs, bin+"/conda", bin+"/mamba", bin+"/micromamba")
	}
	for _, program := range programs {
		if isFile(program) {
			roots = append(roots, above(program), above(Resolve(program)))
		}
	}
	for _, versions := range []string{cmp.Or(value("PYENV_ROOT"), home+"/.pyenv") + "/versions", home + "/.local/share/mise/installs/python", home + "/.asdf/installs/python"} {
		roots = append(roots, under(versions)...)
	}
	for _, root := range util.Uniq(roots) {
		out = append(append(out, root), under(root+"/envs")...)
	}
	for _, dir := range []string{home, filepath.Dir(project)} {
		for _, name := range []string{"env", "envs", "venv", "venvs", ".venv", ".venvs", "virtualenvs", ".virtualenvs"} {
			out = append(append(out, filepath.Join("/", dir, name)), under(filepath.Join("/", dir, name))...)
		}
	}
	return slices.DeleteFunc(append(out, under(value("WORKON_HOME"))...), func(venv string) bool { return !filepath.IsAbs(venv) })
}

// otherVars are not looked up: ajx looks at some by itself, and some are another folder in the workspace.
var otherVars = map[string]bool{"PATH": true, "VIRTUAL_ENV": true, "CONDA_PREFIX": true, "CONDA_DEFAULT_ENV": true, "UV_PROJECT_ENVIRONMENT": true, "PWD": true, "OLDPWD": true}

var (
	homeFolder    = regexp.MustCompile(`(^|[^\w./-])(?:~|\$HOME|\$\{HOME\})"?/`)
	binProgram    = regexp.MustCompile(`/bin(?:["']?/([\w.+-]*)|[^\w.-]|$)`)
	binStart      = regexp.MustCompile(`(?:^|[^\w./-])(/)`)
	fullWord      = regexp.MustCompile(`(?:^|[^\w./-])(/[^\s"'` + "`" + `;:&|()<>$]+)`)
	varUse        = regexp.MustCompile(`\$?\$(?:([A-Za-z_]\w*)|\{(\w+)(?::?-([^{}]*))?\}|\((\w+)\))`)
	varSet        = regexp.MustCompile(`(?m)(?:^|[\s;&("'])([A-Za-z_]\w*)[ \t]*([?:]*)=[ \t]*((?:"[^"\n]*"|'[^'\n]*')?(?:\$\([^()\n]*\)|` + "`[^`\n]*`" + `|\$\{[^{}\n]*\}|\\.|[^\s"'\\;&|()#])*)`)
	lineComment   = regexp.MustCompile(`(?m)^[ \t]*#(?:[^!\n].*)?$|[ \t]#[# \t].*$|\$\((?:info|warning|error)[ \t][^)\n]*\)|(^|[;&|{]|\b(?:then|else|do)[ \t])[ \t@2-]*(?:echo|printf|e?grep)[ \t]+(?:"[^"\n]*"|'[^'\n]*'|[^\n;&|"'])*`)
	makeSet       = regexp.MustCompile(`^ *(?:(?:export|override)[ \t]+)?([A-Za-z_]\w*)[ \t]*([?:]*)=[ \t]*(.*)$`)
	makeName      = regexp.MustCompile(`(?i)(?:makefile|\.mk|\.make)$`)
	commandWord   = regexp.MustCompile(`(?:"[^"\n]*"|'[^'\n]*')(?:\\.|[^\s"'\\;&|()<>` + "`" + `])*|(?:\\.|[^\s"'\\;&|()<>` + "`" + `])+|[;&|()\n]`)
	runsFile      = regexp.MustCompile(`^(?:\.|source|(?:ba|da|k|z)?sh|python[\d.]*)$`)
	makeOption    = regexp.MustCompile(`(?m)^(-[a-eg-zBRS]*C|-f|--directory|--file|--makefile)[=\n]*(.+)$`)
	unquoted      = strings.NewReplacer(`\`, "", `"`, "", "'", "")
	metadataName  = regexp.MustCompile(`(?m)^Name:[ \t]*([\w.-]+)`)
	nameParts     = regexp.MustCompile(`[-_.]+`)
	tableLine     = regexp.MustCompile(`^[ \t]*\[+([^\],]*)\]+[ \t\r]*(?:#.*)?$`)
	nameLine      = regexp.MustCompile(`^[ \t]*["']?([\w.-]*(?:name|module))["']?[ \t]*[=:](.*)`)
	nameValue     = regexp.MustCompile(`^[ \t]*["']?([\w.-]+)["']?[ \t\r]*(?:[#;].*)?$`)
	nameArgument  = regexp.MustCompile(`(\b\w*Extension[ \t\r\n]*\([ \t\r\n]*)?(?:\bname[ \t\r\n]*=|["']name["'][ \t\r\n]*:)[ \t\r\n]*(?:\(?[ \t\r\n]*[ur]?["']([\w.-]+)|([A-Za-z_]\w*))`)
	ownName       = map[string]bool{"project.name": true, "tool.poetry.name": true, "tool.flit.metadata.module": true, "tool.flit.metadata.dist-name": true, "metadata.name": true}
	cfgHome       = regexp.MustCompile(`(?m)^home[ \t]*=[ \t]*(/.*?)[ \t\r]*$`)
	cfgSystem     = regexp.MustCompile(`(?mi)^include-system-site-packages[ \t]*=[ \t]*true`)
	pythonVersion = regexp.MustCompile(`^python(\d+\.\d+)$`)
)

// imported is what Python imports from path: a folder, a file .py or .so, or the module that a finder of setuptools names
// without its ending. "" for nothing.
func imported(path string) string {
	st, err := os.Stat(path)
	if err == nil && (st.IsDir() || strings.HasSuffix(path, ".py") || strings.HasSuffix(path, ".so")) {
		return path
	}
	if isFile(path + ".py") {
		return path + ".py"
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if end, ok := strings.CutPrefix(e.Name(), filepath.Base(path)+"."); ok && (end == "pyc" || end == "so" || strings.HasSuffix(end, ".so")) {
			return filepath.Join(filepath.Dir(path), e.Name())
		}
	}
	return ""
}

// editablePlaces are the places outside it that a Python environment imports from, as they are written there.
func editablePlaces(venv string) []string {
	var out []string
	add := func(path string) {
		if filepath.IsAbs(path) && path != "/" && !util.Contains(out, path) && imported(path) != "" {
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

// add: cures: the commands that may settle it; nil: none may start.
func (b *waysBack) add(file string, cures *regexp.Regexp, why, cure string) {
	f := StartingFile{File: file, Stops: true, Early: cures == nil}
	if b.copied {
		f.Text = file + " in the workspace " + why + ". " + cure
		b.found = append(b.found, f)
		return
	}
	then := "ajx starts no worker with it"
	if f.Early && b.setup != "" {
		then = "ajx starts no worker with it, and no [[setup]], which could write there"
	} else if b.setup != "" {
		then = "ajx looks again after [[setup]], and stops before the worker starts if it still leads there"
	}
	f.Cured = !f.Early && cures.MatchString(b.setup)
	f.Text = "starting files: " + file + " " + why + ". " + then + ". " + cure
	b.found = append(b.found, f)
}

// literal is a pattern for just s, also when that is not UTF-8.
func literal(s string) string { return regexp.QuoteMeta(string([]rune(s))) }

func tomlText(s string) string {
	data, _ := json.Marshal(s)
	return strings.NewReplacer(`\u0026`, "&", `\u003c`, "<", `\u003e`, ">").Replace(string(data))
}
