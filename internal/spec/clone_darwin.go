package spec

import (
	"os"

	"golang.org/x/sys/unix"
)

// clone lets the file system share the bytes of source with a new file, where it can (APFS).
func clone(_ *os.File, source, target string) error {
	if err := unix.Clonefile(source, target, unix.CLONE_NOFOLLOW); err != nil {
		return cloneError(err)
	}
	return unix.Chflags(target, 0) // a locked one could not be removed
}
