package builtin

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// Fault H1009: a secret that a person took out of the recorded output came back from the agent's own log.
func TestTheAgentsOwnLogGivesOnlyWhatTheRecordedOutputStillHas(t *testing.T) {
	const secret = "blue-otter-made-up"
	rows := []any{ccInit(), ccAssistant("m1", ccText("I look for "+secret), "2026-01-01T00:00:01Z", 1, ""),
		ccAssistant("m2", ccToolUse("t1", "echo "+secret), "2026-01-01T00:00:02Z", 1, ""),
		ccToolResult("t1", "2026-01-01T00:00:03Z", secret), ccAssistant("m3", ccText("done"), "2026-01-01T00:00:04Z", 1, "")}
	for _, tc := range []struct {
		name   string
		change func(string) string
		left   int64
		events string
	}{
		{"as ajx left it", nil, 0, "I look for S,Bash echo S S,done"},
		{"a word", func(text string) string { return strings.ReplaceAll(text, secret, "gone") }, 3, "I look for gone,Bash echo gone gone,done"},
		{"the lines", func(text string) string {
			lines := strings.SplitAfter(text, "\n")
			return lines[0] + lines[2] + lines[4]
		}, 2, "Bash echo S ,done"},
		{"no text any more", func(text string) string {
			return strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(text, `\"I look for `+secret+`\"`, "null"), `\"content\": \"`+secret+`\"`, `\"content\": [{\"text\": 5}]`), secret, "gone")
		}, 3, "Bash echo gone ,done"},
		{"all", func(string) string { return "" }, 4, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			ctx := ccExecuteCtx(t, tmp)
			raw := filepath.Join(ctx.RunDir, "execute.raw.jsonl")
			writeRaw(t, raw, rows, "")
			writeTranscript(t, tmp, rows[1:], ccSID)
			if tc.change != nil {
				data, _ := os.ReadFile(raw)
				if err := os.WriteFile(raw, []byte(tc.change(string(data))), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			tel := mustNormalize(t, harness(t, "claude-code"), ctx, "execute", nil)
			var got []string
			for _, ev := range util.Maps(tel["events"]) {
				if ev["kind"] == "text" {
					got = append(got, util.S(ev["text"]))
				} else {
					got = append(got, util.S(ev["name"])+" "+util.S(util.Get(ev, "input_raw", "command"))+" "+util.S(ev["output"]))
				}
			}
			eq(t, strings.ReplaceAll(strings.Join(got, ","), secret, "S"), tc.events, "events")
			eq(t, util.Or(tel["left_out"], int64(0)), tc.left, "left out")
		})
	}
}

