package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/agentconfig"
	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/ci"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/environments"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// report collects human lines (printed unless JSON) and a JSON document.
type report struct {
	json          bool
	showBanner    bool
	ci            bool            // asked by ajx ci
	ctx           context.Context // once a stop cancelled it, nothing more is printed (nil: no stop)
	cells         []string        // doctor asks only for these cells or model groups (nil: all)
	lines         []string
	doc           util.M
	failedSignIns []failedSignIn // for signs_in in a [[setup]] or [[preflight]] that may make them
	lateSignIns   []string       // failed ones that a run copies before any step
	marks         *runner.Run    // of what the attempts of this folder were given; nil without a trial
}

func newReport(command string, json bool) *report {
	return &report{json: json, doc: util.M{"schema_version": SchemaVersion, "command": command}}
}

func (r *report) line(format string, a ...any) {
	if r.ctx != nil && r.ctx.Err() != nil {
		return // what a stopped check left behind is no answer
	}
	s := fmt.Sprintf(format, a...)
	r.lines = append(r.lines, s)
	if !r.json {
		fmt.Fprintln(Stdout, s)
	}
}

func (r *report) list(key string, v any) {
	r.doc[key] = append(util.List(r.doc[key]), v)
}

func (r *report) emit() {
	if r.json {
		r.doc["lines"] = strs(r.lines)
		emitJSON(r.doc)
	}
}

// skip records one check that --offline did not run.
func (r *report) skip(scope, check, label string, name any) {
	r.line("    SKIPPED (--offline) %s: %s", scope, label)
	r.list("skipped", util.M{"scope": scope, "check": check, "name": name, "reason": "offline"})
}

// doctorUnchecked is doctor's exit code when nothing failed for good and a check
// is left that it could not settle: neither ready (0) nor a problem found (1).
const doctorUnchecked = ci.ExitInconclusive

// uncheck records one check that doctor cannot make: what, for whom, why, and
// what checks it instead. The verdict is then not READY.
func (r *report) uncheck(scope, check, label string, name any, why string) {
	if r.doc["offline"] == true {
		r.skip(scope, check, label, name)
		return
	}
	r.open(scope, check, label, name, why)
}

// open is uncheck for what is known without asking anybody: --offline says it too.
func (r *report) open(scope, check, label string, name any, why string) {
	r.line("    WARNING NOT CHECKED %s: %s. %s", scope, label, why)
	r.list("unchecked", util.M{"scope": scope, "check": check, "name": name, "label": label, "reason": why})
}

// prove records a sign-in that doctor could not prove: one that is there, with
// no word from the provider, or one that AJX has no way to ask (state
// SignInUnknown). The verdict line names it.
func (r *report) prove(scope, harness string, in builtin.SignIn) {
	if in.State != builtin.SignInGiven && in.State != builtin.SignInUnknown {
		return
	}
	r.list("sign_ins_not_proven", util.M{"scope": scope, "harness": harness, "there": in.State == builtin.SignInGiven,
		"reason": util.OrStr(in.Text, "AJX has no way to ask it")})
}

// notProven is what the READY line adds about those sign-ins.
func (r *report) notProven() string {
	names := map[bool][]string{}
	for _, row := range util.Maps(r.doc["sign_ins_not_proven"]) {
		there, name := row["there"] == true, util.S(row["harness"])
		if !util.Contains(names[there], name) {
			names[there] = append(names[there], name)
		}
	}
	text := ""
	if len(names[true]) > 0 {
		text += " Not checked: whether the provider accepts the sign-in of " + strings.Join(names[true], ", ") + " (no model was called)."
	}
	if len(names[false]) > 0 {
		text += " Not checked: whether " + strings.Join(names[false], ", ") + " needs a sign-in and has it " +
			"(AJX has no way to ask; an identity_cmd in its [auth] profile is one)."
	}
	return text
}

// uncheckedList names the open checks in the verdict line, each check once.
func uncheckedList(rows []util.M) string {
	var labels []string
	scopes := map[string][]string{}
	for _, row := range rows {
		label := util.S(row["label"])
		if scopes[label] == nil {
			labels = append(labels, label)
		}
		scopes[label] = append(scopes[label], util.S(row["scope"]))
	}
	for i, label := range labels {
		labels[i] = label + " (" + strings.Join(scopes[label], ", ") + ")"
	}
	return strings.Join(labels, "; ")
}

func cmdDoctor(ns *Namespace) (int, error) {
	return runDoctorMode(ns.Str("trial"), ns.Bool("json"), true, ns.Bool("offline"), splitList(ns.Str("cells"))...)
}

// Doctor runs `ajx doctor` and returns its exit code, lines and document. A
// cancelled ctx stops it, with the programs it started: util.ErrInterrupted.
func Doctor(ctx context.Context, trial string, json bool, cells ...string) (int, []string, util.M, error) {
	r := newReport("doctor", json)
	r.cells = cells
	r.ci = true // ajx ci has asked this of its own output folder, which --output can move
	r.ctx = ctx
	code, err := doctor(trial, r, false)
	return code, r.lines, r.doc, err
}

func runDoctor(trial string, json, showBanner bool) (int, error) {
	return runDoctorMode(trial, json, showBanner, false)
}

// runDoctorMode runs doctor; offline skips every sign-in, identity,
// preflight and container-engine check and never reports readiness.
func runDoctorMode(trial string, json, showBanner, offline bool, cells ...string) (int, error) {
	r := newReport("doctor", json)
	r.cells = cells
	r.showBanner = showBanner && !json
	return WithSignals(func(ctx context.Context) (int, error) {
		r.ctx = ctx
		code, err := doctor(trial, r, offline)
		var stop stopSignal
		if errors.As(context.Cause(ctx), &stop) {
			const message = "ajx: doctor was stopped before it was done; there is no verdict"
			code := 128 + int(stop.sig) // as a program ends that the signal ends
			fmt.Fprintln(Stderr, message)
			if json {
				emitJSON(util.M{"schema_version": SchemaVersion, "command": "doctor", "ok": false, "exit_code": code,
					"error": util.M{"type": "interrupted", "message": message}})
			}
			return code, nil
		}
		if err != nil {
			return code, err
		}
		r.doc["exit_code"] = code
		r.emit()
		return code, nil
	})
}

