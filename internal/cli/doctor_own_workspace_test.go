package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// With a Python environment of the starting files active for the person,
// doctor's preflight uses doctor's copy of it, and caches of its own, as the one in a run does.
func TestDoctorsCommandsUseTheCopiedEnvironment(t *testing.T) {
	offline(t)
	path := headlessDoctorFixture(t, `['/bin/sh','-c','echo synthetic-identity']`, "#!/bin/sh\necho synthetic-v1\n", "", "")
	venv := filepath.Join(t.TempDir(), "start", ".venv")
	if err := os.MkdirAll(filepath.Join(venv, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"pyvenv.cfg": "home = /usr/bin\n", "bin/tool": "#!/bin/sh\n: > \"${0%/*}/../changed\"\n"} {
		if err := os.WriteFile(filepath.Join(venv, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rewrite(t, path, func(text string) string {
		return strings.Replace(text, "prompt_file='task-prompt.md'\n", "prompt_file='task-prompt.md'\nfixture_dir='"+filepath.Dir(venv)+"'\n", 1) +
			"[[preflight]]\nname='tool'\nrun='tool && test -e .venv/changed && case \"$GRADLE_USER_HOME\" in */cache/*/gradle_user_home) mkdir \"$GRADLE_USER_HOME\";; *) exit 1;; esac'\n"
	})
	t.Setenv("VIRTUAL_ENV", venv)
	t.Setenv("PATH", filepath.Join(venv, "bin")+":"+os.Getenv("PATH"))
	_, out, diagnostic := run(t, "doctor", path)
	if !strings.Contains(out, "preflight tool: ok") {
		t.Errorf("the preflight did not work in the copy:\n%s%s", out, diagnostic)
	}
	if _, err := os.Stat(filepath.Join(venv, "changed")); err == nil {
		t.Error("doctor's preflight changed the person's environment")
	}
}
