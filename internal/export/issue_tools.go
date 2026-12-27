package export

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// toolTable is the table of everyday tools that take a password as an
// argument: a flag is read only for a tool that takes a password there (-p is
// a port for ssh and docker run, a parent folder for mkdir). One row: the
// names of the tools | words of which one must come before the flag |
// one-letter flags that may stand in the same word in front of the flag, curl
// -sSu | the flags. After a flag, * means that the value may also be glued to
// it (-pVALUE), + that it only can be, ~: that the value counts only with a
// ":" in it (user:password), and ~= that it is what follows the "="
// (key=value). @secret is a word that names a secret, its value is the next
// word; @pair is NAME=value, whatever the name. The Python CLI holds the same
// table.
const toolTable = `
redis-cli valkey-cli keydb-cli redis-benchmark valkey-benchmark iredis | | cx | -a
mongosh mongo mongodump mongorestore mongoexport mongoimport mongostat mongotop mongofiles | | | -p*
mysql mysqldump mysqladmin mysqlimport mysqlcheck mysqlshow mysqlpump mysqlbinlog mysqlslap mysqlsh mysql_upgrade mysql_secure_installation | | ABCEHNTVXbcfinoqrstvw | -p+
mysql-dump mysql-admin mysql-import mysql-check mysql-show mysql-pump mysql-binlog mysql-slap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb mariadbdump mariadbadmin mariadbimport mariadbcheck mariadbshow mariadbbinlog mariadbslap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb-dump mariadb-admin mariadb-import mariadb-check mariadb-show mariadb-binlog mariadb-slap mariadb-backup mariadb-upgrade mariabackup | | ABCEHNTVXbcfinoqrstvw | -p+
mycli mydumper myloader cqlsh cypher-shell beeline hdbsql rabbitmqadmin rdesktop | | | -p*
couchbase-cli cbq cbimport cbexport cbbackupmgr elasticsearch-users ncftp ncftpget ncftpput ncftpls | | | -p*
psexec psexec64 altool yt-dlp youtube-dl evil-winrm netexec nxc crackmapexec smbmap hydra | | | -p*
airflow | users | | -p*
cbc cbc-cat cbc-n1ql cbc-pillowfight | | | -p* -P*
kcadm kcadm.sh kcadm.bat | set-password credentials | | -p*
sqlcmd bcp mssql-cli tsql osql isql mosquitto_pub mosquitto_sub mosquitto_rr ipmitool p4 | | | -P*
nodetool plink pscp psftp putty | | | -pw
influx | | | -p -t
vsql kadmin | | | -w*
ldapsearch ldapadd ldapmodify ldapdelete ldapmodrdn ldapwhoami ldapcompare ldapexop | | cnvxLMZCAINQ | -w*
ldappasswd | | cnvxLMZCAINQ | -w* -s* -a*
snmpget snmpgetnext snmpwalk snmpbulkget snmpbulkwalk snmpset snmptrap | | | -A* -X* -c*
smbclient rpcclient smbget smbcacls | | | -U*~%
lftp | | | -u*~,
curl | | 0123469afgGiIjJklLMnNOpqRsSvVZ# | -u*~: -U*~: -b*~= -E*~: --cert~: --proxy-cert~: --oauth2-bearer
http https httpie xh xhs | | vhbdjfFSIqcm | -a*
hey | | | -a*~:
ab | | kqdSVlri | -A*~: -P*~:
ctr | | | -u*~: --user~:
docker podman nerdctl buildah skopeo helm oc az cf crane gcrane regctl cosign notation ibmcloud bx hub | login | | -p*
oras | | | -p*
az | sql mysql postgres mariadb | | -p*
skopeo podman buildah crictl | | | --creds~: --src-creds~: --dest-creds~: --screds~: --dcreds~:
kubectl oc kustomize | secret | | --from-literal~=
aws | put-parameter | | --value
az | keyvault | | --value
gh | secret | | -b* --body
glab | login | | -t*
glab | variable | | -v* --value
flyctl doctl vercel anaconda | | | -t
fly | deploy secrets apps status logs ssh auth machine machines launch | | -t
fly flyctl doppler supabase heroku | secrets config:set config:add | | @pair
vault | put write patch | | @pair
npm pnpm yarn | set | | @secret
aws git npm pnpm yarn poetry pip composer bundle gcloud az gh glab firebase cargo | configure config | | @secret
setx doppler | | | @secret
twine | upload | | -p*
poetry | publish | | -p*
uv | publish | | -p* -t*
conan | login user | | -p*
dotnet nuget | push | | -k
dotnet | source | | -p
zip | | 0123456789ADFSTXdefghjklmoqruvwyz@ | -P*
unzip | | CDKLMTUVWXZabcfjlnopqtuvz: | -P*
7z 7za 7zr 7zz 7zzs p7zip | | | -p+
rar unrar | | | -p+ -hp+
unar lsar | | | -p* -password
openssl | | | -k -K -hmac -psk
pdftotext pdfinfo pdfimages pdffonts pdftoppm pdftocairo pdftohtml pdftops pdfdetach | | | -opw -upw
pdftk | | | user_pw owner_pw input_pw
ssh-keygen | | q | -N* -P*
security | unlock-keychain create-keychain | | -p*
security | set-keychain-password | | -o* -p*
security | import export | | -P*
security | add-generic-password add-internet-password | | -w*
security | set-key-partition-list | | -k*
useradd usermod | | mMrNUo | -p*
xfreerdp wlfreerdp xfreerdp3 wlfreerdp3 | | | /p:+
signtool | | | /p -p
nmcli | | | password
swaks | | | -ap
sendemail | | | -xp
sshpass | | veV | -p*
`

