package export

import (
	"regexp"
	"slices"
	"strings"
)

// toolTable is the table of everyday tools that take a password as an
// argument: a flag is read only for a tool that takes a password there (-p is
// a port for ssh and docker run, a parent folder for mkdir). One row: the
// names of the tools | words of which one must come before the flag |
// one-letter flags that may stand in the same word in front of the flag, curl
// -sSu | the flags. After a flag, * means that the value may also be glued to
// it (-pVALUE), + that it only can be, ~: that the value counts only with a
// ":" in it (user:password), and ~= that it is what follows the "="
// (key=value). The Python CLI holds the same table.
const toolTable = `
redis-cli valkey-cli keydb-cli redis-benchmark valkey-benchmark iredis | | | -a
mongosh mongo mongodump mongorestore mongoexport mongoimport mongostat mongotop mongofiles | | | -p*
mysql mysqldump mysqladmin mysqlimport mysqlcheck mysqlshow mysqlpump mysqlbinlog mysqlslap mysqlsh | | ABCEHNTVXbcfinoqrstvw | -p+
mysql-dump mysql-admin mysql-import mysql-check mysql-show mysql-pump mysql-binlog mysql-slap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb mariadbdump mariadbadmin mariadbimport mariadbcheck mariadbshow mariadbbinlog mariadbslap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb-dump mariadb-admin mariadb-import mariadb-check mariadb-show mariadb-binlog mariadb-slap mariadb-backup | | ABCEHNTVXbcfinoqrstvw | -p+
mycli mydumper myloader cqlsh cypher-shell beeline hdbsql rabbitmqadmin rdesktop | | | -p*
couchbase-cli cbq cbc cbimport cbexport cbbackupmgr elasticsearch-users ncftp ncftpget ncftpput ncftpls psexec | | | -p*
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
http https httpie xh xhs | | | -a*
hey | | | -a*~:
ab | | | -A*~: -P*~:
ctr | | | -u*~: --user~:
docker podman nerdctl buildah skopeo helm oc az cf crane gcrane regctl cosign notation ibmcloud bx | login | | -p*
oras | | | -p*
az | sql mysql postgres mariadb | | -p*
skopeo podman buildah | | | --creds~: --src-creds~: --dest-creds~:
kubectl oc | secret | | --from-literal~=
aws | put-parameter | | --value
gh | secret | | -b* --body
glab | login | | -t*
glab | variable | | -v* --value
flyctl doctl vercel anaconda | | | -t
twine | upload | | -p*
poetry | publish | | -p*
uv | publish | | -p* -t*
conan | login user | | -p
dotnet nuget | push | | -k
dotnet | source | | -p
zip | | 0123456789ADFSTXdefghjklmoqruvwyz@ | -P*
unzip | | CDKLMTUVWXZabcfjlnopqtuvz: | -P*
7z 7za 7zr 7zz 7zzs p7zip | | | -p+
rar unrar | | | -p+ -hp+
unar lsar | | | -p* -password
openssl | | | -k -K
pdftotext pdfinfo pdfimages pdffonts pdftoppm pdftocairo pdftohtml pdftops pdfdetach | | | -opw -upw
pdftk | | | user_pw owner_pw input_pw
ssh-keygen | | q | -N* -P*
security | unlock-keychain create-keychain | | -p*
security | import export | | -P*
security | add-generic-password add-internet-password | | -w*
security | set-key-partition-list | | -k*
useradd usermod | | mMrNUo | -p*
xfreerdp wlfreerdp | | | /p:+
nmcli | | | password
swaks | | | -ap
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
	oneLetter := regexp.MustCompile(`^-[A-Za-z]$`)
	for row, line := range strings.Split(strings.TrimSpace(toolTable), "\n") {
		parts := strings.Split(line, "|")
		tool := &passwordTool{row: row, names: strings.Fields(parts[0]), needs: strings.Fields(parts[1])}
		letters := strings.TrimSpace(parts[2])
		for _, flag := range strings.Fields(parts[3]) {
			flag, sep, _ := strings.Cut(flag, "~")
			mode := ""
			if strings.HasSuffix(flag, "*") || strings.HasSuffix(flag, "+") {
				flag, mode = flag[:len(flag)-1], flag[len(flag)-1:]
			}
			pattern := regexp.QuoteMeta(flag)
			if letters != "" && oneLetter.MatchString(flag) {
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

const itemGap = `(?:[ \t\n]|\\{1,8}[nrt])*`

var (
	runRe = regexp.MustCompile(`[A-Za-z0-9_.-]+`) // a whole run: the name does not sit inside another word
	// Between two words: blanks and line continuations (\ at a line end, a
	// backtick in PowerShell, ^ in cmd), also written out as in a JSON text,
	// where \ and a line end are three backslashes and an n (six in a JSON text
	// inside another).
	betweenRe        = regexp.MustCompile("^(?:[ \\t]|[\\\\`^]\\n|\\\\{3}n|\\\\{6}n)*")
	betweenWrittenRe = regexp.MustCompile("^(?:[ \\t]|[\\\\`^]\\n|\\\\{3}n|\\\\{6}n|\\\\{1,8}t)*")
	// From one item of a list to the next. "command": "redis-cli", "args": ["-a", "value"] is one list too.
	toItemRe      = regexp.MustCompile(`^` + itemGap + `[,:]` + itemGap + `(?:\[` + itemGap + `)?`)
	opensRe       = regexp.MustCompile(`^[bBuU]?(\\{0,8})(["'])`)
	doubleRe      = regexp.MustCompile(`^"(?:[^"\\\n]|\\[^\n])*"`)
	singleRe      = regexp.MustCompile(`^'(?:[^'\\\n]|\\[^\n])*'`)
	shellSingleRe = regexp.MustCompile(`^'[^'\n]*'(?:\\{1,8}''[^'\n]*')*`) // 'it'\''s' is one word
	bareItemRe    = regexp.MustCompile(`^(?:` + markers + `|[^ \t\n,:{}\[\]"'\\])+`)
	markerHereRe  = regexp.MustCompile(`^` + markers)
	portsRe       = regexp.MustCompile(`^(?:[0-9.]{1,15}:)?[0-9]{1,5}(?:-[0-9]{1,5})?:[0-9]{1,5}(?:-[0-9]{1,5})?(?:/[a-z]{3,4})?$`) // -p 8080:80
	portRe        = regexp.MustCompile(`^[0-9]{1,5}$`)
	otherCommands = []string{"mkdir", "ssh", "scp", "psql", "pg_dump", "nc", "ps"} // after a container's name: docker exec mongo mkdir -p /data
	listEnds      = []string{"&&", "||", ";", "|", "&"}
)

