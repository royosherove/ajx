package util

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRenewalDueReadsOnlyTheDate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	file := filepath.Join(dir, "auth.json")
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339Nano) }
	const day = 24 * time.Hour
	for name, c := range map[string]struct{ text, want string }{
		"new":                {`{"tokens":{"x":"MADE-UP"},"last_refresh":"` + ago(day) + `"}`, ""},
		"six days":           {`{"last_refresh":"` + ago(6*day) + `"}`, ""},
		"a clock ahead":      {`{"last_refresh":"` + ago(-day) + `"}`, ""},
		"nearly eight days":  {`{"last_refresh":"` + ago(7*day+time.Hour) + `"}`, "likely"},
		"old":                {`{"tokens":{"x":"MADE-UP"},"last_refresh":"` + ago(40*day) + `"}`, "likely"},
		"other zone":         {`{"last_refresh":"2020-01-01T00:00:00.123456789+02:00"}`, "likely"},
		"no date":            {`{"OPENAI_API_KEY":"MADE-UP"}`, "does not know"},
		"null":               {`{"last_refresh":null}`, "does not know"},
		"not a date":         {`{"last_refresh":"MADE-UP"}`, "does not know"},
		"day that is not":    {`{"last_refresh":"2020-13-41T00:00:00Z"}`, "does not know"},
		"NaN":                {`{"a":NaN,"last_refresh":"2020-01-01T00:00:00Z"}`, "does not know"},
		"long number":        {`{"a":` + strings.Repeat("9", 5000) + `,"last_refresh":"2020-01-01T00:00:00Z"}`, "likely"},
		"another case":       {`{"last_refresh":"2020-01-01T00:00:00Z","Last_Refresh":1}`, "likely"},
		"not JSON":           {`MADE-UP`, "does not know"},
		"another JSON value": {`["MADE-UP"]`, "does not know"},
	} {
		if err := os.WriteFile(file, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		got := RenewalDue(file)
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
		if strings.Contains(got, "MADE-UP") || strings.Contains(got, "2020") {
			t.Errorf("%s: a value of the file is told: %q", name, got)
		}
		if got != "" && !strings.Contains(got, "`CODEX_HOME='"+dir+"' codex login`") {
			t.Errorf("%s: no cure: %q", name, got)
		}
	}
	os.Remove(file)
	if got := RenewalDue(file); got != "" {
		t.Errorf("no file: %q", got)
	}
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RenewalDue(file); !strings.Contains(got, "does not know") { // and does not wait for a writer
		t.Errorf("pipe: %q", got)
	}
	if got := SignInCure(filepath.Join(Home(), ".codex", "auth.json")); got != "`codex login`" {
		t.Error(got)
	}
}

func TestNoteRenewal(t *testing.T) {
	const early, late, later = `{"last_refresh":"2026-01-01T00:00:00Z"}`, `{"last_refresh":"2026-01-02T00:00:00Z"}`, `{"last_refresh":"2026-01-03T00:00:00Z"}`
	for name, c := range map[string]struct {
		own, copy string
		rewritten bool
		want      string
	}{
		"untouched":               {early, early, false, ""},
		"written, not renewed":    {early, early, true, ""},
		"renewed":                 {early, late, true, "Codex renewed your sign-in"},
		"the person's is newer":   {late, early, false, ""},
		"no date, untouched":      {`{}`, `{}`, false, ""},
		"no date, changed":        {`{}`, `{"a":1}`, true, "no date that tells"},
		"date only in the copy":   {`{}`, late, true, "Codex renewed your sign-in"},
		"the copy lost its date":  {early, `{}`, true, "no date that tells"},
		"no copy":                 {early, "", false, ""},
		"no file of the person's": {"", late, true, ""},
	} {
		dir := t.TempDir()
		own, copied := filepath.Join(dir, "own"), filepath.Join(dir, "copy")
		for path, text := range map[string]string{own: c.own, copied: c.copy} {
			if text != "" {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Unix(1_700_000_000, 0)
			if path == copied && c.rewritten {
				at = at.Add(time.Hour)
			}
			_ = os.Chtimes(path, at, at)
		}
		got := NoteRenewal(own, copied)
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
		if again := NoteRenewal(own, copied); again != "" {
			t.Errorf("%s: told twice", name)
		}
		if name != "renewed" {
			continue
		}
		if !Contains(RenewalNotes(), got) {
			t.Error("not kept for the end of the command")
		}
		_ = os.WriteFile(own, []byte(later), 0o600) // codex login
		if Contains(RenewalNotes(), got) {
			t.Error("told although the person signed in again")
		}
	}
}
