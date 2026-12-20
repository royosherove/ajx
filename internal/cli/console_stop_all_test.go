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
	t.Chdir(via)
	gone := filepath.Join(via, "gone")
	fakeStopAll(t, []console.M{
		{"pid": 4242, "trial": filepath.Join(mine, "trial.toml"), "short": "mine"},
		{"pid": 77, "trial": filepath.Join(sibling, "trial.toml"), "short": "sibling"},
		{"pid": 78, "trial": filepath.Join(here, "lnk", "trial.toml"), "short": "linked"},
		{"pid": 79, "trial": filepath.Join(gone, "trial.toml"), "short": "gone"},
	})
	want := "stopping 4 console(s):\n" +
		"  pid    4242  mine\n" +
		"  pid      77  sibling  (outside the current folder)\n" +
		"  pid      78  linked  (outside the current folder)\n" +
		"  pid      79  gone\n" +
		"stopped 4 console(s); runs keep going\n"
	for _, word := range []string{"--all", "all"} {
		if code, out, _ := run(t, "console", "stop", word); code != 0 || out != want {
			t.Errorf("stop %s: code=%d\n%s\nwant:\n%s", word, code, out, want)
		}
	}
	code, out, _ := run(t, "console", "stop", "--all", "--json")
	doc := decode(t, out)
	list, _ := doc["consoles"].([]any)
	if code != 0 || doc["count"] != float64(4) || len(list) != 4 {
		t.Fatalf("--json: code=%d out=%s", code, out)
	}
	wantRows := []map[string]any{
		{"pid": float64(4242), "trial": filepath.Join(mine, "trial.toml"), "folder": mine, "other_folder": false},
		{"pid": float64(77), "trial": filepath.Join(sibling, "trial.toml"), "folder": sibling, "other_folder": true},
		{"pid": float64(78), "trial": filepath.Join(here, "lnk", "trial.toml"), "folder": theirs, "other_folder": true},
		{"pid": float64(79), "trial": filepath.Join(gone, "trial.toml"), "folder": filepath.Join(here, "gone"), "other_folder": false},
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
