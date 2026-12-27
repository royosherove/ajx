package envcheck

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/builtin"
	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// The env of Claude Code's settings.json (the person's and the project's), and the
// variables that the project's Codex config names;
// skills/ajx/tests/test_known_values.py has the same.
func TestWhatTheSettingsFilesGiveOrNameIsHidden(t *testing.T) {
	own, project, cloned := t.TempDir(), t.TempDir(), t.TempDir()
	put := func(text string, path ...string) {
		file := filepath.Join(path...)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(`{"env": {"DATABASE_URL": "postgres://app:Zq7made1Up9@db/shop", "SHOP_TOKEN": "Made7UpOwn", "SHOP_PASSWORD": "471147", "ANTHROPIC_AUTH_TOKEN": "lmstudio", "MAX_MCP_OUTPUT_TOKENS": "100000",
		"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "3600000", "ANTHROPIC_MODEL": "claude-opus-4-5", "BASH_DEFAULT_TIMEOUT_MS": 1200000, "DISABLE_TELEMETRY": true}}`, own, "settings.json")
	put(`{"env": {"P_TOKEN": "Made7UpProject"}}`, project, ".claude", "settings.json")
	put(`{"env": {"L_TOKEN": "Made7UpLocal"}}`, project, ".claude", "settings.local.json")
	put(`{"env": {"C_TOKEN": "Made7UpCloned"}}`, cloned, ".claude", "settings.json")
	for folder, name := range map[string]string{project: "BY_FOLDER", cloned: "BY_CLONED"} {
		put(strings.ReplaceAll("[mcp_servers.a]\nbearer_token_env_var = \"N\"\nenv_http_headers = { X-Key = \"N_HEADER\" }\nenv_vars = [ # don't [see mcp]\n  \"N_TOKEN\", \"N_HOST\", \"N_WORD_KEY\"]\n[model_providers.p]\nenv_key = \"N_PROVIDER\"\n", "\"N", "\""+name), folder, ".codex", "config.toml")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", own)
	t.Setenv("CODEX_HOME", own)
	t.Setenv("BY_FOLDER_HOST", "build-host-a")
	t.Setenv("BY_FOLDER_WORD_KEY", "checkout")
	first, later := []string{"Zq7made1Up9", "Made7UpOwn", "471147", "Made7UpProject", "Made7UpLocal"}, []string{"Made7UpCloned"}
	for _, more := range []string{"", "_HEADER", "_TOKEN", "_PROVIDER"} {
		t.Setenv("BY_FOLDER"+more, "Made7UpFOLDER"+more)
		t.Setenv("BY_CLONED"+more, "Made7UpCLONED"+more)
		first, later = append(first, "Made7UpFOLDER"+more), append(later, "Made7UpCLONED"+more)
	}
	hidden := func(values []string) {
		t.Helper()
		for _, value := range values {
			if got := util.Hide("it is " + value + " now"); got != "it is <redacted> now" {
				t.Errorf("%s: %q", value, got)
			}
		}
	}
	sp := M{"env": M{}, "cells": []any{M{"id": "a", "harness": "claude-code"}}, "reporter": M{}, "task": M{"fixture_dir": project}}
	spec.NoteSecrets(sp)
	hidden(first)
	plain := "lmstudio serve: 100000 rows, 3600000 ms, claude-opus-4-5, 1200000, True, on build-host-a, checkout"
	if got := util.Hide(plain); got != plain {
		t.Error(got)
	}
	auth, err := plugin.NewAuth("inherit", M{})
	if err != nil {
		t.Fatal(err)
	}
	WorkerView(sp, &builtin.ClaudeCode{}, auth, &plugin.Ctx{Env: map[string]string{}, Workspace: cloned, Cell: M{"config": "user"}, Spec: sp}) // setup brought this project
	hidden(later)
}

func TestASettingsFileWithHalfAnEmojiOrAnotherEncodingIsRead(t *testing.T) {
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".claude", "settings.json"), []byte("{\"env\": {\"HELLO_KEY\": \"hello there \\ud83d\\u0000\", \"NOTE\": \"caf\xe9\", \"E_TOKEN\": \"Made7UpEmoji\"}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.NoteSecrets(M{"env": M{}, "cells": []any{}, "reporter": M{}, "task": M{"fixture_dir": project}})
	if got := util.Hide("it is Made7UpEmoji now"); got != "it is <redacted> now" {
		t.Error(got)
	}
}

func TestAPipeInPlaceOfASettingsFileDoesNotHoldAjx(t *testing.T) {
	project := t.TempDir()
	for _, name := range []string{".claude", ".codex"} {
		if err := os.Mkdir(filepath.Join(project, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".claude/settings.json", ".codex/config.toml"} {
		if err := syscall.Mkfifo(filepath.Join(project, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan bool)
	go func() {
		spec.NoteSecrets(M{"env": M{}, "cells": []any{}, "reporter": M{}, "task": M{"fixture_dir": project}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("it waits for the pipe")
	}
}
