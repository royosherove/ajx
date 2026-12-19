package wizard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// Words a task prompt, a check name or a check command must never hold
// (SKILL.md, "Rules that keep the trial honest").
var dishonest = regexp.MustCompile(`(?i)ajx|evaluat|benchmark|\btrial\b|\bharness\b|workaround|expected problem|known (issue|problem|bug)|you will (fail|struggle)`)

func TestTemplatesAreTheThreeNamedShapes(t *testing.T) {
	if got := strings.Join(TemplateNames(), ","); got != "cli-quickstart,sdk-first-call,api-first-request" {
		t.Fatalf("templates: %s", got)
	}
}

func TestEveryTemplateWritesANeutralTaskShapeAndARealCheck(t *testing.T) {
	for _, tpl := range Templates() {
		dir := filepath.Join(t.TempDir(), "trial")
		r, err := Write(Options{Dir: dir, Product: "demo", Template: tpl.Name})
		if err != nil || !r.Valid {
			t.Fatalf("%s: %v %+v", tpl.Name, err, r)
		}
		prompt, _ := os.ReadFile(r.PromptFile)
		trial, _ := os.ReadFile(r.TrialFile)
		text := string(prompt)
		// The shape: the product, the template's own sentences with <...> blanks,
		// then the scaffold's placeholder block (ajx validate warns while it is there).
		own := strings.ReplaceAll(tpl.Prompt, "{product}", "demo")
		if !strings.HasPrefix(text, "I want to try demo.\n\n"+own+"\n\n<Describe the real outcome you want") {
			t.Fatalf("%s prompt:\n%s", tpl.Name, text)
		}
		if !strings.Contains(own, "<") || !strings.Contains(own, ">") || !HasPlaceholder(text) || r.TaskSet {
			t.Fatalf("%s: blanks are not marked (TaskSet %v):\n%s", tpl.Name, r.TaskSet, text)
		}
		if found := dishonest.FindString(own + " " + tpl.CheckName + " " + tpl.Check); found != "" {
			t.Fatalf("%s names %q", tpl.Name, found)
		}
		sp, err := spec.Load(r.TrialFile, spec.LoadOpts{SkipReadiness: true})
		if err != nil {
			t.Fatal(err)
		}
		checks := util.Maps(sp["verify"])
		if len(checks) != 1 || r.VerifyChecks != 1 {
			t.Fatalf("%s: %d checks", tpl.Name, len(checks))
		}
		run := util.S(checks[0]["run"])
		if checks[0]["type"] != "shell" || run != tpl.Check || TrivialCheck(run) || strings.TrimSpace(run) == "true" {
			t.Fatalf("%s: not a real outcome check: %v", tpl.Name, checks[0])
		}
		// The check reads a file the task shape tells the worker to write.
		file := strings.Fields(run)[len(strings.Fields(run))-1]
		if !strings.Contains(own, file) {
			t.Fatalf("%s: the check reads %s, which the task never names", tpl.Name, file)
		}
		if !r.CheckBlank || !strings.Contains(string(trial), CheckBlank+"\n[[verify]]\n") {
			t.Fatalf("%s: the check's blank is not marked:\n%s", tpl.Name, trial)
		}
	}
}

func TestTemplateRulesForOtherInputs(t *testing.T) {
	// An unknown name and a template together with an explicit task are refused.
	for name, o := range map[string]Options{
		"unknown":   {Product: "demo", Template: "nope"},
		"with task": {Product: "demo", Template: "cli-quickstart", Task: "do it", TaskVerbatim: true},
	} {
		o.Dir = filepath.Join(t.TempDir(), "trial")
		if _, err := Write(o); err == nil {
			t.Fatalf("%s accepted", name)
		}
		if _, err := os.Stat(o.Dir); !os.IsNotExist(err) {
			t.Fatalf("%s wrote files", name)
		}
	}
	// An explicit --check replaces the template's check, and nothing is left to mark.
	r, err := Write(Options{Dir: filepath.Join(t.TempDir(), "trial"), Product: "demo", Template: "sdk-first-call",
		Checks: []string{"file:out/*.json"}})
	if err != nil || !r.Valid || r.VerifyChecks != 1 || r.CheckBlank {
		t.Fatalf("explicit check: %v %+v", err, r)
	}
	// No template: the scaffold is unchanged and still counts as unfilled.
	r, err = Write(Options{Dir: filepath.Join(t.TempDir(), "trial"), Product: "demo"})
	if err != nil || r.TaskSet || r.CheckBlank || r.VerifyChecks != 0 {
		t.Fatalf("plain scaffold: %v %+v", err, r)
	}
}

// Once the person filled the blanks and removed the marks, nothing is reported as open.
func TestFilledTemplateIsComplete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	r, err := Write(Options{Dir: dir, Product: "demo", Template: "cli-quickstart"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.PromptFile, []byte("I want to try demo.\n\nInstall demo and list my orders. Save the list to result.txt.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trial, _ := os.ReadFile(r.TrialFile)
	if err := os.WriteFile(r.TrialFile, []byte(strings.Replace(string(trial), CheckBlank+"\n", "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err = Write(Options{Dir: dir, Product: "demo"}) // files are kept
	if err != nil || !r.TaskSet || r.CheckBlank || len(r.Kept) != 2 {
		t.Fatalf("filled template: %v %+v", err, r)
	}
}
