package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

const (
	noVersion     = "unavailable ("
	notComparable = "a part of it is hidden, and ajx cannot compare it (an older ajx made the attempts, this is another checkout, or .ajx-console/settings.key beside the trial file cannot be written; a job that keeps this folder has to keep that file too)"
	reuse         = "The attempts that are in this output folder already are used as they are."
)

// ProductVersions are the versions the product had when the recorded attempts ran.
func ProductVersions(sp M) []string {
	return slices.DeleteFunc(firstVersions(spec.RecordedVersions(sp)), func(v string) bool { return strings.HasPrefix(v, noVersion) })
}

// VersionLine is what a command that starts nothing says about the product's
// version; "" when none is recorded.
func VersionLine(versions []string) string {
	if len(versions) == 0 {
		return ""
	}
	return "Product version when these attempts ran: " + spec.InputList(versions) + ". `ajx run` compares it with today's."
}

func firstVersions(recorded map[string]map[string]spec.Versions) []string {
	var out []string
	for _, attempts := range recorded {
		for _, v := range attempts {
			out = append(out, v.Before)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RefuseToday is an error when the product or the docker runner's image is
// another one today than when the recorded attempts ran. What cannot be compared
// is said through log.
func RefuseToday(ctx context.Context, sp M, log func(string)) error {
	return refuseToday(ctx, sp, log, nil)
}

// RefuseUnsure is RefuseToday for a caller that answers "passed": a version with
// a hidden part that cannot be compared is an error too, a command that gives no
// version any more, and each version
// or image that ajx cannot tell to be today's in a folder that holds an attempt
// of an older ajx. judged are the ids of the attempts the answer is about.
func RefuseUnsure(ctx context.Context, sp M, judged []string, log func(string)) error {
	return refuseToday(ctx, sp, log, judged)
}

func refuseToday(ctx context.Context, sp M, log func(string), judged []string) error {
	err := refuseVersion(ctx, sp, log, judged)
	if err == nil {
		err = refuseImage(ctx, sp, log, judged)
	}
	if err == nil || util.Interrupted(err) {
		return err
	}
	if owed := owedCleanups(util.S(util.Get(sp, "trial", "output_dir"))); owed != nil { // an old image is no reason to leave it
		return spec.Errorf("%s", spec.NameOutput(sp, fmt.Sprintf("%s. The cleanup that is still owed here works: `ajx run <trial> --runs %s --stages %s`",
			err, strings.Join(owed, ","), StopStages)))
	}
	return err
}

// refuseVersion is an error when product_version_cmd prints another version today
// than when the recorded attempts were made: they are no answer about today's
// product. What cannot be compared is said through log. A command that prints
// something new each time says nothing about the product, so it refuses nothing.
func refuseVersion(ctx context.Context, sp M, log func(string), judged []string) error {
	recorded, cmd := spec.RecordedVersions(sp), util.S(util.Get(sp, "trial", "product_version_cmd"))
	if len(recorded) == 0 {
		return nil
	}
	old := olderIn(sp)
	// A version recorded in an old folder can hold a value of a sign-in that is another one today: nothing here knows it then.
	raw := old && len(util.MapOr(sp["auth"])) > 0
	if cmd == "" {
		versions := spec.InputList(firstVersions(recorded))
		if raw {
			versions = util.Redacted
		}
		gone := util.Hide("ajx cannot tell whether the product is still the version of the recorded attempts (" + versions +
			"): product_version_cmd is gone from " + filepath.Base(util.S(sp["path"])))
		if old && len(judged) > 0 {
			return spec.Errorf("use a new output directory: %s, and an older ajx made attempts in this one. Nothing was run or checked again", gone)
		}
		log(gone + ". " + reuse)
		return nil
	}
	marks := Beside(sp, log)
	known := map[string][2]string{} // environment -> version, so that equal cells ask once
	ask := func(cell M, again bool) ([2]string, error) {
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			return [2]string{}, err
		}
		key := util.PyJSON([]any{cell["environment"], cell["agent_configuration"], util.AnyMap(spec.WorkerEnv(sp, cell, auth)), strings.Join(auth.Unset(), "\x00")})
		if v, ok := known[key]; ok && !again {
			return v, nil
		}
		shown, line, err := versionOutside(ctx, sp, cell)
		known[key] = [2]string{shown, line}
		return known[key], err
	}
	var changed, reasons []string
	unfit := map[string]bool{} // no answer for a caller that must be sure
	unsure := map[string][]string{}
	doubt := func(why, id string) {
		if unsure[why] == nil {
			reasons = append(reasons, why)
		}
		unsure[why] = append(unsure[why], id)
	}
	folder := metIn(sp)
	for _, cell := range util.Maps(sp["cells"]) {
		attempts := recorded[util.Str(cell["id"])]
		for _, id := range slices.Sorted(maps.Keys(attempts)) {
			was := attempts[id]
			asked, err := ask(cell, false)
			if err != nil {
				return err
			}
			today := asked[0]
			same, comparable := sameVersion(sp, was.Before, asked[1])
			if today != "" && same {
				today = was.Before
			}
			then, after := util.Hide(was.Before), util.Hide(was.After) // an older ajx recorded what is hidden now
			if raw || strings.Contains(today, util.Redacted) && !strings.Contains(then, util.Redacted) {
				then, after = util.Redacted, util.Redacted
			}
			shown := PyRepr(marks.versionKept(today, asked[1], was.Before, false))
			gives := !strings.HasPrefix(today, noVersion)
			// A command that gave the version here then and gives none now: a product that the setup installs never gave one here.
			unfit[id] = old && (today != was.Before || !gives) || !gives && was.Outside == was.Before
			switch {
			case today == "":
				doubt("ajx cannot ask for it outside an attempt (a container, or an environment that refuses the temp folder)", id)
			case strings.HasPrefix(was.Before, noVersion):
				doubt("it gave no version when they were made", id)
			case strings.HasPrefix(today, noVersion):
				doubt("product_version_cmd gives no version here: "+today, id)
			case !comparable:
				unfit[id] = true
				doubt(notComparable, id)
			case was.Outside != "" && was.Outside != was.Before:
				doubt("the command prints something else outside an attempt (it may read what the setup makes)", id)
			case today == was.Before && (was.After == "" || was.After == was.Before):
			case today == was.Before:
				doubt("it was "+PyRepr(after)+" after the worker, and is "+PyRepr(then)+" again", id)
			case was.Outside == "":
				doubt("it was "+PyRepr(then)+" then, product_version_cmd prints "+shown+" now, and what was recorded is not enough to compare them (an older ajx)", id)
			case folder.versions[today] || slices.ContainsFunc(slices.Collect(maps.Keys(folder.versions)), func(v string) bool { same, _ := sameVersion(sp, v, asked[1]); return same }):
				doubt("it was "+PyRepr(then)+" then and is "+shown+" now, and attempts in this folder met both: the trial itself may install them", id)
			case len(folder.cutVersions) > 0 || was.After != was.Before:
				doubt("it was "+PyRepr(then)+" then and is "+shown+" now, and an attempt in this folder that was cut, failed or had a worker that changes it may be why", id)
			default:
				second, err := ask(cell, true)
				if err != nil {
					return err
				}
				if second[0] != today {
					doubt("product_version_cmd prints something new each time", id)
				} else {
					changed = append(changed, id+": "+PyRepr(util.Hide(was.Before))+" -> "+shown)
				}
			}
		}
	}
	if len(changed) > 0 {
		return spec.Errorf("the attempts in this output folder were made with another version of the product (%s), so they are no answer "+
			"about today's, and nothing was run or checked again; use a new output directory. If product_version_cmd prints more than the "+
			"version, take it out of the trial file and run again: ajx then says that it cannot compare", spec.InputList(changed))
	}
	if left := unfitFor(reasons, unsure, unfit, judged); left != "" {
		return spec.Errorf("use a new output directory: ajx cannot tell whether the product is still the version of %s, so they are no answer "+
			"about today's product, and nothing was run or checked again", left)
	}
	for _, why := range reasons {
		log("ajx cannot tell whether the product is still the version of " + spec.InputList(unsure[why]) + ": " + why + ". " + reuse)
	}
	return nil
}

// olderIn: ajx 1.2.3 or before made an attempt of the folder.
func olderIn(sp M) bool {
	return slices.ContainsFunc(spec.AllAttempts(util.S(util.Get(sp, "trial", "output_dir"))), func(a spec.Attempt) bool {
		record := util.ReadMap(filepath.Join(a.Dir, "environment.json"))
		_, asked := record["product_version_outside"]
		return len(record) > 0 && !asked
	})
}

// unfitFor names the unfit attempts among judged, with each reason; "" for none.
func unfitFor(reasons []string, unsure map[string][]string, unfit map[string]bool, judged []string) string {
	var out []string
	for _, why := range reasons {
		if ids := slices.DeleteFunc(slices.Clone(unsure[why]), func(id string) bool { return !unfit[id] || !slices.Contains(judged, id) }); len(ids) > 0 {
			out = append(out, spec.InputList(ids)+": "+why)
		}
	}
	return strings.Join(out, "; and of ")
}

// met is what attempts of the folder met or may have left on the machine, also
// those that are out of the plan or whose run folder was deleted since
// (matrix-plan.json keeps it).
type met struct {
	versions map[string]bool // of the product
	images   map[string]bool // "name\x00id", in which workers ran
	// the attempts that were cut or failed before ajx asked for them
	cutVersions, cutImages map[string]bool
	given                  []any // marksToKeep
}

func metIn(sp M) met {
	out := util.S(util.Get(sp, "trial", "output_dir"))
	saved := util.MapOr(util.ReadMap(filepath.Join(out, "matrix-plan.json"))["met"])
	m := met{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, marksToKeep(sp, out)}
	for _, v := range util.Strings(saved["versions"]) {
		m.versions[v] = true
	}
	for _, pair := range util.List(saved["images"]) {
		if pair := util.Strings(pair); len(pair) == 2 {
			m.images[pair[0]+"\x00"+pair[1]] = true
		}
	}
	for key, set := range map[string]map[string]bool{"cut_versions": m.cutVersions, "cut_images": m.cutImages} {
		for _, id := range util.Strings(saved[key]) {
			if !exists(filepath.Join(out, "runs", id, "state.json")) {
				set[id] = true
			}
		}
	}
	docker := dockerCells(sp)
	for _, a := range spec.AllAttempts(out) {
		id := filepath.Base(a.Dir)
		record := util.ReadMap(filepath.Join(a.Dir, "environment.json"))
		for _, k := range []string{"before", "outside", "after"} {
			if v := util.S(record["product_version_"+k]); v != "" {
				m.versions[v] = true
			}
		}
		// Only a setup or a worker can install a product.
		stages, setup := util.MapOr(a.State["stages"]), util.Truthy(a.State["setup_started"]) && a.State["preflight_made"] != true
		if _, executed := stages["execute"]; (executed || setup) && util.S(record["product_version_after"]) == "" {
			m.cutVersions[id] = true
		}
		status := func(stage string) any { return util.MapOr(stages[stage])["status"] }
		image := util.ReadMap(filepath.Join(a.Dir, builtin.ImageRecord))
		_, inDocker := docker[a.Cell]
		if ran := util.S(image["id"]); ran != "" {
			m.images[util.S(image["image"])+"\x00"+ran] = true
		} else if setup && (status("prepare") != "done" || inDocker && status("execute") != "done") {
			m.cutImages[id] = true
		}
	}
	return m
}

func (m met) record() M {
	list := func(set map[string]bool) []any { return anyList(slices.Sorted(maps.Keys(set))) }
	images := []any{}
	for _, pair := range slices.Sorted(maps.Keys(m.images)) {
		name, id, _ := strings.Cut(pair, "\x00")
		images = append(images, []any{name, id})
	}
	return M{"versions": list(m.versions), "images": images, "cut_versions": list(m.cutVersions), "cut_images": list(m.cutImages), "given": m.given}
}

// tellOnce: the version command is asked once for each cell.
func tellOnce(text string) {
	if !toldOnce.Swap(true) {
		fmt.Fprintln(os.Stderr, "ajx: "+text)
	}
}

var toldOnce atomic.Bool

// versionOutside is what product_version_cmd prints for a cell outside an
// attempt, in a scratch copy of the starting files (the command may be one of
// them); "" for a cell in a container, and when no such copy can be made (an
// environment refuses some temp folders). With its line, as printedVersion. The error is a stop.
func versionOutside(ctx context.Context, sp, cell M) (shown, line string, err error) {
	profile, cmd := spec.EnvironmentFor(sp, cell), util.S(util.Get(sp, "trial", "product_version_cmd"))
	if profile != nil && profile["backend"] != "local" {
		return "", "", nil
	}
	auth, err := spec.AuthFor(sp, cell, "")
	if err != nil {
		return "", "", nil
	}
	place, err := spec.RunnerFor(sp, cell)
	if err != nil {
		return "", "", nil
	}
	tmp, err := os.MkdirTemp("", "ajx-version-")
	if err != nil {
		return "", "", nil
	}
	defer os.RemoveAll(tmp)
	if _, err := envcheck.ScratchWorkspace(sp, tmp); err != nil {
		return "", "", nil
	}
	pctx, docker := envcheck.PlaceholderCtx(sp, cell, auth, place, tmp), &Outside{Tmp: tmp, Say: tellOnce}
	defer docker.Ends()
	var res M
	if managed, ok := place.(plugin.ManagedRunner); ok && profile != nil {
		if pctx, err = envcheck.EnvironmentCtx(sp, cell, auth, managed, tmp); err != nil {
			return "", "", nil
		}
		res = util.RunShell(ctx, cmd, pctx.Workspace, time.Minute, util.ShellOpts{Env: docker.Guarded(managed.ChildEnv(pctx.CheckEnv, pctx.CommandsUnset())), Raw: true})
	} else {
		pctx.Go, pctx.Raw, pctx.DockerGuard = ctx, true, docker.Guard
		res = plugin.ContextShell(cmd, pctx, 60, "host")
	}
	if ctx.Err() != nil {
		return "", "", util.ErrInterrupted
	}
	shown, line = printedVersion(sp, res, false)
	return shown, line, nil
}
