package util

import (
	"os"
	"syscall"
	"time"
)

// Born is when the file or folder at path was made: no copy, move or change gives it another one. Zero when the disk does not tell.
func Born(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Birthtimespec.Sec <= 0 {
		return time.Time{}
	}
	return time.Unix(st.Birthtimespec.Unix())
}
