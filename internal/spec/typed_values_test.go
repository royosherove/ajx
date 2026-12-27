package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// A secret typed under [env] is hidden whatever its name, and an everyday value
// stays. skills/ajx/tests/test_known_values.py reads the same table. Each value
// has a process of its own, because what ajx knows stays known.
func TestTypedValuesAreHiddenWhateverTheirName(t *testing.T) {
	if row := os.Getenv("AJX_TYPED_ROW"); row != "" {
		var pair []string
		_ = json.Unmarshal([]byte(row), &pair)
		noteTyped(M{}, map[string]string{pair[0]: pair[1]})
		if util.Hide("it is "+pair[1]+" now") == "it is "+util.Redacted+" now" {
			os.Exit(3)
		}
		os.Exit(4)
	}
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/typed-values.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct{ Secret, Plain [][]string }
	if err := json.Unmarshal([]byte(strings.NewReplacer("{A}", "Zq7made1Up9", "{B}", "Kd8made2Up7").Replace(string(data))), &table); err != nil || len(table.Secret) == 0 || len(table.Plain) == 0 {
		t.Fatal(err)
	}
	for code, rows := range map[int][][]string{3: table.Secret, 4: table.Plain} {
		for _, pair := range rows {
			row, _ := json.Marshal(pair)
			cmd := exec.Command(os.Args[0], "-test.run=^TestTypedValuesAreHiddenWhateverTheirName$")
			cmd.Env = append(os.Environ(), "AJX_TYPED_ROW="+string(row))
			_ = cmd.Run()
			if got := cmd.ProcessState.ExitCode(); got != code {
				t.Errorf("%s: exit %d, not %d", pair[0], got, code)
			}
		}
	}
}

// The names of skills/ajx/tests/test_known_values.py.
func TestEverySignInThatAjxNamesIsHiddenWhenTheShellHasIt(t *testing.T) {
	names := strings.Fields(`ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_CUSTOM_HEADERS CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_FOUNDRY_API_KEY AZURE_CLIENT_SECRET CODEX_API_KEY
		CODEX_ACCESS_TOKEN OPENAI_API_KEY GEMINI_API_KEY GOOGLE_API_KEY CURSOR_API_KEY COPILOT_GITHUB_TOKEN GH_TOKEN GITHUB_TOKEN KIRO_API_KEY
		AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_BEARER_TOKEN_BEDROCK CLAUDE_CODE_MESSAGING_TOKEN`)
	for i, name := range names {
		value := fmt.Sprintf("CANARY-shell-%03d", i)
		t.Setenv(name, value)
		NoteSecrets(M{"env": M{}, "cells": []any{}, "reporter": M{}})
		if got := util.Hide("it is " + value); got != "it is <redacted>" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The same as in skills/ajx/tests/test_known_values.py.
func TestEachVariableThatTheTrialOrCodexNamesIsHiddenWhenTheShellHasIt(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	other := t.TempDir()
	provider := func(home, key, name string) {
		text := "[model_providers.p]\nbase_url = \"https://p.example.test/v1\"\nenv_key = \"" + key + "\"\nenv_http_headers = { X-Team = \"" + key + "_KEY\", X-Auth-User = \"WHO\", x-portkey-config = \"WHO\" }\n# caf\xe9\nand a line that is no TOML\n"
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	provider(os.Getenv("CODEX_HOME"), "OWN", "config.toml")
	provider(os.Getenv("CODEX_HOME"), "OWN_WORK", "work.config.toml")
	provider(other, "OTHER", "config.toml")
	hidden := strings.Fields("OWN OWN_KEY OWN_WORK OTHER OTHER_KEY BY_CONFIG BY_HEADER BY_DOT BY_ARGS BY_CELL BY_COMMAND E_TOKEN ENV_TOKEN JOINED_TOKEN KEPT_TOKEN CELL_TOKEN QUOTED_TOKEN TABBED_TOKEN")
	for _, name := range append(hidden, "NOBODY_TOKEN") {
		t.Setenv(name, "Made7Up"+name)
	}
	t.Setenv("E_FLAGS", "-mod=vendor")
	t.Setenv("WHO", "ec2-user")
	t.Setenv("BY_PLACEHOLDER", "ollama")
	address := "https://bob:canary-Gate7way@127.0.0.1:9/a"
	for _, name := range strings.Fields("ANTHROPIC_BASE_URL OPENAI_BASE_URL ANTHROPIC_FOUNDRY_BASE_URL GATEWAY") {
		t.Setenv(name, strings.Replace(address, "canary", name, 1))
	}
	t.Setenv("ANTHROPIC_BEDROCK_BASE_URL", "https://plain.example.test/bedrock")
	list := func(items ...any) []any { return items }
	NoteSecrets(M{"env": M{}, "reporter": M{},
		"runner":   M{"type": "docker", "args": list("-e", "E_TOKEN", "--env", "ENV_TOKEN", "-eJOINED_TOKEN", "-e", "E_FLAGS", "--env=GATEWAY")},
		"adapters": M{"mine": M{"execute": list("codex", "-c", `model_providers.q.env_key="BY_COMMAND"`)}, "shell": M{"execute": list("sh", "-c", "docker run \\\n\t-e QUOTED_TOKEN -e \"TABBED_TOKEN\" box")}},
		"auth": M{"k": M{"type": "codex-provider", "provider": "q", "args": list("--profile", "work", "-c", "model_providers.q.env_key=BY_ARGS"),
			"config": list(`model_providers.q.env_key="BY_CONFIG"`, `model_providers.q.env_http_headers={ "X-Key" = "BY_HEADER" }`, `model_providers.o.env_key="BY_PLACEHOLDER"`, `model_providers.q.env_http_headers.X-Key="BY_DOT"`)}},
		"cells": list(M{"id": "a", "harness": "codex", "args": list("--config=model_providers.q.env_key='BY_CELL'"), "env": M{"CODEX_HOME": other}},
			M{"id": "b", "harness": "codex", "runner": M{"type": "wrapper", "prefix": list("sudo", "--preserve-env=PATH,KEPT_TOKEN", "docker", "exec", "-e", "CELL_TOKEN", "box")}})})
	for _, name := range hidden {
		if got := util.Hide("it is Made7Up" + name); got != "it is <redacted>" {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, name := range strings.Fields("ANTHROPIC_BASE_URL OPENAI_BASE_URL ANTHROPIC_FOUNDRY_BASE_URL GATEWAY") {
		if got := util.Hide("401 at " + strings.Replace(address, "canary", name, 1) + ", password " + name + "-Gate7way"); got != "401 at <redacted>, password <redacted>" {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, text := range []string{"it is -mod=vendor", "/home/ec2-user/app", "ollama serve", "it is Made7UpNOBODY_TOKEN", "at https://plain.example.test/bedrock"} {
		if got := util.Hide(text); got != text {
			t.Errorf("%q: %q", text, got)
		}
	}
}
