package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestParitySignInCopyIsGone: the copy of a sign-in that ajx makes for the
// agent is gone when the run is over, teardown ran, and the exit code is that
// of any other run: also when the reader of the output went away, on a full
// disk, and with --keep-workspace. The sign-in and the agent are made up.
func TestParitySignInCopyIsGone(t *testing.T) {
	for _, c := range []struct {
		name, shell, slow string
		code              int
		more              []string
	}{
		{name: "head", shell: `"$@" 2>&1 | head -1 >/dev/null; exit ${PIPESTATUS[0]}`},
		{name: "closed", shell: `"$@" >&- 2>&-`},
		{name: "keep the workspace", shell: `"$@" >/dev/null 2>&1`, more: []string{"--keep-workspace"}},
		{name: "tee and Ctrl-C in the task", shell: `"$@" 2>&1 | tee log >/dev/null; exit ${PIPESTATUS[0]}`, slow: "execute", code: 130},
		{name: "tee and Ctrl-C in the teardown", shell: `"$@" 2>&1 | tee log >/dev/null; exit ${PIPESTATUS[0]}`, slow: "teardown", code: 130},
		// The hard end of `ajx ci` waits for nothing. (The Python CLI has no ci.)
		{name: "ci and its grace time", shell: `shift 4; exec "$1" ci "$3" --output res --skip-doctor --no-synthesis --timeout-grace 1 >/dev/null 2>&1`,
			slow: "ci", code: 130},
		// ajx can write no file any more, as on a full disk: it says so with exit 1.
		{name: "full disk", shell: `"$@" >/dev/null 2>&1`, slow: "disk", code: 1},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				if c.slow == "ci" && which == "py" {
					t.Skip("no ci in the Python CLI")
				}
				if c.slow == "disk" {
					if _, err := exec.LookPath("prlimit"); err != nil {
						t.Skip("no prlimit")
					}
				}
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				write := func(name, text string, mode os.FileMode) {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), mode); err != nil {
						t.Fatal(err)
					}
				}
				write("login/auth.json", `{"made-up": "no sign-in"}`, 0o600)
				write("task-prompt.md", "x\n", 0o644)
				write("bin/codex", `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in (fake)"; exit 0; }
cat > /dev/null
[ -e "$CODEX_HOME/auth.json" ] && touch "$HERE/had-sign-in"
echo '{"type":"thread.started","thread_id":"th-1"}'
[ "$SLOW" = execute ] && { touch "$HERE/started"; exec sleep 300; }
cat <<'ANSWER'
{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"{\"asks\": [], \"journey_errata\": [], \"strengths\": [], \"gates\": [], \"no_obstacles_observed\": true}"}}
ANSWER
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`, 0o755)
				check, last, agent := "true", "true", c.slow
				switch c.slow {
				case "ci": // the stop comes in the task, and the teardown outlasts the grace time
					agent, last = "execute", "sleep 300"
				case "teardown":
					last = "touch " + at("started") + "; sleep 300"
				case "disk":
					check = "prlimit --fsize=0 --pid $(cat " + at("pid") + ")"
				}
				write("trial.toml", `[trial]
id = "t"
product = "p"
workspace_root = "`+at("ws")+`"
[env]
SLOW = "`+agent+`"
HERE = "`+dir+`"
[task]
prompt_file = "task-prompt.md"
[auth.a]
type = "codex-chatgpt"
codex_home = "`+at("login")+`"
[[verify]]
run = "`+check+`"
[[teardown]]
run = "touch `+at("teardown-ran")+`; `+last+`"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
auth = "a"
`, 0o644)
				args := []string{"-c", c.shell, "x", "/bin/sh", "-c", `echo $$ > pid; exec "$@"`, "x"}
				if which == "py" {
					args = append(args, python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx"))
				} else {
					args = append(args, goBin)
				}
				cmd := exec.Command("/bin/bash", append(append(args, "run", at("trial.toml"), "--no-synthesis"), c.more...)...)
				cmd.Dir = dir
				for _, line := range env() {
					if !strings.HasPrefix(line, "PATH=") {
						cmd.Env = append(cmd.Env, line)
					} else {
						cmd.Env = append(cmd.Env, "PATH="+at("bin")+":"+strings.TrimPrefix(line, "PATH="))
					}
				}
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a terminal's Ctrl-C reaches the whole line
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if c.code == 130 {
					for i := 0; i < 1200; i++ {
						if _, err := os.Stat(at("started")); err == nil {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
				}
				if code := endsWithin(t, cmd, 60*time.Second, c.name); code != c.code {
					t.Errorf("exit %d, want %d", code, c.code)
				}
				if _, err := os.Stat(at("had-sign-in")); err != nil {
					t.Fatal("the agent never had the copy: this test proves nothing")
				}
				if _, err := os.Stat(at("teardown-ran")); err != nil && c.slow != "disk" { // no state can be written: no teardown
					t.Error("teardown did not run")
				}
				_ = filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
					if err == nil && filepath.Base(path) == "auth.json" && filepath.Dir(path) != at("login") {
						t.Errorf("the copy stayed: %s", path)
					}
					return nil
				})
			})
		}
	}
}
