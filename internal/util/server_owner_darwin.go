package util

import (
	"bytes"
	"context"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func ask(argv ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, _ := cmd.Output()
	return string(out)
}

// listeners asks lsof, which shows the person's own programs only. Nothing
// there can mean another user's server, so it is never "nobody listens" for
// an address that did answer.
func listeners(ip netip.Addr, port int) (pids []int, listening bool) {
	exact, wild := []int{}, []int{}
	pid := 0
	for _, line := range strings.Split(ask("/usr/sbin/lsof", "-nP", "-a", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpn"), "\n") {
		if n, ok := strings.CutPrefix(line, "p"); ok {
			pid, _ = strconv.Atoi(n)
		}
		name, ok := strings.CutPrefix(line, "n")
		if !ok || pid == 0 {
			continue
		}
		host := strings.Trim(name[:max(strings.LastIndexByte(name, ':'), 0)], "[]")
		addr, _ := netip.ParseAddr(host)
		if !ip.IsValid() || addr.IsValid() && addr.Unmap() == ip {
			exact = append(exact, pid)
		} else if host == "*" {
			wild = append(wild, pid)
		}
	}
	if len(exact) == 0 {
		exact = wild
	}
	return exact, len(exact) > 0 || ip.IsValid()
}

// ServerMarks tell the servers on port from later ones. lsof shows the person's own programs only.
func ServerMarks(ip netip.Addr, port int) (marks []string) {
	pids, _ := listeners(ip.Unmap(), port)
	for _, pid := range pids {
		if r, ok := relativeOf(pid); ok {
			marks = append(marks, "process "+strconv.FormatUint(r.id, 10))
		}
	}
	return marks
}

// markHolders are the processes behind marks of ServerMarks.
func markHolders(port int, marks []string) (pids []int) {
	for _, pid := range Listeners(port) {
		if r, ok := relativeOf(pid); ok && slices.Contains(marks, "process "+strconv.FormatUint(r.id, 10)) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func processEnviron(pid int) string {
	return ask("/bin/ps", "-Eww", "-o", "command=", "-p", strconv.Itoa(pid))
}

func processFolder(pid int) string {
	for _, line := range strings.Split(ask("/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn"), "\n") {
		if folder, ok := strings.CutPrefix(line, "n"); ok {
			return folder
		}
	}
	return ""
}

// ProcessesIn are the processes that work in folder, a resolved path, or below it. It reads pvi_cdir of struct proc_vnodepathinfo.
func ProcessesIn(folder string) (pids []int) {
	all, _ := allPids()
	for _, pid := range all {
		info := make([]byte, 2352)
		if !tell(int(pid), 9, 0, info) {
			continue
		}
		if at, _, _ := bytes.Cut(info[152:1176], []byte{0}); strings.HasPrefix(string(at)+"/", folder+"/") {
			pids = append(pids, int(pid))
		}
	}
	return pids
}

func markedProcesses(mark string) (pids []int) {
	for _, line := range strings.Split(ask("/bin/ps", "-axEww", "-o", "pid=,command="), "\n") {
		number, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		if pid, err := strconv.Atoi(number); err == nil && strings.Contains(text+" ", " "+mark+" ") {
			pids = append(pids, pid)
		}
	}
	return pids
}

func signalMarked([]int, string, bool) bool { return false }
