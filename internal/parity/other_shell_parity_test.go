package parity

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The cleanup of an attempt is typed again in another shell, also in the other
// CLI. The own database stands in .env; the shell that began had the test one.
// It waits when the variable is gone, is another one, or was not set and is now,
// and not when nothing changed.
func TestParityOwedCleanupInAnotherShell(t *testing.T) {
	const own, test = "SHOP_DB=postgres://me@h/shop", "SHOP_DB=postgres://me@h/test"
	account := "[auth.k]\ntype = \"inherit\"\nrequired_env = [\"SHOP_ACCOUNT\"]\n"
	for name, c := range map[string]struct{ file, table, begins, later, says string }{
		"nothing changed":             {own, "", test, test, ""},
		"the prefix is gone":          {own, "", test, "", "SHOP_DB is not set, and was when this attempt began"},
		"another value":               {own, "", test, "SHOP_DB=x", "SHOP_DB has another value than when this attempt began"},
		"set later":                   {own, "", "", test, "SHOP_DB is set, and was not when this attempt began"},
		"the shell had loaded .env":   {own, "", own, "", "SHOP_DB is not set, and was when this attempt began"},
		"a server that tools read":    {"", "", "PGHOST=box1", "", "PGHOST is not set, and was when this attempt began"},
		"an empty line in .env":       {"SHOP_DB=", "", "SHOP_DB=test", "", "SHOP_DB is not set, and was when this attempt began"},
		"an address and no file":      {"", "", test, "", "SHOP_DB is not set, and was when this attempt began"},
		"no address and no file":      {"", "", "COLOUR=red", "COLOUR=blue", "COLOUR has another value than when this attempt began"},
		"a name that .NET joins":      {"", "", "ConnectionStrings__Default=Host=h;Database=test", "", "ConnectionStrings__Default is not set, and was when this attempt began"},
		"a terminal's own":            {"", "", "TMPDIR=/var/tmp", "TMPDIR=/usr/tmp", ""},
		"one that a command names":    {"", "", "CI_JOB_ID=77", "", "CI_JOB_ID is not set, and was when this attempt began"},
		"another key of an agent":     {"", "", "OPENAI_API_KEY=made-up-1", "OPENAI_API_KEY=made-up-2", "OPENAI_API_KEY has another value than when this attempt began"},
		"a key is gone":               {"", "", "OPENAI_API_KEY=made-up-1", "", ""},
		"a key is gone but in .env":   {"OPENAI_API_KEY=made-up-2", "", "OPENAI_API_KEY=made-up-1", "", "OPENAI_API_KEY is not set, and was when this attempt began"},
		"a token was renewed":         {"", "", "CODEX_ACCESS_TOKEN=made-up-1", "CODEX_ACCESS_TOKEN=made-up-2", ""},
		"a renewed token in a script": {"", "", "CODEX_ACCESS_TOKEN=made-up-1", "CODEX_ACCESS_TOKEN=made-up-2", "CODEX_ACCESS_TOKEN has another value than when this attempt began"},
		"a renewed token in .env":     {"CODEX_ACCESS_TOKEN=made-up-3", "", "CODEX_ACCESS_TOKEN=made-up-1", "CODEX_ACCESS_TOKEN=made-up-2", "CODEX_ACCESS_TOKEN has another value than when this attempt began"},
		"an account in the table":     {"", account, "SHOP_ACCOUNT=staging", "SHOP_ACCOUNT=prod", "SHOP_ACCOUNT has another value than when this attempt began"},
		"a name that begins as ajx":   {"", "", "AJX_SHOP_DB=test", "", "AJX_SHOP_DB is not set, and was when this attempt began"},
	} {
		for _, order := range [][2]string{{"go", "py"}, {"py", "go"}, {"go", "go"}} {
			t.Run(order[0]+" then "+order[1]+" "+name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(file string) string { return filepath.Join(dir, file) }
				os.Mkdir(at("p"), 0o755)
				os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
				if c.file != "" {
					os.WriteFile(at("p/.env"), []byte(c.file+"\n"), 0o644)
				}
				if name == "a renewed token in a script" { // beside the trial, not in the project
					os.WriteFile(at("reset.sh"), []byte("curl -H \"$CODEX_ACCESS_TOKEN\" h\n"), 0o755)
				}
				auth, named := "", "NOTHING"
				if name == "one that a command names" {
					named = "CI_JOB_ID"
				}
				if c.table != "" {
					auth = "auth = \"k\"\n"
				}
				os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%[1]s/ws"
[task]
prompt_file = "task-prompt.md"
fixture_dir = "p"
[adapters.w]
execute = ["/bin/sh", "-c", "true"]
%[2]s[[cells]]
id = "s"
harness = "w"
%[3]s[[teardown]]
run = "echo ran >> %[1]s/ran; : ${%[4]s:-dev}; test -e %[1]s/ready"
location = "host"
`, dir, c.table, auth, named)), 0o644)
				call := func(which, stages, shell string) (string, int) {
					args := []string{"run", "trial.toml", "--runs", "s-r1", "--stages", stages}
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, env()
					if shell != "" {
						cmd.Env = append(cmd.Env, shell)
					}
					out, _ := cmd.CombinedOutput()
					return string(out), cmd.ProcessState.ExitCode()
				}
				if name == "nothing changed" || name == "the prefix is gone" { // also when the worker did not start yet
					call(order[0], "prepare", c.begins)
					if said, code := call(order[1], "execute", c.later); (code == 2) != (c.says != "") || code == 2 && !strings.Contains(said, "its worker was not run: "+c.says) {
						t.Errorf("after prepare: exit %d\n%s", code, said)
					}
					os.RemoveAll(at("ajx-reports"))
				}
				call(order[0], "prepare,execute,teardown", c.begins)
				os.WriteFile(at("ready"), nil, 0o644)
				said, code := call(order[1], "teardown", c.later)
				ran, _ := os.ReadFile(at("ran"))
				if waits := c.says != ""; (code == 2) != waits || (string(ran) == "ran\n") != waits || waits && !strings.Contains(said, c.says) || strings.Contains(said, "WARNING the cleanup uses") {
					t.Errorf("exit %d, ran %q\n%s", code, ran, said)
				}
				state, _ := os.ReadFile(at("ajx-reports/p/t/runs/s-r1/state.json"))
				if strings.Contains(string(state), "me@h") || c.begins == "" && strings.Contains(string(state), "SHOP_DB") {
					t.Error("state.json holds a value, or a name of .env that the shell did not set")
				}
			})
		}
	}
}

// However the call is typed, an owed check of a trial without a [[teardown]] waits in another shell, before anything of the call has run: by any
// stage, by the line that status prints, by ci. A variable that the sign-in lacks holds it the same way, and so does one in the address of an http check.
func TestParityAnOwedCheckInAnotherShellWaitsByAnyStages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	const shell = "[[verify]]\nname = \"w\"\nrun = \"echo $SHOP_DB >> did\"\n"
	const address = "[[verify]]\nname = \"w\"\ntype = \"http\"\nurl = \"http://127.0.0.1:${SHOP_PORT}/\"\n"
	account := "[auth.k]\ntype = \"inherit\"\nenv = { SHOP_DB = \"${SHOP_DB}\" }\n"
	for name, c := range map[string]struct{ table, check, begins, later, says string }{
		"another value":      {"", shell, "SHOP_DB=test", "SHOP_DB=own", "SHOP_DB has another value than when this attempt began"},
		"a missing key":      {account, shell, "SHOP_DB=test", "NOTHING=1", "auth k has no value for SHOP_DB, "},
		"an address":         {"", address, "SHOP_PORT=" + port, "SHOP_PORT=1", "SHOP_PORT has another value than when this attempt began"},
		"an address, by env": {"[env]\nSHOP_PORT = \"7\"\n", address, "SHOP_PORT=" + port, "NOTHING=1", "SHOP_PORT is not set, and was when this attempt began"},
	} {
		for _, order := range [][2]string{{"go", "py"}, {"py", "go"}} {
			t.Run(order[0]+" then "+order[1]+" "+name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(file string) string { return filepath.Join(dir, file) }
				auth := ""
				if c.table == account {
					auth = "auth = \"k\"\n"
				}
				os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
				trial := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%s/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"true\"]\n"+
					"%s[[cells]]\nid = \"s\"\nharness = \"w\"\n%s%s", dir, c.table, auth, strings.ReplaceAll(c.check, ">> did", ">> "+at("did")))
				os.WriteFile(at("trial.toml"), []byte(trial), 0o644)
				call := func(which, shell string, args ...string) (string, int) {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, append(env(), shell)
					out, _ := cmd.CombinedOutput()
					return string(out), cmd.ProcessState.ExitCode()
				}
				if said, code := call(order[0], c.begins, "run", "trial.toml", "--stages", "prepare,execute"); code != 0 {
					t.Fatalf("exit %d\n%s", code, said)
				}
				calls := [][]string{{"run", "trial.toml"}}
				for _, stages := range []string{"narrate", "render", "teardown", "release", "archive", "normalize,extract", "verify"} {
					calls = append(calls, []string{"run", "trial.toml", "--runs", "s-r1", "--stages", stages})
				}
				if order[1] == "go" {
					calls = append(calls, []string{"ci", "trial.toml", "--allow-reuse"})
				}
				before, _ := os.ReadFile(at("ajx-reports/p/t/runs/s-r1/state.json"))
				for _, args := range calls {
					said, code := call(order[1], c.later, args...)
					after, _ := os.ReadFile(at("ajx-reports/p/t/runs/s-r1/state.json"))
					if code != 2 || !strings.Contains(said, "s-r1: its checks were not run: "+c.says) || string(after) != string(before) {
						t.Errorf("%v: exit %d, or the attempt changed\n%s", args, code, said)
					}
				}
				if said, _ := call(order[1], c.later, "status", "trial.toml"); !strings.Contains(said, "WAITS s-r1: its checks wait: "+c.says) {
					t.Errorf("status does not say it\n%s", said)
				}
				if _, err := os.Stat(at("did")); err == nil {
					t.Error("the check ran")
				}
				last := []string{"run", "trial.toml", "--stages", "narrate"}
				if c.check == address && order[1] == "py" { // cleaned up by hand: it is not asked there either
					call(order[1], c.later, "run", "trial.toml", "--runs", "s-r1", "--stages", "teardown,render", "--cleaned-by-hand")
					if said, _ := call(order[1], c.later, "run", "trial.toml"); strings.Contains(said, "succeeded") || strings.Contains(said, " failed\n") {
						t.Errorf("another server gave the verdict\n%s", said)
					}
					last = last[:2]
				}
				if said, _ := call(order[1], c.begins, last...); !strings.Contains(said, "succeeded") {
					t.Errorf("where it began:\n%s", said)
				}
			})
		}
	}
}

// The key of the marks is gone (`git clean -fdx`): nothing can be compared, so it asks, in the same shell too. One yes is for the shell and for the
// files of the workspace, which the worker may have led back; the checks and the cleanup go on, and the new key asks nothing more.
func TestParityALostKeyAsksOnce(t *testing.T) {
	for _, order := range [][2]string{{"go", "py"}, {"py", "go"}} {
		for _, teardown := range []string{"", "[[teardown]]\nrun = \"echo down >> %s/did; test -e %[1]s/ready\"\nlocation = \"host\"\n"} {
			t.Run(fmt.Sprintf("%s then %s cleanup %v", order[0], order[1], teardown != ""), func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(file string) string { return filepath.Join(dir, file) }
				os.Mkdir(at("p"), 0o755)
				os.WriteFile(at("p/.env"), []byte("DB=own\n"), 0o644)
				os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
				trial := fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%[1]s/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\nfixture_dir = \"p\"\n[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"echo DB=own > .env\"]\n"+
					"[[cells]]\nid = \"s\"\nharness = \"w\"\n[[setup]]\nrun = \"echo DB=t_$AJX_RUN_TOKEN > .env\"\n[[verify]]\nname = \"w\"\nrun = \"echo check >> %[1]s/did\"\n", dir)
				if teardown != "" {
					trial += fmt.Sprintf(teardown, dir)
				}
				os.WriteFile(at("trial.toml"), []byte(trial), 0o644)
				call := func(which string, args ...string) (string, int) {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, append(env(), "SHOP_DB=test")
					out, _ := cmd.CombinedOutput()
					return string(out), cmd.ProcessState.ExitCode()
				}
				if said, code := call(order[0], "run", "trial.toml", "--stages", "prepare,execute"); code != 0 {
					t.Fatalf("exit %d\n%s", code, said)
				}
				os.RemoveAll(at(".ajx-console"))
				said, code := call(order[1], "run", "trial.toml")
				touch := regexp.MustCompile("first type `touch ([^`]+)`").FindStringSubmatch(said)
				if _, err := os.Stat(at("did")); code != 2 || err == nil || touch == nil || !strings.Contains(said, "SHOP_DB cannot be compared with how it was when this attempt began") || !strings.Contains(said, "`.ajx-console/settings.key` is gone") {
					t.Fatalf("exit %d, ran %v\n%s", code, err == nil, said)
				}
				if status, _ := call(order[0], "status", "trial.toml"); !strings.Contains(status, touch[1]) {
					t.Errorf("status names another file than %s\n%s", touch[1], status)
				}
				os.WriteFile(touch[1], nil, 0o644)
				want := "check\n"
				if said, code := call(order[1], "run", "trial.toml", "--stages", "teardown,render"); code == 2 || !strings.Contains(said, "succeeded") {
					t.Errorf("after the yes: exit %d\n%s", code, said)
				}
				if teardown != "" { // it did not end well: again, with no second question
					os.WriteFile(at("ready"), nil, 0o644)
					if said, code := call(order[0], "run", "trial.toml", "--stages", "teardown,render"); code != 0 {
						t.Errorf("the cleanup again: exit %d\n%s", code, said)
					}
					want = "check\ndown\ndown\n"
				}
				if did, _ := os.ReadFile(at("did")); string(did) != want {
					t.Errorf("ran %q", did)
				}
				// It goes while the run is at work: the marks of that run are read with their key.
				os.RemoveAll(at("ajx-reports"))
				os.Remove(at("did"))
				os.WriteFile(at("trial.toml"), []byte(strings.Replace(trial, "echo DB=own > .env", "rm -rf "+at(".ajx-console"), 1)), 0o644)
				said, _ = call(order[1], "run", "trial.toml", "--stages", "prepare,execute,verify,teardown,render")
				if did, _ := os.ReadFile(at("did")); !strings.HasPrefix(string(did), "check\n") || (teardown != "") != strings.HasSuffix(string(did), "down\n") || strings.Contains(said, "settings.key") {
					t.Errorf("the key went during the run: ran %q\n%s", did, said)
				}
			})
		}
	}
}

// ajx cannot use its own folder, so it has no mark of the shell: it says so at the start, and what is owed asks, with a way on that works there.
func TestParityNoMarkOfTheShellAsks(t *testing.T) {
	for _, order := range [][2]string{{"go", "py"}, {"py", "go"}} {
		t.Run(order[0]+" then "+order[1], func(t *testing.T) {
			dir := realpath(t.TempDir())
			at := func(file string) string { return filepath.Join(dir, file) }
			os.WriteFile(at(".ajx-console"), nil, 0o644) // a file has its name
			os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
			os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%[1]s/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"true\"]\n"+
				"[[cells]]\nid = \"s\"\nharness = \"w\"\n[[verify]]\nname = \"w\"\nrun = \"echo check $SHOP_DB >> %[1]s/did\"\n[[teardown]]\nrun = \"echo down $SHOP_DB >> %[1]s/did\"\nlocation = \"host\"\n", dir)), 0o644)
			call := func(which, shell string, args ...string) (string, int) {
				cmd := exec.Command(goBin, args...)
				if which == "py" {
					cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
				}
				cmd.Dir, cmd.Env = dir, append(env(), "SHOP_DB="+shell)
				out, _ := cmd.CombinedOutput()
				return string(out), cmd.ProcessState.ExitCode()
			}
			if said, code := call(order[0], "test", "run", "trial.toml", "--stages", "prepare,execute"); code != 0 || !strings.Contains(said, "WARNING ajx cannot write and read "+at(".ajx-console")+", so it cannot tell later") {
				t.Fatalf("exit %d\n%s", code, said)
			}
			said, code := call(order[1], "own", "run", "trial.toml")
			other, _ := call(order[0], "own", "run", "trial.toml")
			touch := regexp.MustCompile("first type `touch ([^`]+)`. That holds for one call").FindStringSubmatch(said)
			if _, err := os.Stat(at("did")); code != 2 || err == nil || touch == nil || said != other || strings.Contains(said, "an older ajx") ||
				!strings.Contains(said, "SHOP_DB cannot be compared with how it was when this attempt began") || !strings.Contains(said, "ajx could not write and read `.ajx-console`") {
				t.Fatalf("exit %d, ran %v\n%s\n%s", code, err == nil, said, other)
			}
			os.WriteFile(touch[1], nil, 0o644)
			said, code = call(order[1], "own", "run", "trial.toml", "--stages", "teardown,render")
			did, _ := os.ReadFile(at("did"))
			if _, err := os.Stat(touch[1]); code != 0 || err == nil || string(did) != "check own\ndown own\n" || !strings.Contains(said, "NOTE These commands run as you: [[teardown]] `echo down") || !strings.Contains(said, "[[verify]] `echo check") {
				t.Errorf("after the yes: exit %d, ran %q, the yes is gone: %v\n%s", code, did, err != nil, said)
			}
		})
	}
}

