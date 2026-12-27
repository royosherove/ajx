// Package cli is the ajx command line: the same commands, options, output
// lines and exit codes as skills/ajx/bin/ajx, plus a setup wizard for
// `ajx init`, `--json` output for agents and pipelines, `ajx ci`,
// `ajx version` and `ajx completion`.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
	"github.com/royosherove/ajx/internal/wizard"
)

// Output streams; tests may replace them.
var (
	Stdout io.Writer = util.Stdout
	Stderr io.Writer = util.Stderr
)

// SchemaVersion is the version of every --json document and ci-result.json.
const SchemaVersion = 1

const description = `ajx: deterministic runner for AJX v1 trials (matrix of harness x model x config x repetition).

Commands:
  init <dir> --product NAME [--harness NAME]   scaffold a trial for your chosen CLI
                                   (asks the rest in a terminal; --no-input never asks)
  example <dir>                   generate fictional reports offline; no agent calls
  docs [TOPIC]                    read bundled setup, reporting, artifact and measurement docs
  doctor [trial.toml]              harness/auth/runner availability; model identity vs task identity;
                                   env overrides and collisions; preflight (no secrets printed)
  validate <trial.toml>            check the trial file, print the run plan, prompt hash and env warnings
  run <trial.toml> [--cells a,b] [--runs a-r1,b-r2] [--stages s1,s2] [--dry-run] [--keep-workspace] [--no-synthesis]
  status <trial.toml|matrix-dir> [--tail N]   per-run stage table; --tail adds each executing worker's last N events
  put-back <folder>                bring back what is gone from the project's folder after an attempt; ajx status prints
                                   the line; writes over nothing
  results <trial.toml|matrix-dir>  what to deliver: per run the verified outcome, cleanup, report state, top asks
  compare <before> <after>         after a product change: which asks are gone, still there or new, and the
                                   measured change; each side is a run folder or a trial; no model call
  report <trial.toml> [--no-synthesis | --new-synthesis]   rebuild the report pages from saved files; calls the
                                   reporter model once (paid) only when two or more runs have asks and these
                                   changed since the kept synthesis, or with --new-synthesis
  export <trial.toml|matrix-dir> --run ID [--dest DIR] [--force]   shareable copy of one run: report.html,
                                   journey.html, asks.md with the worker's directories relabeled
  export <trial.toml|matrix-dir> --run ID --ask ASK-001 --format issue   one ask as Markdown text to paste
                                   into a tracker or hand to a coding agent; masked by pattern, read it first
  console [open] <trial>           local web page to review, start and watch a trial (background server)
  console demo <dir>               copy a simulated trial (no agent or model) and open it in the console
  console list | stop [--all]      running console servers; stopping one never stops a run
  console since|wait|note|start|again|state <trial>   the coordinating agent's view of the same trial
  plugins                          list registered harness/auth/runner/check plugins
  ci <trial.toml> [--output DIR]   validate, doctor, run and decide passed|failed|inconclusive;
                                   writes ci-result.json, junit.xml and ci-summary.md (never waits for input)
  version | completion bash|zsh|fish
  update [--check] [--with-skills | --cli-only]   update from public releases; no GitHub login

--json on init, docs, validate, doctor, run, status, results, compare, report, export, update and plugins prints one JSON
document for agents and pipelines.
Start with: ajx docs first-trial   |   Full guide: ajx docs guide
Trial syntax: ajx docs trial   |   Checks: ajx docs checks
Public quickstart: https://ajx.dev/agents/
CLI and JSON reference: https://github.com/royosherove/ajx/blob/main/docs/GO-CLI.md
`

// noSynthesisRun is the help of --no-synthesis for the commands that run a trial.
const noSynthesisRun = "no synthesis at the end. Without this, one more reporter model call groups the asks when two or more runs have asks and no kept synthesis fits them. The calls that narrate each run and extract its asks are made either way"

// ConsoleActions are the console subcommands; anything else after
// `ajx console` is a trial (`ajx console trials/x` opens it).
var ConsoleActions = []string{"open", "serve", "stop", "list", "state", "since", "wait", "note", "start", "again", "demo"}

type cmdFunc func(*Namespace) (int, error)

var handlers = map[*Parser]cmdFunc{}

func on(p *Parser, f cmdFunc) *Parser {
	handlers[p] = f
	return p
}

func jsonFlag(p *Parser, what string) {
	p.Flag("--json", "print "+what+" as one JSON document (schema_version "+fmt.Sprint(SchemaVersion)+")")
}

