package parity

import (
	"cmp"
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

// TestParityFixedComposeName: a name that is fixed in the starting files or in a command is told, however a command would drop ajx's.
func TestParityFixedComposeName(t *testing.T) {
	const web, env = "services: {web: {image: x}}\n", "COMPOSE_PROJECT_NAME=shop\n"
	for _, c := range []struct{ file, text, teardown, more, told string }{
		{"compose.yml", "name: shop\n" + web, "make down", "", "compose.yml"}, {"stack.yaml", web + "\"name\": shop\n", "true", "", "stack.yaml"},
		{".env", env, "true", "", ".env"}, {"docker/.env.local", "export " + env, "true", "", "docker/.env.local"}, {"a/b/c/down.sh", env, "true", "", "a/b/c/down.sh"},
		{"Makefile", "P ?= shop\ndown:\n\tdocker compose -f x.yml -p $(P) down\n", "make down", "", "Makefile"}, {"down", "docker compose -p ${COMPOSE_PROJECT_NAME:-shop} down\n", "true", "", "down"},
		{"docker/compose.yml", web, "true", "", "docker/compose.yml"}, {"x", "\n", "docker compose --project-name shop down", "", "a command of the trial"},
		{"docker/compose.dev.yml", web, "true", "", "docker/compose.dev.yml"}, {"package.json", "{\"scripts\": {\"down\": \"docker compose -f a.yml --profile x -p shop down\"}}\n", "true", "", "package.json"},
		{"Makefile", "C = docker-compose\nDOCKER_COMPOSE = docker compose\ndown:\n\t$(DOCKER_COMPOSE) $(FLAGS) \\\n\t  -p shop down\n", "true", "", "Makefile"},
		{"run.sh", "docker compose \\\n" + strings.Repeat("  --verbose \\\n", 4000) + " up\ndocker compose " + strings.Repeat("--file c.yml ", 4000) + "up\ndocker compose " + strings.Repeat("-a $b ", 4000) + "up\n", "true", "", ""}, // no hang
		{".gitlab/ci/test.yml", "image: x\nservices:\n  - postgres:16\njob:\n  image: y\n", "true", "", ""}, {"deploy/render.yaml", "services:\n- type: web\n  image: x\n", "true", "", ""},
		{"docker/dev.yml", "services: # ours\n\n  # the web\n  web:\n    build: .\n", "true", "", "docker/dev.yml"},
		{"azure.yaml", "name: shop\nservices:\n  web:\n    project: ./web\n", "sudo --preserve-env=COMPOSE_PROJECT_NAME docker compose down; unset COMPOSE_PROJECT_NAME", "", ""},
		{"compose.yml", web, "sudo docker compose down -v", "", ""}, {".env", "# " + env + "PORT=1\n", "docker compose down", "", ""}, {"a/b/c/d/.env", env, "true", "", ""},
		{"ci.yml", "name: shop\njobs: {}\n", "docker compose exec web mkdir -p /x; docker compose run -p 80:80 web", "", ""}, {"README.md", env, "echo $COMPOSE_PROJECT_NAME", "", ""},
		{".env", env, "true", "[env]\nCOMPOSE_PROJECT_NAME = \"\"\n", ""}, {".env", env, "true", "[env]\nCOMPOSE_PROJECT_NAME = \"mine\"\n", ".env"},
	} {
		dir := printedTrial(t, "true", "true", c.teardown, c.more)
		put(t, dir+"fixture/"+c.file, c.text)
		for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--dry-run"}} {
			var said [2]string
			for i, which := range []string{"py", "go"} {
				r := runCLI(t, which, dir, append(args, dir+"trial.toml")...)
				said[i] = strings.Join(regexp.MustCompile(`cell a: the name of a docker compose project is fixed in .*`).FindAllString(r.stdout+r.stderr, -1), "\n")
				if c.told == "" && said[i] != "" || c.told != "" && !strings.Contains(said[i], "fixed in "+c.told+". Every") || strings.Contains(said[i], "shop") ||
					c.told != "" && strings.Contains(said[i], "needs your running stack") != (c.more == "") {
					t.Errorf("%s %v %+v: %q\n%s", which, args, c, said[i], r.stderr)
				}
			}
			diff(t, c.file, said[0], said[1])
		}
	}
}

