package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/royosherove/ajx/internal/advice"
	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
	"github.com/royosherove/ajx/internal/wizard"
)

func cmdValidate(ns *Namespace) (int, error) {
	r := newReport("validate", ns.Bool("json"))
	code, err := validate(ns.Str("trial"), splitList(ns.Str("cells")), r, true)
	if err != nil {
		return code, err
	}
	r.doc["ok"] = true
	r.doc["exit_code"] = code
	r.emit()
	return code, nil
}

// Validate runs `ajx validate` and returns its lines and document, for a caller
// that asks by itself where the attempts would start: it knows their output folder.
func Validate(trial string, cells []string) ([]string, util.M, error) {
	r := newReport("validate", true)
	_, err := validate(trial, cells, r, false)
	return r.lines, r.doc, err
}

// promptSpace is what may surround a prompt line. It is spelled out so the
// Python CLI trims the same characters.
const promptSpace = " \t\r\n\f\v"

// taskPlaceholderLines returns the lines `ajx init` writes into
// task-prompt.md for the author to replace, read from the scaffold itself.
func taskPlaceholderLines() []string {
	_, prompt, err := wizard.Render(wizard.Options{ID: "placeholder"}, "")
	start := strings.Index(prompt, "<")
	if err != nil || start < 0 {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(prompt[start:], "\n") {
		if line = strings.Trim(line, promptSpace); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// taskWarnings reports a task prompt that still holds a line of the
// scaffold's placeholder: such a trial loads, but has no real task. (An
// empty prompt never gets here: the trial file does not load.)
func taskWarnings(sp util.M) []string {
	task := util.MapOr(sp["task"])
	text, path := util.S(task["prompt_text"]), util.Str(task["prompt_path"])
	placeholder := taskPlaceholderLines()
	for _, line := range strings.Split(text, "\n") {
		if util.Contains(placeholder, strings.Trim(line, promptSpace)) {
			return []string{fmt.Sprintf("task prompt still holds the placeholder text from ajx init: replace the <...> "+
				"lines in %s with the real task", path)}
		}
	}
	return nil
}

// trialWarnings are the warnings about the trial as a whole, in the order
// validate and the dry run print them.
func trialWarnings(sp util.M, plan []spec.PlanItem) (warnings, notes []string) {
	starting, notes := spec.StartingFileWords(sp)
	warnings = append(append(append(taskWarnings(sp), starting...), append(spec.OutsideLinkWarnings(sp), spec.GitCheckWarnings(sp)...)...), runner.PreparedInside(sp, plan)...)
	warnings = append(append(warnings, spec.CheckWarnings(sp)...), spec.BudgetWarnings(sp, plan)...)
	warnings = append(append(warnings, spec.RunnerWarnings(sp, plan)...), append(spec.CellWarnings(sp, plan), spec.AccountWarnings(sp, plan)...)...)
	warnings = append(append(warnings, spec.LifetimeWarnings(sp, plan)...), spec.HTTPCheckWarnings(sp, plan)...)
	warnings = append(append(warnings, spec.PortWarnings(sp, plan)...), spec.OwnServerWarnings(sp, plan)...)
	warnings = append(warnings, spec.CargoWarnings(sp, plan)...)
	return append(warnings, spec.ShellWarnings(sp, plan)...), notes
}

func runID(cell util.M, rep int) string { return fmt.Sprintf("%s-r%d", util.Str(cell["id"]), rep) }

func validate(trial string, cells []string, r *report, place bool) (int, error) {
	sp, err := spec.Load(trial, spec.LoadOpts{})
	if err != nil {
		return 2, err
	}
	spec.NoteSecrets(sp)
	plan, err := spec.RunPlan(sp, cells)
	if err != nil {
		return 2, err
	}
	if problems := pythonPluginProblems(sp, nil); len(problems) > 0 {
		return 2, spec.Errorf("%s", strings.Join(problems, "; "))
	}
	var dropped []string
	if inside := runner.RootProblem(sp, plan); inside != "" && place {
		dropped = append(dropped, inside)
	}
	for _, item := range plan {
		for _, problem := range spec.SettingProblems(sp, item.Cell) {
			dropped = append(dropped, "cell "+util.Str(item.Cell["id"])+": "+problem)
		}
	}
	if why, _ := spec.ReporterKeyProblem(sp, nil); why != "" {
		dropped = append(dropped, why)
	}
	if len(dropped) > 0 {
		return 2, spec.Errorf("%s", strings.Join(util.Uniq(dropped), "; "))
	}
	t := util.MapOr(sp["trial"])
	task := util.MapOr(sp["task"])
	sha := util.S(sp["sha256"])
	r.line("trial %s product=%s trial_sha256=%s", util.Str(t["id"]), util.Str(t["product"]), util.Clip(sha, 16))
	r.line("prompt %s sha256=%s", util.Str(task["prompt_path"]), util.Str(task["prompt_sha256"]))
	r.line("cells=%d repetitions=%s runs=%d parallel=%s", len(util.List(sp["cells"])), util.Str(t["repetitions"]), len(plan),
		util.Str(t["parallel"]))
	r.doc["trial"] = util.M{"id": t["id"], "product": t["product"], "path": sp["path"], "sha256": sha}
	r.doc["prompt"] = util.M{"path": task["prompt_path"], "sha256": task["prompt_sha256"]}
	r.doc["repetitions"] = t["repetitions"]
	r.doc["parallel"] = t["parallel"]
	r.doc["runs"] = []any{}
	wanted := map[string]bool{}
	for _, item := range plan {
		c := item.Cell
		wanted[util.Str(c["id"])] = true
		line := fmt.Sprintf("  %s: %s model=%s config=%s auth=%s", runID(c, item.Rep), util.Str(c["harness"]),
			util.OrStr(util.S(c["model"]), "harness default"), util.Str(c["config"]), util.OrStr(util.S(c["auth"]), "default"))
		env := spec.EnvironmentFor(sp, c)
		if env != nil {
			line += fmt.Sprintf(" environment=%s agent_configuration=%s", util.OrStr(util.S(c["environment"]), "ajx-local"),
				util.OrStr(util.S(c["agent_configuration"]), "legacy"))
		}
		r.line("%s", line)
		r.list("runs", util.M{"run_id": runID(c, item.Rep), "cell": c["id"], "repetition": item.Rep, "harness": c["harness"],
			"model": c["model"], "config": c["config"], "auth": c["auth"], "environment": c["environment"],
			"agent_configuration": c["agent_configuration"], "backend": util.Get(env, "backend")})
	}
	identity := "unset"
	if util.Truthy(task["identity_cmd"]) {
		identity = "set"
	}
	r.line("verify checks=%d setup=%d teardown=%d preflight=%d task identity_cmd=%s", len(util.List(sp["verify"])),
		len(util.List(sp["setup"])), len(util.List(sp["teardown"])), len(util.List(sp["preflight"])), identity)
	r.line("output_dir=%s", util.Str(t["output_dir"]))
	r.doc["cells"] = len(util.List(sp["cells"]))
	r.doc["verify_checks"] = len(util.List(sp["verify"]))
	r.doc["setup"] = len(util.List(sp["setup"]))
	r.doc["teardown"] = len(util.List(sp["teardown"]))
	r.doc["preflight"] = len(util.List(sp["preflight"]))
	r.doc["identity_cmd_set"] = identity == "set"
	r.doc["output_dir"] = t["output_dir"]
	r.doc["warnings"] = []any{}
	var unfilled []string
	for _, item := range plan {
		for _, why := range spec.MissingKeys(sp, item.Cell, nil) {
			unfilled = append(unfilled, why+". `ajx run` starts nothing here until then")
		}
	}
	done := util.SayWhenSlow()
	warnings, calm := trialWarnings(sp, plan)
	done()
	for _, w := range slices.Concat(warnings, envcheck.ShellSyntaxWarnings(sp), util.Uniq(unfilled)) {
		r.line("WARNING %s", w)
		r.list("warnings", util.M{"cell": nil, "text": w})
	}
	r.doc["notes"] = []any{}
	for _, n := range slices.Concat(calm, spec.SharedHomeNotes(sp, plan), spec.CheckPlaceNotes(sp, plan), spec.LeftOutNotes(sp), spec.FileCheckNotes(sp), spec.OwnNotes(sp, plan), spec.PayerNotes(sp, plan, plan)) {
		r.line("NOTE %s", n)
		r.list("notes", n)
	}
	r.doc["profiles"] = []any{}
	tmp, err := os.MkdirTemp("", "ajx-validate-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(tmp)
	done = util.SayWhenSlow()
	ws, err := envcheck.ScratchWorkspace(sp, tmp)
	done()
	if err != nil {
		return 1, err
	}
	for _, cell := range util.Maps(sp["cells"]) {
		id := util.Str(cell["id"])
		if !wanted[id] {
			continue
		}
		if spec.EnvironmentFor(sp, cell) != nil {
			r.line("PROFILE %s: configuration validated; actual environment checks run during prepare", id)
			r.list("profiles", id)
			continue
		}
		auth, err := spec.AuthFor(sp, cell, "")
		if err != nil {
			return 2, err
		}
		rn, err := spec.RunnerFor(sp, cell)
		if err != nil {
			return 2, err
		}
		h, err := spec.HarnessFor(sp, util.S(cell["harness"]))
		if err != nil {
			return 2, err
		}
		pctx := envcheck.PlaceholderCtx(sp, cell, auth, rn, tmp)
		pctx.Go = context.Background()
		checks, view := envcheck.InspectCell(sp, cell, h, auth, rn, ws, pctx, envcheck.InspectOpts{})
		for _, w := range envcheck.Warnings(checks, auth, view) {
			r.line("WARNING %s: %s", id, w)
			r.list("warnings", util.M{"cell": id, "text": w})
		}
	}
	// The same checklist as the console page's coach: every item in the
	// document, only what is still to do in the text.
	items := advice.For(sp)
	r.doc["advice"] = []any{}
	var todo []advice.Item
	for _, item := range items {
		r.list("advice", item.JSON())
		if item.State == advice.Todo {
			todo = append(todo, item)
		}
	}
	if len(todo) > 0 {
		r.line("ADVICE %d of %d to do for the best result (why, and the file to edit: ajx validate --json)", len(todo), len(items))
		for _, item := range todo {
			r.line("%s", item.Line())
		}
	}
	return 0, nil
}
