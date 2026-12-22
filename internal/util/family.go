package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The worker's family: every process that descends from it. Its owner (the
// session leader serveRecordedProcess runs in) ends all of them, also those
// that moved to a session of their own. The Python CLI has the same owner
// (skills/ajx/lib/ajx/worker_owner.py).
//
// Only descendants are signalled. On Linux the owner is
// the family's "child subreaper": when a process ends, the kernel makes its
// children the owner's own. The owner signals only its own children that it
// has not collected yet, and their groups; such a pid cannot be reused. When
// the kernel says that no child is left, no descendant is left, and only that
// is recorded as confirmed. On macOS the owner follows the family while the
// worker runs: the kernel gives every process a number that is never used
// again, and that of the process that started it. The owner checks that number
// again right before each signal. A process whose parent came and went between
// two looks is missed, so that result is never "confirmed".

const (
	familyAsk        = time.Second     // from TERM to KILL; ends as soon as nothing is left
	familyAskAtLimit = 5 * time.Second // the same at the time limit: an agent may still save its session
	familyForce      = 3 * time.Second // how long the owner goes on with KILL
)

// guardMode is what the owner finds in processGuardEnv; tests set it to
// "follow" to behave as on a system without a child subreaper.
var guardMode = "1"

const (
	// WorkerUnproven is the worker_cleanup status when everything ajx could
	// see has ended and the system gives no proof: `confirmed` stays false and
	// the attempt goes on.
	WorkerUnproven = "stopped_unproven"
	FamilyEnded    = "the worker and every process it started have ended"
	FamilyUnproven = "every process of the worker that ajx could see has ended; ajx cannot rule out one that left " +
		"its session unseen"
)

// WorkerSettled: the worker's processes are confirmed ended, or ended as far
// as ajx could see.
func WorkerSettled(state M) bool {
	return Get(state, "worker_cleanup", "confirmed") == true || S(Get(state, "worker_cleanup", "status")) == WorkerUnproven
}

// WorkerMayRun: a stop was tried and is not confirmed.
func WorkerMayRun(state M) bool {
	return Get(state, "worker_cleanup", "confirmed") == false && !WorkerSettled(state)
}

type procRow struct {
	pid, parent, group int
	state              string
}

// procTable reads /proc. It fails where /proc does not show this process.
func procTable() ([]procRow, error) {
	if self, err := os.Readlink("/proc/self"); err != nil || self != strconv.Itoa(os.Getpid()) {
		return nil, errors.New("no usable /proc")
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var rows []procRow
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // it ended meanwhile
		}
		f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(f) < 3 {
			continue
		}
		parent, err1 := strconv.Atoi(f[1])
		group, err2 := strconv.Atoi(f[2])
		if err1 == nil && err2 == nil {
			rows = append(rows, procRow{pid: pid, parent: parent, group: group, state: f[0]})
		}
	}
	return rows, nil
}

// psTable asks ps, which it leaves out of the answer.
func psTable() ([]procRow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,pgid=,stat=")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // a worker's `kill 0` must not hit it
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var rows []procRow
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		parent, err2 := strconv.Atoi(f[1])
		group, err3 := strconv.Atoi(f[2])
		if err1 == nil && err2 == nil && err3 == nil && pid != cmd.Process.Pid {
			rows = append(rows, procRow{pid, parent, group, f[3]})
		}
	}
	return rows, nil
}

// ProcessGroupActive excludes zombies, which cannot act. A failed inventory is
// uncertainty. It must never be treated as proof that a group has stopped.
func ProcessGroupActive(pid int) (bool, error) {
	if pid <= 1 {
		return false, errors.New("invalid recorded process group")
	}
	rows, err := procTable()
	if err != nil && runtime.GOOS == "linux" { // ps would show another pid namespace
		return !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH), nil
	}
	if err != nil {
		if rows, err = psTable(); err != nil {
			return false, fmt.Errorf("cannot inspect recorded process group: %w", err)
		}
	}
	for _, r := range rows {
		if r.group == pid && !r.ended() {
			return true, nil
		}
	}
	return false, nil
}

func (r procRow) ended() bool {
	return strings.HasPrefix(r.state, "Z") || strings.HasPrefix(r.state, "X")
}

type family struct {
	me    int
	whole bool // the kernel keeps the family together
	// No way to follow (Linux without a /proc of its own, say): only the
	// owner's own group can be ended.
	blind bool
	// mu is held while children are collected and while signals are sent, so
	// no pid can be freed between the look at a child and its signal.
	mu     sync.Mutex
	worker int
	ended  chan int // the worker's exit code, once
	parent int      // the ajx that started this owner
	left   []int    // what the last stop could not end

	// Without a subreaper:
	kin      map[uint64]bool // unique numbers of the owner and all its descendants ever seen
	sessions map[int]bool    // sessions that one of them leads or led, with a live member at every look since
	forks    *forkWatch
	watched  map[uint64]bool
	unseen   bool // a new watch was set after the last look: what it forked before is not seen yet
}

