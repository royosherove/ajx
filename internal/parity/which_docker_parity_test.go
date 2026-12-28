package parity

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestParityAnotherServer: docker leads to another server than when the attempt began. The cleanup waits and names both, the attempt's own things and
// the person's stay, the way back goes on by itself, and a yes works on today's server by what is there. The same server asks nothing.
func TestParityAnotherServer(t *testing.T) {
	var table struct {
		Docker string
		Theirs map[string]string
	}
	data, _ := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "docker_guard.json"))
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	const (
		asks           = "docker led to another server than when this attempt began: d2 (unix:///d2, server BBBB2222), and not d (unix:///d, server AAAA1111)"
		up, down       = "docker compose -p shop up -d", "docker compose -p shop down -v"
		first, late    = "test -e HERE/ready && ", "touch HERE/ready; "
		again, go2     = "ajx run trial.toml --stages teardown", "docker context use 2; "
		mine, both, no = "shop-db-1 ", "shop-db-1 | shop-db-1 t1 ", " | shop-db-1 t1 "
	)
	for _, c := range []struct{ name, setup, worker, teardown, then, says, not, left string }{
		{"switched while the worker works", up, go2, down, "", asks, "", both},
		{"a cleanup that only lists", up, go2, "docker ps -aq | xargs true", "", asks, "", both},
		{"it hides that", up, go2, down + " >/dev/null 2>&1 || true", "", asks, "", both},
		{"switched and back", up, go2, down, "docker context use ''; " + again, "teardown=ok", "", no},
		{"switched before an owed cleanup", up, "", first + down, late + go2 + again, asks, "", both},
		{"a yes: theirs stays there", up, "", first + down, late + go2 + again + "; YES; " + again, "did not make: container shop-db-1, volume shop_data", "", both},
		{"a yes: its own of there goes", up, "", first + "docker compose down -v", late + go2 + again + "; YES; " + again, "You said that this is right", "did not make", both},
		{"a yes to a variable, then to the docker behind it", up, "", first + "docker compose down -v", late + "export DOCKER_HOST=2; " + again + "; YES; " + again + "; YES; " + again, "You said that this is right", asks + ". So", both},
		{"the same server at another address", up, "cp HERE/d/id HERE/d2/id; cp HERE/d/c HERE/d/v HERE/d2/; docker context use 2", down, "", "succeeded", "another server", mine + "| "},
		{"no id any more", up, "rm HERE/d/id", down, "", "server unknown", "", both},
		{"the command names another one itself", up, "", "docker --context x compose -p shop down -v", "", "succeeded", "another server", no},
		{"the trial switches itself", go2 + up, "", go2 + "docker rm -f shop-db-1 x; docker context use ''", "", "succeeded", "another server", " | t1 "},
		{"only its setup switches, owed", go2 + "docker run -d --name x1", "", first + "docker rm -f x1", late + again, "teardown=ok", "another server", no},
		{"its setup types the same one, then the worker switches", "docker context use ''; " + up, go2, down, "", asks, "", both},
		{"a check makes it anew on the other one", up, go2, "true", "CHECK docker rm -f t1", "docker led to another server than when", "", both},
		{"its cleanup switches and names theirs there", up, "", down + "; docker context use 2; docker rm -f t1", "", "did not make: container t1", "another server", no},
		{"its cleanup names theirs on another server", up, "", down + "; DOCKER_HOST=2 docker rm -f t1", "", "did not make: container t1", "another server", no},
		{"a check visits another server", up, "", down, "CHECK false; docker context use 2; false", asks, "", both},
		{"it names its docker itself, owed", "DOCKER_HOST=2 docker compose -p mine up -d", "", first + "DOCKER_HOST=2 docker compose -p mine down -v", late + "docker context use 3; " + again, "teardown=", "another server", no},
		{"another id each time", up, "echo random", down, "", "succeeded", "another server", " | shop-db-1 t1 "},
		{"it is slow to say", up, "touch HERE/d/late", down, "", "docker gave ajx no whole answer", "another server", both},
		{"a yes, then another server", up, "", first + down, "export DOCKER_CONTEXT=x; " + again + "; YES; " + again + "; YES; " + late + go2 + again, asks, "You said", both},
		{"off now", up, "touch HERE/d/off", down, "", "CLEANUP NOT CONFIRMED", "another server", both},
		{"no docker in the trial", "true", "echo 2 >HERE/now", "true", "", "succeeded", "another server", " | shop-db-1 t1 "},
		{"a check on the other one", up, go2, "true", "CHECK " + down, "docker led to another server than when this attempt began", "", both},
	} {
		var said [2]string
		for i, which := range []string{"py", "go"} {
			check, then := "true", c.then
			if command, is := strings.CutPrefix(then, "CHECK "); is { // what the person has there is safe from it
				check, then = "! "+command, ""
			}
			dir := printedTrial(t, "true; "+strings.TrimSuffix(c.worker, "; "), check, c.teardown, "[[setup]]\nrun = '''"+c.setup+"'''\n")
			put(t, dir+"bin/docker", strings.ReplaceAll(table.Docker, "HERE", strings.TrimSuffix(dir, "/")))
			if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"d/c": "", "d/v": "", "d/id": "AAAA:1111:x\n", "d2/c": table.Theirs["c"], "d2/v": table.Theirs["v"], "d2/id": "BBBB-2222-x\n", "d3/c": "", "d3/v": "", "d3/id": "CCCC"} {
				put(t, dir+name, text)
			}
			if c.worker == "echo random" { // from the start
				put(t, dir+"d/random", "")
			}
			path := "export PATH=" + dir + "bin:$PATH; "
			out := typed(t, which, dir, path+"ajx run trial.toml --no-synthesis")
			yes := ""
			for _, step := range strings.Split(strings.ReplaceAll(then, "HERE/", dir), "YES; ") { // typed as printed
				if step != "" {
					out = typed(t, which, dir, path+step)
				}
				if back := regexp.MustCompile(`(?m)^  (mkdir .*)$`).FindString(out); back != "" { // the worker's files are in the reports
					typed(t, which, dir, back)
					out = typed(t, which, dir, path+again)
				}
				if found := regexp.MustCompile("`(touch [^`]*/right-[^`]*)`").FindStringSubmatch(out); found != nil && strings.Contains(then, "YES") {
					yes = found[1]
					typed(t, which, dir, yes)
				}
				path += regexp.MustCompile(`export \S+; |$`).FindString(step)
			}
			state := readJSON(dir + "own/runs/a-r1/state.json")
			teardown, _ := state["teardown"].(map[string]any)
			out += "teardown=" + teardown["status"].(string)
			left := ""
			for _, server := range []string{"d", "d2"} {
				text, _ := os.ReadFile(dir + server + "/c")
				for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
					if part := strings.Split(line, "\t"); len(part) > 1 {
						left += part[1] + " "
					}
				}
				left += map[string]string{"d": "| ", "d2": ""}[server]
			}
			if want := strings.TrimSpace(c.left); strings.TrimSpace(left) != want || !strings.Contains(out, c.says) || c.not != "" && strings.Contains(out, c.not) || strings.Contains(out, "Traceback") || strings.Contains(out, "panic:") {
				t.Errorf("%s: %s: left %q, not %q\n%s", which, c.name, left, c.left, out)
			}
			calls, _ := os.ReadFile(dir + "d/calls")
			if asked := strings.Contains(string(calls), "info"); asked == (c.setup == "true") {
				t.Errorf("%s: %s: docker was asked which one it is: %v", which, c.name, asked)
			}
			held, _ := json.Marshal(teardown["held_back"])
			said[i] = strings.ReplaceAll(string(held), dir, "HERE/")
			if own, _ := state["compose_project"].(string); own != "" {
				said[i] = strings.ReplaceAll(said[i], own, "OWN")
			}
		}
		diff(t, c.name, said[0], said[1])
	}
}

