package spec

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A [[teardown]] never works on the person's own things because the [[setup]] that takes them out of the workspace had not run.
func TestACleanupDoesFirstWhatASetupHadNotDone(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json") // the Python CLI has the same cases
	var shared struct {
		Cases []struct {
			Name             string
			Files, Workspace map[string]string
			Links            map[string]string
			Setup, Done      []string
			After            map[string]*string
			Said             string
			Lines            int
		}
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			project, workspace := root+"/proj", root+"/ws"
			if err := os.Mkdir(project, 0o755); err != nil {
				t.Fatal(err)
			}
			server := exec.Command("sleep", "60")
			server.Dir = project
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
			fill := strings.NewReplacer("@PID@", strconv.Itoa(server.Process.Pid), "@P@", project, "@W@", workspace).Replace
			for _, put := range []struct {
				dir   string
				files map[string]string
			}{{project, c.Files}, {workspace, c.Files}, {workspace, c.Workspace}} {
				for name, text := range put.files {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(put.dir, name)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(put.dir, name), []byte(fill(text)), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			for name, to := range c.Links {
				if err := errors.Join(os.Symlink(to, filepath.Join(project, name)), os.Symlink(to, filepath.Join(workspace, name))); err != nil {
					t.Fatal(err)
				}
			}
			setup := []any{}
			for _, run := range c.Setup {
				setup = append(setup, M{"run": run})
			}
			said, stays := BeforeTeardown(M{"task": M{"fixture_dir": project}, "setup": setup}, workspace, "t0k", c.Done)
			if all := strings.Join(said, "\n"); len(said) > max(1, c.Lines) || stays != "" || (all == "") != (c.Said == "") || !strings.Contains(all, c.Said) {
				t.Errorf("said %q", said)
			}
			for name, want := range c.After {
				got, err := os.ReadFile(filepath.Join(workspace, name))
				if (err == nil) != (want != nil) || want != nil && string(got) != fill(*want) {
					t.Errorf("%s: %q %v", name, got, err)
				}
			}
			for name, text := range c.Files { // the person's own stay as they are
				if got, _ := os.ReadFile(filepath.Join(project, name)); string(got) != fill(text) {
					t.Errorf("the project's %s: %q", name, got)
				}
			}
		})
	}
}
