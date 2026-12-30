package parity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
					if strings.Contains(said, "what its commands print is not kept") == kept {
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

// Every other text that a command of the trial prints goes by the same rule, in the
// same words in both CLIs: what identity_cmd says in doctor and in a run, a
// [[preflight]] that fails in doctor, the product's version, and the line with which
// the console tells how a worker failed, also in a later shell without the key.
func TestParityEarlierKeyInEveryText(t *testing.T) {
	random := make([]byte, 24)
	rand.Read(random)
	key, other := "Zq7"+hex.EncodeToString(random[:12]), "Zq7"+hex.EncodeToString(random[12:])
	for name, today := range map[string][]string{"another": {"OPENAI_API_KEY=" + other}, "same": {"OPENAI_API_KEY=" + key}, "under another name": {"OPENAI_API_KEY=" + other, "OLD=" + key}} {
		t.Run(name, func(t *testing.T) {
			told := map[string][]string{}
			for _, which := range []string{"go", "py"} {
				dir := realpath(t.TempDir())
				trial, outside := filepath.Join(dir, "trial"), filepath.Join(dir, "outside")
				write := func(path, text string) {
					os.MkdirAll(filepath.Dir(path), 0o755)
					os.WriteFile(path, []byte(text), 0o644)
				}
				write(filepath.Join(outside, "app.log"), "client key="+key+"\n")
				write(filepath.Join(outside, "version"), "tool 1\n")
				write(filepath.Join(trial, "task.md"), "x\n")
				write(filepath.Join(trial, "trial.toml"), strings.ReplaceAll(`[trial]
id = "t"
product = "p"
workspace_root = "DIR/ws"
output_dir = "out"
repetitions = 2
product_version_cmd = "cat DIR/outside/version"
[task]
prompt_file = "task.md"
identity_cmd = "cat DIR/outside/app.log"
[adapters.w]
execute = ["sh", "-c", "test ! -e DIR/outside/late || { cat DIR/outside/app.log >&2; echo second line >&2; exit 4; }"]
version = ["cat", "DIR/outside/app.log"]
[auth.k]
type = "openai-api"
identity_cmd = ["cat", "DIR/outside/app.log"]
[[preflight]]
name = "p"
run = "test ! -e DIR/outside/early || { echo AccessDenied $(cat DIR/outside/app.log) >&2; exit 1; }"
[[cells]]
id = "s"
harness = "w"
auth = "k"
`, "DIR", dir))
				call := func(given []string, args ...string) string {
					out := ""
					for range 2 {
						cmd := exec.Command(goBin, args...)
						if which == "py" {
							cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
						}
						cmd.Dir, cmd.Env = trial, env(given...)
						data, _ := cmd.CombinedOutput()
						if strings.Contains(string(data), key) {
							t.Errorf("%s %v shows the key", which, args)
						}
						out = string(data)
						yes := regexp.MustCompile("`touch ([^`]+)`").FindStringSubmatch(out) // another key is asked about first
						if yes == nil {
							break
						}
						write(yes[1], "")
					}
					return out
				}
				stages := []string{"--stages", "prepare,execute,verify,teardown,archive,normalize"}
				call([]string{"OPENAI_API_KEY=" + key}, append([]string{"run", "trial.toml", "--runs", "s-r1"}, stages...)...)
				write(filepath.Join(outside, "late"), "")
				said := call(today, "doctor", "trial.toml")
				call(today, append([]string{"run", "trial.toml", "--runs", "s-r2"}, stages...)...)
				said += call(nil, "console", "since", "trial.toml", "--cursor", "0")
				write(filepath.Join(outside, "early"), "")
				write(filepath.Join(outside, "version"), "tool "+key+"\n")
				said += call(today, "doctor", "trial.toml")
				run := filepath.Join(trial, "out", "runs", "s-r2")
				for _, line := range strings.Split(said+fmt.Sprint(readJSON(filepath.Join(run, "environment.json"))["task_identity"]), "\n") {
					if strings.Contains(line, "not kept") || strings.Contains(line, "client key=") || strings.Contains(line, "another version") {
						told[which] = append(told[which], regexp.MustCompile("[0-9a-f]{12}-[0-9a-f]{4}").ReplaceAllString(strings.ReplaceAll(line, dir, "DIR"), "MARK"))
					}
				}
				if len(told[which]) < 6 || strings.Contains(strings.Join(told[which], ""), "not kept") != (name == "another") {
					t.Errorf("%s says %s", which, strings.Join(told[which], "\n"))
				}
				filepath.WalkDir(trial, func(path string, entry fs.DirEntry, err error) error {
					if err == nil && entry.Type().IsRegular() {
						if data, _ := os.ReadFile(path); strings.Contains(string(data), key) != (path == filepath.Join(run, "execute.stderr.txt")) { // what the worker printed stays as it came
							t.Errorf("%s: the key in %s", which, strings.TrimPrefix(path, dir))
						}
					}
					return nil
				})
			}
			if g, p := strings.Join(told["go"], "\n"), strings.Join(told["py"], "\n"); g != p {
				t.Errorf("not the same words\ngo:\n%s\npy:\n%s", g, p)
			}
		})
	}
}

// Fault H968: an attempt that lost its state.json lost the marks of its key with it, and
// a later command printed the key. matrix-plan.json has the marks too, also for the other
// CLI. Without both, one line says so before the start. A state.json of another tool is none.
func TestParityALostStateStillHidesTheKey(t *testing.T) {
	random := make([]byte, 24)
	rand.Read(random)
	key, other := "Zq7"+hex.EncodeToString(random[:12]), "Zq7"+hex.EncodeToString(random[12:])
	damage := map[string]func(out string){
		"gone": func(out string) { os.Remove(filepath.Join(out, "runs", "s-r1", "state.json")) },
		"cut": func(out string) {
			os.WriteFile(filepath.Join(out, "runs", "s-r1", "state.json"), []byte(`{"given": {`), 0o644)
		},
		"folder": func(out string) { os.RemoveAll(filepath.Join(out, "runs", "s-r1")) },
		"both": func(out string) {
			os.Remove(filepath.Join(out, "runs", "s-r1", "state.json"))
			plan := readJSON(filepath.Join(out, "matrix-plan.json"))
			delete(plan["met"].(map[string]any), "given")
			data, _ := json.Marshal(plan)
			os.WriteFile(filepath.Join(out, "matrix-plan.json"), data, 0o644)
		},
		"a cleanup with it": func(out string) { os.Remove(filepath.Join(out, "runs", "s-r1", "state.json")) },
		"settings.key too": func(out string) { // to begin anew, with the same key
			os.RemoveAll(filepath.Join(out, "runs"))
			os.RemoveAll(filepath.Join(filepath.Dir(out), ".ajx-console"))
		},
		"only a copy of ajx has it": func(out string) { os.RemoveAll(out) }, // its cleanup is owed
		"another tool": func(out string) {
			os.MkdirAll(filepath.Join(out, "runs", "exp-r1"), 0o755)
			os.WriteFile(filepath.Join(out, "runs", "exp-r1", "state.json"), []byte(`{"given": {"train": {"lr": 0.1, "opt": "adam"}}}`), 0o644)
		},
	}
	for form, harm := range damage {
		for _, first := range []string{"go", "py"} {
			told := map[string]string{}
			for _, then := range []string{"go", "py"} {
				dir := realpath(t.TempDir())
				log, today, cleanup := "client key="+key+"\n", other, "true"
				if strings.HasPrefix(form, "only a copy") {
					cleanup = "false"
				}
				if form == "another tool" || form == "settings.key too" {
					log, today = "nothing\n", key
				}
				os.WriteFile(filepath.Join(dir, "app.log"), []byte(log), 0o644)
				os.WriteFile(filepath.Join(dir, "task.md"), []byte("x\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%[1]s/ws"
output_dir = "out"
repetitions = 2
[task]
prompt_file = "task.md"
identity_cmd = "cat %[1]s/app.log"
[adapters.w]
execute = ["true"]
[auth.k]
type = "openai-api"
[[verify]]
name = "seen"
run = "cat %[1]s/app.log"
[[teardown]]
run = "%[2]s"
[[cells]]
id = "s"
harness = "w"
auth = "k"
`, dir, cleanup)), 0o644)
				var call func(which, key string, args ...string) string
				call = func(which, key string, args ...string) string {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, env("OPENAI_API_KEY="+key)
					out, _ := cmd.CombinedOutput()
					if yes := regexp.MustCompile("`touch ([^`]+)`").FindStringSubmatch(string(out)); yes != nil { // another key is asked about first
						os.WriteFile(yes[1], nil, 0o644)
						return string(out) + call(which, key, args...)
					}
					return string(out)
				}
				out, stages := filepath.Join(dir, "out"), "prepare,execute,verify,teardown,archive"
				if form == "a cleanup with it" {
					call(first, other, "run", "trial.toml", "--runs", "s-r1", "--stages", "prepare,execute,verify")
					call(first, key, "run", "trial.toml", "--runs", "s-r1", "--stages", "teardown")
				} else {
					call(first, key, "run", "trial.toml", "--runs", "s-r1", "--stages", stages)
				}
				harm(out)
				said := call(then, today, "doctor", "trial.toml")
				ran := call(then, today, "run", "trial.toml", "--runs", "s-r2", "--stages", stages)
				if cleanup == "false" { // an attempt of the same name
					ran += call(then, today, "run", "trial.toml", "--runs", "s-r1", "--stages", stages)
					data, _ := os.ReadFile(filepath.Join(out, "runs", "s-r1", "verify.json"))
					if ran += string(data); !strings.Contains(string(data), "not kept: an earlier run") {
						t.Errorf("%s, %s then %s: %s", form, first, then, data)
					}
				}
				checks, _ := readJSON(filepath.Join(out, "runs", "s-r2", "verify.json"))["checks"].([]any)
				if len(checks) != 1 {
					t.Fatalf("%s, %s then %s: no checks\n%s\n%s", form, first, then, said, ran)
				}
				seen, line := fmt.Sprint(checks[0].(map[string]any)["stdout"]), "ajx cannot read which keys and passwords s-r1 was given"
				unknown := form == "both" || form == "settings.key too"
				if form == "settings.key too" {
					line = "ajx cannot read which keys and passwords an earlier attempt was given: it was deleted"
				}
				if shown := strings.Contains(said+ran+seen, key); shown != (form == "both") || strings.Contains(said, line) != unknown || strings.Contains(ran, line) != unknown {
					t.Errorf("%s, %s then %s: key shown %v\n%s\n%s\n%s", form, first, then, shown, said, ran, seen)
				}
				if kept := unknown || form == "another tool"; strings.HasPrefix(seen, "not kept: an earlier run of this trial was given a value of OPENAI_API_KEY") == kept || kept && seen != log {
					t.Errorf("%s, %s then %s: the check's text is %q", form, first, then, seen)
				}
				for _, l := range strings.Split(said, "\n") {
					if strings.Contains(l, "cannot read which") || strings.Contains(l, "not kept") {
						told[then] += l + "\n"
					}
				}
			}
			if told["go"] != told["py"] {
				t.Errorf("%s: not the same words\n%s\n%s", form, told["go"], told["py"])
			}
		}
	}
}
