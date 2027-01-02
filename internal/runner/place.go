package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// An attempt's state names folders, a worker and resources by full paths and
// tokens. A copy of the trial folder (cp -r, a clone) holds the same state, but
// they stay with the folder the attempt was made in. So the state also says
// which folder that is: state["place"] = {run_dir, dev, ino}. A rename keeps
// dev and ino, a copy does not. (Text: an inode can be larger than a float holds.)

// placeOf is the place record of the run folder dir.
func placeOf(dir string) M {
	place := M{"run_dir": resolvePath(dir)}
	if now := spec.Folder(dir); now["ino"] != "" {
		place["dev"], place["ino"], place["born"] = now["dev"], now["ino"], now["born"]
	}
	return place
}

// copyOf: dir is a copy of the folder that place was written in, not that folder.
func copyOf(place M, dir string) bool { return !spec.SameFolder(place, dir) }

// madeIn is the run folder an attempt's state was made in, for a state without
// a place record (an older ajx); "" when it does not say. sp may be nil.
func madeIn(runDir string, state, sp M) string {
	if record := util.S(util.Get(state, "execute", "process_record")); record != "" {
		return resolvePath(filepath.Dir(record))
	}
	for _, key := range []string{"workspace", "config_dir", "home_dir"} {
		if moved := util.S(util.Get(state, "archived", key)); moved != "" {
			return resolvePath(filepath.Dir(moved))
		}
	}
	// Prepared only. The plan names the trial file; an output folder inside the trial folder came along with it.
	plan := util.ReadMap(filepath.Join(filepath.Dir(filepath.Dir(runDir)), "matrix-plan.json"))
	was, is := util.S(plan["trial_file"]), util.S(sp["path"])
	if !util.Truthy(state["paths"]) || was == "" || is == "" {
		return ""
	}
	rel, err := filepath.Rel(filepath.Dir(is), resolvePath(runDir))
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return ""
	}
	return resolvePath(filepath.Join(filepath.Dir(was), rel))
}

// locate compares a run folder with the one its state was made in. from is that
// folder, "" when it is this one; copied: this is not that folder, renamed or moved,
// but a copy of it.
func locate(runDir string, state, sp M) (from string, copied bool) {
	here := resolvePath(runDir)
	place := util.Map(state["place"])
	if ajxsCopy(runDir) {
		return "", false
	}
	if from = util.S(place["run_dir"]); from == "" {
		from = madeIn(runDir, state, sp)
	}
	same := from == "" || resolvePath(from) == here
	copied = !same && state["place"] != "here" // a person says so: see placeProblem
	if util.S(place["ino"]) != "" {
		copied = copyOf(place, runDir)
	}
	if same && !copied {
		from = ""
	}
	return from, copied
}

// MadeElsewhere reports whether the attempt in runDir is a copy: its worker,
// workspace and resources belong to another folder.
func MadeElsewhere(runDir string, state M) bool {
	_, copied := locate(runDir, state, nil)
	return copied
}

// CopiedAttempt is what to say of an unfinished attempt that came along in a copy
// (`cp -r`) of its folder; "": it was made here. Its records name the worker of the
// other folder, which may be healthy: nobody may be told to end that.
func CopiedAttempt(runDir string, state M) string {
	from, copied := locate(runDir, state, nil)
	if !copied || util.S(util.Get(state, "place", "ino")) == "" {
		return "" // an older ajx kept only the path, which does not tell a copy from a folder that was renamed
	}
	here := resolvePath(runDir)
	mine := "Its worker and what its setup made belong to that folder, so there is nothing to stop or clean up here."
	where, next := from, "How it goes there: ajx status '"+strings.ReplaceAll(filepath.Dir(filepath.Dir(from)), "'", `'"'"'`)+"'"
	if from == "" || resolvePath(from) == here {
		where = "another folder that was at this path"
	}
	if where != from || !lexists(from) {
		mine = "That folder is not there now, and its worker may still run."
		next = fmt.Sprintf("Only if this folder took its place: set \"place\" to \"here\" in %s and ask again; status then says "+
			"what is left", filepath.Join(here, "state.json"))
	}
	return fmt.Sprintf("%s is a copy: the attempt was made in %s and was not finished when it was copied. %s %s", filepath.Base(runDir), where, mine, next)
}

// settlePlace finds out whose attempt this is, and lets the archived paths
// lead into this run folder: the archive is always inside it. A workspace that is
// not kept with the reports lies elsewhere, under its own name.
func (r *Run) settlePlace() {
	r.madeIn, r.copied = locate(r.RunDir, r.State, r.Spec)
	if r.copied && util.Map(r.State["place"]) == nil {
		r.State["place"] = M{"run_dir": r.madeIn}
	}
	if archived := util.Map(r.State["archived"]); len(archived) > 0 {
		here := M{}
		for key, path := range archived {
			here[key] = path
			if name := filepath.Base(util.S(path)); key != "workspace" || name == key {
				here[key] = filepath.Join(r.RunDir, name)
			}
		}
		r.State["archived"] = here
	}
}

// placeProblem is why these stages (none: a plain run) must not run on an
// attempt that was made in another folder, or whose folder was moved; nil: they may.
func (r *Run) placeProblem(stages []string) error {
	if err := r.tiedElsewhere(stages); err != nil {
		return err
	}
	if record := filepath.Join(r.RunDir, "execute.process.json"); exists(record) { // what goes on here ends its worker first
		if ajxsCopy(r.RunDir) {
			record = ""
		}
		token := util.S(util.ReadMap(filepath.Join(r.RunDir, "execute.process.json"))["token"])
		for _, path := range util.LeftFiles("", token) {
			if rec, ok := readLeft(path); ok && token != "" {
				l := LeftWorker{LeftRecord: rec, Path: path, OnRecord: record}
				l.State = l.state()
				if own, _ := l.startedBy(util.S(r.Spec["path"])); l.State != util.WorkerHasEnded && !own {
					return spec.Errorf("nothing was run: %s", LeaveText([]LeftWorker{l}))
				}
			}
		}
	}
	return nil
}

