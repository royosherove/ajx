package spec

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them: `git clean
// -fdx` does, when the trial lies in the project. So while ajx runs attempts, each file of the finished ones has a second name
// in the store, and at the end what is gone comes back. Then these names go: a person who deletes a report means all of it.
// A second name has the same bytes, so it helps against a deletion only. The Python CLI does the same (kept_reports.py).

// Reports are those of one output folder, for one ajx run.
type Reports struct {
	kept *Kept
	say  func(string)
	ids  []string // the attempts that had reports
	back []string // those of which something came back before the end
	room int64    // for bytes that have to be copied

	Again  bool              // something came back at the last look
	Killed bool              // an ajx before this one was killed, and what it owes is not done: a cleanup that fails since then is not forgotten with the folder
	begun  bool              // this run has kept what was there before its first command
	first  []string          // the folders in runs/ that held something then
	known  map[string]bool   // attempts of which this process knows each file that is their own
	Owed   func(string) bool // this attempt owes a cleanup: then its names stay, so that it is told and can be done, also when the folder goes
}

const reportsRoom = int64(100 << 20) // on another disk each file is copied: that is to cost less than a second

// holdsSignIns: in these folders of an attempt a killed ajx can have left a copy of the person's sign-in. ajx takes it away, so it
// never gets a second name and never comes back.
var holdsSignIns = regexp.MustCompile(`/(?:[a-z]+\.reporter|host-environment)$`)

// outFiles stand beside the attempts: without the first git would take the reports in, without the others no ajx goes on with them.
var outFiles = []string{".gitignore", "task-prompt.md", "matrix-plan.json", "input-files.json"}

// ReportsOf is how a run begins: what an ajx that was killed still had comes back first. back: these attempts.
func ReportsOf(out string, say func(string)) (r *Reports, back []string) {
	r = &Reports{kept: KeptFor(out), say: say, room: reportsRoom, ids: ReportsLeft(out)}
	if isDir(r.kept.Reports()) { // an ajx before this one was killed, or left them for what is owed
		r.Killed = !r.kept.ended() || r.kept.afterKill()
		runs, _ := os.ReadDir(r.kept.Reports() + "/runs")
		for _, e := range runs { // what a person wrote in a page can be in the copy alone
			if !r.kept.settled(e.Name()) {
				r.ids = util.Uniq(append(r.ids, e.Name()))
			} else if !lexistsThere(r.kept.at(e.Name()) + "/state.json") {
				dropKept(r.kept.Reports() + "/runs/" + e.Name()) // it is made anew
			}
		}
		if !r.kept.over() {
			back, _, _ = r.bring() // the second names stay: this run can be refused
		}
		if data, err := os.ReadFile(r.kept.Reports() + "/first"); err == nil && !r.kept.ended() {
			r.first = strings.Split(string(data), "\n")
			if came := r.strange(); len(came) > 0 { // they can be paid for, as when another machine went on
				say(fmt.Sprintf("NOTE %s came into the output folder after an ajx began there that was killed, and that one did not make them. Those with a `state.json` count as they are, but ajx cannot tell whether they were made from today's files. To make one anew, or when only a few of its files came, delete its folder in `%s`.", InputList(came), r.kept.runs()))
			}
		}
	}
	for _, id := range back {
		path := r.kept.runs() + "/" + id + "/state.json"
		state := util.ReadMap(path)
		if st := util.Get(state, "stages", "execute", "status"); st == "running" || st == "interrupted" {
			state["came_back"] = true // no worker starts for it; what tells it is runner.GoneReports
			_ = util.WriteJSON(path, state)
		}
	}
	return r, back
}

