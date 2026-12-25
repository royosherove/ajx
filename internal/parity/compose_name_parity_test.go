package parity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestParityEachAttemptHasItsOwnComposeProject: every command of an attempt gets the name of its
// workspace as COMPOSE_PROJECT_NAME, whatever the shell has then and at a later cleanup, unless the
// trial sets it. doctor has one of its own. An attempt of an older ajx is cleaned up with it too, and told.
func TestParityEachAttemptHasItsOwnComposeProject(t *testing.T) {
	const say = "echo $COMPOSE_PROJECT_NAME >> HERE/names"
	names := func(dir string) string {
		data, _ := os.ReadFile(dir + "names")
		_ = os.Remove(dir + "names")
		return string(data)
	}
	const more = "[[setup]]\nrun = \"" + say + "\"\n[[preflight]]\nname = \"p\"\nrun = \"" + say + "\"\n"
	// run types the command in a shell that has this name set.
	run := func(which, dir, name string, args ...string) string {
		return typed(t, which, dir, "export COMPOSE_PROJECT_NAME="+name+"; ajx "+strings.Join(args, " "))
	}
	for i, which := range []string{"py", "go"} {
		other := []string{"go", "py"}[i]
		dir := printedTrial(t, say+"; echo x > out.txt", say, "# docker compose down\n"+say+"; ! test -e HERE/block", more)
		trial := dir + "trial.toml"
		put(t, dir+"block", "")
		first := run(which, dir, "shop", "run", trial, "--no-synthesis", "--keep-workspace")
		file := dir + "own/runs/a-r1/state.json"
		state := readJSON(file)
		own := filepath.Base(state["paths"].(map[string]any)["workspace"].(string)) + "\n"
		if got := names(dir); got != strings.Repeat(own, 5) || !strings.Contains(first, "COMPOSE_PROJECT_NAME of your shell is not used") {
			t.Errorf("%s: names %q, want 5 of %q\n%s", which, got, own, first)
		}
		_ = os.Remove(dir + "block")
		delete(state, "compose_project") // as an older ajx left it
		data, _ := json.Marshal(state)
		put(t, file, string(data))
		again := run(other, dir, "another", "run", trial, "--runs", "a-r1", "--stages", "teardown,render")
		if got := names(dir); got != own || !strings.Contains(again, "without a docker compose project of its own") {
			t.Errorf("%s then %s: the cleanup had %q, want %q\n%s", which, other, got, own, again)
		}
		run(which, dir, "shop", "doctor", trial)
		if got := names(dir); !regexp.MustCompile(`^ajx-doctor-[0-9a-f]{8}\n$`).MatchString(got) {
			t.Errorf("%s: doctor's preflight had %q", which, got)
		}
		dir = printedTrial(t, say+"; echo x > out.txt", say, say, "[env]\nCOMPOSE_PROJECT_NAME = \"mine\"\n")
		mine := run(which, dir, "shop", "run", dir+"trial.toml", "--no-synthesis")
		if got := names(dir); got != "mine\nmine\nmine\n" || strings.Contains(mine, "is not used") {
			t.Errorf("%s: with [env]: %q\n%s", which, got, mine)
		}
	}
}

// TestParityComposeFileOfTheShell: one that leads out of the starting files is told.
func TestParityComposeFileOfTheShell(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	for value, told := range map[string]bool{
		dir + "compose.yml": true, "compose.yml:" + dir + "b.yml": true, dir + "fixture/compose.yml": false, "compose.yml:../b.yml": false, "": false,
	} {
		var said [2]string
		for i, which := range []string{"py", "go"} {
			said[i] = typed(t, which, dir, "export COMPOSE_FILE="+value+"; ajx validate trial.toml; echo exit $?")
			if !strings.HasSuffix(said[i], "exit 0\n") || strings.Contains(said[i], "COMPOSE_FILE of your shell leads out") != told {
				t.Errorf("%s: COMPOSE_FILE=%s: %s", which, value, said[i])
			}
		}
		if warnings(said[0]) != warnings(said[1]) {
			t.Errorf("COMPOSE_FILE=%s: the two differ:\n%s\n%s", value, said[0], said[1])
		}
	}
}

