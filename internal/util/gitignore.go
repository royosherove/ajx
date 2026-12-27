package util

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// What a run writes can hold a copy of a file that git ignores by its path, a
// sign-in, or what the agent printed. So a folder that ajx makes says itself
// that git leaves it out. The same texts and rules as skills/ajx/lib/ajx/util.py.
const (
	ignoreMark = "# ajx made this file"
	ignoreAll  = ignoreMark + ": what ajx keeps here can hold secrets, such as copies of your files and what the\n" +
		"# agent printed, so git leaves this folder out. To commit it, delete the line below and keep this file.\n*\n"
	ignoreAgent = ignoreMark + ": git leaves out the agent's own folders here, which can hold a sign-in.\n"
)

// OwnFolder says how Make treats a folder of ajx's own.
type OwnFolder struct {
	Ours     bool        // its name or its records say that ajx made it, also when it was there already
	Top      string      // the output folder it lies in; the choice made for that one counts
	Mode     fs.FileMode // 0: 0o755
	Siblings bool        // reports tracked in a folder beside it are a person's choice too
}

// Make makes folder and has git leave it out. A folder that was there already
// stays as it is, unless Ours. A .gitignore that is there is never changed, and
// a folder git tracks files of is a person's choice. It returns what a person
// should hear, or "".
func (o OwnFolder) Make(folder string) (string, error) {
	if o.Mode == 0 {
		o.Mode = 0o755
	}
	if err := os.MkdirAll(filepath.Dir(folder), 0o755); err != nil {
		return "", err
	}
	err := os.Mkdir(folder, o.Mode)
	made := err == nil
	if err != nil {
		if st, statErr := os.Stat(folder); statErr != nil || !st.IsDir() {
			return "", err
		}
	}
	file := filepath.Join(folder, ".gitignore")
	if _, err := os.Lstat(file); !made && !o.Ours || err == nil || o.Top != "" && IgnoreMarked(o.Top) {
		return "", nil
	}
	tracked, asked := trackedByGit(OrStr(o.Top, folder), o.Siblings)
	if tracked {
		if !made {
			return "", nil
		}
		return fmt.Sprintf("git tracks reports in or beside %s, so ajx does not keep it out of git; look for secrets in it "+
			"before you commit it", folder), nil
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) { // another ajx was faster
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(ignoreAll)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil { // an empty one, as on a full disk, would stand for a person's choice
		_ = os.Remove(file)
		return "", err
	}
	if !asked {
		return "", nil
	}
	return fmt.Sprintf("git leaves %s out, as reports can hold secrets. To commit them, see the .gitignore in it", folder), nil
}

var ignoreLock sync.Mutex

// AgentFolders makes the workspace root. When ajx made it, inside a repository,
// git leaves out the agent's own folders in it. The workspace is not among
// them: git would then find nothing in it for the agent either.
func AgentFolders(root string, folders []string) error {
	ignoreLock.Lock() // attempts prepare in parallel
	defer ignoreLock.Unlock()
	_, err := os.Stat(root)
	made := err != nil
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if (!made || !InRepository(root)) && !IgnoreMarked(root) {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(root, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	text := ""
	if st, err := f.Stat(); err == nil && st.Size() == 0 {
		text = ignoreAgent
	}
	for _, folder := range folders {
		text += "/" + filepath.Base(folder) + "/\n"
	}
	_, err = f.WriteString(text)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// hookVariable is what a git hook sets for its own repository.
var hookVariable = regexp.MustCompile(`^GIT_(DIR|WORK_TREE|INDEX_FILE|PREFIX|COMMON_DIR)=`)

// IgnoreMarked: the .gitignore in folder is one that ajx made.
func IgnoreMarked(folder string) bool {
	f, err := os.Open(filepath.Join(folder, ".gitignore"))
	if err != nil {
		return false
	}
	defer f.Close()
	start := make([]byte, len(ignoreMark))
	_, err = io.ReadFull(f, start)
	return err == nil && string(start) == ignoreMark
}

// InRepository: a folder above, or this one, holds a .git.
func InRepository(folder string) bool {
	for folder = RealPath(folder); ; folder = filepath.Dir(folder) {
		if _, err := os.Lstat(filepath.Join(folder, ".git")); err == nil {
			return true
		}
		if folder == filepath.Dir(folder) {
			return false
		}
	}
}

// trackedByGit: git tracks a file in folder, or with siblings the reports in a
// folder beside it. asked is false when git was not asked or gave no answer, as
// outside a repository.
func trackedByGit(folder string, siblings bool) (tracked, asked bool) {
	folder = RealPath(folder)
	parent, name := filepath.Dir(folder), filepath.Base(folder)
	if !InRepository(parent) {
		return false, false // and no question: on a Mac without its developer tools `git` opens a window
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "ls-files", "-z")
	cmd.Dir = parent
	cmd.WaitDelay = time.Second
	for _, kv := range os.Environ() {
		if !hookVariable.MatchString(kv) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	listed, err := cmd.Output()
	if err != nil {
		return false, false
	}
	for _, path := range bytes.Split(listed, []byte{0}) {
		first, rest, below := strings.Cut(string(path), "/")
		if below && (first == name || siblings && rest == "matrix-plan.json") {
			return true, true
		}
	}
	return false, true
}

// RealPath is Path.resolve() (non-strict): absolute, links of the part that
// exists followed.
func RealPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	if abs == filepath.Dir(abs) {
		return abs
	}
	return filepath.Join(RealPath(filepath.Dir(abs)), filepath.Base(abs))
}
