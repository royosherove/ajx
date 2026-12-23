package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/util"
)

// threeRunDemo is a finished simulated trial with three attempts.
func threeRunDemo(t *testing.T) string {
	t.Helper()
	tf, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(tf)
	text := strings.Replace(string(body), "[trial]\n", "[trial]\nrepetitions = 3\n", 1)
	if err := os.WriteFile(tf, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errText := run(t, "run", tf); code != 0 {
		t.Fatalf("run: %d %s %s", code, out, errText)
	}
	return tf
}

// `ajx results --json` is what step "4. Deliver" needs, small enough to read whole.
func TestResultsGivesASmallDeliveryDocument(t *testing.T) {
	offline(t)
	tf := threeRunDemo(t)
	stamp := func() string { // every saved file's name, size and time: results must write nothing
		var b strings.Builder
		filepath.Walk(filepath.Dir(tf), func(p string, info os.FileInfo, err error) error {
			if err == nil {
				b.WriteString(p + " " + info.ModTime().String() + " " + util.Str(info.Size()) + "\n")
			}
			return nil
		})
		return b.String()
	}
	before := stamp()
	code, out, errText := run(t, "results", tf, "--json")
	if code != 0 || errText != "" {
		t.Fatalf("results: %d %s", code, errText)
	}
	if stamp() != before {
		t.Error("results changed saved files")
	}
	doc := decode(t, out)
	outDir := util.S(doc["output_dir"])
	if size := len(out) - len(outDir); size > 4200 { // the folder's own name is not ours to bound
		t.Errorf("document is %d bytes for three runs, want about 4 KB", size)
	}
	if doc["summary"] != "3 of 3 runs finished; 3 verified; 3 reports ready." {
		t.Errorf("summary: %v", doc["summary"])
	}
	if doc["command"] != "results" || doc["ok"] != true || doc["index"] != "index.html" || !isFile(filepath.Join(outDir, "index.html")) {
		t.Fatalf("header: %v", doc)
	}
	if got := strings.Join(util.Strings(doc["run_files"]), " "); got != "report.html pretty-journey.html asks.md journey.md run.json" {
		t.Errorf("run_files: %s", got)
	}
	runs := util.Maps(doc["runs"])
	if len(runs) != 3 {
		t.Fatalf("runs: %d", len(runs))
	}
	for i, r := range runs {
		if r["run_id"] != "demo-r"+util.Str(i+1) || r["verified"] != "succeeded" || r["cleanup"] != "ok" ||
			r["cleanup_confirmed"] != true || r["review_status"] != "ready" || r["state"] != "finished" || r["problems"] != nil || util.Int(r["asks_total"], -1) != 3 {
			t.Errorf("run %d: %v", i, r)
		}
		if r["missing_files"] != nil {
			t.Errorf("run %d misses %v", i, r["missing_files"])
		}
		for _, name := range util.Strings(doc["run_files"]) {
			if !isFile(filepath.Join(outDir, "runs", util.S(r["run_id"]), name)) {
				t.Errorf("run %d: run_files names a missing file %s", i, name)
			}
		}
		asks := util.Maps(r["asks"])
		if len(asks) != 3 {
			t.Fatalf("run %d asks: %v", i, r["asks"])
		}
		first := asks[0]
		if first["id"] != "ASK-001" || first["title"] != "List the valid columns when --columns is missing" ||
			first["status"] != "observed_friction" || strings.Join(util.Strings(first["evidence"]), ",") != "E-003,E-004,E-005" ||
			!strings.HasPrefix(util.S(first["recheck"]), "Run 'orders-cli convert orders.json --to csv'") {
			t.Errorf("first ask: %v", first)
		}
	}
	code, text, _ := run(t, "results", tf)
	if code != 0 || !strings.Contains(text, "demo-r2") || !strings.Contains(text, "ASK-001  List the valid columns") ||
		!strings.Contains(text, filepath.Join(outDir, "index.html")) || len(strings.Split(text, "\n")) > 25 {
		t.Errorf("table:\n%s", text)
	}
}

func TestResultsBeforeAnyRunAndOnBadInput(t *testing.T) {
	offline(t)
	tf, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
	if err != nil {
		t.Fatal(err)
	}
	code, text, _ := run(t, "results", tf)
	if code != 0 || !strings.HasPrefix(text, "No runs yet") {
		t.Errorf("no runs, text: %d %q", code, text)
	}
	code, out, _ := run(t, "results", filepath.Dir(tf), "--json")
	doc := decode(t, out)
	if code != 0 || len(util.List(doc["runs"])) != 0 || !strings.HasPrefix(util.S(doc["summary"]), "No runs yet") {
		t.Errorf("no runs, JSON: %d %s", code, out)
	}
	code, out, errText := run(t, "results", filepath.Join(t.TempDir(), "missing"), "--json")
	doc = decode(t, out)
	if code != 2 || doc["ok"] != false || doc["command"] != "results" || util.Get(doc, "error", "type") != "trial_file_error" ||
		!strings.HasPrefix(errText, "trial file error: ") {
		t.Errorf("missing input: %d %s %s", code, out, errText)
	}
}

// A run that is not finished or whose report is incomplete says so; long asks are cut, never dropped silently.
func TestResultsTellsTheTruthAboutUnfinishedAndLongRuns(t *testing.T) {
	offline(t)
	tf := threeRunDemo(t)
	out := filepath.Join(filepath.Dir(tf), "ajx-reports", "orders-cli", "console-demo")
	r1, r2 := filepath.Join(out, "runs", "demo-r1"), filepath.Join(out, "runs", "demo-r2")
	asks := util.ReadMap(filepath.Join(r1, "asks.json"))
	list := util.Maps(asks["asks"])
	list[0]["title"], list[0]["verification"] = strings.Repeat("long title ", 40), strings.Repeat("é", 900)
	var many []any
	for i := 0; i < 8; i++ {
		many = append(many, list[i%len(list)])
	}
	asks["asks"] = many
	if err := util.WriteJSON(filepath.Join(r1, "asks.json"), asks); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"run.json", "asks.json", "report.html"} {
		os.Remove(filepath.Join(r2, name))
	}
	code, text, _ := run(t, "results", tf, "--json")
	doc := decode(t, text)
	runs := util.Maps(doc["runs"])
	if code != 0 || len(text) > 5120 || len(runs) != 3 {
		t.Fatalf("results: %d, %d bytes", code, len(text))
	}
	if util.Int(runs[0]["asks_total"], -1) != 8 || len(util.Maps(runs[0]["asks"])) != 3 {
		t.Errorf("long run: total %v, shown %d", runs[0]["asks_total"], len(util.Maps(runs[0]["asks"])))
	}
	first := util.Maps(runs[0]["asks"])[0]
	if title := util.S(first["title"]); len(title) > 120 || !strings.HasSuffix(title, "...") {
		t.Errorf("title not cut: %q", title)
	}
	if recheck := util.S(first["recheck"]); !strings.HasSuffix(recheck, "...") || strings.ContainsRune(recheck, '�') {
		t.Errorf("recheck not cut cleanly: %q", recheck)
	}
	if runs[1]["review_status"] != nil || runs[1]["asks_total"] != nil ||
		strings.Join(util.Strings(runs[1]["missing_files"]), " ") != "report.html run.json" || runs[0]["missing_files"] != nil ||
		!strings.Contains(strings.Join(util.Strings(runs[1]["problems"]), "; "), "asks.json is missing or unreadable") {
		t.Errorf("unfinished run: %v", runs[1])
	}
	if doc["summary"] != "3 of 3 runs finished; 3 verified; 2 reports ready; 1 needs attention." {
		t.Errorf("summary: %v", doc["summary"])
	}
}

