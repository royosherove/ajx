package parity

import (
	"regexp"
	"strings"
	"testing"
)

// TestParityLocalThingsOfThePerson: a command of the project that works on one local thing whatever folder it runs in is told before
// the start: the stack of a Supabase project_id, a container or a volume of `docker run`. Text and names of the attempt's own are not.
func TestParityLocalThingsOfThePerson(t *testing.T) {
	const config, stack = "supabase/config.toml", "the local Supabase stack has one name in every folder (supabase/config.toml), so"
	const start = "docker rm -f shop-db\ndocker run -d --name shop-db -v shop_data:/d postgres\n"
	const both = "(container shop-db, volume shop_data), so"
	for _, c := range []struct{ file, text, more, told string }{
		{config, "# project_id = \"old\"\nproject_id = \"shop\"\n[db]\nport = 1\n", "", stack}, {"web/" + config, "project_id=\"shop\"\n", "", "(web/supabase/config.toml), so"},
		{"a/b/c/" + config, "project_id=\"shop\"\n", "", "(a/b/c/supabase/config.toml), so"}, {"a/b/c/d/e/f/g/h/supabase/config.json", "{\"project_id\": \"shop\"}", "", "/project_id/s/\\\"shop\\\"/\\\"ajx-$AJX_RUN_TOKEN\\\"/\" a/b/c/d/e/f/g/h/supabase/config.json'"},
		{config, "project_id = \"shop\"\n", "", `sed -i.bak "/project_id/s/\"shop\"/\"ajx-$AJX_RUN_TOKEN\"/" supabase/config.toml`},
		{config, "project_id = 'shop'\n", "", `\"<its project_id>\"`}, {config, "# project_id = \"shop\"\n[remotes.x]\nproject_id = \"y\"\n", "", ""},
		{"supabase/config.jsonc", "{\n  // \"project_id\": \"old\",\n  \"auth\": {\"x\": {\"project_id\": \"no\"}},\n  \"project_id\": \"shop\"\n}\n", "", `\"shop\"`},
		{"supabase/config.json", "{\"auth\": {\"project_id\": \"no\"}}", "", ""}, {"supabase/config.json", "{\"project_id\": \"shop\"}", "", "(supabase/config.json), so"},
		{config, "project_id = \"env(COMPOSE_PROJECT_NAME)\"\n", "", ""}, {config, "project_id = \"env(SB)\"\n", "[env]\nSB = \"mine\"\n", ""},
		{config, "project_id = \"shop\"\n[experimental.stack]\nenabled = true\n", "", ""}, {"config.toml", "project_id = \"shop\"\n", "", ""},
		{config, "project_id = \"shop\"\n", "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"ajx-$AJX_RUN_TOKEN\\\"/\" supabase/config.toml'\n", ""},

		{"db.sh", start, "", "docker commands in db.sh use one name in every folder " + both}, {"db.sh", start, "", "write ${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-} (in"},
		{"Makefile", "DB ?= shop-db\ndb:\n\t@docker rm -f $(DB)\n\t@docker run -d --name $(DB) \\\n\t  -v shop_data:/d postgres\n", "", both},
		{"Makefile", "db:\n\t-docker rm -f shop-db\n\tdocker run --name=shop-db x\n", "", "(in a Makefile $${AJX_RUN_TOKEN:+$$AJX_RUN_TOKEN-}) in front"},
		{"Makefile", "DB ?= shop-db\ndb:\n\tdocker rm -f $(DB)\n\tdocker run -d --name $(DB) postgres\n", "[env]\nDB = \"mine\"\n", ""},
		{"package.json", "{\"scripts\": {\"db\": \"docker rm -f shop-db; docker run -d --name \\\"shop-db\\\" -v shop_data:/d postgres\"}}\n", "", both},
		{"db", "NAME=\"shop-db\"\nif x; then sudo podman container run -it --name \"${NAME}\" --mount type=volume,source=shop_data,target=/d postgres; fi\npodman stop $NAME\n", "", both},
		{"Taskfile.yml", "tasks:\n  db:\n    cmds:\n      - docker rm -f shop-db\n      - docker run --name shop-db x\n", "", "(container shop-db), so"},
		{"db.sh", "ID=$(docker run --rm -v shop_data:/d postgres)\n", "", "(volume shop_data), so"}, {"db.sh", "DOCKER=podman\n$DOCKER run -v shop_data:/d postgres\n", "", "(volume shop_data), so"},
		{"a/b/c/db.sh", start, "", "docker commands in a/b/c/db.sh"}, {"a/b/c/d/db.sh", start, "", ""}, {"README.md", start, "", ""}, {"db.py", start, "", ""}, {".github/workflows/ci.yml", start, "", ""},
		{"db.sh", "case $1 in\n  start) docker run -d --name shop-db -v shop_data:/d pg ;;\n  stop) docker rm -f shop-db ;;\nesac\n", "", both},
		{"justfile", "c := \"shop-db\"\ndb:\n    docker rm -f {{c}}\n    docker run --name {{ c }} -v shop_data:/d pg\n", "", both}, {"justfile", "db name:\n  docker rm -f {{name}}\n  docker run --name {{name}} pg\n", "", ""},
		{"Taskfile.yml", "vars:\n  DB: shop-db\ntasks:\n  db:\n    cmds:\n      - docker rm -f {{.DB}}\n      - docker run --name {{.DB}} -v shop_data:/d pg\n", "", both},
		{"db.sh", "sudo -u me /usr/bin/docker\trun -dv 'shop_data':/d pg\n", "", "(volume shop_data), so"},
		{"db.sh", "rm -rf shop-db; npm start shop-db; docker rm shop-db2\ndocker run --name shop-db pg\n", "", ""}, {"README", start, "", ""}, {"db.sh", "usage() { cat <<usage\n" + start + "usage\n}\n", "", ""},
		{config, "project_id = \"store\"\n", "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"x\\\"/\" supabase/config.toml'\n", stack},
		{config, "project_id = \"shop\"\n", "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"x\\\"/\" web/supabase/config.toml'\n", stack},
		{"db.sh", "docker run --rm curl -v http://web:80/x\ndocker run --rm -v cargo-registry:/r -v bundle:/b x\nssh h \"cd /x && docker run -v shop_data:/d pg\"\n", "", ""},
		{"Taskfile.yml", "tasks:\n  db: docker run -v shop_data:/d pg\n", "", "(volume shop_data), so"}, {"GNUmakefile", "DOCKER := $(shell command -v podman || command -v docker)\ndb:\n\t$(DOCKER) run -v shop_data:/d pg\n", "", "(volume shop_data), so"},
		{"Makefile", "db:\n\tdocker run --name shop-db pg\ndown:\n\t@for c in shop-db shop-redis; do docker rm -f $$c; done\n", "", "(container shop-db), so"},
		{"Makefile", "db:\n\tdocker rm -f ${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}shop-db\n\tdocker run --name ${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}shop-db pg\n", "", "(container shop-db), so"}, // one $: make drops it
		{"db.sh", "docker run --name shop-db postgres\n", "", ""}, // yours is there: it fails and changes nothing
		{"db.sh", "docker rm -f shop-db\ndocker run --rm --name shop-db postgres\n", "", ""},
		{"db.sh", "docker run --rm -v \"$PWD\":/a -v ./x:/b -v /c:/c -v ~/d:/d -v c:/e --mount type=bind,source=/f,target=/f x\n", "", ""},
		{"db.sh", "docker run --rm -v go-cache:/root/x -v mods:/go/pkg/mod x\n", "", ""},
		{"db.sh", "for N in $COMPOSE_PROJECT_NAME-db x-$AJX_RUN_TOKEN x-$$ $(basename \"$PWD\")-db $1; do docker rm -f $N; done\n" +
			"docker run --name $COMPOSE_PROJECT_NAME-db x\ndocker run --name x-$AJX_RUN_TOKEN x\ndocker run --name x-$$ x\ndocker run --name $(basename \"$PWD\")-db x\ndocker run --name $1 -v \"${1}_data\":/d x\n", "", ""},
		{"Makefile", "db:\n\tdocker rm -f shop-$$$$\n\tdocker run --name shop-$$$$ x\n", "", ""}, {"db.sh", strings.ReplaceAll(start, "shop", "${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}shop"), "", ""},
		{"Makefile", "db:\n" + strings.ReplaceAll("\t"+strings.ReplaceAll(start, "\n", "\n\t"), "shop", "$${AJX_RUN_TOKEN:+$$AJX_RUN_TOKEN-}shop") + "\n", "", ""},
		{"db.sh", "# docker run -v shop_data:/d x\ntrue # docker run -v shop_data:/d x\necho \"docker run -v shop_data:/d x\"\nlog 'docker run -v shop_data:/d x'\ncat <<EOF\n  docker run -v shop_data:/d x\nEOF\n" +
			"ssh h docker run -v shop_data:/d x\n", "", ""},
		{"db.sh", strings.Repeat("f() { docker rm $1; }\nf x\n", 9000), "", ""},                                                           // no hang
		{"db.sh", "docker run " + strings.Repeat("$( \"${a ", 20000) + "\n" + strings.Repeat("docker run --name $a <<x\n", 3000), "", ""}, // no hang
	} {
		dir := printedTrial(t, "true", "true", "true", c.more)
		put(t, dir+"fixture/"+c.file, c.text)
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = strings.Join(regexp.MustCompile(`cell a: .* (?:has|use) one name in every folder.*`).FindAllString(r.stdout+r.stderr, -1), "\n")
			if r.code != 0 || (said[i] != "") != (c.told != "") || !strings.Contains(said[i], c.told) || strings.Contains(said[i], "\n") {
				t.Errorf("%s %s %.300q: %q\n%s", which, c.file, c.text, said[i], r.stderr)
			}
		}
		diff(t, c.file, said[0], said[1])
	}
	// The project's own config is named first, with its cure, before those of examples.
	dir := printedTrial(t, "true", "true", "true", "")
	put(t, dir+"fixture/a/b/c/"+config, "project_id = \"x\"\n")
	put(t, dir+"fixture/"+config, "project_id = \"shop\"\n")
	for _, which := range []string{"py", "go"} {
		if r := runCLI(t, which, dir, "validate", dir+"trial.toml"); !strings.Contains(r.stdout+r.stderr, "(supabase/config.toml, a/b/c/supabase/config.toml), so") || !strings.Contains(r.stdout+r.stderr, `s/\"shop\"/`) {
			t.Errorf("%s: %s", which, r.stderr)
		}
	}
	// The files of a project work on each other's: all are named, and the cure in one of them is not enough.
	const cured = "${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}"
	for _, c := range []struct{ start, reset, told string }{
		{"docker run -d --name shop-db pg\n", "docker rm -f shop-db\n", "docker commands in start.sh, stop.sh use one name in every folder (container shop-db), so"},
		{"docker run -d --name shop-db pg\n", "docker rm -f $(docker ps -aq -f name=^shop-db$)\n", "(container shop-db), so"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker rm -f shop-db\n", "docker commands in stop.sh use one name in every folder (container or volume shop-db), so"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker volume rm shop_data\n", "(container or volume shop_data), so"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker rm -f \"" + cured + "shop-db\"; docker volume rm " + cured + "shop_data\n", ""},
		{"docker run -d --name shop-db pg\n", "docker rm -f shop-db2 my-shop-db\n", ""},
		{"NAME=shop-db\nVOL=shop_data\ndocker run -d --name " + cured + "$NAME -v \"" + cured + "\"$VOL:/d pg\n", "docker rm -f shop-db; docker volume rm shop_data\n", "(container or volume shop-db, container or volume shop_data), so"},
		{"NAME=shop-db\ndocker rm -f $NAME\ndocker run -d --name " + cured + "$NAME pg\n", "", "(container or volume shop-db), so"},
		{"docker run -d --name " + cured + "shop pg\n", "docker exec -it -e X=\"shop b\" -u shop " + cured + "shop psql -U shop shop\ndocker cp " + cured + "shop:/d ./b/shop\ndocker rm -f \"" + cured + "\"shop\n", ""},
		{"docker run -d --name app pg\n", "docker exec api app; docker cp app tmpc:/app; log 'docker stop app'; ssh h \"docker stop app\"\n", ""},
		{"docker run -d --name shop-db pg\n", "docker exec -u me shop-db psql\n", "(container shop-db), so"}, {"docker run -d --name shop-db pg\n", "docker cp a.sql shop-db:/d\n", "(container shop-db), so"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "drop() {\n  docker rm -f \"$1\"\n}\ndrop shop-db\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "drop() { docker volume rm \"$@\"; }\ndrop \"shop_data\"\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "for c in \"shop-db\" \"shop-redis\"; do\n  docker rm -f \"$c\"\ndone\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "ALL=\"shop-db shop-redis\"\nfor c in $ALL; do docker rm -f $c; done\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "ALL=(shop_data other)\nfor v in \"${ALL[@]}\"; do docker volume rm $v; done\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker volume ls -q -f name=shop_data | xargs docker volume rm\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker rm -f $(docker ps -aq --filter name=shop)\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "cat <<SQL | docker exec -i shop-db psql\nselect 1\nSQL\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "docker cp x \"shop-db\":/x\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "log() { echo \"$1\"; }\nlog \"docker stop shop-db\"\ndrop() { docker rm -f \"$1\"; }\ndrop \"" + cured + "shop-db\"\nfor c in " + cured + "shop-db; do docker stop $c; done\ndocker ps -q -f name=" + cured + "shop-db\n", ""},
		{"docker run --rm --name shop-db -v " + cured + "shop_data:/d pg\n", "docker exec shop-db psql\n", "(container shop-db), so"}, {"docker run --rm --name shop -v x-cache:/c -v $PWD:/d pg\n", "docker exec shop ls\n", ""},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "ALL=(\n  shop-db\n  shop-redis\n)\nfor c in \"${ALL[@]}\"; do\n  docker rm -f \"$c\"\ndone\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "function drop {\n  docker rm -f \"$1\"\n}\ndrop shop-db\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "drop()\n{\n  local n=\"$1\"\n  docker rm -f \"$n\"\n}\nif ! drop shop-db; then exit 1; fi\n", "docker commands in stop.sh use one name in every folder (container or volume shop"},
		{"docker run -d --name " + cured + "shop-db -v " + cured + "shop_data:/d pg\n", "drop() { docker rm -f \"" + cured + "$1\"; }\ndrop shop-db\nsql() { docker exec -i " + cured + "shop-db psql \"$@\"; }\nsql shop-db\n", ""},
		{"docker run -d --name shop-db pg\n", "for c in shop-db shop-redis; do docker rm -f $c; done\n", "(container shop-db), so"},
	} {
		dir := printedTrial(t, "true", "true", "true", "")
		put(t, dir+"fixture/start.sh", c.start)
		put(t, dir+"fixture/stop.sh", c.reset)
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = regexp.MustCompile(`cell a: docker commands .*`).FindString(r.stdout + r.stderr)
			if (said[i] != "") != (c.told != "") || !strings.Contains(said[i], c.told) {
				t.Errorf("%s %+v: %q\n%s", which, c, said[i], r.stderr)
			}
		}
		diff(t, c.reset, said[0], said[1])
	}
	// The new name goes when the file comes back from git. In a copy without .git nothing brings it back.
	const typed = "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"ajx-$AJX_RUN_TOKEN\\\"/\" supabase/config.toml'\n"
	for _, c := range []struct{ git, more, told string }{
		{"/.git/HEAD", "", "keeps its data. But the new name in supabase/config.toml holds only until"}, {"/.git/HEAD", typed, "cell a: the new name in supabase/config.toml holds only until"},
		{"/supabase/.git", typed, "a copy of the project without any .git in it and"},
		{"/a", typed, ""}, {"/a", typed + "[[setup]]\nrun = 'git init -q'\n", ""}, {"/a", "[[setup]]\nrun = 'git init -q'\n" + typed, "To be sure, write that [[setup]] before the one with `git init`."},
	} {
		dir := printedTrial(t, "true", "true", "true", c.more)
		put(t, dir+"fixture/"+config, "project_id = \"shop\"\n")
		put(t, dir+"fixture"+c.git, "ref: refs/heads/main\n")
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = regexp.MustCompile(`cell a: .*holds only until.*`).FindString(r.stdout + r.stderr)
			if (said[i] != "") != (c.told != "") || !strings.Contains(said[i], c.told) {
				t.Errorf("%s %+v: %q\n%s", which, c, said[i], r.stdout+r.stderr)
			}
		}
		diff(t, c.more, said[0], said[1])
	}
	// One line, with that of a compose volume, in each command that comes before a start.
	dir = printedTrial(t, "true", "true", "true", "")
	put(t, dir+"fixture/compose.yml", "services:\n  web:\n    image: x\nvolumes:\n  data:\n    name: shop_pgdata\n")
	put(t, dir+"fixture/"+config, "project_id = \"shop\"\n")
	put(t, dir+"fixture/db.sh", start)
	for _, args := range [][]string{{"validate"}, {"doctor", "--offline"}, {"run", "--dry-run"}} {
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, append(args, dir+"trial.toml")...)
			lines := regexp.MustCompile(`cell a: .*(?:shop_pgdata|Supabase|docker commands).*`).FindAllString(r.stdout+r.stderr, -1)
			said[i] = strings.Join(lines, "\n")
			if len(lines) != 1 || !regexp.MustCompile(`a docker volume has .* Also, the local Supabase .* Also, docker commands in db\.sh `).MatchString(said[i]) {
				t.Errorf("%s %v: %q\n%s", which, args, said[i], r.stderr)
			}
		}
		diff(t, args[0], said[0], said[1])
	}
}