func yesNo(b bool, no string) string {
	if b {
		return "yes"
	}
	return no
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func doctor(trial string, r *report, offline bool) (int, error) {
	var sp util.M
	var allCells any
	if trial != "" {
		var err error
		sp, err = spec.Load(trial, spec.LoadOpts{})
		if err != nil {
			return 2, err
		}
		plugin.Load(filepath.Dir(util.S(sp["path"])))
		spec.NoteSecrets(sp)
		r.marks = runner.Beside(sp, func(text string) { r.line("NOTE %s", text) })
		if why := runner.MarksLost(sp); why != "" {
			r.line("NOTE %s", why)
		}
		r.doc["trial"] = sp["path"]
		if allCells = sp["cells"]; len(r.cells) > 0 {
			plan, err := spec.RunPlan(sp, r.cells)
			if err != nil {
				return 2, err
			}
			chosen := map[string]bool{}
			for _, item := range plan {
				chosen[util.Str(item.Cell["id"])] = true
			}
			var kept []any
			for _, c := range util.Maps(allCells) {
				if chosen[util.Str(c["id"])] {
					kept = append(kept, c)
				}
			}
			sp["cells"] = kept
		}
	} else {
		plugin.Load("")
		r.doc["trial"] = nil
	}
	if r.showBanner {
		printBanner()
	}
	if offline {
		r.doc["offline"] = true
		r.doc["skipped"] = []any{}
	}
	r.doc["unchecked"] = []any{}
	r.doc["sign_ins_not_proven"] = []any{}
	r.doc["implementation"] = "go"
	r.doc["version"] = ajx.Version
	r.line("go %s (ajx %s)", strings.TrimPrefix(runtime.Version(), "go"), ajx.Version)
	var names []string
	wanted, hostRequired, elsewhere := map[string]bool{}, map[string]bool{}, map[string]string{}
	if sp != nil {
		names = spec.HarnessNames(sp)
		rep := util.S(util.Get(sp, "reporter", "harness"))
		wanted[rep], hostRequired[rep] = true, true
		for _, c := range util.Maps(sp["cells"]) {
			h := util.S(c["harness"])
			wanted[h] = true
			switch rn, err := spec.RunnerFor(sp, c); {
			case err != nil:
				return 1, err
			case util.S(util.Get(spec.EnvironmentFor(sp, c), "backend")) == "container":
				elsewhere[h] = "container"
			case spec.EnvironmentFor(sp, c) != nil:
				elsewhere[h] = "environment"
			case rn.Name() != "local":
				elsewhere[h] = "runner"
			default:
				hostRequired[h] = true
			}
		}
	} else {
		names = plugin.Names("harness")
		for _, n := range names {
			wanted[n], hostRequired[n] = true, true
		}
	}
	ok := doctorCoordinatorChecks.run(r)
	r.doc["harnesses"] = []any{}
	for _, name := range names {
		if !wanted[name] {
			continue
		}
		if !hostRequired[name] {
			switch elsewhere[name] {
			case "container":
				r.line("harness %-14s availability will be checked inside the selected container during prepare", name)
			case "runner":
				r.line("harness %-14s runs where the runner puts it: this machine does not need it", name)
			default:
				r.line("harness %-14s is looked for in the environment of each cell below", name)
			}
			r.list("harnesses", util.M{"name": name, "checked": elsewhere[name]})
			continue
		}
		var h plugin.Harness
		var err error
		if sp != nil {
			h, err = spec.HarnessFor(sp, name)
		} else {
			h, err = plugin.NewHarness(name)
		}
		if err != nil {
			return 1, err
		}
		b := h.Base()
		avail := h.Available()
		probe := plugin.CommandProbe{}
		b.Stop = r.ctx
		if r.ctx.Err() != nil {
			return 1, util.ErrInterrupted
		}
		if avail {
			if probe = plugin.ProbeHarnessVersion(h); r.marks != nil {
				probe.Output = r.marks.ProgramVersion(probe.Output, nil)
			}
		}
		version := probe.Output
		problems := []string{}
		if probe.Checked && !probe.OK {
			problems = append(problems, "version command failed: "+probe.Failure())
			if version == "" {
				version = "unavailable (" + probe.Failure() + ")"
			}
		}
		r.line("harness %-14s installed=%s version=%s verified_live=%s resume=%s clean=%s telemetry: %s",
			name, yesNo(avail, "NO "), util.OrStr(version, "n/a"), pyBool(b.VerifiedLive), pyBool(b.CanResume),
			pyBool(b.CleanSupported), b.TelemetrySummary())
		r.list("harnesses", util.M{"name": name, "checked": "host", "installed": avail, "version": nilIfEmpty(version),
			"verified_live": b.VerifiedLive, "resume": b.CanResume, "reporter": b.CanReport, "clean": b.CleanSupported,
			"telemetry": b.TelemetrySummary(), "version_probe": commandProbeDoc(probe), "problems": strs(problems)})
		for _, problem := range problems {
			r.line("    FAILED %s: %s", name, problem)
		}
		ok = ok && avail && len(problems) == 0
	}
	if sp != nil {
		for _, problem := range otherPluginProblems(sp) {
			r.line("    FAILED %s", problem)
			r.list("trial_problems", problem)
			ok = false
		}
		leads := []any{}
		for _, f := range spec.StartingFiles(sp) {
			word, stops := "WARNING", f.Early || f.Stops && len(util.List(sp["setup"])) == 0
			if stops { // no attempt of this trial would start its worker
				word, ok = "FAILED", false
			} else if f.Cured || f.Calm {
				word = "NOTE"
			}
			r.line("    %s %s", word, f.Text)
			leads = append(leads, util.M{"file": f.File, "text": f.Text, "stops_the_run": stops})
		}
		r.doc["starting_files"] = leads
		warnings := envcheck.ShellSyntaxWarnings(sp)
		for _, w := range warnings {
			r.line("    WARNING %s", w)
		}
		r.doc["shell_syntax_warnings"] = strs(warnings)
		plan, err := spec.RunPlan(sp, nil)
		if err != nil {
			return 1, err
		}
		unreachable := spec.HTTPCheckWarnings(sp, plan)
		for _, w := range unreachable {
			r.line("    WARNING %s", w)
		}
		r.doc["check_warnings"] = strs(unreachable)
		settings := append(spec.CellWarnings(sp, plan), spec.AccountWarnings(sp, plan)...)
		for _, w := range settings {
			r.line("    WARNING %s", w)
		}
		r.doc["cell_warnings"] = strs(settings)
		prefixes := append(spec.RunnerWarnings(sp, plan), runner.PreparedInside(sp, plan)...)
		for _, w := range prefixes {
			r.line("    WARNING %s", w)
		}
		r.doc["runner_warnings"] = strs(prefixes)
		for _, w := range append(append(spec.PortWarnings(sp, plan), spec.ShellWarnings(sp, plan)...), append(append(spec.OutsideLinkWarnings(sp), spec.GitCheckWarnings(sp)...), append(spec.OwnServerWarnings(sp, plan), spec.CargoWarnings(sp, plan)...)...)...) {
			r.line("    WARNING %s", w)
		}
		for _, n := range slices.Concat(spec.SharedHomeNotes(sp, plan), spec.CheckPlaceNotes(sp, plan), spec.LeftOutNotes(sp), spec.FileCheckNotes(sp), spec.OwnNotes(sp, plan)) {
			r.line("    NOTE %s", n)
		}
		tmp := ""
		if runner.BrokenLink(sp) == "" {
			tmp, err = doctorScratch(sp)
		}
		if err != nil {
			return 1, err
		}
		cellsOK := false
		if link := runner.BrokenLink(sp); link != "" { // no copy of the starting files can be made, here or in a run
			r.line("    FAILED starting files: %s is a link that leads nowhere", link)
		} else {
			cellsOK, err = doctorCells(sp, tmp, r, offline)
		}
		if tmp != "" {
			if !removeScratch(tmp) {
				text := "doctor's temporary folder " + tmp + " stays: a part of it cannot be removed, most likely files that a container of a " +
					"[[preflight]] wrote as root. It can hold copies of your starting files. Remove it: `sudo rm -rf " + util.ShellQuote(tmp) + "`"
				r.doc["temporary_folder_left"] = tmp
				if r.line("    WARNING %s", text); r.ctx.Err() != nil {
					fmt.Fprintln(Stderr, "ajx: "+text) // r.line says nothing after a stop
				}
			}
		}
		if err != nil {
			return 1, err
		}
		ok = ok && cellsOK
		if !offline {
			doctorCodexSignIns(sp, r)
		}
		r.doc["verify"] = []any{}
		for _, cmd := range util.Maps(sp["verify"]) {
			r.line("verify  %-10s %s", util.Str(cmd["type"]), util.Str(cmd["name"]))
			r.list("verify", util.M{"type": cmd["type"], "name": cmd["name"], "location": cmd["location"]})
		}
		r.line("workspace_root=%s output_dir=%s", util.Str(util.Get(sp, "trial", "workspace_root")),
			util.Str(util.Get(sp, "trial", "output_dir")))
		r.doc["workspace_root"] = util.Get(sp, "trial", "workspace_root")
		r.doc["output_dir"] = util.Get(sp, "trial", "output_dir")
		r.doc["paths"] = []any{}
		for _, key := range []string{"workspace_root", "output_dir"} {
			path := util.S(util.Get(sp, "trial", key))
			problem := doctorDirectory(path)
			if problem == "" && key == "workspace_root" && !r.ci { // ci asked before
				problem = runner.RootProblem(sp, plan)
			}
			if problem == "" && key == "output_dir" && !r.ci {
				err := runner.LockError(path, util.S(sp["_output_name"]))
				if err == nil {
					err, _ = runner.SecondRun(path, util.S(sp["_output_name"]))
				}
				left, call := runner.LeftProblem(sp)
				if err == nil && left != "" {
					err = errors.New(left)
				}
				if err == nil {
					err = runner.Question(path, false)
				}
				if err == nil {
					for _, line := range runner.HeldElsewhere(sp, false) {
						r.line("    NOTE %s", line)
					}
				}
				if call != "" {
					r.line("    NOTE %s", call)
				}
				if err == nil {
					whole := util.Copy(sp) // the folder may hold attempts of the other cells
					whole["cells"] = allCells
					if err = runner.DoctorOutputError(whole); err == nil {
						err = lostOutside(whole)
					}
					if err == nil && !offline {
						err = runner.RefuseToday(r.ctx, whole, func(line string) { r.line("    NOTE %s", line) })
					}
				}
				if err != nil {
					problem = err.Error() // the words with which the run would refuse
				}
			}
			if problem == "" && key == "output_dir" && !r.ci {
				never, others := runner.AttemptsNotStarted(sp)
				var texts []string
				for _, n := range never {
					texts = append(texts, n.Text())
				}
				if len(texts) > 0 {
					r.doc["never_started"] = strs(texts)
				}
				if len(texts) > 0 && others == 0 {
					problem = "`ajx run` would start no worker here. " + strings.Join(texts, ". ")
				} else {
					for _, text := range texts { // a run goes on with the others
						r.line("    %s", text)
					}
				}
			}
			r.list("paths", util.M{"field": "trial." + key, "path": path,
				"ready": problem == "", "problem": nilIfEmpty(problem)})
			if problem != "" {
				r.line("    FAILED trial.%s: %s", key, problem)
				ok = false
			}
		}
		r.line("Review the declared permissions and TASK identity before running. Model authentication and " +
			"task access are separate. Environment profiles report which restrictions are enforced.")
	}
	if r.ctx.Err() != nil {
		return 1, util.ErrInterrupted // whatever the stopped checks said is no verdict
	}
	if offline {
		// Readiness needs the skipped checks: a passing offline run is not READY.
		notRun := fmt.Sprintf("Sign-in, identity and preflight checks were not run (%d marked SKIPPED above).",
			len(util.List(r.doc["skipped"])))
		r.doc["config_ok"] = ok
		if ok {
			r.doc["ready"] = nil
			r.doc["exit_code"] = 0
			r.line("CONFIG OK, SIGN-IN NOT CHECKED: the configuration checks passed. %s "+
				"Run `ajx doctor` without --offline before `ajx run`.", notRun)
			return 0, nil
		}
		r.doc["ready"] = false
		r.doc["exit_code"] = 1
		r.line("NOT READY (offline): fix the FAILED/PROBLEMS or missing harnesses above. %s", notRun)
		return 1, nil
	}
	r.doc["ready"] = ok
	if left := util.Maps(r.doc["unchecked"]); ok && len(left) > 0 {
		r.doc["ready"] = nil
		r.doc["exit_code"] = doctorUnchecked
		r.line("NOT FULLY CHECKED: doctor could not settle %d check(s) here: %s. Each is marked "+
			"NOT CHECKED above, with what checks it. Decide on those before `ajx run`.", len(left), uncheckedList(left))
		return doctorUnchecked, nil
	}
	if ok {
		r.doc["exit_code"] = 0
		r.line("READY: the checked prerequisites passed. Run only within the authorized scope.%s", r.notProven())
		return 0, nil
	}
	r.doc["exit_code"] = 1
	if hint := r.signsInHint(sp); hint != "" {
		r.line("%s", hint)
	}
	r.line("NOT READY: fix the FAILED/PROBLEMS or missing harnesses above before `ajx run`.")
	return 1, nil
}

// doctorCodexSignIns names, once for each, the Codex sign-in files that the
// trial uses, and says when Codex is likely to renew one in a copy.
func doctorCodexSignIns(sp util.M, r *report) {
	users, copied, order := map[string][]string{}, map[string][]string{}, []string{}
	reporter := util.Copy(util.MapOr(sp["reporter"]))
	reporter["id"], reporter["config"] = "reporter", "clean"
	for _, cell := range append([]util.M{reporter}, util.Maps(sp["cells"])...) {
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			continue // doctorCells reports it
		}
		copier, ok := auth.(plugin.SignInCopier)
		if !ok || plugin.NamedButMissing(auth, auth.Env()) != "" {
			continue
		}
		file, id := copier.SignInSource(), util.Str(cell["id"])
		if users[file] == nil {
			order = append(order, file)
		}
		users[file] = append(users[file], id)
		if util.S(cell["config"]) == "clean" || spec.EnvironmentFor(sp, cell) != nil {
			copied[file] = append(copied[file], id)
		}
	}
	for _, file := range order {
		r.line("Codex sign-in of %s: %s", strings.Join(users[file], ", "), file)
		r.list("codex_sign_ins", util.M{"file": file, "used_by": strs(users[file]), "copied_for": strs(copied[file])})
		if len(copied[file]) == 0 {
			continue
		}
		if due := util.RenewalDue(file); due != "" {
			r.uncheck(strings.Join(copied[file], ", "), "sign_in_renewal", "whether the Codex sign-in stays as it is", nil, due)
		}
	}
}

