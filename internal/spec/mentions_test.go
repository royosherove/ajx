package spec

import (
	"os"
	"path/filepath"
	"strings"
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

func TestMentionsInALinkedFolder(t *testing.T) {
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	for _, name := range []string{"p", "t", "shared", "shut"} {
		_ = os.Mkdir(at(name), 0o755)
	}
	looked := func(why string, want int) {
		t.Helper()
		if got := Mentions(at("t"), []string{at("p")}, []string{"SHOP_NAME", "OTHER"}); len(got) != want {
			t.Errorf("%s: %v", why, got)
		}
	}
	_ = os.Symlink(at("p"), at("p/round"))
	_ = os.Symlink("../shared", at("p/conf"))
	_ = os.Symlink("../none", at("p/nowhere"))
	looked("a circle, and nothing", 0)
	_ = os.WriteFile(at("shared/big.py"), []byte(strings.Repeat("#", bigFile)+"\nSHOP_NAME"), 0o644)
	looked("a linked folder", 1)
	_ = os.WriteFile(at("shared/big.py"), []byte("\x00SHOP_NAME"), 0o644)
	looked("no text", 0)
	if os.Getuid() != 0 { // absent is never guessed
		_ = os.Symlink(at("shut"), at("p/shut"))
		_ = os.Chmod(at("shut"), 0)
		defer os.Chmod(at("shut"), 0o700)
		looked("a closed folder", 2)
	}
}
