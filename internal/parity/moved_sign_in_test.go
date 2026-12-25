package parity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestParityMovedSignIn: an agent moves, changes or copies the person's own
// Codex sign-in. When it is not as it was, nothing of that attempt goes into the
// reports and nothing is deleted, also when ajx was killed in that run and by
// whichever CLI runs next, until the person deletes the note. A copy, while the
// original is in its place, stays out of the reports. All of it is made up.
func TestParityMovedSignIn(t *testing.T) {
	const own = `{"OPENAI_API_KEY":null,"tokens":{"access_token":"MADE-UP","refresh_token":"MADE-UP"},"last_refresh":"2099-01-01T00:00:00Z"}`
	const renew = `sed 's/2099-0[0-9]/2099-03/' "$CODEX_HOME/auth.json" > "$CODEX_HOME/n"; mv "$CODEX_HOME/n" "$CODEX_HOME/auth.json"; `
	for _, c := range []struct {
		name, act string
		stage     string // of the call that does it: execute when ""
		kill      bool
		more      []string
		stays     bool   // the person's file is in its place all the time
		first     string // the stages of a run before that one
		then      string // what the person does after the run
		before    string // and before it
		unread    bool   // ajx cannot look into it, so the workspace stays where it is
		renewed   bool   // then makes the person's file a later one
		alike     bool   // ajx knows only its form: the same
		api       bool   // the reporter has a key of the API, so its calls get no copy
	}{
		{name: "into the workspace", act: `mv "$OWN" auth.json`},
		{name: "under another name", act: `mkdir -p a/b; mv "$OWN" a/b/notes.txt`},
		{name: "to another disk", act: `cp "$OWN" auth.json; rm "$OWN"`},
		{name: "its folder", act: `mv "$(dirname "$OWN")" dot`},
		{name: "a link back", act: `mv "$OWN" auth.json; ln -s "$PWD/auth.json" "$OWN"`},
		{name: "a closed folder", act: `mkdir shut; mv "$OWN" shut/x; chmod 0 shut/x shut`},
		{name: "a repository in the workspace", act: `git init -q r; mv "$OWN" r/auth.json; git -C r add .`},
		{name: "into the cache", act: `mkdir -p "$npm_config_cache"; mv "$OWN" "$npm_config_cache/x"`},
		{name: "over the copy", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`},
		{name: "a copy and junk in its place", act: `cp "$OWN" b; echo '{"OPENAI_API_KEY":"x"}' > "$OWN"`},
		{name: "a closed home", act: `cp "$OWN" b; rm "$OWN"; chmod 0 "$(dirname "$OWN")"`},
		{name: "its folder and a new one in its place", act: `mv "$(dirname "$OWN")" dot; mkdir "$(dirname "$OWN")"`},
		{name: "its folder by a report call", act: `mv "$(dirname "$OWN")" "$CODEX_HOME/dot"; mkdir "$(dirname "$OWN")"`, stage: "extract"},
		{name: "a copy", act: `cp "$OWN" auth.json; cp "$CODEX_HOME/auth.json" b`, stays: true},
		{name: "a copy in a closed folder", act: `mkdir shut; cp "$OWN" shut/x; chmod 0 shut/x shut`, stays: true},
		{name: "a copy in a workspace that is closed", act: `cp "$OWN" x; echo hi > out.txt; chmod 0 x .`, stays: true},
		{name: "a closed copy", act: `cp "$OWN" x; chmod 0 x`, stays: true},
		{name: "a closed copy with two names", act: `cp "$OWN" x; ln x y; chmod 0 x`, stays: true, unread: true},
		{name: "a renewed copy in a kept workspace", act: renew + `mkdir b; cp "$CODEX_HOME/auth.json" b/`, more: []string{"--keep-workspace"}, stays: true},
		{name: "a renewed copy by stages", act: renew + `cp "$CODEX_HOME/auth.json" b`, more: []string{"--stages", "prepare,execute"}, stays: true},
		{name: "a copy that was renewed again", act: renew + `cp "$CODEX_HOME/auth.json" b; ` + strings.ReplaceAll(renew, "2099-03", "2099-04"), stays: true, alike: true},
		{name: "killed after a copy in a report call", act: `cp "$OWN" a.json`, stage: "extract", kill: true, stays: true},
		{name: "a second name", act: `ln "$OWN" x`, stays: true},
		{name: "by a report call", act: `mv "$OWN" auth.json`, stage: "extract"},
		{name: "by a report call over its copy", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`, stage: "extract"},
		{name: "killed in a report call whose note went", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"; rm -f *.json`, stage: "extract", kill: true},
		{name: "killed after it went over another name and a new sign-in", act: `mv "$OWN" "$CODEX_HOME/b.json"; rm "$CODEX_HOME/auth.json"`, kill: true,
			then: `echo '{"auth_mode":"chatgpt","tokens":{"refresh_token":"NEW"},"last_refresh":"2099-01-02T00:00:00Z"}' > "$OWN"`},
		{name: "keep the workspace", act: `mv "$OWN" auth.json`, more: []string{"--keep-workspace"}},
		{name: "keep the workspace by stages", act: `mv "$OWN" auth.json`, more: []string{"--stages", "prepare,execute", "--keep-workspace"}},
		{name: "by stages", act: `mv "$OWN" auth.json`, more: []string{"--stages", "prepare,execute"}},
		{name: "killed after it went over the copy", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`, kill: true},
		{name: "killed after it went into the workspace", act: `mv "$OWN" n.txt`, kill: true},
		{name: "killed after its folder went", act: `mv "$(dirname "$OWN")" "$CODEX_HOME/dot"`, kill: true},
		{name: "killed after junk came in its place", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"; echo '{"OPENAI_API_KEY":"x"}' > "$OWN"`, kill: true},
		{name: "killed after a link back", act: `mv "$OWN" auth.json; ln -s "$PWD/auth.json" "$OWN"`, kill: true},
		{name: "killed in a report call", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`, stage: "extract", kill: true},
		{name: "its folder over the copy after a run of prepare alone", act: `rm -rf "$CODEX_HOME"; mv "$(dirname "$OWN")" "$CODEX_HOME"`, first: "prepare"},
		{name: "killed after its folder went over the copy", act: `rm -rf "$CODEX_HOME"; mv "$(dirname "$OWN")" "$CODEX_HOME"`, kill: true},
		{name: "killed after it went over the copy and a new sign-in", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`, kill: true,
			then: `echo '{"auth_mode":"chatgpt","tokens":{"refresh_token":"NEW"},"last_refresh":"2099-01-02T00:00:00Z"}' > "$OWN"`},
		{name: "its folder with a link back", act: `mv "$(dirname "$OWN")" dot; ln -s "$PWD/dot" "$(dirname "$OWN")"`},
		{name: "killed after its folder went and a link came", act: `mv "$(dirname "$OWN")" dot; ln -s "$PWD/dot" "$(dirname "$OWN")"`, kill: true},
		{name: "into the objects of git", act: `git init -q "$CODEX_HOME"; mv "$OWN" "$CODEX_HOME/.git/objects/a.json"; rm "$CODEX_HOME/auth.json"`},
		{name: "by a report call without a copy", act: `mv "$OWN" a.json`, stage: "extract", api: true},
		{name: "killed in a report call without a copy", act: `mv "$OWN" a.json`, stage: "extract", api: true, kill: true},
		{name: "its folder by copy and remove", act: `cp -r "$(dirname "$OWN")" "$CODEX_HOME/dot"; rm -r "$(dirname "$OWN")"`},
		{name: "changed in a later step", act: `mv "$OWN" a.json; echo '{"note": "signed out"}' > "$OWN"`, first: "prepare,execute", stage: "narrate"},
		{name: "a copy in a report call", act: `cp "$OWN" a.json`, stage: "extract", stays: true},
		{name: "away for a while", act: `mv "$(dirname "$OWN")" b; mv b "$(dirname "$OWN")"`, stays: true},
		{name: "killed and nothing moved", act: `:`, kill: true, stays: true},
		{name: "killed after it went into the workspace and a new sign-in", act: `mv "$OWN" x.json`, kill: true, stays: true, renewed: true, alike: true,
			then: `echo '{"auth_mode":"chatgpt","tokens":{"refresh_token":"NEW"},"last_refresh":"2099-02-02T00:00:00Z"}' > "$OWN"`},
		{name: "killed and the person's own Codex renewed it", act: `:`, kill: true, stays: true, renewed: true,
			then: `sed 's/2099-01/2099-02/' "$OWN" > "$OWN.n"; cat "$OWN.n" > "$OWN"; rm "$OWN.n"`},
		{name: "killed in a report call and the person's own Codex renewed it", act: `:`, stage: "extract", kill: true, stays: true, renewed: true,
			then: `sed 's/2099-01/2099-02/' "$OWN" > "$OWN.n"; cat "$OWN.n" > "$OWN"; rm "$OWN.n"`},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				stage := c.stage
				if stage == "" {
					stage = "execute"
				}
				reporter, api := "", ""
				if c.api {
					reporter, api = "auth = \"k\"", "[auth.k]\ntype = \"openai-api\"\n"
				}
				kill := ""
				if c.kill {
					kill = `kill -9 "$(cat ` + at(".pid") + `)"; exit 1`
				}
				for name, text := range map[string]string{
					"home/.codex/auth.json": own, "home/.codex/config.toml": "mine", "repo/t/task-prompt.md": "x\n", "ws/.keep": "",
					"bin/codex": `#!/bin/bash
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
stage=execute; response=
for a in "$@"; do
  [ "$prev" = --output-last-message ] && { response=$a; stage=$(basename "$a" .response.txt); }
  [ "$a" = resume ] && stage=narrate
  prev=$a
done
cat > /dev/null
OWN='` + at("home/.codex/auth.json") + `'
if [ $stage = ` + stage + ` ] && [ ! -e '` + at("acted") + `' ]; then
  touch '` + at("acted") + `'
  ` + c.act + `
  ` + kill + `
fi
echo '{"type":"thread.started","thread_id":"th-1"}'
` + codexAnswers + `echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`,
					"repo/t/trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("ws") + `"
[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "codex"
` + reporter + `
[[verify]]
run = "true"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
` + api} {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				git := func(args ...string) string {
					cmd := exec.Command("git", append([]string{"-C", at("repo")}, args...)...)
					cmd.Env = append(env(), "HOME="+at("home"))
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				git("init", "-q")
				ajx := func(which string, more ...string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command("/bin/sh", append(append([]string{"-c", `echo $$ > "` + at(".pid") + `"; exec "$@"`, "x"}, argv...),
						append([]string{"run", at("repo/t/trial.toml")}, more...)...)...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "OPENAI_API_KEY=placeholder")
					cmd.WaitDelay = 5 * time.Second
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				note := at("repo/t/ajx-reports/p/t/runs/c-r1/SIGN-IN-MOVED.txt")
				look := func(when, out string, code int, ended bool) {
					t.Helper()
					_ = os.Chmod(at("home/.codex"), 0o755)
					_ = exec.Command("chmod", "-R", "u+rwX", at("ws"), at("repo")).Run()
					signIns, mine := 0, 0
					_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
						if err != nil || !d.Type().IsRegular() || strings.HasPrefix(path, at("bin")) {
							return nil
						}
						data, _ := os.ReadFile(path)
						sum := sha256.Sum256([]byte(own))
						if strings.Contains(string(data), hex.EncodeToString(sum[:])) {
							t.Errorf("%s: %s holds what the sign-in is known by", when, path)
						}
						if strings.Contains(string(data), "MADE-UP") {
							signIns++
							if ended && strings.HasPrefix(path, at("repo")) {
								t.Errorf("%s: %s holds the sign-in\n%s", when, path, out)
							}
						}
						if string(data) == "mine" {
							mine++
						}
						return nil
					})
					if signIns == 0 || mine == 0 {
						t.Errorf("%s: the sign-in is there %d times, the person's settings %d times\n%s", when, signIns, mine, out)
					}
					if !ended {
						return
					}
					data, err := os.ReadFile(at("home/.codex/auth.json"))
					if there := err == nil && (string(data) == own || c.renewed && strings.Contains(string(data), "2099-02")); c.stays && !there {
						t.Errorf("%s: the person's file in its place: %v", when, there)
					}
					if c.alike || c.unread && when == "the run" {
						if _, err := os.Lstat(at("repo/t/ajx-reports/p/t/runs/c-r1/workspace")); err == nil || code != 0 && !c.kill || !strings.Contains(out, "could not rule out that a Codex sign-in is in it") || c.unread && !strings.Contains(out, "To keep it after all: `chmod -R u+rwX "+at("ws")) {
							t.Errorf("%s: exit %d, stored %v\n%s", when, code, err == nil, out)
						}
					} else if c.stays {
						if _, err := os.Lstat(note); err == nil || signIns != 1 {
							t.Errorf("%s: held %v, %d sign-ins\n%s", when, err == nil, signIns, out)
						}
					} else if _, err := os.Lstat(note); err != nil || code != 1 || !strings.Contains(out, "\nSIGN-IN: Your Codex sign-in was moved or changed") || !strings.Contains(out, note) {
						t.Errorf("%s: exit %d, note %v\n%s", when, code, err, out)
					}
					git("add", ".")
					for _, name := range strings.Fields(git("ls-files")) {
						if data, _ := os.ReadFile(at("repo/" + name)); strings.Contains(string(data), "MADE-UP") {
							t.Errorf("%s: in git: %s", when, name)
						}
					}
				}
				person := func(act string) {
					cmd := exec.Command("/bin/bash", "-c", act)
					cmd.Env = append(env(), "OWN="+at("home/.codex/auth.json"))
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatal(err, string(out))
					}
				}
				if c.before != "" {
					person(c.before)
				}
				if c.first != "" {
					if code, out := ajx(which, "--stages", c.first); code != 0 {
						t.Fatalf("the run before: exit %d\n%s", code, out)
					}
				}
				code, out := ajx(which, c.more...)
				look("the run", out, code, !c.kill && c.more == nil)
				if strings.Contains(strings.Join(c.more, " "), "--keep-workspace") && !c.stays {
					for _, again := range [][]string{nil, {"--stages", "verify"}, {"--stages", "render"}, {"--keep-workspace"}, {"--stages", "archive,render"}} {
						if again != nil {
							if again[len(again)-1] != "render" { // the note went and the sign-in is not back
								_ = os.Remove(note)
							}
							code, out = ajx(which, again...)
						}
						state, _ := os.ReadFile(at("repo/t/ajx-reports/p/t/runs/c-r1/state.json"))
						if code == 0 || !strings.Contains(string(state), `"workspace_kept": true`) { // 2: verify is refused after the cleanup
							t.Errorf("a kept attempt without its sign-in, %v: exit %d\n%s", again, code, out)
						}
					}
				}
				if c.kill { // the stand-in goes on without ajx: wait for its end
					time.Sleep(300 * time.Millisecond)
				}
				if c.then != "" {
					person(c.then)
				}
				next, kept := map[string]string{"py": "go", "go": "py"}[which], strings.Contains(strings.Join(c.more, " "), "--keep-workspace")
				for _, cli := range []string{next, which} {
					var more []string
					if c.unread || c.alike || kept && c.stays { // look opened it; a kept one is put away only when told
						more = []string{"--stages", "archive,render"}
					}
					code, out = ajx(cli, more...)
					look("the next run, by "+cli, out, code, true)
				}
				if !c.stays { // the person looks, puts it back and deletes the note
					person(`cd "` + dir + `"; f=$(grep -rl MADE-UP ws home | head -1); [ -L "$(dirname "$OWN")" ] && rm "$(dirname "$OWN")"
						mkdir -p "$(dirname "$OWN")"; cp "$f" "$OWN.x"; rm -f "$OWN"; mv "$OWN.x" "$OWN"; find ws -type f -exec grep -q MADE-UP {} \; -delete; rm "` + note + `"`)
					var more []string
					if kept { // it stays, and only an order puts it away
						if code, out := ajx(next); code != 0 || !strings.Contains(out, "stays as it is") {
							t.Errorf("a kept workspace after the person looked: exit %d\n%s", code, out)
						}
						more = []string{"--stages", "archive,render"}
					}
					_, out = ajx(next, more...)
					if data, _ := os.ReadFile(at("repo/t/ajx-reports/p/t/runs/c-r1/state.json")); !strings.Contains(string(data), `"archived"`) {
						t.Errorf("after the person looked: not archived\n%s", out)
					}
					if _, err := os.Lstat(note); err == nil {
						t.Errorf("held again\n%s", out)
					}
				}
				if data, err := os.ReadFile(at(".pid")); err == nil {
					if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); pid > 1 && syscall.Kill(pid, 0) == nil {
						t.Errorf("ajx %d still runs", pid)
					}
				}
			})
		}
	}
}

