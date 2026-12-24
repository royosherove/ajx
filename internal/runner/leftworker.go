package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// LeftWorker is a worker, or another agent, that a killed ajx left at work and
// whose reports are gone since: removed, moved or replaced. The copy of its
// launch record in /tmp still names it (util.LeftRecord).
type LeftWorker struct {
	util.LeftRecord
	Path  string
	State string // what util.RecordedWorker says, never util.WorkerHasEnded
}

// LeftWorkers are those that may still run for this output folder and are on no
// record there. None while an ajx is at work in it: that one looks after its own.
func LeftWorkers(output string, named ...string) []LeftWorker {
	files := map[string]LeftWorker{}
	for _, name := range outputNames(output, named) {
		for _, path := range util.LeftFiles(name, "") {
			rec, ok := readLeft(path)
			if _, known := files[rec.Token]; ok && !known {
				files[rec.Token] = LeftWorker{LeftRecord: rec, Path: path}
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	if live, _ := LockRecord(resolvePath(output), named...); live != nil && RecordRuns(live) {
		return nil
	}
	var found []LeftWorker
	known := launchesOnRecord(output)
	for token, left := range files {
		if known[token] {
			continue // `ajx run` ends that one, and `ajx status` tells of it
		}
		if left.State = left.state(); left.State == util.WorkerHasEnded {
			util.ForgetLeft(token, "")
			continue
		}
		found = append(found, left)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].At < found[j].At })
	return found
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

// launchesOnRecord are the tokens of the launches that the output folder itself
// tells of. (Those of a copy too: a run refuses it and says how to take it over.)
func launchesOnRecord(output string) map[string]bool {
	tokens := map[string]bool{}
	for _, path := range append(util.GlobIn(output, "runs/*/*.process.json"), util.GlobIn(output, "synthesis/*.process.json")...) {
		tokens[util.S(util.ReadMap(path)["token"])] = true
	}
	return tokens
}

var containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (l LeftWorker) contained() bool {
	return l.Container != nil && containerID.MatchString(l.Container.ID)
}

// docker runs one docker command about the recorded container.
func (l LeftWorker) docker(args ...string) (said, problem string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append(args, l.Container.ID)...)
	cmd.Env = os.Environ()
	for _, name := range []string{"DOCKER_HOST", "DOCKER_CONTEXT"} {
		if value := l.Container.Env[name]; value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	util.OwnGroup(cmd)
	var out, errText strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errText
	if err := util.Answered(cmd.Run()); err != nil {
		return "", util.OrStr(util.Tail(strings.TrimSpace(errText.String()), 300), err.Error())
	}
	return strings.TrimSpace(out.String()), ""
}

func (l LeftWorker) state() string {
	state := util.RecordedWorker(l.Path)
	if state != util.WorkerHasEnded || !l.contained() {
		return state
	}
	// Only the client on this side has ended. The id is Docker's own: it is never given twice.
	said, problem := l.docker("container", "inspect", "--format", "{{.State.Running}}")
	switch {
	case said == "false", strings.Contains(strings.ToLower(problem), "no such container"):
		return util.WorkerHasEnded
	case said == "true":
		return util.WorkerRuns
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
	var names, unsure []string
	for _, l := range left {
		what, in := "the worker", ""
		if l.Stage != "execute" {
			what = "a model call (" + l.Stage + ")"
		}
		if l.contained() {
			in = ", container " + l.Container.ID[:12]
		}
		names = append(names, fmt.Sprintf("%s of %s, started %s (pid %d%s)", what, l.Run, l.At, l.PID, in))
		if l.State == util.WorkerNotCertain {
			unsure = append(unsure, fmt.Sprintf(" ajx cannot reach pid %d, so this is not certain. If that is another program now (a restart, a "+
				"new container), delete %s and go on.", l.PID, l.Path))
		}
	}
	runs := "STILL RUN"
	if len(unsure) == len(left) {
		runs = "MAY STILL RUN"
	} else if len(left) == 1 {
		runs = "STILL RUNS"
	}
	return fmt.Sprintf("%s %s, with no time limit. The ajx that started it is gone, and its reports in %s were removed, moved or replaced "+
		"since. A start now would be a second one beside it. End it with: %s (or put the moved folder back: `ajx run` then ends it and finishes that attempt).%s", strings.Join(names, ", "), runs, left[0].Output,
		LeftCommand(left, trial, own), strings.Join(unsure, ""))
}

// LeftProblem is LeftText for the output folder of a loaded trial.
func LeftProblem(sp M) string {
	out, own := util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_own_output_dir"])
	return LeftText(LeftWorkers(out, util.S(sp["_output_name"])), util.S(sp["path"]), own == "" || own == out)
}

// EndLeftWorkers ends them, each through its owner, which proves itself with the
// record's token: no process is signalled by its number.
func EndLeftWorkers(output, named string, log func(string)) (ended, failed int) {
	for _, l := range LeftWorkers(output, named) {
		name := fmt.Sprintf("%s of %s (pid %d)", l.Stage, l.Run, l.PID)
		var err error
		if l.contained() { // first: the record keeps its id until it is gone
			if _, problem := l.docker("rm", "-f", "-v"); problem != "" && !strings.Contains(strings.ToLower(problem), "no such container") {
				err = fmt.Errorf("docker did not remove its container %s: %s", l.Container.ID[:12], problem)
			}
		}
		if err == nil {
			err = util.StopRecordedProcess(l.Path)
		}
		if err != nil {
			failed++
			log(name + " is not confirmed ended: " + err.Error())
			continue
		}
		ended++
		line := "ended " + name
		if !util.RecordedFamilyEnded(l.Path) {
			line += ": " + util.UnprovenReason(l.Path)
		}
		if l.Stage == "execute" {
			line += ". Its cleanup did not run: look by hand for what it made"
		}
		log(line)
		util.ForgetLeft(l.Token, "")
	}
	return ended, failed
}
