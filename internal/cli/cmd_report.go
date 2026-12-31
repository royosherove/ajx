package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/demo"
	"github.com/royosherove/ajx/internal/export"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

var demoGenerate = demo.Generate

// openConsole is replaceable in tests.
var openConsole = consoleOpen

func cmdReport(ns *Namespace) (int, error) {
	defer tellSignIn()
	return WithSignals(func(ctx context.Context) (int, error) { return reportCmd(ctx, ns) }) // a stop also ends the reporter call
}

func reportCmd(ctx context.Context, ns *Namespace) (int, error) {
	sp, err := spec.Load(ns.Str("trial"), spec.LoadOpts{Reads: true})
	if err != nil {
		return 2, err
	}
	jsonMode := ns.Bool("json")
	out := util.S(util.Get(sp, "trial", "output_dir"))
	log := func(m string) { fmt.Fprintln(Stderr, m) } // stdout is the path or the JSON document only
	if err := runner.Question(out, false); err != nil {
		return 2, err
	}
	runner.SayUndone(out, false, log)
	since := inputsSince(out, sp, true)
	changed := since.Since()
	runner.EndLostComparison(sp, log)
	defer runner.NoteLaunches(out, util.S(sp["_output_name"]))()
	unlock, err := render.LockReport(ctx, out, log)
	if err != nil {
		return 1, err
	}
	var rendered []any
	for _, d := range runDirs(out) {
		if ctx.Err() != nil {
			unlock()
			return 1, ctx.Err()
		}
		if isFile(filepath.Join(d, "run.json")) {
			if err := render.RunReport(d, changed); err != nil {
				unlock()
				return 1, render.NotReported(d, err)
			}
			rendered = append(rendered, filepath.Base(d))
		}
	}
	unlock()
	calls := func(m string) {
		if strings.HasPrefix(m, "synthesis: one reporter model call") {
			if _, note := spec.ReporterKeyProblem(sp, nil); strings.HasPrefix(note, builtin.PayerChanges) {
				log("WARNING " + note)
			}
			if plan, err := spec.RunPlan(sp, nil); err == nil {
				if note := spec.ReportPayer(sp, plan); note != "" {
					log("NOTE " + note)
				}
			}
		}
		log(m)
	}
	if err := render.MatrixReport(sp, render.MatrixOpts{Synthesize: !ns.Bool("no_synthesis"), Fresh: ns.Bool("new_synthesis"), Log: calls, Ctx: ctx, ChangedSince: changed}); err != nil {
		return 1, err
	}
	index := filepath.Join(out, "index.html")
	if jsonMode {
		if rendered == nil {
			rendered = []any{}
		}
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "report", "ok": true, "exit_code": 0, "output_dir": out,
			"index": index, "matrix_markdown": filepath.Join(out, "matrix.md"), "matrix_json": filepath.Join(out, "matrix.json"),
			"runs_rendered": rendered, "synthesis": !ns.Bool("no_synthesis"), "changed_since": changedList(since)})
		return 0, nil
	}
	if changed != "" {
		log(changedLine(changed))
	}
	outln(index)
	return 0, nil
}

func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h := util.Home(); h != "" {
			return h + p[1:]
		}
	}
	return p
}

func dirNonEmpty(p string) bool {
	entries, err := os.ReadDir(p)
	return err == nil && len(entries) > 0
}

func absClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		if r, err := filepath.EvalSymlinks(a); err == nil {
			return r
		}
		return a
	}
	return p
}

