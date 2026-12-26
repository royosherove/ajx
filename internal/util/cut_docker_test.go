package util

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func asOnLinux(t *testing.T) {
	was := exactWords
	exactWords = true
	t.Cleanup(func() { exactWords, wordsOf = was, processWords })
}

func TestWhichWordsStartAContainer(t *testing.T) {
	asOnLinux(t)
	for line, look := range map[string]string{
		"docker run --rm x": "docker ps", "/usr/bin/docker container run x": "docker ps", "docker -H unix:///a run x": "docker ps",
		"docker --context=b -D run x": "docker ps", "docker compose -f run.yml run --rm s": "docker ps", "docker-compose run s": "docker ps",
		"/x/docker-compose compose -p a run s": "docker ps", "sudo docker run x": "docker ps", "/bin/sh /x/docker run x": "docker ps", "podman --url u run x": "podman ps",
		"docker compose up --exit-code-from t": "docker ps", "docker start -a x": "docker ps", "docker compose -f a.yml down": "docker ps", "docker unknown x": "docker ps", "docker logs -f run": "docker ps",
		"docker exec -it -u me -e A=b box npm run x": "docker top box", "docker compose exec s sh": "docker top CONTAINER", "sudo -u me docker exec -iu me box x": "docker top box", "podman --url u exec box x": "podman top box",
		"docker ps": "", "docker build run": "", "docker compose build": "", "docker compose -f a pull": "", "npm run docker": "", "grep docker run": "", "docker --help": "",
	} {
		wordsOf = func([]int) []string { return []string{strings.ReplaceAll(line, " ", "\x00") + "\x00"} }
		if cut := cutDocker(nil, false); (len(cut) == 1) != (look != "") || look != "" && !strings.Contains(cut[0].Name, "`"+look+"`") {
			t.Errorf("%s: %v, not %q", line, cut, look)
		}
	}
	wordsOf = func([]int) []string { return []string{"docker\x00logs\x00-f\x00x\x00"} }
	if cut := cutDocker(nil, true); len(cut) != 0 {
		t.Errorf("a log that a command left open: %v", cut)
	}
	wordsOf = processWords
}

func TestEachCutClientIsToldAndWhatDockerCanBeAsked(t *testing.T) {
	asOnLinux(t)
	for lines, want := range map[string]string{
		"docker compose up|docker-compose compose up":                                         "compose:",
		"docker compose run --rm t|docker run x|docker exec -it box sh -c x|docker exec b2 x": "compose:||exec box|exec b2",
		"docker exec -unode box sleep 9|docker exec -itw /x --env A=b --user=me b2 x":         "exec box|exec b2",
		"docker -H tcp://h exec box x":                                                        "exec ", "docker compose -p other up": "", "docker --context=a run x": "", "docker logs -f x|docker start -a x": "looks|", "docker wait x": "looks", "docker stop x": "looks", "podman exec box x": "exec ",
		"docker exec --new-option v box x": "exec ", "docker compose exec db sh": "exec compose:",
	} {
		wordsOf = func([]int) (words []string) {
			for _, line := range strings.Split(lines, "|") {
				words = append(words, strings.ReplaceAll(line, " ", "\x00")+"\x00")
			}
			return words
		}
		var got []string
		for _, s := range cutDocker(nil, false) {
			got = append(got, s.Of)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%s: %q, not %q", lines, got, want)
		}
	}
	wordsOf = func([]int) []string {
		return []string{"docker\x00compose\x00up\x00", "docker\x00compose\x00-p\x00x\x00up\x00"}
	}
	if cut := cutDocker(nil, false); len(cut) != 2 || cut[0].Name == cut[1].Name { // a run keeps one row for one text
		t.Errorf("own and another project: %v", cut)
	}
	wordsOf = func([]int) []string {
		return []string{"docker\x00run\x00-e\x00K=part\x00x\x00", "docker\x00--new\x00part\x00run\x00x\x00"}
	}
	for n, says := range []string{"`docker run`", "`docker`"} { // the command is named, but no word that can be a value
		if name := cutDocker(nil, false)[n].Name; !strings.Contains(name, says) || !strings.Contains(name, "cannot tell whether") || !strings.Contains(name, "--cleaned-by-hand") || strings.Contains(name, "part") {
			t.Error(name)
		}
	}
	exactWords = false // ps on a Mac: `-e "AUTH=Bearer part"` is two words more, and the second is no container
	wordsOf = func([]int) []string { return []string{"docker\x00exec\x00-e\x00AUTH=Bearer\x00part\x00box\x00x\x00"} }
	if cut := cutDocker(nil, false); len(cut) != 1 || cut[0].Of != "exec " || strings.Contains(cut[0].Name, "part") {
		t.Errorf("without exact words: %v", cut)
	}
}

func TestWhichWorkerStartsThroughDocker(t *testing.T) {
	for words, said := range map[string]bool{"docker exec -i c": true, "sudo docker exec c": true, `ssh h docker exec c "$@"`: true, "docker run --rm x": true, "nice": false, "ssh docker": false, "ssh docker cd /x": false, "ssh docker docker exec c": true, "sudo -u docker docker exec c": true, "sudo -u docker env A=b": false, "docker build .": false} {
		if got := DockerWorker(strings.Fields(words)); (got != "") != said {
			t.Errorf("%s: %q", words, got)
		}
	}
}

// standInDocker is a docker whose client does not end on TERM.
func standInDocker(t *testing.T) map[string]string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\ntrap '' TERM\necho up\nsleep 60\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

func TestACutDockerRunIsNamed(t *testing.T) {
	env := standInDocker(t)
	const look = "look with `docker ps`"
	for command, named := range map[string]bool{"docker -H tcp://u:pass-word@h run --rm x": true, "docker run x | cat": true, "docker run x & wait": true, "docker logs -f x": true, "docker build x": false} {
		var said []Stray
		res := RunShell(context.Background(), command, t.TempDir(), time.Second, ShellOpts{Env: env, Stray: func(s Stray) { said = append(said, s) }})
		if res["timed_out"] != true || len(said) > 1 || (len(said) == 1) != named || named && (said[0].PID != 0 || !strings.Contains(said[0].Name, look) || named && strings.Contains(said[0].Name, "pass-word")) {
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

// EndNow comes just after the stop: the run has ended the command itself and does not come to say so.
func TestEndNowNamesWhatTheRunItselfCut(t *testing.T) {
	ending.mu.Lock()
	before := ending.cut
	ending.cut = ""
	ending.mu.Unlock()
	t.Cleanup(func() { ending.mu.Lock(); ending.cut = before; ending.mu.Unlock() })
	RunShell(context.Background(), "docker run x", t.TempDir(), time.Second, ShellOpts{Env: standInDocker(t)})
	ending.mu.Lock()
	defer ending.mu.Unlock()
	if !strings.Contains(ending.cut, "look with `docker ps`") {
		t.Errorf("not noted: %q", ending.cut)
	}
}
