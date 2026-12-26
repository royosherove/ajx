package parity

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// TestParityLinesThatAskFirst: what an attempt can change or stop of the person's is named to the console that runs the check, by
// the lines themselves, the same in both CLIs; what is only good to know is not.
func TestParityLinesThatAskFirst(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	project := realpath(dir) + "/fixture"
	put(t, dir+"fixture/compose.yaml", "name: shop\nservices:\n  db:\n    image: pg\nvolumes:\n  d:\n    name: shop_data\n")
	put(t, dir+"fixture/supabase/config.toml", "project_id = \"shop\"\n")
	put(t, dir+"fixture/mlflow.db", "SQLite format 3\x00 artifact_location artifact_uri \x00Default"+project+"/mlruns/0active\x01")
	put(t, dir+"fixture/config.ini", "root = "+project+"/data\n")
	put(t, dir+"fixture/.env", "DATABASE_URL=postgres://db.shop-prod.io/shop\n")
	note := ""
	for range 2 {
		server := exec.Command("sleep", "120")
		server.Dir = project
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
		note += strconv.Itoa(server.Process.Pid) + "\n"
	}
	put(t, dir+"fixture/.pids", note)
	asks := func(which string, on bool) []string { return marked(t, which, dir, on) }
	py, gov := asks("py", true), asks("go", true)
	if !slices.Equal(py, gov) {
		t.Errorf("Python %q\nGo     %q", py, gov)
	}
	for _, words := range []string{"works on your own data", "empties your own local", "`mlflow gc` deletes them", "may change it there", "real things outside it", "a stop script that reads it"} {
		if !strings.Contains(strings.Join(gov, "\n"), words) {
			t.Errorf("no line says %q: %q", words, gov)
		}
	}
	if strings.Contains(strings.Join(gov, "\n"), "project is fixed in") {
		t.Errorf("the name stands in a compose file only: %q", gov)
	}
	// A compose project with a fixed name asks when anything but compose files works with docker.
	dir = printedTrial(t, "true", "true", "true", "")
	put(t, dir+"fixture/compose.yaml", "services:\n  db:\n    image: pg\n")
	const env = "COMPOSE_PROJECT_NAME=shop\n"
	for _, c := range []struct {
		files map[string]string
		used  bool
	}{
		// nothing but compose files, or nothing that works with docker
		{map[string]string{".env": env}, false}, {map[string]string{"compose.override.yml": "name: shop\nservices:\n  db:\n    image: pg\n"}, false},
		{map[string]string{".env": env, "start.sh": "set -a; . ./.env\nnode .\n", "README.md": "docker compose up\n", "Dockerfile": "COPY docker/x /\n", ".gitignore": "docker\n"}, false},
		{map[string]string{".env": env, "composer.json": "{\"scripts\": {\"x\": \"composer install\"}}\n", "app.py": "import os\n"}, false},
		// no fixed name of the person's
		{map[string]string{".env": "PORT=1\n", "reset.sh": ". ./.env\nsudo apt install docker-compose\ndocker compose down -v\n"}, false},
		{map[string]string{"docker/compose.yml": "services:\n  db:\n    image: pg\n", "Makefile": "include .env\nup:\n\tdocker compose -f docker/compose.yml up\n\tsudo apt install docker-compose\n"}, false},
		{map[string]string{".github/workflows/ci.yml": "x:\n  run: docker compose -p shop down -v\n", "Makefile": "up:\n\tsudo docker compose up\n"}, false},
		{map[string]string{"old/.env": env, "Makefile": "up:\n\tdocker compose up\n"}, false},
		{map[string]string{"dev.yml": "services:\n  db:\n    image: pg\n    environment:\n      COMPOSE_PROJECT_NAME: ${COMPOSE_PROJECT_NAME}\n", "Makefile": "up:\n\tdocker compose up\n"}, false},
		{map[string]string{"azure-pipelines/ci.yml": "x: docker compose -p ci up\n", "buildspec.yml": "x: docker compose -p ci up\n", "Makefile": "up:\n\tdocker compose up\n"}, false},
		{map[string]string{"app.py": "import docker\nparser.add_argument('-p')\n"}, false},
		{map[string]string{"test/setup.ts": "execSync(`docker compose -p ${project} up -d`)\n", "env.d.ts": "// docker\ninterface Env { COMPOSE_PROJECT_NAME: string }\n"}, false},
		// a name that something can use
		{map[string]string{"Makefile": "up:\n\tCOMPOSE_PROJECT_NAME=shop docker compose up\n"}, true}, {map[string]string{"Taskfile.yml": "tasks:\n  down: docker compose -p shop down -v\n"}, true},
		{map[string]string{"lefthook.yml": "pre-push:\n  run: docker compose -p shop down -v\n"}, true}, {map[string]string{"tox.ini": "commands = docker compose -p shop down\n"}, true},
		{map[string]string{".env": env, "reset.sh": "set -a; . ./.env\ndocker compose down -v\n"}, true},
		{map[string]string{".env": env, "Makefile": "ifneq (,$(wildcard ./.env))\n    include .env\n    export\nendif\ndown:\n\tdocker compose down -v\n"}, true},
		{map[string]string{".env": env, "package.json": "{\"scripts\": {\"down\": \"dotenv -o -- docker compose down -v\"}}\n"}, true},
		{map[string]string{".env": env, "tools/reset.py": "subprocess.run([\"docker\", \"compose\", \"down\"])\n"}, true},
		{map[string]string{".env": env, "bin/dev": "./vendor/bin/sail down -v\n"}, true},
		{map[string]string{"old/.env": env, "Makefile": "down:\n\t. old/.env && docker compose down\n"}, true},
		{map[string]string{"compose.override.yml": "name: shop\nservices:\n  db:\n    image: pg\n", "reset.sh": "sudo docker compose down -v\n"}, true},
		{map[string]string{"docker/compose.yml": "services:\n  db:\n    image: pg\n", "reset.sh": "cd docker && sudo -n docker compose down -v\n"}, true},
		{map[string]string{".env": env, "packages/api/scripts/db/reset.sh": "docker compose down -v\n"}, true}, {map[string]string{".env": env, "Procfile.dev": "db: docker compose up\n"}, true}, {map[string]string{".env": env, "scripts/reset.local": ". ./.env\ndocker compose down -v\n"}, true},
		{map[string]string{".env": env, "build.gradle": "exec { commandLine 'docker', 'compose', 'down' }\n"}, true}, {map[string]string{".env": env, ".justfile": "set dotenv-override\ndown:\n  docker compose down\n"}, true},
		{map[string]string{"infra/.env": env, "Makefile": "x:\n\tdocker build .\n", "r.py": "load_dotenv('infra/.env')\nrun('docker compose down')\n"}, true},
		{map[string]string{"backend/.env": env, "reset.py": "load_dotenv('backend/.env', override=True)\nrun('docker compose down')\n"}, true},
		{map[string]string{"docker/compose.yml": "services:\n  db:\n    image: pg\n", "reset.sh": "sudo --user app DOCKER_BUILDKIT=1 \\\n  docker compose -f docker/compose.yml down -v\n"}, true},
	} {
		for file, text := range c.files {
			put(t, dir+"fixture/"+file, text)
		}
		for _, which := range []string{"py", "go"} {
			if more := asks(which, true); strings.Contains(strings.Join(more, "\n"), "project is fixed in") != c.used {
				t.Errorf("%s %q: asks %q", which, c.files, more)
			}
			if none := asks(which, false); len(none) > 0 {
				t.Errorf("%s tells it without a console: %q", which, none)
			}
		}
		for file := range c.files {
			_ = os.Remove(dir + "fixture/" + file)
		}
	} // The commands of the trial: plain ones do nothing with the name in .env, others can.
	for run, used := range map[string]bool{"docker compose up -d && until curl -s localhost:1; do sleep 1; done": false, "npm test": false, "docker compose up -d >/dev/null 2>&1": false, "echo hi & sudo docker compose down -v": true, "test -z \"$(sudo docker compose down -v)\"": true, "sh $AJX_TRIAL_DIR/other.sh": true, "docker compose down -v": false,
		". ./.env && docker compose down -v": true, "sudo docker compose down": true, "sh $AJX_TRIAL_DIR/reset.sh": true, "docker compose -p shop down": true} {
		dir := printedTrial(t, "true", run, "true", "")
		put(t, dir+"fixture/.env", env)
		put(t, dir+"reset.sh", ". ./.env\ndocker compose down -v\n")
		put(t, dir+"other.sh", "docker compose -p shop down -v\n")
		var said [2]string
		for i, which := range []string{"py", "go"} {
			said[i] = strings.Join(marked(t, which, dir, true), "\n")
			if strings.Contains(said[i], "project is fixed in") != used {
				t.Errorf("%s %q: asks %q", which, run, said[i])
			}
		}
		diff(t, run, said[0], said[1])
	}
}

// marked are the lines of validate that ask, as a console is told.
func marked(t *testing.T, which, dir string, on bool) []string {
	t.Helper()
	cmd := exec.Command(goBin, "validate", dir+"trial.toml")
	if which == "py" {
		cmd = exec.Command(python, "-I", root+"/skills/ajx/bin/ajx", "validate", dir+"trial.toml")
	}
	cmd.Dir, cmd.Env = dir, env()
	if on {
		cmd.Env = env(util.AsksEnv + "=1")
	}
	var out, said strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil || strings.Contains(out.String(), "ASKS") {
		t.Fatalf("%s %v\n%s%s", which, err, out.String(), said.String())
	}
	_, marked := util.TakeAsks(said.String())
	for _, line := range marked { // the console finds the printed line by it
		if !strings.Contains(out.String(), line) {
			t.Errorf("%s did not print %q", which, line)
		}
	}
	return marked
}
