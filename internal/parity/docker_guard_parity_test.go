package parity

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestParityDockerGuard: a docker command of the trial that would remove a container or volume of the person is not run, in whatever words it
// comes, and the attempt's own things go. The table and its docker are those of test_docker_guard.py. No folder of it stays, and no name.
func TestParityDockerGuard(t *testing.T) {
	var table struct {
		Docker string
		Theirs map[string]string
		Cases  []struct {
			Name, Setup, Worker, Check, Teardown, More, Held, Says, Out, Tmp, State string
			Files                                                                   map[string]string
			Left                                                                    []string
			Theirs, Off, Old, Older                                                 bool
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "docker_guard.json"))
	if err == nil {
		err = json.Unmarshal(data, &table)
	}
	if err != nil || len(table.Cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range table.Cases {
		var ways [2]string
		for i, which := range []string{"py", "go"} {
			more := c.More
			if c.Setup != "" {
				more += "[[setup]]\nrun = '''" + c.Setup + "'''\n"
			}
			dir := printedTrial(t, cmp.Or(c.Worker, "true"), cmp.Or(c.Check, "true"), c.Teardown, more)
			out, tmp := cmp.Or(c.Out, "own"), dir+cmp.Or(c.Tmp, "tmp")
			trial, _ := os.ReadFile(dir + "trial.toml")
			put(t, dir+"trial.toml", strings.Replace(string(trial), `"own"`, `"`+out+`"`, 1))
			if err := os.Mkdir(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			put(t, dir+"bin/docker", strings.ReplaceAll(table.Docker, "HERE", strings.TrimSuffix(dir, "/")))
			if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range c.Files {
				put(t, dir+"fixture/"+name, text)
			}
			for name, text := range table.Theirs {
				put(t, dir+"theirs/"+name, text)
				if !c.Theirs {
					text = ""
				}
				put(t, dir+"d/"+name, text)
			}
			for name, is := range map[string]bool{"off": c.Off, "old": c.Old, "older": c.Older} {
				if is {
					put(t, dir+"d/"+name, "")
				}
			}
			said := typed(t, which, dir, "export XDG_STATE_HOME="+dir+cmp.Or(c.State, "state")+" TMPDIR="+tmp+" PATH="+dir+"bin:$PATH; ajx run trial.toml --no-synthesis")
			left := inDocker(dir)
			state := readJSON(dir + out + "/runs/a-r1/state.json")
			teardown, _ := state["teardown"].(map[string]any)
			why, _ := teardown["held_back"].(map[string]any)
			text, _ := why["why"].(string)
			_, held, _ := strings.Cut(text, "did not make: ")
			if !slices.Equal(left, c.Left) || c.Held != "?" && (held != strings.ReplaceAll(c.Held, "HERE/", dir) || (teardown["status"] == "ok") != (c.Held == "") || strings.Contains(said, "CLEANUP NOT CONFIRMED") != (c.Held != "")) {
				t.Errorf("%s: %s: left %v, held %q, cleanup %v\n%s", which, c.Name, left, held, teardown["status"], said)
			}
			if !strings.Contains(said, c.Says) || strings.Contains(said, "Traceback") || strings.Contains(said, "panic:") {
				t.Errorf("%s: %s: not %q\n%s", which, c.Name, c.Says, said)
			}
			for _, place := range []string{dir + out + "/runs/a-r1/docker-guard*", tmp + "/ajx-docker-guard*", dir + "state/ajx/docker/guard-*"} {
				if stays, _ := filepath.Glob(place); len(stays) > 0 {
					t.Errorf("%s: %s: %v stays", which, c.Name, stays)
				}
			}
			if seen, _ := json.Marshal(state["docker_seen"]); strings.Contains(string(seen), "shop") {
				t.Errorf("%s: %s: a name of the person is on record: %s", which, c.Name, seen)
			}
			own, _ := state["compose_project"].(string)
			way, _ := json.Marshal(why)
			if ways[i] = strings.ReplaceAll(strings.ReplaceAll(string(way), own, "OWN"), dir, "HERE/"); c.Held != "" && c.Held != "?" && !strings.Contains(ways[i], "docker compose -p OWN down -v") {
				t.Errorf("%s: %s: the way on does not name the attempt's own project: %s", which, c.Name, way)
			}
		}
		if c.Held != "?" {
			diff(t, c.Name, ways[0], ways[1])
		}
	}
}

// inDocker is what the docker for tests has, sorted.
func inDocker(dir string) (left []string) {
	for file, kind := range map[string]string{"v": "volume ", "c": "container ", "n": "network "} {
		text, _ := os.ReadFile(dir + "d/" + file)
		for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
			if part := strings.Split(line, "\t"); line != "" {
				left = append(left, kind+part[map[bool]int{true: 0, false: 1}[file == "v"]]) // the name stands first, or second
			}
		}
	}
	slices.Sort(left)
	return left
}

// TestParityYoursStaysYours: a volume that was the person's before one attempt is held in each later one, whatever became of the reports, and what an
// attempt left is removed by the next one as ever.
func TestParityYoursStaysYours(t *testing.T) {
	var table struct {
		Docker string
		Again  []struct {
			Name, Run, Held string
			Volume          *bool
			Left            []string
		}
	}
	data, _ := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "docker_guard.json"))
	if err := json.Unmarshal(data, &table); err != nil || len(table.Again) == 0 {
		t.Fatal(err)
	}
	for _, c := range table.Again {
		for _, which := range []string{"py", "go"} {
			dir := printedTrial(t, "true", "true", "docker compose -p shop down -v", "[[setup]]\nrun = 'docker compose -p shop up -d'\n")
			put(t, dir+"bin/docker", strings.ReplaceAll(table.Docker, "HERE", strings.TrimSuffix(dir, "/")))
			if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			put(t, dir+"d/c", "")
			if put(t, dir+"d/v", "shop_data\tshop\t2026-01-01T00:00:00Z\n"); c.Volume != nil {
				put(t, dir+"d/v", "")
			}
			said := typed(t, which, dir, "export XDG_STATE_HOME="+dir+"state PATH="+dir+"bin:$PATH; "+strings.ReplaceAll(c.Run, "HERE", strings.TrimSuffix(dir, "/")))
			last := said[max(0, strings.LastIndex(said, "matrix report:")):]
			var held string // of the attempt that is there now: an earlier one, whose reports are gone, is named before it
			if parts := strings.Split(last, "did not make: "); len(parts) > 1 {
				held, _, _ = strings.Cut(parts[len(parts)-1], ";")
			}
			if left := inDocker(dir); !slices.Equal(left, c.Left) || held != strings.ReplaceAll(c.Held, "HERE/", dir) || strings.Contains(said, "Traceback") || strings.Contains(said, "panic:") {
				t.Errorf("%s: %s: left %v, held %q\n%s", which, c.Name, left, held, said)
			}
			notes, _ := filepath.Glob(dir + "state/ajx/docker/*")
			for _, note := range notes {
				if text, _ := os.ReadFile(note); strings.Contains(string(text), "shop") || strings.Contains(note, "guard-") {
					t.Errorf("%s: %s: %s stays, or has a name of the person: %s", which, c.Name, note, text)
				}
			}
		}
	}
}