// TestParitySeveralComposeFolders: one line before the start, unless the trial sets the name.
func TestParitySeveralComposeFolders(t *testing.T) {
	for _, c := range []struct {
		files, more string
		told        string
	}{
		{"compose.yml api/docker-compose.yaml", "", "(the top folder, api)"},
		{"b/compose.yml a/compose.yaml c/x.txt", "", "(a, b)"},
		{"api/compose.yml api/docker-compose.yml", "", ""},
		{"a/compose.prod.yml b/compose.yml deep/er/compose.yml", "", ""},
		{"compose.yml api/compose.yml", "[env]\nCOMPOSE_PROJECT_NAME = \"\"\n", ""},
	} {
		dir := printedTrial(t, "true", "true", "true", c.more)
		for _, file := range strings.Fields(c.files) {
			put(t, dir+"fixture/"+file, "services: {}\n")
		}
		if err := os.Symlink(dir+"fixture/api", dir+"fixture/link"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir+"fixture/closed", 0); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--dry-run"}} {
			var said [2]string
			for i, which := range []string{"py", "go"} {
				r := runCLI(t, which, dir, append(args, dir+"trial.toml")...)
				said[i] = regexp.MustCompile(`cell a: the starting files have docker compose.*`).FindString(r.stdout + r.stderr)
				if (said[i] != "") != (c.told != "") || !strings.Contains(said[i], c.told) {
					t.Errorf("%s %v %s: %q\n%s", which, args, c.files, said[i], r.stdout+r.stderr)
				}
			}
			diff(t, c.files, said[0], said[1])
		}
		_ = os.Chmod(dir+"fixture/closed", 0o700)
	}
}

func warnings(text string) string {
	return strings.Join(regexp.MustCompile(`(?m)^.*COMPOSE_.*$`).FindAllString(text, -1), "\n")
}

// TestParityComposeNameThatIsLost: sudo drops the name, a .env that a script reads sets another one.
func TestParityComposeNameThatIsLost(t *testing.T) {
	const down, env = "docker compose down -v", "COMPOSE_PROJECT_NAME=shop\n"
	for _, c := range []struct{ teardown, makefile, env, more, told string }{
		{"sudo " + down, "", "", "", "sudo"}, {"sudo -n " + down, "", "", "", "sudo"}, {"true; sudo docker \\\\\n compose down", "", "", "", "sudo"},
		{"make down", "down:\n\tsudo " + down + "\n", "", "", "sudo"},
		{"sudo -u root " + down, "", "", "", "sudo"}, {"sudo docker-compose down -v", "", "", "", "sudo"}, {"sudo sh -c 'cd . && " + down + "'", "", "", "", "sudo"},
		{"sudo -n make down", "down:\n\t" + down + "\n", "", "", "sudo"}, {"sudo -E make down", "down:\n\t" + down + "\n", "", "", ""}, {"sudo -u root ./gone.sh; " + down, "", "", "", ""},
		{"sudo --user root nice -n 5 /usr/bin/make down; true", "down:\n\t" + down + "\n", "", "", "sudo"}, {"docker compose ps; sudo make x", "x:\n\ttrue\n", "", "", ""},
		{"sudo apt-get install -y docker-compose-plugin; sudo chmod +x /x/docker-compose; sudo cp docker-compose.yml /x up; " + down, "", "", "", ""},
		{"sudo docker compose -p \"$COMPOSE_PROJECT_NAME\" down", "", "", "", ""}, {"command -v sudo\n" + down, "", "", "", ""},
		{"test -f .env; cp .env.example .env; docker compose --env-file .env down", "", env, "", ""}, {". ./.env; " + down, "", "COMPOSE_PROJECT_NAME=\nPORT=1\n", "", ""},
		{"export $(grep -v x .env | xargs); " + down, "", env, "", ".env"}, {"bash -c \". ./.env; " + down + "\"", "", env, "", ".env"},
		{"docker compose --project-directory . --env-file=.env down", "", env, "", ""}, {"P=$(grep PORT .env); " + down, "", env, "", ""},
		{"sudo sh -c '\ncd x\n" + down + "\n'", "", "", "", "sudo"}, {"sudo sh -c 'docker compose -p $COMPOSE_PROJECT_NAME down'", "", "", "", "sudo"},
		{"sudo make x; " + down, "x:\n\ttrue\n# docker compose down\n", "", "", ""},
		{"sudo make x", "x:\n\ttrue\n", "", "", ""}, {"sudo chmod +x ./a.sh; sudo chown -R me data; " + down, "", "", "", ""},
		{"sudo -E " + down, "", "", "", ""}, {"sudo -nE " + down, "", "", "", ""}, {"sudo --preserve-env=COMPOSE_PROJECT_NAME " + down, "", "", "", ""},
		{"sudo --preserve-env=HOME " + down, "", "", "", "sudo"}, {"sudo COMPOSE_PROJECT_NAME=$COMPOSE_PROJECT_NAME " + down, "", "", "", ""},
		{"sudo true; " + down, "", "", "", ""}, {"# sudo " + down, "", "", "", ""}, {"sudo rm -rf x", "", "", "", ""},
		{"make down", "include .env\ndown:\n\t" + down + "\n", env, "", ".env"}, {". ./.env; " + down, "", env, "", ".env"},
		{down, "", env, "", ""}, {"make down", "include .env\ndown:\n\t" + down + "\n", "PORT=1\n", "", ""}, {". ./.env; true", "", env, "", ""},
		{down, "", "", "[runner]\ntype = \"wrapper\"\nprefix = [\"sudo\", \"-n\"]\n", "sudo"}, {down, "", "", "[runner]\ntype = \"wrapper\"\nprefix = [\"sudo\", \"-E\"]\n", ""},
		{"true", "", "", "[runner]\ntype = \"wrapper\"\nprefix = [\"sudo\", \"-n\"]\n", ""},
	} {
		dir := printedTrial(t, "true", "true", c.teardown, c.more)
		put(t, dir+"fixture/Makefile", c.makefile)
		put(t, dir+"fixture/.env", c.env)
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = strings.Join(regexp.MustCompile(`cell a: .*docker compose then works on a project that can be yours.*`).FindAllString(r.stdout, -1), "\n")
			want := map[string]string{"": "", "sudo": "sudo drops COMPOSE_PROJECT_NAME", ".env": "reads a .env that sets COMPOSE_PROJECT_NAME"}[c.told]
			if r.code != 0 || !strings.Contains(said[i], want) || want == "" && said[i] != "" || strings.Contains(r.stdout, "shop") {
				t.Errorf("%s %+v: %q\n%s", which, c, said[i], r.stderr)
			}
		}
		diff(t, c.teardown, said[0], said[1])
	}
}

