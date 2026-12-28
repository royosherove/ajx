package parity

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityAnAttemptIsFinishedAfterAStartingFileChanged: the report call failed and the same command is typed again, but a
// starting file changed meanwhile (a dev server writes its cache). The attempt has its own copy, so it is finished, with no
// second worker. What the refusal protects stays: a new attempt, a finished one, the files a check reads, the settings.
func TestParityAnAttemptIsFinishedAfterAStartingFileChanged(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const refused, noted = "are older than these changes: ", "NOTE Starting files changed since: "
	const inside, beside = "../..", "fixture" // the trial lies in the project, or the starting files beside the trial
	for _, c := range []struct {
		name, fixture, check, toml string
		change                     func(t *testing.T, proj, trial string)
		first, args                []string // of the first command, which cannot reach the reporter, and of the second
		ends                       bool
		want                       string
	}{
		{name: "changed", fixture: inside, ends: true, want: noted + "../../.next/cache/a (changed)"},
		{name: "beside the trial", fixture: beside, ends: true, want: noted + "fixture/.next/cache/a (changed)"},
		{name: "new and gone and a secret", fixture: inside, ends: true, want: noted, change: func(t *testing.T, proj, _ string) {
			write(t, filepath.Join(proj, "dist", "new.js"), "n\n")
			write(t, filepath.Join(proj, "src", "b.txt"), "n\n")
			write(t, filepath.Join(proj, ".env"), "TOKEN=other\n")
			if err := os.RemoveAll(filepath.Join(proj, ".next")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "2000 files", fixture: inside, ends: true, want: " and 1995 more", change: func(t *testing.T, proj, _ string) {
			for i := range 2000 {
				write(t, filepath.Join(proj, "src", fmt.Sprint(i)), "n\n")
			}
		}},
		{name: "a check that reads the copy", fixture: inside, check: "test -f made.txt && test -f src/a.txt", ends: true, want: noted + "../../src/a.txt", change: func(t *testing.T, proj, _ string) {
			write(t, filepath.Join(proj, "src", "a.txt"), "other\n")
		}, first: []string{"--stages", "prepare,execute"}},
		{name: "a check that reads the first place", fixture: inside, check: `test -f made.txt && test -f "$AJX_TRIAL_DIR/../../src/a.txt"`, want: refused + "../../src/a.txt", change: func(t *testing.T, proj, _ string) {
			write(t, filepath.Join(proj, "src", "a.txt"), "other\n")
		}, first: []string{"--stages", "prepare,execute"}},
		{name: "a check in odd words", fixture: inside, check: `test -f made.txt && cd "$AJX_TRIAL_DIR/.." && test -f ../src/a.txt`, want: refused, first: []string{"--stages", "prepare,execute"}},
		{name: "a script that looks further", fixture: inside, check: `test -f made.txt && sh "$AJX_TRIAL_DIR/up.sh"`, want: refused, first: []string{"--stages", "prepare,execute"}},
		{name: "a path in env", fixture: inside, toml: "[env]\nSHOP = \"SHOPDIR\"\n", check: `test -f made.txt && test -f "$SHOP/src/a.txt"`, want: refused, first: []string{"--stages", "prepare,execute"}},
		{name: "a file that another program runs", fixture: inside, check: `test -f made.txt && awk -f "$AJX_TRIAL_DIR/up.sh" /dev/null`, want: refused, first: []string{"--stages", "prepare,execute"}},
		{name: "a script of the trial", fixture: inside, check: `test -f made.txt && sh "$AJX_TRIAL_DIR/own.sh" && go() { true ./...; } && go`, ends: true, want: noted, first: []string{"--stages", "prepare,execute"}},
		{name: "a script that names the folder", fixture: beside, check: `test -f made.txt && sh "$AJX_TRIAL_DIR/named.sh"`, want: refused, first: []string{"--stages", "prepare,execute"}},
		{name: "one more save", fixture: inside, toml: "repetitions = 2\n", check: `test -f made.txt && sleep 0.1 && echo 3 > "$(cat WHERE)"`, first: []string{"--runs", "c-r1", "--stages", "prepare,execute"}, args: []string{"--runs", "c-r1"}, ends: true, want: noted},
		{name: "that check was made", fixture: inside, check: `test -f made.txt && test -f "$AJX_TRIAL_DIR/../../src/a.txt"`, ends: true, want: noted + "../../src/a.txt", change: func(t *testing.T, proj, _ string) {
			write(t, filepath.Join(proj, "src", "a.txt"), "other\n")
		}},
		{name: "a file of the checks too", fixture: inside, want: refused, change: func(t *testing.T, proj, trial string) {
			write(t, filepath.Join(proj, ".next", "cache", "a"), "2\n")
			write(t, filepath.Join(trial, "want.csv"), "other\n")
		}},
		{name: "a check in trial.toml", fixture: inside, want: "verification, setup, preflight, teardown or task inputs changed", change: func(t *testing.T, proj, trial string) {
			write(t, filepath.Join(proj, ".next", "cache", "a"), "2\n")
			text, _ := os.ReadFile(filepath.Join(trial, "trial.toml"))
			write(t, filepath.Join(trial, "trial.toml"), strings.Replace(string(text), "test -f made.txt", "test -s made.txt", 1))
		}},
		{name: "the folder is gone", fixture: beside, want: "make an empty one there, and the same command finishes that attempt", change: func(t *testing.T, _, trial string) {
			if err := os.RemoveAll(filepath.Join(trial, beside)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an empty folder is there", fixture: beside, ends: true, want: noted + "fixture/.env (gone), fixture/.next/cache/a (gone)", change: func(t *testing.T, _, trial string) {
			if err := os.RemoveAll(filepath.Join(trial, beside)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(trial, beside), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an attempt to start", fixture: inside, toml: "repetitions = 2\n", first: []string{"--runs", "c-r1"}, want: " can be finished as it is: `ajx run TRIAL --runs c-r1`"},
		{name: "that one alone", fixture: inside, toml: "repetitions = 2\n", first: []string{"--runs", "c-r1"}, args: []string{"--runs", "c-r1"}, ends: true, want: noted},
		{name: "a cleanup makes the checks first", fixture: inside, first: []string{"--stages", "prepare,execute"}, args: []string{"--stages", "teardown,render"}, ends: true, want: "the checks come first"},
	} {
		for _, which := range []string{"go", "py", "go then py", "py then go"} {
			t.Run(c.name+"/"+which, func(t *testing.T) {
				if strings.Contains(which, "then") && c.name != "changed" {
					t.Skip("one case is enough")
				}
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				proj, trial := filepath.Join(dir, "my shop"), filepath.Join(dir, "my shop", "trials", "t")
				files := map[string]string{filepath.Join(dir, "bin", "claude"): strings.Replace(string(standin), `os.environ.get("AJX_STANDIN_FAIL") == NAME`, fmt.Sprintf("os.path.exists(%q)", filepath.Join(dir, "fail")), 1), // no variable: ajx asks about each that differs
					filepath.Join(dir, "home", "x"): "", filepath.Join(trial, "task.md"): "Make made.txt\n", filepath.Join(trial, "want.csv"): "1\n",
					filepath.Join(trial, "up.sh"): `test -f "$(dirname "$0")/../../src/a.txt"`, filepath.Join(trial, "own.sh"): `test -f "$(dirname "$0")/want.csv"`, filepath.Join(trial, "named.sh"): `test -f "${0%/*}/fixture/src/a.txt"`,
					filepath.Join(dir, "where"): filepath.Join(proj, ".next", "cache", "a"),
					filepath.Join(trial, "trial.toml"): fmt.Sprintf("[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = %q\noutput_dir = \"ajx-reports\"\n%s[task]\nprompt_file = \"task.md\"\nfixture_dir = %q\n[reporter]\nharness = \"claude-code\"\n"+
						"[[verify]]\nname = \"made\"\nrun = '''%s'''\n[[teardown]]\nrun = \"true\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n", filepath.Join(dir, "ws"), strings.Replace(c.toml, "SHOPDIR", proj, 1), c.fixture, strings.Replace(util.OrStr(c.check, "test -f made.txt"), "WHERE", dir+"/where", 1))}
				for file, text := range map[string]string{".next/cache/a": "1\n", "src/a.txt": "a\n", ".env": "TOKEN=x\n"} {
					files[filepath.Join(trial, c.fixture, file)] = text
				}
				for file, text := range files {
					write(t, file, text)
				}
				ajx := func(which string, fail bool, args ...string) (string, int) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(argv[1:], args...)...)
					cmd.Env = append(env(), "HOME="+filepath.Join(dir, "home"), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+filepath.Join(dir, "rec"))
					if fail {
						write(t, filepath.Join(dir, "fail"), "")
						defer os.Remove(filepath.Join(dir, "fail"))
					}
					out, _ := cmd.CombinedOutput()
					return string(out), cmd.ProcessState.ExitCode()
				}
				one, two, both := strings.Cut(which, " then ")
				if !both {
					two = one
				}
				toml := filepath.Join(trial, "trial.toml")
				if out, _ := ajx(one, true, append([]string{"run", toml}, c.first...)...); !strings.Contains(out, "c-r1") {
					t.Fatal(out)
				}
				if c.change != nil {
					c.change(t, proj, trial)
				} else {
					write(t, filepath.Join(trial, c.fixture, ".next", "cache", "a"), "2\n")
				}
				if c.name == "a check that reads the copy" { // whoever starts it from the console hears of the change before
					if said, _ := ajx(two, false, "console", "since", toml); !strings.Contains(said, `"blocker": null`) || !strings.Contains(said, "Starting files changed since: ../../src/a.txt (changed)") {
						t.Error(said)
					}
				}
				out, code := ajx(two, false, append([]string{"run", toml}, c.args...)...)
				want := strings.Replace(c.want, "TRIAL", util.ShellQuote(toml), 1)
				if (code != 2) != c.ends || !strings.Contains(out, want) {
					t.Fatalf("exit %d, want %q in\n%s", code, want, out)
				}
				rec, _ := os.ReadFile(filepath.Join(dir, "rec"))
				if n := strings.Count(string(rec), `"prompt": "Make made.txt`); n != 1 {
					t.Errorf("%d workers", n)
				}
				if !c.ends {
					return
				}
				if status := util.S(util.ReadMap(filepath.Join(trial, "ajx-reports", "runs", "c-r1", "asks.json"))["extraction_status"]); status != "ok" && len(c.args) != 2 || !strings.Contains(out, "succeeded") {
					t.Errorf("asks %q\n%s", status, out)
				}
				if said, _ := ajx(two, false, "status", toml); !strings.Contains(said, "CHANGED SINCE THESE RUNS: ") {
					t.Error(said)
				}
				if c.name == "one more save" { // it stays the change that it was: no new attempt begins from other files
					if out, code := ajx(two, false, "run", toml); code != 2 || !strings.Contains(out, refused) {
						t.Errorf("exit %d\n%s", code, out)
					}
					// Put back, and written by the second attempt's own check: that is no change of the person.
					write(t, filepath.Join(proj, ".next", "cache", "a"), "1\n")
					for range 2 {
						if out, code := ajx(two, false, "run", toml); code == 2 {
							t.Errorf("exit %d\n%s", code, out)
						}
					}
				}
				if len(c.args) > 0 {
					return
				}
				if out, code := ajx(two, false, "run", toml); code != 2 || !strings.Contains(out, refused) || strings.Contains(out, "can be finished") {
					t.Errorf("a finished attempt: exit %d\n%s", code, out)
				}
			})
		}
	}
}

// TestParityCIFinishesAndDoesNotPassOlderFiles: the gate asks about today's files, so an attempt that is finished with the ones
// that it began with is no pass.
func TestParityCIFinishesAndDoesNotPassOlderFiles(t *testing.T) {
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	for file, text := range map[string]string{"bin/claude": string(standin), "home/x": "", "proj/src/a.txt": "1\n", "proj/trials/t/task.md": "Make made.txt\n",
		"proj/trials/t/trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\noutput_dir = \"own\"\n[task]\nprompt_file = \"task.md\"\nfixture_dir = \"../..\"\n[reporter]\nharness = \"claude-code\"\n" +
			"[[verify]]\nname = \"made\"\nrun = \"test -f made.txt\"\n[[cells]]\nid = \"c\"\nharness = \"claude-code\"\n"} {
		if err := os.MkdirAll(filepath.Dir(at(file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(file), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for i, fail := range []string{"AJX_STANDIN_FAIL=claude", ""} {
		cmd := exec.Command(goBin, "ci", at("proj/trials/t/trial.toml"), "--output", at("out"), "--allow-reuse", "--skip-doctor")
		cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"), fail)
		out, _ := cmd.CombinedOutput()
		if i == 0 {
			if err := os.WriteFile(at("proj/src/a.txt"), []byte("2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		result := util.Compact(util.ReadMap(at("out/ci-result.json")))
		if cmd.ProcessState.ExitCode() != 4 || !strings.Contains(result, "Their verdict is not about today's files") || !strings.Contains(string(out), "NOTE Starting files changed since: ") {
			t.Errorf("exit %d\n%s\n%s", cmd.ProcessState.ExitCode(), out, result)
		}
	}
	if junit, _ := os.ReadFile(at("out/junit.xml")); !strings.Contains(string(junit), `<error type="inputs_changed"`) {
		t.Error(string(junit))
	}
	rec, _ := os.ReadFile(at("rec"))
	if n := strings.Count(string(rec), `"prompt": "Make made.txt`); n != 1 {
		t.Errorf("%d workers", n)
	}
}
