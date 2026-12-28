package util

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// The person's own sign-in: its file and its folder, noted by identity before
// an agent runs. An agent can move or link them anywhere; no clean-up of ajx
// may remove them there. Each is kept open (its content is not read): the
// number of a file that is gone could else be given to ajx's own copy.
var originals struct {
	mu             sync.Mutex
	files, folders []original
}

type original struct {
	info os.FileInfo
	held *os.File
}

// NoteOriginal notes a sign-in file, and its folder as named and where its
// links lead.
func NoteOriginal(file string) {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	note := func(list *[]original, path string, folder bool) {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return
		}
		info, err := f.Stat()
		if err != nil || info.IsDir() != folder || among(*list, info) {
			f.Close()
			return
		}
		*list = append(*list, original{info, f})
	}
	if real, err := filepath.EvalSymlinks(file); err == nil {
		note(&originals.files, real, false)
		note(&originals.folders, filepath.Dir(real), true)
	}
	note(&originals.folders, filepath.Dir(file), true)
}

// NoteOriginals notes every sign-in that a trial can copy.
func NoteOriginals(sp M) {
	WatchSignIns(sp)
	for _, file := range SignInFiles(sp) {
		NoteOriginal(file)
	}
}

// SignInFiles are where the sign-ins that a trial can copy would lie.
func SignInFiles(sp M) (files []string) {
	homes := []string{filepath.Join(Home(), ".codex"), OwnCodexHome()}
	named := func(codexHome, env any) {
		if home, err := CodexHome(codexHome, env); err == nil && home != "" {
			homes = append(homes, home)
		}
	}
	named(nil, Get(sp, "env", "CODEX_HOME"))
	for _, conf := range MapOr(sp["auth"]) {
		named(MapOr(conf)["codex_home"], nil)
		named(nil, Get(MapOr(conf), "env", "CODEX_HOME"))
	}
	for _, cell := range Maps(sp["cells"]) {
		named(nil, Get(cell, "env", "CODEX_HOME"))
	}
	for _, home := range homes {
		files = append(files, filepath.Join(home, "auth.json"))
	}
	return files
}

func among(list []original, info os.FileInfo) bool {
	for _, one := range list {
		if os.SameFile(one.info, info) {
			return true
		}
	}
	return false
}

// OriginalFolder: the folder is the one the person's own sign-in lies in.
func OriginalFolder(info os.FileInfo) bool {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	return among(originals.folders, info)
}

// OriginalsLastName: without this name the person's own sign-in would be gone.
// (A second name of it, which an agent can make, may go.)
func OriginalsLastName(info os.FileInfo) bool {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	st, ok := info.Sys().(*syscall.Stat_t)
	return among(originals.files, info) && (!ok || uint64(st.Nlink) < 2)
}

// originalLives: a file that NoteOriginal noted still has a name. One that a
// program wrote anew, and moved over the old one, does not.
func originalLives(info os.FileInfo) bool {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	for _, one := range originals.files {
		if os.SameFile(one.info, info) {
			now, err := one.held.Stat()
			if err != nil {
				return true
			}
			st, ok := now.Sys().(*syscall.Stat_t)
			return !ok || st.Nlink > 0
		}
	}
	return true
}

// originalMoved: a file that NoteOriginal noted has all the names it had, so
// nothing removed it or was moved over it.
func originalMoved(info os.FileInfo) bool {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	was, _ := info.Sys().(*syscall.Stat_t)
	for _, one := range originals.files {
		if os.SameFile(one.info, info) {
			if now, err := one.held.Stat(); err == nil && was != nil {
				st, ok := now.Sys().(*syscall.Stat_t)
				return ok && st.Nlink > 0 && st.Nlink >= was.Nlink
			}
		}
	}
	return false
}

// CopySignIn makes dst a new file with the contents, mode and time of src. What
// lies at dst, a link or a second name of another file, is not written through.
func CopySignIn(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if there, err := os.Lstat(dst); err == nil {
		if OriginalsLastName(there) {
			return &os.PathError{Op: "copy", Path: dst, Err: os.ErrExist}
		}
		if err := os.Remove(dst); err != nil {
			return err
		}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(info.Mode().Perm())
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	renewals.mu.Lock()
	renewals.made[dst] = src
	renewals.mu.Unlock()
	SignInFile(dst)
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