func newFamily(follow bool) *family {
	f := &family{me: os.Getpid(), ended: make(chan int, 1)}
	_, err := procTable()
	f.whole = err == nil && !follow && becomeSubreaper()
	foreign := err != nil && runtime.GOOS == "linux" // a /proc of another pid namespace
	if me, ok := relativeOf(f.me); !f.whole && ok && !foreign {
		f.kin, f.sessions = map[uint64]bool{me.id: true}, map[int]bool{f.me: true}
		f.forks = newForkWatch()
	} else {
		f.blind = !f.whole
	}
	return f
}

// start launches the worker with nothing collected meanwhile.
func (f *family) start(cmd *exec.Cmd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	f.worker = cmd.Process.Pid
	return nil
}

func (f *family) collected(pid int, status syscall.WaitStatus) {
	if pid == f.worker {
		f.worker = 0
		code := status.ExitStatus()
		if status.Signaled() {
			code = -int(status.Signal())
		}
		f.ended <- code
	}
}

// collect takes in every child that ended; true when the kernel says there is
// no child at all. The caller holds mu.
func (f *family) collect() bool {
	for {
		target := -1
		if !f.whole { // ps is a child too, and os/exec waits for that one
			if target = f.worker; target == 0 {
				return true
			}
		}
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(target, &status, syscall.WNOHANG, nil)
		switch {
		case err == syscall.EINTR:
		case err != nil:
			return err == syscall.ECHILD
		case pid == 0:
			return false
		default:
			f.collected(pid, status)
		}
	}
}

// watch collects ended children, and follows the family where the kernel does
// not keep it together. When ajx is gone and nothing of the family is left,
// it calls alone: there is nothing an owner could still be asked for.
func (f *family) watch(childEnded <-chan os.Signal, alone func()) {
	var next time.Time
	if !f.whole && !f.blind {
		go func() {
			spare := 0.0 // seconds this may still use: a tenth of the time that passes, a fork storm or not
			for last := time.Now(); ; {
				began := time.Now()
				f.mu.Lock()
				for i := 0; i < 4; i++ {
					if _, err := f.look(); err != nil || !f.unseen {
						break
					}
				}
				f.mu.Unlock()
				spare = min(0.1, spare+began.Sub(last).Seconds()/10) - time.Since(began).Seconds()
				last = began
				if f.forks == nil {
					time.Sleep(500 * time.Millisecond)
				} else {
					if spare < 0 {
						time.Sleep(min(50*time.Millisecond, time.Duration(-10*spare*float64(time.Second))))
					}
					f.forks.wait(2 * time.Second)
				}
			}
		}()
	}
	for {
		select {
		case <-childEnded:
		case <-time.After(200 * time.Millisecond):
		}
		f.mu.Lock()
		none := f.collect()
		if os.Getppid() != f.parent && f.worker == 0 && time.Now().After(next) {
			next = time.Now().Add(time.Second)
			if !f.whole {
				live, err := f.look()
				none = err == nil && len(live) == 0
			}
			if none {
				alone()
			}
		}
		f.mu.Unlock()
	}
}

// closeBooks leaves the owner's last word for an ajx that comes later, and
// ends the owner. The token shows whose word it is. The caller holds mu.
func (f *family) closeBooks(control, token string) {
	proof := "unproven"
	if f.whole {
		proof = "none"
	}
	_ = writeProcessJSON(filepath.Join(control, "ended.json"), map[string]string{"descendants": proof, "token": token})
	os.Exit(0)
}

// end ends every descendant; false when something is left, which is then in
// f.left (0: a child that cannot be seen).
func (f *family) end(ask time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.whole {
		f.left = f.endChildren(ask)
		return len(f.left) == 0
	}
	left, err := []int(nil), errors.New("no process list")
	if f.blind {
		_ = syscall.Kill(-f.me, syscall.SIGTERM)
		time.Sleep(ask)
	} else {
		left, err = f.endKnown(ask)
	}
	if err != nil {
		// No way to look: end the owner's own group, itself included.
		_ = syscall.Kill(-f.me, syscall.SIGKILL)
	}
	f.left = left
	return len(left) == 0
}

func (f *family) children() (out []int) {
	rows, _ := procTable()
	for _, r := range rows {
		if r.parent == f.me && uncollected(r.pid) {
			out = append(out, r.pid)
		}
	}
	sort.Ints(out)
	return out
}

