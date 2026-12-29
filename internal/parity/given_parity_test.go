package parity

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// An attempt that began with a key goes on without it, or with another one, also
// in the other CLI: what a check and a cleanup print is not written down, and their
// verdict counts. Where the key is, the output is kept with the key hidden.
func TestParityGivenKeyStaysHidden(t *testing.T) {
	made := func() string {
		random := make([]byte, 12)
		rand.Read(random)
		return "Zq7" + hex.EncodeToString(random)
	}
	for _, first := range []string{"go", "py"} {
		for _, then := range []string{"go", "py"} {
			for _, second := range []string{"none", "another", "same"} {
				t.Run(first+" then "+then+" "+second, func(t *testing.T) {
					key, dir := made(), realpath(t.TempDir())
					os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
					os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%s"
[task]
prompt_file = "task-prompt.md"
[adapters.w]
execute = ["/bin/sh", "-c", "echo client key=$OPENAI_API_KEY > dev.log; : > got-$OPENAI_API_KEY"]
[auth.k]
type = "openai-api"
[[verify]]
name = "seen"
run = "cat dev.log"
expect_stdout = "client key=Zq7"
[[verify]]
name = "server"
type = "http"
url = "http://127.0.0.1:1/"
timeout = 5
[[verify]]
name = "named"
type = "file_exists"
path = "got-*"
[[teardown]]
run = "echo ExpiredToken $(cat dev.log) >&2; exit 1"
location = "host"
[[cells]]
id = "s"
harness = "w"
auth = "k"
`, filepath.Join(dir, "ws"))), 0o644)
					call := func(which, stages string, given ...string) string {
						args := []string{"run", "trial.toml", "--runs", "s-r1", "--stages", stages}
						cmd := exec.Command(goBin, args...)
						if which == "py" {
							cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
						}
						cmd.Dir, cmd.Env = dir, env(given...)
						out, _ := cmd.CombinedOutput()
						if strings.Contains(string(out), key) {
							t.Errorf("%s %s shows the key", which, stages)
						}
						return string(out)
					}
					call(first, "prepare,execute", "OPENAI_API_KEY="+key)
					today, kept := map[string][]string{"none": nil, "another": {"OPENAI_API_KEY=" + made()}, "same": {"OPENAI_API_KEY=" + key}}[second], second == "same"
					said := call(then, "verify,teardown", today...)
					if yes := regexp.MustCompile("first type `touch ([^`]+)`").FindStringSubmatch(said); yes != nil && second == "another" { // another key is asked about first
						os.WriteFile(yes[1], nil, 0o644)
						said = call(then, "verify,teardown", today...)
					}
					run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
					checks, _ := readJSON(filepath.Join(run, "verify.json"))["checks"].([]any)
					if len(checks) != 3 {
						t.Fatalf("no checks: %s", said)
					}
					seen, server, named := checks[0].(map[string]any), checks[1].(map[string]any), checks[2].(map[string]any)
					if seen["passed"] != true || seen["detail"] != "exit=0" || server["passed"] != false || named["passed"] != true {
						t.Errorf("another verdict: %v %v %v", seen, server, named)
					}
					if out := fmt.Sprint(seen["stdout"]); (out == "client key=<redacted>\n") != kept || strings.HasPrefix(out, "not kept: this attempt was given a value of OPENAI_API_KEY") == kept {
						t.Errorf("the output is %q", out)
					}
					if strings.HasPrefix(fmt.Sprint(server["detail"]), "request failed; not kept") == kept {
						t.Errorf("the server's check says %q", server["detail"])
					}
					if strings.Contains(said, "what its checks and its cleanup print is not kept") == kept {
						t.Errorf("the terminal says %s", said)
					}
					state := readJSON(filepath.Join(run, "state.json"))
					if status := state["teardown"].(map[string]any)["status"]; status != "auth_errors" {
						t.Errorf("the cleanup is %v", status)
					}
					filepath.WalkDir(filepath.Join(dir, "ajx-reports"), func(path string, entry fs.DirEntry, err error) error {
						if err == nil && entry.Type().IsRegular() {
							if data, _ := os.ReadFile(path); strings.Contains(string(data), key) {
								t.Errorf("%s holds the key", strings.TrimPrefix(path, dir))
							}
						}
						return nil
					})
				})
			}
		}
	}
}
