package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// What `ajx results` shows of each run: the first asks in the reporter's
// priority order, with long text cut so three runs stay near 4 KB.
const (
	resultsTopAsks  = 3
	resultsTitleMax = 120
	resultsCheckMax = 160
)

// resultsFiles are the report files of one run, under <output_dir>/runs/<run_id>/.
var resultsFiles = []string{"report.html", "pretty-journey.html", "asks.md", "journey.md", "run.json"}

func cut(s string, n int) string {
	if c := util.Clip(s, n); c != s {
		return strings.TrimRight(util.Clip(s, n-3), " ") + "..."
	}
	return s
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
	verified, ready := 0, 0
	for _, s := range util.Maps(status["runs"]) {
		dir := util.S(s["dir"])
		all := util.Maps(util.ReadMap(filepath.Join(dir, "asks.json"))["asks"])
		asks := []any{}
		for i, a := range all {
			if i == resultsTopAsks {
				break
			}
			asks = append(asks, util.M{"id": a["id"], "title": cut(util.S(a["title"]), resultsTitleMax),
				"status": a["evidence_status"], "evidence": strs(util.Strings(a["event_refs"])),
				"recheck": cut(util.S(a["verification"]), resultsCheckMax)})
		}
		missing := []any{}
		for _, name := range resultsFiles {
			if !isFile(filepath.Join(dir, name)) {
				missing = append(missing, name)
			}
		}
		run := util.M{"run_id": s["run_id"], "verified": s["verified"], "cleanup": s["teardown_status"],
			"cleanup_confirmed": s["cleanup_confirmed"], "review_status": util.ReadMap(filepath.Join(dir, "run.json"))["review_status"],
			"asks_total": len(all), "asks": asks}
		if len(missing) > 0 {
			run["missing_files"] = missing
		}
		if errs := util.List(s["checks_with_auth_errors"]); len(errs) > 0 {
			run["checks_with_auth_errors"] = errs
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
	doc["summary"] = fmt.Sprintf("%d of %d runs verified; %d of %d reports ready.", verified, len(runs), ready, len(runs))
	if len(runs) == 0 {
		doc["summary"] = "No runs yet: this trial has not started. Start it in the console or with `ajx run`, then ask again."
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
	outf("%-24s %-10s %-12s %-10s %s\n", "run", "verified", "cleanup", "report", "asks")
	for _, r := range runs {
		outf("%-24s %-10s %-12s %-10s %d\n", util.S(r["run_id"]), text(r["verified"]), text(r["cleanup"]),
			text(r["review_status"]), util.Int(r["asks_total"], 0))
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
