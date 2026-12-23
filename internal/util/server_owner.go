package util

import (
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Whose server answers a check. Attempts that run at once share the machine's
// ports, and a server can outlive the attempt that started it. The Python CLI
// has the same rules (skills/ajx/lib/ajx/check_truth.py).

// CheckMark is the variable ajx gives a trial's host checks, with the
// attempt's run token as its value. What a check starts inherits it, also in a
// session of its own, so ajx can tell whose it is and end it.
const CheckMark = "AJX_CHECK"

var runMark = regexp.MustCompile(`(?:^|[\x00 ])(?:` + CheckMark + `|AJX_RUN_TOKEN)=([0-9A-Za-z_-]+)`)

// ServerOwner says whose server listens on port: "attempt a-r1", "another ajx
// run", or "" when ajx cannot tell. ip is the address that was reached; the
// zero Addr means any address of this machine.
func ServerOwner(runDir string, ip netip.Addr, port int) (owner string, mine, listening bool) {
	pids, listening := listeners(ip.Unmap(), port)
	if len(pids) == 0 {
		return "", false, listening
	}
	rows, err := procTable()
	if err != nil {
		rows, _ = psTable()
	}
	byPid := map[int]procRow{}
	for _, r := range rows {
		byPid[r.pid] = r
	}
	runs := filepath.Dir(runDir)
	records, _ := filepath.Glob(filepath.Join(globQuote(runs), "*", "execute.process.json"))
	workers := map[int]string{} // the owner process of a worker that still runs -> its run folder
	for _, path := range records {
		var rec ProcessRecord
		if readProcessJSON(path, &rec) == nil && !rec.Stopped && rec.PID > 1 {
			workers[rec.PID] = path
		}
	}
	found := ""
	for _, pid := range pids {
		dir := ""
		for p, n := pid, 0; p > 1 && dir == "" && n < 100; p, n = byPid[p].parent, n+1 {
			for _, id := range []int{p, byPid[p].group} {
				if path := workers[id]; path != "" && dir == "" {
					var rec ProcessRecord // a pid on disk can be anybody's by now: only its owner knows the token
					if readProcessJSON(path, &rec) == nil {
						if _, err := processCall(rec, "status"); err == nil {
							dir = filepath.Base(filepath.Dir(path))
						}
					}
				}
			}
		}
		if dir == "" {
			if m := runMark.FindStringSubmatch(processEnviron(pid)); m != nil {
				dir = runOfToken(runs, filepath.Base(runDir), m[1])
			}
		}
		if dir == "" || found != "" && found != dir {
			return "", false, true
		}
		found = dir
	}
	if found == "*" {
		return "another ajx run", false, true
	}
	return "attempt " + found, found == filepath.Base(runDir), true
}

// OtherWorkerLives reports whether another attempt of this output folder has a
// worker, or what it started, that still runs.
func OtherWorkerLives(runDir string) bool {
	records, _ := filepath.Glob(filepath.Join(globQuote(filepath.Dir(runDir)), "*", "execute.process.json"))
	for _, path := range records {
		var rec ProcessRecord
		if filepath.Dir(path) != filepath.Clean(runDir) && readProcessJSON(path, &rec) == nil && !rec.Stopped && rec.PID > 1 {
			if _, err := processCall(rec, "status"); err == nil {
				return true
			}
		}
	}
	return false
}

// runOfToken names the run folder with this token; "*" when it is none of them.
func runOfToken(runs, own, token string) string {
	states, _ := filepath.Glob(filepath.Join(globQuote(runs), "*", "state.json"))
	for _, path := range append([]string{filepath.Join(runs, own, "state.json")}, states...) {
		if S(ReadMap(path)["run_token"]) == token {
			return filepath.Base(filepath.Dir(path))
		}
	}
	return "*"
}

func globQuote(path string) string {
	return regexp.MustCompile(`[*?\[\\]`).ReplaceAllString(path, `\$0`)
}

// EndMarked ends every process that a host check of this attempt left running
// in a session of its own: TERM, and KILL after two seconds. It names what
// still runs: on macOS nothing gives a signal that cannot reach another
// process by a reused number, so ajx only names them there.
func EndMarked(token string) (left []string) {
	if token == "" {
		return nil
	}
	mark := CheckMark + "=" + token
	pids := markedProcesses(mark)
	for _, step := range []struct {
		kill bool
		wait time.Duration
	}{{false, 2 * time.Second}, {true, time.Second}} {
		if len(pids) == 0 || !signalMarked(pids, mark, step.kill) {
			break
		}
		for end := time.Now().Add(step.wait); len(pids) > 0 && time.Now().Before(end); pids = markedProcesses(mark) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	for _, pid := range pids {
		left = append(left, processName(pid))
	}
	return left
}

func hasMark(environ, mark string) bool {
	return strings.Contains("\x00"+environ+"\x00", "\x00"+mark+"\x00")
}

// ForeignOwner is the user id that owns path, when that is somebody else.
func ForeignOwner(path string) (uid int, foreign bool) {
	st, err := os.Lstat(path)
	if err != nil {
		return 0, false
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(owner.Uid), int(owner.Uid) != os.Geteuid()
}
