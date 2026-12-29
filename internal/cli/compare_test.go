package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// exampleRuns is the fictional example: runs/baseline-codex-r1 (3 asks),
// runs/revised-codex-r1 (1 of them left) and runs/headless-kiro-cli-r1.
func exampleRuns(t *testing.T) (out, before, after string) {
	t.Helper()
	out = filepath.Join(t.TempDir(), "ex")
	if code, _, errText := run(t, "example", out); code != 0 {
		t.Fatalf("example: %d %s", code, errText)
	}
	return out, filepath.Join(out, "runs", "baseline-codex-r1"), filepath.Join(out, "runs", "revised-codex-r1")
}

// editJSON rewrites one saved JSON file of a synthetic run.
func editJSON(t *testing.T, path string, change func(util.M)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	change(doc)
	data, _ = json.Marshal(doc)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func keys(m util.M) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func compareJSON(t *testing.T, wantCode int, args ...string) util.M {
	t.Helper()
	code, out, errText := run(t, append([]string{"compare"}, append(args, "--json")...)...)
	if code != wantCode {
		t.Fatalf("exit %d, want %d: %s %s", code, wantCode, out, errText)
	}
	doc := decode(t, out)
	if util.Int(doc["exit_code"], -1) != code || doc["ok"] != (code == 0) || doc["command"] != "compare" {
		t.Fatalf("header: %s", out)
	}
	return doc
}

// fairness is what `fair` has to be: false for a difference, null when a condition could not be checked.
func fairness(doc util.M) any {
	if len(util.List(doc["differences"])) > 0 {
		return false
	}
	for _, what := range util.Strings(doc["not_checked"]) {
		if what != "own agent folders" { // never fully compared: see not_compared
			return nil
		}
	}
	return true
}

// The JSON contract of `ajx compare`: an agent reads these names.
func TestCompareJSONContract(t *testing.T) {
	offline(t)
	out, before, after := exampleRuns(t)
	stamp := func() string { // compare must write nothing
		var b strings.Builder
		filepath.Walk(out, func(p string, info os.FileInfo, err error) error {
			if err == nil {
				b.WriteString(p + " " + info.ModTime().String() + " " + util.Str(info.Size()) + "\n")
			}
			return nil
		})
		return b.String()
	}
	was := stamp()
	doc := compareJSON(t, 0, before, after)
	if stamp() != was {
		t.Error("compare changed saved files")
	}
	if got := keys(doc); got != "after asks before caveats command differences exit_code fair measured not_checked not_compared ok schema_version warnings" {
		t.Errorf("document keys: %s", got)
	}
	side := util.MapOr(doc["before"])
	if got := keys(side); got != "asks attempts path runs" {
		t.Errorf("side keys: %s", got)
	}
	if util.Int(side["attempts"], 0) != 1 || util.Int(side["asks"], 0) != 3 || util.Int(util.Get(doc, "after", "asks"), 0) != 1 {
		t.Errorf("sides: %v %v", side, doc["after"])
	}
	r := util.Maps(side["runs"])[0]
	if got := keys(r); got != "asks asks_known harness model product_version run_id state verified verified_doubt" {
		t.Errorf("run keys: %s", got)
	}
	if r["run_id"] != "baseline-codex-r1" || r["state"] != "finished" || r["asks_known"] != true || util.Int(r["asks"], 0) != 3 ||
		r["verified"] != "succeeded" || r["harness"] != "codex" || r["model"] != "example-model" || r["product_version"] != "1.2.0" {
		t.Errorf("run: %v", r)
	}
	if util.Compact(doc["not_checked"]) != `["tool permissions","time limit","package caches","kind of machine ajx ran on","reporter","[env] values","worker command","[auth] and other cell settings","reporter's [auth] settings","shell_startup","own agent folders","setup and task inputs","files in the trial folder","starting files"]` {
		t.Errorf("not checked: %s", util.Compact(doc["not_checked"]))
	}
	if doc["fair"] != nil || len(util.List(doc["differences"])) != 0 || len(util.List(doc["warnings"])) != 0 {
		t.Errorf("fairness: %v %v %v", doc["fair"], doc["differences"], doc["warnings"])
	}
	asks := util.MapOr(doc["asks"])
	if got := keys(asks); got != "compared counts gone may_be_same new still_there" {
		t.Errorf("asks keys: %s", got)
	}
	if got := util.Compact(asks["counts"]); got != `{"after":{"may_be_same":0,"new":0,"still_there":1},"before":{"gone":2,"may_be_same":0,"still_there":1}}` {
		t.Errorf("counts: %s", got)
	}
	gone := util.Maps(asks["gone"])
	if asks["compared"] != true || len(gone) != 2 || len(util.List(asks["new"])) != 0 || len(util.List(asks["may_be_same"])) != 0 {
		t.Fatalf("groups: %v", asks)
	}
	if got := keys(gone[0]); got != "attempts id recheck requested_behavior run_id seen_in title" {
		t.Errorf("ask keys: %s", got)
	}
	if gone[0]["id"] != "ASK-001" || gone[0]["run_id"] != "baseline-codex-r1" || gone[0]["title"] != "Make the quick-start export command executable" ||
		util.Int(gone[0]["attempts"], 0) != 1 || util.Compact(gone[0]["seen_in"]) != `[{"id":"ASK-001","run_id":"baseline-codex-r1"}]` ||
		!strings.Contains(util.S(gone[0]["requested_behavior"]), "--output") || !strings.Contains(util.S(gone[0]["recheck"]), "100-row CSV") {
		t.Errorf("gone ask: %v", gone[0])
	}
	still := util.Maps(asks["still_there"])
	if len(still) != 1 || keys(still[0]) != "after before behavior_similarity overall_similarity title_similarity" ||
		util.Get(still[0], "before", "id") != "ASK-002" || util.Get(still[0], "after", "id") != "ASK-001" {
		t.Errorf("still there: %v", still)
	}
	measured := util.MapOr(doc["measured"])
	if got := keys(measured); got != "attempts metrics verified" {
		t.Errorf("measured keys: %s", got)
	}
	if got := util.Compact(measured["attempts"]); got != `{"after":1,"before":1}` {
		t.Errorf("attempts: %s", got)
	}
	if got := util.Compact(measured["verified"]); got != `{"after":{"attempts":1,"recorded":1,"succeeded":1},"before":{"attempts":1,"recorded":1,"succeeded":1}}` {
		t.Errorf("verified: %s", got)
	}
	metrics := util.Maps(measured["metrics"])
	if len(metrics) != 3 || keys(metrics[0]) != "after before change name" || keys(util.MapOr(metrics[0]["before"])) != "median values" {
		t.Fatalf("metrics: %v", metrics)
	}
	want := map[string][3]float64{"elapsed_seconds": {108, 34, -74}, "tool_calls": {5, 3, -2}, "failed_tool_calls": {1, 0, -1}}
	for _, m := range metrics {
		w := want[util.S(m["name"])]
		b, _ := util.Num(util.Get(m, "before", "median"))
		a, _ := util.Num(util.Get(m, "after", "median"))
		c, _ := util.Num(m["change"])
		if b != w[0] || a != w[1] || c != w[2] {
			t.Errorf("%s: %v -> %v (%v), want %v", m["name"], b, a, c, w)
		}
	}
	caveats := strings.Join(util.Strings(doc["caveats"]), "\n")
	for _, want := range []string{"One attempt on each side is not proof", "not that it was fixed", "no model"} {
		if !strings.Contains(caveats, want) {
			t.Errorf("caveats lack %q: %s", want, caveats)
		}
	}
	if strings.Contains(strings.ToLower(strings.ReplaceAll(out2(t, before, after), "not that it was fixed", "")), "fixed") {
		t.Error("compare never says fixed")
	}
}

func out2(t *testing.T, args ...string) string {
	t.Helper()
	_, text, _ := run(t, append([]string{"compare"}, args...)...)
	_, doc, _ := run(t, append([]string{"compare", "--json"}, args...)...)
	return text + doc
}

// The text is for a person; it must say what the JSON says.
func TestCompareTextAgreesWithJSON(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	editJSON(t, filepath.Join(after, "asks.json"), func(doc util.M) {
		asks := util.Maps(doc["asks"])
		brandNew := util.Copy(asks[0])
		brandNew["id"], brandNew["title"], brandNew["requested_behavior"] = "ASK-002", "Print the row count when done", "End with one line that names the number of rows written."
		reworded := util.Copy(asks[0])
		reworded["id"], reworded["title"], reworded["requested_behavior"] = "ASK-003", "Quick-start export command should run as documented",
			"Document the --output flag in the quick start and give a CSV example that can be copied."
		doc["asks"] = []any{brandNew, asks[0], reworded}
	})
	code, text, errText := run(t, "compare", before, after)
	if code != 0 || errText != "" {
		t.Fatalf("%d %s", code, errText)
	}
	doc := compareJSON(t, 0, before, after)
	for _, want := range []string{
		"Asks before: 1 gone, 1 still there, 1 may be the same (3 in all).",
		"Asks after:  1 new, 1 still there, 1 may be the same (3 in all).",
		"         alike: title 67%, request 67%, both together 64%",
		"Gone (1): reported before, and nothing like it after",
		"  ASK-003  Explain when to choose export instead of dump",
		"Still there (1): reported on both sides in the same words",
		"  ASK-002 -> ASK-001  Expose progress while a CSV export is running",
		"May be the same (1): the words differ; read both and judge",
		"  before ASK-001  Make the quick-start export command executable",
		"  after  ASK-003  Quick-start export command should run as documented",
		"         asks for: Document the --output flag in the quick start and give a CSV example that can be copied.",
		"New (1): reported after, and nothing like it before",
		"  ASK-002  Print the row count when done",
		"         asks for: End with one line that names the number of rows written.",
		"Measured change (1 attempt before, 1 after)",
		"time            108s      34s       -74s",
		"tool calls      5         3         -2",
		"failed calls    1         0         -1",
		"verified        1 of 1    1 of 1",
		"One attempt on each side is not proof",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	counts := util.MapOr(util.Get(doc, "asks", "counts"))
	if util.Compact(counts) != `{"after":{"may_be_same":1,"new":1,"still_there":1},"before":{"gone":1,"may_be_same":1,"still_there":1}}` {
		t.Errorf("counts: %s", util.Compact(counts))
	}
	for _, caveat := range util.Strings(doc["caveats"]) {
		if !strings.Contains(text, caveat) {
			t.Errorf("text lacks the caveat %q", caveat)
		}
	}
	// the same input, the same answer
	for i := 0; i < 5; i++ {
		if _, again, _ := run(t, "compare", before, after); again != text {
			t.Fatalf("answer changed:\n%s\n%s", text, again)
		}
	}
}

// A run that says nothing about its asks must never make asks look gone.
func TestCompareDoesNotCallAsksGoneWhenTheAfterSideCannotSay(t *testing.T) {
	offline(t)
	for name, damage := range map[string]func(after string){
		"missing": func(after string) { os.Remove(filepath.Join(after, "asks.json")) },
		"broken":  func(after string) { os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": [`), 0o644) },
		"a list":  func(after string) { os.WriteFile(filepath.Join(after, "asks.json"), []byte(`[]`), 0o644) },
		"odd ask": func(after string) {
			os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": ["x"], "extraction_status": "ok"}`), 0o644)
		},
		"no status": func(after string) { os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": []}`), 0o644) },
		"odd status": func(after string) {
			os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": [], "extraction_status": {"error": "reporter crashed"}}`), 0o644)
		},
		"title not text": func(after string) {
			os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": [{"id": "ASK-001", "title": ["x"], "requested_behavior": "y"}], "extraction_status": "ok"}`), 0o644)
		},
		"failed extraction": func(after string) {
			os.WriteFile(filepath.Join(after, "asks.json"), []byte(`{"asks": [], "extraction_status": "failed: reporter returned no valid register (timeout)"}`), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, before, after := exampleRuns(t)
			damage(after)
			doc := compareJSON(t, 1, before, after)
			asks := util.MapOr(doc["asks"])
			if asks["compared"] != false || len(util.List(asks["gone"])) != 0 || asks["counts"] != nil {
				t.Errorf("asks: %v", asks)
			}
			if util.Get(util.Maps(util.Get(doc, "after", "runs"))[0], "asks_known") != false || util.Get(doc, "after", "asks") != nil || util.Int(util.Get(doc, "before", "asks"), 0) != 3 {
				t.Errorf("after: %v", doc["after"])
			}
			_, text, _ := run(t, "compare", before, after)
			if !strings.Contains(text, "Asks: not compared.") || strings.Contains(text, "Asks before:") || strings.Contains(text, "Gone (") || !strings.Contains(text, "Measured change") {
				t.Errorf("text:\n%s", text)
			}
		})
	}
}

// A cut-off or failed after run may simply not have reached the place where an ask came up.
func TestCompareWarnsWhenARunDidNotFinishOrFailed(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	editJSON(t, filepath.Join(after, "state.json"), func(doc util.M) {
		util.MapOr(util.Get(doc, "stages", "execute"))["status"] = "interrupted"
	})
	editJSON(t, filepath.Join(after, "verify.json"), func(doc util.M) { doc["outcome"] = "failed" })
	doc := compareJSON(t, 0, before, after)
	warnings := strings.Join(util.Strings(doc["warnings"]), "\n")
	for _, want := range []string{"after: revised-codex-r1 is interrupted", "after: revised-codex-r1 did not pass its checks (failed; the worker was interrupted)"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings lack %q: %s", want, warnings)
		}
	}
	_, text, _ := run(t, "compare", before, after)
	if !strings.Contains(text, "! after: revised-codex-r1 is interrupted") || !strings.Contains(text, "verified        1 of 1    0 of 1") ||
		!strings.Contains(text, "Asks before: 2 gone, 1 still there, 0 may be the same (3 in all).\nAsks after:  0 new, 1 still there, 0 may be the same (1 in all).\nRead the warnings above first.") {
		t.Errorf("text:\n%s", text)
	}
	// a copied run folder keeps the name its run recorded
	copied := filepath.Join(t.TempDir(), "after")
	copyTree(t, after, copied)
	_, text, _ = run(t, "compare", before, copied)
	if !strings.Contains(text, "! after: revised-codex-r1 is interrupted") {
		t.Errorf("text:\n%s", text)
	}
}

// Sides that ran under other conditions are named first.
func TestCompareSaysFirstWhenTheSidesAreNotAFairPair(t *testing.T) {
	offline(t)
	out, before, _ := exampleRuns(t)
	other := filepath.Join(out, "runs", "headless-kiro-cli-r1")
	editJSON(t, filepath.Join(other, "run.json"), func(doc util.M) {
		util.MapOr(doc["task_prompt"])["sha256"] = strings.Repeat("ab", 32)
	})
	editJSON(t, filepath.Join(other, "verify.json"), func(doc util.M) {
		doc["checks"] = []any{util.M{"name": "another check", "type": "synthetic", "passed": true}}
	})
	doc := compareJSON(t, 0, before, other)
	if doc["fair"] != false {
		t.Fatalf("fair: %v", doc["fair"])
	}
	var what []string
	for _, d := range util.Maps(doc["differences"]) {
		what = append(what, util.S(d["what"]))
		if keys(d) != "after before what" {
			t.Errorf("difference keys: %s", keys(d))
		}
	}
	if got := strings.Join(what, ", "); got != "harness, task text, checks" {
		t.Errorf("differences: %s", got)
	}
	_, text, _ := run(t, "compare", before, other)
	if !strings.HasPrefix(text, "Not a fair compare: the sides differ in harness, task text, checks.\n  harness: codex -> kiro-cli\n") {
		t.Errorf("text:\n%s", text)
	}
}

func TestCompareRefusesInputsThatCannotBeCompared(t *testing.T) {
	offline(t)
	out, before, after := exampleRuns(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(before, link); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"same folder twice":           {before, before},
		"same folder behind a link":   {before, link},
		"a trial and one of its runs": {out, after},
		"missing folder":              {before, filepath.Join(out, "nope")},
		"not a run or trial":          {before, t.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			code, text, errText := run(t, append([]string{"compare", "--json"}, args...)...)
			doc := decode(t, text)
			if code != 2 || doc["ok"] != false || util.Get(doc, "error", "type") != "trial_file_error" || !strings.Contains(errText, "trial file error:") {
				t.Fatalf("%d %s %s", code, text, errText)
			}
		})
	}
	code, _, errText := run(t, "compare", before)
	if code != 2 || !strings.Contains(errText, "after") {
		t.Errorf("one input: %d %s", code, errText)
	}
}

// Two trial folders: every attempt of each side counts, and the sample is named.
func TestCompareTrialFoldersWithSeveralAttempts(t *testing.T) {
	offline(t)
	beforeOut, _, _ := exampleRuns(t)
	afterOut, _, _ := exampleRuns(t)
	// before: three attempts of the baseline; after: two of the revised run
	for _, c := range []struct{ out, keep, copyAs string }{
		{beforeOut, "baseline-codex-r1", "baseline-codex-r2"}, {beforeOut, "baseline-codex-r1", "baseline-codex-r3"},
		{afterOut, "revised-codex-r1", "revised-codex-r2"}} {
		copyTree(t, filepath.Join(c.out, "runs", c.keep), filepath.Join(c.out, "runs", c.copyAs))
	}
	os.RemoveAll(filepath.Join(beforeOut, "runs", "revised-codex-r1"))
	os.RemoveAll(filepath.Join(beforeOut, "runs", "headless-kiro-cli-r1"))
	os.RemoveAll(filepath.Join(afterOut, "runs", "baseline-codex-r1"))
	os.RemoveAll(filepath.Join(afterOut, "runs", "headless-kiro-cli-r1"))
	editJSON(t, filepath.Join(beforeOut, "runs", "baseline-codex-r2", "measurements.json"), func(doc util.M) {
		util.MapOr(doc["task_summary"])["elapsed_seconds"] = 120.5
	})
	editJSON(t, filepath.Join(beforeOut, "runs", "baseline-codex-r3", "asks.json"), func(doc util.M) {
		doc["asks"] = util.List(doc["asks"])[:1]
	})
	doc := compareJSON(t, 0, beforeOut, afterOut)
	if util.Int(util.Get(doc, "before", "attempts"), 0) != 3 || util.Int(util.Get(doc, "after", "attempts"), 0) != 2 ||
		util.Int(util.Get(doc, "before", "asks"), 0) != 3 {
		t.Fatalf("sides: %v %v", doc["before"], doc["after"])
	}
	gone := util.Maps(util.Get(doc, "asks", "gone"))
	if len(gone) != 2 || util.Int(gone[0]["attempts"], 0) != 3 || util.Int(gone[1]["attempts"], 0) != 2 {
		t.Errorf("gone: %v", gone)
	}
	elapsed := util.Maps(util.Get(doc, "measured", "metrics"))[0]
	if util.Compact(util.Get(elapsed, "before", "values")) != "[108,120.5,108]" || util.Compact(util.Get(elapsed, "before", "median")) != "108" {
		t.Errorf("elapsed: %v", elapsed)
	}
	_, text, _ := run(t, "compare", beforeOut, afterOut)
	for _, want := range []string{
		"3 attempts, 3 asks", "2 attempts, 1 ask",
		"  baseline-codex-r1/ASK-001  Make the quick-start export command executable (in 3 of 3 attempts)",
		"(in 2 of 3 attempts)",
		"  baseline-codex-r1/ASK-002 -> revised-codex-r1/ASK-001  Expose progress while a CSV export is running (before: in 2 of 3 attempts; after: in 2 of 2)",
		"Measured change (3 attempts before, 2 after; the middle value of each side)",
		"3 attempts before and 2 after are a small sample",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

// Text from a run folder is data: no control character reaches the terminal.
func TestCompareNeverPrintsControlCharactersFromARun(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	editJSON(t, filepath.Join(before, "asks.json"), func(doc util.M) {
		a := util.Maps(doc["asks"])[0]
		a["title"] = "Evil \x1b[2J\x1b]0;owned\x07 title\r\nSecond line \u202e"
		a["id"] = "ASK-\x1b[31m001"
	})
	editJSON(t, filepath.Join(before, "run.json"), func(doc util.M) {
		util.MapOr(doc["agent"])["harness_name"] = "codex\x1b[0m"
	})
	_, text, _ := run(t, "compare", before, after)
	_, doc, _ := run(t, "compare", before, after, "--json")
	for _, out := range []string{text, doc} {
		for _, r := range out {
			if r == 0x1b || r == 0x07 || r == '\r' || r == 0x202e {
				t.Fatalf("raw control character %U in output:\n%q", r, out)
			}
		}
	}
	if !strings.Contains(text, "Evil [2J ]0;owned title Second line") {
		t.Errorf("title not shown as one clean line:\n%s", text)
	}
}

// With no asks on either side there is nothing to match, and that is said plainly.
func TestCompareWithNoAsksOnBothSides(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	for _, dir := range []string{before, after} {
		editJSON(t, filepath.Join(dir, "asks.json"), func(doc util.M) { doc["asks"] = []any{} })
	}
	doc := compareJSON(t, 0, before, after)
	if util.Get(doc, "asks", "compared") != true || util.Int(util.Get(doc, "before", "asks"), -1) != 0 {
		t.Errorf("%v", doc["asks"])
	}
	_, text, _ := run(t, "compare", before, after)
	if !strings.Contains(text, "Asks: none on either side.") {
		t.Errorf("text:\n%s", text)
	}
}

// One attempt that cannot say its asks is enough: an ask it holds would be called gone.
func TestCompareDoesNotCompareAsksWhenOneAttemptOfASideCannotSay(t *testing.T) {
	offline(t)
	out, before, _ := exampleRuns(t)
	afterOut := filepath.Join(t.TempDir(), "after")
	for _, id := range []string{"revised-codex-r1", "revised-codex-r2", "revised-codex-r3"} {
		copyTree(t, filepath.Join(out, "runs", "revised-codex-r1"), filepath.Join(afterOut, "runs", id))
	}
	os.Remove(filepath.Join(afterOut, "runs", "revised-codex-r2", "asks.json"))
	doc := compareJSON(t, 1, before, afterOut)
	warnings := strings.Join(util.Strings(doc["warnings"]), "\n")
	if util.Get(doc, "asks", "compared") != false || !strings.Contains(warnings, "Asks not compared. after: revised-codex-r2: asks.json is missing or unreadable") {
		t.Errorf("%v\n%s", doc["asks"], warnings)
	}
}

// Conditions are compared whole, and as shares of each side's attempts.
func TestCompareFairnessLooksAtWholeValuesAndShares(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	hash := util.S(util.Get(util.ReadMap(filepath.Join(before, "run.json")), "task_prompt", "sha256"))
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) {
		util.MapOr(doc["task_prompt"])["sha256"] = hash[:20] + strings.Repeat("0", len(hash)-20)
		util.MapOr(doc["agent"])["harness_version"] = "9.9"
		util.MapOr(doc["agent"])["settings"] = util.M{"config": "with-skill"}
	})
	doc := compareJSON(t, 0, before, after)
	var what []string
	for _, d := range util.Maps(doc["differences"]) {
		what = append(what, util.S(d["what"]))
	}
	if got := strings.Join(what, ", "); got != "harness version, agent settings, task text" {
		t.Errorf("differences: %s", got)
	}
	// two of three attempts on model A before, one of three after: not the same mix
	mix := func(models ...string) string {
		out := filepath.Join(t.TempDir(), "trial")
		for i, model := range models {
			dir := filepath.Join(out, "runs", "r"+util.Str(i+1))
			copyTree(t, before, dir)
			editJSON(t, filepath.Join(dir, "run.json"), func(doc util.M) { util.MapOr(doc["agent"])["model_id"] = model })
		}
		return out
	}
	doc = compareJSON(t, 0, mix("A", "A", "B"), mix("A", "B", "B"))
	diffs := util.Maps(doc["differences"])
	if doc["fair"] != false || len(diffs) != 1 || util.Compact(diffs[0]) != `{"after":["A (1 of 3 attempts)","B (2 of 3 attempts)"],"before":["A (2 of 3 attempts)","B (1 of 3 attempts)"],"what":"model"}` {
		t.Errorf("mix: %s", util.Compact(doc["differences"]))
	}
	if doc = compareJSON(t, 0, mix("A", "A"), mix("A", "A", "A")); doc["fair"] != nil {
		t.Errorf("same model, other attempt count: %s", util.Compact(doc["differences"]))
	}
}

// A value only some attempts recorded is shown with how many recorded it; an ask without a title is named so.
func TestCompareTextSaysHowManyAttemptsRecordedAValue(t *testing.T) {
	offline(t)
	out, _, after := exampleRuns(t)
	beforeOut := filepath.Join(t.TempDir(), "before")
	for _, id := range []string{"r1", "r2", "r3"} {
		copyTree(t, filepath.Join(out, "runs", "baseline-codex-r1"), filepath.Join(beforeOut, "runs", id))
	}
	for _, id := range []string{"r2", "r3"} {
		editJSON(t, filepath.Join(beforeOut, "runs", id, "measurements.json"), func(doc util.M) {
			util.MapOr(doc["task_summary"])["elapsed_seconds"] = nil
		})
	}
	editJSON(t, filepath.Join(after, "asks.json"), func(doc util.M) { util.Maps(doc["asks"])[0]["title"] = "" })
	_, text, _ := run(t, "compare", beforeOut, after)
	for _, want := range []string{"time            108s (1 of 3 recorded)", "  ASK-001  (no title)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

// Numbers are shown as recorded: no count where none was recorded, no sign on zero, and never a number JSON cannot hold.
func TestCompareMeasuredValuesAreHonest(t *testing.T) {
	offline(t)
	out, _, after := exampleRuns(t)
	beforeOut := filepath.Join(t.TempDir(), "before")
	for _, id := range []string{"r1", "r2"} {
		copyTree(t, filepath.Join(out, "runs", "baseline-codex-r1"), filepath.Join(beforeOut, "runs", id))
	}
	summary := func(dir string, change func(util.M)) {
		editJSON(t, filepath.Join(dir, "measurements.json"), func(doc util.M) { change(util.MapOr(doc["task_summary"])) })
	}
	summary(filepath.Join(beforeOut, "runs", "r1"), func(m util.M) { m["elapsed_seconds"], m["tool_calls"] = 1.7e308, 2 })
	summary(filepath.Join(beforeOut, "runs", "r2"), func(m util.M) { m["elapsed_seconds"], m["tool_calls"] = 1.7e308, 3 })
	summary(after, func(m util.M) {
		m["tool_calls"], m["failed_tool_calls"], m["tool_error_status"] = 4, 0, "unavailable"
	})
	os.Remove(filepath.Join(after, "verify.json"))
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) { delete(doc, "task_outcome_verified") })
	code, text, _ := run(t, "compare", beforeOut, after, "--json")
	doc := decode(t, text) // fails on Infinity
	if code != 0 || strings.Contains(text, "Inf") {
		t.Fatalf("%d %s", code, text)
	}
	metrics := util.Maps(util.Get(doc, "measured", "metrics"))
	if util.Compact(util.Get(metrics[1], "before", "median")) != "2.5" || util.Compact(metrics[1]["change"]) != "1.5" ||
		metrics[2]["change"] != nil || len(util.List(util.Get(metrics[2], "after", "values"))) != 0 {
		t.Errorf("metrics: %s", util.Compact(metrics))
	}
	if got := util.Compact(util.Get(doc, "measured", "verified", "after")); got != `{"attempts":1,"recorded":0,"succeeded":0}` {
		t.Errorf("verified: %s", got)
	}
	_, text, _ = run(t, "compare", beforeOut, after)
	for _, want := range []string{"tool calls      2.5       4         +1.5", "failed calls    1         unknown   unknown", "verified        2 of 2    unknown",
		"Tool calls were recorded only in part"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	summary(after, func(m util.M) { m["elapsed_seconds"] = 107.98 })
	_, text, _ = run(t, "compare", filepath.Join(out, "runs", "baseline-codex-r1"), after)
	if !strings.Contains(text, "time            108s      108s      0s") {
		t.Errorf("text:\n%s", text)
	}
}

// A path is data too: an error names it clean, and says why a trial could not be read.
func TestCompareErrorsNameThePathCleanAndTheCause(t *testing.T) {
	offline(t)
	_, before, _ := exampleRuns(t)
	evil := filepath.Join(t.TempDir(), "evil\x1b[31mred\u202e")
	os.MkdirAll(evil, 0o755)
	os.WriteFile(filepath.Join(evil, "matrix.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(evil, "runs"), []byte("x"), 0o644)
	code, text, errText := run(t, "compare", evil, before, "--json")
	if code != 2 || strings.ContainsAny(text+errText, "\x1b\u202e") || !strings.Contains(errText, "cannot read the runs of the before input") {
		t.Errorf("%d %q %q", code, text, errText)
	}
	broken := filepath.Join(t.TempDir(), "trial.toml")
	os.WriteFile(broken, []byte("[trial\n"), 0o644)
	code, _, errText = run(t, "compare", broken, before)
	if code != 2 || !strings.Contains(errText, "the before input is not a run folder, a trial or a trial output folder") || !strings.Contains(errText, "to end table name") {
		t.Errorf("%d %q", code, errText)
	}
	// a trial that has not run yet: a trial.toml side with no runs
	trial := filepath.Join(t.TempDir(), "unstarted")
	if code, _, errText := run(t, "init", trial, "--product", "Demo", "--no-input"); code != 0 {
		t.Fatal(errText)
	}
	doc := compareJSON(t, 1, before, filepath.Join(trial, "trial.toml"))
	if got := util.Strings(doc["warnings"]); len(got) == 0 || got[0] != "Asks not compared. after: no runs in this folder." || len(util.List(doc["differences"])) != 0 {
		t.Errorf("warnings: %v; differences: %v", got, doc["differences"])
	}
}

// Conditions that are not plain text still count, and are shown whole enough to tell apart.
func TestCompareFairnessSeesOddValues(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	editJSON(t, filepath.Join(before, "run.json"), func(doc util.M) {
		doc["reporter"] = util.M{"harness": "a b", "model": "c", "effort": 5}
		util.MapOr(doc["agent"])["model_id"] = 5
	})
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) {
		doc["reporter"] = util.M{"harness": "a", "model": "b c", "effort": 5}
		util.MapOr(doc["agent"])["model_id"] = 6
	})
	editJSON(t, filepath.Join(after, "verify.json"), func(doc util.M) {
		util.Maps(doc["checks"])[0]["scope"] = "another scope"
	})
	doc := compareJSON(t, 0, before, after)
	var what []string
	for _, d := range util.Maps(doc["differences"]) {
		what = append(what, util.S(d["what"]))
		if util.Compact(d["before"]) == util.Compact(d["after"]) {
			t.Errorf("a difference that shows no difference: %s", util.Compact(d))
		}
	}
	if got := strings.Join(what, ", "); got != "model, checks, reporter" {
		t.Errorf("differences: %s", got)
	}
}

// A change between two huge values is not a number JSON can hold: it is unknown.
func TestCompareAHugeChangeIsUnknown(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	for dir, v := range map[string]float64{before: -1.7e308, after: 1.7e308} {
		editJSON(t, filepath.Join(dir, "measurements.json"), func(doc util.M) { util.MapOr(doc["task_summary"])["elapsed_seconds"] = v })
	}
	code, text, _ := run(t, "compare", before, after, "--json")
	doc := decode(t, text)
	if code != 0 || strings.Contains(text, "Inf") || util.Maps(util.Get(doc, "measured", "metrics"))[0]["change"] != nil {
		t.Fatalf("%d %s", code, text)
	}
	if _, text, _ = run(t, "compare", before, after); strings.Contains(text, "Inf") {
		t.Errorf("text:\n%s", text)
	}
}

// Two values that differ are never printed as the same, and text is not the same as a number.
func TestCompareDifferencesAlwaysShowADifference(t *testing.T) {
	offline(t)
	for name, models := range map[string][2]any{
		"hidden character": {"gpt\u200bx", "gpt x"},
		"long tail":        {strings.Repeat("m", 300) + "1", strings.Repeat("m", 300) + "2"},
		"text and number":  {"1", 1},
		"trailing space":   {"gpt-5", "gpt-5 "},
		"forged marker":    {"1 (not text)", 1},
		"forged absence":   {"(not recorded)", nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, before, after := exampleRuns(t)
			for dir, model := range map[string]any{before: models[0], after: models[1]} {
				editJSON(t, filepath.Join(dir, "run.json"), func(doc util.M) { util.MapOr(doc["agent"])["model_id"] = model })
			}
			doc := compareJSON(t, 0, before, after)
			diffs := util.Maps(doc["differences"])
			if len(diffs) != 1 || diffs[0]["what"] != "model" || util.Compact(diffs[0]["before"]) == util.Compact(diffs[0]["after"]) {
				t.Errorf("differences: %s", util.Compact(doc["differences"]))
			}
		})
	}
}

// The conditions line says the good news first, and never calls a condition the same when a run did not record it.
func TestCompareTextSaysWhichConditionsAreTheSame(t *testing.T) {
	offline(t)
	out, before, after := exampleRuns(t)
	_, text, _ := run(t, "compare", before, after)
	if !strings.Contains(text, "\nSame on both sides: product, harness, harness version, model, agent settings, skills and agent profile, runner, task text, checks as the trial file has them, attempts at once. Not recorded, so not checked: tool permissions, time limit, package caches, kind of machine ajx ran on, reporter, [env] values, worker command, [auth] and other cell settings, reporter's [auth] settings, shell_startup, own agent folders, setup and task inputs, files in the trial folder, starting files.\n") ||
		strings.Contains(text, "Not a fair compare") {
		t.Errorf("text:\n%s", text)
	}
	// recorded on one side only: a difference, not "the same"
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) { delete(util.MapOr(doc["agent"]), "model_id") })
	_, text, _ = run(t, "compare", before, after)
	if !strings.HasPrefix(text, "Not a fair compare: the sides differ in model.\n  model: example-model -> (not recorded)\n") ||
		!strings.Contains(text, "\nSame on both sides: product, harness, harness version, agent settings, skills and agent profile, runner, task text, checks as the trial file has them, attempts at once. Not recorded, so not checked: tool permissions, time limit, package caches, kind of machine ajx ran on, reporter, [env] values, worker command, [auth] and other cell settings, reporter's [auth] settings, shell_startup, own agent folders, setup and task inputs, files in the trial folder, starting files.\n") {
		t.Errorf("text:\n%s", text)
	}
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) { util.MapOr(doc["agent"])["model_id"] = "example-model" })
	// one attempt of two on each side did not record it: the shares are equal, but it was not checked
	trial := func(name string) string {
		dir := filepath.Join(t.TempDir(), name)
		for _, id := range []string{"r1", "r2"} {
			copyTree(t, filepath.Join(out, "runs", name), filepath.Join(dir, "runs", id))
		}
		editJSON(t, filepath.Join(dir, "runs", "r2", "run.json"), func(doc util.M) { delete(util.MapOr(doc["agent"]), "harness_name") })
		return dir
	}
	b, a := trial("baseline-codex-r1"), trial("revised-codex-r1")
	doc := compareJSON(t, 0, b, a)
	_, text, _ = run(t, "compare", b, a)
	if doc["fair"] != nil || util.Compact(doc["not_checked"]) != `["harness","tool permissions","time limit","package caches","kind of machine ajx ran on","reporter","[env] values","worker command","[auth] and other cell settings","reporter's [auth] settings","shell_startup","own agent folders","setup and task inputs","files in the trial folder","starting files"]` ||
		!strings.Contains(text, "\nSame on both sides: product, harness version, model, agent settings, skills and agent profile, runner, task text, checks as the trial file has them, attempts at once. Not recorded, so not checked: harness, tool permissions, time limit, package caches, kind of machine ajx ran on, reporter, [env] values, worker command, [auth] and other cell settings, reporter's [auth] settings, shell_startup, own agent folders, setup and task inputs, files in the trial folder, starting files.\n") {
		t.Errorf("%s\n%s", util.Compact(doc["not_checked"]), text)
	}
	// every condition recorded and equal: no second sentence
	for _, dir := range []string{before, after} {
		editJSON(t, filepath.Join(dir, "run.json"), func(doc util.M) {
			doc["reporter"] = util.M{"harness": "demo"}
			util.MapOr(doc["agent"])["model_id"] = "example-model"
		})
	}
	_, text, _ = run(t, "compare", before, after)
	if !strings.Contains(text, "\nSame on both sides: product, harness, harness version, model, agent settings, skills and agent profile, runner, task text, checks as the trial file has them, reporter, attempts at once. Not recorded, so not checked: tool permissions, time limit, package caches, kind of machine ajx ran on, [env] values, worker command, [auth] and other cell settings, reporter's [auth] settings, shell_startup, own agent folders, setup and task inputs, files in the trial folder, starting files.\n") {
		t.Errorf("text:\n%s", text)
	}
}

