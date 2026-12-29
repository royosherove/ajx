package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParityAnEmptyNamedKeyStartsNothing: the trial names a key, this shell has
// no value for it and has a token that would pay. Nothing starts. An attempt that
// began is cleaned up without the key, and no report call is made. The type
// alone, with key and token in the shell, starts and says that the token pays.
func TestParityAnEmptyNamedKeyStartsNothing(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	const says = "auth a has no value for MY_KEY, so its calls could use another account, address or setting: set MY_KEY, or take ANTHROPIC_API_KEY out of [auth.a]"
	const token = "WARNING auth anthropic-api: ANTHROPIC_AUTH_TOKEN in your shell pays, not ANTHROPIC_API_KEY, because Claude Code takes the token first. To pay with the key, write "
	for _, which := range []string{"go", "py"} {
		t.Run(which, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			at := func(name string) string { return filepath.Join(dir, name) }
			write := func(name, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			trial := func(use string) string {
				return "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n[reporter]\nharness = \"claude-code\"\nauth = \"" + use + "\"\n" +
					"[auth.a]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${MY_KEY}\" }\n[[verify]]\nname = \"made\"\nrun = \"test -f made.txt\"\n" +
					"[[setup]]\nname = \"s\"\nrun = \"touch -t 0102030405 .; test ! -e " + at("hold") + " || { touch " + at("began") + "; sleep 60; }\"\n[[teardown]]\nname = \"t\"\nrun = \"echo down >> " + at("down") + "\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\nauth = \"" + use + "\"\n"
			}
			write("bin/claude", string(standin))
			write("home/x", "")
			write("standin/x", "")
			write("task-prompt.md", "Make made.txt\n")
			write("trial.toml", trial("a"))
			command := func(names ...string) *exec.Cmd {
				argv := []string{goBin}
				if which == "py" {
					argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
				}
				_ = os.Remove(at("rec"))
				cmd := exec.Command(argv[0], append(argv[1:], "run", at("trial.toml"))...)
				cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"))
				for _, name := range names {
					name, value, _ := strings.Cut(name, "=")
					if value == "" {
						value = "made-up " + name
					}
					cmd.Env = append(cmd.Env, name+"="+value)
				}
				return cmd
			}
			begin := func(names ...string) *exec.Cmd { // up to the file began
				t.Helper()
				_ = os.Remove(at("began"))
				write("hold", "")
				cmd := command(names...)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 1200; i++ {
					if _, err := os.Stat(at("began")); err == nil {
						return cmd
					}
					time.Sleep(50 * time.Millisecond)
				}
				_ = cmd.Process.Kill()
				t.Fatal("the held step never began")
				return nil
			}
			ajx := func(names ...string) (code int, out string, calls [][]string) {
				t.Helper()
				cmd := command(names...)
				text, _ := cmd.CombinedOutput()
				record, _ := os.ReadFile(at("rec"))
				for _, line := range strings.Split(strings.TrimSpace(string(record)), "\n") {
					var call struct{ Env []string }
					if json.Unmarshal([]byte(line), &call) == nil {
						calls = append(calls, call.Env)
					}
				}
				return cmd.ProcessState.ExitCode(), string(text), calls
			}
			code, out, calls := ajx("ANTHROPIC_AUTH_TOKEN")
			if code != 2 || len(calls) != 0 || strings.Count(out, says) != 1 {
				t.Fatalf("exit %d, %d calls, want 2 and none, and the line once\n%s", code, len(calls), out)
			}
			if _, err := os.Stat(at("ajx-reports")); err == nil {
				t.Error("the refused run left an output folder")
			}

			// The worker is done, the report call failed.
			if code, out, calls = ajx("MY_KEY", "ANTHROPIC_AUTH_TOKEN", "AJX_STANDIN_FAIL=claude"); code != 1 || len(calls) != 3 {
				t.Fatalf("exit %d, %d calls\n%s", code, len(calls), out)
			}
			if _, out, calls = ajx("ANTHROPIC_AUTH_TOKEN"); len(calls) != 0 || strings.Count(out, "extract failed: "+says) != 1 {
				t.Errorf("%d calls after the key was gone\n%s", len(calls), out)
			}
			// ajx was killed in the setup.
			_ = os.RemoveAll(at("ajx-reports"))
			killed := begin("MY_KEY", "ANTHROPIC_AUTH_TOKEN") // a token that is new in the second shell would be asked about first
			_ = killed.Process.Kill()
			_ = killed.Wait()
			_ = os.Remove(at("hold"))
			_ = os.Remove(at("down"))
			if code, out, calls = ajx("ANTHROPIC_AUTH_TOKEN"); code == 2 || len(calls) != 0 {
				t.Errorf("cleanup: exit %d, %d calls\n%s", code, len(calls), out)
			}
			if _, err := os.Stat(at("down")); err != nil {
				t.Errorf("no cleanup without the key\n%s", out)
			}

			// Ctrl-C while the agent tells its journey, then a terminal without the key.
			_ = os.RemoveAll(at("ajx-reports"))
			write("trial.toml", strings.Replace(trial("a"), at("hold"), at("no"), 1))
			_ = os.Rename(at("bin/claude"), at("standin/claude"))
			write("bin/claude", "#!/bin/sh\ncase \"$*\" in *--resume*) [ -e '"+at("hold")+"' ] && { touch '"+at("began")+"'; exec sleep 60; };; esac\nexec '"+at("standin/claude")+"' \"$@\"\n")
			stopped := begin("MY_KEY")
			_ = stopped.Process.Signal(os.Interrupt)
			_ = stopped.Wait()
			_ = os.Remove(at("hold"))
			if _, out, calls = ajx("ANTHROPIC_AUTH_TOKEN"); len(calls) != 0 || !strings.Contains(out, says) {
				t.Errorf("after a stop in the journey: %d calls\n%s", len(calls), out)
			}
			if _, out, calls = ajx("MY_KEY"); len(calls) != 2 {
				t.Errorf("with the key again: %d calls, want the journey and the asks\n%s", len(calls), out)
			}

			_ = os.RemoveAll(at("ajx-reports"))
			write("trial.toml", trial("anthropic-api"))
			if code, out, calls = ajx("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"); code != 0 || len(calls) != 3 || strings.Count(out, token) != 1 {
				t.Errorf("the type alone: exit %d, %d calls, and the line once\n%s", code, len(calls), out)
			}
			_ = os.RemoveAll(at("ajx-reports"))
			if code, out, calls = ajx("ANTHROPIC_AUTH_TOKEN"); code != 0 || len(calls) != 3 || strings.Contains(out, token) {
				t.Errorf("the token alone: exit %d, %d calls, and no line\n%s", code, len(calls), out)
			}
		})
	}
}
