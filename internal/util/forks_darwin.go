package util

import (
	"syscall"
	"time"
)

// forkWatch tells when a watched process forks, so a short-lived parent is
// seen before it ends and its child loses the link to the worker.
type forkWatch struct{ queue int }

func newForkWatch() *forkWatch {
	queue, err := syscall.Kqueue()
	if err != nil {
		return nil
	}
	syscall.CloseOnExec(queue)
	return &forkWatch{queue}
}

func (w *forkWatch) add(pid int) bool {
	var change syscall.Kevent_t
	syscall.SetKevent(&change, pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_CLEAR)
	change.Fflags = syscall.NOTE_FORK
	_, err := syscall.Kevent(w.queue, []syscall.Kevent_t{change}, nil, nil)
	return err == nil
}

// wait returns when a watched process forked, or after d.
func (w *forkWatch) wait(d time.Duration) {
	timeout := syscall.NsecToTimespec(int64(d))
	n, err := syscall.Kevent(w.queue, nil, make([]syscall.Kevent_t, 64), &timeout)
	if n < 1 && err != nil {
		time.Sleep(50 * time.Millisecond)
	}
}
