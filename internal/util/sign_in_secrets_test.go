package util

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheSecretsOfASignInFileAreHidden(t *testing.T) {
	forgetSecrets(t)
	text, err := os.ReadFile(filepath.Join("..", "..", "skills", "ajx", "tests", "fixtures", "sign-in-files.json")) // test_known_values.py reads it too
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, File    string
		Hidden, Shown []string
	}
	if err := json.Unmarshal([]byte(strings.NewReplacer("{A}", "Zq7made1Up9xK4vB2nM8", "{B}", "Kd8made2Up7wR5tY3hJ6", "{J}", "eyJhbGciOiJSUzI1NiJ9").Replace(string(text))), &cases); err != nil || len(cases) == 0 {
		t.Fatal(err, len(cases))
	}
	file := ""
	for _, c := range cases {
		known.Lock()
		known.values, known.sure, known.ready = nil, nil, false
		known.Unlock()
		file = filepath.Join(t.TempDir(), "auth.json")
		SignInFile(file)
		if got := Hide("nothing there"); got != "nothing there" {
			t.Errorf("%s: %q", c.Name, got)
		}
		os.WriteFile(file, []byte(c.File), 0o600)
		for _, text := range c.Hidden {
			if got := Hide("a " + text + " b"); got != "a <redacted> b" {
				t.Errorf("%s: %q", c.Name, got)
			}
		}
		for _, text := range c.Shown {
			if got := Hide("a " + text + " b"); got != "a "+text+" b" {
				t.Errorf("%s: %q", c.Name, got)
			}
		}
	}
	token := strings.Repeat("Vb6made3Up5", 3) // Codex renews it: the old one and the new one stay hidden
	os.WriteFile(file, []byte(`{"tokens": {"refresh_token": "`+token+`"}}`), 0o600)
	if got := Hide(token + ` k/Zq7made1Up9xK4vB2nM8&Kd8made2Up7wR5tY3hJ6"z`); got != "<redacted> <redacted>" {
		t.Error(got)
	}
	last := strings.Repeat("Tc4made8Up2", 3) // renewed once more, and the copy goes before a command prints
	os.WriteFile(file, []byte(`{"tokens": {"refresh_token": "`+last+`"}}`), 0o600)
	NoteRenewal(file, file)
	os.Remove(file)
	if got := Hide(last); got != "<redacted>" {
		t.Error(got)
	}
}

func TestAFaultInTheSearchCostsTheTextAndNotTheRun(t *testing.T) {
	if got := neverPanics(func() string { return "key"[len(os.Args)+9:] }); got != unread {
		t.Error(got)
	}
}