func (r *Run) tiedElsewhere(stages []string) error {
	if from := spec.ApartFrom(r.OutDir); from != "" { // its cleanup runs commands of this trial, for a folder that has to be this one, at the path of then
		if !strings.HasPrefix(r.OutDir, spec.StoreOf(spec.KeptFor(from).Reports())+"/") {
			return spec.Errorf("nothing was run: ajx made this copy of %s in another folder than the one of `%s`", r.RunID, util.S(r.Spec["path"]))
		} else if was := util.S(util.Get(r.State, "place", "run_dir")); was != "" && was != filepath.Join(from, "runs", r.RunID) && r.madeIn == "" {
			r.madeIn = was
		}
	}
	if r.madeIn == "" {
		return nil
	}
	kept := util.Truthy(r.State["paths"]) && !r.done("archive")
	environment := util.Truthy(r.State["environment"]) && !cleanupConfirmed(r.State)
	if r.copied {
		if kept || environment || r.teardownRuns(stages) || util.Contains(stages, "release") {
			from := "in " + r.madeIn
			if resolvePath(r.madeIn) == resolvePath(r.RunDir) {
				from = "in another folder that was at this path"
			}
			gone := "Only if that folder is gone and this one took its place"
			if !lexists(r.madeIn) {
				gone = "That folder is not there now. If this is it, only renamed or moved, move it back, or"
			}
			return spec.Errorf("%s was made %s. Its workspace, its worker and what its setup made belong to that folder, so nothing "+
				"was run here. Finish or clean up the attempt there; for attempts of this folder's own, set a new output_dir. "+
				"%s: set \"place\" to \"here\" in %s and run again", r.RunID, from, gone, r.StatePath)
		}
	} else if environment || kept && r.workspaceMoved() {
		advice := "Move the folder back, finish the attempt there, then move it"
		if lexists(r.madeIn) {
			advice = "There is a new folder at the old path: a run that goes on while its folder is renamed finishes there, so look " +
				"there first. If it is not finished there, put this folder back in its place"
		}
		return spec.Errorf("%s was made in %s. The folder was renamed or moved before the attempt was finished, and what it still "+
			"needs is tied to the old path, so nothing was run. %s", r.RunID, r.madeIn, advice)
	}
	checks := util.Contains(stages, "verify") ||
		len(stages) == 0 && isTerminal(r.Status("execute")) && !r.done("verify") && (r.Status("verify") != "interrupted" || r.checksRefused() == "")
	if files := util.S(r.archived()["workspace"]); checks && files != "" && !exists(files) {
		return spec.Errorf("%s was made in %s, and the files its worker left there are not in this folder, so its checks cannot run "+
			"here. Copy them to %s, or set a new output_dir for new attempts", r.RunID, r.madeIn, files)
	}
	return nil
}

// PlaceProblem is why a plain run of the trial would refuse an attempt because
// of the folder it was made in; "": it would not. It writes nothing.
func PlaceProblem(sp M) string {
	plan, _ := spec.RunPlan(sp, nil)
	for _, it := range plan {
		if run, err := loadRun(sp, it.Cell, it.Rep, nil, true); err == nil {
			if err := run.placeProblem(nil); err != nil {
				return err.Error()
			}
		}
	}
	return ""
}

// workspaceMoved: the live workspace lay inside the folder that was renamed, so
// its recorded path leads nowhere, or into a copy that took the old name.
func (r *Run) workspaceMoved() bool {
	workspace := util.S(r.paths()["workspace"])
	was, is := apartAt(r.madeIn, resolvePath(r.RunDir))
	if rel, err := filepath.Rel(was, workspace); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") &&
		lexists(filepath.Join(is, rel)) {
		return true
	}
	return !exists(workspace)
}

// wasIn is the run folder in which the first look at the project was taken, when it is not this one: since then a folder was renamed. madeIn: as locate says.
func wasIn(runDir string, state M, madeIn string) string {
	was := util.OrStr(util.OrStr(util.S(util.Get(state, "place", "was")), madeIn), util.S(util.Get(state, "place", "run_dir")))
	if was != "" && was != resolvePath(runDir) && !ajxsCopy(runDir) { // on record without links: one can stand there now
		return was
	}
	return ""
}

// placeFile lies beside the copies of the reports of an output folder, and says which folder that was (spec/owner.go).
const placeFile = "place.json"

// ownFolder makes sure the run folder is there, so that its place can be told.
func (r *Run) ownFolder() error {
	if !r.copied {
		if err := os.MkdirAll(r.RunDir, 0o755); err != nil {
			return err
		}
		if !ajxsCopy(r.RunDir) && !(r.looks && r.madeIn != "") { // it can go back to its place
			place := placeOf(r.RunDir)
			if was := wasIn(r.RunDir, r.State, r.madeIn); was != "" && r.projectBefore == nil && exists(filepath.Join(r.RunDir, projectFile)) { // the second look at the project is still to come, and the first was not taken here
				place["was"] = was
			}
			r.State["place"] = place
		}
	}
	return nil
}

// ajxsCopy: it lies where ajx keeps its own, so no person made it.
func ajxsCopy(runDir string) bool {
	home := spec.KeptHome()
	return home != "" && strings.HasPrefix(resolvePath(runDir), home+"/")
}