func cmdExport(ns *Namespace) (int, error) {
	out, sp, err := outputOf(ns.Str("trial"))
	if err != nil {
		return 2, err
	}
	jsonMode := ns.Bool("json")
	failJ := func(msg string) (int, error) {
		if jsonMode {
			fmt.Fprintln(Stderr, msg)
			emitJSON(util.M{"schema_version": SchemaVersion, "command": "export", "ok": false, "exit_code": 1,
				"error": util.M{"type": "export_error", "message": msg}})
			return 1, nil
		}
		return fail(msg)
	}
	id := ns.Str("run")
	if id == "" || filepath.Base(id) != id || id == "." || id == ".." || strings.HasSuffix(id, "/") {
		return failJ(fmt.Sprintf("export: --run takes a run id such as my-cell-r1, not %s", spec.Repr(id)))
	}
	issue := ns.Has("ask") || ns.Has("format")
	if issue {
		ask, format := ns.Str("ask"), ns.Str("format")
		switch {
		case ns.Has("format") && format != "issue":
			return failJ(fmt.Sprintf("export: --format takes issue, not %s", spec.Repr(format)))
		case !ns.Has("format"):
			return failJ("export: --ask needs --format issue")
		case !ns.Has("ask"):
			return failJ("export: --format issue needs --ask with an ask id such as ASK-001")
		case !askIDRe.MatchString(ask):
			return failJ(fmt.Sprintf("export: --ask takes an ask id such as ASK-001, not %s", spec.Repr(ask)))
		}
	}
	if err := runner.Question(out, false); err != nil {
		return failJ(err.Error())
	}
	runsDir := filepath.Join(out, "runs")
	runDir := filepath.Join(runsDir, id)
	if !isDir(runDir) {
		var known []string
		for _, d := range runDirs(out) {
			known = append(known, filepath.Base(d))
		}
		msg := fmt.Sprintf("export: run %s not found in %s", spec.Repr(id), runsDir)
		if len(known) > 0 {
			msg += "; runs: " + strings.Join(known, ", ")
		} else {
			msg += "; no runs recorded there"
		}
		return failJ(msg)
	}
	dest := filepath.Join(out, "share", id)
	if d := ns.Str("dest"); d != "" {
		dest = expandUser(d)
	}
	if absClean(dest) == absClean(runDir) {
		return failJ(fmt.Sprintf("export: --dest must not be the run directory itself (%s)", runDir))
	}
	changed := ""
	since := inputsSince(out, sp, true)
	if since != nil {
		changed = since.Since()
	}
	if changed != "" {
		fmt.Fprintln(Stderr, changedLine(changed))
	}
	runner.SayUndone(out, true, func(line string) { fmt.Fprintln(Stderr, line) }) // before a file that is made to be handed on
	if issue {
		return exportAskIssue(ns, id, runDir, dest, failJ, func(names []string) { noteExport(out, sp, dest, names) })
	}
	if isDir(dest) && dirNonEmpty(dest) && !ns.Bool("force") {
		return failJ(fmt.Sprintf("export: %s is not empty; pass --force to overwrite its report.html, journey.html and asks.md", dest))
	}
	asOnDisk, err := render.AsOnDisk(runDir, changed)
	if err != nil {
		return failJ("export: " + err.Error())
	} else if asOnDisk != "" {
		// A page made anew can have again what the person took out of this one.
	} else if err := render.RefreshOutcome(runDir); err != nil {
		return failJ("export: " + err.Error())
	} else if run := util.ReadMap(filepath.Join(runDir, "run.json")); since != nil && len(run) > 0 && util.S(run["changed_since_this_run"]) != changed {
		// The copy must say it too. Pages that cannot be written again are copied as they are: the line above said it.
		_ = render.RunReport(runDir, changed)
	}
	summary, err := export.ExportRun(runDir, dest, export.ExportOpts{})
	if err != nil {
		var ee *export.Error
		var pe *fs.PathError
		if errors.As(err, &ee) || errors.As(err, &pe) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return failJ("export: " + err.Error())
		}
		return failJ("export: " + err.Error())
	}
	if asOnDisk != "" {
		summary["warnings"] = append([]any{asOnDisk}, util.List(summary["warnings"])...)
	}
	noteExport(out, sp, dest, util.Strings(summary["files"]))
	counts := util.MapOr(summary["replacements"])
	order := util.Strings(summary["replacement_order"])
	if len(order) == 0 {
		order = util.SortedKeys(counts)
	}
	if jsonMode {
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "export", "ok": true, "exit_code": 0,
			"run_id": id, "dest": summary["dest"], "files": util.Or(summary["files"], []any{}), "replacements": counts,
			"replacement_order": strs(order), "warnings": util.Or(summary["warnings"], []any{}),
			"changed_since": changedList(since)})
		return 0, nil
	}
	outln(util.Str(summary["dest"]))
	for _, name := range util.Strings(summary["files"]) {
		outf("  %s\n", name)
	}
	var parts []string
	for _, label := range order {
		parts = append(parts, fmt.Sprintf("%s x %s", util.Str(counts[label]), label))
	}
	if len(parts) == 0 {
		outln("replacements: none")
	} else {
		outln("replacements: " + strings.Join(parts, ", "))
	}
	for _, note := range util.Strings(summary["warnings"]) {
		outf("note: %s\n", note)
	}
	outln("Review before sharing: exported reports still contain the agent's commands and outputs, " +
		"account identifiers, and URLs.")
	return 0, nil
}

