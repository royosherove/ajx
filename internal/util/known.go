package util

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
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

const beforeWord, afterWord = "\x00 \t\r\n\"'`=:,;([{<>&@#?", "\x00 \t\r\n\"'`,;)]}<>&@\\#?"

var known struct {
	sync.Mutex
	values  map[string]bool
	sure    map[string]int // those of them whose variable's name says that they are a secret: 2, a password; 1, a key or a token
	ready   bool           // the lists below are made when first needed
	forms   []string
	uncoded []string // those that are no base64 or hex
	short   []string
	short4  []string           // those to look for in base64 and hex: no shorter one, "=x" stands in many a decoded byte
	lines   []string           // of the values that have more than one
	plain   map[string][]probe // of the forms of the long values that are no base64 or hex
	keys    map[string][]probe // of private keys, whose lines can be broken anew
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
	sourceLine  = regexp.MustCompile(`[ \t][^\s\v:]{1,100}:[0-9]{1,6}$`)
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
		if parts, words := secretsIn(" "+settingP.ReplaceAllString(text, " "), 0, 0, random); len(parts)+len(words) > 0 {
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
	out = append(out, strings.ReplaceAll(value, "'", `'\''`), strings.NewReplacer("'", `'\''`, "!", `'\!'`).Replace(value), strings.ReplaceAll(value, "'", `'"'"'`),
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
// says that the value is a secret.
// shortcut: a part that is a short word, or the user, the host or the database
// too, stays readable: to hide "postgres" would blank ordinary output, and
// one under 8 characters is not looked for in base64 and hex, which is slow.
// Upgrade if ajx can tell where in an output a password stands.
func secretsIn(value string, sure int, deeper int, random func(string) bool) (anywhere, words map[string]bool) {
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
	anywhere, words = map[string]bool{}, map[string]bool{}
	if deeper > 0 { // a key file in base64, "Basic", what docker keeps
		decoded := map[string]bool{decodedText(value, 16): true}
		for _, part := range append(SortedKeys(parts), SortedKeys(maybe)...) {
			decoded[decodedText(part, 8)] = true
		}
		delete(decoded, "")
		for text := range decoded {
			parts[text] = true
			more, moreWords := secretsIn(text, 2, deeper-1, looksRandom)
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

// knownSecrets are the forms of the long values, the short values, and the places
// to look for in decoded bytes.
func knownSecrets() (forms, short []string, plain map[string][]probe) {
	known.Lock()
	defer known.Unlock()
	if !known.ready {
		known.short4 = nil
		long, uncoded, short, plain, lines, whole := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		for v := range known.values {
			whole[v] = true
			if RuneLen(v) < LongSecret {
				short[v] = true
				if RuneLen(v) >= 4 {
					known.short4 = append(known.short4, v)
				}
				continue
			}
			mark(long, secretForms(v, true)...)
			mark(uncoded, secretForms(v, false)...)
			parts, words := secretsIn(v, known.sure[v], 2, looksRandom)
			for part := range parts {
				whole[part] = true
				mark(uncoded, secretForms(part, false)...)
				mark(long, secretForms(part, strings.Contains(part, `"`) && !strings.Contains(part, "\n") && RuneLen(part) < 200)...)
			}
			maps.Copy(short, words)
		}
		keys := map[string]bool{}
		for v := range whole {
			for _, m := range keyBlock.FindAllStringSubmatch(v, -1) {
				keys[keyBreak.ReplaceAllString(strings.NewReplacer(`\n`, "\n", `\r`, "\n").Replace(m[1]), "")] = true
			}
			if parts := SplitLines(v); len(parts) > 1 {
				for _, part := range parts {
					if part = strings.TrimSpace(part); RuneLen(part) >= 4 {
						lines[part] = true
					}
				}
			}
		}
		for _, v := range append(SortedKeys(whole), SortedKeys(short)...) {
			if RuneLen(v) < LongSecret {
				continue
			}
			parts := []string{v}
			for _, pattern := range signIn {
				for _, m := range pattern.FindAllStringSubmatch(v, -1) {
					parts = append(parts, m[1])
				}
			}
			for _, part := range parts {
				mark(plain, secretForms(part, false)...)
			}
		}
		known.lines, known.uncoded = longestFirst(lines), longestFirst(uncoded)
		known.forms, known.plain, known.keys = longestFirst(long), probesOf(plain), probesOf(keys)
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
			if (at == 0 && !tiny || at > 0 && strings.IndexByte(before, text[at-1]) >= 0 || !tiny && strings.HasSuffix(text[:at], "//")) &&
				(end == len(text) || strings.IndexByte(afterWord, text[end]) >= 0 || wordEnd.MatchString(text[end:min(len(text), end+2)])) {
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

// hidden is text without the spans that find gives. Colour codes are looked
// through: a value can have one in it (grep --color).
func hidden(text string, find func(string) []span) string {
	return without(text, throughColours(text, find))
}

func throughColours(text string, find func(string) []span) []span {
	if !strings.Contains(text, "\x1b") {
		return find(text)
	}
	var codes []span
	for _, m := range ansiCodes.FindAllStringIndex(text, -1) {
		codes = append(codes, span{m[0], m[1]})
	}
	return through(text, codes, find)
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
		if m := sourceLine.FindStringIndex(line); m != nil {
			line = strings.TrimRight(line[:m[0]], fill)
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
	{"variable '", regexp.MustCompile(dockerSays), regexp.MustCompile(`^(?:([^\n]*?)' contains whitespaces|([^\n]*))`)}, // the second: a sign in the line ended the output's line
	{"no variable name on line '", regexp.MustCompile(dockerSays), regexp.MustCompile(`^(?:([^\n]*)'|([^\n]*))`)},
	{"invalid utf8 bytes at line ", regexp.MustCompile(dockerSays + `|env file [^\n]* contains $`), regexp.MustCompile(`^[0-9]{1,9}: \[([0-9 ]*)`)}, // the bytes of the line, as numbers
	{"unterminated quoted value ", regexp.MustCompile(composeSays + `line [0-9]+: $`), regexp.MustCompile(`^([^\n]*)`)},
	{"in variable name ", regexp.MustCompile(composeSays + `line [0-9]+: unexpected character "[^\n]{1,12}" $`), regexp.MustCompile(`^"((?:[^"\\\n]|\\[^\n])*)`)},
	{`Invalid template: "`, regexp.MustCompile(composeSays + `$`), regexp.MustCompile(`^((?:[^"\\\n]|\\[^\n])*)`)},
}

// envSaidEnd is the end of one, at the start of an output.
var envSaidEnd = regexp.MustCompile(`^(?:(?:[^\n]*?variable ')?([^\n]*?)' contains whitespaces|(?:[^\n]*?line [0-9]+: \[)?([0-9 ]+)\]\.?(?:\n|$)|(?:[^\n]*?line ')?([^\n]*)'\.?\n{1,2}(?:See|Run) 'docker )`)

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
			if !one.before.MatchString(text[line:at]) {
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
	return throughColours(text, func(text string) []span { return said(text, start) })
}

// maySay is a look at a raw line, before it is read as JSON.
func maySay(raw string) bool {
	return slices.ContainsFunc([]string{"variable ", "utf8 bytes", "unterminated quoted", "Invalid template", "\x1b", "\\u001b"},
		func(words string) bool { return strings.Contains(raw, words) })
}

// HideSaid takes the lines of env files out of a recorded output, line by line:
// a new file in its place, or nothing is changed. records: the lines are {"at",
// "line"}; one that is JSON itself is the agent's own event and stays.
func HideSaid(path string, records bool) error {
	clean := func(raw string) string {
		if !maySay(raw) {
			return raw
		} else if !records {
			return without(raw, saidIn(raw, false))
		}
		var record M
		_ = json.Unmarshal([]byte(raw), &record)
		text := S(record["line"])
		spans := saidIn(text, false)
		if len(spans) == 0 || strings.HasPrefix(strings.TrimSpace(text), "{") {
			return raw
		}
		record["line"] = without(text, spans)
		return Compact(record) + "\n"
	}
	old, err := os.Open(path)
	if err != nil {
		return nil // nothing was recorded
	}
	defer old.Close()
	each := func(to io.Writer) (changed bool, err error) { // a line at a time
		_, err = old.Seek(0, io.SeekStart)
		for in := bufio.NewReader(old); err == nil; {
			var raw string
			raw, err = in.ReadString('\n')
			now := clean(raw)
			changed = changed || now != raw
			if _, failed := io.WriteString(to, now); failed != nil {
				return changed, failed
			}
		}
		if err == io.EOF {
			err = nil
		}
		return changed, err
	}
	if changed, err := each(io.Discard); err != nil || !changed {
		return err
	}
	fresh := path + ".new"
	_ = os.Remove(fresh) // of an ajx that was killed
	defer os.Remove(fresh)
	info, err := old.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(fresh, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	to := bufio.NewWriter(out)
	_, err = each(to)
	if err = errors.Join(err, to.Flush(), out.Chmod(info.Mode().Perm()), out.Close()); err != nil {
		return err
	}
	return os.Rename(fresh, path)
}

// Hide is text without the noted values and without what said finds.
func Hide(text string) string { return hide(text, false, false, false) }

// hide: start, end: the text can begin, or end, inside a value, and that part
// goes too; line: it can be one line of a value that has several.
func hide(text string, start, end, line bool) string {
	if text == "" {
		return text
	}
	text = without(text, saidIn(text, false))
	forms, short, plain := knownSecrets()
	if len(forms) == 0 && len(short) == 0 {
		return text
	}
	known.Lock()
	lines, keys, coded4, uncoded := known.lines, known.keys, known.short4, known.uncoded
	known.Unlock()
	if line {
		forms = append(slices.Clone(forms), lines...)
	}
	text = hidden(text, func(text string) []span {
		spans := coded(text, plain, coded4, 2)
		if len(keys) > 0 {
			spans = append(spans, pieces(text, keys)...)
		}
		whole := func(forms []string) func(string) []span {
			return func(text string) []span {
				spans := formsIn(text, forms)
				if start {
					spans = append(spans, cutStart(text, forms)...)
				}
				if end {
					spans = append(spans, cutEnd(text, forms)...)
				}
				return spans
			}
		}
		spans = append(spans, whole(forms)(text)...)
		spans = append(spans, through(text, offsets(text), whole(uncoded))...)
		return append(spans, through(text, lineEnds(text), whole(uncoded))...)
	})
	if strings.Contains(text, "\x1b") { // a broken colour code: what looks like its end is the first letter of a value
		text = without(text, formsIn(text, forms))
	}
	return hidden(text, func(text string) []span {
		return append(words(text, short), through(text, offsets(text), func(text string) []span { return words(text, short) })...)
	})
}

// formsIn tells where one of forms stands in text.
func formsIn(text string, forms []string) (spans []span) {
	for _, form := range forms {
		for at := range places(text, form) {
			spans = append(spans, span{at, at + len(form)})
		}
	}
	return spans
}

// cutStart is the end of a value at the start of text.
func cutStart(text string, forms []string) []span {
	rest := strings.TrimLeft(text, "\ufffd") // a character that was cut
	most := 0
	for _, form := range forms {
		for at := 1; len(rest) >= 4 && at < len(form); at++ {
			next := strings.Index(form[at:], rest[:4])
			if next < 0 {
				break
			}
			if at += next; strings.HasPrefix(rest, form[at:]) {
				most = max(most, len(form)-at)
			}
		}
	}
	if most == 0 {
		return nil
	}
	return []span{{0, len(text) - len(rest) + most}}
}

// cutEnd is the start of a value at the end of text.
func cutEnd(text string, forms []string) []span {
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
	if first == len(body) {
		return nil
	}
	return []span{{first, len(text)}}
}

// HideTail is Hide for the last keep characters of an output that is stored
// only from some point on: the value that was cut there is gone too. The cut
// comes first, so that what is hidden cannot bring back what was dropped.
func HideTail(text string, keep int) string {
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
	return hide(without(kept, spans), len(text) >= keep, false, false)
}

// HideCut is Hide for a text that can end inside a value: the part of the value
// that is there goes too.
func HideCut(text string) string { return hide(text, false, true, false) }

// HideLine is Hide for one line of an output, or a piece of a long one: it can
// begin and end inside a value, or be one line of a value that has several.
func HideLine(line string) string { return hide(line, true, true, true) }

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
