package util

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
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

// waitState asks the kernel about own children without collecting any: which
// is P_PID or P_ALL. It gives whether there is one, and whether it has ended.
func waitState(which, pid int) (there, ended bool) {
	const noWait = 0x01000000
	var info [128]byte // siginfo_t; si_signo comes first and stays 0 when none has ended
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, uintptr(which), uintptr(pid), uintptr(unsafe.Pointer(&info)),
			syscall.WEXITED|syscall.WNOHANG|noWait, 0, 0)
		if errno != syscall.EINTR {
			return errno == 0, errno == 0 && (info[0] != 0 || info[1] != 0 || info[2] != 0 || info[3] != 0)
		}
	}
}

// uncollected: pid is a child of this process, alive or ended, so its number
// cannot be reused.
func uncollected(pid int) bool { there, _ := waitState(1, pid); return there }

// childEnded: it has ended and is not collected yet. It holds its pid and its
// group's number.
func childEnded(pid int) bool { _, ended := waitState(1, pid); return ended }

// childless: there is no child, alive or ended.
func childless() bool { there, _ := waitState(0, 0); return !there }

// relatives is what following uses in tests on Linux, where the owner is a
// subreaper otherwise. Linux has no such numbers: start time and pid stand in
// for them, and the starter is the parent of now, so an orphan has none.
func relatives(map[int]relative) ([]relative, bool) {
	rows, err := procTable()
	if err != nil {
		return nil, false
	}
	ids := map[int]uint64{}
	for _, r := range rows {
		if own, ok := numberOf(r.pid); ok && !r.ended() {
			ids[r.pid] = own
		}
	}
	var out []relative
	for _, r := range rows {
		if id, ok := ids[r.pid]; ok && r.pid > 1 {
			out = append(out, relative{r.pid, id, id, ids[r.parent], false})
		}
	}
	return out, true
}

// nowOf is a process's state and its parent's pid: "" and 0 when it is not there.
func nowOf(pid int) (state string, parent int) {
	data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(f) < 2 {
		return "", 0
	}
	parent, _ = strconv.Atoi(f[1])
	return f[0], parent
}

func parentOf(pid int) int { _, parent := nowOf(pid); return parent }

// processOver: gone, or ended and not collected.
func processOver(pid int) bool {
	state, _ := nowOf(pid)
	return procRow{state: state}.ended() || state == "" && !PidAlive(pid)
}

// holdProcess opens a pidfd (Linux 5.3): it means this one process for good,
// also when the pid is another one's later. -1: not to be had here.
func holdProcess(pid int) int {
	const pidfdOpen = 434 // the same on every architecture, as the next one
	fd, _, errno := syscall.Syscall(pidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return -1
	}
	return int(fd)
}

func pidfdSignal(fd int, sig syscall.Signal) error {
	const pidfdSendSignal = 424
	if _, _, errno := syscall.Syscall6(pidfdSendSignal, uintptr(fd), uintptr(sig), 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func relativeOf(pid int) (relative, bool) {
	rows, _ := procTable()
	for _, r := range rows {
		if own, ok := numberOf(pid); r.pid == pid && ok {
			parent, _ := numberOf(r.parent)
			return relative{pid, own, own, parent, r.ended()}, true
		}
	}
	return relative{}, false
}

func numberOf(pid int) (uint64, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(f) < 20 {
		return 0, false
	}
	started, err := strconv.ParseUint(f[19], 10, 64)
	return started<<22 | uint64(pid), err == nil
}

func groupMembers(group int) (n int, known bool) {
	rows, err := procTable()
	for _, r := range rows {
		if r.group == group && r.pid != group && !r.ended() {
			n++
		}
	}
	return n, err == nil
}

// ProcessStart gives when a process started, as a text that no later process
// with its pid has, and as a time. "" when that cannot be told. The Python CLI
// writes the same text (process_start).
func ProcessStart(pid int) (string, time.Time) {
	if self, err := os.Readlink("/proc/self"); err != nil || self != strconv.Itoa(os.Getpid()) {
		return "", time.Time{} // another pid namespace's /proc
	}
	own, ok := relativeOf(pid)
	if !ok {
		return "", time.Time{}
	}
	const ticksPerSecond = 100 // what /proc shows on every Linux, whatever the kernel's own pace
	ticks := int64(own.id >> 22)
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id") // the ticks count from the start of the machine
	var booted int64
	stat, _ := os.ReadFile("/proc/stat")
	if _, after, found := strings.Cut(string(stat), "\nbtime "); found {
		line, _, _ := strings.Cut(after, "\n")
		booted, _ = strconv.ParseInt(line, 10, 64)
	}
	return strings.TrimSpace(string(boot)) + ":" + strconv.FormatInt(ticks, 10), time.Unix(booted+ticks/ticksPerSecond, 0)
}

// processEnded: it has ended, and its parent has not collected it. In a
// container whose first process collects nobody it stays so for good.
func processEnded(pid int) bool {
	data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	_, state, _ := strings.Cut(string(data[bytes.LastIndexByte(data, ')')+1:]), " ")
	return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
}

func programName(pid int) string {
	name, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return strings.TrimSpace(string(name))
}

// forkWatch needs kqueue; here the owner looks at a fixed pace.
type forkWatch struct{}

func newForkWatch() *forkWatch                { return nil }
func (*forkWatch) add(int) bool               { return false }
func (*forkWatch) wait(d time.Duration) []int { time.Sleep(d); return nil }
