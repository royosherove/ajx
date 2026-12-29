package util

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"iter"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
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

// What stands in the record of a version whose text could hold a value that ajx did not find: all of it, or what comes after its number.
const (
	NotKept     = "not kept: "
	RestNotKept = " (the rest is not kept)"
)

// VersionInPart: the record of a version holds only a part of what the program said, so it does not tell two builds apart.
func VersionInPart(text string) bool {
	return strings.HasPrefix(text, NotKept) || strings.HasSuffix(text, RestNotKept) || strings.Contains(text, Redacted)
}

var versionNumber = regexp.MustCompile(`(?:^|[^\w.-])(\d{1,5}(?:\.\d{1,5}){1,3})(?:$|[^\w.])`)

// VersionNumber is the first number in what a program says of its version, "" for none.
func VersionNumber(text string) string {
	if m := versionNumber.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

const unread = "<redacted: ajx failed as it looked for secrets in this text>"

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

// wordEnd: a colon or a full stop behind a word ends it only before a space, a new line or a port.
var wordEnd = regexp.MustCompile(`^[:.]?([ \n]|$)|^:[0-9<]`)

const beforeWord, afterWord = "\x00\a\x1b \t\r\n\"'`=:,;([{<>&@#?", "\x00\a\x1b \t\r\n\"'`,;)]}<>&@\\#?"

var known struct {
	sync.Mutex
	values map[string]bool
	sure   map[string]int // those of them whose variable's name says that they are a secret: 2, a password; 1, a key or a token
	ready  bool           // what secretLists holds is made when first needed
	lists  secretLists
}

type secretLists struct {
	long        []needle // the long values, with their base64 and hex
	plain       []needle // without these
	short       []string
	shortQuoted []needle
	short4      []string           // those to look for in base64 and hex: no shorter one, "=x" stands in many a decoded byte
	lines       []needle           // of the values that have more than one
	quoted      []needle           // what a decoded text can hold in quotes
	probes      map[string][]probe // of the long values, for decoded bytes
	keys        map[string][]probe // of private keys, whose lines can be broken anew
	places      []secretPlaces     // for brokenPieces, and how it finds them
	seeds       map[string][]seed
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

var (
	typedSecret = regexp.MustCompile(`TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|KEY(_|$)|(^|_)(PASS|PWD|PIN|COOKIE)(_|$)`)
	typedToo    = regexp.MustCompile(`PASSPHRASE|PASSCODE|PSWD|PINCODE|(KEYS?|COOKIES|(^|_)(PASS|PWD|PW|PATS?|JWT|CREDS?|AUTHORIZATION|BEARER)|[A-Z](PASS|PWD|PW))_?[0-9]*$`)
	typedOther  = regexp.MustCompile(`(BY|COM)PASS_?[0-9]*$|^OLDPWD$`)
	perhapsOn   = regexp.MustCompile(`(AUTH|JWT|COOKIES|KEYS_?[0-9]*)$`)
	oracle      = regexp.MustCompile(`(?:^|[\s\v])(?:jdbc:oracle:[a-z]+:[^/@\s\v]*/([^\s\v]+)@|[^/:@\s\v]+/([^\s\v]+)@//)`) // scott/x@//db:1521/XE
	offsetCut   = regexp.MustCompile(`^(?:[0-9a-f]{0,8}: | )`)
	keyList     = regexp.MustCompile(`(KEYS|COOKIES)_?[0-9]*$`)
	listOfNames = regexp.MustCompile(`^[A-Za-z_.,:*+ '"\[\]-]+$`)
	secretKeys  = regexp.MustCompile(`(API|ACCESS|PRIVATE|AUTH|SERVICE|SIGNING|ENCRYPTION|MASTER|LICENSE|SSH|DEPLOY)_?KEYS`)
	jsonPlain   = regexp.MustCompile(`":[\s\v]*(?:-?[0-9][0-9.eE+-]{0,6}|true|false|null)([\s\v]*[,}\]])`)
	redisAuth   = regexp.MustCompile(`REDIS.*AUTH$`)
	integrity   = regexp.MustCompile(`sha[0-9]{3}-`)
	oneCapital  = regexp.MustCompile(`[A-Z]`)
	settingP    = regexp.MustCompile(`(^|[\s\v])-p[a-z-]*=[^\s\v]*`)
	signedIn    = []*regexp.Regexp{regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]{0,20}://[^:/?#\s\v"'@]*:([^\s\v"'<>]+)@`), regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]{0,20}://[^:/?#\s\v"'@]*:([^\r\n]+)@`)}
	noSignIn    = regexp.MustCompile(`^([0-9]{1,5}[/?#,\s\v]|[\s\v])`)                                  // a port
	userFirst   = regexp.MustCompile(`^([^:/@\s\v"'{]{1,64}):([^\s\v]+)@[A-Za-z0-9.-]*(\(|:[0-9]|/|$)`) // app:x@tcp(db:3306)/shop
	offsetFirst = regexp.MustCompile(`(?m)^([0-9a-f]{4,8}): `)
	sourceLine  = regexp.MustCompile(`([^\s\v\x{2502}|])[ \t]+[^\s\v:@]{1,100}:[0-9]{1,6}$`) // behind a text: alone in its line, or behind an "@", it is the end of an address
)

// TypedSecret is stricter than NamesASecret, for a value typed into the trial
// file: KEYBOARD and AUTHOR hold no secret.
func TypedSecret(name string) bool {
	up := strings.ToUpper(name)
	return (typedSecret.MatchString(up) || typedToo.MatchString(up)) && !typedOther.MatchString(up)
}

// TypedValueIsSecret reports whether a value that the trial file gives to the
// variable name is a secret, or holds one. The name says so, or the value is an
// address with a sign-in, has a password beside a name (`Password=...;`) or a
// token behind `Bearer`, or looks random. A commit, a digest and an identifier
// look so too: small letters and digits alone count only in the address of a webhook.
func TypedValueIsSecret(name, value string) bool {
	up := strings.ToUpper(name)
	if typedSecret.MatchString(up) && TypedSecret(name) {
		return true
	}
	// REDIS_AUTH=disabled and SORT_KEYS=created_at are none.
	listed := keyList.MatchString(up) && listOfNames.MatchString(value) && !secretKeys.MatchString(up)
	if perhapsOn.MatchString(up) && RuneLen(value) < 12 && plainWord.MatchString(value) || listed {
	} else if TypedSecret(name) || redisAuth.MatchString(up) ||
		signInName.MatchString(up) && !strings.Contains(value, "://") && (strings.Contains(value, ":") || !nameLike.MatchString(value)) {
		return true
	}
	mayBe, hook := !publicName.MatchString(up) && !integrity.MatchString(value), strings.Contains(strings.ToLower(value), "hook")
	random := func(token string) bool { return mayBe && looksRandom(token) && (hook || oneCapital.MatchString(token)) }
	for _, text := range []string{strings.TrimSpace(value), decodedText(value, 16)} {
		if oracle.MatchString(text) {
			return true
		}
		for _, pattern := range signedIn {
			for _, m := range pattern.FindAllStringSubmatch(text, -1) {
				if !noSignIn.MatchString(m[1]) {
					return true
				}
			}
		}
		text = jsonPlain.ReplaceAllString(text, `":""$1`) // {"max_tokens": 100}
		if m := userFirst.FindStringSubmatch(text); m != nil && !strings.Contains(text, "@sha256:") && !Contains([]string{"npm", "mailto", "jdbc"}, m[1]) &&
			(m[3] == "(" || !strings.Contains(m[2], "/") && (m[3] != "" || !nameLike.MatchString(m[2]))) {
			return true
		}
		if strings.HasPrefix(text, "arn:") {
			continue
		}
		// Behind a space it is no "user:password": "app:web;tier:db" is none. And "-parallel=4" is not mysql's -p.
		if parts, words := secretsIn(" "+settingP.ReplaceAllString(text, " "), 0, 0, random, nil); len(parts)+len(words) > 0 {
			return true
		}
	}
	return false
}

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
	if RuneLen(value) < LongSecret && !NamesASecret(name) && !TypedSecret(name) && !strings.HasSuffix(strings.ToUpper(name), "PIN") &&
		everydayShort.MatchString(value) {
		return
	}
	known.Lock()
	defer known.Unlock()
	if known.values == nil {
		known.values, known.sure = map[string]bool{}, map[string]int{}
	}
	sure := 0
	if otherName.MatchString(strings.ToUpper(name)) {
	} else if up := strings.ToUpper(name); secretName.MatchString(up) || signInName.MatchString(up) && (strings.Contains(value, ":") || !nameLike.MatchString(value)) {
		sure = 2
	} else if TypedSecret(name) {
		sure = 1
	}
	// A command prints it without its line end, a reader makes "\r\n" one, and bytes that are no text become a mark.
	for _, seen := range []string{value, strings.TrimSpace(value), strings.ReplaceAll(value, "\r\n", "\n"),
		ansiCodes.ReplaceAllString(value, ""), toValidUTF8(value)} {
		if !known.values[seen] || sure > known.sure[seen] {
			known.values[seen], known.sure[seen] = true, max(sure, known.sure[seen])
			known.ready = false
		}
	}
}

var (
	percentPair = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	eachByte    = regexp.MustCompile(`[^\x00-\x7f]`)
	noSignsIn   = regexp.MustCompile(`^[\w.-]*$`)
)

// codedForms are value in base64 and hex: how programs print it so. In all other
// forms spelled finds it.
func codedForms(value string) []string {
	out := []string{hex.EncodeToString([]byte(value)), strings.ToUpper(hex.EncodeToString([]byte(value)))}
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
	return slices.DeleteFunc(out, func(f string) bool { return len(f) < LongSecret })
}

// A program that prints a value puts signs of quoting into it (\, ', ", `, and $
// and % twice) or writes a character as a code: \n, \303, \xc3, \u00fc of a
// shell, C, Python and JSON, %C3 of an address, &quot; of a page, and each of them
// once more for a text inside a text. So a value and a text are compared without
// those signs, once as they stand (bash's `\n` for a quoted n) and once with the
// codes read.
const quoteSigns = "\\'\"$`%"

func isSign(c byte) bool { return strings.IndexByte(quoteSigns, c) >= 0 }

var (
	namedCodes = map[string]string{"a": "\a", "b": "\b", "e": "\x1b", "E": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v", "amp": "&", "lt": "<", "gt": ">", "quot": `"`, "apos": "'"}
	// What is left of a code that was cut: at the end of a text, and at the start.
	codeBegun = regexp.MustCompile(`\\+(?:[uUx]\{?[0-9a-fA-F]{0,7}|[0-7]{0,2})\z|%(?:25)*[0-9a-fA-F]?\z|&(?:amp;)*#?[a-z0-9]{0,6}\z`)
	codeEnded = regexp.MustCompile(`^(?:[uUx]?\{?[0-9a-fA-F]{1,8}\}?(?:\x{FFFD})?|[nrtv]|(?:#?[a-z0-9]{0,5};){1,3})$`)
)

// readCode is a code: from where to where it stands in the text that was read,
// and in the one that holds it.
type readCode struct{ begin, end, from, to int }

// hexAt is the number that the hex digits at the start of text say, least to most
// of them, and where it ends; 0 when there are too few.
func hexAt(text string, least, most int) (number, end int) {
	for end < most && end < len(text) {
		digit := strings.IndexByte("0123456789abcdef", text[end]|0x20)
		if digit < 0 || text[end] < '0' {
			break
		}
		number, end = number<<4+digit, end+1
	}
	if end < least {
		return 0, 0
	}
	return number, end
}

func letter(number int) string { return string(rune(min(number, utf8.MaxRune+1))) }

// codeAt is what the code at the start of text says, and where it ends; 0 when
// there is none. What it takes is _CODE in known_values.py.
func codeAt(text string) (string, int) {
	switch at := 1; text[0] {
	case '%':
		for n := 0; n < 8 && strings.HasPrefix(text[at:], "25"); n++ {
			at += 2
		}
		number, end := hexAt(text[at:], 2, 2)
		if end == 0 && at > 1 {
			return "%", at
		}
		if end > 0 {
			return string([]byte{byte(number)}), at + end
		}
	case '&':
		for n := 0; n < 4 && strings.HasPrefix(text[at:], "amp;"); n++ {
			at += 4
		}
		rest := text[at:]
		for _, name := range []string{"amp", "lt", "gt", "quot", "apos"} {
			if strings.HasPrefix(rest, name) && strings.HasPrefix(rest[len(name):], ";") {
				return namedCodes[name], at + len(name) + 1
			}
		}
		if number, end := 0, 1; strings.HasPrefix(rest, "#") {
			if len(rest) > 1 && rest[1]|0x20 == 'x' {
				number, end = hexAt(rest[2:], 1, 6)
				end += 2
			} else {
				for end < len(rest) && end < 8 && '0' <= rest[end] && rest[end] <= '9' {
					number, end = number*10+int(rest[end]-'0'), end+1
				}
			}
			if end > 1 && rest[end-1] != '#' && rest[end-1]|0x20 != 'x' && strings.HasPrefix(rest[end:], ";") {
				return letter(number), at + end + 1
			}
		}
		if at > 1 {
			return "&", at
		}
	case '\\':
		for at < len(text) && text[at] == '\\' {
			at++
		}
		before, rest := text[:at/2], text[at:]
		if rest == "" {
			return "", 0
		}
		if char := namedCodes[rest[:1]]; char != "" {
			return before + char, at + 1
		}
		number, end := 0, 0
		for end < 3 && end < len(rest) && '0' <= rest[end] && rest[end] <= '7' {
			number, end = number<<3+int(rest[end]-'0'), end+1
		}
		if end > 0 && (end == 3 || end < len(rest)) { // at the end of the text it can go on
			return before + string([]byte{byte(number)}), at + end
		}
		inner := rest[1:]
		if (rest[0] == 'u' || rest[0] == 'x') && strings.HasPrefix(inner, "{") {
			if number, end = hexAt(inner[1:], 1, 6); end > 0 && strings.HasPrefix(inner[1+end:], "}") {
				return before + letter(number), at + end + 3
			}
		}
		switch rest[0] {
		case 'x':
			if number, end = hexAt(inner, 1, 2); end == 2 || end == 1 && len(inner) > 1 {
				return before + string([]byte{byte(number)}), at + 1 + end
			}
		case 'U':
			if number, end = hexAt(inner, 8, 8); end > 0 {
				return before + letter(number), at + 9
			}
		case 'u':
			if number, end = hexAt(inner, 4, 4); end == 0 {
				break
			}
			next := inner[4:]
			signs := len(next) - len(strings.TrimLeft(next, `\`))
			if number>>10 == 0xd800>>10 && signs > 0 && signs <= 16 && strings.HasPrefix(next[signs:], "u") { // the two halves of UTF-16
				if low, end := hexAt(next[signs+1:], 4, 4); end > 0 && low>>10 == 0xdc00>>10 {
					return before + letter(0x10000+(number-0xd800)<<10+low-0xdc00), at + 5 + signs + 5
				}
			}
			return before + letter(number), at + 5
		}
	}
	return "", 0
}

// readCodes is text with its codes read, each behind the backslashes that are
// none of its own. kept: those that begin so stay.
func readCodes(text, kept string) (string, []readCode) {
	if !strings.ContainsAny(text, `\%&`) {
		return text, nil
	}
	var out strings.Builder
	var codes []readCode
	end := 0
	for i := 0; i < len(text); {
		if c := text[i]; c != '\\' && c != '%' && c != '&' || strings.IndexByte(kept, c) >= 0 {
			i++
			continue
		}
		char, size := codeAt(text[i:])
		if size == 0 {
			for i++; text[i-1] == '\\' && i < len(text) && text[i] == '\\'; i++ {
			}
			continue
		}
		out.WriteString(text[end:i])
		codes = append(codes, readCode{out.Len(), out.Len() + len(char), i, i + size})
		out.WriteString(char)
		i += size
		end = i
	}
	return out.String() + text[end:], codes
}

// unsigned is text without the signs of quoting; a form writes a space as "+".
func unsigned(text string) string {
	if !strings.ContainsAny(text, quoteSigns+"+") {
		return text
	}
	out := make([]byte, 0, len(text))
	for i := range len(text) {
		if c := text[i]; c == '+' {
			out = append(out, ' ')
		} else if !isSign(c) {
			out = append(out, c)
		}
	}
	return string(out)
}

// needle is what spelled looks for: a value without the signs, the value, those
// before it, those behind it, and how long it has to stand there. One of nothing
// but signs is looked for as it is: its bare is "".
type needle struct {
	bare, value, before, behind string
	bareBack, valueBack         string // read backwards
	least                       int
	eaten                       string // what stands before it: the rest is looked for
	placed                      bool   // see placedNeedles; user: what stands before it, or ""
	user                        string
}

func needles(values map[string]bool, least int) (out []needle) {
	add := func(text string, long int, eaten string) {
		bare, enough := unsigned(text), 4
		if least == LongSecret {
			enough = 1
		}
		if len(bare) >= enough {
			before := text[:len(text)-len(strings.TrimLeft(text, quoteSigns))]
			one := needle{bare: bare, value: text, before: before, behind: text[len(strings.TrimRight(text, quoteSigns)):], least: long, eaten: eaten}
			if eaten == "" {
				one.bareBack, one.valueBack = reversed(bare), reversed(text)
			}
			out = append(out, one)
		}
	}
	for _, value := range SortedKeys(values) {
		if least == LongSecret && RuneLen(value) >= least && strings.Trim(value, quoteSigns) == "" {
			out = append(out, needle{value: value})
		}
		texts := []string{value}
		// Which of a value's own signs look like codes to a program? One can read them all, or some.
		for _, kept := range []string{"", `\`, "%", "&", `\%`, `\&`, "%&"} {
			meant, _ := readCodes(value+" ", kept)
			texts = append(texts, meant[:len(meant)-1])
		}
		texts = append(texts, eachByte.ReplaceAllStringFunc(value, func(r string) string { return strings.Repeat("\ufffd", len(r)) })) // bash with LC_ALL=C
		texts = append(texts, cmp.Or(latin1(value), value))                                                                            // JavaScript's \xfc
		for i, text := range texts {
			if slices.Index(texts, text) != i {
				continue
			}
			long := 0
			if RuneLen(text) < least { // "%20%20ab" is no "  ab"
				long = len(value)
			}
			add(text, long, "")
			if noSignsIn.MatchString(value) {
				continue
			}
			for _, sign := range []string{"%", `\`} { // one before it takes its first letters for a code: '%fa...%'
				if _, end := codeAt(sign + text); end > 0 && !strings.ContainsAny(text[:end-1], quoteSigns) {
					add(text[end-1:], 0, text[:end-1])
				}
			}
		}
	}
	return out
}

// placedNeedles are needles for passwords of a user, or of "", that are hidden only
// in the place of one, whatever stands around it: before an "@" and behind
// `scheme://user:`, or behind their own user and a ":". No start and no end of one
// counts.
func placedNeedles(user string, passwords map[string]bool) (out []needle) {
	places := map[string]bool{}
	for p := range passwords {
		if strings.Trim(unsigned(p), " \t\n\r\f\v") != "" {
			places[":"+p+"@"] = true
		}
	}
	for _, one := range needles(places, LongSecret) {
		if one.eaten == "" {
			out = append(out, needle{bare: one.bare, value: one.value, placed: true, user: unsigned(user)})
		}
	}
	return out
}

func inPlace(before string, one needle) bool {
	return one.user != "" && strings.HasSuffix(before, one.user) || one.user == "" && userOf.MatchString(before)
}

var (
	userOf          = regexp.MustCompile(`//[^\s\v/:?#]*$`)
	userAndPassword = regexp.MustCompile(`(?:^|://)([^\s\v:/@?#"'{]{1,64}):([^\s\v/]+)@`)
)

// latin1 is text in that encoding, or "".
func latin1(text string) string {
	var out []byte
	for _, r := range text {
		if r > 0xff {
			return ""
		}
		out = append(out, byte(r))
	}
	return string(out)
}

// hasSigns: has told all the signs that value has? "a-b" is no `"a"-"b"`.
func hasSigns(told, value string) bool {
	for _, sign := range strings.Split(quoteSigns, "") {
		if n := strings.Count(value, sign); n > 0 && strings.Count(told, sign) < n {
			return false
		}
	}
	return true
}

// found is a value that spelled found; of a cut one value is nil, or has only
// what stands before it.
type foundValue struct {
	a, b  int
	value *needle
}

// spelled tells where text holds one of values, in any way of quoting. start,
// end: it can begin, or end, inside one; that many bytes of it are enough.
// broken: a piece of one can stand anywhere, see brokenPieces.
func spelled(text string, values []needle, start, end int, broken bool) (spans []span) {
	for _, value := range values {
		if value.bare == "" {
			for at := range places(text, value.value) {
				spans = append(spans, span{at, at + len(value.value)})
			}
		}
	}
	for _, f := range spelledIn(text, values, start, end, broken, 3) {
		if f.value != nil {
			if !strings.HasSuffix(text[:f.a], f.value.eaten) {
				continue
			}
			if f.a -= len(f.value.eaten); f.b-f.a < f.value.least {
				continue
			}
		}
		spans = append(spans, span{f.a, f.b})
	}
	return spans
}

// beforeSecret is an address, with its user; settings; a kind of key; JSON.
var beforeSecret = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*://([^\s\v:/@?#]*:)?|[\w.-]+(?: [\w.-]+)?=|[\w-]+ |\{)`)

// beginning is where in a value its secret begins; sure: `scheme://user:` before
// it tells that it is a password; behind: how much stands behind its last secret.
type beginning struct {
	at     int
	sure   bool
	behind int
}

// tokensIn finds parts that secretsIn does not know, a token in the path: 8
// characters or more, letters and digits. The host, the user and the names of
// settings are none.
func tokensIn(value, bare string) (out []span) {
	named := len(unsigned(namedFirst.FindString(value)))
	for _, m := range alnums.FindAllStringIndex(bare, -1) {
		if one := bare[m[0]:m[1]]; m[0] >= named && len(one) >= LongSecret && mixed.MatchString(one) && !plainPart.MatchString(one) {
			out = append(out, span{m[0], m[1]})
		}
	}
	return out
}

// publicStart tells where in a value, without the signs, its secret begins: 0
// when no form tells. A random key has parts too.
func publicStart(value string, parts, words map[string]bool) beginning {
	form := beforeSecret.FindStringSubmatchIndex(value)
	if form == nil {
		return beginning{}
	}
	bare, last := unsigned(value), -1
	first, password := -1, -1
	if form[2] >= 0 && signInEnd.MatchString(value[form[1]:]) {
		password = len(unsigned(value[:form[1]]))
		first = password
		last = len(unsigned(value[:strings.LastIndexByte(value, '@')]))
	}
	for _, some := range []map[string]bool{parts, words} {
		for part := range some {
			if at := strings.Index(bare, unsigned(part)); at >= 0 {
				if first < 0 || at < first {
					first = at
				}
				last = max(last, strings.LastIndex(bare, unsigned(part))+len(unsigned(part)))
			}
		}
	}
	token := -1
	for _, m := range tokensIn(value, bare) {
		if token < 0 {
			token = m[0]
		}
		if last >= 0 {
			last = max(last, m[1])
		}
	}
	behind := 0
	if last >= 0 {
		behind = len(bare) - last
	}
	first = max(first, 0)
	if first == password {
		return beginning{first, true, behind}
	}
	if token >= 0 && token < first {
		first = token
	}
	return beginning{at: first, behind: behind}
}

var namedFirst = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*://[^/?\s\v]*|[\w.-]+(?: [\w.-]+)?=[\s\S]*)`)

var signInEnd = regexp.MustCompile(`^[^\s\v]*@`)

// insideWord: a word or a number goes on, and it is not the first.
var insideWord = regexp.MustCompile(`(?:[^A-Za-z][A-Za-z]{2,}|[^0-9][0-9]{2,})$`)

// humps is newCheckoutFlow.
var humps = regexp.MustCompile(`^[A-Za-z]?[a-z]{1,15}(?:[A-Z][a-z]{2,15}){1,5}[0-9]{0,4}$`)

// secretPlaces is what brokenPieces asks of a value, in one spelling without the
// signs: where its secret begins and ends; address: `scheme://user:` before that
// tells that it is a password; saysSo: something in it is known to be secret.
type secretPlaces struct {
	bare            string
	first, last     int
	address, saysSo bool
	enough          int // bytes of it are a piece: 8, its signs counted
	// For a piece at an edge all from the first secret part to the last counts. For one
	// in the middle only what is known to be secret does: a host, a project or an
	// account beside it stands in many an output.
	edge, middle oddBytes
}

// oddBytes is how many bytes before each place are secret and in no everyday word,
// and the same for words like newCheckoutFlow.
type oddBytes struct{ odd, humps []int }

func oddIn(bare string, spans []span) (out oddBytes) {
	secret := make([]bool, len(bare))
	for _, f := range spans {
		for i := f[0]; i < f[1]; i++ {
			secret[i] = true
		}
	}
	out.odd, out.humps = make([]int, len(bare)+1), make([]int, len(bare)+1)
	for _, m := range alnums.FindAllStringIndex(bare, -1) {
		word, count := bare[m[0]:m[1]], out.odd
		if plainPart.MatchString(word) {
			continue
		} else if humps.MatchString(word) {
			count = out.humps
		}
		for i := m[0]; i < m[1]; i++ {
			if secret[i] {
				count[i+1] = 1
			}
		}
	}
	for i := range len(bare) {
		if secret[i] && strings.IndexByte("!#^~*?|<>", bare[i]) >= 0 {
			out.odd[i+1] = 1
		}
		out.odd[i+1] += out.odd[i]
		out.humps[i+1] += out.humps[i]
	}
	return out
}

// knownParts are those of the parts of a value that are secret alone:
// "x;Server=db", "x sslmode=disable" and "x@host/path" say more than the secret x.
func knownParts(value string, parts, words map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, some := range []map[string]bool{parts, words} {
		for part := range some {
			more := part == value || strings.HasPrefix(value, "arn:")
			for i := 1; i < len(part) && !more; i++ {
				more = strings.IndexByte(" \t\r\n;&,\"'@", part[i]) >= 0 && (parts[part[:i]] || words[part[:i]])
			}
			if !more {
				out[part] = true
			}
		}
	}
	return out
}

func placesOf(value string, parts, words, alone map[string]bool, sure int) (out []secretPlaces) {
	allSecret := (sure > 0 || (parts[value] || words[value]) && value != strings.ToLower(value)) && !beforeSecret.MatchString(value) && !strings.Contains(value, "://") && !strings.HasPrefix(value, "arn:")
	at := publicStart(value, parts, words)
	for _, one := range needles(map[string]bool{value: true}, 4) {
		bare := one.bare
		if one.eaten != "" || slices.ContainsFunc(out, func(p secretPlaces) bool { return p.bare == bare }) {
			continue
		}
		p := secretPlaces{bare: bare, first: min(at.at, len(bare)), last: len(bare) - at.behind, address: at.sure, enough: LongSecret}
		var found []span
		for part := range alone {
			if part = unsigned(part); part != "" {
				for at := range places(bare, part) {
					found = append(found, span{at, at + len(part)})
				}
			}
		}
		if at.sure {
			p.last = len(bare) - len(unsigned(value[strings.LastIndexByte(value, '@'):]))
			found = append(found, span{p.first, p.last})
		}
		if allSecret {
			found = []span{{0, len(bare)}}
			p.enough -= min(2, len(one.value)-len(bare))
		}
		p.edge, p.middle, p.saysSo = oddIn(bare, []span{{p.first, p.last}}), oddIn(bare, found), len(found) > 0
		out = append(out, p)
	}
	return out
}

// seed is a place in one of secretLists.places.
type seed struct{ which, at int }

// seedsOf are 4 bytes of a secret, every fourth place and the last, and where they
// stand; of the same 4 the first eight.
func seedsOf(known []secretPlaces) map[string][]seed {
	out := map[string][]seed{}
	for which, p := range known {
		count := map[string]int{}
		add := func(i int) {
			four := p.bare[i : i+4]
			if count[four] < 8 && (p.edge.odd[i+4] > p.edge.odd[i] || p.edge.humps[i+4] > p.edge.humps[i] || p.address && p.first-4 < i && i < p.last || i == 0 || i == len(p.bare)-4) {
				count[four]++
				out[four] = append(out[four], seed{which, i})
			}
		}
		for i := 0; i < len(p.bare)-3; i += 4 {
			add(i)
		}
		if len(p.bare)%4 != 0 {
			add(len(p.bare) - 4)
		}
	}
	return out
}

var portOnly = regexp.MustCompile(`^[0-9]{1,5}$`)

// plainEnds is how long the first and the last word of a text are, when they are
// everyday ones, and whether it is one word.
func plainEnds(text string) (first, last int, one bool) {
	for first < len(text) && isAlnum(text[first]) {
		first++
	}
	for last < len(text) && isAlnum(text[len(text)-1-last]) {
		last++
	}
	one = first == len(text)
	if !plainPart.MatchString(text[:first]) {
		first = 0
	}
	if !plainPart.MatchString(text[len(text)-last:]) {
		last = 0
	}
	return first, last, one
}

// brokenPieces finds where a piece of a secret stands, at an edge or in the middle:
// a command cut its output, or was stopped, and other text stands beside it.
// 8 characters in a row are enough, or 4 at the start of the output (begins), in front
// of a line end; 3 of them in words that are not everyday ones (`postgres`,
// `shop-app1`). Words alone count in an address, where `scheme://user:` or `@host`
// beside them tells that they are the password (see placedNeedles too), and when 8 characters or more are
// cut inside a word that is not the first, or the last at the start of the output
// (`correct-horse-bat`). A whole value without its own signs is one too. What
// stands in a value beside its secret does not count, and neither does what is hidden
// anyway, whole.
func brokenPieces(bare string, whole []span, begins bool) (out []span) {
	known, seeds := knownSecrets().places, knownSecrets().seeds
	if len(known) == 0 {
		return nil
	}
	slices.SortFunc(whole, func(x, y span) int { return x[0] - y[0] })
	reach := make([]int, len(whole)+1) // how far those go that begin before a place
	for i, f := range whole {
		reach[i+1] = max(reach[i], f[1])
	}
	done, covered := map[seed]int{}, map[int]int{}
	for at := 0; at+4 <= len(bare); at++ {
		for _, s := range seeds[bare[at:at+4]] {
			if at < done[seed{s.which, at - s.at}] || at+4 <= covered[s.which] { // a value can repeat itself
				continue
			}
			p, a, b, i, j := &known[s.which], at, at+4, s.at, s.at+4
			for a > 0 && i > 0 && bare[a-1] == p.bare[i-1] {
				a, i = a-1, i-1
			}
			for b < len(bare) && j < len(p.bare) && bare[b] == p.bare[j] {
				b, j = b+1, j+1
			}
			done[seed{s.which, a - i}] = b
			if i == 0 && b == len(bare) && j < len(p.bare) || !(p.saysSo || i == 0 || begins && a == 0 && j == len(p.bare)) {
				continue
			}
			from, to := a+max(p.first-i, 0), b-max(j-p.last, 0)
			if reach[sort.Search(len(whole), func(k int) bool { return whole[k][0] > from })] >= to {
				covered[s.which] = b
				continue
			}
			front, long := begins && a == 0 && j == len(p.bare), j-i >= p.enough // front: the output begins inside the value
			lineEnd := b < len(bare) && (bare[b] == '\r' || bare[b] == '\n')
			inWord, goesOn := a > 0 && isAlnum(bare[a-1]), b < len(bare) && isAlnum(bare[b])
			lone := b < len(bare) && lettersOnly.MatchString(bare[a:b+1]) // `test` in tests
			// What is there of the first and of the last word can be an everyday one, `test`
			// of test7Kq2x, but not when it begins inside a word.
			inside, c, d, need := front || long && i > 0 && isAlnum(p.bare[i-1]), i, j, 3
			start, end, one := plainEnds(bare[a:b])
			if !inside {
				c += start
			}
			if !inside || !front && !one {
				d = max(c, d-end)
			}
			in := p.middle
			if i == 0 || front {
				in = p.edge
			}
			odd := in.odd[d] - in.odd[c]
			if i == 0 || (p.bare[i] < 'A' || p.bare[i] > 'Z') && !inWord {
				odd += in.humps[d] - in.humps[c]
			}
			begin := c
			for k := sort.Search(len(whole), func(k int) bool { return whole[k][0] >= a }); k < len(whole) && whole[k][0] < b && !p.saysSo; k++ { // what is hidden in it anyway
				x, y := min(max(i+whole[k][0]-a, begin), d), min(i+whole[k][1]-a, d)
				if y > x {
					odd -= in.odd[y] - in.odd[x]
				}
				begin = max(begin, y)
			}
			number := i > 0 && !front && digitsOnly.MatchString(bare[a:b]) // 123456789, 00000000: they stand in many an output
			if p.saysSo && (front || i == 0) {
				need = 1
			}
			user := strings.LastIndexByte(p.bare[:max(p.first-1, 0)], '/')
			switch {
			case i == 0 && j == len(p.bare) && long && p.saysSo: // without its own signs
			case !number && odd >= need && (long || j == len(p.bare) && (front || lineEnd && !inWord) && !lone || i == 0 && lineEnd):
			case p.address && long && i <= user && p.first < j && (j < p.last || j == p.last && !goesOn && !portOnly.MatchString(p.bare[p.first:p.last])):
			case p.address && long && p.first < i && i+4 <= p.last && p.last < j && j == len(p.bare) && bare[a:a+p.last-i] != p.bare[user+1:p.first-1]:
			case i == 0 && j >= LongSecret && !goesOn && insideWord.MatchString(p.bare[min(p.first, j+1):min(j+1, len(p.bare))]):
			case front && i > 0 && i+LongSecret <= p.last && insideWord.MatchString(reversed(p.bare[i-1:p.last])):
			default:
				continue
			}
			covered[s.which] = b
			out = append(out, span{a, b})
		}
	}
	return out
}

// spelledIn: depth is how often codes are read, one text inside another.
func spelledIn(text string, values []needle, start, end int, broken bool, depth int) (out []foundValue) {
	bare := unsigned(text)
	var hits []foundValue
	for i, value := range values {
		if value.bare == "" {
			continue
		}
		for at := range places(bare, value.bare) {
			if value.placed && !inPlace(bare[max(at-300, 0):at], value) {
				continue
			}
			hits = append(hits, foundValue{at, at + len(value.bare), &values[i]})
		}
	}
	if start > 0 {
		if last := cutStart(text, values, start); last > 0 {
			hits = append(hits, foundValue{0, last, nil})
		}
	}
	if end > 0 {
		if first := cutEnd(text, values, end, -1, len(bare)); first >= 0 {
			hits = append(hits, foundValue{first, len(bare), nil})
		}
		for i, value := range values {
			if value.eaten != "" {
				if first := cutEnd(text, values, max(end-len(value.eaten), 1), i, len(bare)); first >= 0 {
					hits = append(hits, foundValue{first, len(bare), &needle{before: value.before, eaten: value.eaten}})
				}
			}
		}
	}
	var whole []span // the hits that count, in bare
	var gone []int   // how many bytes of bare stand before each sign
	for i := 0; (len(hits) > 0 || broken) && i < len(text); i++ {
		if isSign(text[i]) {
			gone = append(gone, i-len(gone))
		}
	}
	place := func(first, last int) (a, b int) {
		return first + sort.SearchInts(gone, first+1), last + sort.SearchInts(gone, last)
	}
	cutOne := func(first, last int) {
		a, b := place(first, last)
		if first == 0 {
			a = 0
		}
		if last == len(bare) {
			b = len(text)
		}
		out = append(out, foundValue{a, b, nil})
	}
	for _, h := range hits {
		a, b := place(h.a, h.b)
		if h.value == nil { // a cut one
			cutOne(h.a, h.b)
			whole = append(whole, span{h.a, h.b})
			continue
		}
		for i := len(h.value.before) - 1; i >= 0; i-- { // the value's own signs before it and behind it
			for a > 0 && text[a-1] != h.value.before[i] && isSign(text[a-1]) {
				a--
			}
			if a <= 0 || text[a-1] != h.value.before[i] {
				a = -1
				break
			}
			a--
		}
		if a < 0 {
			continue
		}
		if h.value.value == "" { // a cut one, with a sign before it
			out = append(out, foundValue{a, len(text), h.value})
			continue
		}
		for i := 0; i < len(h.value.behind) && b <= len(text); i++ {
			for b < len(text) && text[b] != h.value.behind[i] && isSign(text[b]) {
				b++
			}
			if b == len(text) || text[b] != h.value.behind[i] {
				b = len(text)
			}
			b++
		}
		if b > len(text) || !hasSigns(text[a:b], h.value.value) {
			continue
		}
		for a > 0 && text[a-1] == '\\' && !isAlnum(text[a]) { // the backslash of its first sign
			a--
		}
		if h.value.placed { // the ":" and the "@" stay
			a, b = a+1, b-1
			if rest := strings.TrimLeft(text[a:b], `\`); rest == "" || rest[0] != '"' && rest[0] != '\'' || rest[0] == h.value.value[1] { // {"http://a.test":"admin@example.org"}
				out = append(out, foundValue{a, b, h.value})
			}
			continue
		}
		out = append(out, foundValue{a, b, h.value})
		if h.value.least == 0 && h.value.eaten == "" { // spelled takes it
			whole = append(whole, span{h.a, h.b})
		}
	}
	if broken {
		for _, s := range brokenPieces(bare, whole, start == 0) {
			cutOne(s[0], s[1])
		}
	}
	if depth == 0 {
		return out
	}
	told, codes := readCodes(text, "")
	if len(codes) == 0 {
		return out
	}
	written := func(at int) (int, int) { // from where to where in text the byte at of told was written
		i := sort.Search(len(codes), func(i int) bool { return codes[i].begin > at }) - 1
		if i < 0 {
			return at, at + 1
		}
		if at < codes[i].end {
			return codes[i].from, codes[i].to
		}
		at += codes[i].to - codes[i].end
		return at, at + 1
	}
	for _, f := range spelledIn(told, values, start, end, broken, depth-1) {
		a, b := 0, len(text)
		if f.a > 0 {
			a, _ = written(f.a)
		}
		if f.b < len(told) {
			_, b = written(f.b - 1)
		}
		out = append(out, foundValue{a, b, f.value})
	}
	return out
}

func isAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// percent is Python's urllib.parse.quote(value, safe="").
func percent(value string) string {
	return strings.NewReplacer("+", "%20", "%7E", "~").Replace(url.QueryEscape(value))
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

// everydayWords can stand in a variable: hiding them blanks ordinary output and
// protects nothing.
var everydayShort = regexp.MustCompile("^([a-z]+|[0-9]+)$") // CI=1, STAGE=test, PORT=8080

var everydayWords = []string{"true", "false", "null", "none", "localhost", "default", "production", "staging", "development"}

func longestFirst(items map[string]bool) []string {
	list := SortedKeys(items)
	sort.SliceStable(list, func(i, j int) bool { return RuneLen(list[i]) > RuneLen(list[j]) })
	return list
}

// Where a secret stands inside a value: beside a name that says so, or that
// often does, or that is none (named, secretName, maybeName, otherName,
// publicName), behind a word, in an address, in "user:password".
var (
	named        = regexp.MustCompile(`([A-Za-z0-9_.-]{2,60})["']?[ \t]{0,9}[:=>]{1,2}[ \t]{0,9}("(?:[^"\\]|\\[\s\S])*"|'[^']*')?`)
	secretName   = regexp.MustCompile(`PASS|PWD|PSWD|SECRET|CREDENTIAL|REDIS.*AUTH$|(^|_)PW$`)
	maybeName    = regexp.MustCompile(`TOKEN|JWT|KEY([_0-9]|$)|(^|_)(PAT|COOKIE|AUTH|AUTHORIZATION|SIG|SIGNATURE|SID)$`)
	otherName    = regexp.MustCompile(`(NAMES?|HOSTS?|SCOPES?|CMD|COMMAND|FROM|HINT|PROMPT|POLICY|FILE|PATH|TYPE|URL|URI|ENDPOINT|KEY_?ID|USER|TOKENIZER|PREFIX|ALGORITHM|METHOD|ARN)$|PASSIVE|PASSENGER|BYPASS|COMPASS|TOKENIZER_`)
	publicName   = regexp.MustCompile(`(^|_)(USER|USERNAME|UID|ID|DB|DBNAME|DATABASE|CATALOG|HOST|SERVER)$`)
	withWord     = regexp.MustCompile(`(?i)(?:^|[\s\v:=,;"'])(--?[a-z-]*(?:pass|password|passwd|token|secret|key)|-[apu]|--user|bearer|basic|token|bot|apikey|password|passwd)[ \t]+["']?([^\s\v"',;]+)`)
	withP        = regexp.MustCompile(`(?:^|[\s\v])-p([^\s\v]+)`) // mysql
	addressStart = regexp.MustCompile(`(?:[A-Za-z][A-Za-z0-9+.-]{0,20}://|^)([^:/?#\s\v"']*)(:?)`)
	addressEnd   = regexp.MustCompile(`[\s\v"'<>\\]|[A-Za-z][A-Za-z0-9+.-]{0,20}://`)
	addressEnd0  = regexp.MustCompile(`[\r\n]|[A-Za-z][A-Za-z0-9+.-]{0,20}://`)
	pair         = regexp.MustCompile(`^[^:/\s\v"'{]{1,64}:([^/\s\v][^\s\v]{3,})$`)
	keyBlock     = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY[A-Z ]*-----([^-]+)`)
	keyBreak     = regexp.MustCompile(`(?m)^[A-Za-z-]+:.*$|[\s\v\\]`)
	printable    = regexp.MustCompile(`^[^\x00-\x08\x0b-\x1f\x7f]+$`)
	mixed        = regexp.MustCompile(`[A-Za-z].*[0-9]|[0-9].*[A-Za-z]`)
	quoted       = regexp.MustCompile(`\\[\s\S]|"((?:[^"\\]|\\[\s\S])*)"|'([^']*)'`)
	camelCase    = regexp.MustCompile(`([a-z])([A-Z])`)
	portFirst    = regexp.MustCompile(`^[0-9]{1,5}/`)
	passwordSign = regexp.MustCompile(`%[0-9A-Fa-f]{2}|[^A-Za-z0-9_.-]`)
	signInName   = regexp.MustCompile(`(AUTH|LOGIN|CREDS?)$`)
	secretPlace  = regexp.MustCompile(`^(~?/|[a-z_-]+:/[^/@]+/|\.\.?/|file:|vault:|arn:|projects/)[^@]*$|^([^@/#]*[^@/#0-9][/#][^@]*|[^@/#]*)\.(json|ya?ml|sh|txt|pem|key|env|ini|conf|py|js)$`) // where a secret is kept
	nextName     = regexp.MustCompile(`[ \t][^\s\v=;]+=`)
	noHalf       = regexp.MustCompile(`[(]|=[^=]`)
	notOne       = regexp.MustCompile(`^[{\[][\s\v]*["{\[]|://|\n|^[A-Za-z0-9_.-]+=[^;, ]*[;, ][A-Za-z0-9_.-]+=`)
	pgpass       = regexp.MustCompile(`(?m)^[^:\s\v]+:(?:[0-9]+|\*):[^:\s\v]*:[^:\s\v]*:([^\s\v]+)$`)
	hostOrDigest = regexp.MustCompile(`//[a-z0-9.-]+|sha256:[0-9a-f]+`)
	smallChange  = regexp.MustCompile(`[a-z][0-9]`)
	noPassword   = regexp.MustCompile(`[\s\v{]|://`)
	// made of names only: path/to/createApp, 1.25-alpine, us-east-1:123456789012:OrdersQueue
	nameLike    = regexp.MustCompile(`^(?:[a-z]{0,19}(?:[A-Z][a-z]+)?(?:[A-Z][a-z]{2,}|Id|Db)*[A-Z]{0,4}[0-9]{0,4}|[A-Z]+[0-9]{0,4}|[0-9]{1,14}[A-Za-z]?)(?:[/._:@+~,\\-](?:[a-z]{0,19}(?:[A-Z][a-z]+)?(?:[A-Z][a-z]{2,}|Id|Db)*[A-Z]{0,4}[0-9]{0,4}|[A-Z]+[0-9]{0,4}|[0-9]{1,14}[A-Za-z]?))*$`)
	wordNumber  = regexp.MustCompile(`^[a-z]+[0-9]{2,4}$`)
	backslashed = regexp.MustCompile(`\\(.)`)
	longRun     = regexp.MustCompile(`[A-Za-z0-9]{12,}`)
	longWord    = regexp.MustCompile(`[A-Z]?[a-z]{3,}`)
	longToken   = regexp.MustCompile(`[A-Za-z0-9_-]{12,}`)
	randomParts = []*regexp.Regexp{regexp.MustCompile(`[a-z]`), regexp.MustCompile(`[A-Z]`), regexp.MustCompile(`[0-9][A-Za-z]`)}
	// A word, and what looks like the name of something: app-1, 1.25-alpine, hunter22, RSA_2048.
	plainWord  = regexp.MustCompile(`^([A-Z]?[a-z]+|[A-Z]+)$`)
	looksNamed = regexp.MustCompile(`^((?:[A-Z]?[a-z]+|[A-Z]+)[0-9]{0,4}|[a-z0-9]+(?:[._-][a-z0-9]+)+|[A-Z0-9]+(?:[._-][A-Z0-9]+)+)$`)
	digitsOnly = regexp.MustCompile(`^[0-9]+$`)
	plainSigns = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// valueEnds end a value beside a name: the first at once, the others within 256 characters.
var valueEnds = []string{" \t\r\n;&,\"'\\<>)}]", " \t\r\n;", "\r\n;&", "\r\n"}

// unquoted is what a JSON text says, or it as it stands.
func unquoted(text string) string {
	var out string
	if json.Unmarshal([]byte(`"`+text+`"`), &out) != nil {
		return text
	}
	return out
}

// decodedText is the text that text holds in base64, or "".
func decodedText(text string, least int) string {
	text = strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(strings.Join(strings.Fields(text), ""), "="))
	if len(text) < least || len(text)%4 == 1 {
		return ""
	}
	out, err := base64.RawStdEncoding.DecodeString(text)
	if err != nil || !utf8.Valid(out) || !printable.Match(out) {
		return ""
	}
	return string(out)
}

// looksRandom: 12 or more letters and digits in a row, large and small ones
// mixed with digits, and 8 of them in no word; or 24 when all letters are small.
func looksRandom(text string) bool {
	return slices.ContainsFunc(longRun.FindAllString(text, -1), func(run string) bool {
		return len(run) >= 24 && len(smallChange.FindAllString(run, -1)) >= 3 || len(longWord.ReplaceAllString(run, "")) >= 8 && !slices.ContainsFunc(randomParts, func(part *regexp.Regexp) bool { return !part.MatchString(run) })
	})
}

// secretsIn are the parts of a value that are a secret of their own, and those
// that are hidden only as a word: the password of an address, of "user:password"
// or beside a name that says so, a token behind "Bearer", and what looks random.
// psql and redis-cli print it alone, or what stands before or behind a raw "/" or
// "@" in it, when they cannot read an address. sure: the name of the variable
// says that the value is a secret. passwords, if it is there, takes them all, also
// those that are left out: for placedNeedles.
// shortcut: a part that is a short word, or the user, the host or the database
// too, stays readable outside an address: to hide "postgres" would blank ordinary
// output, and one under 8 characters is not looked for in base64 and hex, which is
// slow. Upgrade if ajx can tell where else in an output a password stands.
func secretsIn(value string, sure int, deeper int, random func(string) bool, passwords map[string]bool) (anywhere, words map[string]bool) {
	parts, maybe, public := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, token := range longToken.FindAllString(hostOrDigest.ReplaceAllString(value, " "), -1) {
		if random(token) {
			maybe[token] = true
		}
	}
	place := secretPlace.MatchString(value) && nameLike.MatchString(strings.ReplaceAll(value, "#", "/"))
	if place {
		sure = min(sure, 1)
	}
	texts, room := []string{value}, 1<<16 // one value can have a thousand names, and one name a long key
	for _, m := range quoted.FindAllStringSubmatch(value, -1) {
		if inner := m[1] + m[2]; strings.Contains(inner, `\`) || strings.Contains(inner, "://") {
			texts = append(texts, unquoted(inner))
		}
	}
	if strings.Contains(value, `\"`) {
		texts = append(texts, unquoted(value))
	}
	const signs = "/?#@:,' \t\n\r\f\v"
	for _, text := range texts {
		for _, m := range addressStart.FindAllStringSubmatchIndex(text, -1) {
			rest, end := text[m[1]:], addressEnd
			if m[0] == 0 {
				end = addressEnd0
			}
			if at := end.FindStringIndex(rest); at != nil {
				rest = rest[:at[0]]
			}
			at, user, scheme := strings.LastIndex(rest, "@"), text[m[2]:m[3]], m[2] > m[0]
			first, _, inUser := strings.Cut(user, "@")
			if scheme && (inUser || at >= 0) && RuneLen(first) >= 16 && !strings.Contains(first, ".") && mixed.MatchString(first) {
				maybe[first] = true // a token in the place of the user
			} else if scheme || at >= 0 && m[4] < m[5] {
				public[user] = true
			}
			if at < 0 || m[4] == m[5] || strings.Contains(text, "@sha256:") || portFirst.MatchString(rest[:at]) ||
				!scheme && (strings.HasSuffix(rest[:at], ":") || rest[0] == '@' || Contains([]string{"npm", "mailto", "jdbc"}, user)) {
				continue
			}
			password, behind := rest[:at], rest[at+1:]
			if scheme || strings.Contains(behind, ")/") {
				mark(public, splitAny(behind, "/?:,")...)
			}
			first = splitAny(password+"@", "/?#")[0] // where the standard ends it
			i := strings.LastIndex(first, "@")
			first = first[:max(i, 0)]
			mark(parts, first, password)
			if at := strings.IndexAny(password, signs); at >= 0 {
				mark(parts, password[at+1:], password[:strings.LastIndexAny(password, signs)])
			}
			for _, piece := range splitAny(password, signs) {
				if i < 0 || !strings.Contains(piece, ".") || first == password { // one with a dot can be the host
					parts[piece] = true
				}
			}
			if i < 0 || !strings.Contains(password, ".") || first == password {
				maps.Copy(parts, halvesOf(password))
			}
		}
		for _, m := range named.FindAllStringSubmatchIndex(text, -1) {
			if strings.HasPrefix(text, "arn:") {
				break
			}
			name := strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(camelCase.ReplaceAllString(text[m[2]:m[3]], "${1}_$2")))
			saysSo := secretName.MatchString(name)
			var found []string
			if m[4] >= 0 {
				found = []string{text[m[4]+1 : m[5]-1]}
			} else {
				for i, end := range valueEnds {
					part := text[m[1]:]
					if i > 1 && !saysSo {
						break
					} else if i > 0 || room <= 0 {
						part = Clip(part[:min(len(part), 4*256)], 256)
					}
					if at := strings.IndexAny(part, end); at >= 0 {
						part = part[:at]
					}
					found, room = append(found, part), room-len(part)
				}
			}
			if publicName.MatchString(name) {
				public[found[0]] = true
			} else if (saysSo || maybeName.MatchString(name)) && !otherName.MatchString(name) {
				if m[4] >= 0 {
					found = append(found, unquoted(found[0]))
				}
				for _, part := range found {
					if saysSo {
						parts[part] = true
						if m[4] < 0 && !strings.HasPrefix(text[m[1]+len(part):], ";") { // libpq: up to the next name
							if at := nextName.FindStringIndex(part); at != nil {
								part = part[:at[0]]
							} else {
								part, _, _ = strings.Cut(part, " ")
							}
						}
						if !place {
							maps.Copy(parts, halvesOf(part))
						}
					} else if !nameLike.MatchString(part) {
						maybe[part] = true
					}
				}
			}
		}
		for _, m := range withP.FindAllStringSubmatch(text, -1) {
			maybe[m[1]] = true
		}
		for _, m := range withWord.FindAllStringSubmatch(text, -1) {
			if strings.Contains(strings.ToLower(m[1]), "pass") {
				parts[m[2]] = true
				maps.Copy(parts, halvesOf(m[2]))
			} else {
				maybe[m[2]] = true
			}
			if user := pair.FindStringSubmatch(m[2]); user != nil && (m[1] == "-u" || m[1] == "--user") {
				parts[user[1]] = true
			}
		}
	}
	for _, m := range pgpass.FindAllStringSubmatch(value, -1) {
		parts[m[1]] = true
	}
	for _, m := range oracle.FindAllStringSubmatch(value, -1) {
		parts[m[1]+m[2]] = true
		maps.Copy(parts, halvesOf(m[1]+m[2]))
	}
	if sure == 2 && !notOne.MatchString(value) {
		maps.Copy(parts, halvesOf(value))
	}
	// What a shell and others print of it: a half that looks like no name.
	halves := map[string]bool{}
	whole := append(SortedKeys(parts), SortedKeys(maybe)...)
	if sure > 0 {
		whole = append(whole, value)
	}
	for _, part := range whole {
		if noPassword.MatchString(part) || nameLike.MatchString(part) {
			continue
		}
		mark(halves, append(splitAny(part, "/@?#:"), passwordSign.Split(part, 21)...)...)
	}
	if m := pair.FindStringSubmatch(value); m != nil && !strings.Contains(value, "@sha256:") && !strings.HasPrefix(value, "arn:") &&
		(sure > 0 || !nameLike.MatchString(m[1]) && !strings.HasPrefix(m[1], "sha-") || wordNumber.MatchString(m[1])) {
		parts[m[1]] = true
		if sure == 2 && !strings.Contains(value, "://") {
			maps.Copy(parts, halvesOf(m[1]))
		}
		for half := range halvesOf(value) {
			if !strings.Contains(value, "://") && !nameLike.MatchString(half) {
				parts[half] = true
			}
		}
	}
	for _, part := range append(SortedKeys(parts), SortedKeys(maybe)...) {
		for range 6 { // host:port:database:user:password
			m := pair.FindStringSubmatch(part)
			if m == nil {
				break
			}
			part = m[1]
			maybe[part] = true
		}
	}
	if passwords != nil {
		for _, some := range []map[string]bool{parts, maybe} {
			for part := range some {
				mark(passwords, part, toValidUTF8(percentDecoded(part)))
			}
		}
	}
	anywhere, words = map[string]bool{}, map[string]bool{}
	if deeper > 0 { // a key file in base64, "Basic", what docker keeps
		decoded := map[string]bool{decodedText(value, 16): true}
		for _, part := range append(SortedKeys(parts), SortedKeys(maybe)...) {
			decoded[decodedText(part, 8)] = true
		}
		delete(decoded, "")
		for text := range decoded {
			parts[text] = true
			more, moreWords := secretsIn(text, 2, deeper-1, looksRandom, passwords)
			maps.Copy(anywhere, more)
			maps.Copy(words, moreWords)
		}
	}
	for i, given := range []map[string]bool{parts, maybe, halves} {
		for whole := range given {
			for _, part := range []string{whole, strings.TrimRight(whole, "="), strings.Trim(whole, "{}"), backslashed.ReplaceAllString(whole, "$1"), toValidUTF8(percentDecoded(whole))} {
				part = strings.TrimSpace(part)
				size := RuneLen(part)
				if i == 1 && nameLike.MatchString(part) || i == 2 && looksNamed.MatchString(part) || size < 4 || public[part] || Contains(everydayWords, strings.ToLower(part)) || strings.Contains(part, "://") ||
					size < 12 && plainWord.MatchString(part) || size < LongSecret && digitsOnly.MatchString(part) || size < 6 && plainSigns.MatchString(part) {
					continue
				}
				if part[0] == '/' {
					if _, err := os.Stat(part); err == nil {
						continue
					}
				}
				if size >= LongSecret && !(size < 20 && looksNamed.MatchString(part)) {
					anywhere[part] = true
				} else {
					words[part] = true
				}
			}
		}
	}
	return anywhere, words
}

// halvesOf is what psql, redis-cli and others print of a password with a raw sign
// in it. What stands first can be the user.
func halvesOf(password string) map[string]bool {
	const signs = "/@?#,=;' \t\n\r\f\v"
	out, at := map[string]bool{}, -1
	if len(password) > 100 { // no password; and each piece costs time
		return out
	}
	for i, piece := range splitAny(password, signs) {
		if at += len(piece) + 1; at < len(password) && i < 20 {
			mark(out, password[:at], password[at+1:])
		}
		for j, half := range append(strings.Split(piece, ":"), piece) {
			if i > 0 || j > 0 {
				out[half] = true
			}
		}
	}
	maps.DeleteFunc(out, func(half string, _ bool) bool { return noHalf.MatchString(half) })
	return out
}

// mark puts items into a set.
func mark(set map[string]bool, items ...string) {
	for _, item := range items {
		set[item] = true
	}
}

// splitAny is text in at most 21 pieces, cut at each of signs.
func splitAny(text, signs string) (out []string) {
	for at := strings.IndexAny(text, signs); at >= 0 && len(out) < 20; at = strings.IndexAny(text, signs) {
		out, text = append(out, text[:at]), text[at+1:]
	}
	return append(out, text)
}

// knownSecrets is what hide looks for.
func knownSecrets() secretLists {
	known.Lock()
	defer known.Unlock()
	if known.ready {
		return known.lists
	}
	coded, plain, short, inner, whole, keys, lines, quoted := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	out, partsAlone, passwords, anywhere := secretLists{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for v := range known.values {
		whole[v] = true
		if RuneLen(v) < LongSecret {
			short[v] = true
			if RuneLen(v) >= 4 {
				out.short4 = append(out.short4, v)
			}
			if known.sure[v] == 2 {
				passwords[v] = true
			}
			if RuneLen(v) > 4 {
				out.places = append(out.places, placesOf(v, nil, nil, nil, known.sure[v])...)
			}
			continue
		}
		mark(plain, v)
		mark(coded, codedForms(v)...)
		parts, words := secretsIn(v, known.sure[v], 2, looksRandom, passwords)
		for part := range parts {
			whole[part] = true
			mark(plain, part)
			if strings.Contains(part, `"`) && !strings.Contains(part, "\n") && RuneLen(part) < 200 {
				mark(coded, codedForms(part)...)
			}
		}
		maps.Copy(short, words)
		maps.Copy(anywhere, parts)
		alone := knownParts(v, parts, words)
		maps.Copy(partsAlone, alone)
		out.places = append(out.places, placesOf(v, parts, words, alone, known.sure[v])...)
	}
	for v := range whole {
		for _, m := range keyBlock.FindAllStringSubmatch(v, -1) {
			keys[keyBreak.ReplaceAllString(strings.NewReplacer(`\n`, "\n", `\r`, "\n").Replace(m[1]), "")] = true
		}
		if parts := SplitLines(v); len(parts) > 1 {
			for _, part := range parts {
				lines[strings.TrimSpace(part)] = true
			}
		}
	}
	for _, v := range SortedKeys(plain) { // a key file, line by line
		for _, line := range SplitLines(v) {
			if line = strings.TrimSpace(line); RuneLen(line) >= 16 {
				plain[line] = true
			}
		}
	}
	for _, some := range []map[string]bool{plain, short} { // the parts, and the lines
		for v := range some {
			if sure := 0; RuneLen(v) > 4 && !known.values[v] {
				if partsAlone[v] {
					sure = 1
				}
				out.places = append(out.places, placesOf(v, nil, nil, nil, sure)...)
			}
		}
	}
	for _, v := range append(SortedKeys(whole), SortedKeys(short)...) {
		if RuneLen(v) < LongSecret {
			continue
		}
		inner[v] = true
		for _, pattern := range signIn {
			for _, m := range pattern.FindAllStringSubmatch(v, -1) {
				inner[m[1]] = true
			}
		}
	}
	for _, v := range append(SortedKeys(inner), SortedKeys(plain)...) {
		if !noSignsIn.MatchString(v) {
			quoted[v] = true
		}
	}
	maps.DeleteFunc(passwords, func(p string, _ bool) bool { return anywhere[p] })
	placed := placedNeedles("", passwords)
	for v := range known.values {
		for _, m := range userAndPassword.FindAllStringSubmatch(v, -1) {
			if m[1] != "npm" && m[1] != "mailto" && !strings.Contains(v, "@sha256:") {
				placed = append(placed, placedNeedles(m[1], map[string]bool{m[2]: true})...)
			}
		}
	}
	out.plain, out.lines, out.quoted = append(needles(plain, LongSecret), placed...), needles(lines, LongSecret), append(needles(quoted, LongSecret), placed...)
	maps.Copy(coded, plain)
	out.long, out.short, out.shortQuoted = append(needles(coded, LongSecret), placed...), longestFirst(short), needles(short, 4)
	for v := range quoted { // a piece of 12 characters is hidden too, where base64 or hex breaks off: also of these forms
		if inner[v] {
			text := PyQuote(v)
			mark(inner, text[1:len(text)-1], asciiOnly(text[1:len(text)-1]), percent(v), percentPair.ReplaceAllStringFunc(percent(v), strings.ToLower))
		}
	}
	out.probes, out.keys, out.seeds = probesOf(inner), probesOf(keys), seedsOf(out.places)
	known.lists, known.ready = out, true
	return out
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
// quoted: those that spelled looks for. start, end, broken: as there.
func words(text string, short []string, quoted []needle, start, end int, broken bool) (found []span) {
	isWord := func(at, end int, tiny bool, before string) bool {
		return (at == 0 && !tiny || at > 0 && strings.IndexByte(before, text[at-1]) >= 0 || !tiny && strings.HasSuffix(text[:at], "//")) &&
			(end == len(text) || strings.IndexByte(afterWord, text[end]) >= 0 || wordEnd.MatchString(text[end:min(len(text), end+2)]))
	}
	for _, value := range short {
		tiny, before := RuneLen(value) < 4, beforeWord
		if tiny {
			before = "="
		}
		if tiny && strings.Trim(value, "0123456789") == "" {
			continue
		}
		for at := range places(text, value) {
			if end := at + len(value); isWord(at, end, tiny, before) {
				found = append(found, span{at, end})
			}
		}
	}
	if len(quoted) == 0 {
		return found
	}
	for _, s := range spelled(text, quoted, start, end, broken) {
		for s[0] > 0 && text[s[0]-1] == '\\' && strings.Contains(text[s[0]:s[1]], `\`) { // bash's \a\b
			s[0]--
		}
		if isWord(s[0], s[1], false, beforeWord) {
			found = append(found, s)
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
	codedSign = regexp.MustCompile(`(?:%(?:25)*|\\u00)(?:2[bBfF]|3[dD])|\\/`) // a "+", "/" or "=" of base64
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
func coded(text string, long map[string][]probe, short []string, quoted []needle, start, end, layers int) (spans []span) {
	blank, inDump := codeLines.Replace(text), false
	signs := blank
	if slices.ContainsFunc([]string{"%2", "%3", `\/`, `\u00`}, func(begin string) bool { return strings.Contains(blank, begin) }) {
		signs = codedSign.ReplaceAllStringFunc(blank, func(code string) string { // of base64
			sign := map[string]string{"2b": "+", "3d": " "}[strings.ToLower(code[len(code)-2:])]
			return strings.Repeat(" ", len(code)-1) + cmp.Or(sign, "/")
		})
	}
	views := map[string]bool{blank: false, signs: false} // true: a dump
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
			if kind.size == 2 && view == signs && view != blank {
				continue
			}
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
					decoded := string(data)
					inside := append(pieces(decoded, long), words(decoded, short, nil, 0, 0, false)...)
					if len(quoted) > 0 {
						inside = append(inside, spelled(decoded[:max(len(stream)-skip, 0)*kind.count/kind.size], quoted, start, end, false)...)
					}
					if layers > 1 {
						inside = append(inside, coded(decoded, long, short, quoted, start, end, layers-1)...)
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

// escapes are colour codes and what else a terminal is told: a title, a link, `tput sc`.
var escapes = regexp.MustCompile(ansiCodes.String() + `|\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)|\x1b(?:[ #%()*+./-]+[0-~]|[78=>cDEHM\\])?`)

// hidden is text without the spans that find gives. Colour codes are looked
// through: a value can have one in it (grep --color). With what else a terminal is
// told it is looked at twice, without that and with it: a title can hold a value too.
func hidden(text string, find func(string) []span) string {
	if !strings.Contains(text, "\x1b") {
		return without(text, find(text))
	}
	all := spansOf(escapes, text)
	if !slices.Equal(all, spansOf(ansiCodes, text)) {
		text = without(text, through(text, all, find))
	}
	if colours := spansOf(ansiCodes, text); len(colours) > 0 {
		return without(text, through(text, colours, find))
	}
	return without(text, find(text))
}

func spansOf(pattern *regexp.Regexp, text string) (out []span) {
	for _, m := range pattern.FindAllStringIndex(text, -1) {
		out = append(out, span{m[0], m[1]})
	}
	return out
}

// through is what find gives for text without gaps, as it stands in text.
func through(text string, gaps []span, find func(string) []span) []span {
	if len(gaps) == 0 {
		return nil
	}
	var rest strings.Builder
	at, gone, end := []int{}, []int{0}, 0 // where each gap stood in the text without them, and how much was gone by then
	for _, gap := range gaps {
		rest.WriteString(text[end:gap[0]])
		at, gone, end = append(at, gap[0]-gone[len(gone)-1]), append(gone, gone[len(gone)-1]+gap[1]-gap[0]), gap[1]
	}
	place := func(i int) int { return i + gone[sort.SearchInts(at, i+1)] }
	spans := find(rest.String() + text[end:])
	for i, s := range spans {
		spans[i] = span{place(s[0]), place(s[1]-1) + 1}
	}
	return spans
}

// offsets are what curl --trace-ascii puts into its data after each 64
// characters: a line break and the offset.
func offsets(text string) (gaps []span) {
	last, end := int64(-1), 0
	if cut := offsetCut.FindStringIndex(text); cut != nil { // an output can begin inside such a line, or its offset
		gaps = append(gaps, span{0, cut[1]})
	}
	for _, m := range offsetFirst.FindAllStringSubmatchIndex(text, -1) {
		offset, _ := strconv.ParseInt(text[m[2]:m[3]], 16, 64)
		if (last >= 0 && offset-last == 64 || last < 0 && offset > 0 && m[0] > 0 && RuneLen(text[:m[0]]) <= 73) && strings.IndexByte(text[end:], '\n') == m[0]-1-end {
			gaps = append(gaps, span{m[0] - 1, m[1]})
		}
		last, end = offset, m[1]
	}
	return gaps
}

// lineEnds are the line breaks, with what stands beside them when a program fits
// a text into a column: spaces, the lines of a table, and the file and line that
// Python's rich writes at the right.
func lineEnds(text string) (gaps []span) {
	const fill = " \t\r|\u2502"
	start, last := 0, 0
	for {
		at := strings.IndexByte(text[start:], '\n')
		if at < 0 {
			return gaps
		}
		at += start
		line := strings.TrimRight(text[start:at], fill)
		if m := sourceLine.FindStringSubmatchIndex(line); m != nil {
			line = line[:m[3]]
		}
		below, _, _ := strings.Cut(text[at+1:], "\n")
		next := at + 1 + len(below) - len(strings.TrimLeft(below, fill))
		gaps = append(gaps, span{max(start+len(line), last), next})
		start, last = at+1, next
	}
}

const (
	dockerSays  = `(?:poorly formatted environment|invalid env file \([^\n]*\)|failed to parse env_file [^\n]*): $`
	composeSays = `failed to read [^\n]*: ` // and no less: a library that reads such files, or a template engine, says the rest too
)

// envSaid is how docker and compose repeat a line of an env file that they do
// not take, value and all: words to look for, what must stand before them in the
// output's line, and the sentence behind them. (docker/cli opts/file.go and
// pkg/kvfile, compose-go dotenv.)
var envSaid = []struct {
	first          string
	before, behind *regexp.Regexp
}{
	{"variable '", regexp.MustCompile(dockerSays), regexp.MustCompile(`^(?:([^\n]*)' contains whitespaces|([^\n]*))`)}, // the second: a sign in the line ended the output's line
	{"no variable name on line '", regexp.MustCompile(dockerSays), regexp.MustCompile(`^(?:([^\n]*)'|([^\n]*))`)},
	{"invalid utf8 bytes at line ", regexp.MustCompile(dockerSays + `|env file [^\n]* contains $`), regexp.MustCompile(`^[0-9]{1,9}: \[([0-9 ]*)`)}, // the bytes of the line, as numbers
	{"unterminated quoted value ", regexp.MustCompile(composeSays + `line [0-9]+: $`), regexp.MustCompile(`^([^\n]*)`)},
	{"in variable name ", regexp.MustCompile(composeSays + `line [0-9]+: unexpected character "[^\n]{1,12}" $`), regexp.MustCompile(`^"((?:[^"\\\n]|\\[^\n])*)`)},
	{`Invalid template: "`, regexp.MustCompile(composeSays + `$`), regexp.MustCompile(`^((?:[^"\\\n]|\\[^\n])*)`)},
}

// envSaidEnd is the end of one, at the start of an output.
var envSaidEnd = regexp.MustCompile(`^(?:(?:[^\n]*?variable ')?([^\n]*)' contains whitespaces|(?:(?:[^\n]*?line [0-9]+: \[)?([0-9 ]+)\]|(?:[^\n]*?line ')?([^\n]*)')\.?(?:\r?\n){1,2}(?:See|Run) 'docker )`)

// said tells where text holds a line of an env file, in the words of docker or
// compose. start: it can begin inside such a line.
func said(text string, start bool) (found []span) {
	group := func(m []int) (s span) { // the one that is there
		for i := 2; i < len(m); i += 2 {
			if m[i] >= 0 {
				s = span{m[i], m[i+1]}
			}
		}
		return s
	}
	for _, one := range envSaid {
		for from := 0; ; {
			at := strings.Index(text[from:], one.first)
			if at < 0 {
				break
			}
			at += from
			from = at + len(one.first)
			line := max(at-4200, 0) // as long as the path of a file can be
			line += strings.LastIndexByte(text[line:at], '\n') + 1
			if near := text[max(at-2, 0):at]; near != ": " && near != "s " && near != `" ` || !one.before.MatchString(text[line:at]) {
				continue
			}
			if m := one.behind.FindStringSubmatchIndex(text[from:]); m != nil {
				if s := group(m); s[1] > s[0] {
					found = append(found, span{from + s[0], from + s[1]})
				}
				from += m[1]
			}
		}
	}
	if !start {
		return found
	}
	end := group(envSaidEnd.FindStringSubmatchIndex(text))
	if end[1] > end[0] && !slices.ContainsFunc(found, func(s span) bool { return s[0] <= end[1] }) {
		found = append(found, end)
	}
	return found
}

func saidIn(text string, start bool) []span {
	find := func(text string) []span { return said(text, start) }
	seen := through(text, spansOf(ansiCodes, text), find)
	found := slices.Clone(seen)
	for _, s := range find(text) { // as it is, too: a cut colour code takes the next letter with it
		if !slices.ContainsFunc(seen, func(f span) bool { return s[0] < f[1] && f[0] < s[1] }) {
			found = append(found, s)
		}
	}
	return found
}

// WithoutSaid is text, which the worker printed, without the lines of env files
// that docker or compose repeats in it.
func WithoutSaid(text string) string {
	return neverPanics(func() string { return without(text, saidIn(text, false)) })
}

// neverPanics: a fault while ajx looks for secrets costs the text, never the
// attempt. And the text is not shown as it came.
func neverPanics(look func() string) (out string) {
	defer func() {
		if recover() != nil {
			out = unread
		}
	}()
	return look()
}

// Hide is text without the noted values and without what said finds.
func Hide(text string) string { return hide(text, false, false, false, false) }

// hide: start, end: the text can begin, or end, inside a value, and that part
// goes too; line: it can be one line of a value that has several; broken: one
// can stand anywhere, see brokenPieces.
func hide(text string, start, end, line, broken bool) string {
	if text == "" {
		return text
	}
	return neverPanics(func() string { return hideKnown(text, start, end, line, broken) })
}

func hideKnown(text string, start, end, line, broken bool) string {
	noteSignIns()
	text = WithoutSaid(text)
	lists := knownSecrets()
	if len(lists.long) == 0 && len(lists.short) == 0 {
		return text
	}
	values := lists.long
	if line {
		values = append(slices.Clone(values), lists.lines...)
	}
	least, first, from, to := map[bool]int{true: 4}, 0, 7, 7 // in base64 and hex a value can always be cut
	if start {
		first, from = 4, 4
	}
	if end {
		to = 4
	}
	text = hidden(text, func(text string) []span {
		spans := coded(text, lists.probes, lists.short4, lists.quoted, from, to, 2)
		if len(lists.keys) > 0 {
			spans = append(spans, pieces(text, lists.keys)...)
		}
		whole := func(text string) []span { return spelled(text, lists.plain, first, least[end], false) }
		spans = append(spans, spelled(text, values, first, least[end], broken)...)
		spans = append(spans, through(text, offsets(text), whole)...)
		return append(spans, through(text, lineEnds(text), whole)...)
	})
	if strings.Contains(text, "\x1b") { // a broken colour code: what looks like its end is the first letter of a value
		text = without(text, spelled(text, values, 0, 0, false))
	}
	if line {
		first = 0
	}
	return hidden(text, func(text string) []span {
		return append(words(text, lists.short, lists.shortQuoted, first, least[end && !line], broken), through(text, offsets(text), func(text string) []span { return words(text, lists.short, nil, 0, 0, false) })...)
	})
}

var (
	schemeFirst = regexp.MustCompile(`^[a-z][a-z0-9+]{1,18}://`)
	lettersOnly = regexp.MustCompile(`^[A-Za-z]+$`)
)

// cut tells how many bytes, the signs not counted, at the end of told are the
// start of a value; at least so many. code: it goes on with what is written as a
// code, see anyCode; 0: it need not. only: the one of values to look
// for, or -1. backwards: told and the values are read so.
func cut(told string, values []needle, only int, code int, least int, backwards bool) int {
	bare, back, most := unsigned(told), reversed(told), least-1
	quote := back != "" && strings.IndexByte("'\"`", back[0]) >= 0 && !(back[0] == '\'' && strings.HasSuffix(bare, "!")) // git writes '\!' for one sign
	for i, one := range values {
		value, text := one.bare, one.value
		if backwards {
			value, text = one.bareBack, one.valueBack
		}
		if len(value) < 4 || one.placed || (only < 0) != (one.eaten == "") || only >= 0 && i != only {
			continue
		}
		for at := max(0, len(bare)-len(value)); at < len(bare)-most; at++ {
			next := strings.Index(bare[at:], value[:min(4, least)])
			if next < 0 || at+next >= len(bare)-most {
				break
			}
			at += next
			if !strings.HasPrefix(value, bare[at:]) {
				continue
			}
			size := len(bare) - at
			part := signedPart(text, size)
			after := text[len(part):]
			there := back[len(signedPart(back, size)):]
			there = back[:len(back)-len(strings.TrimLeft(there, quoteSigns))] // with the signs before it
			// Behind a quote that is not the value's own it was not cut.
			own := after != "" && (isSign(after[0]) || after[0] == '!' && back[0] == '\'')
			plain := code != 0 && after != "" && int(after[0])&(code>>8) != code&0xff && (isAlnum(after[0]) || strings.IndexByte("-_.", after[0]) >= 0)
			if scheme := schemeFirst.FindStringIndex(text); scheme != nil && len(part) <= scheme[1] || // `postgres`: no secret yet
				size < LongSecret && at > 0 && lettersOnly.MatchString(bare[at-1:]) { // `host` in localhost
				continue
			}
			if len(part) < len(text) && (!quote || own) && !plain && hasSigns(there, part) {
				most = size
			}
		}
	}
	if most < least {
		return 0
	}
	return most
}

// signedPart is the start of text with size bytes that are no signs.
func signedPart(text string, size int) string {
	at := 0
	for ; size > 0; at++ {
		if !isSign(text[at]) {
			size--
		}
	}
	return text[:at]
}

func reversed(text string) string {
	out := []byte(text)
	slices.Reverse(out)
	return string(out)
}

// longestOf is how many bytes of a text a cut value can take there.
func longestOf(values []needle) (longest int) {
	for _, value := range values {
		longest = max(longest, len(value.value))
	}
	return 10 + 7*longest
}

// anyCode: no sign fits. Else a code is which bits of the sign are known, and behind
// them how they stand.
const anyCode = 1

// cutStart tells how much of what spelled reads is the end of a value, perhaps
// behind the rest of a code.
func cutStart(told string, values []needle, least int) (last int) {
	head := told
	for strings.HasPrefix(head, "\ufffd") { // a character that was cut
		head = head[3:]
	}
	mark := len(told) - len(head)
	head = head[:min(len(head), longestOf(values))]
	for skip := 0; skip < 13 && skip <= len(head); skip++ {
		code := 0
		if left := head[:skip]; skip > 0 {
			if !utf8.ValidString(left) || !codeEnded.MatchString(left) {
				continue
			}
			code = anyCode
			if said, end := hexAt(left[max(skip-2, 0):], 2, 2); end > 0 {
				code = 0xff00 | said
			} else if said, end := hexAt(left[skip-1:], 1, 1); end > 0 {
				code = 0x0f00 | said
			}
		}
		if most := cut(reversed(head[skip:]), values, -1, code, least, true); most > 0 {
			last = max(last, mark+skip+most)
		}
	}
	return last
}

// cutEnd tells where in what spelled reads a value begins that is cut at the
// end, perhaps in a code; or -1. only: the one of values to look for, or -1.
// whole: how long it is.
func cutEnd(told string, values []needle, least, only, whole int) int {
	tail, first := told[max(len(told)-longestOf(values), 0):], -1
	begun, near := 0, tail[max(len(tail)-40, 0):]
	if m := codeBegun.FindStringIndex(near); m != nil {
		begun = len(near) - m[0]
	}
	last := func(i int) byte { return tail[len(tail)-i] }
	letter := len(tail) > 2 && last(1) == '\\' && last(3) == '\\' // bash's \a\b\ goes on with a letter
	for i, text := range []string{tail, tail[:len(tail)-begun]}[:1+min(begun, 1)] {
		for strings.HasSuffix(text, "\ufffd") {
			text = text[:len(text)-3]
		}
		code := 0
		if !letter && tail != "" && (i == 0 && (last(1) == '\\' || last(1) == '$') || i == 1 && (last(begun) == '&' || strings.Trim(tail[len(tail)-begun:], `\`) == "")) {
			code = anyCode
		}
		if most := cut(text, values, only, code, least, false); most > 0 {
			if at := whole - len(unsigned(tail)) + len(unsigned(text)) - most; first < 0 || at < first {
				first = at
			}
		}
	}
	return first
}

var (
	alnums    = regexp.MustCompile(`[A-Za-z0-9]+`)
	plainPart = regexp.MustCompile(`^(?:[A-Za-z]?[a-z]{1,15}[0-9]{0,4}|[A-Z]{1,10}[0-9]{0,4}|[0-9]{1,7})$`)
)

// HideTail is Hide for the last keep characters of an output that is stored
// only from some point on: the value that was cut there is gone too. The cut
// comes first, so that what is hidden cannot bring back what was dropped. A
// command that was stopped, or a part of it that died, can end inside a value:
// no exit code tells, so the end always counts as cut. And what
// the next program printed can stand behind it: brokenPieces. The start can be cut by
// the command itself (`tail -c 2000`).
func HideTail(text string, keep int) string {
	return neverPanics(func() string { return hideTail(text, keep) })
}

func hideTail(text string, keep int) string {
	kept := Tail(text, keep)
	cut := len(text) - len(kept)
	var spans []span
	// Looked for in all that is there: a line can be longer than what is kept.
	// From four times that much on (see newTail) more was there.
	for _, s := range saidIn(text, len(text) >= 4*keep || cut == 0 && len(text) >= keep) {
		if s[1] > cut {
			spans = append(spans, span{max(s[0]-cut, 0), s[1] - cut})
		}
	}
	return hide(without(kept, spans), len(text) >= keep, !strings.HasSuffix(text, "\n"), false, true)
}

// HideCut is Hide for a text that can end inside a value: the part of the value
// that is there goes too.
func HideCut(text string) string { return hide(text, false, true, false, true) }

// HideLine is Hide for one line of an output, or a piece of a long one: it can
// begin and end inside a value, or be one line of a value that has several.
func HideLine(line string) string { return hide(line, true, true, true, true) }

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
	NoteSecret(name, percentDecoded(value), 1)
}

// percentDecoded leaves a stray "%", as curl and urllib do.
func percentDecoded(value string) string {
	return percentPair.ReplaceAllStringFunc(value, func(code string) string {
		plain, _ := hex.DecodeString(code[1:])
		return string(plain)
	})
}
