package spec

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type leftCase struct {
	Name                      string
	Older, Head, Files, Links map[string]string
	Setup, Asks, Teardown     []string
	Workspace                 map[string]*string
	Own, Git                  bool
	Env                       map[string]any
	Says, Network, Location   string
}

// What asks before a [[teardown]] though every [[setup]] ended well, and which commands never ask. The Python CLI has the same cases.
func TestWhatIsNotAsTheSetupsLeftIt(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct{ Cases, Own []leftCase }
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Cases) == 0 || len(shared.Own) == 0 {
		t.Fatal(err)
	}
	must := func(t *testing.T, err error) {
		if t.Helper(); err != nil {
			t.Fatal(err)
		}
	}
	put := func(t *testing.T, folder string, files map[string]string) {
		for name, text := range files {
			path := filepath.Join(folder, name)
			must(t, errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)))
		}
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			project, workspace := root+"/proj", root+"/ws"
			must(t, errors.Join(os.Mkdir(project, 0o755), os.Mkdir(workspace, 0o755)))
			for _, commit := range []map[string]string{c.Older, c.Head} {
				if put(t, project, commit); commit == nil {
					continue
				}
				for name, text := range commit {
					if text == "@GONE@" { // it is out of git from here on
						must(t, os.Remove(filepath.Join(project, name)))
					}
				}
				if out, err := exec.Command("sh", "-c", `cd "$0" && git init -q && git add -A && git -c user.name=a -c user.email=a commit -qm a`, project).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			put(t, project, c.Files)
			put(t, workspace, c.Files)
			for name, to := range c.Links {
				must(t, errors.Join(os.Symlink(to, filepath.Join(project, name)), os.Symlink(to, filepath.Join(workspace, name))))
			}
			left := NewLeft(workspace, project, "t0k", "salt")
			for _, run := range c.Setup {
				cmd := exec.Command("/bin/sh", "-c", run)
				cmd.Dir, cmd.Env = workspace, []string{"PATH=/usr/bin:/bin", "AJX_RUN_TOKEN=t0k"}
				_ = cmd.Run()
				left = left.After()
			}
			record := M{}
			text, err := json.Marshal(left.Record())
			must(t, errors.Join(err, json.Unmarshal(text, &record)))
			if told := Changed(record, workspace, project, "t0k", "salt"); len(told) > 0 {
				t.Errorf("as the setups left it: %q", told)
			}
			for name, text := range c.Workspace {
				if text == nil {
					must(t, os.Remove(filepath.Join(workspace, name)))
				} else {
					put(t, workspace, map[string]string{name: *text})
				}
			}
			told := Changed(record, workspace, project, "t0k", "salt")
			if !slices.Equal(told, c.Asks) {
				t.Errorf("%q", told)
			}
			for _, one := range told { // of a value nothing is shown
				if strings.Contains(one, "://") || strings.Contains(string(text), "postgres") {
					t.Error(one)
				}
			}
		})
	}
	for _, c := range shared.Own {
		workspace, teardown := t.TempDir(), []any{}
		put(t, workspace, c.Files)
		for _, run := range c.Teardown {
			teardown = append(teardown, M{"run": run, "location": c.Location})
		}
		sp := M{"teardown": teardown}
		if c.Network != "" {
			sp["trial"], sp["environments"] = M{"environment": "box"}, M{"box": M{"backend": "container", "network": c.Network}}
		}
		if got := OnlyItsOwn(sp, M{"harness": "claude-code"}, workspace); got != c.Own {
			t.Errorf("%q %v: %v", c.Teardown, c.Files, got)
		}
	}
}

