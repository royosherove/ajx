package testenv

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestApplyLeavesTheCallersShellBehind(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hostileTmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(hostileTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", hostileTmp)
	for _, name := range []string{"AWS_REGION", "AWS_PROFILE", "CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_MODEL", "BASH_ENV", "AJX_TRIAL_DIR"} {
		t.Setenv(name, "synthetic")
	}
	t.Setenv("AJX_T_KEPT", "kept")
	if neutral(hostileTmp) {
		t.Fatal("a temporary folder under a home with agent settings was taken as neutral")
	}

	restore, err := Apply()
	if err != nil {
		t.Fatal(err)
	}
	tmp, newHome := os.TempDir(), os.Getenv("HOME")
	if !neutral(tmp) || !neutral(newHome) {
		t.Fatalf("agent settings sit above the test folders: TMPDIR=%s HOME=%s", tmp, newHome)
	}
	if within(tmp, newHome) || within(newHome, tmp) {
		t.Fatalf("HOME and TMPDIR must not hold each other: TMPDIR=%s HOME=%s", tmp, newHome)
	}
	for _, name := range []string{"AWS_REGION", "AWS_PROFILE", "CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_MODEL", "BASH_ENV", "AJX_TRIAL_DIR"} {
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s survived as %q", name, value)
		}
	}
	if os.Getenv("AJX_T_KEPT") != "kept" || os.Getenv("PATH") == "" {
		t.Error("unrelated variables were removed")
	}

	restore()
	if os.Getenv("TMPDIR") != hostileTmp || os.Getenv("AWS_REGION") != "synthetic" {
		t.Error("the caller's environment was not put back")
	}
	if _, err := os.Stat(filepath.Dir(tmp)); !os.IsNotExist(err) {
		t.Errorf("test folders were left behind: %v", err)
	}
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && (len(rel) < 3 || rel[:3] != "../")
}

func TestGuardRefusesAndReportsAnAgentProgram(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	t.Setenv(guardEnv, t.TempDir()) // a folder without the stand-ins is not taken for a guard
	finish := Guard()
	dir := os.Getenv(guardEnv)
	for _, name := range Programs() {
		path, err := exec.LookPath(name)
		if err != nil || filepath.Dir(path) != dir {
			t.Errorf("%s resolves to %q, not to its stand-in in %s", name, path, dir)
		}
	}
	if Guard()(0) != 0 {
		t.Error("a test binary started by a test must share the guard, not judge it")
	}
	if out, err := exec.Command("aws", "sts", "get-caller-identity").CombinedOutput(); err == nil || !strings.Contains(string(out), "real aws blocked") {
		t.Errorf("aws was not refused: %s %v", out, err)
	}
	if got := AgentCalls(dir); len(got) != 0 {
		t.Errorf("an aws call was counted as an agent launch: %v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "synthetic-agent"), []byte("#!/bin/sh\necho \"$(basename \"$0\") $*\" >> \"$(dirname \"$0\")/calls\"\nexit 97\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("synthetic-agent", "-p", "hello").Run(); err == nil {
		t.Error("the stand-in ran as if it were the program")
	}
	if got := AgentCalls(dir); len(got) != 1 || got[0] != "synthetic-agent -p hello" {
		t.Errorf("recorded calls: %v", got)
	}
	// A test's own fake answers the version question; anything else still ends at the stand-in.
	own := t.TempDir()
	if err := FakeVersions(own); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
	agents := 0
	for _, name := range Programs() {
		if name == "aws" {
			continue
		}
		agents++
		if out, err := exec.Command(name, "--version").Output(); err != nil || !strings.Contains(string(out), "ajx test fake") {
			t.Errorf("%s --version from the test's own fake: %q %v", name, out, err)
		}
		if out, err := exec.Command(name, "-p", "hello").CombinedOutput(); err == nil || !strings.Contains(string(out), "real "+name+" blocked") {
			t.Errorf("%s -p was not refused: %s %v", name, out, err)
		}
	}
	if got := AgentCalls(dir); agents < 6 || len(got) != 1+agents {
		t.Errorf("%d agent programs, recorded calls: %v", agents, got)
	}
	if code := finish(0); code == 0 {
		t.Error("a run that reached an agent's stand-in passed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the stand-ins were left behind: %v", err)
	}
}

// TestMain keeps this suite, too, from starting a real agent program.
func TestMain(m *testing.M) { GuardMain(m) }

// Every test package starts behind the guard, so a test added anywhere cannot
// start a real agent program.
func TestEveryTestPackageStartsBehindTheGuard(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	own := map[string]bool{"internal/testenv": true} // its TestMain is above, unqualified
	tests := map[string]bool{}
	guarded := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "vendor" || name == "skills" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		rel = filepath.ToSlash(rel)
		tests[rel] = true
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, call := range []string{"testenv.Main(", "testenv.GuardMain(", "testenv.Guard("} {
			if strings.Contains(string(data), "func TestMain(m *testing.M)") && strings.Contains(string(data), call) {
				guarded[rel] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) < 20 {
		t.Fatalf("found only %d test packages under %s", len(tests), root)
	}
	for rel := range tests {
		if !guarded[rel] && !own[rel] {
			t.Errorf("%s has tests but no TestMain that calls testenv.GuardMain (or Main, or Guard)", rel)
		}
	}
}
