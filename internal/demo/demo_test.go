package demo

// Ports PublicReportViewTest from skills/ajx/tests/test_ajx.py and compares
// the generated example with the Python generator. No agent is involved.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	_ "github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/console"
	"github.com/royosherove/ajx/internal/render/paritytest"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/reportui"
	"github.com/royosherove/ajx/internal/util"
)

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The pages name what a person sees in plain words. Ids, anchors, file names
// and JSON keys keep their names.
func TestExamplePagesUsePlainWords(t *testing.T) {
	out, err := Generate(filepath.Join(t.TempDir(), "example"))
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(out, "runs", "baseline-codex-r1")
	pages := map[string]string{"report": read(t, filepath.Join(run, "report.html")),
		"journey": read(t, filepath.Join(run, "pretty-journey.html")), "index": read(t, filepath.Join(out, "index.html"))}
	plain := map[string][]string{
		"report": {"<dt>Task time</dt>", "From task start to task end", "<dt>Time across the linked events</dt>",
			"<h3>Times a person was needed</h3>", "<h3>What could be enforced and observed</h3>",
			"<h3>Skills, plugins, hooks and other sources</h3>", "Declared means the setting was asked for. Enforced means a control for it was reported.",
			"An estimated saving needs something measured to compare with, and a measurement after the change.",
			"Measured costs are facts. Estimated savings are guesses.", "Estimated savings are guesses, not measurements."},
		"journey": {"<h2>Every event, in order</h2>"},
		"index": {"<h2>What each run asked for</h2>", "<h2>Can these runs be compared?</h2>",
			"<dt>run times can be compared</dt><dd>yes</dd>", "<dt>Times a person was needed</dt>"},
	}
	hard := []string{"Task wall clock", "Execution window only", "Linked-event span", "Human gates", "<h3>Capability coverage</h3>",
		"Extension states", "Declared settings express intent", "modeled savings", "Modeled saving", "Not modeled", "stepped in", "Wall-clock", "Table of happenings", "Strength register",
		"Gate register", "Asks by configuration", "Comparability and provenance", "<dt>wall clock comparable</dt>"}
	for name, text := range pages {
		for _, want := range plain[name] {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		for _, old := range hard {
			if strings.Contains(text, old) {
				t.Errorf("%s still says %q", name, old)
			}
		}
	}
	for _, kept := range []string{`id="configuration"`, `id="measurements"`, `id="verification"`, `id="asks"`, `id="happenings"`} {
		if !strings.Contains(pages["report"]+pages["journey"]+pages["index"], kept) {
			t.Errorf("anchor %s is gone", kept)
		}
	}
}

func TestExampleGeneratesCompleteLinkedViewsWithoutAnAgent(t *testing.T) {
	out, err := Generate(filepath.Join(t.TempDir(), "example"))
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(out, "runs", "baseline-codex-r1")
	report := read(t, filepath.Join(run, "report.html"))
	journey := read(t, filepath.Join(run, "pretty-journey.html"))
	matrix := read(t, filepath.Join(out, "index.html"))
	if strings.Index(report, `id="asks"`) >= strings.Index(report, `id="verification"`) {
		t.Error("asks should precede verification")
	}
	for _, want := range []string{`id="ASK-001"`, `href="pretty-journey.html#E-003"`, "Fictional example."} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %s", want)
		}
	}
	for _, want := range []string{`id="E-003"`, `class="journey-steps"`, "Every event, in order"} {
		if !strings.Contains(journey, want) {
			t.Errorf("journey missing %s", want)
		}
	}
	for _, name := range reportui.LabelNames {
		if !strings.Contains(journey, reportui.Labels[name][0]+" "+name) {
			t.Errorf("legend missing %s", name)
		}
	}
	for _, row := range util.Maps(pyfmt.ReadMap(filepath.Join(out, "matrix.json"))["runs"]) {
		if !strings.Contains(matrix, util.S(row["run_id"])) {
			t.Errorf("matrix missing %s", row["run_id"])
		}
		register := util.Maps(row["ask_register"])
		if util.Int(row["asks"], -1) != len(register) {
			t.Errorf("%s asks %v", row["run_id"], row["asks"])
		}
		for _, ask := range register {
			if !strings.Contains(matrix, util.S(ask["title"])) {
				t.Errorf("matrix missing ask %s", ask["title"])
			}
		}
	}
	if regexp.MustCompile(`<(?:script|link)[^>]+(?:src|href)="https?://`).MatchString(report + journey + matrix) {
		t.Error("network reference")
	}
	again, err := Generate(out) // refresh only its own example
	if err != nil || again != out {
		t.Fatalf("refresh: %v %s", err, again)
	}
}

