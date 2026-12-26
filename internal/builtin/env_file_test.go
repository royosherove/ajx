package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Files) < 10 {
		t.Fatal("the cases are gone")
	}
	for _, c := range cases.Files {
		dir, text := t.TempDir(), []byte{}
		for _, r := range c.Text {
			text = append(text, byte(r))
		}
		file := filepath.Join(dir, "box.env")
		if err := os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
		want := ""
		if c.Line > 0 {
			want = fmt.Sprintf("docker does not take line %d of %s: %s. %s. ajx does not show the line, because it can hold a secret", c.Line, file, c.Wrong, rightLine)
		}
		_, err := refuseWrongLine([]string{file})
		if got := fmt.Sprint(err); (err != nil || want != "") && got != want {
			t.Errorf("%s: %s", c.Name, got)
		}
		// docker stops at one that is not there, and not at one that ajx leaves to it
		if unread, err := refuseWrongLine([]string{filepath.Join(dir, "none.env"), file}); !unread || err != nil {
			t.Errorf("%s behind a missing file: %v %v", c.Name, unread, err)
		}
		if unread, err := refuseWrongLine([]string{os.DevNull, file}); unread == (want != "") || (err != nil) != (want != "") {
			t.Errorf("%s behind a device: %v %v", c.Name, unread, err)
		}
	}
	dir := t.TempDir() // `link/..` is where docker finds it
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "real", "deep"), 0o700), os.Symlink(filepath.Join("real", "deep"), filepath.Join(dir, "link")),
		os.WriteFile(filepath.Join(dir, "real", "e"), []byte("A B\n"), 0o600), os.WriteFile(filepath.Join(dir, "e"), []byte("A=1\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := refuseWrongLine([]string{dir + "/link/../e"}); err == nil {
		t.Error("another file than docker's was read")
	}
	long := strings.Repeat("x", 65533)
	for text, wrong := range map[string]bool{"A=" + long + "\n": false, "A=" + long: false, "A=" + long + "x\n": true, "A=" + long + "x": true} {
		file := filepath.Join(t.TempDir(), "long.env")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := refuseWrongLine([]string{file}); (err != nil) != wrong {
			t.Errorf("a line of %d: %v", len(text), err)
		}
	}
	args := []string{"--env-file", "a", "-e", "X", "--env-file=b", "--label-file", "l", "--env-file"}
	if got := lineFiles(args); !slices.Equal(got, []string{"a", "b", "l"}) {
		t.Errorf("%q: %q", args, got)
	}
}
