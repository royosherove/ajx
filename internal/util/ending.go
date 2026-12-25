package util

import (
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// What this process started and has to end when it gives up waiting (EndNow).
var ending = struct {
	mu      sync.Mutex
	on      bool
	groups  map[*Leftover]bool
	records map[string]bool // launch records of workers, the ended ones too
	cut     string          // the first container that may outlive what this process ended: where to look is the same for all
}{groups: map[*Leftover]bool{}, records: map[string]bool{}}

// StartGroup starts cmd, which leads a process group of its own, and notes the
// group until End is called. After EndNow it does not return: see HoldIfEnding.
func StartGroup(cmd *exec.Cmd) (*Leftover, error) {
	HoldIfEnding()
	ending.mu.Lock()
	if ending.on { // it came in between
		ending.mu.Unlock()
		select {}
	}
	defer ending.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	l := &Leftover{pid: cmd.Process.Pid}
	ending.groups[l] = true
	return l, nil
}

// NoteRecord notes the launch record of a worker that EndNow has to end.
func NoteRecord(path string) {
	HoldIfEnding()
	ending.mu.Lock()
	defer ending.mu.Unlock()
	ending.records[path] = true
}

// HoldIfEnding stops the caller for good once EndNow was called. The process is
// about to exit, and a run whose command EndNow ended must not write down that
// the command failed or was cut by the person: its stage stays "running" on
// record, as after a kill, and a rerun does that stage again.
func HoldIfEnding() {
	ending.mu.Lock()
	on := ending.on
	ending.mu.Unlock()
	if on {
		select {}
	}
}

// EndNow is for an end of the process that waits for no cleanup. From here on
// nothing new starts. Commands get KILL at once. Workers are ended by their
// owners as at any stop (TERM, KILL after a second). wait gives what it could
// not see end within limit: one sentence each, with the number and the command
// that ends it.
func EndNow() (wait func(limit time.Duration) []string) {
	ending.mu.Lock()
	ending.on = true
	var groups []*Leftover
	for l := range ending.groups {
		groups = append(groups, l)
	}
	left := map[string]chan string{}
	for path := range ending.records {
		left[path] = make(chan string, 1)
	}
	ending.mu.Unlock()
	for _, l := range groups {
		l.killSession()
	}
	for path, answer := range left {
		if rec, err := readLaunch(path); err == nil && rec.PID > 1 && !rec.Stopped {
			noteCut(cutDocker(below(rec.PID)))
		}
		go func() { answer <- workerLeft(path, StopRecordedProcess(path)) }()
	}
	return func(limit time.Duration) (said []string) {
		until := time.Now().Add(limit)
		for _, l := range groups {
			left := l.killSession()
			for len(left) > 0 && time.Now().Before(until) {
				time.Sleep(10 * time.Millisecond)
				left = l.killSession()
			}
			if len(left) > 0 {
				said = append(said, "a command may still run: end it with `kill -9 "+strings.Join(left, " ")+"`")
			}
		}
		ending.mu.Lock()
		if ending.cut != "" {
			said = append(said, ending.cut+" may still run")
		}
		ending.mu.Unlock()
		for path, answer := range left {
			var text string
			select {
			case text = <-answer:
			case <-time.After(time.Until(until)):
				text = workerLeft(path, errors.New("its end was not confirmed in time"))
			}
			if text != "" {
				said = append(said, text)
			}
		}
		return said
	}
}

func noteCut(cut []Stray) {
	ending.mu.Lock()
	defer ending.mu.Unlock()
	if len(cut) > 0 && ending.cut == "" {
		ending.cut = cut[0].Name
	}
}

func (l *Leftover) cutByEndNow() []Stray {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cut
}

// killSession sends KILL to what still runs of the command (session.go says how
// that is found) and gives their numbers. The session's number belongs to nobody
// else as long as it has a member. EndNow and its wait ask within moments of each
// other: a number given anew meanwhile would have to go round all others first.
func (l *Leftover) killSession() (left []string) {
	if _, err := sessionTable(); err != nil { // only the group is known then
		if l.alive() {
			killpg(l.pid, syscall.SIGKILL)
			return []string{"-" + strconv.Itoa(l.pid)}
		}
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over || l.pid <= 1 {
		return nil
	}
	members, refused := sessionMembers(l.pid, true)
	if len(l.cut) == 0 {
		l.cut = cutDocker(append(slices.Collect(maps.Keys(members)), refused...))
		noteCut(l.cut)
	}
	for pid, m := range members {
		_ = m.send(syscall.SIGKILL)
		m.release()
		left = append(left, strconv.Itoa(pid))
	}
	for _, pid := range refused { // another user's: once its parent is gone, only this still knows it
		if !slices.ContainsFunc(l.stuck, func(s Stray) bool { return s.PID == pid }) {
			l.stuck = append(l.stuck, strayOf(pid))
		}
	}
	for _, s := range l.stuck {
		if s.Runs() {
			left = append(left, strconv.Itoa(s.PID))
		}
	}
	return left
}

// workerLeft says what may still run of the worker with this record; "" for nothing.
func workerLeft(path string, stopErr error) string {
	rec, _ := readLaunch(path)
	if stopErr == nil {
		if len(rec.Left) > 0 {
			return UnprovenReason(path)
		}
		return ""
	}
	kill := ""
	var stuck *leftError
	if errors.As(stopErr, &stuck) {
		kill = " " + strings.Join(stuck.pids, " ")
	} else if rec.PID > 1 {
		kill = " -" + strconv.Itoa(rec.PID)
	}
	if kill != "" {
		kill = ": end it with `kill -9" + kill + "`"
	}
	return fmt.Sprintf("the agent may still run (%v)%s", stopErr, kill)
}

// leftError names the processes that a worker's owner could not end.
type leftError struct{ pids []string }

func (e *leftError) Error() string {
	return "worker process group did not stop; cleanup is unconfirmed (still running: pid " + strings.Join(e.pids, ", ") + ")"
}

// recordLocks: two stops of one worker, a run's own and EndNow's, go one after
// the other, so that the second finds the first one's result on record.
var recordLocks sync.Map

func lockRecord(path string) (unlock func()) {
	mu, _ := recordLocks.LoadOrStore(path, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}
