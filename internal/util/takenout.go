package util

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var stamped = regexp.MustCompile(`(?m)^\{"at": ?"([^"]+)"`)

// StreamNote lies beside a *.raw.jsonl: how much ajx printed into it so far, and the digest of that (StreamChanged).
func StreamNote(path string) string {
	stage, _, _ := strings.Cut(filepath.Base(path), ".")
	return filepath.Join(filepath.Dir(path), "runner.printed."+stage+".json")
}

// streamNote writes that note: a person can change the other file while the worker works, and a kill leaves no end.
type streamNote struct {
	size int64
	sum  hash.Hash
	file *os.File
}

func newStreamNote(path string) *streamNote {
	p := &streamNote{sum: sha256.New()}
	if name := filepath.Base(path); name == "execute.raw.jsonl" || name == "narrate.raw.jsonl" { // the worker's own words
		p.file, _ = os.Create(StreamNote(path))
	}
	p.add(nil)
	return p
}

func (p *streamNote) add(data []byte) {
	if p != nil { // not the error output
		p.size += int64(len(data))
		p.sum.Write(data)
		_, _ = p.file.WriteAt(fmt.Appendf(nil, "{\"bytes\": %20d, \"sha256\": \"%x\"}\n", p.size, p.sum.Sum(nil)), 0) // it can be behind on a full disk, never before
	}
}

// StreamChanged: a *.raw.jsonl is not as ajx left it: what ajx printed into it is on record beside it (StreamNote). A plugin that writes the
// file itself has a digest in the state of the attempt instead. An older ajx has neither after a kill, then the time tells: ajx stamps each
// line as it comes, so a later time of the file is somebody else's. An empty one is as old as the start.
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
