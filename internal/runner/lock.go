package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/spec"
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
	beside besideLocks
	let    func() // see util.HoldOutput
}

// lockStep lets a test hold a coordinator between two steps. It does nothing in a build.
var lockStep = func(string) {}

// AcquireMatrixLock locks an output folder. named is spec.OutputName: a link on
// the path as written can be removed or changed during the run, and a start of the
// same trial that finds another folder there must still be refused.
func AcquireMatrixLock(output string, named ...string) (*MatrixLock, error) {
	names, given := outputNames(output, named), output
	output = resolvePath(output)
	// Asked before the folder is made, which would stand in the way of the link that a person puts back.
	if record := besideRecord(names); util.S(record["output"]) != "" && record["output"] != output {
		return nil, besideHeld(output, record)
	}
	note, err := util.OwnOutput(output)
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
			if err := heldBy(path, record, true); err != nil {
				f.Close()
				return nil, err
			}
		}
		l := &MatrixLock{output: output, path: path, token: randHex(), file: f, note: note}
		data, err := util.MarshalIndent(lockRecord(M{"owner_token": l.token, "place": placeOf(output)}))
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
		if l.beside, err = lockBeside(output, names); err != nil {
			l.Close()
			return nil, err
		}
		if path, trial := trialPath(named); path != "" { // one file for each folder: two runs of a trial can be at work at once
			if own, _ := lockBesideAs(output, trialFolder(path, output), trial); own != nil {
				l.beside = append(l.beside, *own)
			}
		}
		l.let = NoteLaunches(given, named...)
		return l, nil
	}
	return nil, &LockedError{"matrix lock changed while acquiring ownership; retry"}
}

// NoteLaunches has each agent that this process starts for the output folder noted
// outside of it (util.HoldOutput); done ends that.
func NoteLaunches(output string, named ...string) (done func()) {
	_, trial, _ := strings.Cut(strings.Join(named, ""), "\x00")
	at := resolvePath(output)
	return util.HoldOutput(util.HeldOutput{Names: outputNames(output, named), Output: at, Trial: trial, TrialFolder: numberOf(trial)}, filepath.Clean(output), at)
}

// numberOf is the folder of a trial file by its number on the disk; nil: there is none.
func numberOf(trial string) any {
	now := spec.Folder(filepath.Dir(trial))
	if trial == "" || now["ino"] == "" {
		return nil
	}
	delete(now, "path")
	return now
}

// FromAnotherFolder: the run with this lock was started when another folder stood where that of the trial file stands now.
func FromAnotherFolder(lock M, trial string) bool {
	was := util.Map(lock["trial_folder"])
	return was != nil && util.S(was["ino"]) != util.S(util.Map(numberOf(trial))["ino"])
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
// takes none; its record has neither a token nor a start.
func heldBy(path string, record M, locked bool) error {
	if noRecord(record) {
		return &LockedError{noRecordText(path)}
	}
	if util.S(record["host"]) != hostname() {
		return &LockedError{fmt.Sprintf("lock held by %s; inspect %s before removing a stale lock", util.S(record["host"]), path)}
	}
	if lockCopied(path, record) || locked && (record["owner_token"] != nil || record["started"] != nil) {
		return nil
	}
	if RecordRuns(record) && lockPid(record["pid"]) != os.Getpid() {
		return &LockedError{fmt.Sprintf("another ajx (pid %s) is running this matrix since %s; stop it or wait. "+
			"Remove %s only if that process is gone.", pyStr(record["pid"]), pyStr(record["at"]), path)}
	}
	return nil
}

// noRecord: what a .lock holds is no record of a run. A full disk, a crash or a
// lost machine can leave the file empty or cut. It proves no ajx at work; the
// second lock is still asked.
func noRecord(record M) bool {
	return record == nil || record["host"] == nil && record["pid"] == nil
}

func noRecordText(path string) string {
	return fmt.Sprintf("%s is no record of a run (a full disk or a crash can leave such a file), and a run is refused while it is "+
		"there. Remove it if no ajx is at work in this folder", path)
}

// LockUnusable is what to say of a .lock that can be read and is no record of a
// run; "": there is none. An empty one stops nobody.
func LockUnusable(output string) string {
	path := filepath.Join(output, ".lock")
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || !noRecord(decodeRecord(data)) {
		return ""
	}
	return noRecordText(path)
}

func decodeRecord(data []byte) M {
	value, _ := DecodeJSON(data)
	return util.Map(value)
}

// LockError is why a run would refuse output now because another ajx is at
// work there; nil: it would not. It only reads the lock's record.
func LockError(output string, named ...string) error {
	path := filepath.Join(resolvePath(output), ".lock")
	if info, err := os.Lstat(path); err == nil && info.Size() > 0 {
		if record := util.ReadMap(path); !lockCopied(path, record) {
			if err := heldBy(path, record, false); err != nil {
				return err
			}
		}
	}
	if record := besideRecord(outputNames(output, named)); record != nil {
		return besideHeld(output, record)
	}
	return nil
}

// LockRecord is the record of the run that holds output: that of its .lock, or,
// when the folder, or a link that led to it, was removed or replaced under a run
// that goes on, that of the second lock: "output" in it is the folder that run
// works in. nil: neither. err: the .lock cannot be read, so who is at work is
// not known. One that can be read and is no record (noRecord) is no lock.
func LockRecord(output string, named ...string) (M, error) {
	path := filepath.Join(output, ".lock")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		err = nil
	}
	record := decodeRecord(data)
	if noRecord(record) || lockCopied(path, record) {
		record = nil
	} else if heldBy(path, record, false) != nil {
		return record, nil
	}
	if beside := besideRecord(outputNames(output, named)); beside != nil {
		return beside, nil
	}
	return record, err
}

