package util

import (
	"syscall"
	"unsafe"
)

// becomeSubreaper makes this process the parent of every descendant whose own
// parent ends, whatever session or group it moved to (prctl
// PR_SET_CHILD_SUBREAPER, Linux 3.4).
func becomeSubreaper() bool {
	const setChildSubreaper = 36
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, setChildSubreaper, 1, 0, 0, 0, 0)
	return errno == 0
}

// uncollected is the kernel's own word that pid is a child of this process,
// alive or ended, so its number cannot be reused.
func uncollected(pid int) bool {
	const byPid, noWait = 1, 0x01000000
	var info [128]byte // siginfo_t
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, byPid, uintptr(pid), uintptr(unsafe.Pointer(&info)),
			syscall.WEXITED|syscall.WNOHANG|noWait, 0, 0)
		if errno != syscall.EINTR {
			return errno == 0
		}
	}
}
