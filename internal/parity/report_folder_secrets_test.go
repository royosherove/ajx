package parity

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityReportFolderHoldsNoSignIn: a sign-in that [[setup]] or the agent
// makes in the home or config folder ajx gave it, and the agent's sessions,
// history and shell snapshots, are not kept with the reports; and `git add .`
// takes nothing out of the folders ajx made, after a run, a stop and a kill.
// Every secret, program and agent here is made up.
func TestParityReportFolderHoldsNoSignIn(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	secret := "made-up" + "-value-" + "0001"
	// An attempt of an ajx that wrote no .gitignore, committed, and one more to come.
	committed := "($AJX run trial.toml --no-synthesis || true) && find ajx-reports -name .gitignore -delete && sed -i.old 's/^repetitions = 1/repetitions = 2/' trial.toml && rm trial.toml.old && git add -A && $COMMIT"
	opened := "$AJX report trial.toml --no-synthesis && sed -i.old '$d' ajx-reports/p/t/.gitignore && rm ajx-reports/p/t/.gitignore.old"
	closed := `eval "$($AJX validate trial.toml 2>&1 | sed -n 's/^.*out of git, type: //p')" && grep -q runs ajx-reports/p/t/.gitignore`
	for _, c := range []struct {
		name, slow string
		output     string // [trial] output_dir
		before     string // what a person did before the run
		workspace  string
		more       []string
		open       bool   // the person chose to have git take the reports
		takes      string // when only that file of each attempt
		ours       bool   // ajx made the output folder
		pages      bool   // git tracks pages of ajx in it, and the first attempt
	}{
		{name: "a run"},
		{name: "a stop", slow: "stop"},
		{name: "a kill", slow: "kill"},
		{name: "a kill with the workspaces in the repository", slow: "kill", workspace: "repo/ws"},
		{name: "keep the workspace", more: []string{"--keep-workspace"}},
		{name: "a folder an older ajx made", before: "mkdir -p ajx-reports/p/t/share"},
		{name: "a folder the person made", output: "out", before: "mkdir out && echo mine > out/notes.md"},
		{name: "a report before the first run", before: "$AJX report trial.toml --no-synthesis && git add -A && $COMMIT"},
		{name: "a report first in another folder", output: "new/out", before: "$AJX report trial.toml --no-synthesis && git add -A && $COMMIT", ours: true},
		{name: "an own file that git tracks", before: "mkdir -p ajx-reports/p/t && echo hi > ajx-reports/p/t/README && git add . && $COMMIT"},
		{name: "a page that git tracks", before: "$AJX report trial.toml --no-synthesis && rm ajx-reports/p/t/.gitignore && git add . && $COMMIT", pages: true},
		{name: "a plan that git tracks beside it", before: "mkdir -p ajx-reports/p/t0 && echo {} > ajx-reports/p/t0/matrix-plan.json && git add . && $COMMIT"},
		{name: "an own file added as ajx says", output: "out", before: "mkdir out && echo mine > out/notes.md && git add -f out/notes.md && $COMMIT"},
		{name: "own runs that git tracks", before: "mkdir -p ajx-reports/p/own/runs/exp-1 && echo {} | tee ajx-reports/p/own/runs/exp-1/run.json > ajx-reports/p/own/runs/exp-1/state.json && git add . && $COMMIT"},
		{name: "tracked attempts", open: true, before: committed},
		{name: "tracked attempts and a rule for the raw output", open: true, before: committed + " && echo '*.jsonl' >> .git/info/exclude"},
		{name: "tracked attempts without the plan", open: true, before: committed + " && git rm -q --cached ajx-reports/p/t/matrix-plan.json && $COMMIT"},
		{name: "opened and deleted", open: true, before: opened + " && git add -A && $COMMIT && rm -r ajx-reports"},
		{name: "opened with an own rule and deleted then closed as ajx says", before: opened + " && echo '/mine.txt' >> ajx-reports/p/t/.gitignore && git add -A && $COMMIT && rm -r ajx-reports && " + closed + " && grep -q mine ajx-reports/p/t/.gitignore && git add -A && $COMMIT", pages: true},
		{name: "opened for one file of each", open: true, takes: "run.json", before: opened + ` && printf '/runs/*/*\n!/runs/*/run.json\n' >> ajx-reports/p/t/.gitignore`},
		{name: "opened for one cell", open: true, before: opened + ` && printf '/runs/*\n!/runs/c-*\n' >> ajx-reports/p/t/.gitignore`},
		{name: "opened and closed again by hand", before: opened + " && git add -A && $COMMIT && echo '*' >> ajx-reports/p/t/.gitignore", pages: true},
		{name: "tracked attempts beside it", open: true, before: "mkdir -p ajx-reports/p/t0/runs/c-r1 && echo {} | tee ajx-reports/p/t0/matrix-plan.json ajx-reports/p/t0/runs/c-r1/run.json > ajx-reports/p/t0/runs/c-r1/state.json && git add . && $COMMIT"},
		{name: "tracked attempts that were deleted", open: true, before: committed + " && rm -r ajx-reports"},
		{name: "tracked attempts that were deleted and closed as ajx says", pages: true, before: committed + " && rm -r ajx-reports && " + closed},
		{name: "opened as artifacts.md says", open: true, before: opened},
		{name: "tracked attempts and closed as ajx says", pages: true, before: committed + " && " + closed},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				repo := filepath.Join(dir, "repo")
				t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", dir).Run() }) // what a kill leaves
				at := func(name string) string { return filepath.Join(dir, name) }
				write := func(name, text string, mode os.FileMode) {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), mode); err != nil {
						t.Fatal(err)
					}
				}
				ajx := goBin
				if which == "py" {
					ajx = python + " -I " + filepath.Join(root, "skills", "ajx", "bin", "ajx")
				}
				shell := func(line string) string {
					cmd := exec.Command("/bin/sh", "-c", line)
					cmd.Dir = repo
					cmd.Env = append(env(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
						"AJX="+ajx, "PATH="+at("bin")+":"+os.Getenv("PATH"), "COMMIT="+git+" -c user.name=n -c user.email=n@example.com commit -qm x --allow-empty")
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%s: %v\n%s", line, err, out)
					}
					return string(out)
				}
				write("repo/app/.env", "KEY="+secret+"\n", 0o600)
				write("repo/app/main.txt", "code\n", 0o644)
				write("repo/.gitignore", "/app/.env\n", 0o644) // a path rule says nothing about a copy
				write("repo/task-prompt.md", "x\n", 0o644)
				write("token", secret, 0o600)
				write("login/auth.json", `{"made-up": "no sign-in"}`, 0o600)
				write("bin/signin", `#!/bin/sh
umask 077
mkdir -p "$XDG_CONFIG_HOME/gh" "$HOME/.docker" && cp "$HERE/token" "$XDG_CONFIG_HOME/gh/hosts.yml" && cp "$HERE/token" "$HOME/.docker/config.json"
mkdir -p "$HOME/go/pkg" && cp "$HERE/token" "$HOME/go/pkg/file" && chmod 500 "$HOME/go/pkg"
`, 0o755)
				write("bin/codex", `#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
cat > /dev/null
mkdir -p "$CODEX_HOME/sessions/2026" "$CODEX_HOME/shell_snapshots"
cp "$HERE/token" "$CODEX_HOME/sessions/2026/r.jsonl"; cp "$HERE/token" "$CODEX_HOME/shell_snapshots/x.sh"; cp "$HERE/token" "$CODEX_HOME/history.jsonl"
echo '{"type":"thread.started","thread_id":"th-1"}'
echo $$ > "$HERE/started"
[ -z "$SLOW" ] || exec sleep 300
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
`, 0o755)
				output, workspace := "", filepath.Join(realpath(t.TempDir()), "ws")
				if c.output != "" {
					output = `output_dir = "` + c.output + `"`
				}
				if c.workspace != "" {
					workspace = at(c.workspace)
				}
				t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+rwX", workspace).Run() }) // a module cache in it is read-only
				path := at("bin") + ":" + os.Getenv("PATH")
				write("repo/trial.toml", `[trial]
id = "t"
product = "p"
repetitions = 1
workspace_root = "`+workspace+`"
`+output+`
[task]
prompt_file = "task-prompt.md"
fixture_dir = "app"
[env]
PATH = "`+path+`"
SLOW = "`+c.slow+`"
HERE = "`+dir+`"
[environments.dev]
backend = "local"
[auth.a]
type = "codex-chatgpt"
codex_home = "`+at("login")+`"
[[setup]]
run = "signin"
[[setup]]
run = "signin"
location = "host"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
auth = "a"
environment = "dev"
`, 0o644)
				shell("git init -q . && git add . && $COMMIT")
				if c.before != "" {
					shell(c.before)
				}
				args := []string{"run", "trial.toml", "--no-synthesis"}
				if which == "py" {
					args = append([]string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)
				} else {
					args = append([]string{goBin}, args...)
				}
				cmd := exec.Command(args[0], append(args[1:], c.more...)...)
				cmd.Dir, cmd.Env = repo, append(env(), "PATH="+path)
				if c.workspace != "" {
					cmd.Env = append(cmd.Env, "HOME="+repo) // workspaces may lie in a repository only when that is a home folder
				}
				var said strings.Builder
				cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &said, &said, 5*time.Second
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if c.slow != "" {
					for i := 0; i < 400; i++ {
						if _, err := os.Stat(at("started")); err == nil {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					if c.slow == "kill" {
						t.Cleanup(func() {
							endWorker(t, at("started"), filepath.Join(repo, "ajx-reports/p/t/runs/c-r1/execute.process.json"))
						})
					}
					_ = cmd.Process.Signal(map[string]syscall.Signal{"stop": syscall.SIGINT, "kill": syscall.SIGKILL}[c.slow])
				}
				endsWithin(t, cmd, 60*time.Second, c.name)
				if _, err := os.Stat(at("started")); err != nil {
					t.Fatalf("the agent never ran: this test proves nothing\n%s", said.String())
				}
				out := filepath.Join(repo, "ajx-reports", "p", "t")
				if c.output != "" {
					out = filepath.Join(repo, c.output)
				}
				if c.slow != "kill" { // what a kill leaves, the next run takes away
					_ = filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
						if err == nil && d.Type().IsRegular() && filepath.Base(path) != ".env" {
							if data, _ := os.ReadFile(path); strings.Contains(string(data), secret) {
								t.Errorf("the reports hold a secret: %s", path)
							}
						}
						return nil
					})
				}
				if strings.Contains(said.String(), "`git add` takes the reports of new attempts") != c.open {
					t.Errorf("git takes the attempts: %v. ajx said before the start:\n%s", c.open, said.String())
				}
				if c.pages { // what the person typed can be gone again, and is in no commit
					shell("git clean -fdq && git checkout -q .")
				}
				shell("git add .")
				staged := shell("git diff --cached --name-only")
				if c.open {
					if !strings.Contains(staged, "ajx-reports/p/t/index.html") || !strings.Contains(staged, "/"+util.OrStr(c.takes, "state.json")) || c.takes != "" && strings.Contains(staged, "/state.json") {
						t.Errorf("a person who commits the reports finds them left out:\n%s\n%s", staged, said.String())
					}
					return
				}
				for _, name := range strings.Fields(staged) {
					if c.workspace != "" && strings.HasSuffix(name, "/.env") {
						continue // a live workspace is no folder to keep from the agent's git; the docs say where to put it
					}
					data, _ := os.ReadFile(filepath.Join(repo, name))
					// In a folder the person made, only the pages are open to git; ajx puts no .gitignore there.
					if strings.HasPrefix(name, "ajx-reports/") && !c.pages || strings.Contains(name, "/runs/") && !(c.pages && strings.Contains(name, "/runs/c-r1/")) || strings.HasPrefix(name, ".ajx-console/") ||
						strings.Contains(string(data), secret) {
						t.Errorf("`git add .` takes %s", name)
					}
				}
				if c.output != "" && !c.ours {
					if _, err := os.Lstat(filepath.Join(out, ".gitignore")); err == nil {
						t.Error("ajx wrote a .gitignore into a folder it did not make")
					}
				}
			})
		}
	}
}

