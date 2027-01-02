package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What `ajx results` shows of each run: the first asks in the reporter's
// priority order, with every field cut so three runs stay near 4 KB.
const (
	resultsTopAsks  = 3
	resultsTitleMax = 120
	resultsCheckMax = 160
	resultsNoteMax  = 400  // what makes a check's answer doubtful, as in status
	resultsLeftMax  = 1200 // what may still run, with the paths and commands that end it
	resultsIDMax    = 40
	resultsEvidence = 8
	resultsProblems = 8
)

// field is a saved scalar, cut; nil stays nil.
func field(v any) any {
	if v == nil {
		return nil
	}
	return cut(v, resultsIDMax)
}

// resultsFiles are the report files of one run, under <output_dir>/runs/<run_id>/.
var resultsFiles = []string{"report.html", "pretty-journey.html", "asks.md", "journey.md", "run.json"}

// cut makes a saved value one printable line of at most n characters. Saved
// files are data: a value that is not text or a number is named, not printed.
func cut(v any, n int) string {
	switch v.(type) {
	case nil, string, bool, float64, int, int64, json.Number:
	default:
		return "(not text)"
	}
	s := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) { // also bidi and zero-width characters
			return ' '
		}
		return r
	}, util.Str(v))), " ")
	if c := util.Clip(s, n); c != s {
		return strings.TrimRight(util.Clip(s, n-3), " ") + "..."
	}
	return s
}

// runState is where a run stands, from the stage statuses `ajx status` shows,
// with what needs attention.
func runState(s util.M) (string, []any) {
	state, problems := "finished", []any{}
	stages := util.MapOr(s["stages"])
	for _, e := range util.Maps(s["stage_errors"]) {
		state = "error"
		problems = append(problems, cut(cut(e["stage"], resultsIDMax)+" error: "+cut(e["error"], resultsCheckMax), resultsCheckMax))
	}
	if s["started"] == false && len(problems) == 0 { // a planned run: nothing is missing yet
		return "not_started", problems
	}
	for _, name := range runner.Stages {
		switch util.S(stages[name]) {
		case "done", "error":
			continue
		case "interrupted":
			if state == "finished" {
				state = "interrupted"
			}
			problems = append(problems, name+" was interrupted")
		case "running":
			if state == "finished" {
				state = "running"
			}
			problems = append(problems, name+" is still running")
		}
	}
	// An older or fictional run may lack some stages; without a rendered report it is not finished.
	if state == "finished" && util.S(stages["render"]) != "done" {
		state, problems = "unfinished", append(problems, "the report has not been rendered")
	}
	return state, problems
}

