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

// Every spelling that gives docker compose a name is found. But ajx tells no word of a script before docker knows it: it can be a password.
func TestAnotherProgramsPasswordIsNoComposeProject(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/compose_name.json")
	var cases struct {
		Shop []string `json:"names_shop"`
	}
	if err != nil || json.Unmarshal(data, &cases) != nil || len(cases.Shop) == 0 {
		t.Fatal(err)
	}
	for _, text := range cases.Shop {
		if got := literalNames(text, "x"); len(got) != 1 || got[0][0] != "shop" {
			t.Errorf("%s: %q", text, got)
		}
	}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "backup.sh"), []byte("docker run --network compose -d mongo mongosh -u root -p tiger\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "down.sh"), []byte("docker compose -p shop down -v\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := M{"path": filepath.Join(t.TempDir(), "trial.toml"), "task": M{}, "teardown": []any{M{"run": "sh backup.sh"}}}
	if said := CleanupDeletes(sp, workspace); !strings.Contains(said, "a compose project that is named in backup.sh, down.sh, the") || strings.Contains(said, "tiger") {
		t.Errorf("%q", said)
	}
}
