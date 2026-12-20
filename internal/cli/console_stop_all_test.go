package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/console"
)

// fakeStopAll stands in for console.StopAll: it hands the given list to the
// command and stops nothing, so these tests never touch a real console.
func fakeStopAll(t *testing.T, consoles []console.M) *int {
	t.Helper()
	calls := 0
	saved := stopAllConsoles
	stopAllConsoles = func(before func([]console.M)) int {
		calls++
		before(consoles)
		return len(consoles)
	}
	t.Cleanup(func() { stopAllConsoles = saved })
	return &calls
}

func TestConsoleStopAllMustBeWrittenInFull(t *testing.T) {
	offline(t)
	calls := fakeStopAll(t, nil)
	for _, short := range []string{"--al", "--a", "--al=1"} {
		code, out, errText := run(t, "console", "stop", short)
		typed, _, _ := strings.Cut(short, "=")
		want := "ajx console stop: error: argument --all: write it in full; " + typed + " is not accepted\n"
		if code != 2 || out != "" || !strings.HasSuffix(errText, want) {
			t.Errorf("%s: code=%d out=%q err=%q", short, code, out, errText)
		}
	}
	if code, out, _ := run(t, "console", "stop", "--json", "--al"); code != 2 || out != "" {
		t.Errorf("--json --al: code=%d out=%q", code, out)
	}
	if *calls != 0 {
		t.Fatalf("a shortened flag reached the stop %d time(s)", *calls)
	}
	// Shortened flags stay accepted everywhere else, also next to --all.
	if code, out, _ := run(t, "console", "stop", "--all", "--js"); code != 0 || decode(t, out)["count"] != float64(0) {
		t.Errorf("--all --js: code=%d out=%q", code, out)
	}
	if code, out, _ := run(t, "version", "--js"); code != 0 || decode(t, out)["version"] == nil {
		t.Errorf("version --js: code=%d out=%q", code, out)
	}
	if *calls != 1 {
		t.Fatalf("the full flag reached the stop %d time(s)", *calls)
	}
}

func TestConsoleStopAllSaysWhatItStopsFirst(t *testing.T) {
	offline(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	here, there := filepath.Join(root, "here"), filepath.Join(root, "there")
	for _, d := range []string{filepath.Join(here, "trials", "mine"), filepath.Join(there, "theirs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(here)
	mine, theirs := filepath.Join(here, "trials", "mine"), filepath.Join(there, "theirs")
	fakeStopAll(t, []console.M{
		{"pid": 4242, "trial": filepath.Join(mine, "trial.toml"), "short": mine},
		{"pid": 77, "trial": filepath.Join(theirs, "trial.toml"), "short": theirs},
	})
	want := "stopping 2 console(s):\n" +
		"  pid    4242  " + mine + "\n" +
		"  pid      77  " + theirs + "  (outside the current folder)\n" +
		"stopped 2 console(s); runs keep going\n"
	for _, word := range []string{"--all", "all"} {
		if code, out, _ := run(t, "console", "stop", word); code != 0 || out != want {
			t.Errorf("stop %s: code=%d\n%s\nwant:\n%s", word, code, out, want)
		}
	}
	code, out, _ := run(t, "console", "stop", "--all", "--json")
	doc := decode(t, out)
	list, _ := doc["consoles"].([]any)
	if code != 0 || doc["count"] != float64(2) || len(list) != 2 {
		t.Fatalf("--json: code=%d out=%s", code, out)
	}
	first, second := list[0].(map[string]any), list[1].(map[string]any)
	if first["pid"] != float64(4242) || first["folder"] != mine || first["other_folder"] != false ||
		first["trial"] != filepath.Join(mine, "trial.toml") ||
		second["pid"] != float64(77) || second["folder"] != theirs || second["other_folder"] != true {
		t.Fatalf("--json consoles: %v", list)
	}
}

func TestConsoleStopAllWithNothingRunning(t *testing.T) {
	offline(t)
	fakeStopAll(t, nil)
	if code, out, _ := run(t, "console", "stop", "--all"); code != 0 || out != "no console was running\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
}
