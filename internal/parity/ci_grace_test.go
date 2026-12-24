package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// graceTrial writes a trial whose worker and teardown note their pids, and a
// PATH with a made-up codex and this ajx.
func graceTrial(t *testing.T, worker, teardown string) (at func(string) string, environ []string) {
	t.Helper()
	dir := realpath(t.TempDir())
	at = func(name string) string { return filepath.Join(dir, name) }
	for name, text := range map[string]string{
		"task-prompt.md": "x\n",
		"bin/codex": `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in (fake)"; exit 0; }
cat > /dev/null
echo '{"type":"thread.started","thread_id":"th-1"}'
` + strings.ReplaceAll(worker, "$HERE", dir) + `
cat <<'SAID'
{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"{\"asks\": [], \"journey_errata\": [], \"strengths\": [], \"gates\": [], \"no_obstacles_observed\": true}"}}
SAID
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`,
		"trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("ws") + `"
[env]
HERE = "` + dir + `"
[task]
prompt_file = "task-prompt.md"
[[verify]]
run = "true"
[[teardown]]
run = '''` + teardown + `'''
[[cells]]
id = "c"
harness = "codex"
`} {
		if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(goBin, at("bin/ajx")); err != nil {
		t.Fatal(err)
	}
	for _, line := range env() {
		if strings.HasPrefix(line, "PATH=") {
			line = "PATH=" + at("bin") + ":" + strings.TrimPrefix(line, "PATH=")
		}
		environ = append(environ, line)
	}
	return at, environ
}

func pidIn(path string) int {
	for i := 0; i < 300; i++ {
		if data, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(data), "\n") {
			pid, _ := strconv.Atoi(strings.Fields(string(data))[0])
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	return 0
}

// TestParityCIGraceLeavesNothingRunning: `ajx ci` ends at its grace time only when
// the agent and the cleanup command it started have ended, it says that the
// cleanup is not finished, and the command it prints finishes it, once. (The
// Python CLI has no ci.)
func TestParityCIGraceLeavesNothingRunning(t *testing.T) {
	const deaf = `test -e "$HERE/pid" || { trap "" TERM INT HUP; echo $$ > "$HERE/pid"; while :; do sleep 0.2; done; }` // once: a report call uses it too
	for _, c := range []struct{ name, teardown, grace string }{
		{"grace 0", `echo ran >> "$HERE/cleaned"`, "0"},
		{"grace 3 ends in the teardown", `test -e "$HERE/teardown" || { trap "" TERM INT HUP; echo $$ > "$HERE/teardown"; while :; do sleep 0.2; done; }; echo ran >> "$HERE/cleaned"`, "3"},
		{"grace 3 ends in a teardown with a process group of its own", `test -e "$HERE/teardown" || { set -m; sh -c 'trap "" TERM INT HUP; echo $$ > "$HERE/teardown"; while :; do sleep 0.2; done' & wait; }; echo ran >> "$HERE/cleaned"`, "3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			at, environ := graceTrial(t, deaf, c.teardown)
			var said strings.Builder
			ci := exec.Command(goBin, "ci", "trial.toml", "--output", "res out", "--skip-doctor", "--no-synthesis", "--timeout-grace", c.grace)
			ci.Dir, ci.Env, ci.Stdout, ci.Stderr = at(""), environ, &said, &said
			ci.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := ci.Start(); err != nil {
				t.Fatal(err)
			}
			pid := pidIn(at("pid"))
			if pid == 0 {
				_ = ci.Process.Kill()
				_ = ci.Wait()
				t.Fatalf("nothing started:\n%s", said.String())
			}
			_ = ci.Process.Signal(syscall.SIGTERM)
			if code := endsWithin(t, ci, 60*time.Second, c.name); code != 130 {
				t.Fatalf("exit %d\n%s", code, said.String())
			}
			pids := []int{pid}
			if c.grace != "0" {
				pids = append(pids, pidIn(at("teardown")))
			}
			for _, pid := range pids {
				if syscall.Kill(pid, 0) == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatalf("%d of %v still runs after ajx ci ended:\n%s", pid, pids, said.String())
				}
			}
			again := regexp.MustCompile("`(ajx ci [^`]+)`").FindStringSubmatch(said.String())
			if again == nil || !strings.Contains(said.String(), "cleanup_not_confirmed: c-r1: its cleanup ") || strings.Contains(said.String(), "may still run") {
				t.Fatalf("said:\n%s", said.String())
			}
			rerun := exec.Command("/bin/sh", "-c", again[1])
			rerun.Dir, rerun.Env = at(""), environ
			text, _ := rerun.CombinedOutput()
			cleaned, _ := os.ReadFile(at("cleaned"))
			if state := util.ReadMap(at("res out/runs/c-r1/state.json")); string(cleaned) != "ran\n" || util.S(util.Get(state, "teardown", "status")) != "ok" {
				t.Fatalf("cleanup ran %q\n%s", cleaned, text)
			}
		})
	}
}

