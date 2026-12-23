package parity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParityHTTPCheckOfAContainerCell: an http check asks this machine, so for
// a container cell both CLIs say before the run that a server inside is out of
// reach, and how to ask from inside. Not when the server can be here.
func TestParityHTTPCheckOfAContainerCell(t *testing.T) {
	for name, c := range map[string]struct {
		backend, url, setup string
		warned              bool
	}{
		"localhost":    {"container", "http://localhost:3000/", "", true},
		"number":       {"container", "https://127.0.0.1/x", "", true},
		"six":          {"container", "http://[::1]:80", "", true},
		"elsewhere":    {"container", "http://example.com:3000/", "", false},
		"only a name":  {"container", "http://localhost.example.com/", "", false},
		"local":        {"local", "http://localhost:3000/", "", false},
		"server here":  {"container", "http://localhost:3000/", "[[setup]]\nrun = \"serve --port 3000\"\nlocation = \"host\"\n", false},
		"other server": {"container", "http://localhost:3000/", "[[setup]]\nrun = \"serve --port 4000\"\nlocation = \"host\"\n", true},
		"server in it": {"container", "http://localhost:3000/", "[[setup]]\nrun = \"serve --port 3000\"\n", true},
	} {
		dir := realpath(t.TempDir())
		os.WriteFile(filepath.Join(dir, "task-prompt.md"), []byte("x\n"), 0o644)
		image := ""
		if c.backend == "container" {
			image = "image = \"sha256:" + strings.Repeat("a", 64) + "\"\n"
		}
		os.WriteFile(filepath.Join(dir, "trial.toml"), []byte("[trial]\nid = \"t\"\nproduct = \"p\"\n[task]\nprompt_file = \"task-prompt.md\"\n"+
			"[adapters.quick]\nexecute = [\"true\"]\n[auth.a]\ntype = \"env\"\n[environments.e]\nbackend = \""+c.backend+"\"\n"+image+c.setup+
			"[[verify]]\nname = \"page\"\ntype = \"http\"\nurl = \""+c.url+"\"\n[[cells]]\nid = \"s\"\nharness = \"quick\"\nauth = \"a\"\nenvironment = \"e\"\n"), 0o644)
		for _, command := range []string{"validate", "doctor"} {
			var lines []string
			for _, which := range []string{"py", "go"} {
				res := runCLI(t, which, dir, command, "trial.toml")
				line := ""
				for _, l := range strings.Split(res.stdout, "\n") {
					if strings.Contains(l, "WARNING the http check") {
						line = strings.TrimSpace(l)
					}
				}
				if (line != "") != c.warned || c.warned && !strings.Contains(line, `location = "environment", run = "curl -fsS `+c.url+`"`) {
					t.Errorf("%s %s %s: %q\n%s", name, which, command, line, res.stdout+res.stderr)
				}
				lines = append(lines, line)
			}
			if lines[0] != lines[1] {
				t.Errorf("%s: %q and %q", name, lines[0], lines[1])
			}
		}
	}
}
