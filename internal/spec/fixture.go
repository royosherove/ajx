package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/royosherove/ajx/internal/util"
)

// The fixture copy. task.fixture_dir is copied into every fresh workspace, and
// a trial may live inside its own fixture (`ajx init trials/x --fixture .`).
// The folders ajx itself writes are then inside the fixture too, and a copy
// that took them along would hold every earlier attempt, grow with each run
// and show one attempt the reports of another. So the copy leaves ajx's own
// folders out, and refuses the two layouts that cannot be copied at all: a
// fixture that is one of ajx's folders, and a link that leads back to a folder
// that holds it.
//
// ajx's own folders are: this trial's output folder, workspace root and temp
// folder; the ajx-reports folder beside trial.toml; any folder named
// .ajx-console (a console's state, with its page key) or .ajx-workspaces (the
// workspaces of a console demo); and any output folder
// of a trial that is itself inside the fixture (another trial of the same
// repo, an earlier `ajx ci --output`), known by its matrix-plan.json. After `mv` or
// `cp -a` of the project the path in a plan is an old one, and `git clean` takes the
// plan alone: so an attempt's folder and each report file are ajx's too, wherever they
// lie, known by what is in them. Nothing else around them is. Folders
// named __pycache__ are left out too: Python rebuilds them, and it writes them
// beside a trial's plugins and checks while a run is going. Only what git tracks
// in them is brought afterwards (trackedCaches), and does not count in the plan id.
//
// One of these folders can be the person's: reports/ with their template.html was there before the trial. What
// git tracks in it and ajx did not write is copied (broughtFrom); LeftOutNotes names the rest of their files.
//
// The plan id (console.PlanInfo) covers what is copied, by this same rule.

