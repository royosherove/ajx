package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const agentTrial = `[trial]
id = "t"
product = "demo"
workspace_root = %q
output_dir = "out"
timeout_seconds = 60
shell_startup = "skip"

[task]
prompt_file = "task-prompt.md"

[[verify]]
name = "made"
run = "test -f made.txt"

[reporter]
harness = %q
auth = %q

[adapters.other]
execute = ["other", "{prompt}"]
version = ["other", "--version"]

%s`

// agentRun is what one CLI said and what the agents' stand-ins
// (skills/ajx/tests/fixtures/agent-standin) got from it.
type agentRun struct {
	result
	calls   []string // program, argv and whether stdin was used
	prompts []string
	dir     string
}

func (r agentRun) read(t *testing.T, name string) map[string]any {
	t.Helper()
	return readJSON(filepath.Join(r.dir, "out", "runs", "c-r1", name))
}

var runFolderRe = regexp.MustCompile(`(/ws/|AJX_RUN_TOKEN=\\")[0-9a-f]+(?:/[0-9a-f]{10}\b)?|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`) // new in each run

type agentCase struct {
	bin, base, text, cells, reporter string
	auth                             string // of the reporter; "" for its default
	env                              []string
}

func newAgentCase(t *testing.T) *agentCase {
	t.Helper()
	c := &agentCase{base: realpath(t.TempDir()), text: "Create made.txt\n", reporter: "kiro-cli"}
	c.bin = filepath.Join(c.base, "bin")
	if err := os.Mkdir(c.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	standin, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "fixtures", "agent-standin"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kiro-cli", "gemini", "cursor-agent", "copilot", "codex", "claude", "other"} {
		if err := os.WriteFile(filepath.Join(c.bin, name), standin, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(python, filepath.Join(c.bin, "python3")); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *agentCase) write(t *testing.T, which string) string {
	t.Helper()
	dir := filepath.Join(c.base, which)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	trial := filepath.Join(dir, "trial.toml")
	for path, text := range map[string]string{filepath.Join(dir, "task-prompt.md"): c.text,
		trial: fmt.Sprintf(agentTrial, filepath.Join(dir, "ws"), c.reporter, c.auth, c.cells)} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return trial
}

func (c *agentCase) run(t *testing.T, which string, args ...string) agentRun {
	t.Helper()
	trial := c.write(t, which)
	record := filepath.Join(c.base, "."+which+".jsonl")
	os.Remove(record)
	args = append([]string{args[0], trial}, args[1:]...)
	cmd := exec.Command(goBin, args...)
	if which == "py" {
		cmd = exec.Command(python, append([]string{"-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}, args...)...)
	}
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.Env = append(env(c.env...), "STANDIN_REC="+record)
	for i, pair := range cmd.Env {
		if strings.HasPrefix(pair, "PATH=") {
			cmd.Env[i] = "PATH=" + c.bin + ":" + strings.TrimPrefix(pair, "PATH=")
		}
	}
	_ = cmd.Run()
	r := agentRun{result: result{cmd.ProcessState.ExitCode(), out.String(), errb.String()}, dir: filepath.Dir(trial)}
	data, _ := os.ReadFile(record)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call map[string]any
		if json.Unmarshal([]byte(line), &call) != nil {
			continue
		}
		r.prompts = append(r.prompts, fmt.Sprint(call["prompt"]))
		delete(call, "env")
		delete(call, "prompt")
		text, _ := json.Marshal(call)
		r.calls = append(r.calls, runFolderRe.ReplaceAllString(strings.ReplaceAll(string(text), r.dir, "<DIR>"), "$1<RUN>"))
	}
	return r
}

func (c *agentCase) both(t *testing.T, what string, args ...string) (py, gov agentRun) {
	t.Helper()
	py, gov = c.run(t, "py", args...), c.run(t, "go", args...)
	if py.code != gov.code {
		t.Errorf("%s: exit code python=%d go=%d\n%s\n%s", what, py.code, gov.code, py.stdout+py.stderr, gov.stdout+gov.stderr)
	}
	return py, gov
}

// TestParityTaskTextReachesTheAgent: a text that starts with a dash, or is too
// long for an argument, reaches every built-in agent whole, from both CLIs.
func TestParityTaskTextReachesTheAgent(t *testing.T) {
	c := newAgentCase(t)
	for _, harness := range []string{"kiro-cli", "gemini-cli", "cursor-agent", "copilot-cli", "codex"} {
		for _, text := range []string{"Create made.txt\n", "- Create made.txt\n- Then stop\n", "---\ntitle: a\n---\nCreate made.txt\n",
			"--model x made.txt\n", "made.txt " + strings.Repeat("é ", 70_000)} {
			c.text, c.cells = text, fmt.Sprintf("[[cells]]\nid = \"c\"\nharness = %q\n", harness)
			what := harness + " " + text[:5]
			for _, which := range []string{"py", "go"} {
				os.RemoveAll(filepath.Join(c.base, which))
			}
			py, gov := c.both(t, what, "run", "--stages", "prepare,execute,verify,teardown")
			if !reflect.DeepEqual(py.calls, gov.calls) || len(gov.calls) != 1 {
				t.Fatalf("%s: the CLIs started the agent differently:\n%.600v\n%.600v", what, py.calls, gov.calls)
			}
			for _, r := range []agentRun{py, gov} {
				if strings.TrimSpace(r.prompts[0]) != strings.TrimSpace(text) {
					t.Fatalf("%s: the agent got %.200q", what, r.prompts[0])
				}
				if v := r.read(t, "verify.json")["outcome"]; v != "succeeded" {
					t.Fatalf("%s: %v\n%s", what, v, r.stdout+r.stderr)
				}
				argv, _ := json.Marshal(r.read(t, "state.json")["execute"].(map[string]any)["argv"])
				if strings.Contains(string(argv), "made.txt") || strings.Contains(string(argv), "é é") {
					t.Fatalf("%s: the record holds the prompt: %.300s", what, argv)
				}
			}
		}
	}
}

// TestParityLongRunReported: a long run of kiro-cli, told and reported by
// kiro-cli, ends with its asks.
func TestParityLongRunReported(t *testing.T) {
	c := newAgentCase(t)
	c.cells, c.env = "[[cells]]\nid = \"c\"\nharness = \"kiro-cli\"\n", []string{"STANDIN_CALLS=250"}
	py, gov := c.both(t, "a long run", "run", "--no-synthesis")
	for _, r := range []agentRun{py, gov} {
		if status := r.read(t, "asks.json")["extraction_status"]; r.code != 0 || status != "ok" || len(r.calls) != 3 || len(r.prompts[2]) < 131_072 {
			t.Fatalf("%d %v %d\n%s", r.code, status, len(r.calls), r.stdout+r.stderr)
		}
		if from := fmt.Sprint(r.read(t, "state.json")["journey_provenance"]); !strings.HasPrefix(from, "self-narrated") {
			t.Fatal(from)
		}
	}
}

// TestParityReporterTakesOver: while no reporter call succeeded, another
// reporter may take the folder; then it stays.
func TestParityReporterTakesOver(t *testing.T) {
	c := newAgentCase(t)
	c.cells, c.env = "[[cells]]\nid = \"c\"\nharness = \"kiro-cli\"\n", []string{"AJX_STANDIN_FAIL=kiro-cli"}
	c.both(t, "a failed reporter", "run", "--no-synthesis")
	c.reporter = "codex"
	py, gov := c.both(t, "another reporter", "run", "--stages", "extract,measure,render", "--no-synthesis")
	for _, r := range []agentRun{py, gov} {
		if r.code != 0 || r.read(t, "asks.json")["extraction_status"] != "ok" || len(r.calls) != 1 || !strings.Contains(r.calls[0], `"program":"codex"`) {
			t.Fatalf("%d %v\n%s", r.code, r.calls, r.stdout+r.stderr)
		}
	}
	c.reporter, c.env = "kiro-cli", nil
	py, gov = c.both(t, "back again", "run", "--no-synthesis")
	for _, r := range []agentRun{py, gov} {
		if r.code != 2 || len(r.calls) != 0 || !strings.Contains(r.stderr, "reporter harness: 'codex' -> 'kiro-cli'") {
			t.Fatalf("%d %v\n%s", r.code, r.calls, r.stdout+r.stderr)
		}
	}
}

// TestParityCellSettings: a key that does nothing is refused or named with the
// same words by both CLIs, before any agent starts, and the settings an agent
// takes reach it in the same way.
func TestParityCellSettings(t *testing.T) {
	c := newAgentCase(t)
	cell := func(id, harness, rest string) string {
		return fmt.Sprintf("[[cells]]\nid = %q\nharness = %q\n%s\n", id, harness, rest)
	}
	warned := func(r agentRun) string {
		var out []string
		for _, line := range strings.Split(r.stdout+r.stderr, "\n") {
			if _, text, ok := strings.Cut(line, "WARNING "); ok {
				out = append(out, text)
			}
		}
		return strings.ReplaceAll(strings.Join(out, "\n"), r.dir, "<DIR>")
	}
	bullets := "- Create made.txt\n"
	for what, x := range map[string]struct{ cells, text, refused, warning string }{
		"mode on codex":     {cell("c", "codex", `permission_mode = "plan"`), "", "codex does not take permission_mode", ""},
		"mode on kiro":      {cell("c", "kiro-cli", `permission_mode = "plan"`), "", "kiro-cli does not take permission_mode", ""},
		"args on claude":    {cell("c", "claude-code", `permission_args = []`), "", "for claude-code set permission_mode", ""},
		"mode on adapter":   {cell("c", "other", `permission_mode = "plan"`), "", "[adapters.other] has no place for permission_mode", ""},
		"mode no text":      {cell("c", "claude-code", `permission_mode = 1`), "", "permission_mode must be a string", ""},
		"args no list":      {cell("c", "kiro-cli", `permission_args = "-a"`), "", "permission_args must be a list of strings", ""},
		"args not strings":  {cell("c", "kiro-cli", `permission_args = [1]`), "", "permission_args must be a list of strings", ""},
		"near key":          {cell("c", "claude-code", `permision_mode = "plan"`), "", "did you mean 'permission_mode'?", ""},
		"near key 2":        {cell("c", "claude-code", `Auth = "inherit"`), "", "did you mean 'auth'?", ""},
		"text under env":    {cell("c", "claude-code", `env = { CACHE = "$HOME/c", HOME = "${HOME}" }`), "", "", "cell c: CACHE in its env is taken as written, so the agent and the checks get the text $HOME, not the value. Set CACHE in the env of a table of its own such as [auth.mine]"},
		"text, own table":   {cell("c", "claude-code", "auth = \"m\"\n[auth.m]\ntype = \"inherit\"\nenv = { A = \"${NOT_SET}x\" }\n[env]\nB = \"${NOT_SET}\""), "", "", "Set B in the env of [auth.m]: there ajx fills in ${NOT_SET}"},
		"text, cursor":      {cell("c", "cursor-agent", `env = { A = "${NOT_SET}", B = "$HOME" }`), "", "", `with type = "inherit", and auth = "mine"`},
		"text, copilot":     {cell("c", "copilot-cli", `env = { B = "$HOME" }`), "", "", `with type = "inherit", and auth = "mine"`},
		"text, login named": {cell("c", "copilot-cli", "auth = \"github-login\"\nenv = { B = \"$HOME\" }"), "", "", `with type = "github-login", and auth = "mine"`},
		"text, kiro":        {cell("c", "kiro-cli", `env = { B = "$HOME" }`), "", "", `with type = "kiro-login", and auth = "mine"`},
		"text, agent's key": {cell("c", "claude-code", `env = { ANTHROPIC_API_KEY = "${HOME}" }`), "", "", "Named in an [auth.*] table, ANTHROPIC_API_KEY can be what the agent signs in with, in place of another sign-in."},
		"text, agent's own": {cell("c", "claude-code", `env = { ANTHROPIC_PROFILE = "${ANTHROPIC_PROFILE}" }`), "", "", "Leave the line out: on this machine the agent and the checks get ANTHROPIC_PROFILE from your shell."},
		"text, half a key":  {cell("c", "claude-code", `env = { AWS_SECRET_ACCESS_KEY = "${HOME}" }`), "", "", "such as TASK_AWS_SECRET_ACCESS_KEY, in the env of a table of its own"},
		"text, type's key":  {cell("c", "claude-code", "auth = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${ANTHROPIC_API_KEY}\" }"), "", "", "there ajx fills in ${ANTHROPIC_API_KEY}"},
		"text, hidden":      {cell("c", "claude-code", "auth = \"m\"\nenv = { FED = \"$FED\" }\n[auth.m]\ntype = \"inherit\"\nrequired_env = [\"FED\"]"), "", "", "the agent and the checks get FED from your shell"},
		"no text under env": {cell("c", "claude-code", `env = { A = "pa$5x", B = "$$HOME", C = "\\$HOME", D = "${NOT_SET}", MY_COMMAND = "ls $HOME", E = "$HOME_X" }`), "", "", "-"},
		"unknown key":       {cell("c", "kiro-cli", "retries = 3\nzeta = 1"), "", "", "'retries' in cell c is not a cell key"},
		"effort":            {cell("a", "gemini-cli", `effort = "low"`) + cell("b", "gemini-cli", `effort = "high"`), "", "", "effort has no effect in cells a, b"},
		"effort and config": {cell("a", "copilot-cli", "effort = \"low\"\nconfig = \"user\"") + cell("b", "copilot-cli", ""), "", "", "cells a, b start the same command (effort and config differ"},
		"same by default":   {cell("a", "claude-code", `permission_mode = "bypassPermissions"`) + cell("b", "claude-code", ""), "", "", "cells a, b start the same command: "},
		"adapter keys":      {cell("a", "other", `model = "x"`) + cell("b", "other", `model = "y"`), "", "", "[adapters.other] has no model_args"},
		"adapter place":     {cell("a", "other", "model = \"x\"\nargs = [\"--model={model}\"]") + cell("b", "other", "model = \"y\"\nargs = [\"--model={model}\"]"), "", "", "-"},
		"dash in args":      {cell("c", "other", `args = ["{prompt}"]`), bullets, "", "cell c: the task text starts with"},
		"text in a line":    {cell("c", "other", `args = ["Do this: {prompt}"]`), "", "", "words of the task can run as commands"},
		"text behind ssh":   {cell("c", "other", `args = ["far", "ssh", "h", "{prompt}"]`), "", "", "has ssh in front of the task text"},
		"text as code":      {cell("c", "other", `args = ["bash", "-c", "x {prompt}"]`), "", "bash reads the task text in [adapters.other] execute as code", ""},
		"near, no limit":    {cell("c", "kiro-cli", `mode = "fast"`), "", "", "so it has no effect; did you mean 'model'?"},
		"asked for all":     {cell("c", "codex", `permission_mode = "bypassPermissions"`), "", "", "-"},
		"dash for adapter":  {cell("c", "other", ""), bullets, "", "cell c: the task text starts with"},
		"real differences":  {cell("a", "kiro-cli", `effort = "low"`) + cell("b", "kiro-cli", `effort = "high"`), "", "", "-"},
	} {
		c.cells, c.text, c.env = x.cells, x.text, nil
		if strings.HasPrefix(what, "text, ") {
			c.env = []string{"FED=made-up", "ANTHROPIC_PROFILE=made-up", "ANTHROPIC_API_KEY=made-up"}
		}
		if c.text == "" {
			c.text = "Create made.txt\n"
		}
		for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--stages", "prepare,execute"}} {
			for _, which := range []string{"py", "go"} {
				os.RemoveAll(filepath.Join(c.base, which, "out"))
			}
			name := what + " " + args[0]
			py, gov := c.both(t, name, args...)
			if args[0] != "validate" || x.refused != "" {
				diff(t, name+" stderr", strings.ReplaceAll(norm(py.stderr, nil), py.dir, "<DIR>"), strings.ReplaceAll(norm(gov.stderr, nil), gov.dir, "<DIR>"))
			}
			diff(t, name+" warnings", warned(py), warned(gov))
			if x.refused != "" {
				if gov.code != 2 || !strings.Contains(gov.stderr, "cell c: ") || !strings.Contains(gov.stderr, x.refused) || len(gov.calls)+len(py.calls) != 0 {
					t.Errorf("%s: %d %v\n%s", name, gov.code, gov.calls, gov.stdout+gov.stderr)
				}
				continue
			}
			none := x.warning == "-"
			if got := warned(gov); none && strings.Contains(got, "cell") || !none && !strings.Contains(got, x.warning) {
				t.Errorf("%s: warnings %q, want %q", name, got, x.warning)
			}
			if !reflect.DeepEqual(py.calls, gov.calls) {
				t.Errorf("%s: the CLIs started the agent differently:\n%v\n%v", name, py.calls, gov.calls)
			}
		}
	}
	for _, args := range []string{`["--trust-tools=fs_read"]`, `[]`, `["--trust-all-tools"]`} {
		c.text, c.cells = "Create made.txt\n", cell("c", "kiro-cli", "permission_args = "+args)
		for _, which := range []string{"py", "go"} {
			os.RemoveAll(filepath.Join(c.base, which, "out"))
		}
		py, gov := c.both(t, "kiro "+args, "run", "--no-synthesis")
		if !reflect.DeepEqual(py.calls, gov.calls) || len(gov.calls) != 3 {
			t.Fatalf("kiro %s:\n%v\n%v", args, py.calls, gov.calls)
		}
		if strings.Contains(gov.calls[0], "--trust-all-tools") != strings.Contains(args, "all") || strings.Contains(gov.calls[0], "fs_read") != strings.Contains(args, "fs_read") {
			t.Errorf("kiro %s: %s", args, gov.calls[0])
		}
		for _, key := range []string{"constraints", "agent", "limitations"} {
			p, _ := json.Marshal(py.read(t, "run.json")[key])
			g, _ := json.Marshal(gov.read(t, "run.json")[key])
			if string(p) != string(g) {
				diff(t, "run.json "+key, string(p), string(g))
			}
		}
	}
}

// TestParityAccountWithoutTheCellsArgs: both CLIs say before the start that the
// call for the agent's own account goes without the cell's args, and what they
// name instead reaches that call.
func TestParityAccountWithoutTheCellsArgs(t *testing.T) {
	c := newAgentCase(t)
	const says = "cell c: args go to the worker only"
	for harness, option := range map[string]string{"claude-code": "--settings", "codex": "--profile", "kiro-cli": "--agent",
		"gemini-cli": "--extensions", "cursor-agent": "--endpoint", "copilot-cli": "--model", "other": "--model"} {
		args := fmt.Sprintf("args = [%q, \"corp\"]\n", option)
		for _, inAuth := range []bool{false, true} {
			cell, auth := args, ""
			if inAuth {
				cell, auth = "", args
			}
			resumes := harness != "copilot-cli" && harness != "other"
			if inAuth && !resumes {
				continue
			}
			c.cells = fmt.Sprintf("[[cells]]\nid = \"c\"\nharness = %q\nauth = \"me\"\n%s[auth.me]\ntype = \"inherit\"\n%s", harness, cell, auth)
			for _, command := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--no-synthesis"}} {
				for _, which := range []string{"py", "go"} {
					os.RemoveAll(filepath.Join(c.base, which, "out"))
				}
				py, gov := c.both(t, harness+" "+command[0], command...)
				for _, r := range []agentRun{py, gov} {
					if strings.Contains(r.stdout+r.stderr, says) != (resumes && !inAuth) {
						t.Errorf("%s %s, in auth %v:\n%s", harness, command[0], inAuth, r.stdout+r.stderr)
					}
				}
				if command[0] != "run" {
					continue
				}
				if !reflect.DeepEqual(py.calls, gov.calls) || len(gov.calls) < 2 {
					t.Fatalf("%s: the CLIs started the agent differently:\n%v\n%v", harness, py.calls, gov.calls)
				}
				if resumes && (!strings.Contains(gov.calls[0], option) || strings.Contains(gov.calls[1], option) != inAuth) {
					t.Errorf("%s, in auth %v: %v", harness, inAuth, gov.calls)
				}
				if from := fmt.Sprint(gov.read(t, "state.json")["journey_provenance"]); resumes && !strings.HasPrefix(from, "self-narrated") {
					t.Errorf("%s: %s", harness, from)
				}
			}
		}
	}
}

// TestParityReportersKeyStaysWithItsAddress: both CLIs refuse with the same words
// when the person's own settings send the reporter's key to another address.
func TestParityReportersKeyStaysWithItsAddress(t *testing.T) {
	c := newAgentCase(t)
	own := filepath.Join(c.base, "own")
	const corp = "model_provider = \"corp\"\n[model_providers.corp]\nbase_url = \"https://gateway.example/v1\"\n"
	const claude, codex = ".claude/settings.json", ".codex/config.toml"
	for i, x := range []struct {
		agent, auth, file, text, cell, says string // says "-": nothing may be said
	}{
		{"codex", "openai-api", codex, corp + "env_key = \"OPENAI_API_KEY\"\n", "config = \"user\"\nauth = \"inherit\"\n", "reporter: model_provider in ~/.codex/config.toml"},
		{"codex", "openai-api", codex, corp + "env_http_headers = { api-key = \"OPENAI_API_KEY\" }\n", "auth = \"openai-api\"\n", "cell c: model_provider in ~/.codex/config.toml"},
		{"codex", "openai-api", codex, corp + "env_key = \"SAME_KEY\"\n", "config = \"user\"\n", "reporter: model_provider in"},
		{"codex", "openai-api", codex, corp + "env_key = \"CORP_KEY\"\n", "config = \"user\"\n", "-"},
		{"codex", "openai-api", codex, "\ufeffopenai_base_url = \"https://gateway.example/v1\"\r\n", "config = \"user\"\n", "reporter: openai_base_url in"},
		{"codex", "openai-api", codex, "a = = 1", "config = \"user\"\n", "ajx cannot read your own settings in ~/.codex/config.toml"},
		{"codex", "openai-api", codex, "profile = 3\nprofiles = 1\nmodel_provider = []\n", "config = \"user\"\n", "-"},
		{"codex", "p", codex, "", "config = \"user\"\n[auth.p]\ntype = \"openai-api\"\nargs = [\"--profile\", \"corp\"]\n", "reporter: the args of auth p name a profile"},
		{"codex", "inherit", codex, "openai_base_url = \"https://gateway.example/v1\"\n", "config = \"user\"\n", "reporter: openai_base_url in"},
		{"claude-code", "anthropic-api", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}`, "config = \"user\"\n", "reporter: ANTHROPIC_BASE_URL in ~/.claude/settings.json"},
		{"claude-code", "anthropic-api", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_AUTH_TOKEN": "another"}}`, "config = \"user\"\n", "-"},
		{"claude-code", "inherit", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}`, "config = \"user\"\n", "-"},
		{"claude-code", "claude-subscription", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}`, "config = \"user\"\n", "-"},
		{"claude-code", "anthropic-api", claude, `{"env": 3}`, "config = \"user\"\n", "-"},
		{"claude-code", "anthropic-api", claude, `{"env"`, "config = \"user\"\n", "ajx cannot read your own settings in ~/.claude/settings.json"},
		{"claude-code", "p", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_API_KEY": "made-up\n"}}`, "config = \"user\"\n[auth.p]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${SAME_KEY}\" }\n", `as a copy of [auth.p] with ANTHROPIC_BASE_URL = "..." added to its env`},
		{"claude-code", "p", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}`, "config = \"user\"\n[auth.p]\ntype = \"anthropic-api\"\nenv = { ANTHROPIC_API_KEY = \"${OTHER_KEY}\" }\n", "-"},
		{"codex", "p", codex, corp + "env_key = \"OPENAI_API_KEY\"\n", "config = \"user\"\n[auth.p]\ntype = \"openai-api\"\nenv = { OPENAI_API_KEY = \"${OTHER_KEY}\" }\n", "-"},
		{"claude-code", "inherit", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}`, "env = { ANTHROPIC_BASE_URL = \"https://gateway.example\" }\nauth = \"anthropic-api\"\n", "-"},
		{"claude-code", "anthropic-api", claude, `{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_AUTH_TOKEN": "made-up"}}`, "config = \"user\"\n", "reporter: ANTHROPIC_BASE_URL in"},
		{"claude-code", "inherit", claude, `{"env": `, "env = { ANTHROPIC_BASE_URL = \"https://gateway.example\" }\nauth = \"anthropic-api\"\n", "for the worker only"},
		{"claude-code", "inherit", claude, `{"env": {"ANTHROPIC_API_KEY": "another"}}`, "env = { ANTHROPIC_BASE_URL = \"https://gateway.example\" }\nauth = \"anthropic-api\"\n", "-"},
		{"codex", "p", codex, corp + "env_key = \"OTHER_KEY\"\nrequires_openai_auth = true\n", "config = \"user\"\n[auth.p]\ntype = \"openai-api\"\nenv = { OPENAI_API_KEY = \"${OTHER_KEY}\" }\n", "reporter: model_provider in"},
		{"codex", "openai-api", codex, corp + "env_key = \"CODEX_API_KEY\"\n", "auth = \"inherit\"\n", `cell c: model_provider in ~/.codex/config.toml`},
		{"claude-code", "inherit", claude, `{"env": {"ANTHROPIC_API_KEY": "another"}}`, "config = \"user\"\nenv = { ANTHROPIC_BASE_URL = \"https://gateway.example\" }\nauth = \"inherit\"\n", "for the worker only"},
		{"claude-code", "inherit", claude, `{"env": {"ANTHROPIC_API_KEY": "another"}}`, "runner = { type = \"docker\", image = \"x\" }\nenv = { ANTHROPIC_BASE_URL = \"https://gateway.example\", ANTHROPIC_API_KEY = \"of-the-trial\" }\nauth = \"inherit\"\n", "-"},
		{"claude-code", "inherit", claude, "", "runner = { type = \"docker\", image = \"x\" }\nenv = { ANTHROPIC_BASE_URL = \"https://gateway.example\", ANTHROPIC_AUTH_TOKEN = \"of-the-trial\" }\nauth = \"inherit\"\n", "-"},
		{"claude-code", "inherit", claude, "", "runner = { type = \"docker\", image = \"x\" }\nenv = { ANTHROPIC_BASE_URL = \"https://gateway.example\", ANTHROPIC_API_KEY = \"made-up\" }\nauth = \"inherit\"\n", "for the worker only"},
		{"claude-code", "anthropic-api", claude, "", "env = { ANTHROPIC_BASE_URL = \"https://gateway.example\" }\nauth = \"anthropic-api\"\n", "for the worker only"},
	} {
		os.RemoveAll(own)
		if err := os.MkdirAll(filepath.Join(own, filepath.Dir(x.file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(own, x.file), []byte(x.text), 0o644); err != nil {
			t.Fatal(err)
		}
		c.env = []string{"HOME=" + own, "OPENAI_API_KEY=made-up", "SAME_KEY=made-up", "OTHER_KEY=k-of-mine", "CODEX_API_KEY=made-up", "ANTHROPIC_API_KEY=made-up"}
		c.reporter, c.auth = x.agent, x.auth
		c.cells = fmt.Sprintf("[[cells]]\nid = \"c\"\nharness = %q\n%s", x.agent, x.cell)
		py, gov := c.both(t, fmt.Sprint(i), "validate")
		words := func(r agentRun) string {
			var out []string
			for _, line := range strings.Split(r.stdout+r.stderr, "\n") {
				if strings.Contains(line, "trial file error") || strings.Contains(line, "own settings") {
					out = append(out, strings.ReplaceAll(line, r.dir, "<DIR>"))
				}
			}
			return strings.Join(out, "\n")
		}
		diff(t, fmt.Sprint(i), words(py), words(gov))
		if got := words(gov); x.says == "-" && got != "" || x.says != "-" && !strings.Contains(got, x.says) || strings.Contains(got, "gateway.example") {
			t.Errorf("%d: %q, want %q\n%s", i, got, x.says, gov.stdout+gov.stderr)
		}
	}
}
