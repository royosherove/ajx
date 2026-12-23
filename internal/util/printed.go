package util

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// What ajx prints is often saved beside the trial: `ajx run t.toml | tee
// logs/run.txt`, `ajx status t.toml >> NOTES.md`. Those bytes, and only those,
// are ajx's own there; the comparison of the trial's files takes them away
// (spec/inputfiles.go). ajx cannot see where a pipe leads, so it keeps a digest
// of what it printed, after each write, in <trial folder>/.ajx-console/printed.log:
//
//	<digest of the command's output before this write, or -> <its size now> <its digest now>
//	empty 1 <digest of the path>    a file that a command's output went to, and nothing came
//
// skills/ajx/lib/ajx/printed.py is the same code; the file is shared.

// PrintedFile is the name of the list in a console's state folder.
const PrintedFile = "printed.log"

// maxPrinted is the size at which the older half of the list is dropped. A
// file that holds an output from before that is compared like any other.
const maxPrinted = 4 << 20

// Stdout and Stderr are this process's own, with a note of what goes into a file or a pipe.
var (
	Stdout io.Writer = &printer{file: func() *os.File { return os.Stdout }, streams: []int{0, 2}}
	Stderr io.Writer = &printer{file: func() *os.File { return os.Stderr }, streams: []int{1, 2}}
)

type printer struct {
	mu      sync.Mutex
	file    func() *os.File
	streams []int
}

// printedStream is stdout, stderr, or both as `2>&1` joins them.
type printedStream struct {
	h    hash.Hash
	size int64
	text bool // more than white space so far
}

func newStreams() (s [3]printedStream) {
	for i := range s {
		s[i].h = sha256.New()
	}
	return s
}

var (
	printedMu   sync.Mutex
	printed     = newStreams()
	printedOwn  []printedNote // of this process
	printedPath string
)

type printedNote struct {
	before string
	size   int64
	digest string
}

func (n printedNote) line() string { return fmt.Sprintf("%s %d %s\n", n.before, n.size, n.digest) }

func (s *printedStream) digest() string {
	if !s.text {
		return "-"
	}
	return hex.EncodeToString(s.h.Sum(nil))
}

func (s *printedStream) add(p []byte) (printedNote, bool) {
	before := s.digest()
	s.h.Write(p)
	s.size += int64(len(p))
	s.text = s.text || len(bytes.TrimSpace(p)) > 0
	return printedNote{before, s.size, s.digest()}, s.text
}

// Write notes the bytes before it writes them: who reads the file at any
// moment finds the note of all that is in it.
func (w *printer) Write(p []byte) (int, error) {
	f := w.file()
	st, err := f.Stat()
	if err != nil || len(p) == 0 || !st.Mode().IsRegular() && st.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
		return f.Write(p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	before := notePrinted(w.streams, p)
	n, err := f.Write(p)
	if n < len(p) { // the disk is full, or the reader is gone: the rest may come again
		printedMu.Lock()
		for i, s := range before {
			printed[i] = s
		}
		printedMu.Unlock()
		if n > 0 {
			notePrinted(w.streams, p[:n])
		}
	}
	return n, err
}

// notePrinted returns the streams as they were before.
func notePrinted(streams []int, p []byte) map[int]printedStream {
	printedMu.Lock()
	defer printedMu.Unlock()
	var lines strings.Builder
	before := map[int]printedStream{}
	for _, i := range streams {
		before[i] = printed[i]
		if h, err := printed[i].h.(hash.Cloner).Clone(); err == nil {
			printed[i].h = h
		}
		if note, ok := printed[i].add(p); ok && !slices.Contains(printedOwn[max(0, len(printedOwn)-1):], note) {
			printedOwn = append(printedOwn, note)
			lines.WriteString(note.line())
		}
	}
	appendPrinted(lines.String())
	return before
}

func appendPrinted(lines string) {
	if printedPath == "" || lines == "" {
		return
	}
	// Opened each time: another ajx may have replaced the file. Without a note one more file is called changed.
	if f, err := os.OpenFile(printedPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
		_, _ = f.WriteString(lines)
		f.Close()
	}
}

// KeepPrinted saves the digests of what this process printed, and will print,
// in dir, a console's state folder.
func KeepPrinted(dir string) {
	printedMu.Lock()
	defer printedMu.Unlock()
	path := filepath.Join(dir, PrintedFile)
	if printedPath == path || !savesOutput() {
		return
	}
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return
	} else if err == nil && st.Size() > maxPrinted {
		trimPrinted(path)
	}
	StateDir(dir)
	printedPath = path
	var lines strings.Builder
	for _, note := range printedOwn {
		lines.WriteString(note.line())
	}
	appendPrinted(lines.String())
}

