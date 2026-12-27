package console

import (
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/util"
)

var ownFilesSeen struct {
	sync.Mutex
	key    string
	at     time.Time
	took   time.Duration
	each   map[string]M
	listed []any
}

// ownFiles is what happened to the person's own folder: by attempt, and what is not as before now, in the words of `ajx
// status` (runner.NotBack), also of attempts in an earlier output folder. The bytes are compared, so a page that asks
// every second gets the last answer for a while when that takes long.
func ownFiles(sp M, out string) (map[string]M, []any) {
	seen, key := &ownFilesSeen, out+"\x00"+util.S(sp["sha256"])
	seen.Lock()
	defer seen.Unlock()
	if seen.key == key && time.Since(seen.at) < 5*seen.took {
		return seen.each, seen.listed
	}
	start := time.Now()
	ids := runDirs(out)
	states, live, each := make([]M, len(ids)), runner.LockError(out) != nil, map[string]M{}
	for i, id := range ids {
		states[i] = readMap(filepath.Join(out, "runs", id, "state.json"))
		if parts := runner.NotBack(nil, ids[i:i+1], states[i:i+1], live); len(parts) > 0 {
			each[id] = parts[0]
		}
	}
	parts := slices.DeleteFunc(runner.NotBack(sp, ids, states, live), func(part M) bool { return part["kept"] == "" && part["unseen"] != true })
	listed := make([]any, len(parts))
	for i, part := range parts {
		listed[i] = part
	}
	seen.key, seen.at, seen.took, seen.each, seen.listed = key, time.Now(), time.Since(start), each, listed
	return each, listed
}
