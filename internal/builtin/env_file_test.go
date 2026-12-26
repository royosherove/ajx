package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
)

// The cases of skills/ajx/tests/fixtures/env-file-cases.json, which the Python test reads too.
func TestAWrongLineOfAnEnvFileIsNamedAndNotShown(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "ajx", "tests", "fixtures", "env-file-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Files []struct {
			Name, Text, Wrong string
			Line              int
		}
		Prefixes []struct{ Prefix, Files []string }
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Files) < 10 || len(cases.Prefixes) < 5 {
		t.Fatal("the cases are gone")
	}
	for _, c := range cases.Files {
		dir, text := t.TempDir(), []byte{}
		for _, r := range c.Text {
			text = append(text, byte(r))
		}
		if err := os.WriteFile(filepath.Join(dir, "box.env"), text, 0o600); err != nil {
			t.Fatal(err)
		}
		want := ""
		if c.Line > 0 {
			want = fmt.Sprintf("docker does not take line %d of box.env: %s. %s. ajx does not show the line, because it can hold a secret", c.Line, c.Wrong, rightLine)
		}
		_, err := refuseWrongLine([]string{"box.env"}, dir)
		if got := fmt.Sprint(err); (err != nil || want != "") && got != want {
			t.Errorf("%s: %s", c.Name, got)
		}
		// docker stops at one that is not there, and not at one that ajx leaves to it
		if unread, err := refuseWrongLine([]string{"none.env", "box.env"}, dir); !unread || err != nil {
			t.Errorf("%s behind a missing file: %v %v", c.Name, unread, err)
		}
		if unread, err := refuseWrongLine([]string{os.DevNull, "box.env"}, dir); unread == (want != "") || (err != nil) != (want != "") {
			t.Errorf("%s behind a device: %v %v", c.Name, unread, err)
		}
		prefix := []any{"docker", "run", "--env-file", "{workspace}/box.env", "img"}
		problem, kept := settled(t, prefix, dir, "note\ndocker: poorly formatted environment: variable 'x: GSECRET73' contains whitespaces.\nSee help", "", 125)
		if want = strings.ReplaceAll(want, "box.env", dir+"/box.env"); want == "" { // docker had another one
			want = hiddenAnswer([]string{dir + "/box.env"})
		}
		if problem != want || kept != "note\n"+want+"\nSee help" {
			t.Errorf("%s in a wrapper: %s\n%s", c.Name, problem, kept)
		}
	}
	dir := t.TempDir() // `link/..` is where docker finds it
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "real", "deep"), 0o700), os.Symlink(filepath.Join("real", "deep"), filepath.Join(dir, "link")),
		os.WriteFile(filepath.Join(dir, "real", "e"), []byte("A B\n"), 0o600), os.WriteFile(filepath.Join(dir, "e"), []byte("A=1\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := refuseWrongLine([]string{"link/../e"}, dir); err == nil {
		t.Error("another file than docker's was read")
	}
	long := strings.Repeat("x", 65533)
	for text, wrong := range map[string]bool{"A=" + long + "\n": false, "A=" + long: false, "A=" + long + "x\n": true, "A=" + long + "x": true} {
		file := filepath.Join(t.TempDir(), "long.env")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := refuseWrongLine([]string{file}, ""); (err != nil) != wrong {
			t.Errorf("a line of %d: %v", len(text), err)
		}
	}
	const docker = "docker: poorly formatted environment: variable 'x: GSECRET73' contains whitespaces.\n"
	for _, c := range cases.Prefixes {
		prefix := []any{}
		for _, word := range c.Prefix {
			prefix = append(prefix, word)
		}
		want := ""
		if len(c.Files) > 0 {
			want = hiddenAnswer(c.Files)
		}
		if problem, kept := settled(t, prefix, "/ws", docker, "", 125); problem != want || want != "" && kept != want+"\n" || want == "" && kept != docker {
			t.Errorf("%q: %s\n%s", c.Prefix, problem, kept)
		}
	}
	prefix := []any{"docker", "run", "--env-file", "none.env", "img"}
	for _, c := range []struct {
		said, out string
		code      int
	}{{docker, "", 0}, {docker, "{}", 1}, {"docker: open none.env: no such file or directory.", "", 125}, {"", "", 1},
		{"config.yaml is poorly formatted: a name contains whitespaces", "", 3}} { // not docker's words about a line
		if problem, kept := settled(t, prefix, "/ws", c.said, c.out, c.code); problem != "" || kept != c.said {
			t.Errorf("%+v: %s\n%s", c, problem, kept)
		}
	}
}

// settled is what a wrapper says after its command, and what is left of the command's errors.
func settled(t *testing.T, prefix []any, workspace, said, out string, code int) (problem, kept string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"execute.stderr.txt": said, "execute.raw.jsonl": out} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &WrapperRunner{plugin.RunnerBase{Conf: M{"prefix": prefix}}}
	problem, err := r.SettleWorker(&plugin.Ctx{Workspace: workspace}, nil, filepath.Join(dir, "execute.stderr.txt"), M{"exit_code": code}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "execute.stderr.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return problem, string(data)
}
