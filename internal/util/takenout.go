package util

import (
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var stamped = regexp.MustCompile(`(?m)^\{"at": ?"([^"]+)"`)

// StreamChanged: a *.raw.jsonl is not as ajx left it. state: of the attempt; it has a digest, but not after a kill, or from an older ajx.
// Then the time tells: ajx stamps each line as it comes, so a later time of the file is somebody else's. An empty one is as old as the start.
func StreamChanged(path string, state M) bool {
	info, err := os.Lstat(path)
	data, _ := os.ReadFile(path) // one that is not there is as an empty one: a plugin can record nothing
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