// A [[preflight]] or an environment that failed can have made something, so its cleanup asks in another shell too.
func TestParityCleanupAfterAPreflightAsks(t *testing.T) {
	const preflight = "[[preflight]]\nrun = \"false\"\n"
	const environment = "environment = \"e\"\nauth = \"m\"\n[auth.m]\ntype = \"env\"\nrequired_env = [\"SHOP_DB\"]\n[environments.e]\nbackend = \"local\"\ntools = [{ name = \"t\", argv = [\"false\"], required = true }]\n"
	for _, c := range [][2]string{{"go", preflight}, {"py", preflight}, {"go", environment}, {"py", environment}} {
		which := c[0]
		dir := realpath(t.TempDir())
		at := func(file string) string { return filepath.Join(dir, file) }
		os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
		os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%[1]s/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"true\"]\n"+
			"[[cells]]\nid = \"s\"\nharness = \"w\"\n%[2]s[[teardown]]\nrun = \"echo down $SHOP_DB >> %[1]s/did\"\nlocation = \"host\"\n", dir, c[1])), 0o644)
		call := func(shell string, args ...string) (string, int) {
			args = append([]string{"run", "trial.toml", "--keep-workspace"}, args...)
			cmd := exec.Command(goBin, args...)
			if which == "py" {
				cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
			}
			cmd.Dir, cmd.Env = dir, append(env(), "SHOP_DB="+shell)
			out, _ := cmd.CombinedOutput()
			return string(out), cmd.ProcessState.ExitCode()
		}
		call("test")
		os.Remove(at("did"))
		if c[1] == environment { // it is never prepared again, so a plain run only cleans up
			call("own")
		}
		said, code := call("own", "--stages", "teardown,render")
		if _, err := os.Stat(at("did")); code != 2 || err == nil || !strings.Contains(said, "its cleanup was not run: SHOP_DB has another value") {
			t.Errorf("%s in another shell: exit %d, ran %v\n%s", which, code, err == nil, said)
		}
		said, _ = call("test", "--stages", "teardown,render")
		if _, err := os.Stat(at("did")); err != nil {
			t.Errorf("%s in the same shell: nothing ran\n%s", which, said)
		}
	}
}

