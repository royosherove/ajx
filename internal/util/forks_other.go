//go:build !darwin

package util

import "time"

// forkWatch needs kqueue; elsewhere the owner looks at a fixed pace.
type forkWatch struct{}

func newForkWatch() *forkWatch          { return nil }
func (*forkWatch) add(int) bool         { return false }
func (*forkWatch) wait(d time.Duration) { time.Sleep(d) }