// changedList is what changed since the runs, for a JSON document; null when that is not known.
func changedList(c *spec.InputCheck) any {
	if c == nil || (c.Record == nil || c.Older) && len(c.Changed) == 0 {
		return nil
	}
	return strs(c.Changed)
}

// noteExport keeps a copy written beside the trial from looking like a new input file.
func noteExport(out string, sp util.M, dest string, names []string) {
	if sp = trialOf(out, sp); sp == nil {
		return
	}
	for i, name := range names {
		names[i] = filepath.Join(dest, name)
	}
	spec.NoteOwnFiles(sp, names)
}

var askIDRe = regexp.MustCompile(`^[Aa][Ss][Kk]-[0-9]{1,9}$`)

// issueReadFirst is printed on standard error after every issue text.
const issueReadFirst = "Read %s once, from top to bottom, before you post it: AJX cannot know every secret, and one can stand there " +
	"that no line above names."

// exportAskIssue is `export --ask ID --format issue`: one ask as a Markdown file.
func exportAskIssue(ns *Namespace, id, runDir, dest string, failJ func(string) (int, error), noteExport func([]string)) (int, error) {
	summary, err := export.ExportAskIssue(runDir, dest, ns.Str("ask"), ns.Bool("force"), export.ExportOpts{})
	if err != nil {
		return failJ("export: " + err.Error())
	}
	noteExport(util.Strings(summary["files"]))
	name := util.Strings(summary["files"])[0]
	masked := util.MapOr(summary["masked"])
	var maskedParts []string
	for _, kind := range util.Strings(summary["masked_order"]) {
		maskedParts = append(maskedParts, fmt.Sprintf("%s x %s", util.Str(masked[kind]), kind))
	}
	maskedLine := "masked by pattern: 0 values (this does not mean that the text holds no secret)"
	if len(maskedParts) > 0 {
		maskedLine = "masked by pattern: " + strings.Join(maskedParts, ", ")
	}
	if edited, _ := util.EditedPage(filepath.Join(runDir, "asks.md")); edited {
		fmt.Fprintf(Stderr, "asks.md in %s was changed, or an older ajx wrote it. %s is made from asks.json and events.jsonl: what you took out of asks.md can be in it. "+
			"Clean those first, then type this again\n", runDir, name)
	}
	fmt.Fprintln(Stderr, maskedLine)
	fmt.Fprintln(Stderr, export.LeftLines(util.List(summary["could_be_secret"]), name))
	fmt.Fprintf(Stderr, issueReadFirst+"\n", name)
	counts := util.MapOr(summary["replacements"])
	order := util.Strings(summary["replacement_order"])
	if ns.Bool("json") {
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "export", "ok": true, "exit_code": 0,
			"run_id": id, "ask_id": summary["ask_id"], "format": "issue", "dest": summary["dest"], "files": summary["files"],
			"replacements": counts, "replacement_order": strs(order), "masked": masked,
			"masked_order": summary["masked_order"], "could_be_secret": summary["could_be_secret"], "warnings": summary["warnings"]})
		return 0, nil
	}
	outln(util.Str(summary["dest"]) + "/" + name)
	var parts []string
	for _, label := range order {
		parts = append(parts, fmt.Sprintf("%s x %s", util.Str(counts[label]), label))
	}
	if len(parts) == 0 {
		outln("replacements: none")
	} else {
		outln("replacements: " + strings.Join(parts, ", "))
	}
	for _, note := range util.Strings(summary["warnings"]) {
		outf("note: %s\n", note)
	}
	return 0, nil
}

// ---------------------------------------------------------------- console

// resolved is p as an absolute path with links resolved as far as the path
// exists (Python's Path.resolve), or p itself when it cannot be made absolute.
func resolved(p string) string {
	raw := p // not cleaned: ".." after a link must be read from the link's target
	if wd, err := os.Getwd(); err == nil && !filepath.IsAbs(p) {
		raw = wd + string(os.PathSeparator) + p
	}
	if r, err := filepath.EvalSymlinks(raw); err == nil {
		return r
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return resolveFrom(abs, 0)
}

func resolveFrom(abs string, depth int) string {
	rest := ""
	for cur := abs; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		// A link whose target is gone: follow it by hand, as Path.resolve does.
		if fi, err := os.Lstat(cur); err == nil && fi.Mode()&os.ModeSymlink != 0 && depth < 40 {
			if target, err := os.Readlink(cur); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(cur), target)
				}
				return resolveFrom(filepath.Join(target, rest), depth+1)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest, cur = filepath.Join(filepath.Base(cur), rest), parent
	}
}

