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

	"github.com/royosherove/ajx/internal/util"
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

func TestWhichChecksWait(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct {
		Checks []struct {
			Type, Run, Network, Location string
			Waits                        bool
		}
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Checks) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Checks {
		sp := M{"task": M{}, "trial": M{}}
		if c.Network != "" {
			sp = M{"task": M{}, "trial": M{"environment": "box"}, "environments": M{"box": M{"backend": "container", "network": c.Network}}}
		}
		check := M{"type": util.OrStr(c.Type, "shell"), "run": c.Run, "location": c.Location}
		if CheckReaches(sp, M{"id": "a", "harness": "claude-code"}, "/nowhere", check) != c.Waits {
			t.Errorf("%s %s: waits is not %v", c.Run, c.Location, c.Waits)
		}
	}
}

// What is told of the project's own settings, in the words of both CLIs, and when a stop before the worker holds the cleanup.
func TestWhatIsToldOfTheProjectsOwnSettings(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct {
		Told []struct {
			leftCase
			Warns, Late string
			StillOwn    bool `json:"still_own"`
		}
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Told) == 0 {
		t.Fatal(err)
	}
	for _, c := range shared.Told {
		project, workspace, setup, teardown := t.TempDir(), t.TempDir(), []any{}, []any{}
		for name, text := range c.Files {
			for _, folder := range []string{project, workspace} {
				path := filepath.Join(folder, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if c.Git {
			if err := exec.Command("git", "init", "-q", project).Run(); err != nil {
				t.Fatal(err)
			}
		}
		if len(c.Teardown) == 0 {
			c.Teardown = []string{"make reset"}
		}
		for _, run := range c.Setup {
			setup = append(setup, M{"run": run})
		}
		for _, run := range c.Teardown {
			teardown = append(teardown, M{"run": run})
		}
		cell := M{"id": "a", "harness": "claude-code"}
		sp := M{"path": filepath.Join(t.TempDir(), "trial.toml"), "task": M{"fixture_dir": project}, "env": M(c.Env), "setup": setup, "teardown": teardown}
		plan := []PlanItem{{Cell: cell, Rep: 1}}
		if said := strings.Join(ownSettings(sp, plan), ""); said != c.Warns {
			t.Errorf("%s: %q", c.Name, said)
		}
		left := NewLeft(workspace, project, "t0k", "salt")
		for _, run := range c.Setup {
			cmd := exec.Command("/bin/sh", "-c", run)
			cmd.Dir, cmd.Env = workspace, []string{"PATH=/usr/bin:/bin", "AJX_RUN_TOKEN=t0k"}
			_ = cmd.Run()
			left = left.After()
		}
		if said := OwnSettingsLeft(sp, cell, left, workspace, project); said != c.Late {
			t.Errorf("%s, late: %q", c.Name, said)
		}
		var record M
		if text, err := json.Marshal(left.Record()); err != nil || json.Unmarshal(text, &record) != nil || StillOwn(M(record["files"].(map[string]any)), workspace, project) != c.StillOwn {
			t.Errorf("%s: still own is not %v", c.Name, c.StillOwn)
		}
	}
}

// The line before the start, in the words of both CLIs.
func TestWhatRunsAsThePersonIsNamed(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/unrun_setup.json")
	var shared struct {
		Starts      []map[string]any
		Harmless    []string
		NotHarmless []string `json:"not_harmless"`
		Secrets     [][2]string
	}
	if err != nil || json.Unmarshal(data, &shared) != nil || len(shared.Starts) == 0 {
		t.Fatal(err)
	}
	for quiet, runs := range map[bool][]string{true: shared.Harmless, false: shared.NotHarmless} {
		for _, run := range runs {
			if harmless(run) != quiet {
				t.Errorf("%s: harmless is not %v", run, quiet)
			}
		}
	}
	for _, c := range shared.Secrets {
		if said := inShort(c[0], 80); said != c[1] {
			t.Errorf("%s: %s", c[1], said)
		}
	}
	for _, c := range shared.Starts {
		sp := M{"task": M{}, "trial": M{}}
		if c["network"] != nil {
			sp = M{"task": M{}, "trial": M{"environment": "box"}, "environments": M{"box": M{"backend": "container", "network": c["network"]}}}
		}
		for _, key := range []string{"setup", "preflight", "verify", "teardown"} {
			cmds := []any{}
			for _, one := range util.List(c[key]) {
				if run, ok := one.(string); ok {
					one = M{"type": "shell", "run": run, "location": map[bool]string{true: "host", false: "environment"}[key == "verify"]}
				} else {
					one = M(one.(map[string]any))
				}
				cmds = append(cmds, one)
			}
			sp[key] = cmds
		}
		if said := strings.Join(OwnNotes(sp, []PlanItem{{Cell: M{"id": "a", "harness": "claude-code"}, Rep: 1}}), ""); said != c["says"] {
			t.Errorf("%s: %q", c["name"], said)
		}
	}
}

// Files that have the name of an agent's key, whatever they do with it, and those that have not or do not count. test_other_shell.py reads the same cases.
func TestKeysInFiles(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/agent_keys.json")
	var cases []struct {
		File, Text string
		Names      bool
	}
	if err != nil || json.Unmarshal(data, &cases) != nil || len(cases) < 20 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		dir := t.TempDir()
		os.MkdirAll(filepath.Dir(filepath.Join(dir, "p", c.File)), 0o755)
		os.WriteFile(filepath.Join(dir, "p", c.File), []byte(c.Text), 0o644)
		sp := M{"path": filepath.Join(dir, "trial.toml"), "task": M{"fixture_dir": filepath.Join(dir, "p")}, "trial": M{"output_dir": filepath.Join(dir, "out"), "workspace_root": filepath.Join(dir, "ws")}}
		if named := KeysInFiles(sp, filepath.Join(dir, "p"), []string{"OPENAI_API_KEY"}); len(named) > 0 != c.Names {
			t.Errorf("%s %q: %v, want %v", c.File, c.Text, named, c.Names)
		}
	}
}
