package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/res"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
	"github.com/royosherove/ajx/internal/wizard"
)

// interactive is replaceable in tests.
var interactive = Interactive

// wizardIO is the form's input/output (nil = the terminal).
var wizardIO wizard.IO

func initOptions(ns *Namespace) (wizard.Options, error) {
	o := wizard.Options{
		Dir: ns.Str("dir"), Product: ns.Str("product"), ID: ns.Str("id"), Force: ns.Bool("force"),
		Harness: ns.Str("harness"), Reporter: ns.Str("reporter"), Model: ns.Str("model"),
		ReporterModel: ns.Str("reporter_model"), Task: ns.Str("task"), Materials: ns.List("material"),
		TaskVerbatim: ns.Has("task"), CheckNames: ns.List("check_name"), ProductVersionCmd: ns.Str("product_version_cmd"),
		Checks: ns.List("check"), Timeout: ns.Int("timeout", 0), Repetitions: ns.Int("repetitions", 0),
		TimeoutSet: ns.Has("timeout"), RepetitionsSet: ns.Has("repetitions"),
		Fixture: ns.Str("fixture"), Environment: ns.Str("environment"), Image: ns.Str("image"),
		Template: ns.Str("template"),
	}
	if ns.Has("task_file") {
		path := ns.Str("task_file")
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return o, usageErr(ns, "--task-file must name a readable regular file")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return o, usageErr(ns, "cannot read --task-file: "+err.Error())
		}
		if !utf8.Valid(data) || strings.TrimSpace(string(data)) == "" {
			return o, usageErr(ns, "--task-file must contain nonempty UTF-8 text")
		}
		o.Task, o.TaskFile, o.TaskVerbatim = string(data), path, true
	}
	if ns.Has("max_budget_usd") {
		budget, err := strconv.ParseFloat(strings.TrimSpace(ns.Str("max_budget_usd")), 64)
		if err != nil {
			return o, usageErr(ns, "--max-budget-usd must be a finite positive number")
		}
		o.MaxBudgetUSD = &budget
	}
	return o, nil
}

