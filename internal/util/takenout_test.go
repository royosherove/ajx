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

// While the agent is just saying it, a word is changed with a shorter, an equal or a longer text: what goes on can end it, so it is dropped up to
// its next mark. Texts that were over stay, and those that begin later.
func TestACutWhileTheAgentWorksIsNotWrittenAgain(t *testing.T) {
	shows := func(tool, text string) string {
		return "echo '" + `{"data":{"n":1e999,"update":{"sessionUpdate":"tool_call_update","toolCallId":"` + tool + `","content":[{"content":{"text":"` + text + `"}}]}}}` + "'; "
	}
	for _, tc := range []struct{ now, want string }{
		{"q7blueotter", "|t1:q7blueotteragain q7blueotter|t2:x|t3:q7blueotter|t4:y"}, {"gone", "|t1:|t2:x|t3:|t4:y"}, {"q7brownbear", "|t1:|t2:x|t3:|t4:y"},
		{"taken out by the owner of it", "|t1:|t2:x|t3:|t4:y"}, {"", "|t1:|t2:|t3:|t4:y"},
	} {
		dir := t.TempDir()
		raw, again, done := filepath.Join(dir, "execute.raw.jsonl"), filepath.Join(dir, "go"), make(chan error, 1)
		go func() {
			_, err := RunStreaming(context.Background(), []string{"/bin/sh", "-c", shows("t1", "q7blueotter") + shows("t2", "x") + shows("t3", "q7blu") + "while [ ! -e '" + again +
				"' ]; do sleep 0.05; done; " + shows("t3", "eotter") + shows("t1", "again q7blueotter") + shows("t4", "y")}, dir, raw, filepath.Join(dir, "err"), 30*time.Second, StreamOpts{Pieces: true})
			done <- err
		}()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if data, _ := os.ReadFile(raw); strings.Contains(string(data), "t3") {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		was, _ := os.ReadFile(StreamNote(raw))
		now := []byte(strings.ReplaceAll(string(was), "q7blueotter", tc.now))
		if tc.now == "" {
			now = nil
		}
		if tc.now != "q7blueotter" {
			if err := os.WriteFile(StreamNote(raw), now, 0o644); err != nil { // in place, as nano and vim do it
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(again, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		said, shown := SaidNow(raw, M{"execute": M{"output_note": true}}), map[string]string{}
		for _, line := range ReadJSONL(raw) {
			ev, _ := DecodeJSON([]byte(S(Get(line, "line"))))
			said(Get(line, "at"), MapOr(ev))
			update := Get(ev, "data", "update")
			shown[S(Get(update, "toolCallId"))] += S(Get(Maps(Get(update, "content"))[0], "content", "text"))
		}
		got := ""
		for _, tool := range SortedKeys(shown) {
			got += "|" + tool + ":" + shown[tool]
		}
		if got != tc.want {
			t.Errorf("%q: %s, want %s", tc.now, got, tc.want)
		}
	}
}