// doctorScratch makes doctor's scratch folder: in TMPDIR, or in /tmp when an
// environment profile refuses folders there (a system folder, a colon in the
// name) or when a [[preflight]] would start inside a project of the person
// (spec.RootInside). A run makes them in trial.workspace_root, so TMPDIR is no fault.
func doctorScratch(sp util.M) (string, error) {
	var refused error
	for _, parent := range []string{"", "/tmp", "/var/tmp", util.S(util.Get(sp, "trial", "workspace_root"))} {
		tmp, err := os.MkdirTemp(parent, "ajx-doctor-")
		if err != nil && refused != nil {
			continue // not a place for it, or not there yet
		}
		if err != nil {
			return "", err
		}
		if tmp, err = filepath.Abs(tmp); err != nil { // TMPDIR may be relative
			return "", err
		}
		if inside := spec.ForNew(sp, spec.Resolve(tmp)).Project(); inside != "" && len(util.List(sp["preflight"])) > 0 {
			refused = spec.Errorf("a [[preflight]] would start inside %s", inside)
		} else if refused = environmentRefuses(sp, tmp); refused == nil {
			return tmp, nil
		}
		removeScratch(tmp)
	}
	return "", spec.Errorf("doctor cannot make the environment of this trial in its temporary folder; "+
		"set TMPDIR to an ordinary folder: %v", refused)
}

func environmentRefuses(sp util.M, tmp string) error {
	for _, cell := range util.Maps(sp["cells"]) {
		if spec.EnvironmentFor(sp, cell) == nil {
			continue
		}
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			return nil // doctorCells reports it
		}
		rn, err := spec.RunnerFor(sp, cell)
		if err != nil {
			return nil
		}
		if managed, ok := rn.(plugin.ManagedRunner); ok {
			_, err = envcheck.EnvironmentCtx(sp, cell, auth, managed, tmp)
			return err // the answer is about the folder: one cell is enough
		}
	}
	return nil
}

// removeScratch removes doctor's own scratch folder, also what a command left
// read-only in the fresh home it was given (a Go module cache does that). False:
// a part stays, such as files of root from a container of a [[preflight]].
func removeScratch(dir string) bool {
	if os.RemoveAll(dir) == nil {
		return true
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.IsDir() { // never through a link
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir) == nil
}

func why(res util.M) string {
	if util.Truthy(res["timed_out"]) {
		return "timed out"
	}
	if code, isNum := util.Num(res["exit_code"]); !isNum || code != 0 {
		return "exit " + spec.PyStr(res["exit_code"])
	}
	return "credential errors in its output"
}

func envSig(env map[string]string) string {
	keys := util.SortedKeys(env)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(0)
		b.WriteString(env[k])
		b.WriteByte(0)
	}
	return b.String()
}

type cmdGroup struct {
	env       map[string]string
	cells     []string
	tool      []util.M
	ctx       *plugin.Ctx // an environment profile's; nil without one
	container bool        // what runs in the environment cannot run here
	copied    plugin.Auth // whose sign-in a run copies here; nil for none
	elsewhere bool        // the worker runs on another machine or as another user, and the commands run here
	before    string      // what prepare does before the preflight and doctor does not; "" for nothing
}

// Why doctor leaves a check of a cell with an environment profile open, and
// what makes it.
const (
	whyContainer = "Only the container can answer, and doctor does not start it. The run does not ask it either: " +
		"add a [[preflight]] that asks it, and no worker starts when it fails"
	whyContainerRuns = "It runs inside the container, which doctor does not start. `ajx run` runs it in prepare, " +
		"and starts no worker when it fails"
	whyTokenRuns = "Its text, or that of a file that it names, has $AJX_RUN_TOKEN, so it may make something that only the cleanup of an attempt " +
		"removes. `ajx run` runs it in each attempt, right before the worker, and starts no worker when it fails"
	whyTokenLate = ". There are several cells: the preflight of a later one runs only when its turn comes, after the workers of earlier ones were paid for"
	whyLater     = "`ajx run` asks again in prepare, when that is done, and writes the answer to environment.json; " +
		"the worker starts either way"
	whyElsewhere = "Only the place where the worker runs can answer (this machine, if the runner stays on it). The run does not ask it either: " +
		"ask it there by hand"
	whyAsk           = "The run does not ask it either. An `identity_cmd` in the [auth] profile makes doctor ask it"
	copiesFirst      = "a run first copies the sign-in of this auth profile"
	whyPreflightHere = "It passed on this machine, and the worker runs elsewhere. Ask it there by hand; when it is " +
		"about this machine, or reaches the other side itself (ssh host ...), write location = \"host\" in it"
	whyReport = "The run does not ask it again: without this sign-in the workers run and the report fails"
)

// signsInHint is the way out for a trial whose own step makes the sign-ins that
// failed; "" when none can. It keeps the names that the steps give already.
func (r *report) signsInHint(sp util.M) string {
	var names, words []string
	host := ""
	for _, key := range []string{"preflight", "setup"} {
		for _, cmd := range util.Maps(sp[key]) {
			names = append(names, spec.SignInsOf(cmd)...)
		}
	}
	mends := false
	for _, f := range r.failedSignIns {
		if util.Contains(r.lateSignIns, f.name) {
			continue // a clean cell of the same auth profile gets its copy before any step
		}
		mends = true
		names = append(names, f.name)
		if f.hostOnly {
			host = " A step makes the reporter's sign-in only with `location = \"host\"`."
		}
	}
	if !mends {
		return ""
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			words = append(words, strconv.Quote(name))
		}
	}
	value := strings.Join(words, ", ")
	if len(words) > 1 {
		value = "[" + value + "]"
	}
	return "A sign-in failed here, and this trial has a [[setup]] or [[preflight]]. If that step makes the sign-in, " +
		"write `signs_in = " + value + "` in it: doctor then calls that sign-in NOT CHECKED, and `ajx ci` goes on when nothing else failed." + host
}

// failedSignIn is a sign-in that failed: its name for signs_in, and whether
// only a step on this machine can make it.
type failedSignIn struct {
	name     string
	hostOnly bool
}

// signInFirst is what a run does to make the sign-in called name before anyone
// needs it, and doctor does not do: a [[preflight]] or [[setup]] that names it
// in signs_in. name is an auth profile, or taskSignIn. A step that does not name
// it is no reason to go on after a failed sign-in: most only prepare files, and
// the workers would be paid for nothing. may says whether a step is there that
// could say it. hostOnly leaves out what runs inside an environment.
func signInFirst(sp util.M, name string, hostOnly bool) (first string, may bool) {
	for _, key := range []string{"preflight", "setup"} {
		for _, cmd := range util.Maps(sp[key]) {
			if hostOnly && util.S(cmd["location"]) != "host" {
				continue
			}
			may = true
			if first == "" && util.Contains(spec.SignInsOf(cmd), name) {
				first = "a run first does a [[" + key + "]] that makes this sign-in"
			}
		}
	}
	return first, may
}

// taskSignIn names the account of [task] identity_cmd in signs_in.
const taskSignIn = "task"

// signInFailed notes a failed sign-in: the verdict names the way out when the
// trial has a step that may make it.
func (r *report) signInFailed(sp util.M, name string, hostOnly bool) {
	if first, may := signInFirst(sp, name, hostOnly); !may && hostOnly {
		r.lateSignIns = append(r.lateSignIns, name) // no step here can make it for the reporter
	} else if may && first == "" {
		r.failedSignIns = append(r.failedSignIns, failedSignIn{name, hostOnly})
	}
}

// savedSignInEnv is env with the sign-in that a run copies, where it lies now.
// ok is false when the auth type does not say where.
func savedSignInEnv(auth plugin.Auth, env map[string]string) (_ map[string]string, ok bool) {
	saved, ok := auth.(interface{ SavedSignInEnv() map[string]string })
	if !ok {
		return env, false
	}
	return util.MergeEnv(env, saved.SavedSignInEnv()), true
}

// onlyEnvironments reports whether no cell works on this machine outside every environment.
func onlyEnvironments(sp util.M) bool {
	for _, cell := range util.Maps(sp["cells"]) {
		if spec.EnvironmentFor(sp, cell) == nil {
			return false
		}
	}
	return true
}

// onlySavedSignInMissing: Problems is about a file that a sign-in writes, not
// about the configuration.
func onlySavedSignInMissing(auth plugin.Auth) bool {
	return auth.Base().StagesSignIn && len(plugin.Problems(auth.Base(), auth.Env())) == 0
}

// savedSignInMissing: the missing file is still among problems, which may hold
// other faults of the cell too.
func savedSignInMissing(auth plugin.Auth, problems []string) bool {
	if !onlySavedSignInMissing(auth) {
		return false
	}
	for _, p := range auth.Problems(nil) {
		if util.Contains(problems, p) {
			return true
		}
	}
	return false
}

