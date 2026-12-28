package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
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
// is recorded as confirmed. Elsewhere (macOS) the owner signals its own process
// group and nothing else. While the worker runs it looks, reading only, who
// else descends from it, and names those that still run at the end. It can miss
// one, so that result is never "confirmed".
//
// Every signal of the owner goes through family.signal.

const (
	familyAsk        = time.Second     // from TERM to KILL; ends as soon as nothing is left
	familyAskAtLimit = 5 * time.Second // the same at the time limit: an agent may still save its session
	familyForce      = 3 * time.Second // how long the owner goes on with KILL
)

// guardMode is what the owner finds in processGuardEnv; tests set it to
// "follow" to behave as on a system without a child subreaper.
var guardMode = "1"

const (
	// WorkerUnproven is the worker_cleanup status when the worker's own group
	// has ended and the system gives no proof about the rest: ajx names what
	// else it saw, `confirmed` stays false, and the attempt goes on.
	WorkerUnproven = "stopped_unproven"
	FamilyEnded    = "the worker and every process it started have ended"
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

// RecordedWorkerLeft names what the worker started and still runs, before it
// is stopped. (Not seen on a Mac: a process in a session of its own.)
func RecordedWorkerLeft(record string) (left []string) {
	var rec ProcessRecord
	if readProcessJSON(record, &rec) != nil || rec.Stopped || rec.PID <= 1 {
		return nil
	}
	rows, err := procTable()
	if err != nil {
		rows, _ = psTable()
	}
	for _, r := range rows {
		if (r.group == rec.PID || r.parent == rec.PID) && r.pid != rec.PID && !r.ended() {
			left = append(left, processName(r.pid))
		}
	}
	return left
}

// LostSince reports whether something of left, what RecordedWorkerLeft gave
// once, was ended: by an ajx, or with its owner. What ended by itself while the
// owner looked after it is no loss: a check that was asked at once could have
// missed it too. A restart of the machine also ends what a [[setup]] had started,
// so it counts whatever left holds; a Mac has no boot id, there only the owner
// tells. known: left was recorded; else there may have been something.
func LostSince(record string, left []string, known bool) bool {
	var rec ProcessRecord
	if readProcessJSON(record, &rec) != nil {
		return false
	}
	boot, _, linux := strings.Cut(rec.Started, ":")
	own, _ := ProcessStart(os.Getpid())
	if today, _, _ := strings.Cut(own, ":"); linux && boot != "" && today != "" && today != boot {
		return true
	}
	if known && len(left) == 0 {
		return false
	}
	if rec.Stopped {
		return true
	}
	// In this order: the owner writes its last word and then ends, so when it does not run any more, the word is there.
	return RecordedWorker(record) != WorkerChildRuns && !rec.lastWord()
}

func (r procRow) ended() bool {
	return strings.HasPrefix(r.state, "Z") || strings.HasPrefix(r.state, "X")
}

type family struct {
	me    int
	whole bool // the kernel keeps the family together
	blind bool // no way to look either (Linux without a /proc of its own, say)
	// mu is held while children are collected and while signals are sent, so
	// no pid can be freed between the look at a child and its signal.
	mu     sync.Mutex
	worker int
	ended  chan int // the worker's exit code, once
	parent int      // the ajx that started this owner
	left   []int    // what the last stop could not end

	above, aboveGroups map[int]bool // ajx, the shell it runs in, and so on: never to be signalled
	running            []string     // without a subreaper: what still runs outside the owner's group, by name
	forceGroup         bool         // the group is to get KILL, the owner with it, once its last word is said

	// Without a subreaper:
	self     relative          // the owner: only to know its own child by
	rows     []relative        // what the last look read
	members  map[uint64]bool   // unique numbers of the worker and all its descendants ever seen
	versions map[uint64]uint64 // every version one of them was seen with, and whose it is
	forks    *forkWatch
	watched  map[uint64]bool
	unseen   bool         // a new watch was set after the last look: what it forked before is not seen yet
	reading  atomic.Int32 // outputs the owner reads on (capture.handOver)
}

func newFamily(follow bool) *family {
	f := &family{me: os.Getpid(), ended: make(chan int, 1)}
	rows, err := procTable()
	f.above, f.aboveGroups = aboveOf(os.Getppid(), rows)
	f.whole = err == nil && !follow && becomeSubreaper()
	foreign := err != nil && runtime.GOOS == "linux" // a /proc of another pid namespace
	me, ok := relativeOf(f.me)
	parent, there := relativeOf(os.Getppid())
	// The numbers are trusted only when they name what is known: our parent.
	if !f.whole && ok && there && !foreign && me.startedBy(parent) {
		f.self = me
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
	if !f.whole && !f.blind {
		// The worker alone is the root: the owner starts others itself (ps).
		if w, ok := relativeOf(f.worker); ok && w.startedBy(f.self) {
			f.members, f.versions = map[uint64]bool{w.id: true}, map[uint64]uint64{w.version: w.id}
		} else {
			f.blind = true // they do not name our own child: follow nobody
		}
	}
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
			// Seconds this may still use: a tenth of the time that passes in a fork
			// storm (a build), and more for a moment: what starts a server is gone in
			// milliseconds.
			const most = 0.3
			spare := most
			full := time.Time{} // when a full look is due
			var forked []int
			for last := time.Now(); ; {
				began := time.Now()
				f.mu.Lock()
				for _, pid := range forked { // before the list: a shell can be gone in a moment, and its version with it
					if r, ok := relativeOf(pid); ok && f.members[r.id] && f.versions[r.version] == 0 {
						f.versions[r.version] = r.id
					}
				}
				for i := 0; i < 4; i++ {
					quick := began.Before(full)
					if !quick {
						full = began.Add(2 * time.Second)
					}
					if _, err := f.look(quick); err != nil || !f.unseen {
						break
					}
				}
				f.mu.Unlock()
				spare = max(-most, min(most, spare+began.Sub(last).Seconds()/10)-time.Since(began).Seconds())
				last = began
				if f.forks == nil {
					time.Sleep(500 * time.Millisecond)
				} else {
					if spare < 0 {
						time.Sleep(min(50*time.Millisecond, time.Duration(-10*spare*float64(time.Second))))
					}
					forked = f.forks.wait(2 * time.Second)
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
				inside, known := groupMembers(f.me)
				none = known && inside == 0 && f.reading.Load() == 0 // one that writes can be one it did not see
				if !f.blind {
					live, err := f.look(false)
					none = none && len(live) == 0 && (err == nil || f.blind)
				}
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
func (f *family) closeBooks(control string, last lastWord) {
	_ = writeProcessJSON(filepath.Join(control, "ended.json"), last)
	if f.forceGroup {
		f.signal(f.me, true, syscall.SIGKILL)
	}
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
	f.endGroup(ask)
	return true
}

var sendSignal = syscall.Kill // tests put a recorder here

// aboveOf gives pid and every process above it, with the groups they are in.
func aboveOf(pid int, rows []procRow) (pids, groups map[int]bool) {
	parent := map[int]int{}
	for _, r := range rows {
		parent[r.pid] = r.parent
	}
	pids, groups = map[int]bool{}, map[int]bool{}
	for ; pid > 1 && !pids[pid]; pid = parent[pid] {
		pids[pid] = true
		if group, err := syscall.Getpgid(pid); err == nil {
			groups[group] = true
		}
	}
	return pids, groups
}

// signal is the one place that sends a signal. Allowed is the owner's own
// group, and, where the kernel keeps the family together, a child of the owner
// that is not collected yet, or that child's group. The kernel itself is asked
// whether it is one. Everything else is refused: 0, 1, a negative number, the
// owner alone, ajx and all above it. It returns the number it went to, or 0.
// The caller holds mu.
func (f *family) signal(child int, group bool, sig syscall.Signal) int {
	if child <= 1 || f.above[child] || child == os.Getppid() {
		return 0
	}
	target := child
	switch {
	case child == f.me:
		if !group || syscall.Getpgrp() != f.me { // a group this process does not lead is not its own
			return 0
		}
		target = -f.me
	case !f.whole || !uncollected(child):
		return 0
	case group:
		number, err := syscall.Getpgid(child)
		// A number is safe while its holder cannot let go of it: a leader's own
		// pid, or the group of a child that ended and is not collected. A live
		// child could leave its group right now, and the number could go to a
		// stranger before the signal.
		if err != nil || number <= 1 || number == f.me || f.aboveGroups[number] || number != child && !childEnded(child) {
			return 0
		}
		target = -number
	}
	_ = sendSignal(target, sig)
	return target
}

func (f *family) children() (out []int) {
	rows, _ := procTable()
	for _, r := range rows {
		if r.pid > 1 && r.parent == f.me && uncollected(r.pid) {
			out = append(out, r.pid)
		}
	}
	slices.Sort(out)
	return out
}

func (f *family) endChildren(ask time.Duration) []int {
	begun, asked := time.Now(), map[int]bool{}
	f.signal(f.me, true, syscall.SIGTERM) // the owner itself does not end on TERM
	for {
		force := time.Since(begun) >= ask
		for _, pid := range f.children() {
			if force {
				// KILL by pid, whatever /proc says: one whose main thread ended
				// looks ended and still runs. Once it has ended, its group, all
				// at once, and only then collect it: a child that forks and ends
				// faster than one look cannot outrun that.
				f.signal(pid, false, syscall.SIGKILL)
				if childEnded(pid) {
					f.signal(pid, true, syscall.SIGKILL)
					var status syscall.WaitStatus
					if got, err := syscall.Wait4(pid, &status, 0, nil); err == nil && got == pid {
						f.collected(pid, status)
					}
				}
			} else if !asked[pid] {
				asked[pid] = true
				group, _ := syscall.Getpgid(pid)
				if group != f.me { // TERM once each: some programs read a second one as "quit now"
					f.signal(pid, group == pid, syscall.SIGTERM)
				}
			}
		}
		if force && childless() || !force && f.collect() {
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
// relative is what the system says about one process. id is never given twice
// and never changes. version is new at each start of a program (exec), and is
// never given twice either in one run of the system. starter is the version
// the parent had when it made this process: it stays when the parent ends and
// when this process starts another program (macOS 15.4 and later).
type relative struct {
	pid                  int
	id, version, starter uint64
	ended                bool // and not collected yet
}

func (r relative) startedBy(parent relative) bool {
	return parent.version != 0 && r.starter == parent.version && r.id > parent.id
}

// look brings members up to date and returns the live ones, pid to unique
// number. The caller holds mu.
//
// Only one thing makes a member: its starter is a version that a member had.
// No session, no group, no pid, no name. On 2026-12-22 "is in the owner's
// session" took the kernel (pid 0) for family, and so every process of a Mac.
// One whose parent was never seen is not a member: ajx says that it can miss some.
//
// A shell that starts a server lives for some milliseconds, and most processes
// are known strangers: a quick look asks about the others only. (A stranger's
// pid that changed hands is found at the next full look.)
func (f *family) look(quick bool) (map[int]uint64, error) {
	known := map[int]relative{}
	for _, r := range f.rows {
		if quick && !f.members[r.id] {
			known[r.pid] = r
		}
	}
	rows, ok := relatives(known)
	if !ok {
		return nil, errors.New("no process list")
	}
	f.rows = rows
	return f.update(rows)
}

func (f *family) update(rows []relative) (map[int]uint64, error) {
	ids, versions := map[uint64]bool{}, map[uint64]bool{}
	for _, r := range rows {
		if ids[r.id] || versions[r.version] {
			return nil, errors.New("two processes with one number")
		}
		ids[r.id], versions[r.version] = true, true
	}
	for found := true; found; {
		found = false
		for _, r := range rows {
			if holder, known := f.versions[r.starter]; !f.members[r.id] && known && r.id > holder {
				f.members[r.id] = true
			}
			if _, known := f.versions[r.version]; f.members[r.id] && !known {
				f.versions[r.version], found = r.id, true
			}
		}
	}
	for _, r := range rows {
		if holder, known := f.versions[r.version]; known && holder != r.id {
			f.blind = true // the numbers came round: they prove nothing any more
			return nil, errors.New("a version of the family belongs to another process")
		}
	}
	f.unseen = false
	live, watched := map[int]uint64{}, map[uint64]bool{}
	for _, r := range rows {
		if !f.members[r.id] || r.ended {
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

// endGroup ends the owner's own group. It looks who else of the family still
// runs, and signals nobody else.
func (f *family) endGroup(ask time.Duration) {
	begun, others := time.Now(), map[int]uint64{}
	for i := 0; i < 4 && !f.blind; i++ { // first of all: a member is best known while its parent lives
		if _, err := f.look(i == 0); err != nil || !f.unseen {
			break
		}
	}
	f.signal(f.me, true, syscall.SIGTERM)
	for {
		f.collect()
		inside, known := groupMembers(f.me)
		looked := f.blind
		if !f.blind {
			if live, err := f.look(false); err == nil {
				looked = true
				others = map[int]uint64{}
				for pid, id := range live {
					if group, err := syscall.Getpgid(pid); err == nil && group != f.me {
						others[pid] = id
					}
				}
			}
		}
		if f.blind {
			others = nil
		}
		if known && inside == 0 && looked || time.Since(begun) >= ask {
			f.forceGroup = !known || inside != 0
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.running = nil
	for _, pid := range slices.Sorted(maps.Keys(others)) {
		name := processName(pid)
		if r, ok := relativeOf(pid); ok && !r.ended && r.id == others[pid] { // still the same one
			f.running = append(f.running, name)
		}
	}
}

// processName gives "12 (node)": the program's name only, arguments can hold a
// secret. The system is asked and not ps: that is born in the owner's group,
// and a worker that signals its group without pause ends it at once.
func processName(pid int) string {
	name := []rune(strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return -1
	}, programName(pid)))
	if len(name) == 0 {
		return strconv.Itoa(pid)
	}
	return fmt.Sprintf("%d (%s)", pid, string(name[:min(len(name), 40)]))
}

// UnprovenReason is what to say when the end of the whole family is not proven.
// The command that ends what is left is given only just after the owner said
// so: this is also read from a record of last week, and then the numbers can
// belong to anybody.
func UnprovenReason(record string) string {
	rec, err := readLaunch(record)
	if err != nil || len(rec.Left) == 0 {
		return "the worker's process group has ended; ajx saw no other process of the worker, and cannot prove that there is none"
	}
	when, way := "", "If you do not need them, look for them by name: the numbers can belong to other programs now."
	if rec.LeftAt > 0 {
		when = time.Unix(rec.LeftAt, 0).UTC().Format(" at 2006-01-02 15:04:05 UTC")
	}
	if age := time.Now().Unix() - rec.LeftAt; age >= 0 && age < 60 {
		pids := pidsOf(rec.Left)
		way = "If you do not need them, look first with `ps -p " + strings.Join(pids, ",") + "` (a number can belong to another program " +
			"later), then end them yourself with `kill " + strings.Join(pids, " ") + "`."
	}
	return "the worker's process group has ended, but these processes that it started were still running" + when + ": " +
		strings.Join(rec.Left, ", ") + ". ajx does not end them on this system. " + way + " There may be others that ajx did not see"
}

// pidsOf takes the numbers out of "12 (node)".
func pidsOf(names []string) (pids []string) {
	for _, name := range names {
		pid, _, _ := strings.Cut(name, " ")
		pids = append(pids, pid)
	}
	return pids
}

// RecordedFamilyEnded reports whether the stopped worker's owner had proof
// that no descendant is left. False for an owner that was killed, that ran on
// a system without such proof, or that an older ajx started.
func RecordedFamilyEnded(record string) bool {
	rec, err := readLaunch(record)
	return err == nil && rec.Stopped && rec.Descendants == "none"
}

// lastWord takes in what the record's owner said when it ended, on this ajx's
// own line or in its folder; false when it said nothing.
func (rec *ProcessRecord) lastWord() bool {
	var ended lastWord
	if line := lineTo(*rec); line != nil {
		select {
		case <-line.gone:
		case <-time.After(time.Second):
		}
		select {
		case ended = <-line.last:
		default:
		}
	}
	if ended.Token != rec.Token &&
		(readProcessJSON(filepath.Join(filepath.Dir(rec.Socket), "ended.json"), &ended) != nil || ended.Token != rec.Token) {
		return false
	}
	rec.Descendants, rec.Left, rec.LeftAt = "unproven", ended.Left, ended.LeftAt
	if ended.Descendants == "none" {
		rec.Descendants = "none"
	}
	return true
}

// active: a process of the owner's group can still act. No new process gets a
// number that a living group has, so a stranger with the owner's pid (after a
// restart of the machine or the container) shows that the whole group ended.
func (rec *ProcessRecord) active() (bool, error) {
	if now, _ := ProcessStart(rec.PID); rec.Started != "" && now != "" && now != rec.Started {
		return false, nil
	}
	return ProcessGroupActive(rec.PID)
}
