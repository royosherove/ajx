package util

import (
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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

// SetupMark is its value for [[setup]] and [[preflight]] commands: what they
// start is a service that attempts may share on purpose.
const SetupMark = "setup"

var (
	checkMark = regexp.MustCompile(`(?:^|[\x00 ])` + CheckMark + `=([0-9A-Za-z_-]+)`)
	tokenMark = regexp.MustCompile(`(?:^|[\x00 ])AJX_RUN_TOKEN=([0-9A-Za-z_-]+)`) // a worker has it too
)

// seenServers are servers that came up during a check of an attempt and carry
// no mark (a program that rewrites its environment, as nginx does): process
// and port -> the run folder. It is a guess: one process can hold ports for
// many (Docker's own proxy does).
var seenServers sync.Map

type seenServer struct {
	process uint64
	port    int
}

// NoteServers remembers who came to listen on port during a check of runDir:
// before are the processes that listened when it began, after those at its end.
func NoteServers(runDir string, port int, before, after []int) {
	for _, pid := range after {
		if r, ok := relativeOf(pid); ok && !slices.Contains(before, pid) {
			seenServers.LoadOrStore(seenServer{r.id, port}, runDir)
		}
	}
}

// ForgetServers drops what was noted for a port that is free again.
func ForgetServers(port int) {
	live := map[uint64]bool{}
	for _, pid := range Listeners(port) {
		if r, ok := relativeOf(pid); ok {
			live[r.id] = true
		}
	}
	seenServers.Range(func(key, _ any) bool {
		if seen := key.(seenServer); seen.port == port && !live[seen.process] {
			seenServers.Delete(key)
		}
		return true
	})
}

// PortServer is who listens on a port, as far as ajx can tell.
type PortServer struct {
	Owner     string // "attempt a-r1", "another ajx run", or "" when ajx cannot tell
	Sure      bool   // it is below that attempt's worker and works in its workspace; else it is likely
	Mine      bool   // it is this attempt's
	Listening bool
	Pids      []int
}

// Listeners are the processes that listen on port, as far as ajx can see them.
func Listeners(port int) []int {
	pids, _ := listeners(netip.Addr{}, port)
	return pids
}

// ServerOwner says whose server listens on port. A service that [[setup]]
// started counts as nobody's: nothing listens, for this question. ip is the
// address that was reached; the zero Addr means any address of this machine.
func ServerOwner(runDir string, ip netip.Addr, port int) PortServer {
	pids, listening := listeners(ip.Unmap(), port)
	out := PortServer{Listening: listening, Pids: pids}
	if len(pids) == 0 {
		return out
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
	workers := map[int]string{} // the owner process of a worker that still runs -> its record
	for _, path := range records {
		var rec ProcessRecord
		if readProcessJSON(path, &rec) == nil && !rec.Stopped && rec.PID > 1 {
			workers[rec.PID] = path
		}
	}
	found, sure := "", true
	for _, pid := range pids {
		dir, certain := "", true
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
		if dir != "" && dir != filepath.Base(runDir) {
			// A daemon belongs to the worker that called it first, and serves others too (tmux). So the folder counts as well.
			switch folder := processFolder(pid); {
			case inWorkspace(folder, runDir):
				dir = filepath.Base(runDir)
			case !inWorkspace(folder, filepath.Join(runs, dir)):
				certain = false
			}
		}
		if dir == "" {
			environ := processEnviron(pid)
			check, token := checkMark.FindStringSubmatch(environ), tokenMark.FindStringSubmatch(environ)
			switch {
			case check != nil && check[1] == SetupMark:
				return PortServer{Pids: pids}
			case check != nil:
				// The mark says who started it, not whose app a daemon serves by now.
				dir, certain = runOfToken(runs, filepath.Base(runDir), check[1]), false
			case token != nil: // a worker's that left its family, as on macOS, or of another trial
				dir, certain = runOfToken(runs, filepath.Base(runDir), token[1]), false
			}
			if dir == "" { // no mark, as with a cleaned environment: the folder it works in can still tell
				dir, certain = runOfFolder(processFolder(pid), runDir), false
			}
			if r, ok := relativeOf(pid); ok && dir == "" {
				if run, ok := seenServers.Load(seenServer{r.id, port}); ok && filepath.Dir(run.(string)) == runs {
					dir, certain = filepath.Base(run.(string)), false
				}
			}
		}
		if dir == "" || found != "" && found != dir {
			return out
		}
		found, sure = dir, sure && certain
	}
	out.Owner, out.Sure, out.Mine = "attempt "+found, sure, found == filepath.Base(runDir)
	if found == "*" {
		out.Owner = "another ajx run"
	}
	return out
}

var otherWorkspace = regexp.MustCompile(`^/[0-9a-f]{10}(?:-shared)?(/| \(deleted\)|$)`)

// runOfFolder names the attempt in whose workspace folder lies; "*" when it is
// one of another output folder, "" when it is none.
func runOfFolder(folder, runDir string) string {
	if folder == "" {
		return ""
	}
	states, _ := filepath.Glob(filepath.Join(globQuote(filepath.Dir(runDir)), "*", "state.json"))
	for _, path := range append([]string{filepath.Join(runDir, "state.json")}, states...) {
		if inWorkspace(folder, filepath.Dir(path)) {
			return filepath.Base(filepath.Dir(path))
		}
	}
	state := ReadMap(filepath.Join(runDir, "state.json"))
	for _, path := range append([]any{state["host_dir"]}, slices.Collect(maps.Values(Map(state["paths"])))...) { // its home, its cache
		if real, err := filepath.EvalSymlinks(S(path)); err == nil && S(path) != "" && strings.HasPrefix(folder+"/", real+"/") {
			return filepath.Base(runDir)
		}
	}
	if own := S(Get(state, "paths", "workspace")); own != "" {
		root := filepath.Dir(own)
		if parent := S(Get(state, "paths", "workspace_parent")); parent != "" {
			root = filepath.Dir(parent)
		}
		root, err := filepath.EvalSymlinks(root)
		if rest, under := strings.CutPrefix(folder, strings.TrimSuffix(root, "/")); err == nil && under && otherWorkspace.MatchString(rest) {
			return "*"
		}
	}
	for at := folder; len(at) > 1; at = filepath.Dir(at) { // archived: .../runs/<attempt>/workspace
		run := filepath.Dir(at)
		if filepath.Base(at) == "workspace" && filepath.Base(filepath.Dir(run)) == "runs" && exists(filepath.Join(run, "state.json")) {
			return "*"
		}
	}
	return ""
}

// ServerNames are the programs behind marks of ServerMarks(port), for a sentence.
func ServerNames(port int, marks []string) string {
	var names []string
	pids := markHolders(port, marks)
	for _, pid := range pids[:min(len(pids), 3)] {
		names = append(names, "pid "+processName(pid))
	}
	if more := len(pids) - 3; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	if len(names) == 0 {
		return "a program that ajx cannot see, as a container's or another user's"
	}
	return strings.Join(names, ", ")
}

// inWorkspace: folder lies in the workspace of the attempt of runDir.
func inWorkspace(folder, runDir string) bool {
	state := ReadMap(filepath.Join(runDir, "state.json"))
	own := S(Get(state, "paths", "workspace"))
	roots := []string{own, S(Get(state, "archived", "workspace"))}
	if own != "" {
		roots = append(roots, SharedLinks(own))
	}
	for _, root := range roots {
		if real, err := filepath.EvalSymlinks(root); err == nil && root != "" && folder != "" &&
			(folder == real || strings.HasPrefix(folder, real+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

// OtherAttemptRan reports whether another attempt of this output folder had a
// worker: what that one left can still answer.
func OtherAttemptRan(runDir string) bool {
	states, _ := filepath.Glob(filepath.Join(globQuote(filepath.Dir(runDir)), "*", "state.json"))
	for _, path := range states {
		if filepath.Dir(path) != filepath.Clean(runDir) && Truthy(ReadMap(path)["execute"]) {
			return true
		}
	}
	return false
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

// EndMarked looks for what a host check of this attempt left running in a
// session of its own. One that listens on a port the checks ask is ended (TERM,
// and KILL after two seconds): it would answer the next attempt's checks.
// Anything else stays, for it can be a daemon that others use by now, such as a
// build tool's. left names what still runs. On macOS nothing gives a signal
// that cannot reach another process by a reused number, so there ajx only names them.
func EndMarked(token string, ports []int) (left []string) {
	if token == "" {
		return nil
	}
	mark := CheckMark + "=" + token
	servers := func() (pids []int) {
		marked := markedProcesses(mark)
		if len(marked) == 0 {
			return nil
		}
		for _, port := range ports {
			for _, pid := range Listeners(port) {
				if slices.Contains(marked, pid) && !slices.Contains(pids, pid) {
					pids = append(pids, pid)
				}
			}
		}
		return pids
	}
	pids := servers()
	for _, step := range []struct {
		kill bool
		wait time.Duration
	}{{false, 2 * time.Second}, {true, time.Second}} {
		if len(pids) == 0 || !signalMarked(pids, mark, step.kill) {
			break
		}
		for end := time.Now().Add(step.wait); len(pids) > 0 && time.Now().Before(end); pids = stillMarked(pids, mark) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	for _, pid := range markedProcesses(mark) {
		left = append(left, processName(pid))
	}
	return left
}

func stillMarked(pids []int, mark string) (live []int) {
	marked := markedProcesses(mark)
	for _, pid := range pids {
		if slices.Contains(marked, pid) {
			live = append(live, pid)
		}
	}
	return live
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
