package util

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// forgetSecrets gives a test an empty register of its own.
func forgetSecrets(t *testing.T) {
	clear := func() {
		known.Lock()
		known.values, known.long, known.short = nil, nil, nil
		known.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// The table is that of skills/ajx/tests/test_known_values.py.
func TestHideEveryCommonForm(t *testing.T) {
	forgetSecrets(t)
	value := "CANARY.pa's/w#rd &7+\"z"
	NoteSecret("K", value, 1)
	quoted, _ := json.Marshal(value)
	for _, text := range []string{value, url.QueryEscape(value), url.PathEscape(value), string(quoted), html.EscapeString(value),
		hex.EncodeToString([]byte(value)), base64.StdEncoding.EncodeToString([]byte(value)),
		base64.RawURLEncoding.EncodeToString([]byte(value)), strings.ReplaceAll(value, "'", `'\''`)} {
		if got := Hide("a " + text + " b"); got != "a <redacted> b" && got != `a "<redacted>" b` {
			t.Errorf("Hide(%q) = %q", text, got)
		}
	}
	if got := Hide(base64.StdEncoding.EncodeToString([]byte("user:" + value))); got != "dXNlcjp<redacted>" {
		t.Error(got)
	}
	NoteSecret("PIN", "4711ab", 1)
	NoteSecret("TINY", "c4n", 1)
	NoteSecret("FLAG", "1", 1)
	if got := Hide(`--pin 4711ab x4711ab 4711abc "pin":"4711ab" --t=c4n c4n exit=1 1`); got !=
		`--pin <redacted> x4711ab 4711abc "pin":"<redacted>" --t=<redacted> c4n exit=1 1` {
		t.Error(got)
	}
}

func TestHideTailOfAValueCutAtTheFront(t *testing.T) {
	forgetSecrets(t)
	long := "CANARY"
	for i := range 280 {
		long += fmt.Sprintf("%04x", i)
	}
	NoteSecret("K", long, 1)
	for _, text := range []string{strings.Repeat("try "+long+"\n", 60), strings.Repeat(base64.StdEncoding.EncodeToString([]byte(long)), 40)} {
		for _, cut := range []int{1, 3, 500, 1100} {
			if got := HideTail(text[cut:], 8000); len(got) > 8000 || regexp.MustCompile(`[0-9a-f]{12}|[A-Za-z0-9+/]{12}`).MatchString(got) {
				t.Errorf("cut %d: %.200q", cut, got)
			}
		}
	}
	NoteSecret("DEBUG", "true", 1)
	if got := HideTail(`0117 is true`, 8000); got != `0117 is true` {
		t.Error(got)
	}
}

func TestNoteSecretLeavesRegionsAndPaths(t *testing.T) {
	forgetSecrets(t)
	dir := t.TempDir()
	NoteSecret("AWS_REGION", "us-north-77", 1)
	NoteSecret("CONFIG", dir, 1)
	NoteSecret("SESSION_PROFILE", "a-session-thing", 1)
	if got := Hide("us-north-77 " + dir + " a-session-thing"); got != "us-north-77 "+dir+" <redacted>" {
		t.Error(got)
	}
}