// inside reports whether path is dir or below it. Both are resolved paths.
func inside(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// ownFolders are the folders ajx writes for this trial, resolved: the output
// folder, the default report folder and the console's state folder beside the
// trial file, the workspace root and the temp folder.
func ownFolders(sp M) (output, reports, console, workspaces, temp string) {
	output = Resolve(util.S(util.Get(sp, "trial", "output_dir")))
	base := filepath.Dir(util.S(sp["path"]))
	reports, console = Resolve(filepath.Join(base, "ajx-reports")), Resolve(filepath.Join(base, ".ajx-console"))
	workspaces = Resolve(util.S(util.Get(sp, "trial", "workspace_root")))
	return output, reports, console, workspaces, Resolve(os.TempDir())
}

// consoleState is the name of a console's state folder (console.StateDirName).
const consoleState = ".ajx-console"

// demoWorkspaces is the name of a console demo's workspace root (console.CopyDemo).
const demoWorkspaces = ".ajx-workspaces"

// pythonCache is the name of the folders Python keeps compiled files in.
const pythonCache = "__pycache__"

// outputOfTrialIn reports whether dir is the output folder of a trial whose
// trial.toml is inside the fixture: ajx's own reports, not the person's files.
// An output folder kept as data (its trial is elsewhere) is the person's.
func outputOfTrialIn(dir, fixture string) bool {
	path := filepath.Join(dir, "matrix-plan.json")
	// ajx writes a small regular file; a pipe or a huge file of that name is not one of its plans.
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() > maxPlanBytes {
		return false
	}
	plan, err := util.ReadJSON(path, nil)
	if err != nil {
		return false
	}
	trial := util.S(util.Get(util.Map(plan), "trial_file"))
	return filepath.IsAbs(trial) && (inside(Resolve(trial), fixture) || stillWritten(dir, fixture)) // ajx records the full path
}

// stillWritten: the project has another name than the plan in dir says, but dir and the trial lie in it where they lay; or the trial,
// seen from dir where it was, writes to dir.
func stillWritten(dir, fixture string) bool {
	plan := util.ReadMap(dir + "/matrix-plan.json")
	made, trial := util.S(plan["output_dir"]), util.S(plan["trial_file"])
	if before, same := strings.CutSuffix(made, strings.TrimPrefix(dir, fixture)); same && made != dir && inside(trial, before) && isFile(fixture+trial[len(before):]) {
		return true
	}
	way, err := filepath.Rel(made, trial)
	settings := M{}
	_, _ = util.DecodeTOMLFile(filepath.Join(dir, way), &settings)
	out := util.S(util.Get(settings, "trial", "output_dir"))
	return err == nil && made != "" && out != "" && Resolve(filepath.Join(dir, way, "..", out)) == dir
}

// isAttempt: dir is the folder of an attempt, wherever it lies. The state.json of another tool is none.
func isAttempt(dir string) bool {
	return isFile(dir+"/execute.raw.jsonl") || strings.Contains(smallText(dir+"/state.json"), `"stages"`) && len(util.MapOr(attemptIn(dir)["stages"])) > 0
}

// ajxMarks is what ajx writes in its files, v1.2.3 too; "": no person has a file of that name. A run.json or a report.html can be the person's.
var ajxMarks = map[string]string{"run.json": `"journey_provenance"`, "verify.json": `"checks_with_auth_errors"`, "environment.json": `"caller_env_names"`, "asks.json": `"extraction_status"`,
	"measurements.json": `"phase_measurements"`, "report.html": ": product asks</title>", "pretty-journey.html": ": agent journey</title>", "journey.html": ": agent journey</title>",
	"asks.md": "Task outcome declared by the agent", "digest.md": "generated by ajx", "digest.narrator.md": "generated by ajx", "journey.md": "<!-- provenance: ", "events.jsonl": `"input_raw"`,
	"matrix-plan.json": `"task_prompt_sha256"`, "matrix.json": `"configuration_note"`, "matrix.md": "\n\nTask prompt sha256 `", "index.html": "<small>Agent Journey Experience</small>", "clusters.json": `"timed_out"`,
	"telemetry.execute.json": "", "telemetry.narrate.json": "", "narrate.raw.jsonl": "", "reconstruct.raw.jsonl": "", "extract.raw.jsonl": "", "synthesize.raw.jsonl": "", "execute.stderr.txt": "", "synthesize.stderr.txt": "",
	"ci-summary.md": "## AJX: ", "ci-result.json": `"name": "ajx"`, "junit.xml": `name="ajx.`, "ci-doctor.txt": " (ajx ", "input-files.json": `"ajx_files"`, ".lock": `"started"`}

var asideName = regexp.MustCompile(`\.earlier(?:-\d+)?\.`) // util.WritePage

// ajxFile: git and tools write a file with other blanks and line ends.
func ajxFile(path string) bool {
	mark, known := ajxMarks[asideName.ReplaceAllString(filepath.Base(path), ".")]
	if !known || !isFile(path) {
		return false
	}
	text, words := smallText(path), append(strings.Fields(mark), "")
	longest := slices.MaxFunc(words, func(a, b string) int { return len(a) - len(b) }) // most files of a person do not have even that
	return strings.Contains(text, longest) && strings.Contains(strings.Join(strings.Fields(text), ""), strings.Join(words, ""))
}

// attemptName are the names in the folder of an attempt beside ownFiles and noNote.
var attemptName = regexp.MustCompile(`^(?:workspace(?:\.previous-\d+)?|harness-config|agent-home|host-environment|environment-docker-.*|.*\.reporter|.*\.process\.json|.*\.earlier(?:-\d+)?\.(?:html|md|txt))$`)

// ajxMade: path is a report file of ajx, what ajx made in the folder of an attempt, or such a folder with nothing else in it. A person can
// keep files of their own beside all of these.
func ajxMade(path string) bool {
	if isAttempt(path) {
		entries, err := os.ReadDir(path)
		return err == nil && !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return isAttempt(path+"/"+e.Name()) || !ajxMade(path+"/"+e.Name()) })
	}
	dir, name := filepath.Split(path)
	if name == ".gitignore" { // the first file in a new output folder: another trial can have made no more so far
		return util.IgnoreMarked(dir)
	}
	return ajxFile(path) || (slices.Contains(ownFiles, name) || noNote.MatchString(name) || attemptName.MatchString(name)) && isAttempt(filepath.Clean(dir))
}

const maxPlanBytes = 16 << 20

// ownAbove reports whether a link's target is inside a console's state folder,
// a demo's workspaces or inside the output folder of a trial in the fixture. The walk itself never
// enters those; only a link can lead into the middle of one. The folders that
// hold the fixture do not count: a fixture inside such a folder is the
// person's choice. Nor does what is brought from such a folder.
func ownAbove(real, fixture string, brought func(root, real string) bool, part func(real string) bool) bool {
	for dir := filepath.Dir(real); dir != filepath.Dir(dir) && !inside(fixture, dir); dir = filepath.Dir(dir) {
		if name := filepath.Base(dir); name == consoleState || name == demoWorkspaces || outputOfTrialIn(dir, fixture) && !brought(dir, real) || ajxMade(dir) && part(dir) {
			return true
		}
	}
	return false
}

