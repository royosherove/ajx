package util

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The settings a repository can start programs with are switched off, and
// what the person set in the environment stays.
func TestSafeGitEnvStartsNothing(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	run := func(env map[string]string, args ...string) (string, int) {
		cmd := exec.Command(git, args...)
		cmd.Dir, cmd.Env = dir, EnvList(env)
		out, _ := cmd.CombinedOutput()
		return string(out), ExitCode(cmd.ProcessState)
	}
	base := map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": "1",
		"GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "somebody"}
	program := filepath.Join(dir, "program")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho x >> \""+dir+"/started\"\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.nb"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(base, "init", "-q")
	run(base, "add", "a.nb")
	if out, code := run(base, "-c", "user.email=a@example.com", "commit", "-qm", "x"); code != 0 {
		t.Fatal(out)
	}
	for _, s := range [][2]string{{"filter.f.clean", program}, {"filter.f.required", "true"}, {"diff.d.textconv", program},
		{"diff.external", program}, {"diff.external.command", program}, {"core.fsmonitor", program}} {
		run(base, "config", s[0], s[1])
	}
	_ = os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("*.nb filter=f diff=d\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "a.nb"), []byte("two\n"), 0o644)
	env, err := SafeGitEnv(context.Background(), base, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	status, _ := run(env, "status", "--porcelain", "a.nb")
	diff, code := run(env, "diff", "--exit-code")
	name, _ := run(env, "config", "user.name")
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Error("git started a program of the repository")
	}
	if status != " M a.nb\n" || code != 1 || !strings.Contains(diff, "\n+two\n") || name != "somebody\n" {
		t.Errorf("status %q; diff exit %d %q; name %q", status, code, diff, name)
	}
	if same, err := SafeGitEnv(context.Background(), base, dir, true); err != nil || len(same) != len(base) {
		t.Errorf("a repository of the person's own is touched: %v %v", same, err)
	}
}
