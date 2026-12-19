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

// Words a task prompt or a check name must never hold (SKILL.md, "Rules that
// keep the trial honest"): evaluation, observation, expected trouble, a way round it.
var dishonest = regexp.MustCompile(`(?i)ajx|evaluat|benchmark|observ|friction|difficult|confus|struggl|workaround|` +
	`new users?|measur|expect|\b(trial|harness|errors?|hard|known|study|tests?|tested|testing|fails?|failed|failure|problems?|issues?|bugs?|instead|report)\b`)

// The shipped shapes, word for word: a change to what the worker reads, or to
// what counts as success, has to be made here too.
var shipped = map[string][3]string{
	"cli-quickstart": {
		"Install {product} and get a first result from it. Save what it prints to result.txt in this folder.",
		"test -s result.txt", "result.txt exists and is not empty"},
	"sdk-first-call": {
		"Write a short program that makes a first call with {product}. Run it and save what the call returns to\n" +
			"result.txt in this folder.",
		"test -s result.txt", "result.txt exists and is not empty"},
	"api-first-request": {
		"Make a first request to {product} and save the response body to response.json in this folder.",
		"test -s response.json", "response.json exists and is not empty"},
}

func TestTemplatesAreExactlyTheShippedShapes(t *testing.T) {
	check := regexp.MustCompile(`^test -s [a-z]+\.[a-z]+$`)
	for _, tpl := range Templates() {
		want, ok := shipped[tpl.Name]
		if !ok || [3]string{tpl.Prompt, tpl.Check, tpl.CheckName} != want {
			t.Fatalf("%s changed: %+v", tpl.Name, tpl)
		}
		if found := dishonest.FindString(tpl.Prompt + " " + tpl.CheckName); found != "" {
			t.Fatalf("%s names %q", tpl.Name, found)
		}
		// A check that reads the file the task asks for, and nothing that always passes.
		if !check.MatchString(tpl.Check) || !strings.Contains(tpl.Prompt, strings.TrimPrefix(tpl.Check, "test -s ")) {
			t.Fatalf("%s: check %q does not test the file the task asks for", tpl.Name, tpl.Check)
		}
		// No blank inside the sentences: the placeholder block is the one blank, and validate sees it.
		if strings.ContainsAny(tpl.Prompt, "<>") {
			t.Fatalf("%s holds a blank that ajx validate cannot see: %s", tpl.Name, tpl.Prompt)
		}
	}
	if len(Templates()) != len(shipped) {
		t.Fatalf("templates: %v", TemplateNames())
	}
}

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
		// The shape: the product, the template's own sentences, then the scaffold's
		// placeholder block as the one blank (ajx validate warns while it is there).
		own := strings.ReplaceAll(tpl.Prompt, "{product}", "demo")
		if !strings.HasPrefix(text, "I want to try demo.\n\n"+own+"\n\n<Describe the real outcome you want") {
			t.Fatalf("%s prompt:\n%s", tpl.Name, text)
		}
		if !HasPlaceholder(text) || r.TaskSet {
			t.Fatalf("%s: the blank is not marked (TaskSet %v):\n%s", tpl.Name, r.TaskSet, text)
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
		// The name says exactly what the check proves, no more.
		if checks[0]["name"] != tpl.CheckName || checks[0]["scope"] != nil {
			t.Fatalf("%s: check %v", tpl.Name, checks[0])
		}
		if !r.CheckBlank || !strings.Contains(string(trial), "[[verify]]\n"+CheckBlank+"\nname = ") {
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
	// A template never mixes with files that are kept: its check would test a file the kept prompt never asks for.
	for _, kept := range []string{"task-prompt.md", "trial.toml"} {
		dir := filepath.Join(t.TempDir(), "trial")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, kept), []byte("Deploy the sample app.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Write(Options{Dir: dir, Product: "demo", Template: "api-first-request"}); err == nil {
			t.Fatalf("template written beside a kept %s", kept)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("kept %s: something was written", kept)
		}
		if r, err := Write(Options{Dir: dir, Product: "demo", Template: "api-first-request", Force: true}); err != nil || !r.Valid {
			t.Fatalf("--force with a template: %v", err)
		}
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
	// The mark is found however the file is saved: CRLF, indented, trailing space.
	for _, mark := range []string{CheckBlank + "\r\n", "  " + CheckBlank + " \n"} {
		if err := os.WriteFile(r.TrialFile, []byte(strings.Replace(string(trial), CheckBlank+"\n", mark, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if r, err = Write(Options{Dir: dir, Product: "demo"}); err != nil || !r.CheckBlank {
			t.Fatalf("mark %q not found: %v %+v", mark, err, r)
		}
	}
	if err := os.WriteFile(r.TrialFile, []byte(strings.Replace(string(trial), CheckBlank+"\n", "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err = Write(Options{Dir: dir, Product: "demo"}) // files are kept
	if err != nil || !r.TaskSet || r.CheckBlank || len(r.Kept) != 2 {
		t.Fatalf("filled template: %v %+v", err, r)
	}
}
