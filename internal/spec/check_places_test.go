package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The cases are shared with the Python suite (test_check_location.py).
func TestChecksThatRunHereWhileSetupRunsInTheContainerAreNamedInOneLine(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/check_places.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Environment string
			Setup             [][2]string
			Verify            [][3]string
			Told              []string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			dir, text := t.TempDir(), ""
			place := func(location string) string {
				if location == "" {
					return "\n"
				}
				return fmt.Sprintf("\nlocation = %q\n", location)
			}
			for _, s := range c.Setup {
				text += fmt.Sprintf("[[setup]]\nrun = %q", s[0]) + place(s[1])
			}
			for _, v := range c.Verify {
				text += fmt.Sprintf("[[verify]]\nname = %q\nrun = %q", v[0], v[1]) + place(v[2])
			}
			text = "[trial]\nid = \"t\"\nproduct = \"p\"\nrepetitions = 2\n[task]\nprompt_file = \"p.md\"\n" + text +
				"[environments.here]\nbackend = \"local\"\n[environments.box]\nbackend = \"container\"\nimage = \"sha256:" + strings.Repeat("a", 64) + "\"\n" +
				"[auth.k]\ntype = \"env\"\nisolates_config = true\n[[cells]]\nid = \"a\"\nharness = \"claude-code\"\nauth = \"k\"\nenvironment = \"" + c.Environment + "\"\n"
			for name, content := range map[string]string{"p.md": "Do it.\n", "trial.toml": text} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sp, err := Load(filepath.Join(dir, "trial.toml"), LoadOpts{})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := RunPlan(sp, nil)
			if err != nil {
				t.Fatal(err)
			}
			said := CheckPlaceNotes(sp, plan)
			if len(c.Told) == 0 && said == nil {
				return
			}
			want := "run these checks: '" + strings.Join(c.Told, "', '") + "'. But [[setup]] prepares the project in the container (a),"
			if len(c.Told) == 0 || len(said) != 1 || !strings.Contains(said[0], want) || !strings.Contains(said[0], `location = "environment"`) {
				t.Fatalf("said %q, want %q", said, c.Told)
			}
		})
	}
}
