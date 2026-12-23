package parity

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestParityMovedSignIn: an agent moves or copies the person's own Codex
// sign-in into a folder that ajx archives, removes or gives it. Neither the
// file nor a copy is in the reports or in git afterwards, the only one is never
// deleted, also when ajx was killed in that run and by whichever CLI runs next,
// and the person is told where it is. Sign-in and agent are made up.
func TestParityMovedSignIn(t *testing.T) {
	const own = `{"OPENAI_API_KEY":null,"tokens":{"access_token":"MADE-UP","refresh_token":"MADE-UP"},"last_refresh":"2099-01-01T00:00:00Z"}`
	const aside = "kept-sign-in-"
	for _, c := range []struct {
		name, act string
		stage     string // of the call that does it: execute when ""
		kill      bool
		more      []string
		stays     bool   // the person's file is in its place all the time
		first     string // the stages of a run before that one
		then      string // what the person does after the run
		before    string // and before it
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
		{name: "a second name", act: `ln "$OWN" x`, stays: true},
		{name: "by a report call", act: `mv "$OWN" auth.json`, stage: "extract"},
		{name: "by a report call over its copy", act: `mv -f "$OWN" "$CODEX_HOME/auth.json"`, stage: "extract"},
		{name: "keep the workspace", act: `mv "$OWN" auth.json`, more: []string{"--keep-workspace"}},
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
		{name: "its folder with a link back by a report call", act: `mv "$(dirname "$OWN")" "$CODEX_HOME/dot"; ln -s "$CODEX_HOME/dot" "$(dirname "$OWN")"`, stage: "extract"},
		{name: "killed after its folder went and a link came", act: `mv "$(dirname "$OWN")" dot; ln -s "$PWD/dot" "$(dirname "$OWN")"`, kill: true},
		{name: "into the objects of git", act: `git init -q "$CODEX_HOME"; mv "$OWN" "$CODEX_HOME/.git/objects/a.json"; rm "$CODEX_HOME/auth.json"`},
		{name: "killed after it went into the objects of git", act: `git init -q .; mv "$OWN" .git/objects/a.json; rm "$CODEX_HOME/auth.json"`, kill: true},
		{name: "after a sign-in while it ran", before: `mv "$OWN" "$OWN.x"`, act: `mv "$OWN.x" "$OWN"; mv "$OWN" n.txt`},
		{name: "its folder after a sign-in while it ran", before: `mv "$OWN" "$OWN.x"`, act: `mv "$OWN.x" "$OWN"; mv "$(dirname "$OWN")" "$CODEX_HOME/dot"`},
		{name: "by a report call without a copy", act: `mv "$OWN" a.json`, stage: "extract", api: true},
		{name: "killed in a report call without a copy", act: `mv "$OWN" a.json`, stage: "extract", api: true, kill: true},
		{name: "its folder killed in a report call without a copy", act: `mv "$(dirname "$OWN")" dot`, stage: "extract", api: true, kill: true},
		{name: "its folder by copy and remove", act: `cp -r "$(dirname "$OWN")" "$CODEX_HOME/dot"; rm -r "$(dirname "$OWN")"`},
		{name: "its folder put back as a copy and moved by a later stage", first: "prepare",
			act: `cp -r "$(dirname "$OWN")" bak; rm -r "$(dirname "$OWN")"; mv bak "$(dirname "$OWN")"; mv "$(dirname "$OWN")" "$CODEX_HOME/dot"`},
		{name: "deep folders", act: `mkdir -p ` + strings.Repeat("d/", 1050), stays: true},
		{name: "killed and nothing moved", act: `:`, kill: true, stays: true},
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
					kill = `kill -9 "$(cat ` + at("pid") + `)"; exit 1`
				}
				for name, text := range map[string]string{
					"home/.codex/auth.json": own, "home/.codex/config.toml": "x = 1\n", "repo/t/task-prompt.md": "x\n", "ws/.keep": "",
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
					cmd := exec.Command("/bin/sh", append(append([]string{"-c", `echo $$ > "` + at("pid") + `"; exec "$@"`, "x"}, argv...),
						append([]string{"run", at("repo/t/trial.toml")}, more...)...)...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "OPENAI_API_KEY=placeholder")
					cmd.WaitDelay = 5 * time.Second
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				look := func(when, out string, settled bool) {
					t.Helper()
					_ = os.Chmod(at("home/.codex"), 0o755)
					var kept, elsewhere []string
					settings := 0
					_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
						if err == nil && d.Name() == "config.toml" {
							settings++
						}
						if err != nil || !d.Type().IsRegular() || strings.HasPrefix(path, at("home")) || strings.HasPrefix(path, at("bin")) {
							return nil
						}
						data, _ := os.ReadFile(path)
						sum := sha256.Sum256([]byte(own))
						if strings.Contains(string(data), hex.EncodeToString(sum[:])) {
							t.Errorf("%s: %s holds what the sign-in is known by", when, path)
						}
						if strings.Contains(string(data), "MADE-UP") {
							if strings.HasPrefix(path, at("ws/"+aside)) {
								kept = append(kept, path)
							} else {
								elsewhere = append(elsewhere, path)
							}
						}
						return nil
					})
					if data, err := os.ReadFile(at("home/.codex/auth.json")); settled && c.stays != (err == nil && string(data) == own) {
						t.Errorf("%s: the person's file in its place: %v, want %v", when, err == nil, c.stays)
					}
					if !settled {
						return
					}
					if settings != 1 {
						t.Errorf("%s: the rest of the person's folder is there %d times", when, settings)
					}
					if len(elsewhere) > 0 || (len(kept) == 1) == c.stays || len(kept) > 1 {
						t.Errorf("%s: put aside %q, elsewhere %q\n%s", when, kept, elsewhere, out)
					}
					if len(kept) == 1 && strings.Contains(out, "To put it back") && !strings.Contains(out, "mv -i '"+at("ws/"+aside)) {
						t.Errorf("%s: no way back is told\n%s", when, out)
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
				look("the run", out, !c.kill && !(c.stays && c.more != nil))
				if told := strings.Contains(out, "put it back"); !c.kill && told == c.stays {
					t.Errorf("exit %d, told %v\n%s", code, told, out)
				}
				if c.kill { // the stand-in goes on without ajx: wait for its end
					time.Sleep(300 * time.Millisecond)
				}
				if c.then != "" {
					person(c.then)
				}
				next := map[string]string{"py": "go", "go": "py"}[which]
				_, out = ajx(next)
				look("the next run, by "+next, out, true)
				if told := strings.Contains(out, "mv -i '"+at("ws/"+aside)); c.kill && told == c.stays {
					t.Errorf("after the kill: told %v\n%s", told, out)
				}
				if data, err := os.ReadFile(at("pid")); err == nil {
					if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); pid > 1 && syscall.Kill(pid, 0) == nil {
						t.Errorf("ajx %d still runs", pid)
					}
				}
			})
		}
	}
}
