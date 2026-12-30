package util

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var stamped = regexp.MustCompile(`(?m)^\{"at": ?"([^"]+)"`)

// Streams has of each such file that this process printed the digest of what it wrote, also when the note is gone with its folder.
var Streams sync.Map // path -> string

// StreamNote lies beside a *.raw.jsonl: how much ajx printed into it so far, and the digest of that.
func StreamNote(path string) string {
	return filepath.Join(filepath.Dir(path), "runner.printed."+strings.TrimSuffix(filepath.Base(path), ".raw.jsonl")+".json")
}

// streamNote writes it: a person can change the other file while the worker works, and a kill leaves no end.
type streamNote struct {
	path string
	size int64
	sum  hash.Hash
	file *os.File
}

func newStreamNote(path string) (n streamNote) {
	if name := filepath.Base(path); name == "execute.raw.jsonl" || name == "narrate.raw.jsonl" { // the worker's own words
		n.path, n.sum = path, sha256.New()
		n.file, _ = os.Create(StreamNote(path))
		Wrote(StreamNote(path), true)
		n.add(nil)
	}
	return n
}

func (n *streamNote) add(data []byte) {
	if n.file != nil {
		n.size += int64(len(data))
		n.sum.Write(data)
		sum := fmt.Sprintf("%x", n.sum.Sum(nil))
		Streams.Store(n.path, sum)
		_, _ = n.file.WriteAt(fmt.Appendf(nil, "{\"bytes\": %20d, \"sha256\": \"%s\"}\n", n.size, sum), 0) // it can be behind on a full disk, never before
	}
}

// StreamChanged: a *.raw.jsonl is not as ajx left it, by its StreamNote. Of a plugin that writes the file itself, state (of the attempt) has a digest.
// An older ajx has neither after a kill: then the time tells, as ajx stamps each line when it comes. An empty one is as old as the start.
func StreamChanged(path string, state M) bool {
	info, err := os.Lstat(path)
	data, _ := os.ReadFile(path) // one that is not there is as an empty one: a plugin can record nothing
	if note := ReadMap(StreamNote(path)); S(note["sha256"]) != "" {
		return S(note["sha256"]) != Sha256Bytes(data[:max(0, min(Int(note["bytes"], 0), len(data)))])
	}
	if sums := List(MapOr(state["pages"])[filepath.Base(path)]); len(sums) > 0 {
		return sums[0] != Sha256Bytes(data)
	}
	last, room := S(Get(state, "execute", "started_at")), 5*time.Second
	if len(data) > 0 {
		last, room = "", time.Second
	}
	if lines := stamped.FindAllSubmatch(data, -1); len(lines) > 0 { // a kill can cut the last one
		last = string(lines[len(lines)-1][1])
	}
	at, no := ParseTS(last)
	return err != nil || no != nil || info.ModTime().After(at.Add(room))
}

// StreamWasChanged is said of it.
const StreamWasChanged = "execute.raw.jsonl is not as ajx left it (changed, deleted, or copied after a kill)"
