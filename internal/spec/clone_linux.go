package spec

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// clone lets the file system share the bytes of in with a new file, where it can (xfs, btrfs).
func clone(in *os.File, _, target string) error {
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = errors.Join(unix.IoctlFileClone(int(out.Fd()), int(in.Fd())), out.Close())
	if err != nil {
		_ = os.Remove(target)
	}
	return cloneError(err)
}