// FixtureProblem names the setting to change when task.fixture_dir is itself
// the trial's output folder or workspace root; "" when the trial has no such
// fault. It reads no folder and depends on the trial file alone, so every
// command can ask.
func FixtureProblem(sp M) string {
	return fixtureProblem(sp, false)
}

// FixtureCopyProblem is FixtureProblem for a command that copies the fixture:
// the temp folder of this process counts too.
func FixtureCopyProblem(sp M) string {
	return fixtureProblem(sp, true)
}

func fixtureProblem(sp M, copying bool) string {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return ""
	}
	fixture = Resolve(fixture)
	output, _, _, workspaces, temp := ownFolders(sp)
	if !copying {
		temp = ""
	}
	switch fixture {
	case output:
		return "task.fixture_dir and trial.output_dir are the same folder (" + fixture + "): reports would be written " +
			"into the files every workspace starts from; set trial.output_dir to another folder"
	case workspaces:
		return "task.fixture_dir and trial.workspace_root are the same folder (" + fixture + "): workspaces would be " +
			"made inside the files they are copied from; set trial.workspace_root to another folder"
	case temp:
		return "task.fixture_dir is the temp folder (" + fixture + "): ajx keeps its own temporary files there; " +
			"set TMPDIR to another folder, or task.fixture_dir to a folder inside it"
	}
	return ""
}

