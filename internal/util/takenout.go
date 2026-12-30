package util

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// StreamChanged: a *.raw.jsonl is not as ajx left it. pages: the digests in the state of the attempt. There is none after a kill, or from
// an older ajx. But ajx stamps each line as it comes, so a later time of the file is somebody else's.
func StreamChanged(path string, pages any) bool {
	info, err := os.Lstat(path)
	data, _ := os.ReadFile(path) // one that is not there is as an empty one: a plugin can record nothing
	if sums := List(MapOr(pages)[filepath.Base(path)]); len(sums) > 0 {
		return sums[0] != Sha256Bytes(data)
	} else if err != nil {
		return true
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range slices.Backward(lines) { // a kill can cut the last one
		row, err := DecodeJSON([]byte(line))
		if at, no := ParseTS(S(MapOr(row)["at"])); err == nil && no == nil {
			return info.ModTime().After(at.Add(time.Second))
		}
	}
	return true
}

// StreamWasChanged is said of it.
const StreamWasChanged = "execute.raw.jsonl was changed after the agent wrote it, or is gone"
