package runner

import (
	"context"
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
	note   string // what a person should hear about the folder: whether git leaves it out
	file   *os.File
}

// lockStep lets a test hold a coordinator between two steps. It does nothing in a build.
var lockStep = func(string) {}

// OwnOutput makes the output folder and has git leave it out. A folder that was
// there already is the person's, unless it is in the place ajx names itself.
func OwnOutput(output string) (string, error) {
	place := filepath.Dir(filepath.Dir(output)) // ajx-reports/<product>/<id>, unless it is a repository of that name
	return util.OwnFolder{Ours: filepath.Base(place) == "ajx-reports" && !lexists(filepath.Join(place, ".git")), Siblings: true}.Make(output)
}

func AcquireMatrixLock(output string) (*MatrixLock, error) {
	output = resolvePath(output)
	note, err := OwnOutput(output)
	if err != nil {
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
			if err := heldBy(path, record); err != nil {
				f.Close()
				return nil, err
			}
		}
		l := &MatrixLock{output: output, path: path, token: randHex(), file: f, note: note}
		data, err := util.MarshalIndent(M{"pid": int64(os.Getpid()), "host": hostname(), "at": util.Now(), "owner_token": l.token})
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
		return l, nil
	}
	return nil, &LockedError{"matrix lock changed while acquiring ownership; retry"}
}

// heldBy is why the record in the lock file at path refuses a run; nil: it is stale.
func heldBy(path string, record M) error {
	if util.S(record["host"]) != hostname() {
		return &LockedError{fmt.Sprintf("lock held by %s; inspect %s before removing a stale lock", util.S(record["host"]), path)}
	}
	if pid := lockPid(record["pid"]); pid != 0 && PidAlive(pid) {
		return &LockedError{fmt.Sprintf("another ajx (pid %d) is running this matrix; stop it or wait", pid)}
	}
	return nil
}

// LockError is why a run would refuse output now because another ajx is at
// work there; nil: it would not. It only reads the lock's record.
func LockError(output string) error {
	path := filepath.Join(resolvePath(output), ".lock")
	if info, err := os.Lstat(path); err != nil || info.Size() == 0 {
		return nil
	}
	return heldBy(path, util.ReadMap(path))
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
	if l.note != "" {
		log(l.note)
		l.note = ""
	}
	util.NoteOriginals(sp)
	purgeOldSynthesisCopy(sp, output, log)
	return runMatrixLocked(ctx, sp, o)
}
