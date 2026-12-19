package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

func TestInitTemplateListsAndWritesTheTemplates(t *testing.T) {
	offline(t)
	names := []string{"cli-quickstart", "sdk-first-call", "api-first-request"}
	_, help, _ := run(t, "init", "--help")
	for _, name := range names {
		if !strings.Contains(help, name) {
			t.Fatalf("init --help does not list %s: %s", name, help)
		}
	}
	for _, name := range names {
		dir := filepath.Join(t.TempDir(), "trial")
		code, out, stderr := run(t, "init", dir, "--product", "demo", "--template", name, "--json")
		doc := decode(t, out)
		if code != 0 || doc["template"] != name || strings.Join(util.Strings(doc["templates"]), ",") != strings.Join(names, ",") {
			t.Fatalf("%s: %d %s %s", name, code, out, stderr)
		}
		// Both blanks are named: the task's and the check's.
		missing := util.Strings(doc["missing"])
		if len(missing) != 2 || !strings.Contains(missing[0], "replace the <...> block in ") || !strings.Contains(missing[1], "stricter") {
			t.Fatalf("%s missing: %q", name, missing)
		}
		// ajx validate warns while the blanks are open.
		lines, _, err := Validate(filepath.Join(dir, "trial.toml"), nil)
		if err != nil || !strings.Contains(strings.Join(lines, "\n"), "placeholder text from ajx init") {
			t.Fatalf("%s: validate does not warn about the unfilled task: %v\n%s", name, err, strings.Join(lines, "\n"))
		}
	}
	// A template over an existing trial is refused; nothing changes.
	dir := filepath.Join(t.TempDir(), "trial")
	run(t, "init", dir, "--product", "demo", "--json")
	code, out, _ := run(t, "init", dir, "--product", "demo", "--template", "api-first-request", "--json")
	if doc := decode(t, out); code != 2 || doc["ok"] != false || !strings.Contains(util.S(util.Get(doc, "error", "message")), "--force") {
		t.Fatalf("kept trial: %d %s", code, out)
	}
	// Without --template the document still lists them, and names none.
	_, out, _ = run(t, "init", filepath.Join(t.TempDir(), "trial"), "--product", "demo", "--json")
	if doc := decode(t, out); doc["template"] != nil || len(util.List(doc["templates"])) != 3 {
		t.Fatalf("plain init: %s", out)
	}
	// Text output names the blanks too.
	_, out, _ = run(t, "init", filepath.Join(t.TempDir(), "trial"), "--product", "demo", "--template", "cli-quickstart", "--no-input")
	if !strings.Contains(out, "Next: replace the <...> block in ") || !strings.Contains(out, "stricter") {
		t.Fatalf("text: %s", out)
	}
}

func TestInitTemplateErrorsAreTyped(t *testing.T) {
	offline(t)
	taskFile := filepath.Join(t.TempDir(), "task.md")
	if err := os.WriteFile(taskFile, []byte("Do it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, stderr := run(t, "init", filepath.Join(t.TempDir(), "trial"), "--product", "demo", "--template", "cli-quickstart", "--task-file", taskFile)
	if !strings.Contains(stderr, "--template writes the task") {
		t.Fatalf("--task-file with a template: %s", stderr)
	}
	for _, flags := range [][]string{
		{"--template", "nope"}, {"--template", ""}, {"--template", "CLI-Quickstart"},
		{"--template", "cli-quickstart", "--task", "do it"},
		{"--template", "cli-quickstart", "--task-file", taskFile},
		{"--template", "nope", "--task", "do it"},
		{"--template", "cli-quickstart", "--wizard"},
	} {
		dir := filepath.Join(t.TempDir(), "trial")
		code, out, stderr := run(t, append([]string{"init", dir, "--product", "demo", "--json"}, flags...)...)
		doc := decode(t, out)
		if code != 2 || doc["ok"] != false || util.Get(doc, "error", "type") != "usage" {
			t.Fatalf("%v: %d %s %s", flags, code, out, stderr)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%v wrote files", flags)
		}
	}
	_, out, _ := run(t, "init", filepath.Join(t.TempDir(), "trial"), "--product", "demo", "--json", "--template", "nope", "--task", "do it")
	message := util.S(util.Get(decode(t, out), "error", "message"))
	if !strings.HasPrefix(message, "--template must be one of ") {
		t.Fatalf("the error does not name the flag: %s", message)
	}
	for _, name := range []string{"cli-quickstart", "sdk-first-call", "api-first-request"} {
		if !strings.Contains(message, name) {
			t.Fatalf("the error does not list %s: %s", name, message)
		}
	}
}

// In a terminal the wizard is not started for a template, and asking for both says why.
func TestInitTemplateInATerminal(t *testing.T) {
	offline(t)
	old := interactive
	t.Cleanup(func() { interactive = old })
	interactive = func() bool { return true }
	for flags, want := range map[string]string{
		"--template cli-quickstart --wizard": "--template is not asked in the wizard",
		"--template nope --wizard":           "--template must be one of ",
	} {
		dir := filepath.Join(t.TempDir(), "trial")
		code, _, stderr := run(t, append([]string{"init", dir, "--product", "demo"}, strings.Fields(flags)...)...)
		if code != 2 || !strings.Contains(stderr, want) {
			t.Fatalf("%s: %d %s", flags, code, stderr)
		}
	}
	// With the flags complete it writes the template without asking anything.
	dir := filepath.Join(t.TempDir(), "trial")
	code, out, stderr := run(t, "init", dir, "--product", "demo", "--template", "sdk-first-call")
	if code != 0 || !strings.Contains(out, "Next: replace the <...> block in ") {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	// The person at the terminal gets the browser hand-off, not the text meant for an agent.
	if !strings.Contains(out, "in the browser with ajx console '") || strings.Contains(out, "--no-open") {
		t.Fatalf("terminal text with a template: %s", out)
	}
	// Without --product there is nothing to ask in a form: a usage error names the flag.
	code, _, stderr = run(t, "init", filepath.Join(t.TempDir(), "trial"), "--template", "sdk-first-call")
	if code != 2 || !strings.Contains(stderr, "--product") {
		t.Fatalf("missing product: %d %s", code, stderr)
	}
}
