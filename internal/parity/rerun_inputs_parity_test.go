package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rerunTrial = `[trial]
id = "t"
product = "orders-cli"
workspace_root = %q
output_dir = "out"
timeout_seconds = 60

[task]
prompt_file = "task-prompt.md"
materials = ["orders-cli --help"]
fixture_dir = "fixture"
identity_cmd = "echo v1"
human = "unavailable"

[[setup]]
run = "true"

[[preflight]]
run = "true"

[[verify]]
name = "the check"
run = "cmp -s out.csv \"$AJX_TRIAL_DIR/expected.csv\""

[[teardown]]
run = "true"

[reporter]
harness = "console-demo"

[[cells]]
id = "demo"
harness = "console-demo"
`

// each change is one a person makes in trial.toml between two runs
var rerunChanges = [][3]string{
	{"verify", `run = "cmp -s out.csv \"$AJX_TRIAL_DIR/expected.csv\""`, `run = "false"`},
	{"setup", "[[setup]]\nrun = \"true\"", "[[setup]]\nrun = \"echo other\""},
	{"preflight", "[[preflight]]\nrun = \"true\"", "[[preflight]]\nrun = \"echo other\""},
	{"teardown", "[[teardown]]\nrun = \"true\"", "[[teardown]]\nrun = \"echo other\""},
	{"fixture", `fixture_dir = "fixture"`, `fixture_dir = "fixture2"`},
	{"materials", `materials = ["orders-cli --help"]`, `materials = ["orders-cli --help", "a new note"]`},
	{"identity_cmd", `identity_cmd = "echo v1"`, `identity_cmd = "echo v2"`},
	{"human", `human = "unavailable"`, `human = "available"`},
}

// rerunFolder is a trial folder with one finished attempt made by the CLI `first`.
func rerunFolder(t *testing.T, first string, edits ...string) (base, trial, original string, dirs map[string]string) {
	t.Helper()
	base = t.TempDir()
	dir := filepath.Join(base, "trial")
	copyTree(t, example("console-demo"), dir)
	copyTree(t, filepath.Join(dir, "fixture"), filepath.Join(dir, "fixture2"))
	ws := filepath.Join(realpath(t.TempDir()), "ws") // the trial folder is the starting files of some
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	trial, original = filepath.Join(dir, "trial.toml"), strings.NewReplacer(edits...).Replace(fmt.Sprintf(rerunTrial, ws))
	if err := os.WriteFile(trial, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runCLI(t, first, base, "run", trial, "--no-synthesis"); r.code != 0 && len(edits) == 0 {
		t.Fatalf("%s first run: %d\n%s\n%s", first, r.code, r.stdout, r.stderr)
	}
	return base, trial, original, marks("TRIAL", dir)
}

// evidence is every file of the output folder with its content.
func evidence(t *testing.T, out string) string {
	t.Helper()
	var b strings.Builder
	for _, rel := range listFiles(t, out) {
		data, _ := os.ReadFile(filepath.Join(out, rel))
		fmt.Fprintf(&b, "%s %x\n", rel, data)
	}
	return b.String()
}

// TestParityRerunWithChangedInputs: a folder that holds attempts takes no run
// with other checks, lifecycle commands or task inputs, whichever CLI made
// the attempts and whichever one is asked again.
func TestParityRerunWithChangedInputs(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		base, trial, original, dirs := rerunFolder(t, first)
		out := filepath.Join(filepath.Dir(trial), "out")
		before := evidence(t, out)
		if !strings.Contains(before, "runs/demo-r1/verify.json") {
			t.Fatalf("%s first run left no verdict:\n%s", first, before)
		}
		for _, change := range rerunChanges {
			what := first + " then changed " + change[0]
			if !strings.Contains(original, change[1]) {
				t.Fatalf("%s: the trial file has no %q", what, change[1])
			}
			if err := os.WriteFile(trial, []byte(strings.Replace(original, change[1], change[2], 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"run", trial, "--no-synthesis"}, {"run", trial, "--stages", "verify"},
				{"run", trial, "--dry-run"}} {
				py, gov := runCLI(t, "py", base, args...), runCLI(t, "go", base, args...)
				same(t, what+" "+strings.Join(args[2:], " "), py, gov, dirs)
				for which, r := range map[string]result{"python": py, "go": gov} {
					if r.code != 2 || !strings.Contains(r.stderr, "task inputs changed; use a new output directory") {
						t.Errorf("%s: %s %v was not refused: %d\n%s\n%s", what, which, args[2:], r.code, r.stdout, r.stderr)
					}
				}
			}
			if after := evidence(t, out); after != before {
				diff(t, what+": the refused runs changed the folder", before, after)
			}
		}
		// What is still allowed: the cleanup stages for the changed plan, then the unchanged plan again.
		recordedBefore, _ := json.Marshal(readJSON(filepath.Join(out, "matrix-plan.json"))["task_inputs"])
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "run", trial, "--stages", "render,archive", "--no-synthesis"); r.code != 0 {
				t.Errorf("%s then %s cleanup stages for a changed plan: %d\n%s", first, which, r.code, r.stderr)
			}
		}
		recorded, _ := json.Marshal(readJSON(filepath.Join(out, "matrix-plan.json"))["task_inputs"])
		if string(recorded) != string(recordedBefore) || !strings.Contains(string(recorded), `"human":"unavailable"`) {
			t.Errorf("%s: cleanup rewrote the recorded task inputs:\n%s\n%s", first, recordedBefore, recorded)
		}
		if err := os.WriteFile(trial, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
		same(t, first+" then unchanged", runCLI(t, "py", base, "run", trial, "--no-synthesis"),
			runCLI(t, "go", base, "run", trial, "--no-synthesis"), dirs)
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, base, "run", trial, "--no-synthesis"); r.code != 0 || !strings.Contains(r.stdout, "succeeded") {
				t.Errorf("%s then %s with nothing changed: %d\n%s\n%s", first, which, r.code, r.stdout, r.stderr)
			}
		}
	}
}

// TestParityRerunWithoutRecordedInputs: attempts with no recorded task inputs
// (a folder made by an older ajx) cannot be matched against any plan.
func TestParityRerunWithoutRecordedInputs(t *testing.T) {
	base, trial, _, dirs := rerunFolder(t, "py")
	plan := filepath.Join(filepath.Dir(trial), "out", "matrix-plan.json")
	meta := readJSON(plan)
	delete(meta, "task_inputs")
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(plan, data, 0o644); err != nil {
		t.Fatal(err)
	}
	py, gov := runCLI(t, "py", base, "run", trial, "--no-synthesis"), runCLI(t, "go", base, "run", trial, "--no-synthesis")
	same(t, "no recorded task inputs", py, gov, dirs)
	if py.code != 2 || !strings.Contains(py.stderr, "no recorded task-input contract; use a new output directory, or request only cleanup stages") {
		t.Errorf("python: %d\n%s", py.code, py.stderr)
	}
	same(t, "cleanup stages with no recorded task inputs",
		runCLI(t, "py", base, "run", trial, "--stages", "render,archive", "--no-synthesis"),
		runCLI(t, "go", base, "run", trial, "--stages", "render,archive", "--no-synthesis"), dirs)
	if _, has := readJSON(plan)["task_inputs"]; has {
		t.Error("cleanup recorded task inputs for attempts that had none")
	}
}
