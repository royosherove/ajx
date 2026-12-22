package util

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stillThere: the pid runs and is no zombie (ps, the same on Linux and macOS).
func stillThere(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func leftPid(t *testing.T, dir string) int {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, "pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || pid <= 1 {
		t.Fatalf("the background child never started: %v", err)
	}
	return pid
}

func goneSoon(pid int) bool {
	for i := 0; i < 100 && stillThere(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return !stillThere(pid)
}

func TestRunShellAnswersWithTheCommandsOwnExitCode(t *testing.T) {
	for name, c := range map[string]struct {
		run  string
		code int64
		most time.Duration
	}{
		"holds the output": {"echo out; sleep 619 & echo $! > pid; exit 7", 7, 15 * time.Second},
		"keeps logging":    {"echo out; (while :; do echo log >&2; sleep 0.05; done) & echo $! > pid", 0, 15 * time.Second},
		"output elsewhere": {"echo out; sleep 619 >/dev/null 2>&1 & echo $! > pid", 0, 4 * time.Second},
		"ignores TERM": {"echo out; (trap '' TERM; echo > ready; while :; do sleep 0.2; done) >/dev/null 2>&1 & echo $! > pid; " +
			"while [ ! -e ready ]; do sleep 0.05; done", 0, 4 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			var left []*Leftover
			began := time.Now()
			res := RunShell(context.Background(), c.run, dir, time.Minute, ShellOpts{Left: func(l *Leftover) { left = append(left, l) }})
			if took := time.Since(began); took > c.most {
				t.Errorf("it took %v", took)
			}
			pid := leftPid(t, dir)
			if res["exit_code"] != c.code || res["timed_out"] != false || len(left) != 1 {
				t.Errorf("code %v timed out %v, %d left", res["exit_code"], res["timed_out"], len(left))
			}
			if name != "output elsewhere" && name != "ignores TERM" && res["stdout"] != "out\n" {
				t.Errorf("stdout %q", res["stdout"])
			}
			time.Sleep(500 * time.Millisecond)
			if !stillThere(pid) {
				t.Error("a later command could not use it")
			}
			for _, l := range left {
				l.Stop()
			}
			if !goneSoon(pid) {
				t.Error("left running after Stop")
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
	}
}

func TestRunShellStopWhileAChildHoldsTheOutput(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(time.Second, cancel)
	res := RunShell(ctx, "sleep 619 & echo $! > pid", dir, time.Minute, ShellOpts{})
	if res["interrupted"] != true {
		t.Errorf("not a stop: %v", res)
	}
	if pid := leftPid(t, dir); !goneSoon(pid) {
		t.Error("left running after the stop")
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// Only the group ajx made for the command is signalled: a process of ajx's own
// group and one in a session of its own go on, also while Stop has to use KILL.
func TestLeftoverSignalsOnlyTheCommandsGroup(t *testing.T) {
	t.Parallel()
	var others []int
	for _, attr := range []*syscall.SysProcAttr{nil, {Setsid: true}} {
		other := exec.Command("sleep", "60")
		other.SysProcAttr = attr
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
		others = append(others, other.Process.Pid)
	}
	dir := t.TempDir()
	var left []*Leftover
	RunShell(context.Background(), "(trap '' TERM; echo > ready; while :; do sleep 0.2; done) >/dev/null 2>&1 & echo $! > pid; "+
		"while [ ! -e ready ]; do sleep 0.05; done", dir, time.Minute, ShellOpts{Left: func(l *Leftover) { left = append(left, l) }})
	pid := leftPid(t, dir)
	if len(left) != 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("%d left", len(left))
	}
	group, err := syscall.Getpgid(pid)
	if err != nil || group != left[0].pid || group == syscall.Getpgrp() {
		t.Errorf("the child is in group %d (%v), Leftover signals %d, ajx is in %d", group, err, left[0].pid, syscall.Getpgrp())
	}
	left[0].Stop()
	if !goneSoon(pid) {
		t.Error("left running after Stop")
	}
	for _, other := range others {
		if !stillThere(other) {
			t.Errorf("a process outside the group ended: %d", other)
		}
	}
}

func TestLeftoverForgetsAnEmptyGroup(t *testing.T) {
	var left []*Leftover
	RunShell(context.Background(), "sleep 1 >/dev/null 2>&1 &", t.TempDir(), time.Minute,
		ShellOpts{Left: func(l *Leftover) { left = append(left, l) }})
	RunShell(context.Background(), "true", t.TempDir(), time.Minute,
		ShellOpts{Left: func(l *Leftover) { left = append(left, l) }})
	if len(left) != 1 {
		t.Fatalf("%d left, want the one with a child", len(left))
	}
	for i := 0; i < 100; i++ {
		left[0].mu.Lock()
		over := left[0].over && left[0].empty
		left[0].mu.Unlock()
		if over {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("the watch did not notice that the group is empty")
}

// slowOn is a watcher that needs a while for the piece that holds a word.
type slowOn struct {
	word string
	wait time.Duration
}

func (s slowOn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(s.word)) {
		time.Sleep(s.wait)
	}
	return len(p), nil
}

func TestTheTimeOfTheWatcherIsNotTheCommands(t *testing.T) {
	t.Parallel()
	res := RunShell(context.Background(), "echo slow; sleep 0.2; echo more", t.TempDir(), 2*time.Second,
		ShellOpts{Watch: slowOn{"slow", 2500 * time.Millisecond}})
	if res["exit_code"] != int64(0) || res["timed_out"] != false || res["stdout"] != "slow\nmore\n" {
		t.Errorf("%v", res)
	}
}

func TestOutputBehindASlowWatcherIsStillRead(t *testing.T) {
	t.Parallel()
	res := RunShell(context.Background(), "echo slow; sleep 0.2; echo the end", t.TempDir(), time.Minute,
		ShellOpts{Watch: slowOn{"slow", 5500 * time.Millisecond}})
	if res["stdout"] != "slow\nthe end\n" || res["output_held_open"] != nil {
		t.Errorf("%v", res)
	}
}

func TestWatcherClock(t *testing.T) {
	for _, c := range []struct {
		piece    int
		from, to time.Duration
	}{
		{10, 900 * time.Millisecond, 5 * time.Second}, // the second it blocks does not count
		{100, 0, 900 * time.Millisecond},              // more than the command can have written: it counts
	} {
		w := &Watcher{W: slowOn{"x", time.Second}}
		began := time.Now()
		over, stop := w.After(200*time.Millisecond, 50)
		go func() { _, _ = io.WriteString(w, strings.Repeat("x", c.piece)) }()
		<-over
		stop()
		if took := time.Since(began); took < c.from || took > c.to {
			t.Errorf("%d bytes: over after %v", c.piece, took)
		}
	}
}