// What a call runs of an attempt that began is named before it, whatever stages are typed, and nothing else: a check that was cut, a cleanup that
// was held back, also after its text was changed.
func TestParityWhatIsOwedIsNamed(t *testing.T) {
	const line = "NOTE These commands run as you: "
	for _, which := range []string{"go", "py"} {
		for _, c := range []struct{ name, stages, says string }{
			{"a check was cut", "", "[[verify]] `echo one >> $DID`, `echo two >> $DID`. "},
			{"a check was cut", "narrate", "[[verify]] `echo one >> $DID`, `echo two >> $DID`. "},
			{"a cleanup was held", "", "[[teardown]] `echo old >> $DID`. "},
			{"a cleanup was held", "narrate", "[[teardown]] `echo old >> $DID`. "},
			{"a cleanup was held", "render", "[[teardown]] `echo new >> $DID`. "}, // only cleanup stages go on after a change
			{"all is done", "", ""},
			{"all is done", "render", ""},
		} {
			t.Run(which+" "+c.name+" "+c.stages, func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(file string) string { return filepath.Join(dir, file) }
				os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
				more := "[[verify]]\nname = \"1\"\nrun = \"echo one >> $DID\"\n[[verify]]\nname = \"2\"\nrun = \"echo two >> $DID\"\n"
				if c.name == "a cleanup was held" {
					more += "[[setup]]\nrun = \"test -e %[1]s/ready\"\n[[teardown]]\nrun = \"echo old >> $DID\"\nlocation = \"host\"\n"
				}
				write := func() {
					os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%[1]s/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"true\"]\n"+
						"[[cells]]\nid = \"s\"\nharness = \"w\"\n"+more, dir)), 0o644)
				}
				write()
				call := func(args ...string) string {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, append(env(), "DID="+at("did"))
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				first := []string{"run", "trial.toml", "--keep-workspace"}
				if c.name == "a check was cut" {
					first = append(first, "--stages", "prepare,execute")
				}
				if said := call(first...); !strings.Contains(said, line) {
					t.Fatal(said)
				}
				statePath := at("ajx-reports/p/t/runs/s-r1/state.json")
				data, _ := os.ReadFile(statePath)
				state := map[string]any{}
				json.Unmarshal(data, &state)
				if c.name == "a check was cut" { // as Ctrl-C in the first check leaves it
					stages := state["stages"].(map[string]any)
					stages["verify"] = map[string]any{"status": "interrupted", "at": stages["execute"].(map[string]any)["at"]}
					data, _ = json.Marshal(state)
					os.WriteFile(statePath, data, 0o644)
				}
				if c.name == "a cleanup was held" {
					if c.stages == "render" {
						more = strings.Replace(more, "echo old", "echo new", 1)
						write()
					}
					workspace := state["paths"].(map[string]any)["workspace"].(string)
					os.Chtimes(workspace, time.Time{}, time.Date(2001, 2, 3, 4, 5, 0, 0, time.Local))
				}
				os.Remove(at("did"))
				args := []string{"run", "trial.toml", "--keep-workspace"}
				if c.stages != "" {
					args = append(args, "--stages", c.stages)
				}
				said := call(args...)
				did, _ := os.ReadFile(at("did"))
				named := ""
				if _, rest, ok := strings.Cut(said, line); ok {
					named = rest[:strings.Index(rest, "Which database")]
				}
				if named != c.says || (len(did) > 0) != (c.says != "") {
					t.Errorf("named %q, want %q; ran %q\n%s", named, c.says, did, said)
				}
			})
		}
	}
}