// The text shows the start of a hash; the JSON keeps it whole. Two hashes with the same start are shown whole.
func TestCompareTextShortensHashesOnlyWhenTheyStillDiffer(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	hash := util.S(util.Get(util.ReadMap(filepath.Join(before, "run.json")), "task_prompt", "sha256"))
	other := strings.Repeat("ab", 32)
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) { util.MapOr(doc["task_prompt"])["sha256"] = other })
	doc := compareJSON(t, 0, before, after)
	if got := util.Compact(util.Maps(doc["differences"])[0]); got != `{"after":["`+other+`"],"before":["`+hash+`"],"what":"task text"}` {
		t.Errorf("json: %s", got)
	}
	_, text, _ := run(t, "compare", before, after)
	if !strings.Contains(text, "\n  task text: "+hash[:12]+" -> abababababab\n") {
		t.Errorf("text:\n%s", text)
	}
	late := hash[:20] + strings.Repeat("0", 44)
	editJSON(t, filepath.Join(after, "run.json"), func(doc util.M) { util.MapOr(doc["task_prompt"])["sha256"] = late })
	_, text, _ = run(t, "compare", before, after)
	if !strings.Contains(text, "\n  task text: "+hash+" -> "+late+"\n") {
		t.Errorf("text:\n%s", text)
	}
}