// doctorTools asks the declared starting tools of an environment profile as
// prepare does, before anything else runs there: without a required one the
// run stops. Only the container can answer for its own. Cells that share an
// environment here share the answers in asked: each run asks once in a fresh one.
func doctorTools(ctx context.Context, r *report, id string, profile util.M, managed plugin.ManagedRunner, pctx *plugin.Ctx, offline bool, asked map[string]util.M) (problems []string, err error) {
	for _, tool := range util.Maps(profile["tools"]) {
		name, required := util.Str(tool["name"]), util.Truthy(tool["required"])
		switch {
		case offline:
			r.skip(id, "tool", "tool "+name, name)
		case util.S(profile["backend"]) != "local":
			if required {
				r.uncheck(id, "tool", "tool "+name, name, whyContainerRuns)
			}
		default:
			key := pctx.Workspace + "\x00" + name
			res := asked[key]
			if res == nil {
				if res, err = environments.AskTool(ctx, util.Strings(tool["argv"]), pctx.Workspace, managed.ChildEnv(pctx.Env, pctx.UnsetEnv)); err != nil {
					return nil, err
				}
				asked[key] = res
			}
			code, isNum := util.Num(res["exit_code"])
			if !util.Truthy(res["timed_out"]) && isNum && code == 0 {
				r.line("    tool %s: ok", name)
			} else if !required {
				r.line("    tool %s: unavailable (%s), not required", name, why(res))
			} else {
				r.line("    FAILED required tool %s: %s", name, why(res))
				problems = append(problems, "required tool "+name+" failed: "+why(res))
			}
		}
	}
	return problems, nil
}

// signInAsk is one question: who an agent signs in as.
type signInAsk struct {
	builtin.SignInQuery
	identityEnv map[string]string
	identity    func(plugin.Auth, map[string]string) plugin.CommandProbe
}

// there is the answer for a worker that runs elsewhere: nothing is asked on
// this machine, whose own sign-in says nothing about that place, good or bad.
func (q signInAsk) there() builtin.SignIn {
	own := builtin.AsksOwnStatus(q.Auth)
	q.Run = nil
	in := builtin.SignInOf(q.SignInQuery)
	if plugin.AsksIdentity(q.Auth, q.Env) && !(own && in.State == builtin.SignInGiven) {
		return builtin.SignIn{State: builtin.SignInOpen}
	}
	if in.State == builtin.SignInUnknown {
		return builtin.SignIn{State: builtin.SignInOpen} // nobody asked that place
	}
	return in
}

// ask runs the identity command of the auth profile when it has one, and else
// says what AJX knows about the agent's own sign-in. ready is false when the
// profile already reports a problem: then that is the answer.
func (q signInAsk) ask(ready bool) (plugin.CommandProbe, builtin.SignIn) {
	probe, in := q.asked(ready)
	probe.Output = q.Said(probe.Output) // what says that a sign-in failed stays: authProbeFailure needs it
	if in.State == builtin.SignInOut || in.State == builtin.SignInOpen && in.Text != "" {
		in.Text += q.NotUsed(true)
	}
	return probe, in
}

func (q signInAsk) asked(ready bool) (plugin.CommandProbe, builtin.SignIn) {
	if name := q.PaysFirst(); name != "" {
		return plugin.CommandProbe{}, builtin.SignIn{State: builtin.SignInGiven, Text: name + " is set, and goes before the account that identity_cmd asks for"}
	}
	own := builtin.AsksOwnStatus(q.Auth)
	if own {
		known := q.SignInQuery
		known.Run = nil
		if in := builtin.SignInOf(known); in.State == builtin.SignInGiven {
			if q.Harness.Name() == "kiro-cli" {
				in = builtin.SignInOf(q.SignInQuery) // its saved login goes before a key
			}
			return plugin.CommandProbe{}, in // a key: the status command knows only the saved sign-in
		}
	}
	probe := q.identity(q.Auth, q.identityEnv)
	switch {
	case probe.Checked && own && builtin.SaysSignedOut(probe.Output):
		return plugin.CommandProbe{}, builtin.SignIn{State: builtin.SignInOut, Text: "not signed in, says its own status command"}
	case probe.Checked && own && authProbeFailure(probe) == "":
		return probe, builtin.SignIn{State: builtin.SignInGiven, Text: "signed in, says its own status command"}
	case probe.Checked:
		in := builtin.AskedAWS(q.SignInQuery, authProbeFailure(probe) != "")
		if in.State == builtin.SignInOpen {
			probe = plugin.CommandProbe{}
		}
		return probe, in
	case !ready:
		return probe, builtin.SignIn{State: builtin.SignInNone}
	}
	return probe, builtin.SignInOf(q.SignInQuery)
}

// doctorAgent looks for the agent's program where prepare will look for it: with
// an agent configuration on the caller's PATH, and else on the PATH of the
// environment. A step before that may install it: before names the step.
func doctorAgent(ctx context.Context, sp, cell util.M, h plugin.Harness, managed plugin.ManagedRunner, pctx *plugin.Ctx, under, mayInstall string, said func(string) string) (path, before, problem string, err error) {
	binary := h.Base().BinaryName
	if spec.AgentConfigurationFor(sp, cell) != nil {
		path, _, err := agentconfig.Check(pctx, h, util.S(util.Get(sp, "trial", "workspace_root")), util.S(util.Get(sp, "task", "fixture_dir")))
		if util.Interrupted(err) {
			return "", "", "", err
		} else if err != nil {
			return "", "", err.Error(), nil
		}
		return path, "", "", nil
	}
	env := managed.ChildEnv(pctx.CheckEnv, pctx.UnsetEnv)
	ask := func(argv ...string) (util.M, error) { return environments.AskTool(ctx, argv, pctx.Workspace, env) }
	res, err := ask("command", "-v", binary)
	if err != nil {
		return "", "", "", err
	}
	if code, isNum := util.Num(res["exit_code"]); !isNum || code != 0 {
		own := []string{} // the folders of the environment that hold more than what a run puts there
		for _, dir := range filepath.SplitList(env["PATH"]) {
			if !strings.HasPrefix(dir, pctx.HomeDir+"/") {
				own = append(own, dir)
			}
		}
		problem = agentMissing(binary, "the PATH that this environment gives the worker", strings.Join(own, ":"), under)
		return "", mayInstall, problem, nil
	}
	path = strings.TrimSpace(util.S(res["stdout"]))
	if argv := h.Base().VersionArgv; len(argv) > 0 && argv[0] == binary { // another program says nothing about this one
		res, err := ask(append([]string{binary}, argv[1:]...)...)
		if err != nil {
			return "", "", "", err
		}
		if code, isNum := util.Num(res["exit_code"]); !isNum || code != 0 || util.Truthy(res["timed_out"]) {
			said := said(util.OneLine(util.OrStr(util.HideTail(util.S(res["stderr"]), 4000), util.HideTail(util.S(res["stdout"]), 8000)), 200))
			return "", mayInstall, fmt.Sprintf("%s is there and does not start in this environment (%s: %s)", path, why(res), said), nil
		}
	}
	return path, "", "", nil
}

// agentMissing says where the program is not, and the line that cures it.
func agentMissing(binary, where, path, under string) string {
	text := fmt.Sprintf("%s is not on %s (%s)", binary, where, path)
	if found := util.Which(binary); found != "" && !strings.Contains(binary, "/") {
		if found, err := filepath.Abs(found); err == nil {
			return fmt.Sprintf("%s. Yours is %s: add PATH = \"%s:%s\" %s", text, found, filepath.Dir(found), path, under)
		}
	}
	return text + ". Install it, or add its folder to PATH " + under
}

// pathSetting is where the PATH of a cell is written: the later one wins.
func pathSetting(cell util.M, auth plugin.Auth) string {
	if _, set := auth.Env()["PATH"]; set {
		return "in the env of [auth." + auth.Base().Profile + "]"
	}
	if _, set := util.MapOr(cell["env"])["PATH"]; set {
		return "in the env of this cell"
	}
	return "under [env]"
}

// plainAgent is why a worker without an environment profile cannot start. ajx
// finds the program from its own folder and PATH, but the worker starts in its
// workspace, with the PATH of the trial.
func plainAgent(h plugin.Harness, env map[string]string, ws, under string, run func(dir string, env map[string]string, argv ...string) plugin.CommandProbe, said func(string) string) string {
	binary := h.Base().BinaryName
	if binary == "" || util.Which(binary) == "" || filepath.IsAbs(binary) {
		return "" // the line of the agent above says it
	}
	if strings.Contains(binary, "/") {
		if util.WhichIn(filepath.Join(ws, binary), env) == "" {
			return binary + " is not a program among the starting files: the worker looks for it from its own folder. Write its full path"
		}
		return ""
	}
	found := util.WhichIn(binary, env)
	if found == "" {
		return agentMissing(binary, "the PATH that this trial gives the worker", env["PATH"], under)
	}
	if argv := h.Base().VersionArgv; len(argv) > 0 && argv[0] == binary && env["PATH"] != os.Getenv("PATH") {
		if p := run(ws, env, argv...); !p.OK {
			return fmt.Sprintf("%s is there and does not start with the PATH that this trial gives the worker (%s: %s)", found, p.Failure(), said(util.OneLine(p.Output, 200)))
		}
	}
	return ""
}

// failedHere words an answer that a run may not get: how it failed, what it
// printed and what comes first in a run.
func failedHere(failure, output, first string) string {
	if output = util.OneLine(output, 200); output != "" {
		failure += ": " + output
	}
	return "It failed here (" + failure + "), but " + first
}

// pythonAuthProblems is the one auth problem that is a fault of the
// configuration, not of the sign-in, so --offline keeps it: an auth type
// from a Python plugin, which this CLI cannot load.
func pythonAuthProblems(auth plugin.Auth) []string {
	if strings.HasPrefix(plugin.Source("auth", auth.Name()), "python:") {
		return auth.Problems(nil)
	}
	return nil
}

