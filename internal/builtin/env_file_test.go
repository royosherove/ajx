package builtin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		Words []struct{ Argv, Files []string }
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Files) < 10 || len(cases.Words) < 10 {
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
		// docker reads the files in this order, and stops at one that is not there
		if unread, err := refuseWrongLine([]string{"none.env", "box.env"}, dir); !unread || err != nil {
			t.Errorf("%s behind a missing file: %v %v", c.Name, unread, err)
		}
		_, err = (&WrapperRunner{plugin.RunnerBase{Conf: M{"prefix": []any{"docker", "run", "--env-file", "{workspace}/box.env", "img"}}}}).Wrap([]string{"x"}, &plugin.Ctx{Workspace: dir}, nil)
		if (err != nil) != (want != "") || err != nil && strings.Contains(err.Error(), "GSECRET73") {
			t.Errorf("%s in a wrapper: %v", c.Name, err)
		}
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
	for _, c := range cases.Words {
		if got := wrapperFiles(c.Argv); !slices.Equal(got, c.Files) {
			t.Errorf("%q: %q", c.Argv, got)
		}
	}
}
