package ci

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What a person wrote in ci-summary.md or ci-doctor.txt is moved aside and named before ajx ci writes that file again. A file that nobody
// touched makes no copy and no line, and the bytes of the summary are those of the job page.
func TestWordsInTheFilesOfCIAreKept(t *testing.T) {
	var said []string
	defer func(before func(string)) { util.PageNote = before }(util.PageNote)
	util.PageNote = func(line string) { said = append(said, line) }
	out := filepath.Join(t.TempDir(), "out")
	o := Options{Trial: writeTrial(t, 1, oneCheck), Output: out, AllowReuse: true}
	doctor := "one"
	evaluateIt := func(o Options, lines int, about string) {
		t.Helper()
		said = nil
		h := hooks(0, fakeRun(passedAttempts(), nil))
		h.Doctor = func(string) (int, []string, error) { return 0, []string{"go 1.0 (ajx 0.0.0)", doctor}, nil }
		s := New(o, h)
		if code := s.Run(context.Background()); code != ExitPassed || len(said) != lines || !strings.Contains(strings.Join(said, "\n"), about) {
			t.Fatalf("exit %d, said %q, not %d with %q", code, said, lines, about)
		}
		if data, _ := os.ReadFile(filepath.Join(out, SummaryFile)); string(data) != s.Summary() {
			t.Fatalf("the summary is not what the job page gets:\n%s", data)
		}
	}
	add := func(name, words string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(out, name), string(data)+words)
	}
	holds := func(name, words string) {
		t.Helper()
		if data, _ := os.ReadFile(filepath.Join(out, name)); !strings.Contains(string(data), words) {
			t.Errorf("%s has no %q: %s", name, words, data)
		}
	}
	for _, doctor = range []string{"one", "two", "two", "three"} { // ready again, in other words
		evaluateIt(o, 0, "")
	}
	for _, file := range []struct{ name, first, second string }{{SummaryFile, "ci-summary.earlier.md", "ci-summary.earlier-2.md"},
		{DoctorFile, "ci-doctor.earlier.txt", "ci-doctor.earlier-2.txt"}} {
		add(file.name, "my words\n")
		evaluateIt(o, 1, file.name+" was changed after ajx noted it in ci-result.json. That version is kept as "+file.first)
		evaluateIt(o, 0, "")
		add(file.name, "more words\n")
		evaluateIt(o, 1, file.second)
		holds(file.first, "my words")
		holds(file.second, "more words")
	}

	// A run that finds nothing to check writes no ci-doctor.txt, and still knows the one that is there. So does a moved folder.
	data, _ := os.ReadFile(o.Trial)
	os.WriteFile(o.Trial, []byte(strings.Split(string(data), "[[verify]]")[0]), 0o644)
	os.RemoveAll(filepath.Join(out, "runs"))
	os.Remove(filepath.Join(out, "matrix-plan.json"))
	said = nil
	if code := New(o, mustNotRun(t)).Run(context.Background()); code == ExitPassed || len(said) > 0 {
		t.Fatalf("no checks: exit %d, said %q", code, said)
	}
	os.WriteFile(o.Trial, data, 0o644)
	os.Rename(out, out+"-moved")
	out += "-moved"
	o.Output = out
	evaluateIt(o, 0, "")

	// An older ajx noted nothing: its files are kept when the new ones differ, and nobody says that they were changed.
	result := filepath.Join(out, "ci-result.json")
	old := util.ReadMap(result)
	delete(old, "pages")
	util.WriteJSON(result, old)
	evaluateIt(o, 1, SummaryFile+" "+spec.NoNote) // what doctor said is the same
	evaluateIt(o, 0, "")

	// The result that a kill in the paid call leaves notes no ci-doctor.txt: the next evaluation must not call that file changed.
	doctor = "four"
	h := hooks(0, fakeRun(passedAttempts(), nil))
	h.Doctor = func(string) (int, []string, error) {
		data, _ := os.ReadFile(result)
		if text := string(data); !strings.Contains(text, SummaryFile+`": [`) || strings.Contains(text, DoctorFile+`": [`) {
			t.Errorf("the provisional result: %s", text)
		}
		return 0, []string{"go 1.0 (ajx 0.0.0)", doctor}, nil
	}
	New(o, h).Run(context.Background())

	// Words that cannot be moved aside stay where they are, and the verdict stands.
	if os.Getuid() == 0 {
		return
	}
	o.Result, o.JUnit = filepath.Join(t.TempDir(), "r.json"), filepath.Join(t.TempDir(), "j.xml")
	h = hooks(0, func(context.Context, util.M, runner.MatrixOpts, *runner.MatrixLock) (util.M, error) {
		add(SummaryFile, "last words\n")
		return nil, os.Chmod(out, 0o555)
	})
	defer os.Chmod(out, 0o755)
	var log []string
	o.Say = func(line string) { log = append(log, line) }
	if code := New(o, h).Run(context.Background()); code != ExitPassed || !strings.Contains(strings.Join(log, "\n"), "It was not replaced, because") {
		t.Errorf("a folder that cannot be written: exit %d, %q", code, log)
	}
	holds(SummaryFile, "last words")
}
