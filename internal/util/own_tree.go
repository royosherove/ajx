package util

import (
	"io/fs"
	"os"
	"path/filepath"
)

// RemoveOwnTree removes a tree ajx itself put in the run folder, read-only
// folders included (a copy keeps the modes of what it copied).
func RemoveOwnTree(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}
