package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `ajx console demo DIR --finished` gives a finished simulated trial with no
// person pressing Start: its `since` view and report files are there to read.
func TestConsoleDemoFinishedGivesAFinishedTrialToRead(t *testing.T) {
	offline(t)
	opened := ""
	old := openConsole
	openConsole = func(trial string, _ consoleOpenOpts) (int, error) { opened = trial; return 0, nil }
	defer func() { openConsole = old }()
	// The command reports resolved paths; a temporary folder can sit behind a link (macOS /var).
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, "demo")
	code, out, errText := run(t, "console", "demo", dir, "--finished", "--no-open")
	if code != 0 || opened != filepath.Join(dir, "trial.toml") {
		t.Fatalf("code=%d opened=%q out=%q err=%q", code, opened, out, errText)
	}
	reports := filepath.Join(dir, "ajx-reports", "orders-cli", "console-demo")
	if !strings.Contains(out, "Ran it to the end without pauses. Reports: "+filepath.Join(reports, "index.html")+"\n") {
		t.Errorf("out=%q", out)
	}
	for _, name := range []string{"index.html", "runs/demo-r1/report.html", "runs/demo-r1/asks.md"} {
		if _, err := os.Stat(filepath.Join(reports, name)); err != nil {
			t.Errorf("missing %s", name)
		}
	}
	code, out, _ = run(t, "console", "since", dir, "--cursor", "0")
	doc := decode(t, out)
	if code != 0 || !strings.HasPrefix(doc["headline"].(string), "1 of 1 attempts finished; demo-r1: succeeded") {
		t.Errorf("since: %d %v", code, doc["headline"])
	}
	// A run that did not finish cleanly exits non-zero and opens nothing.
	os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "cmp"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	opened = ""
	code, out, errText = run(t, "console", "demo", filepath.Join(t.TempDir(), "demo"), "--finished", "--no-open")
	if code != 2 || opened != "" || strings.Contains(out, "Ran it") || !strings.Contains(errText, "did not finish cleanly (demo-r1: verified failed)") {
		t.Errorf("unclean run: code=%d opened=%q out=%q err=%q", code, opened, out, errText)
	}
	os.Remove(filepath.Join(os.Getenv("HOME"), "bin", "cmp"))
	// Without the flag nothing runs.
	plain := filepath.Join(t.TempDir(), "demo")
	if code, out, _ = run(t, "console", "demo", plain, "--no-open"); code != 0 || strings.Contains(out, "Ran it") {
		t.Errorf("plain demo: %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(plain, "ajx-reports")); err == nil {
		t.Error("plain demo ran")
	}
}
