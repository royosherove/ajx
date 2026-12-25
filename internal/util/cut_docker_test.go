package util

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWhichWordsStartAContainer(t *testing.T) {
	for line, look := range map[string]string{
		"docker run --rm x": "docker ps", "/usr/bin/docker container run x": "docker ps", "docker -H unix:///a run x": "docker -H unix:///a ps",
		"docker --context=b -D run x": "docker --context=b -D ps", "docker compose -f run.yml run --rm s": "docker ps", "docker-compose run s": "docker ps",
		"/x/docker-compose compose -p a run s": "docker ps", "sudo docker run x": "docker ps", "/bin/sh /x/docker run x": "docker ps", "podman run x": "podman ps",
		"docker exec c npm run x": "", "docker ps": "", "docker build run": "", "docker compose up": "", "docker compose exec s run": "", "docker start -a run": "",
		"npm run docker": "", "docker logs -f run": "",
	} {
		got := ""
		if found := dockerRun.FindStringSubmatch(strings.ReplaceAll(line, " ", "\x00") + "\x00"); found != nil {
			got = strings.TrimRight(found[1]+" "+strings.ReplaceAll(found[2], "\x00", " "), " ") + " ps"
		}
		if got != look {
			t.Errorf("%s: %q, not %q", line, got, look)
		}
	}
}

// standInDocker is a docker whose client does not end on TERM.
func standInDocker(t *testing.T) map[string]string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\ntrap '' TERM\necho up\nsleep 60\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"PATH": dir + ":/usr/bin:/bin", "DOCKER_HOST": "unix:///x y"}
}

func TestACutDockerRunIsNamed(t *testing.T) {
	env := standInDocker(t)
	const look = "look with `docker --host 'unix:///x y' ps`"
	for command, named := range map[string]bool{"docker run --rm x": true, "docker run x | cat": true, "docker run x & wait": true, "docker logs -f x": false} {
		var said []Stray
		res := RunShell(context.Background(), command, t.TempDir(), time.Second, ShellOpts{Env: env, Stray: func(s Stray) { said = append(said, s) }})
		if res["timed_out"] != true || len(said) > 1 || (len(said) == 1) != named || named && (said[0].PID != 0 || !strings.Contains(said[0].Name, look)) {
			t.Errorf("%s: %v %v", command, said, res)
		}
	}
	var left *Leftover // one in the background, which a later stop ends
	RunShell(context.Background(), "docker run x >/dev/null & sleep 0.5", t.TempDir(), time.Minute, ShellOpts{Env: env, Left: func(l *Leftover) { left = l }})
	if left == nil {
		t.Fatal("nothing was left")
	}
	if said := left.Stop(); len(said) != 1 || !strings.Contains(said[0].Name, look) {
		t.Errorf("in the background: %v", said)
	}
	dir := t.TempDir()
	for name, argv := range map[string][]string{"itself": {"docker", "run", "x"}, "in a shell": {"/bin/sh", "-c", "docker run x & wait"}} {
		if argv[0] == "docker" {
			argv[0] = WhichIn("docker", env)
		}
		var said []Stray
		ctx := WithProcessRecord(context.Background(), filepath.Join(dir, strings.Fields(name)[0]+".process.json"))
		if _, err := RunStreaming(ctx, argv, dir, filepath.Join(dir, "o"), filepath.Join(dir, "e"), 1500*time.Millisecond, StreamOpts{Env: env, Stray: func(s Stray) { said = append(said, s) }}); err != nil {
			t.Fatal(err)
		}
		if len(said) != 1 || !strings.Contains(said[0].Name, look) {
			t.Errorf("the worker %s: %v", name, said)
		}
	}
}
