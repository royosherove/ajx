package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
			HoldsCleanup                    []string `json:"holds_cleanup"`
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
			for _, name := range []string{"MY_KEY", "CODEX_HOME", "SHOP_TOKEN"} {
				t.Setenv(name, "")
			}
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
				auth, err := AuthFor(sp, util.Maps(sp["cells"])[0], "")
				if err != nil {
					t.Fatal(err)
				}
				if got := plugin.CommandsMiss(auth, WorkerEnv(sp, util.Maps(sp["cells"])[0], auth)); strings.Join(got, " ") != strings.Join(c.HoldsCleanup, " ") {
					t.Errorf("the checks and the cleanup miss %q, want %q", got, c.HoldsCleanup)
				}
				for _, said := range plugin.Problems(auth, WorkerEnv(sp, util.Maps(sp["cells"])[0], auth)) { // doctor names a missing variable only when a start does
					if (strings.Contains(said, "MY_KEY") || strings.Contains(said, "SHOP_TOKEN")) && !slices.Contains(c.Missing, said) {
						t.Errorf("doctor says %q", said)
					}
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

// TestTheWayThatALineNamesKeepsThePayer types the way out that TextWarnings
// prints, for each credential of each agent, and looks who pays then.
func TestTheWayThatALineNamesKeepsThePayer(t *testing.T) {
	home := t.TempDir()
	var all []string
	for _, orders := range plugin.Payers {
		for _, name := range strings.FieldsFunc(util.Compact(orders), func(r rune) bool { return strings.ContainsRune(`[]",|`, r) }) {
			if name != "login" {
				all = append(all, name)
				t.Setenv(name, "made-up-"+name)
			}
		}
	}
	t.Setenv("HOME", home)
	for _, name := range []string{"SHOP_TOKEN", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AZURE_CLIENT_SECRET"} {
		all = append(all, name)
		t.Setenv(name, "made-up-"+name)
	}
	load := func(harness, tables, use string) (M, []PlanItem, []string) {
		os.WriteFile(filepath.Join(home, "task.md"), []byte("x\n"), 0o644)
		path := filepath.Join(home, "trial.toml")
		os.WriteFile(path, []byte("[trial]\nid=\"t\"\nproduct=\"p\"\nworkspace_root=\""+home+"/w\"\n[task]\nprompt_file=\"task.md\"\n"+tables+
			"\n[reporter]\nharness=\"claude-code\"\n[[cells]]\nid=\"c\"\nharness=\""+harness+"\"\n"+use), 0o644)
		sp, err := Load(path, LoadOpts{})
		if err != nil {
			t.Fatal(err)
		}
		plan, _ := RunPlan(sp, nil)
		auth, err := AuthFor(sp, plan[0].Cell, "")
		if err != nil {
			t.Fatal(err)
		}
		return sp, plan, plugin.Withheld(auth, sp, plan[0].Cell, auth.Env(), nil, nil)
	}
	ways := map[string]int{}
	for harness := range plugin.Payers {
		_, _, before := load(harness, "", "")
		for _, name := range all {
			sp, plan, _ := load(harness, "[env]\n"+name+" = \"${"+name+"}\"\n", "")
			line := strings.Join(TextWarnings(sp, plan), "\n")
			_, table, set := strings.Cut(line, "Set "+name+" in the env of a table of its own such as [auth.mine], with type = \"")
			if set {
				kind, _, _ := strings.Cut(table, "\"")
				_, _, after := load(harness, "[auth.mine]\ntype = \""+kind+"\"\nenv = { "+name+" = \"${"+name+"}\" }\n", "auth = \"mine\"\n")
				if !reflect.DeepEqual(before, after) {
					t.Errorf("%s, %s: kept from the agent before %v, with the printed way %v\n%s", harness, name, before, after, line)
				}
				ways["table"]++
			} else if strings.Contains(line, "the value. Leave the line out: ") {
				sp, _, _ = load(harness, "", "")
				NoteSecrets(sp)
				if util.NamesASecret(name) && strings.Contains(util.Hide("made-up-"+name), name) {
					t.Errorf("%s, %s: the value is not hidden without the line", harness, name)
				}
				ways["out"]++
			} else if strings.Contains(line, "such as TASK_"+name) {
				ways["name"]++
			} else {
				t.Errorf("%s, %s: no way out: %s", harness, name, line)
			}
		}
	}
	if ways["table"] == 0 || ways["out"] == 0 || ways["name"] == 0 {
		t.Errorf("ways seen: %v", ways)
	}
}
