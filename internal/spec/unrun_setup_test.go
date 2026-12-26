package spec

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Which files of the workspace still lead to the person's own things though a [[setup]] changes that.
func TestWhatStillLeadsToThePersonsOwnThings(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json") // the Python CLI has the same cases
	var shared struct {
		Cases []struct {
			Name                   string
			Files, Links           map[string]string
			Older, Head            map[string]string
			Workspace              map[string]*string
			Setup, Live, Old, Done []string
			Step                   *string
			YoursOld               bool `json:"yours_old"`
			Ended                  bool
			Teardown               []string
		}
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			project, workspace := root+"/proj", root+"/ws"
			must := func(err error) {
				if t.Helper(); err != nil {
					t.Fatal(err)
				}
			}
			must(os.Mkdir(project, 0o755))
			server := exec.Command("sleep", "60")
			server.Dir = project
			must(server.Start())
			defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
			fill := strings.NewReplacer("@PID@", strconv.Itoa(server.Process.Pid), "@P@", project, "@W@", workspace).Replace
			put := func(path, text string) {
				must(errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(fill(text)), 0o644)))
			}
			for _, commit := range []map[string]string{c.Older, c.Head} {
				for name, text := range commit {
					put(filepath.Join(project, name), text)
				}
				if commit == nil {
					continue
				}
				out, err := exec.Command("sh", "-c", `cd "$0" && git init -q && git add -A && git -c user.name=a -c user.email=a commit -qm a`, project).CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			for name, text := range c.Files {
				put(filepath.Join(project, name), text)
				put(filepath.Join(workspace, name), text)
			}
			for name, text := range c.Workspace {
				if text == nil {
					must(os.Remove(filepath.Join(workspace, name)))
				} else {
					put(filepath.Join(workspace, name), *text)
				}
			}
			for name, to := range c.Links {
				must(errors.Join(os.Symlink(to, filepath.Join(project, name)), os.Symlink(to, filepath.Join(workspace, name))))
			}
			since := time.Now().Add(-time.Hour)
			for _, name := range c.Old {
				must(os.Chtimes(filepath.Join(workspace, name), since, since.Add(-time.Hour)))
				if c.YoursOld {
					must(os.Chtimes(filepath.Join(project, name), since, since.Add(-2*time.Hour)))
				}
			}
			setup := []any{}
			for _, run := range c.Setup {
				setup = append(setup, M{"run": run})
			}
			teardown := []any{M{"run": "./stop.sh"}}
			for i, run := range c.Teardown {
				teardown = append(teardown[:i], M{"run": run})
			}
			var ended time.Time
			if c.Ended {
				ended = since.Add(time.Minute)
			}
			live := []string{}
			undone := StillLeads(M{"task": M{"fixture_dir": project}, "setup": setup, "teardown": teardown}, M{"harness": "claude-code"}, workspace, since, ended, c.Done)
			for _, one := range undone {
				live = append(live, one.File)
			}
			if slices.Sort(live); !slices.Equal(live, c.Live) {
				t.Fatalf("%q", live)
			}
			if c.Step != nil && StepFor(undone, workspace, "t0k") != fill(*c.Step) {
				t.Errorf("%q", StepFor(undone, workspace, "t0k"))
			}
		})
	}
}
