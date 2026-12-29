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
	IgnoreAll  = ignoreMark + ": what ajx keeps here can hold secrets, such as copies of your files and what the\n" +
		"# agent printed, so git leaves this folder out. To commit it, delete the line below and keep this file.\n*\n"
	ignoreAgent = ignoreMark + ": git leaves out the agent's own folders here, which can hold a sign-in.\n"
)

// OwnFolder says how Make treats a folder of ajx's own.
type OwnFolder struct {
	Ours     bool        // its name or its records say that ajx made it, also when it was there already
	Top      string      // the output folder it lies in; the choice made for that one counts
	Mode     fs.FileMode // 0: 0o755
	Siblings bool        // it is an output folder, with a choice of its own
}

// Make makes folder and has git leave it out. A folder that was there already
// stays as it is, unless Ours. A .gitignore that is there is never changed, one
// that git tracks comes back as it was, and where a person chose that git takes
// the attempts there is none (TakenByGit). It returns what a person should hear,
// or "".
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
	if _, err := os.Lstat(file); !made && !o.Ours || err == nil || o.Top != "" && closed(o.Top) {
		return "", nil
	}
	if (o.Top != "" || o.Siblings) && TakenByGit(OrStr(o.Top, folder)) != "" {
		return "", nil // said before a start
	}
	text, said := []byte(IgnoreAll), ""
	if InRepository(folder) {
		if theirs, err := askGit(folder, "show", ":./.gitignore"); err == nil { // somebody deleted the folder
			text = theirs
		} else if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.Exited() { // git gave an answer
			said = fmt.Sprintf("git leaves %s out, as reports can hold secrets. To commit them, see the .gitignore in it", folder)
		}
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) { // another ajx was faster
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, err = f.Write(text)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil { // an empty one, as on a full disk, would stand for a person's choice
		_ = os.Remove(file)
		return "", err
	}
	return said, nil
}

// closed: the .gitignore of the folder is the one that ajx writes, unchanged.
func closed(folder string) bool {
	data, err := os.ReadFile(filepath.Join(folder, ".gitignore"))
	return err == nil && string(data) == IgnoreAll
}

// kept are files of an attempt: git can ignore one kind of them.
var kept = []string{"execute.raw.jsonl", "execute.stderr.txt", "final-message.txt", "state.json", "digest.md", "report.html"}

// OwnOutput is Make for an output folder: each command that makes one asks
// this. A folder that was there already is the person's, unless it is in the
// place ajx names itself: ajx-reports/<product>/<id>, and that is no repository.
func OwnOutput(output string) (string, error) {
	place := filepath.Dir(filepath.Dir(output))
	_, err := os.Lstat(filepath.Join(place, ".git"))
	return OwnFolder{Ours: filepath.Base(place) == "ajx-reports" && err != nil, Siblings: true}.Make(output)
}

// TakenByGit is one line when `git add` takes the attempts that a run would now
// make in this output folder, or "".
func TakenByGit(output string) string {
	top, why := RealPath(output), "the .gitignore in it lets them in"
	if closed(top) || !InRepository(top) {
		return ""
	}
	if !IgnoreMarked(top) {
		if !trackedByGit(top) {
			return "" // Make closes each of them, and so where a rule leaves all of it out: that rule can go
		}
		why = "earlier ones in it or beside it are committed"
	}
	there := thereIs(top)
	ask := []string{"check-ignore", "--no-index", "--"}
	for _, name := range kept {
		ask = append(ask, filepath.Join(top, "runs", "new", name))
	}
	if ignored, err := askGit(there, ask...); err == nil && bytes.Count(ignored, []byte("\n")) == len(kept) { // no answer: the choice stands
		return ""
	}
	mkdir := ""
	if there != top {
		mkdir = "mkdir -p " + ShellQuote(output) + " && "
	}
	return fmt.Sprintf("`git add` takes the reports of new attempts in %s, as %s. They can hold secrets, such as what the agent printed. To keep new ones "+
		`out of git, type: %sprintf '\n/runs/\n/synthesis/\n/share/\n' >> %s`, output, why, mkdir, ShellQuote(output+"/.gitignore"))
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

// IgnoreMarked: ajx wrote the .gitignore of the folder.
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

// trackedByGit: git tracks an attempt in folder, or in an output folder beside
// it: somebody committed what a run keeps. A file of the person's there, or a
// page of ajx's, says nothing about attempts.
func trackedByGit(folder string) bool {
	folder = RealPath(folder)
	parent, name := filepath.Dir(folder), filepath.Base(folder)
	if !InRepository(parent) {
		return false // and no question: on a Mac without its developer tools `git` opens a window
	}
	there := thereIs(parent) // git still tracks a folder that somebody deleted
	listed, err := askGit(there, "ls-files", "-z")
	if err != nil {
		return false
	}
	way := ""
	if parent != there {
		way = strings.TrimPrefix(strings.TrimPrefix(parent, there), "/") + "/"
	}
	plans, attempts := map[string]bool{name: true}, map[[2]string]int{}
	for _, path := range bytes.Split(listed, []byte{0}) {
		rest, below := strings.CutPrefix(string(path), way)
		n := strings.Split(rest, "/")
		if below && len(n) == 2 && n[1] == "matrix-plan.json" {
			plans[n[0]] = true
		} else if below && len(n) == 4 && n[1] == "runs" && (n[3] == "state.json" || n[3] == "run.json") {
			attempts[[2]string{n[0], n[2]}]++
		}
	}
	for at, files := range attempts {
		if files == 2 && plans[at[0]] { // an own folder in runs/ can have one of them
			return true
		}
	}
	return false
}

// thereIs is folder, or the nearest one above it that is there.
func thereIs(folder string) string {
	for st, err := os.Stat(folder); err != nil || !st.IsDir(); st, err = os.Stat(folder) {
		folder = filepath.Dir(folder)
	}
	return folder
}

// askGit asks the person's git in folder.
func askGit(folder string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = folder
	cmd.WaitDelay = time.Second
	for _, kv := range os.Environ() {
		if !hookVariable.MatchString(kv) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd.Output()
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