func lineEnd(text string, at int) int {
	if i := strings.IndexByte(text[at:], '\n'); i >= 0 {
		return at + i
	}
	return len(text)
}

// oneOf: the byte at i is one of set; false at the end of the text.
func oneOf(text string, i int, set string) bool {
	return i < len(text) && strings.IndexByte(set, text[i]) >= 0
}

// stringEnd is where the string that opens at at ends, on the same line; -1
// when it stays open. Its quotes may be escaped, as in a JSON text: then it
// ends at the next quote with as many backslashes.
func stringEnd(text string, at, slashes int, quote byte, single *regexp.Regexp) int {
	if slashes == 0 {
		re := single
		if quote == '"' {
			re = doubleRe
		}
		if m := re.FindStringIndex(text[at:]); m != nil {
			return at + m[1]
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
// the command stands inside a string, where a line end may be written out.
func shellWord(text string, at int, inside bool) aWord {
	i, afterString := at, false
scan:
	for i < len(text) {
		slashes := 0
		switch c := text[i]; {
		case strings.IndexByte(" \t\n;|&", c) >= 0:
			break scan
		case c == '<':
			if m := markerHereRe.FindStringIndex(text[i:]); m != nil {
				i += m[1]
			} else if oneOf(text, i+1, "&") {
				i += 2
			} else {
				i++
			}
			afterString = false
			continue
		case c == '\\':
			for oneOf(text, i+slashes, `\`) {
				slashes++
			}
			if slashes > 8 || !oneOf(text, i+slashes, `"'`) {
				if inside && slashes <= 8 && oneOf(text, i+slashes, "nrt") {
					break scan
				}
				if slashes%2 == 1 && oneOf(text, i+slashes, "\n") {
					i += slashes - 1 // a line continuation ends the word
					break scan
				}
				i = min(len(text), i+slashes+slashes%2) // an odd one takes the next character with it
				afterString = false
				continue
			}
		case c != '"' && c != '\'':
			for i++; i < len(text) && !oneOf(text, i, " \t\n;|&<\\\"'"); i++ {
			}
			if text[i-1] == '>' && oneOf(text, i, "&") {
				i++ // 2>&1 is not the end of the command
			}
			afterString = false
			continue
		}
		// A quote: it opens a string, or it closes the one that the whole command stands in.
		after := i + slashes + 1
		starts := i == at || text[i-1] == '='
		if !starts {
			if after == len(text) || oneOf(text, after, " \t\n,;|&)]}") || (inside && oneOf(text, after, `\`)) {
				break
			}
			if oneOf(text, after, `"'`) && !(afterString || oneOf(text, i-1, "$:,%") || oneOf(text, after+1, text[after-1:after])) {
				break
			}
		}
		end := stringEnd(text, i, slashes, text[after-1], shellSingleRe)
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
	between := betweenRe
	if inside {
		between = betweenWrittenRe
	}
	if gap := between.FindStringIndex(text[i:])[1]; gap > 0 {
		return aWord{i, i + gap}
	}
	return aWord{i, -1}
}

// listItem reads the item at at of a list of arguments: ["redis-cli", "-a", "value"].
func listItem(text string, at int) aWord {
	end := -1
	if m := opensRe.FindStringSubmatchIndex(text[at:]); m != nil {
		end = stringEnd(text, at+m[2], m[3]-m[2], text[at+m[4]], singleRe)
		if end < 0 {
			return aWord{lineEnd(text, at), -1}
		}
	} else if m := bareItemRe.FindStringIndex(text[at:]); m != nil {
		end = at + m[1]
	} else {
		return noWord
	}
	if gap := toItemRe.FindStringIndex(text[end:]); gap != nil {
		return aWord{end, end + gap[1]}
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
		} else if (f.mode != "" || rest[0] == '=') && strings.Contains(rest, f.sep) {
			if rest[0] == '=' {
				return f, m[1] + 1
			}
			return f, m[1]
		}
	}
	return nil, 0
}

type wordKey struct {
	list, inside bool
	at           int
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
		if key.list {
			w = listItem(s.text, key.at)
		} else {
			w = shellWord(s.text, key.at, key.inside)
		}
		s.words[key] = w
	}
	return w
}

// command collects where the passwords of one command are; at is the first
// word after the tool's name.
func (s *toolScan) command(tool *passwordTool, at wordKey) {
	text, met, plain, before := s.text, len(tool.needs) == 0, true, ""
	for at.at >= 0 {
		// Two readings that meet at a word go on the same way: each word is read once per row of the table.
		key := visitKey{tool.row, met, plain, at}
		found := s.read(at)
		if s.seen[key] || found.end < 0 {
			return
		}
		s.seen[key] = true
		start, stop := unquoted(text, at.at, found.end)
		word := text[start:stop]
		if slices.Contains(listEnds, word) || (slices.Contains(otherCommands, word) && !strings.HasPrefix(before, "-")) {
			return
		}
		at.at = found.next
		following := at.at
		value := s.read(at)
		var flag *toolFlag
		cut := 0
		if met {
			flag, cut = tool.passwordFlag(word)
		}
		if port, glued := strings.CutPrefix(word, "-port="); plain && ((glued && portRe.MatchString(port)) ||
			(word == "-port" && value.end >= 0 && portRe.MatchString(text[following:value.end]))) {
			flag = nil // connecting to mysql server -port 3306
		}
		if !met {
			if word == "exec" && slices.Contains(tool.needs, "login") {
				return // docker exec c login -p root: `login` is a program in the container
			}
			met = slices.Contains(tool.needs, word)
		} else if flag == nil && tool.names[0] == "sshpass" && !strings.HasPrefix(word, "-") && !slices.Contains([]string{"-P", "-f", "-d"}, before) {
			return // the command that sshpass starts
		}
		plain, before = plain && !strings.HasPrefix(word, "-"), word
		if flag == nil {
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
}

// maskTools masks the password argument of the tools in toolTable, on a
// command line, in a command inside a string and in a list of arguments. Every
// name is read on its own, so a value read too far never hides the next
// command.
func maskTools(text string, counts map[string]int) string {
	s := toolScan{text: text, words: map[wordKey]aWord{}, seen: map[visitKey]bool{}}
	end, quote := -1, -1 // of the line, and its first quote
	for _, run := range runRe.FindAllStringIndex(text, -1) {
		if !oneOf(text, run[1], " \t\\\"'`^") {
			continue
		}
		name := strings.TrimSuffix(strings.ToLower(text[run[0]:run[1]]), ".exe")
		tools := passwordTools[name]
		if tools == nil && run[0] > 0 && text[run[0]-1] == '\\' && oneOf(name, 0, "nrt") {
			tools = passwordTools[name[1:]] // after a line end written out, \nredis-cli
		}
		if tools == nil {
			continue
		}
		if run[0] > end {
			end = lineEnd(text, run[1])
			start := strings.LastIndexByte(text[:run[0]], '\n') + 1
			quote = end
			if i := strings.IndexAny(text[start:end], `"'`); i >= 0 {
				quote = start + i
			}
		}
		at := wordKey{inside: quote < run[0], at: run[1]}
		if m := opensRe.FindStringSubmatchIndex(text[at.at:]); m != nil && m[2] == 0 {
			at.at += m[1]
			if gap := toItemRe.FindStringIndex(text[at.at:]); gap != nil {
				at.list = true
				at.at += gap[1]
			}
		}
		if !at.list {
			between := betweenRe
			if at.inside {
				between = betweenWrittenRe
			}
			gap := between.FindStringIndex(text[at.at:])[1]
			if gap == 0 {
				continue
			}
			at.at += gap
		}
		for _, tool := range tools {
			s.command(tool, at)
		}
	}
	slices.SortFunc(s.spans, func(a, b [2]int) int { return a[0] - b[0] })
	var b strings.Builder
	last := 0
	for i := 0; i < len(s.spans); {
		start, stop := s.spans[i][0], s.spans[i][1]
		for ; i < len(s.spans) && s.spans[i][0] <= stop; i++ {
			stop = max(stop, s.spans[i][1])
		}
		if start == stop || maskedAlreadyRe.MatchString(text[start:stop]) {
			continue
		}
		if counts != nil {
			counts["secret"]++
		}
		b.WriteString(text[last:start] + secretMarker)
		last = stop
	}
	b.WriteString(text[last:])
	return b.String()
}
