package builtin

import (
	"path/filepath"
	"strings"
	"testing"
)

// The end of what an agent said is where "NOT DONE" stands (mirrors
// skills/ajx/tests/test_last_words.py).
const lastWords = "NOT DONE: the deploy step failed"

func TestStreamAdaptersKeepTheMessageAndTheJourneyWhole(t *testing.T) {
	long := strings.Repeat("- made a resource and read the answer\n", 100) + lastWords
	journey := "# Journey: x\n\n" + long
	streams := map[string]func(string) []any{
		"gemini-cli": func(text string) []any {
			out := []any{M{"type": "init", "session_id": "s"}}
			for ; len(text) > 50; text = text[50:] {
				out = append(out, M{"type": "message", "role": "assistant", "content": text[:50]})
			}
			return append(out, M{"type": "message", "role": "assistant", "content": text}, M{"type": "result", "status": "success"})
		},
		"cursor-agent": func(text string) []any {
			return []any{M{"type": "assistant", "message": M{"content": []any{M{"type": "text", "text": text}}}},
				M{"type": "result", "subtype": "success"}}
		},
	}
	for name, stream := range streams {
		t.Run(name, func(t *testing.T) {
			ctx := testCtx(t, t.TempDir(), M{"id": "a", "harness": name, "config": "user"}, M{}, "")
			writeRaw(t, filepath.Join(ctx.RunDir, "execute.raw.jsonl"), stream(long), "")
			eq(t, mustNormalize(t, harness(t, name), ctx, "execute", nil)["final_text"], long, "final message")
			writeRaw(t, filepath.Join(ctx.RunDir, "narrate.raw.jsonl"), stream(journey), "")
			eq(t, mustNormalize(t, harness(t, name), ctx, "narrate", nil)["final_text"], journey, "journey")
		})
	}
}

func TestPlainOutputKeepsItsEndAndCountsWhatCameBefore(t *testing.T) {
	lines := []string{"first"}
	for range 2004 {
		lines = append(lines, "log")
	}
	lines = append(lines, lastWords)
	ctx := testCtx(t, t.TempDir(), M{"id": "a", "harness": "copilot-cli", "config": "user"}, M{}, "")
	writeRawLines(t, filepath.Join(ctx.RunDir, "execute.raw.jsonl"), lines)
	for name, tel := range map[string]M{
		"copilot":     mustNormalize(t, harness(t, "copilot-cli"), ctx, "execute", nil),
		"declarative": mustNormalize(t, newDeclarative("mine", M{"execute": []any{"mine"}}), ctx, "execute", nil),
	} {
		text, _ := tel["final_text"].(string)
		if !strings.HasSuffix(text, "log\n"+lastWords) || strings.Count(text, "\n") != 1999 {
			t.Errorf("%s: %d lines, ends %q", name, strings.Count(text, "\n")+1, text[max(len(text)-40, 0):])
		}
		eq(t, tel["final_text_lines_before"], int64(6), name)
	}
	writeRawLines(t, filepath.Join(ctx.RunDir, "execute.raw.jsonl"), []string{"log", lastWords})
	if _, ok := mustNormalize(t, harness(t, "copilot-cli"), ctx, "execute", nil)["final_text_lines_before"]; ok {
		t.Error("nothing came before")
	}
}

func TestALineEndAfterTheLastToolCallIsNotTheLastWord(t *testing.T) {
	chunk := func(text string) M {
		return M{"type": "sessionUpdate", "data": M{"update": M{"sessionUpdate": "agent_message_chunk", "content": M{"text": text}}}}
	}
	for name, events := range map[string][]any{
		"gemini-cli": {M{"type": "message", "role": "assistant", "content": lastWords}, M{"type": "tool_use", "tool_id": "t", "tool_name": "x"},
			M{"type": "message", "role": "assistant", "content": "\n"}, M{"type": "result", "status": "success"}},
		"kiro-cli": {chunk(lastWords), M{"type": "sessionUpdate", "data": M{"update": M{"sessionUpdate": "tool_call", "toolCallId": "t"}}},
			chunk("\n"), M{"type": "runFinished", "data": M{"stopReason": "end_turn", "finalText": lastWords + "\n"}}},
	} {
		ctx := testCtx(t, t.TempDir(), M{"id": "a", "harness": name, "config": "user"}, M{}, "")
		writeRaw(t, filepath.Join(ctx.RunDir, "execute.raw.jsonl"), events, "")
		eq(t, mustNormalize(t, harness(t, name), ctx, "execute", nil)["final_text"], lastWords, name)
	}
}