// stopAllConsoles is console.StopAll, replaceable in tests so they never touch other consoles.
var stopAllConsoles = console.StopAll

// reportStopAll says what `console stop --all` did and returns the exit code:
// 1 when a console is still running. With --json the list was the answer;
// only the consoles that were not stopped are added, on stderr.
func reportStopAll(results []console.StopOutcome, asJSON bool) int {
	stopped, ended, code := 0, 0, 0
	for _, r := range results {
		switch r.Outcome {
		case "stopped":
			stopped++
		case "ended":
			ended++
		}
	}
	if !asJSON {
		if len(results) == 0 {
			outln("no console was running")
		} else {
			outf("stopped %d console(s); runs keep going\n", stopped)
		}
		if ended > 0 {
			outf("%d console(s) had already ended\n", ended)
		}
	}
	for _, r := range results {
		if r.Outcome == "failed" {
			fmt.Fprintf(Stderr, "console stop: pid %s (%s) was not stopped: %s\n", num(r.Console["pid"]),
				util.Str(r.Console["short"]), r.Why)
			code = 1
		}
	}
	return code
}

// announceStopAll prints, before any of them is stopped, each console that
// `console stop --all` will stop, and marks those outside the current folder.
func announceStopAll(consoles []console.M, asJSON bool) {
	cwd, cwdErr := os.Getwd()
	cwd = resolved(cwd)
	list := make([]any, 0, len(consoles))
	lines := make([]string, 0, len(consoles))
	for _, c := range consoles {
		folder := util.Str(c["trial"])
		if i := strings.LastIndexByte(folder, os.PathSeparator); i > 0 {
			folder = folder[:i] // filepath.Dir would clean ".." away before links are followed
		} else {
			folder = filepath.Dir(folder)
		}
		folder = resolved(folder)
		rel, err := filepath.Rel(cwd, folder)
		other := cwdErr != nil || err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator))
		list = append(list, console.M{"pid": c["pid"], "trial": c["trial"], "folder": folder, "other_folder": other})
		mark := ""
		if other {
			mark = "  (outside the current folder)"
		}
		lines = append(lines, fmt.Sprintf("  pid %7s  %s%s", num(c["pid"]), util.Str(c["short"]), mark))
	}
	if asJSON {
		emitJSON(console.M{"consoles": list, "count": len(list)})
		return
	}
	if len(lines) > 0 {
		outf("stopping %d console(s):\n%s\n", len(lines), strings.Join(lines, "\n"))
	}
}

type consoleOpenOpts struct {
	Port        int
	OpenBrowser bool
	Foreground  bool
}

// execProgram replaces this process with argv; a test hook.
var execProgram = func(argv []string) error {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path, argv, os.Environ())
}

func consoleOpen(trial string, o consoleOpenOpts) (int, error) {
	if o.Foreground {
		tf, err := console.TrialFile(trial)
		if err != nil {
			return 2, err
		}
		reuse := console.ServerInfo(tf) != nil
		release := func() {}
		if !reuse {
			if reuse, release, err = console.ReserveForeground(tf); err != nil {
				return 2, err
			}
		}
		if !reuse {
			// It goes on as `ajx console serve <absolute trial> ... --foreground`, in this
			// terminal and under this pid, so `console list` and `stop --all` see it.
			err := execProgram(console.ForegroundArgv(tf, o.Port, o.OpenBrowser))
			release()
			if err != nil {
				return 2, console.Errorf("the console did not start: %s", err.Error())
			}
			return 0, nil
		}
		// One console serves this trial already: it is reused, as without the flag.
	}
	info, err := console.OpenConsole(trial, console.OpenOpts{Port: o.Port, OpenBrowser: o.OpenBrowser})
	if err != nil {
		return 2, err
	}
	tf, err := console.TrialFile(trial)
	if err != nil {
		return 2, err
	}
	where := console.ShortTrial(tf)
	outf("AJX Console: %s\n", util.Str(info["url"]))
	if util.Truthy(info["not_opened"]) {
		outf("Not opened in the browser: this console gave no one-time link (an older ajx may have started it), and the link above would show its key to other users of this machine. "+
			"Open the link above yourself, or start a new console: ajx console stop %s, then ajx console open %s\n", where, where)
	}
	started, stops := "Already running in the background", "it stops after 30 idle minutes or with"
	if util.Truthy(info["started"]) {
		started = "Started in the background"
	} else if util.Truthy(info["foreground"]) {
		started, stops = "Already running in a terminal", "it stops after 30 idle minutes, with Ctrl-C there or with"
	}
	outf("%s (pid %s); %s: ajx console stop %s\n", started, num(info["pid"]), stops, where)
	if o.Foreground {
		outln("Not started in this terminal: one trial has one console. Stop that one first to serve here.")
	}
	outln("Closing the page, this terminal or the chat never stops a run.")
	outf("Agents catch up with: ajx console since %s --cursor 0\n", where)
	others := 0
	consoles, err := console.ListConsoles()
	if err != nil {
		outf("Other consoles were not counted: %s\n", err.Error())
	}
	for _, c := range consoles {
		if util.Int(c["pid"], -1) != util.Int(info["pid"], -2) {
			others++
		}
	}
	if others > 0 {
		outf("%d other console(s) running: ajx console list (ajx console stop --all stops them)\n", others)
	}
	return 0, nil
}

