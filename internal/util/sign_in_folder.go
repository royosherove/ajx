package util

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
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

// NearestFolders are the folders to which a rename can move path, out of the
// trial's folder with its reports and of any git repository, the nearest first.
func NearestFolders(sp M, path string) (folders []string) {
	disk := func(path string) (string, bool) {
		number, err := FolderNumber(path)
		disk, _, _ := strings.Cut(number, ":")
		return disk, err == nil
	}
	mine, ok := disk(path)
	output := RealPath(OrStr(S(Get(sp, "trial", "output_dir")), filepath.Dir(path)))
	top := output // of the reports: all of it can be shared
	for at := output; at != filepath.Dir(at); at = filepath.Dir(at) {
		if filepath.Base(at) == "ajx-reports" {
			top = at
		}
	}
	for at := filepath.Dir(filepath.Dir(top)); ok && at != filepath.Dir(at); at = filepath.Dir(at) {
		if other, there := disk(at); there && other == mine && !takenAlong(at, output) && syscall.Access(at, 2|1) == nil {
			folders = append(folders, at)
		}
	}
	return folders
}

// HasNote: the note in the call's own folder that names this one is there.
func (f *ReporterFolder) HasNote() bool {
	_, err := os.Lstat(f.pointer)
	return err == nil
}

// ReporterFolder is the private folder that holds the sign-in of one report
// call. Its maker holds a lock on it, so that another ajx can tell a call that
// runs from what a killed ajx left.
type ReporterFolder struct {
	Path    string
	pointer string // a file in the call's own folder that says where this one is
	lock    *os.File
}

const pointerEnd = ".at"

var reporterFolderName = regexp.MustCompile(`^ajx-reporter-[0-9a-f]{10}-[0-9A-Za-z_]+$`)

func reporterFolderPrefix(scratch string) string {
	if real, err := filepath.EvalSymlinks(filepath.Dir(scratch)); err == nil {
		scratch = filepath.Join(real, filepath.Base(scratch))
	}
	sum := sha256.Sum256([]byte(scratch))
	return "ajx-reporter-" + hex.EncodeToString(sum[:5]) + "-"
}

// NewReporterFolder makes the private folder for a call whose own folder is
// scratch. A later ajx finds what is left of it by the note in scratch, and by
// its name when the reports are gone.
func NewReporterFolder(sp M, scratch string) (*ReporterFolder, error) {
	root, err := SignInRoot(sp)
	if err != nil {
		return nil, err
	}
	var f *ReporterFolder
	dir := ""
	for try := 0; f == nil; try++ { // another ajx can take a new folder for a left one before the lock is on it
		if dir, err = os.MkdirTemp(root, reporterFolderPrefix(scratch)+"*"); err != nil {
			return nil, err
		}
		if f = lockReporterFolder(dir, true); f == nil && try == 9 {
			return nil, fmt.Errorf("cannot lock %s, the folder for a copy of the sign-in", dir)
		}
	}
	f.pointer = filepath.Join(scratch, filepath.Base(dir)+pointerEnd)
	if err := os.WriteFile(f.pointer, []byte(dir), 0o600); err != nil {
		f.Remove()
		return nil, err
	}
	return f, nil
}

// lockReporterFolder is nil for what is not a real folder of this user and that
// name, and for one that an ajx at work holds.
func lockReporterFolder(dir string, fresh bool) *ReporterFolder {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !reporterFolderName.MatchString(filepath.Base(dir)) {
		return nil
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return nil
	}
	opened(dir, info)
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	switch err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
	case err == nil:
		held, err := lock.Stat()
		if now, gone := os.Lstat(dir); err == nil && gone == nil && os.SameFile(held, now) {
			return &ReporterFolder{Path: dir, lock: lock}
		}
	// shortcut: a disk without such locks (some network disks): a folder is left when it is a day old.
	case !errors.Is(err, syscall.EWOULDBLOCK) && (fresh || time.Since(info.ModTime()) > 24*time.Hour):
		return &ReporterFolder{Path: dir, lock: lock}
	}
	lock.Close()
	return nil
}

// opened gives the owner back the rights to a folder that an agent closed.
func opened(dir string, info os.FileInfo) {
	if info.Mode().Perm()&0o700 != 0o700 {
		_ = os.Chmod(dir, 0o700)
	}
}

