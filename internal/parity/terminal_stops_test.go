package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// inTerminal types a line into bash in a real terminal, waits until `ready`
// exists, sends the keys (or closes the terminal), and prints what `echo` said.
const inTerminal = `
import os, pty, select, signal, sys, time
line, ready, keys, done = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    for each in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):  # a CI runner can hand them on ignored, and a shell does so too
        signal.signal(each, signal.SIG_DFL)
    os.execvp("bash", ["bash", "--norc", "--noprofile", "-i"])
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
    read(lambda: b"interrupted. Captured" in seen, 60)
    read(lambda: False, 1.5)
    os.write(fd, b"echo code=$?.\n")
    read(lambda: b"code=1" in seen or b"code=0" in seen, 30)
    os.write(fd, b"exit\n")
    read(lambda: False, 0.5)
    os.close(fd)
os.waitpid(pid, 0)
sys.stdout.write(seen.decode(errors="replace"))
`

// After a Ctrl-C and the clean-up a shell must not go on with the next trial,
// and nohup must keep its promise when the terminal closes.
func TestParityStopsAtATerminal(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		cli := goBin
		if which == "py" {
			cli = python + " -I " + filepath.Join(root, "skills", "ajx", "bin", "ajx")
		}
		type form struct{ name, line, keys string }
		forms := []form{
			{"loop", "for t in one two; do " + cli + " run $t/trial.toml --no-synthesis; done", "ctrl-c"},
			{"semicolon", cli + " run one/trial.toml --no-synthesis; " + cli + " run two/trial.toml --no-synthesis", "ctrl-c"},
			{"nohup", "nohup " + cli + " run one/trial.toml --no-synthesis > log 2>&1 &", "close"},
			{"closed", cli + " run one/trial.toml --no-synthesis", "close"},
		}
		if which == "go" {
			forms = append(forms, form{"ci", "for t in one two; do " + cli + " ci $t/trial.toml --no-synthesis; done", "ctrl-c"})
		}
		for _, f := range forms {
			t.Run(which+" "+f.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				for _, name := range []string{"one", "two"} {
					os.MkdirAll(filepath.Join(dir, name), 0o755)
					os.WriteFile(filepath.Join(dir, name, "task-prompt.md"), []byte("x\n"), 0o644)
					os.WriteFile(filepath.Join(dir, name, "trial.toml"), []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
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
				cmd := exec.Command(python, "-I", "-c", inTerminal, f.line, filepath.Join(dir, "one-began"), f.keys, filepath.Join(dir, "one-cleaned"))
				cmd.Dir, cmd.Env = dir, append(env(), "TERM=dumb")
				timer := time.AfterFunc(3*time.Minute, func() { cmd.Process.Kill() })
				out, err := cmd.CombinedOutput()
				timer.Stop()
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
				there := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
				if err != nil || !there("one-began") || !there("one-cleaned") {
					t.Fatalf("%v\n%s", err, out)
				}
				if there("two-began") || there("two/ajx-reports") {
					t.Errorf("the next trial started\n%s", out)
				}
				if worked := there("one-worked"); worked != (f.name == "nohup") {
					t.Errorf("the worker came to its end: %v\n%s", worked, out)
				}
				if f.keys == "ctrl-c" && !strings.Contains(string(out), "code=130.") {
					t.Errorf("the shell does not see 130\n%s", out)
				}
			})
		}
	}
}
