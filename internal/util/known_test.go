package util

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
		known.values, known.sure, known.ready = nil, nil, false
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

// The cases of skills/ajx/tests/fixtures/env-said.json, which the Python test reads too.
func TestHideALineOfAnEnvFileThatDockerRepeats(t *testing.T) {
	forgetSecrets(t)
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/env-said.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []struct {
			Name, Text, Want string
			Cut              bool
		}
	}
	if err := json.Unmarshal(data, &table); err != nil || len(table.Cases) < 20 {
		t.Fatal(err, len(table.Cases))
	}
	for _, value := range []string{"", "CANARY-0001"} { // with and without a value to hide
		NoteSecret("K", value, 1)
		for _, c := range table.Cases {
			hide := Hide
			if c.Cut {
				hide = func(text string) string { return HideTail(text, len(text)) }
			}
			got := hide(c.Text)
			if got != c.Want || hide(got) != got {
				t.Errorf("%s: %q", c.Name, got)
			}
		}
	}
	line := "docker: poorly formatted environment: no variable name on line '=" + strings.Repeat("GSECRET73", 300) + "'."
	for keep := 1; keep <= len(line); keep++ { // the sentence begins before what is kept
		if got := HideTail(line, keep); strings.Contains(got, "SECRET") {
			t.Fatalf("%d: %q", keep, got)
		}
	}
}

func TestARecordedOutputLosesSuchALineAndNothingElse(t *testing.T) {
	const said, clean = "docker: poorly formatted environment: variable 'A: GSECRET73' contains whitespaces.", "docker: poorly formatted environment: variable '<redacted>' contains whitespaces."
	dir := t.TempDir()
	file := dir + "/out"
	record := func(line string) string { return Compact(M{"at": "t", "line": line}) + "\n" }
	other, event := "\xff\xfe one\r\n\x1b[31m two\n variable x\n", record(Compact(M{"text": said}))
	for _, c := range []struct {
		text, want string
		records    bool
	}{{other, other, false}, {other + said + "\nend", other + clean + "\nend", false},
		{record("one") + record(said) + event + `{"at": "t", "line": "variable`, record("one") + record(clean) + event + `{"at": "t", "line": "variable`, true}} {
		if err := os.WriteFile(file, []byte(c.text), 0o640); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Stat(file)
		if err := HideSaid(file, c.records); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(file)
		after, _ := os.Stat(file)
		if string(got) != c.want || after.Mode() != before.Mode() || os.SameFile(before, after) != (c.text == c.want) { // without such a line it is not written
			t.Errorf("%q: %v", got, after.Mode())
		}
		_ = os.Remove(file)
	}
	if err := os.Mkdir(file+".new", 0o755); err != nil { // in the way
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(file+".new/x", nil, 0o600), os.WriteFile(file, []byte(said), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got := HideSaid(file, false); got == nil || readText(file) != said {
		t.Error("whole or not at all", got)
	}
	if err := HideSaid(dir+"/none", false); err != nil {
		t.Error(err)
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

func TestHideTailOfACurlTraceCutInsideAValue(t *testing.T) {
	forgetSecrets(t)
	long := "CANARY"
	for i := range 40 {
		long += fmt.Sprintf("%04x", i)
	}
	NoteSecret("K", long, 1)
	body, trace := "Authorization: Bearer "+long+" x", ""
	for i := 0; i < len(body); i += 64 {
		trace += fmt.Sprintf("%04x: %s\n", i, body[i:min(i+64, len(body))])
	}
	for cut := 30; cut < len(trace)-12; cut++ {
		if got := HideTail(trace[cut:], len(trace)-cut); !regexp.MustCompile(`^\n?[0-9a-f]{0,4}:? ?<redacted> x\n$`).MatchString(got) {
			t.Errorf("cut %d: %q", cut, got)
		}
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

// The secret part of a value goes alone too, and everyday words stay.
// skills/ajx/tests/test_known_values.py reads the same cases.
func TestHideTheSecretPartOfAValue(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/secret-parts.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Variable, Value, Text, Want string }
	if err := json.Unmarshal([]byte(strings.NewReplacer("{A}", "Zq7made1Up9", "{B}", "Kd8made2Up7").Replace(string(data))), &cases); err != nil || len(cases) == 0 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		forgetSecrets(t)
		NoteSecret(cmp.Or(c.Variable, "A_VALUE"), c.Value, 1)
		if got := Hide(c.Text); got != c.Want {
			t.Errorf("%s: %q, not %q", c.Name, got, c.Want)
		}
	}
}

func TestHideAPrivateKeyInJSON(t *testing.T) {
	wrap := func(text string, width int) string {
		return strings.TrimSuffix(regexp.MustCompile(fmt.Sprintf(".{1,%d}", width)).ReplaceAllString(text, "$0\n"), "\n")
	}
	body := ""
	for i := range 90 {
		body += fmt.Sprintf("M%03x", i)
	}
	lines := wrap(body, 64)
	key := "-----BEGIN PRIVATE" + " KEY-----\n" + lines + "\n-----END PRIVATE" + " KEY-----\n"
	doc, _ := json.Marshal(map[string]string{"type": "service_account", "private_key": key})
	for _, value := range []string{string(doc), base64.StdEncoding.EncodeToString(doc), "A=b\nTLS_KEY=\"" + key + "\"\n"} {
		forgetSecrets(t)
		NoteSecret("A_VALUE", value, 1)
		for _, text := range []string{key, strings.ReplaceAll(key, "\n", `\n`), lines[65:129], body, wrap(body, 40), wrap(body, 76)} {
			if got := Hide(text); regexp.MustCompile("M[0-9a-f]{3}").MatchString(got) {
				t.Errorf("%.20q: %.200q", value, got)
			}
		}
	}
}

func TestHideALineThatBeginsWithTheEndOfAnotherValue(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("DB_URL", "postgres://db.example.test/shop", 1)
	NoteSecret("DB_PASSWORD", "shop-Zq7made1Up9", 1)
	if got := HideLine("shop-Zq7made1Up9: 401 Unauthorized"); got != "<redacted>: 401 Unauthorized" {
		t.Error(got)
	}
	if got := HideCut("it was shop-Zq7made1Up9 of shop-Zq7m"); got != "it was <redacted> of <redacted>" {
		t.Error(got)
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