func TestARecordedOutputIsKnownAsAjxLeftIt(t *testing.T) {
	raw := filepath.Join(t.TempDir(), "execute.raw.jsonl")
	is := func(want bool, state M) {
		t.Helper()
		if util.StreamChanged(raw, state) != want {
			t.Fatal("changed, not", want)
		}
	}
	noted := func(text string) M { return M{"pages": M{"execute.raw.jsonl": []any{util.Sha256Bytes([]byte(text))}}} }
	is(true, nil)
	is(false, noted("")) // a plugin recorded nothing
	if err := os.WriteFile(raw, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	is(false, M{"execute": M{"started_at": util.Now()}}) // killed before the first line
	is(true, M{"execute": M{"started_at": "2026-01-01T00:00:00Z"}})
	writeRaw(t, raw, []any{ccInit()}, `{"at": "2026-01-01T00:20:00.000Z", "li`)
	at, _ := util.ParseTS("2026-01-01T00:20:00.500Z")
	if err := os.Chtimes(raw, at, at); err != nil {
		t.Fatal(err)
	}
	is(false, nil) // a kill cut the last line
	data, _ := os.ReadFile(raw)
	is(false, noted(string(data)))
	if err := os.WriteFile(raw, data, 0o644); err != nil {
		t.Fatal(err)
	}
	is(true, nil) // later than its last line
	is(false, noted(string(data)))
	is(true, noted("another"))
}

// Faults H1066 and H1067: Kiro CLI and Gemini CLI send words in small pieces. ajx joined them again after a person had cut all that a search found,
// and a cut in execute.stderr.txt was not seen.
func TestWordsInPiecesAreFoundAndStayOutOnceCut(t *testing.T) {
	kiro := func(update M) any {
		return M{"type": "sessionUpdate", "data": M{"sessionId": "s", "update": update}}
	}
	chunk := func(text string) any {
		return kiro(M{"sessionUpdate": "agent_message_chunk", "content": M{"type": "text", "text": text}})
	}
	shows := func(tool, text string) any {
		return kiro(M{"sessionUpdate": "tool_call_update", "toolCallId": tool, "content": []any{M{"type": "content", "content": M{"type": "text", "text": text}}}})
	}
	calls := func(tool string) any {
		return kiro(M{"sessionUpdate": "tool_call", "toolCallId": tool, "title": tool, "kind": "execute"})
	}
	over := func(tool string) any {
		return kiro(M{"sessionUpdate": "tool_call_update", "toolCallId": tool, "status": "completed"})
	}
	says := func(text string) any {
		return M{"type": "message", "role": "assistant", "content": text, "delta": true}
	}
	const note = "runner.printed.execute.json"
	for _, agent := range []struct {
		name   string
		events []any
		whole  []string
	}{
		{"kiro-cli", []any{chunk("The key is q7bl"), M{"type": "metadata", "data": M{"sessionId": "s"}}, M{"type": "heartbeat"}, M{"type": "x", "data": nil}, kiro(M{"sessionUpdate": "plan", "status": "completed"}), chunk("ueotter."), calls("t1"), calls("t2"), shows("t1", "a q7b"),
			shows("t2", "other"), shows("t1", "lueotter z"), over("t2"), over("t1"), chunk("do"), chunk("ne"), M{"type": "runFinished", "data": M{"finalText": "do"}}},
			[]string{"The key is q7blueotter.", "a q7blueotter z", "other", "done"}},
		{"gemini-cli", []any{M{"type": "init", "session_id": "s"}, says("The key is q7bl"), says("ueotter."), M{"type": "tool_use", "tool_id": "t1", "tool_name": "sh", "parameters": M{}},
			M{"type": "tool_result", "tool_id": "t1", "status": "success", "output": "fine"}, says("do"), says("ne")}, []string{"The key is q7blueotter.", "fine", "done"}},
	} {
		only := func(keep ...string) (out []string) {
			for _, text := range agent.whole {
				if !slices.Contains(keep, text) {
					text = ""
				}
				out = append(out, text)
			}
			return out
		}
		for _, tc := range []struct {
			name   string
			change func(string) string
			want   []string
			file   string
		}{
			{"as ajx left it", nil, agent.whole, ""},
			{"a word", func(text string) string { return strings.ReplaceAll(text, "q7blueotter", "gone") }, strings.Split(strings.ReplaceAll(strings.Join(agent.whole, "|"), "q7blueotter", "gone"), "|"), note},
			{"the lines", func(text string) string {
				return strings.Join(slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool { return strings.Contains(line, "q7blueotter") }), "\n")
			}, only("other", "done", "fine"), note},
			{"the marks", func(text string) string { return strings.ReplaceAll(text, "[ajx: ", "[") }, only("fine"), note},
			{"all", func(string) string { return "" }, only("fine"), note},
			{"a hole in a word", func(text string) string {
				return strings.ReplaceAll(text, "q7blueotter", "q7b"+strings.Repeat("\x00", 40)+"lueotter")
			},
				only("other", "done", "fine"), note},
			{"changed after a kill: the last text never ended", func(text string) string { return strings.TrimSuffix(text, "\n[ajx: end]\n") }, append(only(agent.whole...)[:len(agent.whole)-1], ""), note},
			{"errors", nil, agent.whole, "execute.stderr.txt"},
		} {
			t.Run(agent.name+" "+tc.name, func(t *testing.T) {
				tmp := t.TempDir()
				ctx := testCtx(t, tmp, M{"id": "k", "harness": agent.name}, M{"execute": M{"session_id": "s", "output_note": true}}, "")
				raw, errs, script := filepath.Join(ctx.RunDir, "execute.raw.jsonl"), filepath.Join(ctx.RunDir, "execute.stderr.txt"), filepath.Join(tmp, "events")
				lines := ""
				for _, event := range agent.events {
					lines += newScope().dumps(event, true) + "\n"
				}
				write := func(path, text string) {
					if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write(script, lines)
				// each event at a time of its own, as an agent sends them
				if _, err := util.RunStreaming(util.WithProcessRecord(context.Background(), filepath.Join(tmp, "execute.process.json")), []string{"/bin/sh", "-c",
					"while IFS= read -r line; do printf '%s\\n' \"$line\"; sleep 0.01; done < '" + script + "'; echo q7blueotter >&2"}, tmp, raw, errs, 30*time.Second, util.StreamOpts{Pieces: true}); err != nil {
					t.Fatal(err)
				}
				was, _ := os.ReadFile(util.StreamNote(raw))
				if data, _ := os.ReadFile(raw); strings.Contains(string(data), "q7blueotter") || !strings.Contains(string(was), "q7blueotter") {
					t.Fatal("a search does not find it in the words: ", string(was))
				}
				if tc.change != nil {
					write(util.StreamNote(raw), tc.change(string(was)))
				} else if tc.file != "" {
					write(errs, "gone")
				}
				tel := mustNormalize(t, harness(t, agent.name), ctx, "execute", nil)
				var got []string
				for _, ev := range util.Maps(tel["events"]) {
					got = append(got, util.S(util.Or(ev["text"], ev["output"])))
				}
				eq(t, got, tc.want, "events")
				eq(t, tel["final_text"], cmp.Or(tc.want[len(tc.want)-1], tc.want[0]), "final text")
				eq(t, util.OutputChanged(ctx.RunDir, ctx.State), tc.file, "changed")
			})
		}
	}
}
