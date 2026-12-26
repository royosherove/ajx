package util

import (
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// listening gives the sockets that listen on port, by their numbers.
func listening(ip netip.Addr, port int) map[string]bool {
	exact, wild, wild6 := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, _ := os.ReadFile(name)
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" { // LISTEN
				continue
			}
			at, on, _ := strings.Cut(f[1], ":")
			if n, err := strconv.ParseUint(on, 16, 16); err != nil || int(n) != port {
				continue
			}
			raw, err := hex.DecodeString(at)
			if err != nil || len(raw)%4 != 0 {
				continue
			}
			for i := 0; i < len(raw); i += 4 { // each word is in the machine's own order
				binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
			}
			addr, _ := netip.AddrFromSlice(raw)
			addr = addr.Unmap()
			if !ip.IsValid() || addr == ip {
				exact[f[9]] = true
			} else if addr.IsUnspecified() && addr.Is4() == ip.Is4() {
				wild[f[9]] = true
			} else if addr.IsUnspecified() && addr.Is6() {
				wild6[f[9]] = true
			}
		}
	}
	if len(exact) == 0 {
		exact = wild
	}
	if len(exact) == 0 { // one on 0.0.0.0 answers before one on [::]
		exact = wild6
	}
	return exact
}

// ServerMarks tell the servers on port from later ones: whose they are need not
// be known for that. The zero ip means any address of this machine.
func ServerMarks(ip netip.Addr, port int) (marks []string) {
	for inode := range listening(ip.Unmap(), port) {
		marks = append(marks, "socket "+inode)
	}
	return marks
}

// listeners finds who listens on port. pids is empty when somebody does and
// not every one of them can be seen (another user's server, a container's).
func listeners(ip netip.Addr, port int) (pids []int, found bool) {
	exact := listening(ip, port)
	return holders(exact), len(exact) > 0
}

// markHolders are the processes behind marks of ServerMarks.
func markHolders(_ int, marks []string) []int {
	sockets := map[string]bool{}
	for _, mark := range marks {
		sockets[strings.TrimPrefix(mark, "socket ")] = true
	}
	return holders(sockets)
}

// holders are the processes that hold these sockets; none when not every
// socket's can be seen.
func holders(exact map[string]bool) (pids []int) {
	if len(exact) == 0 {
		return nil
	}
	seen := map[string]bool{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + e.Name() + "/fd"
		open, _ := os.ReadDir(dir) // another user's: not readable
		for _, fd := range open {
			link, _ := os.Readlink(dir + "/" + fd.Name())
			inode, ok := strings.CutPrefix(link, "socket:[")
			if inode = strings.TrimSuffix(inode, "]"); ok && exact[inode] {
				pids, seen[inode] = append(pids, pid), true
				break
			}
		}
	}
	if len(seen) < len(exact) {
		return nil
	}
	return pids
}

func processEnviron(pid int) string {
	data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return string(data)
}

func processFolder(pid int) string {
	folder, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	return folder
}

// ProcessesIn are the processes that work in folder, a resolved path, or below it.
func ProcessesIn(folder string) (pids []int) {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && strings.HasPrefix(processFolder(pid)+"/", folder+"/") {
			pids = append(pids, pid)
		}
	}
	return pids
}

func markedProcesses(mark string) (pids []int) {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid != os.Getpid() && hasMark(processEnviron(pid), mark) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// signalMarked: the handle is taken first and the mark is read again after
// that, so the signal can reach only a process that has the mark.
func signalMarked(pids []int, mark string, kill bool) bool {
	const pidfdOpen = 434 // Linux 5.3; without it Go signals by the bare number
	fd, _, errno := syscall.Syscall(pidfdOpen, uintptr(os.Getpid()), 0, 0)
	if errno != 0 {
		return false
	}
	_ = syscall.Close(int(fd))
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	for _, pid := range pids {
		if p, err := os.FindProcess(pid); err == nil {
			if hasMark(processEnviron(pid), mark) {
				_ = p.Signal(sig)
			}
			_ = p.Release()
		}
	}
	return true
}
