package parity

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The sign-in of a proxy that stands in the shell reaches no file and no
// screen: not when the address cannot be read, and not when the command of a
// check repeats it. The check names the variable that is wrong.
func TestParityProxyPasswordStaysOut(t *testing.T) {
	secret := "Zq7" + "madeUp" + "proxy90"
	unread := func(name string) string {
		return "request failed: the proxy address in " + name + " cannot be read; write it as http://user:password@host:port, and " +
			"percent-encode each character of the user name and password that is not a letter, a digit or one of - . _ ~"
	}
	for _, c := range []struct {
		name, scheme, proxy string
		py                  bool // urllib cannot read it either
	}{
		{"http_proxy", "http", "http:/ann:" + secret + "@127.0.0.1:1", true},
		{"HTTPS_PROXY", "https", "http://ann:x@y:" + secret + "/z@127.0.0.1:1", true},
		{"http_proxy", "http", "http://ann:" + secret + "^{%1@127.0.0.1:1", false},
		{"HTTP_PROXY", "http", "http://ann:" + secret + "/1#2@127.0.0.1:1", false},
		{"https_proxy", "https", "http://" + secret + "/1@127.0.0.1:1", false},
		{"https_proxy", "https", "http://ann:12?" + secret + "@127.0.0.1:1", false},
		{"http_proxy", "http", "http://ann:" + secret, true}, // the host was forgotten
		{"http_proxy", "http", "http:/ann:" + secret, true},
		{"http_proxy", "http", "http://" + secret + ":x-oauth-basic@127.0.0.1:1x", true},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name+" "+strings.ReplaceAll(c.proxy, secret, "S"), func(t *testing.T) {
				dir := realpath(t.TempDir())
				os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%s"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[[verify]]
type = "http"
url = "%[3]s://app.example.test/"
timeout = 5
[[verify]]
run = 'echo "syntax in $%[2]s"; echo "syntax in $%[2]s" >&2; echo "no host $(printf %%s "$%[2]s" | sed "s,.*\\(Zq7[^/?#@:]*\\).*,\\1,")"'
[[cells]]
id = "s"
harness = "quick"
`, filepath.Join(dir, "ws"), c.name, c.scheme)), 0o644)
				call := func(args ...string) string {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, env(c.name+"="+c.proxy)
					out, _ := cmd.CombinedOutput()
					if strings.Contains(string(out), secret) {
						t.Errorf("%v shows the proxy's sign-in", args)
					}
					return string(out)
				}
				out := call("run", "trial.toml", "--stages", "prepare,execute,verify,teardown")
				verify := readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "verify.json"))
				checks, _ := verify["checks"].([]any)
				if len(checks) != 2 {
					t.Fatalf("no checks: %v", strings.ReplaceAll(out, secret, "S"))
				}
				detail := fmt.Sprint(checks[0].(map[string]any)["detail"])
				if (which == "go" || c.py) != (detail == unread(c.name)) {
					t.Errorf("the check says %q", strings.ReplaceAll(detail, secret, "S"))
				}
				if said := fmt.Sprint(checks[1].(map[string]any)["stdout"]); !strings.Contains(said, "syntax in ") {
					t.Errorf("the output of the second check is gone: %q", said)
				}
				filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
					if err == nil && entry.Type().IsRegular() {
						if data, _ := os.ReadFile(path); strings.Contains(string(data), secret) {
							t.Errorf("%s holds the proxy's sign-in", strings.TrimPrefix(path, dir))
						}
					}
					return nil
				})
				if which == "go" && c.scheme == "https" { // no request leaves: the proxy cannot be read
					if out := call("update", "--check"); !strings.Contains(out, "the proxy address in "+c.name+" cannot be read") {
						t.Errorf("update says %q", strings.ReplaceAll(out, secret, "S"))
					}
				}
			})
		}
	}
}
