package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestParityASignInWithAMissingVariableStartsNothing: the trial names its Codex
// account by a variable that this shell lacks, and another account is signed in
// in ~/.codex. No call starts, and each command says which variable it is. The
// checks and the cleanup of an attempt that began wait for one that they would
// get too, and go on once it is back; a key that only pays does not hold them.
func TestParityASignInWithAMissingVariableStartsNothing(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	const login = `{"auth_mode":"chatgpt","tokens":{"access_token":"made-up"}}`
	for _, which := range []string{"go", "py"} {
		for name, setting := range map[string]string{"CODEX_HOME": `env = { CODEX_HOME = "${WORK_CODEX}" }`, "codex_home": `codex_home = "${WORK_CODEX}"`,
			"OPENAI_API_KEY": `env = { OPENAI_API_KEY = "${WORK_CODEX}" }`} { // the last one is for the task
			t.Run(which+"/"+name, func(t *testing.T) {
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				at := func(name string) string { return filepath.Join(dir, name) }
				for file, text := range map[string]string{"bin/codex": string(standin), "home/.codex/auth.json": login, "work/auth.json": login, "task-prompt.md": "Make made.txt\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n[reporter]\nharness = \"codex\"\nauth = \"a\"\n" +
						"[auth.a]\ntype = \"codex-chatgpt\"\n" + setting + "\n[[verify]]\nname = \"made\"\nrun = \"test -f made.txt\"\n" +
						"[[setup]]\nname = \"s\"\nrun = \"touch -t 0102030405 .; test ! -e " + at("hold") + " || { touch " + at("began") + "; sleep 60; }\"\n[[teardown]]\nname = \"t\"\nrun = \"echo down >> " + at("down") + "\"\n[[cells]]\nid = \"c\"\nharness = \"codex\"\nauth = \"a\"\n"} {
					if err := os.MkdirAll(filepath.Dir(at(file)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(file), []byte(text), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				command := func(verb string, more ...string) *exec.Cmd {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					_ = os.Remove(at("rec"))
					argv = append(argv, verb, at("trial.toml"))
					for _, one := range more {
						if stages, ok := strings.CutPrefix(one, "STAGES="); ok {
							argv = append(argv, "--stages", stages)
						} else if arg, ok := strings.CutPrefix(one, "ARG="); ok {
							argv = append(argv, arg)
						}
					}
					cmd := exec.Command(argv[0], argv[1:]...)
					cmd.Env = append(append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec")), slices.DeleteFunc(slices.Clone(more), func(one string) bool { return strings.HasPrefix(one, "STAGES=") || strings.HasPrefix(one, "ARG=") })...)
					return cmd
				}
				ajx := func(verb string, more ...string) (code int, out string, calls int) {
					cmd := command(verb, more...)
					text, _ := cmd.CombinedOutput()
					record, _ := os.ReadFile(at("rec"))
					return cmd.ProcessState.ExitCode(), string(text), strings.Count(string(record), "\n")
				}
				says := "auth a has no value for WORK_CODEX, so its calls could use another account, address or setting: set WORK_CODEX, or take " + name + " out of [auth.a]"
				for _, c := range []struct {
					verb string
					code int
				}{{"validate", 0}, {"doctor", 1}, {"run", 2}, {"ci", 4}} {
					if c.verb == "ci" && which == "py" { // the Go CLI alone has it; its line stands in ci-doctor.txt
						continue
					}
					if code, out, calls := ajx(c.verb); code != c.code || calls != 0 || c.verb != "ci" && !strings.Contains(out, says) {
						t.Errorf("%s: exit %d, %d calls, want %d and none, and the line\n%s", c.verb, code, calls, c.code, out)
					}
				}
				if code, out, _ := ajx("run", "STAGES=prepare"); code != 2 || !strings.Contains(out, says) { // the setup would get it too
					t.Errorf("--stages prepare: exit %d\n%s", code, out)
				}
				_ = os.RemoveAll(at("ajx-reports"))

				// The worker is done, the report call failed.
				set := "WORK_CODEX=" + at("work")
				if code, out, calls := ajx("run", set, "AJX_STANDIN_FAIL=codex"); code != 1 || calls != 3 {
					t.Fatalf("exit %d, %d calls\n%s", code, calls, out)
				}
				if _, out, calls := ajx("run"); calls != 0 || strings.Count(out, "extract failed: "+says) != 1 {
					t.Errorf("%d calls after the variable was gone\n%s", calls, out)
				}

				// ajx was killed in the setup.
				_ = os.RemoveAll(at("ajx-reports"))
				if err := os.WriteFile(at("hold"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := command("run", set)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 1200; i++ {
					if _, err = os.Stat(at("began")); err == nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				if err != nil {
					t.Fatal("the setup never began")
				}
				_ = os.Remove(at("hold"))
				_ = os.Remove(at("down"))
				waits := func(what, is, does string, more ...string) {
					t.Helper()
					code, out, calls := ajx("run", more...)
					if _, err := os.Stat(at("down")); code != 2 || calls != 0 || err == nil || !strings.Contains(out, "c-r1: its "+what+is+" not run: auth a has no value for WORK_CODEX, ") {
						t.Errorf("the cleanup did not wait: exit %d, %d calls, %v\n%s", code, calls, err, out)
					}
					if _, out, _ := ajx("status"); !strings.Contains(out, "  WAITS c-r1: its "+what+does+": auth a has no value for WORK_CODEX, ") {
						t.Errorf("status does not say it\n%s", out)
					}
				}
				if held := name == "CODEX_HOME"; held {
					waits("cleanup", " was", " waits")
					_, _, _ = ajx("run", set)
				}
				code, out, calls := ajx("run")
				if down, err := os.ReadFile(at("down")); string(down) != "down\n" || code == 2 || calls != 0 {
					t.Errorf("cleanup: exit %d, %d calls, %v, %q\n%s", code, calls, err, down, out)
				}

				// The checks of a finished worker need no sign-in: they come before a cleanup without the variable.
				_ = os.RemoveAll(at("ajx-reports"))
				if code, out, calls := ajx("run", set, "STAGES=prepare,execute"); code != 0 || calls != 1 {
					t.Fatalf("exit %d, %d calls\n%s", code, calls, out)
				}
				if name == "CODEX_HOME" {
					_ = os.Remove(at("down"))
					waits("checks and its cleanup", " were", " wait", "STAGES=teardown,render")
				} else if _, out, calls = ajx("run", "STAGES=teardown,render"); calls != 0 || strings.Contains(out, "without its checks") {
					t.Errorf("%d calls, and the checks were lost\n%s", calls, out)
				}
				if _, out, _ = ajx("run", set); !strings.Contains(out, "succeeded") {
					t.Errorf("no verdict\n%s", out)
				}

				if name != "CODEX_HOME" { // its checks do not wait, so they come before the cleanup
					return
				}
				// Cleaned up by hand: nothing waits, and no check judges what is left.
				_ = os.RemoveAll(at("ajx-reports"))
				if code, out, _ := ajx("run", set, "STAGES=prepare,execute"); code != 0 {
					t.Fatalf("exit %d\n%s", code, out)
				}
				_ = os.Remove(at("down"))
				if code, out, _ := ajx("run", set, "ARG=--runs", "ARG=c-r1", "STAGES=teardown,render", "ARG=--cleaned-by-hand"); code != 0 || strings.Contains(out, "succeeded") { // also with the variable
					t.Errorf("by hand: exit %d\n%s", code, out)
				}
				_, out, _ = ajx("status")
				_, later, _ := ajx("run", set)
				if _, err := os.Stat(at("down")); err == nil || strings.Contains(out+later, "WAITS") || strings.Contains(later, "succeeded") || strings.Contains(later, "failed\n") {
					t.Errorf("after a cleanup by hand\n%s\n%s", out, later)
				}
			})
		}
	}
}
