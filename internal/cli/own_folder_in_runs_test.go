package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fault H942: a folder of the person in runs/ ended a paid run with exit 2, and the advice was to pay for all of it again.
func TestAFolderOfThePersonInRunsEndsNoPaidRun(t *testing.T) {
	trial, out, record, _ := oneAttemptTrial(t, 1)
	out, err := filepath.EvalSymlinks(out) // ajx names the folder without links
	if err != nil {
		t.Fatal(err)
	}
	runs := filepath.Join(out, "runs")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repetitions := func(from, to string) {
		t.Helper()
		text, _ := os.ReadFile(trial)
		write(trial, strings.Replace(string(text), "repetitions = "+from, "repetitions = "+to, 1))
	}
	workers := func() int { return strings.Count(strings.Join(modelCalls(t, record), "\n"), "execute ") }
	write(filepath.Join(runs, "jottings", "a.md"), "mine")
	write(filepath.Join(runs, "exp-r1", "run.md"), "mine")
	write(filepath.Join(runs, "lr-r1", "state.json"), `{"lr": 1}`)
	repetitions("3", "4")
	for _, args := range [][]string{{"run", trial}, {"status", trial}, {"status", out, "--json"}, {"results", trial}, {"report", trial, "--no-synthesis"}, {"run", trial, "--json"}} {
		code, text, errText := run(t, args...)
		if code != 0 || strings.Contains(text, "jottings") || strings.Contains(text, "exp-r1") || strings.Contains(text, "lr-r1") {
			t.Fatalf("%v: %d\n%s\n%s", args[:1], code, text, errText)
		}
	}
	if got := workers(); got != 8 {
		t.Fatalf("%d workers, not 8", got)
	}
	if text, _ := os.ReadFile(filepath.Join(runs, "jottings", "a.md")); string(text) != "mine" || len(attemptFiles(t, out)) != 11 {
		t.Fatal("the folders of the person are not as before")
	}

	// a-r4 loses its state. In the plan it is refused, and outside it too, before a worker for b-r3 is paid
	state := filepath.Join(runs, "a-r4", "state.json")
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(runs, "b-r3")); err != nil {
		t.Fatal(err)
	}
	if code, text, errText := run(t, "run", trial); code != 2 || !strings.Contains(errText, "a-r4: state.json is missing from a nonempty run directory") {
		t.Fatalf("in the plan: %d\n%s\n%s", code, text, errText)
	}
	repetitions("4", "3")
	for _, cmd := range []string{"run", "status", "doctor"} {
		code, text, errText := run(t, cmd, trial)
		if code == 0 || !strings.Contains(text+errText, "move `"+filepath.Dir(state)+"` out of `runs/`") || strings.Contains(text+errText, "use a new output folder") {
			t.Fatalf("%s, outside the plan: %d\n%s\n%s", cmd, code, text, errText)
		}
	}
	if got := workers(); got != 8 {
		t.Fatalf("a worker was paid before the refusal: %d", got)
	}
	if err := os.Rename(filepath.Dir(state), filepath.Join(t.TempDir(), "a-r4")); err != nil {
		t.Fatal(err)
	}
	if code, text, errText := run(t, "run", trial); code != 0 || workers() != 9 {
		t.Fatalf("the way out: %d, %d workers\n%s\n%s", code, workers(), text, errText)
	}
}