// ajx was killed while its workers were at work, and one attempt has not begun. A call that asks about the killed ones has started nothing, whether
// one attempt runs at a time or two, and with `ajx ci`; where the run began, the same call goes on with all.
func TestParityACallThatAsksHasStartedNothing(t *testing.T) {
	for _, order := range [][2]string{{"go", "py"}, {"py", "go"}, {"go", "ci"}} {
		for _, parallel := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s then %s %d at once", order[0], order[1], parallel), func(t *testing.T) {
				dir := realpath(t.TempDir())
				at := func(file string) string { return filepath.Join(dir, file) }
				os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
				os.WriteFile(at("slow"), nil, 0o644)
				// The cell that has not begun stands first: with one at a time it was started before the question, too.
				os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"%[1]s/ws\"\nparallel = %[2]d\n[task]\nprompt_file = \"task-prompt.md\"\n"+
					"[adapters.w]\nexecute = [\"/bin/sh\", \"-c\", \"echo $AJX_CELL >> %[1]s/began; echo $$ > %[1]s/worker.pid; test ! -e %[1]s/slow || exec sleep 60\"]\n"+
					"[[cells]]\nid = \"new\"\nharness = \"w\"\n[[cells]]\nid = \"a\"\nharness = \"w\"\n[[cells]]\nid = \"b\"\nharness = \"w\"\n[[verify]]\nname = \"w\"\nrun = \"echo $SHOP_DB >> %[1]s/did\"\n", dir, parallel)), 0o644)
				command := func(which, shell string, args ...string) *exec.Cmd {
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, append(env(), shell)
					return cmd
				}
				began := func() int { data, _ := os.ReadFile(at("began")); return strings.Count(string(data), "\n") }
				first := command(order[0], "SHOP_DB=test", "run", "trial.toml", "--cells", "a,b", "--no-synthesis")
				if err := first.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 600 && began() < parallel; i++ {
					time.Sleep(50 * time.Millisecond)
				}
				first.Process.Kill()
				first.Wait()
				if began() != parallel {
					t.Fatalf("%d workers began", began())
				}
				os.Remove(at("slow"))
				again := []string{"run", "trial.toml", "--no-synthesis"}
				if order[1] == "ci" {
					again = []string{"ci", "trial.toml", "--allow-reuse"}
				}
				out, _ := command(order[1], "SHOP_DB=own", again...).CombinedOutput()
				if _, err := os.Stat(at("did")); !strings.Contains(string(out), "-r1: its checks were not run: SHOP_DB has another value") || began() != parallel || err == nil {
					t.Errorf("%d workers more\n%s", began()-parallel, out)
				}
				out, _ = command(order[1], "SHOP_DB=test", again...).CombinedOutput()
				if did, _ := os.ReadFile(at("did")); string(did) != "test\ntest\ntest\n" || began() != 3 {
					t.Errorf("%d workers in all, the checks got %q\n%s", began(), did, out)
				}
			})
		}
	}
}

