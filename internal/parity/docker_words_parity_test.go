package parity

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestParityWhatAjxCannotHoldBack: before a start both CLIs say what of docker ajx cannot hold back, whatever form the command has, and nothing of it in a
// trial without docker. After a kill the status and the next run say whose a thing is that came while the worker worked, before the cleanup.
func TestParityWhatAjxCannotHoldBack(t *testing.T) {
	const note, since = "Take it that it cannot hold back `sudo docker`, docker by its full path, or a program that talks to docker itself, also in a script.", "What came into docker while its worker worked can count as the worker's: then the cleanup removes it."
	for _, c := range []struct {
		name, teardown, script string
		docker                 bool
	}{
		{"sudo", "sudo docker volume rm shop_data", "", true},
		{"a full path", "/usr/bin/docker volume rm shop_data", "", true},
		{"in a script", "sh reset.sh", "sudo docker volume rm shop_data\n", true},
		{"no docker", "sh reset.sh", "true\n", false},
	} {
		var lines [2]string
		for i, which := range []string{"py", "go"} {
			dir := printedTrial(t, "true", "true", c.teardown, "")
			put(t, dir+"fixture/reset.sh", c.script)
			said := typed(t, which, dir, "ajx validate trial.toml")
			for _, line := range strings.Split(said, "\n") {
				if strings.Contains(line, "These commands run as you") {
					lines[i] = line
				}
			}
			if lines[i] == "" || strings.Contains(lines[i], note) != c.docker {
				t.Errorf("%s: %s: %s", which, c.name, said)
			}
			if c.script == "" { // it is not started here
				continue
			}
			put(t, dir+"fixture/reset.sh", "true # "+c.script) // no docker is asked
			typed(t, which, dir, "ajx run trial.toml --stages prepare,execute")
			path := dir + "own/runs/a-r1/state.json"
			state := readJSON(path)
			state["stages"].(map[string]any)["execute"].(map[string]any)["status"] = "running" // as after a kill
			text, _ := json.Marshal(state)
			put(t, path, string(text))
			for _, command := range []string{"ajx status trial.toml", "ajx run trial.toml --no-synthesis"} {
				said = typed(t, which, dir, command)
				before, _, _ := strings.Cut(said, "stage teardown: running")
				if strings.Contains(before, since) != c.docker {
					t.Errorf("%s: %s: %s: %s", which, c.name, command, said)
				}
			}
		}
		diff(t, c.name, lines[0], lines[1])
	}
}
