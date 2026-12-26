package parity

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// Both CLIs hide the same in random texts that hold made-up values in quotes, in
// codes, and in base64 and hex: one or two layers, with line breaks, columns and
// prefixes, cut or not.
func TestParityCodedSecrets(t *testing.T) {
	r := rand.New(rand.NewSource(20))
	word := func(n int) string {
		letters, out := []rune("abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789+/_-.$ é"), make([]rune, n)
		for i := range out {
			out[i] = letters[r.Intn(len(letters))]
		}
		return "q" + string(out) + "7"
	}
	wrap := func(text string, width int) string {
		return regexp.MustCompile(fmt.Sprintf(`.{1,%d}`, width)).ReplaceAllString(text, "$0\n")
	}
	codes := []func(string) string{
		func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
		func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) },
		func(s string) string { return wrap(base64.StdEncoding.EncodeToString([]byte(s)), 20+r.Intn(60)) },
		func(s string) string { return wrap(hex.EncodeToString([]byte(s)), 60) },
		func(s string) string { return hex.Dump([]byte(s)) },
		func(s string) string {
			return regexp.MustCompile(`.{4}`).ReplaceAllString(wrap(hex.EncodeToString([]byte(s)), 32), "$0 ")
		},
	}
	each := func(pattern, with string) func(string) string {
		return func(s string) string { return regexp.MustCompile(pattern).ReplaceAllString(s, with) }
	}
	bytesAs := func(format string) func(string) string { // those of a letter that is not ASCII, or each
		return func(s string) string {
			var out strings.Builder
			for _, c := range []byte(s) {
				if c < 0x80 && c != '/' && c != '$' {
					out.WriteByte(c)
				} else {
					fmt.Fprintf(&out, format, c)
				}
			}
			return out.String()
		}
	}
	twice := func(s string) string {
		data, _ := json.Marshal(s)
		data, _ = json.Marshal(string(data))
		return string(data)
	}
	for range 2 { // as often as the others
		codes = append(codes, each(`.`, `\$0`), each(`[$]`, `$$$$`), bytesAs(`\%03o`), bytesAs(`\x%02x`), bytesAs(`%%%02X`), each(`/`, `&#x2F;`), twice)
	}
	around := []func(string) string{
		func(s string) string { return s },
		func(s string) string { return "some words before " + s + " and after\n" },
		func(s string) string { return regexp.MustCompile(`(?m)^`).ReplaceAllString(s, "web-1  | ") },
		func(s string) string { data, _ := json.Marshal(map[string]string{"v": s}); return string(data) },
		func(s string) string { return strings.ReplaceAll(s, "/", `\/`) },
	}
	// How docker and compose repeat a line of an env file, whole and in pieces, between other signs.
	said := []string{"variable '", "' contains whitespaces", "no variable name on line '", "'", "'.\nSee 'docker run --help'.", "invalid utf8 bytes at line 7: [", "80 61 71", "]", "].\n",
		"poorly formatted environment: ", "invalid env file (/x): ", "failed to read /x: ", "failed to read /x: line 3: ", "failed to read /x: line 3: unexpected character \"é\" ", "unterminated quoted value ", `in variable name "`, `"`, `Invalid template: "`, `invalid environment variable "`,
		`": contains nul byte`, "\n", "\n", "\n\nRun 'docker ", "\x1b[1m", "\x1b[0m", "\x1b[", "\r", "\r\n", "\x00", "\ufffd", "\x1b]0;t\x07", "\x1b[1", "\x1b", "é", "\u2028", "A: b", " "}
	var values, texts, got []string
	for _, n := range []int{3, 4, 6, 10, 20, 38, 90, 300} {
		values = append(values, word(n))
		util.NoteSecret("PARITY_KEY", values[len(values)-1], 1)
	}
	for range 450 {
		text := word(r.Intn(40)) + ":" + values[r.Intn(len(values))] + ":" + word(r.Intn(40))
		for range 1 + r.Intn(2) {
			text = around[r.Intn(len(around))](codes[r.Intn(len(codes))](text))
		}
		if r.Intn(3) == 0 {
			text = text[r.Intn(len(text)):]
		}
		text = strings.ToValidUTF8(text, "")
		if len(texts)%6 == 0 {
			for range r.Intn(12) {
				text += said[r.Intn(len(said))]
			}
		} else if len(texts)%6 == 1 {
			text = ""
			for range 1 + r.Intn(9) {
				text += said[r.Intn(len(said))]
			}
		}
		texts, got = append(texts, text), append(got, util.Hide(text), util.HideTail(text, len(text)), util.HideCut(text))
	}
	in, _ := json.Marshal([][]string{values, texts})
	cmd := exec.Command(python, "-I", "-c", `import json, sys
sys.path.insert(0, sys.argv[1])
from ajx import known_values as k
values, texts = json.load(sys.stdin)
for v in values: k.note("PARITY_KEY", v)
json.dump([f for t in texts for f in (k.hide(t), k.hide_tail(t, len(t.encode())), k.hide_cut(t))], sys.stdout)`, filepath.Join(root, "skills", "ajx", "lib"))
	cmd.Stdin, cmd.Stderr = strings.NewReader(string(in)), os.Stderr
	out, err := cmd.Output()
	var want []string
	if err != nil || json.Unmarshal(out, &want) != nil || len(want) != len(got) {
		t.Fatal(err, len(want), len(got))
	}
	hidden := 0
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%q\npython %q\ngo     %q", texts[i/3], want[i], got[i])
		}
		if strings.Contains(got[i], util.Redacted) {
			hidden++
		}
	}
	if hidden < len(got)/2 {
		t.Errorf("only %d of %d texts had something to hide", hidden, len(got))
	}
}