// One yes is for all attempts of the trial that began before it and differ in the same way, also when each is typed by itself. Many variables are one question.
func TestParityOneYesForAllAttempts(t *testing.T) {
	for _, order := range [][2]string{{"go", "py"}, {"py", "go"}} {
		t.Run(order[0]+" then "+order[1], func(t *testing.T) {
			dir := realpath(t.TempDir())
			at := func(file string) string { return filepath.Join(dir, file) }
			os.WriteFile(at("task-prompt.md"), []byte("x\n"), 0o644)
			os.WriteFile(at("trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%[1]s/ws"
repetitions = 3
[task]
prompt_file = "task-prompt.md"
[adapters.w]
execute = ["/bin/sh", "-c", "true"]
[[cells]]
id = "s"
harness = "w"
[[teardown]]
run = "echo ran >> %[1]s/ran; test -e %[1]s/ready"
location = "host"
`, dir)), 0o644)
			call := func(which string, shell []string, stages string, more ...string) (string, int) {
				args := append([]string{"run", "trial.toml", "--stages", stages}, more...)
				cmd := exec.Command(goBin, args...)
				if which == "py" {
					cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
				}
				cmd.Dir, cmd.Env = dir, append(env(), shell...)
				out, _ := cmd.CombinedOutput()
				return string(out), cmd.ProcessState.ExitCode()
			}
			begun, now := []string{"SHOP_DB_NAME=test", "ZZ=1"}, []string{}
			for i := range 8 {
				begun = append(begun, fmt.Sprintf("A%d=1", i))
			}
			call(order[0], begun, "prepare,execute,teardown")
			os.WriteFile(at("ready"), nil, 0o644)
			ask := func(which string) string {
				said, code := call(which, now, "teardown")
				way := regexp.MustCompile("`touch ([^`]+)`").FindStringSubmatch(said)
				if code != 2 || way == nil || !strings.Contains(said, "SHOP_DB_NAME is not set, and was when this attempt began. These differ too: A0, A1, A2, A3, A4 and 4 more. So") {
					t.Fatalf("exit %d\n%s", code, said)
				}
				return way[1]
			}
			yes := ask(order[1])
			if other := ask(order[0]); other != yes {
				t.Errorf("%s, %s", yes, other)
			}
			os.WriteFile(yes, nil, 0o644)
			call(order[1], now, "teardown", "--runs", "s-r2")
			said, code := call(order[0], now, "teardown")
			if ran, _ := os.ReadFile(at("ran")); code == 2 || strings.Count(string(ran), "ran") != 7 {
				t.Errorf("exit %d, ran %q\n%s", code, ran, said)
			}
			hour := time.Now().Add(-time.Hour) // these begin after it
			os.Chtimes(yes, hour, hour)
			os.RemoveAll(at("ajx-reports"))
			call(order[0], begun, "prepare,execute")
			if other := ask(order[1]); other != yes {
				t.Errorf("%s, %s", yes, other)
			}
			now = []string{"SHOP_DB_NAME=third"} // the yes was for that value alone
			if said, code := call(order[0], now, "teardown"); code != 2 || !strings.Contains(said, "SHOP_DB_NAME has another value") {
				t.Errorf("exit %d\n%s", code, said)
			}
		})
	}
}

// A check that failed without the agent's own key, which the attempt began with,
// is no verdict on the work. With no [[teardown]] it is asked again.
func TestParityCheckWithoutItsKey(t *testing.T) {
	for _, order := range [][2]string{{"go", "py"}, {"py", "go"}} {
		for _, down := range []string{"", "[[teardown]]\nrun = \"true\"\n"} {
			t.Run(order[0]+" "+down, func(t *testing.T) {
				dir, tool := realpath(t.TempDir()), realpath(t.TempDir()) // a file of the project with the key's name would ask first
				os.WriteFile(filepath.Join(tool, "shop.sh"), []byte("test -n \"$OPENAI_API_KEY\"\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "trial.toml"), []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = "%s/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.w]
execute = ["true"]
[auth.k]
type = "openai-api"
[[verify]]
name = "product"
run = "sh %s/shop.sh"
[[verify]]
name = "file"
run = "test -f nothing"
[[cells]]
id = "s"
harness = "w"
auth = "k"
%s`, dir, tool, down)), 0o644)
				call := func(which, key string, stages ...string) string {
					args := append([]string{"run", "trial.toml", "--runs", "s-r1"}, stages...)
					cmd := exec.Command(goBin, args...)
					if which == "py" {
						cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
					}
					cmd.Dir, cmd.Env = dir, env()
					if key != "" {
						cmd.Env = append(cmd.Env, "OPENAI_API_KEY="+key)
					}
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				checks := func() (product, file map[string]any) {
					list, _ := readJSON(filepath.Join(dir, "ajx-reports/p/t/runs/s-r1/verify.json"))["checks"].([]any)
					if len(list) != 2 {
						t.Fatal("no checks")
					}
					return list[0].(map[string]any), list[1].(map[string]any)
				}
				call(order[0], "made-up-1", "--stages", "prepare,execute")
				said := call(order[1], "", "--stages", "verify,teardown")
				product, file := checks()
				if detail := fmt.Sprint(product["detail"]); product["not_made"] != true || !strings.HasPrefix(detail, "could not check: OPENAI_API_KEY was missing") || strings.Contains(detail, "make a new attempt") != (down != "") {
					t.Errorf("%v\n%s", product, said)
				}
				if file["passed"] != false || file["not_made"] == true {
					t.Errorf("a check that only reads: %v", file)
				}
				if down == "" {
					call(order[0], "made-up-1", "--stages", "verify")
					if product, _ = checks(); product["passed"] != true {
						t.Errorf("with the key again: %v", product)
					}
				}
			})
		}
	}
}
