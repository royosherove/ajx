//go:build !linux && !darwin

package util

import "time"

// On other systems the owner ends its own group only, and says that it cannot
// prove more.

func becomeSubreaper() bool           { return false }
func uncollected(int) bool            { return false }
func childEnded(int) bool             { return false }
func childless() bool                 { return false }
func processEnded(int) bool           { return false }
func relatives() ([]relative, bool)   { return nil, false }
func relativeOf(int) (relative, bool) { return relative{}, false }

func ProcessStart(int) (string, time.Time) { return "", time.Time{} }

func programName(int) string            { return "" }
func startedBy(relative, relative) bool { return false }

type forkWatch struct{}

func newForkWatch() *forkWatch          { return nil }
func (*forkWatch) add(int) bool         { return false }
func (*forkWatch) wait(d time.Duration) { time.Sleep(d) }
