package util

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// roomFile holds a little disk space in a run folder while an attempt runs. When
// the disk is full it is given up, so that the records a clean-up depends on
// (state.json, verify.json, teardown.json) can still be written.
const roomFile = ".ajx-room"

const roomBytes = 1 << 19

// DiskFull reports whether err is a full disk or a used-up quota.
func DiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// KeepRoom sets the space aside in dir, unless it is there. The error is a full
// disk; anything else that prevents it (a file size limit) is no reason to stop.
func KeepRoom(dir string) error {
	path := filepath.Join(dir, roomFile)
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Size() == roomBytes {
		return nil
	}
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		data := make([]byte, roomBytes)
		_, _ = rand.Read(data) // a disk that packs its files would keep no room for zeros
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			_ = os.Remove(path)
		}
	}
	if DiskFull(err) {
		return err
	}
	return nil
}

// DropRoom gives the space back; false when there was none.
func DropRoom(dir string) bool { return os.Remove(filepath.Join(dir, roomFile)) == nil }

// WriteRecord is WriteJSON for a record that must also be written on a full
// disk: it then uses the room kept in the same folder.
func WriteRecord(path string, data any) error {
	return withRoom(path, func() error { return WriteJSON(path, data) })
}

func withRoom(path string, write func() error) error {
	err := write()
	if DiskFull(err) && DropRoom(filepath.Dir(path)) {
		err = write()
	}
	return err
}