// ReportsLeft names the attempts whose reports are gone, when an ajx before this one was killed, or could not bring them back.
func ReportsLeft(out string) (ids []string) {
	k := KeptFor(out)
	entries, _ := os.ReadDir(k.Reports() + "/runs")
	for _, e := range entries {
		if at := "/runs/" + e.Name(); reportsMiss(k.Reports()+at, k.at(e.Name())) && !k.settled(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// ended: the last ajx was not killed. What it left here is for a cleanup that is owed.
func (k *Kept) ended() bool { return lexistsThere(k.Reports() + "/ended") }

// afterKill: and one before it was.
func (k *Kept) afterKill() bool {
	data, _ := os.ReadFile(k.Reports() + "/ended")
	return len(data) > 0
}

// over: that one ended, and nothing of what it left has to come back. Then the plan and the record in the output folder are as the person left them, too.
func (k *Kept) over() bool { return k.ended() && len(ReportsLeft(k.out)) == 0 }

// settled: since that end the folder of this attempt is the person's own affair. Either it still tells of the owed cleanup itself, and what is
// deleted or changed there is meant so. Or the attempt is gone, and its cleanup had run to its end: that it failed was told, and who works on a
// [[teardown]] deletes the reports to begin anew. Not after a kill: there `ajx status` goes on naming the cleanup.
func (k *Kept) settled(id string) bool {
	copied, there := k.Reports()+"/runs/"+id, k.at(id)
	if !k.ended() {
		return false
	} else if lexistsThere(there + "/state.json") {
		return !OtherReports(there, copied)
	}
	in, _ := os.ReadDir(there)
	how := util.MapOr(util.ReadMap(copied + "/state.json")["teardown"])
	return NothingBegan(in) && !k.afterKill() && how["held_back"] == nil && (how["status"] == "failed" || how["status"] == "auth_errors")
}

// reportsMiss: a file of the copy is not there. Of an attempt that was worked on since, as its state says, ajx took some away itself.
func reportsMiss(copied, there string) bool {
	if OtherReports(there, copied) {
		return true
	}
	if state := copied + "/state.json"; !lexistsThere(state) || archived(copied) && lexistsThere(there+"/state.json") && !sameBytes(state, there+"/state.json") {
		return false
	}
	return filepath.WalkDir(copied, func(path string, _ fs.DirEntry, _ error) error {
		if !lexistsThere(there + path[len(copied):]) {
			return fs.ErrNotExist
		}
		return nil
	}) != nil
}

var stateTime = regexp.MustCompile(`"20\d\d-\d\d-\d\dT\d\d:[^"]*"`)

// OtherReports: what is there is not what ajx wrote last: `git checkout` can bring back reports that were committed, and `git pull` those of
// somebody else, all or some of them. What an ajx did since for the attempt has newer times and the same run_token. A person who
// wrote in a report, or took a secret out of it, changed nothing that verdictOf reads.
func OtherReports(there, copied string) bool {
	if !lexistsThere(there + "/state.json") {
		return false
	}
	now, was := lastTime(there), lastTime(copied)
	if now != was {
		mine := util.S(util.ReadMap(copied + "/state.json")["run_token"])
		return now < was || mine != "" && util.S(util.ReadMap(there + "/state.json")["run_token"]) != mine
	}
	if lexistsThere(filepath.Dir(filepath.Dir(copied)) + "/ended") {
		return false
	}
	done := archived(copied)
	return done && len(util.ReadMap(there+"/state.json")) == 0 || slices.ContainsFunc(verdictFiles, func(name string) bool {
		if !done && name != "verify.json" {
			return false // ajx is still to write it
		}
		is, err := os.Stat(there + "/" + name)
		was, none := os.Stat(copied + "/" + name)
		if err != nil || none != nil || is.Size() == was.Size() && is.ModTime().Equal(was.ModTime()) {
			return false
		}
		mine, now := verdictOf(copied, name), verdictOf(there, name)
		return mine != "" && now != mine && (now != "" || name == "verify.json") // `ajx report` of a few files makes a page without the time
	})
}

// verdictFiles say how an attempt ended.
var verdictFiles = []string{"verify.json", "report.html"}

var taskWindow = regexp.MustCompile(`Task window: [^<(]*`)

// verdictOf is what tells the verdict of one attempt from that of any other: its times, and in verify.json the outcome too.
func verdictOf(folder, name string) string {
	switch path := folder + "/" + name; name {
	case "report.html":
		return taskWindow.FindString(smallText(path))
	default:
		doc := util.ReadMap(path)
		if len(doc) == 0 {
			return ""
		}
		return fmt.Sprint(util.Get(doc, "window", "start"), util.Get(doc, "window", "end"), doc["outcome"], doc["passed"], doc["total"])
	}
}

// lastTime is the newest one in the state of an attempt, as it is written there.
func lastTime(folder string) string {
	return lastTimeIn(folder + "/state.json")
}

func lastTimeIn(path string) string {
	return slices.Max(append(stateTime.FindAllString(smallText(path), -1), ""))
}

// outOwn: what ajx wrote last beside the attempts holds as well. An older one goes aside. Another ajx can add to a record meanwhile, as
// `ajx doctor` does, so the times in it tell. shortcut: those of a record above 8 MB, some 50,000 files, are not read.
func (r *Reports) outOwn() {
	var older []string
	aside := r.kept.out + "/replaced/" + randomName()
	for _, name := range outFiles[1:] {
		path, copied := r.kept.out+"/"+name, r.kept.Reports()+"/"+name
		if KeptHome() == "" || !lexistsThere(path) || !lexistsThere(copied) || !otherThan(name, path, copied) && !(r.begun && name == "matrix-plan.json" && !wroteNow(path) && !sameBytes(copied, path)) {
			continue
		}
		if r.moves(path, aside+"/"+name) == nil {
			give(copied, path, true)
			older = append(older, name)
		}
	}
	if len(older) > 0 {
		r.Again = true
		r.say(fmt.Sprintf("NOTE other files stood in the output folder: %s. Something put them there, maybe `git checkout`. ajx put back what it wrote last, and moved the others to `%s`.", InputList(older), aside))
	}
}

// otherThan: what stands there beside the attempts is older than what ajx wrote last, or was made for another folder. The prompt has no time, and no
// other ajx writes it.
func otherThan(name, path, copied string) bool {
	if wroteNow(path) {
		return false // the clock can have gone back
	} else if name == "task-prompt.md" {
		return !sameBytes(copied, path)
	}
	key := map[string]string{"matrix-plan.json": "output_dir", InputsFile: "recorded_at"}[name]
	return lastTimeIn(path) < lastTimeIn(copied) || !sameBytes(copied, path) && util.ReadMap(path)[key] != util.ReadMap(copied)[key]
}

func wroteNow(path string) bool {
	is, err := os.Lstat(path)
	return err == nil && util.WroteIt(is)
}

// Hold gives what ajx wrote now beside the attempts second names.
func (r *Reports) Hold() {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	if KeptHome() != "" && isDir(r.kept.Reports()) {
		r.outOwn()
		r.keepFiles(r.kept.out, r.kept.Reports(), outFiles, false)
	}
}

// archived: the attempt is finished.
func archived(folder string) bool {
	return util.Get(util.ReadMap(folder+"/state.json"), "stages", "archive", "status") == "done"
}

// ownFiles are what ajx itself writes of an attempt. In the folder of one that is not finished a sign-in can lie (auth.json, a home,
// host-environment), so only these files have a second name. ajx never takes one of them away, so they are missed at any time; only
// project-files goes, after its second name (Closes). The .gitignore comes back before the others: git takes in what stands there without it.
var ownFiles = strings.Fields(`.gitignore project-files environment.json preflight.json setup.json setup-left.json execute.process.json verify.json teardown.json
	telemetry.execute.json telemetry.narrate.json events.jsonl final-message.txt digest.md digest.narrator.md narrate.prompt.md extract.prompt.md
	journey.md pretty-journey.html asks.json asks.md measurements.json measure.manifest.json measure.events.jsonl run.json report.html
	execute.raw.jsonl execute.stderr.txt reconstruct.raw.jsonl reconstruct.stderr.txt narrate.raw.jsonl narrate.stderr.txt extract.raw.jsonl extract.stderr.txt
	state.json`)

// KeepOutput is for an attempt that is not finished, at each stage and each time that its state is saved: what is gone of its ownFiles
// and of outFiles comes back, and all have a second name then. The state is the last: what comes back after a kill has to know of
// each command that began, and never of more than the other files do. begins: the raw output still grows, so a copy of it is no use.
func (r *Reports) KeepOutput(id string, begins bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	from, to := r.kept.at(id), r.kept.Reports()+reportsAt(id)
	r.ids = util.Uniq(append(r.ids, id))
	if KeptHome() == "" || Resolve(from) != from || r.kept.begin(r.say) != nil || os.MkdirAll(to, 0o700) != nil {
		return
	}
	r.kept.noteRuns(filepath.Dir(from))
	r.outOwn()
	r.keepFiles(r.kept.out, r.kept.Reports(), outFiles, false)
	r.know(id)
	r.own(id)
	if r.keepFiles(from, to, ownFiles, begins) {
		r.back = append(r.back, id)
	}
}

// OutOfGit: the .gitignore of the output folder and of this attempt are there, when they were there before.
func (r *Reports) OutOfGit(id string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	if from, to := r.kept.at(id), r.kept.Reports()+reportsAt(id); KeptHome() != "" && Resolve(from) == from && isDir(to) {
		r.keepFiles(r.kept.out, r.kept.Reports(), ownFiles[:1], false)
		r.keepFiles(from, to, ownFiles[:1], false)
	}
}

// Starts is for an attempt whose turn has come. began: it has a stage on record. When not, all that is in its folder was put there
// by something else since the run began.
func (r *Reports) Starts(id string, began bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	from := r.kept.at(id)
	if entries, _ := os.ReadDir(from); began || r.known[id] || Resolve(from) != from {
		return
	} else if !NothingBegan(entries) { // a .gitignore can come back alone
		aside := r.aside(id)
		if r.moves(from, aside) != nil || os.Mkdir(from, 0o755) != nil {
			return // its launch is refused then
		}
		ignoreStays(aside, from)
		r.say(fmt.Sprintf("NOTE a folder of %s came back before that attempt began: something put it there, maybe `git checkout`. It is not of this run, so ajx moved it to `%s`.", id, aside))
	}
	r.know(id)
}

// Own puts back the files of an attempt at work in whose place something else put others: they are never read, nor written over.
func (r *Reports) Own(id string) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	r.own(id)
}

func (r *Reports) aside(id string) string { return r.kept.out + "/replaced/" + id + "-" + randomName() }

// moves puts what stands at path aside, where git leaves it out too: by a .gitignore in that folder, as `replaced` can be a person's.
func (r *Reports) moves(path, aside string) error {
	folder := filepath.Dir(aside)
	if isDir(path) {
		folder = path
	}
	if _, err := (util.OwnFolder{Ours: true, Top: r.kept.out, Siblings: true}).Make(folder); err != nil {
		return err
	} else if err = os.MkdirAll(filepath.Dir(aside), 0o755); err != nil {
		return err
	}
	return moveOver(path, aside)
}

// moveOver moves also to another disk.
func moveOver(from, to string) error {
	err := os.Rename(from, to)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err = bring(from, to); err != nil {
		_ = util.RemoveOwnTree(to) // half of it
		return err
	}
	return util.RemoveOwnTree(from)
}

// ignoreStays: the .gitignore of a folder that was moved is a person's choice, or as good as a new one.
func ignoreStays(aside, folder string) {
	if name := "/.gitignore"; lexistsThere(aside+name) && !lexistsThere(folder+name) {
		_ = copyKept(aside+name, folder+name)
	}
}

// know: what stands there now is this attempt's; from now on only what this process writes.
func (r *Reports) know(id string) {
	if r.known[id] {
		return
	} else if r.known == nil {
		r.known = map[string]bool{}
	}
	r.known[id] = true
	for _, name := range ownFiles {
		util.Wrote(r.kept.at(id)+"/"+name, false)
	}
}

// own does that. The caller holds the lock.
func (r *Reports) own(id string) {
	from, to := r.kept.at(id), r.kept.Reports()+reportsAt(id)
	if !r.known[id] || Resolve(from) != from {
		return
	}
	if KeptHome() != "" && isDir(to) {
		r.keepFiles(from, to, ownFiles[:1], false)
	}
	aside, moved := r.aside(id), false
	for _, name := range ownFiles[1:] { // whoever changed the .gitignore, it is a person's choice
		path, second := from+"/"+name, to+"/"+name
		is, err := os.Lstat(path)
		if err != nil || util.WroteIt(is) {
			continue
		}
		was, none := os.Lstat(second)
		switch {
		case none == nil && (os.SameFile(is, was) || is.Size() == was.Size() && sameBytes(second, path)): // `git stash` and `pop` give the same again
			util.Wrote(path, false)
			continue
		case none == nil && is.Size() < was.Size() && grows(name) && sameUpTo(second, path, is.Size()): // or what had been printed until then
			err = os.Remove(path)
		default:
			err = r.moves(path, aside+"/"+name)
			moved = moved || err == nil
		}
		if err == nil && none == nil {
			give(second, path, true)
			util.Wrote(path, false)
		}
	}
	if moved {
		r.say(fmt.Sprintf("NOTE other files stood in the place of those of %s while ajx worked on it: something put them there, maybe `git checkout`. ajx put back what it has of its own, and moved the others to `%s`. If you took a secret out of them meanwhile, do it again.", id, aside))
	}
}

// grows: a command prints into it.
func grows(name string) bool {
	return strings.HasSuffix(name, ".raw.jsonl") || strings.HasSuffix(name, ".stderr.txt")
}

// give: a second name, or a copy on another disk. What ajx writes at once is copied everywhere, when it is small: `cp -r` of older
// reports writes into the file that is there, and with it into each name of it.
func give(source, target string, room bool) (linked, copied bool) {
	if is, err := os.Lstat(source); err == nil && !slices.Contains(outFiles, filepath.Base(source)) && !grows(source) && is.Size() <= 10<<20 {
		if copyKept(source, target) == nil {
			return true, false // it costs no room
		}
		_ = os.Remove(target) // half of it is worse than none
	}
	if os.Link(source, target) == nil || !room {
		return lexistsThere(target), false
	}
	err := copyKept(source, target)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		_ = os.Remove(target)
	}
	return false, err == nil
}

// keepFiles gives these files second names in to; came: one that was gone came back.
func (r *Reports) keepFiles(from, to string, names []string, begins bool) (came bool) {
	for _, name := range names {
		is, gone := os.Lstat(from + "/" + name)
		was, none := os.Lstat(to + "/" + name)
		switch {
		case gone != nil && none == nil && name != "state.json" && os.MkdirAll(from, 0o755) == nil:
			linked, copied := give(to+"/"+name, from+"/"+name, true)
			came = came || linked || copied
			util.Wrote(from+"/"+name, false)
		case gone == nil && is.Mode().IsRegular() && (none != nil || !os.SameFile(is, was) && (is.Size() != was.Size() || !is.ModTime().Equal(was.ModTime()))):
			next := r.kept.Reports() + "/next" // a kill leaves the old one or the new one
			_ = os.Remove(next)
			if from != r.kept.out && name != ".gitignore" && !util.WroteIt(is) {
				continue // it came just now: the next look sees to it
			}
			linked, copied := give(from+"/"+name, next, name == "state.json" || name == ".gitignore" || r.room >= is.Size() && !(begins && strings.HasPrefix(name, "execute.")))
			if copied {
				r.room -= is.Size()
			}
			if !linked && !copied || os.Rename(next, to+"/"+name) != nil {
				_ = os.Remove(to + "/" + name)
			}
		}
	}
	return came
}

// StillHas: ajx has a second name of this file of an attempt.
func (r *Reports) StillHas(id, name string) bool {
	return KeptHome() != "" && lexistsThere(r.kept.Reports()+reportsAt(id)+"/"+name)
}

// runs is the folder of the attempts. A link in its place counts when it was there before the first second name: one that came
// later leads elsewhere, and nothing goes through it.
func (k *Kept) runs() string { return cmp.Or(k.linkedRuns(), k.out+"/runs") }

// linkedRuns is where that link leads, "" when none counts.
func (k *Kept) linkedRuns() string {
	runs := k.out + "/runs"
	to := Resolve(runs)
	for hops := 0; hops < 40 && to != ""; hops++ { // what it leads to can be gone
		next, err := os.Readlink(to)
		if err != nil {
			break
		} else if !filepath.IsAbs(next) {
			next = filepath.Dir(to) + "/" + next
		}
		to = Resolve(next)
	}
	if noted, err := os.ReadFile(k.Reports() + "/linked"); to == runs || (err != nil || string(noted) != to) && isDir(k.Reports()) {
		return ""
	}
	return to
}

// noteRuns writes down where that link leads.
func (k *Kept) noteRuns(runs string) {
	if runs != k.out+"/runs" && !lexistsThere(k.Reports()+"/linked") {
		_ = os.WriteFile(k.Reports()+"/linked", []byte(runs), 0o600)
	}
}

// at is where the reports of an attempt lie, or one of outFiles.
func (k *Kept) at(id string) string {
	if at := reportsAt(id); at == "/"+id {
		return k.out + at
	}
	return k.runs() + "/" + id
}

// Reports is where the second names lie.
func (k *Kept) Reports() string { return k.dir + "/reports" }

// DropReports: the reports are all there and finished, so what an ajx that was killed still has of them goes. The caller holds the
// lock of out.
func DropReports(out string) {
	k := KeptFor(out)
	ids := util.Strings(util.ReadMap(k.out + "/matrix-plan.json")["order"])
	runs, _ := os.ReadDir(k.Reports() + "/runs")
	for _, e := range runs {
		ids = append(ids, e.Name())
	}
	needed := slices.ContainsFunc(ids, func(id string) bool { // by the next run
		at := k.runs() + "/" + id
		return !archived(at) || lexistsThere(at+"/project-files") || k.holdsWords(id)
	})
	needed = needed || slices.ContainsFunc(outFiles[2:], func(name string) bool {
		path, copied := k.out+"/"+name, k.Reports()+"/"+name
		return lexistsThere(path) && lexistsThere(copied) && otherThan(name, path, copied)
	})
	if KeptHome() != "" && !needed && len(ReportsLeft(out)) == 0 && isDir(k.Reports()) {
		dropKept(k.Reports())
		dropEmptyKept(k.dir)
	}
}

// Begin keeps what is there before the first command.
func (r *Reports) Begin() {
	defer func() { r.begun = true }()
	at := r.kept.runs()
	r.first = r.filled()
	kept, _ := os.ReadDir(r.kept.Reports() + "/runs")
	for _, e := range kept {
		if r.kept.settled(e.Name()) {
			dropKept(r.kept.Reports() + "/runs/" + e.Name())
		}
	}
	_ = os.Remove(r.kept.Reports() + "/ended")
	if at != r.kept.out+"/runs" && KeptHome() != "" && r.kept.begin(r.say) == nil && os.MkdirAll(r.kept.Reports(), 0o700) == nil {
		r.kept.noteRuns(at)
	}
	runs, _ := os.ReadDir(at)
	for began := time.Now(); len(runs) > 0; runs = runs[1:] {
		if id := runs[0].Name(); attemptIn(r.kept.runs() + "/" + id)["stages"] == nil { // none, or a folder of the person
			continue
		} else if !archived(r.kept.runs() + "/" + id) {
			r.KeepOutput(id, false)
		} else {
			// shortcut: five seconds for those of earlier runs, some 200,000 files; what comes after has no copy, and its loss is told
			r.keep(id, time.Since(began) < 5*time.Second, true)
			r.know(id)
		}
	}
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	if KeptHome() != "" && r.kept.begin(r.say) == nil && os.MkdirAll(r.kept.Reports(), 0o700) == nil {
		r.keepFiles(r.kept.out, r.kept.Reports(), outFiles, false)
		_ = os.WriteFile(r.kept.Reports()+"/first", []byte(strings.Join(r.first, "\n")), 0o600)
	}
}

// filled are the folders in runs/ that hold something now.
func (r *Reports) filled() (ids []string) {
	entries, _ := os.ReadDir(r.kept.runs())
	for _, e := range entries {
		if in, _ := os.ReadDir(r.kept.runs() + "/" + e.Name()); e.IsDir() && !NothingBegan(in) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// strange are planned attempts that were not there when the run began, and that no run made.
func (r *Reports) strange() []string {
	return slices.DeleteFunc(r.filled(), func(id string) bool {
		return slices.Contains(r.first, id) || slices.Contains(r.ids, id) || r.known[id] || !InPlan(r.kept.out, nil, id)
	})
}

// strangers go aside, whole or a few files of one. The record of the starting files is the one of this run,
// so nobody could tell any more that they are of other files. The caller holds the lock.
func (r *Reports) strangers() {
	if !r.begun {
		return
	}
	for _, id := range r.strange() {
		if aside := r.aside(id); r.moves(r.kept.runs()+"/"+id, aside) == nil {
			r.Again = true
			r.say(fmt.Sprintf("NOTE %s came into the output folder while ajx worked: something put it there, maybe `git checkout`. No run of this trial made it from the files that ajx has on record, so it does not count, and ajx moved it to `%s`.", id, aside))
		}
	}
}

// Keep is for an attempt that this run is done with.
func (r *Reports) Keep(id string) { r.keep(id, true, false) }

func reportsAt(id string) string {
	if slices.Contains(outFiles, id) {
		return "/" + id
	}
	return "/runs/" + id
}

// keep. begins: no command ran yet, so what the person changed there since the copy was made is meant so.
func (r *Reports) keep(id string, copies, begins bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	r.ids = util.Uniq(append(r.ids, id))
	place, from := r.kept.Reports()+reportsAt(id), r.kept.at(id)
	if copies && KeptHome() != "" && r.kept.begin(r.say) == nil {
		if at := place + "/state.json"; lexistsThere(at) && archived(place) && (!lexistsThere(from+"/state.json") || OtherReports(from, place) || !begins && sameBytes(at, from+"/state.json")) {
			return // nothing was done for it, so the first copy is the good one: some of the reports can be gone already
		}
		// What ajx had stays until all is there: a command of another attempt can delete the reports right now, and so can a kill.
		whole, before := r.kept.Reports()+"/whole", r.kept.Reports()+"/before"
		_, _ = util.RemoveOwnTree(whole), util.RemoveOwnTree(before)
		room := r.room
		_, err := r.second(from, whole)
		if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) { // no room for both, and the reports are there
			_, _ = util.RemoveOwnTree(whole), util.RemoveOwnTree(place)
			r.room = room
			_, err = r.second(from, whole)
		}
		if err == nil {
			for _, name := range ownFiles {
				if !lexistsThere(whole + "/" + name) {
					_ = os.Link(place+"/"+name, whole+"/"+name)
				}
			}
			_ = os.MkdirAll(filepath.Dir(place), 0o700)
			_, _ = os.Rename(place, before), os.Rename(whole, place)
		}
		_, _ = util.RemoveOwnTree(whole), util.RemoveOwnTree(before)
	}
}

// ReportsHeld renews the second names of an attempt that no run works on; nil when ajx has none.
func ReportsHeld(out, id string) *Reports {
	r := &Reports{kept: KeptFor(out), say: func(string) {}, room: reportsRoom}
	if !r.StillHas(id, "state.json") {
		return nil
	}
	return r
}

// Look brings back what is gone of the reports, and all second names stay: ajx is still at work. It gives what End gives.
func (r *Reports) Look() (back []string, gone map[string]string) {
	back, gone, _ = r.bring()
	back, r.back = util.Uniq(append(back, r.back...)), nil
	return back, gone
}

// End is the last look. gone: these attempts have no reports now, and where ajx still has them, as after a full disk or when
// something stands in their place; "": no copy.
func (r *Reports) End() (back []string, gone map[string]string) {
	back, gone, stays := r.bring()
	runs, _ := os.ReadDir(r.kept.Reports() + "/runs")
	if !stays && !slices.ContainsFunc(runs, func(e os.DirEntry) bool { return cutOff(r.kept.runs() + "/" + e.Name()) }) {
		done := slices.DeleteFunc(slices.Clone(runs), func(e os.DirEntry) bool { return r.Owed != nil && r.Owed(e.Name()) })
		if len(done) == len(runs) {
			r.Drop()
		} else {
			_ = os.WriteFile(r.kept.Reports()+"/ended", []byte(map[bool]string{true: "after a kill"}[r.Killed]), 0o600)
			for _, e := range done { // a person who deletes one of these means it
				dropKept(r.kept.Reports() + "/runs/" + e.Name())
			}
		}
	}
	return util.Uniq(append(back, r.back...)), gone
}

// Drop lets the second names go.
func (r *Reports) Drop() {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	if KeptHome() != "" {
		dropKept(r.kept.Reports())
		if !r.kept.begun { // else Finish does it
			dropEmptyKept(r.kept.dir)
		}
	}
}

// cutOff: an ajx was killed in this attempt, and no other one has gone on with it: --runs can name others only.
func cutOff(folder string) bool {
	stages := util.Map(util.ReadMap(folder + "/state.json")["stages"])
	return slices.ContainsFunc(util.SortedKeys(stages), func(name string) bool { return util.Get(stages, name, "status") == "running" })
}

// bring does that. stays: ajx still has some of them.
func (r *Reports) bring() (back []string, gone map[string]string, stays bool) {
	r.kept.mu.Lock()
	defer r.kept.mu.Unlock()
	r.room, r.Again, gone = reportsRoom, false, map[string]string{}
	r.outOwn()
	defer r.strangers()
	for _, id := range slices.Concat(outFiles[:1], r.ids, outFiles[1:]) { // the .gitignore first, as in ownFiles
		at, mark := reportsAt(id), "/state.json"
		if at == "/"+id {
			mark = ""
		}
		there, copied := r.kept.at(id), r.kept.Reports()+at
		missed := !lexistsThere(there + mark)
		has := KeptHome() != "" && lexistsThere(copied+mark)
		made, err := 0, error(syscall.ENOENT)
		madeHere := func() {
			state := util.ReadMap(there + mark)
			if place := util.Map(state["place"]); util.S(place["run_dir"]) == there { // no copy of an attempt that was made elsewhere
				place["dev"], place["ino"] = util.FileID(there)
				_ = util.WriteJSON(there+mark, state)
			}
		}
		if older := has && mark != "" && OtherReports(there, copied) && Resolve(there) == there; older && !archived(copied) {
			if r.known == nil { // of what an ajx that was killed wrote, only the second names tell
				r.known = map[string]bool{}
			}
			r.known[id] = true
			r.own(id) // what is not there at all comes back below
			madeHere()
		} else if older {
			aside := r.aside(id) // nobody's file is written over
			if err = r.moves(there, aside); err == nil {
				if _, err = r.second(copied, there); err != nil {
					_ = moveOver(aside, there)
				} else {
					ignoreStays(aside, there)
				}
			}
			if err != nil {
				stays, gone[id] = true, copied
				continue
			}
			madeHere()
			r.Again = true
			r.say(fmt.Sprintf("NOTE other reports stood in the place of those of %s: something put them there, maybe `git checkout` or `git pull`. ajx put back what it wrote last, with its verdict, and moved the others to `%s`. If you took a secret out of them meanwhile, do it again.", id, aside))
			continue
		}
		if has && mark != "" && archived(copied) && Resolve(there) == there {
			r.edited(id, there, copied)
		}
		if has && (mark == "" || reportsMiss(copied, there)) && Resolve(there) == there { // else a link that came in the place of the folder leads elsewhere
			_ = os.MkdirAll(r.kept.out, 0o755) // second would close it to others
			made, err = r.second(copied, there)
		}
		switch {
		case mark == "":
		case err == nil && made > 0:
			back, r.Again = append(back, id), true
			if missed {
				madeHere()
			}
		case has && reportsMiss(copied, there):
			stays, gone[id] = true, copied
		case missed:
			gone[id] = ""
		}
	}
	return back, gone, stays
}

// edited: a page in which the person wrote is theirs. When another version stands there now, the one from before is not dropped.
func (r *Reports) edited(id, there, copied string) {
	var names []string
	aside := r.aside(id)
	theirs, unknown := editedIn(there, copied)
	for _, name := range unknown {
		_ = os.Remove(copied + "/" + name) // told once
	}
	if len(unknown) > 0 {
		r.say(fmt.Sprintf("NOTE %s of %s changed after ajx had a copy. An older ajx made that attempt, so ajx cannot tell whether you had written in the version from before, and did not keep it.", InputList(unknown), id))
	}
	for _, name := range theirs {
		if r.moves(copied+"/"+name, aside+"/"+name) == nil {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		r.say(fmt.Sprintf("NOTE %s of %s changed after ajx had a copy: you did it, or a command such as `git checkout`. The version from before, with what you wrote in it, lies in `%s`. If you took a secret out of it, delete that version too.", InputList(names), id, aside))
	}
}

// plainPages are the pages of an attempt that ajx writes without its mark. `pages` in its state has the PageSums of each.
var plainPages = []string{"digest.md", "digest.narrator.md", "narrate.prompt.md", "extract.prompt.md", "journey.md", finalMessage}

const finalMessage = "final-message.txt" // run.json has the digest of this one: `ajx report` writes it too

// plainSums: how ajx wrote this page last. None: that is not on record. pages: as the state of the attempt has them.
func plainSums(folder, name string, pages any) []any {
	if sum := util.ReadMap(folder + "/run.json")["final_message_sha256"]; name == finalMessage && sum != nil {
		return []any{sum}
	}
	return util.List(util.MapOr(pages)[name])
}

// VerdictHeading begins the part of a digest that `ajx report` writes anew, and AsWritten is that digest as ajx would write it now (package evidence).
const VerdictHeading = "## Reporter verification (run by ajx AFTER the task agent stopped; not done by the task agent)"

var AsWritten = func(digest string, verify, state M) string { return digest }

// PageSums tell what ajx wrote from what a person changed in it: all, a digest without its verdict, and that verdict.
func PageSums(path string) []any {
	data, _ := os.ReadFile(path)
	text := string(data)
	sums := []any{util.Sha256Bytes(data)}
	if start := strings.LastIndex(text, "\n"+VerdictHeading); start >= 0 {
		if end := strings.Index(text[start+1:], "\n\n## "); end >= 0 {
			sums = append(sums, util.Sha256Bytes([]byte(text[:start]+text[start+1+end:])), util.Sha256Bytes([]byte(text[start:start+1+end])))
		}
	}
	return sums
}

// ajxWrote: the copy of a page is as ajx wrote it. sums: as its state has them.
func ajxWrote(path string, sums []any) bool {
	now := PageSums(path)
	return len(sums) == 0 || now[0] == sums[0] || len(now) > 1 && len(sums) > 1 && now[1] == sums[1] && VerdictKnown(path, sums)
}

// VerdictKnown: the verdict in a digest is as ajx wrote it, at first or since: `ajx report` notes the one it wrote in run.json (`digest_checks`).
func VerdictKnown(path string, sums []any) bool {
	now, folder := PageSums(path), filepath.Dir(path)
	data, _ := os.ReadFile(path)
	verify := util.ReadMap(folder + "/verify.json")
	return len(now) < 2 || len(sums) > 2 && now[2] == sums[2] || now[2] == util.ReadMap(folder + "/run.json")["digest_checks"] ||
		len(verify) > 0 && strings.Contains(string(data), "\n"+VerdictHeading+"\n") && // else AsWritten can write nothing
			AsWritten(string(data), verify, util.ReadMap(folder+"/state.json")) == string(data)
}

// NoNote is said of one that an older ajx, or something else, can have written.
const NoNote = "was there, and ajx has no note that it wrote it: an older ajx did, or something else"

// WhyKept is for a page without a mark that stands where ajx writes one now: why it is not known as what ajx wrote last. "": it is.
func WhyKept(path string, pages any) string {
	sums := plainSums(filepath.Dir(path), filepath.Base(path), pages)
	if !lexistsThere(path) || len(sums) > 0 && ajxWrote(path, sums) {
		return ""
	} else if len(sums) > 0 {
		return "was changed after ajx wrote it"
	}
	return NoNote
}

// WritePlain writes such a page. pages: as the state of the attempt has them.
func WritePlain(path, text string, pages any) error {
	if why := WhyKept(path, pages); why != "" {
		if old, err := os.ReadFile(path); err != nil || string(old) != text && strings.TrimSpace(string(old)) != "" { // else nothing is lost
			if err := util.KeepPage(path, why); err != nil {
				return err
			}
		}
	}
	return util.WriteFile(path, []byte(text), 0o644)
}

// editedIn: these pages of an attempt, and files of the person beside them. What ajx itself wrote is never among them: a person can have
// taken a secret out of it. unknown: an older ajx wrote them, and nothing tells.
func editedIn(there, copied string) (theirs, unknown []string) {
	pages := util.Map(util.ReadMap(copied + "/state.json")["pages"])
	entries, _ := os.ReadDir(copied)
	for _, e := range entries {
		name, path := e.Name(), copied+"/"+e.Name()
		is, err := os.Lstat(there + "/" + name)
		if err != nil || !e.Type().IsRegular() || util.WroteIt(is) {
			continue
		} else if !slices.Contains(ownFiles, name) {
			if !noNote.MatchString(name) && !sameBytes(path, there+"/"+name) {
				theirs = append(theirs, name)
			}
			continue
		} else if !editedSince(path, there+"/"+name) {
			continue
		}
		plain, sums := slices.Contains(plainPages, name), plainSums(copied, name, pages)
		switch {
		case plain && len(sums) == 0 || !plain && pages == nil && !util.PageMarked(path):
			unknown = append(unknown, name)
		case !plain || !ajxWrote(path, sums):
			theirs = append(theirs, name)
		}
	}
	return theirs, unknown
}

// holdsWords: the copy of an attempt has something that the person wrote, and that is not there any more.
func (k *Kept) holdsWords(id string) bool {
	theirs, _ := editedIn(k.runs()+"/"+id, k.Reports()+"/runs/"+id)
	return len(theirs) > 0
}

// madeAgain: `ajx report` wrote this page anew.
func madeAgain(path string) bool {
	is, _ := util.EditedPage(path)
	return !is && util.PageMarked(path)
}

// OtherCopies names the attempts of which ajx still has a file that is not as it is there now, with where: a person can have
// taken a secret out of it.
func OtherCopies(out string) map[string]string {
	k, found := KeptFor(out), map[string]string{}
	runs, _ := os.ReadDir(k.Reports() + "/runs")
	for _, run := range runs {
		copied, there := k.Reports()+"/runs/"+run.Name(), k.runs()+"/"+run.Name()
		if !reportsMiss(copied, there) && filepath.WalkDir(copied, func(path string, e fs.DirEntry, err error) error { // else that is told
			if err != nil || !e.Type().IsRegular() || path == copied+"/state.json" || path == copied+"/run.json" {
				return nil
			}
			now := there + path[len(copied):]
			was, err := e.Info()
			is, gone := os.Lstat(now)
			if err == nil && gone == nil && is.Mode().IsRegular() && !os.SameFile(is, was) && !(is.Size() == was.Size() && is.ModTime().Equal(was.ModTime())) && !sameBytes(path, now) && !madeAgain(now) {
				return fs.ErrExist
			}
			return nil
		}) != nil {
			found[run.Name()] = copied
		}
	}
	return found
}

// editedSince: the copy is a page that the person changed after ajx wrote it, and something else is there now.
func editedSince(copied, there string) bool {
	if ext := filepath.Ext(copied); ext != ".md" && ext != ".html" && filepath.Base(copied) != finalMessage || sameBytes(copied, there) {
		return false
	}
	for _, name := range util.KeptPages(filepath.Dir(there)) { // ajx wrote it anew, and kept that one beside it
		if sameBytes(copied, filepath.Dir(there)+"/"+util.S(name)) {
			return false
		}
	}
	is, _ := util.EditedPage(copied)
	return is
}

// second gives each file in from a second name in to, where nothing has that name. The state is the last: with it all is there.
// made: how many. When it cannot give all, it takes its own away again.
func (r *Reports) second(from, to string) (int, error) {
	var made []string
	give := func(path string) error {
		at := to + path[len(from):]
		st, err := os.Lstat(path)
		is, no := os.Lstat(at)
		switch {
		case err != nil:
			return err
		case no == nil && st.IsDir() && !is.IsDir():
			return syscall.ENOTDIR // or a link that leads elsewhere
		case no == nil || !st.IsDir() && st.Mode()&os.ModeSymlink == 0 && !st.Mode().IsRegular():
			return nil
		}
		made = append(made, path)
		if filepath.Dir(path) == from && st.Mode().IsRegular() && st.Size() <= 10<<20 && !grows(path) { // bytes of its own: `cp` writes into each name of a file
			if copyKept(path, at) == nil {
				return nil // it costs no room
			}
			_ = os.Remove(at)
		}
		switch {
		case st.IsDir():
			return os.Mkdir(at, 0o700)
		case st.Mode()&os.ModeSymlink != 0:
			text, _ := os.Readlink(path)
			return os.Symlink(text, at)
		case os.Link(path, at) == nil:
			return nil
		}
		if r.room -= st.Size(); r.room < 0 {
			return syscall.ENOSPC
		}
		return copyKept(path, at)
	}
	err := os.MkdirAll(filepath.Dir(to), 0o700)
	if first := from + "/.gitignore"; err == nil && lexistsThere(first) {
		err = errors.Join(give(from), give(first))
	}
	if err == nil {
		err = filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == from+"/state.json" {
				return err
			}
			if filepath.Dir(path) == from && holdsSignIns.MatchString(path) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return give(path)
		})
	}
	if state := from + "/state.json"; err == nil && lexistsThere(state) {
		err = give(state)
	}
	for _, path := range slices.Backward(made) { // now that they are filled
		if st, no := os.Lstat(path); err != nil {
			_ = os.Remove(to + path[len(from):])
		} else if no == nil && st.IsDir() {
			err = os.Chmod(to+path[len(from):], st.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky))
		}
	}
	return len(made), err
}

