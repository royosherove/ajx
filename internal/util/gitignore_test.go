package util

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Python: test_report_folder_secrets.py.
func TestAnAttemptThatIsMovedAsideIsAsOpenAsTheOthers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	output := filepath.Join(root, "ajx-reports", "p", "t")
	if _, err := OwnOutput(output); err != nil {
		t.Fatal(err)
	}
	for rules, taken := range map[string]bool{"": true, "/runs/\n": false} {
		if err := os.WriteFile(filepath.Join(output, ".gitignore"), []byte(strings.TrimSuffix(IgnoreAll, "*\n")+rules), 0o644); err != nil {
			t.Fatal(err)
		}
		aside := filepath.Join(output, "replaced", "c-r1-"+strings.Trim(rules, "/\n"))
		if _, err := (OwnFolder{Ours: true, Top: output, Siblings: true}).Make(aside); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(aside, "state.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		status, err := exec.Command("git", "-C", root, "status", "--porcelain", "-uall").Output()
		if err != nil || strings.Contains(string(status), "replaced/"+filepath.Base(aside)+"/state.json") != taken {
			t.Errorf("%q: %v\n%s", rules, err, status)
		}
	}
}