// doctorCells ports _doctor_cells: per cell model credentials, the worker's
// tool-shell identity and env warnings; then per distinct verify/teardown
// environment, the same identity under /bin/sh and the [[preflight]] results.
func doctorCells(sp util.M, tmp string, r *report, offline bool) (bool, error) {
	ctx, said := r.ctx, r.marks.Answer
	ok := true
	memo, toolAnswers := map[string]any{}, map[string]util.M{}
	docker := &runner.Outside{Tmp: tmp, Say: func(text string) { r.line("    %s", text) }}
	defer docker.Ends()
	once := func(key string, fn func() any) any {
		if v, seen := memo[key]; seen {
			return v
		}
		v := fn()
		memo[key] = v
		return v
	}
	probeAuth := func(auth plugin.Auth, env map[string]string) plugin.CommandProbe {
		return once("auth\x00"+auth.Base().Harness+"\x00"+auth.Base().Profile+"\x00"+envSig(env), func() any {
			auth.Base().Stop = ctx
			return plugin.ProbeAuthIdentity(auth, env)
		}).(plugin.CommandProbe)
	}
	run := func(dir string, env map[string]string, argv ...string) plugin.CommandProbe {
		return once("run\x00"+dir+"\x00"+strings.Join(argv, "\x00")+"\x00"+envSig(env), func() any {
			return plugin.ProbeCommandIn(ctx, dir, argv, 30*time.Second, env)
		}).(plugin.CommandProbe)
	}
	var groupOrder []string
	groups := map[string]*cmdGroup{}
	rep := util.MapOr(sp["reporter"])
	reporterCell := util.M{"id": "reporter", "harness": rep["harness"], "auth": rep["auth"]}
	reporterAuth, err := spec.AuthFor(sp, reporterCell, "")
	if err != nil {
		return false, err
	}
	r.line("reporter harness=%s model=%s auth=%s", util.Str(rep["harness"]), util.OrStr(util.S(rep["model"]), "harness default"),
		reporterAuth.Base().Profile)
	var reporterProblems []string
	reporterProbe := plugin.CommandProbe{}
	var reporterSignIn builtin.SignIn
	reporterKept := ""
	if offline {
		r.skip("reporter", "sign_in", "model sign-in and credentials", nil)
		r.skip("reporter", "model_identity", "model identity", nil)
		reporterProblems = pythonAuthProblems(reporterAuth)
	} else {
		reporterProblems = plugin.Problems(reporterAuth, reporterAuth.Env())
		h, err := spec.HarnessFor(sp, util.S(rep["harness"]))
		if err != nil {
			return false, err
		}
		// As a report call: a clean cell on this machine, without the trial's [env].
		bare := util.Copy(sp)
		delete(bare, "env")
		at := envcheck.PlaceholderCtx(bare, util.M{"config": "clean"}, reporterAuth, nil, filepath.Join(tmp, "reporter"))
		withheld := plugin.WithheldFrom(at, at.Env)
		env, _ := savedSignInEnv(reporterAuth, util.ChildEnv(plugin.AuthEnv(reporterAuth), append(withheld, reporterAuth.Unset()...)))
		if err := os.MkdirAll(filepath.Join(tmp, "reporter"), 0o700); err != nil {
			return false, err
		}
		ask := signInAsk{SignInQuery: builtin.SignInQuery{Harness: h, Auth: reporterAuth, Clean: true, Env: envcheck.Effective(envcheck.WorkerView(bare, h, reporterAuth, at)),
			Binary: h.Base().BinaryName, Dir: filepath.Join(tmp, "reporter"), Run: run, Kept: plugin.Kept(reporterAuth, withheld), Said: said}, identityEnv: env, identity: probeAuth}
		if known := ask.SignInQuery; len(reporterProblems) > 0 && onlySavedSignInMissing(reporterAuth) {
			if known.Run = nil; builtin.SignInOf(known).State == builtin.SignInGiven {
				reporterProblems = nil // a key: it needs no saved sign-in
			}
		}
		reporterProbe, reporterSignIn = ask.ask(len(reporterProblems) == 0)
		reporterKept = ask.NotUsed(false)
		r.prove("reporter", h.Name(), reporterSignIn)
	}
	reporterName, hostOnly := reporterAuth.Base().Profile, onlyEnvironments(sp)
	first, _ := signInFirst(sp, reporterName, hostOnly)
	if len(reporterProblems) > 0 && first != "" && onlySavedSignInMissing(reporterAuth) && !offline {
		r.uncheck("reporter", "sign_in", "saved sign-in", nil, failedHere(strings.Join(reporterProblems, "; "), "", first)+". "+whyReport)
		reporterProblems = nil
	}
	if failure := authProbeFailure(reporterProbe); failure != "" && first != "" {
		r.uncheck("reporter", "model_identity", "model sign-in", nil, failedHere(failure, reporterProbe.Output, first)+". "+whyReport)
	} else if failure != "" {
		reporterProblems = append(reporterProblems, "model identity check failed: "+failure)
		r.signInFailed(sp, reporterName, hostOnly)
	}
	switch reporterSignIn.State {
	case builtin.SignInOpen:
		r.uncheck("reporter", "model_identity", "model sign-in", nil, reporterSignIn.Text+". "+whyAsk)
	case builtin.SignInOut:
		if first != "" {
			r.uncheck("reporter", "model_identity", "model sign-in", nil, failedHere(reporterSignIn.Text, "", first)+". "+whyReport)
		} else {
			reporterProblems = append(reporterProblems, "model sign-in: "+reporterSignIn.Text)
			r.signInFailed(sp, reporterName, hostOnly)
		}
	case builtin.SignInGiven, builtin.SignInShown:
		if text := util.OrStr(reporterProbe.Output, reporterSignIn.Text); text != "" {
			r.line("    harness auth identity (model credentials): %s", text+reporterKept)
		}
	}
	if len(reporterProblems) > 0 {
		r.line("    PROBLEMS: %s", spec.ReprList(reporterProblems))
		ok = false
		if onlySavedSignInMissing(reporterAuth) {
			r.signInFailed(sp, reporterName, hostOnly)
		}
	}
	r.doc["reporter"] = util.M{"harness": rep["harness"], "model": rep["model"], "auth": reporterAuth.Base().Profile,
		"problems": strs(reporterProblems), "auth_identity_probe": commandProbeDoc(reporterProbe)}
	identCmd := util.S(util.Get(sp, "task", "identity_cmd"))
	ws, err := envcheck.ScratchWorkspace(sp, tmp)
	if err != nil {
		return false, err
	}
	r.doc["cells"] = []any{}
	preflight := util.Maps(sp["preflight"])
	signs, _ := signInFirst(sp, taskSignIn, false)
	mayInstall := ""
	if len(util.List(sp["setup"])) > 0 {
		mayInstall = "a run first does [[setup]], which may install it"
	} else if len(preflight) > 0 {
		mayInstall = "a run first does [[preflight]], which may install it"
	}
	inside := func(cmd util.M) bool { return util.OrStr(util.S(cmd["location"]), "environment") == "environment" }
	addGroup := func(env map[string]string, cell util.M, tool util.M, pctx *plugin.Ctx, container, unsigned, elsewhere bool) {
		key := envSig(env)
		if elsewhere {
			key += "\x00elsewhere"
		}
		if groups[key] == nil {
			groups[key] = &cmdGroup{env: env, ctx: pctx, container: container, elsewhere: elsewhere}
			if unsigned {
				groups[key].before = copiesFirst
				groups[key].copied, _ = spec.AuthFor(sp, cell, "")
			}
			groupOrder = append(groupOrder, key)
		}
		if pctx != nil && groups[key].before == "" && spec.AgentConfigurationFor(sp, cell) != nil {
			groups[key].before = "a run first installs the agent configuration of this cell"
		}
		groups[key].cells = append(groups[key].cells, util.Str(cell["id"]))
		groups[key].tool = append(groups[key].tool, tool)
	}
	for _, cell := range util.Maps(sp["cells"]) {
		if ctx.Err() != nil {
			return false, util.ErrInterrupted
		}
		cellDoc := util.M{"id": cell["id"], "harness": cell["harness"], "model": cell["model"], "config": cell["config"]}
		var cellProblems []string
		harness, err := spec.HarnessFor(sp, util.S(cell["harness"]))
		if err != nil {
			return false, err
		}
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			return false, err
		}
		rn, err := spec.RunnerFor(sp, cell)
		if err != nil {
			return false, err
		}
		probs := pythonAuthProblems(auth)
		if !offline {
			probs = plugin.Problems(auth, spec.WorkerEnv(sp, cell, auth))
			for _, name := range plugin.OnlyThere(auth, spec.WorkerEnv(sp, cell, auth)) {
				r.uncheck(util.Str(cell["id"]), "required_env", "variable "+name+" where the worker runs", name, "It has no value on this machine. "+whyElsewhere)
			}
		}
		probs = append(probs, pythonPluginProblems(sp, cell)...)
		dropped, lateMounts := spec.SettingProblems(sp, cell), spec.MissingMounts(sp, cell)
		if why, _ := spec.ReporterKeyProblem(sp, nil); why != "" {
			dropped = append(dropped, why)
		}
		if len(util.List(sp["setup"]))+len(preflight) == 0 {
			dropped, lateMounts = append(dropped, lateMounts...), nil
		}
		profile := spec.EnvironmentFor(sp, cell)
		model := util.OrStr(util.S(cell["model"]), "harness default")
		id := util.Str(cell["id"])
		var managed plugin.ManagedRunner
		var pctx *plugin.Ctx
		agentPath := harness.Base().BinaryName
		noAgent := func(problem string) {
			r.line("    FAILED agent program: %s", problem)
			cellProblems, ok = append(cellProblems, "agent program: "+problem), false
		}
		if profile != nil {
			r.line("cell %-16s harness=%s model=%s", util.Str(cell["id"]), util.Str(cell["harness"]), model)
			r.line("    environment=%s backend=%s agent_configuration=%s", util.OrStr(util.S(cell["environment"]), "ajx-local"),
				util.Str(profile["backend"]), util.OrStr(util.S(cell["agent_configuration"]), "legacy clean settings"))
			managed, _ = rn.(plugin.ManagedRunner)
			if managed == nil {
				return false, fmt.Errorf("environment profile of cell %s needs an environment runner, got %s", id, rn.Name())
			}
			if pctx, err = envcheck.EnvironmentCtx(sp, cell, auth, managed, tmp); err != nil {
				return false, err
			}
			pctx.Go = ctx
			healthy, probe := true, util.M{}
			backendSkipped := offline && util.S(profile["backend"]) != "local"
			if backendSkipped {
				r.skip(id, "backend_prerequisites", "container backend prerequisites and bind-mount probe", nil)
			} else {
				check := managed.Doctor(&plugin.Ctx{Go: ctx, Spec: sp, Cell: cell})
				healthy = util.S(check["status"]) == "available"
				r.line("    backend prerequisites: %s", map[bool]string{true: "available", false: "FAILED"}[healthy])
				probe = util.MapOr(check["mount_probe"])
				switch util.S(probe["status"]) {
				case "ok":
					r.line("    workspace bind-mount probe: ok (%s)", spec.PyStr(probe["workspace_root"]))
				case "skipped":
					r.line("    workspace bind-mount probe: skipped (%s)", spec.PyStr(probe["reason"]))
				default:
					if len(probe) > 0 {
						r.line("    workspace bind-mount probe: FAILED (%s)", spec.PyStr(probe["workspace_root"]))
					}
				}
				if e := util.Str(check["error"]); e != "" && util.Truthy(check["error"]) {
					r.line("    %s", e)
					cellProblems = append(cellProblems, e)
				}
			}
			ok = ok && healthy
			r.line("    Profile schema and adapter controls validated. Runtime inventory and permissions " +
				"are checked during prepare.")
			r.line("    Setup/teardown use their declared location; verification defaults to the host.")
			missing, err := doctorTools(ctx, r, id, profile, managed, pctx, offline, toolAnswers)
			if err != nil {
				return false, err
			}
			cellProblems, ok = append(cellProblems, missing...), ok && len(missing) == 0
			if err := runner.EnvironmentFixture(sp, filepath.Join(util.S(util.Get(sp, "trial", "workspace_root")), "attempt")); err != nil {
				r.line("    FAILED starting files: %s", err)
				cellProblems, ok = append(cellProblems, "starting files: "+err.Error()), false
			}
			if util.S(profile["backend"]) != "local" {
				r.uncheck(id, "harness", "agent program", agentPath, "Only the image can tell whether it holds "+agentPath+
					". `ajx run` looks for it in prepare, and starts no worker without it")
			} else {
				path, before, problem, err := doctorAgent(ctx, sp, cell, harness, managed, pctx, pathSetting(cell, auth), mayInstall, said)
				if err != nil {
					return false, err
				}
				switch {
				case problem == "":
					agentPath = path
					r.line("    agent program in this environment: %s", path)
				case before != "":
					r.uncheck(id, "harness", "agent program", agentPath, failedHere(problem, "", before)+
						". `ajx run` looks again after that, and starts no worker without it")
				default:
					noAgent(problem)
				}
			}
			cellDoc["environment"] = util.OrStr(util.S(cell["environment"]), "ajx-local")
			cellDoc["backend"] = profile["backend"]
			cellDoc["agent_configuration"] = cell["agent_configuration"]
			cellDoc["backend_prerequisites"] = map[bool]string{true: "available", false: "failed"}[healthy]
			if backendSkipped {
				cellDoc["backend_prerequisites"] = "skipped"
			}
			cellDoc["mount_probe"] = nilIfEmptyMap(probe)
		} else {
			pctx = envcheck.PlaceholderCtx(sp, cell, auth, rn, tmp)
			pctx.Go = ctx
		}
		unsigned := auth.Base().StagesSignIn && (profile != nil || util.S(cell["config"]) == "clean")
		ws := ws
		if profile != nil {
			ws = pctx.Workspace
		}
		if profile != nil && util.S(profile["backend"]) != "local" {
			// Nothing here can stand in for the container: its files, programs and network answer.
			env := managed.ChildEnv(pctx.CheckEnv, pctx.CommandsUnset())
			if offline {
				r.skip(id, "sign_in", "model sign-in and credentials", nil)
				r.skip(id, "model_identity", "model identity", nil)
				if identCmd != "" {
					r.skip(id, "task_identity", "task identity", nil)
				}
			} else {
				inside := managed.ChildEnv(pctx.Env, pctx.UnsetEnv)
				ask := signInAsk{SignInQuery: builtin.SignInQuery{Harness: harness, Auth: auth, Clean: true, Env: inside, Args: util.Strings(cell["args"])}}
				if in := ask.there(); in.State == builtin.SignInOpen {
					r.uncheck(id, "model_identity", "model sign-in", nil, whyContainer)
				} else {
					r.line("    harness auth identity (model credentials): %s", util.OrStr(in.Text, "n/a"))
					r.prove(id, harness.Name(), in)
				}
				if identCmd != "" {
					r.uncheck(id, "task_identity", "task identity", nil, whyContainer)
				}
			}
			probs = append(probs, dropped...)
			if len(probs) > 0 {
				r.line("    PROBLEMS: %s", spec.ReprList(probs))
				ok = false
				if savedSignInMissing(auth, probs) {
					r.lateSignIns = append(r.lateSignIns, auth.Base().Profile)
				}
			}
			addGroup(env, cell, nil, pctx, true, unsigned, false)
			cellDoc["problems"] = strs(append(cellProblems, probs...))
			cellDoc["warnings"] = []any{}
			r.list("cells", cellDoc)
			continue
		}
		checks, view := envcheck.InspectCell(sp, cell, harness, auth, rn, ws, pctx, envcheck.InspectOpts{})
		eff := envcheck.Effective(view)
		shell := envcheck.ViewShell(view)
		ab := auth.Base()
		authProbe := plugin.CommandProbe{}
		elsewhere := !util.Truthy(checks["runs_here"])
		if rn.Name() == "wrapper" || rn.Name() == "docker" && util.Truthy(rn.Base().Conf["args"]) {
			unsigned = false // the prefix, its other side or docker's own args can sign it in without the copy
		}
		here := util.Truthy(checks["local_runner"]) // behind any prefix not: `env HOME=...` stays on this machine and changes the sign-in
		asksCopy := unsigned                        // the answer needs the copy that only a run makes
		var signIn builtin.SignIn
		ask := signInAsk{SignInQuery: builtin.SignInQuery{Harness: harness, Auth: auth, Clean: util.S(cell["config"]) == "clean", Env: eff,
			Args: util.Strings(cell["args"]), Binary: agentPath, Dir: ws, Run: run, Said: said}, identityEnv: eff, identity: probeAuth}
		if here && profile == nil {
			ask.Kept = plugin.Kept(auth, plugin.WithheldFrom(pctx, pctx.Env))
		}
		if rn.Name() == "docker" { // the caller's own keys stay here
			ask.Env = util.MergeEnv(map[string]string{"PATH": eff["PATH"], "HOME": eff["HOME"]}, envcheck.Intended(view))
		}
		asked := false
		if unsigned {
			ask.identityEnv, asked = savedSignInEnv(auth, eff)
		}
		if !offline && (here || asked) { // elsewhere another sign-in answers, but for a copied one
			if own := ask.SignInQuery; len(probs) > 0 && onlySavedSignInMissing(auth) && profile == nil {
				if own.Clean = false; unsigned {
					own.Run = nil // a clean cell sees no sign-in but the copied one and a key
				}
				if builtin.SignInOf(own).State == builtin.SignInGiven {
					probs = nil // a key, or the person's own configuration with a sign-in in another place
				}
			}
			authProbe, signIn = ask.ask(len(probs) == 0)
			asksCopy = unsigned && !asked
			if !here && strings.HasPrefix(authProbe.Error, plugin.NoProgram) {
				authProbe = plugin.CommandProbe{} // nothing was asked: the program is where the worker runs
			}
		}
		if !offline && !here && signIn.State != builtin.SignInOut && authProbeFailure(authProbe) == "" {
			authProbe = plugin.CommandProbe{}
			far := ask
			if rn.Name() == "docker" { // it hands over these variables, and no others
				far.Env = util.MergeEnv(envcheck.Intended(view))
			}
			if signIn = far.there(); rn.Name() != "docker" && signIn.State == builtin.SignInGiven { // a prefix may leave the variables behind
				signIn = builtin.SignIn{State: builtin.SignInOpen}
			}
		}
		r.prove(id, harness.Name(), signIn)
		checks["auth_identity"] = authProbe.Output
		if profile == nil {
			r.line("cell %-16s harness=%s model=%s config=%s", id, util.Str(cell["harness"]), model, util.Str(cell["config"]))
		}
		r.line("    auth=%s (%s) env=%s unset=%s isolates_config=%s", ab.Profile, auth.Name(),
			spec.ReprList(util.SortedKeys(auth.Env())), spec.ReprList(auth.Unset()), pyBool(ab.IsolatesConfig))
		if names := plugin.ForCommandsAlone(auth, pctx.Env, plugin.WithheldFrom(pctx, pctx.Env)); len(names) > 0 && profile == nil {
			r.line("    the agent does not get %s of your shell; setup, checks and cleanup do. If one of them starts an agent itself, that call can be paid with it", strings.Join(names, ", "))
		}
		r.line("    configuration: %s", util.Str(util.Get(checks, "configuration", "note")))
		r.line("    shell startup: %s", util.Str(util.Get(checks, "shell_startup", "note")))
		for _, s := range util.Maps(checks["harness_settings"]) {
			r.line("    harness settings env applied over the worker env: %s sets %s", util.Str(s["source"]),
				strings.Join(util.Strings(s["names"]), ", "))
		}
		authIdent := util.Str(checks["auth_identity"])
		if offline {
			r.skip(id, "sign_in", "model sign-in and credentials", nil)
			r.skip(id, "model_identity", "model identity", nil)
		} else {
			shown := authIdent
			if signIn.State == builtin.SignInGiven || signIn.State == builtin.SignInShown {
				shown = util.OrStr(authIdent, signIn.Text) + ask.NotUsed(false)
			}
			r.line("    harness auth identity (model credentials): %s", util.OrStr(shown, "n/a"))
		}
		var authOK any
		if authProbe.Checked {
			authOK = authProbe.OK
		}
		first, _ := signInFirst(sp, ab.Profile, false)
		if asksCopy {
			first = copiesFirst
		} else if unsigned { // the copy is made before every step
			first = ""
		}
		if len(probs) > 0 && onlySavedSignInMissing(auth) && !here && !unsigned && !offline {
			r.uncheck(id, "sign_in", "saved sign-in where the worker runs", nil, "Not on this machine ("+strings.Join(probs, "; ")+"). "+whyElsewhere)
			probs, signIn = nil, builtin.SignIn{}
		} else if len(probs) > 0 && first != "" && onlySavedSignInMissing(auth) && !unsigned && !offline {
			r.uncheck(id, "sign_in", "saved sign-in", nil, failedHere(strings.Join(probs, "; "), "", first)+". The worker starts either way")
			probs = nil
		}
		if failure := authProbeFailure(authProbe); failure != "" && first != "" {
			authOK = nil
			r.uncheck(id, "model_identity", "model sign-in", nil, failedHere(failure, authProbe.Output, first)+". "+whyLater)
		} else if profile != nil && strings.HasPrefix(authProbe.Error, plugin.NoProgram) {
			authOK = nil
			r.uncheck(id, "model_identity", "model sign-in", nil, "Nothing was asked ("+failure+" on the PATH that this "+
				"environment gives the worker). Name the program by its full path, or set PATH in [env]")
		} else if failure != "" {
			r.line("    FAILED model identity check: %s", failure)
			ok, authOK = false, false
			cellProblems = append(cellProblems, "model identity check failed: "+failure)
			if unsigned {
				r.lateSignIns = append(r.lateSignIns, ab.Profile)
			} else {
				r.signInFailed(sp, ab.Profile, false)
			}
		} else if signIn.State == builtin.SignInOpen && !here {
			r.uncheck(id, "model_identity", "model sign-in where the worker runs", nil, whyElsewhere)
		} else if signIn.State == builtin.SignInOpen {
			r.uncheck(id, "model_identity", "model sign-in", nil, signIn.Text+". "+whyAsk)
		} else if signIn.State == builtin.SignInOut && first != "" {
			r.uncheck(id, "model_identity", "model sign-in", nil, failedHere(signIn.Text, "", first)+". The worker starts either way")
		} else if signIn.State == builtin.SignInOut {
			r.line("    FAILED model sign-in: %s", signIn.Text)
			ok, authOK = false, false
			cellProblems = append(cellProblems, "model sign-in: "+signIn.Text)
			if unsigned {
				r.lateSignIns = append(r.lateSignIns, ab.Profile)
			} else {
				r.signInFailed(sp, ab.Profile, false)
			}
		}
		if profile == nil && here {
			process, _ := view["process"].(map[string]string)
			if problem := plainAgent(harness, process, ws, pathSetting(cell, auth), run, said); problem != "" && mayInstall != "" {
				r.uncheck(id, "harness", "agent program", agentPath, failedHere(problem, "", mayInstall))
			} else if problem != "" {
				noAgent(problem)
			}
		} else if profile == nil {
			missing := ""
			if rn.Name() == "docker" && !offline {
				problem := ""
				if problem, missing = builtin.AskDocker(rn, eff, func(argv ...string) plugin.CommandProbe {
					return once("docker\x00"+strings.Join(argv, "\x00")+"\x00"+envSig(eff), func() any {
						return plugin.ProbeCommand(ctx, argv, 10*time.Second, eff)
					}).(plugin.CommandProbe)
				}); problem != "" {
					r.line("    FAILED docker runner: %s", problem)
					cellProblems, ok = append(cellProblems, "docker runner: "+problem), false
				}
			} else if prefix := util.Strings(rn.Base().Conf["prefix"]); rn.Name() == "wrapper" && len(prefix) > 0 &&
				!strings.ContainsAny(prefix[0], "{ ") && (filepath.IsAbs(prefix[0]) || !strings.Contains(prefix[0], "/")) && util.WhichIn(prefix[0], eff) == "" {
				problem := prefix[0] + " is not on the PATH that starts it (" + eff["PATH"] + ")"
				if filepath.IsAbs(prefix[0]) {
					problem = prefix[0] + " is not there"
				}
				if mayInstall != "" {
					r.uncheck(id, "runner", "wrapper runner", prefix[0], failedHere(problem, "", mayInstall))
				} else {
					r.line("    FAILED wrapper runner: %s", problem)
					cellProblems, ok = append(cellProblems, "wrapper runner: "+problem), false
				}
			}
			r.uncheck(id, "harness", "agent program", agentPath, missing+"Only the place where the worker runs can tell whether it has "+
				agentPath+". `ajx run` does not look: without it the worker fails at its start")
		}
		checks["task_identity"] = nil
		local := util.Truthy(checks["local_runner"])
		if identCmd != "" && local && offline {
			r.skip(id, "task_identity", "task identity", nil)
		} else if identCmd != "" && local {
			env := eff
			if unsigned { // the task may use the account that a run copies
				env, _ = savedSignInEnv(auth, eff)
			}
			ti := once("tool\x00"+identCmd+"\x00"+shell+"\x00"+envSig(env), func() any {
				return envcheck.IdentityResult(ctx, identCmd, ws, docker.Guarded(env), shell)
			}).(util.M)
			checks["task_identity"] = ti
			label := fmt.Sprintf("task identity (worker tool shell, %s): ", util.Str(checks["tool_shell"]))
			if util.Truthy(ti["ok"]) {
				r.line("    %s%s", label, said(util.Str(ti["output"])))
			} else if signs != "" { // the copied model sign-in is not the task's account
				r.uncheck(id, "task_identity", "task identity", nil, failedHere(why(ti), said(util.Str(ti["output"])), signs)+". "+whyLater)
			} else {
				r.line("    %sFAILED (%s): %s", label, why(ti), said(util.Str(ti["output"])))
				ok = false
				cellProblems = append(cellProblems, "task identity failed in the worker tool shell")
				r.signInFailed(sp, taskSignIn, false)
			}
		} else if identCmd != "" {
			r.line("    task identity: not checked here (runner %s runs the worker elsewhere)", rn.Name())
			if offline {
				r.skip(id, "task_identity", "task identity where the worker runs", nil)
			} else {
				r.uncheck(id, "task_identity", "task identity where the worker runs", nil, whyElsewhere)
			}
		} else {
			r.line("    task identity: not checked ([task] identity_cmd unset; set it for any task that uses an account)")
		}
		checks["default_aws_identity"] = nil
		checks["aws_profile_source"] = nil
		if local {
			for _, name := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
				if source := envcheck.StartupSource(name, eff); source != "" {
					checks["aws_profile_source"] = source
					break
				}
			}
		}
		if local && envcheck.UsesAWS(sp, auth, view) && offline {
			r.skip(id, "default_aws_identity", "default AWS identity", nil)
		} else if local && envcheck.UsesAWS(sp, auth, view) {
			d := once("tool\x00"+envcheck.DefaultAWSIdentity+"\x00"+shell+"\x00"+envSig(eff), func() any {
				return envcheck.IdentityResult(ctx, envcheck.DefaultAWSIdentity, ws, eff, shell)
			}).(util.M)
			checks["default_aws_identity"] = d
			text := ""
			if util.Truthy(d["ok"]) {
				text = said(util.Str(d["output"]))
			} else {
				text = fmt.Sprintf("none (%s: %s)", why(d), said(util.Str(d["output"])))
			}
			r.line("    default AWS identity in the agent's tool shell (any aws/SDK call without --profile): %s", text)
		}
		ws2 := envcheck.Warnings(checks, auth, view)
		if w := envcheck.DefaultIdentityWarning(checks, said); w != "" {
			ws2 = append(ws2, w)
		}
		if !offline {
			if w, _, _ := envcheck.ImageUserProblem(ctx, sp, cell, ""); w != "" {
				ws2 = append(ws2, w)
			}
		}
		for _, w := range ws2 {
			r.line("    WARNING %s", w)
		}
		probs = append(probs, dropped...)
		if len(probs) > 0 {
			r.line("    PROBLEMS: %s", spec.ReprList(probs))
			ok = false
			if saved := savedSignInMissing(auth, probs); saved && unsigned { // a clean cell gets its copy before any step
				r.lateSignIns = append(r.lateSignIns, ab.Profile)
			} else if saved {
				r.signInFailed(sp, ab.Profile, false)
			}
		}
		if profile == nil {
			r.line("    runner=%s %s", rn.Name(), spec.Repr(rn.Describe()))
			for _, line := range spec.MountLines(sp, cell) {
				r.line("    %s", line)
			}
			if len(lateMounts) > 0 {
				r.open(id, "mounts", "mounts", nil, strings.Join(lateMounts, "; ")+". A run first does [[setup]] or "+
					"[[preflight]], which may make it; without it no worker starts")
			}
		}
		ti, _ := checks["task_identity"].(util.M)
		if profile != nil {
			addGroup(managed.ChildEnv(pctx.CheckEnv, pctx.CommandsUnset()), cell, ti, pctx, false, unsigned, false)
		} else {
			env := spec.WorkerEnv(sp, cell, auth)
			spec.OwnCompose(sp, cell, env, envcheck.DoctorProject(tmp))
			spec.OwnEnv(sp, ws, env, true, auth.Unset())
			addGroup(envcheck.CommandEnv(env, plugin.ForCommands(auth, auth.Unset()), "doctor", sp), cell, ti, nil, false, false, elsewhere)
		}

		cellDoc["auth"] = util.M{"profile": ab.Profile, "type": auth.Name(), "env_names": strs(util.SortedKeys(auth.Env())),
			"unset": strs(auth.Unset()), "isolates_config": ab.IsolatesConfig}
		cellDoc["harness_settings"] = util.Or(checks["harness_settings"], []any{})
		cellDoc["configuration"] = checks["configuration"]
		cellDoc["shell_startup"] = checks["shell_startup"]
		cellDoc["aws_settings_sources"] = checks["aws_settings_sources"]
		cellDoc["tool_shell"] = checks["tool_shell"]
		cellDoc["auth_identity"] = nilIfEmpty(authIdent)
		cellDoc["auth_identity_ok"] = authOK
		cellDoc["auth_identity_probe"] = commandProbeDoc(authProbe)
		cellDoc["task_identity"] = identityDoc(checks["task_identity"], said)
		cellDoc["default_aws_identity"] = identityDoc(checks["default_aws_identity"], said)
		cellDoc["aws_profile_source"] = checks["aws_profile_source"]
		cellDoc["warnings"] = strs(ws2)
		cellDoc["problems"] = strs(append(cellProblems, probs...))
		cellDoc["runner"] = rn.Describe()
		r.list("cells", cellDoc)
	}
	r.doc["command_environments"] = []any{}
	if identCmd == "" && len(preflight) == 0 {
		return ok, nil
	}
	silenced := false
	for i, key := range groupOrder {
		if ctx.Err() != nil {
			return false, util.ErrInterrupted
		}
		g := groups[key]
		if g.container && len(preflight) == 0 {
			continue // its task identity is listed with the cell
		}
		gdoc := util.M{"cells": strs(g.cells), "task_identity": nil, "preflight": []any{}, "warnings": []any{}}
		r.line("verify/teardown/preflight shell (/bin/sh -c, ajx env only; no harness settings, no shell startup "+
			"files) for cells %s", strings.Join(g.cells, ", "))
		scope := strings.Join(g.cells, ", ")
		if offline {
			if identCmd != "" && !g.container {
				r.skip(scope, "command_task_identity", "task identity in the verify/teardown shell", nil)
			}
			for _, cmd := range preflight {
				r.skip(scope, "preflight", "preflight "+util.Str(cmd["name"]), cmd["name"])
			}
			r.list("command_environments", gdoc)
			continue
		}
		ws := ws
		if g.ctx != nil {
			ws = g.ctx.Workspace
		}
		if identCmd != "" && !g.container {
			env := g.env
			if g.copied != nil {
				env, _ = savedSignInEnv(g.copied, env)
			}
			res := envcheck.IdentityResult(ctx, identCmd, ws, docker.Guarded(env), "")
			gdoc["task_identity"] = identityDoc(res, said)
			if !util.Truthy(res["ok"]) && signs != "" {
				r.uncheck(scope, "command_task_identity", "task identity in the verify/teardown shell", nil,
					failedHere(why(res), said(util.Str(res["output"])), signs)+". The run does not ask it in this shell: a [[preflight]] can")
			} else if !util.Truthy(res["ok"]) {
				r.line("    task identity: FAILED (%s): %s", why(res), said(util.Str(res["output"])))
				ok = false
				r.signInFailed(sp, taskSignIn, false)
			} else {
				differs := false
				for _, t := range g.tool {
					if t != nil && util.Truthy(t["ok"]) && util.Str(t["output"]) != util.Str(res["output"]) {
						differs = true
					}
				}
				r.line("    task identity: %s", said(util.Str(res["output"])))
				if differs {
					w := "this differs from the worker's tool shell identity: verify and teardown act as a " +
						"different identity than the agent and may not see what it created"
					r.line("    WARNING %s", w)
					gdoc["warnings"] = []any{w}
				}
			}
		}
		from := util.Now()
		here := []util.M{}
		after, lates := "", map[int]string{} // preflights that a run starts after one that doctor leaves to it
		for _, cmd := range preflight {
			if g.ctx != nil && g.container && inside(cmd) {
				r.uncheck(scope, "preflight", "preflight "+util.Str(cmd["name"]), cmd["name"], whyContainerRuns)
				after = "an earlier preflight runs inside the container first"
			} else if spec.UsesRunToken(sp, util.Str(cmd["run"]), ws) { // doctor has no attempt whose cleanup would remove what it makes
				why := whyTokenRuns
				if len(util.List(sp["cells"])) > 1 {
					why += whyTokenLate
				}
				r.uncheck(scope, "preflight", "preflight "+util.Str(cmd["name"]), cmd["name"], why)
				after = util.OrStr(after, "an earlier preflight, which has $AJX_RUN_TOKEN, runs first")
			} else {
				if after != "" {
					lates[len(here)] = after
				}
				here = append(here, cmd)
			}
		}
		env := g.env
		if g.ctx == nil && util.S(util.Get(sp, "trial", "cache")) == "isolated" { // as in a run
			env = util.MergeEnv(env)
			caches := filepath.Join(tmp, "cache", strconv.Itoa(i))
			if err := os.MkdirAll(caches, 0o700); err != nil {
				return false, err
			}
			for _, v := range spec.CacheVars {
				env[v] = filepath.Join(caches, strings.ToLower(v))
			}
		}
		run := func(ctx context.Context) func(util.M) util.M {
			return func(cmd util.M) util.M {
				limit, guard := util.Int(cmd["timeout"], 600), docker.Guard
				if spec.OnlyLooks.MatchString(util.S(cmd["run"])) { // it starts no docker, and docker can be slow to answer
					guard = nil
				}
				at := g.ctx.Clone()
				at.Go, at.DockerGuard = ctx, guard
				if g.ctx == nil || inside(cmd) {
					return util.RunShell(ctx, util.Str(cmd["run"]), ws, time.Duration(limit)*time.Second, util.ShellOpts{Env: at.Guarded(env)})
				}
				return plugin.ContextShell(util.Str(cmd["run"]), at, limit, "host")
			}
		}
		recs, err := envcheck.RunPreflight(ctx, here, ws, env, envcheck.PreflightOpts{Executor: run(ctx)})
		for _, rec := range recs {
			r.marks.KeepBack(rec)
		}
		cut := err != nil || slices.ContainsFunc(recs, func(rec util.M) bool { return util.Truthy(rec["timed_out"]) })
		problem, left := envcheck.RemoveCompose(here, tmp, cut, run(context.Background()), &silenced) // also after a stop
		spec.NotePreflights(sp, from, util.Now())
		if problem != "" && ctx.Err() != nil {
			fmt.Fprintln(Stderr, "ajx: "+problem) // r.line says nothing after a stop
		} else if left {
			r.line("    FAILED docker compose: %s", problem)
			ok = false
		} else if problem != "" {
			r.line("    WARNING %s", problem)
		}
		if problem != "" {
			gdoc["warnings"] = append(util.List(gdoc["warnings"]), problem)
		}
		if held := docker.Held(); held != "" { // also when the command hid it
			r.line("    WARNING %s", held)
			gdoc["warnings"] = append(util.List(gdoc["warnings"]), held)
		}
		if err != nil {
			return false, err
		}
		for i, rec := range recs {
			passed := util.Truthy(rec["passed"])
			before := lates[i]
			if util.S(rec["location"]) != "host" {
				before = util.OrStr(g.before, before)
			}
			if !passed && before != "" {
				r.uncheck(scope, "preflight", "preflight "+util.Str(rec["name"]), rec["name"],
					failedHere(envcheck.PreflightFailure(rec), "", before)+". `ajx run` runs it after that, and starts no worker when it fails")
				continue
			}
			if passed && g.elsewhere && util.S(here[i]["location"]) != "host" {
				r.uncheck(scope, "preflight", "preflight "+util.Str(rec["name"])+" where the worker runs", rec["name"], whyPreflightHere)
				gdoc["preflight"] = append(util.List(gdoc["preflight"]), util.M{"name": rec["name"], "passed": true, "failure": nil})
				continue
			}
			text := "ok"
			if !passed {
				text = "FAILED (" + envcheck.PreflightFailure(rec) + ")"
			}
			r.line("    preflight %s: %s", util.Str(rec["name"]), text)
			gdoc["preflight"] = append(util.List(gdoc["preflight"]), util.M{"name": rec["name"], "passed": passed,
				"failure": map[bool]any{true: nil, false: envcheck.PreflightFailure(rec)}[passed]})
			ok = ok && passed
		}
		r.list("command_environments", gdoc)
	}
	return ok, nil
}

