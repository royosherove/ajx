package spec

import (
	"os"

	"golang.org/x/sys/unix"
)

// clone lets the file system share the bytes of source with a new file, where it can (APFS).
func clone(in *os.File, source, target string) error {
	if err := unix.Clonefile(source, target, unix.CLONE_NOFOLLOW); err != nil {
		return cloneError(err)
	}
	const locked = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.SF_IMMUTABLE | unix.SF_APPEND
	var info unix.Stat_t
	if err := unix.Fstat(int(in.Fd()), &info); err != nil || info.Flags&locked == 0 {
		return err
	}
	return unix.Chflags(target, 0) // it could not be removed
}
