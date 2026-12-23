package util

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"time"
	"unsafe"
)

func becomeSubreaper() bool { return false }

// Only used with a subreaper:
func uncollected(int) bool { return false }
func childEnded(int) bool  { return false }
func childless() bool      { return false }

// relatives asks the kernel (libproc's proc_pidinfo) for every process: its
// unique number, which is never used again, and that of the process that
// started it, which stays when that one ends.
func relatives() ([]relative, bool) {
	const listPids, allPids = 1, 1
	pids := make([]int32, 8192)
	for {
		size := uintptr(len(pids)) * 4
		n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, listPids, allPids, 0, 0, uintptr(unsafe.Pointer(&pids[0])), size)
		if errno != 0 {
			return nil, false
		}
		if n < size {
			pids = pids[:n/4]
			break
		}
		pids = make([]int32, 2*len(pids))
	}
	var out []relative
	for _, pid := range pids {
		if r, ok := relativeOf(int(pid)); ok {
			out = append(out, r)
		}
	}
	return out, len(out) > 0
}

func relativeOf(pid int) (relative, bool) {
	const pidInfo, uniqueIdentifier = 2, 17
	var info [56]byte // struct proc_uniqidentifierinfo
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, pidInfo, uintptr(pid), uniqueIdentifier, 0,
		uintptr(unsafe.Pointer(&info)), uintptr(len(info)))
	if errno != 0 || n != uintptr(len(info)) {
		return relative{}, false // it ended, or is another user's
	}
	return relative{pid, binary.LittleEndian.Uint64(info[16:]), binary.LittleEndian.Uint64(info[24:])}, true
}

// programName reads pbi_name of struct proc_bsdinfo, or for another user's
// process pbsi_comm of struct proc_bsdshortinfo (its first 15 letters).
func programName(pid int) string {
	const pidInfo = 2
	for _, from := range []struct{ flavor, size, name, end uintptr }{{3, 136, 64, 96}, {13, 64, 16, 32}} {
		var info [136]byte
		n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, pidInfo, uintptr(pid), from.flavor, 0,
			uintptr(unsafe.Pointer(&info)), from.size)
		if name, _, _ := bytes.Cut(info[from.name:from.end], []byte{0}); errno == 0 && n == from.size && len(name) > 0 {
			return string(name)
		}
	}
	return ""
}

func startedBy(child, parent relative) bool { return child.parent == parent.id }

// No pidfd here, and a child outside the command's session is only named.
func nowOf(int) (string, int)               { return "", 0 }
func parentOf(int) int                      { return 0 }
func processEnded(pid int) bool             { return sessionOf(pid) == 0 } // of one not collected too
func holdProcess(int) int                   { return -1 }
func pidfdSignal(int, syscall.Signal) error { return syscall.ENOSYS }

// forkWatch tells when a watched process forks, so a short-lived one is seen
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
	change.Fflags = syscall.NOTE_FORK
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