// The same question after a kill, with one attempt that has not begun and two at once: it comes before the new worker, and where docker leads back all go on.
func TestParityAnotherServerBeforeANewAttempt(t *testing.T) {
	var table struct{ Docker string }
	data, _ := os.ReadFile(filepath.Join(root, "skills", "ajx", "tests", "docker_guard.json"))
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"py", "go"} {
		t.Run(which, func(t *testing.T) {
			dir := printedTrial(t, "echo $$ >> HERE/began; test ! -e HERE/slow || exec sleep 60", "true", "docker rm -f x-$AJX_RUN_TOKEN", "[[setup]]\nrun = \"docker run -d --name x-$AJX_RUN_TOKEN i\"\n")
			trial := readFile(dir + "trial.toml")
			put(t, dir+"trial.toml", strings.Replace(trial, "[trial]\n", "[trial]\nrepetitions = 3\nparallel = 2\n", 1))
			put(t, dir+"bin/docker", strings.ReplaceAll(table.Docker, "HERE", strings.TrimSuffix(dir, "/")))
			if err := os.Chmod(dir+"bin/docker", 0o755); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"slow": "", "d/c": "", "d/v": "", "d/id": "AAAA:1111:x\n", "d2/c": "", "d2/v": "", "d2/id": "BBBB-2222-x\n"} {
				put(t, dir+name, text)
			}
			began := func() int { return strings.Count(readFile(dir+"began"), "\n") }
			path := "export PATH=" + dir + "bin:$PATH; "
			argv := []string{goBin}
			if which == "py" {
				argv = []string{python, "-I", filepath.Join(root, "skills", "ajx", "bin", "ajx")}
			}
			first := exec.Command(argv[0], append(argv[1:], "run", "trial.toml", "--no-synthesis")...)
			first.Dir, first.Env = dir, append(env(), "PATH="+dir+"bin:"+os.Getenv("PATH"))
			if err := first.Start(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 600 && began() < 2; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			first.Process.Kill()
			first.Wait()
			if began() != 2 {
				t.Fatalf("%d workers began", began())
			}
			os.Remove(dir + "slow")
			for _, step := range []string{"docker context use 2; ", "rm -rf own; "} { // the reports of what owes its cleanup come back, and so does the question
				if out := typed(t, which, dir, path+step+"ajx run trial.toml --no-synthesis"); !strings.Contains(out, "docker led to another server than when this attempt began") || began() != 2 {
					t.Errorf("%s%d workers more\n%s", step, began()-2, out)
				}
			}
			if out := typed(t, which, dir, path+"docker context use ''; ajx run trial.toml --no-synthesis"); began() != 3 || strings.Contains(out, "another server") || strings.Count(out, "stage teardown: done") != 3 {
				t.Errorf("back: %d workers in all\n%s", began(), out)
			}
		})
	}
}
