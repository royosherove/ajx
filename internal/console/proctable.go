package console

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procRoot stands in for `ps` on a Linux system that has none (slim images);
// macOS has no such folder. A test hook.
var procRoot = "/proc"

// procTable is the process table as listPS gives it, read from /proc. The
// second result is false when this very process is not in it.
func procTable() (string, bool) {
	entries, _ := os.ReadDir(procRoot)
	up, _ := os.ReadFile(filepath.Join(procRoot, "uptime"))
	uptime, _ := strconv.ParseFloat(strings.SplitN(string(up), " ", 2)[0], 64)
	var rows strings.Builder
	whole := false
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		command, state, uid := procRow(pid)
		if state == "" {
			continue // it ended meanwhile
		}
		whole = whole || pid == os.Getpid()
		fmt.Fprintf(&rows, "%d %s %s %s %s\n", pid, uid, state, procElapsed(pid, uptime), command)
	}
	return rows.String(), whole
}

// procRow is pid's command line, state letter and effective user; an empty
// state when there is no such process.
func procRow(pid int) (command, state, uid string) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return "", "", ""
	}
	name := ""
	for _, line := range strings.Split(string(status), "\n") {
		key, value, _ := strings.Cut(line, ":")
		words := strings.Fields(value)
		switch {
		case key == "Name":
			name = strings.TrimSpace(value)
		case key == "State" && len(words) > 0:
			state = words[0]
		case key == "Uid" && len(words) > 1:
			uid = words[1]
		}
	}
	line, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
	command = strings.ReplaceAll(strings.TrimRight(string(line), "\x00"), "\x00", " ")
	if command == "" {
		command = "[" + name + "]"
	}
	if strings.HasPrefix(state, "Z") {
		command += " <defunct>"
	}
	return strings.Map(func(r rune) rune { // one row is one line, as `ps` prints it
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, command), state, uid
}

// procElapsed is how long pid has run, as `ps` writes it: [[days-]hours:]minutes:seconds.
func procElapsed(pid int, uptime float64) string {
	stat, _ := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	fields := strings.Fields(string(stat[strings.LastIndex(string(stat), ")")+1:]))
	s := 0
	if len(fields) > 19 {
		ticks, _ := strconv.ParseFloat(fields[19], 64) // 100 a second on every Linux that Go runs on
		s = max(0, int(uptime-ticks/100))
	}
	text := fmt.Sprintf("%02d:%02d", s/60%60, s%60)
	if s >= 3600 {
		text = fmt.Sprintf("%02d:%s", s/3600%24, text)
	}
	if s >= 86400 {
		text = fmt.Sprintf("%d-%s", s/86400, text)
	}
	return text
}
