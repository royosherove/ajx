package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// The Python suite runs the same cases (test_root_inside.py).
func TestWhereTheWorkspaceRootMayLie(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/root_inside.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name, Trial, Fixture, Root, Cwd, Tmpdir, Profile, Text, Refuse, Names, Warn, Home, Sticky, Output string
			Files                                                                                             []string
			Links                                                                                             map[string]string
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil || len(shared.Cases) < 30 {
		t.Fatal(err, len(shared.Cases))
	}
	base, err := os.MkdirTemp("/var/tmp", "ajx-test-") // nothing of the machine is above it, whatever TMPDIR is
	if err != nil {
		t.Fatal(err)
	}
	base = Resolve(base)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	for i, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			top := filepath.Join(base, strconv.Itoa(i))
			at := func(name string) string { return filepath.Join(top, name) }
			put := func(path, text string) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range c.Files {
				name, text, given := strings.Cut(file, "=")
				if !given {
					text = "a project\n"
				}
				put(at(name), text)
			}
			for link, target := range c.Links {
				if err := os.MkdirAll(at(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(at(target), at(link)); err != nil {
					t.Fatal(err)
				}
			}
			if c.Sticky != "" {
				if err := os.Chmod(at(c.Sticky), 0o777|os.ModeSticky); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOME", at(util.OrStr(c.Home, "home")))
			if c.Home == "-" {
				t.Setenv("HOME", "")
			}
			if c.Tmpdir != "" {
				t.Setenv("TMPDIR", at(c.Tmpdir))
			}
			trial, task, cells := "", "", "[[cells]]\nid = \"a\"\nharness = \"claude-code\"\n"
			if c.Fixture != "" {
				task = "fixture_dir = \"" + at(c.Fixture) + "\"\n"
			}
			if c.Output != "" {
				trial = "output_dir = \"" + c.Output + "\"\n"
			}
			if c.Profile != "" {
				trial += "environment = \"e\"\n"
				task += "[environments.e]\nbackend = \"" + c.Profile + "\"\n"
				cells = "[auth.k]\ntype = \"env\"\n" + cells + "auth = \"k\"\nconfig = \"clean\"\n"
			}
			if c.Profile == "container" {
				task += "image = \"sha256:" + strings.Repeat("a", 64) + "\"\n"
			}
			put(at(c.Trial+"/task-prompt.md"), "x\n")
			put(at(c.Trial+"/trial.toml"), "[trial]\nid = \"t\"\nproduct = \"p\"\nworkspace_root = \""+strings.ReplaceAll(c.Root, "@R@", top)+"\"\n"+trial+
				"[task]\nprompt_file = \"task-prompt.md\"\n"+task+strings.ReplaceAll(c.Text, "@R@", top)+cells)
			t.Chdir(at(c.Cwd))
			sp, err := Load(at(c.Trial+"/trial.toml"), LoadOpts{})
			if err != nil {
				t.Fatal(err)
			}
			cell := util.Maps(sp["cells"])[0]
			if !StartsHere(sp, cell) {
				if c.Refuse != "" || c.Warn != "" || RootInside(sp, cell) != "" {
					t.Error("a cell that starts nothing here was asked, or the case is wrong")
				}
				return
			}
			refusal, warning := RootInside(sp, cell), rootSays(sp, false)
			left := strings.Contains(strings.Replace(refusal, ", or move ", ". ", 1), "set it to a folder outside "+at(c.Refuse)+". ")
			if c.Refuse == "" && refusal != "" || c.Refuse != "" && !(left && strings.Contains(refusal, at(c.Names))) {
				t.Errorf("refused with %q, want a folder outside %q", refusal, c.Refuse)
			}
			if c.Refuse == "" && (c.Warn == "" && warning != "" || !strings.Contains(warning, "inside the folder of "+at(c.Warn)+": ") && c.Warn != "") {
				t.Errorf("warned with %q, want %q", warning, c.Warn)
			}
		})
	}
}
