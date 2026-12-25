package util

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// A workspace has the modes of the starting files, which a worker's build, git
// or a container of another user can need. So it is a folder above it that
// keeps other users of the machine out. The same rules as
// skills/ajx/lib/ajx/closed_folder.py.

// Admits says who can get to folder, by the modes of it and of all folders above
// it. others: every user of the machine. more: somebody whom no person chose: every
// user, or the caller's own first group, which on a Mac is everybody's (not one with
// the caller's own number, as Linux makes for each user). Without more a folder in there needs no closing: the way to it is closed, or open only
// to a group that a person chose.
func Admits(folder string) (others, more bool) {
	others, more = true, true
	for dir := RealPath(folder); ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(dir); err == nil {
			own, ok := st.Sys().(*syscall.Stat_t)
			mine := ok && (own.Uid == 0 || int(own.Uid) == os.Geteuid()) // else its owner is another user who gets in
			if mine && st.Mode().Perm()&0o001 == 0 {
				others = false
				if st.Mode().Perm()&0o010 == 0 || int(own.Gid) != os.Getegid() || os.Getegid() == os.Geteuid() || st.Mode()&fs.ModeSetgid != 0 {
					more = false
				}
			}
		}
		if dir == filepath.Dir(dir) {
			return others, more
		}
	}
}

// ClosedMode is the mode of the folder above a workspace in root. otherUser: the
// trial runs something as another user, who must get through.
func ClosedMode(root string, otherUser bool) fs.FileMode {
	if _, more := Admits(root); !more {
		return 0o755 // who gets as far as root is meant to
	}
	if otherUser {
		return 0o711 // its random names cannot be listed
	}
	if st, err := os.Stat(root); err == nil && st.Mode()&fs.ModeSetgid != 0 && st.Mode().Perm()&0o022 == 0o020 {
		return 0o750 // a folder that a group shares: what is made in it belongs to the group
	}
	return 0o700
}

// CallersFolder: a real folder of the caller is there, no link to one.
func CallersFolder(path string) bool {
	st, err := os.Lstat(path)
	if err != nil {
		return false
	}
	own, ok := st.Sys().(*syscall.Stat_t)
	return st.IsDir() && ok && int(own.Uid) == os.Geteuid()
}

// MakeClosed makes path with that mode, whatever the umask. One that is there
// already must be ours.
func MakeClosed(path string, mode fs.FileMode) error {
	err := os.Mkdir(path, 0o700)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !CallersFolder(path) {
		return fmt.Errorf("%s is there already and is not a folder of yours", path)
	}
	return os.Chmod(path, mode|st.Mode()&fs.ModeSetgid)
}
