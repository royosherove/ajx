package export

// One ask of one run as a Markdown text for a tracker or a coding agent
// (`ajx export --ask ID --format issue`); ports lib/ajx/export_issue.py.
//
// The text is made to be pasted somewhere public, so every string taken from
// the run is treated as data:
//
//   - it goes through the export's path relabeling, then through a pattern
//     mask (private keys, tokens and passwords, account and user names, home
//     folders, e-mail addresses); each masked piece leaves a marker that names
//     its kind, and the hits are counted per kind;
//   - control and bidirectional-override characters become U+FFFD; long text
//     is cut with a marker;
//   - it is only ever written inside a code fence longer than any backtick run
//     it holds, or a code span, so it cannot end its block, mention a name, or
//     become a link.
//
// The mask works by pattern only. It never reads the environment or a
// credential file, it can miss a secret, and it keeps the rest of the command
// output: the text must be read before it is posted. Nothing here opens a
// network connection or files anything.

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/envcheck"
	"github.com/royosherove/ajx/internal/render/pyfmt"
	"github.com/royosherove/ajx/internal/util"
)

// MaskKinds are the kinds of masked pieces, in the order they are reported.
var MaskKinds = []string{"private key", "secret", "account", "user", "email"}

const (
	maxLines, headLines, tailLines = 20, 12, 7 // a cut block keeps 12 + marker + 7 lines
	maxLine                        = 200       // characters kept of one line
	maxSpan                        = 200       // characters kept of a one-line value (title, product, ids)
	wrapWidth                      = 100       // prose is wrapped to this width inside its block
	maxPart                        = 10000     // characters read at each end of a longer text
	maxEvents                      = 5         // evidence events shown in full
	maxListed                      = 20        // further event ids named
	readFirst                      = "> **Read this whole text once before you post it.** AJX cannot know every secret: a password, a token or a key\n" +
		"> may still stand below. Take it out by hand, then delete this note.\n"
	followUp = "ajx ci trial.toml --output <new-folder>"
)

var (
	askIDRe        = regexp.MustCompile(`^ASK-[0-9]{1,9}$`)
	anyCaseAskIDRe = regexp.MustCompile(`^[Aa][Ss][Kk]-[0-9]{1,9}$`)
	backticksRe    = regexp.MustCompile("`+")
	blanksRe       = regexp.MustCompile(`[ \t]+`)
	spacesRe       = regexp.MustCompile(`[ \t\n]+`)
)

