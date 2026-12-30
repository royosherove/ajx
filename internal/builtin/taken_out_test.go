package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
