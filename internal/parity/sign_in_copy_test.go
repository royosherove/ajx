package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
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
		{name: "keep the workspace and clean up with an archive named", shell: `"$@" --stages prepare,execute --keep-workspace >/dev/null 2>&1
"$@" --stages verify,teardown,release,archive >/dev/null 2>&1`},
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

// TestParityRenewedSignInIsSaid: a stand-in codex renews the sign-in in the
// copy it was given. The person's own file never changes, doctor says before the
// run that it is likely, and the command that saw it says so at its end, whoever
// was given the copy: worker, second attempt, reporter, or an ajx that was
// killed. Sign-in, date and agent are made up.
func TestParityRenewedSignInIsSaid(t *testing.T) {
	day := func(n int) string { return time.Now().AddDate(0, 0, -n).UTC().Format(time.RFC3339Nano) }
	for _, c := range []struct {
		name, own string
		renew     string // the prompt's words of the call that renews: "" for none
		config    string
		doctor    int
		said      bool
	}{
		{name: "fresh and nobody renews", own: day(1), config: "clean"},
		{name: "old and the worker renews", own: day(20), renew: "TASK", config: "clean", doctor: 4, said: true},
		{name: "fresh and the worker renews all the same", own: day(1), renew: "TASK", config: "clean", said: true},
		{name: "old and only the reporter renews", own: day(20), renew: "Analyze only", config: "clean", doctor: 4, said: true},
		{name: "no date and nobody renews", config: "clean", doctor: 4},
		{name: "own settings and the reporter still gets a copy", own: day(20), renew: "Analyze only", config: "user", doctor: 4, said: true},
	} {
		texts := map[string]string{}
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				own := `{"tokens":{"x":"MADE-UP"}}`
				if c.own != "" {
					own = `{"tokens":{"x":"MADE-UP"},"last_refresh":"` + c.own + `"}`
				}
				for name, text := range map[string]string{
					"home/.codex/auth.json": own,
					"task-prompt.md":        "TASK\n",
					"bin/codex": `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.170.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in using ChatGPT"; exit 0; }
stage=; response=
for a in "$@"; do
  [ "$prev" = --output-last-message ] && { response=$a; stage=$(basename "$a" .response.txt); }
  prev=$a
done
asked=$(cat)
case "$asked" in *"` + util.OrStr(c.renew, "nobody asks this") + `"*)
  echo '{"tokens":{"x":"MADE-UP-TOO"},"last_refresh":"` + day(0) + `"}' > "$CODEX_HOME/new"
  mv "$CODEX_HOME/new" "$CODEX_HOME/auth.json"; esac
echo '{"type":"thread.started","thread_id":"th-1"}'
` + codexAnswers + `echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`,
					"trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("ws") + `"
repetitions = 2
[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "codex"
[[verify]]
run = "true"
[[cells]]
id = "c"
harness = "codex"
config = "` + c.config + `"
`} {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				ajx := func(args ...string) (int, string, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(argv[1:], args...)...)
					cmd.Dir = dir
					for _, line := range env() {
						if !strings.HasPrefix(line, "PATH=") && !strings.HasPrefix(line, "HOME=") {
							cmd.Env = append(cmd.Env, line)
						}
					}
					cmd.Env = append(cmd.Env, "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"))
					var out, errText strings.Builder
					cmd.Stdout, cmd.Stderr = &out, &errText
					_ = cmd.Run()
					return cmd.ProcessState.ExitCode(), out.String(), errText.String()
				}
				code, out, _ := ajx("doctor", at("trial.toml"))
				if code != c.doctor || strings.Contains(out, "\nREADY") != (c.doctor == 0) {
					t.Errorf("doctor: exit %d, want %d\n%s", code, c.doctor, out)
				}
				all := out
				_, out, errText := ajx("run", at("trial.toml"))
				all += out + errText
				if n := strings.Count(errText, "SIGN-IN: Codex renewed your sign-in"); (n == 1) != c.said || n > 1 {
					t.Errorf("run said it %d times at its end, want %v\n%s", n, c.said, errText)
				}
				if c.said && !strings.Contains(errText, "run `codex login`") {
					t.Errorf("no cure: %s", errText)
				}
				if c.name == "old and the worker renews" { // the sign-in is used up as soon as the worker is done
					if err := os.RemoveAll(at("ajx-reports")); err != nil {
						t.Fatal(err)
					}
					_, _, part := ajx("run", at("trial.toml"), "--stages", "prepare,execute")
					if !strings.Contains(part, "SIGN-IN: Codex renewed your sign-in") {
						t.Errorf("a run by stages did not say it: %s", part)
					}
					_, _, _ = ajx("run", at("trial.toml"))
				}
				texts[which] = strings.ReplaceAll(errText, dir, "DIR")
				if c.renew == "Analyze only" { // the pages again: a reporter call of its own
					_, out, errText = ajx("report", at("trial.toml"), "--new-synthesis")
					all += out + errText
					if !strings.Contains(errText, "SIGN-IN: Codex renewed your sign-in") {
						t.Errorf("report did not say it: %s", errText)
					}
				}
				if strings.Contains(all, "MADE-UP") || c.own != "" && strings.Contains(all, c.own) {
					t.Error("a value of the sign-in file was printed")
				}
				if got, _ := os.ReadFile(at("home/.codex/auth.json")); string(got) != own {
					t.Error("the person's own file changed")
				}
				_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() || strings.HasPrefix(path, at("home")) || strings.HasPrefix(path, at("bin")) {
						return nil
					}
					if text, _ := os.ReadFile(path); filepath.Base(path) == "auth.json" || strings.Contains(string(text), "MADE-UP") {
						t.Errorf("%s holds the sign-in", path)
					}
					return nil
				})
			})
		}
		if texts["py"] != texts["go"] {
			t.Errorf("%s: other words\npy: %s\ngo: %s", c.name, texts["py"], texts["go"])
		}
	}
}

// TestParityOneCodexAccount: with two Codex accounts on the machine, worker,
// narration, reporter and doctor take the same one: the one the trial names,
// else the person's CODEX_HOME, else ~/.codex. doctor names its file.
func TestParityOneCodexAccount(t *testing.T) {
	const mine = "[adapters.mine]\nexecute = [\"codex\", \"exec\", \"{prompt}\"]\nversion = [\"codex\", \"--version\"]\n"
	for _, c := range []struct{ name, own, trialEnv, auth, want string }{
		{name: "an adapter that wraps codex", auth: "codex_home = \"~/work\"\n" + mine, want: "home/work"},
		{name: "nothing named", want: "home/.codex"},
		{name: "the person's CODEX_HOME", own: "work", want: "home/work"},
		{name: "codex_home with a tilde", auth: `codex_home = "~/work"`, want: "home/work"},
		{name: "codex_home before CODEX_HOME", own: "work", auth: `codex_home = "~/.codex"`, want: "home/.codex"},
		{name: "a variable", auth: `codex_home = "${HOME}/work"`, want: "home/work"},
		{name: "env of the trial", trialEnv: "work", want: "home/work"},
		{name: "a variable of the caller that is not set", trialEnv: "${CODEX_HOME}"}, // the account of another shell: none is taken in its place
		{name: "a variable of the caller", own: "work", trialEnv: "${CODEX_HOME}", want: "home/work"},
		{name: "an empty CODEX_HOME", own: "work", trialEnv: "none", want: "home/.codex"},
		{name: "unset by the auth profile", own: "work", auth: `unset = ["CODEX_HOME"]`, want: "home/.codex"},
		{name: "no folder", auth: `codex_home = "~other/work"`},
	} {
		for _, config := range []string{"clean", "user"} {
			outs := map[string]string{}
			for _, which := range []string{"py", "go"} {
				t.Run(strings.Join([]string{which, config, c.name}, " "), func(t *testing.T) {
					dir := realpath(t.TempDir())
					at := func(name string) string { return filepath.Join(dir, name) }
					trialEnv := ""
					if c.trialEnv != "" {
						value := map[string]string{"none": "", "${CODEX_HOME}": "${CODEX_HOME}", "work": at("home/work")}[c.trialEnv]
						trialEnv = "[env]\nCODEX_HOME = \"" + value + "\"\n"
					}
					now := time.Now().UTC().Format(time.RFC3339)
					for name, text := range map[string]string{
						"home/.codex/auth.json": `{"who":"home/.codex","last_refresh":"` + now + `"}`,
						"home/work/auth.json":   `{"who":"home/work","last_refresh":"` + now + `"}`,
						"task-prompt.md":        "x\n",
						"bin/codex": `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.170.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in using ChatGPT"; exit 0; }
cat > /dev/null
echo "$(sed 's/^{"who":"\([^"]*\)".*/\1/' "${CODEX_HOME:-$HOME/.codex}/auth.json")" >> "` + at("who") + `"
echo '{"type":"thread.started","thread_id":"th-1"}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`,
						"trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("ws") + `"
` + trialEnv + `[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "codex"
auth = "a"
[auth.a]
type = "codex-chatgpt"
` + c.auth + `
[[verify]]
run = "true"
[[cells]]
id = "c"
harness = "` + map[bool]string{true: "mine", false: "codex"}[strings.Contains(c.auth, "adapters")] + `"
config = "` + config + `"
auth = "a"
`} {
						if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					ajx := func(command string) (int, string) {
						argv := []string{goBin}
						if which == "py" {
							argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
						}
						cmd := exec.Command(argv[0], append(argv[1:], command, at("trial.toml"))...)
						cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"))
						if c.own != "" {
							cmd.Env = append(cmd.Env, "CODEX_HOME="+at("home/"+c.own))
						}
						out, _ := cmd.CombinedOutput()
						return cmd.ProcessState.ExitCode(), string(out)
					}
					code, out := ajx("doctor")
					if c.want == "" && c.trialEnv != "" {
						_, ran := ajx("run")
						const line = "auth a has no value for CODEX_HOME, so its calls could use another account"
						if _, err := os.Stat(at("who")); code != 1 || err == nil || !strings.Contains(out, line) || !strings.Contains(ran, line) {
							t.Errorf("doctor: exit %d, calls: %v\n%s\n%s", code, err == nil, out, ran)
						}
						return
					}
					if c.want == "" {
						if code != 2 || !strings.Contains(out, `codex_home "~other/work" names no folder`) {
							t.Errorf("doctor: exit %d %s", code, out)
						}
						return
					}
					if line := "Codex sign-in of reporter, c: " + at(c.want+"/auth.json"); code != 0 || !strings.Contains(out, line) {
						t.Errorf("doctor: exit %d, want %q in\n%s", code, line, out)
					}
					_, out = ajx("run")
					who, _ := os.ReadFile(at("who"))
					if lines := strings.Fields(string(who)); len(lines) < 2 || strings.Trim(strings.ReplaceAll(string(who), c.want+"\n", ""), "\n") != "" {
						t.Errorf("calls used %q, want only %s\n%s", lines, c.want, out)
					}
					outs[which] = string(who)
				})
			}
			if outs["py"] != outs["go"] {
				t.Errorf("%s: py %q go %q", c.name, outs["py"], outs["go"])
			}
		}
	}
}