func TestATeardownThatRunsWithTheProjectsOwnSettings(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct{ Beside []leftCase }
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Beside) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Beside {
		project := t.TempDir()
		for name, text := range c.Files {
			path := filepath.Join(project, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		if c.Git {
			if err := exec.Command("git", "init", "-q", project).Run(); err != nil {
				t.Fatal(err)
			}
		}
		commands := func(runs []string) (out []any) {
			for _, run := range runs {
				out = append(out, M{"run": run})
			}
			return out
		}
		if len(c.Teardown) == 0 {
			c.Teardown = []string{"make reset"}
		}
		sp := M{"task": M{"fixture_dir": project}, "env": M(c.Env), "setup": commands(c.Setup), "teardown": commands(c.Teardown)}
		said := ownSettings(sp, []PlanItem{{Cell: M{"harness": "claude-code"}, Rep: 1}})
		if (len(said) == 1) != (c.Says != "") || len(said) == 1 && (!strings.HasPrefix(said[0], c.Says) || strings.Contains(said[0], "shop")) {
			t.Errorf("%s: %q", c.Name, said)
		}
	}
}

func TestTheSameAfterTheSetups(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct{ After []leftCase }
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.After) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.After {
		project, workspace, setup := t.TempDir(), t.TempDir(), []any{}
		for name, text := range c.Files {
			for _, folder := range []string{project, workspace} {
				path := filepath.Join(folder, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
		}
		left := NewLeft(workspace, project, "t0k", "salt")
		for _, run := range c.Setup {
			cmd := exec.Command("/bin/sh", "-c", run)
			cmd.Dir, cmd.Env = workspace, []string{"PATH=/usr/bin:/bin", "AJX_RUN_TOKEN=t0k"}
			_ = cmd.Run()
			left = left.After()
			setup = append(setup, M{"run": run})
		}
		sp := M{"task": M{"fixture_dir": project}, "setup": setup, "teardown": []any{M{"run": "make reset"}}}
		if said, _ := OwnSettingsLeft(sp, M{"harness": "claude-code"}, left, workspace, project); !strings.HasPrefix(said, c.Says) || (said == "") != (c.Says == "") {
			t.Errorf("%s: %q", c.Name, said)
		}
	}
}

func TestTheCalmLineWhereNoFileIsNamed(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct {
		Notes []struct {
			leftCase
			Before, After string
		}
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Notes) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Notes {
		project, workspace, setup, teardown := t.TempDir(), t.TempDir(), []any{}, []any{}
		for name, text := range c.Files {
			for _, folder := range []string{project, workspace} {
				path := filepath.Join(folder, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, run := range c.Setup {
			setup = append(setup, M{"run": run})
		}
		if len(c.Teardown) == 0 {
			c.Teardown = []string{"make reset"}
		}
		for _, run := range c.Teardown {
			teardown = append(teardown, M{"run": run})
		}
		cell := M{"id": "a", "harness": "claude-code"}
		sp := M{"path": filepath.Join(t.TempDir(), "trial.toml"), "task": M{"fixture_dir": project}, "env": M(c.Env), "setup": setup, "teardown": teardown}
		if said := strings.Join(OwnNotes(sp, []PlanItem{{Cell: cell, Rep: 1}}), ""); said != c.Before {
			t.Errorf("%s, before: %q", c.Name, said)
		}
		left := NewLeft(workspace, project, "t0k", "salt")
		for _, run := range c.Setup {
			cmd := exec.Command("/bin/sh", "-c", run)
			cmd.Dir, cmd.Env = workspace, []string{"PATH=/usr/bin:/bin", "AJX_RUN_TOKEN=t0k"}
			_ = cmd.Run()
			left = left.After()
		}
		if _, note := OwnSettingsLeft(sp, cell, left, workspace, project); note != c.After {
			t.Errorf("%s, after: %q", c.Name, note)
		}
		for range 2 { // again when the text of a command changes
			if !FirstTold(sp) || FirstTold(sp) {
				t.Errorf("%s: not told once", c.Name)
			}
			teardown[0] = M{"run": "make other"}
		}
	}
}

func TestARecordThatIsNotWhole(t *testing.T) {
	for text, whole := range map[string]bool{`{"files": {".env": [false, {"id": "a"}]}, "names": []}`: true, `{}`: false, `{"x": 1}`: false, `{"files": [], "names": []}`: false,
		`{"files": {}}`: false, `{"files": {".env": []}, "names": []}`: false, `{"files": {".env": [false, {}]}, "names": []}`: false} {
		var left M
		if err := json.Unmarshal([]byte(text), &left); err != nil || HasNotes(left) != whole {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestAWorkspaceThatMayStay(t *testing.T) {
	dir := t.TempDir()
	if StaysAsItIs(dir) || exec.Command("sh", "-c", Stays+` "$0"`, dir).Run() != nil || !StaysAsItIs(dir) {
		t.Error("the printed line did not do it")
	}
	if AsksAgain(dir); StaysAsItIs(dir) {
		t.Error("it stayed when more was run in it")
	}
}

// A file of one line, as builds and exports write them, takes no time that a person sees.
func TestALookAtOneLongLineIsShort(t *testing.T) {
	dir, line := t.TempDir(), strings.Repeat(`{"id":1,"url":"https://shop.example/a","name":'x`, 21000)
	for _, name := range []string{"a.json", "b.js", ".env"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("A="+line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	left := NewLeft(dir, "", "t0k", "salt")
	_ = os.WriteFile(filepath.Join(dir, "b.js"), []byte(line), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("t0k"+line), 0o644)
	left = left.After()
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("B="+line), 0o644)
	if told := Changed(left.Record(), dir, "", "t0k", "salt"); len(told) != 1 || time.Since(at) > 5*time.Second {
		t.Errorf("%q in %s", told, time.Since(at))
	}
}
