package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/ci"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

// exit is replaceable in tests.
var exit = util.Exit

// stepSummary appends the evaluation's Markdown summary to the file that
// GitHub Actions names in GITHUB_STEP_SUMMARY, when it is set. It writes
// that local file only: ajx ci posts nothing and reads no token. It refuses
// a path that is one of the evaluation's own files, which appending would spoil.
func stepSummary(sess *ci.Session) error {
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return nil
	}
	target, _ := os.Stat(path)
	art := util.MapOr(sess.Result()["artifacts"])
	own := []string{util.S(art["result"]), util.S(art["junit"]), util.S(art["doctor"]), sess.SummaryPath()}
	claimed := sess.Claimed()
	own = append(own, claimed[1], claimed[2])
	if out := util.OrStr(util.S(art["output_dir"]), claimed[0]); out != "" {
		// Nothing in the output folder is a step summary: appending would spoil a saved file.
		resolved := filepath.Clean(path)
		if abs, err := filepath.Abs(path); err == nil {
			resolved = abs
		}
		if dir, err := filepath.EvalSymlinks(filepath.Dir(resolved)); err == nil {
			resolved = filepath.Join(dir, filepath.Base(resolved))
		}
		if real, err := filepath.EvalSymlinks(resolved); err == nil {
			resolved = real
		}
		root := out
		if real, err := filepath.EvalSymlinks(out); err == nil {
			root = real
		}
		if rel, err := filepath.Rel(root, resolved); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("GITHUB_STEP_SUMMARY is inside this evaluation's output folder: %s", path)
		}
	}
	for _, p := range own {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); filepath.Clean(p) == filepath.Clean(path) || (err == nil && target != nil && os.SameFile(st, target)) {
			return fmt.Errorf("GITHUB_STEP_SUMMARY names one of this evaluation's own files: %s", path)
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(sess.Summary()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// endLimit bounds the wait for the agents and commands that --timeout-grace
// ends. An agent gets a second from TERM to KILL, five when it had just reached its time limit.
const endLimit = 6 * time.Second

// rerunCI is the command that goes on with this evaluation: this one, with
// --allow-reuse, because the output folder now holds attempts.
func rerunCI() string {
	if len(os.Args) < 3 || os.Args[1] != "ci" { // a test
		return "ajx ci <trial> --allow-reuse"
	}
	args := os.Args[2:]
	if !util.Contains(args, "--allow-reuse") {
		args = append([]string{"--allow-reuse"}, args...)
	}
	return "ajx ci " + util.ShellJoin(args)
}

func cmdCI(ns *Namespace) (int, error) {
	defer tellSignIn()
	var rate *float64
	// A script's unset variable: refused, never the whole trial or a run without the policy.
	for _, o := range [][2]string{{"cells", "--cells"}, {"policy", "--policy"}, {"min_success_rate", "--min-success-rate"}} {
		if ns.Has(o[0]) && ns.Str(o[0]) == "" {
			return 2, usageErr(ns, "argument "+o[1]+": it is empty; give a value, or leave the option out")
		}
	}
	if v := ns.Str("min_success_rate"); v != "" {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 2, usageErr(ns, "argument --min-success-rate: invalid float value: "+pyRepr(v))
		}
		rate = &f
	}
	say := func(m string) { fmt.Fprintln(Stdout, m) }
	log := func(m string) { fmt.Fprintf(Stdout, "[%s] %s\n", time.Now().Format("15:04:05"), m) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess := ci.New(ci.Options{
		Trial: ns.Str("trial"), Output: ns.Str("output"), JUnit: ns.Str("junit"), Result: ns.Str("result"),
		Policy: ns.Str("policy"), MinSuccessRate: rate, RequireCleanup: ns.Bool("require_cleanup"),
		AllowReuse: ns.Bool("allow_reuse"), Cells: splitList(ns.Str("cells")), NoSynthesis: ns.Bool("no_synthesis"),
		SkipDoctor: ns.Bool("skip_doctor"), Log: log, Say: say,
	}, ci.Hooks{
		Validate: Validate,
		Doctor: func(trial string) (int, []string, error) {
			code, lines, _, err := Doctor(ctx, trial, true, splitList(ns.Str("cells"))...)
			return code, lines, err
		},
		Run: func(ctx context.Context, sp util.M, o runner.MatrixOpts, lock *runner.MatrixLock) (util.M, error) {
			defer runner.CleansUp(util.S(util.Get(sp, "trial", "output_dir")))()
			return runner.RunMatrixLocked(ctx, sp, o, lock)
		},
	})
	grace := ns.IntPtr("timeout_grace")
	var stepOnce sync.Once // the abort path and the normal path may both get here
	appendStep := func(tell func(string)) {
		stepOnce.Do(func() {
			if err := stepSummary(sess); err != nil {
				tell("ci: step summary not written: " + err.Error())
			}
		})
	}

	survivePipe()
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, util.StopSignals...)
	done := make(chan struct{})
	go func() {
		first := true
		var timer *time.Timer
		for {
			select {
			case sig := <-ch:
				util.NoteStop(sig)
				if sig == syscall.SIGHUP {
					hangupOutput()
				}
				cancel()
				if first && grace != nil && *grace >= 0 {
					g := *grace
					timer = time.AfterFunc(time.Duration(g)*time.Second, func() {
						select {
						case <-done:
							return
						default:
						}
						settle := runner.EndNow()
						code := sess.Abort(g, rerunCI(), func(out string) ([]string, []string) {
							runner.PurgeSignInsNow() // before the wait too: a hard kill can come
							return settle(out, endLimit)
						})
						if code != ci.ExitInterrupted {
							return
						}
						fmt.Fprintln(Stderr, ci.Summary(sess.Result()))
						if p, _ := sess.Paths(); p != "" {
							fmt.Fprintln(Stderr, "ci: result "+p)
						}
						for _, r := range util.Maps(sess.Result()["reasons"]) {
							fmt.Fprintln(Stderr, "ci:   "+util.S(r["code"])+": "+util.S(r["message"]))
						}
						appendStep(func(m string) { fmt.Fprintln(Stderr, m) })
						runner.PurgeSignInsNow()
						tellSignIn()
						exit(code)
					})
				}
				first = false
			case <-done:
				if timer != nil {
					timer.Stop()
				}
				return
			}
		}
	}()
	code := sess.Run(ctx)
	if sess.Aborted() {
		select {} // the signal's goroutine says the result and exits
	}
	close(done)
	signal.Stop(ch)

	result := sess.Result()
	say(ci.Summary(result))
	for _, r := range util.Maps(result["reasons"]) {
		// a failed attempt is named too: its worker may not have ended well, or its check found no program
		if util.S(r["severity"]) != ci.SevWarning || r["code"] == "verification_failed" || r["code"] == "check_program_missing" || r["code"] == "env_taken_as_text" || r["code"] == "check_note" || r["code"] == "cleanup_by_hand" || r["code"] == "cleanup_not_confirmed" {
			say("ci:   " + util.S(r["code"]) + ": " + util.S(r["message"]))
		}
	}
	if cov := util.MapOr(result["coverage"]); len(cov) > 0 {
		doubtful, noted := "", 0
		for _, r := range util.Maps(result["runs"]) {
			noted += len(util.List(util.Get(r, "verification", "check_notes")))
		}
		if noted > 0 {
			doubtful = fmt.Sprintf("; %d check(s) in doubt", noted)
		}
		say(fmt.Sprintf("ci: %s run(s) planned, %s passed, %s failed, %s without a trustworthy outcome; cleanup confirmed for %s%s",
			num(cov["planned"]), num(cov["passed"]), num(cov["failed"]), num(cov["unknown"]), num(cov["cleanup_confirmed"]), doubtful))
	}
	resultPath, junitPath := sess.Paths()
	older, claimed := "", sess.Claimed()
	if claimed[0] != "" {
		claimed[0] = filepath.Join(claimed[0], ci.SummaryFile)
	}
	there := slices.DeleteFunc([]string{claimed[1], claimed[2], claimed[0]}, func(at string) bool {
		return !isFile(at) || at == resultPath || at == junitPath || at == sess.SummaryPath()
	})
	if len(there) > 0 {
		older = ". Not the answer of this call: " + strings.Join(there, ", ")
	}
	if resultPath != "" {
		say("ci: result " + resultPath + older)
	} else {
		say("ci: result not written (output unavailable, invocation refused, or artifact write failed; see the reasons above)" + older)
	}
	if junitPath != "" {
		say("ci: junit  " + junitPath)
	}
	if p := sess.SummaryPath(); p != "" {
		say("ci: summary " + p)
	}
	appendStep(say)
	if code == ci.ExitInterrupted {
		fmt.Fprintln(Stderr, "ajx: interrupted. Captured evidence is kept; `"+rerunCI()+"` finishes the remaining stages. It repeats an interrupted cleanup only when the worker never started: `"+sess.StatusCommand()+"` shows it.")
	}
	return code, nil
}
