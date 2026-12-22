package builtin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
)

func wrapWith(t *testing.T, conf M, workspace string, argv []string) ([]string, error) {
	t.Helper()
	r, err := plugin.NewRunner("wrapper", conf)
	if err != nil {
		t.Fatal(err)
	}
	return r.Wrap(argv, &plugin.Ctx{Workspace: workspace, RunToken: "tok"}, nil)
}

// The rows are the Python CLI's too (test_wrapper_prefix.py).
func TestWrapperPrefixGivesWordsOrOneQuotedLine(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/wrapper-prefix.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rows []struct {
			Prefix, Filled                    []string
			Join                              *bool `json:"shell_join"`
			Gets, Problem, Warning, Workspace string
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Rows) < 40 {
		t.Fatal(len(doc.Rows), err)
	}
	argv := []string{"claude", "-p", "it's `id`"}
	gets := map[string][]string{"words": argv, "line": {`claude -p 'it'"'"'s ` + "`id`'"},
		"line twice": {`'claude -p '"'"'it'"'"'"'"'"'"'"'"'s ` + "`id`" + `'"'"''`}}
	for _, row := range doc.Rows {
		conf := M{"type": "wrapper", "prefix": anyList(row.Prefix)}
		if row.Join != nil {
			conf["shell_join"] = *row.Join
		}
		workspace := row.Workspace
		if workspace == "" {
			workspace = "/ws"
		}
		got, err := wrapWith(t, conf, workspace, argv)
		if row.Problem != "" {
			if err == nil || !strings.Contains(err.Error(), row.Problem) {
				t.Errorf("%q: got %q, %v; want the error %q", row.Prefix, got, err, row.Problem)
			}
			continue
		}
		want := row.Filled
		if want == nil {
			for _, item := range row.Prefix {
				want = append(want, strings.ReplaceAll(item, "{workspace}", "/ws"))
			}
		}
		if want = append(want, gets[row.Gets]...); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, %v; want %q", row.Prefix, got, err, want)
		}
		r, _ := plugin.NewRunner("wrapper", conf)
		if w := WrapperPrefixOf(r).Warning(); (w == "") != (row.Warning == "") || !strings.Contains(w, row.Warning) {
			t.Errorf("%q: warning %q, want %q", row.Prefix, w, row.Warning)
		}
	}
}

func TestShellThatGetsTheJoinedLineRunsNoText(t *testing.T) {
	tmp := t.TempDir()
	write := func(path, text string) string {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tool := write(filepath.Join(tmp, "show args"), "#!/bin/sh\nprintf '%s\\0' \"$@\"\n")
	workspace := filepath.Join(tmp, "a b")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-p", "`touch RAN`", "$(touch RAN)", "$HOME", "it's; touch RAN; echo 'x", `"; touch RAN; "`, "a\ntouch RAN\nb",
		"a && touch RAN", "*", "-rf", "", " ", "hist!x !! !$", `a\' $(touch RAN) (touch RAN) \`, `%s %d 100% \n \047`, "é ✓", "#touch RAN",
		"\n", "'\n`touch RAN`\n'", "{a,b}", "{a,{b,c}}", "{1..3}", "it's {a,b}! `touch RAN` {a,b}", "Run `touch RAN` {", "--tools", "Read,Write",
		"all done}!", "{a,b}", "\U0001f460touch RAN\U0001f460", "the \U0001f427 page; touch RAN; the \U0001f427 icon", "\U0001f389\U0010ffff", "中文 é"}
	// bash 3.2, the /bin/sh of macOS, expands {a,b} inside "$(printf "...")": the line came out twice, and with a
	// comma in a second argument the quotes swapped and text ran. So the printf text holds no brace.
	line := joinedLine(append([]string{tool}, args...))
	if !strings.HasPrefix(line, "sh -c 'eval ") || strings.ContainsAny(line, "{}") {
		t.Fatalf("the printf form holds a brace: %s", line)
	}
	// A tcsh (6.24.14 of Amazon Linux) cuts a character above U+FFFF to one byte: U+1F460 became a backtick. Chinese
	// text stays as it is, not four times longer, and a byte that is no UTF-8 is hidden too.
	if hasWide(line) || !strings.Contains(line, "中文 é") {
		t.Fatalf("characters: %s", line)
	}
	if got := joinedLine([]string{"x", "\U0001f460\xff\ufffd"}); !strings.Contains(got, `\360\237\221\240\377`+"\ufffd") {
		t.Fatalf("%q", got)
	}
	for _, shell := range []string{"sh", "bash", "dash", "zsh", "ksh", "tcsh", "csh", "fish"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		// What ssh does: drop the host, join the rest with spaces, give the line to the login shell.
		ssh := write(filepath.Join(tmp, shell, "ssh"), "#!/bin/sh\nshift\nexec "+path+" -c \"$*\"\n")
		for _, conf := range []M{
			{"prefix": []any{ssh, "host"}},
			{"prefix": []any{ssh, "host", "cd {workspace} &&"}},
			{"prefix": []any{ssh, "host", "sh", "-c"}},
			{"prefix": []any{ssh, "host", "bash", "-c", "--"}},
			{"prefix": []any{"env", ssh, "host"}, "shell_join": true},
			{"prefix": []any{"env", ssh, "host", "bash", "-lc"}, "shell_join": true},
			{"prefix": []any{path, "-c"}},
		} {
			full, err := wrapWith(t, conf, workspace, append([]string{tool}, args...))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(full[0], full[1:]...)
			cmd.Dir = tmp
			cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8") // there a tcsh cuts emoji
			cmd.Stdin = strings.NewReader("touch RAN\n")     // adapters put the task text here
			out, err := cmd.Output()
			if want := strings.Join(args, "\x00") + "\x00"; err != nil || string(out) != want {
				t.Errorf("%s %q: got %q, %v", shell, conf, out, err)
			}
			for _, dir := range []string{tmp, workspace} {
				if _, err := os.Stat(filepath.Join(dir, "RAN")); err == nil {
					t.Fatalf("%s %q: text of an argument ran as a command", shell, conf)
				}
			}
		}
	}
}
