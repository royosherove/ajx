package util

import (
	"encoding/base64"
	"encoding/hex"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
)

// The secret values ajx itself handed on, and one way to keep them out of what
// it records or prints. A command of the trial runs with the auth profile's
// variables and may print one (`set -x`, an error that repeats its arguments);
// a failed request names its url. NoteSecret takes these values where they are
// read, and Hide replaces them in a text, also in the forms in which programs
// commonly print them. The register belongs to the process and is never written
// anywhere. skills/ajx/lib/ajx/known_values.py is the same code.

// Redacted stands in a record for a value ajx resolved.
const Redacted = "<redacted>"

// Values are printed only for names that are routinely non-secret; anything else shows as hidden.
var (
	shownSuffixes = []string{"_PROFILE", "_REGION", "_LOCATION", "_PROJECT", "_PROJECT_ID", "_SUBSCRIPTION_ID", "_ACCOUNT_ID"}
	shownNames    = []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "AWS_PAGER",
		"AWS_DEFAULT_OUTPUT", "LANG", "LC_ALL", "LC_CTYPE", "TZ"}
	sensitiveHints = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "PWD", "CREDENTIAL", "SESSION", "COOKIE", "AUTH",
		"HEADER", "PRIVATE", "CERT"}
)

// LongSecret: a value of this many characters is hidden wherever it stands, a
// shorter one only as a word of its own.
const LongSecret = 8

const beforeWord, afterWord = " \t\r\n\"'`=:,;([{<>&@", " \t\r\n\"'`,;)]}<>&@\\"

var known struct {
	sync.Mutex
	values map[string]bool
	long   *strings.Replacer // made when first needed, as are the two below
	forms  []string
	short  []string
	lines  []string // of the values that have more than one
}

// NamesASecret reports whether a variable's name says that it holds one.
func NamesASecret(name string) bool {
	up := strings.ToUpper(name)
	for _, h := range sensitiveHints {
		if strings.Contains(up, h) {
			return true
		}
	}
	return false
}

var typedSecret = regexp.MustCompile(`TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|KEY(_|$)|(^|_)(PASS|PWD|PIN|COOKIE)(_|$)`)

// TypedSecret is stricter than NamesASecret, for a value typed into the trial
// file: KEYBOARD and AUTHOR hold no secret.
func TypedSecret(name string) bool { return typedSecret.MatchString(strings.ToUpper(name)) }

// MayShow reports whether the value of this variable is routinely no secret.
func MayShow(name string) bool {
	up := strings.ToUpper(name)
	if NamesASecret(up) {
		return false
	}
	for _, s := range shownSuffixes {
		if strings.HasSuffix(up, s) {
			return true
		}
	}
	return Contains(shownNames, up)
}

// NoteSecret takes a value of the variable name, when it has at least least
// characters. A region or a profile name is no secret, and neither is the path
// of something that is there.
func NoteSecret(name, value string, least int) {
	if RuneLen(value) < least || strings.TrimSpace(value) == "" || MayShow(name) ||
		Contains(everydayWords, strings.ToLower(value)) {
		return
	}
	if strings.HasPrefix(value, "/") {
		if _, err := os.Stat(value); err == nil {
			return
		}
	}
	if RuneLen(value) < LongSecret && !NamesASecret(name) && !strings.HasSuffix(strings.ToUpper(name), "PIN") &&
		everydayShort.MatchString(value) {
		return
	}
	known.Lock()
	defer known.Unlock()
	if known.values == nil {
		known.values = map[string]bool{}
	}
	// A command prints it without its line end, a reader makes "\r\n" one, and bytes that are no text become a mark.
	for _, seen := range []string{value, strings.TrimSpace(value), strings.ReplaceAll(value, "\r\n", "\n"), toValidUTF8(value)} {
		if !known.values[seen] {
			known.values[seen] = true
			known.long, known.short = nil, nil
		}
	}
}

var (
	percentPair  = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	percentCode  = regexp.MustCompile(`%..`)
	shellDoubled = regexp.MustCompile("[$\"`\\\\]")
	shellEscaped = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)
	bashEscaped  = regexp.MustCompile("[\\s!\"$&'()*,;<>?\\[\\\\\\]^`{|}]")
)