// fixtureRule is the one rule for what a copy of the resolved fixture leaves
// out: ajx's own folders when they are inside the fixture or a link in it
// leads to them or into them, Python's caches, Nx's record of the daemon that
// runs for the person (nx in the copy would ask that one, and `nx reset` end
// it), what Mill builds (its notes name the person's folder in full, and a build in the copy would
// remove the classes there), Gradle's configuration cache (gradleCache), the links that Bazel makes, and dst, the copy's own target.
// leftOut takes the resolved path of a folder or of a link's target; leaveOut
// takes a folder, a link or a file as the copy meets it. shared are the folders
// that ajx writes to, as they were met, with what is brought from each.
func fixtureRule(sp M, fixture, dst string) (leftOut func(real string, link bool) bool, leaveOut func(path string) bool, shared map[string]map[string]bool) {
	output, reports, console, workspaces, temp := ownFolders(sp)
	var own, outside []string
	for _, dir := range []string{output, reports, console} {
		// A fixture inside one of these (an archived workspace used as the next
		// starting point) is the person's choice and is copied whole.
		if !inside(fixture, dir) {
			own = append(own, dir)
		}
	}
	for _, dir := range []string{workspaces, temp} {
		// Shared folders: left out whole only where the fixture holds them. A
		// link to one of them is left out; a link to the person's folder in
		// one of them (/tmp/data) is followed.
		if inside(dir, fixture) {
			own = append(own, dir)
		} else {
			outside = append(outside, dir)
		}
	}
	if dst != "" {
		own = append(own, Resolve(dst))
	}
	if copies := KeptHome(); copies != "" && !inside(fixture, copies) { // what ajx keeps of the person's files
		own = append(own, copies)
	}
	shared = map[string]map[string]bool{}
	first := sync.OnceValue(func() map[string]bool { return startedWith(sp) })
	brought := func(root, real string) bool {
		if _, met := shared[root]; !met {
			shared[root] = broughtFrom(sp, root, first)
		}
		return shared[root][real]
	}
	runs := KeptFor(output).linkedRuns()
	around := func(real string) (known, brought bool) { // by one of these folders
		for dir := real; len(shared) > 0; dir = filepath.Dir(dir) {
			if files, met := shared[dir]; met {
				if known = true; !files[real] {
					return true, false
				}
			}
			if dir == fixture || dir == filepath.Dir(dir) {
				break
			}
		}
		return known, known
	}
	attempts := map[string]map[string]bool{} // what git tracks below a folder with attempts or their files
	part := func(real string) bool {         // an attempt, or a file of one, that lies where no trial writes: in when git tracks it
		if known, in := around(real); known {
			return !in
		}
		top, files := filepath.Dir(real), map[string]bool{}
		if up := filepath.Dir(top); inside(up, fixture) && !lexistsThere(top+"/.git") { // one question to git for all attempts beside each other
			top = up
		}
		if inside(top, fixture) && attempts[top] == nil {
			attempts[top] = inGitBelow(top)
		}
		if attempts[top][real] && isDir(real) {
			for path := range attempts[top] {
				if inside(path, real) {
					files[path] = true
				}
			}
		} else if attempts[top][real] {
			files[real] = true
		}
		shared[real] = files
		return !files[real]
	}
	// The task is about these reports: the trial lies elsewhere and names the folder that holds them and nothing else.
	chosen := !inside(Resolve(util.S(sp["path"])), fixture) && slices.ContainsFunc([]string{"matrix-plan.json", "state.json", "report.html", "*/report.html", "runs/*/state.json"}, func(name string) bool { return slices.ContainsFunc(util.GlobIn(fixture, name), ajxMade) }) &&
		len(notByAjx(sp, fixture)) == 0
	inOwn := func(real string) bool {
		if name, in := strings.CutPrefix(real, runs+"/"); runs != "" && in {
			if attempt, _, _ := strings.Cut(name, "/"); attemptIn(runs+"/"+attempt) != nil {
				return true
			}
		}
		for _, dir := range own {
			if inside(real, dir) && !((dir == output || dir == reports || dir == workspaces) && brought(dir, real)) {
				return true
			}
		}
		known, in := around(real) // of another trial
		return known && !in
	}
	leftOut = func(real string, link bool) bool {
		if inOwn(real) || slices.Contains(outside, real) || link && ownAbove(real, fixture, brought, part) {
			return true
		}
		name := filepath.Base(real)
		return name == consoleState || name == demoWorkspaces || name == pythonCache ||
			name == "d" && isFile(filepath.Join(real, "server-process.json")) || millOutput(real) || gradleCache(real) && !tracked(real) || outputOfTrialIn(real, fixture) && !brought(real, real) ||
			!chosen && ajxMade(real) && part(real)
	}
	dir, realDir := "", "" // of the last path: a folder is asked about file by file
	return leftOut, func(path string) bool {
		if at := filepath.Dir(path); at != dir {
			dir, realDir = at, Resolve(at)
		}
		st, err := os.Lstat(path)
		if inOwn(filepath.Join(realDir, filepath.Base(path))) {
			return true
		} else if err == nil && st.Mode().IsRegular() {
			real := filepath.Join(realDir, filepath.Base(path))
			return !chosen && ajxMade(real) && part(real)
		}
		if bazelLink(path) || linkedCache(path) || special(path) != "" {
			return true
		}
		real, err := filepath.EvalSymlinks(path)
		return err == nil && leftOut(real, st != nil && st.Mode()&os.ModeSymlink != 0)
	}, shared
}

// startedWith are the files that the attempts of this trial started from, and the folders on the way to them, as input-files.json
// has them. Empty: there is no attempt, or that is not known.
func startedWith(sp M) map[string]bool {
	first := map[string]bool{}
	output, _, _, _, _ := ownFolders(sp)
	if len(util.GlobIn(output, "runs/*/state.json")) == 0 {
		return first
	}
	at := map[string]string{"fixture": inputKey(Resolve(util.S(util.Get(sp, "task", "fixture_dir")))), "trial": inputKey(Resolve(filepath.Dir(util.S(sp["path"]))))}
	startedMu.Lock()
	defer startedMu.Unlock()
	asked := ""
	if st, err := os.Stat(output + "/" + InputsFile); err == nil { // else a copy of it is read
		if asked = fmt.Sprint(output, at, st.Size(), st.ModTime()); asked == startedAsked {
			return startedFiles
		}
	}
	for label, names := range util.MapOr(readInputs(output)["files"]) {
		for name := range util.MapOr(names) {
			for path := at[label] + "/" + name; !first[path]; path = filepath.Dir(path) { // a link to a folder is known by what is in it
				first[path] = true
			}
		}
	}
	startedAsked, startedFiles = asked, first
	return first
}

var (
	startedMu    sync.Mutex
	startedAsked string // one command asks again and again, and the record of a big project takes a while to read
	startedFiles map[string]bool
)

