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
	text := strings.Replace(string(body), `workspace_root = "/tmp"`, "workspace_root = \""+t.TempDir()+"\"\nrepetitions = 3", 1)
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
	if len(out) > 4300 {
		t.Errorf("document is %d bytes for three runs, want about 4 KB", len(out))
	}
	doc := decode(t, out)
	outDir := util.S(doc["output_dir"])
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
			r["cleanup_confirmed"] != true || r["review_status"] != "ready" || util.Int(r["asks_total"], -1) != 3 {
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
	if title := util.S(first["title"]); len(title) > 130 || !strings.HasSuffix(title, "...") {
		t.Errorf("title not cut: %q", title)
	}
	if recheck := util.S(first["recheck"]); !strings.HasSuffix(recheck, "...") || strings.ContainsRune(recheck, '�') {
		t.Errorf("recheck not cut cleanly: %q", recheck)
	}
	if runs[1]["review_status"] != nil || util.Int(runs[1]["asks_total"], -1) != 0 ||
		strings.Join(util.Strings(runs[1]["missing_files"]), " ") != "report.html run.json" || runs[0]["missing_files"] != nil {
		t.Errorf("unfinished run: %v", runs[1])
	}
}