// savesOutput: stdout or stderr goes into a file or a pipe.
func savesOutput() bool {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if st, err := f.Stat(); err == nil && (st.Mode().IsRegular() || st.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0) {
			return true
		}
	}
	return false
}

func trimPrinted(path string) {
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

// Printed is what ajx printed, of all commands that are noted in a state folder and of this process.
type Printed struct {
	dir  string
	once sync.Once
	next map[string][]printedNote
	all  map[string]bool
}

// ReadPrinted is the notes in dir, read at the first question. A file's size must be taken before that:
// all that was in the file then is noted.
func ReadPrinted(dir string) *Printed { return &Printed{dir: dir} }

func (p *Printed) read() {
	p.next, p.all = map[string][]printedNote{}, map[string]bool{}
	printedMu.Lock()
	notes := slices.Clone(printedOwn)
	printedMu.Unlock()
	path := filepath.Join(p.dir, PrintedFile)
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Size() <= 4*maxPrinted {
		data, _ := os.ReadFile(path)
		for _, line := range strings.Split(string(data), "\n") {
			part := strings.Fields(line)
			if len(part) != 3 || len(part[2]) != 64 {
				continue
			}
			if size, err := strconv.ParseInt(part[1], 10, 64); err == nil && size > 0 {
				notes = append(notes, printedNote{part[0], size, part[2]})
			}
		}
	}
	seen := map[printedNote]bool{}
	for _, note := range notes {
		if !seen[note] {
			seen[note], p.all[note.digest] = true, true
			p.next[note.before] = append(p.next[note.before], note)
		}
	}
	for _, list := range p.next {
		slices.SortFunc(list, func(a, b printedNote) int { return cmp.Compare(a.size, b.size) })
	}
}

// Is reports whether content with this sha256 is the output of one command, or its beginning.
func (p *Printed) Is(digest string) bool {
	p.once.Do(p.read)
	return p.all[digest]
}

// Empty reports whether an empty file is one that a command's output went to.
func (p *Printed) Empty(path string) bool {
	p.once.Do(p.read)
	return slices.Contains(p.next["empty"], emptyNote(path))
}

func emptyNote(path string) printedNote {
	return printedNote{"empty", 1, Sha256Bytes([]byte(path))}
}

// NoteEmpty notes that this process's output goes to a file that is empty so far (`2> logs/doctor.err`).
func NoteEmpty(path string) {
	printedMu.Lock()
	defer printedMu.Unlock()
	appendPrinted(emptyNote(path).line())
}

// Only reports whether the file's bytes from from to size are outputs of ajx, one after the other,
// each whole or, when it was cut short, its beginning.
func (p *Printed) Only(path string, from, size int64) bool {
	if p.once.Do(p.read); from >= size || len(p.next) == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	for from < size {
		h, read, fits, at := sha256.New(), int64(0), int64(0), "-"
		for found := true; found; {
			found = false
			for _, note := range p.next[at] {
				if from+note.size > size {
					break
				}
				if _, err := io.Copy(h, io.NewSectionReader(f, from+read, note.size-read)); err != nil {
					return false
				}
				read = note.size
				if hex.EncodeToString(h.Sum(nil)) == note.digest {
					at, fits, found = note.digest, note.size, true
					break
				}
			}
		}
		if fits == 0 {
			return false
		}
		from += fits
	}
	return true
}

// WithoutOwnOutput is how much of a file of this size was in it before this process printed into it.
func WithoutOwnOutput(path string, size int64) int64 {
	printedMu.Lock()
	own := slices.Clone(printedOwn)
	printedMu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return size
	}
	defer f.Close()
	for _, note := range slices.Backward(own) {
		if note.size > size {
			continue
		}
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(f, size-note.size, note.size)); err == nil && hex.EncodeToString(h.Sum(nil)) == note.digest {
			return size - note.size
		}
	}
	return size
}
