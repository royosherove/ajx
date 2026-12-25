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
	if out, code := run(base, "-c", "user.email=a@example.com", "-c", "maintenance.auto=false", "commit", "-qm", "x"); code != 0 {
		t.Fatal(out)
	}
	for _, s := range [][2]string{{"filter.f.clean", program}, {"filter.f.required", "true"}, {"filter..clean", program}, {"gpg.program", program}, {"diff.d.textconv", program},
		{"diff.external", program}, {"diff.external.command", program}, {"core.fsmonitor", program}} {
		run(base, "config", s[0], s[1])
	}
	_ = os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("*.nb filter=f diff=d\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "a.nb"), []byte("two\n"), 0o644)
	env, err := NewGitRules(context.Background(), base, dir, "").Env("git status; git diff", base)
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
}

// Git LFS of the starting files stays on while the worker changed no setting.
// No other filter does: a command's text does not show what it would run.
func TestGitRulesKeepOnlyLFSOfTheStartingFiles(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	env := map[string]string{"PATH": os.Getenv("PATH"), "HOME": t.TempDir()}
	for name, c := range map[string]struct {
		clean, later string
		off          bool
	}{
		"as installed":       {"git-lfs clean -- %f", "", false},
		"changed since":      {"git-lfs clean -- %f", "lfs.extension.x.clean", true},
		"a tool of the repo": {`"$(git rev-parse --show-toplevel)"/clean.sh`, "", true},
	} {
		dirs := []string{t.TempDir(), t.TempDir()}
		for i, dir := range dirs {
			for _, args := range [][]string{{"init", "-q"}, {"config", "filter.lfs.clean", c.clean}, {"config", "x.y", "same"}, {"config", c.later, "prog"}} {
				if args[1] == "" || args[1] == c.later && i == 0 {
					continue
				}
				if out, err := exec.Command(git, append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("%v: %v %s", args, err, out)
				}
			}
		}
		if rules := NewGitRules(context.Background(), env, dirs[1], dirs[0]); (len(rules.Off) > 0) != c.off || rules.Unknown != "" {
			t.Errorf("%s: off %v, unknown %q", name, rules.Off, rules.Unknown)
		}
	}
}

func TestGitConfigAloneSeesTheSettings(t *testing.T) {
	for command, want := range map[string]bool{
		`test "$(git config core.hooksPath)" = .husky`:                                        true,
		"git config filter.lfs.clean | grep git-lfs":                                          true,
		"git config user.name me && sh sc.sh":                                                 false,
		`git config --get user.name; git -C "$(echo .)" status`:                               false,
		`git config -l >/dev/null; git "status"`:                                              false,
		"git config filter.nb.clean 2>&1 | grep -q nbstripout":                                true,
		"git config --get filter.nb.clean | cut -d\" \" -f1 | grep -q nbstripout":             true,
		"if [ \"$(git config filter.nb.clean)\" = nbstripout ]; then exit 0; else exit 1; fi": true,
		"v=$(git config filter.nb.clean); test \"$v\" = nbstripout":                           true,
		"git config -l >/dev/null && >out.log git status":                                     false,
		"git config --get user.name\n> /dev/null git diff":                                    false,
		"git config -l; if sh sc.sh; then true; fi":                                           false,
		"X=1 sh sc.sh; git config -l":                                                         false,
		"git status":                                                                          false,
	} {
		if got := readsSettingsOnly(command); got != want {
			t.Errorf("%s: %v", command, got)
		}
	}
}
