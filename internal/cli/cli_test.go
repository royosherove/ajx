package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/testenv"
	"github.com/royosherove/ajx/internal/util"

	_ "github.com/royosherove/ajx/internal/builtin"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// offline isolates HOME and shadows aws so no test reaches a real account.
func offline(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "aws"), []byte("#!/bin/sh\necho 'ajx tests: real aws blocked' >&2\nexit 97\n"), 0o755)
	if err := testenv.FakeVersions(bin); err != nil { // doctor asks each installed agent for its version
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("COLUMNS", "80")
	t.Setenv("CI", "1")
	t.Setenv("AJX_DEMO_PACE", "0")
	t.Setenv("GITHUB_STEP_SUMMARY", "") // ajx ci appends to it: never the real job page
	for _, v := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		t.Setenv(v, "")
	}
	return home
}

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	oldOut, oldErr := Stdout, Stderr
	Stdout, Stderr = &out, &errb
	defer func() { Stdout, Stderr = oldOut, oldErr }()
	code := Main(args)
	return code, out.String(), errb.String()
}

func decode(t *testing.T, s string) util.M {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

func TestUsageErrorsMatchArgparse(t *testing.T) {
	offline(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"status", "x", "--tail", "abc"}, "ajx status: error: argument --tail: invalid int value: 'abc'\n"},
		{[]string{"console", "again", "t", "--quote", "q", "--plan", "p"},
			"ajx console again: error: one of the arguments --same-folder --fresh-folder is required\n"},
		{[]string{"console", "again", "t", "--quote", "q", "--plan", "p", "--same-folder", "--fresh-folder"},
			"ajx console again: error: argument --fresh-folder: not allowed with argument --same-folder\n"},
		{[]string{"console"}, "ajx console: error: the following arguments are required: action\n"},
		{[]string{"run", "t", "--dry-run=1"}, "ajx run: error: argument --dry-run: ignored explicit argument '1'\n"},
		{[]string{"run"}, "ajx run: error: the following arguments are required: trial\n"},
		{[]string{"run", "x", "y"}, "ajx: error: unrecognized arguments: y\n"},
		{[]string{"run", "x", "--bogus"}, "ajx: error: unrecognized arguments: --bogus\n"},
		{[]string{"console", "note", "t"}, "ajx console note: error: the following arguments are required: text\n"},
		{[]string{"init"}, "ajx init: error: the following arguments are required: dir, --product\n"},
		{[]string{"init", "x"}, "ajx init: error: the following arguments are required: --product\n"},
		{[]string{"export", "x"}, "ajx export: error: the following arguments are required: --run\n"},
		{[]string{"run", "x", "--cells"}, "ajx run: error: argument --cells: expected one argument\n"},
		{[]string{"init", "x", "--re"}, "ajx init: error: ambiguous option: --re could match --reporter, --reporter-model, --repetitions\n"},
		{[]string{"init", "--prod", "p", "x"}, "ajx init: error: ambiguous option: --prod could match --product, --product-version-cmd\n"},
	}
	for _, c := range cases {
		code, out, errText := run(t, c.args...)
		if code != 2 || out != "" || !strings.HasSuffix(errText, c.want) || !strings.HasPrefix(errText, "usage: ajx") {
			t.Errorf("%v: code=%d out=%q err=%q, want suffix %q", c.args, code, out, errText, c.want)
		}
	}
	code, _, errText := run(t, "run", "x", "--k")
	if code != 2 || !strings.Contains(errText, "trial file not found") {
		// --k abbreviates --keep-workspace (unique prefix), so the trial is loaded
		t.Errorf("abbreviation: code=%d err=%q", code, errText)
	}
	fakeStopAll(t, nil) // whatever the parser does, this test stops no console
	code, _, errText = run(t, "console", "stop", "--a", "--bogus")
	if code != 2 || !strings.Contains(errText, "argument --all: write it in full; --a is not accepted") {
		t.Errorf("console stop: code=%d err=%q", code, errText)
	}
}

// argparse never lets "--" stand between an option and its value.
func TestDoubleDashIsNotPartOfAnOptionValue(t *testing.T) {
	offline(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"status", "x", "--tail", "--", "3"}, "ajx status: error: argument --tail: expected one argument\n"},
		{[]string{"export", "x", "--run", "--", "r"}, "ajx export: error: argument --run: expected one argument\n"},
		{[]string{"validate", "--cells", "--", "x"}, "ajx validate: error: argument --cells: expected one argument\n"},
		{[]string{"status", "x", "--tail", "3", "--"}, "ajx: error: unrecognized arguments: --\n"},
	}
	for _, c := range cases {
		code, out, errText := run(t, c.args...)
		if code != 2 || out != "" || !strings.HasSuffix(errText, c.want) {
			t.Errorf("%v: code=%d out=%q err=%q, want suffix %q", c.args, code, out, errText, c.want)
		}
	}
}

