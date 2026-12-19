package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

// What `ajx results` shows of each run: the first asks in the reporter's
// priority order, with every field cut so three runs stay near 4 KB.
const (
	resultsTopAsks  = 3
	resultsTitleMax = 120
	resultsCheckMax = 160
	resultsIDMax    = 40
	resultsEvidence = 8
)

// resultsFiles are the report files of one run, under <output_dir>/runs/<run_id>/.
var resultsFiles = []string{"report.html", "pretty-journey.html", "asks.md", "journey.md", "run.json"}

// cut makes saved text one printable line of at most n characters.
func cut(v any, n int) string {
	s := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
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
		problems = append(problems, cut(util.S(e["stage"])+" error: "+util.Str(e["error"]), resultsCheckMax))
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
	code, status, err := statusDoc(path, nil)
	if err != nil {
		return code, nil, err
	}
	out := util.S(status["output_dir"])
	doc := util.M{"schema_version": SchemaVersion, "command": "results", "output_dir": out, "index": nil,
		"ok": code == 0, "exit_code": code, "cleanup_not_confirmed": status["cleanup_not_confirmed"],
		"run_files": strs(resultsFiles)}
	if isFile(filepath.Join(out, "index.html")) {
		doc["index"] = "index.html"
	}
	runs := []any{}
	finished, verified, ready, attention := 0, 0, 0, 0
	for _, s := range util.Maps(status["runs"]) {
		dir := util.S(s["dir"])
		state, problems := runState(s)
		run := util.M{"run_id": s["run_id"], "state": state, "verified": s["verified"], "cleanup": s["teardown_status"],
			"cleanup_confirmed": s["cleanup_confirmed"], "review_status": util.ReadMap(filepath.Join(dir, "run.json"))["review_status"],
			"asks_total": nil, "asks": []any{}}
		saved, err := util.ReadMapStrict(filepath.Join(dir, "asks.json"))
		if list, ok := saved["asks"].([]any); err == nil && ok {
			run["asks_total"] = len(list)
			asks := []any{}
			for i, a := range util.Maps(list) {
				if i == resultsTopAsks {
					break
				}
				refs := util.Strings(a["event_refs"])
				evidence := []any{}
				for j, ref := range refs {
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
		} else if state == "finished" || isFile(filepath.Join(dir, "run.json")) || s["verified"] != nil {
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
		}
		if s["cleanup_confirmed"] != true && s["teardown_status"] != nil {
			problems = append(problems, "cleanup is not confirmed")
		}
		if errs := util.List(s["checks_with_auth_errors"]); len(errs) > 0 {
			run["checks_with_auth_errors"] = errs
			problems = append(problems, cut("credential errors in checks: "+strings.Join(util.Strings(errs), ", "), resultsCheckMax))
		}
		if len(problems) > 0 {
			run["problems"] = problems
			attention++
		}
		if state == "finished" {
			finished++
		}
		if s["verified"] == "succeeded" {
			verified++
		}
		if run["review_status"] == "ready" {
			ready++
		}
		runs = append(runs, run)
	}
	doc["runs"] = runs
	summary := fmt.Sprintf("%d of %d runs finished; %d verified; %d reports ready", finished, len(runs), verified, ready)
	if attention == 1 {
		summary += "; 1 needs attention"
	} else if attention > 1 {
		summary += fmt.Sprintf("; %d need attention", attention)
	}
	doc["summary"] = summary + "."
	if len(runs) == 0 {
		doc["summary"] = "No runs yet: this trial has not started. Start it in the console or with `ajx run`, then ask again."
		if util.Get(status, "runner", "state") == "running" {
			doc["summary"] = "No runs yet: a runner has just started on this output folder. Ask again in a moment."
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
		return code, nil
	}
	text := func(v any) string { return util.OrStr(util.S(v), "-") }
	outf("%-24s %-11s %-10s %-12s %-10s %s\n", "run", "state", "verified", "cleanup", "report", "asks")
	for _, r := range runs {
		outf("%-24s %-11s %-10s %-12s %-10s %s\n", util.S(r["run_id"]), text(r["state"]), text(r["verified"]), text(r["cleanup"]),
			text(r["review_status"]), text(util.Str(r["asks_total"])))
		for _, problem := range util.Strings(r["problems"]) {
			outln("  ! " + problem)
		}
		if missing := util.Strings(r["missing_files"]); len(missing) > 0 {
			outln("  ! missing: " + strings.Join(missing, ", "))
		}
		for _, a := range util.Maps(r["asks"]) {
			outf("  %s  %s (%s; %s)\n", util.S(a["id"]), util.S(a["title"]), text(a["status"]),
				strings.Join(util.Strings(a["evidence"]), ", "))
		}
	}
	for _, line := range util.Strings(doc["cleanup_not_confirmed"]) {
		outln("cleanup not confirmed: " + line)
	}
	if doc["index"] != nil {
		outln("reports: " + filepath.Join(util.S(doc["output_dir"]), "index.html"))
	}
	return code, nil
}
