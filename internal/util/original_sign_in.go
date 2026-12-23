package util

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	marks          []SignInMark
	beside         map[string][]string // the FolderMarks by sign-in file
	names          map[string][]string // what lay in the folder of each, by its place
}

type original struct {
	path string
	info os.FileInfo
	held *os.File
}

// SignInMark knows the person's sign-in file again, by identity or by content.
// It lives in this process only: nothing of it is written, logged or told.
type SignInMark struct {
	File string
	Real string // where its links led
	Info os.FileInfo
	Sum  [32]byte
	Key  bool // KeyOnly
}

// SignInMarks are the marks of the files that NoteOriginal found.
func SignInMarks() []SignInMark {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	return append([]SignInMark{}, originals.marks...)
}

// KeyOnly: the file for an API key as earlier versions of Codex wrote it, and as
// people write it: a key and nothing else. Files of a product look so too.
func KeyOnly(data []byte) bool {
	fields, key := map[string]any{}, ""
	if json.Unmarshal(data, &fields) != nil {
		return false
	}
	for name, value := range fields {
		if text, ok := value.(string); ok && name == "OPENAI_API_KEY" {
			key = text
		} else if value != nil {
			return false
		}
	}
	return key != ""
}

// FolderMarks know the person's folders (~/.codex) again that NoteOriginal
// noted: the number the disk gave each, and its place. A later ajx needs them
// after a kill. They tell nothing about the sign-in.
func FolderMarks() (marks []string) {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	for _, one := range originals.folders {
		marks = append(marks, FolderID(one.info)+" "+one.path)
	}
	return marks
}

// NotedFolders are the FolderMarks of the sign-ins that a trial can copy.
func NotedFolders(sp M) (marks []string) {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	for _, file := range SignInFiles(sp) {
		for _, mark := range originals.beside[file] {
			if !Contains(marks, mark) {
				marks = append(marks, mark)
			}
		}
	}
	return marks
}

// FolderID is the number the disk gave a folder.
func FolderID(info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}

// MovedFolders are those of marks that are not in their place any more: the
// place of each by its number. A link in the place does not count: an agent
// leaves one that leads to where it moved the folder.
func MovedFolders(marks []string) map[string]string {
	moved := map[string]string{}
	for _, mark := range marks {
		id, path, _ := strings.Cut(mark, " ")
		now, err := os.Stat(path)
		if real, linkErr := filepath.EvalSymlinks(path); err != nil && errors.Is(err, os.ErrNotExist) ||
			err == nil && (!Contains(marks, FolderID(now)+" "+path) || linkErr == nil && real != path) { // it can have been made anew: a mark for each
			moved[id] = path
		}
	}
	return moved
}

// FolderNames are the names that were in a noted folder of the person.
func FolderNames(path string) []string {
	originals.mu.Lock()
	defer originals.mu.Unlock()
	return append([]string{}, originals.names[path]...)
}

// HeldFolder: a folder with this number was noted by this process, which keeps
// it open: the disk gives the number to no other.
func HeldFolder(id string) bool {
	for _, mark := range FolderMarks() {
		if number, _, _ := strings.Cut(mark, " "); number == id {
			return true
		}
	}
	return false
}

// noteBeside notes the folder at dir, a real place, for file. originals.mu is held.
func noteBeside(file, dir string) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if err != nil {
		return
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return
	}
	if originals.beside == nil {
		originals.beside, originals.names = map[string][]string{}, map[string][]string{}
	}
	if mark := FolderID(info) + " " + dir; !Contains(originals.beside[file], mark) {
		originals.beside[file] = append(originals.beside[file], mark)
	}
	names, _ := f.Readdirnames(10000)
	originals.names[dir] = nil
	for _, name := range names {
		if name != "auth.json" {
			originals.names[dir] = append(originals.names[dir], name)
		}
	}
	if among(originals.folders, info) {
		f.Close()
	} else {
		originals.folders = append(originals.folders, original{dir, info, f})
	}
}

// RenoteOriginals is NoteOriginals for the start of an attempt: the person can
// have written the file or made the folder anew since the last one. Only what is
// in the same real place counts: anything else can be an agent's doing.
func RenoteOriginals(sp M) {
	NoteOriginals(sp)
	originals.mu.Lock()
	defer originals.mu.Unlock()
	for _, file := range SignInFiles(sp) {
		for _, mark := range append([]string{}, originals.beside[file]...) {
			_, dir, _ := strings.Cut(mark, " ")
			if real, err := filepath.EvalSymlinks(dir); err == nil && real == dir {
				noteBeside(file, dir)
			}
		}
		real, err := filepath.EvalSymlinks(file)
		if err != nil {
			continue
		}
		data, info, err := ReadSignIn(real)
		same, known := false, false
		for _, mark := range originals.marks {
			if err == nil && mark.File == file {
				same = same || mark.Real == real
				known = known || mark.Sum == sha256.Sum256(data) && os.SameFile(mark.Info, info)
			}
		}
		if same && !known {
			originals.marks = append(originals.marks, SignInMark{file, real, info, sha256.Sum256(data), KeyOnly(data)})
			if f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil && !among(originals.files, info) {
				originals.files = append(originals.files, original{real, info, f})
			} else if err == nil {
				f.Close()
			}
		}
	}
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
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		*list = append(*list, original{path, info, f})
	}
	real, err := filepath.EvalSymlinks(file)
	defer func() { // of the first time that there was a folder: later it can be an agent's doing
		if len(originals.beside[file]) > 0 {
			return
		}
		for _, dir := range []string{filepath.Dir(real), filepath.Dir(file)} {
			if to, err := filepath.EvalSymlinks(dir); err == nil && dir != "." {
				noteBeside(file, to)
			}
		}
	}()
	for _, mark := range originals.marks {
		if mark.File == file { // noted before an agent ran; what lies there now can be its doing
			if err == nil && real == mark.Real {
				note(&originals.files, real, false)
			}
			return
		}
	}
	if err == nil {
		note(&originals.files, real, false)
		note(&originals.folders, filepath.Dir(real), true)
	}
	note(&originals.folders, filepath.Dir(file), true)
	if err != nil {
		return
	}
	if data, info, err := ReadSignIn(file); err == nil {
		originals.marks = append(originals.marks, SignInMark{file, real, info, sha256.Sum256(data), KeyOnly(data)})
	}
}

// MarkedSignIns are the files of SignInMarks.
func MarkedSignIns() (files []string) {
	for _, mark := range SignInMarks() {
		files = append(files, mark.File)
	}
	return files
}

// ReadSignIn reads a file that can be a sign-in: a regular one, not large.
func ReadSignIn(file string) (data []byte, info os.FileInfo, err error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, nil, os.ErrInvalid
	}
	data, err = io.ReadAll(io.LimitReader(f, 1<<20+1))
	return data, info, err
}

// NoteOriginals notes every sign-in that a trial can copy.
func NoteOriginals(sp M) {
	for _, file := range SignInFiles(sp) {
		NoteOriginal(file)
	}
}

// NotedSignIns are the files of SignInFiles that NoteOriginals found.
func NotedSignIns(sp M) (noted []string) {
	marks := SignInMarks()
	for _, file := range SignInFiles(sp) {
		for _, mark := range marks {
			if mark.File == file && !Contains(noted, file) {
				noted = append(noted, file)
			}
		}
	}
	return noted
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
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
