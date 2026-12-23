package console

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

func TestAClosedConsoleEndsItsReadinessCheck(t *testing.T) {
	d := newDemo(t, "0")
	file := filepath.Join(t.TempDir(), "doctor")
	t.Setenv("AJX_FAKE_DOCTOR_HANGS", file)
	s, err := newServer(d.trial, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	if _, _, err := s.app.route("POST", "/api/check", nil, nil); err != nil {
		t.Fatal(err)
	}
	doctor := waitPid(t, file)
	_ = syscall.Kill(doctor, syscall.SIGSTOP) // Ctrl-Z of a foreground console freezes doctor too
	if r := readiness(d.trial, ""); r["status"] != "checking" {
		t.Fatal(r)
	}
	began := time.Now()
	s.finish()
	if time.Since(began) > checkEnds {
		t.Fatal("a frozen doctor was killed: what it runs goes on")
	}
	if util.PidAlive(doctor) {
		t.Fatal("doctor goes on after the console closed")
	}
	entries, _ := readEntries(d.trial, 0)
	if last(entries, "check_stopped") == nil || readiness(d.trial, "")["status"] != "unknown" {
		t.Fatalf("not said: %v", entries)
	}
}

// After `kill -9` of a console its check goes on: the next one must not start
// a second beside it.
func TestACheckThatOutlivesItsConsoleHoldsUpTheNext(t *testing.T) {
	d := newDemo(t, "0")
	doctor := exec.Command("/bin/sleep", "60")
	if err := doctor.Start(); err != nil {
		t.Fatal(err)
	}
	since, _ := util.ProcessStart(doctor.Process.Pid)
	step := M{"name": "doctor", "pid": doctor.Process.Pid, "started": since, "at": util.Now()}
	write := func() {
		if err := writePrivate(readinessPath(d.trial), M{"status": "checking", "pid": 1 << 29, "started": "x", "step": step}); err != nil {
			t.Fatal(err)
		}
	}
	write()
	_, checkErr := check(nil, d.trial, "user")
	_, startErr := Start(d.trial, StartOpts{Actor: "user", Plan: *d.plan()})
	for _, err := range []error{checkErr, startErr} {
		if err == nil || !strings.Contains(err.Error(), "still runs (ajx doctor, pid ") {
			t.Fatal(err)
		}
	}
	if d.count("check_started") != 0 || readiness(d.trial, "")["status"] != "checking" {
		t.Fatal("a second check started, or the page does not show the first one")
	}
	step["started"] = "another boot:1" // the number belongs to somebody else now
	write()
	if err := otherCheck(d.trial); err != nil || readiness(d.trial, "")["status"] != "unknown" {
		t.Fatal(err)
	}
	// An older ajx left it at every close during a check, with its time as started_at.
	old := M{"status": "checking", "pid": doctor.Process.Pid, "started_at": "2026-01-01T00:00:00.000Z"}
	if err := writePrivate(readinessPath(d.trial), old); err != nil {
		t.Fatal(err)
	}
	if err := otherCheck(d.trial); err != nil {
		t.Fatal(err)
	}
	step["started"] = since
	write()
	_ = doctor.Process.Kill()
	_ = doctor.Wait()
	if _, err := check(nil, d.trial, "user"); err != nil {
		t.Fatal(err)
	}
}

func waitPid(t *testing.T, file string) int {
	t.Helper()
	for i := 0; i < 1000; i++ {
		data, _ := os.ReadFile(file)
		if pid, ok := intOf(string(data)); ok && pid > 1 {
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no pid")
	return 0
}
