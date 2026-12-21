package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/console"
)

// `console open --foreground` goes on as `ajx console serve <absolute trial>
// --port N --foreground`, so the process table names the real trial in every
// spelling of the folder. The stand-in records the command and starts nothing.
func TestConsoleOpenForegroundServesUnderAnAbsoluteTrialPath(t *testing.T) {
	offline(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	trial, err := console.CopyDemo(filepath.Join(base, "my trials", "x"), false)
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	saved := execProgram
	execProgram = func(argv []string) error { got = append(got, argv); return nil }
	t.Cleanup(func() { execProgram = saved })
	cases := []struct {
		cwd  string
		args []string
		tail []string
	}{
		{filepath.Dir(trial), []string{"open", ".", "--foreground"}, []string{"--port", "0", "--foreground", "--open"}},
		{base, []string{"open", "my trials/x", "--foreground", "--no-open"}, []string{"--port", "0", "--foreground"}},
		{base, []string{"open", "--foreground", "my trials/x/trial.toml", "--no-open"}, []string{"--port", "0", "--foreground"}},
		{filepath.Join(base, "my trials"), []string{"open", "--no-open", "--port", "7123", "--foreground", "x"},
			[]string{"--port", "7123", "--foreground"}},
		{base, []string{"my trials/x/../x", "--foreground", "--no-open"}, []string{"--port", "0", "--foreground"}},
	}
	for _, c := range cases {
		t.Chdir(c.cwd)
		got = nil
		code, out, errText := run(t, append([]string{"console"}, c.args...)...)
		if code != 0 || out != "" || errText != "" || len(got) != 1 {
			t.Fatalf("%v: code=%d out=%q err=%q commands=%v", c.args, code, out, errText, got)
		}
		argv := got[0]
		want := append([]string{"console", "serve", trial}, c.tail...)
		if len(argv) != len(want)+1 || !reflect.DeepEqual(argv[1:], want) {
			t.Errorf("%v in %s: became %q, want ... %q", c.args, c.cwd, argv, want)
		}
	}
	// No trial there: nothing is started, and the command says so.
	got = nil
	code, _, errText := run(t, "console", "open", "nowhere", "--foreground")
	if code != 2 || len(got) != 0 || !strings.Contains(errText, "trial file not found") {
		t.Fatalf("missing trial: code=%d err=%q commands=%v", code, errText, got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(trial), console.StateDirName, "server.json")); err == nil {
		t.Fatal("a server file was written though nothing was started")
	}
}
