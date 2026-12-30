package util

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What ajx printed is on record at each line, so neither the end nor the time of a later line hides a change made while the worker works.
func TestAChangeWhileTheWorkerWorksIsKnown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(string) string
	}{
		{"healthy", nil},
		{"as long", func(s string) string { return strings.ReplaceAll(s, "S3CRET", "XXXXXX") }},
		{"shorter", func(s string) string { return strings.ReplaceAll(s, "S3CRET", "") }},
		{"longer", func(s string) string { return strings.ReplaceAll(s, "S3CRET", "taken out by me") }},
		{"emptied", func(string) string { return "" }},
	} {
		for _, owned := range []bool{true, false} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				raw, again, ctx, done := filepath.Join(dir, "execute.raw.jsonl"), filepath.Join(dir, "go"), context.Background(), make(chan error, 1)
				if owned {
					ctx = WithProcessRecord(ctx, filepath.Join(dir, "execute.process.json"))
				}
				go func() {
					_, err := RunStreaming(ctx, []string{"/bin/sh", "-c", "echo S3CRET; while [ ! -e '" + again + "' ]; do sleep 0.05; done; echo b; echo c"}, dir, raw,
						filepath.Join(dir, "err"), 30*time.Second, StreamOpts{ReapAfterExit: true})
					done <- err
				}()
				text := ""
				for end := time.Now().Add(20 * time.Second); !strings.Contains(text, "S3CRET") && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					data, _ := os.ReadFile(raw)
					text = string(data)
				}
				if tc.change != nil {
					time.Sleep(100 * time.Millisecond)
					if err := os.WriteFile(raw, []byte(tc.change(text)), 0o644); err != nil { // in place, as nano and vim do it
						t.Fatal(err)
					}
				}
				killed := StreamChanged(raw, nil) // as a kill would leave it
				if err := os.WriteFile(again, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				data, _ := os.ReadFile(raw)
				noted := M{"pages": M{"execute.raw.jsonl": []any{Sha256Bytes(data)}}}
				if want := tc.change != nil; killed != want || StreamChanged(raw, nil) != want || StreamChanged(raw, noted) != want {
					t.Error("known while it works", killed, ", after the end", StreamChanged(raw, nil), StreamChanged(raw, noted), noteLines(StreamNote(raw)))
				}
				if sum, _ := Streams.Load(raw); (sum != Sha256Bytes(data)) != (tc.change != nil) { // for the state, when the folder is gone too
					t.Error("not the digest of what ajx printed", sum)
				}
				if tc.change == nil { // a kill can come between the line and its note
					if err := os.WriteFile(raw, append(data, `{"at": "2026`...), 0o644); err != nil || StreamChanged(raw, nil) {
						t.Error("a last line without its note counts as changed", err)
					}
				}
			})
		}
	}
}

// A tool shows more after another one came between: what it had shown is written again as it stands there now, not as it was.
func TestACutWhileTheAgentWorksIsNotWrittenAgain(t *testing.T) {
	shows := func(tool, text string) string {
		return `{"data":{"n":1e999,"update":{"sessionUpdate":"tool_call_update","toolCallId":"` + tool + `","content":[{"content":{"text":"` + text + `"}}]}}}`
	}
	for _, change := range []func(string) string{nil, func(s string) string { return strings.ReplaceAll(s, "q7blueotter", "gone") }, func(string) string { return "" }} {
		dir := t.TempDir()
		raw, again, done := filepath.Join(dir, "execute.raw.jsonl"), filepath.Join(dir, "go"), make(chan error, 1)
		go func() {
			_, err := RunStreaming(context.Background(), []string{"/bin/sh", "-c", "echo '" + shows("t1", "q7blueotter") + "'; echo '" + shows("t2", "x") + "'; while [ ! -e '" + again +
				"' ]; do sleep 0.05; done; echo '" + shows("t1", " and more") + "'"}, dir, raw, filepath.Join(dir, "err"), 30*time.Second, StreamOpts{Pieces: true})
			done <- err
		}()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if data, _ := os.ReadFile(raw); strings.Contains(string(data), "t2") {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		was, _ := os.ReadFile(StreamNote(raw))
		if change != nil {
			if err := os.WriteFile(StreamNote(raw), []byte(change(string(was))), 0o644); err != nil { // in place, as nano and vim do it
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(again, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		note, _ := os.ReadFile(StreamNote(raw))
		if has := strings.Contains(string(note), "q7blueotter"); has != (change == nil) || !strings.Contains(string(note), " and more") || change == nil && !strings.Contains(string(note), "q7blueotter and more") {
			t.Errorf("%q", note)
		}
	}
}