// lockCopied: the lock file came along in a copy of a folder whose run went on.
// Its record names that run, which is not at work here. Another machine can see
// other numbers for the same folder: its lock always counts.
func lockCopied(path string, record M) bool {
	place := util.Map(record["place"])
	return place != nil && util.S(record["host"]) == hostname() && copyOf(place, filepath.Dir(path))
}

// besideLock is a second lock on the same output folder, kept outside of it.
// The .lock goes when someone removes the folder during a run (`git clean -fdx`,
// `rm -rf ajx-reports`), and a second run in the new folder would then end the
// first one's worker. /tmp, not TMPDIR: every start must look in one place.
// One file for the folder and one for the trial and its output path as written:
// when a link that led there is removed or changed, a start comes to another
// folder, with a free .lock.
// shortcut: per user and per /tmp, and none where /tmp cannot be written.
type besideLock struct {
	path string
	file *os.File
}

type besideLocks []besideLock

var besideDir = "/tmp"

func besidePath(name string) string {
	return filepath.Join(besideDir, fmt.Sprintf(".ajx-lock-%d-%s", os.Geteuid(), util.Sha256Bytes([]byte(name))[:16]))
}

// outputNames are the names of an output folder's second lock: the folder itself
// and named. Sorted: two starts take them in one order, so that one of them wins.
// An empty name is none, as in Python: a folder that is asked about without its
// trial has no other, and would share it with every such folder.
func outputNames(output string, named []string) []string {
	names := append([]string{resolvePath(output)}, named...)
	names = slices.DeleteFunc(names, func(name string) bool { return name == "" })
	slices.Sort(names)
	return slices.Compact(names)
}

// besideRecord names the run that goes on although its output folder, and the
// .lock in it, were removed or replaced; nil: there is none.
func besideRecord(names []string) M {
	for _, name := range names {
		if record := besideRecordOf(name); record != nil {
			return record
		}
	}
	return nil
}

func besideRecordOf(name string) M { return heldRecord(besidePath(name)) }

// heldRecord is the record in a second lock's file while its run holds it.
func heldRecord(path string) M {
	f := openBeside(path, os.O_RDONLY)
	if f == nil {
		return nil
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		return nil // nobody holds it: a killed run left the file
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<16))
	if err != nil {
		return nil
	}
	record, _ := DecodeJSON(data)
	return util.Map(record)
}

// trialPath begins the name of the second locks of all runs of one trial file, whatever output folder each works in;
// "": named (spec.OutputName) names no trial.
func trialPath(named []string) (path, trial string) {
	if _, trial, _ = strings.Cut(strings.Join(named, ""), "\x00"); trial == "" {
		return "", ""
	}
	return besidePath("\x00"+trial) + "-", trial
}

func trialFolder(path, output string) string {
	return path + util.Sha256Bytes([]byte(resolvePath(output)))[:16]
}

// TrialHolds: the run at work in output is one of this trial file, not of another one that names the same folder.
func TrialHolds(output string, named ...string) bool {
	path, _ := trialPath(named)
	return path != "" && heldRecord(trialFolder(path, output)) != nil
}

// TrialRuns are the records of the other runs of the same trial file that are at work now in another folder than output:
// trial.output_dir was changed since they began, or `ajx ci --output` named the folder.
func TrialRuns(output string, named ...string) []M {
	path, _ := trialPath(named)
	if path == "" {
		return nil
	}
	var runs []M
	files, _ := filepath.Glob(path + "*")
	for _, file := range files {
		record := heldRecord(file)
		if at := util.S(record["output"]); at != "" && at != resolvePath(output) && !(lockPid(record["pid"]) == os.Getpid() && util.S(record["host"]) == hostname()) {
			runs = append(runs, record)
		}
	}
	return runs
}

// TrialRunText names a run of TrialRuns.
func TrialRunText(record M) string {
	return fmt.Sprintf("another ajx (pid %s) is at work on this trial since %s, in %s", pyStr(record["pid"]), pyStr(record["at"]), pyStr(record["output"]))
}

