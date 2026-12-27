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
			Name, Setup, Worker, Check, Teardown, More, Held, Says string
			Files                                                  map[string]string
			Left                                                   []string
			Theirs, Off, Old, Older                                bool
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
			out := typed(t, which, dir, "export PATH="+dir+"bin:$PATH; ajx run trial.toml --no-synthesis")
			var left []string
			for column, file := range []string{"v", "c"} { // the name stands first, or second
				text, _ := os.ReadFile(dir + "d/" + file)
				for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
					if part := strings.Split(line, "\t"); line != "" {
						left = append(left, []string{"volume ", "container "}[column]+part[column])
					}
				}
			}
			slices.Sort(left)
			state := readJSON(dir + "own/runs/a-r1/state.json")
			teardown, _ := state["teardown"].(map[string]any)
			why, _ := teardown["held_back"].(map[string]any)
			text, _ := why["why"].(string)
			_, held, _ := strings.Cut(text, "did not make: ")
			if !slices.Equal(left, c.Left) || c.Held != "?" && (held != c.Held || (teardown["status"] == "ok") != (c.Held == "") || strings.Contains(out, "CLEANUP NOT CONFIRMED") != (c.Held != "")) {
				t.Errorf("%s: %s: left %v, held %q, cleanup %v\n%s", which, c.Name, left, held, teardown["status"], out)
			}
			if !strings.Contains(out, c.Says) || strings.Contains(out, "Traceback") || strings.Contains(out, "panic:") {
				t.Errorf("%s: %s: not %q\n%s", which, c.Name, c.Says, out)
			}
			if stays, _ := filepath.Glob(dir + "own/runs/a-r1/docker-guard*"); len(stays) > 0 {
				t.Errorf("%s: %s: %v stays", which, c.Name, stays)
			}
			if seen, _ := json.Marshal(state["docker_seen"]); strings.Contains(string(seen), "shop") {
				t.Errorf("%s: %s: a name of the person is on record: %s", which, c.Name, seen)
			}
			own, _ := state["compose_project"].(string)
			way, _ := json.Marshal(why)
			if ways[i] = strings.ReplaceAll(string(way), own, "OWN"); c.Held != "" && c.Held != "?" && !strings.Contains(ways[i], "docker compose -p OWN down -v") {
				t.Errorf("%s: %s: the way on does not name the attempt's own project: %s", which, c.Name, way)
			}
		}
		if c.Held != "?" {
			diff(t, c.Name, ways[0], ways[1])
		}
	}
}