func cmdInit(ns *Namespace) (int, error) {
	plugin.Load("")
	if ns.Has("template") {
		switch {
		case !util.Contains(wizard.TemplateNames(), ns.Str("template")):
			return 2, usageErr(ns, "--template must be one of "+strings.Join(wizard.TemplateNames(), ", "))
		case ns.Has("task") || ns.Has("task_file"):
			return 2, usageErr(ns, "--template writes the task; replace its <...> block in task-prompt.md instead of passing --task or --task-file")
		case ns.Bool("wizard"):
			return 2, usageErr(ns, "--template is not asked in the wizard; pass the settings as flags")
		}
	}
	noInput := ns.Bool("no_input") || ns.Bool("yes") || ns.Bool("json")
	terminal := !noInput && interactive()
	canAsk := terminal && !ns.Has("template") // a template's task is filled in the file, not the form
	if ns.Bool("wizard") && !canAsk {
		return 2, usageErr(ns, "--wizard needs a terminal on stdin and stdout, CI unset and no --no-input/--yes/--json; pass the settings as flags instead")
	}
	o, err := initOptions(ns)
	if err != nil {
		return 2, err
	}
	asked := false
	if canAsk && (ns.Bool("wizard") || len(wizard.Missing(o)) > 0) {
		if err := wizard.Ask(&o, wizardIO); err != nil {
			if errors.Is(err, wizard.ErrAborted) {
				fmt.Fprintln(Stderr, err.Error())
				return 1, nil
			}
			return 1, err
		}
		asked = true
	} else if err := ns.RequireDeferred(nil); err != nil {
		return 2, err
	}
	if !o.KeepTrial {
		if err := wizard.Resolve(&o); err != nil {
			return 2, err
		}
	}
	if asked && !o.KeepTrial {
		ok, err := wizard.Confirm(o, wizardIO)
		if err != nil {
			return 1, err
		}
		if !ok {
			fmt.Fprintln(Stderr, wizard.ErrAborted.Error())
			return 1, nil
		}
		if names := wizard.Appeared(o); len(names) > 0 {
			fmt.Fprintf(Stderr, "%s came or changed in %s while you answered; nothing was written. Run ajx init again.\n", strings.Join(names, " and "), o.Dir)
			return 1, nil
		}
	}
	write := wizard.Write
	if o.KeepTrial {
		write = func(o wizard.Options) (*wizard.Result, error) { return wizard.Keep(o.Dir) }
		o.Checks = nil // of flags that are not used
	}
	r, err := write(o)
	if err != nil {
		return 1, err
	}
	// The same rule as validate and the dry run (spec.NeverFails).
	warnings := []any{}
	for _, raw := range o.Checks {
		if c, err := wizard.ParseCheck(raw); err == nil && c.Type == "shell" && spec.NeverFails(c.Value) {
			w := spec.NeverFailsWarning(c.Value)
			fmt.Fprintln(Stderr, "note: "+w)
			warnings = append(warnings, util.M{"cell": nil, "text": w})
		}
	}
	headless := !terminal
	template := o.Template
	missing := []string{}
	switch {
	case !r.TaskSet && template != "":
		missing = append(missing, "replace the <...> block in "+r.PromptFile+" with your outcome, materials and boundaries")
	case !r.TaskSet:
		missing = append(missing, "describe the task in "+r.PromptFile)
	}
	switch {
	case r.VerifyChecks == 0:
		missing = append(missing, "add a [[verify]] check of the requested outcome to "+r.TrialFile)
	case r.CheckBlank:
		missing = append(missing, "make the marked [[verify]] check in "+r.TrialFile+" stricter")
	}
	// The whole order, once: validate, doctor, then the console when a person
	// is present (the skill's default hand-off) or run when unattended. In the
	// JSON, run keeps its old place (next[2]) and the console follows it.
	nextArgv := [][]string{{"ajx", "validate", r.TrialFile}, {"ajx", "doctor", r.TrialFile},
		{"ajx", "run", r.TrialFile}, {"ajx", "console", r.Dir, "--no-open"}}
	nextWhen := []string{"always", "always", "unattended", "person_present"}
	nextNote := "Run validate, then doctor. The last two are alternatives, run only one: the console when a person is present " +
		"(the default hand-off), or run when unattended (also when the person asked to stay in chat)."
	nextCommands := []string{}
	for _, argv := range nextArgv {
		nextCommands = append(nextCommands, initCommand(argv[1], argv[2], argv[3:]...))
	}
	code := 0
	var problem any
	if !r.Valid {
		code = 2
		problem = util.M{"type": "trial_file_error", "message": r.Problem}
		missing = []string{"fix trial.toml: " + r.Problem}
		nextCommands, nextArgv, nextWhen, nextNote = []string{}, [][]string{}, []string{}, ""
		fmt.Fprintln(Stderr, "trial file error: "+r.Problem)
	}
	next := "Next: "
	if len(missing) > 0 {
		next += strings.Join(missing, " and ") + ". "
	}
	if r.Valid {
		next += "Validate with " + nextCommands[0] + ", then check readiness with " + nextCommands[1] + ". When ready and authorized: "
		if headless {
			next += "if a person is present, hand off with " + nextCommands[3] + " and give them the link; if unattended, use " +
				nextCommands[2] + " (" + initCommand("ci", r.TrialFile) + " for acceptance checks)."
		} else {
			next += "review and start it in the browser with " + initCommand("console", r.Dir) + "; for an unattended run use " +
				nextCommands[2] + " instead."
		}
	}
	if ns.Bool("json") {
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "init", "ok": r.Valid, "exit_code": code, "dir": r.Dir,
			"trial_file": r.TrialFile, "prompt_file": r.PromptFile, "written": strs(r.Written), "kept": strs(r.Kept),
			"prompt_sha256": r.PromptSHA256,
			"trial_id":      nilIfEmpty(r.ID), "harness": nilIfEmpty(r.Harness), "harnesses": strs(r.Harnesses),
			"reporter": nilIfEmpty(r.Reporter), "valid": r.Valid, "problem": nilIfEmpty(r.Problem), "error": problem,
			"next": nextCommands, "next_argv": nextArgv, "next_when": nextWhen, "next_note": nilIfEmpty(nextNote), "missing": missing,
			"warnings": warnings,
			"template": nilIfEmpty(template), "templates": wizard.TemplateNames(),
			"run_requires": []string{"complete the task and success checks", "doctor reports ready", "the trial scope is authorized"}})
		return code, nil
	}
	for _, path := range []string{r.TrialFile, r.PromptFile} {
		if util.Contains(r.Kept, path) {
			outf("exists, not overwritten: %s\n", path)
		} else if util.Contains(r.Written, path) {
			outf("wrote %s\n", path)
		}
	}
	if ns.Has("task_file") && !o.KeepTrial && !o.KeepPrompt {
		outf("task-prompt.md sha256: %s\n", r.PromptSHA256)
	}
	// In a kept trial a worker from a Python plugin may write the reports itself; this CLI cannot tell.
	unsure := util.Contains(r.Kept, r.TrialFile) && slices.ContainsFunc(r.Harnesses, func(h string) bool {
		return strings.HasPrefix(plugin.Source("harness", h), "python:")
	})
	if r.Reporter != "" && !unsure {
		outf("The report is written by %s. To use another agent, set harness under [reporter] in trial.toml "+
			"(ajx plugins shows which can: reporter=True).\n", r.Reporter)
	}
	outln(next)
	if !r.Valid {
		return code, nil
	}
	if !asked {
		return 0, nil
	}
	if o.KeepTrial {
		outf("\nNothing was written. The trial in %s:\n%s\n", r.Dir, wizard.Describe(r.Dir))
	} else if !wizardIO.Accessible && os.Getenv("ACCESSIBLE") == "" {
		// The full-screen form clears its Review step; keep the plan on screen.
		fmt.Fprintln(Stdout)
		fmt.Fprintln(Stdout, wizard.Summary(o, ColorEnabled(os.Stdout)))
	}
	step, err := wizard.NextStep(wizardIO)
	if err != nil {
		return 1, err
	}
	switch step {
	case wizard.NextConsole:
		return consoleOpen(r.TrialFile, consoleOpenOpts{OpenBrowser: true})
	case wizard.NextDoctor:
		return runDoctor(r.TrialFile, false, false)
	}
	return 0, nil
}

