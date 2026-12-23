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

// The rows are the Python CLI's too.
func TestWhatAPrefixPassesOn(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/wrapper-prefix.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Reach []struct {
			Prefix       []string
			Env, By      string
			Here, Packed bool
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Reach) < 25 {
		t.Fatal(len(doc.Reach), err)
	}
	for _, row := range doc.Reach {
		r, _ := plugin.NewRunner("wrapper", M{"prefix": anyList(row.Prefix)})
		p := WrapperPrefixOf(r)
		if env, by, here := p.Reach(); env != row.Env || by != row.By || here != row.Here || p.spoils != row.Packed {
			t.Errorf("%q: got %q, %q, %v, %v; want %+v", row.Prefix, env, by, here, p.spoils, row)
		}
	}
	r, _ := plugin.NewRunner("wrapper", M{"prefix": []any{"ssh", "-o", "SendEnv=KEPT", "h"}})
	groups := [][2]string{{"[env]", "AWS_PROFILE"}, {"[env]", "KEPT"}, {"sign-in", "AWS_PROFILE"}, {"sign-in", "KEY"}}
	text, names := WrapperPrefixOf(r).EnvWarning(groups)
	if want := "the worker does not get what ajx sets here: AWS_PROFILE ([env]), KEY (sign-in). ssh in"; !strings.HasPrefix(text, want) || len(names) != 2 {
		t.Errorf("%q, %q", text, names)
	}
}

// asSudo does what sudo -i and sudo -s do with their command: a backslash
// before each byte but letters, digits, _, - and $, one line, `shell -c`.
func asSudo(shell string, command []string) *exec.Cmd {
	var line []byte
	for i, word := range command {
		if i > 0 {
			line = append(line, ' ')
		}
		for _, b := range []byte(word) {
			if !(b == '_' || b == '-' || b == '$' || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z') {
				line = append(line, '\\')
			}
			line = append(line, b)
		}
	}
	return exec.Command(shell, "-c", string(line))
}

func TestSudoWithAShellGivesTheWorkerTheExactText(t *testing.T) {
	tmp := t.TempDir()
	tool := filepath.Join(tmp, "show")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nLC_ALL=C; export LC_ALL; printf '%s\\0' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"Costs $20, $HOME and ${HOME}\nsecond line\n\n", "", "`touch RAN`", "\n`touch RAN`\n", "$(touch RAN)", "$$ $- $@", "第7", "許功蓋; touch RAN; ",
		"\U0001f460touch RAN", "it's \"x\" \\ !x {a,b} %s %%", "a\tb\r", "-rf", "=ls", "\xff", "\n"}
	tested := 0
	for _, name := range []string{"sh", "bash", "dash", "zsh", "ksh", "tcsh", "csh", "fish"} {
		shell, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		for _, conf := range []M{
			{"prefix": []any{"sudo", "-i"}},
			{"prefix": []any{"sudo", "-s", "bash", "-c"}},
			{"prefix": []any{"ssh", "h", "sudo", "-i"}},
			{"prefix": []any{"ssh", "h", "sudo", "-i", "bash", "-lc"}},
		} {
			full, err := wrapWith(t, conf, "/ws", append([]string{tool}, args...))
			if err != nil {
				t.Fatal(err)
			}
			if full[0] == "ssh" { // the shell of the host cuts the line into words
				words := exec.Command(shell, "-c", tool+" "+strings.Join(full[4:], " "))
				out, err := words.Output()
				if err != nil {
					t.Fatal(err)
				}
				full = append([]string{"sudo", "-i"}, strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")...)
			}
			cmd := asSudo(shell, full[2:])
			cmd.Dir, cmd.Stdin = tmp, strings.NewReader("touch RAN\n")
			out, err := cmd.Output()
			if want := strings.Join(args, "\x00") + "\x00"; err != nil || string(out) != want {
				t.Errorf("%s %q: got %q, %v", name, conf, out, err)
			}
			if _, err := os.Stat(filepath.Join(tmp, "RAN")); err == nil {
				t.Fatalf("%s %q: text of an argument ran as a command", name, conf)
			}
			tested++
		}
	}
	if tested == 0 {
		t.Fatal("no shell")
	}
	// A long Chinese text still fits into one argument of 128 KB where the locale is UTF-8.
	t.Setenv("LC_ALL", "C.UTF-8")
	long := strings.Repeat("中文字", 6000) + "\n"
	if got, err := wrapWith(t, M{"prefix": []any{"sudo", "-i"}}, "/ws", []string{tool, long}); err != nil || len(backslashed(got[4])) > 131000 {
		t.Error("too long for one argument", err)
	} else if out, err := asSudo("sh", got[2:]).Output(); err != nil || string(out) != long+"\x00" {
		t.Error("a long text is changed", err)
	}
	// What sudo leaves alone stays readable, and a path it would change is refused.
	if got, err := wrapWith(t, M{"prefix": []any{"sudo", "-i"}}, "/ws", []string{"claude", "-p", "it's"}); err != nil || len(got) != 5 || got[4] != "it's" {
		t.Error(got, err)
	}
	if _, err := wrapWith(t, M{"prefix": []any{"sudo", "-i", "env", "-C", "{workspace}"}}, "/a$b", []string{"x"}); err == nil {
		t.Error("a path that sudo would change passed")
	}
}

