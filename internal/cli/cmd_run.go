package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// hangupOutput keeps cleanup output from failing once the terminal is gone
// (Python _hangup): stdout and stderr now write to /dev/null.
func hangupOutput() {
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	_ = dup2(int(devnull.Fd()), 1)
	_ = dup2(int(devnull.Fd()), 2)
}

// stopSignal is the context.Cause of a WithSignals context.
type stopSignal struct{ sig syscall.Signal }

func (s stopSignal) Error() string { return "stopped by " + s.sig.String() }

// WithSignals runs fn with a context that SIGINT, SIGTERM or SIGHUP cancels.
// A launcher that left SIGINT ignored (a background job of a non-interactive
// shell) does not defeat it: subscribing re-enables the signal. An ignored
// SIGHUP (nohup) stays ignored. Later
// signals are left to the runner, which uses them to cut one cleanup step
// short, and never kill the process before cleanup finishes.
func WithSignals(fn func(ctx context.Context) (int, error)) (int, error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	survivePipe()
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, util.StopSignals...)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-ch:
				util.NoteStop(sig)
				if sig == syscall.SIGHUP {
					hangupOutput()
				}
				cancel(stopSignal{sig.(syscall.Signal)})
			case <-done:
				return
			}
		}
	}()
	defer func() {
		close(done)
		signal.Stop(ch)
	}()
	return fn(ctx)
}

// survivePipe keeps a closed stdout or stderr (`ajx run | head`) from
// killing the process before cleanup: writes then fail with EPIPE instead.
// The signal is caught, not ignored, so workers still start with the default
// SIGPIPE behavior (as Python's subprocess restores it).
// It stays in place until the process ends: the last lines, said after the
// clean-up, must not change the exit code either.
var survivePipe = sync.OnceFunc(func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	go func() {
		for range ch {
		}
	}()
})

// runMatrix is replaceable in tests.
var runMatrix = runner.RunMatrix

const cleanedByHandHelp = "with --runs and --stages teardown,render: you removed what these attempts created yourself; run no cleanup command and record the cleanup as confirmed by hand"

const runOutputHelp = "with --runs: the attempts are in this output folder of an earlier `ajx ci --output`, not in the trial's output_dir"

// tellSignIn ends a command that gave an agent a copy of the sign-in.
func tellSignIn() {
	for _, note := range util.SignInNotes() {
		fmt.Fprintln(Stderr, "\nSIGN-IN: "+note)
	}
}

const endLeftWorkerHelp = "start nothing: end the worker that a killed ajx left at work, also when its reports were removed or moved since. `ajx status` names it. With --output: the folder of that worker"

func endLeftWorker(ns *Namespace) (int, error) {
	if ns.Str("cells") != "" || ns.Has("runs") || ns.Str("stages") != "" || ns.Bool("dry_run") || ns.Bool("keep_workspace") ||
		ns.Bool("cleaned_by_hand") || ns.Bool("no_synthesis") || ns.Has("expect_plan") {
		return 2, spec.Errorf("--end-left-worker starts nothing, so it goes with no option but --output")
	}
	if ns.Has("output") && ns.Str("output") == "" { // a script's unset variable
		return 2, spec.Errorf("--output names no folder; give the output folder of that worker, or leave the option out")
	}
	out, name, err := console.EndOutput(ns.Str("trial"), ns.Str("output"))
	if err != nil {
		return 2, err
	}
	lines := []any{}
	say := func(line string) {
		if lines = append(lines, line); !ns.Bool("json") {
			outln(line)
		}
	}
	ended, failed := runner.EndLeftWorkers(out, name, true, say)
	if left := runner.LeftElsewhere(out, name, ended > 0); left != "" {
		say(left)
		failed++
	} else if ended+failed == 0 {
		say("nothing to end: ajx knows of no worker that a killed ajx left at work for " + out)
	}
	code := 0
	if failed > 0 {
		code = 1
	}
	if ns.Bool("json") {
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "run", "ok": code == 0, "exit_code": code, "dry_run": false,
			"output_dir": out, "ended": ended, "not_ended": failed, "messages": lines})
	}
	return code, nil
}

