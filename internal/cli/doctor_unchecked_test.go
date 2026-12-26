package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// uncheckedChecks lists doctor's unchecked[] as scope:check[:name].
func uncheckedChecks(t *testing.T, out string) string {
	t.Helper()
	var got []string
	for _, u := range util.Maps(decode(t, out)["unchecked"]) {
		row := util.S(u["scope"]) + ":" + util.S(u["check"])
		if name := util.S(u["name"]); name != "" {
			row += ":" + name
		}
		got = append(got, row)
	}
	return strings.Join(got, " ")
}

// A container cell: what only the container can answer is listed, and never
// asked on this machine, where the answer may differ. The image does not
// exist, so the verdict here is NOT READY whether docker is installed or not.
func TestDoctorListsWhatOnlyTheContainerCanAnswer(t *testing.T) {
	offline(t)
	path, marks := offlineDoctorFixture(t, "#!/bin/sh\necho synthetic-v1\n")
	rewrite(t, path, func(text string) string {
		text = strings.Replace(text, "[reporter]\nharness='codex'\nauth='synthetic'\n", "[environments.box]\nbackend='container'\nimage='sha256:"+
			strings.Repeat("a", 64)+"'\n[reporter]\nharness='codex'\nauth='quiet'\n[auth.quiet]\ntype='env'\nenv={CODEX_API_KEY='made-up'}\n", 1)
		text = strings.Replace(text, "id='worker'\n", "id='worker'\nenvironment='box'\n", 1)
		return text + "[[preflight]]\nname='hosted'\nlocation='host'\nrun='/usr/bin/touch " + filepath.Join(marks, "hosted") + "'\n"
	})
	code, out, diagnostic := run(t, "doctor", path, "--json")
	if want := "worker:harness:codex worker:model_identity worker:task_identity worker:preflight:reach"; code != 1 || uncheckedChecks(t, out) != want {
		t.Fatalf("exit %d, unchecked %q, want %q\n%s%s", code, uncheckedChecks(t, out), want, out, diagnostic)
	}
	if left, _ := os.ReadDir(marks); len(left) != 1 || left[0].Name() != "hosted" {
		t.Fatalf("only the host-located preflight can be made here: %v", left)
	}
	if text := strings.Join(util.Strings(decode(t, out)["lines"]), "\n"); !strings.Contains(text, "\n    preflight hosted: ok") ||
		!strings.Contains(text, "WARNING NOT CHECKED worker: preflight reach. It runs inside the container") {
		t.Fatal(text)
	}
}

