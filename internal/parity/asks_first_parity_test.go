package parity

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/testenv"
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
	for _, words := range []string{"works on your own data", "empties your own local", "`mlflow gc` deletes them", "may change or delete files there", "real things outside it", "a stop script that reads it"} {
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

// TestParityComposeNameInCode: a name that stands only in code asks while docker has a stack of that name that no attempt made.
func TestParityComposeNameInCode(t *testing.T) {
	dir := printedTrial(t, "true", "true", "true", "")
	bin := dir + "bin/"
	put(t, bin+"docker", "#!/bin/sh\necho \"$1\" >> "+bin+"calls\n[ -f "+bin+"slow ] && exec sleep 30\ncase \"$1 $2\" in\n*inspect*) echo \"shop $(cat "+bin+"made)\";;\nvolume*) cat "+bin+"volumes;;\n*) cat "+bin+"containers;;\nesac\n")
	if err := os.Chmod(bin+"docker", 0o755); err != nil {
		t.Fatal(err)
	}
	path := "PATH=" + bin + ":" + fakeBin + ":" + testenv.SystemPath()
	const mine, volume, py = "shop /home/me/shop\n", "shop shop_db\n", "run(['docker', 'compose', '-p', 'shop', 'down', '-v'])\n"
	put(t, dir+"own-before/runs/a-r1/state.json", `{"stages": {"prepare": {"status": "done", "started_at": "2026-01-02T10:00:00.700Z", "at": "2026-01-02T10:00:05.000Z"}, "execute": {"status": "done", "at": "2026-01-02T10:30:00.000Z"}, "render": {"status": "done", "started_at": "2026-01-05T10:00:00.000Z", "at": "2026-01-05T10:00:01.000Z"}, "teardown": {"status": "done", "started_at": "2026-01-06T10:00:00.000Z", "at": "2026-01-06T10:00:01.000Z"}}}`) // a report and a cleanup that came later
	for _, c := range []struct{ file, text, containers, volumes, made, asks string }{
		{"tasks.py", py, mine, "", "", "shop (tasks.py)"}, {"tasks.py", py, "", volume, "2026-01-01T10:00:00Z", "shop (tasks.py)"}, {"tasks.py", py, "", "", "", ""},
		{"tasks.py", py, "other /home/me/o\n", "other other_db\n", "", ""},
		// what an attempt made is not the person's; what was there before, and what came between, is
		{"tasks.py", py, "shop /tmp/0123456789/abcdef0123/app\n", "", "", ""}, {"tasks.py", py, "shop /tmp/0123456789\n", volume, "2026-01-02T12:00:00+02:00", ""},
		{"tasks.py", py, "shop /tmp/0123456789\n", volume, "2026-01-02T09:59:59Z", "shop (tasks.py)"}, {"tasks.py", py, "", volume, "2026-01-02T11:00:00Z", "shop (tasks.py)"},
		{"reset.js", "execa('docker-compose', [\n  '-p',\n  'shop',\n  'down'])\n", mine, "", "", "shop (reset.js)"}, {"Rakefile.rb", "sh \"docker compose --project-name=shop down\"\n", mine, "", "", "shop (Rakefile.rb)"},
		{"Procfile.dev", "db: docker compose -f a.yml -p shop up\n", mine, "", "", "shop (Procfile.dev)"}, {"build.gradle", "environment 'COMPOSE_PROJECT_NAME', 'shop'\n", mine, "", "", "shop (build.gradle)"},
		{"a/b/c/d/reset.sh", "export COMPOSE_PROJECT_NAME=shop\n", mine, "", "", "shop (a/b/c/d/reset.sh)"}, {"r.py", "os.environ[\"COMPOSE_PROJECT_NAME\"] = \"shop\"\n", mine, "", "", "shop (r.py)"},
		{"r.py", "DockerClient(compose_project_name='shop')  # COMPOSE\n", mine, "", "", "shop (r.py)"},
		{"m.rs", "Command::new(\"docker\").arg(\"compose\")\n    .arg(\"-p\")\n    .arg(\"shop\")\n", mine, "", "", "shop (m.rs)"}, {"r.js", "execSync(\"docker compose -p \\\"shop\\\" down -v\")\n", mine, "", "", "shop (r.js)"},
		{"r.py", "run('docker compose '\n    '-p shop '\n    'down')\n", mine, "", "", "shop (r.py)"}, {"r.ps1", "docker compose `\n  -p shop down\n", mine, "", "", "shop (r.ps1)"}, {"b.kts", "environment(mapOf(\"COMPOSE_PROJECT_NAME\" to \"shop\"))\n", mine, "", "", "shop (b.kts)"},
		{"a/b/c/d/x.yaml", "args:\n  - compose\n  - -p\n  - shop\n", mine, "", "", "shop (a/b/c/d/x.yaml)"}, {"r.js", "[['docker compose pull'], ['docker compose -p shop down']]\n", mine, "", "", "shop (r.js)"},
		{"r.go", "os.Setenv(\"COMPOSE_PROJECT_NAME\", \"shop\")\n", mine, "", "", "shop (r.go)"}, {"r.rs", "cmd.env(\"COMPOSE_PROJECT_NAME\", \"shop\")\n", mine, "", "", "shop (r.rs)"}, {"r.py", "DC = 'docker compose'\nrun(f'{DC} -p shop down')\n", mine, "", "", "shop (r.py)"},
		{"r.py", "DC = '" + strings.Repeat("\u0130", 90) + "compose -p shop'  # compose\n", mine, "", "", "shop (r.py)"},
		// a default that is not used, a comparison, an option of what runs in the container
		{"r.py", "os.environ.get('COMPOSE_PROJECT_NAME', 'shop')\n", mine, "", "", ""}, {"r.rb", "ENV.fetch(\"COMPOSE_PROJECT_NAME\", \"shop\")\nx if ENV['COMPOSE_PROJECT_NAME'] == 'shop'\n", mine, "", "", ""},
		{"d.js", "import { compose } from 'redux'\nrun('wrangler pages deploy dist --project-name shop')\n", mine, "", "", ""}, {"r.js", "sh('docker compose exec db mysql -u root -p shop')\nsh(['docker compose up -d',\n'mkdir -p shop'])\n", mine, "", "", ""},
		{"r.js", "sh('docker compose -p shop' + id)\nenv = {COMPOSE_PROJECT_NAME: 'shop' + process.pid}\n", mine, "", "", ""}, {"r.rb", "sh \"docker compose -p shop#{id} up\"\n", mine, "", "", ""},
		// not the whole name, a comment, another option, or no code
		{"r.ts", "execSync(`docker compose -p shop-${id} up`); x(`docker compose -p ${shop} up`)\n", mine, "", "", ""}, {"r.py", "# docker compose -p shop down\n", mine, "", "", ""},
		{"r.py", "run('docker compose up -d')\nrun('mkdir -p shop')\n", mine, "", "", ""}, {"USE.md", "docker compose -p shop down\n", mine, "", "", ""}, {"p.js", "wrangler('--project-name', 'shop')\n", mine, "", "", ""},
	} {
		put(t, dir+"fixture/"+c.file, c.text)
		for name, text := range map[string]string{"containers": c.containers, "volumes": c.volumes, "made": c.made} {
			put(t, bin+name, text)
		}
		var said [2]string
		for i, which := range []string{"py", "go"} {
			said[i] = strings.Join(marked(t, which, dir, true, path), "\n")
			if c.asks == "" && said[i] != "" || !strings.Contains(said[i], c.asks) {
				t.Errorf("%s %q: asks %q", which, c, said[i])
			}
		}
		diff(t, c.file, said[0], said[1])
		_ = os.Remove(dir + "fixture/" + c.file)
	}
	_ = os.Remove(bin + "calls")
	for _, which := range []string{"py", "go"} { // no name, no question to docker; one that is silent holds nothing up, and is no "none"; one that does not run is
		put(t, dir+"fixture/tasks.py", "run('docker compose up')\n")
		if said := marked(t, which, dir, true, path); len(said) > 0 || readFile(bin+"calls") != "" {
			t.Errorf("%s asked docker without a name: %q", which, said)
		}
		put(t, dir+"fixture/tasks.py", py)
		put(t, bin+"slow", "")
		began := time.Now()
		if said := marked(t, which, dir, true, path); len(said) != 1 || !strings.Contains(said[0], "docker did not answer in two seconds") || !strings.Contains(said[0], "is there: look at tasks.py. ") || strings.Contains(said[0], "shop") || time.Since(began) > 12*time.Second {
			t.Errorf("%s with a silent docker: %q after %s", which, said, time.Since(began))
		}
		_ = os.Rename(bin+"docker", bin+"kept")
		put(t, bin+"docker", "#!/bin/sh\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
		_ = os.Chmod(bin+"docker", 0o755)
		if said := marked(t, which, dir, true, path); len(said) > 0 {
			t.Errorf("%s with a docker that does not run: %q", which, said)
		}
		_ = os.Rename(bin+"kept", bin+"docker")
		_, _ = os.Remove(bin+"slow"), os.Remove(bin+"calls")
	}
}

// TestParityWhoseStackIsIt: a cleanup that was owed starts no command while docker has something that its texts name and that
// the attempt may not have made. Its own is cleaned up with no word.
func TestParityWhoseStackIsIt(t *testing.T) {
	const theirs, script, plain = "shop /home/me/shop\t2099-01-01 10:00:00 +0000 UTC\tshop-db-1\n", "echo docker compose -p shop down -v >> HERE/saw\n", "echo ran >> HERE/saw\n"
	const before = "shop /home/me/shop\t2020-01-01 10:00:00 +0000 UTC\tshop-db-1\n"
	for _, c := range []struct{ name, file, text, teardown, containers, volume, held string }{
		{"theirs", "tasks.py", "run('docker compose -p shop down -v')\n", "sh reset.sh", theirs, "", "compose project shop (tasks.py)"},
		{"in a script", "reset.sh", script, "sh reset.sh", before, "", "compose project shop (reset.sh)"},
		{"their volume", "reset.sh", script, "sh reset.sh", "", "2099-01-01T10:00:00Z", "compose project shop (reset.sh)"},
		{"a volume from before", "reset.sh", script, "sh reset.sh", "shop /tmp/0123456789\n", "2020-01-01T10:00:00Z", "compose project shop (reset.sh)"},
		{"the attempt's", "reset.sh", script, "sh reset.sh", "shop /tmp/0123456789\n", "now", ""},
		{"nothing there", "reset.sh", script, "sh reset.sh", "", "", ""},
		{"a plain command gets the attempt's name", "tasks.py", "run('docker compose -p shop down -v')\n", "echo ran >> HERE/saw", theirs, "", ""},
		{"a busy docker", "reset.sh", script, "sh reset.sh", "slow", "", "silent"},
		{"in a variable", "Makefile", "P := shop\ndown:\n\tdocker compose -p $(P) down -v\n", "sh reset.sh", theirs, "", "compose project shop (Makefile)"},
		{"another project", "Makefile", "P := shopping\ndown:\n\tdocker compose -p $(P) down -v\n", "sh reset.sh", theirs, "", ""},
		{"a container by its name", "tasks.py", "", "docker rm -f shop-db-1 || true; echo ran >> HERE/saw", theirs, "", "container shop-db-1 (a teardown command)"},
		{"their volume by its name", "tasks.py", "", "docker volume rm shop_db || true; echo ran >> HERE/saw", "", "2099-01-01T10:00:00Z", "volume shop_db (a teardown command)"},
		{"the attempt's by its name", "tasks.py", "", "docker volume rm shop_db || true; echo ran >> HERE/saw", "", "now", ""},
		{"a compose file beside the trial file", "reset.sh", script, "sh reset.sh", "shop HERE\tworked +0000 UTC\tshop-db-1\n", "", ""},
		{"docker fails", "reset.sh", script, "sh reset.sh", "broken", "", "silent"},
		{"docker is off", "reset.sh", script, "sh reset.sh", "broken off", "", ""},
		{"compose file above the trial", "reset.sh", script, "sh reset.sh", "shop HERE/../infra\tworked +0000 UTC\tshop-db-1\n", "", ""},
		{"in [env]", "tasks.py", "", "docker rm -f $SHOP_DB || true; echo ran >> HERE/saw", theirs, "", "container shop-db-1 ([env])"},
		{"in a setup command", "tasks.py", "", "echo ran >> HERE/saw; docker ps -aq --filter name=nothing | xargs true", theirs, "", "container shop-db-1 (a setup command)"},
		{"only root may ask", "reset.sh", "sudo docker ps; true\n" + script, "sh reset.sh", "broken off denied", "", "silent"},
		{"no fixture_dir", "reset.sh", script, "echo docker compose -p shop down -v >> HERE/saw; true $PWD", "shop HERE/infra\tworked +0000 UTC\tshop-db-1\n", "", ""},
		{"docker is off, and sudo is used", "reset.sh", "sudo docker ps; true\n" + script, "sh reset.sh", "broken off", "", ""},
		{"in the project, while the attempt ran", "reset.sh", script, "sh reset.sh", "shop HERE/fixture\tworked +0000 UTC\tshop-db-1\n", "", "compose project shop (reset.sh)"},
		{"in .env, since", ".env", "COMPOSE_PROJECT_NAME=shop\n", "sh reset.sh", theirs, "", "compose project shop (.env)"},
		{"in .env, before", ".env", "COMPOSE_PROJECT_NAME=shop\n", "sh reset.sh", before, "", ""},
		{"in a compose file", "compose.yaml", "name: shop\nservices:\n  db:\n    image: pg\n", "sh reset.sh", theirs, "", "compose project shop (compose.yaml)"},
	} {
		dir := printedTrial(t, "date -u +%Y-%m-%dT%H:%M:%SZ > HERE/bin/worked", "true", c.teardown, map[string]string{"in [env]": "[env]\nSHOP_DB = \"shop-db-1\"\n", "in a setup command": "[[setup]]\nrun = \"echo shop-db-1\"\n"}[c.name])
		if c.name == "no fixture_dir" { // the run starts in dir: that is no project
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "fixture_dir = \"fixture\"\n", "", 1))
		}
		bin := dir + "bin/"
		put(t, dir+"fixture/reset.sh", strings.ReplaceAll(plain, "HERE/", dir))
		put(t, dir+"fixture/"+c.file, strings.ReplaceAll(c.text, "HERE/", dir))
		volumes := ""
		if c.volume != "" {
			volumes = "shop shop_db\n"
		}
		put(t, bin+"volumes", volumes)
		put(t, bin+"docker", "#!/bin/sh\ngrep -q slow "+bin+"containers && exec sleep 30\ngrep -q denied "+bin+"containers && echo permission denied >&2\ngrep -q off "+bin+"containers && exit 1\ngrep -q broken "+bin+"containers && [ \"$1\" != version ] && exit 1\ncase \"$1 $2\" in\n*inspect*) echo \"shop $(cat "+bin+"made) shop_db\";;\nvolume*) cat "+bin+"volumes;;\nnetwork*) ;;\n*) cat "+bin+"containers;;\nesac\n")
		if err := os.Chmod(bin+"docker", 0o755); err != nil {
			t.Fatal(err)
		}
		path := "PATH=" + bin + ":" + fakeBin + ":" + testenv.SystemPath()
		var said [2]string
		for i, which := range []string{"py", "go"} {
			_, _ = os.RemoveAll(dir+"own"), os.Remove(dir+"saw")
			put(t, bin+"containers", "")
			first := runCLI(t, which, dir, "run", dir+"trial.toml", "--stages", "prepare,execute,verify")
			worked := strings.TrimSpace(strings.NewReplacer("T", " ", "Z", "").Replace(readFile(bin + "worked")))
			put(t, bin+"containers", strings.NewReplacer("HERE", strings.TrimSuffix(dir, "/"), "worked", worked).Replace(c.containers))
			put(t, bin+"made", strings.Replace(c.volume, "now", strings.TrimSpace(readFile(bin+"worked")), 1))
			r := runCLIEnv(t, which, dir, []string{path}, "run", dir+"trial.toml", "--stages", "teardown,render")
			out := r.stdout + r.stderr
			saw := readFile(dir + "saw")
			if held := strings.Contains(out, "and the cleanup can delete it: "+c.held+". Look") || c.held == "silent" && strings.Contains(out, "docker gave ajx no whole answer"); held != (c.held != "") || held == (saw != "") || held == (r.code == 0) {
				t.Errorf("%s %s: exit %d, %q\n%s\n%s", which, c.name, r.code, saw, first.stdout+first.stderr, out)
			}
			said[i] = regexp.MustCompile(`\d\d:\d\d:\d\d|-p [0-9a-f]{10}`).ReplaceAllString(strings.Join(regexp.MustCompile(`.* WARNING no \[\[tear.*`).FindAllString(out, -1), "\n"), "X")
		}
		diff(t, c.name, said[0], said[1])
	}
}

// marked are the lines of validate that ask, as a console is told.
func marked(t *testing.T, which, dir string, on bool, more ...string) []string {
	t.Helper()
	cmd := exec.Command(goBin, "validate", dir+"trial.toml")
	if which == "py" {
		cmd = exec.Command(python, "-I", root+"/skills/ajx/bin/ajx", "validate", dir+"trial.toml")
	}
	cmd.Dir, cmd.Env = dir, env(more...)
	if on {
		cmd.Env = append(cmd.Env, util.AsksEnv+"=1")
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
