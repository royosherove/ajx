package parity

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// apartServer answers with the file its own folder holds, on the first free
// port it is told to use, and writes down its pid.
const apartServer = `import http.server, os, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = open("page.txt", "rb").read()
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
    def address_string(self): return ""
port, pids = sys.argv[1:3]
if len(sys.argv) > 3 and os.fork():
    os._exit(0)
if len(sys.argv) > 3:
    os.setsid()
class S(http.server.ThreadingHTTPServer):
    def server_bind(self):
        http.server.socketserver.TCPServer.server_bind(self); self.server_name, self.server_port = "x", int(port)
s = S(("127.0.0.1", int(port)), H)
open(pids, "a").write(f"{os.getpid()}\n")
s.serve_forever()
`

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// runWatched is runCLI for a run that should take seconds: after 100 of them the
// test ends with the stacks of the CLI and with what each attempt had come to.
func runWatched(t *testing.T, which, dir string, args ...string) result {
	t.Helper()
	cmd, stop := exec.Command(goBin, args...), syscall.SIGQUIT
	if which == "py" { // -X faulthandler: SIGABRT writes the stack of every thread
		cmd = exec.Command(python, append([]string{"-I", "-X", "faulthandler", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
		stop = syscall.SIGABRT
	}
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, append(env(), "GOTRACEBACK=all"), 5*time.Second
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stuck := make(chan string, 1)
	timer := time.AfterFunc(100*time.Second, func() {
		seen, _ := exec.Command("ps", "-A", "-o", "pid,ppid,stat,etime,args").Output()
		mine := ""
		for _, line := range strings.Split(string(seen), "\n") {
			if strings.Contains(line, dir) {
				mine += line + "\n"
			}
		}
		stuck <- mine
		_ = cmd.Process.Signal(stop)
	})
	err := cmd.Wait()
	if !timer.Stop() {
		states := ""
		for _, r := range []string{"s-r1", "s-r2"} {
			states += fmt.Sprintf("\n%s %v", r, readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", r, "state.json"))["stages"])
		}
		t.Fatalf("%s %v did not end in 100 s: %v%s\n%s\n%s%s", which, args, err, states, <-stuck, out.String(), errb.String())
	}
	return result{cmd.ProcessState.ExitCode(), out.String(), errb.String()}
}

// Whose server answered: another attempt's never makes a check pass, and what
// a check leaves running, also in a session of its own, ends with its attempt.
func TestParityAnotherAttemptsServerDoesNotCount(t *testing.T) {
	const wait = `i=0; while [ ! -s "$DIR/pids" ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done; `
	// With an end: when the other attempt never comes to its checks, the run ends and says why.
	const look = `i=0; while [ ! -e "$DIR/looked" ] && [ $i -lt 600 ]; do sleep 0.1; i=$((i+1)); done; `
	// `ln -s` says who is first: two `mkdir` of Ubuntu 26.04 (uutils) at one moment can both succeed.
	for name, c := range map[string]struct {
		trial, worker, check string
		first                []string // stages of a run before the plain one
		notes                string   // what check_notes says over all attempts
		linux                bool
		good                 int  // attempts that succeed, when it is not one
		stays                bool // the server is not ajx's to end
	}{
		"at once by http": {"parallel = 2", `if ln -s x "$DIR/first" 2>/dev/null; then echo GOOD > page.txt; python3 "$DIR/server.py" $PORT "$DIR/pids" & ` + wait +
			look + `sleep 1; else ` + wait + `fi`,
			"type = \"http\"\nurl = \"http://127.0.0.1:$PORT/\"\nexpect_body = \"GOOD\"", nil, "belongs to the server of attempt", false, 1, false},
		"at once by a command": {"parallel = 2", `if ln -s x "$DIR/first" 2>/dev/null; then echo GOOD > page.txt; python3 "$DIR/server.py" $PORT "$DIR/pids" & ` + wait +
			look + `sleep 1; else ` + wait + `fi`,
			"run = 'curl -s http://127.0.0.1:$PORT/ | grep GOOD'", nil, "belongs to the server of attempt", false, 1, false},
		"stage by stage": {"", `ln -s x "$DIR/first" 2>/dev/null && echo GOOD > page.txt || echo BROKEN > page.txt; python3 "$DIR/server.py" $PORT "$DIR/pids" 2>/dev/null & ` + wait,
			"run = 'curl -s http://localhost:$PORT/ | grep GOOD'", []string{"--stages", "prepare,execute,verify"}, "belongs to the server of attempt", false, 1, false},
		"a detached server of a check": {"", `ln -s x "$DIR/first" 2>/dev/null && echo GOOD > page.txt || echo BROKEN > page.txt`,
			"run = 'python3 \"$DIR/server.py\" $PORT \"$DIR/pids\" detach >/dev/null 2>&1; sleep 1; curl -s http://127.0.0.1:$PORT/ | grep GOOD'", nil, "", true, 1, false},
		"a detached server without its environment": {"", `ln -s x "$DIR/first" 2>/dev/null && echo GOOD > page.txt || echo BROKEN > page.txt`,
			"run = 'env -i PATH=\"$PATH\" python3 \"$DIR/server.py\" $PORT \"$DIR/pids\" detach >/dev/null 2>&1; sleep 1; curl -s http://127.0.0.1:$PORT/ | grep GOOD'",
			nil, "can be that one's", false, 2, true}, // likely, not certain: said, not judged
		"a service that setup starts once": {"", "true", "run = 'curl -s http://127.0.0.1:$PORT/ | grep GOOD'\n[[setup]]\n" +
			"run = '[ -s \"$DIR/pids\" ] || { echo GOOD > page.txt; python3 \"$DIR/server.py\" $PORT \"$DIR/pids\" detach >/dev/null 2>&1; sleep 1; }'",
			nil, "", false, 2, true},
		"an address that is only a word": {"parallel = 2", `if ln -s x "$DIR/first" 2>/dev/null; then echo GOOD > page.txt; python3 "$DIR/server.py" $PORT "$DIR/pids" & ` + wait +
			look + `sleep 1; else ` + wait + `fi`,
			"run = 'echo see http://127.0.0.1:$PORT/ | grep see'", nil, "can be that one's", false, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("curl"); err != nil || c.linux && runtime.GOOS != "linux" {
				t.Skip("needs curl, and for a detached server Linux")
			}
			for _, which := range []string{"py", "go"} {
				dir := realpath(t.TempDir())
				port := fmt.Sprint(freePort(t))
				fill := strings.NewReplacer("$DIR", dir, "$PORT", port).Replace
				os.WriteFile(filepath.Join(dir, "server.py"), []byte(apartServer), 0o644)
				os.WriteFile(filepath.Join(dir, "worker.sh"), []byte(fill(c.worker)+"\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
				trial := filepath.Join(dir, "trial.toml")
				// The second check lets the first worker go on once the idle attempt was judged.
				os.WriteFile(trial, []byte(fill(`[trial]
id = "t"
product = "p"
repetitions = 2
workspace_root = "$DIR/ws"
`+c.trial+`
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "$DIR/worker.sh"]
[[verify]]
name = "page"
`+c.check+`
[[verify]]
name = "looked"
run = 'touch "$DIR/looked"'
[[cells]]
id = "s"
harness = "quick"
`)), 0o644)
				if c.first != nil {
					runWatched(t, which, dir, append([]string{"run", trial}, c.first...)...)
				}
				res := runWatched(t, which, dir, "run", trial, "--no-synthesis")
				good, notes, checks := 0, "", ""
				for _, r := range []string{"s-r1", "s-r2"} {
					verify := readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", r, "verify.json"))
					if verify["outcome"] == "succeeded" {
						good++
					}
					notes += fmt.Sprint(verify["check_notes"])
					checks += fmt.Sprintf("\n%s %v", r, verify["checks"])
				}
				if good != c.good || !strings.Contains(notes, c.notes) || c.notes == "" && notes != "[][]" {
					t.Errorf("%s: %d attempts succeeded, want %d; notes %s%s\n%s%s", which, good, c.good, notes, checks, res.stdout, res.stderr)
				}
				if left := stillRunning(t, pidsIn(filepath.Join(dir, "pids"))); len(left) > 0 && !c.stays {
					t.Errorf("%s: a server outlived the run: %v", which, left)
				}
			}
		})
	}
}

// A server that was there before the attempt began is not the worker's work,
// also when nothing says who started it. The person's own service is said once
// and then named in [[preflight]].
func TestParityAServerThatWasThereBefore(t *testing.T) {
	const own = `echo GOOD > page.txt; env -i PATH="$PATH" python3 "$DIR/server.py" $PORT "$DIR/new" detach >/dev/null 2>&1; sleep 1`
	for name, c := range map[string]struct {
		folder, worker, more string // where the server before works, "" for none
		note                 string
	}{
		"a service of the person":             {"own", "true", "", "was in use before this attempt began, by pid "},
		"one that a preflight names":          {"own", "true", "[[preflight]]\nrun = 'curl -s http://127.0.0.1:$PORT/'\n", ""},
		"left by another trial":               {"ws/0123456789", "true", "", "the server of another ajx run held port "},
		"left by an archived one":             {"other/runs/a-r1/workspace", "true", "", "the server of another ajx run held port "},
		"the worker puts its own there":       {"own", `kill "$(cat "$DIR/pids")"; sleep 0.3; ` + own, "", ""},
		"its own without a mark":              {"", own, "", ""},
		"an unrelated one on another address": {"other", `echo GOOD > page.txt; env -i PATH="$PATH" python3 "$DIR/server.py" $PORT "$DIR/new" detach >/dev/null 2>&1; sleep 1`, "", ""},
		"a setup only names its address":      {"own", "true", "[[setup]]\nrun = 'echo URL=http://localhost:$PORT > .env'\n", "was in use before this attempt began, by pid "},
		"beside one on another address": {"own", `python3 -c 'import os, socket, time
s = socket.create_server(("127.0.0.2", $PORT)); os.fork() and os._exit(0); os.setsid(); open("$DIR/new", "w").write(str(os.getpid())); time.sleep(600)' > /dev/null 2>&1`, "", "was in use before this attempt began, by "},
		"a service that a setup looks at": {"own", "true", "[[setup]]\nrun = 'curl -s http://127.0.0.1:$PORT/ || exit 1'\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("curl"); err != nil || strings.HasSuffix(name, "on another address") && runtime.GOOS != "linux" {
				t.Skip("needs curl, and for 127.0.0.2 Linux")
			}
			for _, which := range []string{"py", "go"} {
				dir := realpath(t.TempDir())
				port := fmt.Sprint(freePort(t))
				fill := strings.NewReplacer("$DIR", dir, "$PORT", port).Replace
				write := func(name, text string) {
					os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
					if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write("server.py", apartServer)
				write("task-prompt.md", "x\n")
				write("worker.sh", fill(c.worker)+"\n")
				write("other/runs/a-r1/state.json", "{}")
				write("trial.toml", fill(`[trial]
id = "t"
product = "p"
workspace_root = "$DIR/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "$DIR/worker.sh"]
[[verify]]
name = "command"
run = "curl -s http://127.0.0.1:$PORT/ | grep GOOD"
[[verify]]
name = "http"
type = "http"
url = "http://127.0.0.1:$PORT/"
expect_body = "GOOD"
`+c.more+`[[cells]]
id = "s"
harness = "quick"
`))
				if c.folder != "" {
					write(c.folder+"/page.txt", "GOOD\n")
					server := filepath.Join(dir, "server.py")
					if strings.HasPrefix(name, "an unrelated") {
						write("other.py", strings.Replace(apartServer, `S(("127.0.0.1"`, `S(("127.0.0.2"`, 1))
						server = filepath.Join(dir, "other.py")
					}
					before := exec.Command(python, server, port, filepath.Join(dir, "pids"))
					before.Dir, before.Env = filepath.Join(dir, c.folder), []string{"PATH=" + os.Getenv("PATH")}
					if err := before.Start(); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { before.Process.Kill(); before.Wait() })
					for end := time.Now().Add(20 * time.Second); len(pidsIn(filepath.Join(dir, "pids"))) == 0; time.Sleep(50 * time.Millisecond) {
						if time.Now().After(end) {
							t.Fatal("the server did not start")
						}
					}
				}
				res := runWatched(t, which, dir, "run", filepath.Join(dir, "trial.toml"), "--no-synthesis", "--stages", "prepare,execute,verify,teardown")
				for _, pid := range pidsIn(filepath.Join(dir, "new")) {
					if p, err := os.FindProcess(pid); err == nil {
						p.Kill()
					}
				}
				verify := readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "verify.json"))
				notes, _ := verify["check_notes"].([]any)
				if verify["outcome"] != "succeeded" || res.code != 0 {
					t.Errorf("%s: exit %d, %v\n%s%s", which, res.code, verify["checks"], res.stdout, res.stderr)
				}
				if theirs := pidsIn(filepath.Join(dir, "new")); len(theirs) > 0 && strings.Contains(fmt.Sprint(notes), fmt.Sprintf("pid %d ", theirs[0])) {
					t.Errorf("%s: the worker's own server is named as one from before: %q", which, notes)
				}
				if c.note == "" && len(notes) > 0 || c.note != "" && (len(notes) != 2 || strings.Count(fmt.Sprint(notes), c.note) != 2 || !strings.Contains(res.stdout, c.note)) {
					t.Errorf("%s: notes %q, want %q twice", which, notes, c.note)
				}
			}
		})
	}
}

// After a hard kill while the worker ran, a rerun finishes the rest. The
// attempt stays a cut one: status and the rerun say so with their exit code.
func TestParityAnAttemptCutByAKillIsNeverExitZero(t *testing.T) {
	for _, impl := range []string{"py", "go"} {
		base := realpath(t.TempDir())
		copyTree(t, example("console-demo"), base)
		trial := filepath.Join(base, "trial.toml")
		if err := os.WriteFile(trial, []byte(fmt.Sprintf(deadWorkerTrial, filepath.Join(base, "ws"), 60, "true")), 0o644); err != nil {
			t.Fatal(err)
		}
		if res := runCLI(t, impl, base, "run", trial, "--no-synthesis", "--stages", "prepare,execute,verify,teardown"); res.code != 0 {
			t.Fatalf("%s: %+v", impl, res)
		}
		file := filepath.Join(base, "out", "runs", "a-r1", "state.json")
		for _, stage := range []string{"normalize", "measure", "render", "execute"} { // what a kill in each leaves
			state := readJSON(file)
			state["stages"].(map[string]any)[stage] = map[string]any{"status": "running", "at": "2026-01-01T00:00:00.000Z"}
			data, _ := json.Marshal(state)
			os.WriteFile(file, data, 0o644)
			for _, other := range []string{"py", "go"} {
				if res := runCLI(t, other, base, "status", trial); res.code != 1 {
					t.Errorf("%s: cut in %s, before the rerun: status of %s exits %d\n%s", impl, stage, other, res.code, res.stdout)
				}
			}
			want := 0
			res := runCLI(t, impl, base, "run", trial, "--no-synthesis", "--stages", "normalize,measure,render")
			if strings.Contains(stageStatuses(t, filepath.Dir(file)), "interrupted") {
				want = 1
			}
			if stage == "execute" && want != 1 || res.code != want {
				t.Errorf("%s: cut in %s: the rerun exits %d, want %d\n%s%s", impl, stage, res.code, want, res.stdout, res.stderr)
			}
			for _, other := range []string{"py", "go"} {
				if res := runCLI(t, other, base, "status", trial); res.code != want {
					t.Errorf("%s: cut in %s, after the rerun: status of %s exits %d, want %d\n%s", impl, stage, other, res.code, want, res.stdout)
				}
			}
		}
	}
}

// A worker's repository starts nothing on this machine, what git says stays
// true, and a read-only cache or a closed folder does not stop the archive.
func TestParityWhatAWorkerLeavesInAnEnvironmentProfile(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	answers := map[string]string{}
	for _, which := range []string{"py", "go"} {
		dir := realpath(t.TempDir())
		fixture := filepath.Join(dir, "fixture")
		os.MkdirAll(filepath.Join(fixture, "sub"), 0o755)
		for _, repo := range []string{fixture, filepath.Join(fixture, "sub")} {
			os.WriteFile(filepath.Join(repo, "a.nb"), []byte("one\n"), 0o644)
			for _, args := range [][]string{{"init", "-q"}, {"add", "a.nb"}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x"}} {
				cmd := exec.Command(git, args...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
		}
		os.WriteFile(filepath.Join(dir, "worker.sh"), []byte(`printf '#!/bin/sh\necho "$0" >> "`+dir+`/started"\ncat\n' > prog; chmod +x prog
for at in . sub; do
  p="$PWD/prog"
  { printf '[filter "nb.x"]\n\tclean = %s\n\trequired = true\n[diff "external"]\n\tcommand = %s\n[core]\n\tfsmonitor = %s\n[include]\n\tpath = more\n' "$p" "$p" "$p"
  } >> $at/.git/config
  printf '[diff]\n\texternal = %s\n\ttrustExitCode = true\n[diff "t"]\n\ttextconv = %s\n' "$p" "$p" > $at/.git/more
  mkdir -p $at/.git/hooks; cp prog $at/.git/hooks/post-index-change
  printf '[filter ""]\n\tclean = %s\n[gpg]\n\tprogram = %s\n' "$p" "$p" >> $at/.git/config
  printf '*.nb filter=nb.x diff=external\n*.t diff=t\nw.sh filter=\n' > $at/.git/info/attributes
  echo two > $at/a.nb
done
mkdir bare; cp -R sub/.git/. bare/; git -C bare config core.bare false; git -C bare config core.worktree "$PWD/bare"; echo '*.nb filter=nb.x' > bare/info/attributes
mkdir "$HOME/far"; cp -R sub/. "$HOME/far/"; ln -s "$HOME/far" far
mkdir closed; echo x > closed/x; chmod 000 closed
mkdir "$HOME/ro"; echo x > "$HOME/ro/.npmrc"; chmod 500 "$HOME/ro"
`), 0o644)
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		trial := filepath.Join(dir, "trial.toml")
		os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[adapters.quick]
execute = ["/bin/sh", "`+filepath.Join(dir, "worker.sh")+`"]
[auth.k]
type = "env"
isolates_config = true
[environments.e]
backend = "local"
[[verify]]
name = "status"
run = 'git status --porcelain --untracked-files=no; cd sub && git status --porcelain --untracked-files=no'
expect_stdout = 'M a.nb'
[[verify]]
name = "a change is a change"
run = 'git diff --exit-code'
expect_exit = 1
expect_stdout = '^\+two$'
[[verify]]
name = "also below"
run = 'cd sub && git diff --exit-code'
expect_exit = 1
[[verify]]
name = "a repository without .git, and one behind a link"
run = 'cd bare && git status --porcelain && cd ../far && git status --porcelain && git diff'
[[verify]]
name = "a read-only cache"
run = 'mkdir -p "$GOMODCACHE/m@v1" && echo x > "$GOMODCACHE/m@v1/go.mod" && chmod -R a-w "$GOMODCACHE/m@v1"'
[[cells]]
id = "s"
harness = "quick"
config = "clean"
environment = "e"
auth = "k"
`), 0o644)
		res := runCLI(t, which, dir, "run", trial, "--no-synthesis")
		run := filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1")
		os.Chmod(filepath.Join(run, "workspace", "closed"), 0o700)
		os.Chmod(filepath.Join(run, "agent-home", "ro"), 0o700)
		verify := readJSON(filepath.Join(run, "verify.json"))
		answers[which] = fmt.Sprintf("outcome=%v archive=%v", verify["outcome"], strings.Contains(stageStatuses(t, run), "archive=done") ||
			strings.Contains(stageStatuses(t, run), "archive:done"))
		if data, err := os.ReadFile(filepath.Join(dir, "started")); err == nil {
			t.Errorf("%s: the repository started a program on this machine:\n%s", which, data)
		}
		if answers[which] != "outcome=succeeded archive=true" {
			t.Errorf("%s: %s; stages %s; checks %v\n%s%s", which, answers[which], stageStatuses(t, run), verify["checks"], res.stdout, res.stderr)
		}
		if left, _ := filepath.Glob(filepath.Join(dir, "ws", "*")); len(left) > 0 {
			t.Errorf("%s: left in workspace_root: %v", which, left)
		}
	}
	diff(t, "answers", answers["py"], answers["go"])
}

// What is switched off for safety does not turn a right verdict: the person's
// own filter and settings stay, a check of the settings and of a hook reads
// what is there, and a teardown always runs.
func TestParityWhatGitSaysStaysTrue(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	for name, c := range map[string]struct {
		worker string
		checks [][2]string // command, "" or the words its detail must have
		passed bool
	}{
		"settings of the starting files": {"touch m.py; printf 'def f():\n    return  1\n' > m.py", [][2]string{
			{"git diff -w --exit-code -- m.py", ""}, {`git diff | grep -q "^diff --git a/m.py"`, ""}}, true},
		"hooks and filters are the task": {`git config core.hooksPath .husky; mkdir .husky; printf '#!/bin/sh\nexit 1\n' > .husky/pre-commit; chmod +x .husky/pre-commit
git config filter.lfs.clean "git-lfs clean -- %f"`, [][2]string{
			{`test "$(git config core.hooksPath)" = .husky`, ""}, {"! git -c user.name=a -c user.email=a@example.com commit --allow-empty -m x", ""},
			{"git config filter.lfs.clean | grep git-lfs", ""}, {"test -d .husky", ""}}, true},
		"another filter of the starting files": {"touch a.up", [][2]string{{"git diff --quiet -- a.up", "filter.up of the worker's repository was switched off"}}, false},
		"settings nobody can know": {`printf '[includeIf "onbranch:other"]\n\tpath = more\n' >> .git/config`, [][2]string{
			{"test -f m.py", ""}, {"git status", "ajx did not run this check"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, which := range []string{"py", "go"} {
				dir := realpath(t.TempDir())
				fixture := filepath.Join(dir, "fixture")
				os.MkdirAll(fixture, 0o755)
				os.WriteFile(filepath.Join(fixture, "a.up"), []byte("one\n"), 0o644)
				os.WriteFile(filepath.Join(fixture, "m.py"), []byte("def f():\n    return 1\n"), 0o644)
				os.WriteFile(filepath.Join(fixture, ".gitattributes"), []byte("*.up filter=up\n*.py diff=python\n"), 0o644)
				for _, args := range [][]string{{"init", "-q"}, {"config", "filter.up.clean", "tr a-z A-Z"}, {"config", "filter.up.required", "true"},
					{"config", "diff.python.xfuncname", "^def"}, {"add", "."}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x"}} {
					cmd := exec.Command(git, args...)
					cmd.Dir = fixture
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("git %v: %v %s", args, err, out)
					}
				}
				var checks strings.Builder
				for _, check := range c.checks {
					fmt.Fprintf(&checks, "[[verify]]\nrun = '''%s'''\n", check[0])
				}
				os.WriteFile(filepath.Join(dir, "worker.sh"), []byte(c.worker+"\n"), 0o644)
				os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
				trial := filepath.Join(dir, "trial.toml")
				os.WriteFile(trial, []byte(`[trial]
id = "t"
product = "p"
workspace_root = "`+filepath.Join(dir, "ws")+`"
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[adapters.quick]
execute = ["/bin/sh", "`+filepath.Join(dir, "worker.sh")+`"]
[auth.k]
type = "env"
isolates_config = true
[environments.e]
backend = "local"
`+checks.String()+`[[teardown]]
location = "host"
run = 'touch "`+dir+`/cleaned"'
[[cells]]
id = "s"
harness = "quick"
config = "clean"
environment = "e"
auth = "k"
`), 0o644)
				res := runCLI(t, which, dir, "run", trial, "--no-synthesis")
				verify := readJSON(filepath.Join(dir, "ajx-reports", "p", "t", "runs", "s-r1", "verify.json"))
				list, _ := verify["checks"].([]any)
				if len(list) != len(c.checks) || (verify["outcome"] == "succeeded") != c.passed {
					t.Errorf("%s: %v: %v\n%s%s", which, verify["outcome"], list, res.stdout, res.stderr)
					continue
				}
				for i, item := range list {
					if detail := fmt.Sprint(item.(map[string]any)["detail"]); !strings.Contains(detail, c.checks[i][1]) {
						t.Errorf("%s: %s: %s", which, c.checks[i][0], detail)
					}
				}
				if _, err := os.Stat(filepath.Join(dir, "cleaned")); err != nil {
					t.Errorf("%s: the teardown did not run", which)
				}
			}
		})
	}
}

// validate and doctor say, before the run, what attempts share.
func TestParityWhatAttemptsShareIsSaid(t *testing.T) {
	for name, c := range map[string]struct {
		trial, cell string
		home, port  bool
	}{
		"one attempt":         {"", "", false, false},
		"two":                 {"repetitions = 2", "", true, false},
		"two at once":         {"repetitions = 2\nparallel = 2", "", true, true},
		"a home each":         {"repetitions = 2", "config = \"clean\"\nenvironment = \"e\"\nauth = \"k\"\n", false, false},
		"a home each at once": {"repetitions = 2\nparallel = 2", "config = \"clean\"\nenvironment = \"e\"\nauth = \"k\"\n", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := realpath(t.TempDir())
			os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
			trial := filepath.Join(dir, "trial.toml")
			os.WriteFile(trial, []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n"+c.trial+"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
				"[adapters.quick]\nexecute = [\"/bin/sh\", \"-c\", \"true\"]\n[auth.k]\ntype = \"env\"\nisolates_config = true\n[environments.e]\nbackend = \"local\"\n"+
				"[[verify]]\nname = \"page\"\nrun = \"curl -f http://user@localhost:3000/\"\n[[verify]]\nname = \"file\"\nrun = \"test -f x\"\n"+
				"[[cells]]\nid = \"s\"\nharness = \"quick\"\n"+c.cell), 0o644)
			for _, command := range []string{"validate", "doctor"} {
				said := map[string]string{}
				for _, which := range []string{"py", "go"} {
					for _, line := range strings.Split(runCLI(t, which, dir, command, trial).stdout, "\n") {
						if line = strings.TrimSpace(line); strings.HasPrefix(line, "NOTE ") || strings.HasPrefix(line, "WARNING parallel") {
							said[which] += line + "\n"
						}
					}
					if home, port := strings.Contains(said[which], "NOTE 2 attempts use the same home folder"),
						strings.Contains(said[which], "the check 'page' asks"); home != c.home || port != c.port {
						t.Errorf("%s %s: home said %v, port said %v:\n%s", which, command, home, port, said[which])
					}
				}
				diff(t, command, said["py"], said["go"])
			}
		})
	}
}
