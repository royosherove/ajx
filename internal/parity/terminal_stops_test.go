package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// inTerminal types a line into a shell in a real terminal, waits until `ready`
// exists, sends the keys (or closes the terminal), and prints what `echo` said.
const inTerminal = `
import os, pty, select, signal, sys, time
line, ready, keys, done, said, *shell = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    for each in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):  # a CI runner can hand them on ignored, and a shell does so too
        signal.signal(each, signal.SIG_DFL)
    os.execvp(shell[0], shell)
seen = b""
def read(until, limit):
    global seen
    end = time.time() + limit
    while not until() and time.time() < end:
        if select.select([fd], [], [], 0.05)[0]:
            try:
                seen += os.read(fd, 65536)
            except OSError:
                break
os.write(fd, line.encode() + b"\n")
read(lambda: os.path.exists(ready), 60)
read(lambda: False, 0.5)
if keys == "close":
    os.close(fd)
    end = time.time() + 60
    while not os.path.exists(done) and time.time() < end:
        time.sleep(0.05)
else:
    os.write(fd, b"\x03")
    read(lambda: said.encode() in seen, 60)
    read(lambda: False, 1.5)
    os.write(fd, b"echo code=$?.\n")
    read(lambda: b"code=1" in seen or b"code=0" in seen, 30)
    os.write(fd, b"exit\n")
    read(lambda: False, 0.5)
    os.close(fd)
os.waitpid(pid, 0)
sys.stdout.write(seen.decode(errors="replace"))
`

// After a Ctrl-C and the clean-up a shell must do what it does after any other
// program that Ctrl-C ends: not go on with the next trial. (The bash 3.2 of
// macOS ends a loop, and goes on after a ";" whatever the program does. So
// each shell is asked with sleep first.) And nohup must keep its promise when
// the terminal closes.
func TestParityStopsAtATerminal(t *testing.T) {
	shells := map[string][]string{"bash": {"bash", "--norc", "--noprofile", "-i"}, "zsh": {"zsh", "-f", "-i"}}
	if _, err := exec.LookPath("zsh"); err != nil {
		delete(shells, "zsh")
	}
	type answer struct {
		next bool   // it went on with what follows
		code string // "code=130."
	}
	terminal := func(t *testing.T, dir, shell, line, ready, keys, done, said string) string {
		cmd := exec.Command(python, append([]string{"-I", "-c", inTerminal, line, filepath.Join(dir, ready), keys, filepath.Join(dir, done), said}, shells[shell]...)...)
		cmd.Dir, cmd.Env = dir, append(env(), "TERM=dumb")
		timer := time.AfterFunc(3*time.Minute, func() { cmd.Process.Kill() })
		defer timer.Stop()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	there := func(dir, name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	code := func(out string) string { return regexp.MustCompile(`code=[0-9]+\.`).FindString(out) }
	plain := map[string]answer{}
	for shell := range shells {
		for name, line := range map[string]string{"single": "touch one; sleep 60", "loop": "for t in one two; do touch $t; sleep 5; done",
			"semicolon": "touch one; sleep 5; touch two"} {
			dir := realpath(t.TempDir())
			out := terminal(t, dir, shell, line, "one", "ctrl-c", "", "^C")
			plain[shell+name] = answer{there(dir, "two"), code(out)}
		}
		t.Logf("%s: after a sleep that Ctrl-C ended: single %v, loop %v, semicolon %v", shell, plain[shell+"single"], plain[shell+"loop"], plain[shell+"semicolon"])
		if plain[shell+"loop"].next {
			t.Fatalf("%s goes on with a loop after Ctrl-C: this test proves nothing", shell)
		}
		plain[shell+"ci"] = plain[shell+"loop"]
	}
	for _, which := range []string{"py", "go"} {
		cli := goBin
		if which == "py" {
			cli = python + " -I " + filepath.Join(root, "skills", "ajx", "bin", "ajx")
		}
		type form struct{ name, line, keys string }
		forms := []form{
			{"single", cli + " run one/trial.toml --no-synthesis", "ctrl-c"},
			{"loop", "for t in one two; do " + cli + " run $t/trial.toml --no-synthesis; done", "ctrl-c"},
			{"semicolon", cli + " run one/trial.toml --no-synthesis; " + cli + " run two/trial.toml --no-synthesis", "ctrl-c"},
			{"nohup", "nohup " + cli + " run one/trial.toml --no-synthesis > log 2>&1 &", "close"},
			{"closed", cli + " run one/trial.toml --no-synthesis", "close"},
		}
		if which == "go" {
			forms = append(forms, form{"ci", "for t in one two; do " + cli + " ci $t/trial.toml --no-synthesis; done", "ctrl-c"})
		}
		for _, f := range forms {
			for shell := range shells {
				if shell != "bash" && f.keys == "close" {
					continue
				}
				t.Run(which+" "+shell+" "+f.name, func(t *testing.T) {
					dir := realpath(t.TempDir())
					for _, name := range []string{"one", "two"} {
						os.MkdirAll(filepath.Join(dir, name), 0o755)
						os.WriteFile(filepath.Join(dir, name, "task-prompt.md"), []byte("x\n"), 0o644)
						os.WriteFile(filepath.Join(dir, name, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(realpath(t.TempDir()), "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.slow]
execute = ["/bin/sh", "-c", "touch `+filepath.Join(dir, name+"-began")+`; sleep 6; touch `+filepath.Join(dir, name+"-worked")+`"]
[[verify]]
run = "true"
[[teardown]]
run = "touch `+filepath.Join(dir, name+"-cleaned")+`"
[[cells]]
id = "s"
harness = "slow"
`), 0o644)
					}
					out := terminal(t, dir, shell, f.line, "one-began", f.keys, "one-cleaned", "interrupted. Captured")
					if f.name == "nohup" { // it goes on to its end, and writes its log
						log := ""
						for i := 0; i < 600 && !strings.Contains(log, "markdown:"); i++ {
							time.Sleep(100 * time.Millisecond)
							data, _ := os.ReadFile(filepath.Join(dir, "log"))
							log = string(data)
						}
						if !strings.Contains(log, "markdown:") {
							t.Errorf("the log ends early\n%s", log)
						}
						time.Sleep(300 * time.Millisecond)
					}
					for i := 0; i < 600 && there(dir, "one/ajx-reports/p/t/.lock"); i++ { // it still writes behind a closed terminal
						time.Sleep(100 * time.Millisecond)
					}
					time.Sleep(200 * time.Millisecond)
					if !there(dir, "one-began") || !there(dir, "one-cleaned") {
						t.Fatalf("not begun or not cleaned\n%s", out)
					}
					if worked := there(dir, "one-worked"); worked != (f.name == "nohup") {
						t.Errorf("the worker came to its end: %v\n%s", worked, out)
					}
					got := answer{there(dir, "two-began") || there(dir, "two/ajx-reports"), code(out)}
					if want := plain[shell+f.name]; f.keys == "ctrl-c" && got.next != want.next {
						t.Errorf("the next trial started: %v, after a sleep: %v\n%s", got.next, want.next, out)
					} else if f.keys == "ctrl-c" && !want.next && got.code != want.code {
						t.Errorf("the shell sees %s, after a sleep %s\n%s", got.code, want.code, out)
					}
					if f.name == "single" && got.code != "code=130." {
						t.Errorf("the shell does not see 130\n%s", out)
					}
				})
			}
		}
	}
}
