package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// codexAnswers is what a stand-in for codex answers in $stage of a report call.
const codexAnswers = `case "$stage" in
  extract) echo '{"asks": [{"title": "Fake ask", "requested_behavior": "x", "evidence_status": "observed_friction", "how_observed": "x", "consequence": "x", "event_refs": [], "journey_anchors": [], "labels": [], "priority_rationale": "x", "verification": "x"}], "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": false}' > "$response" ;;
  synthesize) echo '{"clusters": []}' > "$response" ;;
  reconstruct) echo "What happened." > "$response" ;;
esac
`

// takenAlongCodex is a stand-in for codex that is a reporter too. Every call
// notes its stage and its CODEX_HOME, and commits the repository as a person
// would who works beside the run.
const takenAlongCodex = `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
stage=execute; response=
for a in "$@"; do
  case "$prev" in --output-last-message) response=$a; stage=$(basename "$a" .response.txt) ;; esac
  [ "$a" = resume ] && stage=narrate
  prev=$a
done
cat > /dev/null
[ -e "$CODEX_HOME/auth.json" ] || { echo "no sign-in" >&2; exit 1; }
echo "$stage $CODEX_HOME" >> "$HERE/calls"
(cd "$HERE/repo" && git add . && git -c user.name=a -c user.email=a@example.com commit -q --allow-empty -m "$stage")
if [ -e "$HERE/slow-$stage" ]; then echo $$ > "$HERE/pid"; mv "$HERE/pid" "$HERE/started"; exec sleep 300; fi
echo '{"type":"thread.started","thread_id":"th-1"}'
[ "$stage" = narrate ] && [ -e "$HERE/no-narration" ] && exit 1
` + codexAnswers + `echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`

// TestParitySignInCopyIsNotTakenAlong: a person commits the repository, or
// uploads the output folder, while any call of a run is at work or after a hard
// kill. No copy of the sign-in is ever there: not the worker's, though
// workspace_root lies in the repository (a home folder, where that is allowed), and not that of any report call. What
// a killed ajx left elsewhere is removed by the next run of either CLI. The
// sign-in and the agent are made up.
func TestParitySignInCopyIsNotTakenAlong(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, which := range []string{"py", "go"} {
		t.Run(which, func(t *testing.T) {
			dir := realpath(t.TempDir())
			at := func(name string) string { return filepath.Join(dir, name) }
			for name, text := range map[string]string{
				"home/.codex/auth.json": `{"made-up": "no sign-in"}`, "bin/codex": takenAlongCodex, "no-narration": "",
				"repo/t/task-prompt.md": "x\n", "repo/t/trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + at("repo/ws") + `"
repetitions = 2
[env]
HERE = "` + dir + `"
[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "codex"
[[verify]]
run = "true"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
`} {
				if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			git := func(args ...string) string {
				cmd := exec.Command("git", append([]string{"-C", at("repo")}, args...)...)
				cmd.Env = append(env(), "HOME="+at("home"))
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
				return string(out)
			}
			git("init", "-q")
			ajx := func(which string, args ...string) *exec.Cmd {
				argv := []string{goBin}
				if which == "py" {
					argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
				}
				cmd := exec.Command(argv[0], append(argv[1:], args...)...)
				cmd.Env = append(env(), "HOME="+at("repo"), "CODEX_HOME="+at("home/.codex"), "HERE="+dir, "PATH="+at("bin")+":"+os.Getenv("PATH"))
				return cmd
			}
			// what the calls saw: each stage's CODEX_HOME, none of them in the repository
			homes := func() (stages []string, homes []string) {
				data, _ := os.ReadFile(at("calls"))
				seen := map[string]bool{}
				for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
					stage, home, _ := strings.Cut(line, " ")
					if strings.HasPrefix(realpath(home), at("repo")) {
						t.Errorf("%s had its copy in the repository: %s", stage, home)
					}
					if !seen[stage] {
						stages = append(stages, stage)
					}
					seen[stage] = true
					homes = append(homes, home)
				}
				sort.Strings(stages)
				return stages, homes
			}
			clean := func(when string) {
				t.Helper()
				if names := git("log", "--all", "--name-only", "--format="); strings.Contains(names, "auth.json") {
					t.Errorf("%s: a copy was committed:\n%s", when, names)
				}
				_, all := homes()
				for _, home := range all {
					if _, err := os.Lstat(filepath.Join(home, "auth.json")); err == nil {
						t.Errorf("%s: a copy stayed: %s", when, home)
					}
					if _, err := os.Lstat(home); err == nil && strings.Contains(home, "ajx-reporter-") {
						t.Errorf("%s: the folder of a report call stayed: %s", when, home)
					}
				}
				if data, _ := os.ReadFile(at("home/.codex/auth.json")); string(data) != `{"made-up": "no sign-in"}` {
					t.Errorf("%s: the person's own sign-in changed", when)
				}
			}
			out, _ := ajx(which, "run", at("repo/t/trial.toml")).CombinedOutput()
			if stages, _ := homes(); strings.Join(stages, " ") != "execute extract narrate reconstruct synthesize" {
				t.Fatalf("calls: %v\n%s", stages, out)
			}
			clean("a whole run")

			// kill -9 in each report call: the copy is not in the repository, and the next run takes it away
			other := map[string]string{"py": "go", "go": "py"}[which]
			for _, stage := range []string{"extract", "reconstruct", "synthesize"} {
				if err := os.RemoveAll(at("repo/t/ajx-reports")); err != nil {
					t.Fatal(err)
				}
				os.Remove(at("started"))
				os.WriteFile(at("slow-"+stage), nil, 0o644)
				cmd := ajx(which, "run", at("repo/t/trial.toml"))
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 600; i++ {
					if _, err := os.Stat(at("started")); err == nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				_ = cmd.Wait()
				if data, err := os.ReadFile(at("started")); err == nil { // the agent has a session of its own
					if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); pid > 1 {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
				os.Remove(at("slow-" + stage))
				_, all := homes()
				if _, err := os.Stat(filepath.Join(all[len(all)-1], "auth.json")); err != nil {
					t.Fatalf("%s: the killed ajx left no copy: this test proves nothing", stage)
				}
				git("add", ".")
				git("-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "after the kill")
				if out, err := ajx(other, "run", at("repo/t/trial.toml")).CombinedOutput(); err != nil && !strings.Contains(string(out), "succeeded") {
					t.Fatalf("%v %s", err, out)
				}
				clean("the run after a kill in " + stage)
			}
		})
	}
}
