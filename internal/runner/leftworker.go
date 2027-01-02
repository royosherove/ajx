package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// LeftWorker is a worker, or another agent, that a killed ajx left at work and
// whose reports are gone since: removed, moved or replaced. The copy of its
// launch record in /tmp still names it (util.LeftRecord). Or the model call that
// compares the attempts, which no attempt tells of (comparison).
type LeftWorker struct {
	util.LeftRecord
	Path     string
	State    string // what util.RecordedWorker says, never util.WorkerHasEnded, or containerUp
	OnRecord string // the launch record in the output folder, when there is one
	Unproven bool   // ownLeft: it can be of this folder or of another one
}

// comparison: the call of a report, not of an attempt. It blocks no start: a run
// and a report end it first (endLeftComparison).
func (l LeftWorker) comparison() bool { return l.Run == "synthesis" }

const comparisonCall = "the model call that compares the attempts"

const containerUp = "container" // its docker client has ended, its container has not

// LeftWorkers are those that may still run for this output folder and that no
// attempt there tells of. While an ajx is at work in it, that one looks after its own.
func LeftWorkers(output string, named ...string) []LeftWorker {
	own, _ := ownLeft(allLeftWorkers(output, false, false, named...), "", named...)
	return own
}

// ownLeft parts the workers of this trial file from those of another folder. A path is no proof: after two folders changed
// names, or with a clone at the old path, it leads to the worker of the other one, which nobody here may end.
func ownLeft(left []LeftWorker, trial string, named ...string) (own, others []LeftWorker) {
	if trial == "" {
		_, trial = trialPath(named)
	}
	for _, l := range left {
		if is, proven := l.startedBy(trial); is {
			own = append(own, l)
		} else {
			l.Unproven = !proven
			others = append(others, l)
		}
	}
	return own, others
}

// startedBy: this trial file lies in the very folder that the worker was started from, whatever path it has now. trial: ""
// when nobody named one: then the folder has to be still at its path, or nothing is there. proven: when not, it is surely another one.
func (l LeftWorker) startedBy(trial string) (own, proven bool) {
	onRecord := l.OnRecord != "" && madeHere(l.OnRecord)
	if trial == "" {
		if trial = l.Trial; onRecord || !lexists(filepath.Dir(trial)) {
			return true, true
		}
	}
	folder, then := filepath.Dir(trial), util.Map(l.TrialFolder)
	dev, ino := util.FileID(folder)
	if len(then) > 0 && (dev != then["dev"] || ino != then["ino"]) {
		// A person says so (see placeProblem), or only the trial's folder was made anew: what lies in the output folder is at its place, and a run ends it.
		return onRecord && (util.ReadMap(filepath.Join(filepath.Dir(l.OnRecord), "state.json"))["place"] == "here" ||
			trial == l.Trial && strings.HasPrefix(resolvePath(l.OnRecord), l.Output+"/")), true
	} else if len(then) == 0 || bornAt(folder).IsZero() { // of an older ajx; or the disk does not tell when a folder was made, and a number is given again after a delete
		return onRecord, onRecord
	}
	return spec.SameFolder(then, folder, l.Path), true
}

// madeHere: the launch record lies in the very folder of its attempt, not in a copy, and not in ajx's own.
func madeHere(record string) bool {
	at := filepath.Dir(record)
	if ajxsCopy(at) {
		return false
	}
	state := util.ReadMap(filepath.Join(at, "state.json"))
	if util.S(util.Get(state, "place", "ino")) == "" { // the call of a report, or an older ajx
		return !util.CopiedRecord(record)
	}
	return !MadeElsewhere(at, state)
}

var bornAt = util.Born // tests stand in a disk that does not tell

// LeaveText is what to say of workers that are not surely of this folder, which ajx leaves alone.
func LeaveText(others []LeftWorker) string {
	var said []string
	for _, l := range others {
		names, unsure := leftNames([]LeftWorker{l})
		runs, hand := "STILL RUNS", "it"
		if len(unsure) > 0 {
			runs = "MAY STILL RUN"
		} else if left := util.RecordedWorkerLeft(l.Path); len(left) > 0 {
			hand = strings.Join(left, ", ")
		}
		said = append(said, fmt.Sprintf("%s %s, for %s. ajx has no proof that it was started from this folder (two folders can have changed names, this one can be a new copy or on another disk, "+
			"or an older ajx started it), so ajx does not end it from here. If its folder has another name now, type `ajx run <its trial file> --end-left-worker` there. If it is of this folder, or its own was deleted, end %s by hand.%s",
			names[0], runs, l.Output, hand, strings.Join(unsure, "")))
	}
	return strings.Join(said, " ")
}

