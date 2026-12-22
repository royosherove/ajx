package util

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func capturedLines(t *testing.T, path string) string {
	t.Helper()
	var lines []string
	for _, row := range Maps(ReadJSONL(path)) {
		lines = append(lines, S(row["line"]))
	}
	return strings.Join(lines, "\n")
}

// What the worker wrote before it ended is in the capture, however it ended:
// also a full pipe, and a last line that has no end because a child of the
// worker still holds the pipe.
func TestStreamingKeepsAllTheWorkerWrote(t *testing.T) {
	var text strings.Builder
	for i := 0; i < 11000; i++ {
		text.WriteString(strconv.Itoa(i) + "\n")
	}
	burst := text.String() + "the last words"
	for _, recorded := range []bool{false, true} {
		for _, how := range []string{"exit", "stop", "time limit", "stop that cannot be confirmed"} {
			if how == "stop that cannot be confirmed" && !recorded {
				continue
			}
			t.Run(how+map[bool]string{false: "", true: ", recorded"}[recorded], func(t *testing.T) {
				root, record, opts := recordedFixture(t)
				opts.Grace = 300 * time.Millisecond
				if err := os.WriteFile(filepath.Join(root, "text"), []byte(burst), 0o600); err != nil {
					t.Fatal(err)
				}
				script, limit := "sleep 60 & echo $! > holder; cat text; : > written", 30*time.Second
				if how != "exit" {
					script += "; wait"
				}
				if how == "time limit" {
					limit = 2 * time.Second
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stopper := make(chan struct{})
				var kept []byte
				if strings.HasPrefix(how, "stop") {
					go func() {
						defer close(stopper)
						for i := 0; i < 6000; i++ {
							if _, err := os.Stat(filepath.Join(root, "written")); err == nil {
								break
							}
							time.Sleep(2 * time.Millisecond)
						}
						if how != "stop" { // the owner does not accept this token
							kept, _ = os.ReadFile(record)
							var rec ProcessRecord
							_ = readProcessJSON(record, &rec)
							rec.Token = strings.Repeat("0", 64)
							_ = writeProcessJSON(record, rec)
						}
						cancel()
					}()
				} else {
					close(stopper)
				}
				use := ctx
				if recorded {
					use = WithProcessRecord(ctx, record)
				}
				out := filepath.Join(root, "out")
				_, err := RunStreaming(use, []string{"/bin/sh", "-c", script}, root, out, filepath.Join(root, "err"), limit, opts)
				<-stopper
				if kept != nil { // the cleanup below ends the worker with the true record
					if err := os.WriteFile(record, kept, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if pid, e := strconv.Atoi(strings.TrimSpace(string(must(os.ReadFile(filepath.Join(root, "holder")))))); e == nil && !recorded {
					defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }() // our own child
				}
				if (err != nil) != strings.HasPrefix(how, "stop") || how == "stop" && !Interrupted(err) {
					t.Fatalf("result %v", err)
				}
				if got := capturedLines(t, out); got != burst {
					t.Fatalf("%d of %d bytes kept; the end is %q", len(got), len(burst), got[max(0, len(got)-20):])
				}
			})
		}
	}
}

func TestErrorOutputJustAfterTheWorkerIsRecorded(t *testing.T) {
	root, record, opts := recordedFixture(t)
	opts.Grace = 3 * time.Second
	if _, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/sh", "-c",
		"(sleep 0.1; echo late >&2) >/dev/null & echo done"}, root, filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "err")); string(data) != "late\n" {
		t.Fatalf("stderr: %q", data)
	}
}

// A server the worker left goes on writing to both outputs after the stage:
// it must be able to, and nothing of it is recorded any more. One that floods
// ends the wait for the worker's children early.
func TestALeftServerWritesOnAndIsNotRecorded(t *testing.T) {
	before := leftBytes
	leftBytes = 1 << 20
	defer func() { leftBytes = before }()
	for _, c := range []struct{ name, server string }{
		{"a word now and then", "while :; do echo tick; echo tock >&2; echo x >> beats; sleep 0.02; done"},
		{"a flood", "while :; do head -c 20000000 /dev/zero | tr '\\0' 'a\\n'; echo x >> beats; done"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, record, opts := recordedFixture(t)
			opts.Grace = 20 * time.Second
			if c.name != "a flood" {
				opts.Grace = 300 * time.Millisecond
			}
			out, errOut := filepath.Join(root, "out"), filepath.Join(root, "err")
			began := time.Now()
			if _, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/sh", "-c", "(" + c.server +
				") & while ! test -s beats; do sleep 0.05; done; echo problem >&2"}, root, out, errOut, time.Minute, opts); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(began); took > 15*time.Second {
				t.Errorf("the stage took %v", took)
			}
			size := func(path string) int64 {
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				return st.Size()
			}
			if data, _ := os.ReadFile(errOut); !strings.Contains(string(data), "problem\n") {
				t.Errorf("stderr: %q", data)
			}
			sizes, beats := [2]int64{size(out), size(errOut)}, size(filepath.Join(root, "beats"))
			for end := time.Now().Add(10 * time.Second); size(filepath.Join(root, "beats")) < beats+6 && time.Now().Before(end); {
				time.Sleep(50 * time.Millisecond)
			}
			if size(filepath.Join(root, "beats")) < beats+6 {
				t.Error("the server cannot go on writing")
			}
			if now := [2]int64{size(out), size(errOut)}; now != sizes {
				t.Errorf("recorded after the stage: %v, then %v", sizes, now)
			}
		})
	}
}

func must(data []byte, _ error) []byte { return data }
