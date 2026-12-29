package export

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Names lead: find the value that belongs to a name such as password, token,
// secret or key, however the two are written, for the issue text (see
// issue.go). lib/ajx/issue_names.py gives the same bytes.
//
// Two readers over the text as a whole, both give spans to hide:
//
//   - structures: a value that the layout ties to a name, whatever the value
//     is: a "value" field beside a "name" field, the lines under a name, a
//     table column, an XML element, a Kubernetes Secret, an SQL statement;
//   - nearby: a word that looks like a secret (letters and digits mixed; no
//     version, file name or id) on a line that names one, or just under it, or
//     in what a command that names one printed; and a word that is random on
//     its face, wherever it stands.
//
// They hide too much rather than too little. The patterns have no lookaround
// and only explicit ASCII classes, so Go's and Python's engines give the same
// matches; what is looked at around a name is bounded, so a long text stays
// fast.
//
// Both read an ASCII copy of the text, one byte for each character, so that an
// offset counts characters as in Python. Few other characters mean something
// here; each has a byte of its own.
const (
	otherChar = '\x01'
	arrowChar = '\x02' // U+2192, behind the number of a line in a listing
	barChar   = '\x03' // U+2502, U+2551
	ruleChar  = '\x04' // the rest of U+2500 to U+257F
)

const (
	strongNames = `(?:passw|passphrase|passcode|secret|token|credential|(?:api|access|private|signing|encryption|auth|account|master|database|client|storage` +
		`|shared|service_role|unseal|secret|license)[ _.-]?key|cookie|session[_-]?id|contrase[^ \t\n:=]{1,3}|mot de passe|requirepass|masterauth|securestring)`
	// These name a secret only as a word of their own: DB_PASS, x.pwd.
	shortNames = `pass|pwd|pw|pword|pswd|pin|pat|psk|dsn|creds?|otp|hmac|jwt|salt|privkey|mnemonic|kennwort|senha|wachtwoord|rootpw|connection[_-]?string`
	notLetter  = `(?:\z|[^a-z])`
	lineIndent = `[ \t\x02]*`
	aQuoted    = `(?:"(?:[^"\\\n]|\\[^\n])*"|'(?:[^'\\\n]|\\[^\n]|'')*'|\x60[^\x60\n]*\x60|\\{1,8}"[^"\\\n]*\\{1,8}")`
	aValue     = `(?:` + aQuoted + `|[^ \t\n"'\x60,;(){}<>|\x03\[\]\\][^ \t\n"'\x60,;(){}<>|\x03\[\]]*)`
	fieldSep   = `\\{0,8}["']?[ \t]*(?:=>|:=|[:=])[ \t]*`
)

// plainMark is in front of a hidden value that is a plain word: it is not
// hidden elsewhere, but named.
const plainMark = "\ue001"

func smallWords(between string) *regexp.Regexp {
	return regexp.MustCompile("(?:^|[^a-z0-9_])([a-z]{3,8}(?:" + between + "[a-z]{3,8}){11,})")
}

func ordinary(word string) bool { return endingRe.MatchString(word) || eachDayRe.MatchString(word) }

func ownWord(words string) string { return `(?:^|[^a-z])(?:` + words + `)` + notLetter }

func whole(pattern string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + pattern + `)\z`) }

func atStart(pattern string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + pattern + `)`) }