// percent is Python's urllib.parse.quote(value, safe=safe).
func percent(value, safe string) string {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-~"+safe, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}

// asciiOnly writes what is beyond ASCII as \uXXXX.
func asciiOnly(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < 0x7f {
			b.WriteRune(r)
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			b.WriteString(`\u` + hex.EncodeToString([]byte{byte(u >> 8), byte(u)}))
		}
	}
	return b.String()
}

// secretForms are the ways in which programs commonly print value, itself included.
func secretForms(value string) []string {
	quoted := percent(value, "")
	out := []string{value, quoted, percentCode.ReplaceAllStringFunc(quoted, strings.ToLower), strings.ReplaceAll(quoted, "%20", "+")}
	for _, safe := range []string{"/", "!'()*", "$&+=:@", ";,/?:@&=+$!*'()#"} { // Python, JavaScript, Go, JavaScript for a whole url
		out = append(out, percent(value, safe))
	}
	text := PyQuote(value)
	text = text[1 : len(text)-1]
	for _, t := range []string{text, asciiOnly(text)} {
		out = append(out, t, strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(t))
	}
	for _, q := range [][2]string{{"&quot;", "&#x27;"}, {"&#34;", "&#39;"}, {`"`, "'"}} {
		out = append(out, strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, q[0], "'", q[1]).Replace(value))
	}
	repr := strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(value)
	if strings.Contains(value, "'") && strings.Contains(value, `"`) {
		repr = strings.ReplaceAll(repr, "'", `\'`)
	}
	out = append(out, strings.ReplaceAll(value, "'", `'\''`), strings.ReplaceAll(value, "'", `'"'"'`),
		shellDoubled.ReplaceAllString(value, `\$0`), shellEscaped.ReplaceAllString(value, `\$0`),
		bashEscaped.ReplaceAllString(value, `\$0`), repr,
		hex.EncodeToString([]byte(value)), strings.ToUpper(hex.EncodeToString([]byte(value))))
	for _, line := range strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' }) { // a key file, line by line
		if line = strings.TrimSpace(line); RuneLen(line) >= 16 {
			out = append(out, line)
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for _, whole := range []string{enc.EncodeToString([]byte(value)), enc.EncodeToString([]byte(value + "\n"))} {
			out = append(out, whole, strings.TrimRight(whole, "="))
			for _, width := range []int{64, 76} { // openssl and base64 break the line
				for i := 0; len(whole) > width && len(whole)-i >= 16; i += width {
					out = append(out, whole[i:min(i+width, len(whole))])
				}
			}
		}
		for before := range 3 { // inside a longer text, as in "user:password": the characters that are value alone
			text := enc.EncodeToString([]byte(strings.Repeat("\x00", before) + value))
			out = append(out, text[(before*8+5)/6:(before+len(value))*8/6])
		}
	}
	kept := out[:0]
	for _, f := range out {
		if RuneLen(f) >= LongSecret {
			kept = append(kept, f)
		}
	}
	return kept
}

// everydayWords can stand in a variable: hiding them blanks ordinary output and
// protects nothing.
var everydayShort = regexp.MustCompile("^([a-z]+|[0-9]+)$") // CI=1, STAGE=test, PORT=8080

var everydayWords = []string{"true", "false", "null", "none", "localhost", "default", "production", "staging", "development"}

func longestFirst(items map[string]bool) []string {
	list := SortedKeys(items)
	sort.SliceStable(list, func(i, j int) bool { return RuneLen(list[i]) > RuneLen(list[j]) })
	return list
}

func knownSecrets() (*strings.Replacer, []string, []string) {
	known.Lock()
	defer known.Unlock()
	if known.long == nil {
		long, short := map[string]bool{}, map[string]bool{}
		for v := range known.values {
			if RuneLen(v) < LongSecret {
				short[v] = true
				continue
			}
			for _, f := range secretForms(v) {
				long[f] = true
			}
		}
		lines := map[string]bool{}
		for v := range known.values {
			if parts := SplitLines(v); len(parts) > 1 {
				for _, part := range parts {
					if part = strings.TrimSpace(part); RuneLen(part) >= 4 {
						lines[part] = true
					}
				}
			}
		}
		known.lines = longestFirst(lines)
		known.forms = longestFirst(long)
		pairs := make([]string, 0, 2*len(long))
		for _, f := range known.forms {
			pairs = append(pairs, f, Redacted)
		}
		known.long, known.short = strings.NewReplacer(pairs...), longestFirst(short)
	}
	return known.long, known.short, known.forms
}

