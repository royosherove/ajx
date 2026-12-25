package util

import (
	"encoding/base64"
	"encoding/hex"
	"iter"
	"os"
	"regexp"
	"slices"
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

const beforeWord, afterWord = "\x00 \t\r\n\"'`=:,;([{<>&@", "\x00 \t\r\n\"'`,;)]}<>&@\\"

var known struct {
	sync.Mutex
	values map[string]bool
	ready  bool // the lists below are made when first needed
	forms  []string
	short  []string
	lines  []string           // of the values that have more than one
	plain  map[string][]probe // of the forms of the long values that are no base64 or hex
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
			known.ready = false
		}
	}
}

var (
	percentPair  = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	structured   = regexp.MustCompile(`[\n"]|://`) // a file or an address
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

// secretForms are the ways in which programs commonly print value, itself
// included; without coded those that can stand in base64 or hex: of a file or an
// address only itself and as JSON.
func secretForms(value string, coded bool) []string {
	out := []string{value}
	text := PyQuote(value)
	text = text[1 : len(text)-1]
	for _, t := range []string{text, asciiOnly(text)} {
		out = append(out, t, strings.ReplaceAll(t, "/", `\/`), strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(t))
	}
	for _, line := range strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' }) { // a key file, line by line
		if line = strings.TrimSpace(line); RuneLen(line) >= 16 {
			out = append(out, line)
		}
	}
	if !coded && structured.MatchString(value) {
		return slices.DeleteFunc(out, func(f string) bool { return RuneLen(f) < LongSecret })
	}
	quoted := percent(value, "")
	out = append(out, quoted, percentCode.ReplaceAllStringFunc(quoted, strings.ToLower), strings.ReplaceAll(quoted, "%20", "+"))
	for _, safe := range []string{"/", "!'()*", "$&+=:@", ";,/?:@&=+$!*'()#"} { // Python, JavaScript, Go, JavaScript for a whole url
		out = append(out, percent(value, safe))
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
		bashEscaped.ReplaceAllString(value, `\$0`), repr)
	encodings := []*base64.Encoding{base64.StdEncoding, base64.URLEncoding}
	if coded {
		out = append(out, hex.EncodeToString([]byte(value)), strings.ToUpper(hex.EncodeToString([]byte(value))))
	} else {
		encodings = nil
	}
	for _, enc := range encodings {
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
	return slices.DeleteFunc(out, func(f string) bool { return RuneLen(f) < LongSecret })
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

// knownSecrets are the forms of the long values, the short values, and the places
// to look for in decoded bytes.
func knownSecrets() (forms, short []string, plain map[string][]probe) {
	known.Lock()
	defer known.Unlock()
	if !known.ready {
		long, short, plain := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for v := range known.values {
			if RuneLen(v) < LongSecret {
				short[v] = true
				continue
			}
			for _, f := range secretForms(v, true) {
				long[f] = true
			}
			parts := []string{v}
			for _, pattern := range signIn {
				for _, m := range pattern.FindAllStringSubmatch(v, -1) {
					parts = append(parts, m[1])
				}
			}
			for _, part := range parts {
				for _, f := range secretForms(part, false) {
					plain[f] = true
				}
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
		known.forms, known.plain = longestFirst(long), probesOf(plain)
		known.short, known.ready = longestFirst(short), true
	}
	return known.forms, known.short, known.plain
}

// span is a part of a text: from, to.
type span [2]int

// places are those where part stands in text.
func places(text, part string) iter.Seq[int] {
	return func(yield func(int) bool) {
		for at := strings.Index(text, part); at >= 0 && yield(at); {
			next := strings.Index(text[at+1:], part)
			if next < 0 {
				return
			}
			at += 1 + next
		}
	}
}

// words tells where a short value stands as a word of its own.
// shortcut: a value under 8 characters goes only where it is a word of its own,
// and one under 4 only after "=" and when it is not a number: hiding "1"
// everywhere would leave nothing to read. Upgrade if short secrets inside longer
// words matter.
func words(text string, short []string) (found []span) {
	for _, value := range short {
		tiny, before := RuneLen(value) < 4, beforeWord
		if tiny {
			before = "="
		}
		if tiny && strings.Trim(value, "0123456789") == "" {
			continue
		}
		for at := range places(text, value) {
			end := at + len(value)
			if (at == 0 && !tiny || at > 0 && strings.IndexByte(before, text[at-1]) >= 0) &&
				(end == len(text) || strings.IndexByte(afterWord, text[end]) >= 0) {
				found = append(found, span{at, end})
			}
		}
	}
	return found
}

// publicHost is a host with a path of small letters. A part of a host with a
// digit or a capital and more than 12 characters can be a secret, and so can what
// stands before an "@".
const publicHost = `(?:(?:[A-Za-z0-9-]{1,12}|[a-z-]{1,30}[0-9]{0,3})\.){1,9}[A-Za-z]{2,11}(?::[0-9]{1,5})?(?:\\?/[a-z_.-]{1,30}){0,9}/?`

// publicParts are what many values hold and what is no secret: harmless base64
// holds it too. The BEGIN line and what each RSA key begins with, the header of a
// JWT, a kind of key, the names and Google's addresses in a JSON file, a scheme,
// a host. signIn is that of an address, or its password, or a password in a JSON
// file; they are looked for on their own too.
var (
	publicParts = []*regexp.Regexp{
		regexp.MustCompile(`(-----(?:BEGIN|END)(?:[A-Z0-9+]|\\? |%20)+-----|MII[A-Za-z0-9+/]{2,11}ANBgkqhkiG9w0BAQEFAA|^eyJ(?:hbGci|0eXAi|raWQi)[A-Za-z0-9_-]*\.` +
			`|^sk-ant-[a-z]+[0-9]+-|(?:^|\n)[A-Za-z_]{1,40}=|service_account|googleapis\.com|https://[a-z0-9]{1,11}\.google(?:apis)?\.com/[a-z0-9/]{0,24}` +
			`|[\s\v,{\\]{0,40}"(?:[A-Za-z_.-]|x509){1,40}\\?"[\s\v\\]{0,9}:[\s\v\\]{0,9}"?|[a-z][a-z0-9+.-]{0,11}(?::|%3[Aa])(?:\\?/|%2[Ff]){2})`),
		regexp.MustCompile(`(?:\\?/|%2[Ff]){2}(` + publicHost + `)(?:[^A-Za-z0-9@.-]|$)`),
		regexp.MustCompile(`(?:/|%2[Ff])[^\s\v";]{0,400}((?:@|%40)` + publicHost + `)(?:[^A-Za-z0-9@.-]|$)`)}
	signIn = []*regexp.Regexp{
		regexp.MustCompile(`(?s)^[a-z][a-z0-9+.-]*://(?:[^:/@\s\v]*:)?(.{8,})@[^@]*$`),
		regexp.MustCompile(`(?i)(?:pass|secret|token|key)[a-z_]{0,20}"[\s\v]{0,9}:[\s\v]{0,9}"([^"\\]{8,200})"`)}
)

// probe is a place in a value; counts has how many characters before each place
// of it are no space and not public.
type probe struct {
	value  string
	counts []int
	at     int
}

// probesOf are every fourth place of the values, by the 4 characters there; of
// the same 4 the first eight.
func probesOf(values map[string]bool) map[string][]probe {
	out := map[string][]probe{}
	for _, value := range SortedKeys(values) {
		counts, seen := make([]int, len(value)+1), map[string]int{}
		own := []byte(value)
		for _, pattern := range publicParts {
			for _, m := range pattern.FindAllStringSubmatchIndex(value, -1) {
				copy(own[m[2]:m[3]], strings.Repeat(" ", m[3]-m[2]))
			}
		}
		for i, c := range own {
			counts[i+1] = counts[i]
			if c != ' ' {
				counts[i+1]++
			}
		}
		if counts[len(value)] < 4 {
			continue
		}
		public := counts[len(value)] < LongSecret // nothing much else in it: only the whole of it is looked for
		for i := 0; i+4 <= len(value); i += 4 {
			four := value[i : i+4]
			if seen[four]++; seen[four] <= 8 && (public || counts[i] < counts[i+4]) {
				out[four] = append(out[four], probe{value, counts, i})
			}
		}
	}
	return out
}

// pieces tells where a whole value stands, or 12 or more characters in a row of
// one, or 7 at an end of the text that cuts it. Spaces and what is public do not
// count.
func pieces(text string, probes map[string][]probe) (found []span) {
	seen := map[string][]bool{}
	for at := 0; at+4 <= len(text); at++ {
		for _, p := range probes[text[at:at+4]] {
			covered := seen[p.value]
			if covered != nil && covered[at] && covered[at+3] {
				continue
			}
			a, b, left, right := at, at+4, p.at, p.at+4
			for a > 0 && left > 0 && text[a-1] == p.value[left-1] {
				a, left = a-1, left-1
			}
			for b < len(text) && right < len(p.value) && text[b] == p.value[right] {
				b, right = b+1, right+1
			}
			size := p.counts[right] - p.counts[left]
			if b-a == len(p.value) || size >= 12 || size >= 7 && (a < 3 && left > 0 || b > len(text)-4 && right < len(p.value)) {
				if covered == nil {
					covered = make([]bool, len(text))
					seen[p.value] = covered
				}
				for i := a; i < b; i++ {
					covered[i] = true
				}
				found = append(found, span{a, b})
			}
		}
	}
	return found
}

// What stands between the pieces of one base64 or hex text: a line break written
// as "\n", the columns of xxd, od, hexdump, curl --trace and the like (offset and
// characters), and what a log puts in front of each line or behind it.
const dumpOffset = `(?:.{0,200}?[^0-9a-z\n])??(?:0x)?[0-9a-f]{4,16}`

var (
	codeDumps = []*regexp.Regexp{
		regexp.MustCompile(`(?mi)^((?:` + dumpOffset + `[ \t])?[ \t]*)[0-9a-f]{2,64}(?:[ \t]+[0-9a-f]{2,64})*([ \t]+[|>].*|[ \t\r]*)$`),
		regexp.MustCompile(`(?mi)^((?:` + dumpOffset + `:)?[ \t]*)[0-9a-f]{2,64}(?: [0-9a-f]{2,64})*(  .*)$`),
		regexp.MustCompile(`(?mi)^(` + dumpOffset + `(?::|[ \t]-)?[ \t]+)(?:[0-9a-f]{2}[ \t-]{1,2}){1,16}(.*)$`)}
	codeBase64    = regexp.MustCompile(`([A-Za-z0-9+/_-]+)`)
	codeBase64End = regexp.MustCompile(`[A-Za-z0-9+/_-]+=*`)
	codeHex       = regexp.MustCompile(`(?i)\b(?:0?x)?([0-9a-f]+)\b|([0-9a-f]{8,})`)
	codeHexGap    = regexp.MustCompile(`^[\s:,x\\-]*$`)
)

var (
	codeNoise = strings.NewReplacer(Redacted, strings.Repeat(" ", len(Redacted)), `\n`, "  ", `\r`, "  ", `\t`, "  ")
	codeLines = strings.NewReplacer(Redacted, strings.Repeat(" ", len(Redacted)), `\n`, " \n", `\r`, "  ", `\t`, "  ")
)

// blanked is text with spaces for each group of pattern.
func blanked(text string, pattern *regexp.Regexp) string {
	out := []byte(text)
	for _, m := range pattern.FindAllStringSubmatchIndex(text, -1) {
		for g := 2; g < len(m); g += 2 {
			for i := m[g]; i < m[g+1]; i++ {
				out[i] = ' '
			}
		}
	}
	return string(out)
}

// column is text with one piece of base64 of each line: the longest that the
// lines around it do not have too, or for a short rest the one below the piece
// before.
func column(text string) string {
	lines, below, sign := strings.Split(text, "\n"), 0, ""
	found := make([][][]int, len(lines)+2) // of line n: n+1
	for n, line := range lines {
		before := sign
		sign = line[:min(1, len(line))]
		if (sign == "+" || sign == "-") && (before == "+" || before == "-" || before == " ") { // git diff
			lines[n] = " " + line[1:]
		}
		found[n+1] = codeBase64End.FindAllStringIndex(lines[n], -1)
	}
	whole := slices.Clone(lines)
	for n, line := range whole {
		best, under := []int{0, 0}, []int(nil)
		for _, m := range found[n+1] {
			if slices.ContainsFunc([]int{n - 1, n + 1}, func(other int) bool {
				i, there := slices.BinarySearchFunc(found[other+1], m, slices.Compare)
				return there && whole[other][found[other+1][i][0]:m[1]] == line[m[0]:m[1]]
			}) {
				continue
			}
			if m[1]-m[0] > best[1]-best[0] {
				best = m
			}
			if m[0] == below {
				under = m
			}
		}
		if best[1]-best[0] < 16 && under != nil {
			best = under
		}
		below = best[0]
		lines[n] = strings.Repeat(" ", best[0]) + line[best[0]:best[1]] + strings.Repeat(" ", len(line)-best[1])
	}
	return strings.Join(lines, "\n")
}

// codings are the ways to read a text; turned: od -x, hexdump and xxd -e print
// the bytes of a number, of two to eight bytes, the other way round.
var codings = []struct {
	pattern     *regexp.Regexp
	fill        string
	size, count int // characters of a group, and its bytes
	turned      bool
}{{codeBase64, "A", 4, 3, false}, {codeHex, "0", 2, 1, false}, {codeHex, "0", 2, 1, true}}

// coded tells where text holds a value in base64 or hex, or in that again. All
// pieces are decoded as one text, from each place where a group can begin, so it
// does not matter what stands before them and where the lines break.
func coded(text string, long map[string][]probe, short []string, layers int) (spans []span) {
	blank, inDump := codeLines.Replace(text), false
	views := map[string]bool{blank: false} // true: a dump
	if strings.Contains(text, "\n") {
		views[column(codeNoise.Replace(text))] = false
	}
	for _, pattern := range codeDumps {
		if dump := blanked(blank, pattern); dump != blank {
			views[dump] = true
		}
	}
	for view, dump := range views {
		for _, kind := range codings {
			var found []span
			longest, whole := 0, 0
			for _, m := range kind.pattern.FindAllStringSubmatchIndex(view, -1) {
				a, b := max(m[2], m[len(m)-2]), max(m[3], m[len(m)-1])
				found, longest, whole = append(found, span{a, b}), max(longest, b-a), whole+b-a
			}
			turned := func(f span) bool { n := f[1] - f[0]; return kind.turned && n >= 4 && n <= 16 && n%2 == 0 }
			// A short value has to be a word: also with a gap between the pieces, and between those of a row of hex.
			for mode := range 3 {
				if whole < 6 || mode > 0 && (len(short) == 0 || kind.size == 4 && (mode == 2 || longest < 6)) {
					continue
				}
				gap := strings.Repeat(kind.fill, 4*min(mode, 1))
				var stream []byte
				var starts []int
				for i, f := range found {
					if i > 0 && !(mode < 2 && kind.size == 2 && codeHexGap.MatchString(view[found[i-1][1]:f[0]])) {
						stream = append(stream, gap...)
					}
					starts = append(starts, len(stream))
					if turned(f) {
						for at := f[1] - 2; at >= f[0]; at -= 2 {
							stream = append(stream, view[at:at+2]...)
						}
					} else {
						stream = append(stream, view[f[0]:f[1]]...)
					}
				}
				for skip := range kind.size {
					part := string(stream[skip:])
					part += strings.Repeat(kind.fill, (kind.size-len(part)%kind.size)%kind.size)
					var data []byte
					if kind.size == 4 {
						data, _ = base64.StdEncoding.DecodeString(strings.NewReplacer("-", "+", "_", "/").Replace(part))
					} else {
						data, _ = hex.DecodeString(part)
					}
					inside := append(pieces(string(data), long), words(string(data), short)...)
					if layers > 1 {
						inside = append(inside, coded(string(data), long, short, layers-1)...)
					}
					place := func(at, end int) int { // end: 0 for the first, 1 for the last character of a value
						i := sort.SearchInts(starts, at+1) - 1
						if turned(found[i]) {
							return found[i][end] - end
						}
						return min(found[i][0]+at-starts[i], found[i][1]-1)
					}
					for _, in := range inside {
						// the characters that hold a bit of it
						first, last := place(in[0]*kind.size/kind.count+skip, 0), place((in[1]*kind.size-1)/kind.count+skip, 1)+1
						if dump {
							inDump = true
							line := len(text)
							if i := strings.IndexByte(view[last:], '\n'); i >= 0 {
								line = last + i
							}
							if view[last:line] != blank[last:line] { // the column of characters
								last = line
							}
						}
						spans = append(spans, span{first, last})
					}
				}
			}
		}
	}
	if inDump { // that column in a first line without its beginning
		spans = append(spans, pieces(text, long)...)
	}
	return spans
}

// without is text with Redacted for the spans; those that overlap go as one.
func without(text string, spans []span) string {
	slices.SortFunc(spans, func(a, b span) int { return slices.Compare(a[:], b[:]) })
	var out strings.Builder
	end := 0
	for _, s := range spans {
		if s[0] >= end {
			out.WriteString(text[end:s[0]] + Redacted)
		}
		end = max(end, s[1])
	}
	return out.String() + text[end:]
}

// Hide is text without the noted values.
func Hide(text string) string {
	if text == "" {
		return text
	}
	forms, short, plain := knownSecrets()
	if len(forms) == 0 && len(short) == 0 {
		return text
	}
	words4 := short // no shorter one: "=x" stands in many a decoded byte
	for len(words4) > 0 && RuneLen(words4[len(words4)-1]) < 4 {
		words4 = words4[:len(words4)-1]
	}
	spans := coded(text, plain, words4, 2)
	for _, form := range forms {
		for at := range places(text, form) {
			spans = append(spans, span{at, at + len(form)})
		}
	}
	text = without(text, spans)
	return without(text, words(text, short))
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
		forms, _, _ := knownSecrets()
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
func HideCut(text string) string { return Hide(withoutEnd(text)) }

// withoutEnd is text without the part of a value at its end.
func withoutEnd(text string) string {
	forms, _, _ := knownSecrets()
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
	return text
}

// HideLine is Hide for one line of an output, or a piece of a long one: it can
// begin and end inside a value, or be one line of a value that has several.
func HideLine(line string) string {
	line = withoutEnd(line)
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
