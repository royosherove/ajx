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
	stopAllConsoles = func(before func([]console.M)) ([]console.StopOutcome, error) {
		calls++
		before(consoles)
		results := make([]console.StopOutcome, len(consoles))
		for i, c := range consoles {
			results[i] = console.StopOutcome{Console: c, Outcome: "stopped"}
			if why, ok := c["test_why"].(string); ok { // a console this test wants reported as not stopped
				results[i].Outcome, results[i].Why = "failed", why
			} else if c["test_ended"] == true {
				results[i].Outcome = "ended"
			}
		}
		return results, nil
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
	// here/trials/mine is inside the current folder; herex only shares a name
	// prefix; here/lnk is a link that leads out; here/gone no longer exists.
	here, there := filepath.Join(root, "here"), filepath.Join(root, "there")
	mine, sibling, theirs := filepath.Join(here, "trials", "mine"), filepath.Join(root, "herex"), filepath.Join(there, "theirs")
	for _, d := range []string{mine, sibling, theirs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(theirs, filepath.Join(here, "lnk")); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(root, "via") // the current folder is reached through a link, as on macOS
	if err := os.Symlink(here, via); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "nowhere", "x"), filepath.Join(here, "dangling")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(via)
	gone := filepath.Join(via, "gone")
	fakeStopAll(t, []console.M{
		{"pid": 4242, "trial": filepath.Join(mine, "trial.toml"), "short": "mine"},
		{"pid": 77, "trial": filepath.Join(sibling, "trial.toml"), "short": "sibling"},
		{"pid": 78, "trial": filepath.Join(here, "lnk", "trial.toml"), "short": "linked"},
		{"pid": 79, "trial": filepath.Join(gone, "trial.toml"), "short": "gone"},
		{"pid": 80, "trial": filepath.Join(here, "dangling", "trial.toml"), "short": "dangling"},
		{"pid": 81, "trial": filepath.Join(here, "lnk") + "/../trial.toml", "short": "up from a link"},
	})
	want := "stopping 6 console(s):\n" +
		"  pid    4242  mine\n" +
		"  pid      77  sibling  (outside the current folder)\n" +
		"  pid      78  linked  (outside the current folder)\n" +
		"  pid      79  gone\n" +
		"  pid      80  dangling  (outside the current folder)\n" +
		"  pid      81  up from a link  (outside the current folder)\n" +
		"stopped 6 console(s); runs keep going\n"
	for _, word := range []string{"--all", "all"} {
		if code, out, _ := run(t, "console", "stop", word); code != 0 || out != want {
			t.Errorf("stop %s: code=%d\n%s\nwant:\n%s", word, code, out, want)
		}
	}
	code, out, _ := run(t, "console", "stop", "--all", "--json")
	doc := decode(t, out)
	list, _ := doc["consoles"].([]any)
	if code != 0 || doc["count"] != float64(6) || len(list) != 6 {
		t.Fatalf("--json: code=%d out=%s", code, out)
	}
	wantRows := []map[string]any{
		{"pid": float64(4242), "trial": filepath.Join(mine, "trial.toml"), "folder": mine, "other_folder": false},
		{"pid": float64(77), "trial": filepath.Join(sibling, "trial.toml"), "folder": sibling, "other_folder": true},
		{"pid": float64(78), "trial": filepath.Join(here, "lnk", "trial.toml"), "folder": theirs, "other_folder": true},
		{"pid": float64(79), "trial": filepath.Join(gone, "trial.toml"), "folder": filepath.Join(here, "gone"), "other_folder": false},
		{"pid": float64(80), "folder": filepath.Join(root, "nowhere", "x"), "other_folder": true},
		{"pid": float64(81), "folder": there, "other_folder": true},
	}
	for i, wantRow := range wantRows {
		row := list[i].(map[string]any)
		for k, v := range wantRow {
			if row[k] != v {
				t.Errorf("--json consoles[%d].%s = %v, want %v", i, k, row[k], v)
			}
		}
	}
}

func TestConsoleStopHelpComesBeforeAShortenedAll(t *testing.T) {
	offline(t)
	calls := fakeStopAll(t, nil)
	if code, out, _ := run(t, "console", "stop", "-h", "--al"); code != 0 || !strings.HasPrefix(out, "usage: ajx console stop") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	for _, args := range [][]string{{"console", "stop", "-hh", "--al"}, {"console", "stop", "--all", "-h", "--al"},
		{"console", "stop", "--all", "--he", "--json", "--a"}} {
		if code, out, _ := run(t, args...); code != 0 || !strings.HasPrefix(out, "usage: ajx console stop") || *calls != 0 {
			t.Fatalf("%v: code=%d out=%q calls=%d", args, code, out, *calls)
		}
	}
	if code, out, _ := run(t, "console", "stop", "--all", "--al", "-h"); code != 2 || out != "" || *calls != 0 { // the first one read wins
		t.Fatalf("--all --al -h: code=%d out=%q calls=%d", code, out, *calls)
	}
	for _, args := range [][]string{{"console", "--", "stop", "--al"}, {"--", "console", "stop", "--a"}, {"console", "--", "stop", "x", "--al"},
		{"console", "--", "stop", "--al", "--", "--all"}, {"console", "--", "stop", "--al", "--all"}, {"console", "--", "stop", "--a", "-h"}} {
		if code, out, _ := run(t, args...); code != 2 || out != "" || *calls != 0 {
			t.Fatalf("%v: code=%d out=%q calls=%d", args, code, out, *calls)
		}
	}
	if code, out, _ := run(t, "console", "stop", "--", "--al"); code == 0 || strings.Contains(out, "stopp") || *calls != 0 {
		t.Fatalf("-- --al: code=%d out=%q calls=%d", code, out, *calls)
	}
}

func TestConsoleStopAllWithNothingRunning(t *testing.T) {
	offline(t)
	fakeStopAll(t, nil)
	if code, out, _ := run(t, "console", "stop", "--all"); code != 0 || out != "no console was running\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestConsoleStopTakesAFileNamedAllForATrial(t *testing.T) {
	offline(t)
	calls := fakeStopAll(t, nil)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("all", []byte("[trial]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run(t, "console", "stop", "all"); code != 0 || out != "no console was running for this trial\n" || *calls != 0 {
		t.Fatalf("code=%d out=%q calls=%d", code, out, *calls)
	}
}

func TestConsoleStopAllSaysWhichConsolesWereNotStopped(t *testing.T) {
	offline(t)
	fakeStopAll(t, []console.M{
		{"pid": 4242, "trial": "/x/one/trial.toml", "short": "/x/one"},
		{"pid": 77, "trial": "/x/two/trial.toml", "short": "/x/two", "test_why": "the signal was refused"},
		{"pid": 78, "trial": "/x/three/trial.toml", "short": "/x/three", "test_ended": true},
		{"pid": 79, "trial": "/x/four/trial.toml", "short": "/x/four"},
	})
	code, out, errText := run(t, "console", "stop", "--all")
	wantErr := "console stop: pid 77 (/x/two) was not stopped: the signal was refused\n"
	if code != 1 || !strings.HasSuffix(out, "stopped 2 console(s); runs keep going\n1 console(s) had already ended\n") || errText != wantErr {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	code, out, errText = run(t, "console", "stop", "--all", "--json")
	if code != 1 || decode(t, out)["count"] != float64(4) || errText != wantErr {
		t.Fatalf("--json: code=%d out=%q err=%q", code, out, errText)
	}
}
