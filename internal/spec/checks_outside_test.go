package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_checks_outside.py).
func TestAChecksWayOutOfTheComparedFoldersIsNamed(t *testing.T) {
	var shared struct {
		Cases []struct {
			Run, Script, Fixture string
			Env                  map[string]any
			WorkspaceRoot        string `json:"workspace_root"`
			Outside              bool
		}
	}
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/checks_outside.json")
	if err == nil {
		err = json.Unmarshal(data, &shared)
	}
	if err != nil || len(shared.Cases) == 0 {
		t.Fatal(err)
	}
	top := t // its folder has no character of the case in its name
	for _, c := range shared.Cases {
		t.Run(c.Run, func(t *testing.T) {
			root := Resolve(top.TempDir())
			t.Setenv("HOME", filepath.Join(root, "ws é's"))
			here := func(text string) string { return strings.ReplaceAll(text, "ROOT", root) }
			trial := filepath.Join(root, "shop", "ajx")
			for path, text := range map[string]string{"shop/scripts/check.sh": "true\n", "shop/Makefile": "check:\n", "shop/starter/a.txt": "a\n", "ws é's/checks/check.sh": "true\n",
				"ws/a.txt": "a\n", "shop/ajx/starter/a.txt": "a\n", "shop/ajx/expected.csv": "a\n", "shop/ajx/check.sh": here(c.Script), "shop/ajx/checks/deep.sh": here(c.Script),
				"shop/ajx/out/runs/a-r1/state.json": "{}"} {
				os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755)
				if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("../scripts/check.sh", filepath.Join(trial, "link.sh")); err != nil {
				t.Fatal(err)
			}
			env := M{}
			for name, value := range c.Env {
				env[name] = here(util.S(value))
			}
			got := CheckInputs(M{"path": filepath.Join(trial, "trial.toml"), "env": env, "cells": []any{},
				"task":   M{"fixture_dir": util.OrStr(here(c.Fixture), filepath.Join(trial, "starter"))},
				"trial":  M{"output_dir": filepath.Join(trial, "out"), "workspace_root": util.OrStr(here(c.WorkspaceRoot), filepath.Join(root, "ws"))},
				"verify": []any{M{"name": "plain", "type": "shell", "run": "true"}, M{"name": "right", "type": "shell", "run": here(c.Run)}}})
			lines := strings.Join(got.UnsureLines(), "\n")
			if told := strings.Contains(lines, "Not compared: files outside the trial folder that a check can read (checks: right)."); told != c.Outside || !told && len(got.Outside) > 0 {
				t.Errorf("told %v, want %v\n%s", told, c.Outside, lines)
			}
		})
	}
}
