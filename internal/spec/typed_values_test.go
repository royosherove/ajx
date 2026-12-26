package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
		AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_BEARER_TOKEN_BEDROCK`)
	for i, name := range names {
		value := fmt.Sprintf("CANARY-shell-%03d", i)
		t.Setenv(name, value)
		NoteSecrets(M{"env": M{}, "cells": []any{}, "reporter": M{}})
		if got := util.Hide("it is " + value); got != "it is <redacted>" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