// broughtFrom is what the copy takes from root, a folder that ajx writes to: each file that git tracks and ajx did not
// write, and the folders on the way to it. An untracked file can be what ajx printed, so none comes by itself, but for one
// that the attempts of this trial have (startedWith): root was no folder of ajx then, or git tracked it. What git tracks and they have comes also
// when it looks as if ajx wrote it. What came
// after the first attempt is mostly about the attempts (a note, a saved log), and the next one would start from other files:
// no. Whole reports that the person moved and committed are files of the project now, and git would call them deleted. The
// default folder was ajx's from the start.
func broughtFrom(sp M, root string, startedWith func() map[string]bool) map[string]bool {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" || !inside(root, Resolve(fixture)) || defaultFolder(sp, root) { // else no workspace has it, and the trial folder is as before
		return nil
	}
	files, moved, first := map[string]bool{}, movedReports(sp, root), startedWith()
	theirs, empty := notByAjxAt(sp, root)
	if !moved && len(theirs) == 0 && !first[inputKey(root)] { // the usual output folder
		return nil
	}
	said, _ := askGit("/", soon(), "", "-C", root, "ls-files", "-z")
	output, _, _, _, _ := ownFolders(sp)
	names := strings.Split(strings.TrimSuffix(said, "\x00"), "\x00")
	trial := Resolve(filepath.Dir(util.S(sp["path"])))
	had := func(name string) bool { // the record lists the trial folder for the checks: when root holds that folder, no workspace had it
		return first[inputKey(root+"/"+name)] && !(inside(trial, root) && inside(root+"/"+name, trial))
	}
	for _, name := range names {
		theirs[name] = theirs[name] || had(name)
	}
	for name := range theirs {
		if had(name) {
			names = append(names, name)
		}
	}
	part := "fixture"
	if inside(root, trial) {
		part = "trial"
	}
	known := root == output && len(first) > 0 && util.MapOr(readInputs(root)["files"])[part] != nil // else too many to be written down: which came later is not known
	for _, name := range names {
		late := known && !first[inputKey(root+"/"+name)] && !strings.HasSuffix(name, ".toml") && // a trial file is not written down there
			!slices.ContainsFunc(strings.Split(name, "/"), neverInput)
		if _, err := os.Lstat(root + "/" + name); err != nil || name == "" || !moved && !theirs[name] || late {
			continue
		}
		for ; !files[filepath.Join(root, name)]; name = filepath.Dir(name) {
			files[filepath.Join(root, name)] = true
		}
	}
	for _, name := range empty { // no answer is in an empty folder, and the first attempt can have had it
		for ; len(files) > 0 && !files[filepath.Join(root, name)]; name = filepath.Dir(name) {
			files[filepath.Join(root, name)] = true
		}
	}
	return files
}

var repeatName = regexp.MustCompile(`-r[0-9]+(?:-[0-9a-f]{8})?$`) // the second: in replaced/, where one file of an attempt can lie alone

// ownIn counts the files in dir that have a name of ownFiles; a person has a .gitignore, too.
func ownIn(dir string) (own int) {
	for _, file := range ownFiles[1:] {
		if isFile(dir + "/" + file) {
			own++
		}
	}
	return own
}

// looksLikeAttempt: dir, with so many of ownFiles in it, is an attempt that was put aside or lost its state.
func looksLikeAttempt(dir string, own int) bool {
	return own > 2 || own > 0 && repeatName.MatchString(dir)
}

// notByAjx are the files in root, a folder that ajx writes to, that ajx did not write (ProjectFiles.among). An attempt that was put
// aside there (runs-first/a-r1), or committed in part, is known by what is in the files.
func notByAjx(sp M, root string) map[string]bool {
	files, _ := notByAjxAt(sp, root)
	return files
}

