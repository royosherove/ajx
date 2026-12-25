package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The task text is never what a shell or an interpreter runs. Python reads the
// same cases (test_agent_commands.py).
func TestTaskTextIsNoCodeOfAShell(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "ajx", "tests", "fixtures", "code-reader.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Execute []any
		Args    []string
		Stdin   bool
		Reader  string
		Line    *string
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) < 60 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		if c.Line != nil { // not stopped, but said before the start
			words := append(util.Strings(c.Execute), c.Args...)
			if kind, _ := textInLine(words); kind != *c.Line {
				t.Errorf("%q: says %q, want %q", words, kind, *c.Line)
			}
			continue
		}
		conf := M{"execute": c.Execute}
		if c.Stdin {
			conf["prompt_via"] = "stdin"
		}
		kind, said := NewDeclarative("x", conf).(*Declarative).PromptArgument("some text", c.Args)
		if got := strings.SplitN(said, " ", 2)[0]; (kind == "code") != (c.Reader != "") || got != c.Reader {
			t.Errorf("%q %q stdin %v: %s %q, want %q", c.Execute, c.Args, c.Stdin, kind, said, c.Reader)
		}
	}
}

// An attempt of an older ajx is not asked at the start: its worker is not
// resumed with a text, or a session id, that a shell would run.
func TestNarrationGivesAShellNoCode(t *testing.T) {
	f := &fakeRun{}
	f.install(t)
	line := []any{"bash", "-c", `agent --session {session_id} "$1"`, "agent", "{prompt}"}
	for _, c := range []struct {
		resume []any
		sid    string
		starts int
	}{
		{[]any{"bash", "-c", `agent "{prompt}"`}, "abcdef12", 0},
		{line, "a`id`", 0},
		{line, "abc-12_3", 1},
		{[]any{"agent", "{session_id}", "{prompt}"}, "a`id`", 1},
	} {
		f.argvs, f.opts = nil, nil
		ctx := testCtx(t, t.TempDir(), M{"id": "a", "harness": "x", "config": "user"}, M{}, "")
		ctx.State = M{"execute": M{"session_id": c.sid}}
		_, err := NewDeclarative("x", M{"execute": []any{"x"}, "resume": c.resume}).Narrate(ctx, "say `id`")
		if len(f.argvs) != c.starts || (err == nil) != (c.starts == 1) {
			t.Errorf("%q %q: %d starts, %v", util.Strings(c.resume), c.sid, len(f.argvs), err)
		}
	}
}

func TestALineForTheTextInAnyListOfAnAdapter(t *testing.T) {
	for _, key := range []string{"resume", "model_args", "clean_args"} {
		h := NewDeclarative("x", M{"execute": []any{"x"}, key: []any{"-c", "x {prompt}"}}).(*Declarative)
		if said := h.PromptLine(nil); !strings.Contains(said, "words of the task can run as commands") {
			t.Errorf("%s: %q", key, said)
		}
	}
}