// A reporter that failed leaves an empty register: that is not 0 asks.
func TestResultsDoesNotCountAnUnreadRunAsZeroAsks(t *testing.T) {
	offline(t)
	tf := threeRunDemo(t)
	file := filepath.Join(filepath.Dir(tf), "ajx-reports", "orders-cli", "console-demo", "runs", "demo-r2", "asks.json")
	if err := util.WriteJSON(file, util.M{"asks": []any{}, "extraction_status": "failed: reporter returned no valid register"}); err != nil {
		t.Fatal(err)
	}
	_, text, _ := run(t, "results", tf, "--json")
	r := util.Maps(decode(t, text)["runs"])[1]
	if r["asks_total"] != nil || !strings.Contains(strings.Join(util.Strings(r["problems"]), "; "), "no register of asks: failed: reporter returned") {
		t.Errorf("unread run: %v", r)
	}
}

// What `ajx status` shows as trouble must not read as a clean result here.
func TestResultsNamesRunningFailedAndUncleanRuns(t *testing.T) {
	offline(t)
	tf := threeRunDemo(t)
	out := filepath.Join(filepath.Dir(tf), "ajx-reports", "orders-cli", "console-demo")
	edit := func(run, file string, change func(util.M)) {
		path := filepath.Join(out, "runs", run, file)
		doc := util.ReadMap(path)
		change(doc)
		if err := util.WriteJSON(path, doc); err != nil {
			t.Fatal(err)
		}
	}
	edit("demo-r1", "state.json", func(d util.M) {
		util.MapOr(d["stages"])["extract"] = util.M{"status": "error", "error": "reporter crashed\x1b[31m\nbadly"}
	})
	edit("demo-r2", "state.json", func(d util.M) {
		stages := util.MapOr(d["stages"])
		for _, name := range []string{"verify", "teardown", "normalize", "narrate", "release", "extract", "measure", "render", "archive"} {
			delete(stages, name)
		}
		stages["execute"] = util.M{"status": "running"}
	})
	atWork(t, out)
	edit("demo-r3", "verify.json", func(d util.M) { d["outcome"], d["checks_with_auth_errors"] = "failed", []any{"out.csv check"} })
	edit("demo-r3", "state.json", func(d util.M) { d["teardown"] = util.M{"status": "auth_errors"} })
	edit("demo-r3", "asks.json", func(d util.M) {
		a := util.Maps(d["asks"])[0]
		a["title"], a["id"], a["evidence_status"] = "bad \x1b[31mtitle\nsecond line", strings.Repeat("I", 500), 7
		refs := []any{}
		for i := 0; i < 2000; i++ {
			refs = append(refs, "E-"+util.Str(i))
		}
		a["event_refs"] = refs
	})
	code, text, _ := run(t, "results", tf, "--json")
	doc := decode(t, text)
	runs := util.Maps(doc["runs"])
	if code != 1 || doc["ok"] != false || util.Int(doc["exit_code"], 0) != 1 || len(runs) != 3 || len(text) > 6000 {
		t.Fatalf("exit %d, %d bytes\n%s", code, len(text), text)
	}
	problems := func(i int) string { return strings.Join(util.Strings(runs[i]["problems"]), "; ") }
	if runs[0]["state"] != "error" || !strings.Contains(problems(0), "extract error: reporter crashed") {
		t.Errorf("errored run: %v", runs[0])
	}
	if runs[1]["state"] != "running" || !strings.Contains(problems(1), "execute is still running") {
		t.Errorf("running run: %v", runs[1])
	}
	if runs[2]["verified"] != "failed" || runs[2]["cleanup"] != "auth_errors" || runs[2]["cleanup_confirmed"] != false ||
		!strings.Contains(problems(2), "cleanup is not confirmed") || !strings.Contains(problems(2), "credential errors in checks: out.csv check") {
		t.Errorf("unclean run: %v", runs[2])
	}
	first := util.Maps(runs[2]["asks"])[0]
	if len(util.S(first["id"])) > 40 || first["status"] != "7" || len(util.Strings(first["evidence"])) != 9 ||
		util.Strings(first["evidence"])[8] != "and 1992 more" || strings.ContainsAny(util.S(first["title"]), "\x1b\n") {
		t.Errorf("odd ask: %v", first)
	}
	if doc["summary"] != "1 of 3 runs finished; 2 verified; 3 reports ready; 3 need attention." {
		t.Errorf("summary: %v", doc["summary"])
	}
	code, table, _ := run(t, "results", tf)
	for _, want := range []string{"  ! extract error: reporter crashed", "  ! execute is still running", "  ! cleanup is not confirmed",
		"  ! credential errors in checks: out.csv check", "demo-r2                  running "} {
		if !strings.Contains(table, want) {
			t.Errorf("table lacks %q:\n%s", want, table)
		}
	}
	if code != 1 || strings.ContainsRune(table, '\x1b') {
		t.Errorf("table: exit %d, raw escape %v", code, strings.ContainsRune(table, '\x1b'))
	}
}

