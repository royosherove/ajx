package builtin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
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

// In GB18030 the last byte of 第, the 7 and the quote after it are one character to bash; in GBK on macOS 第 and the
// quote. So text ran.
func TestNoTextRunsWhenTheFarSideHasAChineseOrJapaneseLocale(t *testing.T) {
	tmp := t.TempDir()
	texts := [][]string{{"第7", "; touch RAN; ", "第7"}, {"第", "; touch RAN; ", "第"},
		{"-é\n\n", "é1\n", "\n", "100% 第%s", "", "`touch RAN`", "第7", "$(touch RAN)", "文25", "\xff8", "7", "第7章 é3'4", "(*?#~[]^<>|&"}}
	closeToQuote, octal := regexp.MustCompile(`[^\x00-\x7f][^"']{0,3}["']`), regexp.MustCompile(`\\[0-7]{3}`)
	ours := strings.NewReplacer("$(printf ", "", `")`, "", "${1%.}", "", `"`, "")
	for _, args := range texts {
		line := joinedLine(args)
		text := strings.TrimSuffix(strings.TrimPrefix(line, "sh -c '"+putBack), "'")
		if closeToQuote.MatchString(text) || strings.ContainsAny(octal.ReplaceAllString(ours.Replace(text), ""), "\n!\\'\"$`{}") {
			t.Errorf("a shell can read a sign of the text: %s", line)
		}
	}
	// env would take a=b as an assignment and run the first argument.
	if line := joinedLine([]string{"/a=b", "é"}); !strings.Contains(line, `${2+nice} ${2+-n} ${2+0} "/a=b" `) {
		t.Errorf("env would run an argument: %s", line)
	}
	if runtime.GOOS == "linux" {
		_ = exec.Command("localedef", "-c", "-i", "zh_CN", "-f", "GB18030", filepath.Join(tmp, "zh_CN.GB18030")).Run()
	}
	tool := filepath.Join(tmp, "show")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nwas=$LC_ALL; export LC_ALL=C; printf '%s\\0' \"$was\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"zh_CN.GB18030", "zh_CN.GBK", "zh_TW.Big5", "ja_JP.SJIS"} {
		env := append(os.Environ(), "LC_ALL="+name)
		if _, err := os.Stat(filepath.Join(tmp, name)); err == nil {
			env = append(env, "LOCPATH="+tmp)
		}
		charmap := exec.Command("locale", "charmap")
		charmap.Env = env
		out, _ := charmap.Output()
		if set := strings.TrimSpace(string(out)); set == "" || set == "US-ASCII" || set == "ANSI_X3.4-1968" {
			continue // not on this system
		}
		for _, shell := range []string{"sh", "bash", "dash", "zsh", "ksh", "tcsh"} {
			if _, err := exec.LookPath(shell); err != nil {
				continue
			}
			flags, prefixes := []string{"-c"}, [][]any{{"ssh", "host"}, {"ssh", "host", "bash", "-c"}}
			switch shell {
			case "bash":
				prefixes = append(prefixes, []any{"bash", "-c"})
			case "tcsh":
				flags = []string{"-f", "-c"} // its start-up files can set another locale
			}
			for _, prefix := range prefixes {
				for _, args := range texts {
					full, err := wrapWith(t, M{"prefix": prefix}, "/ws", append([]string{tool}, args...))
					if err != nil {
						t.Fatal(err)
					}
					cmd := exec.Command(shell, append(flags, strings.Join(full[2:], " "))...)
					cmd.Dir, cmd.Env = tmp, env
					out, err := cmd.CombinedOutput()
					if want := name + "\x00" + strings.Join(args, "\x00") + "\x00"; err != nil || string(out) != want {
						t.Errorf("%s %s %q: got %q, %v", name, shell, prefix, out, err)
					}
					if _, err := os.Stat(filepath.Join(tmp, "RAN")); err == nil {
						t.Fatalf("%s %s %q: text of an argument ran as a command", name, shell, prefix)
					}
				}
			}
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
	if !strings.HasPrefix(line, "sh -c '"+putBack) || strings.ContainsAny(strings.ReplaceAll(strings.Replace(line, putBack, "", 1), "${1%.}", ""), "{}") {
		t.Fatalf("the printf form holds a brace: %s", line)
	}
	// A tcsh (6.24.14 of Amazon Linux) cuts a character above U+FFFF to one byte: U+1F460 became a backtick. Chinese
	// text stays as it is, not four times longer, and a byte that is no UTF-8 is hidden too.
	if hasWide(line) || !strings.Contains(joinedLine([]string{"x", "中文中文 long"}), "中文中文") {
		t.Fatalf("characters: %s", line)
	}
	if got := joinedLine([]string{"x", "\U0001f460\xff\ufffd long"}); !strings.Contains(got, `\360\237\221\240\377`+"\ufffd") {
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
