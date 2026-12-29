package parity

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keyDocker gives the program of a container what -e names, and nothing else that its client has.
const keyDocker = `import json, os, sys
a, made = sys.argv[1:], os.environ["HOME"] + "/made"
if a[0] == "create":
    json.dump(a, open(made, "w"))
    print("a" * 64)
elif a[0] == "start":
    a = json.load(open(made))
    i = a.index("img")
    names = [a[n + 1].split("=")[0] for n in range(i) if a[n] in ("-e", "--env")]
    os.chdir(a[a.index("-w") + 1])
    os.execvpe(a[i + 1], a[i + 1:], {n: os.environ[n] for n in [*names, "PATH", "HOME", "STANDIN_REC"] if n in os.environ})
elif a[:2] == ["container", "inspect"] and os.path.exists(made):
    print({"{{.Id}}": "a" * 64, "{{json .State}}": '{"ExitCode":0,"StartedAt":"2026-01-01T00:00:00Z","FinishedAt":"2026-01-01T00:00:01Z"}'}.get(a[3], "sha256:" + "b" * 64))
elif a[0] == "rm":
    os.path.exists(made) and os.remove(made)
elif a[0] == "image":
    print("sha256:" + "b" * 64)
elif a[0] == "container":
    sys.exit("Error: No such container")
`

