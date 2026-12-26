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
	asks := func(which string, on bool) []string {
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
	// A compose project with a fixed name asks when something can use that name in place of the one that ajx gives.
	const env = "COMPOSE_PROJECT_NAME=shop\n"
	for _, c := range []struct {
		files map[string]string
		used  bool
	}{
		{map[string]string{"Makefile": "up:\n\tCOMPOSE_PROJECT_NAME=shop docker compose up\n"}, true},
		{map[string]string{"lefthook.yml": "pre-push:\n  run: docker compose -p shop down -v\n"}, true},
		{map[string]string{".github/workflows/ci.yml": "x:\n  run: docker compose -p shop down -v\n"}, false},
		{map[string]string{".env": env}, false}, {map[string]string{".env": env, "reset.sh": "docker compose --env-file .env down\n"}, false},
		{map[string]string{".env": env, "reset.sh": "set -a; . ./.env\ndocker compose down -v\n"}, true},
		{map[string]string{"docker/.env.local": env, "reset.sh": "source \"docker/.env.local\"\n"}, true},
		{map[string]string{".env": env, "Makefile": "-include .env\nexport\n"}, true},
		{map[string]string{".env": env, "Makefile": "ifneq (,$(wildcard ./.env))\n    include .env\n    export\nendif\n"}, true},
		{map[string]string{".env": env, "Makefile": "ENV ?= .env\ninclude $(ENV)\n"}, true},
		{map[string]string{".env": env, "reset.sh": "export $(grep -v '^#' .env | xargs)\n"}, true},
		{map[string]string{".env": env, "reset.sh": "source \"$(dirname \"$0\")/.env\"\n"}, true},
		{map[string]string{".env": env, "reset.sh": "if [ -f .env ]; then source \"$DIR\"/.env; fi\n"}, true},
		{map[string]string{".env": env, "package.json": "{\"scripts\": {\"x\": \". ./.env && docker compose up\"}}\n"}, true},
		{map[string]string{".env": env, "reset.sh": "source \"$(cd \"$(dirname \"${BASH_SOURCE[0]}\")\" && pwd)/.env\"\n"}, true},
		{map[string]string{".env": env, "reset.sh": "sudo docker compose down -v\n"}, true},
		{map[string]string{".env": env, "reset.sh": "sudo -E docker compose down -v\n"}, false},
		{map[string]string{".env": env, "reset.sh": "unset COMPOSE_PROJECT_NAME\ndocker compose down -v\n"}, true},
		{map[string]string{".env": env, "Makefile": "reset:\n\texport $$(cat .env | xargs) && docker compose down -v\n"}, true},
		{map[string]string{".env": env, "reset.sh": "source backend/.env\n"}, false},
		{map[string]string{".env": env, "reset.sh": "cp .env.example .env\necho \"Now run: source .env\"\n. .venv/bin/activate\ntar czf x . --exclude=.env\nsource .envrc\n"}, false},
		{map[string]string{".env": env, ".github/workflows/ci.yml": "x:\n  run: source .env\n"}, false},
		{map[string]string{"lefthook.yml": "x:\n  run: docker compose -p \"$COMPOSE_PROJECT_NAME\" up\n"}, false},
		{map[string]string{"up.sh": "docker compose -p \"${COMPOSE_PROJECT_NAME:-shop}\" up\n"}, false},
		{map[string]string{"up.sh": "docker compose --env-file=.env.dev run -p 80:80 web\n"}, false},
		{map[string]string{"up.sh": "docker compose --env-file=.env.dev run -p 80:80 web\ndocker compose -p shop down\n"}, true},
		{map[string]string{".env": "PORT=1\n", "reset.sh": ". ./.env\n"}, false},
	} {
		for file, text := range c.files {
			put(t, dir+"fixture/"+file, text)
		}
		for _, which := range []string{"py", "go"} {
			if more := asks(which, true); strings.Contains(strings.Join(more, "\n"), "project is fixed in") != c.used {
				t.Errorf("%s %v: asks %q", which, c.files, more)
			}
			if none := asks(which, false); len(none) > 0 {
				t.Errorf("%s tells it without a console: %q", which, none)
			}
		}
		for file := range c.files {
			_ = os.Remove(dir + "fixture/" + file)
		}
	}
}