type toolFlag struct {
	pattern         *regexp.Regexp // at the start of a word
	flag, mode, sep string
}

type passwordTool struct {
	row          int
	names, needs []string
	flags        []toolFlag
}

var passwordTools = func() map[string][]*passwordTool {
	tools := map[string][]*passwordTool{}
	named := map[string]string{
		"@secret": `(?:[^-="'<][^="' \t\n<]{0,100})?(?:` + secretWords + `[^="' \t\n<]*|[_-]` + ci("key") + "|" + ci("oauth") + `[^="' \t\n<]*|_auth)$`,
		"@pair":   `[A-Za-z_][A-Za-z0-9_.-]{0,100}=`,
	}
	oneLetter := regexp.MustCompile(`^-[A-Za-z]$`)
	for row, line := range strings.Split(strings.TrimSpace(toolTable), "\n") {
		parts := strings.Split(line, "|")
		tool := &passwordTool{row: row, names: strings.Fields(parts[0]), needs: strings.Fields(parts[1])}
		letters := strings.TrimSpace(parts[2])
		for _, flag := range strings.Fields(parts[3]) {
			flag, sep, _ := strings.Cut(flag, "~")
			mode := ""
			if flag == "@pair" {
				mode = "*"
			} else if strings.HasSuffix(flag, "*") || strings.HasSuffix(flag, "+") {
				flag, mode = flag[:len(flag)-1], flag[len(flag)-1:]
			}
			pattern := regexp.QuoteMeta(flag)
			if named[flag] != "" {
				pattern = named[flag]
			} else if letters != "" && oneLetter.MatchString(flag) {
				pattern = "-[" + letters + "]*" + flag[1:]
			}
			tool.flags = append(tool.flags, toolFlag{regexp.MustCompile("^(?:" + pattern + ")"), flag, mode, sep})
		}
		for _, name := range tool.names {
			tools[name] = append(tools[name], tool)
		}
	}
	return tools
}()

const (
	itemGap = `(?:[ \t\n]|\\{1,8}[nrt])*`
	keyName = `\\{0,8}["'][A-Za-z_]{1,30}\\{0,8}["']` + itemGap + ":" + itemGap
	onePort = `(?:[0-9]{1,5}(?:-[0-9]{1,5})?|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?)`
	// A word of more pieces than this is read to the end of its line, so that
	// overlapping words stay cheap.
	mostSteps = 40
	longest   = 300 // how far the end of a string like '\'' is looked for
)

