package util

import (
	"bytes"
	"encoding/binary"
	"fmt"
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

func processEnded(int) bool { return false }

// list gives the pids of a kind, 1: all, 2: the ones in group number; one
// moment, ended ones too.
func list(kind, number int) []int32 {
	const listPids = 1
	pids := make([]int32, 8192)
	for {
		size := uintptr(len(pids)) * 4
		n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, listPids, uintptr(kind), uintptr(number), 0, uintptr(unsafe.Pointer(&pids[0])), size)
		if errno != 0 {
			return nil
		}
		if n < size {
			return pids[:n/4]
		}
		pids = make([]int32, 2*len(pids))
	}
}

// allPids lists every process. The kernel, pid 0, is the oldest and so the
// last: with it the list was not cut off.
func allPids() ([]int32, bool) {
	pids := list(1, 0)
	// Nothing here may ever take 0 or 1 for a process of the worker: the calls
	// that take a pid read 0 as "myself".
	whole := slices.Contains(pids, 0)
	return slices.DeleteFunc(pids, func(pid int32) bool { return pid <= 1 }), whole
}

// relatives reads all but the known ones.
func relatives(known map[int]relative) ([]relative, bool) {
	pids, ok := allPids()
	var out []relative
	for _, pid := range pids {
		r, there := known[int(pid)]
		if !there {
			r, there = relativeOf(int(pid))
		}
		if there {
			out = append(out, r)
		}
	}
	return out, ok && len(out) > 0
}

// groupMembers counts the living processes in a group, its living leader left
// out. One can end after the list was taken, and leave a child that is not on
// it: none is left only when the next list has nobody new.
func groupMembers(group int) (n int, known bool) {
	before := map[int32]bool{}
	for try := 0; try < 5; try++ {
		pids := list(2, group)
		if !slices.Contains(pids, int32(group)) {
			return 0, false
		}
		fresh := false
		for _, pid := range pids {
			if int(pid) == group {
				continue
			}
			if r, ok := relativeOf(int(pid)); ok && !r.ended {
				n++
			}
			fresh = fresh || !before[pid]
			before[pid] = true
		}
		if n > 0 || !fresh {
			return n, true
		}
	}
	return 1, true
}

// tell reads one struct about a process. The same system call with another
// first number sends signals: here it is 2, "tell about a process", in list 1,
// and nothing else (a test holds that).
func tell(pid int, flavor, argument uintptr, info []byte) bool {
	const pidInfo = 2
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, pidInfo, uintptr(pid), flavor, argument,
		uintptr(unsafe.Pointer(&info[0])), uintptr(len(info)))
	return errno == 0 && n == uintptr(len(info))
}

// relativeOf reads struct proc_uniqidentifierinfo.
func relativeOf(pid int) (relative, bool) {
	info := make([]byte, 56)
	for _, ended := range []uintptr{0, 1} { // 1: also one that ended and is not collected
		if tell(pid, 17, ended, info) {
			return relative{pid, binary.LittleEndian.Uint64(info[16:]), uint64(binary.LittleEndian.Uint32(info[32:])),
				uint64(binary.LittleEndian.Uint32(info[36:])), ended == 1}, true
		}
	}
	return relative{}, false
}

// ProcessStart: see family_linux.go. It reads pbi_start_tvsec and
// pbi_start_tvusec of struct proc_bsdinfo, which another user's process hides.
func ProcessStart(pid int) (string, time.Time) {
	info := make([]byte, 136)
	if !tell(pid, 3, 0, info) {
		return "", time.Time{}
	}
	sec, usec := binary.LittleEndian.Uint64(info[120:]), binary.LittleEndian.Uint64(info[128:])
	return fmt.Sprintf("%d.%06d", sec, usec), time.Unix(int64(sec), int64(usec)*1000)
}

// programName reads pbi_name of struct proc_bsdinfo, or for another user's
// process pbsi_comm of struct proc_bsdshortinfo (its first 15 letters).
func programName(pid int) string {
	for _, from := range []struct{ flavor, size, name, end int }{{3, 136, 64, 96}, {13, 64, 16, 32}} {
		info := make([]byte, from.size)
		if tell(pid, uintptr(from.flavor), 0, info) {
			if name, _, _ := bytes.Cut(info[from.name:from.end], []byte{0}); len(name) > 0 {
				return string(name)
			}
		}
	}
	return ""
}

// No pidfd here, and a child outside the command's session is only named.
func nowOf(int) (string, int)               { return "", 0 }
func parentOf(int) int                      { return 0 }
func processOver(pid int) bool              { return sessionOf(pid) == 0 } // of one not collected too
func holdProcess(int) int                   { return -1 }
func pidfdSignal(int, syscall.Signal) error { return syscall.ENOSYS }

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

// wait returns when watched processes forked or started a program, and which,
// or after d.
func (w *forkWatch) wait(d time.Duration) (pids []int) {
	timeout, events := syscall.NsecToTimespec(int64(d)), make([]syscall.Kevent_t, 64)
	n, err := syscall.Kevent(w.queue, nil, events, &timeout)
	if n < 1 && err != nil {
		time.Sleep(50 * time.Millisecond)
	}
	for _, one := range events[:max(n, 0)] {
		pids = append(pids, int(one.Ident))
	}
	return pids
}
