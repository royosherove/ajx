package util

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// `timeout` and a shell with job control give what they start a process group
// of its own. It ends with the command all the same, and nobody else does.
func TestAStoppedCommandTakesItsOtherGroupsAlong(t *testing.T) {
	child := "sh -c 'echo $$ > pid; exec sleep 617'"
	forms := map[string]string{
		// bash runs these: without a terminal dash has no `set -m`
		"own group":            "set -m; " + child + " & wait",
		"in the middle":        "set -m; (" + child + "; :) & wait; echo after",
		"its parent has ended": "set -m; (" + child + " &) & sleep 618",
	}
	if Which("timeout") != "" {
		forms["timeout"] = "echo a; timeout 300 " + child + "; echo b"
	}
	if runtime.GOOS == "linux" && Which("setsid") != "" {
		forms["own session"] = "setsid -w " + child + "; echo b"
	}
	other := exec.Command("sleep", "60")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	for name, command := range forms {
		for _, how := range []string{"stop", "time limit"} {
			t.Run(name+", "+how, func(t *testing.T) {
				dir, ctx, limit := t.TempDir(), context.Background(), time.Minute
				started := func() bool { text, _ := os.ReadFile(filepath.Join(dir, "pid")); return len(text) > 1 }
				if how == "stop" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					go func() {
						for i := 0; i < 600 && !started(); i++ {
							time.Sleep(20 * time.Millisecond)
						}
						cancel()
					}()
				} else {
					limit = 2 * time.Second
				}
				var strays []Stray
				res := RunShell(ctx, command, dir, limit, ShellOpts{Shell: "/bin/bash", Stray: func(s Stray) { strays = append(strays, s) }})
				if res["timed_out"] != (how == "time limit") || Truthy(res["interrupted"]) != (how == "stop") {
					t.Errorf("result %v", res)
				}
				if pid := leftPid(t, dir); stillThere(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL) // our own child's
					t.Errorf("%d runs on", pid)
				}
				if len(strays) > 0 {
					t.Errorf("strays %v", strays)
				}
			})
		}
	}
	if !stillThere(other.Process.Pid) {
		t.Error("a process of somebody else ended")
	}
}

func TestLeftoverStopReachesTheOtherGroups(t *testing.T) {
	dir := t.TempDir()
	var left []*Leftover
	RunShell(context.Background(), "set -m; sh -c 'echo $$ > pid; exec sleep 617' >/dev/null 2>&1 & while [ ! -s pid ]; do sleep 0.05; done",
		dir, time.Minute, ShellOpts{Shell: "/bin/bash", Left: func(l *Leftover) { left = append(left, l) }})
	pid := leftPid(t, dir)
	if len(left) != 1 || !stillThere(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("%d left; a child of a command that ended by itself stays until Stop", len(left))
	}
	if strays := left[0].Stop(); len(strays) > 0 || !goneSoon(pid) {
		t.Errorf("left running after Stop: %v", strays)
	}
}

// What must never be signalled: a session that is not the command's.
func TestSessionMembersRefusesItsOwnSession(t *testing.T) {
	for _, session := range []int{-1, 0, 1, sessionOf(0)} {
		if found, refused := sessionMembers(session, false); len(found)+len(refused) > 0 {
			t.Errorf("session %d: %d found, %v", session, len(found), refused)
		}
	}
}

func TestAStrayIsTheSameProcessOnly(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	s := strayOf(cmd.Process.Pid)
	if !s.Runs() || !strings.Contains(s.Name, "sleep") {
		t.Errorf("%+v runs", s)
	}
	if (Stray{PID: s.PID, ID: "1"}).Runs() {
		t.Error("another process with that number is not it")
	}
	if Suspended(s.PID) {
		t.Error("not suspended")
	}
	_ = cmd.Process.Signal(syscall.SIGSTOP)
	for i := 0; i < 100 && !Suspended(s.PID); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !Suspended(s.PID) || !s.Runs() {
		t.Error("suspended, and still there")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if s.Runs() || Suspended(s.PID) {
		t.Error("it has ended")
	}
}

// A version command that answers and leaves a child on its output.
func TestOutputDoesNotWaitForAChildThatHoldsIt(t *testing.T) {
	dir := t.TempDir()
	for _, how := range []string{"sleep 617", "exec sh -c 'trap \"\" TERM; exec sleep 617'"} {
		began := time.Now()
		text, err := Output(context.Background(), []string{"sh", "-c", "echo v1; (" + how + ") & echo $! > " + dir + "/pid"}, time.Minute, nil)
		if text != "v1" || err != nil || time.Since(began) > 15*time.Second {
			t.Errorf("%q %v after %v", text, err, time.Since(began))
		}
		if !goneSoon(leftPid(t, dir)) {
			t.Error("the child stays")
		}
	}
	if text, err := Output(context.Background(), []string{"sh", "-c", "echo v1; exit 3"}, time.Minute, nil); text != "v1" || err == nil {
		t.Errorf("a failed one: %q %v", text, err)
	}
}