var (
	runRe = regexp.MustCompile(`[A-Za-z0-9_.-]+`) // a whole run: the name does not sit inside another word
	// The letters in front of a name may belong to a line end or a color code
	// that is written out: \nredis-cli, \u001b[1mredis-cli.
	writtenBeforeRe = regexp.MustCompile(`^(?:[nrt]-?|[0-9]{1,3}m)`)
	// Between two words: blanks and line continuations (\ at a line end, a
	// backtick in PowerShell, ^ in cmd), also written out as in a JSON text,
	// where \ and a line end are three backslashes and an n (six in a JSON text
	// inside another).
	betweenRe        = regexp.MustCompile("^(?:[ \\t]|[\\\\`^]\\n|(?:\\\\{3}|\\\\{6})(?:r\\\\{1,2})?n)*")
	betweenWrittenRe = regexp.MustCompile("^(?:[ \\t]|[\\\\`^]\\n|(?:\\\\{3}|\\\\{6}|[`^]\\\\{1,2})(?:r\\\\{1,2})?n|\\\\{1,8}t)*")
	// From one item of a list to the next. "command": "redis-cli", "args": ["-a", "value"] is one list too.
	toItemRe     = regexp.MustCompile(`^` + itemGap + `(?:[,:]` + itemGap + `(?:` + keyName + `\[` + itemGap + `\]` + itemGap + `,` + itemGap + `){0,9}(?:` + keyName + `)?|\]` + itemGap + `,` + itemGap + keyName + `|\][ \t]*\n[ \t]*args:[ \t]*|\)[ \t\n]*\.args?\([ \t\n&]*)(?:\[` + itemGap + `)?`)
	toYAMLItemRe = regexp.MustCompile(`^[ \t]*(?:\n|\\{1,8}n)(?:[ \t]*args:[ \t]*\n)?[ \t]*-[ \t]+`)                                                                                    // Kubernetes: command: and args: are one list
	foldedRe     = regexp.MustCompile(`(:[ \t]*>[-+0-9]{0,2}[ \t]*\n)([ \t]+[^\n]*(?:\n[ \t]+[^\n]*)*)`)                                                                                // YAML: the lines under "command: >" are one
	argsFirstRe  = regexp.MustCompile(`["']args["'][ \t\n]*:[ \t\n]*\[[ \t\n]*([^\[\]]*)\][ \t\n]*,[ \t\n]*["']command["'][ \t\n]*:[ \t\n]*["'](?:[^"' \t\n]*/)?([A-Za-z0-9_.-]+)["']`) // {"args": [...], "command": "mysql"}
	yamlItemRe   = regexp.MustCompile(`^(?:[^ \t\n\\]|\\+[^n\n\\])+(?:[ \t]+(?:[^ \t\n\\]|\\+[^n\n\\])+)*`)
	opensRe      = regexp.MustCompile(`^[A-Za-z$]{0,2}(\\{0,8})(["'])`) // with a prefix, as in f"..." and b'...'
	closesRe     = regexp.MustCompile(`^(?:\\{0,8}["'])+`)
	nextFieldRe  = regexp.MustCompile(`^[)\]} \t]*[,:]`)
	// A single quote written inside single quotes: '\'' and '"'"', which open
	// and close a string of the inner command.
	anyQuoteRe     = regexp.MustCompile(`\\*["']`)
	innerQuoteRe   = regexp.MustCompile(`^(?:'\\{1,8}''|'\\{0,8}"'\\{0,8}"')`)
	otherQuotesRe  = regexp.MustCompile(`^(?:'"[^"\\\n]*"'|"'[^'\n]*'")`) // -p'"value"', where the outer string stops for a moment
	plainItemsRe   = regexp.MustCompile(`^,[ \t]*`)
	longDoubleRe   = regexp.MustCompile(`^"(?:[^"\\]|\\[\s\S]){0,1000}"`) // over more than one line
	longSingleRe   = regexp.MustCompile(`^'[^']{0,1000}'`)
	substitutionRe = regexp.MustCompile(`^\$\([^()\n]*(?:\([^()\n]*\)[^()\n]*)*\)`)
	backticksCmdRe = regexp.MustCompile("^`[^`\\n]*`")
	urlPartRe      = regexp.MustCompile(`^&[A-Za-z0-9_.-]{1,40}=`) // the & of a URL that is not in quotes
	groupRe        = regexp.MustCompile(`^(?:\[[^\[\]\n]*(?:\[[^\[\]\n]*\][^\[\]\n]*)*\]|\([^()\n]*(?:\([^()\n]*\)[^()\n]*)*\)|\{[^{}\n]*(?:\{[^{}\n]*\}[^{}\n]*)*\})`)
	bareItemRe     = regexp.MustCompile(`^(?:` + markers + `|[^ \t\n,:{}()\[\]"'\\])+`)
	markerHereRe   = regexp.MustCompile(`^` + markers)
	portsRe        = regexp.MustCompile(`^(?:[0-9.]{1,15}:|\[[0-9A-Fa-f:]{2,40}\]:)?` + onePort + `?:` + onePort + `(?:/[a-z]{3,4})?$`) // -p 8080:80
	portRe         = regexp.MustCompile(`^[0-9]{1,5}$`)
	runsStringRe   = regexp.MustCompile(`^-[a-z]{0,3}c$`) // sh -c "...": another command
	listEnds       = []string{"&&", "||", ";", "|", "&"}
)