// LeftReporterFolders are the private folders that killed ajx left of calls
// whose own folder is scratch. Each is locked now: end with RemoveLeft.
func LeftReporterFolders(sp M, scratch string) (left []*ReporterFolder) {
	pointers := reporterFoldersOf(sp, scratch)
	for _, dir := range SortedKeys(pointers) {
		if f := lockReporterFolder(dir, false); f != nil {
			f.pointer = pointers[dir]
			left = append(left, f)
		}
	}
	return left
}

// ReporterAtWork: an ajx that is at work holds a private folder of a call whose
// own folder is scratch. left are those that this process took.
func ReporterAtWork(sp M, scratch string, left []*ReporterFolder) bool {
	for dir := range reporterFoldersOf(sp, scratch) {
		info, err := os.Lstat(dir)
		if err != nil || slices.ContainsFunc(left, func(f *ReporterFolder) bool { return f.Path == dir }) {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && info.IsDir() && int(st.Uid) == os.Geteuid() {
			return true
		}
	}
	return false
}

// reporterFoldersOf are all private folders of such calls, each with the note in
// scratch that names it.
func reporterFoldersOf(sp M, scratch string) map[string]string {
	pointers := map[string]string{}
	if st, err := os.Lstat(scratch); err == nil && st.IsDir() {
		notes, _ := os.ReadDir(scratch)
		for _, note := range notes {
			name, isNote := strings.CutSuffix(note.Name(), pointerEnd)
			if !isNote || !note.Type().IsRegular() || !reporterFolderName.MatchString(name) {
				continue
			}
			pointer := filepath.Join(scratch, note.Name())
			if dir := readNote(pointer); filepath.IsAbs(dir) && filepath.Base(dir) == name {
				if _, err := os.Lstat(dir); err != nil {
					_ = os.Remove(pointer) // gone already
				} else {
					pointers[dir] = pointer
				}
			}
		}
	}
	prefix := reporterFolderPrefix(scratch)
	for _, root := range signInRootsOf(sp) {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if dir := filepath.Join(root, e.Name()); strings.HasPrefix(e.Name(), prefix) && pointers[dir] == "" {
				pointers[dir] = filepath.Join(scratch, e.Name()+pointerEnd)
			}
		}
	}
	return pointers
}

// Remove ends the folder of a call that is over. The sign-in of the person is in
// its place then: else the folder is held (runner/held.go).
func (f *ReporterFolder) Remove() {
	defer f.lock.Close()
	_ = filepath.WalkDir(f.Path, func(path string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			if info, err := d.Info(); err == nil {
				opened(path, info)
			}
		}
		return nil
	})
	_ = os.RemoveAll(f.Path)
	_ = os.Remove(f.pointer)
}

// Close leaves the folder as it is.
func (f *ReporterFolder) Close() { f.lock.Close() }

func readNote(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	text, _ := io.ReadAll(io.LimitReader(f, 8192))
	return string(text)
}

// RemoveLeft ends a folder that a killed ajx left, after its copies are gone.
// ajx cannot tell any more whether the person's own file was moved there: it
// takes away empty folders only.
func (f *ReporterFolder) RemoveLeft() {
	defer f.lock.Close()
	var folders []string
	_ = filepath.WalkDir(f.Path, func(path string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			folders = append(folders, path)
		}
		return nil
	})
	for i := len(folders) - 1; i >= 0; i-- {
		_ = os.Remove(folders[i])
	}
	if _, err := os.Lstat(f.Path); err != nil {
		_ = os.Remove(f.pointer)
	}
}

var signInTold = struct {
	mu    sync.Mutex
	notes []string
}{}

// TellSignIn keeps what the person must hear about their sign-in until the
// command ends.
func TellSignIn(note string) {
	signInTold.mu.Lock()
	defer signInTold.mu.Unlock()
	if !Contains(signInTold.notes, note) {
		signInTold.notes = append(signInTold.notes, note)
	}
}

// SignInNotes are the notes of TellSignIn and of NoteRenewal.
func SignInNotes() []string {
	signInTold.mu.Lock()
	defer signInTold.mu.Unlock()
	return append(append([]string{}, signInTold.notes...), RenewalNotes()...)
}
