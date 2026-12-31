package util

import (
	"os"
	"syscall"
	"time"
)

// ChangedBefore: the last change of what stands at path, also of its name or rights, was before then. A copy is always new.
func ChangedBefore(path string, then time.Time) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && changeTime(st).Before(then)
}
