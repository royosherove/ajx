package util

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// test_left_worker.py has the same cases.
func TestTheNextLaunchDropsTheNotesOfWhatHasEnded(t *testing.T) {
	was := LeftDir
	LeftDir = t.TempDir()
	t.Cleanup(func() { LeftDir = was })
	over, runs := exec.Command("true"), exec.Command("sleep", "300")
	for _, cmd := range []*exec.Cmd{over, runs} {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	_ = over.Wait()
	defer func() { _ = runs.Process.Kill(); _ = runs.Wait() }()
	host, _ := os.Hostname()
	path := filepath.Join(leftFolder(), LeftName("/out", "x"))
	for what, c := range map[string]struct {
		pid       int
		host      string
		container *LeftContainer
		stays     bool
	}{
		"ended":                {over.Process.Pid, host, nil, false},
		"runs":                 {runs.Process.Pid, host, nil, true},
		"ended in a container": {over.Process.Pid, host, &LeftContainer{ID: strings.Repeat("c", 64)}, true},
		"on another machine":   {over.Process.Pid, "elsewhere", nil, true},
	} {
		data, _ := json.Marshal(LeftRecord{ProcessRecord: ProcessRecord{Version: 1, PID: c.pid, Host: c.host, Token: strings.Repeat("a", 64), Socket: "/nowhere/control.sock"}, Container: c.container})
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		dropEndedCopies()
		if _, err := os.Stat(path); (err == nil) != c.stays {
			t.Errorf("%s: stays %v, want %v", what, err == nil, c.stays)
		}
	}
}