func initCommand(action, path string, flags ...string) string {
	// Always quote the absolute path. Quoting "~" would suppress tilde
	// expansion; an absolute path also works for argv-based callers.
	return strings.Join(append([]string{"ajx", action, "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"}, flags...), " ")
}

func usageErr(ns *Namespace, msg string) error { return &UsageError{ns.Leaf, msg} }

func strs(items []string) []any {
	out := make([]any, 0, len(items))
	for _, s := range items {
		out = append(out, s)
	}
	return out
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---------------------------------------------------------------- example, version, completion

func cmdExample(ns *Namespace) (int, error) {
	dir, err := wizard.ResolvePath(ns.Str("dir"))
	if err != nil {
		return 2, err
	}
	output, err := demoGenerate(dir)
	if err != nil {
		fmt.Fprintln(Stderr, err.Error())
		return 2, nil
	}
	outf("Fictional example; no agents or model providers were called.\n%s\n", filepath.Join(output, "index.html"))
	return 0, nil
}

// Build is set by the linker (-ldflags "-X github.com/royosherove/ajx/internal/cli.Build=...").
var Build = ""

func cmdVersion(ns *Namespace) (int, error) {
	if ns.Bool("json") {
		emitJSON(util.M{"schema_version": SchemaVersion, "command": "version", "version": ajx.Version,
			"implementation": "go", "build": nilIfEmpty(Build), "skill_fingerprint": res.Fingerprint(),
			"skill_resources": res.Root()})
		return 0, nil
	}
	line := "AJX " + ajx.Version + " (go"
	if Build != "" {
		line += ", " + Build
	}
	outln(line + ")")
	outf("skill %s (%s)\n", res.Fingerprint(), res.Root())
	// Every installer, also that of an older ajx, runs this once after an update and shows its stderr.
	consoles, _ := console.ListConsoles()
	for _, c := range consoles {
		if by := util.S(c["other_ajx"]); by != "" {
			fmt.Fprintln(Stderr, "Note: "+console.OtherAjxLine(by, util.S(c["short"]), num(c["pid"])))
		}
	}
	return 0, nil
}