// TestParityVolumeOfThePerson: a volume with one name for every project is told, unless the name of the project is in it.
func TestParityVolumeOfThePerson(t *testing.T) {
	const web = "services:\n  web:\n    image: x\n    volumes: [\"data:/d\"]\n"
	for volumes, told := range map[string]bool{
		"volumes:\n  data:\n    name: shop_pgdata\n": true, "volumes: {data: {name: shop_pgdata}}\n": true, "volumes:\n  data:\n    external: true\n": true,
		"volumes:\n  a:\n\n  # ours\n  data:\n    external:\n      name: shop\n": true, "volumes:\n  data:\n    name: ${COMPOSE_PROJECT_NAME}_pgdata\n": false,
		"volumes:\n  data:\n    name: \"${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}shop_pgdata\"\n":                                        false,
		"volumes:\n  data:\n    name: \"${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}shop_pgdata\"\n    external: \"${OWN_VOLUME:-true}\"\n": false,
		"volumes:\n  data:\n    external: \"${OWN_VOLUME:-true}\"\n":                                                                      true, "volumes:\n  data:\n    name: shop_external\n": true,
		"volumes:\n  data: {external: {name: shop}}\n": true, "volumes:\n  a:\n    name: shop\n  b:\n    external: true\n": true,
		"volumes:\n  data:\n    name: ${V:-shop}\n  b:\n": true, "volumes:\n  data:\nnetworks:\n  default:\n    name: shop\n    external: true\n": false,
		"volumes:\n  data:\n    external: false\n": false, "volumes:\n  data:\n    labels:\n      name: shop # label\n    name: shop # label\n": true, "": false, "volumes:\n  data:\n    external: \"True\"\n": true,
		"volumes:\n  data:\n    name: shop  # was ${COMPOSE_PROJECT_NAME}_x\n": true, "volumes:\n  data:  # name: shop\n  db-name:\n    labels: {com.x.name: shop}\n": false,
		"volumes: {a: {name: \"${COMPOSE_PROJECT_NAME}_a\"}, b: {name: shop}}\n": true, "volumes: {a: {name: \"${COMPOSE_PROJECT_NAME}_a\"}}\n": false,
	} {
		dir := printedTrial(t, "true", "true", "true", "")
		put(t, dir+"fixture/compose.yml", web+volumes)
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = strings.Join(regexp.MustCompile(`cell a: a docker volume has a name of its own in compose.yml.*`).FindAllString(r.stdout+r.stderr, -1), "\n")
			if r.code != 0 || (said[i] != "") != told || told && !strings.Contains(said[i], `write name: "${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}`+cmp.Or(regexp.MustCompile(`shop\w*`).FindString(strings.NewReplacer("${V:-shop}", "", "shop # label", "").Replace(volumes)), "<its name, or its key if it has none>")+`"`+map[bool]string{true: `. In place of its external: write external: "${OWN_VOLUME:-true}", and set OWN_VOLUME = "false" under [env] of trial.toml, not in .env`}[strings.Contains(volumes, "external:")]+". The same") {
				t.Errorf("%s %q: %q\n%s", which, volumes, said[i], r.stderr)
			}
		}
		diff(t, volumes, said[0], said[1])
		put(t, dir+"fixture/compose.yml", web+"volumes:\n  data:\n")
		put(t, dir+"fixture/values.yaml", volumes)                                                   // of another tool
		put(t, dir+"fixture/odd.yml", web+"volumes:\n  a:\n    name: "+strings.Repeat("${", 100000)) // no hang
		put(t, dir+"fixture/docker-compose.prod.yml", "services:\n  web:\n    restart: always\n"+volumes)
		for _, which := range []string{"py", "go"} {
			if r := runCLI(t, which, dir, "validate", dir+"trial.toml"); strings.Contains(r.stdout, "name of its own in docker-compose.prod.yml, odd.yml, so") != told || strings.Contains(r.stdout, "values.yaml") {
				t.Errorf("%s: an override file with %q: %s", which, volumes, r.stdout)
			}
		}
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