// BuildParser defines every command and option.
func BuildParser() *Parser {
	p := NewParser("ajx", description)
	p.RawDesc = true
	p.Version = "AJX " + ajx.Version
	p.Add(&Arg{Flags: []string{"--version"}, Dest: "version", Kind: VersionFlag,
		Help: "show program's version number and exit"})
	sub := p.Subcommands("cmd", true)

	s := on(sub.Add("init", "scaffold a trial; use `ajx docs trial` for fields and `ajx docs checks` for success checks"), cmdInit)
	s.Add(&Arg{Dest: "dir", Deferred: true})
	s.Add(&Arg{Flags: []string{"--product"}, Deferred: true, Help: ""})
	s.Opt("--id", "", "")
	s.Flag("--force", "")
	s.Add(&Arg{Flags: []string{"--harness"}, Default: "claude-code"})
	s.Opt("--reporter", "", "")
	s.Opt("--model", "", "worker model (default: the harness default)")
	s.Opt("--reporter-model", "MODEL", "reporter model (default: the harness default)")
	taskInput := s.MutexGroup(false)
	taskInput.Add(s, &Arg{Flags: []string{"--task"}, Metavar: "TEXT",
		Help: "complete worker prompt, written verbatim into task-prompt.md; include allowed materials in this text"})
	taskInput.Add(s, &Arg{Flags: []string{"--task-file"}, Metavar: "FILE",
		Help: "copy a UTF-8 worker prompt into task-prompt.md without changing its bytes"})
	s.Opt("--product-version-cmd", "CMD", "command that records the product version before and after each run")
	s.Add(&Arg{Flags: []string{"--material"}, Kind: Append, Metavar: "TEXT",
		Help: "a URL or document the worker may use (repeatable)"})
	s.Add(&Arg{Flags: []string{"--check"}, Kind: Append, Metavar: "CHECK",
		Help: "success check: a shell command, file:GLOB or http:URL (repeatable)"})
	s.Add(&Arg{Flags: []string{"--check-name"}, Kind: Append, Metavar: "NAME",
		Help: "readable check name; supply one per --check in the same order, or omit all (repeatable)"})
	s.IntOpt("--timeout", "SECONDS", "worker time limit (default 900)", nil)
	s.Opt("--max-budget-usd", "USD", "positive worker budget (default 5 where the harness enforces one: claude-code); excludes reporting calls")
	s.IntOpt("--repetitions", "N", "attempts per cell (default 1)", nil)
	s.Opt("--fixture", "DIR", "starting files copied into every fresh workspace")
	s.Opt("--environment", "NAME", "local (default) or container")
	s.Opt("--image", "IMAGE", "immutable local image id for --environment container")
	s.Opt("--template", "{"+strings.Join(wizard.TemplateNames(), ",")+"}",
		"start from a first-task shape and a real outcome check (a new trial folder, or --force)")
	s.Flag("--wizard", "ask for the trial's settings even when flags are given (needs a terminal)")
	s.Flag("--no-input", "never prompt; missing required flags are an error")
	s.Flag("--yes", "same as --no-input")
	jsonFlag(s, "what was written")

	s = on(sub.Add("example", ""), cmdExample)
	s.Pos("dir", "")

	s = on(sub.Add("docs", "read bundled documentation without network access"), cmdDocs)
	s.OptPos("topic", "first-trial, guide, trial, briefing, environments, console, checks, reporting, artifacts or measurement; omit to list topics")
	jsonFlag(s, "the topic list or document")

	s = on(sub.Add("plugins", ""), cmdPlugins)
	jsonFlag(s, "the plugins")

	s = on(sub.Add("doctor", ""), cmdDoctor)
	s.OptPos("trial", "")
	jsonFlag(s, "the readiness report")
	s.Opt("--cells", "A,B", "ask only for these cells or model groups, as `ajx run --cells` runs them")
	s.Flag("--offline", "check configuration only: skip sign-in, identity, preflight and container checks, and list each one skipped")

	s = on(sub.Add("validate", ""), cmdValidate)
	s.Pos("trial", "")
	s.Opt("--cells", "", "")
	jsonFlag(s, "the plan")

	s = on(sub.Add("run", ""), cmdRun)
	s.Pos("trial", "")
	s.Opt("--cells", "", "")
	s.Opt("--runs", "", "only these attempts, named by id as `ajx status` lists them (a-r1,b-r2); an id that is not in the plan is refused")
	s.Opt("--stages", "", "")
	s.Opt("--output", "DIR", runOutputHelp)
	s.Flag("--dry-run", "start no worker: print the matrix plan as JSON and save it as matrix-plan.json in the trial's output folder")
	s.Flag("--keep-workspace", "")
	s.Flag("--cleaned-by-hand", cleanedByHandHelp)
	s.Flag("--no-synthesis", noSynthesisRun)
	s.Opt("--expect-plan", "SHA", "refuse to start unless the trial still matches this approved plan id (set by `ajx console`)")
	s.Flag("--end-left-worker", endLeftWorkerHelp)
	jsonFlag(s, "the final summary (progress lines go to stderr)")

	s = on(sub.Add("status", ""), cmdStatus)
	s.Pos("trial", "")
	s.IntOpt("--tail", "N", "after the table, the last N worker events of each run still executing (of every run when none is)", nil)
	jsonFlag(s, "the run table")

	s = on(sub.Add("put-back", "after an attempt: bring back what is gone from the project's folder; writes over nothing"), cmdPutBack)
	s.Pos("folder", "the folder with the copies, as `ajx status` prints it")

	s = on(sub.Add("results", "what to deliver, from saved files: per run the verified outcome, cleanup, report state and top asks"), cmdResults)
	s.Pos("trial", "trial.toml, its directory or a matrix output directory")
	jsonFlag(s, "the results")

	s = on(sub.Add("compare", "after a product change, from saved files and without a model: which asks are gone, still there, new or may be the same, and the measured change"), cmdCompare)
	s.Pos("before", "the run or trial from before the change: a run folder (<output>/runs/<run_id>), a trial.toml or a trial output folder")
	s.Pos("after", "the run or trial from after the change, in the same forms")
	jsonFlag(s, "the comparison")

	s = on(sub.Add("report", ""), cmdReport)
	s.Description = "Rebuild the run pages and the matrix report from saved files. No worker runs. When two or more runs have asks, the matrix report groups them (the synthesis). That is one paid call to the reporter model the first time; the answer is kept, and later reports use it without a call. A new call is made only when the runs, their asks, the [reporter] settings or the prompt changed, when the last call failed, or with --new-synthesis."
	s.Pos("trial", "")
	synthesis := s.MutexGroup(false)
	synthesis.Add(s, &Arg{Flags: []string{"--no-synthesis"}, Kind: StoreTrue, Default: false,
		Help: "never call a model: leave the synthesis out of the matrix report (a kept one stays saved for a later report)"})
	synthesis.Add(s, &Arg{Flags: []string{"--new-synthesis"}, Kind: StoreTrue, Default: false,
		Help: "make one reporter model call for a new synthesis even when nothing changed; if it fails, a kept one that is still current is used"})
	jsonFlag(s, "the rendered files")

	s = on(sub.Add("export", ""), cmdExport)
	s.Pos("trial", "")
	s.Add(&Arg{Flags: []string{"--run"}, Required: true, Metavar: "RUN_ID", Help: "run id, for example my-cell-r1"})
	s.Opt("--dest", "DIR", "default <output>/share/<run-id>")
	s.Flag("--force", "overwrite the files in a non-empty --dest, or an existing <ASK_ID>-issue.md")
	s.Opt("--ask", "ASK_ID", "with --format issue: write only this ask, for example ASK-001, as <ASK_ID>-issue.md")
	s.Opt("--format", "FORMAT", "with --ask: issue, a Markdown text for a tracker or a coding agent. Private keys, "+
		"tokens, passwords, account and user names, home folders and e-mail addresses are masked by pattern only: "+
		"read the text before you paste it anywhere")
	jsonFlag(s, "the export summary")

	s = sub.Add("console", "local web page for a trial; see `ajx console --help`")
	acts := s.Subcommands("action", true)
	c := on(acts.Add("open", "open (or reuse) this trial's console; the server runs in the background"), cmdConsole)
	c.Pos("trial", "trial.toml or the directory holding it")
	c.IntOpt("--port", "", "default: a free port", 0)
	c.Flag("--no-open", "print the link without opening a browser")
	c.Flag("--foreground", "serve in this terminal until Ctrl-C")
	c = on(acts.Add("demo", "copy a simulated trial (no agent or model) into DIR and open it"), cmdConsole)
	c.Pos("dir", "")
	c.Flag("--force", "")
	c.Flag("--no-open", "")
	c.Flag("--finished", "also run it to the end first, without pauses: a finished trial to read")
	c.IntOpt("--port", "", "", 0)
	c = on(acts.Add("serve", "internal: serve in this process (`open` starts it in the background)"), cmdConsole)
	c.Pos("trial", "")
	c.IntOpt("--port", "", "", 0)
	c.Flag("--open", "")
	c.Flag("--foreground", "")
	c = on(acts.Add("stop", "stop this trial's console server, or every one with --all (never a run)"), cmdConsole)
	c.Description = "Stop console servers. Runs keep going; reopen a console with `ajx console open`."
	c.OptPos("trial", "trial.toml or its directory; `all` is the same as --all")
	c.Flag("--all", "stop every console server running for you, in any folder; must be written in full").Exact = true
	c.Flag("--json", "print the consoles that --all stops as one JSON document")
	c = on(acts.Add("list", "console servers running for you"), cmdConsole)
	c.Flag("--json", "")
	c = on(acts.Add("state", "everything the page shows, as JSON"), cmdConsole)
	c.Pos("trial", "")
	c = on(acts.Add("since", "for agents: what changed after --cursor, as JSON"), cmdConsole)
	c.Pos("trial", "")
	c.IntOpt("--cursor", "", "", 0)
	c = on(acts.Add("wait", "for agents: block until something changes, then print `since`"), cmdConsole)
	c.Pos("trial", "")
	c.IntOpt("--cursor", "", "", 0)
	c.IntOpt("--timeout", "", "seconds (default 90; keep under your tool-call limit)", 90)
	c = on(acts.Add("note", "for agents: post a short explanation to the page's activity list"), cmdConsole)
	c.Pos("trial", "")
	c.Pos("text", "")
	c.IntOpt("--reply-to", "N", "", nil)
	c = on(acts.Add("start", "for agents: start after the user approved in chat (check, approve, launch)"), cmdConsole)
	c.Pos("trial", "")
	c.Add(&Arg{Flags: []string{"--quote"}, Required: true, Help: "the user's approval, word for word"})
	c.Add(&Arg{Flags: []string{"--plan"}, Required: true, Help: "plan id from `since` (its first 7+ characters); refuses a plan that changed after the user saw it"})
	c.Flag("--accept-warnings", "only when the user accepted the readiness warnings listed by `since`, in their own words")
	c = on(acts.Add("again", "for agents: run a finished trial again after the user asked (new attempt)"), cmdConsole)
	c.Pos("trial", "")
	c.Add(&Arg{Flags: []string{"--quote"}, Required: true, Help: "the user's request, word for word"})
	c.Add(&Arg{Flags: []string{"--plan"}, Required: true, Help: "plan id from `since`; refuses a plan that changed meanwhile"})
	where := c.MutexGroup(true)
	where.Add(c, &Arg{Flags: []string{"--same-folder"}, Kind: StoreTrue, Default: false,
		Help: "one new attempt for each worker in this output folder, same settings (results stay comparable)"})
	where.Add(c, &Arg{Flags: []string{"--fresh-folder"}, Kind: StoreTrue, Default: false,
		Help: "a new, empty output folder (changed settings)"})
	c.Flag("--accept-warnings", "only when the user accepted the readiness warnings listed by `since`, in their own words")

	s = on(sub.Add("ci", "headless evaluation for pipelines: validate, doctor, run, decide; see `ajx docs checks`"), cmdCI)
	s.Pos("trial", "")
	s.Opt("--output", "DIR", "output folder for this evaluation (default: the trial's output_dir); must be fresh unless --allow-reuse")
	s.Opt("--junit", "FILE", "JUnit XML path (default <output>/junit.xml)")
	s.Opt("--result", "FILE", "result JSON path (default <output>/ci-result.json)")
	s.Opt("--policy", "FILE", "acceptance policy (acceptance.toml)")
	s.Opt("--min-success-rate", "R", "verified-success rate each cell needs, 0..1 (default 1)")
	s.Flag("--require-cleanup", "fail when any attempt's cleanup is not confirmed")
	s.Flag("--allow-reuse", "resume an output folder that already holds attempts")
	s.IntOpt("--timeout-grace", "S", "after a cancel signal, seconds to wait for cleanup before writing the result and exiting (default: wait)", nil)
	s.Opt("--cells", "", "only these cells (or model groups)")
	s.Flag("--no-synthesis", noSynthesisRun)
	s.Flag("--skip-doctor", "do not stop when doctor reports problems (still recorded)")

	on(sub.Add("version", "print the AJX version, build and skill fingerprint"), cmdVersion).Flag("--json", "")
	s = on(sub.Add("update", "update the CLI and optionally the skill from public GitHub releases"), cmdUpdate)
	s.Flag("--check", "check available CLI and skill updates without changing files")
	s.Flag("--cli-only", "update only the CLI; keep the installed skill unchanged")
	s.Flag("--with-skills", "update CLI + skill without prompting")
	s.Flag("--yes", "accept CLI + skill (or the explicit --cli-only choice) without prompting")
	s.Flag("--no-input", "never prompt; requires an explicit scope when an update is available")
	s.Flag("--replace", "back up conflicting unmanaged files before replacing them")
	jsonFlag(s, "the update result; use --check or choose an explicit update scope")
	s = on(sub.Add("completion", "print a shell completion script"), cmdCompletion)
	s.Pos("shell", "bash, zsh or fish")
	return p
}