func nilIfEmptyMap(m util.M) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func identityDoc(v any, said func(string) string) any {
	m, isMap := v.(util.M)
	if !isMap || m == nil {
		return nil
	}
	return util.M{"ok": util.Truthy(m["ok"]), "output": said(util.Str(m["output"])), "exit_code": m["exit_code"],
		"timed_out": util.Truthy(m["timed_out"]), "shell": m["shell"]}
}

func commandProbeDoc(p plugin.CommandProbe) util.M {
	var ok, code any
	if p.Checked {
		ok = p.OK
	}
	if p.ExitCode != nil {
		code = *p.ExitCode
	}
	return util.M{"checked": p.Checked, "ok": ok, "exit_code": code,
		"timed_out": p.TimedOut, "output": p.Output, "error": nilIfEmpty(p.Error)}
}

func authProbeFailure(p plugin.CommandProbe) string {
	if p.Checked && !p.OK {
		return p.Failure()
	}
	if len(util.AuthErrorLines(p.Output)) > 0 {
		return "credential errors in identity output"
	}
	return ""
}

// doctorDirectory checks the existing directory or nearest existing parent.
// It does not create the configured tree; the write probe is removed at once.
func doctorDirectory(path string) string {
	for dir := path; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fmt.Sprintf("%s is not a directory", dir)
			}
			probe, err := os.CreateTemp(dir, ".ajx-doctor-*")
			if err != nil {
				return fmt.Sprintf("cannot write beneath %s: %v", dir, err)
			}
			name := probe.Name()
			closeErr := probe.Close()
			removeErr := os.Remove(name)
			if closeErr != nil {
				return fmt.Sprintf("directory write probe failed: %v", closeErr)
			}
			if removeErr != nil {
				return fmt.Sprintf("cannot remove directory write probe %s: %v", name, removeErr)
			}
			return ""
		}
		if !os.IsNotExist(err) || filepath.Dir(dir) == dir {
			return fmt.Sprintf("cannot access %s: %v", dir, err)
		}
		if _, linkErr := os.Lstat(dir); linkErr == nil {
			return fmt.Sprintf("%s is a dangling link", dir)
		}
	}
}