var (
	nameRe = regexp.MustCompile(strongNames + `|` + ownWord(shortNames) + `|[a-z0-9][ _-]key` + notLetter)
	// Near these a word that looks like a secret is taken for one.
	nearRe = regexp.MustCompile(strongNames + `|` + ownWord(shortNames+`|auth|login|logging in|keys?|bearer|basic|seeds?|seeded|nonce|unseal|sid|sig|signature|identified by|b?crypt`+
		`|get[a-z]*connection|[a-z]*connect|netrc|pgpass|webhooks?|obscure|encrypt|decrypt|admin|authinfo|fernet`) + `|basicauth|superuser|sshpass|send_?keys|fill[(]|playwright-cli|agent-browser`)
	camelKeyRe = regexp.MustCompile(`[a-z0-9]Keys?` + notLetter)
	// A command that names a secret: what it prints may be one.
	showsRe = regexp.MustCompile(strongNames + `|netrc|pgpass|id_rsa|id_ed25519|kubeconfig|config view|` + ownWord(shortNames+`|env|key|auth[.]json`))

	// What a tool puts in front of a line: a diff, `grep -n`, a numbered listing. It is read as blanks.
	linePrefixRe   = regexp.MustCompile(`(^|\n)([+]|[A-Za-z0-9_./-]{1,200}:[0-9]{1,7}:|[ \t]*[0-9]{1,7}\x02|[ \t]*[0-9]{1,3}[)] )`)
	diffRe         = regexp.MustCompile(`(?:^|\n)(?:[+]|@@ )`)
	writtenRe      = regexp.MustCompile(`\\{1,8}[nrt]`) // a line end or tab that is written out, as in a JSON text
	removedRe      = regexp.MustCompile(`(^|\n)-`)
	removedAloneRe = regexp.MustCompile(`(^|\n)-([A-Za-z]{2})`)

	valueFieldRe = regexp.MustCompile(`(?:^|[^a-z0-9])((?:parameter|string|new |field|env)?[_-]?value|default|secretstring|secretbinary|plaintext|result)` +
		fieldSep + `(?:\n` + lineIndent + `)?(` + aValue + `)`)
	nameFieldRe = regexp.MustCompile(`(?:^|[^a-z0-9])(?:[a-z]{0,20}[_-]?name|parameterkey|key|variable|field)` + fieldSep)
	// Values and keys that say what a secret is, not what it holds.
	plainRe = whole(`["'\\ ]*(?:true|false|null|none|nil|undefined|string|number|boolean|object|array|integer|required|optional|[0-9]{1,3}|[{\[(|>]?[-+]?)["'\\ ,]*`)
	aboutRe = whole(`["' ]*(?:type|description|name|format|title|kind|sensitive|required|enabled|id|file|external|driver|path|[$]ref|secretname|secretkeyref|valuefrom|key` +
		`|namespace|labels|version|resolved|integrity|license|engines|dependencies|dev|funding|provider|model|timeout|ttl|expires|expires_in|region|algorithm|issuer|audience|annotations|metadata|in|example|minlength|maxlength|[a-z]{0,20}(?:name|path|file|id|url|type))["' ]*`)
	camelSignedRe = regexp.MustCompile(`[a-z0-9]Keys?[0-9]{0,2}` + fieldSep + `(` + aValue + `)`)
	otherKeyRe    = regexp.MustCompile(`(?:cache|primary|foreign|sort|partition|public|object|map)[ _-]?key`)
	inAddressRe   = regexp.MustCompile(`://[^/ \t\n?]*\z`) // https://x-access-token:V@host has a rule of its own
	innerRe       = regexp.MustCompile(`(?:^|[^a-z0-9_.-])[a-z0-9_.-]{0,40}(?:` + strongNames + `|authorization|pass|pwd|auth|sig|signature|user|username|login|account|owner)[a-z0-9_.-]{0,40}\\{0,8}["']?\]?[ \t]*[:=]`)
	key1Re        = atStart(`["' ]*key[0-9]*["' ,]`)
	blankLineRe   = regexp.MustCompile(`\n[ \t]*\n`)
	nextEntryRe   = regexp.MustCompile(`\n[ \t]*(?:-[ \t]|\n)|[}]`)

	// NAME = VALUE for the names that the rules in issue.go do not know, and NAME TYPE = "VALUE".
	signedRe = regexp.MustCompile(`(?:(` + strongNames + `[a-z0-9_.-]{0,40}|(?:^|[^a-z])(?:` + shortNames + `)[0-9]{0,2})|[a-z0-9][ _-]key[0-9]{0,2})[*]{0,2}` +
		fieldSep + `[*]{0,2}(` + aValue + `)`)
	declaredRe = regexp.MustCompile(strongNames + `[a-z0-9_]{0,40}[ \t][^\n"'=:]{1,40}=[ \t]*(` + aQuoted + `)`)
	// "Password for bob: V", "V is the password", an answer to a prompt, a value sent to a file or a hash.
	lastRe       = regexp.MustCompile(`(passw|passphrase|` + strongNames + `)[^\n]{0,100}(?:[:?]|[ \t]is|[ \t]to)[ \t]+(` + aValue + `)[.]?[ \t]*(?:\n|\z)`)
	firstRe      = regexp.MustCompile(`[ \t](?:is|as)[ \t]+(?:(?:the|your|my|our|a|an|its)[ \t]+)?(?:[a-z]+[ \t]+)?` + strongNames)
	wordBeforeRe = regexp.MustCompile(`(?:` + aQuoted + `|[^ \t\n"'\x60,;()]+)[ \t]*\z`)
	sentRe       = regexp.MustCompile(`(?:^|[^a-z0-9_])(?:echo|printf)[ \t]+(?:-[a-z]+[ \t]+)?(` + aValue + `)[ \t]*(?:>>?|[|])[ \t]*([^\n|]{1,200})`)
	hashesRe     = regexp.MustCompile(`sha[0-9]|md5|base64|openssl|mkpasswd|bcrypt|argon`)
	answeredRe   = regexp.MustCompile(`expect[^\n]{0,200}(?:assw|passphrase|token|secret)[^\n]{0,60}\n[ \t]*send[^\n"]{0,20}("[^"\n]*")|>[ \t]*auth[ \t]+(?:[^ \t\n]+[ \t]+)?([^ \t\n]+)[ \t]*(?:\n|\z)`)
	typedRe      = regexp.MustCompile(`(?:type|fill|send_?keys|setvalue|presssequentially)[(][ \t]*(` + aQuoted + `)`)

	blockRe = whole(`(` + lineIndent + `)(-[ \t]+)?[^\n:=(/]{0,80}?(?:` + strongNames + `|` + ownWord(shortNames) +
		`)[^\n:=(/]{0,40}(?::=|[:=])[ \t]*(?:([|>])[-+0-9]{0,3}|([(\[{]))?[ \t]*`)
	statementRe = atStart(`[ \t\x02]*(?:if|elif|for|while|def|class|with|switch|case|fn|func|function|else|try|return)[ \t(]`)
	entryRe     = whole(`(` + lineIndent + `(?:-[ \t]+)?)(?:(["']?[a-z0-9_.$ /-]{1,60}["']?)[ \t]*(?:=>|[:=])(?:[ \t]+|\z))?([^\n]*)`)
	flagNextRe  = regexp.MustCompile(`(?:^|[ \t\n"'])--?[a-z0-9-]{0,40}(?:` + strongNames + `|pass|pwd|pw)[a-z0-9-]{0,40}["']?[ \t]*(?:\\\n` +
		lineIndent + `([^ \t\n<][^ \t\n]*)|\n` + lineIndent + `-[ \t]+([^- \t\n][^\n]*))`)

	secretKindRe = regexp.MustCompile(`kind["']?[ \t]*:[ \t]*["']?secret` + notLetter)
	dataRe       = whole(`(` + lineIndent + `)["']?(?:string)?data["']?[ \t]*:[ \t]*[{]?[ \t]*`)
	dataInlineRe = regexp.MustCompile(`["'](?:string)?data["'][ \t]*:[ \t]*([{][^{}\n]*[}])`)
	fieldRe      = regexp.MustCompile(`:[ \t]*(` + aQuoted + `|[^ \t\n,"'{}]+)`)

	elementRe     = regexp.MustCompile(`<([^<>\n]{1,200})>([^<>]+)</`)
	nextElementRe = atStart(`</[^<>\n]{1,60}>[ \t\n]*<[^<>/\n][^<>\n]{0,60}>([^<>]+)</`)

	barsRe  = regexp.MustCompile(`[|\x03]+`)
	commaRe = regexp.MustCompile(`,`)
	wideRe  = regexp.MustCompile(`[ \t]{2,}|\t`)
	ruleRe  = whole(`[-=+| \t:\x03\x04]+`)
	ruledRe = regexp.MustCompile(`[-=\x03\x04]{2}`)

	eachDayRe = whole(`(?:with|that|this|must|will|does|when|file|files|name|names|type|types|value|values|field|fields|store|manager` +
		`|error|errors|failure|invalid|valid|wrong|incorrect|empty|again|limit|limits|usage|count|counts|refresh|auth|login|user|users|username|found|only|here|below|above` +
		`|true|false|null|none|string|bytes|text|data|list|create|update|show|help|rotate|then|before|after|policy|server|service|request|response|header|headers|cookie` +
		`|token|tokens|secret|secrets|password|passwords|passphrase|provider|input|output|prompt|hash|hashes|scope|scopes|expiry|exists|mismatch|should|because|which|your` +
		`|into|over|size|parser|stream|bucket|first|last|next|also|keys|side|where|would|could|cannot|flag|flags|option|options|argument|instead|without|good|fine|from` +
		`|pass|fail|success|done|okay|opaque|page|form|link|reset|change|strength|length|hidden|blank|there|have|were|been|than|more|same|both|every|some|config|client|code|codes)`)
	endingRe    = whole(`[a-z]+(?:ed|ing|ion|ions|able|ly|less|ment)|[a-z]{1,3}`)
	nameAloneRe = whole(`[ \t"'\x60*]*[^ \t"'\x60*$<>:=,|\x03]{1,40}(?: [^ \t"'\x60*$<>:=,|\x03]{1,20}){0,3}[ \t"'\x60*:=]*`)
	nameLastRe  = regexp.MustCompile(strongNames + `|^(?:keys?|value|hash|string|id|` + shortNames + `|[0-9]+|data)\z`)
	headingRe   = whole(`[ \t"]*[a-z][a-z0-9_ -]{0,30}[ \t"]*`)
	dateRe      = /* a date, a count, a version, a duration, the path of a file */ whole(`[0-9]{4}-[0-9]{2}-[0-9]{2}.*|[0-9]{1,3}|[0-9]+[ \t]+[-+]*|[<>=~^]{0,3}v?[0-9]+(?:[.][0-9]+)+[a-z0-9.+-]*|[0-9.]+(?:ms|s|m|h|d|w|%)|<<.*|[a-z0-9_./@-]*/[a-z0-9_.@-]*[.][a-z]{1,5}`)

	countRe      = whole(`[0-9][0-9,.]{0,9}[km%]?`)
	sentenceRe   = atStart(`[ \t]*[A-Z][a-z]*[ \t]+[a-z]+[ \t]+[a-z]+`)
	wholeValueRe = whole(`([ \t]*` + aQuoted + `)[ \t,;)}\]]*`)
	sqlRe        = regexp.MustCompile(`insert[ \t\n]+into[^;]*|update[ \t\n]+[^;\n]{0,200}[ \t]set[ \t][^;\n]{0,300}|set[ \t]+password[^;\n]{0,200}`)
	identifiedRe = regexp.MustCompile(`identified[ \t]+(?:with[ \t]+[^ \t\n]{1,60}[ \t]+)?(?:by|as)[ \t]+(?:password[ \t]+)?(` + aQuoted + `|\\{0,8}'[^'\n]*'|[^ \t\n;]+)`)
	literalRe    = regexp.MustCompile(`'(?:[^'\\\n]|\\[^'\n]|'')*'|"[^"\\\n]*"`)

	// NAME VALUE with no sign between them: requirepass V, WITH PASSWORD 'V', ENV API_TOKEN V, the password is V.
	besideRe = regexp.MustCompile(`(?:` + strongNames + `[a-z0-9_.-]{0,40}|(?:^|[^a-z0-9.-])(?:auth|pwd|pass|pw))["'\x60]?((?:[ \t]+(?:is|was|as|to|set to|changed to|=>|->|==)[ \t]*:?)?)` +
		`(?:[ \t]*[(,][ \t]*|[ \t]+)(` + aValue + `)`)
	beforeWordRe = regexp.MustCompile(`(?:unexpected|unknown|invalid|illegal|near|expected|stray|no such)[ \t"'\x60]*(?:[a-z]+[ \t]+)?\z`)
	lineOfNameRe = whole(`[ \t]*(?:env|setenv|set|export|machine|set[ \t]+-[a-z]+)[ \t].*`)

	// The value stands in a place of its own: htpasswd -b FILE USER V, vault login V.
	placeRe = regexp.MustCompile(`(?:^|[^a-z0-9_-])(?:htpasswd[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,5}?-[a-z]{0,5}(?:n[a-z]{0,5}b|b[a-z]{0,5}n)[a-z]{0,5}[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,4}[^- \t\n][^ \t\n]*[ \t]+` +
		`|(?:htpasswd|mosquitto_passwd)[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,5}?-[a-z]{0,5}b[a-z]{0,5}[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,4}[^- \t\n][^ \t\n]*[ \t]+[^ \t\n]+[ \t]+` +
		`|vault[ \t]+login[ \t]+(?:--?[a-z][^ \t\n;|&]*[ \t]+){0,6}|vault[ \t]+operator[ \t]+unseal[ \t]+|rabbitmqctl[ \t]+(?:add_user|change_password)[ \t]+[^ \t\n]+[ \t]+` +
		`|net[ \t]+user[ \t]+[^ \t\n/]+[ \t]+|mc[ \t]+alias[ \t]+set[ \t]+[^ \t\n]+[ \t]+[^ \t\n]+[ \t]+[^ \t\n]+[ \t]+)([^- \t\n/|<>;&][^ \t\n]*)`)
	// user:password@host with no scheme in front, a Go data source name, and Oracle's user/password@db.
	signInRe     = regexp.MustCompile(`(?:^|[ \t\n"'\x60=(,])([a-z0-9_.-]{1,64})([:/])([^ \t\n"'\x60@/][^ \t\n"'\x60@]{0,200})@([a-z(\[0-9/]|\z)`)
	oracleRe     = regexp.MustCompile(`sqlplus|sqlldr|sqlcl|expdp|impdp|rman|oracle|userid|conn(?:ect)?[ \t]`)
	noUser       = []string{"npm", "file", "workspace", "git", "github", "mailto", "link", "portal", "patch", "http", "https", "ssh", "to", "from", "cc"}
	pgpassRe     = whole(`[ \t]*[^ \t\n:]{1,200}:(?:[0-9]{1,5}|[*]):[^ \t\n:]{1,100}:[^ \t\n:]{1,100}:([^ \t\n]+)[ \t]*`)
	longSignInRe = regexp.MustCompile(`://[^/ \t\n@:]{0,100}:([^/ \t\n@]+)@`)
	hashRe       = regexp.MustCompile(`[$](?:apr1|argon2[a-z]{0,2}|2[abxy]|y|[156])([$][a-z0-9./$=,+*-]{8,})`) // of a password
	awsRowRe     = regexp.MustCompile(`(?:akia|asia)[a-z0-9]{12,}`)
	longWordRe   = regexp.MustCompile(`[A-Za-z0-9/+=]{12,}`)
	aLongWordRe  = whole(`[A-Za-z0-9/+=]{12,}`)
	keyEndRe     = regexp.MustCompile(`-----end [a-z0-9 ]{0,40}private key`)
	keyLineRe    = whole(`[ \t]*[a-z0-9+/=]{8,}[ \t]*`)

	gluedRe = regexp.MustCompile(`[ \t]-p([^ \t\n"'\x60<]+)`) // mysql -pV, when a query before it is hard to read
	mysqlRe = regexp.MustCompile(`(?:^|[^a-z0-9_])(?:mysql|mariadb)(?:-?(?:dump|admin|import|check|show|sh|pump|slap|binlog))?[ \t][^\n|;&]*\z`)
	// What is left of a value behind its marker: 'it'\''s', and a quoted value over two lines.
	restRe       = regexp.MustCompile(`<secret removed>(?:((?:\\{0,8}["']){1,6}[A-Za-z0-9!@#$%^&*+~?_-][^ \t\n,;)\]}"']*)|\n[ \t]*([^ \t\n"'\x60=:,]{4,200})["'](?:[ \t\n]|\z))`)
	noBlanksRe   = regexp.MustCompile(`[^ \t\n]+`)
	onlyPortsRe  = whole(`[0-9.:]*:[0-9:]*`)
	secretWordRe = regexp.MustCompile(`[^ \t\n"'\x60,;(){}<>|=\[\]\\\x02\x03]+`)
	runsRe       = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+|[0-9]+`)
	joinsRe      = regexp.MustCompile(`[-_.]+`)
	noCallRe     = whole(`[A-Za-z0-9]+(?:[(\[{<][A-Za-z0-9!@#$%^&*~?+_-]+[)\]}>])+[A-Za-z0-9!@#$%^&*~?+_-]+`) // Tiger(moon)45: right behind a call stands no word
	signWithinRe = whole(`[A-Za-z0-9_.-]*[A-Za-z0-9][!@#$%^&*~+?]+[A-Za-z0-9][A-Za-z0-9_.-]*`)                // p@ssword
	// Twelve or more small words in a row, and none that every sentence has: the words that open a wallet.
	phraseRe     = smallWords(" ")
	wordListRe   = smallWords("(?:[ \t\n,;.()\"'`|\x03\\[\\]\\\\#0-9-]|[0-9]:){1,60}")
	smallWordRe  = regexp.MustCompile("[a-z]+")
	commonWords  = strings.Fields("the and for from are was not with has its but were been had his her our than")
	phraseNameRe = regexp.MustCompile("mnemonic|(?:^|[^s])phrase|(?:seed|recovery|secret|12|24)[ _-]?words")
	signedByRe   = regexp.MustCompile(`(?:[:=][^a-z]*|\n[^a-z-]*[^a-z \t\n-][^a-z-]*)\z`) // NAME: V, or V on the next lines behind a sign or a number
	walletWords  = []int{25, 24, 21, 18, 15, 12}                                          // so many words has such a phrase
	listedRe     = smallWords("[ \t\n,.)\"'\x030-9-]{1,60}")
	splitRe      = regexp.MustCompile(`[^/:]+`)
	everydayRe   = whole(`[0-9a-f]+[.]{2,3}[0-9a-f]+|[$%][{]?[A-Za-z_].*|--?[A-Za-z].*|[Vv]?[0-9]+(?:[.][0-9]+)+.*|[0-9]{4}-[0-9]{2}.*|[0-9.,]+[A-Za-z%]{0,4}|0[xX][0-9A-Fa-f]{1,15}|[0-9A-Fa-f]{1,15}` +
		`|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}|[a-z0-9-]+-[a-z0-9]{8,10}-[a-z0-9]{5}|[A-Za-z0-9_.@-]*[.][a-z]{1,5}[0-9]?` +
		`|(?:sha|base|utf|oauth|aes|rsa|ed|ecdsa|x|md|http|ipv|python|node|win|arm|amd)[0-9]+[A-Za-z]*|[a-z]{2,}[0-9]{1,3}|[A-Z]{2,}[0-9]{1,6}|[0-9]{1,3}m[a-z-]+|[0-9a-f]{40}|[A-Za-z0-9_./-]+@[~^]?[0-9]+[.][0-9].*` +
		`|[A-Za-z]*[A-Za-z][0-9]{1,2}(?:[A-Z][a-z]{2,})+[0-9]{0,2}|[a-z]+(?:[A-Z][a-z]+)+[0-9]{1,2}|[A-Za-z_][A-Za-z0-9_]{0,24}(?:[.][A-Za-z_][A-Za-z0-9_]{0,24}){2,}`)
	namePartRe = whole(`[A-Za-z]+[0-9]{1,3}`) // of a longer name, Login_WithToken_Returns401
	noAnswerRe = whole(`[\[{(<#/.~].*|.*[:,;{(\[]|[vV]?[0-9]+(?:[.][0-9]+)+|[0-9]{4}-[0-9]{2}.*|[A-Za-z0-9_./@-]*(?:/|[.][a-z]{1,5}[0-9]?)[A-Za-z0-9_-]*`)
	noValueRe  = whole(`[$%-].*|[Vv]?[0-9]+(?:[.][0-9]+)+.*|[0-9]{4}-[0-9]{2}.*|[0-9.,]+[A-Za-z%]{0,4}|[A-Za-z0-9_.@-]*[.][a-z]{1,5}[0-9]?|[A-Za-z]*[A-Za-z][0-9]{1,2}(?:[A-Z][a-z]{2,})+[0-9]{0,2}`)
	// The number of a run or a commit is no secret, though it looks like one.
	idBeforeRe  = regexp.MustCompile(`(?:^|[^a-z])(?:trace|span|request|req|event|correlation|commit|run|job|build|message|digest)(?:[ _-]?id)?["']?[:= ]{1,3}["']?\z`)
	algorithmRe = whole(`h1|(?:sha|md|blake)[0-9a-z]{1,4}`)
	prefixedRe  = whole(`(?:[A-Za-z][A-Za-z0-9]{1,11}[_-](?:[a-z]{2,4}_)?|SK|v1[.]0-)[0-9a-f]{32,}(?:_[0-9a-f]+)?`)
	digestRe    = whole(`(?:sha|md|blake|commit|rev|tree|image|layer)[0-9a-z]*[_-].*`)
)

// asciiCopy is the text with one byte for each character, and where each
// character starts in the text (nil when that is the same offset).
func asciiCopy(text string) (string, []int) {
	plain := true
	for i := 0; i < len(text) && plain; i++ {
		plain = text[i] < utf8.RuneSelf && text[i] >= '\t'
	}
	if plain {
		return text, nil
	}
	out, starts := make([]byte, 0, len(text)), make([]int, 0, len(text)+1)
	for i, r := range text {
		b := byte(otherChar)
		switch {
		case r == 0x2192:
			b = arrowChar
		case r == 0x2502 || r == 0x2551:
			b = barChar
		case r >= 0x2500 && r <= 0x257f:
			b = ruleChar
		case r >= '\t' && r < utf8.RuneSelf:
			b = byte(r)
		}
		out, starts = append(out, b), append(starts, i)
	}
	return string(out), append(starts, len(text))
}

func inText(spans [][2]int, starts []int) [][2]int {
	if starts != nil {
		for i, s := range spans {
			spans[i] = [2]int{starts[s[0]], starts[s[1]]}
		}
	}
	return spans
}

func lowerASCII(text string) string {
	b := []byte(text)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// letterRuns: letters and digits both, how many characters of them, in how many runs.
func letterRuns(word string) (mixed bool, size, runs int) {
	digits := 0
	for _, r := range runsRe.FindAllString(word, -1) {
		if r[0] <= '9' {
			digits++
		}
		size += len(r)
		runs++
	}
	return 0 < digits && digits < runs, size, runs
}

// randomWord: random on its face: hidden with no name near it.
func randomWord(word string) bool {
	if len(word) < 12 || digestRe.MatchString(lowerASCII(word)) {
		return false
	}
	if prefixedRe.MatchString(word) {
		return true
	}
	mixed, size, runs := letterRuns(word)
	if !mixed || everydayRe.MatchString(word) || lowerASCII(word) == word || !strings.ContainsFunc(word, func(r rune) bool { return r >= 'a' && r <= 'z' }) {
		return false
	}
	return size*10 <= runs*17 || (size >= 20 && runs > 5 && size*10 <= runs*27 &&
		slices.ContainsFunc(joinsRe.Split(word, -1), func(p string) bool { return len(p) >= 16 }))
}

// looksSecret: looks like a secret beside a name for one: letters and digits
// mixed, and no version, file name, date, unit, id, or everyday word with a
// number.
func looksSecret(word string) bool {
	word = strings.Trim(word, ".!?*~")
	if len(word) < 8 || everydayRe.MatchString(word) {
		return false
	}
	mixed, size, runs := letterRuns(word)
	if !mixed {
		return false
	}
	parts := joinsRe.Split(word, -1)
	return strings.ContainsAny(word, "!@#$%^&*~+?") || (size >= 10 && size*10 <= runs*17) ||
		slices.ContainsFunc(parts, func(p string) bool {
			mixed, _, _ := letterRuns(p)
			return len(p) >= 8 && mixed && !everydayRe.MatchString(p) && !(len(parts) > 2 && namePartRe.MatchString(p))
		})
}

func isRule(line string) bool { return ruleRe.MatchString(line) && ruledRe.MatchString(line) }

// namesSecret: the command names a secret, so what it prints may be one.
func namesSecret(command string) bool {
	command, _ = asciiCopy(command)
	return showsRe.MatchString(lowerASCII(command))
}

// linesAlone is the text with what a tool puts in front of its lines blanked,
// at the same length.
func linesAlone(text string) string {
	if diffRe.MatchString(text) {
		text = removedRe.ReplaceAllString(text, "${1} ")
	} else {
		text = removedAloneRe.ReplaceAllString(text, "${1} ${2}")
	}
	out := []byte(text)
	for _, m := range linePrefixRe.FindAllStringSubmatchIndex(text, -1) {
		for i := m[4]; i < m[5]; i++ {
			if out[i] != arrowChar {
				out[i] = ' '
			}
		}
	}
	return string(out)
}

func asBlanks(s string) string { return strings.Repeat(" ", len(s)) }

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " \t\x02")) }

// cellsOf are the cells of a table row, and how they are parted.
func cellsOf(line string) ([][2]int, *regexp.Regexp) {
	for _, parted := range []*regexp.Regexp{barsRe, commaRe, wideRe} {
		var cells [][2]int
		at := 0
		add := func(end int) {
			if parted == commaRe || strings.Trim(line[at:end], " \t") != "" {
				cells = append(cells, [2]int{at, end})
			}
		}
		for _, m := range parted.FindAllStringIndex(line, -1) {
			add(m[0])
			at = m[1]
		}
		add(len(line))
		if len(cells) > 1 {
			return cells, parted
		}
	}
	return nil, nil
}

// onlyName: a cell or line that is a name for a secret and nothing else.
func onlyName(text string) bool {
	if !nameAloneRe.MatchString(text) || !nameRe.MatchString(text) {
		return false
	}
	text = strings.Trim(text, " \t\"'`*:=") // "API token", not "Token refresh"
	last := strings.LastIndexByte(text, ' ')
	return last < 0 || nameLastRe.MatchString(text[last+1:])
}

// oddWord: not an everyday word: it has a digit or a sign in it.
func oddWord(word string) bool {
	return len(word) >= 5 && strings.ContainsAny(word[1:], "0123456789!@#$%^&*~+?") && !hasAnyPrefix(word, "$", "-", "/", ".", "~/", "http", "@")
}

func hasAnyPrefix(text string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(text, p) })
}

func endsWithAny(text, set string) bool { return text != "" && oneOf(text, len(text)-1, set) }

type nameReader struct {
	text, view, low string
	lines, spans    [][2]int
}

func (r *nameReader) add(start, end int) {
	if inner := innerRe.FindStringIndex(r.low[start:min(len(r.low), end+8)]); inner != nil {
		end = min(end, start+inner[0]) // a=b&password=V: the next name has a value of its own
	}
	for start < end && oneOf(r.low, start, " \t\n") {
		start++
	}
	for end > start && oneOf(r.low, end-1, " \t\n,;") {
		end--
	}
	if start < end {
		r.spans = append(r.spans, [2]int{start, end})
	}
}

func (r *nameReader) line(i int) string { return r.low[r.lines[i][0]:r.lines[i][1]] }

// valueFields: "name": "DB_PASSWORD", "value": V, in one order or the other,
// or "db_password": { ... "value": V.
func (r *nameReader) valueFields() {
	for _, m := range valueFieldRe.FindAllStringSubmatchIndex(r.low, -1) {
		start, end := m[4], m[5]
		if plainRe.MatchString(r.low[start:end]) || (r.low[m[2]:m[3]] == "default" && countRe.MatchString(r.low[start:end])) {
			continue
		}
		begin := strings.LastIndexByte(r.low[:m[3]], '\n') + 1
		if !oneOf(r.low, start, "\"'`\\") && strings.Trim(r.low[begin:max(begin, m[2])], " \t-\x02") == "" {
			end = lineEnd(r.low, end) // a YAML value goes to the end of its line
		}
		if strings.HasPrefix(r.low[m[2]:m[3]], "secret") || r.namedField(m[2], end) {
			r.add(start, end)
		}
	}
}

func (r *nameReader) namedField(at, end int) bool {
	start := max(0, at-600)
	if gaps := blankLineRe.FindAllStringIndex(r.low[start:at], -1); gaps != nil {
		start += gaps[len(gaps)-1][1]
	}
	before := r.low[start:at]
	if fields := nameFieldRe.FindAllStringIndex(before, -1); fields != nil {
		named := fields[len(fields)-1][1]
		if name := before[named:]; strings.Count(name, "\n") <= 8 {
			return nameRe.MatchString(name) || camelKeyRe.MatchString(r.view[start+named:at]) || key1Re.MatchString(name)
		}
	}
	after := r.low[end:min(len(r.low), end+200)]
	if stop := nextEntryRe.FindStringIndex(after); stop != nil {
		after = after[:stop[0]]
	}
	if field := nameFieldRe.FindStringIndex(after); field != nil && nameRe.MatchString(after[field[1]:]) {
		return true
	}
	parent := before[strings.LastIndexByte(before, '}')+1:]
	return strings.Count(parent, "\n") <= 8 && nameRe.MatchString(parent)
}

// entry is the value of a line under a name: of "key: value" the value, else
// the line.
func (r *nameReader) entry(i int) {
	at, line := r.lines[i][0], r.line(i)
	m := entryRe.FindStringSubmatchIndex(line)
	if !(m[4] >= 0 && aboutRe.MatchString(line[m[4]:m[5]])) && !plainRe.MatchString(line[m[6]:m[7]]) {
		r.add(at+m[6], at+m[7])
	}
}

// blocks: password: |, tokens: [, credentials: and the lines under it.
func (r *nameReader) blocks() {
	done := 0
	for i := range r.lines {
		line := r.line(i)
		if i < done || len(line) >= 300 {
			continue
		}
		m := blockRe.FindStringSubmatchIndex(line)
		if m == nil || statementRe.MatchString(line) {
			continue
		}
		base := m[3]
		for j := i + 1; j < len(r.lines); j++ {
			below := r.line(j)
			done = j
			word := strings.Trim(below, " \t\x02")
			if m[8] >= 0 {
				if oneOf(word, 0, ")]}") {
					break
				}
				r.entry(j)
			} else if word != "" && indentOf(below) <= base && !(strings.HasPrefix(word, "- ") && indentOf(below) == base && m[4] < 0) {
				break
			} else if m[6] >= 0 {
				r.add(r.lines[j][0], r.lines[j][1])
			} else {
				r.entry(j)
			}
		}
	}
}

// secretKind: Kubernetes: everything under data of a kind: Secret, in the same
// document.
func (r *nameReader) secretKind() {
	if !secretKindRe.MatchString(r.low) {
		return
	}
	secret, stop := false, 0
	for i := range r.lines {
		if i == stop {
			for stop++; stop < len(r.lines) && !strings.HasPrefix(r.line(stop), "---"); stop++ {
			}
			secret = secretKindRe.MatchString(r.low[r.lines[i][0]:r.lines[stop-1][1]])
		}
		if !secret {
			continue
		}
		m := dataRe.FindStringSubmatchIndex(r.line(i))
		if m == nil {
			continue
		}
		for j := i + 1; j < len(r.lines); j++ {
			below, at := r.line(j), r.lines[j][0]
			if indentOf(below) <= m[3] && strings.Trim(below, " \t\x02") != "" {
				break
			}
			if field := fieldRe.FindStringSubmatchIndex(below); field != nil {
				r.add(at+field[2], at+field[3])
			} else if !endsWithAny(strings.TrimRight(below, " \t"), ":|>{") {
				r.add(at, r.lines[j][1])
			}
		}
	}
	for _, data := range dataInlineRe.FindAllStringSubmatchIndex(r.low, -1) {
		for _, field := range fieldRe.FindAllStringSubmatchIndex(r.low[data[2]:data[3]], -1) {
			r.add(data[2]+field[2], data[2]+field[3])
		}
	}
}

// elements: <password>V</password>, <key>ApiToken</key><string>V</string>.
func (r *nameReader) elements() {
	for _, m := range elementRe.FindAllStringSubmatchIndex(r.low, -1) {
		tag, content := r.low[m[2]:m[3]], r.low[m[4]:m[5]]
		if nameRe.MatchString(tag) && !ordinary(content) && (!strings.Contains(strings.Trim(content, " \t\n"), " ") || !strings.Contains(tag, "=")) {
			r.add(m[4], m[5])
		} else if onlyName(content) || camelKeyRe.MatchString(r.view[m[4]:m[5]]) {
			if next := nextElementRe.FindStringSubmatchIndex(r.low[m[5]:]); next != nil {
				r.add(m[5]+next[2], m[5]+next[3])
			}
		}
	}
}

// tables: a column under the name of a secret, and NAME | V in one row.
func (r *nameReader) tables() {
	done := 0
	for i := range r.lines {
		line := r.line(i)
		if len(line) > 2000 || !nameRe.MatchString(line) {
			continue
		}
		cells, parted := cellsOf(line)
		var named []int
		header := true
		for k, c := range cells {
			if onlyName(line[c[0]:c[1]]) {
				named = append(named, k)
			}
			header = header && headingRe.MatchString(line[c[0]:c[1]]) && !oddWord(strings.Trim(line[c[0]:c[1]], " \t\""))
		}
		if named == nil {
			continue
		}
		header = header && i >= done && !(parted == commaRe && strings.Contains(line, ", "))
		if header && i > 0 {
			_, above := cellsOf(r.line(i - 1))
			header = above != parted
		}
		first := i + 1
		ruled := first < len(r.lines) && isRule(r.line(first))
		if ruled {
			first++
			header = true
		}
		rows := 0
		for j := first; header && j < len(r.lines); j++ {
			row := r.line(j)
			if rows == 0 && isRule(row) {
				continue
			}
			below, how := cellsOf(row)
			if how != parted || (parted != wideRe && len(below) != len(cells)) {
				break
			}
			rows++
			done = j
			for _, k := range named {
				if len(below) == len(cells) {
					r.cell(j, below[k], line[cells[k][0]:cells[k][1]])
					continue
				}
				for _, c := range below { // an empty cell: go by where the column stands
					if cells[k][0] <= c[0] && (k+1 == len(cells) || c[0] < cells[k+1][0]) {
						r.cell(j, c, line[cells[k][0]:cells[k][1]])
					}
				}
			}
		}
		if parted == commaRe || (rows > 0 && (ruled || len(cells) > 2)) {
			continue
		}
		for _, k := range named {
			// a shell pipe is no row: cat token.txt | wc -c
			row := parted == barsRe && (oneOf(strings.TrimLeft(line, " \t"), 0, "|\x03") || !strings.Contains(strings.Trim(line[:cells[k][1]], " \t"), " ")) &&
				(k == 0 || len(cells) == 2)
			if k+1 < len(cells) && (row || (len(cells) == 2 && parted == wideRe)) && !onlyName(line[cells[k+1][0]:cells[k+1][1]]) {
				value := strings.Trim(line[cells[k+1][0]:cells[k+1][1]], " \t")
				if parted != wideRe || !strings.Contains(value, " ") || !strings.HasPrefix(strings.Trim(line, " \t"), "-") { // not the help text of an option
					r.cell(i, cells[k+1], line[cells[k][0]:cells[k][1]])
				}
			}
		}
	}
}

func (r *nameReader) cell(i int, c [2]int, name string) {
	text, at := strings.Trim(r.line(i)[c[0]:c[1]], " \t\"'`"), r.lines[i][0]
	if (strings.Contains(name, "token") && countRe.MatchString(text)) || sentenceRe.MatchString(r.view[at+c[0]:at+c[1]]) {
		return // how many tokens a call used, or what a name means
	}
	if !dateRe.MatchString(text) && !plainRe.MatchString(text) && !ordinary(text) {
		r.add(r.lines[i][0]+c[0], r.lines[i][0]+c[1])
	}
}

// nextLines: the name on a line of its own, or in a sentence that ends in
// ":", and the value on the next line.
func (r *nameReader) nextLines() {
	for i := range len(r.lines) - 1 {
		line := strings.TrimRight(r.line(i), " \t")
		if len(line) > 300 || !nameRe.MatchString(line) {
			continue
		}
		opens := endsWithAny(line, ":=?")
		if !opens && !onlyName(line) {
			continue
		}
		j := i + 1
		for j < min(i+4, len(r.lines)) && (strings.Trim(r.line(j), " \t") == "" || isRule(r.line(j))) {
			j++
		}
		if j == len(r.lines) {
			continue
		}
		word := strings.Trim(r.line(j), " \t")
		if word == "" || strings.ContainsAny(word, " \t") || ordinary(word) || strings.Trim(word, "`*-_=.#>~") != word ||
			endsWithAny(word, ":{[(,") || !(opens || oddWord(word) || oneOf(word, 0, `"'`)) {
			continue
		}
		end := len(r.line(j))
		if m := wholeValueRe.FindStringSubmatchIndex(r.line(j)); m != nil {
			end = m[3]
		}
		r.add(r.lines[j][0], r.lines[j][0]+end)
	}
}

func (r *nameReader) signed() {
	noValue := func(bare string) bool {
		return bare == "" || oneOf(bare, 0, "-$") || plainRe.MatchString(bare) || ordinary(bare)
	}
	otherKey := func(from, to int) bool { return otherKeyRe.MatchString(r.low[max(0, from-12):to]) }
	for _, m := range signedRe.FindAllStringSubmatchIndex(r.low, -1) {
		bare := strings.Trim(r.low[m[4]:m[5]], "\\\"'`.!?:*")
		called := ""
		if oneOf(r.low, m[5], "(") {
			called = wordHereRe.FindString(r.low[m[4]:])
		}
		if called != "" && (noCallRe.MatchString(called) || strings.Contains(r.low[m[0]:m[1]], " key")) { // Secret Key: Tiger(moon)45
			m[5], called = m[4]+len(called), ""
		}
		if !noValue(bare) && !oneOf(bare, 0, "/.") && called == "" && !inAddressRe.MatchString(r.low[max(0, m[0]-60):m[4]]) && (m[2] >= 0 || (oddWord(bare) && !otherKey(m[0], m[4]))) {
			r.add(m[4], m[5])
		}
	}
	for _, m := range camelSignedRe.FindAllStringSubmatchIndex(r.view, -1) {
		if oddWord(strings.Trim(r.low[m[2]:m[3]], "\"'`\\")) && !otherKey(m[0], m[2]) {
			r.add(m[2], m[3])
		}
	}
	for _, m := range declaredRe.FindAllStringSubmatchIndex(r.low, -1) {
		if !oneOf(r.low[:m[3]], m[2]+1, "$") {
			r.add(m[2], m[3])
		}
	}
	for _, m := range lastRe.FindAllStringSubmatchIndex(r.low, -1) {
		bare := strings.Trim(r.low[m[4]:m[5]], "\\\"'`.!?:*")
		if !noValue(bare) && (oddWord(bare) || strings.HasPrefix(r.low[m[2]:], "pass")) {
			r.add(m[4], m[5])
		}
	}
	for _, m := range firstRe.FindAllStringIndex(r.low, -1) {
		start := max(0, m[0]-200)
		if b := wordBeforeRe.FindStringIndex(r.low[start:m[0]]); b != nil && oddWord(strings.Trim(r.low[start+b[0]:start+b[1]], "\"'` \t")) {
			r.add(start+b[0], start+b[1])
		}
	}
	for _, m := range sentRe.FindAllStringSubmatchIndex(r.low, -1) {
		if to := r.low[m[4]:m[5]]; !hasAnyPrefix(r.low[m[2]:m[3]], "$", `"$`) && (nameRe.MatchString(to) || hashesRe.MatchString(to)) {
			r.add(m[2], m[3])
		}
	}
	for _, m := range answeredRe.FindAllStringSubmatchIndex(r.low, -1) {
		if m[2] >= 0 {
			r.add(m[2], m[3])
		} else {
			r.add(m[4], m[5])
		}
	}
	for _, m := range typedRe.FindAllStringSubmatchIndex(r.low, -1) {
		if from := max(strings.LastIndexByte(r.low[:m[0]], '\n')+1, m[0]-200); nameRe.MatchString(r.low[from:m[0]]) {
			r.add(m[2], m[3])
		}
	}
}

func (r *nameReader) statements() {
	for _, m := range identifiedRe.FindAllStringSubmatchIndex(r.low, -1) {
		r.add(m[2], m[3])
	}
	for _, m := range sqlRe.FindAllStringIndex(r.low, -1) {
		if nameRe.MatchString(r.low[m[0]:m[1]]) {
			for _, literal := range literalRe.FindAllStringIndex(r.low[m[0]:m[1]], -1) {
				r.add(m[0]+literal[0], m[0]+literal[1])
			}
		}
	}
}

func (r *nameReader) places() {
	for _, m := range flagNextRe.FindAllStringSubmatchIndex(r.low, -1) {
		if m[2] >= 0 {
			r.add(m[2], m[3])
		} else {
			r.add(m[4], m[5])
		}
	}
	for _, m := range placeRe.FindAllStringSubmatchIndex(r.low, -1) {
		r.add(m[2], m[3])
	}
	for _, m := range signInRe.FindAllStringSubmatchIndex(r.low, -1) {
		user, value, host := r.low[m[2]:m[3]], r.low[m[6]:m[7]], r.low[m[8]:m[9]]
		if r.low[m[4]] == '/' {
			from := max(strings.LastIndexByte(r.low[:m[0]], '\n')+1, m[0]-200)
			if !oracleRe.MatchString(r.low[from:max(from, m[2])]) {
				continue
			}
		} else if slices.Contains(noUser, user) || strings.HasPrefix(value, "sha256") || host == "" || (oneOf(host, 0, "0123456789") && !oddWord(value)) {
			continue
		}
		r.add(m[6], m[7])
	}
	for _, re := range []*regexp.Regexp{longSignInRe, hashRe} {
		for _, m := range re.FindAllStringSubmatchIndex(r.low, -1) {
			r.add(m[2], m[3])
		}
	}
	for i, l := range r.lines {
		at, line := l[0], r.line(i)
		if m := pgpassRe.FindStringSubmatchIndex(lowerASCII(r.text[at:l[1]])); m != nil {
			r.add(at+m[2], at+m[3])
		}
		if strings.Contains(line, "\t") {
			if row := awsRowRe.FindStringIndex(line); row != nil {
				for _, word := range longWordRe.FindAllStringIndex(r.view[at+row[1]:l[1]], -1) {
					r.add(at+row[1]+word[0], at+row[1]+word[1])
				}
			}
		}
		if strings.Contains(line, "-----end") && keyEndRe.MatchString(line) && !strings.Contains(r.low[:at], "-----begin") {
			j := i
			for j > 0 && keyLineRe.MatchString(r.line(j-1)) {
				j--
			}
			r.add(r.lines[j][0], at)
		}
	}
}

// phrases are the spans of the word lists that open a wallet, and all rows that
// can be one: what stands of them is named.
func phrases(text string) (spans [][2]int, runs []string) {
	plain, starts := asciiCopy(text)
	low := lowerASCII(writtenRe.ReplaceAllStringFunc(plain, asBlanks))
	var taken, hidden [][2]int
	for _, re := range []*regexp.Regexp{phraseRe, wordListRe, listedRe} { // on one line; in any other form behind its name; a list of words
		for _, m := range re.FindAllStringSubmatchIndex(low, -1) {
			rows := [][][]int{nil}
			for _, word := range smallWordRe.FindAllStringIndex(low[m[2]:m[3]], -1) {
				word[0] += m[2]
				word[1] += m[2]
				if slices.Contains(commonWords, low[word[0]:word[1]]) || oneOf(low, word[1], "abcdefghijklmnopqrstuvwxyz0123456789_") { // the first letters of a longer one
					rows = append(rows, nil)
				} else {
					rows[len(rows)-1] = append(rows[len(rows)-1], word)
				}
			}
			for _, row := range rows {
				if len(row) < 12 {
					continue
				}
				start, end := row[0][0], row[len(row)-1][1]
				overlaps := func(s [2]int) bool { return s[0] < end && start < s[1] }
				if slices.ContainsFunc(taken, overlaps) || re != wordListRe && slices.ContainsFunc(hidden, overlaps) {
					continue
				}
				from, named, hide := max(0, start-200), false, false
				if names := phraseNameRe.FindAllStringIndex(low[from:row[3][1]], -1); names != nil { // the name can be a part of the row
					behind := from + names[len(names)-1][1]
					row = row[max(0, slices.IndexFunc(row[:len(row)-11], func(word []int) bool { return word[0] >= behind })):]
					for i := 1; i < len(row); i++ {
						if strings.Contains(low[row[i-1][1]:row[i][0]], "\n\n") {
							if slices.Contains(walletWords, i) { // the phrase ends at the first blank line
								row = row[:i]
							}
							break
						}
					}
					if re == wordListRe && behind <= row[0][0] && signedByRe.MatchString(low[behind:row[0][0]]) &&
						(!digitsRe.MatchString(low[behind:row[0][0]]) || digitsRe.MatchString(low[row[0][1]:row[1][0]])) { // behind it more can follow; not "1. Check that every word"
						row = row[:walletWords[slices.IndexFunc(walletWords, func(n int) bool { return n <= len(row) })]]
					}
					start, end = row[0][0], row[len(row)-1][1]
					named, hide = true, slices.Contains(walletWords, len(row))
				} else if re == phraseRe && plain[start:end] == low[start:end] && slices.Contains(walletWords, len(row)) && oneOf(low, start-1, "\"'`") && oneOf(low, end, "\"'`") {
					hide = true
				}
				if !hide && !named && re == wordListRe {
					continue
				}
				at := inText([][2]int{{start, end}}, starts)[0]
				if hide {
					hidden, spans = append(hidden, [2]int{start, end}), append(spans, at)
				} else {
					taken = append(taken, [2]int{start, end})
				}
				runs = append(runs, plainMark+text[at[0]:at[1]])
			}
		}
	}
	return spans, runs
}

// structures are the spans of the values that the layout ties to a name.
func structures(text string) [][2]int {
	text, starts := asciiCopy(text)
	r := &nameReader{text: text, view: writtenRe.ReplaceAllStringFunc(linesAlone(text), asBlanks)}
	r.low = lowerASCII(r.view)
	at := 0
	for _, line := range strings.Split(r.low, "\n") {
		r.lines = append(r.lines, [2]int{at, at + len(line)})
		at += len(line) + 1
	}
	r.valueFields()
	r.blocks()
	r.secretKind()
	r.elements()
	r.tables()
	r.nextLines()
	r.signed()
	r.statements()
	r.places()
	return inText(r.spans, starts)
}

func wordsLikeSecrets(text string, start, end int, near bool, spans [][2]int) [][2]int {
	for _, m := range secretWordRe.FindAllStringIndex(text[start:end], -1) {
		at, word := start+m[0], text[start+m[0]:start+m[1]]
		if len(word) < 8 {
			continue
		}
		slashes := strings.Count(word, "/")
		path := slashes > 1 || oneOf(word, 0, "/.~") || (slashes > 0 && strings.Contains(word, "."))
		if slashes > 0 && len(word) >= 24 && aLongWordRe.MatchString(word) { // base64
			plain := strings.TrimRight(strings.NewReplacer("/", "", "+", "").Replace(word), "=")
			if randomWord(plain) || near && shuffled(plain) {
				spans = append(spans, [2]int{at, at + len(word)})
				continue
			}
		}
		before := ""
		for _, p := range splitRe.FindAllStringIndex(word, -1) {
			if algorithmRe.MatchString(lowerASCII(before)) {
				break // go.sum and image digests: h1:..., sha256:...
			}
			before = word[p[0]:p[1]]
			if randomWord(before) || (near && !path && looksSecret(before) && !idBeforeRe.MatchString(lowerASCII(text[max(0, at-30):at]))) {
				spans = append(spans, [2]int{at + p[0], at + p[1]})
			}
		}
	}
	return spans
}

// nearby are the spans of the words that look like a secret: near a name for
// one, all over the text when the command named one, and anywhere when they
// are random on their face.
func nearby(text string, named bool) [][2]int {
	text, starts := asciiCopy(text)
	low := markerRe.ReplaceAllStringFunc(text, func(m string) string { return strings.Repeat("<", len(m)) })
	low = lowerASCII(writtenRe.ReplaceAllStringFunc(low, asBlanks))
	var spans, near [][2]int
	if named {
		near = append(near, [2]int{0, len(text)})
		// The first line, when it is one word: what `cat token.txt` or `echo $DB_PASSWORD` prints, whatever it looks like.
		start := len(text) - len(strings.TrimLeft(text, " \t\n"))
		alone := strings.Trim(text[start:lineEnd(text, start)], " \t")
		if len(alone) > 3 && !strings.ContainsAny(alone, " \t") && !ordinary(lowerASCII(alone)) && !noAnswerRe.MatchString(alone) {
			spans = append(spans, [2]int{start, start + len(alone)})
		}
	} else {
		var names []int
		for _, m := range nearRe.FindAllStringIndex(low, -1) {
			names = append(names, m[0])
		}
		for _, m := range camelKeyRe.FindAllStringIndex(text, -1) {
			names = append(names, m[0])
		}
		slices.Sort(names)
		last := 0
		for _, at := range names {
			from := max(0, at-100)
			start := max(last, from)
			if i := strings.LastIndexByte(low[from:at], '\n'); i >= 0 {
				start = max(start, from+i+1)
			}
			end := lineEnd(low, min(len(low), at+1))
			if end < at+300 { // and the next line that is not blank
				for oneOf(low, end, " \t\n") {
					end++
				}
				end = min(lineEnd(low, end), end+300)
			} else {
				end = at + 300
			}
			if end > last {
				near = append(near, [2]int{start, end})
				last = end
			}
		}
	}
	last := 0
	for _, n := range near {
		spans = wordsLikeSecrets(text, last, n[0], false, spans)
		spans = wordsLikeSecrets(text, n[0], n[1], true, spans)
		last = n[1]
	}
	spans = wordsLikeSecrets(text, last, len(text), false, spans)
	for _, m := range besideRe.FindAllStringSubmatchIndex(low, -1) {
		value, start := low[m[4]:m[5]], m[4]
		bare := strings.Trim(value, "\\\"'`.!?:*")
		quoted, linked := bare != value && oneOf(value, 0, "\"'`\\"), m[3] > m[2]
		passes := hasAnyPrefix(strings.TrimLeft(low[m[0]:m[1]], "\n \t\"'(,"), "passw", "passphrase", "requirepass", "masterauth")
		begin := strings.LastIndexByte(low[:start], '\n') + 1
		rest := strings.Trim(low[m[1]:max(m[1], lineEnd(low, start))], " \t.!;\"'")
		if bare == "" || (oneOf(bare, 0, "-$") && !(value[0] == '\'' && standsAlone(text[start+1:m[1]-1], true))) || plainRe.MatchString(bare) || ordinary(bare) || dateRe.MatchString(bare) ||
			(strings.Contains(low[m[0]:m[1]], "tokens") && countRe.MatchString(bare)) ||
			beforeWordRe.MatchString(low[min(m[0], max(begin, m[0]-30)):m[0]]) {
			continue
		}
		if oddWord(bare) || (passes && quoted) || ((rest == "" || oneOf(low, m[1], ",.")) && passes && (linked || len(noBlanksRe.FindAllString(low[begin:start], -1)) < 3)) ||
			(rest == "" && lineOfNameRe.MatchString(low[begin:start])) {
			spans = append(spans, [2]int{start, m[1]})
		}
	}
	for _, m := range restRe.FindAllStringSubmatchIndex(text, -1) {
		if m[2] >= 0 {
			spans = append(spans, [2]int{m[2], m[3]})
		} else {
			spans = append(spans, [2]int{m[4], m[5]})
		}
	}
	for _, m := range gluedRe.FindAllStringSubmatchIndex(low, -1) {
		if value := low[m[2]:m[3]]; !hasAnyPrefix(value, "$", "ort") && !onlyPortsRe.MatchString(value) && mysqlRe.MatchString(low[max(0, m[0]-400):m[0]+1]) {
			spans = append(spans, [2]int{m[2], m[3]})
		}
	}
	return inText(spans, starts)
}

// The value that starts at a place, read as a whole: what a pattern takes there
// can end at a sign in the middle of it.
var (
	leadsRe      = regexp.MustCompile(`^(?:[ \t]|\\?\n|[|>][-+0-9]{0,2}[ \t]*\n)*(?:(?:[$]|[bfruBFRU]{1,2})\\{0,8}["']|[*]{2}[ \t]*["'\x60])?`)
	anInnerRe    = regexp.MustCompile(`'\\{1,8}''|'\\{0,8}"'\\{0,8}"'`) // a quote inside a string of the shell: '\'' and '"'"'
	stringRe     = regexp.MustCompile("^(?:\\\\{0,8}[\"']|`)")
	quoteMarkRe  = regexp.MustCompile("\\\\*[\"'`]")
	escapedRe    = regexp.MustCompile(`\\(?:u00([2-7][0-9A-Fa-f])|([^\n]))`)
	percentRe    = regexp.MustCompile(`%([2-7][0-9A-Fa-f])`)
	inURLRe      = regexp.MustCompile(`://[^/ \t\n@:]{0,100}:([^ \t\n]{1,300})@`)
	addrUserRe   = regexp.MustCompile(`://(?:[^/ \t\n@:]{0,100}:)?$`)
	behindRe     = regexp.MustCompile(`(?:</[A-Za-z].*|\][(].*|@(?:(?:tcp|unix)[(].*|//.*|[a-z][a-z0-9.-]*(?:[:/?].*)?)|(?:[|;]|&&)[a-z]{2,12})$`)
	apostropheRe = regexp.MustCompile(`[a-z]'[a-z]`)
	hostPortRe   = regexp.MustCompile(`^[0-9]{1,5}/`)
	userPartRe   = regexp.MustCompile(`^[A-Za-z0-9_.@+-]{1,64}:`)
	schemeRe     = regexp.MustCompile(`^(?:bearer|basic|token|apikey|digest)[ \t]+`)
	wordHereRe   = regexp.MustCompile(`^[^ \t\n]+`)
	toAQuoteRe   = regexp.MustCompile(`^[^"']*[^"'\\]`)
	toAnEndRe    = regexp.MustCompile(`^[^;|&<>]+`)
	noSecretRe   = whole(`[$%][{]?[A-Za-z_][A-Za-z0-9_.]*[}]?%?(?:/.*)?|[$%]?[({].*[)}]|--?[A-Za-z][a-z-]*(?:=.*)?|[A-Za-z_.]+[0-9]?(?:[(][A-Za-z0-9_.,=/"' -]*[),(]|(?:<[A-Za-z0-9_.,|*&"' -]*>|\[[A-Za-z0-9_.,|*&"' -]*\])+[A-Za-z0-9_.?]*)|[^@]+@[A-Za-z0-9.-]+[.][a-z]{2,}` +
		`|[0-9.,:]+[A-Za-z%]{0,4}|[A-Za-z0-9_-]+[.][a-z]{2,10}|-[0-9a-f]+(?:\\?[.][a-z]+)?` +
		`|[A-Za-z]:\\.*|(?:/[a-z0-9_.-]+){2,}/?|(?:[A-Za-z0-9_-]+/)+[A-Za-z0-9_-]+[.][a-z]{2,5}(?::[0-9]+)*`) // $NAME, -flag=x, f(x), Vec<u8>, a[0].b, x1.config, a path
	firstPartRe   = regexp.MustCompile("^[^,;|&<>()\\[\\]{}\"'`\\\\\u2192]+")
	anAddressRe   = regexp.MustCompile(`^(?:[A-Za-z]:\\|[^:]*:(?://|[0-9]{1,5}(?:/|$)))`) // C:\x, https://x, host:80/x
	hostAndPortRe = whole(`[a-z0-9_./-]+:[0-9]{1,5}(?:/.*)?`)
	callRe        = regexp.MustCompile(`^[*&]*([A-Za-z_][A-Za-z0-9_.]*)[(\[{]`)
	onlyJoinsRe   = whole(`[A-Za-z0-9_./:,@-]+`)
	lowerCaseRe   = regexp.MustCompile(`[a-z]`)
	upperCaseRe   = regexp.MustCompile(`[A-Z]`)
	anyMarkRe     = regexp.MustCompile("[\ue000-\ue004]|removed>|://")

	// The first three match every word, so that a long one is read once.
	rowRe        = regexp.MustCompile(`[A-Za-z0-9]+(?: {1,2}[A-Za-z0-9]+)*`)
	aSmallWordRe = whole(`[a-z]+`)
	keyGroupRe   = regexp.MustCompile(`[A-Za-z0-9]+`)
	keyRowRe     = regexp.MustCompile("[A-Za-z0-9]+(?:\ue004+[A-Za-z0-9]+)*")
	countedRe    = whole(`[A-Za-z]*[0-9]+|[0-9]+[A-Za-z]+`)
	notHexRe     = regexp.MustCompile(`[G-Zg-z]`)
	valueHereRe  = regexp.MustCompile("[:=][ \t*]*[\"'`]?\\z")
	// What stands behind a hidden value up to the end of its line: "Secret key: <secret removed> EFGH".
	leftBehindRe   = regexp.MustCompile(`(?::|[ \t]=)[ \t*]*<secret removed>[ \t]+([A-Za-z0-9+/=_-]+(?:[ \t]+[A-Za-z0-9+/=_-]+){0,11})[.]?[ \t]*(?:[\n,;(]|\z)`)
	groupsBehindRe = regexp.MustCompile(`<secret removed>(?:[ \t]*\n)?` + betweenGroups + `([A-Za-z0-9]{2,12}(?:` + betweenGroups + `[A-Za-z0-9]{2,12})*)(?:[^A-Za-z0-9_./:=-]|\z)`) // or in front of another word
	// A word of a hidden value, whatever stands before it, but no $NAME and no host behind @; the n of V\\nV is a line end.
	inValueRe      = regexp.MustCompile("(?:^_{0,2}|[=/:][ \t]*[\"'`*_-]{0,3}|\\\\{1,8}[nrt]|[^A-Za-z0-9_.@$\\x80-\\x{10ffff}-][-_]{0,2})((?:[A-Za-z0-9]|[^\\x00-\\x7f])(?:[A-Za-z0-9_.-]|[^\\x00-\\x7f])*)")
	wideSignsRe    = regexp.MustCompile(`[` + wideSigns + `]+`)
	wideEndsRe     = regexp.MustCompile(`^[` + wideSigns + `]+|[_.-]*[` + wideSigns + `]*\z`)
	colorWrittenRe = regexp.MustCompile(`(?:\\{1,4}(?:u001[bB]|x1[bB]|033|e)|\^\[)\[[0-9;]*m`) // as a JSON log writes it
	nameInsideRe   = regexp.MustCompile(`[a-z0-9_-]{0,20}(?:` + strongNames + `|[^a-z](?:key|` + shortNames + `))[a-z0-9_-]{0,20}[^a-z0-9\n\x{e000}-\x{e004}]{0,4}[:= ]`)
	wordsRe        = whole(`[A-Za-z0-9]+(?: {1,2}[A-Za-z0-9]+){1,7}`)
	runsOnRe       = regexp.MustCompile("\\A(?:[^ \t\n\"'`<>|,;.)\\]}\\\\]|[.,;)\\]}][A-Za-z0-9])")
	userFirstRe    = regexp.MustCompile(`\A(?:[^A-Za-z0-9 \t\n]+[ \t]+)?["']?[^ \t\n"':/]+["']? ?[:/]`)
	noValueNextRe  = regexp.MustCompile(`\A(?:[(]|\\{0,8}["']?[ \t]*[:=])`) // it is a name or a call
	wordishRe      = whole(`[A-Za-z]?[a-z]*(?:[A-Z][a-z]+)*`)
	onlyDigitsRe   = whole(`[0-9]+`)
	base64WordRe   = regexp.MustCompile(`[A-Za-z0-9+/]{6,}={0,2}`)
)

const (
	fewestLetters, mostLetters = 6, 300 // characters of a value that is hidden wherever it stands
	longestValue               = 5000   // characters of a hidden value that are read for its words
	valueSigns                 = "!#$%^&*~+?=@;|\\<>()[]{}`\"'"
)

// shuffled: upper and lower case change as in no name: aX3.kQ9, not a file, a
// class or a variable.
func shuffled(word string) bool {
	mixed, size, runs := letterRuns(word)
	least, most := 12, 30
	if mixed {
		least, most = 8, 29
	}
	return lowerCaseRe.MatchString(word) && upperCaseRe.MatchString(word) && utf8.RuneCountInString(word) >= least && size*10 <= runs*most
}

// stringAt is what stands between the quotes that open at at, on one line, or
// "" when they stay open.
func stringAt(text string, at int) string {
	text = text[at:min(lineEnd(text, at), forward(text, at, mostLetters+40))]
	out := ""
	if sign := innerQuoteRe.FindString(text); sign != "" {
		for start := len(sign); ; {
			end := strings.Index(text[start:], sign)
			if end < 0 {
				return ""
			}
			out += text[start : start+end]
			start += end + len(sign)
			again := `"` + sign + `"` + sign
			if !strings.HasPrefix(text[start:], again) {
				if again = `\` + sign + sign; !strings.HasPrefix(text[start:], again) {
					return out
				}
			}
			out, start = out+"'", start+len(again) // a quote in a string inside a string
		}
	}
	opens := stringRe.FindString(text)
	if opens == "" {
		return ""
	}
	slashes, quote, start := len(opens)-1, opens[len(opens)-1], len(opens)
	single, double := opens == "'", opens == `"`
	for end := start - 1; ; {
		next := strings.IndexByte(text[end+1:], quote)
		if next < 0 {
			return ""
		}
		end += 1 + next
		if single {
			if m := innerQuoteRe.FindString(text[end:]); m != "" { // 'it'\''s'
				out, start = out+text[start:end]+"'", end+len(m)
				end = start - 1
				continue
			}
			if oneOf(text, end+1, "'") { // 'it''s' in YAML and SQL
				out, start = out+text[start:end]+"'", end+2
				end = start - 1
				continue
			}
		}
		if double && end > start {
			if m := innerQuoteRe.FindString(text[end-1:]); m != "" { // "it's" in a string of the shell
				out, start = out+text[start:end-1]+"'", end-1+len(m)
				end = start - 1
				continue
			}
		}
		first := end
		for first > start && text[first-1] == '\\' {
			first--
		}
		if single || opens == "`" || (end-first)%(2*slashes+2) == slashes {
			return out + text[start:end-slashes]
		}
	}
}

func fromHex(digits string) string {
	n, _ := strconv.ParseUint(digits, 16, 8)
	return string(rune(n))
}

func unescaped(text string) string {
	return escapedRe.ReplaceAllStringFunc(text, func(m string) string {
		if g := escapedRe.FindStringSubmatch(m); g[1] != "" {
			return fromHex(g[1])
		}
		return m[1:]
	})
}

const edgeSigns = ".,:;!?*~()[]{}<>\"'`"

// standsAlone: a secret by its own look, so that hiding it wherever it stands
// takes no everyday word with it.
func standsAlone(word string, isQuoted bool) bool {
	if n := utf8.RuneCountInString(word); n < fewestLetters || n > mostLetters || strings.Contains(word, "://") || (strings.HasPrefix(word, "//") && strings.Contains(word, "@")) || strings.ContainsAny(word, "\n\ue000\ue001\ue002\ue003\ue004") || markerRe.MatchString(word) {
		return false
	}
	if strings.ContainsAny(word, " \t") {
		return isQuoted && slices.ContainsFunc(noBlanksRe.FindAllString(word, -1), func(part string) bool { return !strings.Contains(part, "/") && standsAlone(part, true) })
	}
	core := strings.Trim(word, edgeSigns)
	if shuffled(core) && !(len(core) > 2 && core[1:3] == `:\`) { // C:\ begins a path
		return true
	}
	if utf8.RuneCountInString(core) < 4 || noSecretRe.MatchString(core) || noSecretRe.MatchString(word) || (!isQuoted && hostAndPortRe.MatchString(core)) {
		return false
	}
	if noCallRe.MatchString(core) || signWithinRe.MatchString(core) {
		return true
	}
	if !isQuoted {
		if m := callRe.FindStringSubmatch(core); m != nil {
			if mixed, _, _ := letterRuns(m[1]); !mixed || len(m[1]) >= 8 {
				return false
			}
		}
	}
	lower, upper := lowerCaseRe.MatchString(core), upperCaseRe.MatchString(core)
	mixed := (lower || upper) && strings.ContainsAny(core, "0123456789")
	if onlyJoinsRe.MatchString(core) {
		plain := strings.ReplaceAll(core, "/", "")
		return mixed && (randomWord(plain) || shuffled(plain) || !noValueRe.MatchString(strings.TrimLeft(core, "-")))
	}
	signs := 0
	for _, sign := range valueSigns {
		if strings.ContainsRune(core, sign) {
			signs++
		}
	}
	if mixed {
		return signs > 1 || !noValueRe.MatchString(strings.TrimLeft(core, "$%-"))
	}
	return signs > 1 || (signs > 0 && isQuoted && lower && upper)
}

// inItsString is the word at at up to the end of the string that it stands in:
// a quote that is open in front of it, as in {"command": "redis-cli -a VALUE",
// "cwd": ...}, or a line end that is written out in there. Without the host, the
// closing tag or the next command behind it.
func inItsString(text string, at int, word string) string {
	first := max(strings.LastIndexByte(text[:at], '\n')+1, backward(text, at, 2000))
	count := map[string]int{}
	for _, quote := range quoteMarkRe.FindAllString(apostropheRe.ReplaceAllString(text[first:at], ""), -1) {
		count[quote]++
	}
	inner := anInnerRe.ReplaceAllStringFunc(word, func(m string) string { return strings.Repeat("x", len(m)) }) // one inside a string ends nothing
	for _, m := range quoteMarkRe.FindAllStringIndex(inner, -1) {
		if count[word[m[0]:m[1]]]%2 == 1 {
			word = word[:m[0]]
			break
		}
	}
	for _, n := range count {
		if m := writtenRe.FindStringIndex(word); m != nil && n%2 == 1 {
			word = word[:m[0]]
		}
	}
	if front := behindRe.ReplaceAllString(word, ""); standsAlone(front, false) { // P@ssw0rd is no P at the host ssw0rd
		return front
	}
	return word
}

// wholeValues is what the value at start can be as a whole, for a pattern that
// took it up to end: a string to its closing quote, a word to the next blank or
// to a sign that ends it; without its escapes, without the user in front of it.
func wholeValues(text string, start, end int) (out []string) {
	opening := func(at int) int { // of the quote in front of at
		for at--; at > 0 && text[at-1] == '\\'; at-- {
		}
		return at
	}
	if addrUserRe.MatchString(text[backward(text, start, 104):start]) { // user:value@ in an address: the host behind it is no part of it
		text = strings.TrimSuffix(text[start:end], "@")
		start, end = 0, len(text)
	}
	lead := start + leadsRe.FindStringIndex(text[start:])[1]
	if lead > start && oneOf(text, lead-1, "\"'`") {
		lead = opening(lead)
	}
	type reading struct {
		word   string
		quoted bool
	}
	reads := []reading{{stringAt(text, lead), true}}
	if oneOf(text, start-1, "\"'`") { // the pattern began behind the quote
		reads = append(reads, reading{stringAt(text, opening(start)), true})
	}
	if user := userPartRe.FindString(text[lead:]); user != "" { // the user stands before the quote
		reads = append(reads, reading{stringAt(text, lead+len(user)), true})
	}
	schemeOf := func(text string) int { return len(schemeRe.FindString(lowerASCII(text[:forward(text, 0, 40)]))) }
	piece := text[start:end]
	if slices.ContainsFunc(reads, func(r reading) bool { return r.word != "" }) {
		if n := len(piece); n > 1 && oneOf(piece, 0, `"'`) && piece[0] == piece[n-1] {
			piece = piece[1 : n-1]
		} else {
			piece = ""
		}
	} else if word := wordHereRe.FindString(text[lead+schemeOf(text[lead:]):]); word != "" {
		word = inItsString(text, lead+schemeOf(text[lead:]), word[:forward(word, 0, mostLetters+40)])
		reads = append(reads, reading{anInnerRe.ReplaceAllString(word, "'"), false}, // -H 'X-Api-Key: it'\''s'
			reading{word, false}, reading{toAQuoteRe.FindString(word), false}, reading{toAnEndRe.FindString(word), false})
	}
	reads = append(reads, reading{piece, false})
	for _, r := range reads {
		word := r.word[schemeOf(r.word):]
		if !r.quoted { // a sign behind it is mostly not its own
			word = strings.TrimRight(word, ",;:.\"')]}`")
		}
		for range 3 {
			user := len(userPartRe.FindString(word))
			if anAddressRe.MatchString(word) {
				user = 0
			}
			for _, value := range []string{word, word[user:]} {
				forms := []string{value, percentRe.ReplaceAllStringFunc(value, func(m string) string { return fromHex(m[1:]) }), strings.Trim(value, ".!?*~`")}
				if !r.quoted { // ["value"], <value>, value,port=5: the signs round it can be its own or not
					core := value
					if oneOf(value, 0, edgeSigns) {
						core = strings.Trim(value, edgeSigns)
					}
					first := firstPartRe.FindString(core)
					if oneOf(core, len(first), "(") { // f2(x) is code
						first = ""
					}
					forms = append(forms, core, first)
				}
				for _, form := range forms {
					if !slices.Contains(out, form) && standsAlone(form, r.quoted) {
						out = append(out, form)
					}
				}
			}
			word = unescaped(word)
		}
	}
	if k := slices.IndexFunc(reads, func(r reading) bool { return r.word != "" }); k >= 0 {
		first := reads[k].word
		if !reads[k].quoted { // <password>V</password>: what the rule took ends where V does
			if piece != "" && strings.HasPrefix(first, piece) {
				first = piece
			}
			first = strings.Trim(first, edgeSigns)
		}
		first = first[len(userPartRe.FindString(first)):]
		if !slices.Contains(out, first) && plainValue(first) {
			out = append(out, plainMark+first)
		}
	}
	return out
}

func plainValue(word string) bool {
	n, low := utf8.RuneCountInString(word), lowerASCII(word)
	return 4 <= n && n <= mostLetters && !oneOf(word, 0, "$-/.") && (smallWordRe.MatchString(low) || notASCIIRe.MatchString(low) || onlyDigitsRe.MatchString(low)) && !plainRe.MatchString(low) && !eachDayRe.MatchString(low) &&
		!anyMarkRe.MatchString(word) && !(strings.Contains(word, "_") && !lowerCaseRe.MatchString(word) && nameRe.MatchString(low)) // not DB_PASSWORD
}

// wideSigns are the signs outside of ASCII, for a class of a pattern: “ … → ✔.
const wideSigns = `\x80-\xbf\xd7\xf7\x{2000}-\x{2bff}\x{3000}-\x{3004}\x{3008}-\x{3020}\x{e000}-\x{f8ff}\x{fe30}-\x{fe4f}\x{feff}-\x{ff0f}\x{ff1a}-\x{ff20}\x{ff3b}-\x{ff40}\x{ff5b}-\x{ff65}\x{fffd}\x{1f000}-\x{1ffff}`

// plainWords are the plain words that a hidden value holds, also in base64, to
// name them where they stand again. The layout does not tell which is the secret
// ("**Password:** V", "string = V"), so: the first word, each one behind a sign,
// and of those behind a blank the first three that are not ordinary; more are a
// sentence.
// behind: only what stands behind a user or a secret's name.
func plainWords(value string, behind bool) (out []string) {
	value = percentRe.ReplaceAllStringFunc(value[:forward(value, 0, longestValue)], func(m string) string { return fromHex(m[1:]) })
	value = colorWrittenRe.ReplaceAllString(value, " ")
	if behind {
		names := append(nameInsideRe.FindAllStringIndex(lowerASCII(value), -1), []int{len(value)})
		for i, name := range names[:len(names)-1] { // **User:** bob **Password:** V, that no rule hid on its own
			if rest := value[name[1]-1 : names[i+1][0]]; !anyMarkRe.MatchString(rest[:forward(rest, 0, 9)]) {
				words := plainWords(rest, false)
				out = append(out, words[:min(1, len(words))]...)
			}
		}
	}
	user, first, others := userFirstRe.MatchString(value), 0, 0
	for _, m := range inValueRe.FindAllStringSubmatchIndex(value, -1) {
		word, at := wideEndsRe.ReplaceAllString(value[m[2]:m[3]], ""), m[2]
		var words []string
		for _, part := range append([]string{word}, wideSignsRe.Split(word, -1)...) { // l’été, V—change it
			if plainValue(part) && !slices.Contains(words, part) {
				words = append(words, part)
			}
		}
		if len(words) == 0 || noValueNextRe.MatchString(value[m[1]:]) {
			continue
		}
		if first == 0 && !anyMarkRe.MatchString(value[:at]) {
			first = at + len(wordHereRe.FindString(value[at:]))
		}
		other := !ordinary(lowerASCII(words[0]))
		if other {
			others++
		}
		here := at < first || strings.Trim(value[m[0]:at], " \t\n([{<") != "" || other && others < 4
		if behind {
			here = user && oneOf(value, m[0], ":/")
		}
		for _, word := range words {
			if here {
				out = append(out, plainMark+word)
			}
		}
	}
	if words := strings.Trim(value, " \t\n\"'"); strings.Contains(words, " ") && wordsRe.MatchString(words) && slices.ContainsFunc(strings.Fields(words), func(word string) bool { return !ordinary(lowerASCII(word)) }) { // correct horse battery staple
		out = append(out, plainMark+words)
	}
	for _, word := range base64WordRe.FindAllString(value, -1) {
		if plain, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(word, "=")); err == nil && utf8.Valid(plain) {
			out = append(out, plainWords(string(plain), false)...)
		}
	}
	return out
}

// betweenGroups is what can stand between two groups of a key.
const betweenGroups = "(?:[ \t]*[,|+\u00b7\u2022][ \t]*[\"'`]?|[\"'`]?[ \t]*[,|+\u00b7\u2022]?[ \t]*[\"'`]|[ \t]{1,2})"

// grouped is a blank inside a key that is written in groups: while the rules
// run, the key is one word.
const grouped = "\ue004"

// keyRows are the keys in groups there: as a whole, and each group to name it.
func keyRows(text string) []string {
	rows := slices.DeleteFunc(keyRowRe.FindAllString(text, -1), func(row string) bool { return !strings.Contains(row, grouped) })
	for _, row := range rows {
		for _, group := range strings.Split(row, grouped) {
			if plainValue(group) {
				rows = append(rows, plainMark+group)
			}
		}
	}
	return rows
}

// keyPlaces is where each row of groups of one length stands that looks like a
// key: ABCD EF2H IJKL.
func keyPlaces(text string) (places [][2]int) {
	for _, row := range rowRe.FindAllStringIndex(text, -1) {
		groups := keyGroupRe.FindAllStringIndex(text[row[0]:row[1]], -1)
		long := func(i int) int { return groups[i][1] - groups[i][0] }
		for i := 0; i < len(groups); {
			first, size := i, long(i)
			another := func(i int) bool { // a word of small letters behind capitals: SETUP_KEY=ABCD EF2H IJKL acme
				return aSmallWordRe.MatchString(text[row[0]+groups[i][0]:row[0]+groups[i][1]]) && upperCaseRe.MatchString(text[row[0]+max(groups[first][0], groups[i][0]-30):row[0]+groups[i][0]])
			}
			for i < len(groups) && long(i) == size && !another(i) {
				i++
			}
			n := i - first
			if i == len(groups)-1 && long(i) < size && !another(i) { // the last one can be shorter
				i++
			}
			start, end := row[0]+groups[first][0], row[0]+groups[i-1][1]
			key, least := text[start:end], 4
			if valueHereRe.MatchString(text[backward(text, start, 9):start]) {
				least = 3
			}
			if 3 <= size && size <= 8 && notHexRe.MatchString(key) && (!(lowerCaseRe.MatchString(key) && upperCaseRe.MatchString(key)) || shuffled(strings.ReplaceAll(key, " ", ""))) &&
				madeGroups(strings.Fields(key)[:n], least) {
				places = append(places, [2]int{start, end})
			}
		}
	}
	return places
}

// joinGroups is the text with each key that is written in groups as one word, so
// that no rule hides a part of it. Not a row that holds a group like a word
// (username netops01) or a name (HOST DB01 PASS X7K2), or hangs on a sign
// (blue-fox-QA1 SRV DB1): a rule reads these word by word.
func joinGroups(text string) string {
	var b strings.Builder
	last := 0
	for _, at := range keyPlaces(text) {
		if key := text[at[0]:at[1]]; upperCaseRe.MatchString(key) && !slices.ContainsFunc(strings.Fields(key), wordishRe.MatchString) && !nameRe.MatchString(lowerASCII(key)) && !runsOnRe.MatchString(text[at[1]:]) && !oneOf(text, at[0]-1, "-._,/@#$%&!?+~\\") {
			b.WriteString(text[last:at[0]] + strings.ReplaceAll(key, " ", grouped))
			last = at[1]
		}
	}
	return b.String() + text[last:]
}

// madeGroups: no row of ordinary words, also behind one value (TOKEN=k7x2p
// serve start), of web1 web2 web3 or of 1px 2px 3px.
func madeGroups(groups []string, least int) bool {
	made, counted, mixed, upper := 0, true, false, true
	for _, group := range groups {
		is, _, _ := letterRuns(group)
		if mixed = mixed || is; !wordishRe.MatchString(group) {
			made++
		}
		counted = counted && countedRe.MatchString(group)
		upper = upper && !lowerCaseRe.MatchString(group)
	}
	return len(groups) >= least && made > 1 && (mixed || least == 3 && upper) && !counted
}

// leftBehind is what stands in the finished text and can be a part of a hidden
// value, or a key in groups that no rule hid.
func leftBehind(text string) (out []string) {
	for _, m := range groupsBehindRe.FindAllStringSubmatch(text, -1) {
		groups := keyGroupRe.FindAllString(m[1], -1)
		even, made := true, 0
		for i, group := range groups {
			even = even && (len(group) == len(groups[0]) || i == len(groups)-1 && len(group) < len(groups[0]))
			if !wordishRe.MatchString(group) && (len(groups) > 1 || !onlyDigitsRe.MatchString(group)) {
				made++
			}
		}
		if even && (made*2 >= len(groups) || len(groups) > 2) {
			out = append(out, plainMark+m[1])
		}
	}
	for _, m := range leftBehindRe.FindAllStringSubmatch(text, -1) {
		if slices.ContainsFunc(strings.Fields(m[1]), func(word string) bool { return !ordinary(lowerASCII(word)) }) {
			out = append(out, plainMark+m[1])
		}
	}
	for _, at := range keyPlaces(text) {
		if at[1]-at[0] > 13 {
			out = append(out, plainMark+text[at[0]:at[1]])
		}
	}
	return out
}

// inAddresses are the passwords of scheme://user:password@host, up to the last
// @ of the word.
func inAddresses(text string) (out []string) {
	for _, m := range inURLRe.FindAllStringSubmatch(text, -1) {
		if !hostPortRe.MatchString(m[1]) {
			out = append(out, wholeValues(m[1], 0, len(m[1]))...)
		}
	}
	return out
}