// argparse names a missing required argument before any leftover argument.
func TestMissingRequiredArgumentIsNamedBeforeLeftovers(t *testing.T) {
	offline(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"init", "h", "--harness", "p", "--"}, "ajx init: error: the following arguments are required: --product\n"},
		{[]string{"init", "h", "x"}, "ajx init: error: the following arguments are required: --product\n"},
		{[]string{"init", "--bogus"}, "ajx init: error: the following arguments are required: dir, --product\n"},
		{[]string{"init", "x", "y", "--product", "p"}, "ajx: error: unrecognized arguments: y\n"},
	}
	for _, c := range cases {
		code, out, errText := run(t, c.args...)
		if code != 2 || out != "" || !strings.HasSuffix(errText, c.want) {
			t.Errorf("%v: code=%d out=%q err=%q, want suffix %q", c.args, code, out, errText, c.want)
		}
	}
}

func TestDoubleDashStillEndsTheOptions(t *testing.T) {
	offline(t)
	code, _, errText := run(t, "status", "--tail", "3", "--", "--tail")
	if code != 2 || !strings.Contains(errText, "--tail") || strings.Contains(errText, "usage:") {
		// "--tail" after "--" is the trial path, so the trial is looked up
		t.Errorf("code=%d err=%q, want a missing-path error for --tail", code, errText)
	}
}

func TestHelpAndVersion(t *testing.T) {
	offline(t)
	code, out, _ := run(t, "--version")
	if code != 0 || out != "AJX "+ajx.Version+"\n" {
		t.Fatalf("version: %d %q", code, out)
	}
	code, out, _ = run(t, "console", "stop", "-h")
	want := "usage: ajx console stop [-h] [--all] [--json] [trial]\n\nStop console servers. Runs keep going; reopen a console with `ajx console\nopen`.\n\n" +
		"positional arguments:\n  trial       trial.toml or its directory; `all` is the same as --all\n\n" +
		"options:\n  -h, --help  show this help message and exit\n" +
		"  --all       stop every console server running for you, in any folder; must\n              be written in full\n" +
		"  --json      print the consoles that --all stops as one JSON document\n"
	if code != 0 || out != want {
		t.Fatalf("console stop -h:\n%s\nwant:\n%s", out, want)
	}
	code, out, _ = run(t, "console", "again", "-h")
	if code != 0 || !strings.HasPrefix(out, "usage: ajx console again [-h] --quote QUOTE --plan PLAN (--same-folder |\n"+
		"                         --fresh-folder) [--accept-warnings]\n                         trial\n") {
		t.Fatalf("console again -h:\n%s", out)
	}
	code, out, _ = run(t, "version", "--json")
	if code != 0 || decode(t, out)["version"] != ajx.Version {
		t.Fatalf("version --json: %s", out)
	}
	for _, sh := range []string{"bash", "zsh", "fish"} {
		code, out, _ = run(t, "completion", sh)
		if code != 0 || !strings.Contains(out, "console") || !strings.Contains(out, "same-folder") {
			t.Errorf("completion %s: %d\n%s", sh, code, out)
		}
	}
	if code, _, _ = run(t, "completion", "tcsh"); code != 2 {
		t.Errorf("completion tcsh: %d", code)
	}
}

// The help of --dry-run says what a person sees: JSON on stdout and a saved
// file. The Python CLI's help holds the same sentence (test_ajx.py).
func TestDryRunHelpSaysWhatItPrintsAndWrites(t *testing.T) {
	offline(t)
	code, out, _ := run(t, "run", "--help")
	want := "start no worker: print the matrix plan as JSON and save it as matrix-plan.json in the trial's output folder"
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), "--dry-run "+want) {
		t.Fatalf("run --help does not explain --dry-run: %d\n%s", code, out)
	}
	// and that is what it does
	dir := filepath.Join(t.TempDir(), "trial")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--task", "Do it.", "--no-input"); code != 0 {
		t.Fatal(errText)
	}
	code, out, errText := run(t, "run", dir, "--dry-run")
	saved, err := os.ReadFile(filepath.Join(dir, "ajx-reports", "Demo", "trial", "matrix-plan.json"))
	if code != 0 || err != nil {
		t.Fatalf("dry run: %d %v\n%s", code, err, errText)
	}
	printed, onDisk := decode(t, out), decode(t, string(saved))
	if len(util.List(printed["order"])) != 1 || !reflect.DeepEqual(printed, onDisk) {
		t.Fatalf("the printed plan and matrix-plan.json differ:\n%s\n%s", out, saved)
	}
}

