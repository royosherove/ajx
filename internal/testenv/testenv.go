// Package testenv gives a test binary its own environment, so a test's result
// does not depend on the shell that started it.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// drop lists what a developer's shell commonly carries and the product reads:
// cloud and agent sign-in, model choice, and shell start-up redirection.
var drop = []string{"AWS_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "GEMINI_", "GOOGLE_", "KIRO_", "XDG_"}
var dropNames = []string{"BASH_ENV", "ENV", "ZDOTDIR", "AJX_TRIAL_DIR"} // the last is set by the product for its own hooks

// marks are the agent folders the discovery guard looks for above a workspace.
var marks = []string{".claude", ".codex", ".kiro", ".agents"}

// Main runs the package's tests inside Apply's environment.
// shortcut: a test binary that is killed, panics or times out leaves its
// ajx-test-* folder behind; clean up in a signal handler if that piles up.
func Main(m *testing.M) {
	restore, err := Apply()
	if err != nil {
		fmt.Fprintln(os.Stderr, "testenv:", err)
		os.Exit(1)
	}
	code := m.Run()
	restore()
	os.Exit(code)
}

// Apply removes the caller's cloud and agent variables and points HOME and
// TMPDIR at fresh folders that no agent settings sit above. The returned
// function removes the folders and puts the environment back.
func Apply() (func(), error) {
	saved := os.Environ()
	root := ""
	for _, candidate := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if neutral(candidate) {
			root = candidate
			break
		}
	}
	if root == "" {
		return nil, fmt.Errorf("no temporary folder without agent settings above it; set TMPDIR to one")
	}
	base, err := os.MkdirTemp(root, "ajx-test-")
	if err != nil {
		return nil, err
	}
	restore := func() {
		_ = os.RemoveAll(base)
		os.Clearenv()
		for _, kv := range saved {
			if k, v, ok := strings.Cut(kv, "="); ok {
				_ = os.Setenv(k, v)
			}
		}
	}
	for _, kv := range saved {
		if name, _, _ := strings.Cut(kv, "="); dropped(name) {
			_ = os.Unsetenv(name)
		}
	}
	for name, dir := range map[string]string{"HOME": "home", "TMPDIR": "tmp"} {
		path := filepath.Join(base, dir)
		if err := os.Mkdir(path, 0o700); err != nil {
			restore()
			return nil, err
		}
		_ = os.Setenv(name, path)
	}
	return restore, nil
}

func dropped(name string) bool {
	for _, exact := range dropNames {
		if name == exact {
			return true
		}
	}
	for _, prefix := range drop {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// neutral reports whether dir exists and neither it nor a folder above it,
// after links are resolved, holds an agent folder.
func neutral(dir string) bool {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for {
		for _, mark := range marks {
			if _, err := os.Lstat(filepath.Join(real, mark)); err == nil {
				return false
			}
		}
		parent := filepath.Dir(real)
		if parent == real {
			return true
		}
		real = parent
	}
}
