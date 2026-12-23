package util

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// What ajx prints is often saved beside the trial: `ajx run t.toml | tee
// logs/run.txt`, `ajx status t.toml >> NOTES.md`. Those lines, and only those,
// are ajx's own there; the comparison of the trial's files takes them away
// (spec/inputfiles.go). ajx cannot see where a pipe leads, so it keeps a short
// digest of each line it printed in <trial folder>/.ajx-console/printed.log,
// one per line.
//
// skills/ajx/lib/ajx/printed.py is the same code; the file is shared.

// PrintedFile is the name of the list in a console's state folder.
const PrintedFile = "printed.log"

const (
	// maxPrinted is the size at which the older half of the list is dropped. A
	// file that holds an output from before that is compared like any other.
	maxPrinted = 4 << 20
	// clearLine is how many characters without spaces a line has that no person
	// writes by chance: "}" alone tells nothing.
	clearLine = 12
	// longPart: a part of a line this long is noted before its end comes.
	longPart = 32
)

// Stdout and Stderr are this process's own, with a note of what goes into a file or a pipe.
var (
	Stdout io.Writer = &printer{file: func() *os.File { return os.Stdout }}
	Stderr io.Writer = &printer{file: func() *os.File { return os.Stderr }}
)

type printer struct {
	mu   sync.Mutex
	file func() *os.File
	part []byte // a line whose end has not come
}

var (
	printedMu    sync.Mutex
	printedOwn   = map[string]bool{} // digests of this process
	printedKnown = map[string]bool{} // digests that are in the file
	printedPath  string
)

func lineDigest(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:8])
}

// Write notes the lines before it writes them: who reads the file at any
// moment finds the note of all that is in it.
func (w *printer) Write(p []byte) (int, error) {
	f := w.file()
	if !saves(f) {
		return f.Write(p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := bytes.Split(append(w.part, p...), []byte("\n"))
	w.part = bytes.Clone(lines[len(lines)-1])
	if len(w.part) < longPart {
		lines = lines[:len(lines)-1]
	}
	notePrinted(lines)
	return f.Write(p)
}

// saves: what is written there goes into a file or a pipe.
func saves(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && (st.Mode().IsRegular() || st.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0)
}

// PrintsIntoFile reports whether stdout or stderr goes straight into a file.
func PrintsIntoFile() bool {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func notePrinted(lines [][]byte) {
	printedMu.Lock()
	defer printedMu.Unlock()
	var fresh []string
	for _, line := range lines {
		if digest := lineDigest(line); !printedOwn[digest] {
			printedOwn[digest] = true
			fresh = append(fresh, digest)
		}
	}
	appendPrinted(fresh)
}

func appendPrinted(digests []string) {
	var text strings.Builder
	for _, digest := range digests {
		if !printedKnown[digest] {
			text.WriteString(digest + "\n")
		}
	}
	if printedPath == "" || text.Len() == 0 {
		return
	}
	// Opened each time: another ajx may have replaced the file. Without a note one more file is called changed.
	if f, err := os.OpenFile(printedPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
		_, _ = f.WriteString(text.String())
		f.Close()
	}
}

// KeepPrinted saves the digests of what this process printed, and will print,
// in dir, a console's state folder.
func KeepPrinted(dir string) {
	printedMu.Lock()
	defer printedMu.Unlock()
	path := filepath.Join(dir, PrintedFile)
	if printedPath == path || !saves(os.Stdout) && !saves(os.Stderr) {
		return
	}
	st, err := os.Lstat(path)
	if err == nil && !st.Mode().IsRegular() {
		return
	}
	if err == nil && st.Size() > maxPrinted {
		trimPrinted(path)
	}
	StateDir(dir)
	printedPath, printedKnown = path, readPrinted(path)
	appendPrinted(SortedKeys(printedOwn))
}

func trimPrinted(path string) {
	if st, err := os.Lstat(path); err != nil || st.Size() > 4*maxPrinted { // not ajx's work
		_ = os.Remove(path)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	data = data[len(data)/2:]
	data = data[bytes.IndexByte(data, '\n')+1:]
	if tmp, err := os.CreateTemp(filepath.Dir(path), "."+PrintedFile+"-*.tmp"); err == nil {
		_, err = tmp.Write(data)
		if cerr := tmp.Close(); err != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
			os.Remove(tmp.Name())
		}
	}
}

// StateDir makes a console's state folder, with a .gitignore: what it holds
// must not be committed beside the reports.
func StateDir(dir string) {
	_ = os.Mkdir(dir, 0o700)
	if f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
		_, _ = f.WriteString("*\n")
		f.Close()
	}
}

func readPrinted(path string) map[string]bool {
	known := map[string]bool{}
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 4*maxPrinted {
		return known
	}
	data, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(data), "\n") {
		known[line] = true
	}
	return known
}

// Printed is what ajx printed: all commands that are noted in a state folder, and this process.
type Printed struct {
	path  string
	once  sync.Once
	known map[string]bool
}

// ReadPrinted is the notes in dir, read at the first question. A file's size must be taken before that:
// all that was in the file then is noted.
func ReadPrinted(dir string) *Printed { return &Printed{path: filepath.Join(dir, PrintedFile)} }

func (p *Printed) read() {
	p.known = readPrinted(p.path)
	printedMu.Lock()
	defer printedMu.Unlock()
	for digest := range printedOwn {
		p.known[digest] = true
	}
}

// Only reports whether the file's bytes from from to size are lines that ajx printed.
func (p *Printed) Only(path string, from, size int64) bool {
	if p.once.Do(p.read); from >= size || len(p.known) <= 1 {
		return false
	}
	data, err := readPart(path, from, size)
	if err != nil {
		return false
	}
	found := false
	for line := range bytes.SplitSeq(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(line) > 0 && !p.known[lineDigest(line)] {
			return false
		}
		found = found || isClear(line)
	}
	return found
}

func isClear(line []byte) bool {
	n := 0
	for _, word := range bytes.Fields(line) {
		n += len(word)
	}
	return n >= clearLine
}

func readPart(path string, from, size int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, size-from)
	_, err = f.ReadAt(data, from)
	return data, err
}

// Empty reports whether an empty file is one that a command's output went to.
func (p *Printed) Empty(path string) bool {
	p.once.Do(p.read)
	return p.known[emptyNote(path)]
}

func emptyNote(path string) string { return "empty " + lineDigest([]byte(path)) }

// NoteEmpty notes that this process's output goes to a file that is empty so far (`2> logs/doctor.err`).
func NoteEmpty(path string) {
	printedMu.Lock()
	defer printedMu.Unlock()
	appendPrinted([]string{emptyNote(path)})
}

// WithoutOwnOutput is how much of a file of this size was in it before this process printed into it.
func WithoutOwnOutput(path string, size int64) int64 {
	printedMu.Lock()
	defer printedMu.Unlock()
	if len(printedOwn) == 0 {
		return size
	}
	data, err := readPart(path, 0, size)
	if err != nil || !bytes.HasSuffix(data, []byte("\n")) {
		return size
	}
	found := false
	for len(data) > 0 {
		start := bytes.LastIndexByte(data[:len(data)-1], '\n') + 1
		line := data[start : len(data)-1]
		if !printedOwn[lineDigest(line)] {
			break
		}
		found = found || isClear(line)
		data = data[:start]
	}
	if !found {
		return size
	}
	return int64(len(data))
}
