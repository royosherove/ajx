package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/royosherove/ajx/internal/util"
)

// MatrixLock lets a caller protect freshness checks, execution and its own
// result writes with one lock. Acquire it before inspecting or writing output,
// pass it to RunMatrixLocked, and defer Close until all result writes finish.
// Only AcquireMatrixLock returns a valid handle; it cannot be reused after Close.
type MatrixLock struct {
	mu     sync.Mutex
	output string
	path   string
	token  string
	closed bool
	file   *os.File
	beside *besideLock
}

// lockStep lets a test hold a coordinator between two steps. It does nothing in a build.
var lockStep = func(string) {}

func AcquireMatrixLock(output string) (*MatrixLock, error) {
	output = resolvePath(output)
	if err := os.MkdirAll(output, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(output, ".lock")
	// Keep an OS lock on the same inode until Close. Two coordinators must
	// never both remove a stale lock and accidentally unlink the new owner.
	for attempt := 0; attempt < 5; attempt++ {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			return nil, &LockedError{"another ajx is running this matrix; stop it or wait"}
		}
		pinned, err := f.Stat()
		current, pathErr := os.Stat(path)
		if err != nil || pathErr != nil || !os.SameFile(pinned, current) {
			f.Close()
			continue
		}
		record := util.ReadMap(path)
		lockStep("record read")
		if pinned.Size() > 0 {
			if err := heldBy(path, record, true); err != nil {
				f.Close()
				return nil, err
			}
		}
		l := &MatrixLock{output: output, path: path, token: randHex(), file: f}
		_, ino := util.FileID(path)
		data, err := util.MarshalIndent(lockRecord(M{"owner_token": l.token, "ino": ino}))
		if err == nil {
			err = f.Truncate(0)
		}
		if err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		// A holder that takes no kernel lock (an older Python ajx) may have removed
		// the name since the first check: this file is then not the lock.
		if current, err := os.Stat(path); err != nil || !os.SameFile(pinned, current) {
			f.Close()
			continue
		}
		if l.beside, err = lockBeside(output); err != nil {
			l.Close()
			return nil, err
		}
		return l, nil
	}
	return nil, &LockedError{"matrix lock changed while acquiring ownership; retry"}
}

// lockRecord adds who holds the lock: this process, and since when it runs.
func lockRecord(record M) M {
	record["pid"], record["host"], record["at"] = int64(os.Getpid()), hostname(), util.Now()
	record["started"], _ = util.ProcessStart(os.Getpid())
	return record
}

// RecordRuns reports whether the ajx that made this lock record still runs on
// this machine. The number alone does not show it: util.SameProcess.
func RecordRuns(record M) bool {
	pid := lockPid(record["pid"])
	return pid != 0 && util.S(record["host"]) == hostname() &&
		util.SameProcess(pid, util.S(record["started"]), util.S(record["at"]))
}

// heldBy is why the record in the lock file at path refuses a run; nil: it is stale.
// locked: the caller has the kernel's lock on the file. Then no ajx that takes
// that lock is at work here, whatever the record says. Only an older Python ajx
// takes none; its records have neither a token nor an inode number.
func heldBy(path string, record M, locked bool) error {
	if LockCopied(path, record) {
		return nil
	}
	if util.S(record["host"]) != hostname() {
		return &LockedError{fmt.Sprintf("lock held by %s; inspect %s before removing a stale lock", util.S(record["host"]), path)}
	}
	if locked && (util.S(record["owner_token"]) != "" || util.S(record["ino"]) != "") {
		return nil
	}
	if RecordRuns(record) && lockPid(record["pid"]) != os.Getpid() {
		return &LockedError{fmt.Sprintf("another ajx (pid %s) is running this matrix since %s; stop it or wait. "+
			"Remove %s only if that process is gone.", pyStr(record["pid"]), pyStr(record["at"]), path)}
	}
	return nil
}

// LockError is why a run would refuse output now because another ajx is at
// work there; nil: it would not. It only reads the lock's record.
func LockError(output string) error {
	path := filepath.Join(resolvePath(output), ".lock")
	if info, err := os.Lstat(path); err != nil || info.Size() == 0 {
		if record := BesideRecord(output); record != nil {
			return besideHeld(record)
		}
		return nil
	}
	return heldBy(path, util.ReadMap(path), false)
}

// LockCopied: the lock file came along in a copy of a folder whose run went on.
// Its record names that run, which is not at work here.
func LockCopied(path string, record M) bool {
	was := util.S(record["ino"])
	_, ino := util.FileID(path)
	return was != "" && was != ino
}