// allLeftWorkers: with every also those that an attempt tells of. holds: this
// process has the lock of the report, so no other report is at work.
func allLeftWorkers(output string, every, holds bool, named ...string) []LeftWorker {
	files, paths, known := map[string]LeftWorker{}, []string{}, launchesOnRecord(output)
	for _, name := range outputNames(output, named) {
		paths = append(paths, util.LeftFiles(name, "")...)
	}
	if _, trial := trialPath(named); every && trial != "" { // the folder can have had another name when they were started
		paths = append(paths, leftBefore(output, trial)...)
		for token, path := range known {
			if token != "" && (madeHere(path) || !util.CopiedRecord(path)) {
				paths = append(paths, util.LeftFiles("", token)...)
			}
		}
	}
	for _, path := range paths {
		rec, ok := readLeft(path)
		if _, known := files[rec.Token]; ok && !known {
			files[rec.Token] = LeftWorker{LeftRecord: rec, Path: path}
		}
	}
	comparisonsOnRecord(output, files)
	if len(files) == 0 {
		return nil
	}
	live, _ := LockRecord(resolvePath(output), named...)
	atWork := live != nil && RecordRuns(live) && lockPid(live["pid"]) != os.Getpid()
	if _, trial := trialPath(named); atWork && util.Map(live["trial_folder"]) != nil && trial != "" { // the second lock goes by the path: that ajx can be at work in a folder that had it before
		atWork = util.S(util.Map(live["trial_folder"])["ino"]) == util.S(util.Map(numberOf(trial))["ino"])
	}
	var found []LeftWorker
	reports := !holds && reportAtWork(output)
	for token, left := range files {
		// `ajx report` holds no lock on the folder. Its own lock goes with the folder when that is moved, and its
		// number says nothing in another container.
		if left.By.Runs() || left.comparison() && reports || !left.comparison() && atWork {
			continue
		}
		if left.OnRecord = util.OrStr(known[token], left.OnRecord); left.OnRecord != "" && !left.comparison() && !every {
			continue // `ajx run` ends that one, and `ajx status` tells of it
		}
		if rec, ok := readLeft(left.OnRecord); ok && rec.Stopped { // a person can have written that
			util.ForgetLeft(token, "")
			continue
		}
		if left.State = left.state(); left.State == util.WorkerHasEnded {
			util.ForgetLeft(token, "")
			continue
		}
		if now, ok := readLeft(left.Path); !ok || now.Token != token {
			continue // it ended just now, and its ajx took the record away
		}
		if left.Path == left.OnRecord && left.State == util.WorkerNotCertain && left.Host != hostname() {
			continue // the folder came from another machine
		}
		found = append(found, left)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].At < found[j].At })
	return found
}