// With several attempts, two hashes that start alike are never both cut to that start.
func TestCompareTextKeepsHashesApartAcrossAttempts(t *testing.T) {
	offline(t)
	out, before, _ := exampleRuns(t)
	h1, h2, h3 := "abcdef012345"+strings.Repeat("1", 52), "abcdef012345"+strings.Repeat("2", 52), strings.Repeat("9", 64)
	editJSON(t, filepath.Join(before, "run.json"), func(doc util.M) { util.MapOr(doc["task_prompt"])["sha256"] = h1 })
	after := filepath.Join(t.TempDir(), "after")
	for id, hash := range map[string]string{"r1": h2, "r2": h3} {
		copyTree(t, filepath.Join(out, "runs", "revised-codex-r1"), filepath.Join(after, "runs", id))
		editJSON(t, filepath.Join(after, "runs", id, "run.json"), func(doc util.M) { util.MapOr(doc["task_prompt"])["sha256"] = hash })
	}
	_, text, _ := run(t, "compare", before, after)
	if !strings.Contains(text, "\n  task text: "+h1+" -> "+h3+" (1 of 2 attempts), "+h2+" (1 of 2 attempts)\n") {
		t.Errorf("text:\n%s", text)
	}
}

// began notes in attempt r1 how its starting files differ from the record; nil: an older ajx, which did not.
func began(t *testing.T, dir string, files util.M) string {
	t.Helper()
	path := filepath.Join(dir, "runs", "r1", "state.json")
	state := util.ReadMap(path)
	if delete(state, "starting_files"); files != nil {
		state["starting_files"] = files
	}
	if err := util.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	return dir
}