// Main runs the CLI and returns the exit code.
func Main(argv []string) int {
	argv = append([]string(nil), argv...)
	if len(argv) == 0 || (len(argv) == 1 && argv[0] == "help") {
		argv = []string{"--help"}
	}
	if len(argv) >= 2 && argv[0] == "console" && !util.Contains(ConsoleActions, argv[1]) && !strings.HasPrefix(argv[1], "-") {
		argv = append([]string{"console", "open"}, argv[1:]...) // `ajx console trials/x` opens the console
	}
	p := BuildParser()
	ns, err := p.Parse(argv)
	if err != nil {
		var ex *Exit
		if errors.As(err, &ex) {
			if ex.Help && ns.Leaf == p {
				printBanner()
			}
			fmt.Fprint(Stdout, ex.Text)
			return ex.Code
		}
		// Parsing may fail before reaching --json. Preserve the requested
		// output mode even for malformed calls, but honor the "--" delimiter.
		for _, arg := range argv {
			if arg == "--" {
				break
			}
			if arg == "--json" {
				ns.Values["json"] = true
			}
		}
		return reportError(ns, err)
	}
	f := handlers[ns.Leaf]
	if f == nil {
		return 2
	}
	resolveTrialDir(ns)
	defer keepOutput(ns)
	tellOtherAjx(ns)
	code, err := f(ns)
	if err == nil {
		return code
	}
	return reportError(ns, err)
}

