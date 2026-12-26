package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// randHex is secrets.token_hex(5).
func randHex() string {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func resolvePath(p string) string { return util.RealPath(p) }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// lexists is exists without following a final link.
func lexists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ---------------------------------------------------------------- probes

// probe runs a version command: first output line (<=160 chars) or nil.
func probe(parent context.Context, argv []string) any {
	if len(argv) == 0 || util.Which(argv[0]) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	util.OwnGroup(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err := util.Answered(cmd.Run())
	if ctx.Err() != nil {
		return nil
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return nil
	}
	text := stdout.String()
	if text == "" {
		text = stderr.String()
	}
	text = strings.TrimSpace(string(bytes.ToValidUTF8([]byte(text), []byte("�"))))
	if text == "" {
		return nil
	}
	return util.Clip(strings.SplitN(text, "\n", 2)[0], 160)
}

var (
	unameOnce sync.Once
	unameText string
)

// platformText is f"{platform.system()} {platform.release()} {platform.machine()}".
func platformText() string {
	unameOnce.Do(func() {
		parts := make([]string, 3)
		for i, flag := range []string{"-s", "-r", "-m"} {
			out, err := exec.Command("uname", flag).Output()
			if err == nil {
				parts[i] = strings.TrimSpace(string(out))
			}
		}
		if parts[0] == "" {
			parts[0] = strings.ToUpper(runtime.GOOS[:1]) + runtime.GOOS[1:]
		}
		if parts[2] == "" {
			parts[2] = runtime.GOARCH
		}
		unameText = parts[0] + " " + parts[1] + " " + parts[2]
	})
	return unameText
}

// firstLine is text.splitlines()[0][:n].
func firstLine(text string, n int) string {
	line := text
	if i := strings.IndexAny(text, "\r\n"); i >= 0 {
		line = text[:i]
	}
	return util.Clip(line, n)
}

// ---------------------------------------------------------------- copying

// copyTree is shutil.copytree(src, dst, dirs_exist_ok=True, ignore=...):
// symlinks are followed (their targets copied), file modes and times
// preserved. A folder or link that leaveOut names is not copied.
func copyTree(src, dst string, leaveOut func(path string) bool) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return &fs.PathError{Op: "copytree", Path: src, Err: syscall.ENOTDIR}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if spec.GitLock(s) {
			continue
		}
		info, err := os.Stat(s) // follow symlinks (copytree symlinks=False)
		if (e.IsDir() || e.Type()&os.ModeSymlink != 0) && leaveOut(s) {
			continue
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := copyTree(s, d, leaveOut); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(s, d, info); err != nil {
			return err
		}
	}
	_ = os.Chmod(dst, st.Mode().Perm())
	_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
	return nil
}

// copyFile is shutil.copy2 (content, mode, times).
func copyFile(src, dst string, info os.FileInfo) error {
	if info == nil {
		var err error
		if info, err = os.Stat(src); err != nil {
			return err
		}
	}
	if info.Mode()&os.ModeNamedPipe != 0 { // to open it would wait for ever
		return fmt.Errorf("`%s` is a named pipe", src)
	}
	// Opening the target empties it: never do that to the file being read.
	if target, err := os.Stat(dst); err == nil && os.SameFile(info, target) {
		return fmt.Errorf("%s and %s are the same file", src, dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chmod(dst, info.Mode().Perm())
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

// copyTreeLinks copies a tree keeping symlinks as symlinks (shutil.move's
// cross-device fallback, copytree(symlinks=True)).
func copyTreeLinks(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if !st.IsDir() {
		if holdsNothing(st) {
			return nil
		}
		if !st.Mode().IsRegular() {
			return runtimeErr("%s is a special file and cannot be copied", src)
		}
		return copyFile(src, dst, st)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTreeLinks(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	_ = os.Chmod(dst, st.Mode().Perm())
	_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
	return nil
}

// holdsNothing: a socket or a named pipe is only a place where programs meet.
// A copy leaves it out. (Opening a pipe waits for a writer that never comes.)
func holdsNothing(st os.FileInfo) bool { return st.Mode()&(os.ModeSocket|os.ModeNamedPipe) != 0 }

// unlockTree lets the caller read what is theirs in the tree and was closed to
// them too. It reports whether it changed something.
func unlockTree(root string) (changed bool) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		st, serr := os.Lstat(path)
		if serr != nil || st.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		need := os.FileMode(0o400)
		if st.IsDir() {
			need = 0o700
		} else if own, ok := st.Sys().(*syscall.Stat_t); !st.Mode().IsRegular() || !ok || own.Nlink > 1 {
			return nil // one with a second name can be the person's file elsewhere
		}
		if st.Mode().Perm()&need != need && os.Chmod(path, st.Mode().Perm()|need) == nil {
			changed = true
			if err != nil && st.IsDir() && unlockTree(path) { // WalkDir could not list it
				changed = true
			}
		}
		return nil
	})
	return changed
}

// moveTree moves src to dst, which must not exist. A rename is tried first.
// When that is refused (another filesystem, a folder that may not change its
// parent) the tree is copied through dst+".partial", so dst only ever appears
// complete. copied reports that src is still there, for the caller to remove.
// closed: a copy is closed to other users from its first file on.
func moveTree(src, dst string, closed bool) (copied bool, err error) {
	if renameTree(src, dst) == nil {
		return false, nil
	}
	partial := dst + ".partial"
	if err := removeOwnTree(partial); err != nil {
		return false, err
	}
	inner := partial
	if closed {
		inner = filepath.Join(partial, "copy") // it gets the mode of src, which can be open
		err = os.Mkdir(partial, 0o700)
	}
	if err == nil {
		err = copyTreeLinks(src, inner)
	}
	if err == nil && closed {
		if st, _ := os.Lstat(inner); st != nil && st.IsDir() {
			err = os.Chmod(inner, st.Mode().Perm()&0o700)
		}
	}
	if err != nil {
		_ = removeOwnTree(partial)
		return false, err
	}
	if err := renameOwnTree(inner, dst); err != nil {
		_ = removeOwnTree(partial) // the original is whole; leave no stray copy
		return false, err
	}
	if closed {
		_ = os.Remove(partial)
	}
	return true, nil
}

// renameTree is os.Rename; a test puts another system's rules in its place.
var renameTree = os.Rename

// renameOwnTree renames a tree ajx itself put in the run folder. macOS refuses
// to rename a folder its owner may not write, also inside one parent, and a
// copy has the original's mode: rename it writable, then put the mode back.
func renameOwnTree(from, to string) error {
	st, err := os.Lstat(from)
	locked := err == nil && st.IsDir() && st.Mode().Perm()&0o200 == 0
	if locked {
		_ = os.Chmod(from, 0o700)
	}
	if err := renameTree(from, to); err != nil {
		if locked {
			_ = os.Chmod(from, st.Mode().Perm())
		}
		return err
	}
	if locked {
		_ = os.Chmod(to, st.Mode().Perm())
	}
	return nil
}

// removeOwnTree removes a tree ajx itself put in the run folder, read-only
// folders included (a copy keeps the modes of what it copied).
func removeOwnTree(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// treeCovers reports whether every name under old is also under src as the
// same kind of thing (file, folder, link), so that putting src in old's place
// drops nothing: a file must also hold the same bytes and a link old's target.
// With same, src is known to be a copy of old, and a file's size and modification
// second stand for its bytes. Without it, what only looking at a folder changes does not count (see look).
// What cannot be read is not covered, nor what is one and the same file in both places: it would be gone.
func treeCovers(src, old string, same bool) bool {
	st, err := os.Lstat(old)
	if err != nil {
		return false
	}
	in, err := os.Lstat(src)
	if err != nil {
		return same && holdsNothing(st) && errors.Is(err, fs.ErrNotExist)
	}
	if in.Mode().Type() != st.Mode().Type() || !same && os.SameFile(in, st) { // a link to a file or folder holds nothing itself
		return false
	}
	if !st.IsDir() {
		if st.Mode()&os.ModeSymlink != 0 {
			a, errA := os.Readlink(src)
			b, errB := os.Readlink(old)
			return errA == nil && errB == nil && a == b
		}
		if !same {
			return in.Size() == st.Size() && in.Mode().IsRegular() && sameBytes(src, old)
		}
		return in.Size() == st.Size() && in.ModTime().Unix() == st.ModTime().Unix()
	}
	entries, err := os.ReadDir(old)
	if err != nil {
		return false
	}
	for _, e := range entries {
		looked := e.Name() == ".DS_Store" || e.Name() == "index" && filepath.Base(old) == ".git"
		if (same || !looked) && !treeCovers(filepath.Join(src, e.Name()), filepath.Join(old, e.Name()), same) {
			return false
		}
	}
	return true
}

// sameBytes compares two regular files.
func sameBytes(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		n, errA := io.ReadFull(fa, bufA)
		m, errB := io.ReadFull(fb, bufB)
		if !bytes.Equal(bufA[:n], bufB[:m]) {
			return false
		}
		if errA != nil || errB != nil {
			return (errA == io.EOF || errA == io.ErrUnexpectedEOF) && (errB == io.EOF || errB == io.ErrUnexpectedEOF)
		}
	}
}

// readText reads a UTF-8 text file.
func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// writeText writes a UTF-8 text file (Path.write_text).
func writeText(path, text string) error {
	return os.WriteFile(path, []byte(text), 0o644)
}

// anyList converts strings to a non-nil []any (JSON [] rather than null).
func anyList(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

// mapsList converts []M to a non-nil []any.
func mapsList(items []M) []any {
	out := make([]any, len(items))
	for i, m := range items {
		out[i] = m
	}
	return out
}

// exitCode reads a result's exit_code: (code, true) or (0, false) for None.
func exitCode(res M) (int, bool) {
	v := res["exit_code"]
	if v == nil {
		return 0, false
	}
	f, ok := util.Num(v)
	return int(f), ok
}

// exitZero is res["exit_code"] == 0.
func exitZero(res M) bool {
	c, ok := exitCode(res)
	return ok && c == 0
}

// pick copies keys from res (missing keys become nil, like a KeyError-free subset).
func pick(res M, keys ...string) M {
	out := M{}
	for _, k := range keys {
		out[k] = res[k]
	}
	return out
}

// pyTuple formats a string tuple as Python's repr ("('prepare',)"; None for nil).
func pyTuple(items []string) string {
	if items == nil {
		return "None"
	}
	if len(items) == 1 {
		return "(" + pyStrRepr(items[0]) + ",)"
	}
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = pyStrRepr(s)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// envMap reads an environment held as map[string]string or as an object.
func envMap(v any) map[string]string {
	if m, ok := v.(map[string]string); ok {
		return m
	}
	return util.StrMap(v)
}