// Saved files are data from elsewhere: nothing in them may reach the terminal
// raw, grow the document without limit, or print as Go's own formatting.
func TestResultsBoundsAndCleansEverySavedValue(t *testing.T) {
	offline(t)
	tf := threeRunDemo(t)
	out := filepath.Join(filepath.Dir(tf), "ajx-reports", "orders-cli", "console-demo")
	edit := func(run, file string, change func(util.M)) {
		path := filepath.Join(out, "runs", run, file)
		doc := util.ReadMap(path)
		change(doc)
		if err := util.WriteJSON(path, doc); err != nil {
			t.Fatal(err)
		}
	}
	hostile := "x\x1b[31mRED\a\nNEWLINE\r" + strings.Repeat("y", 3000)
	edit("demo-r1", "verify.json", func(d util.M) {
		d["outcome"] = hostile
		names := []any{}
		for i := 0; i < 500; i++ {
			names = append(names, strings.Repeat("n", 2000))
		}
		d["checks_with_auth_errors"] = names
	})
	edit("demo-r1", "state.json", func(d util.M) { d["teardown"] = util.M{"status": hostile} })
	edit("demo-r1", "run.json", func(d util.M) { d["review_status"] = util.M{"a": strings.Repeat("z", 3000)} })
	edit("demo-r1", "asks.json", func(d util.M) {
		a := util.Maps(d["asks"])[0]
		a["id"], a["title"], a["verification"], a["event_refs"] = util.M{"q": 1}, []any{1, nil}, util.M{"x": nil}, []any{util.M{"a": 1}, nil, "E-001"}
	})
	os.Remove(filepath.Join(out, "runs", "demo-r2", "report.html"))
	edit("demo-r3", "state.json", func(d util.M) { d["teardown"] = util.M{"status": "failed"} })
	edit("demo-r3", "verify.json", func(d util.M) { d["outcome"] = "ok\u202e\u200bdone" })
	os.WriteFile(filepath.Join(out, "runs", "demo-r3", "run.json"), []byte("{"), 0o644)
	evil := filepath.Join(out, "runs", "zz\x1b[2J\nforged")
	if err := os.Rename(filepath.Join(out, "runs", "demo-r3"), evil); err != nil {
		t.Fatal(err)
	}
	code, text, _ := run(t, "results", tf, "--json")
	doc := decode(t, text)
	runs := util.Maps(doc["runs"])
	if code != 1 || len(runs) != 3 || len(text) > 9000 {
		t.Fatalf("exit %d, %d bytes", code, len(text))
	}
	for _, leak := range []string{"map[", "<nil>", "%!", "yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy"} {
		if strings.Contains(text, leak) {
			t.Errorf("document contains %q", leak)
		}
	}
	problems := func(i int) string { return strings.Join(util.Strings(runs[i]["problems"]), "; ") }
	if len(util.List(runs[0]["checks_with_auth_errors"])) != 9 || runs[0]["review_status"] != "(not text)" {
		t.Errorf("hostile run: %v", runs[0])
	}
	first := util.Maps(runs[0]["asks"])[0]
	if first["id"] != "(not text)" || first["title"] != "(not text)" || strings.Join(util.Strings(first["evidence"]), ",") != "(not text),E-001" {
		t.Errorf("wrong-typed ask: %v", first)
	}
	if !strings.Contains(problems(1), "report files are missing: report.html") {
		t.Errorf("missing report: %v", runs[1])
	}
	if !strings.Contains(problems(2), "run.json is missing or unreadable") || strings.ContainsAny(util.S(runs[2]["run_id"]), "\x1b\n") {
		t.Errorf("unreadable run.json: %v", runs[2])
	}
	if runs[2]["verified"] != "ok done" {
		t.Errorf("format characters kept: %q", runs[2]["verified"])
	}
	_, table, _ := run(t, "results", tf)
	if !strings.Contains(table, "cleanup not confirmed: zz [2J forged: ") || strings.Count(table, "report.html") != 1 {
		t.Errorf("cleanup line or missing-file line:\n%q", table)
	}
	if strings.ContainsAny(table, "\x1b\a\r\u202e") || len(strings.Split(table, "\n")) > 40 {
		t.Errorf("table has raw control characters or forged rows:\n%q", table)
	}
	for _, line := range strings.Split(table, "\n") {
		if len(line) > 400 {
			t.Errorf("table line of %d bytes", len(line))
		}
	}
}

