package spec

import (
	"encoding/json"
	"errors"
	"github.com/royosherove/ajx/internal/util"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAPasswordIsNoNameOfADatabase(t *testing.T) { // a mark of it could be guessed
	list := realThings()
	for name, want := range map[string]bool{"DB_PASSWD": false, "MYSQL_DB_PASSWD": false, "DB_PASSWORD_DEV": false, "DB_PASS_2": false, "DB_PWD": false, "DB_NAME": true, "PASSPORT_DB": true, "DB_NAME_DEV": true} {
		m := list.Names.FindString(name + "=shop\n")
		if got := m != "" && !list.NotName.MatchString(m); got != want {
			t.Error(name, got)
		}
	}
}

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
			Back                   []string
			Step                   *string
			YoursOld               bool `json:"yours_old"`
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
					if put(filepath.Join(project, name), text); text == "@GONE@" { // it is out of git from here on
						must(os.Remove(filepath.Join(project, name)))
					}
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
			trial, cell := M{"task": M{"fixture_dir": project}, "setup": setup, "teardown": teardown}, M{"harness": "claude-code"}
			leads := LeadsFrom(project)
			leads["files"] = Leads(trial, cell, nil, leads, workspace, "salt")
			for i, run := range c.Done {
				cmd := exec.Command("/bin/sh", "-c", run)
				cmd.Dir, cmd.Env = workspace, []string{"PATH=/usr/bin:/bin", "AJX_RUN_TOKEN=t0k"}
				_ = cmd.Run()
				LeadsAfter(trial, cell, leads, workspace, "salt")
				leads["ended"] = i == len(c.Setup)-1
				leads["files"] = Leads(trial, cell, leads["files"].([]any), leads, workspace, "salt")
			}
			later := func(name, text string) { // the worker's, or git's, after the setup
				put(filepath.Join(workspace, name), text)
				must(os.Chtimes(filepath.Join(workspace, name), time.Now(), time.Now().Add(time.Second)))
			}
			for _, name := range c.Back {
				later(name, c.Files[name])
			}
			for name, text := range c.Workspace {
				if text == nil {
					must(os.Remove(filepath.Join(workspace, name)))
				} else {
					later(name, *text)
				}
			}
			if leads["ended"] == false {
				leads["files"] = Leads(trial, cell, leads["files"].([]any), leads, workspace, "salt")
			}
			live := []string{}
			undone := StillLeads(trial, cell, leads, workspace, "salt")
			for _, one := range undone {
				live = append(live, util.S(one["file"]))
			}
			if slices.Sort(live); !slices.Equal(live, c.Live) {
				t.Fatalf("%q", live)
			}
			for _, one := range undone { // it holds until the person says that it may stay
				path := filepath.Join(workspace, util.S(one["file"]))
				must(os.Chtimes(path, time.Now(), time.Now().Add(time.Minute)))
				if len(StillLeads(trial, cell, leads, workspace, "salt")) == 0 {
					t.Error("writing the file again ended it")
				}
				must(exec.Command("sh", "-c", Stays+` "$0"`, path).Run())
			}
			if again := StillLeads(trial, cell, leads, workspace, "salt"); len(again) > 0 {
				t.Errorf("after a touch: %v", again)
			}
			if c.Step != nil && StepFor(undone, workspace) != fill(*c.Step) {
				t.Errorf("%q", StepFor(undone, workspace))
			}
		})
	}
}

// The Python suite has the same forms. Before, each address looked at the whole line again: minutes for a third of it.
func TestAMegabyteOnOneLineTakesSeconds(t *testing.T) {
	const size, head = 1 << 20, "https://x.io database host "
	many := func(form string, each int) string {
		var text strings.Builder
		for i := range size / each {
			text.WriteString(strings.ReplaceAll(form, "#", strconv.Itoa(i)))
		}
		return text.String()
	}
	root := t.TempDir()
	l := &leading{b: waysBack{fixture: root, root: root}, salt: "salt"}
	for name, text := range map[string]string{
		"addresses.json": many(`"https://img#.shop.io/#",`, 32),
		"databases.json": "postgres" + many(`{"host":"h#.shop.io","name":"db#"},`, 44),
		"values.env":     many("DB_X#_HOST=h#.shop.io DB_NAME#=n# ", 48),
		".env":           many("DB_NAME=a# DB_HOST=h#.io PORT=#\n", 40),
		"engines.py":     many("'ENGINE': 'django.db.backends.mysql', ", 38),
		"quotes.js":      head + strings.Repeat(`"`, size), "word.js": head + strings.Repeat("a", size), "keys.js": head + strings.Repeat("passkey", size/7),
	} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(text[:min(len(text), size-1)]), 0o600); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		l.marks(path, name, true)
		l.text(path)
		if took := time.Since(began); took > 30*time.Second {
			t.Errorf("%s: %s", name, took)
		}
	}
}

func TestTheFasterFormFindsTheSameHosts(t *testing.T) {
	pick := rand.New(rand.NewSource(5))
	parts := []string{"host", "HOST", "name", "server", "s", "source", "addr", "ess", "contact", "-", "points", "node", "broker", ":", "=", ",", "=>", "||", " ", `"`, "'", "(", ")", "f(", "localhost", "127.0.0.1", "db", ".", "shop.io", "/var/run/x", "\\\\SQL", "(local)", "1"}
	for range 20000 {
		line := ""
		for range pick.Intn(25) {
			line += parts[pick.Intn(len(parts))]
		}
		if got, want := hostsIn(line, lower(line)), realThings().StoreHost.FindAllStringSubmatchIndex(line, -1); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %v, not %v", line, got, want)
		}
	}
}
