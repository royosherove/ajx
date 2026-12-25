package spec

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_real_things.py).
func TestWhatLeadsToRealThingsIsToldInOneWarning(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/real_things.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Prompt, Location string
			Files, Env             map[string]string
			Set, Cell, Adapters    M
			Setup, Verify, Says    []string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			fill := strings.NewReplacer("@P@", root+"/proj", "{at}", "@").Replace
			for name := range util.Environ() {
				for _, v := range realThings().Variables {
					if v.Name.MatchString(name) {
						t.Setenv(name, "")
					}
				}
			}
			for name, value := range c.Env {
				t.Setenv(name, fill(value))
			}
			if err := os.Mkdir(filepath.Join(root, "proj"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range c.Files {
				path := filepath.Join(root, "proj", name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(fill(text)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			commands := func(runs []string, location string) []any {
				out := []any{}
				for _, run := range runs {
					out = append(out, M{"type": "shell", "run": run, "location": location})
				}
				return out
			}
			cell := M{"id": "a", "harness": "sh1"}
			maps.Copy(cell, c.Cell)
			adapters := M{"sh1": M{"execute": []any{"sh"}}}
			maps.Copy(adapters, c.Adapters)
			sp := M{"path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj", "prompt_text": c.Prompt}, "env": util.MapOr(c.Set),
				"setup": commands(c.Setup, "environment"), "preflight": []any{}, "verify": commands(c.Verify, util.OrStr(c.Location, "host")), "teardown": []any{},
				"adapters": adapters, "environments": M{"box": M{"backend": "container"}},
				"trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
			said := RealThings(sp, []PlanItem{{Cell: cell, Rep: 1}, {Cell: cell, Rep: 2}})
			if len(said) != min(len(c.Says), 1) {
				t.Fatalf("said %q", said)
			}
			for _, words := range c.Says {
				if !strings.Contains(said[0], words) {
					t.Errorf("no %q in %q", words, said[0])
				}
			}
			for _, piece := range []string{"hunter", "corp-prod", "10.0.4.7", "shop"} {
				if len(said) > 0 && strings.Contains(said[0], piece) {
					t.Errorf("a piece of a value is shown: %q", said[0])
				}
			}
			for _, value := range c.Env {
				if len(said) > 0 && len(value) > 4 && strings.Contains(said[0], value) {
					t.Errorf("a value is shown: %q", said[0])
				}
			}
		})
	}
}