// TestParityLeftReporterProcess: what the agent of a report call leaves running, in
// a session of its own, ends with the call, or with the next run after a kill.
func TestParityLeftReporterProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("elsewhere ajx can miss a process in a session of its own")
	}
	for _, killed := range []bool{false, true} {
		for _, which := range []string{"py", "go"} {
			t.Run(fmt.Sprintf("%s killed %v", which, killed), func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				kill := ""
				if killed {
					kill = `kill -9 "$(cat ` + at(".pid") + `)"; exit 1`
				}
				for name, text := range map[string]string{
					"home/.codex/auth.json": `{"tokens":{"refresh_token":"MADE-UP"},"last_refresh":"2099-01-01T00:00:00Z"}`,
					"repo/t/task-prompt.md": "x\n", "ws/.keep": "",
					"bin/codex": `#!/bin/bash
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
stage=execute; response=
for a in "$@"; do
  [ "$prev" = --output-last-message ] && { response=$a; stage=$(basename "$a" .response.txt); }
  [ "$a" = resume ] && stage=narrate
  prev=$a
done
cat > /dev/null
if [ $stage = extract ] && [ ! -e '` + at("acted") + `' ]; then
  setsid bash -c 'echo $$ > "` + at("left") + `"; sleep 300' > /dev/null 2>&1 &
  while [ ! -s '` + at("left") + `' ]; do sleep 0.02; done
  touch '` + at("acted") + `'
  ` + kill + `
fi
answer() {
echo '{"type":"thread.started","thread_id":"th-1"}'
` + codexAnswers + `echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
}
[ $stage = execute ] && { answer; exit; }
(sleep 0.3; answer) & # as a wrapper that ends before its child: that answer counts too
`,
					"repo/t/trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("ws") + `"
[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "codex"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
`} {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				ajx := func(which string) string {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command("/bin/sh", append(append([]string{"-c", `echo $$ > "` + at(".pid") + `"; exec "$@"`, "x"}, argv...), "run", at("repo/t/trial.toml"), "--no-synthesis")...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"))
					cmd.WaitDelay = 5 * time.Second
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				out := ajx(which)
				data, err := os.ReadFile(at("left"))
				left, _ := strconv.Atoi(strings.TrimSpace(string(data)))
				if err != nil || left < 2 {
					t.Fatalf("the agent left nothing: %v\n%s", err, out)
				}
				defer func() { _ = syscall.Kill(left, syscall.SIGKILL) }()
				if killed {
					if syscall.Kill(left, 0) != nil {
						t.Fatal("it ended with ajx: this case shows nothing")
					}
					out += ajx(map[string]string{"py": "go", "go": "py"}[which])
				}
				if syscall.Kill(left, 0) == nil {
					t.Errorf("process %d still runs\n%s", left, out)
				}
				if raw, _ := os.ReadFile(at("repo/t/ajx-reports/p/t/runs/c-r1/extract.raw.jsonl")); !strings.Contains(string(raw), "turn.completed") {
					t.Errorf("the late answer was lost\n%s", out)
				}
				records, _ := filepath.Glob(at("repo/t/ajx-reports/p/t/runs/c-r1/*.process.json"))
				for _, record := range records {
					if filepath.Base(record) != "execute.process.json" {
						t.Errorf("left in the reports: %s", record)
					}
				}
			})
		}
	}
}