func (f *family) endChildren(ask time.Duration) []int {
	begun, asked := time.Now(), map[int]bool{}
	_ = syscall.Kill(-f.me, syscall.SIGTERM) // the owner itself does not end on TERM
	for {
		force := time.Since(begun) >= ask
		for _, pid := range f.children() {
			group, err := syscall.Getpgid(pid)
			if err != nil {
				group = 0
			}
			if force {
				// KILL first, whatever its state: one whose main thread ended
				// looks ended and still runs. Then its group, all at once: a
				// child that forks and ends faster than one look cannot outrun
				// that. The number is held by the uncollected child.
				_ = syscall.Kill(pid, syscall.SIGKILL)
				if group > 1 && group != f.me {
					_ = syscall.Kill(-group, syscall.SIGKILL)
				}
			} else if !asked[pid] {
				asked[pid] = true
				if group == pid { // TERM once each: some programs read a second one as "quit now"
					_ = syscall.Kill(-pid, syscall.SIGTERM)
				} else if group != f.me {
					_ = syscall.Kill(pid, syscall.SIGTERM)
				}
			}
		}
		if f.collect() {
			return nil
		}
		if time.Since(begun) >= ask+familyForce {
			if left := f.children(); len(left) > 0 {
				return left
			}
			return []int{0}
		}
		if force {
			time.Sleep(2 * time.Millisecond)
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// relative is a process with its unique number and that of the process that
// started it.
type relative struct {
	pid        int
	id, parent uint64
}

func sessionOf(pid int) int {
	sid, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		return 0
	}
	return int(sid)
}

// look brings `kin` up to date and returns the live descendants, pid to unique
// number. The caller holds mu.
//
// One belongs to the family when a member started it, or when it is in a
// session a member leads or led. A session holds its number while it has a
// member, so a session that was never seen empty is still the same one.
func (f *family) look() (map[int]uint64, error) {
	rows, ok := relatives()
	if !ok {
		return nil, errors.New("no process list")
	}
	ids, session, used := map[int]uint64{}, map[int]int{}, map[int]bool{}
	for _, r := range rows {
		ids[r.pid], session[r.pid] = r.id, sessionOf(r.pid)
		used[session[r.pid]] = true
	}
	for s := range f.sessions {
		if leader, there := ids[s]; !used[s] || there && !f.kin[leader] {
			delete(f.sessions, s)
		}
	}
	for found := true; found; {
		found = false
		for _, r := range rows {
			if !f.kin[r.id] && (f.kin[r.parent] || f.sessions[session[r.pid]]) {
				f.kin[r.id], found = true, true
			}
			if f.kin[r.id] && session[r.pid] == r.pid && !f.sessions[r.pid] {
				f.sessions[r.pid], found = true, true
			}
		}
	}
	f.unseen = false
	live, watched := map[int]uint64{}, map[uint64]bool{}
	for _, r := range rows {
		if !f.kin[r.id] || r.pid == f.me {
			continue
		}
		live[r.pid] = r.id
		if f.forks != nil && f.watched[r.id] {
			watched[r.id] = true
		} else if f.forks != nil && f.forks.add(r.pid) {
			watched[r.id], f.unseen = true, true
		}
	}
	f.watched = watched
	return live, nil
}

func (f *family) endKnown(ask time.Duration) ([]int, error) {
	begun, asked := time.Now(), map[uint64]bool{}
	_, _ = f.look() // first of all: a member is best known while its parent lives
	_ = syscall.Kill(-f.me, syscall.SIGTERM)
	for {
		f.collect()
		force := time.Since(begun) >= ask
		live, err := f.look()
		if err != nil {
			if time.Since(begun) >= ask+familyForce {
				return nil, err
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if len(live) == 0 {
			return nil, nil
		}
		if time.Since(begun) >= ask+familyForce {
			var left []int
			for pid := range live {
				left = append(left, pid)
			}
			sort.Ints(left)
			return left, nil
		}
		for pid, id := range live {
			sig := syscall.SIGKILL
			if !force {
				sig = syscall.SIGTERM
				group, err := syscall.Getpgid(pid)
				if asked[id] || err != nil || group == f.me { // its group had it already
					continue
				}
			}
			asked[id] = true
			if now, ok := relativeOf(pid); ok && now.id == id { // still that very process
				_ = syscall.Kill(pid, sig)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// RecordedFamilyEnded reports whether the stopped worker's owner had proof
// that no descendant is left. False for an owner that was killed, that ran on
// a system without such proof, or that an older ajx started.
func RecordedFamilyEnded(record string) bool {
	var rec ProcessRecord
	return readProcessJSON(record, &rec) == nil && rec.Stopped && rec.Descendants == "none"
}

// familyProof is the last word of the record's owner; false when it left none.
func familyProof(rec ProcessRecord) (string, bool) {
	var ended struct{ Descendants, Token string }
	if readProcessJSON(filepath.Join(filepath.Dir(rec.Socket), "ended.json"), &ended) != nil || ended.Token != rec.Token {
		return "", false
	}
	if ended.Descendants == "none" {
		return "none", true
	}
	return "unproven", true
}