func TestAScriptThatHandsTheTextToAShellIsRefused(t *testing.T) {
	dir := t.TempDir()
	for text, want := range map[string]string{
		"#!/bin/sh\nexec ssh me@host \"$@\"\n":                                                                               "ssh",
		"#!/bin/bash\nHOST=h\ntimeout 60 /usr/bin/ssh \\\n  -t \"$HOST\" $* # x\n":                                           "ssh",
		"#!/bin/sh\ncd /x && eval \"$@\"\n":                                                                                  "eval",
		"#!/bin/sh\ndocker exec c bash -lc \"$*\"\n":                                                                         "bash",
		"#!/bin/sh\n# ssh h \"$@\"\nexec \"$@\"\n":                                                                           "",
		"#!/bin/bash\nssh h \"$(printf '%q ' \"$@\")\"\n":                                                                    "",
		"#!/bin/sh\nssh h true && exec \"$@\"\n":                                                                             "",
		"#!/bin/bash\neval set -- \"$(getopt -o +x -- \"$@\")\"\n[ \"$1\" = -- ] && shift\nexec \"$@\"\n":                    "",
		"#!/bin/sh\ncat <<EOF\n  ssh host \"$@\"\nEOF\nexec \"$@\"\n":                                                        "",
		"#!/bin/sh\nssh host \"cd /tmp && $*\"\n":                                                                            "ssh",
		"#!/bin/sh\nsu - bob -c \"cd /x && $*\"\n":                                                                           "su",
		"#!/bin/sh\n# quote it\nif ssh h \"$@\"; then exit 0; fi\n":                                                          "ssh",
		"#!/bin/sh\nrun() { ssh h \"$@\"; }; run \"$@\"\n":                                                                   "",
		"#!/bin/sh\nretry 3 ssh h \"$@\"\n":                                                                                  "ssh",
		"#!/bin/sh\nssh -fN bastion & exec \"$@\"\n":                                                                         "",
		"#!/bin/sh\nssh h true # for \"$@\"\nexec \"$@\"\n":                                                                  "",
		"#!/bin/sh\necho ssh \"$@\"; exec \"$@\"\n":                                                                          "",
		"#!/bin/sh\nexec bwrap --ro-bind /etc/ssh /etc/ssh \"$@\"\n":                                                         "",
		"#!/bin/sh\nexec sh -c 'cd /x && exec \"$@\"' _ \"$@\"\n":                                                            "",
		"#!/bin/bash\nGIT_SSH_COMMAND=\"ssh -i /k -o A=no\" exec \"$@\"\n":                                                   "",
		"#!/bin/sh\nexec docker run --rm -e GIT_SSH_COMMAND=\"ssh -i /k\" img \"$@\"\n":                                      "",
		"#!/bin/sh\nexec bash -c 'ssh -fN tunnel; exec \"$@\"' _ \"$@\"\n":                                                   "",
		"#!/bin/sh\nlog \"no ssh here: $*\"\nexec \"$@\"\n":                                                                  "",
		"#!/bin/sh\nnix-shell -p git ssh --run \"$*\"\n":                                                                     "",
		"#!/bin/bash\neval set -- \"$(getopt -n \"$(basename \"$(readlink -f \"$0\")\")\" -o +v -- \"$@\")\"\nexec \"$@\"\n": "",
		"#!/bin/sh\ncat <<END-USAGE\nx\nEND-USAGE\nssh h \"$@\"\n":                                                           "ssh",
		"#!/bin/sh\nsshpass -f f ssh h \"$@\"\n":                                                                             "ssh",
		"#!/bin/bash\nremote() { ssh build@h \"$@\"; }\nremote mkdir -p /c\nexec \"$@\"\n":                                   "",
		"#!/bin/sh\nssh vault cat /key | \"$@\"\n":                                                                           "",
		"#!/bin/sh\neval \"exec \\\"\\$@\\\"\"\n":                                                                            "",
		"#!/bin/sh\nssh h \"echo \\$*\"; exec \"$@\"\n":                                                                      "",
		"#!/bin/sh\nc=\"$*\"; set -- -N h; ssh \"$@\" & exec $c\n":                                                           "",
		"#!/bin/sh\ncat x | ssh h \"$@\"\n":                                                                                  "ssh",
		"#!/bin/bash\nset -euo pipefail\nssh build@h \"$@\"\n":                                                               "ssh",
		"#!/bin/sh\nset -x\nssh h \"cd /srv && $*\"\n":                                                                       "ssh",
		"#!/bin/sh\necho \"usage()\"\nssh h \"$@\"\n":                                                                        "ssh",
		"#!/bin/sh\nset -e -- nice \"$@\"\nssh h true; exec \"$@\"\n":                                                        "",
		"#!/bin/bash\nremote::run() {\n  ssh h \"$@\"\n}\nremote::run true\nexec \"$@\"\n":                                   "",
		"#!/bin/bash\nif true; then run() {\nssh h \"$@\"\n}; fi\nexec \"$@\"\n":                                             "",
		"#!/bin/bash\nset -o errexit -- -N h\nssh \"$@\"\n":                                                                  "",
		"#!/usr/bin/env python3\nssh \"$@\"\n":                                                                               "",
		"ssh h \"$@\"\n":                                                                                                     "",
	} {
		script := filepath.Join(dir, "box")
		if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, prefix := range [][]any{{script}, {"nice", script, "x"}} {
			_, err := wrapWith(t, M{"prefix": prefix}, "/ws", []string{"claude"})
			if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), "hands its arguments to "+want+", which") {
				t.Errorf("%q: %v, want %q", text, err, want)
			}
			for _, join := range []bool{true, false} { // the person said which it is
				if _, err := wrapWith(t, M{"prefix": prefix, "shell_join": join}, "/ws", []string{"claude"}); err != nil {
					t.Errorf("%q, shell_join = %v: %v", text, join, err)
				}
			}
		}
	}
}
