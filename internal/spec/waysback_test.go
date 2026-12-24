package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// The cases are shared with the Python suite (test_waysback.py).
func TestStartingFilesThatLeadBackAreNamed(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/waysback.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name   string
			Files  map[string]string
			Setup  []string
			Newer  []string
			Verify []string
			Env    map[string]string
			Active bool
			Expect []struct {
				File         string
				Stops, Cured bool
				Words        []string
			}
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			fill := strings.NewReplacer("@P@", root+"/proj", "@OLD@", root+"/old", "@FAR@", root+"/far").Replace
			write := func(path, text string) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(fill(text)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range c.Files {
				write(filepath.Join(root, "proj", name), text)
				write(filepath.Join(root, "ws", name), text)
			}
			past := time.Now().Add(-time.Hour)
			for name := range c.Files {
				at := past
				if util.Contains(c.Newer, name) {
					at = past.Add(time.Minute)
				}
				for _, tree := range []string{"proj", "ws"} {
					if err := os.Chtimes(filepath.Join(root, tree, name), at, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, dir := range []string{"old", "far", "proj/lib", "proj/src"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("VIRTUAL_ENV", "")
			t.Setenv("CONDA_PREFIX", "")
			if c.Active {
				write(filepath.Join(root, "far/venv/pyvenv.cfg"), "")
				write(filepath.Join(root, "far/venv/lib/python3.13/site-packages/a.pth"), "@P@/src\n")
				t.Setenv("VIRTUAL_ENV", root+"/far/venv")
			}
			setup := []any{}
			for _, run := range c.Setup {
				setup = append(setup, M{"run": run})
			}
			checks, env := []any{}, M{}
			for _, run := range c.Verify {
				checks = append(checks, M{"run": run})
			}
			for name, value := range c.Env {
				env[name] = fill(value)
			}
			sp := M{"verify": checks, "env": env, "path": root + "/trial/trial.toml", "task": M{"fixture_dir": root + "/proj"}, "setup": setup,
				"trial": M{"output_dir": root + "/trial/ajx-reports", "workspace_root": root + "/all"}}
			found := StartingFiles(sp)
			if len(found) != len(c.Expect) {
				t.Fatalf("found %+v", found)
			}
			back := LeadsBack(sp, filepath.Join(root, "ws"))
			stops := false
			for i, want := range c.Expect {
				if found[i].File != fill(want.File) || found[i].Stops != want.Stops || found[i].Cured != want.Cured {
					t.Errorf("found %+v, want %+v", found[i], want)
				}
				for _, words := range want.Words {
					if !strings.Contains(found[i].Text, fill(words)) {
						t.Errorf("%q is not in %q", fill(words), found[i].Text)
					}
				}
				stops = stops || want.Stops
				if want.Stops && !strings.Contains(back, want.File+" in the workspace") {
					t.Errorf("the workspace's %s is not named: %q", want.File, back)
				}
			}
			if !stops && back != "" {
				t.Errorf("the workspace is refused: %s", back)
			}
		})
	}
}

// Nothing leads back once a [[setup]] command set the build folder up in the workspace, also when that is inside the project.
func TestABuildFolderMadeInTheWorkspaceIsItsOwn(t *testing.T) {
	root := Resolve(t.TempDir())
	ws := root + "/proj/.ws/1"
	if err := os.MkdirAll(ws+"/build", 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"build/CMakeCache.txt": "CMAKE_CACHEFILE_DIR:INTERNAL=" + ws + "/build\nCMAKE_HOME_DIRECTORY:INTERNAL=" + ws + "\n",
		"go.mod": "replace e/lib => " + ws + "/lib\n"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if why := LeadsBack(util.M{"task": util.M{"fixture_dir": root + "/proj"}}, ws); why != "" {
		t.Error(why)
	}
}