// A run id is the name of its folder: it must stay whole, or repetitions of a long cell id look the same.
func TestResultsKeepsLongRunIDsWhole(t *testing.T) {
	offline(t)
	tf, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
	if err != nil {
		t.Fatal(err)
	}
	const cell = "claude-code-sonnet-with-mcp-and-skills-baseline"
	body, _ := os.ReadFile(tf)
	text := strings.Replace(string(body), "[trial]\n", "[trial]\nrepetitions = 2\n", 1)
	text = strings.Replace(text, "[[cells]]\nid = \"demo\"", "[[cells]]\nid = \""+cell+"\"", 1)
	os.WriteFile(tf, []byte(text), 0o644)
	if code, out, errText := run(t, "run", tf); code != 0 {
		t.Fatalf("run: %d %s %s", code, out, errText)
	}
	_, out, _ := run(t, "results", tf, "--json")
	runs := util.Maps(decode(t, out)["runs"])
	if len(runs) != 2 || runs[0]["run_id"] != cell+"-r1" || runs[1]["run_id"] != cell+"-r2" {
		t.Errorf("run ids: %v %v", runs[0]["run_id"], runs[1]["run_id"])
	}
	_, table, _ := run(t, "results", tf)
	if !strings.Contains(table, cell+"-r1 ") || !strings.Contains(table, cell+"-r2 ") {
		t.Errorf("table:\n%s", table)
	}
}
