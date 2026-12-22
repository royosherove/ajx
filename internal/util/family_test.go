package util

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Each shape writes the pids it starts to the file "pids" in its folder.
var familyShapes = map[string]string{
	"session":  `python3 -c 'import os,time; os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"stubborn": `python3 -c 'import os,signal,time; signal.signal(15,signal.SIG_IGN); os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"nohup":    `nohup sleep 600 >/dev/null 2>&1 & echo $! >> pids`,
	"bare":     `env -i "$(command -v python3)" -c 'import os,time; os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"daemon": `python3 -c '
import os,time
os.setsid()
if os.fork() == 0:
    open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)
time.sleep(1.5)' &`,
}

func notedPids(t *testing.T, root string) (pids []int) {
	t.Helper()
	for _, line := range strings.Fields(readText(filepath.Join(root, "pids"))) {
		pid, err := strconv.Atoi(line)
		if err != nil || pid <= 1 {
			t.Fatalf("not a pid: %q", line)
		}
		pids = append(pids, pid)
	}
	return pids
}

func readText(path string) string { data, _ := os.ReadFile(path); return string(data) }

func running(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func TestNoDescendantOutlivesTheWorker(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	for _, mode := range []string{"1", "follow"} { // follow: as on macOS, by parent links
		t.Run(mode, func(t *testing.T) { // its shapes run side by side and end before the mode changes
			defer func(old string) { guardMode = old }(guardMode)
			guardMode = mode
			t.Run("shapes", func(t *testing.T) { endShapes(t, mode) })
		})
	}
}

func endShapes(t *testing.T, mode string) {
	for name, shape := range familyShapes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, record, opts := recordedFixture(t)
			opts.Env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": root}
			opts.Grace = 100 * time.Millisecond
			alike := exec.Command("sleep", "600") // the person's own, same words
			alike.Dir, alike.SysProcAttr = root, &syscall.SysProcAttr{Setsid: true}
			if err := alike.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = alike.Process.Kill(); _ = alike.Wait() }()
			res, err := RunStreaming(WithProcessRecord(context.Background(), record),
				[]string{"/bin/sh", "-c", shape + "\nwhile ! test -s pids; do sleep 0.1; done; sleep 1.5; exit 7"}, root,
				filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts)
			if err != nil || Int(res["exit_code"], 0) != 7 {
				t.Fatalf("%v %v %s", res, err, readText(filepath.Join(root, "err")))
			}
			pids := notedPids(t, root)
			if len(pids) != 1 || !running(pids[0]) {
				t.Fatalf("what the worker left must stay up for the checks: %v", pids)
			}
			if err := StopRecordedProcess(record); err != nil {
				t.Fatal(err)
			}
			if running(pids[0]) {
				_ = syscall.Kill(pids[0], syscall.SIGKILL)
				t.Fatal("a process of the worker is left")
			}
			if !running(alike.Process.Pid) {
				t.Fatal("a process that is not the worker's was ended")
			}
			if want := runtime.GOOS == "linux" && mode == "1"; RecordedFamilyEnded(record) != want {
				t.Fatalf("proof %v, want %v", !want, want)
			}
		})
	}
}

func TestAKilledOwnerIsNotCalledConfirmed(t *testing.T) {
	root, record, opts := recordedFixture(t)
	if _, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/echo", "ok"}, root,
		filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	var rec ProcessRecord
	if err := readProcessJSON(record, &rec); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(rec.PID, syscall.SIGKILL) // this test's own owner process
	if err := StopRecordedProcess(record); err != nil {
		t.Fatal(err)
	}
	if RecordedFamilyEnded(record) {
		t.Fatal("no owner said so")
	}
	_ = os.RemoveAll(filepath.Dir(rec.Socket))
}

func TestTheOwnersLastWordCountsWhateverTheMachineIsCalled(t *testing.T) {
	for _, token := range []string{strings.Repeat("a", 64), strings.Repeat("b", 64)} {
		root := t.TempDir()
		folder := filepath.Join(root, ".ajx-worker-x")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		record := filepath.Join(root, "process.json")
		// The recorded pid now belongs to somebody else: this test itself.
		rec := ProcessRecord{Version: 1, PID: os.Getpid(), Host: "old-name.invalid", Token: strings.Repeat("a", 64),
			Socket: filepath.Join(folder, "control.sock")}
		if err := writeProcessJSON(record, rec); err != nil {
			t.Fatal(err)
		}
		if err := writeProcessJSON(filepath.Join(folder, "ended.json"), M{"descendants": "none", "token": token}); err != nil {
			t.Fatal(err)
		}
		known := token == rec.Token
		if err := StopRecordedProcess(record); (err == nil) != known || RecordedFamilyEnded(record) != known {
			t.Fatalf("token known %v: %v", known, err)
		}
	}
}

// Following looks at the start and then twice a second: here the child starts
// after one look, and the stop comes before the next.
func TestAChildThatJustStartedIsEndedToo(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	for _, mode := range []string{"1", "follow"} {
		t.Run(mode, func(t *testing.T) {
			defer func(old string) { guardMode = old }(guardMode)
			guardMode = mode
			root, record, opts := recordedFixture(t)
			opts.Env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": root}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for i := 0; i < 6000 && readText(filepath.Join(root, "pids")) == ""; i++ {
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
			}()
			if _, err := RunStreaming(WithProcessRecord(ctx, record), []string{"/bin/sh", "-c", "sleep 0.25; " + familyShapes["session"] + "\nsleep 600"},
				root, filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); !Interrupted(err) {
				t.Fatal(err)
			}
			for _, pid := range notedPids(t, root) {
				if running(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the child is left")
				}
			}
		})
	}
}