// WayBack is what a person is told of a file or folder that is gone, when a command of a trial took it: where ajx has it. "" for nothing.
func WayBack(path string) string {
	path = Resolve(path)
	var folders, places, reports []string
	at := map[string]string{}
	eachStore(func(store, out string) {
		if left := ReportsLeft(out); len(left) > 0 && strings.HasPrefix(out, filepath.Dir(path)+"/") {
			reports = append(reports, "The reports of "+InputList(left)+" are gone from `"+out+"` too. ajx still has them: once the trial is back, the next `ajx run` of it puts them back.")
		}
		for _, folder := range keptRuns(store) {
			units, _, err := readKept(folder)
			if err == nil && slices.ContainsFunc(util.SortedKeys(units), func(place string) bool { return place == path || strings.HasPrefix(place, path+"/") }) {
				folders, at[folder] = append(folders, folder), util.S(keptHead(folder)[1])
			}
		}
		for _, name := range allsIn(store) { // an ajx was killed before it looked again
			head, _, err := readRecords(store + "/" + name + "/marks")
			if project, ok := storedPath(head, 1); err == nil && ok && strings.HasPrefix(path, project+"/") && lexistsThere(store+"/"+name+"/f"+path[len(project):]) {
				places = append(places, "`"+store+"/"+name+"/f`")
			}
		}
	})
	slices.SortStableFunc(folders, func(a, b string) int { return strings.Compare(at[b], at[a]) })
	said := NotBack(folders, nil, nil).Lines
	if len(said) == 0 && len(places) > 0 {
		said = []string{"ajx was stopped before it looked again. Your files as they were before lie in " + strings.Join(places, ", ") + "."}
	}
	if said = append(said, reports...); len(said) == 0 {
		return ""
	}
	return ". " + strings.TrimSuffix(strings.Join(said, " "), ".")
}
