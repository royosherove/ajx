package util

import (
	"time"

	"golang.org/x/sys/unix"
)

// Born is when the file or folder at path was made: no copy, move or change gives it another one. Zero when the disk does not tell.
func Born(path string) time.Time {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BTIME, &st); err != nil || st.Mask&unix.STATX_BTIME == 0 || st.Btime.Sec == 0 {
		return time.Time{}
	}
	return time.Unix(st.Btime.Sec, int64(st.Btime.Nsec))
}