// tellOtherAjx names, before a command for a trial, each console of it that another version of ajx
// started: after an update its page works on by the old rules.
func tellOtherAjx(ns *Namespace) {
	trial, action := ns.Str("trial"), ns.Str("action")
	if ns.Str("cmd") == "console" && action == "stop" || trial == "" {
		return
	}
	if plan := filepath.Join(trial, "matrix-plan.json"); isFile(plan) { // status and others take an output folder
		var record struct {
			Trial string `json:"trial_file"`
		}
		if data, err := os.ReadFile(plan); err == nil && json.Unmarshal(data, &record) == nil {
			trial = record.Trial
		}
	}
	render.OtherConsole = func() string { return console.HeldSays(trial) }
	if action != "serve" {
		for _, line := range console.OtherAjxSays(trial) {
			fmt.Fprintln(Stderr, "Note: "+line)
		}
	}
}

// keepOutput notes what a command printed into a file before the first run
// (`ajx validate trial.toml > logs/plan.txt`): the run then knows whose words
// these are. Later commands are noted when they load the trial, also in a pipe;
// here a pipe is not enough, because these commands leave nothing in the folder.
func keepOutput(ns *Namespace) {
	cmd, trial := ns.Str("cmd"), ns.Str("trial")
	if isFile(trial) && Stdout == util.Stdout && util.PrintsIntoFile() && (cmd == "validate" || cmd == "doctor" || cmd == "status" || cmd == "run" && ns.Bool("dry_run")) {
		util.KeepPrinted(filepath.Join(filepath.Dir(spec.Resolve(trial)), console.StateDirName))
	}
}