// notByAjxAt gives the empty folders of theirs, too.
func notByAjxAt(sp M, root string) (files map[string]bool, empty []string) {
	files = map[string]bool{}
	attempts, order := map[string]bool{".": false}, util.List(util.ReadMap(root + "/matrix-plan.json")["order"])
	var ofAttempt func(dir string) bool
	ofAttempt = func(dir string) bool {
		is, known := attempts[dir]
		if !known {
			id := filepath.Base(dir) // the last two: too little is left to tell
			is = ofAttempt(filepath.Dir(dir)) || dir == "runs/"+id && isAttempt(root+"/"+dir) || dir != "." && ajxMade(root+"/"+dir) || dir == "runs/"+id && slices.Contains(order, any(id)) || dir == "replaced/"+id && repeatName.MatchString(id)
			attempts[dir] = is
		}
		return is
	}
	p := &ProjectFiles{Folder: root, marks: map[string]string{}}
	exported, base := []string{}, filepath.Dir(util.S(util.ReadMap(root + "/matrix-plan.json")["trial_file"]))
	for _, file := range util.Strings(readInputs(root)["ajx_files"]) {
		exported = append(exported, Resolve(filepath.Join(base, file)))
	}
	p.among(sp, root, "", false, func(_, name string, _ bool) {
		if !ofAttempt(filepath.Dir(name[1:])) && !ajxMade(root+name) && !slices.ContainsFunc(exported, func(own string) bool { return inside(root+name, own) }) {
			files[name[1:]] = true
		}
	})
	for name := range p.marks { // the folders
		if entries, err := os.ReadDir(root + name); err == nil && len(entries) == 0 && !ofAttempt(name[1:]) {
			empty = append(empty, name[1:])
		}
	}
	return files, empty
}

// defaultFolder: root is the ajx-reports folder beside a trial file, or in it. A trial folder can have another name by now.
func defaultFolder(sp M, root string) bool {
	_, reports, _, _, _ := ownFolders(sp)
	trial := filepath.Base(util.S(util.ReadMap(root + "/matrix-plan.json")["trial_file"]))
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if dir == reports || filepath.Base(dir) == "ajx-reports" && isFile(filepath.Join(filepath.Dir(dir), trial)) {
			return true
		}
	}
	return false
}

// movedReports: root holds reports of a trial that no trial writes to there any more.
func movedReports(sp M, root string) bool {
	plan := util.ReadMap(root + "/matrix-plan.json")
	output, _, _, _, _ := ownFolders(sp)
	made, trial := util.S(plan["output_dir"]), util.S(plan["trial_file"])
	if made == "" || root == output || Resolve(made) == root || stillWritten(root, Resolve(util.S(util.Get(sp, "task", "fixture_dir")))) {
		return false
	}
	settings := M{} // the folder has another name now, and the trial names it
	_, _ = util.DecodeTOMLFile(trial, &settings)
	return Resolve(filepath.Join(filepath.Dir(trial), util.S(util.Get(settings, "trial", "output_dir")))) != root &&
		Resolve(util.S(util.Get(settings, "trial", "output_dir"))) != root
}

// inGitBelow are the files below dir that git tracks, and the folders on the way to them.
func inGitBelow(dir string) map[string]bool {
	files := map[string]bool{}
	said, _ := askGit("/", soon(), "", "-C", dir, "ls-files", "-z")
	for _, name := range strings.Split(strings.TrimSuffix(said, "\x00"), "\x00") {
		for path := dir + "/" + name; name != "" && path != dir && !files[path]; path = filepath.Dir(path) {
			files[path] = true
		}
	}
	return files
}

// olderRule tells of a file below root whether only the rule of ajx has changed since an older one looked: it took reports that lie where
// no trial writes, or that a plan with an old path names, for starting files, and a folder of the person with files such as run.json for an attempt.
func olderRule(sp M, root string) func(path string, there bool) bool {
	theirs := map[string]map[string]bool{}
	return func(path string, there bool) bool {
		real, own := Resolve(path), false
		for at := real; lexistsThere(path) && at != root && inside(at, root); at = filepath.Dir(at) {
			if there {
				own = own || at != real && looksLikeAttempt(at, ownIn(at))
			} else if ajxMade(at) {
				return true
			}
			if at == real || !outputOfTrialIn(at, root) {
				continue
			} else if theirs[at] == nil {
				theirs[at] = notByAjx(sp, at)
			}
			if there && own || !there && !theirs[at][real[len(at)+1:]] {
				return true
			}
		}
		return false
	}
}

// byContent is what input-files.json says since then.
const byContent = "content"

// millOutput: Mill builds the project beside dir in it. One that git tracks stays.
func millOutput(dir string) bool {
	return isFile(dir+"/mill-runner-state.json") && slices.ContainsFunc([]string{"build.mill", "build.sc", "build.mill.scala", "build.mill.yaml"},
		func(name string) bool { return isFile(filepath.Join(filepath.Dir(dir), name)) }) && !tracked(dir)
}

