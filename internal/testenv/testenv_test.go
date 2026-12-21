package testenv

import (
	"os"
	"path/filepath"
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