// TestParityTheProductsKeyReachesTheCommandsAlone: a sign-in type keeps a key of the shell from its agent. No call of the agent (worker,
// its own account, report, synthesis) gets it, each setup, preflight, check and cleanup command does, and nothing shows its value.
func TestParityTheProductsKeyReachesTheCommandsAlone(t *testing.T) {
	const claude, gemini, docker = "claude-code", "gemini-cli", "type = \"docker\"\nimage = \"img\"\n"
	table := func(kind, env string) string { return "[auth.a]\ntype = \"" + kind + "\"\nenv = { " + env + " }\n" }
	for _, c := range []struct {
		name, harness, use, auth, runner string
		kept                             []string // the shell has these
		blocked                          bool     // the trial's own unset names them: no command gets them
	}{
		{name: "a subscription", harness: claude, use: "claude-subscription", kept: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_VERTEX"}},
		{name: "a subscription behind a wrapper", harness: claude, use: "claude-subscription", runner: "type = \"wrapper\"\nprefix = [\"nice\"]\n", kept: []string{"ANTHROPIC_API_KEY"}},
		{name: "a subscription behind docker", harness: claude, use: "claude-subscription", runner: docker, kept: []string{"ANTHROPIC_API_KEY"}},
		{name: "Bedrock", harness: claude, use: "a", auth: table("claude-bedrock", `AWS_REGION = "eu-west-1"`), kept: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_USE_VERTEX"}},
		{name: "Vertex", harness: claude, use: "a", auth: table("claude-vertex", `CLOUD_ML_REGION = "x", ANTHROPIC_VERTEX_PROJECT_ID = "p"`), kept: []string{"ANTHROPIC_API_KEY"}},
		{name: "Foundry", harness: claude, use: "a", auth: table("claude-foundry", `ANTHROPIC_FOUNDRY_RESOURCE = "x"`), kept: []string{"ANTHROPIC_API_KEY"}},
		{name: "an API key and a switch", harness: claude, use: "a", auth: table("anthropic-api", `ANTHROPIC_API_KEY = "made-up-own"`), kept: []string{"CLAUDE_CODE_USE_BEDROCK"}},
		{name: "a Google login", harness: gemini, use: "gemini-login", kept: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENAI_USE_VERTEXAI"}},
		{name: "Gemini without auth", harness: gemini, kept: []string{"GEMINI_API_KEY"}},
		{name: "what unset names", harness: claude, use: "a", auth: "[auth.a]\ntype = \"claude-subscription\"\nunset = [\"ANTHROPIC_*\"]\n", kept: []string{"ANTHROPIC_API_KEY"}, blocked: true},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				t.Parallel()
				dir := realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
				if err != nil {
					t.Fatal(err)
				}
				use, reporter, asks := "", "", ""
				if c.use != "" {
					use = "auth = \"" + c.use + "\"\n"
				}
				if reporter = "claude-code\"\nauth = \"claude-subscription"; c.harness == claude && c.use != "" {
					reporter = claude + "\"\nauth = \"" + c.use
				}
				for _, name := range c.kept {
					if c.blocked {
						asks += "[ -z \"${" + name + "+x}\" ] && "
					} else {
						asks += "[ \"${" + name + "#made-up-value-of-}\" = " + name + " ] && echo \"it is $" + name + "\" && "
					}
				}
				command := func(kind, name string) string {
					return "[[" + kind + "]]\nname = \"" + name + "\"\nrun = '''" + asks + "echo " + kind + " >> \"" + at("ran") + "\"'''\n"
				}
				runner := ""
				if c.runner != "" {
					runner = "[runner]\n" + c.runner
				}
				files := map[string]string{"task-prompt.md": "Make made.txt\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n" + runner + "[reporter]\nharness = \"" + reporter + "\"\n" + c.auth +
						command("setup", "s") + command("preflight", "p") + command("verify", "v") + command("teardown", "t") + "[[cells]]\nid = \"c\"\nharness = \"" + c.harness + "\"\n" + use,
					"bin/docker": "#!" + python + "\n" + keyDocker}
				for _, program := range []string{"claude", "gemini"} {
					files["bin/"+program] = string(standin)
				}
				for name, text := range files {
					_ = os.MkdirAll(filepath.Dir(at(name)), 0o755)
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				_ = os.MkdirAll(at("home"), 0o700)
				ajx := func(args ...string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(append(argv[1:], args[0], at("trial.toml")), args[1:]...)...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"))
					for _, name := range c.kept {
						cmd.Env = append(cmd.Env, name+"=made-up-value-of-"+name)
					}
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				_, out := ajx("doctor")
				if says := "the agent does not get " + strings.Join(c.kept, ", ") + " of your shell; setup, checks and cleanup do. If one of them starts an agent itself, that call can be paid with it\n"; strings.Contains(out, says) == c.blocked {
					t.Errorf("doctor: %q\n%s", says, out)
				}
				_ = os.Remove(at("ran"))
				// The checks and the cleanup come in a later call: nothing changed, so nothing is asked.
				if code, out := ajx("run", "--stages", "prepare,execute"); code != 0 {
					t.Fatalf("exit %d\n%s", code, out)
				}
				code, out := ajx("run")
				ran, _ := os.ReadFile(at("ran"))
				if code != 0 || string(ran) != "preflight\nsetup\nverify\nteardown\n" || strings.Contains(out, "when this attempt began") {
					t.Errorf("run: exit %d, ran %q\n%s", code, ran, out)
				}
				if says := "NOTE cell c: setup, checks and cleanup get " + strings.Join(c.kept, ", ") + " of your shell, the agent does not (auth "; strings.Count(out, says) != map[bool]int{false: 1}[c.blocked] {
					t.Errorf("not once %q\n%s", says, out)
				}
				lines, _ := os.ReadFile(at("rec"))
				calls := map[string]int{}
				for _, line := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
					var call struct {
						Program string
						Reports bool
						Env     []string
					}
					if json.Unmarshal([]byte(line), &call) != nil {
						continue
					}
					calls[call.Program]++
					for _, name := range c.kept {
						if slices.Contains(call.Env, name) && (name != "GOOGLE_API_KEY" && name != "GEMINI_API_KEY" && name != "GOOGLE_GENAI_USE_VERTEXAI" || call.Program == "gemini") {
							t.Errorf("call %d of %s gets %s", calls[call.Program], call.Program, name)
						}
					}
				}
				if calls["claude"] < 1 || calls["claude"]+calls["gemini"] < 3 {
					t.Errorf("calls: %v\n%s", calls, out)
				}
				_ = filepath.WalkDir(at("ajx-reports"), func(path string, entry fs.DirEntry, err error) error {
					if data, _ := os.ReadFile(path); err == nil && strings.HasSuffix(c.kept[0], "_KEY") && strings.Contains(string(data), "made-up-value-of-"+c.kept[0]) {
						t.Errorf("%s shows a value", path)
					}
					return nil
				})
				if strings.Contains(out, "made-up-value-of-"+c.kept[0]) {
					t.Errorf("a value is shown\n%s", out)
				}
			})
		}
	}
}

// TestParityTheKeyOfTheCommandsIsSaidOnce: before anything starts, for a check that asks the agent itself is paid with that key from now on.
func TestParityTheKeyOfTheCommandsIsSaidOnce(t *testing.T) {
	const says = "NOTE cells c, d: setup, checks and cleanup get ANTHROPIC_API_KEY of your shell, the agent does not (auth claude-subscription). If one of them starts an agent itself, that call can be paid with it: " +
		"to keep it on your sign-in, write `env -u ANTHROPIC_API_KEY` before it. The report calls are paid with ANTHROPIC_API_KEY of your shell, "
	for _, c := range []struct {
		check, auth, key, token string
		said                    bool
	}{
		{check: "run = \"make judge\"", auth: "claude-subscription", key: "made-up", said: true},
		{check: "run = \"make judge\"", auth: "claude-subscription", key: "made-up", token: "made-up", said: true}, // Claude Code takes the token first
		{check: "run = \"make judge\"", auth: "claude-subscription"},
		{check: "run = \"make judge\"", auth: "inherit", key: "made-up"},
		{check: "type = \"file_exists\"\npath = \"x\"", auth: "claude-subscription", key: "made-up"},
		{check: "run = \"make judge\"", auth: "claude-subscription\"\nenv = { ANTHROPIC_API_KEY = \"given\" }\n#", key: "made-up"},
	} {
		dir := realpath(t.TempDir())
		trial := "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + dir + "/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\n[[verify]]\nname = \"v\"\n" + c.check + "\n[reporter]\nharness = \"claude-code\"\n"
		for _, id := range []string{"c", "d"} {
			trial += "[[cells]]\nid = \"" + id + "\"\nharness = \"claude-code\"\nauth = \"" + c.auth + "\"\n"
		}
		_ = os.Mkdir(filepath.Join(dir, "bin"), 0o755)
		for name, text := range map[string]string{"trial.toml": trial, "task-prompt.md": "x\n", "bin/claude": "#!/bin/sh\necho 9.9.9\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"validate"}, {"run", "--dry-run"}} {
			for _, argv := range [][]string{{goBin}, {python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}} {
				cmd := exec.Command(argv[0], append(append(argv[1:], args[0], filepath.Join(dir, "trial.toml")), args[1:]...)...)
				cmd.Env = append(env(), "HOME="+dir+"/home", "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
				if c.key != "" {
					cmd.Env = append(cmd.Env, "ANTHROPIC_API_KEY="+c.key)
				}
				if c.token != "" {
					cmd.Env = append(cmd.Env, "ANTHROPIC_AUTH_TOKEN="+c.token)
				}
				out, _ := cmd.CombinedOutput()
				says := says
				if c.token != "" {
					says = strings.NewReplacer("cleanup get ANTHROPIC_API_KEY of", "cleanup get ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN of", "with ANTHROPIC_API_KEY of", "with ANTHROPIC_AUTH_TOKEN of", "ANTHROPIC_API_KEY`", "ANTHROPIC_API_KEY -u ANTHROPIC_AUTH_TOKEN`").Replace(says)
				}
				if n := strings.Count(string(out), says); n != map[bool]int{true: 1}[c.said] || !c.said && strings.Contains(string(out), "setup, checks and cleanup get") {
					t.Errorf("%s %v %q %s: said %d times\n%s", argv[0], args, c.check, c.auth, n, out)
				}
			}
		}
	}
}

// TestParityAnOwedCleanupAsksForTheProductsKey: beside claude-subscription the cleanup gets the key too. Gone later, it holds the cleanup when a
// file of the project has its name, for that can lead to another account; else it goes on. An older ajx's attempt goes on as it began: its
// commands get no key, whatever the shell has now, and nothing is asked.
func TestParityAnOwedCleanupAsksForTheProductsKey(t *testing.T) {
	const says = "ANTHROPIC_API_KEY "
	for _, c := range []struct {
		name, code string
		older      bool // begun by an ajx whose commands did not get it
		later      string
		asks       bool
	}{
		{name: "a file has its name", code: `key = os.getenv("ANTHROPIC_API_KEY", default="v")`, asks: true},
		{name: "no file has it", code: "key = 1"},
		{name: "older ajx and a file has its name", code: `key = os.getenv("ANTHROPIC_API_KEY", default="v")`, older: true},
		{name: "older ajx and another key", code: "key = 1", older: true, later: "made-up-other"},
		{name: "another key now", code: "key = 1", later: "made-up-other", asks: true},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(which+" "+c.name, func(t *testing.T) {
				t.Parallel()
				dir, away := realpath(t.TempDir()), realpath(t.TempDir())
				at := func(name string) string { return filepath.Join(dir, name) }
				standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
				if err != nil {
					t.Fatal(err)
				}
				for name, text := range map[string]string{"task-prompt.md": "Make made.txt\n", "p/app.py": c.code + "\n", "p/clean.sh": "env | grep -q =made-up- && w=' with a key'\necho \"cleaned$w\" >> \"" + away + "/cleaned\"\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + away + "/ws\"\n[task]\nprompt_file = \"task-prompt.md\"\nfixture_dir = \"p\"\n" +
						"[reporter]\nharness = \"claude-code\"\nauth = \"claude-subscription\"\n[[verify]]\nname = \"v\"\nrun = \"test -f made.txt\"\n[[teardown]]\nrun = \"sh clean.sh\"\n" +
						"[[cells]]\nid = \"c\"\nharness = \"claude-code\"\nauth = \"claude-subscription\"\n"} {
					_ = os.MkdirAll(filepath.Dir(at(name)), 0o755)
					if err := os.WriteFile(at(name), []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				_ = os.Mkdir(filepath.Join(away, "bin"), 0o755)
				_ = os.Mkdir(filepath.Join(away, "home"), 0o700)
				if err := os.WriteFile(filepath.Join(away, "bin", "claude"), standin, 0o755); err != nil {
					t.Fatal(err)
				}
				ajx := func(key string, args ...string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(append(argv[1:], "run", at("trial.toml")), args...)...)
					cmd.Env = append(env(), "HOME="+filepath.Join(away, "home"), "PATH="+filepath.Join(away, "bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+filepath.Join(away, "rec"))
					if key != "" {
						cmd.Env = append(cmd.Env, "ANTHROPIC_API_KEY="+key)
					}
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				if code, out := ajx("made-up-value", "--stages", "prepare,execute"); code != 0 {
					t.Fatalf("exit %d\n%s", code, out)
				}
				if c.older {
					state := at("ajx-reports/p/t/runs/c-r1/state.json")
					record := readJSON(state)
					marks := record["shell_values"].(map[string]any)
					delete(marks, "type_names")
					delete(marks["values"].(map[string]any), "ANTHROPIC_API_KEY")
					text, _ := json.Marshal(record)
					if err := os.WriteFile(state, text, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				code, out := ajx(c.later)
				cleaned, _ := os.ReadFile(filepath.Join(away, "cleaned"))
				asked := strings.Contains(out, says+"is not set, and was when this attempt began") || strings.Contains(out, says+"has another value than when this attempt began")
				if want := map[bool]int{true: 2}[c.asks]; code != want || asked != c.asks || string(cleaned) != map[bool]string{false: "cleaned\n"}[c.asks] || strings.Contains(out, "checks and cleanup get") != (c.later != "" && !c.older) && !c.asks {
					t.Errorf("exit %d, cleaned %q\n%s", code, cleaned, out)
				}
				if !c.asks {
					return
				}
				code, out = ajx("made-up-value") // the key is back
				if cleaned, _ = os.ReadFile(filepath.Join(away, "cleaned")); code != 0 || string(cleaned) != "cleaned with a key\n" {
					t.Errorf("exit %d, cleaned %q\n%s", code, cleaned, out)
				}
			})
		}
	}
}
