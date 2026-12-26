package util

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A trial command runs as the leader of a session of its own. `timeout`, a
// shell with job control and others put what they start into process groups of
// their own, so the command's group is not all of it. This finds the rest:
//
//   - every process of the command's session. The session's number is the
//     shell's pid, and no other process can get it while the session has a member.
//   - on Linux, every process that a found one started, also in a session of its
//     own. The found ones are stopped first, so none can end, let go of a child's
//     number, or start one more.
//
// Never by name. On Linux a process is held by a descriptor before it is looked
// at, so the signal cannot reach another one that got its number later.
// Elsewhere it is looked at just before the signal.

// Stray is a process of a stopped command that ajx could not end; without a number: what cutDocker says.
type Stray struct {
	PID  int
	ID   string // with the pid the same process, "" when not known
	Name string
	Of   string // without a number: "compose:", "exec CONTAINER", "exec compose:": what docker can be asked about. Else "exec " or ""
}

func strayOf(pid int) Stray {
	s := Stray{PID: pid, Name: processName(pid)}
	if r, ok := relativeOf(pid); ok {
		s.ID = strconv.FormatUint(r.id, 10)
	}
	return s
}

// sessionOf is the number of pid's session (0: this process's), 0 when it is not there.
func sessionOf(pid int) int {
	session, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		return 0
	}
	return int(session)
}

// Runs reports whether it is still there.
func (s Stray) Runs() bool {
	if !PidAlive(s.PID) || processOver(s.PID) {
		return false
	}
	r, ok := relativeOf(s.PID)
	return s.ID == "" || ok && s.ID == strconv.FormatUint(r.id, 10)
}

// sessionTable is the process table, or an error where it is not to be had: ps
// on Linux could show another pid namespace.
func sessionTable() ([]procRow, error) {
	rows, err := procTable()
	if err != nil && runtime.GOOS != "linux" {
		return psTable()
	}
	return rows, err
}

func sessionActive(session int) bool {
	rows, err := sessionTable()
	if err != nil {
		return false
	}
	for _, r := range rows {
		if !r.ended() && r.pid > 1 && sessionOf(r.pid) == session {
			return true
		}
	}
	return false
}

// Suspended reports whether a process was put to sleep (Ctrl-Z).
func Suspended(pid int) bool {
	if pid <= 1 {
		return false
	}
	var state string
	if runtime.GOOS == "linux" {
		state, _ = nowOf(pid)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, _ := exec.CommandContext(ctx, "/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		state = strings.TrimSpace(string(out))
	}
	return strings.HasPrefix(state, "T")
}

// member is a process of a command, held until release.
type member struct {
	pid, fd int // fd: a pidfd, or -1
	session int
}

func (m *member) send(sig syscall.Signal) error {
	if m.fd >= 0 {
		return pidfdSignal(m.fd, sig)
	}
	if sessionOf(m.pid) != m.session {
		return syscall.ESRCH
	}
	return syscall.Kill(m.pid, sig)
}

func (m *member) release() {
	if m.fd >= 0 {
		_ = syscall.Close(m.fd)
	}
}

// sessionMembers holds what is there of the command that led `session`. With
// `freeze` each is stopped as it is found, and children in other sessions are
// found too. Those that could not be signalled are in refused.
func sessionMembers(session int, freeze bool) (found map[int]*member, refused []int) {
	found = map[int]*member{}
	if session <= 1 || session == sessionOf(0) {
		return found, nil
	}
	seen := map[int]bool{os.Getpid(): true}
	for look := 0; look < 100; look++ {
		rows, err := sessionTable()
		if err != nil {
			break
		}
		more := false
		for _, r := range rows {
			if r.pid <= 1 || r.ended() || seen[r.pid] {
				continue
			}
			in, parent := sessionOf(r.pid) == session, found[r.parent]
			if !in && (parent == nil || !freeze) {
				continue
			}
			m := &member{r.pid, holdProcess(r.pid), session}
			switch now := parentOf(r.pid); {
			case sessionOf(r.pid) == session: // it is held, so this is about it and nobody else
			case !in && m.fd < 0: // only its parent says whose it is: named, not signalled
				seen[r.pid] = true
				refused = append(refused, r.pid)
				continue
			case !in && now == r.parent && parent.send(0) == nil:
			default:
				m.release()
				continue
			}
			sig := syscall.Signal(0)
			if freeze {
				sig = syscall.SIGSTOP
			}
			if err := m.send(sig); err != nil {
				m.release()
				if errors.Is(err, syscall.EPERM) { // another user's: sudo
					seen[r.pid] = true
					refused = append(refused, r.pid)
				}
				continue
			}
			seen[r.pid], found[r.pid], more = true, m, true
		}
		if !more || !freeze {
			break
		}
	}
	return found, refused
}

// askSession sends TERM once to what is left of a command outside its group.
func askSession(session int) {
	members, _ := sessionMembers(session, false)
	for pid, m := range members {
		if group, err := syscall.Getpgid(pid); err == nil && group != session {
			_ = m.send(syscall.SIGTERM)
		}
		m.release()
	}
}

// EndSession ends at once every process of the command that led `session`: a
// child of ajx whose pid that is. It returns those it could not end.
func EndSession(session int) (left []Stray) {
	left, _ = endSession(session, nil)
	return left
}

// EndCommand is EndSession for a command of the trial: it also gives the container that may
// outlive a docker client in there.
func EndCommand(session int) []Stray { return endCommand(session, false) }

func endCommand(session int, ended bool) []Stray {
	left, cut := endSession(session, func(pids []int) []Stray {
		cut := cutDocker(pids, ended)
		noteCut(cut) // before their end: EndNow can come in between
		return cut
	})
	return append(left, cut...)
}

func endSession(session int, look func([]int) []Stray) (left, cut []Stray) {
	members, refused := sessionMembers(session, true)
	if look != nil {
		cut = look(append(slices.Collect(maps.Keys(members)), refused...))
	}
	for _, m := range members {
		_ = m.send(syscall.SIGKILL)
	}
	killpg(session, syscall.SIGKILL)
	for end := time.Now().Add(2 * time.Second); len(members) > 0; time.Sleep(5 * time.Millisecond) {
		for pid, m := range members {
			if m.send(0) != nil || processOver(pid) {
				m.release()
				delete(members, pid)
			} else if time.Now().After(end) {
				m.release()
				delete(members, pid)
				refused = append(refused, pid)
			}
		}
	}
	for _, pid := range refused {
		if s := strayOf(pid); s.Runs() {
			left = append(left, s)
		}
	}
	return left, cut
}
