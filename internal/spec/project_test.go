package spec

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type projectShared struct {
	Cases []struct {
		Name, Before, Run string
		Files             map[string]string
		Expect            []string
	}
	Notes []struct {
		Record  any
		One     string
		Several *string
	}
	Merged []struct{ Before, After, Both []string }
	File   string
}

// The cases are shared with the Python suite (test_project_files.py).
func sharedProject(t *testing.T) (shared projectShared) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/project_files.json")
	if err == nil {
		err = json.Unmarshal(data, &shared)
	}
	if err != nil || len(shared.Cases) == 0 || len(shared.Notes) == 0 {
		t.Fatal(err)
	}
	return shared
}

func TestWhatChangedInTheProjectIsNamed(t *testing.T) {
	for _, c := range sharedProject(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := Resolve(t.TempDir())
			sh := func(command string) {
				cmd := exec.Command("/bin/sh", "-c", command)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
			}
			for name, text := range c.Files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sh(c.Before)
			sp := M{"path": root + "/p/trial/trial.toml", "task": M{"fixture_dir": root + "/p"},
				"trial": M{"output_dir": root + "/p/trial/ajx-reports", "workspace_root": root + "/p/all"}}
			look, err := LookAtProject(sp, true)
			if err == nil {
				err = look.Save(root + "/look")
			}
			if err != nil {
				t.Fatal(err)
			}
			sh(c.Run)
			before, err := ReadProjectFiles(root + "/look")
			if err != nil {
				t.Fatal(err)
			}
			if look, err = LookAtProject(sp, true); err != nil {
				t.Fatal(err)
			}
			if files, _, unread := look.Since(before); strings.Join(files, "|") != strings.Join(c.Expect, "|") || len(unread) > 0 {
				t.Errorf("said %q, want %q; not read %q", files, c.Expect, unread)
			}
		})
	}
}

func TestTheWordsOfAProjectThatChanged(t *testing.T) {
	for _, c := range sharedProject(t).Notes {
		if got := ProjectNote(c.Record, false); got != c.One {
			t.Errorf("%q, want %q", got, c.One)
		}
		if c.Several != nil {
			if got := ProjectNote(c.Record, true); got != *c.Several {
				t.Errorf("%q, want %q", got, *c.Several)
			}
		}
	}
}

func TestTwoLooksComeToOne(t *testing.T) {
	for _, c := range sharedProject(t).Merged {
		if got := MergeProjectChanges(c.Before, c.After); !reflect.DeepEqual(got, c.Both) {
			t.Errorf("%q, want %q", got, c.Both)
		}
	}
}

func TestEitherCLIReadsTheFirstLook(t *testing.T) {
	text, path := sharedProject(t).File, filepath.Join(t.TempDir(), "look")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	look, err := ReadProjectFiles(path)
	if err != nil || look.Folder != "/p" || !reflect.DeepEqual(look.marks, map[string]string{"a b": "f 644 1 5 6 1", "l": "l x"}) {
		t.Errorf("%+v %v", look, err)
	}
	if err := os.WriteFile(path, []byte(text[:len(text)-2]), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProjectFiles(path); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Error(err)
	}
}
