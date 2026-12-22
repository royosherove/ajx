package console

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// lockEnv names the descriptor of the open lock for the foreground console
// that `console open --foreground` becomes.
const lockEnv = "AJX_CONSOLE_LOCK"

// openWait is how long an open waits for another open of the same trial: longer
// than one takes to stop an old console and start a new one. Tests shorten it.
var openWait = 30 * time.Second

// openLock makes the opens of one trial take turns, those of the Python CLI
// too, so that two at once end with one console. It is an OS lock on the trial
// folder itself: a file in .ajx-console would go with `git clean -fdx`. It ends
// with the process that holds it. nil means no lock: the file system has none,
// or the holder hangs; the open then goes on by what the process table shows.
func openLock(trial string) *os.File {
	f, err := os.Open(filepath.Dir(trial))
	if err != nil {
		return nil
	}
	for deadline := time.Now().Add(openWait); ; time.Sleep(50 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f
		}
		if !(errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR)) || time.Now().After(deadline) {
			f.Close()
			return nil
		}
	}
}

// ReserveForeground gives this process its turn to become trial's console in
// the terminal (ForegroundArgv): it waits for other opens, stops a console that
// serves the trial but cannot be reached, and leaves the lock to the command it
// becomes, which lets go once it serves. reuse is true when a console serves
// the trial already. release gives the turn back when that command never ran.
func ReserveForeground(trial string) (reuse bool, release func(), err error) {
	release = func() {}
	lock := openLock(trial)
	if lock != nil {
		defer lock.Close()
	}
	if ServerInfo(trial) != nil {
		return true, release, nil
	}
	if err := clearUnreachable(trial); err != nil {
		return false, release, err
	}
	if lock == nil {
		return false, release, nil
	}
	fd, err := syscall.Dup(int(lock.Fd())) // the copy stays open in the command
	if err != nil {
		return false, release, nil
	}
	os.Setenv(lockEnv, strconv.Itoa(fd))
	return false, func() { os.Unsetenv(lockEnv); syscall.Close(fd) }, nil
}

// inheritedLock is the lock that ReserveForeground left to this process, or nil.
func inheritedLock(trial string) *os.File {
	fd, err := strconv.Atoi(os.Getenv(lockEnv))
	os.Unsetenv(lockEnv) // not for the commands this console starts
	if err != nil || fd <= 2 {
		return nil
	}
	var held, folder syscall.Stat_t
	if syscall.Fstat(fd, &held) != nil || syscall.Stat(filepath.Dir(trial), &folder) != nil ||
		held.Dev != folder.Dev || held.Ino != folder.Ino {
		return nil // some other file of this process
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), filepath.Dir(trial))
}
