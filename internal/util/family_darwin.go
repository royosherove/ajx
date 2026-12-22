package util

import (
	"encoding/binary"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

func becomeSubreaper() bool { return false }

// Only used with a subreaper:
func uncollected(int) bool { return false }
func childEnded(int) bool  { return false }
func childless() bool      { return false }

// allPids lists every process, ended ones too. The kernel, pid 0, is the
// oldest and so the last: with it the list was not cut off.
func allPids() ([]int32, bool) {
	const listPids, everyone = 1, 1
	pids := make([]int32, 8192)
	for {
		size := uintptr(len(pids)) * 4
		n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, listPids, everyone, 0, 0, uintptr(unsafe.Pointer(&pids[0])), size)
		if errno != 0 {
			return nil, false
		}
		if n < size {
			pids = pids[:n/4]
			break
		}
		pids = make([]int32, 2*len(pids))
	}
	// Nothing here may ever take 0 or 1 for a process of the worker: the calls
	// that take a pid read 0 as "myself".
	whole := slices.Contains(pids, 0)
	return slices.DeleteFunc(pids, func(pid int32) bool { return pid <= 1 }), whole
}

func relatives() ([]relative, bool) {
	pids, ok := allPids()
	var out []relative
	for _, pid := range pids {
		if r, there := relativeOf(int(pid)); there {
			out = append(out, r)
		}
	}
	return out, ok && len(out) > 0
}

// groupMembers counts the living processes in a group, its leader left out.
func groupMembers(group int) (n int, known bool) {
	pids, ok := allPids()
	for _, pid := range pids {
		if number, err := syscall.Getpgid(int(pid)); err == nil && number == group && int(pid) != group {
			n++
		}
	}
	return n, ok
}

// relativeOf reads struct proc_uniqidentifierinfo. The same system call with
// another first number sends signals: here it is 2, "tell about a process", in
// allPids 1, "list", and nothing else (a test holds that).
func relativeOf(pid int) (relative, bool) {
	const pidInfo, uniqueIdentifier = 2, 17
	var info [56]byte
	for _, ended := range []uintptr{0, 1} { // 1: also one that ended and is not collected
		n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, pidInfo, uintptr(pid), uniqueIdentifier, ended,
			uintptr(unsafe.Pointer(&info)), uintptr(len(info)))
		if errno == 0 && n == uintptr(len(info)) {
			return relative{pid, binary.LittleEndian.Uint64(info[16:]), uint64(binary.LittleEndian.Uint32(info[32:])),
				uint64(binary.LittleEndian.Uint32(info[36:])), ended == 1}, true
		}
	}
	return relative{}, false
}

// forkWatch tells when a watched process forks or starts a program, so a short-lived one is seen
// before it ends: its own children cannot be told from others without it.
type forkWatch struct{ queue int }

func newForkWatch() *forkWatch {
	queue, err := syscall.Kqueue()
	if err != nil {
		return nil
	}
	syscall.CloseOnExec(queue)
	return &forkWatch{queue}
}

func (w *forkWatch) add(pid int) bool {
	var change syscall.Kevent_t
	syscall.SetKevent(&change, pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_CLEAR)
	change.Fflags = syscall.NOTE_FORK | syscall.NOTE_EXEC
	_, err := syscall.Kevent(w.queue, []syscall.Kevent_t{change}, nil, nil)
	return err == nil
}

// wait returns when a watched process forked, or after d.
func (w *forkWatch) wait(d time.Duration) {
	timeout := syscall.NsecToTimespec(int64(d))
	n, err := syscall.Kevent(w.queue, nil, make([]syscall.Kevent_t, 64), &timeout)
	if n < 1 && err != nil {
		time.Sleep(50 * time.Millisecond)
	}
}