// argparse reads "-hx" as -h with "x" attached: help wins, as with -h alone.
// Text that starts with "-" or "=" is an explicit value, which -h refuses.
func TestShortHelpWithAttachedTextPrintsHelp(t *testing.T) {
	offline(t)
	_, want, _ := run(t, "init", "-h")
	for _, args := range [][]string{
		{"init", "h", "-hx"}, {"init", "-hx"}, {"init", "-hh"}, {"init", "-h3", "zz"}, {"init", "--bogus", "-hhelp"},
		{"init", "-hx=1"}, {"init", "-h x"},
	} {
		code, out, errText := run(t, args...)
		if code != 0 || out != want || errText != "" {
			t.Errorf("%v: code=%d err=%q out:\n%s", args, code, errText, out)
		}
	}
	_, top, _ := run(t, "-h")
	if code, out, _ := run(t, "-hx", "status"); code != 0 || out != top {
		t.Errorf("-hx status: code=%d out:\n%s", code, out)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"status", "x", "-h-"}, "ajx status: error: argument -h/--help: ignored explicit argument '-'\n"},
		{[]string{"status", "x", "-h-x"}, "ajx status: error: argument -h/--help: ignored explicit argument '-x'\n"},
		{[]string{"status", "x", "-h=x"}, "ajx status: error: argument -h/--help: ignored explicit argument 'x'\n"},
		{[]string{"status", "x", "-hh=1"}, "ajx status: error: argument -h/--help: ignored explicit argument '1'\n"},
		{[]string{"status", "x", "-hh-x"}, "ajx status: error: argument -h/--help: ignored explicit argument '-x'\n"},
		{[]string{"status", "x", "-xh"}, "ajx: error: unrecognized arguments: -xh\n"},
		{[]string{"status", "x", "-H"}, "ajx: error: unrecognized arguments: -H\n"},
	} {
		code, out, errText := run(t, c.args...)
		if code != 2 || out != "" || !strings.HasSuffix(errText, c.want) {
			t.Errorf("%v: code=%d out=%q err=%q, want suffix %q", c.args, code, out, errText, c.want)
		}
	}
	// after "--" it is a plain word
	if code, _, errText := run(t, "status", "--", "-hx"); code != 2 || !strings.Contains(errText, "trial file error") {
		t.Errorf("status -- -hx: code=%d err=%q", code, errText)
	}
}

func TestHyphenWrap(t *testing.T) {
	got := wrapText("overwrite the files in a non-empty --dest", 20)
	want := []string{"overwrite the files", "in a non-empty", "--dest"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", got)
	}
	if got := hyphenChunks("my-cell-r1"); strings.Join(got, "|") != "my-|cell-r1" {
		t.Fatalf("%q", got)
	}
}

func TestInitNamesTheReporterThatIsNotTheWorker(t *testing.T) {
	offline(t)
	for _, harness := range []string{"copilot-cli", "gemini-cli", "cursor-agent"} {
		dir := t.TempDir()
		// The second time the files are kept: the kept file decides, not the new command.
		for _, h := range []string{harness, "codex"} {
			code, out, errText := run(t, "init", dir, "--product", "example", "--harness", h)
			if code != 0 || strings.Count(out, "The report is written by claude-code. ") != 1 {
				t.Fatalf("%s: %d %s %s", harness, code, out, errText)
			}
		}
	}
}

func TestInitDoesNotGuessTheReporterOfAKeptPluginTrial(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"plugins/m.py":   "@register(\"harness\", \"kept-init-agent\")\nclass Agent: pass\n",
		"task-prompt.md": "say hi\n",
		"trial.toml":     "[trial]\nid = \"x\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n[[cells]]\nid = \"a\"\nharness = \"kept-init-agent\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errText := run(t, "init", dir, "--product", "p", "--harness", "codex")
	if code != 0 || strings.Contains(out, "The report is written by") {
		t.Fatalf("%d %s %s", code, out, errText)
	}
}

func TestInitWritesTheScaffoldThatLoads(t *testing.T) {
	offline(t)
	for _, harness := range []string{"claude-code", "codex", "kiro-cli"} {
		tmp, _ := filepath.EvalSymlinks(t.TempDir())
		dir := filepath.Join(tmp, "My Trial")
		code, out, errText := run(t, "init", dir, "--product", "example", "--harness", harness)
		if code != 0 {
			t.Fatalf("%s: %d %s %s", harness, code, out, errText)
		}
		if !strings.Contains(out, "wrote "+filepath.Join(dir, "trial.toml")) || !strings.Contains(out, "Next: describe the task") {
			t.Fatalf("%s: %s", harness, out)
		}
		if !strings.Contains(out, "The report is written by "+harness+". To use another agent, set harness under [reporter] in trial.toml ") {
			t.Fatalf("%s: init does not say who writes the report: %s", harness, out)
		}
		sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
		if err != nil {
			t.Fatalf("%s: %v", harness, err)
		}
		if got := util.Get(sp, "trial", "id"); got != "my-trial" {
			t.Fatalf("id %v", got)
		}
		cell := util.Maps(sp["cells"])[0]
		if cell["harness"] != harness || util.Get(sp, "reporter", "harness") != harness {
			t.Fatalf("%s: %v %v", harness, cell["harness"], util.Get(sp, "reporter", "harness"))
		}
		code, out, _ = run(t, "init", dir, "--product", "example", "--harness", harness)
		if code != 0 || !strings.Contains(out, "exists, not overwritten: ") {
			t.Fatalf("second init: %s", out)
		}
	}
	code, _, errText := run(t, "init", t.TempDir(), "--product", "x", "--harness", "nope")
	if code != 2 || !strings.Contains(errText, "trial file error: unknown harness 'nope'; run `ajx plugins`") {
		t.Fatalf("unknown harness: %d %s", code, errText)
	}
}