// besideLock is a second lock on the same output folder, kept outside of it.
// The .lock goes when someone removes the folder during a run (`git clean -fdx`,
// `rm -rf ajx-reports`), and a second run in the new folder would then end the
// first one's worker. /tmp, not TMPDIR: every start must look in one place.
// shortcut: per user and per /tmp, and none where /tmp cannot be written.
type besideLock struct {
	path string
	file *os.File
}

var besideDir = "/tmp"

func besidePath(output string) string {
	return filepath.Join(besideDir, fmt.Sprintf(".ajx-lock-%d-%s", os.Getuid(), util.Sha256Bytes([]byte(output))[:16]))
}

// BesideRecord names the run that goes on although its output folder, and the
// .lock in it, were removed or replaced; nil: there is none.
func BesideRecord(output string) M {
	record := util.ReadMap(besidePath(resolvePath(output)))
	if !RecordRuns(record) {
		return nil
	}
	return record
}

func besideHeld(record M) error {
	return &LockedError{fmt.Sprintf("another ajx (pid %s) is still running this matrix: its output folder was removed "+
		"or replaced while it ran; stop it or wait", pyStr(record["pid"]))}
}

func lockBeside(output string) (*besideLock, error) {
	path := besidePath(output)
	for attempt := 0; attempt < 5; attempt++ {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, nil
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, besideHeld(util.ReadMap(path))
			}
			return nil, nil
		}
		pinned, err := f.Stat()
		current, pathErr := os.Stat(path)
		if err != nil || pathErr != nil || !os.SameFile(pinned, current) {
			f.Close() // its holder removed the name when it ended
			continue
		}
		// The record only words a refusal: the kernel lock decides.
		if data, err := util.MarshalIndent(lockRecord(M{})); err == nil && f.Truncate(0) == nil {
			_, _ = f.Write(data)
		}
		return &besideLock{path, f}, nil
	}
	return nil, nil
}

func (b *besideLock) release() {
	if b == nil {
		return
	}
	pinned, err := b.file.Stat()
	if current, pathErr := os.Stat(b.path); err == nil && pathErr == nil && os.SameFile(pinned, current) {
		_ = os.Remove(b.path)
	}
	b.file.Close()
}

func (l *MatrixLock) validate(output string) error {
	if l.closed || l.file == nil || resolvePath(output) != l.output {
		return fmt.Errorf("matrix lock is closed or belongs to another output directory")
	}
	pinned, err := l.file.Stat()
	current, pathErr := os.Stat(l.path)
	if err != nil || pathErr != nil || !os.SameFile(pinned, current) {
		return &LockedError{"matrix lock was replaced; refusing to execute or remove another owner's lock"}
	}
	record := util.ReadMap(l.path)
	if record["owner_token"] != l.token || lockPid(record["pid"]) != os.Getpid() {
		return &LockedError{"matrix lock ownership changed; refusing to execute or remove another owner's lock"}
	}
	return nil
}

// Close releases only this handle's lock. It refuses to unlink a replacement.
func (l *MatrixLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.beside.release() // first: who finds .lock free must not be refused by this one
	defer func() {
		l.closed = true
		if l.file != nil {
			l.file.Close()
		}
	}()
	if err := l.validate(l.output); err != nil {
		return err
	}
	if err := os.Remove(l.path); err != nil {
		return err
	}
	return nil
}

// ValidateMatrixLocked checks the same saved input contracts and run-state
// integrity as RunMatrixLocked, without writing files, launching processes,
// upgrading fingerprints, or performing recovery. Call it before publishing
// provisional artifacts. Keep the lock until all execution/result writes end.
// sp must be a loaded, normalized spec (as for RunMatrix).
func ValidateMatrixLocked(sp M, o MatrixOpts, l *MatrixLock) error {
	if l == nil {
		return fmt.Errorf("ValidateMatrixLocked requires an acquired matrix lock")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.validate(util.S(util.Get(sp, "trial", "output_dir"))); err != nil {
		return err
	}
	_, err := inspectMatrix(sp, o)
	return err
}

// RunMatrixLocked executes using a caller-owned lock without reacquiring it.
// The handle must still cover the spec's exact output directory. It repeats
// the read-only validation so a caller cannot bypass checks by omitting
// ValidateMatrixLocked.
func RunMatrixLocked(ctx context.Context, sp M, o MatrixOpts, l *MatrixLock) (M, error) {
	if l == nil {
		return nil, fmt.Errorf("RunMatrixLocked requires an acquired matrix lock")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	output := util.S(util.Get(sp, "trial", "output_dir"))
	if err := l.validate(filepath.Clean(output)); err != nil {
		return nil, err
	}
	log := o.Log
	if log == nil {
		log = func(string) {}
	}
	util.NoteOriginals(sp)
	purgeOldSynthesisCopy(sp, output, log)
	return runMatrixLocked(ctx, sp, o)
}
