package util

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A copy of the person's sign-in is made only where nothing takes it along: not
// in the output folder, which people upload, and not in a git repository, where
// `git add .` takes it. That holds while an agent runs, and after a hard kill.

// signInRootsOf are the folders to try, in order.
func signInRootsOf(sp M) (roots []string) {
	for _, root := range []string{S(Get(sp, "trial", "workspace_root")), "/tmp", os.TempDir(), "/var/tmp"} {
		if real, err := filepath.EvalSymlinks(root); err == nil && filepath.IsAbs(real) && !Contains(roots, real) {
			roots = append(roots, real)
		}
	}
	return roots
}

// takenAlong: folder lies in the output folder or in a git repository.
func takenAlong(folder, output string) bool {
	out, outErr := os.Stat(output)
	for at := folder; ; at = filepath.Dir(at) {
		if here, err := os.Stat(at); at == output || err == nil && outErr == nil && os.SameFile(here, out) {
			return true
		}
		if _, err := os.Lstat(filepath.Join(at, ".git")); err == nil {
			return true
		}
		if at == filepath.Dir(at) {
			return false
		}
	}
}

// SignInRoot is the folder in which ajx makes one that will hold a copy of a
// sign-in: trial.workspace_root, or a temporary folder when that is taken along.
func SignInRoot(sp M) (string, error) {
	roots := signInRootsOf(sp)
	for _, root := range roots {
		if !takenAlong(root, S(Get(sp, "trial", "output_dir"))) && syscall.Access(root, 2|1) == nil {
			return root, nil
		}
	}
	return "", fmt.Errorf("no place for a copy of the sign-in: %s each lie in the output folder or in a git repository, or cannot be "+
		"written; set trial.workspace_root to a folder outside of both", strings.Join(roots, ", "))
}

func reporterCopyPrefix(scratch string) string {
	if real, err := filepath.EvalSymlinks(filepath.Dir(scratch)); err == nil {
		scratch = filepath.Join(real, filepath.Base(scratch))
	}
	sum := sha256.Sum256([]byte(scratch))
	return "ajx-reporter-" + hex.EncodeToString(sum[:5]) + "-"
}

// MakeReporterCopyFolder makes the private folder for the sign-in of one report
// call. Its name comes from the call's own folder, scratch, so that a later ajx
// finds what a killed one left.
func MakeReporterCopyFolder(sp M, scratch string) (string, error) {
	root, err := SignInRoot(sp)
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(root, reporterCopyPrefix(scratch)+"*")
}

// ReporterCopyFolders are the folders of MakeReporterCopyFolder that are still
// there for scratch: real folders of this user, of that name only.
func ReporterCopyFolders(sp M, scratch string) (found []string) {
	prefix := reporterCopyPrefix(scratch)
	for _, root := range signInRootsOf(sp) {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			if info, err := e.Info(); err == nil {
				if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Geteuid() {
					found = append(found, filepath.Join(root, e.Name()))
				}
			}
		}
	}
	return found
}

// RemoveReporterCopyFolder removes such a folder whole, unless an agent moved
// the person's own sign-in into it.
func RemoveReporterCopyFolder(dir string) {
	own := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, _ error) error {
		if d == nil {
			return nil
		}
		if info, err := d.Info(); err == nil && (d.IsDir() && OriginalFolder(info) || !d.IsDir() && OriginalsLastName(info)) {
			own = true
			return fs.SkipAll
		}
		return nil
	})
	if !own {
		_ = os.RemoveAll(dir)
	}
}