// gradleCache: Gradle keeps its configuration cache in dir, with the full paths of the project: a build in a copy that has it can work in
// the person's folder. Gradle makes it anew. One that git tracks stays, for git would call it deleted: StartingFiles names it.
func gradleCache(dir string) bool {
	return isFile(dir+"/configuration-cache.lock") || strings.HasSuffix(dir, "/.gradle/configuration-cache")
}

// linkedCache: path is a link in the place of Gradle's configuration cache. The lock has the name of the folder it leads to then.
func linkedCache(path string) bool {
	to, _ := os.Readlink(path)
	return to != "" && gradleCache(path) && !listed(path)
}

// bazelPlace is where bazel-out, bazel-bin, bazel-testlogs and bazel-<project> lead: into the folder where Bazel works for this one project folder.
var bazelPlace = regexp.MustCompile(`\A(/.+)/execroot/[^/]+(?:/bazel-out(?:/[^/]+/(?:bin|testlogs|genfiles))?)?/?\z`)

// bazelLink: Bazel made the link path (with --symlink_prefix it has another name). It makes new ones for each folder it builds in, but not where
// a real folder has the name: with a copy of what the link leads to, `./bazel-bin/app` in the workspace would run the person's old build.
func bazelLink(path string) bool {
	to, _ := os.Readlink(path)
	m := bazelPlace.FindStringSubmatch(to)
	return m != nil && (strings.HasPrefix(filepath.Base(path), "bazel-") || isFile(m[1]+"/DO_NOT_BUILD_HERE"))
}

// GitLock: path, a file of the starting files, is the lock of a git command that is at
// work there. In a copy it would stop the worker's git for ever.
func GitLock(path string) bool {
	for dir := path; strings.HasSuffix(path, ".lock") && dir != filepath.Dir(dir); {
		if dir = filepath.Dir(dir); filepath.Base(dir) == ".git" {
			return isFile(filepath.Join(dir, "HEAD"))
		} else if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			break // a file of a work tree, also of one that a tool keeps in .git
		}
	}
	return false
}

// FixtureLeavesOut is the test the copy uses to leave a folder or link out,
// for a caller that copies nothing and only needs to know what would be copied.
func FixtureLeavesOut(sp M) func(path string) bool {
	_, leaveOut, _ := fixtureRule(sp, Resolve(util.S(util.Get(sp, "task", "fixture_dir"))), "")
	return leaveOut
}

// FixtureFilter checks that task.fixture_dir can be copied and returns the
// test the copy uses to leave a folder or link out (fixtureRule). A link that
// leads back to a folder that holds it is a spec.Error: the copy follows links
// and would never end. The check reads folder names and plan files and writes
// nothing.
func FixtureFilter(sp M, dst string) (func(path string) bool, error) {
	leaveOut, _, err := fixtureFilter(sp, dst, func(string) {})
	return leaveOut, err
}

// special is what path is, or leads to, when that is no file and no folder: such a thing holds nothing to copy, or never ends.
func special(path string) string {
	st, err := os.Stat(path)
	switch {
	case err != nil || st.IsDir() || st.Mode().IsRegular():
		return ""
	case st.Mode()&os.ModeNamedPipe != 0:
		return "a named pipe"
	case st.Mode()&os.ModeSocket != 0:
		return "a socket"
	}
	return "a device"
}

const onlyTracked = ". Reports of ajx come in only when git tracks them, whatever folder of the project they are in"