// Hide is text without the noted values.
// shortcut: a value under 8 characters goes only where it is a word of its own,
// and one under 4 only after "=" and when it is not a number: hiding "1"
// everywhere would leave nothing to read. Upgrade if short secrets inside longer
// words matter.
func Hide(text string) string {
	if text == "" {
		return text
	}
	long, short, _ := knownSecrets()
	text = long.Replace(text)
	for _, value := range short {
		tiny := RuneLen(value) < 4
		if tiny && strings.Trim(value, "0123456789") == "" {
			continue
		}
		before := beforeWord
		if tiny {
			before = "="
		}
		for at := 0; ; {
			next := strings.Index(text[at:], value)
			if next < 0 {
				break
			}
			at += next
			end := at + len(value)
			opens := !tiny
			if at > 0 {
				opens = strings.IndexByte(before, text[at-1]) >= 0
			}
			if opens && (end == len(text) || strings.IndexByte(afterWord, text[end]) >= 0) {
				text, end = text[:at]+Redacted+text[end:], at+len(Redacted)
			}
			at = end
		}
	}
	return text
}

// HideTail is Hide for the last keep characters of an output that is stored
// only from some point on: the value that was cut there is gone too. The cut
// comes first, so that what is hidden cannot bring back what was dropped.
func HideTail(text string, keep int) string {
	cut := len(text) >= keep
	text = Tail(text, keep)
	if cut {
		rest := strings.TrimLeft(text, "\ufffd") // a character that was cut
		most := 0
		_, _, forms := knownSecrets()
		if len(rest) >= 4 {
			for _, form := range forms {
				for at := 1; at < len(form); at++ {
					next := strings.Index(form[at:], rest[:4])
					if next < 0 {
						break
					}
					if at += next; strings.HasPrefix(rest, form[at:]) {
						most = max(most, len(form)-at)
					}
				}
			}
		}
		if most > 0 {
			text = Redacted + rest[most:]
		}
	}
	return Hide(text)
}

// HideCut is Hide for a text that can end inside a value: the part of the value
// that is there goes too.
func HideCut(text string) string {
	_, _, forms := knownSecrets()
	body := strings.TrimRight(text, "\ufffd") // a character that was cut
	first := len(body)
	for _, form := range forms {
		for at := max(0, len(body)-len(form)); at < first; at++ {
			next := strings.Index(body[at:], form[:4])
			if next < 0 {
				break
			}
			if at += next; strings.HasPrefix(form, body[at:]) {
				first = min(first, at)
			}
		}
	}
	if first < len(body) {
		text = body[:first] + Redacted
	}
	return Hide(text)
}

// HideLine is Hide for one line of an output, or a piece of a long one: it can
// begin and end inside a value, or be one line of a value that has several.
func HideLine(line string) string {
	line = HideCut(line)
	line = HideTail(line, RuneLen(line))
	known.Lock()
	lines := known.lines
	known.Unlock()
	for _, part := range lines {
		line = strings.ReplaceAll(line, part, Redacted)
	}
	return line
}

// HideAll is Hide for every text in a JSON-like value.
func HideAll(value any) any {
	switch t := value.(type) {
	case string:
		return Hide(t)
	case M:
		out := M{}
		for k, v := range t {
			out[k] = HideAll(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = HideAll(v)
		}
		return out
	case []string:
		return HideStrings(t)
	}
	return value
}

// HideStrings is Hide for each text of a list.
func HideStrings(list []string) []string {
	var out []string
	for _, s := range list {
		out = append(out, Hide(s))
	}
	return out
}

// NoteURLSecret notes a value that a url holds: a server can print it as it came or decoded.
func NoteURLSecret(name, value string) {
	NoteSecret(name, value, 1)
	NoteSecret(name, percentPair.ReplaceAllStringFunc(value, func(code string) string { // a stray "%" stays, as in curl and urllib
		plain, _ := hex.DecodeString(code[1:])
		return string(plain)
	}), 1)
}