func TestExampleRefusesAnExistingUnrelatedDirectory(t *testing.T) {
	tmp := t.TempDir()
	keep := filepath.Join(tmp, "keep.txt")
	os.WriteFile(keep, []byte("existing work"), 0o644)
	_, err := Generate(tmp)
	if err == nil || pyfmt.TypeName(err) != "ValueError" ||
		err.Error() != "Choose an empty directory; the example generator will not overwrite existing work." {
		t.Fatalf("err %v", err)
	}
	if read(t, keep) != "existing work" {
		t.Fatal("existing work changed")
	}
}

// TestExampleParityWithPython generates the fictional example with the
// Python CLI and with Generate and compares every file. Text files must be
// identical (the example carries no timestamps or revisions); JSON files are
// compared with sorted keys (Go writes sorted keys) and exact number spelling.
func TestExampleParityWithPython(t *testing.T) {
	paritytest.Python(t)
	tmp := t.TempDir()
	py, goDir := filepath.Join(tmp, "py"), filepath.Join(tmp, "go")
	paritytest.Run(t, tmp, filepath.Join(paritytest.Root(), "skills", "ajx", "bin", "ajx"), "example", py)
	if _, err := Generate(goDir); err != nil {
		t.Fatal(err)
	}
	paritytest.CompareTrees(t, py, goDir)
}

// A finished console demo needs no person and no pause: Finish runs the
// simulated worker to the end even when AJX_DEMO_PACE asks for slow pauses.
func TestFinishRunsTheConsoleDemoToTheEndWithoutPauses(t *testing.T) {
	t.Setenv("AJX_DEMO_PACE", "1") // about half a minute of pauses if Finish kept them
	tf, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	out, err := Finish(context.Background(), tf)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > 15*time.Second {
		t.Errorf("Finish paused: %s", time.Since(began))
	}
	if os.Getenv("AJX_DEMO_PACE") != "1" {
		t.Errorf("Finish left AJX_DEMO_PACE=%q", os.Getenv("AJX_DEMO_PACE"))
	}
	run := filepath.Join(out, "runs", "demo-r1")
	if got := pyfmt.ReadMap(filepath.Join(run, "run.json"))["task_outcome_verified"]; got != "succeeded" {
		t.Errorf("task_outcome_verified = %v", got)
	}
	for _, name := range []string{"index.html", "runs/demo-r1/report.html", "runs/demo-r1/asks.md", "runs/demo-r1/journey.md"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("missing %s", name)
		}
	}
	snap, err := console.Since(tf, 0, false)
	if err != nil || !strings.HasPrefix(util.S(snap["headline"]), "1 of 1 attempts finished") {
		t.Errorf("since headline %v (%v)", snap["headline"], err)
	}
	// The attempt worked inside the demo folder, and left nothing there when it ended.
	root := filepath.Join(filepath.Dir(tf), ".ajx-workspaces")
	for name, p := range util.Map(pyfmt.ReadMap(filepath.Join(run, "state.json"))["paths"]) {
		if parent := filepath.Dir(util.S(p)); name == "workspace" && filepath.Base(parent) != ".ajx-workspaces" { // in a closed folder of its own
			p = parent
		}
		if resolved, _ := filepath.EvalSymlinks(root); filepath.Dir(util.S(p)) != resolved {
			t.Errorf("%s was at %v, outside %s", name, p, resolved)
		}
	}
	if left, err := os.ReadDir(root); err != nil || len(left) != 0 {
		t.Errorf("left in %s: %v (%v)", root, left, err)
	}
}

// A run that did not finish cleanly is an error, never "finished": a failed
// check, and a folder whose earlier attempt was cut off and is only resumed.
func TestFinishRefusesToCallAnUncleanRunFinished(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "cmp"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	demoAt := func() string {
		tf, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
		if err != nil {
			t.Fatal(err)
		}
		return tf
	}
	_, err := Finish(context.Background(), demoAt())
	if err == nil || !strings.Contains(err.Error(), "did not finish cleanly (demo-r1: verified failed)") {
		t.Errorf("failed check: err %v", err)
	}
	t.Setenv("PATH", os.Getenv("PATH")[len(bin)+1:])
	tf := demoAt()
	out, err := Finish(context.Background(), tf)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(out, "runs", "demo-r1", "state.json")
	doc := pyfmt.ReadMap(state)
	util.MapOr(util.MapOr(doc["stages"])["verify"])["status"] = "interrupted"
	pyfmt.WriteJSON(state, doc)
	_, err = Finish(context.Background(), tf)
	if err == nil || !strings.Contains(err.Error(), "did not finish cleanly (demo-r1: verify interrupted)") {
		t.Errorf("cut-off attempt: err %v", err)
	}
}