// leftBefore are the records of workers that were started for this output folder before the folder of the trial got another name.
func leftBefore(output, trial string) (paths []string) {
	for _, path := range util.LeftFiles("", "") {
		if rec, ok := readLeft(path); ok && rec.Trial != trial && filepath.Base(rec.Trial) == filepath.Base(trial) && util.Map(rec.TrialFolder) != nil &&
			spec.Moved(rec.Trial, trial, rec.Output) == resolvePath(output) {
			if own, _ := (LeftWorker{LeftRecord: rec, Path: path}).startedBy(trial); own {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// comparisonsOnRecord adds the calls that compare the attempts and whose record
// is in the output folder: the copy in /tmp can be missing, or have another name.
func comparisonsOnRecord(output string, files map[string]LeftWorker) {
	for _, path := range util.GlobIn(output, "synthesis/*.process.json") {
		rec, ok := readLeft(path)
		if _, known := files[rec.Token]; !ok || known || util.CopiedRecord(path) {
			continue
		}
		rec.Output, rec.Run, rec.Stage = resolvePath(output), "synthesis", strings.TrimSuffix(filepath.Base(path), ".process.json")
		rec.Trial = util.S(util.ReadMap(filepath.Join(output, "matrix-plan.json"))["trial_file"])
		if info, err := os.Stat(path); err == nil {
			rec.At = info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z")
		}
		files[rec.Token] = LeftWorker{LeftRecord: rec, Path: path, OnRecord: path}
	}
}

// reportAtWork: somebody holds the lock of the report (render.LockReport).
func reportAtWork(output string) bool {
	free, busy := lockReportNow(output, syscall.LOCK_SH)
	free()
	return busy
}

// lockReportNow takes that lock if nobody has it. There is none before the first report.
func lockReportNow(output string, how int) (free func(), busy bool) {
	f, err := os.OpenFile(filepath.Join(output, ".report.lock"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return func() {}, false
	}
	return func() { f.Close() }, errors.Is(syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// clearReports takes away what killed reports left in the output folder. Two at
// once would meet: a new call has the same record. So it waits for a report that
// writes its pages or ends the old call, and leaves the rest to one that makes a
// call: that one has cleared the place for it.
func clearReports(ctx context.Context, sp M, output string, log func(string)) {
	said := false
	for began := time.Now(); ctx.Err() == nil && time.Since(began) < 30*time.Second; {
		if !said && time.Since(began) > time.Second {
			said = true
			log("another ajx is making this matrix report; waiting for it")
		}
		free, busy := lockReportNow(output, syscall.LOCK_EX)
		if !busy {
			endLeftComparison(output, util.S(sp["_output_name"]), true, log)
			purgeOldSynthesisCopy(sp, output, log)
			free()
			return
		}
		free()
		for _, scratch := range reporterFolders(filepath.Join(output, "synthesis")) {
			calls, unlock := reporter.LockCall(scratch)
			if unlock(); calls {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// readLeft is the launch record in a file that is surely this user's.
func readLeft(path string) (rec util.LeftRecord, ok bool) {
	f := openBeside(path, os.O_RDONLY)
	if f == nil {
		return rec, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.Version != 1 || rec.PID < 0 || rec.PID == 1 ||
		len(rec.Token) != 64 || filepath.Base(rec.Socket) != "control.sock" {
		return rec, false
	}
	return rec, true
}

// launchesOnRecord are the launches that an attempt in the output folder itself
// tells of: token -> record. (Those of a copy too: a run refuses it and says how to
// take it over.) A folder without its state.json is no attempt any more.
func launchesOnRecord(output string) map[string]string {
	tokens := map[string]string{}
	for _, path := range append(util.GlobIn(output, "runs/*/*.process.json"), util.GlobIn(output, "synthesis/*.process.json")...) {
		if dir := filepath.Dir(path); filepath.Base(dir) == "synthesis" || isFile(filepath.Join(dir, "state.json")) {
			token := util.S(util.ReadMap(path)["token"])
			if tokens[token] == "" || !util.CopiedRecord(path) { // not that of a copy beside it (`cp -r runs/a-r1 runs/a-r1-old`)
				tokens[token] = path
			}
		}
	}
	return tokens
}

var containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (l LeftWorker) contained() bool {
	return l.Container != nil && containerID.MatchString(l.Container.ID)
}

// docker runs one docker command about the recorded container.
func (l LeftWorker) docker(limit time.Duration, args ...string) (said, problem string) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append(args, l.Container.ID)...)
	cmd.Env = os.Environ()
	if where, _ := util.DockerPlace(l.Container.Env); len(where) > 0 {
		cmd.Env = util.EnvList(util.ChildEnv(where, []string{"DOCKER_HOST", "DOCKER_CONTEXT"}))
	}
	util.OwnGroup(cmd)
	var out, errText strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errText
	if err := util.Answered(cmd.Run()); err != nil {
		return "", util.OrStr(util.Tail(util.WithoutPassword(strings.TrimSpace(errText.String())), 300), err.Error())
	}
	return strings.TrimSpace(out.String()), ""
}

type dockerSaid struct {
	said, problem string
	until         time.Time
}

var dockersSaid sync.Map  // container, or a docker that gave no answer -> dockerSaid
var dockersSpent sync.Map // docker -> how long its answers took, together

// containerLeft is the docker runner's container that an attempt still has on
// record: what it does (containerUp or util.WorkerNotCertain) and the words. "":
// there is none, or docker says that it has ended. ajx takes that record away only
// when docker says that the container is gone, so no answer is no end, whatever
// else the attempt's state says. It only looks.
func containerLeft(runDir string) (state, words string) {
	var l LeftWorker
	path, _ := filepath.Abs(filepath.Join(runDir, "runner.container.json"))
	if !isFile(path) {
		return "", ""
	}
	forget := "`rm " + util.ShellQuote(path)
	for _, launch := range util.GlobIn(runDir, "*.process.json") { // else containerBack has it again from there
		for _, note := range launchNotes(launch) {
			forget += " " + util.ShellQuote(note)
		}
	}
	forget += "`"
	if data, err := os.ReadFile(path); err != nil || json.Unmarshal(data, &l.Container) != nil || !l.contained() {
		return util.WorkerNotCertain, "its container record cannot be read, so its container may still run: look for it with `docker ps -a`, remove it, then type " + forget
	}
	where, docker := util.DockerPlace(l.Container.Env)
	a := dockerSaid{}
	for _, key := range []string{docker, l.Container.ID} { // the page asks every second, and a docker that hangs takes long
		if known, ok := dockersSaid.Load(key); ok && time.Now().Before(known.(dockerSaid).until) {
			a = known.(dockerSaid)
		}
	}
	missing := func() bool { return strings.Contains(strings.ToLower(a.problem), "no such container") }
	if a.until.IsZero() {
		began := time.Now()
		a.said, a.problem = l.docker(3*time.Second, "container", "inspect", "--format", "{{.State.Running}}")
		took := time.Since(began)
		if a.said != "" || missing() {
			a.until = began.Add(10 * took)
			dockersSaid.Store(l.Container.ID, a)
		}
		spent, _ := dockersSpent.Load(docker)
		all, _ := spent.(time.Duration)
		if took > time.Second { // quick answers add up on a page that stays open
			all += took
		}
		if a.until.IsZero() || all > 5*time.Second { // the other attempts do not wait for it as long again, each
			all = 0
			dockersSaid.Store(docker, dockerSaid{until: began.Add(6 * took)})
		}
		dockersSpent.Store(docker, all)
	}
	id := l.Container.ID[:12]
	end := "`" + docker + " rm -f " + id + "`"
	switch {
	case a.said == "true":
		return containerUp, "its container " + id + " still runs: end it with " + end
	case a.said == "false", missing() && len(where) > 0:
		return "", ""
	case missing(): // of an older ajx
		return util.WorkerNotCertain, "its container " + id + " is not in the docker that this shell names, and which docker made it is not on record: if it was this one, type " + forget
	}
	return util.WorkerNotCertain, "its container " + id + " may still run, for docker does not say that it ended: end it with " + end +
		" once docker answers, or, if that docker is gone for good, type " + forget
}

func (l LeftWorker) state() string {
	state := util.RecordedWorker(l.Path)
	// An owner that nobody asks looks once a second whether the last of it has ended,
	// and gives no answer while it ends.
	limits := map[string]time.Duration{util.WorkerChildRuns: 3 * time.Second, util.WorkerNotCertain: time.Second / 2}
	for began := time.Now(); time.Since(began) < limits[state] && len(util.RecordedWorkerLeft(l.Path)) == 0; {
		if state == util.WorkerChildRuns { // it answered, so no answer after that is its end
			limits[util.WorkerNotCertain] = 3500 * time.Millisecond
		}
		time.Sleep(100 * time.Millisecond)
		state = util.RecordedWorker(l.Path)
	}
	if state != util.WorkerHasEnded || !l.contained() {
		return state
	}
	// Only the client on this side has ended. The id is Docker's own: it is never given twice.
	said, problem := l.docker(10*time.Second, "container", "inspect", "--format", "{{.State.Running}}")
	switch {
	case said == "false", strings.Contains(strings.ToLower(problem), "no such container"):
		return util.WorkerHasEnded
	case said == "true":
		return containerUp
	}
	return util.WorkerNotCertain
}

// LeftCommand is the command that ends them. own: the folder is the one that the
// trial file names.
func LeftCommand(left []LeftWorker, trial string, own bool) string {
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'" }
	command := "ajx run <trial>"
	if trial = util.OrStr(trial, left[0].Trial); trial != "" {
		command = "ajx run " + quote(trial)
	}
	command += " --end-left-worker"
	if !own {
		command += " --output " + quote(left[0].Output)
	}
	return command
}

// LeftText is what a person has to hear before a start; "" when nothing is left.
func LeftText(left []LeftWorker, trial string, own bool) string {
	if len(left) == 0 {
		return ""
	}
	names, unsure := leftNames(left)
	runs := "STILL RUN"
	if len(unsure) == len(left) {
		runs = "MAY STILL RUN"
	} else if len(left) == 1 {
		runs = "STILL RUNS"
	}
	if left[0].comparison() {
		too := "."
		if own && len(unsure) < len(left) {
			too = " (`ajx run` and `ajx report` end it too, before they go on)."
		}
		return fmt.Sprintf("%s %s, with no time limit. The ajx that started it is gone, and nothing uses its answer. End it with: %s%s%s",
			strings.Join(names, ", "), runs, LeftCommand(left, trial, own), too, strings.Join(unsure, ""))
	}
	return fmt.Sprintf("%s %s, with no time limit. The ajx that started it is gone, and its reports in %s were removed, moved or replaced "+
		"since. A start now would be a second one beside it. End it with: %s (or put the moved folder back: `ajx run` then ends it and finishes that attempt).%s", strings.Join(names, ", "), runs, left[0].Output,
		LeftCommand(left, trial, own), strings.Join(unsure, ""))
}

// leftNames names each of them, and says of those that ajx cannot reach what to do when that is another program.
func leftNames(left []LeftWorker) (names, unsure []string) {
	for _, l := range left {
		what, in := "the worker of "+l.Run, ""
		if l.comparison() {
			what = comparisonCall
		} else if l.Stage != "execute" {
			what = "a model call (" + l.Stage + ") of " + l.Run
		}
		switch l.State {
		case util.WorkerChildRuns:
			what = "a program that was started by " + what
		case containerUp:
			what = "the container of " + what
		}
		if l.contained() {
			in = ", container " + l.Container.ID[:12]
		}
		names = append(names, fmt.Sprintf("%s, started %s (pid %d%s)", what, l.At, l.PID, in))
		if l.State == util.WorkerNotCertain {
			var files []string
			if l.Path != l.OnRecord {
				files = append(files, filepath.Join(filepath.Dir(l.Path), "*-"+l.Path[strings.LastIndex(l.Path, "-")+1:]))
			}
			if l.comparison() && l.OnRecord != "" {
				files = append(files, l.OnRecord)
			}
			unsure = append(unsure, fmt.Sprintf(" ajx cannot reach pid %d, so this is not certain. If that is another program now (a restart, a "+
				"new container), delete %s and go on.", l.PID, strings.Join(files, " and ")))
		}
	}
	return names, unsure
}

// LeftTexts is LeftText for an output folder: why a start would be refused, and
// what else is left there and blocks none (comparison, or surely of another folder).
func LeftTexts(output, named, trial string, own bool) (problem, call string) {
	left, others := ownLeft(allLeftWorkers(output, false, false, named), trial, named)
	calls := slices.DeleteFunc(slices.Clone(left), func(l LeftWorker) bool { return !l.comparison() })
	sure := slices.DeleteFunc(slices.Clone(others), func(l LeftWorker) bool { return l.Unproven && !l.comparison() })
	others = slices.DeleteFunc(others, func(l LeftWorker) bool { return !l.Unproven || l.comparison() })
	return strings.TrimSpace(LeftText(slices.DeleteFunc(left, LeftWorker.comparison), trial, own) + " " + LeaveText(others)), strings.TrimSpace(LeftText(calls, trial, own) + " " + LeaveText(sure))
}

// LeftProblem is LeftTexts for the output folder of a loaded trial.
func LeftProblem(sp M) (problem, call string) {
	out, own := util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_own_output_dir"])
	return LeftTexts(out, util.S(sp["_output_name"]), util.S(sp["path"]), own == "" || own == out)
}

// EndLeftWorkers ends them, each through its owner, which proves itself with the
// record's token: no process is signalled by its number.
// every: also those that an attempt tells of.
func EndLeftWorkers(output, named string, every bool, log func(string)) (ended, failed int) {
	own, others := ownLeft(allLeftWorkers(output, every, false, named), "", named)
	if ended, failed = endLeft(own, log); every && len(others) > 0 {
		if log(LeaveText(others)); ended == 0 {
			failed++
		}
	}
	for _, path := range util.GlobIn(output, "runs/*/state.json") { // the copy in /tmp went with its docker client
		runDir, state := filepath.Dir(path), util.ReadMap(path)
		words := ContainerLeft(runDir, state)
		if words == "" && contained(runDir, state) && CopiedAttempt(runDir, state) == "" {
			if words = util.OlderWorker(state, runDir); words == "" && util.Get(state, "environment", "backend") == "container" && util.WorkerMayRun(state) {
				words = "the end of its worker is not confirmed: `ajx status` names the command that ends it"
			}
		}
		if every && words != "" {
			failed++
			log(filepath.Base(runDir) + ": " + words)
		}
	}
	return ended, failed
}

// endLeftComparison ends the call of a killed report before another report or run
// goes on. One that gives no answer is left to EndLeftWorkers: that waits for it.
func endLeftComparison(output, named string, holds bool, log func(string)) {
	left, _ := ownLeft(allLeftWorkers(output, false, holds, named), "", named)
	endLeft(slices.DeleteFunc(left, func(l LeftWorker) bool { return !l.comparison() || l.State == util.WorkerNotCertain }), log)
}

// EndLostComparison does that for a call whose record went with the reports. (The
// others end under the lock of the report: a new call has the same record.)
func EndLostComparison(sp M, log func(string)) {
	name := util.S(sp["_output_name"])
	left, _ := ownLeft(allLeftWorkers(util.S(util.Get(sp, "trial", "output_dir")), true, false, name), "", name)
	endLeft(slices.DeleteFunc(left, func(l LeftWorker) bool {
		return !l.comparison() || l.OnRecord != "" || l.State == util.WorkerNotCertain
	}), log)
}

func init() {
	render.EndLeftCall = func(output string, holds bool, log func(string)) { endLeftComparison(output, "", holds, log) }
}

func endLeft(left []LeftWorker, log func(string)) (ended, failed int) {
	for _, l := range left {
		record := l.Path
		if l.OnRecord != "" && !util.CopiedRecord(l.OnRecord) { // the attempt keeps the proof of its end
			record = l.OnRecord
		}
		if now, ok := readLeft(record); ok && now.Token != l.Token { // another report took its place just now
			if record == l.Path {
				continue
			}
			record = l.Path
		}
		name := fmt.Sprintf("%s of %s (pid %d)", l.Stage, l.Run, l.PID)
		if l.comparison() {
			name = fmt.Sprintf("%s (pid %d)", comparisonCall, l.PID)
		}
		var err error
		if l.contained() { // first: the record keeps its id until it is gone
			if _, problem := l.docker(10*time.Second, "rm", "-f", "-v"); problem != "" && !strings.Contains(strings.ToLower(problem), "no such container") {
				err = fmt.Errorf("docker did not remove its container %s: %s", l.Container.ID[:12], problem)
			}
		}
		if err == nil {
			err = util.StopRecordedProcess(record)
		}
		if err != nil {
			failed++
			log(name + " is not confirmed ended: " + err.Error())
			continue
		}
		ended++
		line := "ended " + name
		if !util.RecordedFamilyEnded(record) {
			line += ": " + util.UnprovenReason(record)
		}
		for _, s := range util.CutOnRecord(record) {
			line += ". " + s.Name + " may still run: end it yourself"
		}
		if l.comparison() {
			line += ". The ajx that started it is gone, and nothing used its answer"
		} else if l.OnRecord != "" && l.contained() {
			line += ". Its reports are there: `ajx status` names the command that finishes it, but no cleanup can run in its container, which is removed"
		} else if l.OnRecord != "" {
			line += ". Its reports are there: `ajx status` names the command that runs its cleanup"
		} else if l.Stage == "execute" {
			line += ". Its cleanup did not run: look by hand for what it made"
		}
		log(line)
		util.ForgetLeft(l.Token, "")
	}
	return ended, failed
}