// LeftOutNotes is one line for the starting files that no copy can hold, one for the person's own files in a folder that ajx writes to,
// and hookNotes. First util.TakenByGit.
func LeftOutNotes(sp M) (notes []string) {
	var attempts []string
	for _, cell := range util.Maps(sp["cells"]) {
		attempts = append(attempts, "runs/"+util.S(cell["id"])+"-r999")
	}
	if taken := util.TakenByGit(util.S(util.Get(sp, "trial", "output_dir")), attempts); taken != "" {
		notes = append(notes, taken)
	}
	var found, own, old []string
	aside, printed := "", util.ReadPrinted(filepath.Join(filepath.Dir(Resolve(util.S(sp["path"]))), consoleState))
	_, shared, err := fixtureFilter(sp, "", func(name string) { found = append(found, name) })
	if err != nil {
		return notes // said elsewhere, and nothing is copied
	}
	if len(found) > 0 {
		notes = append(notes, "the workspace gets a copy of files and folders only, so these of your starting files are not in it: "+InputList(found))
	}
	fixture := Resolve(util.S(util.Get(sp, "task", "fixture_dir")))
	_, _, _, workspaces, _ := ownFolders(sp)
	for root, brought := range shared {
		folder, _ := filepath.Rel(fixture, root)
		if !inside(root, fixture) { // a link leads there
			folder = root
		}
		if name := filepath.Base(root); name == ".gitignore" || name == ".lock" { // nobody misses it
			continue
		} else if ajxMade(root) && !outputOfTrialIn(root, fixture) {
			if isDir(root) {
				folder += "/"
			}
			if len(brought) == 0 {
				own, aside = append(own, folder), onlyTracked
			} else {
				old = append(old, folder)
			}
			continue
		} else if root == workspaces || defaultFolder(sp, root) || !inside(root, fixture) {
			continue
		} else if movedReports(sp, root) {
			if len(brought) == 0 {
				own, aside = append(own, folder+"/"), onlyTracked
			} else if brought[root+"/matrix-plan.json"] {
				old = append(old, folder+"/")
			}
		}
		for name := range notByAjx(sp, root) {
			rel, _ := filepath.Rel(fixture, root+"/"+name)
			if !brought[root+"/"+name] && !neverInput(filepath.Base(name)) && !quietFiles.MatchString(rel) && !(logFile(filepath.Base(name)) && ajxSaid(root+"/"+name, printed)) {
				own = append(own, rel)
			}
		}
	}
	if len(own) > 0 {
		slices.Sort(own)
		notes = append(notes, "where ajx writes or wrote reports, the workspace gets only those of your files that git tracked before the first attempt. Not in it: "+InputList(slices.Compact(own))+
			". If the task or a check needs one, put it into another folder, or before the first attempt type `git add -f` for it"+aside)
	}
	if len(old) > 0 {
		slices.Sort(old)
		notes = append(notes, "git tracks these reports of earlier attempts, so the workspace gets them and the worker can read them: "+InputList(old)+
			". If it must not, move them out of "+fixture)
	}
	return append(notes, hookNotes(sp)...)
}

// fixtureFilter gives note the names of what is no file and no folder.
func fixtureFilter(sp M, dst string, note func(name string)) (func(path string) bool, map[string]map[string]bool, error) {
	fixture := util.S(util.Get(sp, "task", "fixture_dir"))
	if fixture == "" {
		return func(string) bool { return false }, nil, nil
	}
	if problem := FixtureCopyProblem(sp); problem != "" {
		return nil, nil, Errorf("%s", problem)
	}
	fixture = Resolve(fixture)
	leftOut, leaveOut, shared := fixtureRule(sp, fixture, dst)
	open := map[string]bool{}
	var walk func(dir, real, rel string) error
	walk = func(dir, real, rel string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil // the copy reports what it cannot read
		}
		open[real] = true
		defer delete(open, real)
		for _, e := range entries {
			path, target := filepath.Join(dir, e.Name()), filepath.Join(real, e.Name())
			if !e.IsDir() && !e.Type().IsRegular() {
				if what := special(path); what != "" {
					note(filepath.ToSlash(filepath.Join(rel, e.Name())) + " (" + what + ")")
					continue
				}
			}
			if e.Type()&os.ModeSymlink != 0 {
				st, err := os.Stat(path)
				if err != nil || !st.IsDir() {
					continue
				}
				if target, err = filepath.EvalSymlinks(path); err != nil || bazelLink(path) || linkedCache(path) {
					continue
				}
			} else if !e.IsDir() {
				leaveOut(path) // for LeftOutNotes
				continue
			}
			if leftOut(target, e.Type()&os.ModeSymlink != 0) {
				continue
			}
			name := filepath.ToSlash(filepath.Join(rel, e.Name()))
			if open[target] {
				return Errorf("task.fixture_dir has a link that leads back to a folder that holds it: %s in %s. "+
					"ajx copies what a link points at, so this copy would never end; remove the link or choose "+
					"another task.fixture_dir", name, fixture)
			}
			if err := walk(path, target, name); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(fixture, fixture, ""); err != nil {
		return nil, nil, err
	}
	return leaveOut, shared, nil
}
