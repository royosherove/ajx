package parity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The checks judge the world the worker left. Once ajx has cleaned it up, a
// verdict stays; only a check that could not sign in is asked again, and only
// when the cleanup could not sign in either. Credential errors are found
// however much text follows. Both CLIs, the same words.
func TestParityChecksAfterTheCleanup(t *testing.T) {
	const first = "prepare,execute,verify,teardown"
	const expired = `{ echo "An error occurred (ExpiredToken) when calling HeadBucket" >&2; exit 254; }`
	flood := `i=0; while [ $i -lt 3000 ]; do echo "delete: s3://bucket/$i"; i=$((i+1)); done`
	bucket := `[[verify]]
name = "bucket"
run = 'echo x >> WORLD/asked; test -e WORLD/bucket'
`
	signIn := `[[verify]]
name = "cloud"
run = 'test -e WORLD/signed-in || ` + expired + `; test -e WORLD/bucket'
`
	remove := `[[teardown]]
run = 'test -e WORLD/signed-in || ` + expired + `; rm -f WORLD/bucket'
`
	type step struct{ stages, before, want string }
	for name, c := range map[string]struct {
		tables string
		steps  []step
		worker string
	}{
		"the cleanup ran": {bucket + "[[teardown]]\nrun = 'rm -f WORLD/bucket'\n", []step{
			{first, "", "exit=0 succeeded 1/1 teardown=ok asked=1"},
			{"verify,render", "", "exit=2 succeeded 1/1 teardown=ok asked=1 its [[teardown]] ran"},
			{"verify", "", "exit=2 succeeded 1/1 teardown=ok asked=1 its [[teardown]] ran"},
			{"verify,teardown,render", "", "exit=2 succeeded 1/1 teardown=ok asked=1 its [[teardown]] ran"},
			{"measure", "", "exit=0 succeeded 1/1 teardown=ok asked=1"},
		}, ""},
		"no cleanup of its own": {bucket, []step{
			{first, "", "exit=0 succeeded 1/1 teardown=ok asked=1"},
			{"verify,render", "bucket", "exit=2 succeeded 1/1 teardown=ok asked=1 each has its verdict from before the cleanup"},
		}, ""},
		"signed in again nothing cleaned up": {bucket + signIn, []step{
			{first, "", "exit=0 partial 1/2 auth=1 teardown=ok asked=1"},
			{"verify,render", "signed-in", "exit=0 succeeded 2/2 teardown=ok asked=1"},
			{"verify,render", "", "exit=2 succeeded 2/2 teardown=ok asked=1 each has its verdict from before the cleanup"},
		}, ""},
		"signed in again the cleanup was denied too": {bucket + signIn + remove, []step{
			{first, "", "exit=1 partial 1/2 auth=1 teardown=auth_errors asked=1"},
			{"verify,teardown,render", "signed-in", "exit=0 succeeded 2/2 teardown=ok asked=1"},
			{"verify,render", "", "exit=2 succeeded 2/2 teardown=ok asked=1 its [[teardown]] ran"},
		}, ""},
		"signed in again the cleanup was done": {signIn + "[[teardown]]\nrun = 'rm -f WORLD/bucket'\n", []step{
			{first, "", "exit=0 failed 0/1 auth=1 teardown=ok asked=0"},
			{"verify,render", "signed-in", "exit=2 failed 0/1 auth=1 teardown=ok asked=0 its [[teardown]] ran"},
		}, ""},
		"asked before the cleanup": {bucket + "[[teardown]]\nrun = 'rm -f WORLD/bucket'\n", []step{
			{"prepare,execute,verify", "", "exit=0 succeeded 1/1 teardown=<nil> asked=1"},
			{"verify", "bucket", "exit=0 failed 0/1 teardown=ok asked=2"},
		}, ""},
		"the workspace has moved since": {`[[verify]]
name = "a path that the worker wrote down"
run = 'test -e WORLD/signed-in || ` + expired + `; echo x >> WORLD/asked; test -e "$(cat where)/where" && test -n "$(find "$PWD" -name where)"'
[[verify]]
name = "a file check"
type = "file_exists"
path = "where"
`, []step{
			{first + ",archive", "", "exit=0 partial 1/2 auth=1 teardown=ok asked=0"},
			{"verify,render", "signed-in", "exit=0 succeeded 2/2 teardown=ok asked=1"},
		}, "pwd > where"},
		"stopped in a check": {`[[verify]]
run = 'test -e WORLD/go || { kill -INT $PPID; sleep 30; }; test -e "$(cat where)/where"'
`, []step{
			{first, "", "exit=130 <nil> <nil>/<nil> teardown=ok asked=0"},
			{"", "go", "exit=1 succeeded 1/1 teardown=ok asked=0"},
			{"verify,render", "", "exit=2 succeeded 1/1 teardown=ok asked=0 each has its verdict from before the cleanup"},
		}, "pwd > where"},
		"stopped in a check when a server has ended": {`[[verify]]
run = 'test -e WORLD/go || { kill -INT $PPID; sleep 30; }; kill -0 $(cat pid)'
`, []step{
			{first, "", "exit=130 <nil> <nil>/<nil> teardown=ok asked=0"},
			{"verify,render", "go", "exit=1 not_run 0/1 teardown=ok asked=0"},
		}, "sleep 60 >/dev/null 2>&1 & echo $! > pid"},
		"a check needs the server of an earlier one": {`[[verify]]
name = "starts it"
run = 'echo x >> WORLD/asked; sleep 60 >/dev/null 2>&1 & echo $! > pid'
[[verify]]
name = "cloud"
run = 'test -e WORLD/signed-in || ` + expired + `; kill -0 $(cat pid)'
`, []step{
			{first, "", "exit=0 partial 1/2 auth=1 teardown=ok asked=1"},
			{"verify,render", "signed-in", "exit=0 succeeded 2/2 teardown=ok asked=2"},
		}, ""},
		"a cleanup that did a part": {`[[verify]]
run = 'test -e WORLD/signed-in || ` + expired + `; test -e made'
[[teardown]]
run = 'rm -f made; test -e WORLD/signed-in || ` + expired + `'
`, []step{
			{first, "", "exit=1 failed 0/1 auth=1 teardown=auth_errors asked=0"},
			{"verify,teardown,render", "signed-in", "exit=0 not_run 0/1 teardown=ok asked=0"},
		}, "touch made"},
		"something must be gone and ajx ended it": {`[[verify]]
run = 'test -e WORLD/go || { kill -INT $PPID; sleep 30; }; ! kill -0 $(cat pid)'
`, []step{
			{first, "", "exit=130 <nil> <nil>/<nil> teardown=ok asked=0"},
			{"verify,render", "go", "exit=1 not_run 0/1 teardown=ok asked=0"},
		}, "sleep 60 >/dev/null 2>&1 & echo $! > pid"},
		"an environment profile": {`[environments.box]
backend = "local"
[[verify]]
run = 'test -e WORLD/signed-in || ` + expired + `; test -e WORLD/bucket'
[[verify]]
name = "inside"
run = 'test -e WORLD/signed-in || ` + expired + `; test -e WORLD/bucket'
location = "environment"
`, []step{
			{first + ",release", "", "exit=0 failed 0/2 auth=2 teardown=ok asked=0"},
			{"verify,render", "signed-in", "exit=0 not_run 1/2 teardown=ok asked=0"},
			{"verify,render", "", "exit=2 not_run 1/2 teardown=ok asked=0 they run inside the attempt's environment, and that is released"},
		}, "true"},
		"denied then much text": {`[[verify]]
run = '! (echo "An error occurred (AccessDenied): no" >&2; (` + flood + `) >&2; echo) | grep -q PUBLIC'
[[teardown]]
run = 'echo "An error occurred (AccessDenied): no"; ` + flood + `'
[[teardown]]
run = '(echo "Error: token has expired"; ` + flood + `) >&2'
`, []step{{first, "", "exit=1 succeeded 1/1 auth=1 teardown=auth_errors asked=0"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			said := map[string]string{}
			for _, which := range []string{"py", "go"} {
				dir := realpath(t.TempDir())
				world := filepath.Join(dir, "ws", "world") // not beside the trial: a change there would refuse the rerun
				os.MkdirAll(world, 0o755)
				os.WriteFile(filepath.Join(world, "bucket"), nil, 0o644)
				os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
				trial, cell := filepath.Join(dir, "trial.toml"), ""
				if strings.Contains(c.tables, "[environments.box]") {
					cell = "environment = \"box\"\nauth = \"x\"\nconfig = \"clean\"\n[auth.x]\ntype = \"env\"\nisolates_config = true\n"
				}
				os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "`+util.OrStr(c.worker, "true")+`"]
`+strings.ReplaceAll(c.tables, "WORLD", world)+`[[cells]]
id = "s"
harness = "quick"
`+cell), 0o644)
				for i, s := range c.steps {
					if file := filepath.Join(world, s.before); s.before != "" {
						if os.Remove(file) != nil { // toggles: there, or not
							os.WriteFile(file, nil, 0o644)
						}
					}
					args := []string{"run", trial}
					if s.stages != "" {
						args = append(args, "--stages", s.stages)
					}
					res := runCLI(t, which, dir, args...)
					if putBack(t, res.stdout+res.stderr) { // the files were in the reports
						res = runCLI(t, which, dir, args...)
					}
					run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
					verify, state := readJSON(filepath.Join(run, "verify.json")), readJSON(filepath.Join(run, "state.json"))
					teardown, _ := state["teardown"].(map[string]any)
					asked, _ := os.ReadFile(filepath.Join(world, "asked"))
					got := fmt.Sprintf("exit=%d %v %v/%v", res.code, verify["outcome"], verify["passed"], verify["total"])
					if errs, _ := verify["checks_with_auth_errors"].([]any); len(errs) > 0 {
						got += fmt.Sprintf(" auth=%d", len(errs))
					}
					got += fmt.Sprintf(" teardown=%v asked=%d", teardown["status"], strings.Count(string(asked), "x"))
					text := res.stdout + res.stderr
					if _, after, refused := strings.Cut(text, "s-r1: the checks are not run: "); refused {
						after, _, _ = strings.Cut(after, "\n")
						said[which] += after + "\n"
						after, _, _ = strings.Cut(after, "; they would")
						got += " " + after
					}
					if got != s.want {
						t.Fatalf("%s, step %d:\n got %s\nwant %s\n%s", which, i+1, got, s.want, text)
					}
				}
			}
			diff(t, "the refusals", said["py"], said["go"])
		})
	}
}
