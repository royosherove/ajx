package spec

import (
	"os"
	"path/filepath"
	"testing"
)

// test_other_shell.py has the same ones.
func TestMentionsInAnyLanguage(t *testing.T) {
	for file, c := range map[string]struct {
		text string
		want int
	}{
		"Makefile":      {"SHOP_NAME ?= own\n", 1},
		"compose.yml":   {"environment:\n  - SHOP_NAME\n", 1},
		"m.py":          {`os.environ.setdefault("SHOP_NAME", "own")`, 1},
		"s.py":          {"class S(BaseSettings):\n    shop_name: str", 1},
		"p.py":          {`env_prefix="SHOP_"`, 1},
		"d.js":          {"const { SHOP_NAME = 'own' } = process.env", 1},
		".env.example":  {"\ufeffSHOP_NAME=own\r\n", 1},
		"justfile":      {`env_var("SHOP_NAME")`, 1},
		"a.py":          {"SHOP_NAMES = MY_SHOP_NAME", 0},
		"vendor/x/a.go": {"SHOP_NAME", 0},
		"yarn.lock":     {"SHOP_NAME", 0},
	} {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, file), []byte(c.text), 0o644)
		if got := Mentions(t.TempDir(), []string{dir, ""}, []string{"SHOP_NAME", "OTHER"}); len(got) != c.want {
			t.Errorf("%s: %v", file, got)
		}
	}
}