// resultsDoc is the delivery summary of a trial: per run the verified
// outcome, cleanup, report completeness, top asks and report files. It reads
// saved files only; it renders nothing and calls no model.
func resultsDoc(path string) (int, util.M, error) {
	code, status, err := statusDoc(path, nil, true)
	if err != nil {
		return code, nil, err
	}
	out := util.S(status["output_dir"])
	if err := runner.Question(out, false); err != nil {
		return 2, nil, err
	}
	notConfirmed := []any{}
	for _, line := range util.Strings(status["cleanup_not_confirmed"]) {
		notConfirmed = append(notConfirmed, cut(line, resultsLeftMax))
	}
	doc := util.M{"schema_version": SchemaVersion, "command": "results", "output_dir": out, "index": nil,
		"ok": code == 0, "exit_code": code, "cleanup_not_confirmed": notConfirmed,
		"run_files": strs(resultsFiles)}
	if changed := util.List(status["changed_since"]); len(changed) > 0 {
		doc["changed_since"] = changed
	}
	if unsure := util.List(status["unsure_since"]); len(unsure) > 0 {
		doc["unsure_since"] = unsure
	}
	if versions := util.List(status["product_versions"]); len(versions) > 0 {
		doc["product_versions"] = versions
	}
	if lines := util.List(status["project_changed"]); len(lines) > 0 {
		doc["project_changed"] = lines
	}
	if images := util.List(status["images"]); len(images) > 0 {
		doc["images"] = images
	}
	if left := util.S(status["left_worker"]); left != "" {
		doc["left_worker"] = left
	}
	if isFile(filepath.Join(out, "index.html")) {
		doc["index"] = "index.html"
	}
	runs := []any{}
	finished, verified, doubtful, ready, attention := 0, 0, 0, 0, 0
	for _, s := range util.Maps(status["runs"]) {
		dir := util.S(s["dir"])
		state, problems := runState(s)
		seen := lastWord(dir)
		saved, runErr := util.ReadMapStrict(filepath.Join(seen, "run.json"))
		run := util.M{"run_id": cut(s["run_id"], resultsTitleMax), "state": state, "verified": field(s["verified"]), "cleanup": field(s["teardown_status"]),
			"cleanup_confirmed": s["cleanup_confirmed"] == true, "review_status": field(saved["review_status"]),
			"asks_total": nil, "asks": []any{}}
		if util.Contains(util.Strings(s["marks"]), "HELD") {
			run["cleanup_held"] = true // no command was started
		}
		if state == "finished" {
			if runErr != nil || len(saved) == 0 {
				problems = append(problems, "run.json is missing or unreadable")
			}
			if s["verified"] == nil {
				problems = append(problems, "no verified outcome is recorded")
			}
		}
		register, err := util.ReadMapStrict(filepath.Join(seen, "asks.json"))
		if list, ok := register["asks"].([]any); err == nil && ok {
			if run["asks_total"] = len(list); len(list) == 0 && register["extraction_status"] != "ok" {
				run["asks_total"] = nil // what the run asked for is not known: that is not 0 asks
				problems = append(problems, cut("no register of asks: "+util.OrStr(util.S(register["extraction_status"]), "asks.json does not say that the reporter produced it"), resultsCheckMax))
			}
			asks := []any{}
			for i, a := range util.Maps(list) {
				if i == resultsTopAsks {
					break
				}
				refs := util.Strings(a["event_refs"])
				evidence := []any{}
				for j, ref := range util.List(a["event_refs"]) {
					if ref == nil {
						continue
					}
					if j == resultsEvidence {
						evidence = append(evidence, fmt.Sprintf("and %d more", len(refs)-j))
						break
					}
					evidence = append(evidence, cut(ref, resultsIDMax))
				}
				asks = append(asks, util.M{"id": cut(a["id"], resultsIDMax), "title": cut(a["title"], resultsTitleMax),
					"status": cut(a["evidence_status"], resultsIDMax), "evidence": evidence,
					"recheck": cut(a["verification"], resultsCheckMax)})
			}
			run["asks"] = asks
		} else if state == "finished" || isFile(filepath.Join(seen, "run.json")) || s["verified"] != nil {
			problems = append(problems, "asks.json is missing or unreadable")
		}
		missing := []any{}
		for _, name := range resultsFiles {
			if !isFile(filepath.Join(dir, name)) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			run["missing_files"] = missing
			if state == "finished" {
				problems = append(problems, "report files are missing: "+strings.Join(util.Strings(missing), ", "))
			}
		}
		if s["verified"] == "worker_failed" {
			problems = append(problems, "not verified: "+util.S(s["worker_problem"])+"; "+envcheck.ChecksProveNothing)
		}
		if s["worker_problem"] != nil && (s["verified"] == "failed" || s["verified"] == "partial") {
			problems = append(problems, util.S(s["worker_problem"])+"; "+envcheck.ChecksJudgeWhatIsLeft)
		}
		if left := util.S(util.Get(s, "abandoned", "text")); left != "" {
			problems = append(problems, cut(left, 4096))
		}
		if s["verified"] == "check_cut" {
			problems = append(problems, "not verified: "+spec.NameOutputOf(out, envcheck.CheckCut))
		}
		if s["cleanup_confirmed"] != true && s["teardown_status"] != nil {
			problems = append(problems, "cleanup is not confirmed")
		}
		if note := util.S(s["cleanup_note"]); note != "" {
			problems = append(problems, note)
		}
		if errs := util.List(s["checks_with_auth_errors"]); len(errs) > 0 {
			names := []any{}
			for j, name := range errs {
				if j == resultsEvidence {
					names = append(names, fmt.Sprintf("and %d more", len(errs)-j))
					break
				}
				names = append(names, cut(name, resultsTitleMax))
			}
			run["checks_with_auth_errors"] = names
			problems = append(problems, cut("credential errors in checks: "+strings.Join(util.Strings(names), ", "), resultsCheckMax))
		}
		if names := util.Strings(s["checks_without_program"]); len(names) > 0 {
			run["checks_without_program"] = s["checks_without_program"]
			problems = append(problems, cut("a program was not found, so the verdict may say nothing about the work, in checks: "+strings.Join(names, ", "), resultsCheckMax))
		}
		if notes := util.Strings(s["check_notes"]); len(notes) > 0 { // beside the verdict, which stands
			run["check_notes"] = s["check_notes"]
			for _, note := range notes {
				problems = append(problems, "in doubt: check "+cut(note, resultsNoteMax))
			}
		}
		if len(problems) > resultsProblems {
			problems = append(problems[:resultsProblems:resultsProblems], fmt.Sprintf("and %d more", len(problems)-resultsProblems))
		}
		if len(problems) > 0 {
			run["problems"] = problems
			attention++
		}
		if state == "finished" {
			finished++
		}
		if s["verified"] == "succeeded" && len(util.List(s["checks_with_auth_errors"])) == 0 && len(util.List(s["checks_without_program"])) == 0 {
			verified++
			if len(util.List(s["check_notes"])) > 0 {
				doubtful++
			}
		}
		if run["review_status"] == "ready" {
			ready++
		}
		runs = append(runs, run)
	}
	doc["runs"] = runs
	beside := ""
	if doubtful > 0 {
		beside = fmt.Sprintf(" (%d in doubt)", doubtful)
	}
	summary := fmt.Sprintf("%d of %d runs finished; %d verified%s; %d reports ready", finished, len(runs), verified, beside, ready)
	if attention == 1 {
		summary += "; 1 needs attention"
	} else if attention > 1 {
		summary += fmt.Sprintf("; %d need attention", attention)
	}
	doc["summary"] = summary + "."
	if len(runs) == 0 {
		doc["summary"] = "No runs yet: this trial has not started. Start it in the console or with `ajx run`, then ask again."
		if util.Get(status, "runner", "state") == "running" {
			doc["summary"] = noRunsYet("", out, nil)
		} else if left := util.S(status["left_worker"]); left != "" {
			doc["summary"] = "No runs recorded here, but " + left
		} else if other := util.S(status["other_runs"]); other != "" {
			doc["summary"] = "No runs recorded here. " + other
		}
	}
	return code, doc, nil
}