func TestInitFromFlagsHeadless(t *testing.T) {
	offline(t)
	root := t.TempDir()
	fixture := filepath.Join(root, "fixture")
	os.MkdirAll(fixture, 0o755)
	os.WriteFile(filepath.Join(fixture, "orders.json"), []byte("[]\n"), 0o644)
	dir := filepath.Join(root, "trial")
	code, out, errText := run(t, "init", dir, "--product", "jq", "--harness", "codex", "--no-input", "--json",
		"--task", "Convert orders.json to orders.csv.", "--material", "jq --help", "--material", "https://example.com/doc",
		"--check", "test -s orders.csv", "--check", "file:orders.csv", "--check", "http:http://127.0.0.1:9/health",
		"--model", "example-model", "--reporter-model", "example-reporter", "--timeout", "300", "--repetitions", "2",
		"--fixture", fixture)
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errText)
	}
	doc := decode(t, out)
	if doc["valid"] != true || doc["schema_version"] != float64(1) {
		t.Fatalf("%v", doc)
	}
	sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if util.Int(util.Get(sp, "trial", "timeout_seconds"), 0) != 300 || util.Int(util.Get(sp, "trial", "repetitions"), 0) != 2 {
		t.Fatalf("limits: %v", sp["trial"])
	}
	verify := util.Maps(sp["verify"])
	if len(verify) != 3 || verify[0]["type"] != "shell" || verify[1]["type"] != "file_exists" || verify[2]["type"] != "http" {
		t.Fatalf("verify: %v", verify)
	}
	if util.Maps(sp["cells"])[0]["model"] != "example-model" || util.Get(sp, "reporter", "model") != "example-reporter" {
		t.Fatalf("models")
	}
	if real, _ := filepath.EvalSymlinks(fixture); util.S(util.Get(sp, "task", "fixture_dir")) != real {
		t.Fatalf("fixture %v", util.Get(sp, "task", "fixture_dir"))
	}
	prompt, _ := os.ReadFile(filepath.Join(dir, "task-prompt.md"))
	if string(prompt) != "Convert orders.json to orders.csv." {
		t.Fatalf("prompt: %s", prompt)
	}
	// headless and missing settings: argparse's error, no prompt
	code, _, errText = run(t, "init", "--no-input")
	if code != 2 || !strings.Contains(errText, "the following arguments are required: dir, --product") {
		t.Fatalf("missing: %d %s", code, errText)
	}
	code, _, errText = run(t, "init", "x", "--product", "p", "--wizard")
	if code != 2 || !strings.Contains(errText, "--wizard needs a terminal") {
		t.Fatalf("wizard without tty: %d %s", code, errText)
	}
	code, _, errText = run(t, "init", t.TempDir(), "--product", "p", "--environment", "container")
	if code != 2 || !strings.Contains(errText, "--environment container needs --image") {
		t.Fatalf("container: %d %s", code, errText)
	}
}

