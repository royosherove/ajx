package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

// TestPayers reads the table and the cases that the Python CLI's test reads too:
// which credentials of the shell each sign-in keeps from its agent, so that the
// one that the trial names pays.
func TestPayers(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "ajx", "tests", "fixtures", "payers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Order        map[string][][]string
		Types        map[string]string
		Cases, Empty []struct {
			Name, Harness, Auth, Cell, More string
			Shell, Kept, Reporter           []string
			Files                           map[string]string
			Missing                         []string // of "empty"
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plugin.Payers, fixture.Order) || !reflect.DeepEqual(plugin.PayerOf, fixture.Types) {
		t.Fatal("the table is not that of the Python CLI")
	}
	for i, c := range append(fixture.Cases, fixture.Empty...) {
		t.Run(c.Name, func(t *testing.T) {
			home := t.TempDir()
			for _, orders := range plugin.Payers {
				for _, order := range orders {
					for _, name := range strings.Split(strings.Join(order, "|"), "|") {
						t.Setenv(name, "")
						os.Unsetenv(name)
					}
				}
			}
			t.Setenv("HOME", home)
			t.Setenv("MY_KEY", "")
			for _, name := range c.Shell {
				t.Setenv(name, "made-up")
			}
			use, table := "", ""
			if strings.Contains(c.Auth, "=") {
				use, table = "auth=\"a\"\n", "[auth.a]\n"+c.Auth
			} else if c.Auth != "" {
				use = "auth=\"" + c.Auth + "\"\n"
			}
			reporter := "\"claude-code\"\n"
			if util.Contains([]string{"claude-code", "codex", "kiro-cli"}, c.Harness) {
				reporter = "\"" + c.Harness + "\"\n" + use
			} else if c.Harness == "mine" { // the others cannot write a report
				reporter += use
			}
			files := map[string]string{"task.md": "x\n", "trial.toml": strings.ReplaceAll("[trial]\nid=\"t\"\nproduct=\"p\"\nworkspace_root=\"{HOME}/ws\"\noutput_dir=\"out\"\n[[verify]]\nname=\"v\"\nrun=\"true\"\n"+
				"[task]\nprompt_file=\"task.md\"\n[reporter]\nharness="+reporter+"[[cells]]\nid=\"c\"\nharness=\""+c.Harness+"\"\n"+use+c.Cell+"\n"+table+c.More, "{HOME}", home)}
			for name, text := range c.Files {
				files[name] = text
			}
			for name, text := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(home, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			sp, err := Load(filepath.Join(home, "trial.toml"), LoadOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if i >= len(fixture.Cases) { // the credential that the trial names is empty
				if got := MissingKeys(sp, util.Maps(sp["cells"])[0], nil); strings.Join(got, "\n") != strings.Join(c.Missing, "\n") {
					t.Errorf("missing %q, want %q", got, c.Missing)
				}
				return
			}
			for _, cell := range []M{util.Maps(sp["cells"])[0], reporterCell(sp)} {
				auth, err := AuthFor(sp, cell, "")
				if err != nil {
					t.Fatal(err)
				}
				env, want := WorkerEnv(sp, cell, auth), c.Kept
				if cell["id"] == "reporter" {
					env, want = auth.Env(), c.Reporter
				}
				got := plugin.Kept(auth, plugin.Withheld(auth, sp, cell, env, nil, plugin.RunnerWords(util.MapOr(cell["runner"]))))
				if strings.Join(got, " ") != strings.Join(want, " ") {
					t.Errorf("%v: kept %q, want %q", cell["id"], got, want)
				}
			}
		})
	}
}

func reporterCell(sp M) M {
	cell := util.Copy(util.MapOr(sp["reporter"]))
	cell["id"] = "reporter"
	return cell
}