func cmdRun(ns *Namespace) (int, error) {
	defer tellSignIn()
	return WithSignals(func(ctx context.Context) (int, error) { return runCmd(ctx, ns) })
}

func runCmd(ctx context.Context, ns *Namespace) (int, error) {
	for _, o := range [][2]string{{"stages", "stage"}, {"cells", "cell"}} {
		if ns.Has(o[0]) && ns.Str(o[0]) == "" { // a script's unset variable: refused, never everything
			return 2, spec.Errorf("--%s names no %s; give a name, or leave the option out", o[0], o[1])
		}
	}
	stages := splitList(ns.Str("stages"))
	output := ns.Str("output")
	if ns.Bool("end_left_worker") {
		return endLeftWorker(ns)
	}
	jsonMode := ns.Bool("json")
	logTo := Stdout
	if jsonMode {
		logTo = Stderr
	}
	log := func(m string) { fmt.Fprintf(logTo, "[%s] %s\n", time.Now().Format("15:04:05"), m) }
	if ns.Has("output") { // it never starts a trial in a new place
		if len(splitList(ns.Str("runs"))) == 0 {
			return 2, spec.Errorf("--output needs --runs with the attempts in that folder; for a new run set trial.output_dir")
		}
		if dead := spec.DeadLink(output); dead != "" {
			return 2, spec.Errorf("%s", dead)
		} else if err := runner.Question(output, false); err != nil {
			return 2, err
		}
		if output == "" || len(util.GlobIn(output, "runs/*/state.json")) == 0 {
			return 2, spec.Errorf("--output %s: no attempts of a trial are there; name the folder that `ajx ci --output` was given", util.ShellQuote(output))
		}
	}
	sp, err := spec.Load(ns.Str("trial"), spec.LoadOpts{CleanupOnly: runner.CleanupOnly(stages), Output: output,
		Reads: len(stages) > 0 && !util.Contains(stages, "prepare") && !util.Contains(stages, "execute")})
	if err != nil {
		if kept := runner.ProjectGone(ns.Str("trial")); kept != "" {
			err = spec.Errorf("%s. %s", err, strings.TrimSuffix(kept, "."))
		}
		return 2, err
	}
	if ns.Has("expect_plan") {
		expected := ns.Str("expect_plan")
		if expected == "" { // a script's unset variable: refused, never a run without the check
			return 2, spec.Errorf("--expect-plan names no plan; give the approved plan id, or leave the option out")
		}
		sha, err := console.PlanSha(util.S(sp["path"]), sp)
		if err != nil {
			return 2, spec.Errorf("%s, so --expect-plan cannot tell whether they changed; review them, then run it "+
				"without --expect-plan", err)
		}
		if sha != expected {
			return 2, spec.Errorf("the trial changed after it was approved (trial.toml, the task prompt, the starting " +
				"files or the trial's plugins); review it and approve it again")
		}
	}
	if !runner.CleanupOnly(stages) {
		if problems := pythonPluginProblems(sp, nil); len(problems) > 0 {
			return 2, spec.Errorf("%s", strings.Join(problems, "; "))
		}
	}
	if !ns.Bool("dry_run") && !runner.CleanupOnly(stages) {
		plan, err := spec.RunPlan(sp, splitList(ns.Str("cells")))
		if err != nil {
			return 2, err
		}
		warnings := spec.CellWarnings(sp, plan)
		if len(stages) == 0 || util.Contains(stages, "narrate") {
			warnings = append(warnings, spec.AccountWarnings(sp, plan)...)
		}
		if len(stages) == 0 || util.Contains(stages, "prepare") || util.Contains(stages, "verify") {
			warnings = append(warnings, spec.ShellWarnings(sp, plan)...)
		}
		for _, w := range warnings {
			log("WARNING " + w)
		}
	}
	var onlyRuns []string
	if ns.Has("runs") { // given but empty names no attempt: refused, never the whole matrix
		onlyRuns = append([]string{}, splitList(ns.Str("runs"))...)
	}
	if ns.Bool("cleaned_by_hand") && (len(onlyRuns) == 0 || !runner.CleanupOnly(stages) || !util.Contains(stages, "teardown")) {
		return 2, spec.Errorf("--cleaned-by-hand needs --runs with the attempts you cleaned up, and --stages teardown,render " +
			"(with an environment profile: --stages teardown,release,render,archive)")
	}
	if !ns.Bool("dry_run") && (len(stages) == 0 || util.Contains(stages, "execute")) {
		if err := lostOutside(sp); err != nil {
			return 2, err
		}
	}
	if !ns.Bool("dry_run") {
		defer runner.CleansUp(util.S(util.Get(sp, "trial", "output_dir")))()
	}
	meta, err := runMatrix(ctx, sp, runner.MatrixOpts{OnlyCells: splitList(ns.Str("cells")), OnlyRuns: onlyRuns, Stages: stages,
		KeepWorkspace: ns.Bool("keep_workspace"), CleanedByHand: ns.Bool("cleaned_by_hand"), DryRun: ns.Bool("dry_run"), Synthesize: !ns.Bool("no_synthesis"), Log: log})
	if err != nil {
		return 1, err
	}
	if ns.Bool("dry_run") {
		// The plan stays alone on stdout; the same trial warnings as validate.
		// Cleanup reads the trial and the prompt copy saved with the plan,
		// which must not be edited: it gets no such warning.
		warnings, notes := []any{}, []any{}
		if !runner.CleanupOnly(stages) {
			plan, err := spec.RunPlan(sp, splitList(ns.Str("cells")))
			if err != nil {
				return 2, err
			}
			said, calm := trialWarnings(sp, plan)
			for _, w := range said {
				warnings = append(warnings, util.M{"cell": nil, "text": w})
				if !jsonMode {
					fmt.Fprintf(Stderr, "WARNING %s\n", w)
				}
			}
			for _, n := range slices.Concat(runner.HeldElsewhere(sp, true), calm, spec.SharedHomeNotes(sp, plan), spec.CheckPlaceNotes(sp, plan), spec.LeftOutNotes(sp), spec.FileCheckNotes(sp), spec.OwnNotes(sp, plan), spec.PayerNotes(sp, plan, plan)) {
				notes = append(notes, n)
				if !jsonMode {
					fmt.Fprintf(Stderr, "NOTE %s\n", n)
				}
			}
		}
		if jsonMode {
			emitJSON(util.M{"schema_version": SchemaVersion, "command": "run", "ok": true, "dry_run": true, "exit_code": 0,
				"plan": meta, "warnings": warnings, "notes": notes})
			return 0, nil
		}
		pyDump(meta, true)
		return 0, nil
	}
	out := util.S(util.Get(sp, "trial", "output_dir"))
	if !jsonMode {
		outf("\nmatrix report: %s\nmarkdown:      %s\n", filepath.Join(out, "index.html"), filepath.Join(out, "matrix.md"))
		return status(out, 0, !runner.CleanupOnly(stages))
	}
	code, doc, err := statusDoc(out, nil, !runner.CleanupOnly(stages))
	if err != nil {
		return 1, err
	}
	emitJSON(util.M{"schema_version": SchemaVersion, "command": "run", "ok": code == 0, "exit_code": code,
		"dry_run": false, "output_dir": out, "matrix_report": filepath.Join(out, "index.html"),
		"markdown": filepath.Join(out, "matrix.md"), "order": meta["order"], "status": doc})
	return code, nil
}
