package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestParityTheNamedCredentialPays: the trial names a credential, the shell has
// another one that the agent would take first. No call of the agent gets that
// one, checks do, and doctor says so. Who names nothing goes on with the shell's.
func TestParityTheNamedCredentialPays(t *testing.T) {
	const bed = "[auth.a]\ntype = \"claude-bedrock\"\nenv = { AWS_PROFILE = \"sandbox\", AWS_REGION = \"us-east-1\" }\nidentity_cmd = [\"aws\", \"sts\", \"get-caller-identity\", \"--profile\", \"sandbox\"]\n"
	const own = "[auth.a]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${MY_KEY}\" }\n"
	const local = "[environments.here]\nbackend = \"local\"\n[env]\nPATH = \"@BIN@:/usr/bin:/bin\"\nSTANDIN_REC = \"@REC@\"\n"
	for _, c := range []struct {
		name, harness, use, auth, cell string
		shell                          []string // it has these
		kept, gets                     []string // of the names, each call lacks these and has those
		doctor                         int      // -1: not asked
		says                           []string // of doctor
	}{
		{name: "a Bedrock profile and a Bedrock key", harness: "claude-code", use: "a", auth: bed, shell: []string{"AWS_BEARER_TOKEN_BEDROCK"}, kept: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			gets: []string{"AWS_PROFILE"}, says: []string{"(model credentials): account of --profile sandbox in sandbox. AWS_BEARER_TOKEN_BEDROCK in your shell is not used\n"}},
		{name: "a Bedrock profile and a key that unset takes away", harness: "claude-code", use: "a", auth: bed + "unset = [\"AWS_BEARER_TOKEN_BEDROCK\"]\n", shell: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			gets: []string{"AWS_PROFILE"}, says: []string{"(model credentials): account of --profile sandbox in sandbox\n"}},
		{name: "Bedrock without an account of its own", harness: "claude-code", use: "a", auth: strings.Replace(bed, "AWS_PROFILE = \"sandbox\", ", "", 1), shell: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			gets: []string{"AWS_BEARER_TOKEN_BEDROCK"}, says: []string{"AWS_BEARER_TOKEN_BEDROCK is set, and goes before the account that identity_cmd asks for\n"}},
		{name: "keys of its own and a profile", harness: "claude-code", use: "a", auth: "[auth.a]\ntype = \"claude-bedrock\"\nenv = { AWS_REGION = \"us-east-1\", AWS_ACCESS_KEY_ID = \"${MY_KEY}\", AWS_SECRET_ACCESS_KEY = \"x\" }\nidentity_cmd = [\"aws\", \"sts\", \"get-caller-identity\", \"now\"]\n",
			shell: []string{"MY_KEY", "AWS_PROFILE"}, kept: []string{"AWS_PROFILE"}, gets: []string{"AWS_ACCESS_KEY_ID"}, says: []string{"(model credentials): account of now. AWS_PROFILE in your shell is not used\n"}},
		{name: "a key of its own and a gateway's token", harness: "claude-code", use: "a", auth: own, shell: []string{"MY_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"}, kept: []string{"ANTHROPIC_AUTH_TOKEN"},
			gets: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"}, says: []string{"ANTHROPIC_API_KEY is set. ANTHROPIC_AUTH_TOKEN in your shell is not used\n", "goes to another address by ANTHROPIC_BASE_URL in your shell, which is there for another key"}},
		{name: "the same in an environment", harness: "claude-code", use: "a", auth: own + local, cell: "environment = \"here\"\n", shell: []string{"MY_KEY", "ANTHROPIC_AUTH_TOKEN"}, kept: []string{"ANTHROPIC_AUTH_TOKEN"},
			gets: []string{"ANTHROPIC_API_KEY"}, doctor: -1},
		{name: "the shell's key and token", harness: "claude-code", use: "anthropic-api", shell: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"},
			gets: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}, says: []string{"(model credentials): ANTHROPIC_AUTH_TOKEN is set\n"}},
		{name: "a subscription and a token", harness: "claude-code", use: "claude-subscription", shell: []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}, kept: []string{"ANTHROPIC_AUTH_TOKEN"},
			gets: []string{"CLAUDE_CODE_OAUTH_TOKEN"}, says: []string{"CLAUDE_CODE_OAUTH_TOKEN is set. ANTHROPIC_AUTH_TOKEN in your shell is not used\n"}},
		{name: "a named login token and a key", harness: "claude-code", use: "a", auth: "[auth.a]\ntype = \"env\"\nenv = { CLAUDE_CODE_OAUTH_TOKEN = \"${CLAUDE_CODE_OAUTH_TOKEN}\" }\n", shell: []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"},
			kept: []string{"ANTHROPIC_API_KEY"}, gets: []string{"CLAUDE_CODE_OAUTH_TOKEN"}, says: []string{"CLAUDE_CODE_OAUTH_TOKEN is set. ANTHROPIC_API_KEY in your shell is not used\n"}},
		{name: "a named Kiro login that goes before the key", harness: "kiro-cli", use: "kiro-login", shell: []string{"KIRO_API_KEY"}, gets: []string{"KIRO_API_KEY"}, says: []string{"Kiro CLI takes this saved login before KIRO_API_KEY\n"}},
		{name: "Kiro with only the default", harness: "kiro-cli", shell: []string{"KIRO_API_KEY"}, gets: []string{"KIRO_API_KEY"}, says: []string{"signed in, says `kiro-cli whoami`. Kiro CLI takes this saved login before KIRO_API_KEY\n"}},
		{name: "a named Cursor login", harness: "cursor-agent", use: "cursor-login", shell: []string{"CURSOR_API_KEY"}, kept: []string{"CURSOR_API_KEY"}, says: []string{"(stand-in). CURSOR_API_KEY in your shell is not used\n", "WARNING auth cursor-login names the login that the agent itself saved, and CURSOR_API_KEY in your shell is not used. To use it, write CURSOR_API_KEY = "}},
		{name: "a named GitHub login", harness: "copilot-cli", use: "github-login", shell: []string{"GH_TOKEN"}, kept: []string{"GH_TOKEN"}, doctor: 4, says: []string{"GitHub Copilot CLI has no command that says whether it is signed in. GH_TOKEN in your shell is not used: to use it, write GH_TOKEN = "}},
		{name: "GitHub with only the default", harness: "copilot-cli", shell: []string{"GH_TOKEN"}, gets: []string{"GH_TOKEN"}, says: []string{"GH_TOKEN is set\n"}},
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
				use, reporter, kept := "", c.harness, ""
				if c.use != "" {
					use = "auth = \"" + c.use + "\"\n"
				}
				if reporter != "claude-code" && reporter != "kiro-cli" { // it cannot write a report
					reporter = ""
				}
				if c.doctor >= 0 { // a check still gets what the shell has
					for _, name := range c.kept {
						kept += "[[verify]]\nname = \"" + name + "\"\nrun = '[ \"$" + name + "\" = \"made-up " + name + "\" ]'\n"
					}
				}
				auth := strings.NewReplacer("@BIN@", at("bin"), "@REC@", at("rec")).Replace(c.auth)
				files := map[string]string{"task-prompt.md": "Make made.txt\n", "bin/aws": "#!/bin/sh\n[ \"$1\" = --version ] && exit 0\nshift 2\necho \"account of $*${AWS_PROFILE:+ in $AWS_PROFILE}\"\n",
					"trial.toml": "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \"" + at("ws") + "\"\n[task]\nprompt_file = \"task-prompt.md\"\n[reporter]\n"}
				if reporter == "" {
					files["trial.toml"] += "harness = \"claude-code\"\n"
				} else {
					files["trial.toml"] += "harness = \"" + reporter + "\"\n" + use
				}
				files["trial.toml"] += auth + "[[verify]]\nname = \"made\"\nrun = \"test -f made.txt\"\n" + kept + "[[cells]]\nid = \"c\"\nharness = \"" + c.harness + "\"\n" + use + c.cell
				for _, program := range []string{"claude", "kiro-cli", "cursor-agent", "copilot"} {
					files["bin/"+program] = string(standin)
				}
				for name, text := range files {
					if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at(name), []byte(text), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				_ = os.MkdirAll(at("home"), 0o700)
				ajx := func(command string) (int, string) {
					argv := []string{goBin}
					if which == "py" {
						argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
					}
					cmd := exec.Command(argv[0], append(argv[1:], command, at("trial.toml"))...)
					cmd.Env = append(env(), "HOME="+at("home"), "PATH="+at("bin")+":"+os.Getenv("PATH"), "STANDIN_REC="+at("rec"))
					for _, name := range c.shell {
						value := "made-up " + name
						if strings.HasSuffix(name, "_URL") {
							value = "https://gw.example"
						}
						cmd.Env = append(cmd.Env, name+"="+value)
					}
					out, _ := cmd.CombinedOutput()
					return cmd.ProcessState.ExitCode(), string(out)
				}
				if c.doctor >= 0 {
					code, out := ajx("doctor")
					if reporter != "" && code != c.doctor {
						t.Errorf("doctor: exit %d, want %d\n%s", code, c.doctor, out)
					}
					for _, says := range c.says {
						if n := strings.Count(out, says); n == 0 || n == 1 && strings.HasPrefix(says, "(model") && reporter == "claude-code" { // the reporter's line too
							t.Errorf("doctor does not say %q\n%s", says, out)
						}
					}
				}
				code, out := ajx("run")
				if code != 0 {
					t.Errorf("run: exit %d\n%s", code, out)
				}
				record, _ := os.ReadFile(at("rec"))
				calls := 0
				for _, line := range strings.Split(strings.TrimSpace(string(record)), "\n") {
					var call struct {
						Program string
						Env     []string
					}
					if json.Unmarshal([]byte(line), &call) != nil || call.Program != map[string]string{"claude-code": "claude", "copilot-cli": "copilot"}[c.harness] && call.Program != c.harness {
						continue // of the reporter, whose agent is another one
					}
					calls++
					for _, name := range c.kept {
						if slices.Contains(call.Env, name) {
							t.Errorf("call %d of %s gets %s", calls, call.Program, name)
						}
					}
					for _, name := range c.gets {
						if !slices.Contains(call.Env, name) {
							t.Errorf("call %d of %s gets no %s", calls, call.Program, name)
						}
					}
				}
				if want := map[bool]int{true: 3, false: 1}[reporter != ""]; calls < want {
					t.Errorf("%d calls of the agent, want %d\n%s", calls, want, out)
				}
				if len(c.kept) == 0 || c.doctor < 0 {
					return
				}
				// An attempt that an older ajx made: the change of the payer is said once at the start.
				const says = "WARNING from here on the sign-in that auth "
				if _, out = ajx("run"); strings.Contains(out, says) {
					t.Errorf("run says a change that is none:\n%s", out)
				}
				file := at("ajx-reports/p/t/runs/c-r1/state.json")
				data, _ := os.ReadFile(file)
				if !strings.Contains(string(data), "\"kept_from_agent\"") {
					t.Errorf("not on record: %s", data)
				}
				if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), "kept_from_agent", "x")), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, out = ajx("run"); strings.Count(out, says+c.use+" names pays. Earlier calls of this trial (c-r1) got "+c.kept[0]+" from your shell.") != 1 {
					t.Errorf("no word about the payer:\n%s", out)
				}
			})
		}
	}
}