func lineEnd(text string, at int) int {
	if i := strings.IndexByte(text[at:], '\n'); i >= 0 {
		return at + i
	}
	return len(text)
}

// oneOf: the byte at i is one of set; false at the end of the text.
func oneOf(text string, i int, set string) bool {
	return i >= 0 && i < len(text) && strings.IndexByte(set, text[i]) >= 0
}

// stringEnd is where the string that opens at at ends, on the same line; -1
// when it stays open. Its quotes may be escaped, as in a JSON text: then it
// ends at the next quote with as many backslashes.
// shell: a backslash means nothing between single quotes.
func stringEnd(text string, at, slashes int, quote byte, shell bool) int {
	if slashes == 0 && shell && quote == '\'' {
		closing := func(from int) int {
			if i := strings.IndexAny(text[from:], "'\n"); i >= 0 && text[from+i] == '\'' {
				return from + i + 1
			}
			return -1
		}
		end := closing(at + 1)
		for more := 0; more < 20 && oneOf(text, end, `\`); more++ { // 'it'\''s' is one word
			next := end
			for oneOf(text, next, `\`) {
				next++
			}
			if next-end > 8 || !strings.HasPrefix(text[next:], "''") {
				break
			}
			if next = closing(next + 2); next < 0 {
				break
			}
			end = next
		}
		return end
	}
	if slashes == 0 {
		for i := at + 1; i < len(text) && text[i] != '\n'; i++ {
			if text[i] == quote {
				return i + 1
			}
			if text[i] == '\\' {
				if i++; oneOf(text, i, "\n") {
					return -1
				}
			}
		}
		return -1
	}
	end := lineEnd(text, at)
	at += slashes + 1
	start := at
	for {
		i := strings.IndexByte(text[at:end], quote)
		if i < 0 {
			return -1
		}
		at += i
		first := at
		for first > start && text[first-1] == '\\' {
			first--
		}
		if at-first == slashes {
			return at + 1
		}
		at++
	}
}

// aWord is one word of a command: where it ends, and where the next one
// starts (-1 = there is none).
type aWord struct{ end, next int }

var noWord = aWord{-1, -1}

// shellWord reads the word at at; noWord at the end of the command. inside:
// the quotes of the strings that the command stands in, each between blanks,
// where a line end may be written out ("": there are none, "?": not known). A
// quote that closes that string ends the word only: in "$(cat "a b")" and
// "..." + x + "..." the command goes on behind it.
func shellWord(text string, at int, inside string) aWord {
	i, afterString, end := at, false, lineEnd(text, at)
scan:
	for steps := 1; i < len(text); steps++ {
		if steps > mostSteps {
			return aWord{max(i, end), -1}
		}
		fresh, slashes := afterString, 0
		afterString = false
		switch c := text[i]; {
		case strings.IndexByte(" \t\n;|&", c) >= 0:
			if i == at && strings.HasPrefix(text[i:], "&>") {
				i += 2
				continue
			}
			m := urlPartRe.FindStringIndex(text[i:])
			if i == at || m == nil {
				break scan
			}
			i += m[1]
			continue
		case c == ',' && fresh && oneOf(text, i+1, ` "'`):
			break scan // 'a', 'b'
		case c == '$' || c == '`':
			var m []int
			if c == '$' {
				m = substitutionRe.FindStringIndex(text[i:])
			} else if i == at || text[i-1] == '=' {
				m = backticksCmdRe.FindStringIndex(text[i:])
			}
			if m != nil {
				i += m[1]
			} else {
				i++
			}
			continue
		case c == '<':
			if m := markerHereRe.FindStringIndex(text[i:]); m != nil {
				i += m[1]
			} else if oneOf(text, i+1, "&") {
				i += 2
			} else {
				i++
			}
			continue
		case c == '\\':
			for oneOf(text, i+slashes, `\`) {
				slashes++
			}
			if slashes > 8 || !oneOf(text, i+slashes, `"'`) {
				if ((slashes == 3 || slashes == 6) && oneOf(text, i+slashes, "nr")) || (inside != "" && slashes <= 8 && oneOf(text, i+slashes, "nrt")) {
					break scan
				}
				if slashes%2 == 1 && oneOf(text, i+slashes, "\n") {
					i += slashes - 1 // a line continuation ends the word
					break scan
				}
				// An odd one takes the next character with it, and so do two before a blank in a JSON text.
				if slashes%2 == 1 || (inside != "" && slashes == 2 && oneOf(text, i+2, " ")) {
					slashes++
				}
				i = min(len(text), i+slashes)
				continue
			}
		case c != '"' && c != '\'':
			for i++; i < len(text) && !oneOf(text, i, " \t\n;|&<$`\\\"'"); i++ {
			}
			if text[i-1] == '>' && oneOf(text, i, "&|") {
				i++ // 2>&1 is not the end of the command
			}
			continue
		}
		// A quote: it opens a string, or it closes the one that the whole command stands in.
		after := i + slashes + 1
		starts := i == at || text[i-1] == '='
		if m := innerQuoteRe.FindStringIndex(text[i:min(i+30, len(text))]); m != nil {
			after = i + m[1]
			end := max(after, end)
			if j := strings.Index(text[after:min(end, forward(text, after, longest))], text[i:after]); j >= 0 {
				i = after + j + m[1]
			} else if starts {
				i = end
			} else {
				i = after
			}
			afterString = true
			continue
		}
		if !starts && oneOf(text, i+1, `"'`) {
			if m := otherQuotesRe.FindStringIndex(text[i:]); m != nil {
				i, afterString = i+m[1], true
				continue
			}
		}
		if !starts && (inside == "?" || strings.Contains(inside, " "+text[i:after]+" ") || stringEnd(text, i, slashes, text[after-1], true) < 0) {
			if after == len(text) || oneOf(text, after, " \t\n,;|&)]}") || (inside != "" && oneOf(text, after, `\`)) {
				break
			}
			if oneOf(text, after, `"'`) && !(fresh || oneOf(text, i-1, "$:,%") || oneOf(text, after+1, text[after-1:after])) {
				break
			}
		}
		end := stringEnd(text, i, slashes, text[after-1], true)
		if end < 0 && starts && slashes == 0 {
			long := longSingleRe
			if text[i] == '"' {
				long = longDoubleRe
			}
			if m := long.FindStringIndex(text[i:]); m != nil {
				end = i + m[1]
			}
		}
		if end < 0 {
			end = after
			if starts {
				end = lineEnd(text, i) // when in doubt, the rest of the line
			}
		}
		i, afterString = end, true
	}
	if i == at {
		return noWord
	}
	next := i
	if m := closesRe.FindStringIndex(text[i:]); m != nil {
		next += m[1]
		if nextFieldRe.MatchString(text[next:]) {
			return aWord{i, -1}
		}
	} else if oneOf(text, i, ",") {
		next++
	}
	next += betweenWords(inside).FindStringIndex(text[next:])[1]
	if next > i {
		return aWord{i, next}
	}
	return aWord{i, -1}
}

func betweenWords(inside string) *regexp.Regexp {
	if inside != "" {
		return betweenWrittenRe
	}
	return betweenRe
}

// listItem reads the item at at of a list of arguments: ["redis-cli", "-h",
// cfg["host"], "-a", "value"]. An item is a string or an expression.
func listItem(text string, at int) aWord {
	end := at
	for i, steps := at, 1; ; end, steps = i, steps+1 {
		if steps > mostSteps {
			return aWord{lineEnd(text, at), -1}
		}
		for oneOf(text, i, " \t") {
			i++
		}
		if m := opensRe.FindStringSubmatchIndex(text[i:]); m != nil {
			i = stringEnd(text, i+m[2], m[3]-m[2], text[i+m[4]], false)
			if i < 0 {
				return aWord{lineEnd(text, at), -1}
			}
		} else if m := bareItemRe.FindStringIndex(text[i:]); m != nil {
			i += m[1]
		} else if m := groupRe.FindStringIndex(text[i:]); m != nil {
			i += m[1]
		} else {
			break
		}
	}
	return nextItem(text, at, end, toItemRe)
}

// yamlItem reads one of a list with one argument on a line: - redis-cli, - -a, - value.
func yamlItem(text string, at int) aWord {
	m := yamlItemRe.FindStringIndex(text[at:])
	if m == nil {
		return noWord
	}
	return nextItem(text, at, at+m[1], toYAMLItemRe)
}

func nextItem(text string, at, end int, gap *regexp.Regexp) aWord {
	if end == at {
		return noWord
	}
	if m := gap.FindStringIndex(text[end:]); m != nil {
		return aWord{end, end + m[1]}
	}
	return aWord{end, -1}
}

func unquoted(text string, start, end int) (int, int) {
	m := opensRe.FindStringSubmatchIndex(text[start:])
	if m == nil || start+m[1] > end {
		return start, end
	}
	quote := text[start+m[2] : start+m[1]]
	start += m[1]
	if end-len(quote) >= start && strings.HasSuffix(text[start:end], quote) {
		end -= len(quote)
	}
	return start, end
}

// passwordFlag finds the tool's flag in a word, and where the value starts in
// it: -1 when it is the next word.
func (tool *passwordTool) passwordFlag(word string) (found *toolFlag, cut int) {
	if word == "-password" && !slices.ContainsFunc(tool.flags, func(f toolFlag) bool { return f.flag == word }) {
		return nil, 0 // masked by its name
	}
	for i := range tool.flags {
		f := &tool.flags[i]
		m := f.pattern.FindStringIndex(word)
		if m == nil {
			continue
		}
		rest := word[m[1]:]
		if rest == "" {
			if f.mode != "+" {
				return f, -1
			}
		} else if (f.mode != "" || rest[0] == '=') && strings.Contains(strings.TrimPrefix(rest, "="), f.sep) {
			if rest[0] == '=' {
				return f, m[1] + 1
			}
			return f, m[1]
		}
	}
	return nil, 0
}

type wordForm int

const (
	shellForm wordForm = iota
	listForm
	yamlForm
)

type wordKey struct {
	form   wordForm
	inside string
	at     int
}

type visitKey struct {
	row        int
	met, plain bool
	word       wordKey
}

// toolScan holds what is known of one text while its commands are read.
type toolScan struct {
	text  string
	words map[wordKey]aWord
	seen  map[visitKey]bool
	spans [][2]int
}

func (s *toolScan) read(key wordKey) aWord {
	if key.at < 0 {
		return noWord
	}
	w, ok := s.words[key]
	if !ok {
		switch key.form {
		case listForm:
			w = listItem(s.text, key.at)
		case yamlForm:
			w = yamlItem(s.text, key.at)
		default:
			w = shellWord(s.text, key.at, key.inside)
		}
		s.words[key] = w
	}
	return w
}

type reading struct {
	at  wordKey
	met bool // the word that must come first has been read
}

// command collects where the passwords of one command are; at is the first
// word after the tool's name. A string that may hold flags of the same command
// ("mysql " + " -pvalue", -ArgumentList "-uroot -pvalue") is read too.
func (s *toolScan) command(tool *passwordTool, at wordKey) {
	for more := []reading{{at, len(tool.needs) == 0}}; len(more) > 0; {
		last := more[len(more)-1]
		more = append(more[:len(more)-1], s.readWords(tool, last)...)
	}
}

func (s *toolScan) readWords(tool *passwordTool, from reading) (more []reading) {
	text, at, met, plain, before := s.text, from.at, from.met, true, ""
	for at.at >= 0 {
		// Two readings that meet at a word in the same state go on the same way.
		key := visitKey{tool.row, met, plain, at}
		found := s.read(at)
		if s.seen[key] || found.end < 0 {
			return more
		}
		s.seen[key] = true
		foundAt := at
		start, stop := unquoted(text, at.at, found.end)
		word := text[start:stop]
		if slices.Contains(listEnds, word) || (word == "mkdir" && !strings.HasPrefix(before, "-")) {
			return more // another command; docker exec mongo mkdir -p /data
		}
		at.at = found.next
		following := at.at
		value := s.read(at)
		var flag *toolFlag
		cut := 0
		if met {
			flag, cut = tool.passwordFlag(word)
		}
		if met && flag == nil && value.end >= 0 && following > found.end && oneOf(text, following-1, `"'`) && !oneOf(text, following, ")]}") {
			for i := range tool.flags {
				if f := tool.flags[i]; f.flag == word && f.mode == "+" {
					flag, cut = &toolFlag{flag: f.flag}, -1 // -p'\"value\"', a quote between the flag and its value
					break
				}
			}
		}
		if port, glued := strings.CutPrefix(word, "-port="); plain && ((glued && portRe.MatchString(port)) ||
			(word == "-port" && value.end >= 0 && portRe.MatchString(text[following:value.end]))) {
			flag = nil // connecting to mysql server -port 3306
		}
		if !met {
			if word == "exec" && slices.Contains(tool.needs, "login") {
				return more // docker exec c login -p root: `login` is a program in the container
			}
			met = slices.Contains(tool.needs, word)
		} else if flag == nil && tool.names[0] == "sshpass" && !strings.HasPrefix(word, "-") && !slices.Contains([]string{"-P", "-f", "-d"}, before) {
			return more // the command that sshpass starts
		}
		last := before
		plain, before = plain && !strings.HasPrefix(word, "-"), word
		if flag == nil {
			inner := strings.TrimLeft(word, " \t")
			if at.form != yamlForm && start > foundAt.at && !runsStringRe.MatchString(last) &&
				(len(inner) < len(word) || strings.Contains(word, " -") || (strings.HasPrefix(word, "-") && strings.Contains(word, " "))) {
				foundAt.at = stop - len(inner)
				if foundAt.inside == "" && foundAt.form == listForm {
					foundAt.inside = "?"
				}
				foundAt.form = shellForm
				more = append(more, reading{foundAt, met})
			}
			continue
		}
		if cut >= 0 {
			if flag.sep == "=" {
				cut += strings.Index(word[cut:], "=") + 1
			}
			if flag.flag != "-p" || !portsRe.MatchString(word[cut:]) {
				s.spans = append(s.spans, [2]int{start + cut, stop})
			}
		} else if value.end >= 0 && (!oneOf(text, following, "<>") || markerHereRe.MatchString(text[following:])) {
			start, stop = unquoted(text, following, value.end)
			word = text[start:stop]
			if flag.flag == "@secret" && strings.HasPrefix(word, "--") {
				continue // aws configure get aws_secret_access_key --profile x
			}
			if i := strings.Index(word, "="); flag.sep == "=" && i >= 0 {
				s.spans = append(s.spans, [2]int{start + i + 1, stop})
			} else if strings.Contains(word, flag.sep) && !(flag.flag == "-p" && portsRe.MatchString(word)) {
				s.spans = append(s.spans, [2]int{following, value.end})
			}
			if !strings.HasPrefix(word, "-") { // a value that looks like a flag is masked, and read as a flag too
				before, at.at = "", value.next
			}
		}
	}
	return more
}

// maskTools masks the password argument of the tools in toolTable, on a
// command line, in a command inside a string and in a list of arguments. Every
// name is read on its own, so a value read too far never hides the next
// command.
func (k *masker) maskTools(text string) string {
	spans := toolPlaces(text)
	plain, starts := asciiCopy(text)
	if alone := strings.ReplaceAll(linesAlone(plain), "\x02", " "); alone != plain {
		spans = append(spans, inText(toolPlaces(alone), starts)...)
	}
	return k.hide(text, spans, secretMarker)
}

func toolPlaces(text string) [][2]int {
	folded := text
	if strings.Contains(text, ">") {
		b := []byte(text)
		for _, m := range foldedRe.FindAllStringSubmatchIndex(text, -1) {
			for i := m[4]; i < m[5]; i++ {
				if b[i] == '\n' {
					b[i] = ' '
				}
			}
		}
		folded = string(b)
	}
	return toolSpans(folded)
}

func toolSpans(text string) [][2]int {
	s := toolScan{text: text, words: map[wordKey]aWord{}, seen: map[visitKey]bool{}}
	start, end, quote := 0, -1, -1 // of the line, and its first quote
	opened, readTo := " ", 0       // the quotes that are open there
	for _, run := range runRe.FindAllStringIndex(text, -1) {
		if !oneOf(text, run[1], " \t\n\\\"'`^,") {
			continue
		}
		name, atLineStart := strings.ToLower(text[run[0]:run[1]]), run[0] == 0 || text[run[0]-1] == '\n'
		if atLineStart {
			name = strings.TrimPrefix(name, "-") // a line that a diff takes away
		}
		name = strings.TrimSuffix(name, ".exe")
		tools := passwordTools[name]
		if tools == nil && !atLineStart && oneOf(text, run[0]-1, `\[;`) {
			tools = passwordTools[name[len(writtenBeforeRe.FindString(name)):]]
		}
		if tools == nil {
			continue
		}
		if run[0] > end {
			end = lineEnd(text, run[1])
			start = strings.LastIndexByte(text[:run[0]], '\n') + 1
			quote = end
			if i := strings.IndexAny(text[start:end], `"'`); i >= 0 {
				quote = start + i
			}
			opened, readTo = " ", start
		}
		for _, sign := range anyQuoteRe.FindAllString(text[readTo:run[0]], -1) {
			sign = " " + sign + " "
			if i := strings.Index(opened, sign); i >= 0 {
				opened = opened[:i+1]
			} else {
				opened += sign[1:]
			}
		}
		readTo = run[0]
		at := wordKey{at: run[1]}
		if quote < run[0] {
			at.inside = opened
		}
		if m := opensRe.FindStringSubmatchIndex(text[at.at:]); m != nil && m[2] == 0 {
			at.at += m[1]
			if gap := toItemRe.FindStringIndex(text[at.at:]); gap != nil {
				at.form = listForm
				at.at += gap[1]
			}
		}
		if m := plainItemsRe.FindStringIndex(text[at.at:]); m != nil && inList(text[max(start, backward(text, run[0], 200)):run[0]]) {
			at.form = listForm // [redis-cli, -a, value]
			at.at += m[1]
		}
		if m := toYAMLItemRe.FindStringIndex(text[at.at:]); m != nil && at.form == shellForm {
			at.form = yamlForm
			at.at += m[1]
		}
		if at.form == shellForm {
			gap := betweenWords(at.inside).FindStringIndex(text[at.at:])[1]
			if gap == 0 {
				continue
			}
			at.at += gap
		}
		for _, tool := range tools {
			s.command(tool, at)
		}
	}
	for _, m := range argsFirstRe.FindAllStringSubmatchIndex(text, -1) {
		for _, tool := range passwordTools[strings.ToLower(text[m[4]:m[5]])] {
			s.command(tool, wordKey{form: listForm, inside: "?", at: m[2]})
		}
	}
	return s.spans
}

func inList(text string) bool {
	return strings.LastIndexByte(text, '[') > strings.LastIndexByte(text, ']')
}

// forward and backward: n characters from at.
func forward(text string, at, n int) int {
	for ; n > 0 && at < len(text); n-- {
		_, size := utf8.DecodeRuneInString(text[at:])
		at += size
	}
	return at
}

func backward(text string, at, n int) int {
	for ; n > 0 && at > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(text[:at])
		at -= size
	}
	return at
}

// hide puts a marker for each span; overlapping spans get one. What is a
// marker already stays. No marker: one character, while the rules run.
func (k *masker) hide(text string, spans [][2]int, marker string) string {
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	var b strings.Builder
	last := 0
	for i := 0; i < len(spans); {
		start, stop := spans[i][0], spans[i][1]
		for ; i < len(spans) && spans[i][0] <= stop; i++ {
			k.take(text, spans[i][0], spans[i][1])
			stop = max(stop, spans[i][1])
		}
		if start == stop || maskedAlreadyRe.MatchString(text[start:stop]) {
			continue
		}
		b.WriteString(text[last:start])
		switch {
		case marker != "":
			b.WriteString(marker)
		case oneOf(text, start, `"'`):
			b.WriteString(hidden)
		case oneOf(text, start, `\`):
			b.WriteString(hiddenEscaped)
		default:
			b.WriteString(hiddenBare)
		}
		last = stop
	}
	b.WriteString(text[last:])
	return b.String()
}