// TrialRunWays is how to stop that run, and how to have a second one beside it on purpose.
func TrialRunWays(record M, trial string) string {
	stop := fmt.Sprintf("Stop it with `kill %s`", pyStr(record["pid"]))
	if util.S(record["host"]) != hostname() {
		stop = "Stop it on " + pyStr(record["host"])
	}
	ext := filepath.Ext(trial)
	second := ""
	for n := 2; second == "" || lexists(second); n++ {
		second = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(trial, ext), n, ext)
	}
	return fmt.Sprintf("%s, or wait. For a second run beside it, on purpose: `cp %s %s`, and start the copy", stop, util.ShellQuote(trial), util.ShellQuote(second))
}

// SecondRun is what a start that can begin a worker hears of the other runs of its trial file. refused: the reports of one were
// removed or moved while it works, so nothing in its folder tells of it, and the start is most likely meant to take its
// place. note: its folder is whole, and two runs in two folders are allowed.
func SecondRun(output string, named ...string) (refused error, note string) {
	_, trial := trialPath(named)
	for _, record := range TrialRuns(output, named...) {
		held := util.ReadMap(filepath.Join(util.S(record["output"]), ".lock"))
		if held["pid"] == nil || lockPid(held["pid"]) != lockPid(record["pid"]) || util.S(held["started"]) != util.S(record["started"]) {
			if !slices.ContainsFunc(TrialRuns(output, named...), func(now M) bool { return lockPid(now["pid"]) == lockPid(record["pid"]) }) {
				continue // it ended just now, and took its .lock with it
			}
			return &LockedError{TrialRunText(record) + ". The reports in that folder were removed or moved while it ran. " + TrialRunWays(record, trial)}, ""
		}
		note += "\nNOTE " + TrialRunText(record) + ". This is a second run beside it"
	}
	return nil, strings.TrimPrefix(note, "\n")
}

// openBeside opens a file that is surely this user's: anybody can put something
// under a name in /tmp, also a pipe that nobody writes to.
func openBeside(path string, flags int) *os.File {
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil
	}
	info, err := f.Stat()
	if err == nil && info.Mode().IsRegular() {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Geteuid() && st.Nlink < 2 {
			return f
		}
	}
	f.Close()
	return nil
}

func besideHeld(output string, record M) error {
	if record == nil { // it ended just now, or is only looked at
		return &LockedError{"another ajx is running this matrix or has just ended; try again"}
	}
	return &LockedError{fmt.Sprintf("another ajx (pid %s) is still running this matrix%s while it ran; stop it or wait",
		pyStr(record["pid"]), BesideWhy(output, record))}
}

// BesideWhy says where the run of a second lock's record works, and what
// happened to output.
func BesideWhy(output string, record M) string {
	if at := util.S(record["output"]); at != "" && at != resolvePath(output) {
		return " in " + at + ": a link that led there was removed or changed"
	}
	return ": its output folder was removed or replaced"
}

// lockBeside takes the second lock under each of the names, or under none.
func lockBeside(output string, names []string) (besideLocks, error) {
	var locks besideLocks
	trial := ""
	for _, name := range names { // one of them names it, see spec.OutputName
		if _, path, found := strings.Cut(name, "\x00"); found {
			trial = path
		}
	}
	for _, name := range names {
		l, err := lockBesideAs(output, besidePath(name), trial)
		if err != nil {
			locks.release()
			return nil, err
		}
		if l != nil {
			locks = append(locks, *l)
		}
	}
	return locks, nil
}

func lockBesideAs(output, path, trial string) (*besideLock, error) {
	for attempt := 0; attempt < 10; attempt++ {
		f := openBeside(path, os.O_RDWR|os.O_CREATE)
		if f == nil {
			return nil, nil
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, nil
			}
			if attempt >= 5 {
				return nil, besideHeld(output, heldRecord(path))
			}
			time.Sleep(20 * time.Millisecond) // status or a page can be looking at it
			continue
		}
		pinned, err := f.Stat()
		current, pathErr := os.Stat(path)
		if err != nil || pathErr != nil || !os.SameFile(pinned, current) {
			f.Close() // its holder removed the name when it ended
			continue
		}
		// The record only words a refusal: the kernel lock decides.
		if data, err := util.MarshalIndent(lockRecord(M{"output": output, "trial_folder": numberOf(trial)})); err == nil && f.Truncate(0) == nil {
			_, _ = f.Write(data)
		}
		return &besideLock{path, f}, nil
	}
	return nil, nil
}

func (locks besideLocks) release() {
	for _, b := range locks {
		pinned, err := b.file.Stat()
		if current, pathErr := os.Stat(b.path); err == nil && pathErr == nil && os.SameFile(pinned, current) {
			_ = os.Remove(b.path)
		}
		b.file.Close()
	}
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
	if l.let != nil {
		l.let()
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
	if l.note != "" {
		log(l.note)
		l.note = ""
	}
	util.NoteOriginals(sp)
	spec.NoteSecrets(sp)
	if ctx == nil {
		ctx = context.Background()
	}
	clearReports(ctx, sp, output, log)
	return runMatrixLocked(ctx, sp, o)
}
