package console

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// standIn starts a process this test owns and reports whether it is still
// running. argv[0] is run as given, so a script named `ajx` can stand in for
// a console that does not answer.
func standIn(t *testing.T, argv ...string) (int, func() bool) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	hold, err := cmd.StdinPipe() // the stand-in script blocks reading this
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		hold.Close()
		_ = cmd.Process.Kill()
		<-done
	})
	return cmd.Process.Pid, func() bool {
		select {
		case <-done:
			return false
		case <-time.After(300 * time.Millisecond):
			return true
		}
	}
}

// deadPort is a loopback port nothing listens on.
func deadPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeServerFile(t *testing.T, trial string, info M) string {
	t.Helper()
	path := serverPath(trial)
	if err := writePrivate(path, info); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustBeRefused(t *testing.T, trial string, pid int) {
	t.Helper()
	ok, err := StopConsole(trial)
	if ok || err == nil {
		t.Fatalf("stop said %v, %v; want a refusal", ok, err)
	}
	for _, want := range []string{"process " + itoa(pid), "not this trial's console", "No signal was sent"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not say %q", err.Error(), want)
		}
	}
	if exists(serverPath(trial)) {
		t.Fatal("the stale server.json is still there")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestStopNeverSignalsAnUnrelatedProcessNamedByAStaleFile(t *testing.T) {
	d := newDemo(t, "0")
	pid, running := standIn(t, "sleep", "60")
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	mustBeRefused(t, d.trial, pid)
	if !running() {
		t.Fatal("the unrelated process was signalled")
	}
	if ok, err := StopConsole(d.trial); ok || err != nil {
		t.Fatalf("second stop %v %v", ok, err)
	}
}

func TestStopNeverSignalsWhenTheFileNamesNoUsableProcess(t *testing.T) {
	saved := terminate
	defer func() { terminate = saved }()
	var sent []int
	terminate = func(pid int) error { sent = append(sent, pid); return nil }
	d := newDemo(t, "0")
	path := serverPath(d.trial)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{
		"missing":      "",
		"empty":        "",
		"garbled":      `{"pid": 12`,
		"a list":       `[1, 2]`,
		"no pid":       `{"port": 1}`,
		"pid zero":     `{"pid": 0, "port": 1, "token": "x"}`,
		"pid one":      `{"pid": 1, "port": 1, "token": "x"}`,
		"pid negative": `{"pid": -1, "port": 1, "token": "x"}`,
		"pid group":    `{"pid": -` + itoa(os.Getpid()) + `, "port": 1, "token": "x"}`,
		"pid huge":     `{"pid": ` + itoa(1<<32+os.Getpid()) + `, "port": 1, "token": "x"}`,
		"pid text":     `{"pid": "soon", "port": 1, "token": "x"}`,
		"pid gone":     `{"pid": ` + itoa(gone.Process.Pid) + `, "port": 1, "token": "x"}`,
	}
	for name, text := range texts {
		os.Remove(path)
		if name != "missing" {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := StopConsole(d.trial); ok || err != nil {
			t.Fatalf("%s: stop said %v, %v", name, ok, err)
		}
		if exists(path) {
			t.Fatalf("%s: server.json is still there", name)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("signalled %v", sent)
	}
}

func TestStopFindsTheConsoleThroughASymlinkedFolder(t *testing.T) {
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	link := filepath.Join(d.tmp, "link")
	if err := os.Symlink(filepath.Dir(d.trial), link); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(link); !ok || err != nil {
		t.Fatalf("stop through the link %v %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console still runs")
	}
}

// stopOwn ends a console this test started, when the test failed before stopping it.
func stopOwn(pid int) {
	if waitSpawned(pid, 0) {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
}

// fakeAjx is a script named `ajx` that waits on its input, so its command line
// reads like a console server's while nothing answers on any port.
func fakeAjx(t *testing.T) string {
	t.Helper()
	path := filepath.Join(resolvePath(t.TempDir()), "ajx")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nread line\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStopStillStopsAConsoleThatDoesNotAnswer(t *testing.T) {
	d := newDemo(t, "0")
	pid, running := standIn(t, fakeAjx(t), "console", "serve", d.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, d.trial) })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop %v %v", ok, err)
	}
	if running() {
		t.Fatal("the silent console still runs")
	}
}

func TestStopLeavesASilentConsoleOfAnotherTrialAlone(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	pid, running := standIn(t, fakeAjx(t), "console", "serve", other.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, other.trial) })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	mustBeRefused(t, d.trial, pid)
	if !running() {
		t.Fatal("another trial's console was signalled")
	}
}

func TestStopLeavesAnotherFoldersAnsweringConsoleAlone(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(other.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	copied, err := os.ReadFile(serverPath(other.trial)) // as after `cp -r` of a folder with a live console
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath(d.trial), copied, 0o600); err != nil {
		t.Fatal(err)
	}
	mustBeRefused(t, d.trial, pid)
	if ServerInfo(other.trial) == nil {
		t.Fatal("the other folder's console was stopped")
	}
	if ok, err := StopConsole(other.trial); !ok || err != nil {
		t.Fatalf("stop of the real one %v %v", ok, err)
	}
}

func TestStopStopsTheConsoleOfAFolderMovedAfterItStarted(t *testing.T) {
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	moved := filepath.Join(d.tmp, "moved")
	if err := os.Rename(filepath.Dir(d.trial), moved); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(moved); !ok || err != nil {
		t.Fatalf("stop after the move %v %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console still runs")
	}
}