// TestParityComposeChecksOfAnOlderAttempt: where an older ajx ran the worker, validate, doctor and a run say
// before the checks which project they reach. Where it only prepared the attempt, all commands have one name.
func TestParityComposeChecksOfAnOlderAttempt(t *testing.T) {
	const say, told = "echo [$COMPOSE_PROJECT_NAME] >> HERE/names", "a-r1: an older ajx ran its worker without a docker compose project of its own"
	for i, which := range []string{"py", "go"} {
		other := []string{"go", "py"}[i]
		for _, c := range []struct {
			stages, check string
			told          bool
		}{{"prepare", "true docker compose ps", false}, {"prepare,execute", "true docker compose ps", true}, {"prepare,execute", "true", false}} {
			dir := printedTrial(t, say+"; echo x > out.txt", say+"; "+c.check, "true", "")
			trial, file := dir+"trial.toml", dir+"own/runs/a-r1/state.json"
			runCLI(t, which, dir, "run", trial, "--stages", c.stages)
			state := readJSON(file)
			own := "[" + filepath.Base(state["paths"].(map[string]any)["workspace"].(string)) + "]\n"
			delete(state, "compose_project") // as an older ajx left it
			delete(state, "own_compose_worker")
			data, _ := json.Marshal(state)
			put(t, file, string(data))
			said := map[string]string{}
			for _, args := range [][]string{{"validate", trial}, {"doctor", trial, "--offline"}, {"run", trial, "--no-synthesis"}, {"validate", trial}} {
				r := runCLI(t, other, dir, args...)
				line := regexp.MustCompile(`a-r1: an older ajx ran its worker .*`).FindAllString(r.stdout+r.stderr, -1)
				after := args[0] == "validate" && said["run"] != "" // its checks are made
				if want := c.told && !after; len(line) != map[bool]int{true: 1}[want] || want && !strings.HasPrefix(line[0], told) {
					t.Errorf("%s then %s %v %+v: %q\n%s", which, other, args[0], c, line, r.stdout+r.stderr)
				}
				said[args[0]] = args[0] + strings.Join(line, "")
			}
			want := own + own
			if c.stages != "prepare" {
				want = own + "[]\n"
			}
			if data, _ := os.ReadFile(dir + "names"); string(data) != want {
				t.Errorf("%s then %s %+v: the worker and the check had %q, want %q", which, other, c, data, want)
			}
		}
	}
}