// ci is a case-insensitive spelling of an ASCII word, the same bytes for
// Python's and Go's engines.
func ci(word string) string {
	var b strings.Builder
	for _, r := range word {
		if unicode.IsLetter(r) {
			b.WriteString("[" + strings.ToUpper(string(r)) + strings.ToLower(string(r)) + "]")
		} else {
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	return b.String()
}

type maskRule struct {
	kind, pattern, replacement string
	outer, keep                int // group numbers in the combined pattern; keep 0 = none
}

var indentRe = regexp.MustCompile(`^(?:[ \t]|\\{1,8}t)*`)

const (
	secretMarker = "<secret removed>"
	// A wrapped line, its end written out; ` in PowerShell, ^ in cmd.
	wrapped     = `(?:(?:\\{3}|\\{6}|[` + "`" + `^]\\{1,2})(?:r\\{1,2})?n|[` + "`" + `^]\n)[ \t]*`
	markers     = `<(?:private key|secret|account|user|email) removed>`
	quotedValue = `(?:"(?:[^"\\\n]|\\[^\n])*"|'[^'\n]*')[^ \t\n,;})\]]*` // with what is glued to the closing quote
	twelve      = `[0-9]{12}`
	hidden      = "\ue001" // what is hidden before the rules run, in quotes
	hiddenBare  = "\ue002" // in no quotes
	// in quotes that are escaped: then the rest of a line may be the same text, and goes with it
	hiddenEscaped = "\ue003"
	gone          = "[\ue001\ue003]" + `[^ \t\n,;})\]\\]*`
	// A value between escaped quotes, as in a JSON text inside a JSON text: \"value\".
	escapedValue = `\\{1,8}"[^"\\\n]*(?:\\{1,8}[^"\\\n][^"\\\n]*)*\\{1,8}"`
	// A command recorded as a list of arguments, ["--password", "value"]: the
	// flag's closing quote and the comma, then the value as the next item.
	blanks  = `(?:[ \t\n]|\\[nt])*` // also a line end written out, as in a JSON text
	itemEnd = `\\{0,8}["']` + blanks + "," + blanks
	// The next item may be a key of its own, "--with-token", "token": "value": then the value is that key's.
	keyItem = `\\{0,8}["'][^"'\\\n]{1,80}\\{0,8}["'][ \t]*:[ \t]*(?:\n[ \t]*)?`    // the value may stand on the next line
	flagEnd = `(?:[ \t]+(?:` + wrapped + `)?|` + itemEnd + "(?:" + keyItem + ")?)" // between a flag and its value; \ and a line end may be written out
)

// knownTokens are token shapes known by their prefix alone: the common ones,
// not a complete list.
var knownTokens = "(?:" + strings.Join([]string{
	`[sr]k_(?:live|test|prod)_[A-Za-z0-9]{10,}`, `whsec_[A-Za-z0-9]{20,}`, // Stripe
	`hf_[A-Za-z0-9]{20,}`,                        // Hugging Face
	`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`, // SendGrid
	`shp(?:at|ca|pa|ss)_[A-Za-z0-9]{20,}`,        // Shopify
	`do[opr]_v1_[A-Za-z0-9]{20,}`,                // DigitalOcean
	`pypi-Ag[A-Za-z0-9_-]{22,}`, `npm_[A-Za-z0-9]{30,}`, `dckr_pat_[A-Za-z0-9_-]{20,}`,
	`gl(?:ptt|dt|rt)-[A-Za-z0-9_-]{20,}`, `xapp-[0-9]-[A-Za-z0-9-]{20,}`, // GitLab, Slack
	`ya29\.[A-Za-z0-9_-]{20,}`, `GOCSPX-[A-Za-z0-9_-]{20,}`, // Google
	`dapi[a-f0-9]{32}`, `hvs\.[A-Za-z0-9_-]{20,}`, `AGE-SECRET-KEY-1[A-Z0-9]{20,}`,
	`sntry[su]_[A-Za-z0-9_=+/-]{20,}`, `glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}`, `NRAK-[A-Z0-9]{20,}`,
	`PMAK-[A-Fa-f0-9]{24}-[A-Fa-f0-9]{20,}`, `lin_api_[A-Za-z0-9]{20,}`, `ATATT3[A-Za-z0-9_=-]{20,}`,
	`pul-[a-f0-9]{40}`, `dp\.(?:pt|st|ct|sa|scim|audit)\.[A-Za-z0-9]{20,}`,
	`pscale_(?:tkn|pw|oauth)_[A-Za-z0-9_.=-]{20,}`, `sbp_[a-f0-9]{40}`, `ntn_[A-Za-z0-9]{20,}`,
	`[0-9]{8,10}:AA[A-Za-z0-9_-]{33}`, // Telegram
	`gsk_[A-Za-z0-9]{20,}`, `xai-[A-Za-z0-9]{20,}`, `r8_[A-Za-z0-9]{20,}`, `pplx-[A-Za-z0-9]{20,}`,
}, "|") + ")"

// laterRes are later passes, over the masked text. A rule is (kept)(value) or
// (kept)(value)(kept): the value becomes a secret marker. A rule with no
// group keeps its match as it is.
//
// First a value sent to a command that reads a password from its input: echo
// VALUE | docker login --password-stdin, the same with <<< VALUE, and the
// lines of a here-document (to the end of the text: when in doubt, mask). A
// lone $VARIABLE holds no value and stays.
//
// Then, after the password arguments of toolTable, the token shapes that no
// name announces, where a word does not run into them.
var laterRes, hereRe, maskedAlreadyRe, uuidHeadRe = func() ([]*regexp.Regexp, *regexp.Regexp, *regexp.Regexp, *regexp.Regexp) {
	edge := `(?:^|[^A-Za-z0-9_.-]|\\[nrt])` // the command word does not sit inside another word; it may follow a written-out line end
	rest := `(?:[^\n;|&]|\\\n){0,200}?`     // the rest of one command
	var readers []string
	for _, w := range []string{"stdin", "login", "passw", "passphrase", "secret", "token", "credential", "kinit", "cryptsetup", "htpasswd", "ssh-add"} {
		readers = append(readers, ci(w))
	}
	readsInput := "(?:" + strings.Join(append(readers, `sudo(?:[ \t]+-[A-Za-z]+(?:[ \t]+[A-Za-z0-9_]+)?){0,4}[ \t]+-[A-Za-z]*S`, `-fd[ =]?0`), "|") + ")"
	echo := edge + `(?:echo|printf)(?:[ \t]+-[A-Za-z]+){0,4}[ \t]+(?:["']?%s(?:\\n)?["']?[ \t]+)?`
	variable := `"?\$\{?[A-Za-z_][A-Za-z0-9_]*\}?"?`
	echoed := `(?:"(?:[^"\\\n]|\\[^\n])*"|'[^'\n]*'|\\[^\n]|[^%s\n|;&"'\\])` // a | inside quotes is no pipe
	// The pipe may sit on the next line, and one more command may stand between: echo V | tee log | docker login.
	pipedInto := `([ \t]*(?:\\\n[ \t]*)?\|&?[ \t\n]*(?:[^ \t\n;&][^\n;&]{0,199}?)?` + readsInput + ")"
	input := strings.Join([]string{
		echo + variable + `[ \t]*\|`,
		"(" + echo + ")(" + fmt.Sprintf(echoed, ` \t`) + "(?:(?:" + fmt.Sprintf(echoed, "") + "){0,198}?" + fmt.Sprintf(echoed, ` \t`) + ")?)" + pipedInto, // from a word to a word
		"(" + echo + `)([^ \t\n|;&](?:[^\n|;&]{0,198}?[^ \t\n|;&])?)` + pipedInto,                                                                          // a quote left open
		// An unquoted value ends at a quote: the next item of a list is not part of it.
		"(" + readsInput + rest + `<<<[ \t]*)(\$?` + quotedValue + "|" + escapedValue + `|[^ \t\n;|&"'\\]+)`,
	}, "|")
	hereWord := `<<-?[ \t]*\\?["']?([A-Za-z_][A-Za-z0-9_]{0,30})["']?`
	here := regexp.MustCompile(readsInput + rest + hereWord + `[^\n<]{0,60}?(\n|\\n)|` +
		hereWord + `[^\n<]{0,200}?` + readsInput + `[^\n<]{0,60}?(\n|\\n)`) // cat <<EOF | docker login
	tokens := strings.Join([]string{
		`(^|[^A-Za-z0-9]|\\[nrt])(` + knownTokens + `)`, // \n: a line end written out, as in JSON
		`(hooks\.slack\.com/(?:services|workflows|triggers)/)([A-Za-z0-9/_+-]{20,})`,
		`(api\.telegram\.org/(?:file/)?bot)([0-9]{5,}:[A-Za-z0-9_-]{20,})`,
	}, "|")
	return []*regexp.Regexp{regexp.MustCompile(input), regexp.MustCompile(tokens)}, here,
		regexp.MustCompile("^(?:" + markers + `|["'\\ \t\n])+$`), // markers, quotes and a line continuation only
		regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-$`) // 24 characters
}()

// cis is one of the words, in any case.
func cis(words ...string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = ci(w)
	}
	return strings.Join(out, "|")
}

// secretWords in a name say that its value is a secret.
var secretWords = "(?:" + strings.Join([]string{ci("password"), ci("passwd"), ci("passphrase"), ci("secret"), ci("token"),
	"(?:" + cis("api", "access", "private", "signing", "encryption", "auth", "account", "master", "database") + ")[_-]?" + ci("key"),
	ci("cookie"), ci("session") + "[_-]?" + ci("id")}, "|") + ")"

// maskRules: a pattern's first group, when it has one, is kept in front of
// the replacement. A rule with no kind keeps its match as it is, so that no
// later rule starts inside it. One pass over the text, leftmost match first, earlier
// rules first at the same place, so an inserted marker is never matched
// again. No lookaround, only explicit ASCII classes and bounded prefixes:
// Python's re gives the same matches and stays linear on long unbroken text.
var maskRe, maskRules = func() (*regexp.Regexp, []maskRule) {
	name := `[A-Za-z0-9_.-]{0,40}` // bounded: an unbroken run of any length is still read in linear time
	// Short names that only count right before the separator: DB_PASS=, Pwd=, sig=, auth= (not passed: or author:).
	exactWords := "(?:" + cis("pass", "pwd", "signature", "sig", "auth") + ")"
	// user, username, user.name, account_id ...: not user-agent or --user-data.
	accountWords := "(?:" + cis("user", "login", "account", "owner") + ")(?:[_.-]?(?:" + cis("name", "id") + "))?"
	sep := `\\{0,8}["']?\]?[ \t]*[:=][ \t]*`
	quoted := quotedValue
	// After name= or name: a quoted value, a YAML block, the rest of the line, or else the next line: when in doubt, mask.
	value := "(?:" + hidden + `[^ \t\n,;})\]\\]*|` + quoted + `|[|>][-+]?[ \t]*\n(?:[ \t]+[^\n]*\n?)+|[^\n]+|\n[^\n]+)`
	// A flag's value: quoted (to the end of the line when the quote stays open), on the
	// next line after a shell line continuation, or one word.
	// A word that starts with << opens a here-document or is <<<, and a lone < is a redirect: not a value.
	// After { or [ the value is somewhere inside: the rest of the line.
	flagValue := "(?:" + gone + "|" + quoted + "|" + escapedValue + `[^ \t\n\]\\]*|\\{1,8}"[^\n]*|"[^"\n]*|'[^'\n]*|\\\n[ \t]*[^ \t\n]+|[{\[][^\n]*|(?:[^ \t\n\]<]|<[^ \t\n\]<])[^ \t\n\]]*)`
	// "user:pass word", in quotes as a whole.
	quotedPair := `(?:"[^"\\\n:]{1,64}:(?:[^"\\\n]|\\[^\n])*"|'[^'\n:]{1,64}:[^'\n]*'` +
		`|\\{1,8}"[^"\\\n:]{1,64}:[^"\\\n]*(?:\\{1,8}[^"\\\n][^"\\\n]*)*\\{1,8}")`
	// The same as an item of a list; "http://host" is not a pair.
	listPair := `(?:"[^"\\\n:]{1,64}:(?:[^"\\\n/]|\\[^\n]|/[^"/\\\n])(?:[^"\\\n]|\\[^\n])*"|'[^'\n:]{1,64}:(?:[^'\n/]|/[^'/\n])[^'\n]*'` +
		`|\\{1,8}"[^"\\\n:]{1,64}:(?:[^"\\\n/]|/[^"/\\\n])[^"\\\n]*(?:\\{1,8}[^"\\\n][^"\\\n]*)*\\{1,8}")`
	dashes := `-{4,5} ?`
	keyWords := ` [A-Za-z0-9 ]{0,40}` + ci("private") + " " + ci("key") + `[A-Za-z0-9 ]{0,40} ?-{4,5}`
	keyBlock := dashes + ci("begin") + keyWords
	// A private key as the value of a name is masked whole, not only its first line.
	value = `(?:\\{0,8}["']?\n?[ \t]*` + keyBlock + `(?:[\s\S]*?` + dashes + ci("end") + keyWords + `|[\s\S]*)|` + value + ")"
	// The value of a name in the next item of a list, or in a "value" field beside a "name" field.
	pairValue := "(?:" + gone + "|" + quoted + "|" + escapedValue + `[^ \t\n,;})\]\\]*)`
	pairName := "(?:" + ci("authorization") + "|" + secretWords + name + "|-" + ci("key") + ")"
	homes := "(/" + ci("home") + "/|/" + ci("users") + "/)"
	winHomes := `(\\{1,4}` + ci("users") + `\\{1,4})`
	homeName := "[^/ \\t\\n\"'`:<>]+"
	winName := "[^\\\\ \\t\\n\"'`:<>]+"
	const secret, account, user = secretMarker, "<account removed>", "<user removed>"
	rules := []maskRule{
		{kind: "private key", pattern: keyBlock + `[\s\S]*?` + dashes + ci("end") + keyWords, replacement: "<private key removed>"},
		{kind: "private key", pattern: keyBlock + `[\s\S]*`, replacement: "<private key removed>"},
		{kind: "private key", pattern: ci("private-lines") + `[\s\S]*`, replacement: "<private key removed>"},
		{pattern: `://[^/ \t\n@:]{1,200}:[0-9]{1,5}/`}, // host:port/ is not a sign-in part
		{kind: "secret", pattern: `(://)[^/ \t\n@]{0,100}:[^ \t\n]{0,300}@`, replacement: secret + "@"},
		{kind: "secret", pattern: `(://)[^/ \t\n@]{1,200}@`, replacement: secret + "@"},
		{kind: "secret", pattern: "(" + ci("authorization") + sep + ")" + value, replacement: secret},
		{kind: "secret", pattern: "(" + ci("bearer") + `[ \t]+)[A-Za-z0-9._~+/=-]{8,}`, replacement: secret},
		{kind: "secret", pattern: `(?:AKIA|ASIA)[A-Z0-9]{16}`, replacement: secret},
		{kind: "secret", pattern: `gh[pousr]_[A-Za-z0-9]{20,}`, replacement: secret},
		{kind: "secret", pattern: `github_pat_[A-Za-z0-9_]{20,}`, replacement: secret},
		{kind: "secret", pattern: `glpat-[A-Za-z0-9_-]{20,}`, replacement: secret},
		{kind: "secret", pattern: `sk-[A-Za-z0-9_-]{20,}`, replacement: secret},
		{kind: "secret", pattern: `xox[abeprs]-[A-Za-z0-9-]{10,}`, replacement: secret},
		{kind: "secret", pattern: `AIza[A-Za-z0-9_-]{35}`, replacement: secret},
		{kind: "secret", pattern: `eyJ[A-Za-z0-9_-]{8,500}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`, replacement: secret},
		{kind: "secret", pattern: "(--?" + name + secretWords + name + flagEnd + ")" + flagValue, replacement: secret},
		{kind: "secret", pattern: "(--?" + name + exactWords + flagEnd + ")" + flagValue, replacement: secret},
		{kind: "secret", pattern: `(-u[ \t]*)(?:` + quotedPair + `|(?:[^ \t\n:,]|,[^"' \t\n:\\]){1,64}:` + flagValue + ")", replacement: secret},
		{kind: "secret", pattern: "(-u" + itemEnd + ")" + listPair, replacement: secret},
		{kind: "secret", pattern: "(" + secretWords + name + sep + ")" + value, replacement: secret},
		{kind: "secret", pattern: "(" + exactWords + sep + ")" + value, replacement: secret},
		// DATABASE_KEY=value, pw=value: up to the end of the word. A bare PRIMARY_KEY or CACHE_KEY names no secret.
		{pattern: `(?:^|[^A-Za-z0-9_])(?:PRIMARY|FOREIGN|SORT|PARTITION|CACHE)_KEY`},
		{kind: "secret", pattern: "([A-Z0-9]_KEY" + sep + "|" + ci("pw") + "=)(?:" + gone + "|" + quoted + "|" + escapedValue + `|[^ \t\n"';|&)\\=][^ \t\n"';|&)\\]*)`, replacement: secret},
		// A list with one argument on a line: - --password, - value.
		{kind: "secret", pattern: `(-[ \t]+["']?--?` + name + "(?:" + secretWords + name + "|" + exactWords + `)["']?[ \t]*\n[ \t]*-[ \t]+)[^- \t\n][^\n]*`, replacement: secret},
		// A header as a pair, 'X-Acme-Key', 'value', or as {"name": "Authorization", "value": "..."}.
		// When the next item is a key, "token", "refresh_token": "...", the value is that key's.
		{kind: "secret", pattern: "(" + pairName + itemEnd + keyItem + ")(?:" + pairValue + `|[{\[][^\n]*|[^ \t\n,;})\]]+)`, replacement: secret},
		{kind: "secret", pattern: "(" + pairName + itemEnd + ")" + pairValue, replacement: secret},
		// A header whose name ends in -Key, whatever the vendor: X-Acme-Key: value.
		// Its line may go on after \, and a private key that starts on it is masked whole.
		{kind: "secret", pattern: "(-" + ci("key") + `\\{0,8}["']?\]?[ \t]*:[ \t]*)` +
			`(?:[^\n]{0,300}?(?:\\\n[^\n]{0,300}?)?` + keyBlock + `(?:[\s\S]*?` + dashes + ci("end") + keyWords + `|[\s\S]*)|` +
			strings.Replace(value, `|[^\n]+|`, `|(?:\\\n|[^\n])+|`, 1) + ")", replacement: secret},
		{kind: "account", pattern: "(--?" + name + accountWords + flagEnd + ")" + flagValue, replacement: account},
		{kind: "account", pattern: "(" + accountWords + sep + ")" + value, replacement: account},
		{kind: "account", pattern: `(arn:aws[a-z-]{0,20}:[a-z0-9-]{0,40}:[a-z0-9-]{0,40}:)[0-9]{12}(?::[^ \t\n"',]*)?`, replacement: account},
		{pattern: `[0-9]{13,}`},                                  // a longer number is not an account id
		{kind: "account", pattern: twelve, replacement: account}, // but not the last group of a UUID: a request id is not an account id
		{kind: "user", pattern: homes + homeName + " " + homeName + "/", replacement: user + "/"}, // a two-word name
		{kind: "user", pattern: homes + homeName, replacement: user},
		{kind: "user", pattern: winHomes + winName + " " + winName + `\\`, replacement: user + `\`},
		{kind: "user", pattern: winHomes + winName, replacement: user},
		{kind: "email", pattern: "[^ \\t\\n@<>()\\[\\]\"',;:=/`]{1,64}@(?:[A-Za-z0-9-]+\\.)+[A-Za-z]{2,}", replacement: "<email removed>"},
	}
	parts := make([]string, len(rules))
	index := 1
	for i := range rules {
		groups := regexp.MustCompile(rules[i].pattern).NumSubexp()
		parts[i] = "(" + rules[i].pattern + ")"
		rules[i].outer = index
		if groups > 0 {
			rules[i].keep = index + 1
		}
		index += 1 + groups
	}
	return regexp.MustCompile(strings.Join(parts, "|")), rules
}()

// notItsValueRe finds a word that is no flag and stands in front of one:
// add-generic-password -w value, "__token__", "-p", "value", and a line that a
// diff takes away, -sshpass -p value. Its name says secret, but the flag is not
// its value: a stop is put behind the name while the rules run, and taken out
// again.
var notItsValueRe = regexp.MustCompile(`((?:(?:^|[^A-Za-z0-9_\\-]|\\[nrt])(?:[A-Za-z0-9_]{1,40}(?:-[A-Za-z0-9_]{1,40}){0,5}-passwords?|ldappasswd)|(?:^|\n|\\n)-sshpass)|["'][A-Za-z0-9_][A-Za-z0-9_-]{0,60})((?:[ \t]+|` + itemEnd + `)\\{0,8}["']?(?:-[A-Za-z]|--?[a-z][a-z-]{2,40})(?:[ \t=]|\\{0,8}["']))`)

const nameStop = "\ue000"

var (
	anyHiddenRe = regexp.MustCompile("[\ue001-\ue003]")
	ourSignRe   = regexp.MustCompile("[\ue001-\ue005]")
)

const keyGone = "<private key removed>"

// keyValue is in front of a row that was hidden: where it stands again it goes
// after all rules.
const keyValue = "\ue005"

// A private key that a tool prints as plain text (openssl pkey -text, certtool
// -k): a label, then rows of hex pairs. This runs last, so that it can only hide
// more: a row can hold a marker already. Else it has 8 pairs or more: a MAC
// address and a time are shorter.
var printedInLineRe, printedStartRe, printedRowRe = func() (_, _, _ *regexp.Regexp) {
	row := `(?:(?:[0-9A-Fa-f]{2}:[ \t]*)+` + secretMarker + `|[0-9A-Fa-f]{2}(?::[ \t]*[0-9A-Fa-f]{2}){7,}(?::[0-9A-Fa-f]?)?|` + secretMarker + `(?::[0-9A-Fa-f]{2})+:?)`
	label := "(?:" + ci("priv") + "(?:" + ci("ate") + ")?(?:[ _-]?(?:" + cis("key", "exponent") + "))?|(?:" + ci("prime") + "|" + ci("exp") + "(?:" + ci("onent") + ")?)[ _]?[0-9]{1,3}|" +
		ci("coefficient") + "[0-9]{0,3}|" + ci("dk") + `)(?: \([0-9]{1,5} bits?\))?["' \t]*:`
	before := `(^|\n|[^A-Za-z0-9_]|\\t|:[0-9A-Fa-f]{2})`
	here := label + `[^0-9A-Za-z\n]{0,40}` + row + `(?:[ \t]+` + row + ")*"
	return regexp.MustCompile(before + here + `(?:[^0-9A-Za-z\n]{0,40}` + here + ")*"),
		regexp.MustCompile(before + "(?:" + label + "(?:(?:" + secretMarker + `)?[^0-9A-Za-z]*|["'][ ,}].*)|` + keyGone + "[^0-9A-Za-z]*)$"), regexp.MustCompile(row)
}()

var (
	printedLastRowRe = regexp.MustCompile(`^(?:.*[^0-9A-Za-z:=])?([0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2})*(?::[0-9A-Fa-f]?)?)(?:[^0-9A-Za-z]*|["'].*)$`)
	otherLabelRe     = regexp.MustCompile(`:[^0-9A-Za-z]{0,20}$`)
	digitRe          = regexp.MustCompile(`[0-9]`)
	seedRe           = regexp.MustCompile(`^(?:.*[^A-Za-z0-9_])?seed:[^0-9A-Za-z]*$`)
	lineEndRe        = regexp.MustCompile(`\n|(?:\\{1,8}r)?\\{1,8}n`) // also written out, as in a JSON text
	signsRe          = regexp.MustCompile(`^[^0-9A-Za-z]*$`)
)

// hidePrintedKeys puts one marker for the rows of hex below a private label, up
// to another label or the fourth line that is none. A row that follows another
// right away goes into its marker, with the private labels between them.
func (k *masker) hidePrintedKeys(whole string) string {
	text := printedInLineRe.ReplaceAllString(whole, "${1}"+keyGone)
	var out []string
	first, kept, left, more, indent := -1, "", 0, false, "" // first: where in out the marker belongs; more: the last row ends with a colon
	ends := append(lineEndRe.FindAllStringIndex(text, -1), []int{len(text), len(text)})
	at := 0
	for _, end := range ends {
		line, lineEnd := text[at:end[0]], text[end[0]:end[1]]
		at = end[1]
		if label := printedStartRe.FindStringSubmatchIndex(line); label != nil {
			if first < 0 {
				first, kept = len(out), line[:label[3]]
			}
			left, more, indent = 4, false, ""
		} else if strings.Contains(line, "ingerprint") { // it is public
			first, left = -1, 0
		} else if left > 0 {
			rows := printedRowRe.FindAllStringIndex(line, -1)
			if len(rows) == 0 {
				if last := printedLastRowRe.FindStringSubmatchIndex(line); last != nil && (more || indent != "") && digitRe.ReplaceAllString(line[:last[2]], "0") == digitRe.ReplaceAllString(indent, "0") { // below the others
					rows = [][]int{last[2:4]}
				}
			}
			if len(rows) > 0 {
				if first < 0 {
					first, kept = len(out), line[:rows[0][0]]
				}
				stop := rows[len(rows)-1][1]
				left, indent, more = 4, line[:rows[0][0]], (line[stop-1] == ':' || line[stop-1] == '>') && signsRe.MatchString(line[stop:])
				out = append(out[:first], kept+keyGone+line[stop:], lineEnd)
				continue
			}
			if !signsRe.MatchString(line) && !seedRe.MatchString(line) {
				first = -1
				if otherLabelRe.MatchString(line) {
					left = 0
				} else if !strings.Contains(line, secretMarker) { // a row can be hidden whole
					left--
				}
			}
		}
		out = append(out, line, lineEnd)
	}
	text = strings.Join(out, "")
	for _, row := range hexRowRe.FindAllString(whole, -1) {
		if strings.Count(whole, row) > strings.Count(text, row) {
			k.found = append(k.found, keyValue+row)
		}
	}
	return text
}

var (
	halfRowRe  = regexp.MustCompile(`(^|[^0-9A-Za-z])((?:[0-9A-Fa-f]{2}[^0-9A-Za-z\n</@"'%-]{1,6}){2,15}` + secretMarker + "|" + secretMarker + `(?:[^0-9A-Za-z\n</@"'%-]{1,6}[0-9A-Fa-f]{2}){2,15})([^0-9A-Za-z]|$)`)
	mixedHexRe = regexp.MustCompile(`[A-Fa-f][0-9]|[0-9][A-Fa-f]`)
)

// hideBytes takes out the bytes that stand beside something hidden: they spell
// it once more. A dump goes whole, as a value can go on in the row below.
func hideBytes(text string) string {
	if !markerRe.MatchString(text) {
		return text
	}
	var parts, ends []string
	at := 0
	for _, end := range append(lineEndRe.FindAllStringIndex(text, -1), []int{len(text), len(text)}) {
		parts, ends, at = append(parts, text[at:end[0]]), append(ends, text[end[0]:end[1]]), end[1]
	}
	dump, last, hidden := []*dumpRow{}, -9, false
	hideDump := func() {
		for _, row := range dump {
			if hidden {
				parts[row.line] = parts[row.line][:row.end] + " " + secretMarker
			}
		}
	}
	for i, line := range parts {
		marked := markerRe.MatchString(line)
		row := dumpRowOf(line)
		goesOn := row != nil && len(dump) > 0 && i-last <= 2 && nextRow(dump[len(dump)-1].place, row.place, strings.TrimSpace(parts[i-1]) == "*") // one line can stand between two rows
		if row != nil && !goesOn {
			hideDump()
			dump, hidden = nil, false
		}
		if row != nil && (goesOn || row.sure) {
			row.line = i
			dump = append(dump, row)
			last, hidden = i, hidden || marked
		} else if marked {
			for _, run := range slices.Backward(byteRuns(line)) {
				line = line[:run[0]] + secretMarker + line[run[1]:]
			}
			parts[i] = halfRowRe.ReplaceAllStringFunc(line, func(row string) string {
				m := halfRowRe.FindStringSubmatch(row)
				if !mixedHexRe.MatchString(strings.ReplaceAll(m[2], secretMarker, "")) {
					return row
				}
				return m[1] + secretMarker + m[3]
			})
		}
	}
	hideDump()
	var out strings.Builder
	for i, part := range parts {
		out.WriteString(part + ends[i])
	}
	return out.String()
}

// Mask replaces what the patterns find with markers and counts the hits per
// kind in counts (nil = not counted).
func Mask(text string, counts map[string]int) string {
	return (&masker{counts: counts}).mask(text, false)
}

// masker masks the texts of one issue.
type masker struct {
	counts map[string]int
	found  []string // the values taken for a secret, as they stand in the text
	known  []string // values that are secret wherever they stand
}

// take notes the value between start and end as one that is a secret.
func (k *masker) take(text string, start, end int) {
	k.found = append(k.found, wholeValues(text, start, end)...)
	k.found = append(k.found, plainWords(text[start:end], false)...)
	k.found = append(k.found, keyRows(text[start:end])...)
	k.takeMade(text[start:end])
}

// takeMade notes the words in a value that look made: Login: admin / V, --user app:V.
func (k *masker) takeMade(value string) {
	for _, word := range madeIn(value) {
		if standsAlone(word, false) {
			k.found = append(k.found, word)
		}
	}
}

// mask: named says that the text is what a command that names a secret
// printed.
func (k *masker) mask(text string, named bool) string {
	text = shorten(text)
	before := strings.Count(text, secretMarker)
	// What is hidden first is one character while the rules run, as they take a value up to the next blank.
	text = ourSignRe.ReplaceAllString(text, "\ufffd")
	k.found = append(k.found, inAddresses(text)...)
	if len(k.known) == 0 { // as they stand, before a rule for something else takes a part of one
		for _, span := range toolPlaces(text) {
			k.take(text, span[0], span[1])
		}
	}
	for _, value := range k.known { // before any rule: a rule can hide a part of a value, and then the rest is no longer known
		text = strings.ReplaceAll(text, value, hiddenBare)
	}
	spans, runs := phrases(text)
	k.found = append(k.found, runs...)
	text = (&masker{}).hide(text, spans, "") // a piece of a phrase is no value of its own
	text = joinGroups(text)
	text = k.hide(text, structures(text), "")
	if !strings.Contains(text, nameStop) {
		text = strings.ReplaceAll(k.maskFirst(notItsValueRe.ReplaceAllString(text, "${1}"+nameStop+"${2}")), nameStop, "")
	} else {
		text = k.maskFirst(text)
	}
	text = anyHiddenRe.ReplaceAllString(text, secretMarker)
	if strings.Contains(text, "<<") {
		text = k.maskHereDocuments(text)
	}
	if strings.Contains(text, "|") || strings.Contains(text, "<<<") { // every input rule needs one of them
		text = k.maskLater(laterRes[0], text)
	}
	text = k.maskLater(laterRes[1], k.maskTools(text))
	text = k.hide(text, nearby(text, named), secretMarker)
	text = strings.ReplaceAll(text, grouped, " ")
	k.found = append(k.found, leftBehind(text)...)
	keys := strings.Count(text, keyGone)
	text = k.hidePrintedKeys(text)
	for _, value := range k.known {
		if row, ok := strings.CutPrefix(value, keyValue); ok {
			text = strings.ReplaceAll(text, row, secretMarker)
		}
	}
	text = hideBytes(text)
	if n := strings.Count(text, keyGone) - keys; k.counts != nil && n > 0 {
		k.counts["private key"] += n
	}
	if n := strings.Count(text, secretMarker) - before; k.counts != nil && n > 0 {
		k.counts["secret"] += n
	}
	return text
}

const hereLines = 100 // how far the end word of a here-document is looked for

// maskHereDocuments masks the lines between <<WORD and the line that is WORD,
// for a command that reads a password from its input. With no such line
// within hereLines lines the text stays as it is.
func (k *masker) maskHereDocuments(text string) string {
	var b strings.Builder
	pos := 0
	for _, m := range hereRe.FindAllStringSubmatchIndex(text, -1) {
		if m[0] < pos {
			continue
		}
		g := 2
		if m[2] < 0 {
			g = 6 // the second form: the command stands after the word
		}
		word, lineEnd := text[m[g]:m[g+1]], text[m[g+2]:m[g+3]] // the line end is real or written out (in a JSON text)
		at, end := m[1], -1
		for i := 0; i < hereLines; i++ {
			stop := strings.Index(text[at:], lineEnd)
			line := text[at:]
			if stop >= 0 {
				line = text[at : at+stop]
			}
			line = strings.Trim(line, " \t")
			line = strings.TrimRight(line[len(indentRe.FindString(line)):], " \t") // the tab of <<- may be written out
			if line == word || (strings.HasPrefix(line, word) && strings.ContainsRune("\"'\\", rune(line[len(word)]))) {
				end = at
				break
			}
			if stop < 0 {
				break
			}
			at += stop + len(lineEnd)
		}
		if end <= m[1] {
			continue
		}
		body := text[m[1] : end-len(lineEnd)]
		if body == "" || maskedAlreadyRe.MatchString(body) {
			continue
		}
		k.take(text, m[1], end-len(lineEnd))
		b.WriteString(text[pos:m[1]] + secretMarker)
		pos = end - len(lineEnd)
	}
	b.WriteString(text[pos:])
	return b.String()
}

func (k *masker) maskLater(re *regexp.Regexp, text string) string {
	matches := re.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		b.WriteString(text[last:m[0]])
		g := 1 // the matched rule's first group: what is kept, then the value, then what is kept after it
		for 2*g < len(m) && m[2*g] < 0 {
			g++
		}
		if 2*g >= len(m) || maskedAlreadyRe.MatchString(text[m[2*g+2]:m[2*g+3]]) {
			b.WriteString(text[m[0]:m[1]]) // a rule that keeps its match, or an earlier pass has masked it
		} else {
			k.take(text, m[2*g+2], m[2*g+3])
			b.WriteString(text[m[2*g]:m[2*g+1]] + secretMarker + text[m[2*g+3]:m[1]])
		}
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

func (k *masker) maskFirst(text string) string {
	matches := maskRe.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		b.WriteString(text[last:m[0]])
		for _, r := range maskRules {
			if m[2*r.outer] < 0 {
				continue
			}
			if r.kind == "" || (r.pattern == twelve && m[0] >= 24 && uuidHeadRe.MatchString(text[m[0]-24:m[0]])) {
				b.WriteString(text[m[0]:m[1]])
				break
			}
			kept := m[0]
			if r.keep > 0 {
				kept = m[2*r.keep+1]
				b.WriteString(text[m[2*r.keep]:kept])
			}
			if r.kind == "secret" {
				k.take(text, kept, m[1])
			} else if k.counts != nil {
				k.counts[r.kind]++
			}
			if r.kind == "account" {
				k.takeMade(text[kept:m[1]])
				k.found = append(k.found, plainWords(text[kept:m[1]], true)...) // Login: bob / V
			}
			b.WriteString(r.replacement)
			break
		}
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

func badChar(r rune) bool {
	return (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 ||
		r == utf8.RuneError || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

var colorRe = regexp.MustCompile("\x1b\\[[0-9;?]{0,40}[A-Za-z]")

// clean gives line ends as \n, drops terminal color codes, and gives control
// and bidirectional-override characters as one U+FFFD per run.
func clean(text string) string {
	text = colorRe.ReplaceAllString(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u00a0", " ").Replace(text), "")
	var b strings.Builder
	lastBad := false
	for _, r := range text {
		bad := badChar(r)
		if !bad {
			b.WriteRune(r)
		} else if !lastBad {
			b.WriteRune(utf8.RuneError)
		}
		lastBad = bad
	}
	return b.String()
}

var markerRe = regexp.MustCompile(markers)

// keep is where to cut text near limit (in characters): never inside a
// marker, which names what was masked.
func keep(text string, limit int) int {
	for _, m := range markerRe.FindAllStringIndex(text, -1) {
		start, end := utf8.RuneCountInString(text[:m[0]]), utf8.RuneCountInString(text[:m[1]])
		if start < limit && limit < end {
			return end
		}
	}
	return limit
}

var cutAlreadyRe = regexp.MustCompile(`\.\.\. \[([0-9]{1,15}) more chars\]\z`)

// shorten makes a text from the run ready for the mask. Its end may have been
// cut already ("... [N more chars]", when the run was recorded), in the middle
// of a secret that no longer looks like one: the piece in front of the cut
// goes. The middle of a very long text goes too, as little of it is shown and
// the mask reads all it is given.
func shorten(text string) string {
	if m := cutAlreadyRe.FindStringSubmatchIndex(text); m != nil {
		at := strings.LastIndexAny(text[:m[0]], " \t\n\"'`") + 1
		more, _ := strconv.Atoi(text[m[2]:m[3]])
		text = fmt.Sprintf("%s... [%d more chars]", text[:at], more+utf8.RuneCountInString(text[at:m[0]]))
	}
	n := utf8.RuneCountInString(text)
	if n <= 2*maxPart {
		return text
	}
	runes := []rune(text)
	head, tail := string(runes[:maxPart]), string(runes[n-maxPart:])
	if at := strings.LastIndexAny(head, " \t\n"); at >= 0 {
		head = head[:at+1]
	} else {
		head = string(runes[:maxPart-300])
	}
	// Whole lines only, and not the first of them: its name may be on the other side.
	if parts := strings.SplitN(tail, "\n", 3); len(parts) == 3 {
		tail = parts[2]
	} else {
		tail = ""
	}
	return fmt.Sprintf("%s\n[... %d characters cut by ajx ...]\n%s", head, n-utf8.RuneCountInString(head)-utf8.RuneCountInString(tail), tail)
}

func cutLine(line string) string {
	n := utf8.RuneCountInString(line)
	if n <= maxLine {
		return line
	}
	k := keep(line, maxLine)
	return fmt.Sprintf("%s [... %d more characters cut by ajx]", string([]rune(line)[:k]), n-k)
}

// cut keeps at most maxLines lines of at most maxLine characters; what was
// dropped is said in place.
func cut(text string) string {
	lines := strings.Split(strings.Trim(text, "\n"), "\n")
	if len(lines) > maxLines {
		kept := append([]string{}, lines[:headLines]...)
		kept = append(kept, fmt.Sprintf("[... %d lines cut by ajx ...]", len(lines)-headLines-tailLines))
		lines = append(kept, lines[len(lines)-tailLines:]...)
	}
	for i, line := range lines {
		lines[i] = cutLine(line)
	}
	return strings.Join(lines, "\n")
}

// wrap wraps prose to wrapWidth characters at spaces; line breaks are kept.
func wrap(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		current := ""
		for _, word := range blanksRe.Split(line, -1) {
			if word == "" {
				continue
			}
			switch {
			case current != "" && utf8.RuneCountInString(current)+1+utf8.RuneCountInString(word) > wrapWidth:
				out = append(out, current)
				current = word
			case current != "":
				current += " " + word
			default:
				current = word
			}
		}
		out = append(out, current)
	}
	return strings.Join(out, "\n")
}

func longestBackticks(text string) int {
	longest := 0
	for _, run := range backticksRe.FindAllString(text, -1) {
		if len(run) > longest {
			longest = len(run)
		}
	}
	return longest
}

// fence is a code block the text cannot close: its fence is longer than any
// backtick run inside.
func fence(text string) string {
	n := longestBackticks(text) + 1
	if n < 3 {
		n = 3
	}
	ticks := strings.Repeat("`", n)
	return ticks + "text\n" + text + "\n" + ticks + "\n"
}

// span is a one-line code span: the text cannot end it, mention a name or
// become a link.
func span(text string) string {
	text = strings.Trim(spacesRe.ReplaceAllString(text, " "), " ")
	if utf8.RuneCountInString(text) > maxSpan {
		text = string([]rune(text)[:keep(text, maxSpan)]) + "..."
	}
	if text == "" {
		return "(not recorded)"
	}
	ticks := strings.Repeat("`", longestBackticks(text)+1)
	pad := ""
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
		pad = " "
	}
	return ticks + pad + text + pad + ticks
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func blank(v any) bool { return strings.Trim(str(v), " \t\n\r") == "" }

// readObject is the JSON object in a file, or nil when it is missing,
// unreadable or something else.
func readObject(path string) M {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	v, err := util.DecodeJSON(data)
	if err != nil {
		return nil
	}
	return util.Map(v)
}

// readEvents maps eid (cleaned, as the refs are) to the first event with
// that eid; lines that are not JSON objects are skipped.
func readEvents(path string) map[string]M {
	events := map[string]M{}
	data, err := os.ReadFile(path)
	if err != nil {
		return events
	}
	for _, line := range strings.Split(string(data), "\n") {
		v, err := util.DecodeJSON([]byte(line))
		if err != nil {
			continue
		}
		row := util.Map(v)
		eid, ok := row["eid"].(string)
		eid = clean(eid)
		if _, seen := events[eid]; row != nil && ok && !seen {
			events[eid] = row
		}
	}
	return events
}

func command(event M) string {
	if raw := util.Map(event["input_raw"]); raw != nil && str(raw["command"]) != "" {
		return str(raw["command"])
	}
	return str(event["input"])
}

// writer collects the text; every run string passes through quoted on its way in.
type writer struct {
	rules        []Rule
	replacements M
	masker
	parts []string
}

func newWriter(rules []Rule, known []string) *writer {
	return &writer{rules: rules, replacements: M{}, masker: masker{counts: map[string]int{}, known: known}}
}

var (
	inJSON = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	asHTML = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")
	// An address writes the first as a number, but for the second.
	plainByteRe = regexp.MustCompile(`[\x00-\x7f]`)
	plainSignRe = regexp.MustCompile(`[A-Za-z0-9_.~-]`)
)

// written: the ways one value is written: as it is, in JSON, in a string of the
// shell or in one inside it, in YAML and SQL, in an address, in HTML, in base64.
func written(value string) []string {
	inner := func(text string) string { return strings.ReplaceAll(text, "'", `'"'"'`) }
	jsonText := inJSON.Replace(value)
	shellText := strings.NewReplacer("$", `\$`, "`", "\\`").Replace(jsonText)
	return []string{value, jsonText, shellText, inner(value), inner(shellText), inner(inner(value)), strings.ReplaceAll(value, "'", `'\''`), strings.ReplaceAll(value, "'", "''"),
		strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(jsonText),
		plainByteRe.ReplaceAllStringFunc(value, func(c string) string {
			if plainSignRe.MatchString(c) {
				return c
			}
			return fmt.Sprintf("%%%02X", c[0])
		}),
		asHTML.Replace(value), base64.StdEncoding.EncodeToString([]byte(value)), base64.RawStdEncoding.EncodeToString([]byte(value))}
}

// knownValues are the values that were hidden, to hide them where no name
// stands beside them: each way they are written, and what they are when they are
// base64.
func knownValues(found []string) []string {
	known := map[string]bool{}
	for _, value := range found {
		if strings.HasPrefix(value, plainMark) {
			continue
		}
		if strings.HasPrefix(value, keyValue) {
			known[value] = true
			continue
		}
		texts := append(written(strings.ReplaceAll(value, grouped, " ")), written(strings.ReplaceAll(value, grouped, ""))...)
		plain, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
		if err == nil && !bytes.ContainsFunc(plain, func(r rune) bool { return r >= utf8.RuneSelf }) {
			texts = append(texts, wholeValues(string(plain), 0, len(plain))...)
		}
		for _, text := range texts {
			known[text] = true
		}
	}
	return slices.SortedFunc(maps.Keys(known), func(a, b string) int {
		return cmp.Or(utf8.RuneCountInString(b)-utf8.RuneCountInString(a), strings.Compare(a, b))
	})
}

func (w *writer) quoted(text string) string { return w.quotedOutput(text, false) }

func (w *writer) quotedOutput(text string, named bool) string {
	return w.mask(RewritePaths(clean(text), w.rules, w.replacements), named)
}

func (w *writer) add(text string) { w.parts = append(w.parts, text) }

func (w *writer) span(text string) string { return span(w.quoted(text)) }

func (w *writer) block(text string, prose bool) {
	text = w.quoted(text)
	if prose {
		text = wrap(text)
	}
	w.add(fence(cut(text)))
}

func (w *writer) section(title string, value any) {
	if !blank(value) {
		w.add("## " + title + "\n")
		w.block(str(value), true)
	}
}

func (w *writer) event(eid string, event M, found bool) {
	label := "Event " + w.span(eid)
	switch {
	case !found:
		w.add(label + ": not found in the run's events.\n")
	case str(event["kind"]) == "tool":
		failed := ""
		if event["is_error"] == true {
			failed = ", failed"
		}
		w.add(label + ", tool " + w.span(str(event["name"])) + failed + ":\n")
		if cmd := command(event); !blank(cmd) {
			w.block(cmd, false)
		} else {
			w.add("Command: not recorded.\n")
		}
		if !blank(event["output"]) {
			w.add("Output:\n")
			w.add(fence(cut(w.quotedOutput(str(event["output"]), namesSecret(clean(command(event)))))))
		} else {
			w.add("Output: none recorded.\n")
		}
	case !blank(event["text"]):
		w.add(label + ", the agent's note:\n")
		w.block(str(event["text"]), true)
	default:
		w.add(label + ": no command or text recorded.\n")
	}
}

// readAsks returns the run's asks with a well-formed id, in file order.
func readAsks(runDir string) ([]string, map[string]M, error) {
	path := filepath.Join(runDir, "asks.json")
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return nil, nil, &Error{fmt.Sprintf("%s: cannot export an ask without asks.json in %s "+
			"(%s)", pyfmt.Name(runDir), pyfmt.CleanPath(runDir),
			repair(runDir, "extract the asks first, with one or two reporter model calls", "extract,measure,render"))}
	}
	data := readObject(path)
	if data == nil {
		return nil, nil, &Error{fmt.Sprintf("%s: asks.json is unreadable in %s", pyfmt.Name(runDir), pyfmt.CleanPath(runDir))}
	}
	var ids []string
	asks := map[string]M{}
	list, _ := data["asks"].([]any)
	for _, item := range list {
		ask := util.Map(item)
		id, ok := ask["id"].(string)
		if _, seen := asks[id]; ask == nil || !ok || seen || !askIDRe.MatchString(id) {
			continue
		}
		ids = append(ids, id)
		asks[id] = ask
	}
	return ids, asks, nil
}

// AskIssue returns the text for one ask and its summary: ask_id,
// replacements, replacement_order, masked, masked_order, could_be_secret, warnings. An *Error
// reports a missing run directory, a missing or unreadable asks.json, a run
// with no asks, or an id the run does not have (the message names the ids it
// has).
func AskIssue(runDir, askID string, o ExportOpts) (string, M, error) {
	if st, err := os.Stat(runDir); err != nil || !st.IsDir() {
		return "", nil, &Error{fmt.Sprintf("run directory not found: %s", pyfmt.CleanPath(runDir))}
	}
	name := pyfmt.Name(runDir)
	ids, asks, err := readAsks(runDir)
	if err != nil {
		return "", nil, err
	}
	if len(ids) == 0 {
		return "", nil, &Error{name + ": no asks recorded in asks.json; there is nothing to export"}
	}
	if !anyCaseAskIDRe.MatchString(askID) {
		return "", nil, &Error{"an ask id looks like ASK-001"}
	}
	askID = strings.ToUpper(askID)
	ask, ok := asks[askID]
	if !ok {
		return "", nil, &Error{fmt.Sprintf("ask %s not found in %s; asks: %s", askID, name, strings.Join(ids, ", "))}
	}
	rules, warnings, err := loadRules(runDir, o.Home)
	if err != nil {
		return "", nil, err
	}
	run := util.MapOr(readObject(filepath.Join(runDir, "run.json")))
	if verify := util.ReadMap(filepath.Join(runDir, "verify.json")); util.Truthy(verify["outcome"]) { // the checks can have run again since
		run["task_outcome_verified"], run["checks_with_auth_errors"] = verify["outcome"], verify["checks_with_auth_errors"]
		run["checks_without_program"], run["check_notes"] = verify["checks_without_program"], verify["check_notes"]
	}
	state := util.MapOr(readObject(filepath.Join(runDir, "state.json")))
	events := readEvents(filepath.Join(runDir, "events.jsonl"))

	// Twice: a value that the first pass takes for a secret beside its name is hidden everywhere in the second.
	w := newWriter(rules, nil)
	w.ask(askID, ask, name, run, state, events)
	hidden := w.found
	w = newWriter(rules, knownValues(hidden))
	w.ask(askID, ask, name, run, state, events)
	masked, maskedOrder := M{}, []any{}
	for _, kind := range MaskKinds {
		if n := w.counts[kind]; n > 0 {
			masked[kind] = int64(n)
			maskedOrder = append(maskedOrder, kind)
		}
	}
	order := []any{}
	for _, k := range keyOrder(rules) {
		order = append(order, k)
	}
	text := strings.Join(w.parts, "\n")
	return text, M{"ask_id": askID, "replacements": w.replacements, "replacement_order": order,
		"masked": masked, "masked_order": maskedOrder, "could_be_secret": append(leftItems(text, hidden), rowsLeft(text)...), "warnings": warnings}, nil
}

func (w *writer) ask(askID string, ask M, name string, run, state M, events map[string]M) {
	w.add(readFirst)
	w.add("# " + w.span(str(ask["title"])) + "\n")
	product := util.MapOr(run["product"])
	of := ""
	if !blank(product["name"]) {
		of = " of " + w.span(str(product["name"]))
		if !blank(product["version"]) {
			of += " version " + w.span(str(product["version"]))
		}
	}
	w.add("Ask `" + askID + "` from an AJX trial" + of + ", run " + w.span(name) + ". An agent used the product and " +
		"this is what it asked for. Text in code blocks is quoted from the trial run; a marker such as " +
		"`<secret removed>` stands for a value AJX masked.\n")
	stop := str(run["task_stop_reason"])
	if stop == "" {
		stop = str(util.MapOr(state["execute"])["stop_reason"])
	}
	// "exit" is a worker that ended by itself with exit code 0; "completed" is what older demo reports hold.
	if stop == "unknown" { // the program that ran the worker elsewhere could not say
		w.add("Note: it is not known how the agent's run ended, so the evidence may be partial.\n")
	} else if stop != "" && stop != "exit" && stop != "completed" {
		w.add("Note: the agent's run did not complete (stop reason " + w.span(stop) + "), so the evidence may be partial.\n")
	}
	verified := str(envcheck.TaskOutcome(run["task_outcome_verified"], state))
	if doubt := envcheck.VerdictDoubt(nil, len(util.List(run["checks_with_auth_errors"])), run, state); verified != "" && doubt != "" {
		w.add("Note: the task's verified outcome was " + w.span(verified) + " (" + doubt + ").\n")
	} else if verified != "" && verified != "succeeded" {
		w.add("Note: the task's verified outcome was " + w.span(verified) + ".\n")
	}

	w.section("Requested behavior", ask["requested_behavior"])
	w.section("What the agent saw", ask["how_observed"])
	w.section("Consequence", ask["consequence"])
	w.section("Workaround the agent used", ask["workaround"])

	var failing, others []string
	seen := map[string]bool{}
	list, _ := ask["event_refs"].([]any)
	for _, item := range list {
		ref, ok := item.(string)
		if ref = clean(ref); !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		if ev, found := events[ref]; found && str(ev["kind"]) == "tool" && ev["is_error"] == true {
			failing = append(failing, ref)
		} else {
			others = append(others, ref)
		}
	}
	all := append(append([]string{}, failing...), others...)
	w.add("## Failing command\n")
	if len(failing) == 0 {
		w.add("No failing command was recorded for this ask.\n")
	}
	for i, ref := range all {
		if i >= maxEvents {
			break
		}
		if i == len(failing) {
			w.add("## Other evidence from the run\n")
		}
		ev, found := events[ref]
		w.event(ref, ev, found)
	}
	if len(all) > maxEvents {
		hidden := all[maxEvents:]
		var listed []string
		for i, ref := range hidden {
			if i >= maxListed {
				break
			}
			listed = append(listed, w.span(ref))
		}
		more := ""
		if len(hidden) > maxListed {
			more = fmt.Sprintf(" and %d more", len(hidden)-maxListed)
		}
		w.add("Not shown here: " + strings.Join(listed, ", ") + more + ". They are in the run's events.jsonl.\n")
	}

	w.section("Re-check", ask["verification"])
	w.add("## Follow-up trial\n")
	w.add("After the change, run the same trial again into a new output folder (the old folder only resumes " +
		"its saved attempt), then look for this ask in the new run's asks. The command starts a new run of the " +
		"agent, which can cost money:\n")
	w.add(fence(followUp))
}

// ExportAskIssue writes <dest>/<ASK-ID>-issue.md (dest created with parents),
// and <ASK-ID>-words.txt when could_be_secret is too long for the terminal, and
// returns AskIssue's summary with files and dest added. It fails as AskIssue
// does, and when a file exists and force is false.
func ExportAskIssue(runDir, dest, askID string, force bool, o ExportOpts) (M, error) {
	text, summary, err := AskIssue(runDir, askID, o)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(dest); err == nil && !st.IsDir() {
		return nil, &Error{pyfmt.CleanPath(dest) + " is not a directory"}
	}
	name := util.Str(summary["ask_id"]) + "-issue.md"
	left := util.List(summary["could_be_secret"])
	names, contents := []any{name}, []string{text}
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(dest, name))
		return err == nil
	}
	plain, _ := splitLeft(left)
	if words := leftFile(name); len(plain) > mostTold || exists(words) { // a list of an earlier export does not stay
		names, contents = append(names, words), append(contents, allLeft(left, name))
	}
	for _, name := range names {
		if exists(name.(string)) && !force {
			return nil, &Error{pyfmt.CleanPath(dest+"/"+name.(string)) + " exists; pass --force to overwrite it"}
		}
	}
	if err := makeDest(runDir, dest); err != nil {
		return nil, err
	}
	for i := len(names) - 1; i >= 0; i-- { // the text last: with it comes the word to read it
		target := filepath.Join(dest, names[i].(string))
		if st, err := os.Lstat(target); err == nil && st.Mode()&os.ModeSymlink != 0 { // never write through a link into another file
			if err := os.Remove(target); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(target, []byte(contents[i]), 0o644); err != nil {
			return nil, err
		}
		if err := os.Chmod(target, 0o644); err != nil {
			return nil, err
		}
	}
	summary["files"] = names
	summary["dest"] = pyfmt.CleanPath(dest)
	return summary, nil
}
