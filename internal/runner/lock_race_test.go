package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// pythonCoordinator runs the Python twin's real acquire_lock in its own
// process and holds it up once, at the named step, until released.
const pythonCoordinator = `
import os, sys, time
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from ajx import runner
out, ctl, pause = sys.argv[2], Path(sys.argv[3]), sys.argv[4]
seen = []
def hold():
    (ctl / "reached").write_text("")
    while not (ctl / "go").exists():
        time.sleep(0.01)
if pause == "record read":
    real_read = runner.read_json
    def read(path, default=None):
        value = real_read(path, default)
        if Path(path).name == ".lock" and not seen:
            seen.append(1)
            hold()
        return value
    runner.read_json = read
if pause == "before write":
    real_fdopen = os.fdopen
    def fdopen(*args, **kwargs):
        if not seen:
            seen.append(1)
            hold()
        return real_fdopen(*args, **kwargs)
    os.fdopen = fdopen
try:
    lock = runner.acquire_lock(out)
except runner.LockedError as problem:
    (ctl / "result.tmp").write_text("refused: %s" % problem)
    os.replace(ctl / "result.tmp", ctl / "result")
    sys.exit(0)
(ctl / "result.tmp").write_text("held %d" % os.getpid())
os.replace(ctl / "result.tmp", ctl / "result")
while not (ctl / "finish").exists():
    time.sleep(0.01)
runner.release_lock(lock)
`

type pyCoordinator struct {
	t   *testing.T
	ctl string
	cmd *exec.Cmd
}

func startPythonCoordinator(t *testing.T, out, pause string) *pyCoordinator {
	t.Helper()
	python := os.Getenv("AJX_PYTHON")
	if python == "" {
		python, _ = exec.LookPath("python3")
	}
	if python == "" || exec.Command(python, "-c", "import tomllib, fcntl").Run() != nil {
		t.Skip("needs python3 3.11+ (set AJX_PYTHON) to run the Python twin beside the Go lock")
	}
	lib, err := filepath.Abs(filepath.Join("..", "..", "skills", "ajx", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	p := &pyCoordinator{t: t, ctl: t.TempDir()}
	p.cmd = exec.Command(python, "-I", "-c", pythonCoordinator, lib, out, p.ctl, pause)
	p.cmd.Stderr = os.Stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.signal("go")
		p.signal("finish")
		p.cmd.Wait()
	})
	p.wait("reached")
	return p
}

func (p *pyCoordinator) signal(name string) {
	os.WriteFile(filepath.Join(p.ctl, name), nil, 0o600)
}

func (p *pyCoordinator) wait(name string) string {
	p.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(filepath.Join(p.ctl, name)); err == nil {
			return string(data)
		}
	}
	p.t.Fatalf("the Python coordinator never wrote %q", name)
	return ""
}

// oneHolder lets the Go lock try while the Python coordinator is held up,
// lets Python go on, and requires that exactly one of them got the lock.
func oneHolder(t *testing.T, out string, py *pyCoordinator) {
	t.Helper()
	l, goErr := AcquireMatrixLock(out)
	if goErr == nil {
		defer l.Close()
	}
	py.signal("go")
	result := py.wait("result")
	pyHeld := strings.HasPrefix(result, "held")
	if (goErr == nil) == pyHeld {
		t.Fatalf("want exactly one holder; Go error: %v; Python: %s", goErr, result)
	}
	record := util.ReadMap(filepath.Join(out, ".lock"))
	if pyHeld && fmt.Sprintf("held %d", util.Int(record["pid"], 0)) != result {
		t.Fatalf("the lock file does not name its holder: %v; Python: %s", record, result)
	}
}

// A Python coordinator reads a stale record and is held up. The Go lock must
// not be taken in place and then removed by that Python coordinator.
func TestGoAndPythonOnAStaleLockLeaveOneHolder(t *testing.T) {
	out := resolvePath(t.TempDir())
	if err := util.WriteJSON(filepath.Join(out, ".lock"), M{"pid": 1 << 29, "host": hostname(), "at": "past"}); err != nil {
		t.Fatal(err)
	}
	oneHolder(t, out, startPythonCoordinator(t, out, "record read"))
}

// A Python coordinator has created .lock and not yet written its record. The
// Go lock must not take that empty file as a leftover.
func TestGoDoesNotTakeTheLockFilePythonIsWriting(t *testing.T) {
	out := resolvePath(t.TempDir())
	oneHolder(t, out, startPythonCoordinator(t, out, "before write"))
}

// A holder that takes no kernel lock (an older Python ajx) removes .lock and
// ends while a Go coordinator is between reading its record and the pid check.
// That coordinator must not be handed a lock on the removed file.
func TestAcquireReturnsNoLockOnARemovedFile(t *testing.T) {
	out := resolvePath(t.TempDir())
	path := filepath.Join(out, ".lock")
	holder := exec.Command("sleep", "60")
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		holder.Process.Kill()
		holder.Wait()
	}()
	if err := util.WriteJSON(path, M{"pid": int64(holder.Process.Pid), "host": hostname(), "at": "past"}); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	lockStep = func(step string) {
		if step == "record read" && calls.Add(1) == 1 {
			close(reached)
			<-release
		}
	}
	defer func() { lockStep = func(string) {} }()
	type result struct {
		l   *MatrixLock
		err error
	}
	held := make(chan result, 1)
	go func() {
		l, err := AcquireMatrixLock(out)
		held <- result{l, err}
	}()
	<-reached
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	holder.Process.Kill()
	holder.Wait()
	second, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	close(release)
	if got := <-held; got.err == nil {
		got.l.Close()
		t.Fatal("two coordinators were handed the matrix lock")
	}
	if err := second.validate(out); err != nil {
		t.Fatalf("the real holder lost its lock: %v", err)
	}
}