func TestPluginsAndDoctorJSON(t *testing.T) {
	offline(t)
	code, out, _ := run(t, "plugins", "--json")
	doc := decode(t, out)
	if code != 0 || len(util.List(doc["harness"])) == 0 || len(util.List(doc["check"])) == 0 {
		t.Fatalf("plugins: %s", out)
	}
	code, out, _ = run(t, "plugins")
	if code != 0 || !strings.HasPrefix(out, "harness:\n  ") || !strings.Contains(out, "\ncheck:\n  file_exists") {
		t.Fatalf("plugins text: %s", out)
	}
	trial := filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo", "trial.toml")
	code, out, _ = run(t, "doctor", trial, "--json")
	doc = decode(t, out)
	if code != 0 || doc["ready"] != true || len(util.List(doc["cells"])) != 1 || len(util.List(doc["lines"])) == 0 {
		t.Fatalf("doctor: %d %s", code, out)
	}
	code, out, _ = run(t, "validate", trial, "--json")
	doc = decode(t, out)
	if code != 0 || util.Get(doc, "trial", "id") != "console-demo" || len(util.List(doc["runs"])) != 1 {
		t.Fatalf("validate: %d %s", code, out)
	}
	code, out, errText := run(t, "validate", filepath.Join(t.TempDir(), "missing.toml"), "--json")
	doc = decode(t, out)
	if code != 2 || doc["ok"] != false || util.Get(doc, "error", "type") != "trial_file_error" ||
		!strings.HasPrefix(errText, "trial file error: trial file not found") {
		t.Fatalf("validate error: %d %s %s", code, out, errText)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			if info.Name() == "ajx-reports" || info.Name() == ".ajx-console" || info.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A trial that has not run yet shows only a table header; say so and name the next commands.
func TestStatusBeforeAnyRunSaysSoAndNamesTheNextCommands(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "it's new")
	if code, _, errText := run(t, "init", dir, "--product", "Demo", "--no-input"); code != 0 {
		t.Fatal(errText)
	}
	file := filepath.Join(dir, "trial.toml")
	quoted := "'" + strings.ReplaceAll(file, "'", `'"'"'`) + "'"
	want := "No runs yet. Check the plan with: ajx validate " + quoted +
		"\nWhen ready and authorized, start with: ajx run " + quoted + "\n"
	for _, path := range []string{file, dir} {
		code, text, _ := run(t, "status", path)
		if code != 0 || !strings.HasPrefix(text, "run ") || !strings.HasSuffix(text, "  verified\n"+want) {
			t.Errorf("status %s: code=%d\n%s", path, code, text)
		}
	}
	// A relative path is printed absolute, so the commands paste from any folder.
	t.Chdir(filepath.Dir(dir))
	for _, path := range []string{"it's new", "./it's new/trial.toml"} {
		code, text, _ := run(t, "status", path)
		if code != 0 || !strings.HasSuffix(text, "  verified\n"+want) {
			t.Errorf("status %s: code=%d\n%s", path, code, text)
		}
	}
	// A planned output folder has no trial file to name.
	out := filepath.Join(t.TempDir(), "matrix")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "matrix-plan.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, text, _ := run(t, "status", out)
	if code != 0 || !strings.HasSuffix(text, "  verified\nNo runs yet.\n") {
		t.Errorf("status of a planned folder: code=%d\n%s", code, text)
	}
}

func TestStatusWithRunsDoesNotSayNoRunsYet(t *testing.T) {
	offline(t)
	out := filepath.Join(t.TempDir(), "matrix")
	copyTree(t, filepath.Join(repoRoot(t), "docs", "example-report"), out)
	if _, text, _ := run(t, "status", out); strings.Contains(text, "No runs yet") {
		t.Errorf("status with runs:\n%s", text)
	}
}

// A run folder reached through a link is a run, as it is for report and for the Python CLI.
func TestStatusListsARunFolderBehindALink(t *testing.T) {
	offline(t)
	src := filepath.Join(t.TempDir(), "matrix")
	copyTree(t, filepath.Join(repoRoot(t), "docs", "example-report"), src)
	out := filepath.Join(t.TempDir(), "linked")
	if err := os.MkdirAll(filepath.Join(out, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "runs", "baseline-codex-r1"), filepath.Join(out, "runs", "baseline-codex-r1")); err != nil {
		t.Fatal(err)
	}
	code, text, _ := run(t, "status", out)
	if code != 0 || !strings.Contains(text, "\nbaseline-codex-r1 ") || strings.Contains(text, "No runs yet") {
		t.Errorf("status of a linked run: code=%d\n%s", code, text)
	}
}

func TestStatusAndExportOverTheExampleReport(t *testing.T) {
	offline(t)
	out := filepath.Join(t.TempDir(), "matrix")
	copyTree(t, filepath.Join(repoRoot(t), "docs", "example-report"), out)
	code, text, _ := run(t, "status", out)
	if code != 0 || !strings.HasPrefix(text, "run                  prepare execute  verify teardow normali narrate release extract measure  render archive  verified\n") ||
		!strings.Contains(text, "baseline-codex-r1") {
		t.Fatalf("status: %d\n%s", code, text)
	}
	code, text, _ = run(t, "status", out, "--json")
	doc := decode(t, text)
	if code != 0 || len(util.List(doc["runs"])) != 3 {
		t.Fatalf("status json: %s", text)
	}
	code, _, errText := run(t, "export", out, "--run", "nope")
	if code != 1 || !strings.Contains(errText, "export: run 'nope' not found in") || !strings.Contains(errText, "runs: baseline-codex-r1") {
		t.Fatalf("export missing: %d %s", code, errText)
	}
	code, text, errText = run(t, "export", out, "--run", "baseline-codex-r1", "--json")
	if code != 0 {
		t.Fatalf("export: %d %s %s", code, text, errText)
	}
	doc = decode(t, text)
	if len(util.List(doc["files"])) == 0 {
		t.Fatalf("export json: %s", text)
	}
	code, _, errText = run(t, "export", out, "--run", "baseline-codex-r1")
	if code != 1 || !strings.Contains(errText, "is not empty; pass --force") {
		t.Fatalf("export twice: %d %s", code, errText)
	}
}

// A plan too large to fingerprint has no id that tells one state of its files
// from another, so no id lets a run start: not the one the console shows for it.
func TestRunRefusesAnExpectedPlanItCannotCheck(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	trial := filepath.Join(dir, "trial.toml")
	refused := func(id, words string) {
		t.Helper()
		for _, extra := range [][]string{{"--dry-run"}, {"--no-synthesis", "--json"}} {
			code, out, errText := run(t, append([]string{"run", trial, "--expect-plan", id}, extra...)...)
			if code != 2 || strings.Contains(out, "demo-r1") || !strings.Contains(errText, words) {
				t.Errorf("--expect-plan %q %v: exit %d %s%s", id, extra, code, out, errText)
			}
		}
	}
	refused("", "--expect-plan names no plan")
	for i := 0; i < 2001; i++ {
		if err := os.WriteFile(filepath.Join(dir, "fixture", fmt.Sprintf("f%04d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errText := run(t, "console", "state", trial)
	id := util.S(util.Get(decode(t, out), "plan", "sha"))
	if code != 0 || id == "" {
		t.Fatalf("console state: %d %s", code, errText)
	}
	refused(id, "too large to fingerprint (over 2000 files or 64 MB)") // unchanged: the id proves nothing
	os.WriteFile(filepath.Join(dir, "fixture", "f0007"), []byte("changed"), 0o644)
	refused(id, "run it without --expect-plan")
	if _, err := os.Stat(filepath.Join(dir, "ajx-reports")); err == nil {
		t.Error("a refused run made its output folder")
	}
}

func TestRunDemoTrialEndToEnd(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	trial := filepath.Join(dir, "trial.toml")
	code, out, errText := run(t, "run", trial, "--dry-run")
	if code != 0 || !strings.Contains(out, `"demo-r1"`) {
		t.Fatalf("dry run: %d %s %s", code, out, errText)
	}
	code, _, errText = run(t, "run", trial, "--stages", "rendr")
	if code != 2 || !strings.Contains(errText, "trial file error: unknown stage(s)") {
		t.Fatalf("bad stage: %d %s", code, errText)
	}
	code, _, errText = run(t, "run", trial, "--expect-plan", "0000000")
	if code != 2 || !strings.Contains(errText, "the trial changed after it was approved") {
		t.Fatalf("expect-plan: %d %s", code, errText)
	}
	code, out, errText = run(t, "run", trial, "--no-synthesis", "--json")
	if code != 0 {
		t.Fatalf("run: %d %s %s", code, out, errText)
	}
	doc := decode(t, out)
	if util.Get(doc, "status", "runs") == nil || !strings.Contains(errText, "[demo-r1]") {
		t.Fatalf("run json: %s\nstderr: %s", out, errText)
	}
	code, out, _ = run(t, "status", trial)
	if code != 0 || !strings.Contains(out, "demo-r1                   ok      ok      ok      ok      ok      ok      ok      ok      ok      ok      ok  succeeded") {
		t.Fatalf("status: %s", out)
	}
	code, out, _ = run(t, "report", trial, "--no-synthesis")
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), "index.html") {
		t.Fatalf("report: %s", out)
	}
}

func TestCIOnTheDemoTrial(t *testing.T) {
	offline(t)
	dir := filepath.Join(t.TempDir(), "demo")
	copyTree(t, filepath.Join(repoRoot(t), "skills", "ajx", "examples", "console-demo"), dir)
	trial := filepath.Join(dir, "trial.toml")
	out := filepath.Join(t.TempDir(), "ci")
	code, text, errText := run(t, "ci", trial, "--output", out, "--no-synthesis")
	if code != 0 || !strings.Contains(text, "ci: decision passed") {
		t.Fatalf("ci: %d\n%s\n%s", code, text, errText)
	}
	res := util.ReadMap(filepath.Join(out, "ci-result.json"))
	if res["decision"] != "passed" || util.Int(util.Get(res, "coverage", "passed"), 0) != 1 {
		t.Fatalf("%v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "junit.xml")); !strings.Contains(string(b), `name="demo-r1"`) {
		t.Fatalf("junit: %s", b)
	}
	code, text, _ = run(t, "ci", trial, "--output", out)
	if code != 2 || !strings.Contains(text, "output_not_fresh") {
		t.Fatalf("reuse: %d %s", code, text)
	}
	// a check the demo output cannot pass: the decision fails although the worker exited 0
	body, _ := os.ReadFile(trial)
	os.WriteFile(trial, []byte(strings.Replace(string(body), `run = "cmp -s out.csv`, `run = "false && cmp -s out.csv`, 1)), 0o644)
	out2 := filepath.Join(t.TempDir(), "ci2")
	code, text, _ = run(t, "ci", trial, "--output", out2, "--no-synthesis", "--junit", filepath.Join(out2, "reports", "j.xml"))
	if code != 1 || !strings.Contains(text, "success_rate_below_target") {
		t.Fatalf("failing check: %d %s", code, text)
	}
	if _, err := os.Stat(filepath.Join(out2, "reports", "j.xml")); err != nil {
		t.Fatal(err)
	}
	code, text, _ = run(t, "ci", filepath.Join(dir, "missing.toml"), "--output", filepath.Join(t.TempDir(), "x"))
	if code != 2 || !strings.Contains(text, "invalid_config") {
		t.Fatalf("invalid: %d %s", code, text)
	}
	code, _, errText = run(t, "ci", trial, "--min-success-rate", "most")
	if code != 2 || !strings.Contains(errText, "invalid float value: 'most'") {
		t.Fatalf("rate: %d %s", code, errText)
	}
}

func TestRunInterruptCleansUpAndExits130(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "teardown-ran")
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.sleepy]
execute = ["/bin/sh", "-c", "sleep 30"]
[[verify]]
run = "true"
[[teardown]]
run = "touch `+marker+`"
[[cells]]
id = "s"
harness = "sleepy"
`), 0o644)
	go func() {
		for i := 0; i < 100; i++ {
			if m, _ := filepath.Glob(filepath.Join(dir, "ajx-reports", "*", "*", "runs", "*", "execute.raw.jsonl")); len(m) > 0 {
				break
			}
			sleep(100)
		}
		sleep(300)
		syscallKill()
	}()
	code, _, errText := run(t, "run", filepath.Join(dir, "trial.toml"), "--no-synthesis")
	if code != 130 || !strings.Contains(errText, "ajx: interrupted. Captured evidence is kept") {
		t.Fatalf("code=%d err=%s", code, errText)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("teardown did not run: %v", err)
	}
}

func sleep(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

func syscallKill() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) }

func TestPythonPluginsAreNamedNotRun(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	os.WriteFile(filepath.Join(dir, "plugins", "mine.py"), []byte("from ajx.plugins import register\n@register(\"harness\", \"py-only-agent\")\nclass A: pass\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	trial := filepath.Join(dir, "trial.toml")
	os.WriteFile(trial, []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n[[cells]]\nid = \"c\"\nharness = \"py-only-agent\"\n"), 0o644)
	for _, cmd := range []string{"validate", "run"} {
		code, _, errText := run(t, cmd, trial)
		if code != 2 || !strings.Contains(errText, `harness plugin "py-only-agent" is a Python plugin`) {
			t.Fatalf("%s: %d %s", cmd, code, errText)
		}
	}
	code, out, _ := run(t, "doctor", trial)
	if code != 1 || !strings.Contains(out, "is a Python plugin") || !strings.Contains(out, "NOT READY") {
		t.Fatalf("doctor: %d %s", code, out)
	}
}

// A Python plugin that takes the name of a built-in one is refused like any
// other: the built-in one is not what the trial names.
func TestAPythonPluginInThePlaceOfABuiltInIsRefused(t *testing.T) {
	if os.Getenv("AJX_TEST_PLUGIN_CHILD") == "" { // a name stays taken for the whole process: use one of its own
		cmd := exec.Command(os.Args[0], "-test.run=^TestAPythonPluginInThePlaceOfABuiltInIsRefused$")
		cmd.Env = append(os.Environ(), "AJX_TEST_PLUGIN_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	offline(t)
	for _, c := range [][3]string{
		{"harness", "gemini-cli", "[[cells]]\nid = \"c\"\nharness = \"gemini-cli\"\n"},
		{"harness", "copilot-cli", "[reporter]\nharness = \"copilot-cli\"\n[[cells]]\nid = \"c\"\nharness = \"quick\"\n"},
		{"check", "http", "[[verify]]\nname = \"v\"\ntype = \"http\"\nurl = \"http://127.0.0.1:1/\"\n[[cells]]\nid = \"c\"\nharness = \"quick\"\n"},
		{"runner", "wrapper", "[runner]\ntype = \"wrapper\"\nprefix = [\"env\"]\n[[cells]]\nid = \"c\"\nharness = \"quick\"\n"},
	} {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
		os.WriteFile(filepath.Join(dir, "plugins", "mine.py"), []byte("from ajx.plugins import register\n@register(\""+c[0]+"\", \""+c[1]+"\")\nclass A: pass\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial, started, reporter := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "started"), ""
		if !strings.Contains(c[2], "[reporter]") {
			reporter = "[reporter]\nharness = \"claude-code\"\n"
		}
		os.WriteFile(trial, []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
			"[adapters.quick]\nexecute = [\"/usr/bin/touch\", \""+started+"\"]\n"+reporter+c[2]), 0o644)
		want := c[0] + ` plugin "` + c[1] + `" is a Python plugin`
		for _, args := range [][]string{{"validate", trial}, {"run", trial}, {"run", trial, "--dry-run"}, {"ci", trial, "--output", filepath.Join(dir, "ci")}, {"doctor", trial, "--offline"}} {
			code, out, errText := run(t, args...)
			if text := out + errText; code != map[bool]int{true: 1, false: 2}[args[0] == "doctor"] || !strings.Contains(text, want) || !strings.Contains(text, "move the file away") {
				t.Errorf("%v %v: %d %s", c[:2], args, code, text)
			}
		}
		if _, err := os.Stat(started); err == nil {
			t.Errorf("%v: the worker was started", c[:2])
		}
	}
}

// The agent must not start without the sign-in that the trial names, whoever
// uses it and whichever way it is named.
func TestAPythonAuthPluginIsRefused(t *testing.T) {
	offline(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	os.WriteFile(filepath.Join(dir, "plugins", "mine.py"), []byte("from ajx.plugins import register\n@register(\"auth\", \"py-only-auth\")\nclass A: pass\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
	trial, started := filepath.Join(dir, "trial.toml"), filepath.Join(dir, "started")
	for _, c := range [][2]string{{"auth = \"py-only-auth\"", ""}, {"auth = \"mine\"", ""}, {"", "auth = \"mine\""}} {
		os.WriteFile(trial, []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
			"[adapters.quick]\nexecute = [\"/usr/bin/touch\", \""+started+"\"]\n[auth.mine]\ntype = \"py-only-auth\"\n"+
			"[reporter]\nharness = \"claude-code\"\n"+c[1]+"\n[[cells]]\nid = \"c\"\nharness = \"quick\"\n"+c[0]+"\n"), 0o644)
		for _, args := range [][]string{{"validate", trial}, {"run", trial}, {"run", trial, "--dry-run"}, {"ci", trial, "--output", filepath.Join(dir, "ci")}} {
			code, out, errText := run(t, args...)
			if text := out + errText; code != 2 || !strings.Contains(text, `auth plugin "py-only-auth" is a Python plugin`) || !strings.Contains(text, "ajx-python") {
				t.Errorf("%v %v: %d %s", c, args, code, text)
			}
		}
	}
	// One that takes the place of a built-in type, for the whole test process (no other test uses this one).
	os.WriteFile(filepath.Join(dir, "plugins", "mine.py"), []byte("from ajx.plugins import register\n@register(\"auth\", \"cursor-api\")\nclass A: pass\n"), 0o644)
	other := filepath.Join(t.TempDir(), "trial")
	os.CopyFS(other, os.DirFS(dir))
	os.WriteFile(filepath.Join(other, "trial.toml"), []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
		"[adapters.quick]\nexecute = [\"/usr/bin/touch\", \""+started+"\"]\n[reporter]\nharness = \"claude-code\"\n[[cells]]\nid = \"c\"\nharness = \"quick\"\nauth = \"cursor-api\"\n"), 0o644)
	if code, _, errText := run(t, "run", filepath.Join(other, "trial.toml")); code != 2 || !strings.Contains(errText, `auth plugin "cursor-api" is a Python plugin`) {
		t.Errorf("a plugin in the place of a built-in auth: %d %s", code, errText)
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("the worker was started")
	}
}

func TestTrialDirectoryIsAcceptedWhereATrialFileIs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-cli")
	if code, _, errOut := run(t, "init", dir, "--product", "my-cli", "--harness", "claude-code", "--no-input"); code != 0 {
		t.Fatalf("init exit %d: %s", code, errOut)
	}
	code, out, errOut := run(t, "validate", dir)
	if code != 0 || !strings.Contains(out, "trial my-cli product=my-cli") {
		t.Fatalf("validate <dir> exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, _ = run(t, "status", dir)
	if code != 0 || !strings.HasPrefix(out, "run ") {
		t.Fatalf("status <dir> exit %d\n%s", code, out)
	}
	if err := os.MkdirAll(filepath.Join(dir, "runs", "mine"), 0o755); err != nil { // of the person, or output_dir = "runs"
		t.Fatal(err)
	}
	for _, command := range []string{"status", "results"} {
		_, named, _ := run(t, command, filepath.Join(dir, "trial.toml"))
		if _, got, _ := run(t, command, dir); got != named {
			t.Errorf("%s <dir> with a folder runs\n%s\nthe trial file\n%s", command, got, named)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "matrix-plan.json"), []byte("{}"), 0o644); err != nil { // of ajx 1.2.3
		t.Fatal(err)
	}
	if _, got, _ := run(t, "status", dir); strings.Contains(got, "start with: ") {
		t.Errorf("an output folder of an older ajx is not read as one\n%s", got)
	}
}

func TestInitRefusesAModelNameNoAgentAcceptsAndSlugsOddFolderNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Vercel CLI and Supabase CLI - Set up a TODO app that allows creating and listing todo items.")
	code, _, errOut := run(t, "init", dir, "--product", "Vercel CLI", "--model", "sonnet 5.5", "--no-input")
	if code != 2 || !strings.Contains(errOut, "not a model name") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	code, _, errOut = run(t, "init", dir, "--product", "Vercel CLI", "--check", `echo "hello"`, "--no-input")
	if code != 0 || !strings.Contains(errOut, "always passes") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if code, out, errOut := run(t, "validate", dir); code != 0 {
		t.Fatalf("the scaffold does not load: %s %s", out, errOut)
	}
}

// A cleanup that was cut reads as not confirmed in the status table and in
// status --json, whatever else the run finished.
func TestStatusNamesACleanupThatWasInterrupted(t *testing.T) {
	out := t.TempDir()
	runDir := filepath.Join(out, "runs", "demo-r1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stages := util.M{}
	for _, s := range []string{"prepare", "execute", "verify", "normalize", "narrate", "release", "extract", "measure", "render", "archive"} {
		stages[s] = util.M{"status": "done"}
	}
	stages["teardown"] = util.M{"status": "interrupted"}
	state := util.M{"stages": stages, "teardown": util.M{"status": "unfinished", "commands": 0, "failed": []any{}, "auth_errors": []any{}}}
	if err := util.WriteJSON(filepath.Join(runDir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	if err := util.WriteJSON(filepath.Join(runDir, "teardown.json"), []any{}); err != nil {
		t.Fatal(err)
	}
	row, cleanup, err := readRun(runDir)
	if err != nil {
		t.Fatal(err)
	}
	want := "demo-r1: teardown was interrupted before it finished; see " + filepath.Join(runDir, "teardown.json")
	if !row.bad || row.marks[3] != "INT" || len(cleanup) != 1 || cleanup[0] != want {
		t.Fatalf("bad=%v marks=%v cleanup=%q", row.bad, row.marks, cleanup)
	}
	code, doc, err := statusDoc(out, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	run := util.Maps(doc["runs"])[0]
	if code != 1 || len(util.List(doc["cleanup_not_confirmed"])) != 1 || run["teardown_status"] != "unfinished" || run["cleanup_confirmed"] != false {
		t.Fatalf("exit %d: %v", code, doc)
	}
	// the same run after `--stages teardown,render` ended well
	stages["teardown"] = util.M{"status": "done"}
	state["teardown"] = util.M{"status": "ok", "commands": 1, "failed": []any{}, "auth_errors": []any{}}
	if err := util.WriteJSON(filepath.Join(runDir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	code, doc, err = statusDoc(out, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	run = util.Maps(doc["runs"])[0]
	if code != 0 || len(util.List(doc["cleanup_not_confirmed"])) != 0 || run["teardown_status"] != "ok" || run["cleanup_confirmed"] != true {
		t.Fatalf("exit %d: %v", code, doc)
	}
}
