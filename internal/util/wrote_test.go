package util

import (
	"os"
	"testing"
	"time"
)

// Once the command ended, another file with the number of one that it printed into is not ajx's.
func TestAFileThatACommandPrintedIntoGrowsNoMore(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		dir := t.TempDir()
		ctx := t.Context()
		if recorded {
			ctx = WithProcessRecord(ctx, dir+"/execute.process.json")
		}
		if _, err := RunStreaming(ctx, []string{"sh", "-c", "echo out; echo err >&2"}, dir, dir+"/out", dir+"/err", time.Minute, StreamOpts{ReapAfterExit: true}); err != nil {
			t.Fatal(err)
		}
		if recorded {
			_ = StopRecordedProcess(dir + "/execute.process.json")
		}
		for _, name := range []string{"/out", "/err"} {
			info, err := os.Stat(dir + name)
			if err != nil || !WroteIt(info) {
				t.Error(recorded, name, "is not known as ajx's own", err)
			}
			if err := os.WriteFile(dir+name, []byte("of another making"), 0o644); err != nil { // the same number
				t.Fatal(err)
			}
			if info, _ = os.Stat(dir + name); WroteIt(info) {
				t.Error(recorded, name, "still counts as ajx's own")
			}
		}
	}
}
