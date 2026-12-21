package cli

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/console"
)

// A stale server.json that names a process this test started (a stand-in for
// any unrelated process): the command sends no signal, says so and exits 2.
func TestConsoleStopRefusesAProcessThatIsNotTheConsole(t *testing.T) {
	offline(t)
	trial, err := console.CopyDemo(filepath.Join(t.TempDir(), "demo"), false)
	if err != nil {
		t.Fatal(err)
	}
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = sleeper.Wait(); close(done) }()
	t.Cleanup(func() { _ = sleeper.Process.Kill(); <-done })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	file := filepath.Join(console.StateDir(trial), "server.json")
	text := fmt.Sprintf(`{"pid": %d, "port": %d, "token": "old"}`, sleeper.Process.Pid, port)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errText := run(t, "console", "stop", filepath.Dir(trial))
	want := fmt.Sprintf("named process %d, which is not this trial's console. No signal was sent and the stale file was removed.", sleeper.Process.Pid)
	if code != 2 || out != "" || !strings.HasPrefix(errText, "console: ") || !strings.Contains(errText, want) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
	select {
	case <-done:
		t.Fatal("the unrelated process was signalled")
	case <-time.After(300 * time.Millisecond):
	}
	code, out, _ = run(t, "console", "stop", filepath.Dir(trial))
	if code != 0 || out != "no console was running for this trial\n" {
		t.Fatalf("second stop: code=%d out=%q", code, out)
	}
}
