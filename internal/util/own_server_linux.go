package util

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// anyPort is the range from which the system gives a program any free port.
func anyPort() (first, last int) {
	data, _ := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if n, _ := fmt.Sscan(string(data), &first, &last); n < 2 {
		return 49152, 65535
	}
	return max(first, 32768), last // a range from 1024 on says nothing
}

func tcpListeners() (out []aListener) {
	sockets := map[string]int{}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, _ := os.ReadFile(name)
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) > 9 && f[3] == "0A" { // LISTEN
				port, _ := strconv.ParseUint(f[1][strings.LastIndex(f[1], ":")+1:], 16, 16)
				sockets["socket:["+f[9]+"]"] = int(port)
			}
		}
	}
	if len(sockets) == 0 {
		return nil
	}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		folder := processFolder(pid)
		if folder == "" { // another user's, or it ended
			continue
		}
		words, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		out = append(out, aListener{pid, folder, strings.Split(strings.TrimRight(string(words), "\x00"), "\x00"), func() (ports []int) {
			dir := "/proc/" + strconv.Itoa(pid) + "/fd"
			open, _ := os.ReadDir(dir)
			for _, fd := range open {
				link, _ := os.Readlink(dir + "/" + fd.Name())
				if port, ok := sockets[link]; ok {
					ports = append(ports, port)
				}
			}
			return ports
		}})
	}
	return out
}
