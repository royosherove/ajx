package parity

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/testenv"
)

// Commands of the trial print the sign-in file that ajx copied for Codex, and Codex
// renews the copy as it works. Neither the old tokens nor the new ones stand in a
// report or in the terminal, also when another ajx goes on later. When the person
// has signed in anew meanwhile, ajx does not know the old ones: the output is not kept.
func TestParityPrintedSignInStaysHidden(t *testing.T) {
	made := func() string {
		random := make([]byte, 20)
		rand.Read(random)
		return "Zq7" + hex.EncodeToString(random)
	}
	for _, first := range []string{"go", "py"} {
		for _, then := range []string{"go", "py"} {
			for _, second := range []string{"same", "signed in anew"} {
				t.Run(first+" then "+then+" "+second, func(t *testing.T) {
					dir := realpath(t.TempDir())
					var secrets []string
					signIn := func() string {
						access, refresh := made(), made()
						secrets = append(secrets, access, refresh)
						return fmt.Sprintf(`{"auth_mode": "chatgpt", "tokens": {"access_token": "%s", "refresh_token": "%s", "account_id": "acc-1"}, "last_refresh": "2099-01-0%dT00:00:00Z"}`, access, refresh, len(secrets)/2)
					}
					write := func(name, text string) {
						os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
						if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					write("login/auth.json", signIn())
					write("renewed.json", signIn())
					write("task-prompt.md", "x\n")
					write("bin/codex", fmt.Sprintf(`#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in (fake)"; exit 0; }
cat > /dev/null
{ echo app log; grep -o 'refresh_token.*' "$CODEX_HOME/auth.json"; grep -o 'refresh_token.*' "%[1]s/renewed.json"; } > app.log
cat "%[1]s/renewed.json" > "$CODEX_HOME/auth.json"
echo '{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"done"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`, dir))
					write("trial.toml", fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%[1]s/ws"
[task]
prompt_file = "task-prompt.md"
[auth.k]
type = "codex-chatgpt"
codex_home = "%[1]s/login"
[[preflight]]
name = "who"
run = "cat %[1]s/login/auth.json"
[[verify]]
name = "seen"
run = "cat app.log"
expect_stdout = "app log"
[[teardown]]
run = "echo ExpiredToken $(cat app.log) >&2; exit 1"
[[cells]]
id = "s"
harness = "codex"
auth = "k"
config = "clean"
`, dir))
					call := func(which, stages string) string {
						args := []string{"run", "trial.toml", "--runs", "s-r1", "--stages", stages}
						cmd := exec.Command(goBin, args...)
						if which == "py" {
							cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
						}
						cmd.Dir, cmd.Env = dir, env("PATH=" + filepath.Join(dir, "bin") + ":" + testenv.SystemPath())
						out, _ := cmd.CombinedOutput()
						return string(out)
					}
					said := call(first, "prepare,execute")
					run, kept := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1"), second == "same"
					if !kept { // and nothing is left of the copy
						write("login/auth.json", signIn())
						paths, _ := readJSON(filepath.Join(run, "state.json"))["paths"].(map[string]any)
						if err := os.Remove(filepath.Join(fmt.Sprint(paths["config_dir"]), "auth.json")); err != nil {
							t.Fatal(err, said)
						}
					}
					said += call(then, "verify,teardown")
					checks, _ := readJSON(filepath.Join(run, "verify.json"))["checks"].([]any)
					if len(checks) != 1 || checks[0].(map[string]any)["passed"] != true {
						t.Fatalf("another verdict: %v %s", checks, said)
					}
					out := fmt.Sprint(checks[0].(map[string]any)["stdout"])
					if kept && strings.Count(out, "<redacted>") != 2 || !strings.HasPrefix(out, map[bool]string{true: "app log\n", false: "not kept: this attempt was given a value of auth.json"}[kept]) {
						t.Errorf("the output is %q", out)
					}
					if pre, _ := os.ReadFile(filepath.Join(run, "preflight.json")); !strings.Contains(string(pre), "acc-1") || !strings.Contains(string(pre), "<redacted>") {
						t.Errorf("the preflight is %s", pre)
					}
					look := func(name, text string) {
						for i, secret := range secrets {
							if strings.Contains(text, secret) {
								t.Errorf("%s holds the secret %d", name, i)
							}
						}
					}
					look("the terminal", said)
					filepath.WalkDir(filepath.Join(dir, "ajx-reports"), func(path string, entry fs.DirEntry, err error) error {
						if err == nil && entry.Type().IsRegular() {
							data, _ := os.ReadFile(path)
							look(strings.TrimPrefix(path, dir), string(data))
						}
						return nil
					})
				})
			}
		}
	}
}