func cmdConsole(ns *Namespace) (int, error) {
	trial := ns.Str("trial")
	switch ns.Str("action") {
	case "demo":
		tf, err := console.CopyDemo(ns.Str("dir"), ns.Bool("force"))
		if err != nil {
			return 2, err
		}
		outf("Copied the console demo to %s. Its worker is simulated: no agent, model or network is used.\n",
			shortHome(filepath.Dir(tf)))
		if ns.Bool("finished") {
			var out string
			_, failed := WithSignals(func(ctx context.Context) (int, error) {
				var err error
				out, err = demo.Finish(ctx, tf)
				return 0, err
			})
			if failed != nil {
				return 1, failed
			}
			outf("Ran it to the end without pauses. Reports: %s\n", filepath.Join(out, "index.html"))
		}
		for _, line := range console.OtherAjxSays(tf) {
			fmt.Fprintln(Stderr, "Note: "+line)
		}
		return openConsole(tf, consoleOpenOpts{Port: ns.Int("port", 0), OpenBrowser: !ns.Bool("no_open")})
	case "open":
		return consoleOpen(trial, consoleOpenOpts{Port: ns.Int("port", 0), OpenBrowser: !ns.Bool("no_open"),
			Foreground: ns.Bool("foreground")})
	case "serve":
		foreground := ns.Bool("foreground")
		announce := func(url string) { outf("serving %s\n", url) }
		if foreground {
			announce = func(url string) {
				outf("AJX Console: %s\nPress Ctrl-C to stop it; runs keep going.\n", url)
			}
		}
		err := console.Serve(trial, console.ServeOpts{Port: ns.Int("port", 0), OpenBrowser: ns.Bool("open"),
			Announce: announce, Foreground: foreground})
		if err != nil {
			return 2, err
		}
		if foreground {
			outln("AJX Console stopped; runs keep going.")
		}
		return 0, nil
	case "stop":
		all := ns.Bool("all")
		if trial == "all" {
			if _, err := os.Stat("all"); err != nil {
				all = true
			}
		}
		if all {
			asJSON := ns.Bool("json")
			results, err := stopAllConsoles(func(consoles []console.M) { announceStopAll(consoles, asJSON) })
			if err != nil {
				return 2, err
			}
			return reportStopAll(results, asJSON), nil
		}
		if trial == "" {
			running, err := console.ListConsoles()
			msg := "console stop: name a trial, or stop every console with: ajx console stop --all"
			if err != nil {
				msg += " (how many run is not known: " + err.Error() + ")"
			} else if len(running) > 0 {
				msg += fmt.Sprintf(" (%d running; see ajx console list)", len(running))
			} else {
				msg += " (none is running)"
			}
			return fail(msg)
		}
		cursor := console.JournalCursor(trial)
		stopped, err := console.StopConsole(trial)
		if err != nil {
			return 2, err
		}
		if stopped {
			outln("console stopped; runs keep going")
			if console.DroppedSince(trial, cursor) {
				outln("a start was still being prepared: it was dropped, and nothing was started for it")
			}
		} else {
			line := "no console was running for this trial"
			if pid, other := console.OtherConsole(trial); pid != 0 {
				line += fmt.Sprintf("; process %d serves another trial file of the folder and goes on: %s", pid, other)
			}
			outln(line)
		}
		return 0, nil
	case "list":
		consoles, err := console.ListConsoles()
		if err != nil {
			return 2, err
		}
		if ns.Bool("json") {
			list := make([]any, 0, len(consoles))
			for _, c := range consoles {
				list = append(list, c)
			}
			emitJSON(list)
			return 0, nil
		}
		if len(consoles) == 0 {
			outln("no console is running")
			return 0, nil
		}
		for _, c := range consoles {
			url := util.Str(c["url"])
			if url == "" {
				url = "(starting or unreachable)"
			}
			outf("pid %7s  up %9s  %s\n    %s\n", num(c["pid"]), util.Str(c["elapsed"]), util.Str(c["short"]), url)
			if by := util.S(c["other_ajx"]); by != "" {
				outf("    started by %s: its page follows the rules of that one. End it with: kill %s (runs keep going)\n", by, num(c["pid"]))
			}
		}
		outln("Stop one with: ajx console stop <trial>; all with: ajx console stop --all (runs keep going)")
		return 0, nil
	case "state":
		snap, err := console.Snapshot(trial, console.SnapshotOpts{})
		if err != nil {
			return 2, err
		}
		emitJSON(snap)
		return 0, nil
	case "since":
		data, err := console.Since(trial, ns.Int("cursor", 0), true)
		if err != nil {
			return 2, err
		}
		emitJSON(data)
		return 0, nil
	case "wait":
		return WithSignals(func(ctx context.Context) (int, error) {
			data, err := console.Wait(ctx, trial, ns.Int("cursor", 0), ns.Int("timeout", 90))
			if err != nil {
				return 2, err
			}
			emitJSON(data)
			return 0, nil
		})
	case "note":
		reply := ns.Int("reply_to", 0)
		entry, err := console.Note(trial, ns.Str("text"), reply, "agent")
		if err != nil {
			return 2, err
		}
		where := "in the journal; the console is not running, so the user sees it when it is opened again"
		if console.ServerInfo(trial) != nil || len(console.OtherAjxSays(trial)) > 0 {
			where = "on the console's Activity tab"
		}
		line := "posted note #" + num(entry["n"])
		if ns.Has("reply_to") && reply != 0 {
			line += fmt.Sprintf(" replying to #%d", reply)
		}
		outln(line + " " + where)
		return 0, nil
	case "start":
		if err := console.CheckQuote(ns.Str("quote")); err != nil {
			return 2, err
		}
		if err := console.PreflightStart(trial, ns.Str("plan")); err != nil {
			return 2, err
		}
		outln(console.StartSays(trial) + "; checking readiness first for this plan: ajx validate, then ajx doctor when its last check does not count any more...")
		entry, err := console.Start(trial, console.StartOpts{Actor: "agent", Via: "chat", Plan: ns.Str("plan"),
			Quote: ns.Str("quote"), AcceptWarnings: ns.Bool("accept_warnings")})
		if err != nil {
			return 2, err
		}
		outf("started %s (pid %s); the console shows it live, and `ajx console wait` returns when it changes\n",
			util.Str(entry["command"]), num(entry["pid"]))
		return 0, nil
	case "again":
		if err := console.CheckQuote(ns.Str("quote")); err != nil {
			return 2, err
		}
		left, same, runs, _ := console.Starts(trial)
		mode, later := "fresh-folder", ""
		if ns.Bool("same_folder") {
			mode, runs, later = "same-folder", same, console.Later(trial)
		} else {
			left = nil
		}
		outf("run again (%s): this starts %s; checking readiness first (ajx validate, then ajx doctor)...\n", mode, console.Agents(runs))
		if later != "" {
			outln(later)
		}
		if mode == "fresh-folder" {
			outf("%s", console.LeftSays(trial))
		}
		entry, err := console.RunAgain(trial, console.AgainOpts{Actor: "agent", Via: "chat", Mode: mode, Plan: ns.Str("plan"),
			Quote: ns.Str("quote"), AcceptWarnings: ns.Bool("accept_warnings")})
		if err != nil {
			return 2, err
		}
		outf("started %s (pid %s); earlier attempts are kept as they were\n", util.Str(entry["command"]), num(entry["pid"]))
		if len(left) > 0 {
			outf("not started: %s, left from before; `ajx console start`, or Resume on the page, starts them\n", console.AttemptList(left))
		}
		return 0, nil
	}
	return 2, nil
}

// num formats a JSON number as Python prints an int.
func num(v any) string {
	if f, ok := util.Num(v); ok && f == float64(int64(f)) {
		return fmt.Sprint(int64(f))
	}
	return util.Str(v)
}