// TestParityDoctorsDockerGuard: the [[preflight]] of doctor, and of the doctor in ci, removes no stack that was there before; one of its own goes.
func TestParityDoctorsDockerGuard(t *testing.T) {
	var table struct {
		Docker string
		Theirs map[string]string
	}
	data, _ := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "docker_guard.json"))
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	profile := "environment = \"dev\"\nconfig = \"clean\"\nauth = \"m\"\n[auth.m]\ntype = \"env\"\nenv = { A = \"b\" }\n[env]\nPATH = \"HERE/bin:/usr/bin:/bin\"\n[environments.dev]\nbackend = \"local\"\n"
	const upDown = "docker compose -p shop up -d && docker compose -p shop down -v"
	for _, c := range []struct {
		name, more, task, run, where, says string
		theirs                             bool
	}{
		{"theirs", "", "", upDown, "environment", "would remove or stop what was there before: container shop-db-1, volume shop_data", true},
		{"theirs, hidden", "", "", upDown + " || true", "environment", "WARNING a docker command was not run, because it would remove or stop what was there before: container shop-db-1, volume shop_data", true},
		{"theirs, a profile", profile, "", upDown, "environment", "container shop-db-1, volume shop_data", true},
		{"theirs, a profile and host", profile, "", upDown, "host", "container shop-db-1, volume shop_data", true},
		{"theirs, an identity command", "", "identity_cmd = 'docker compose -p shop down -v'\n", "true", "environment", "container shop-db-1, volume shop_data", true},
		{"its own, in two places with a home each", profile + "[[preflight]]\nrun = 'docker compose -p shop up -d'\n", "", "docker compose -p shop down -v", "host", "preflight p: ok", false},
		{"its own", "", "", upDown, "environment", "preflight p: ok", false},
	} {
		for _, which := range []string{"py", "go"} {
			dir := printedTrial(t, "true", "true", "true", c.more+"[[preflight]]\nname = \"p\"\nrun = '''"+c.run+"'''\nlocation = \""+c.where+"\"\n")
			trial, _ := os.ReadFile(dir + "trial.toml")
			put(t, dir+"trial.toml", strings.Replace(string(trial), "[task]\n", "[task]\n"+c.task, 1))
			put(t, dir+"bin/docker", strings.ReplaceAll(table.Docker, "HERE", strings.TrimSuffix(dir, "/")))
			if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range table.Theirs {
				if !c.theirs {
					text = ""
				}
				put(t, dir+"d/"+name, text)
			}
			said := typed(t, which, dir, "export PATH="+dir+"bin:$PATH; ajx doctor trial.toml")
			volumes, _ := os.ReadFile(dir + "d/v")
			if there := strings.Contains(string(volumes), "shop_data"); there != c.theirs || !strings.Contains(said, c.says) || strings.Contains(said, "Traceback") {
				t.Errorf("%s: %s: theirs is there: %v, not %q\n%s", which, c.name, there, c.says, said)
			}
		}
	}
}