// endWorker ends the worker that a killed ajx left, by the pid the stand-in wrote, and waits for the process that
// guards it: that one stays as long as its worker, and makes its folder again when somebody removes it.
func endWorker(t *testing.T, pidFile, record string) {
	for _, pid := range pidsIn(pidFile) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	guard := util.Int(util.ReadMap(record)["pid"], 0)
	for i := 0; guard > 1 && syscall.Kill(guard, 0) == nil; i++ {
		if i == 200 {
			t.Errorf("process %d, which guards a worker that has ended, still runs", guard)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestParityKeptWorkspaceLacksWhatGitIgnores: an output folder is uploaded as a
// whole, so what the person's git ignores is not in it, and no sign-in of a
// .git/config. The worker, the checks and the teardown have all of it. Every
// secret here is made up.
func TestParityKeptWorkspaceLacksWhatGitIgnores(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	secret := "made-up" + "-value-" + "0002"
	for _, c := range []struct {
		name, teardown string
		git            string // a stand-in for git
		hidden         bool   // git ignores the folder that holds the starting files
	}{
		{name: "a run", teardown: "grep -q made-up .env"},
		{name: "a failed teardown", teardown: "test -e $HERE/fixed && grep -q made-up .env"},
		{name: "a failed check command", teardown: "true"}, // cut by a Ctrl-C, whose clean-up ran the teardown
		{name: "starting files in an ignored folder", teardown: "true", hidden: true},
		{name: "git gives no answer", teardown: "true", git: "#!/bin/sh\necho 'fatal: made-up fault' >&2\nexit 128\n"},
	} {
		kept := map[string]string{}
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				dir := realpath(t.TempDir())
				t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", dir).Run() })
				write := func(name, text string, mode os.FileMode) {
					name = filepath.Join(dir, name)
					if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte(text), mode); err != nil {
						t.Fatal(err)
					}
				}
				for _, name := range []string{".env", ".npmrc", "gha-creds-0123abcd.json", "node_modules/a/index.js", "sub/own.key", "nested/local.txt", "packages/api/.env", "secrets/key.json"} {
					write("repo/"+name, secret, 0o644)
				}
				write("repo/kept.key", "tracked, so git does not ignore it", 0o644)
				write("repo/.gitignore", ".env*\n.npmrc\nnode_modules/\nsecrets/\n*.key\nusability/ajx-reports/\ndist/\n", 0o644)
				write("repo/nested/.gitignore", "local.txt\n", 0o644)
				write("repo/sub/plain.txt", "tracked by nobody\n", 0o644)
				write("repo/sub/renamed-soon.txt", "a page of the product", 0o644)
				write("repo/dist/page.txt", "a page of the product", 0o644) // as a build copies it
				write("repo/sub/example.txt", "KEY=\n", 0o644)
				write("repo/sub/tracked.log", "tracked, whatever sub/.gitignore says", 0o644)
				write("repo/sub/.gitignore", "*.log\n", 0o644)
				write("repo/nested/code.txt", "code\n", 0o644)
				write("repo/usability/task-prompt.md", "x\n", 0o644)
				write("bin/worker", `#!/bin/sh
grep -q made-up .env && grep -q made-up node_modules/a/index.js && echo yes > result.txt
mv sub/renamed-soon.txt sub/renamed.txt; cp .env notes-of-mine.txt; cp .env sub/example.txt; cp secrets/key.json sub/key.json; mv packages/api packages/server
(rm -rf nested/.git; git add -A -f . && git -c user.name=n -c user.email=n@example.com commit -qm all) >/dev/null 2>&1
echo > .gitignore
mkdir -p dist && cp .env dist/app.js && chmod 500 dist
`, 0o755)
				write("fake/claude", "#!/bin/sh\nexit 1\n", 0o755) // the reporter
				if c.git != "" {
					write("fake/git", c.git, 0o755)
				}
				write("repo/usability/trial.toml", `[trial]
id = "t"
product = "p"
workspace_root = "`+dir+`/ws"
[env]
HERE = "`+dir+`"
[task]
prompt_file = "task-prompt.md"
fixture_dir = ".."
[adapters.own]
execute = ["`+dir+`/bin/worker"]
[[setup]]
run = "cp .env .env.local"
[[verify]]
run = "touch $HERE/checking; if test -e $HERE/slow; then sleep 300; fi; grep yes result.txt && test -e node_modules/a/index.js && test -e .git/config -o -e $HERE/outer"
[[teardown]]
run = "`+c.teardown+`"
[[cells]]
id = "c"
harness = "own"
`, 0o644)
				shell := exec.Command("/bin/sh", "-c", `set -e
ln -s .env settings.txt
(cd nested && git init -q .)
git init -q . && git add -f kept.key sub/tracked.log && git add sub/example.txt sub/renamed-soon.txt && git add .gitignore usability settings.txt
git -c user.name=n -c user.email=n@example.com commit -qm x
git remote add origin "https://user:`+secret+`@example.com/x.git"
git config http.https://example.com/.extraheader "AUTHORIZATION: basic `+secret+`"
printf 'https://user:`+secret+`@example.com' > .git/credentials
git config user.name n`)
				shell.Dir = filepath.Join(dir, "repo")
				shell.Env = append(env(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
				if out, err := shell.CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
				if c.hidden { // as an ignored trials/ folder: the rule that hides it says nothing about the files
					write("outer/.gitignore", "/kept-apart/**/*\n**/.env*\n/kept-apart/repo/secrets/\n.npmrc\ngha-creds-*.json\n*.key\n", 0o644)
					move := exec.Command("/bin/sh", "-c", "cd "+dir+"/outer && git init -q . && mkdir kept-apart && mv ../repo kept-apart/repo && rm -rf kept-apart/repo/.git && ln -s outer/kept-apart/repo ../repo && printf 'node_modules/\nlocal.txt\ndist/\n' > kept-apart/repo/.gitignore")
					move.Env = shell.Env
					if out, err := move.CombinedOutput(); err != nil {
						t.Fatal(err, string(out))
					}
				}
				if strings.HasPrefix(c.name, "a failed check") {
					write("slow", "", 0o644)
				}
				run := func(args ...string) string {
					args = append([]string{"run", "usability/trial.toml", "--no-synthesis"}, args...)
					if which == "py" {
						args = append([]string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)
					} else {
						args = append([]string{goBin}, args...)
					}
					cmd := exec.Command(args[0], args[1:]...)
					cmd.Dir, cmd.Env = shell.Dir, append(env(), "PATH="+filepath.Join(dir, "fake")+":"+os.Getenv("PATH"))
					var said strings.Builder
					cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &said, &said, 5*time.Second
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(filepath.Join(dir, "slow")); err == nil {
						for i := 0; i < 400; i++ {
							if _, err := os.Stat(filepath.Join(dir, "checking")); err == nil {
								break
							}
							time.Sleep(50 * time.Millisecond)
						}
						_ = os.Remove(filepath.Join(dir, "slow"))
						_ = cmd.Process.Signal(syscall.SIGINT)
					}
					endsWithin(t, cmd, 60*time.Second, c.name)
					return said.String()
				}
				out := filepath.Join(shell.Dir, "usability", "ajx-reports", "p", "t")
				runDir := filepath.Join(out, "runs", "c-r1")
				secrets := func() (found []string) {
					_ = filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
						if err == nil && d.Type().IsRegular() {
							if data, _ := os.ReadFile(path); strings.Contains(string(data), secret) {
								found = append(found, path)
							}
						}
						return nil
					})
					return found
				}
				said := run()
				if found := secrets(); len(found) > 0 {
					t.Errorf("the output folder holds secrets: %s\n%s", found, said)
				}
				if verify, _ := os.ReadFile(filepath.Join(runDir, "verify.json")); !strings.HasPrefix(c.name, "a failed check") && !strings.Contains(string(verify), `"outcome": "succeeded"`) {
					t.Errorf("the worker or the check did not have the files: %s\n%s", verify, said)
				}
				workspace := filepath.Join(runDir, "workspace")
				switch {
				case c.git != "":
					if _, err := os.Stat(workspace); err == nil || !strings.Contains(said, "It stays at "+dir+"/ws/") {
						t.Errorf("a workspace ajx could not look through is in the reports, or nothing says where it is:\n%s", said)
					}
					run() // the next ajx finds it where it is
					state := readJSON(filepath.Join(runDir, "state.json"))
					paths, _ := state["paths"].(map[string]any)
					if archived, _ := state["archived"].(map[string]any); archived["workspace"] != paths["workspace"] {
						t.Errorf("the workspace is at %v, ajx looks for it at %v", paths["workspace"], archived["workspace"])
					}
					return
				case strings.Contains(c.teardown, "fixed"):
					if _, err := os.Stat(workspace); err == nil || !strings.Contains(string(mustRead(t, filepath.Join(runDir, "state.json"))), "teardown did not finish well and may need files") {
						t.Errorf("a failed teardown lost what it may need:\n%s", said)
					}
					write("fixed", "", 0o644)
					said = run("--runs", "c-r1", "--stages", "teardown,render") // as ajx says after a failed teardown
					if found := secrets(); len(found) > 0 {
						t.Errorf("after the teardown the output folder holds secrets: %s\n%s", found, said)
					}
				case strings.HasPrefix(c.name, "a failed check"):
					run("--stages", "verify,render") // refused: the stop ran the teardown and kept the files, so there is no verdict any more
				}
				if first := map[bool]string{false: ".env, .env.local, .git, ", true: ".env, .env.local, .npmrc, "}[c.hidden]; !strings.Contains(said, "not kept with the reports, as it can hold secrets: "+first) {
					t.Errorf("nothing says what was left out:\n%s", said)
				}
				for _, name := range []string{"kept.key", "result.txt", "nested/code.txt", "sub/plain.txt", "sub/tracked.log", "sub/renamed.txt", ".gitignore"} {
					if _, err := os.Stat(filepath.Join(workspace, name)); err != nil && (!c.hidden || name != "kept.key" && name != "sub/tracked.log" && name != "sub/renamed.txt") {
						t.Errorf("not kept: %s", name)
					}
				}
				again := run("--stages", "teardown,render")
				if state := string(mustRead(t, filepath.Join(runDir, "state.json"))); !strings.Contains(again, "teardown is confirmed") || strings.Contains(state, `"status": "failed"`) {
					t.Errorf("a confirmed teardown was repeated without its files:\n%s", again)
				}
				again = run("--stages", "verify")
				verify, _ := os.ReadFile(filepath.Join(runDir, "verify.json"))
				if strings.Contains(string(verify), `"outcome": "succeeded"`) == strings.HasPrefix(c.name, "a failed check") || !strings.Contains(again, "the checks are not run") {
					t.Errorf("a check asked again in a folder that lacks files gave another answer:\n%s", again)
				}
				kept[which] = strings.Join(listFiles(t, workspace), "\n")
			})
		}
		diff(t, c.name+": what is kept", kept["py"], kept["go"])
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return data
}