func cmdResults(ns *Namespace) (int, error) {
	code, doc, err := resultsDoc(ns.Str("trial"))
	if err != nil {
		return code, err
	}
	if ns.Bool("json") {
		emitJSON(doc)
		return code, nil
	}
	outln(util.S(doc["summary"]))
	runs := util.Maps(doc["runs"])
	if len(runs) == 0 {
		for _, line := range util.Strings(doc["project_changed"]) {
			outln(line)
		}
		return code, nil
	}
	if left := util.S(doc["left_worker"]); left != "" {
		outln(left)
	}
	text := func(v any) string { return util.OrStr(util.S(v), "-") }
	outf("%-24s %-11s %-13s %-12s %-10s %s\n", "run", "state", "verified", "cleanup", "report", "asks")
	for _, r := range runs {
		outf("%-24s %-11s %-13s %-12s %-10s %s\n", util.S(r["run_id"]), text(r["state"]), text(r["verified"]), text(util.Or(map[bool]any{true: "held"}[r["cleanup_held"] == true], r["cleanup"])),
			text(r["review_status"]), text(util.Str(r["asks_total"])))
		for _, problem := range util.Strings(r["problems"]) {
			outln("  ! " + problem)
		}
		if missing := util.Strings(r["missing_files"]); len(missing) > 0 && r["state"] != "finished" && r["state"] != "not_started" {
			outln("  ! missing: " + strings.Join(missing, ", "))
		}
		for _, a := range util.Maps(r["asks"]) {
			outf("  %s  %s (%s; %s)\n", util.S(a["id"]), util.S(a["title"]), text(a["status"]),
				strings.Join(util.Strings(a["evidence"]), ", "))
		}
	}
	for _, line := range util.Strings(doc["project_changed"]) {
		outln(line)
	}
	if changed := util.Strings(doc["changed_since"]); len(changed) > 0 {
		outln(changedLine(spec.InputList(changed)))
	}
	for _, line := range util.Strings(doc["unsure_since"]) {
		outln(line)
	}
	for _, line := range []string{runner.VersionLine(util.Strings(doc["product_versions"])), runner.ImageLine(util.Strings(doc["images"]))} {
		if line != "" {
			outln(line)
		}
	}
	for _, line := range util.Strings(doc["cleanup_not_confirmed"]) {
		outln("cleanup not confirmed: " + line)
	}
	if doc["index"] != nil {
		outln("reports: " + cut(filepath.Join(util.S(doc["output_dir"]), "index.html"), 4096))
	}
	return code, nil
}
