package util

import (
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// anyPort is the range from which the system gives a program any free port.
func anyPort() (first, last int) { return 49152, 65535 }

var lsofSlow atomic.Bool

// tcpListeners asks lsof, which shows the person's own programs only.
func tcpListeners() (out []aListener) {
	ports, folders, words := map[int][]int{}, map[int]string{}, map[int][]string{}
	var pids []string
	each := func(take func(pid int, name string), argv ...string) {
		pid := 0
		for _, line := range strings.Split(ask(append([]string{"/usr/sbin/lsof", "-nP", "-a"}, argv...)...), "\n") {
			if n, ok := strings.CutPrefix(line, "p"); ok {
				pid, _ = strconv.Atoi(n)
			} else if name, ok := strings.CutPrefix(line, "n"); ok && pid > 0 {
				take(pid, name)
			}
		}
	}
	if lsofSlow.Load() {
		return nil
	}
	began := time.Now()
	each(func(pid int, name string) {
		port, err := strconv.Atoi(name[strings.LastIndex(name, ":")+1:])
		if err != nil {
			return
		}
		if ports[pid] == nil {
			pids = append(pids, strconv.Itoa(pid))
		}
		ports[pid] = append(ports[pid], port)
	}, "-iTCP", "-sTCP:LISTEN", "-Fpn")
	if time.Since(began) > 5*time.Second { // a dead network disk, say: not again at each check
		lsofSlow.Store(true)
		return nil
	}
	if len(pids) == 0 {
		return nil
	}
	each(func(pid int, name string) { folders[pid] = name }, "-p", strings.Join(pids, ","), "-d", "cwd", "-Fpn")
	for _, line := range strings.Split(ask("/bin/ps", "-ww", "-o", "pid=,command=", "-p", strings.Join(pids, ",")), "\n") {
		if f := strings.Fields(line); len(f) > 1 {
			pid, _ := strconv.Atoi(f[0])
			words[pid] = f[1:]
		}
	}
	for pid := range ports {
		out = append(out, aListener{pid, folders[pid], words[pid], func() []int { return ports[pid] }})
	}
	return out
}
