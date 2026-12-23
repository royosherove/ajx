//go:build !linux && !darwin

package util

import (
	"syscall"
	"time"
)

// On other systems the owner ends its own group only, and says that it cannot
// prove more.

func becomeSubreaper() bool           { return false }
func uncollected(int) bool            { return false }
func childEnded(int) bool             { return false }
func childless() bool                 { return false }
func relatives() ([]relative, bool)   { return nil, false }
func relativeOf(int) (relative, bool) { return relative{}, false }

func programName(int) string            { return "" }
func startedBy(relative, relative) bool { return false }

// No pidfd here, and a child outside the command's session is only named.
func nowOf(int) (string, int)               { return "", 0 }
func parentOf(int) int                      { return 0 }
func processEnded(pid int) bool             { return sessionOf(pid) == 0 } // of one not collected too
func holdProcess(int) int                   { return -1 }
func pidfdSignal(int, syscall.Signal) error { return syscall.ENOSYS }

type forkWatch struct{}

func newForkWatch() *forkWatch          { return nil }
func (*forkWatch) add(int) bool         { return false }
func (*forkWatch) wait(d time.Duration) { time.Sleep(d) }
