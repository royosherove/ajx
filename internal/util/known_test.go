package util

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// forgetSecrets gives a test an empty register of its own.
func forgetSecrets(t *testing.T) {
	clear := func() {
		known.Lock()
		known.values, known.ready = nil, false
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
	if got := Hide(base64.StdEncoding.EncodeToString([]byte("user:" + value))); got != "dXNlcj<redacted>" {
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

// A known value goes also from wrapped, columned and doubled base64 and hex, and
// harmless text stays. skills/ajx/tests/test_known_values.py reads the same cases.
func TestHideCodedSecrets(t *testing.T) {
	forgetSecrets(t)
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/coded-secrets.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Long, Short string
		Others      []string
		Cases       []struct{ Name, Text, Want string }
	}
	if err := json.Unmarshal(data, &table); err != nil || len(table.Cases) == 0 {
		t.Fatal(err, len(table.Cases))
	}
	NoteSecret("A_KEY", table.Long, 1)
	NoteSecret("PIN", table.Short, 1)
	for _, value := range table.Others {
		NoteSecret("B_KEY", value, 1)
	}
	NoteSecret("B_KEY", "-----BEGIN PRIVATE"+" KEY-----\nmade-up-0001-of-no-use\n-----END PRIVATE"+" KEY-----\n", 1)
	for _, c := range table.Cases {
		if got := Hide(c.Text); got != c.Want {
			t.Errorf("%s: %q, not %q", c.Name, got, c.Want)
		}
	}
}

func TestHideAPasswordWithAnAtSign(t *testing.T) {
	forgetSecrets(t)
	password, rest := "P@"+"made0004.Up-of-no-use", "db.example"+".org/acme/list.git"
	NoteSecret("A_URL", "db://app:"+password+"@"+rest, 1)
	encoded := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	if got := Hide(encoded("it is " + password + " now")); got != "aXQgaXMg<redacted>gbm93" {
		t.Error(got)
	}
	if text := encoded("see https://" + rest + " now"); Hide(text) != text { // it is public
		t.Error(Hide(text))
	}
}

// A line that comes again is not hidden again: 100,000 of them take no minute.
func TestAuthScanLooksOnceAtALine(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("A_KEY", "CANARY-0001", 1)
	var scan AuthScan
	scan.Write([]byte(strings.Repeat("CANARY-0001: authentication failed\n", 3)))
	if len(scan.seen) != 1 || len(scan.Lines()) != 1 || scan.Lines()[0] != "<redacted>: authentication failed" {
		t.Error(scan.seen, scan.Lines())
	}
}