// ExitCode maps an error to the CLI's exit code and stderr line.
func ExitCode(err error) (int, string, string) {
	var se *spec.Error
	var fe *render.ForeignError
	var ce *console.Error
	var le *runner.LockedError
	var sr *runner.StageRefusalError
	var pr *runner.ProcessRecoveryError
	var ue *UsageError
	switch {
	case errors.As(err, &ue):
		return 2, "usage", ue.Msg
	case errors.As(err, &se):
		return 2, "trial_file_error", "trial file error: " + se.Error()
	case errors.As(err, &fe):
		return 2, "trial_file_error", "trial file error: " + fe.Error()
	case errors.As(err, &ce):
		return 2, "console_error", "console: " + ce.Error()
	case errors.As(err, &le):
		return 3, "locked", "locked: " + le.Error()
	case errors.As(err, &sr):
		return 2, "stage_refused", "stage refused: " + sr.Error()
	case errors.As(err, &pr):
		return 1, "cleanup_unconfirmed", "cleanup unconfirmed: " + pr.Error()
	case errors.Is(err, wizard.ErrStopped):
		return 130, "interrupted", "ajx: " + err.Error()
	case util.Interrupted(err):
		return 130, "interrupted", "ajx: interrupted. Captured evidence is kept; rerun the same command to finish the remaining stages. A rerun repeats an interrupted cleanup only when the worker never started: `ajx status` shows it."
	}
	return 1, "error", "ajx: error: " + err.Error()
}

