package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/testenv"
)

// atQuestions runs ajx on a real terminal. Each step waits for a text and then
// types keys, or does "stop NAME [seconds NAME]" (signals), "eof" (Ctrl-D) or
// "close" (the terminal goes away). It prints the output and the exit code.
const atQuestions = `
import fcntl, json, os, pty, re, select, signal, struct, sys, termios, time
steps, argv = json.loads(sys.argv[1]), sys.argv[2:]
pid, fd = pty.fork()
if pid == 0:
    for each in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(each, signal.SIG_DFL)
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 60, 140, 0, 0))
    os.execv(argv[0], argv)
raw, at, ended, closed = b"", 0, False, False
text = lambda b: re.sub(r"\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[\[(][0-9;?<>=]*[a-zA-Z]|\x1b[=>]|\r", "", b.decode("utf-8", "replace"))
def read(until, limit):
    global raw, ended
    end = time.time() + limit
    while not ended and not until() and time.time() < end:
        if select.select([fd], [], [], 0.05)[0]:
            try:
                data = os.read(fd, 65536)
            except OSError:
                data = b""
            ended = not data
            raw += data
    return until()
for want, act in steps:
    if not read(lambda: want in text(raw[at:]), 30):
        print("NOT SEEN:", want)
        break
    read(lambda: False, 0.15)  # the form is up and reads
    at = len(raw)
    if act.startswith("stop "):
        for word in act.split()[1:]:
            if word.isalpha():
                try:
                    os.kill(pid, getattr(signal, "SIG" + word))
                except ProcessLookupError:
                    pass
            else:
                time.sleep(float(word))
    elif act == "eof":
        os.write(fd, b"\x04")
    elif act == "close":
        os.close(fd)
        ended = closed = True
    else:
        os.write(fd, act.encode())
read(lambda: False, 10)
end = time.time() + 10
code = None
while code is None and time.time() < end:
    done, status = os.waitpid(pid, os.WNOHANG)
    code = os.waitstatus_to_exitcode(status) if done else time.sleep(0.05)
if code is None:
    os.kill(pid, signal.SIGKILL)
    os.waitpid(pid, 0)
print(text(raw))
print("ended with", code)
`