// TestParityCleanupStaysOwed: a cleanup that failed is not confirmed by a retry
// that no longer has its command. Its own command confirms it, or the person.
func TestParityCleanupStaysOwed(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, byHand := range []bool{false, true} {
			t.Run(which+" by hand "+strconv.FormatBool(byHand), func(t *testing.T) {
				at, environ := graceTrial(t, ":", `test -e "$HERE/fixed"`)
				var ajx func(args ...string) (int, string)
				ajx = func(args ...string) (int, string) {
					argv := append([]string{goBin}, args...)
					if which == "py" {
						argv = append([]string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)
					}
					cmd := exec.Command(argv[0], argv[1:]...)
					cmd.Dir, cmd.Env = at(""), environ
					out, _ := cmd.CombinedOutput()
					if putBack(t, string(out)) { // once: the files were in the reports
						return ajx(args...)
					}
					return cmd.ProcessState.ExitCode(), string(out)
				}
				ajx("run", "trial.toml", "--no-synthesis")
				full, err := os.ReadFile(at("trial.toml"))
				if err != nil {
					t.Fatal(err)
				}
				cut := strings.Replace(string(full), "[[teardown]]\nrun = '''test -e \"$HERE/fixed\"'''\n", "", 1)
				retry := []string{"run", "trial.toml", "--runs", "c-r1", "--stages", "teardown,render"}
				for _, now := range []string{cut, cut + "[[teardown]]\nrun = \"true\"\n", cut} {
					if err := os.WriteFile(at("trial.toml"), []byte(now), 0o644); err != nil {
						t.Fatal(err)
					}
					code, text := ajx(retry...)
					if code == 0 || !strings.Contains(text, "CLEANUP NOT CONFIRMED c-r1: a teardown command failed or timed out, or a command that ajx stopped still runs; still owed") ||
						!strings.Contains(text, "`test -e \"$HERE/fixed\"`") {
						t.Fatalf("exit %d\n%s", code, text)
					}
					page, _ := os.ReadFile(filepath.Join(filepath.Dir(resultsOf(t, at(""))), "c-r1", "report.html"))
					if !strings.Contains(string(page), "Cleanup not confirmed") {
						t.Fatal("the report has no notice")
					}
				}
				if byHand {
					if code, text := ajx("run", "trial.toml", "--stages", "teardown,render", "--cleaned-by-hand"); code != 2 || !strings.Contains(text, "--cleaned-by-hand needs --runs") {
						t.Fatalf("exit %d\n%s", code, text)
					}
					retry = append(retry, "--cleaned-by-hand")
				} else {
					_ = os.WriteFile(at("trial.toml"), full, 0o644)
					_ = os.WriteFile(at("fixed"), nil, 0o644)
				}
				code, text := ajx(retry...)
				state := util.ReadMap(filepath.Join(filepath.Dir(resultsOf(t, at(""))), "c-r1", "state.json"))
				if strings.Contains(text, "NOT CONFIRMED") || code != 0 || util.Truthy(util.Get(state, "teardown", "by_hand")) != byHand {
					t.Fatalf("exit %d %v\n%s", code, state["teardown"], text)
				}
				// From now on nothing is owed: another command that fails can be put right.
				for _, c := range []struct {
					run  string
					good bool
				}{{"false", false}, {"true", true}} {
					_ = os.WriteFile(at("trial.toml"), []byte(cut+"[[teardown]]\nrun = \""+c.run+"\"\n"), 0o644)
					if code, text := ajx("run", "trial.toml", "--runs", "c-r1", "--stages", "teardown,render"); (code == 0) != c.good || strings.Contains(text, "still owed") {
						t.Fatalf("%s: exit %d\n%s", c.run, code, text)
					}
				}
			})
		}
	}
}

// resultsOf is a path inside the only runs folder below dir.
func resultsOf(t *testing.T, dir string) string {
	t.Helper()
	for _, pattern := range []string{"*/runs/c-r1", "*/*/runs/c-r1", "*/*/*/runs/c-r1"} {
		if found, _ := filepath.Glob(filepath.Join(dir, pattern)); len(found) == 1 {
			return found[0]
		}
	}
	t.Fatal("no runs folder")
	return ""
}