func reportError(ns *Namespace, err error) int {
	var ue *UsageError
	code, kind, line := ExitCode(err)
	if kind == "interrupted" && ns != nil {
		// An attempt that is past them refuses prepare and execute. (Any other list is safe to type again.)
		if stages := splitList(ns.Str("stages")); util.Contains(stages, "prepare") && !util.Contains(stages, "execute") {
			line = strings.Replace(line, "rerun the same command to finish the remaining stages.", "rerun the same command with "+
				"--runs <attempt> for an attempt that is not prepared yet.", 1)
		} else if util.Contains(stages, "execute") {
			line = strings.Replace(line, "rerun the same command to finish the remaining stages.", "rerun the same command without --stages to "+
				"finish the remaining stages, the reports and their model calls included.", 1)
		}
	}
	if errors.As(err, &ue) {
		PrintUsageError(Stderr, ue)
	} else {
		fmt.Fprintln(Stderr, line)
	}
	if ns != nil && ns.Bool("json") && ns.Values["cmd"] != "console" {
		// The message is the stderr line without the kind's own prefix
		// ("trial file error: "); a usage error's line has no such prefix.
		msg := line
		if i := strings.Index(line, ": "); i >= 0 && kind != "interrupted" && kind != "error" && kind != "usage" {
			msg = line[i+2:]
		}
		emitJSON(util.M{"schema_version": SchemaVersion, "command": ns.Str("cmd"), "ok": false,
			"exit_code": code, "error": util.M{"type": kind, "message": msg}})
	}
	return code
}

func outf(format string, a ...any) { fmt.Fprintf(Stdout, format, a...) }
func outln(a ...any)               { fmt.Fprintln(Stdout, a...) }

func fail(msg string) (int, error) {
	fmt.Fprintln(Stderr, msg)
	return 1, nil
}

// emitJSON prints a document with two-space indentation.
func emitJSON(v any) {
	b, err := util.MarshalIndent(v)
	if err != nil {
		fmt.Fprintln(Stderr, "ajx: cannot encode JSON:", err)
		return
	}
	Stdout.Write(b)
}

// pyDump is Python's print(json.dumps(data, indent=2)) (ASCII-escaped).
func pyDump(v any, ensureASCII bool) {
	b, err := util.MarshalIndent(v)
	if err != nil {
		fmt.Fprintln(Stderr, "ajx: cannot encode JSON:", err)
		return
	}
	if ensureASCII {
		b = []byte(asciiEscape(string(b)))
	}
	Stdout.Write(b)
}

func asciiEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 128:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// shortHome shows a path with ~ for the home directory (Python console._short).
func shortHome(path string) string {
	home := util.Home()
	if home != "" && (path == home || strings.HasPrefix(path, home+string(os.PathSeparator))) {
		return "~" + path[len(home):]
	}
	return path
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

// trialFileCommands take a trial file; a directory holding trial.toml is
// accepted as that file (the console already accepts either).
var trialFileCommands = map[string]bool{"doctor": true, "validate": true, "run": true, "report": true, "ci": true}

func resolveTrialDir(ns *Namespace) {
	cmd := ns.Str("cmd")
	if !trialFileCommands[cmd] {
		return
	}
	p := ns.Str("trial")
	if p != "" && isDir(p) && isFile(filepath.Join(p, "trial.toml")) {
		ns.Values["trial"] = filepath.Join(p, "trial.toml")
	}
}