// Without an identity_cmd nobody asked the container either.
func TestDoctorLeavesASignInWithoutACommandOpenInAContainer(t *testing.T) {
	offline(t)
	path := headlessDoctorFixture(t, `['no-such']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	rewrite(t, path, func(text string) string {
		text = strings.Replace(text, "identity_cmd=['no-such']\n", "[adapters.mine]\nexecute=['mine-agent']\n[environments.box]\nbackend='container'\nimage='sha256:"+
			strings.Repeat("a", 64)+"'\n", 1)
		return strings.Replace(text, "id='worker'\nharness='codex'\n", "id='worker'\nharness='mine'\nenvironment='box'\n", 1)
	})
	_, out, _ := run(t, "doctor", path, "--json")
	if got := uncheckedChecks(t, out); !strings.Contains(got, "worker:model_identity") {
		t.Fatalf("unchecked %q\n%s", got, out)
	}
}

func TestDoctorNotFullyCheckedIsNotReadyInJSON(t *testing.T) {
	offline(t)
	path := headlessDoctorFixture(t, `['ajx-no-such-program']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	rewrite(t, path, func(text string) string {
		text = strings.Replace(text, "[reporter]\nharness='codex'\nauth='synthetic'\n", "[environments.here]\nbackend='local'\n[reporter]\nharness='codex'\nauth='quiet'\n[auth.quiet]\ntype='env'\nenv={CODEX_API_KEY='made-up'}\n", 1)
		return strings.Replace(text, "id='worker'\n", "id='worker'\nenvironment='here'\nenv={PATH='"+filepath.Dir(path)+":/usr/bin:/bin'}\n", 1)
	})
	code, out, diagnostic := run(t, "doctor", path, "--json")
	doc := decode(t, out)
	if ready, there := doc["ready"]; code != doctorUnchecked || !there || ready != nil || doc["exit_code"] != float64(doctorUnchecked) ||
		uncheckedChecks(t, out) != "worker:model_identity" {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
}

// A stop during doctor, or during a run's prepare, takes the program that
// hangs there along, with a child of its own.
func TestAStopTakesAHungProbeAlong(t *testing.T) {
	const quick = "['/bin/sh','-c','echo me']"
	for _, command := range []string{"doctor", "run"} {
		for _, where := range []string{"identity", "version", "preflight", "shell startup"} {
			for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
				t.Run(fmt.Sprintf("%s/%s/%s", command, where, sig), func(t *testing.T) {
					offline(t)
					pids := filepath.Join(t.TempDir(), "pids")
					hang := "echo $$ > " + pids + "; sleep 120 & echo $! >> " + pids + "; wait"
					identity, version := quick, "echo synthetic-v1"
					switch where {
					case "identity":
						identity = "['/bin/sh','-c','" + hang + "']"
					case "version":
						version = hang
					}
					path := headlessDoctorFixture(t, identity, "#!/bin/sh\n"+version+"\n", "", "")
					rewrite(t, path, func(text string) string { // the reporter has nothing to ask, so the cell is asked
						text = strings.Replace(text, "[reporter]\nharness='codex'\nauth='synthetic'\n", "[reporter]\nharness='codex'\nauth='quiet'\n[auth.quiet]\ntype='env'\nenv={CODEX_API_KEY='made-up'}\n", 1)
						if where == "preflight" {
							text += "[[preflight]]\nname='reach'\nrun='" + hang + "'\n"
						}
						return text
					})
					if where == "shell startup" {
						if _, err := os.Stat("/bin/bash"); err != nil {
							t.Skip("no bash")
						}
						rc := filepath.Join(t.TempDir(), "rc")
						if err := os.WriteFile(rc, []byte(hang+"\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						t.Setenv("SHELL", "/bin/bash")
						t.Setenv("BASH_ENV", rc)
					}
					var started []int
					var stopped time.Time // a slow machine can take long to start the program: only the stop is timed
					sent := make(chan error, 1)
					go func() {
						for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
							data, _ := os.ReadFile(pids)
							var a, b int
							if n, _ := fmt.Sscan(string(data), &a, &b); n == 2 && strings.HasSuffix(string(data), "\n") {
								started, stopped = []int{a, b}, time.Now()
								sent <- syscall.Kill(os.Getpid(), sig) // the command under test runs in this process
								return
							}
						}
						sent <- fmt.Errorf("the program never started")
					}()
					begun := time.Now()
					code, text, diagnostic := run(t, command, path)
					if err := <-sent; err != nil {
						t.Fatalf("%v\n%d %s%s", err, code, text, diagnostic)
					}
					want := 130
					if command == "doctor" {
						want = 128 + int(sig)
					}
					if took := time.Since(stopped); code != want || took > 15*time.Second {
						t.Errorf("exit %d %s after the signal, want %d soon (the program began after %s)\n%s%s", code, took, want, stopped.Sub(begun), text, diagnostic)
					}
					if command == "doctor" && strings.Contains(text, "READY") {
						t.Errorf("a stopped doctor gave a verdict:\n%s", text)
					}
					for _, pid := range started {
						gone := false
						for i := 0; i < 100 && !gone; i++ {
							if gone = syscall.Kill(pid, 0) == syscall.ESRCH; !gone {
								time.Sleep(50 * time.Millisecond)
							}
						}
						if !gone {
							_ = syscall.Kill(pid, syscall.SIGKILL)
							t.Errorf("process %d of the hung program was left running", pid)
						}
					}
				})
			}
		}
	}
}

// A command can leave a read-only folder in the fresh home it is given.
func TestDoctorRemovesItsScratchFolderAlsoWhenACommandMadeItReadOnly(t *testing.T) {
	offline(t)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	path := headlessDoctorFixture(t, `['/bin/sh','-c','mkdir $HOME/mod && touch $HOME/mod/f && chmod 500 $HOME/mod && echo me']`,
		"#!/bin/sh\necho synthetic-v1\n", "/var/tmp", "")
	rewrite(t, path, func(text string) string {
		text = strings.Replace(text, "[reporter]\nharness='codex'\nauth='synthetic'\n", "[environments.here]\nbackend='local'\n[reporter]\nharness='codex'\nauth='quiet'\n[auth.quiet]\ntype='env'\nenv={CODEX_API_KEY='made-up'}\n", 1)
		return strings.Replace(text, "id='worker'\n", "id='worker'\nenvironment='here'\nenv={PATH='"+filepath.Dir(path)+":/usr/bin:/bin'}\n", 1)
	})
	if code, out, diagnostic := run(t, "doctor", path); code != 0 {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
	if left, _ := os.ReadDir(scratch); len(left) != 0 {
		t.Fatalf("doctor left %v", left)
	}
}

// The docker runner's worker signs in inside its container: a sign-in that
// works on this machine says nothing about it.
func TestDoctorDoesNotTakeThisMachineForTheDockerRunner(t *testing.T) {
	offline(t)
	path := headlessDoctorFixture(t, `['/bin/sh','-c','echo me']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	rewrite(t, path, func(text string) string {
		return strings.Replace(text, "[reporter]\n", "[runner]\ntype='docker'\nimage='example/none:1'\n[reporter]\n", 1)
	})
	docker := "#!/bin/sh\n[ \"$1\" = ps ] || [ \"$1 $2\" = 'image inspect' ]\n" // it answers; nothing else is asked of it
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "docker"), []byte(docker), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := run(t, "doctor", path, "--json")
	if code != doctorUnchecked || uncheckedChecks(t, out) != "worker:model_identity worker:harness:codex" {
		t.Fatalf("%d %s %s", code, out, diagnostic)
	}
}

// What a [[preflight]] makes under $AJX_RUN_TOKEN only the cleanup of an attempt removes, so doctor leaves it to the run.
func TestDoctorLeavesAPreflightThatUsesTheRunTokenToTheRun(t *testing.T) {
	offline(t)
	made, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	path := headlessDoctorFixture(t, `['/bin/sh','-c','echo me']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	for _, dir := range []string{home, filepath.Join(home, "tools"), filepath.Dir(path)} {
		_ = os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, "pre.sh"), []byte("mkdir \"$1/script-$AJX_RUN_TOKEN\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pre := func(name, run string) string { return "[[preflight]]\nname='" + name + "'\nrun='" + run + "'\n" }
	rewrite(t, path, func(text string) string {
		return text + pre("early", "exit 0") + pre("looks", `cd "$AJX_TRIAL_DIR" && test -f pre.sh`) + pre("makes", `mkdir "`+made+`/$AJX_RUN_TOKEN"`) + pre("script", `sh "$AJX_TRIAL_DIR/pre.sh" "`+made+`"`) +
			pre("home", `sh ~/pre.sh "`+made+`"`) + pre("folder", `cd "$HOME" && sh pre.sh "`+made+`"`) + pre("program", `cd ~ && cd tools && nice sh pre.sh "`+made+`"`) + pre("needs", `test -n "$(ls "`+made+`")"`) + pre("plain", "true") + "[[teardown]]\nrun='touch \"" + made + "/teardown\"'\n"
	})
	check := func(late bool) {
		t.Helper()
		code, out, diagnostic := run(t, "doctor", path, "--json")
		text := strings.Join(util.Strings(decode(t, out)["lines"]), "\n")
		if code != doctorUnchecked || decode(t, out)["ready"] != nil || strings.Contains(text, "\nREADY") || strings.Count(uncheckedChecks(t, out), ":preflight:") != 6 ||
			!strings.Contains(text, ": preflight makes. Its text, or that of a file that it names, has $AJX_RUN_TOKEN") || !strings.Contains(text, ": preflight script. Its text, or that of a file") ||
			!strings.Contains(text, ": preflight needs. It failed here (exit 1), but an earlier preflight, which has $AJX_RUN_TOKEN, runs first") ||
			!strings.Contains(text, "preflight early: ok") || !strings.Contains(text, "preflight looks: ok") || !strings.Contains(text, "preflight plain: ok") || strings.Contains(text, "There are several cells") != late {
			t.Fatalf("%d %s %s", code, out, diagnostic)
		}
		if left, _ := os.ReadDir(made); len(left) != 0 {
			t.Fatalf("doctor made %v", left)
		}
	}
	check(false)
	rewrite(t, path, func(text string) string {
		return text + "[[cells]]\nid='second'\nharness='codex'\nauth='synthetic'\n"
	})
	check(true)
}
