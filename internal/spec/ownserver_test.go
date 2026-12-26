package spec

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// aServer listens until the test ends: on a port that nobody gets by chance, or with 0 on any free one.
func aServer(t *testing.T, folder, host string, port int, words ...string) (int, int) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3")
	}
	for try := 0; port < 0; try++ {
		port = 21000 + (os.Getpid()+try*7)%9000
		if l, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(port))); err != nil {
			port = -1
		} else {
			l.Close()
		}
	}
	code := fmt.Sprintf(`import os, socket, time
s = socket.socket(socket.AF_INET6 if ":" in %q else socket.AF_INET); s.bind((%q, int(os.environ["AT"]))); s.listen(); print(s.getsockname()[1], flush=True); time.sleep(600)`, host, host)
	cmd := exec.Command(python, append([]string{"-c", code}, words...)...)
	cmd.Dir, cmd.Env = folder, []string{"PATH=" + os.Getenv("PATH"), fmt.Sprintf("AT=%d", port)}
	if len(words) > 0 && strings.HasPrefix(words[0], "MARK ") {
		cmd.Env, cmd.Args = append(cmd.Env, words[0][5:]), cmd.Args[:3]
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, _ := bufio.NewReader(out).ReadString('\n')
	if _, err := fmt.Sscan(line, &port); err != nil {
		t.Skipf("no server at %s here", host)
	}
	return port, cmd.Process.Pid
}

// A server of the person's own in the starting files' folder is named, with its port and its number, when a check can ask it.
func TestThePersonsOwnServerIsNamed(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/own_server.json") // the Python CLI has the same cases
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Folder, Host, Check, More string
		Port                            int
		Words                           []string
		Said                            bool
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := Resolve(t.TempDir())
			for _, folder := range []string{"p/web/src", "p/api", "p/web2", "p/web/ws/0123456789"} {
				if err := os.MkdirAll(filepath.Join(dir, folder), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			words := append([]string{}, c.Words...)
			for i := range words {
				words[i] = strings.ReplaceAll(words[i], "DIR", dir)
			}
			port, pid := aServer(t, filepath.Join(dir, c.Folder), c.Host, c.Port, words...)
			sp := ownServerTrial(t, dir, strings.ReplaceAll(c.Check, "PORT", fmt.Sprint(port)), strings.ReplaceAll(c.More, "PORT", fmt.Sprint(port)))
			plan, err := RunPlan(sp, nil)
			if err != nil {
				t.Fatal(err)
			}
			said := strings.Join(OwnServerWarnings(sp, plan), "\n")
			want := regexp.MustCompile(fmt.Sprintf("listens on port %d \\(pid %d \\(.*`curl -s -m 5 http://localhost:%d/ \\|\\| true`", port, pid, port))
			if c.Said != (said != "") || c.Said && !want.MatchString(said) {
				t.Errorf("said %q, want one: %v", said, c.Said)
			}
			check := util.Maps(sp["verify"])[0]
			res := M{"server": M{"port": port, "unknown": true}}
			note := OwnServerNote(sp, check, plan[0].Cell, res, OwnServersBefore(sp, check, plan[0].Cell), "")
			if c.Said != strings.Contains(note, fmt.Sprintf("listened on port %d (pid %d", port, pid)) {
				t.Errorf("note %q, want one: %v", note, c.Said)
			}
			if again := OwnServerNote(sp, check, plan[0].Cell, res, nil, fmt.Sprintf("port %d was in use", port)); again != "" {
				t.Errorf("said twice: %q", again)
			}
			if c.Port != 0 {
				return
			}
			// Such a port counts when a file at the top of the project names it.
			if err := os.WriteFile(filepath.Join(dir, "p/web/vite.config.js"), []byte(fmt.Sprintf("port: %d,\n", port)), 0o644); err != nil {
				t.Fatal(err)
			}
			if said := OwnServerWarnings(sp, plan); len(said) != 1 {
				t.Errorf("a port that the project names: %q", said)
			}
		})
	}
}

func ownServerTrial(t *testing.T, dir, check, more string) M {
	t.Helper()
	for name, text := range map[string]string{"task-prompt.md": "x\n", "trial.toml": `[trial]
id = "t"
product = "p"
workspace_root = "` + dir + `/p/web/ws"
[task]
prompt_file = "task-prompt.md"
fixture_dir = "p/web"
[[verify]]
name = "c"
` + check + "\n" + more + `[[cells]]
id = "a"
harness = "claude-code"
`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sp, err := Load(filepath.Join(dir, "trial.toml"), LoadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return sp
}