// Only an answer that a person gave counts. A stop, a hang-up or the end of
// the input at a question once took the preset answer: it replaced a trial,
// wrote files and opened a console. And each --check of the flags stays.
func TestWizardCountsOnlyAnswersOfAPerson(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable for the terminal")
	}
	bin := filepath.Join(t.TempDir(), "ajx")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "GOFLAGS=-mod=vendor", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	full := [][2]string{{"New AJX trial", "\r"}, {"What should the user", "\t"}, {"Materials", "\t"}, {"Worker agent", "\r"}, {"Worker model", "\r"},
		{"Reporter", "\r"}, {"Reporter model", "\r"}, {"How does AJX check", "\r"}, {"Command to run", "\r"},
		{"Time limit", "\r"}, {"", "\r"}, {"", "\r"}, {"", "\r"}}
	lines := [][2]string{{"Product", "p\r"}, {"What should the user", "T\r"}, {"Materials", "\r"}, {"Worker agent", "\r"}, {"Worker model", "\r"},
		{"Reporter", "\r"}, {"Reporter model", "\r"}, {"How does AJX check", "\r"}, {"Command to run", "test -s a_1.csv\r"},
		{"Time limit", "\r"}, {"Attempts", "\r"}, {"Starting files", "\r"}, {"Where does", "\r"}}
	const review, next = "What is there now is lost", "Open the AJX Console"
	for name, c := range map[string]struct {
		lineBased bool
		act       string
		at        string // the question of the act
		code      string // -2: by SIGINT itself, which a shell shows as 130
		written   bool
		editor    string // when a Ctrl-C comes: it "opens" or "is open"
		manyLines bool   // the first check has two lines
		pasted    string // these keys come at once behind the first check
	}{
		"kill at Replace":                 {act: "stop TERM", at: review, code: "130"},
		"kill -INT at Replace":            {act: "stop INT", at: review, code: "-2"},
		"hang-up at Replace":              {act: "stop HUP", at: review, code: "130"},
		"both signals at once":            {act: "stop TERM HUP", at: review},
		"both signals, 5 ms":              {act: "stop TERM 0.005 HUP", at: review},
		"both signals, 20 ms":             {act: "stop TERM 0.02 HUP", at: review},
		"the terminal closes":             {act: "close", at: review},
		"Ctrl-C at Replace":               {act: "\x03", at: review, code: "1"},
		"kill at the first question":      {act: "stop TERM", at: "New AJX trial", code: "130"},
		"a check of two lines":            {act: "stop TERM", at: next, code: "130", written: true, manyLines: true},
		"a pasted check":                  {act: "stop TERM", at: next, code: "130", written: true, pasted: "\x1b[200~\rgrep\tx¤\x1b[201~"},
		"pasted without brackets":         {act: "stop TERM", at: next, code: "130", written: true, pasted: "\rgrep\tx¤"},
		"lines: Enter keeps two lines":    {lineBased: true, act: "eof", at: next, code: "130", written: true, manyLines: true},
		"lines: a paste is no answer":     {lineBased: true, act: "eof", at: "to go on without the rest", code: "130", pasted: "echo a\r\r\r\r\r\r\r\r\r"},
		"Ctrl-C in the editor":            {act: "stop TERM", at: review, code: "130", editor: "is open"},
		"Ctrl-C as the editor opens":      {act: "stop TERM", at: review, code: "130", editor: "opens"},
		"kill at the last menu":           {act: "stop TERM", at: next, code: "130", written: true},
		"lines: kill at Replace":          {lineBased: true, act: "stop TERM", at: review, code: "-15"},
		"lines: both signals, 5 ms":       {lineBased: true, act: "stop TERM 0.005 HUP", at: review},
		"lines: Ctrl-D at Replace":        {lineBased: true, act: "eof", at: review, code: "130"},
		"lines: Ctrl-D at first question": {lineBased: true, act: "eof", at: "Product", code: "130"},
		"dumb: Ctrl-D at the last menu":   {lineBased: true, act: "eof", at: next, code: "130", written: true},
		"lines: Ctrl-D at the last menu":  {lineBased: true, act: "eof", at: next, code: "130", written: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			trial, prompt := filepath.Join(dir, "t", "trial.toml"), filepath.Join(dir, "t", "task-prompt.md")
			os.Mkdir(filepath.Dir(trial), 0o755)
			os.WriteFile(trial, []byte("mine"), 0o644)
			os.WriteFile(prompt, []byte("mine"), 0o644)
			steps := full
			if c.lineBased {
				steps = lines
			}
			steps = append(append([][2]string{}, steps...), [2]string{review, "\r"}, [2]string{next, ""})
			for i, s := range steps {
				if s[0] == c.at {
					steps = append(steps[:i:i], [2]string{c.at, c.act})
					break
				}
			}
			if c.at == "Product" || c.at == "New AJX trial" {
				steps = [][2]string{{c.at, c.act}}
			}
			// Ctrl-E at the task opens an editor; a Ctrl-C there is not for ajx.
			editor := filepath.Join(dir, "editor")
			ends := "20"
			if c.editor == "opens" { // the form still reads for half a second and keeps the Ctrl-C
				ends = "1"
				steps = slices.Concat(steps[:1], [][2]string{{"What should the user", "\x05"}, {"", "\x03\x03"},
					{"What should the user", "\t"}, {"", "\t"}}, steps[3:])
			} else if c.editor == "is open" { // "stop INT": a busy machine reads the signal of the Ctrl-C only after the editor ended
				steps = slices.Concat(steps[:1], [][2]string{{"What should the user", "\x05"}, {"in the editor", "\x03"},
					{"What should the user", "stop INT"}, {"", "\t"}, {"", "\t"}}, steps[3:])
			}
			for i, s := range steps {
				if s[0] == "Command to run" && c.pasted != "" && c.lineBased {
					steps = append(steps[:i:i], [2]string{s[0], c.pasted}, [2]string{c.at, c.act})
					break
				} else if s[0] == "Command to run" && c.pasted != "" {
					steps = slices.Concat(steps[:i], [][2]string{{s[0], c.pasted}, {"¤", "\r"}}, steps[i+1:])
					break
				} else if s[0] == "Command to run" && c.manyLines {
					steps[i][1] = "\r"
				}
			}
			os.WriteFile(editor, []byte("#!/bin/sh\ntrap 'exit 0' INT\necho in the editor\nsleep "+ends+" & wait\n"), 0o755)
			plan, _ := json.Marshal(steps)
			first := "test -s a_1.csv"
			if c.manyLines {
				first = "true\t\n" + first
			}
			cmd := exec.Command(py, "-I", "-c", atQuestions, string(plan), bin, "init", "t", "--wizard", "--force", "--product", "p",
				"--harness", "kiro-cli", "--reporter", "kiro-cli", "--task", "T",
				"--check", first, "--check", "file:b.csv", "--check-name", "first one", "--check-name", "second one")
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + dir, "PATH=" + testenv.SystemPath(), "TMPDIR=" + dir, "TERM=xterm-256color", "LANG=C.UTF-8", "EDITOR=" + editor}
			if strings.HasPrefix(name, "dumb") {
				cmd.Env = append(cmd.Env, "TERM=dumb") // the last one counts
			} else if c.lineBased {
				cmd.Env = append(cmd.Env, "ACCESSIBLE=1")
			}
			timer := time.AfterFunc(2*time.Minute, func() { cmd.Process.Kill() })
			defer timer.Stop()
			raw, err := cmd.CombinedOutput()
			out := string(raw)
			if err != nil || strings.Contains(out, "NOT SEEN") {
				t.Fatalf("%v\n%s", err, out)
			}
			if c.code != "" && !strings.Contains(out, "ended with "+c.code+"\n") || strings.Contains(out, "ended with 0") || strings.Contains(out, "ended with None") {
				t.Errorf("want exit %s\n%s", c.code, out)
			}
			if c.at == review || c.at == next {
				first := "test -s a_1.csv (first one)"
				if c.pasted != "" {
					first = "grep⇥x¤ (first one) (⇥ is a tab)"
				}
				for _, want := range []string{first, "file_exists: b.csv (second one)", "The others stay as they are."} {
					if !strings.Contains(out, want) {
						t.Errorf("the review does not show %q\n%s", want, out)
					}
				}
			}
			a, _ := os.ReadFile(trial)
			b, _ := os.ReadFile(prompt)
			if !c.written {
				if string(a) != "mine" || string(b) != "mine" {
					t.Errorf("the person's files were replaced\n%s", out)
				}
				return
			}
			if c.manyLines != strings.Contains(string(a), `run = "true\t\ntest -s a_1.csv"`) {
				t.Errorf("the first check changed\n%s", a)
			}
			if c.pasted != "" && !strings.Contains(string(a), `run = "test -s a_1.csv\ngrep\tx¤"`) {
				t.Errorf("the pasted check changed\n%s", a)
			}
			if n := len(regexp.MustCompile(`(?m)^\[\[verify\]\]`).FindAll(a, -1)); n != 2 || !strings.Contains(string(a), `"second one"`) {
				t.Errorf("%d checks in trial.toml, want 2 with their names\n%s", n, a)
			}
		})
	}
}
