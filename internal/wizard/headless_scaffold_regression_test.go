package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

func TestHeadlessInitRejectsInvalidOptionsBeforeWriting(t *testing.T) {
	tests := map[string]Options{
		"blank product":             {Product: "   "},
		"invalid ID":                {Product: "demo", ID: "Not A Slug"},
		"mutable image":             {Product: "demo", Environment: "container", Image: "ubuntu:latest"},
		"zero timeout":              {Product: "demo", TimeoutSet: true},
		"zero repetitions":          {Product: "demo", RepetitionsSet: true},
		"negative timeout":          {Product: "demo", Timeout: -1},
		"malformed HTTP":            {Product: "demo", Checks: []string{"http:"}},
		"product not UTF-8":         {Product: "bad\xff"},
		"task not UTF-8":            {Product: "demo", Task: "bad\xff", TaskVerbatim: true},
		"material not UTF-8":        {Product: "demo", Materials: []string{"bad\xff"}},
		"check not UTF-8":           {Product: "demo", Checks: []string{"test -f bad\xff"}},
		"check name not UTF-8":      {Product: "demo", Checks: []string{"test -f x"}, CheckNames: []string{"bad\xff"}},
		"version command not UTF-8": {Product: "demo", ProductVersionCmd: "bad\xff"},
		"fixture not UTF-8":         {Product: "demo", Fixture: "bad\xff"},
		"model not UTF-8":           {Product: "demo", Model: "bad\xff"},
		"reporter model not UTF-8":  {Product: "demo", ReporterModel: "bad\xff"},
	}
	for name, options := range tests {
		t.Run(name, func(t *testing.T) {
			options.Dir = filepath.Join(t.TempDir(), "new-trial")
			_, err := Write(options)
			if err == nil {
				t.Fatal("invalid options accepted")
			}
			if strings.Contains(name, "not UTF-8") && !strings.Contains(err.Error(), "must be valid UTF-8 text") {
				t.Fatalf("refused for another reason: %v", err)
			}
			if _, err := os.Stat(options.Dir); !os.IsNotExist(err) {
				t.Fatalf("invalid options wrote files: %v", err)
			}
		})
	}
}

func TestHeadlessInitReportsRetainedMetadataAndMissingWork(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	first, err := Write(Options{Dir: dir, Product: "original", ID: "original", Harness: "codex"})
	if err != nil || !first.Valid || first.TaskSet || first.VerifyChecks != 0 {
		t.Fatalf("first write: %+v %v", first, err)
	}
	before, _ := os.ReadFile(first.TrialFile)
	second, err := Write(Options{Dir: dir, Product: "replacement", ID: "replacement",
		Harness: "kiro-cli", Task: "make result", Checks: []string{"file:result"}})
	if err != nil || !second.Valid || second.ID != "original" || second.Harness != "codex" ||
		second.Reporter != "codex" || second.TaskSet || second.VerifyChecks != 0 || len(second.Kept) != 2 {
		t.Fatalf("retained metadata: %+v %v", second, err)
	}
	after, _ := os.ReadFile(first.TrialFile)
	if string(before) != string(after) {
		t.Fatal("retained trial changed")
	}
	forced, err := Write(Options{Dir: dir, Product: "replacement", ID: "replacement",
		Harness: "kiro-cli", Task: "make result", Checks: []string{"file:result"}, Force: true})
	if err != nil || !forced.Valid || forced.ID != "replacement" || !forced.TaskSet || forced.VerifyChecks != 1 {
		t.Fatalf("force: %+v %v", forced, err)
	}
}

func TestHeadlessInitEscapesControlsAndAcceptsPinnedImage(t *testing.T) {
	options := Options{Product: "Demo\x01 CLI", Dir: filepath.Join(t.TempDir(), "trial")}
	r, err := Write(options)
	if err != nil || !r.Valid {
		t.Fatalf("%+v: %+v %v", options, r, err)
	}
	// Codex's default auth supports an isolated config. No image inspection
	// or authentication runs while writing this structural scaffold.
	pinned := Options{Product: "demo", Harness: "codex", Environment: "container",
		Image: "sha256:" + strings.Repeat("a", 64), Dir: filepath.Join(t.TempDir(), "pinned")}
	r, err = Write(pinned)
	if err != nil || !r.Valid {
		t.Fatalf("pinned image scaffold: %+v %v", r, err)
	}
	// Inherited login cannot supply credentials to a fresh container HOME.
	pinned.Harness, pinned.Dir = "claude-code", filepath.Join(t.TempDir(), "inherit")
	r, err = Write(pinned)
	if err != nil || r.Valid || !strings.Contains(r.Problem, "auth 'inherit'") {
		t.Fatalf("missing isolated auth should remain invalid: %+v %v", r, err)
	}
}

// A wrong guess about where a shell check runs gives a false "failed" on a
// paid run. The scaffold says it in the comment under [[verify]]: the folder,
// the machine and $AJX_TRIAL_DIR (pinned by
// runner.TestShellCheckRunsInTheRunWorkspaceOnTheHost).
func TestScaffoldSaysWhereAShellCheckRuns(t *testing.T) {
	o := Options{Product: "demo"}
	if err := Resolve(&o); err != nil {
		t.Fatal(err)
	}
	trial, _, err := Render(o, filepath.Join(t.TempDir(), "trial"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(trial, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "# [[verify]]") {
			start = i
		}
	}
	if start < 0 {
		t.Fatal("no [[verify]] example in the scaffold")
	}
	// The sentence is the indented comment lines right under the header.
	sentence := ""
	end := start + 1
	for ; end < len(lines) && strings.HasPrefix(lines[end], "    "); end++ {
		sentence += " " + strings.TrimPrefix(strings.TrimSpace(lines[end]), "# ")
	}
	for _, want := range []string{"a shell check runs in the run's workspace", "machine running ajx",
		`or inside a declared [environments.*] environment with location = "environment"`,
		"$AJX_TRIAL_DIR is this file's host folder", "not mounted in a container"} {
		if !strings.Contains(sentence, want) {
			t.Fatalf("the comment under [[verify]] lacks %q: %q", want, sentence)
		}
	}
	// Removing "# " from the example must still give a trial that loads.
	for i := start; i < len(lines) && lines[i] != ""; i++ {
		lines[i] = strings.TrimPrefix(lines[i], "# ")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "trial.toml")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(path, spec.LoadOpts{SkipReadiness: true})
	if err != nil || len(util.List(sp["verify"])) != 1 {
		t.Fatalf("the uncommented [[verify]] example does not load: %v", err)
	}
}
