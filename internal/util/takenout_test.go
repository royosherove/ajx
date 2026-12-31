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

// A tool's long text is whole again before its end, when another text came between: half a word would hide from the search.
func TestALongTextIsWholeWhenItsToolIsOver(t *testing.T) {
	raw, word := filepath.Join(t.TempDir(), "execute.raw.jsonl"), strings.Repeat("q7blueotter", 60)
	n := newStreamNote(raw, true)
	for _, update := range []M{
		{"sessionUpdate": "tool_call_update", "toolCallId": "t", "content": []any{M{"content": M{"text": strings.Repeat("key "+word+" ", 20) + word[:300]}}}},
		{"sessionUpdate": "agent_message_chunk", "content": M{"text": "I read it."}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "t", "content": []any{M{"content": M{"text": word[300:] + "."}}}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "t", "status": "completed"},
	} {
		n.said.add([]byte(Compact(M{"at": Now(), "line": Compact(M{"data": M{"update": update}})})))
	}
	note, _ := os.ReadFile(StreamNote(raw))
	texts := saidMark.Split(string(note), -1)
	if whole := texts[len(texts)-2]; strings.Count(whole, word) != 21 || strings.ReplaceAll(whole, word, "") != strings.Repeat("key  ", 20)+"." || !strings.HasSuffix(string(note), "\n[ajx: end]\n") {
		t.Errorf("the text before the end is not the whole one: %.300s", whole)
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
			_, err := RunStreaming(context.Background(), []string{"/bin/sh", "-c", shows("t1", "q7blueotter") + shows("t2", "x") + strings.Replace(shows("t2", ""), `"content"`, `"status":"completed","content"`, 1) + shows("t3", "q7blu") + "while [ ! -e '" + again +
				"' ]; do sleep 0.05; done; " + shows("t3", "eotter") + shows("t1", "again q7blueotter") + strings.Replace(shows("t4", "y"), `"content"`, `"status":"completed","content"`, 1)}, dir, raw, filepath.Join(dir, "err"), 30*time.Second, StreamOpts{Pieces: true})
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
		if tc.now == "q7blueotter" {
			now = append(now, '\n') // saved with nothing changed, as vim ends a file
		}
		if err := os.WriteFile(StreamNote(raw), now, 0o644); err != nil { // in place, as nano and vim do it
			t.Fatal(err)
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

// An editor that was opened in the middle of a word and saves later: what it saves has the half of a text that was over long ago.
func TestAnEditorThatWasOpenedInTheMiddleOfAWordSavesLater(t *testing.T) {
	raw := filepath.Join(t.TempDir(), "execute.raw.jsonl")
	n := newStreamNote(raw, true)
	texts := []string{}
	write := func(records ...string) {
		for _, text := range records {
			line := `{"data":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"` + text + `"}}}}`
			if text == "tool" {
				line = `{"type":"tool_use"}`
			} else if tool, shown, _ := strings.Cut(text, ">"); shown != "" { // it is over with a point
				line = Compact(M{"data": M{"update": M{"sessionUpdate": "tool_call_update", "toolCallId": tool, "content": []any{M{"content": M{"text": shown}}}, "status": map[bool]string{true: "completed"}[strings.HasSuffix(shown, ".")]}}})
			}
			texts = append(texts, Compact(M{"at": Now(), "line": line}))
			n.said.add([]byte(texts[len(texts)-1]))
			time.Sleep(20 * time.Millisecond)
		}
	}
	write("first q7blueotter", "tool", "t0>whole.", "t1>a q7blu", "t2>side by side", "Again: q7blu")
	opened, _ := os.ReadFile(StreamNote(raw))
	write("eotter.", "t1>eotter.", "t2>.", "tool")
	if err := os.WriteFile(StreamNote(raw), []byte(strings.ReplaceAll(string(opened), "q7blueotter", "taken out by the owner")), 0o644); err != nil {
		t.Fatal(err)
	}
	write("go on", "tool", "q7blu")
	if err := os.WriteFile(StreamNote(raw), opened[:len(opened)-3], 0o644); err != nil { // nothing taken out, but an old one
		t.Fatal(err)
	}
	write("eotter", "tool", "done")
	n.said.add(textOver)
	said, got := SaidNow(raw, M{"execute": M{"output_note": true}}), ""
	for _, record := range texts {
		row, _ := DecodeJSON([]byte(record))
		ev, _ := DecodeJSON([]byte(S(Get(row, "line"))))
		said(Get(row, "at"), MapOr(ev))
		got += "|" + S(Get(ev, "data", "update", "content", "text"))
		for _, part := range Maps(Get(ev, "data", "update", "content")) {
			got += S(Get(part, "content", "text"))
		}
	}
	if want := "|first q7blueotter||whole.|||||||||||||done"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}
