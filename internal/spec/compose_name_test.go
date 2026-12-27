package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ajx gives a compose project a name of its own. Only a script or a command can use the fixed one all the same.
func TestAComposeProjectWithANameAsksOnlyWhenAScriptHasIt(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/compose_name.json") // the Python CLI has the same cases
	var cases struct {
		Uses map[string]bool `json:"uses_fixed_name"`
	}
	if err != nil || json.Unmarshal(data, &cases) != nil || len(cases.Uses) == 0 {
		t.Fatal(err)
	}
	for place, want := range cases.Uses {
		if got := usesFixedName.MatchString(place); got != want {
			t.Errorf("%s: asks %v", place, got)
		}
	}
}

// Only what follows docker compose's own -p is a project. ajx tells no word of a script before docker knows it: it can be a password.
func TestAnotherProgramsPasswordIsNoComposeProject(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/compose_name.json")
	var cases struct {
		Given map[string][]string `json:"names_given"`
	}
	if err != nil || json.Unmarshal(data, &cases) != nil || len(cases.Given) == 0 {
		t.Fatal(err)
	}
	for text, want := range cases.Given {
		got := []string{}
		for _, name := range literalNames(text, "x") {
			got = append(got, name[0])
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: %q", text, got)
		}
	}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "backup.sh"), []byte("docker run --network compose -d mongo mongosh -u root -p tiger\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := M{"path": filepath.Join(t.TempDir(), "trial.toml"), "task": M{}, "teardown": []any{M{"run": "sh backup.sh"}}}
	if said := CleanupDeletes(sp, workspace); !strings.Contains(said, "the compose project that backup.sh names") || strings.Contains(said, "tiger") {
		t.Errorf("%q", said)
	}
}