// read notes in attempt r1 how the files of the trial folder differed from the record before and after its checks, and, when
// one more is given, before its setup; nil: not known.
func read(t *testing.T, dir string, before, after util.M, setup ...util.M) string {
	t.Helper()
	path := filepath.Join(dir, "runs", "r1", "state.json")
	state, notes := util.ReadMap(path), util.M{}
	for when, files := range map[string]util.M{"before_checks": before, "after_checks": after} {
		if files != nil {
			notes[when] = files
		}
	}
	for _, files := range setup {
		notes["before_setup"] = files
	}
	state["trial_files"] = notes
	if err := util.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The files the attempts were made with are compared from the records in the
// two output folders: a check whose file is another one is not the same check.
func TestCompareSeesOtherCheckAndStartingFiles(t *testing.T) {
	offline(t)
	out, before, after := exampleRuns(t)
	side := func(run, fixture string, trial, starting, during util.M, opened ...any) string {
		dir := filepath.Join(t.TempDir(), "o")
		copyTree(t, run, filepath.Join(dir, "runs", "r1"))
		files := util.M{"trial": nil} // more files than ajx compares
		if trial != nil {
			files["trial"] = trial
		}
		if starting != nil {
			files["fixture"] = starting
		}
		for name, doc := range map[string]util.M{
			"matrix-plan.json": {"task_inputs": util.M{"fixture_dir": fixture}},
			"input-files.json": {"recorded_at": "2026-01-01T00:00:00.000Z", "files": files, "ajx_files": []any{}, "opened": opened,
				"during": during, "settings": util.M{"key": "k"}},
		} {
			if err := util.WriteJSON(filepath.Join(dir, name), doc); err != nil {
				t.Fatal(err)
			}
		}
		return read(t, began(t, dir, util.M{}), util.M{}, util.M{})
	}
	now := func(name, mark, how string) util.M { return util.M{"trial/" + name: []any{util.Or(mark, nil), how}} }
	const check, start = "files in the trial folder", "starting files"
	base := util.M{"expected.csv": "aaa 3", "fixture/in.txt": "bbb 3"}
	b := side(before, "fixture", base, nil, nil)
	for name, c := range map[string]struct {
		after              string
		differ, notChecked string
	}{
		"the same":                      {side(after, "fixture", base, nil, nil), "", ""},
		"the check's file":              {side(after, "fixture", util.M{"expected.csv": "ccc 3", "fixture/in.txt": "bbb 3"}, nil, nil), check, ""},
		"it is gone":                    {side(after, "fixture", util.M{"fixture/in.txt": "bbb 3"}, nil, nil), check, ""},
		"it can be executed":            {side(after, "fixture", util.M{"expected.csv": "aaa 3 x", "fixture/in.txt": "bbb 3"}, nil, nil), check, ""},
		"a starting file":               {side(after, "fixture", util.M{"expected.csv": "aaa 3", "fixture/in.txt": "ccc 3"}, nil, nil), start, ""},
		"a new starting file":           {side(after, "fixture", util.M{"expected.csv": "aaa 3", "fixture/in.txt": "bbb 3", "fixture/run.log": "x 1"}, nil, nil), start, ""},
		"the same files moved":          {side(after, "../fx", util.M{"expected.csv": "aaa 3"}, util.M{"in.txt": "bbb 3"}, nil), "", ""},
		"other files elsewhere":         {side(after, "../fx", util.M{"expected.csv": "aaa 3"}, util.M{"in.txt": "zzz 3"}, nil), start, ""},
		"the trial is in them":          {side(after, "..", util.M{"expected.csv": "ccc 3"}, util.M{"in.txt": "bbb 3"}, nil), check + "+" + start, ""},
		"a saved output":                {side(after, "fixture", util.M{"expected.csv": "aaa 3", "fixture/in.txt": "bbb 3", "logs/run.txt": "o 1"}, nil, nil, "trial/logs/run.txt"), "", check},
		"a log":                         {side(after, "fixture", util.M{"expected.csv": "aaa 3", "fixture/in.txt": "bbb 3", "a.log": "o 1"}, nil, nil), check, ""},
		"changed in the run":            {side(after, "fixture", base, nil, util.M{"trial/expected.csv": []any{"ddd 3", "changed"}}), "", ""},
		"came in the run":               {side(after, "fixture", base, nil, util.M{"trial/cases/b": []any{"ddd 3", "changed"}}), "", ""},
		"its checks read another file":  {read(t, side(after, "fixture", base, nil, nil), now("expected.csv", "ddd 3", "changed"), now("expected.csv", "ddd 3", "changed")), check, ""},
		"it was gone for its checks":    {read(t, side(after, "fixture", base, nil, nil), now("expected.csv", "", "changed"), now("expected.csv", "", "changed")), check, ""},
		"its checks had one more file":  {read(t, side(after, "fixture", base, nil, nil), now("cases/b", "ddd 3", "changed"), now("cases/b", "ddd 3", "changed")), check, ""},
		"changed while its checks ran":  {read(t, side(after, "fixture", base, nil, nil), util.M{}, now("expected.csv", "ddd 3", "changed")), "", check},
		"a command may have changed it": {read(t, side(after, "fixture", base, nil, nil), now("expected.csv", "ddd 3", "unsure"), now("expected.csv", "ddd 3", "unsure")), "", check},
		"its setup read another file":   {read(t, side(after, "fixture", base, nil, nil), util.M{}, util.M{}, now("expected.csv", "ddd 3", "changed")), "", check},
		"a starting file changed later": {read(t, side(after, "fixture", base, nil, nil), now("fixture/in.txt", "ddd 3", "changed"), now("fixture/in.txt", "ddd 3", "changed")), "", check},
		"a command made a file":         {read(t, side(after, "fixture", base, nil, nil), util.M{}, now("junit.xml", "ddd 3", "changed")), "", "came: junit.xml"},
		"a command's file was there":    {read(t, side(after, "fixture", base, nil, nil), now("a.snap", "ddd 3", "unsure"), now("a.snap", "ddd 3", "unsure")), "", "came: a.snap"},
		"it noted nothing":              {read(t, began(t, side(after, "fixture", base, nil, nil), nil), nil, util.M{}), "", check + "+" + start},
		"a file of one name in both":    {began(t, side(after, "../fx", util.M{"expected.csv": "aaa 3"}, util.M{"in.txt": "bbb 3", "trial/b": "x 1"}, nil), util.M{"fixture/trial/b": nil}), "", ""},
		"it began after a change":       {began(t, side(after, "fixture", base, nil, nil), util.M{"trial/fixture/in.txt": "ccc 3"}), start, ""},
		"a file had gone as it began":   {began(t, side(after, "fixture", base, nil, nil), util.M{"trial/fixture/in.txt": nil}), start, ""},
		"it did not note its files":     {began(t, side(after, "fixture", base, nil, nil), nil), "", start},
		"the key of a file was lost":    {side(after, "fixture", base, nil, util.M{"trial/fixture/in.txt": []any{"", "key lost"}}), "", start},
		"changed after it began":        {side(after, "fixture", base, nil, util.M{"trial/fixture/in.txt": []any{"ccc 3", "changed"}}), "", ""},
		"too many files":                {side(after, "fixture", nil, nil, nil), "", check + "+" + start},
		"an older ajx":                  {filepath.Join(out, "runs", "revised-codex-r1"), "", check + "+" + start},
	} {
		doc := compareJSON(t, 0, b, c.after)
		var differ, notChecked []string
		for _, d := range util.Maps(doc["differences"]) {
			differ = append(differ, util.S(d["what"]))
		}
		for _, what := range util.Strings(doc["not_checked"]) {
			if what == check || what == start {
				notChecked = append(notChecked, what)
			}
		}
		_, text, _ := run(t, "compare", b, c.after)
		_, same, _ := strings.Cut(text, "Same on both sides: ")
		same, _, _ = strings.Cut(same, ".")
		if name, came := strings.CutPrefix(c.notChecked, "came: "); came { // named, and it holds nothing up
			if c.notChecked = ""; !strings.HasPrefix(text, "Fair only as far as") && doc["fair"] == true || !strings.Contains(text, "while the attempts ran ("+name+").") || !strings.Contains(same, "the other "+check) {
				t.Errorf("%s:\n%s", name, text)
			}
		} else if strings.Contains(text, "the other "+check) {
			t.Errorf("%s:\n%s", name, text)
		}
		if strings.Join(differ, "+") != c.differ || strings.Join(notChecked, "+") != c.notChecked || (c.differ == "") != (len(differ) == 0) || doc["fair"] != fairness(doc) ||
			strings.Contains(same, check) != !strings.Contains(c.differ+c.notChecked, check) ||
			strings.Contains(same, start) != !strings.Contains(c.differ+c.notChecked, start) ||
			strings.Contains(same, "checks") != (!strings.Contains(c.differ+c.notChecked, check) || strings.HasPrefix(c.notChecked, check+"+")) {
			t.Errorf("%s: fair %v, differ %v, not checked %v\n%s", name, doc["fair"], differ, notChecked, text)
		}
	}
	// A digest made with another key says nothing.
	b = side(before, "fixture", util.M{"token.txt": "keyed aaa"}, nil, nil)
	a := side(after, "fixture", util.M{"token.txt": "keyed bbb"}, nil, nil)
	if doc := compareJSON(t, 0, b, a); doc["fair"] != false {
		t.Errorf("a changed secret file: %v", doc["differences"])
	}
	editJSON(t, filepath.Join(a, "input-files.json"), func(doc util.M) { doc["settings"] = util.M{"key": "other"} })
	if doc := compareJSON(t, 0, b, a); doc["fair"] != nil || !strings.Contains(util.Compact(doc["not_checked"]), check) {
		t.Errorf("another key: %v %v", doc["differences"], doc["not_checked"])
	}
}

// What run.json and the two output folders record about the worker's
// conditions is compared: other settings are never called the same.
func TestCompareSeesOtherSkillsAndSettings(t *testing.T) {
	offline(t)
	_, before, _ := exampleRuns(t)
	skill := func(sha string) util.M {
		return util.M{"skills": util.M{"mode": "selected", "entries": []any{util.M{"name": "csv", "sha256": sha}}},
			"plugins": util.M{"mode": "none"}, "hooks": util.M{"mode": "none"}}
	}
	side := func(change func(run, plan, record util.M)) string {
		dir := filepath.Join(t.TempDir(), "o")
		copyTree(t, before, filepath.Join(dir, "runs", "c-r1"))
		plan := util.M{"task_inputs": util.M{"fixture_dir": nil, "setup": []any{}}, "cells_contract": util.M{"cells": util.M{"c": util.M{"harness": "x", "shell_startup": "skip"}}}}
		record := util.M{"recorded_at": "2026-01-01T00:00:00.000Z", "files": util.M{"trial": util.M{"a": "a 1"}}, "ajx_files": []any{}, "test_contract": util.M{"harness": "x"},
			"settings": util.M{"key": "k", "trial_sha256": "same", "reporter": util.M{"auth": nil, "auth args": "r1"},
				"cells": util.M{"c": util.M{"env": "e1", "worker": nil, "runner": nil, "auth": nil, "auth type": "t1", "auth args": "a1", "auth region": "r1", "cell speed": "s1"}}}}
		editJSON(t, filepath.Join(dir, "runs", "c-r1", "run.json"), func(run util.M) {
			run["agent_configuration"], run["constraints"] = skill("aaa"), util.M{"time_limit_seconds": 60, "authorized_operations": []any{"all"}}
			run["auth"] = util.M{"env_names": []any{"FAST"}, "type": "env", "isolates_config": false}
			change(run, plan, record)
		})
		folders := util.MapOr(util.Or(record["test_folders"], util.M{"c-r1": util.M{"~/.kiro/skills": "one"}}))
		for id, marks := range folders {
			if err := util.WriteJSON(filepath.Join(dir, "runs", id, "state.json"), util.M{"stages": util.M{}, "execute": util.M{"attempts_at_once": 1}, "agent_folders": marks, "trial_files": util.M{"before_checks": util.M{}, "after_checks": util.M{}},
				"cell_contract": record["test_contract"]}); err != nil {
				t.Fatal(err)
			}
		}
		for name, doc := range map[string]util.M{"matrix-plan.json": plan, "input-files.json": record} {
			if err := util.WriteJSON(filepath.Join(dir, name), doc); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	cell := func(record util.M) util.M {
		return util.MapOr(util.MapOr(util.MapOr(record["settings"])["cells"])["c"])
	}
	newTrial := func(record util.M) {
		util.MapOr(record["settings"])["key"], util.MapOr(record["settings"])["trial_sha256"] = "k2", "other"
	}
	b := side(func(_, _, _ util.M) {})
	for name, c := range map[string]struct {
		change             func(run, plan, record util.M)
		differ, notChecked string
	}{
		"the same":          {func(_, _, _ util.M) {}, "", ""},
		"a skill's content": {func(run, _, _ util.M) { run["agent_configuration"] = skill("bbb") }, "skills and agent profile", ""},
		"no profile":        {func(run, _, _ util.M) { run["agent_configuration"] = nil }, "skills and agent profile", ""},
		"the time limit":    {func(run, _, _ util.M) { util.MapOr(run["constraints"])["time_limit_seconds"] = 50 }, "time limit", ""},
		"the permissions":   {func(run, _, _ util.M) { util.MapOr(run["constraints"])["authorized_operations"] = []any{"some"} }, "tool permissions", ""},
		"an [env] value":    {func(_, _, r util.M) { cell(r)["env"] = "e2" }, "[env] values", ""},
		"no start files in an environment": {func(_, p, _ util.M) {
			util.MapOr(util.MapOr(util.MapOr(p["cells_contract"])["cells"])["c"])["environment"] = "e"
		}, "shell_startup", ""},
		"another key": {func(_, _, r util.M) {
			util.MapOr(r["settings"])["key"] = "k2"
			util.MapOr(r["settings"])["trial_sha256"] = "other"
			cell(r)["env"] = "e2"
		}, "", "[env] values+[auth] args+cell key speed+reporter's [auth] args"},
		"no key could be made": {func(_, _, r util.M) { util.MapOr(r["settings"])["key"] = nil; cell(r)["env"] = "set" }, "", ""},
		"no key, another trial": {func(_, _, r util.M) {
			util.MapOr(r["settings"])["key"], util.MapOr(r["settings"])["trial_sha256"], cell(r)["env"] = nil, "other", "set"
			cell(r)["auth args"], cell(r)["cell speed"] = "set", "set"
		}, "", "[env] values+[auth] args+cell key speed+reporter's [auth] args"},
		"another checkout": {func(_, _, r util.M) {
			util.MapOr(r["settings"])["key"], util.MapOr(r["settings"])["trial_sha256"] = "k2", "same"
			cell(r)["env"] = "e2"
		}, "", ""},
		"the person's skills":  {func(_, _, r util.M) { r["test_folders"] = util.M{"c-r1": util.M{"~/.kiro/skills": "two"}} }, "own agent folders", ""},
		"skills not looked at": {func(_, _, r util.M) { r["test_folders"] = util.M{"c-r1": nil} }, "", "own agent folders"},
		"a setup command":      {func(_, p, _ util.M) { util.MapOr(p["task_inputs"])["setup"] = []any{"x"} }, "setup and task inputs", ""},
		"the shell's start files": {func(_, p, _ util.M) {
			util.MapOr(util.MapOr(util.MapOr(p["cells_contract"])["cells"])["c"])["shell_startup"] = "inherit"
		}, "shell_startup", ""},
		"the sign-in's args":        {func(_, _, r util.M) { cell(r)["auth args"] = "a2" }, "[auth] args", ""},
		"no args":                   {func(_, _, r util.M) { delete(cell(r), "auth args") }, "[auth] args", ""},
		"no args, another checkout": {func(_, _, r util.M) { newTrial(r); delete(cell(r), "auth args") }, "[auth] args", "[env] values+cell key speed+reporter's [auth] args"},
		"the sign-in's env":         {func(_, _, r util.M) { cell(r)["auth env"] = "v2" }, "[auth] env values", ""},
		"an env of the account": {func(run, _, r util.M) {
			cell(r)["auth env"], run["auth"] = "v2", util.M{"env_names": []any{"AWS_BEARER_TOKEN_BEDROCK", "AWS_REGION", "CLAUDE_CODE_USE_BEDROCK"}}
		}, "", ""},
		"an env with more in it": {func(run, _, r util.M) {
			cell(r)["auth env"], run["auth"] = "v2", util.M{"env_names": []any{"AWS_REGION", "MAX_THINKING_TOKENS"}}
		}, "[auth] env values", ""},
		"unset": {func(run, _, r util.M) {
			cell(r)["auth unset"], run["auth"] = "u", util.M{"unset": []any{"ANTHROPIC_MODEL"}}
		}, "[auth] unset", ""},
		"unset of the account": {func(run, _, r util.M) {
			cell(r)["auth unset"], run["auth"] = "u", util.M{"unset": []any{"ANTHROPIC_API_KEY"}}
		}, "", ""},
		"own settings": {func(run, _, r util.M) {
			cell(r)["auth isolates_config"], run["auth"] = "i", util.M{"type": "env", "isolates_config": true}
		}, "[auth] isolates_config", ""},
		"own settings, said again": {func(_, _, r util.M) { cell(r)["auth isolates_config"] = "i" }, "", ""},
		"another provider, another key": {func(run, _, r util.M) {
			newTrial(r)
			cell(r)["auth type"], cell(r)["auth isolates_config"], run["auth"] = "t2", "i", util.M{"type": "inherit", "isolates_config": true}
		}, "", "[env] values+[auth] args+cell key speed+reporter's [auth] args"},
		"the reporter's own settings": {func(_, _, r util.M) { util.MapOr(util.MapOr(r["settings"])["reporter"])["auth isolates_config"] = "i" }, "", "reporter's [auth] isolates_config"},
		"another codex_home":          {func(_, _, r util.M) { cell(r)["auth codex_home"] = "h2" }, "", ""},
		"another codex_home with its settings": {func(_, _, r util.M) {
			cell(r)["auth codex_home"], r["test_contract"] = "h2", util.M{"config": "user"}
		}, "", "[auth] codex_home"},
		"a plugin's own key":            {func(_, _, r util.M) { cell(r)["auth style"] = "s2" }, "", "[auth] style"},
		"an attempt that never started": {func(run, _, r util.M) { cell(r)["auth env"], run["auth"] = "v2", nil }, "", "[auth] env values"},
		"an output setting of AWS": {func(run, _, r util.M) {
			cell(r)["auth env"], run["auth"] = "v2", util.M{"env_names": []any{"AWS_DEFAULT_OUTPUT", "AWS_PROFILE"}}
		}, "[auth] env values", ""},
		"another region":      {func(_, _, r util.M) { cell(r)["auth region"] = "r2" }, "", ""},
		"a plugin's cell key": {func(_, _, r util.M) { cell(r)["cell speed"] = "s2" }, "cell key speed", ""},
		"the reporter's args": {func(_, _, r util.M) { util.MapOr(util.MapOr(r["settings"])["reporter"])["auth args"] = "r2" }, "reporter's [auth] args", ""},
		"the reporter's env":  {func(_, _, r util.M) { util.MapOr(util.MapOr(r["settings"])["reporter"])["auth env"] = "v2" }, "", "reporter's [auth] env values"},
		"the worker's account, not the reporter's": {func(run, _, r util.M) {
			run["auth"] = util.M{"env_names": []any{"KIRO_API_KEY"}}
			cell(r)["auth env"] = "v2"
		}, "", ""},
		"one account for both": {func(run, _, r util.M) {
			run["auth"] = util.M{"env_names": []any{"KIRO_API_KEY"}}
			cell(r)["auth env"], util.MapOr(util.MapOr(r["settings"])["reporter"])["auth env"] = "v2", "v2"
		}, "", ""},
		"one env for both": {func(_, _, r util.M) {
			cell(r)["auth env"], util.MapOr(util.MapOr(r["settings"])["reporter"])["auth env"] = "v2", "v2"
		}, "[auth] env values+reporter's [auth] env values", ""},
		"an ajx without the mark":  {func(_, _, r util.M) { delete(cell(r), "auth") }, "", "[auth] and other cell settings"},
		"an attempt older than it": {func(_, _, r util.M) { r["test_contract"] = nil }, "", "[auth] and other cell settings+reporter's [auth] settings"},
		"an older ajx made one":    {func(_, _, r util.M) { r["adopted_at"] = "2026-01-02T00:00:00.000Z" }, "", "[env] values+worker command+[auth] and other cell settings+reporter's [auth] settings+files in the trial folder+starting files"},
	} {
		dir := side(c.change)
		doc := compareJSON(t, 0, b, dir)
		var differ, notChecked []string
		for _, d := range util.Maps(doc["differences"]) {
			differ = append(differ, util.S(d["what"]))
		}
		for _, what := range util.Strings(doc["not_checked"]) {
			if what != "reporter" && what != "package caches" && what != "kind of machine ajx ran on" {
				notChecked = append(notChecked, what)
			}
		}
		_, text, _ := run(t, "compare", b, dir)
		same := strings.Contains(text, "model, agent settings, ")
		if strings.Join(differ, "+") != c.differ || strings.Join(notChecked, "+") != c.notChecked || (c.differ == "") != (len(differ) == 0) || doc["fair"] != fairness(doc) || strings.HasPrefix(text, "Fair only as far as ajx looked. Not compared: files outside the trial folder") != (doc["fair"] == true) ||
			same != !slices.Contains([]string{"skills and agent profile", "own agent folders", "[auth] args", "[auth] env values", "[auth] unset", "[auth] isolates_config", "cell key speed", "[auth] env values+reporter's [auth] env values"}, c.differ) ||
			strings.Contains(text, "attempts at once, [auth] args, ") == (c.differ == "[auth] args" || strings.Contains(c.notChecked, "[auth] a")) {
			t.Errorf("%s: fair %v, differ %v, not checked %v\n%s", name, doc["fair"], differ, notChecked, text)
		}
	}
	// Two attempts of one folder: each has its own cell's settings and its own skills.
	dir := side(func(_, _, r util.M) {
		util.MapOr(util.MapOr(r["settings"])["cells"])["d"] = util.M{"env": "e2", "worker": nil, "runner": nil, "auth": nil, "auth args": "a1", "auth type": "t1", "cell speed": "s1"}
		r["test_folders"] = util.M{"c-r1": util.M{"~/.kiro/skills": "one"}, "c-r2": util.M{"~/.kiro/skills": "two"}, "d-r1": util.M{"~/.kiro/skills": "one"}}
	})
	for id, want := range map[string]string{"c-r2": "own agent folders", "d-r1": "[env] values"} {
		run, _ := os.ReadFile(filepath.Join(dir, "runs", "c-r1", "run.json"))
		os.WriteFile(filepath.Join(dir, "runs", id, "run.json"), run, 0o644)
		for _, name := range []string{"asks.json", "verify.json"} {
			data, _ := os.ReadFile(filepath.Join(dir, "runs", "c-r1", name))
			os.WriteFile(filepath.Join(dir, "runs", id, name), data, 0o644)
		}
		doc := compareJSON(t, 0, filepath.Join(dir, "runs", "c-r1"), filepath.Join(dir, "runs", id))
		if got := util.Maps(doc["differences"]); len(got) != 1 || got[0]["what"] != want {
			t.Errorf("c-r1 and %s: %v", id, got)
		}
	}
}

// Where the worker ran is a condition too: a difference is named, and what a record cannot tell is not called the same.
func TestCompareSeesAnotherRunnerOrEnvironment(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	id := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	env := func(change func(runner, report util.M)) util.M {
		runner := util.M{"backend": "container", "id": "e", "image": id("a"), "network": "none", "docker_host": "unix:///x", "tools": []any{},
			"limits": util.M{"cpus": 1, "memory_mb": 256}, "mounts": []any{util.M{"source": "/one/data", "target": "/data", "access": "read"}}}
		report := util.M{"image": util.M{"id": id("a")}, "mounts": []any{util.M{"source": "/one/data", "target": "/data", "access": "read", "sha256": "d1"}}}
		change(runner, report)
		return util.M{"runner": runner, "execution_environment": report}
	}
	mount := func(report util.M) util.M { return util.Maps(report["mounts"])[0] }
	docker := func(image string, args ...any) util.M {
		return util.M{"runner": util.M{"type": "docker", "image": image, "args": args}}
	}
	ran := func(image string, id any) util.M {
		run := docker(image)
		run["ran"] = util.M{"image": image, "id": id}
		return run
	}
	with := func(run util.M, key string, value any) util.M {
		util.MapOr(run["runner"])[key] = value
		return run
	}
	starting := func(system, caches string) util.M {
		return util.M{"runner": util.M{"type": "local"}, "starting_conditions": util.M{"os": system, "cache_state": caches}}
	}
	same := env(func(_, _ util.M) {})
	for name, c := range map[string]struct {
		b, a               util.M
		differ, notChecked string
		text               string
	}{
		"the same tag, both ids known": {ran("img:latest", id("a")), ran("img:latest", id("a")), "", "", "runner, image,"},
		"the same tag, another image":  {ran("img:latest", id("a")), ran("img:latest", id("b")), "image", "", "\n  image: sha256:aaaaaaaaaaaa -> sha256:bbbbbbbbbbbb\n"},
		"another tag, the same image":  {ran("img:1", id("a")), ran("img:2", id("a")), "", "", ""},
		"one id not known":             {ran("img:latest", id("a")), docker("img:latest"), "", "image", "Not known, see below: image."},
		"an id docker did not say":     {ran("img:latest", id("a")), ran("img:latest", nil), "", "image", ""},
		"a digest, one id not known":   {docker("repo@" + id("a")), ran("repo@"+id("a"), id("b")), "", "", ""},
		"an id and a tag":              {docker(id("a")), ran("img:latest", id("a")), "", "", ""},
		"one digest, two places":       {docker("repo@" + id("a")), docker("reg:5000/repo:1@" + id("a")), "", "", ""},
		"two digests":                  {docker("repo@" + id("a")), docker("repo@" + id("b")), "image", "", ""},
		"a tag and a digest":           {docker("repo:1"), docker("repo@" + id("a")), "", "image", ""},
		"other images, one digest":     {docker("repo:1"), docker("other@" + id("a")), "image", "", ""},
		"a tag without id, and an id":  {docker("repo:1"), docker(id("a")), "", "image", ""},

		"the same":      {same, same, "", "", "agent profile, runner, image, network, memory and other limits, mounted folders, package caches, kind of machine ajx ran on, task text, checks as the trial file has them, attempts at once, runner settings."},
		"image":         {same, env(func(r, e util.M) { r["image"], e["image"] = id("b"), util.M{"id": id("b")} }), "image", "", "\n  image: sha256:aaaaaaaaaaaa -> sha256:bbbbbbbbbbbb\n"},
		"network":       {same, env(func(r, _ util.M) { r["network"] = "bridge" }), "network", "", "\n  network: none -> bridge\n"},
		"memory":        {same, env(func(r, _ util.M) { r["limits"] = util.M{"cpus": 1.0, "memory_mb": 64} }), "memory and other limits", "", "cpus 1, memory_mb 256 -> cpus 1, memory_mb 64\n"},
		"mount content": {same, env(func(_, e util.M) { mount(e)["sha256"] = "d2" }), "mounted folders", "", ""},
		"another checkout": {same, env(func(r, e util.M) {
			r["id"], mount(e)["source"], mount(e)["host_source"] = "renamed", "/two/data", "/two/data"
		}), "", "", ""},
		"mounts not known":         {env(func(_, e util.M) { delete(e, "mounts") }), env(func(_, e util.M) { delete(e, "mounts") }), "", "mounted folders", ""},
		"docker host":              {same, env(func(r, _ util.M) { r["docker_host"] = "unix:///y" }), "runner settings", "", "\n  runner settings: docker_host as recorded -> another\n"},
		"local or docker":          {util.M{"runner": util.M{"type": "local"}}, docker(id("a")), "runner+image", "", "\n  runner: local -> docker\n  image: (not set) -> sha256:aaaaaaaaaaaa\n"},
		"docker mounts, same path": {with(docker(id("a")), "mounts", []any{"../x:/d"}), with(docker(id("a")), "mounts", "../x:/d"), "", "mounted folders", ""},
		"docker mounts, another":   {with(docker(id("a")), "mounts", []any{"../x:/d"}), with(docker(id("a")), "mounts", []any{"../y:/d"}), "mounted folders", "", "../y:/d"},
		"a volume argument":        {docker(id("a"), "-v", "/x:/d"), docker(id("a"), "-v", "/x:/d"), "", "mounted folders", ""},
		"docker mounts, order":     {with(docker(id("a")), "mounts", []any{"../x:/d", "../y:/e"}), with(docker(id("a")), "mounts", []any{"../y:/e", "../x:/d"}), "", "mounted folders", ""},
		"a joined flag":            {docker(id("a"), "-iv", "/x:/d"), docker(id("a"), "-iv", "/x:/d"), "", "mounted folders", ""},
		"a plugin's own default":   {util.M{"runner": util.M{"type": "mine"}}, util.M{"runner": util.M{"type": "mine", "sandbox": false}}, "runner settings", "", ""},
		"an empty setting":         {docker(id("a")), with(docker(id("a")), "local_transcripts", false), "", "", ""},
		"no mount digest":          {env(func(_, e util.M) { delete(mount(e), "sha256") }), env(func(_, e util.M) { delete(mount(e), "sha256") }), "", "mounted folders", ""},
		"docker arguments":         {docker(id("a"), "-e", "T=hidden-one"), docker(id("a"), "-e", "T=hidden-two"), "runner settings", "", "args as recorded -> another"},
		"the same tag":             {docker("img:latest"), docker("img:latest"), "", "image", "Not known, see below: image."},
		"another tag":              {docker("img:1"), docker("img:2"), "image", "", ""},
		"a kernel update":          {starting("Linux 6.1 x86_64", "cold"), starting("Linux 6.2 x86_64", "cold"), "", "", "runner, package caches, kind of machine ajx ran on,"},
		"another machine":          {starting("Linux 6.1 x86_64", "cold"), starting("Darwin 24 arm64", "cold"), "kind of machine ajx ran on", "", "Linux x86_64 -> Darwin arm64"},
		"shared caches":            {starting("Linux 6.1 x86_64", "cold"), starting("Linux 6.1 x86_64", "warm"), "package caches", "", ""},
		"runner not known":         {util.M{"runner": nil}, util.M{"runner": nil}, "", "runner+image+network+memory and other limits+mounted folders+runner settings", ""},
		"environment, none":        {same, util.M{"runner": util.M{"type": "local"}}, "runner+image+network+memory and other limits+mounted folders+runner settings", "", "container environment -> local"},
	} {
		for dir, change := range map[string]util.M{before: c.b, after: c.a} {
			record := filepath.Join(dir, "runner.image.json")
			os.Remove(record)
			if change["ran"] != nil {
				if err := util.WriteJSON(record, change["ran"]); err != nil {
					t.Fatal(err)
				}
			}
			editJSON(t, filepath.Join(dir, "run.json"), func(run util.M) {
				run["execution_environment"], run["starting_conditions"] = nil, util.M{"os": "Linux 6.1 aarch64", "cache_state": "cold"}
				for k, v := range change {
					run[k] = v
				}
			})
		}
		for _, sides := range [][2]string{{before, after}, {after, before}} {
			doc := compareJSON(t, 0, sides[0], sides[1])
			var differ, notChecked []string
			for _, d := range util.Maps(doc["differences"]) {
				differ = append(differ, util.S(d["what"]))
			}
			for _, what := range util.Strings(doc["not_checked"]) {
				if what == "image" || what == "network" || strings.Contains(what, "runner") || strings.Contains(what, "limits") || strings.HasPrefix(what, "mounted") {
					notChecked = append(notChecked, what)
				}
			}
			if strings.Join(differ, "+") != c.differ || strings.Join(notChecked, "+") != c.notChecked || (c.differ == "") != (len(differ) == 0) || doc["fair"] != fairness(doc) {
				t.Errorf("%s: fair %v, differ %v, not checked %v", name, doc["fair"], differ, notChecked)
			}
		}
		_, text, _ := run(t, "compare", before, after)
		if !strings.Contains(text, c.text) || !strings.Contains(text, "\nNever compared: the sign-in") || strings.Contains(text, "hidden-") {
			t.Errorf("%s:\n%s", name, text)
		}
	}
}

// A stopped attempt has no run.json. That is no other image, network or time limit.
func TestCompareCallsNoSettingOfACutAttemptDifferent(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	if err := os.Remove(filepath.Join(after, "run.json")); err != nil {
		t.Fatal(err)
	}
	doc := compareJSON(t, 0, before, after)
	differ, unknown := util.Compact(doc["differences"]), util.Compact(doc["not_checked"])
	for _, what := range []string{"tool permissions", "time limit", "runner", "image", "network", "mounted folders", "package caches"} {
		if strings.Contains(differ, `"what":"`+what+`"`) || !strings.Contains(unknown, `"`+what+`"`) {
			t.Errorf("%s: differ %s, not checked %s", what, differ, unknown)
		}
	}
	if doc["fair"] != false || !strings.Contains(differ, `"what":"model"`) {
		t.Errorf("fair %v, differ %s", doc["fair"], differ)
	}
}

// Attempts that ran side by side slow each other down: their times are not set against others as a change of the product.
func TestCompareNamesAttemptsThatRanSideBySide(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	set := func(dir string, n any) {
		editJSON(t, filepath.Join(dir, "state.json"), func(doc util.M) { util.MapOr(doc["execute"])["attempts_at_once"] = n })
	}
	change := func(doc util.M) any { return util.Maps(util.Get(doc, "measured", "metrics"))[0]["change"] }
	set(before, 3)
	doc := compareJSON(t, 0, before, after)
	_, text, _ := run(t, "compare", before, after)
	if doc["fair"] != false || util.Compact(doc["differences"]) != `[{"after":["1"],"before":["3"],"what":"attempts at once"}]` || change(doc) != nil ||
		!strings.Contains(text, "  attempts at once: 3 -> 1\n") || !strings.Contains(text, " not comparable\n") || !strings.Contains(text, "The times cannot be compared") {
		t.Errorf("3 and 1: %s\n%s", util.Compact(doc), text)
	}
	// the same two numbers on both sides, in other shares
	mixed := func(from string, counts ...int) string {
		dir := t.TempDir()
		for i, n := range counts {
			rd := filepath.Join(dir, "runs", fmt.Sprintf("a-r%d", i+1))
			copyTree(t, from, rd)
			if n == 0 {
				set(rd, nil) // an older ajx did not say
			} else {
				set(rd, n)
			}
		}
		return dir
	}
	if doc := compareJSON(t, 0, mixed(before, 3, 3, 1), mixed(before, 3, 1, 1)); doc["fair"] != false || change(doc) != nil {
		t.Errorf("3, 3, 1 and 3, 1, 1: %s", util.Compact(doc))
	}
	if doc := compareJSON(t, 0, mixed(before, 3, 3, 0), mixed(before, 1, 1, 1)); doc["fair"] != false || change(doc) != nil {
		t.Errorf("3, 3, not recorded and 1, 1, 1 differ whatever it was: %s", util.Compact(doc))
	}
	if doc := compareJSON(t, 0, mixed(before, 3, 0), mixed(before, 3, 1)); doc["fair"] != nil || !strings.Contains(util.Compact(doc["not_checked"]), "attempts at once") {
		t.Errorf("3, not recorded and 3, 1 may be alike: %s", util.Compact(doc))
	}
	set(after, 3)
	doc = compareJSON(t, 0, before, after)
	if doc["fair"] != nil || change(doc) == nil || !strings.Contains(util.Compact(doc["caveats"]), "Attempts ran at the same time on both sides") {
		t.Errorf("3 and 3: %s", util.Compact(doc))
	}
	// an older ajx did not say: not a difference, and not "the same"
	set(before, nil)
	doc = compareJSON(t, 0, before, after)
	if doc["fair"] != nil || !strings.Contains(util.Compact(doc["not_checked"]), "attempts at once") || !strings.Contains(util.Compact(doc["caveats"]), "It is not recorded how many") {
		t.Errorf("not recorded: %s", util.Compact(doc))
	}
}

// The model that was asked for counts where no attempt says which one ran (the transcript is on another
// machine), and nothing that is not known reads as fair.
func TestCompareCountsTheModelThatWasAskedFor(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	set := func(dir string, ran, asked any) {
		editJSON(t, filepath.Join(dir, "run.json"), func(doc util.M) {
			agent := util.MapOr(doc["agent"])
			agent["model_id"] = ran
			if delete(agent, "model_requested"); asked != "missing" {
				agent["model_requested"] = asked
			}
		})
	}
	for name, c := range map[string]struct {
		ranB, askedB, ranA, askedA any
		fair                       any
		differ                     string
	}{
		"others asked for":               {nil, "sonnet", nil, "opus", false, "model asked for"},
		"the same asked for":             {nil, "sonnet", nil, "sonnet", nil, ""},
		"one asked for the default":      {nil, nil, nil, "opus", false, "model asked for"},
		"both asked for the default":     {nil, nil, nil, nil, nil, ""},
		"defaults of an adapter":         {"codex default (unrecorded)", nil, "codex default (unrecorded)", nil, nil, ""},
		"one does not say":               {nil, "missing", nil, "opus", nil, ""},
		"other names, the same ran":      {"claude-x", "x", "claude-x", "claude-x", nil, ""},
		"the same asked for, others ran": {"claude-x", "x", "claude-y", "x", false, "model"},
		"one ran, one is not known":      {"claude-x", "x", nil, "x", false, "model"},
	} {
		set(before, c.ranB, c.askedB)
		set(after, c.ranA, c.askedA)
		doc := compareJSON(t, 0, before, after)
		var differ []string
		for _, d := range util.Maps(doc["differences"]) {
			differ = append(differ, util.S(d["what"]))
		}
		if doc["fair"] != c.fair || strings.Join(differ, "+") != c.differ {
			t.Errorf("%s: fair %v, differ %v, not checked %v", name, doc["fair"], differ, doc["not_checked"])
		}
		if unknown := (c.ranB == nil || c.askedB == nil) && c.ranA == nil || c.ranA == "codex default (unrecorded)"; unknown != util.Contains(util.Strings(doc["not_checked"]), "model") {
			t.Errorf("%s: not checked %v", name, doc["not_checked"])
		}
	}
	set(before, nil, "sonnet")
	set(after, nil, "opus")
	if _, text, _ := run(t, "compare", before, after); !strings.HasPrefix(text, "Not a fair compare: the sides differ in model asked for.\n  model asked for: sonnet -> opus\n") {
		t.Errorf("text:\n%s", text)
	}
	empty := t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if doc := compareJSON(t, 1, before, empty); doc["fair"] != nil {
		t.Errorf("a side without a run: fair %v", doc["fair"])
	}
}

// A check can call a script outside the trial folder, which ajx does not look at: such a pair is
// fair only as far as ajx looked, and the check is named. One without a command reads no such file.
func TestCompareNamesTheChecksItCannotSeeInto(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	const outside = "files outside the trial folder that a command of the trial reads"
	for _, c := range []struct{ kind, what, same string }{
		{"shell", outside + " (checks: right)", "checks as the trial file has them"},
		{"my-plugin", outside + " (checks: right)", "checks as the trial file has them"},
		{"file_exists", outside, "checks"},
		{"http", outside, "checks"},
	} {
		for _, dir := range []string{before, after} {
			editJSON(t, filepath.Join(dir, "verify.json"), func(doc util.M) {
				doc["checks"] = []any{util.M{"name": "right", "type": c.kind, "definition": util.M{"type": c.kind}, "passed": true}}
			})
		}
		list := util.Strings(compareJSON(t, 0, before, after)["not_compared"])
		_, text, _ := run(t, "compare", before, after)
		if list[len(list)-1] != c.what || !strings.Contains(text, ", "+c.what+".\n") || !strings.Contains(text, ", "+c.same+", ") {
			t.Errorf("%s: %v\n%s", c.kind, list, text)
		}
	}
}

// After a renewed key only the number of an agent's version is on record: that is neither the same version nor another one.
func TestCompareCannotTellAVersionThatIsKeptInPart(t *testing.T) {
	offline(t)
	_, before, after := exampleRuns(t)
	version := func(dir, text string) {
		editJSON(t, filepath.Join(dir, "run.json"), func(doc util.M) { util.MapOr(doc["agent"])["harness_version"] = text })
	}
	version(before, "2.1.400 (Claude Code)")
	version(after, "2.1.400 (the rest is not kept)")
	doc := compareJSON(t, 0, before, after)
	told := strings.Join(util.Strings(doc["warnings"]), "\n")
	if fair, there := doc["fair"]; !there || fair != nil || len(util.List(doc["differences"])) > 0 || !slices.Contains(util.Strings(doc["not_checked"]), "harness version") ||
		!strings.Contains(told, "ajx cannot tell whether the harness version was the same") || !strings.Contains(told, "Before: codex 2.1.400. After: codex 2.1.400.") {
		t.Errorf("fair %v, %v, %v\n%s", doc["fair"], doc["differences"], doc["not_checked"], told)
	}
	_, text, _ := run(t, "compare", before, after)
	if strings.Contains(text, "Not a fair compare") || strings.Contains(text, "Fair only") || !strings.Contains(text, "Not known, see below: harness version.") {
		t.Errorf("text:\n%s", text)
	}
	version(before, "2.1.400 for me-too") // of an older ajx, which hid nothing
	version(after, "2.1.400 for <redacted>")
	if _, text, _ := run(t, "compare", before, after); strings.Contains(text, "me-too") || !strings.Contains(text, "Not known, see below: harness version.") {
		t.Errorf("a value that is hidden on one side:\n%s", text)
	}
	version(after, "2.1.401 (the rest is not kept)")
	if doc := compareJSON(t, 0, before, after); doc["fair"] != false {
		t.Errorf("another number: fair %v", doc["fair"])
	}
}
