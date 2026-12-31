package export

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/royosherove/ajx/internal/util"
)

// What is left: the words of a finished issue text that could still be a
// secret. Text has no end of forms, so what no rule hides is named to the
// person who posts it. skills/ajx/lib/ajx/issue_left.py gives the same list.
//
// The question is turned round: each word of six signs or more with letters and
// digits, odd signs or changing case is named, but for one that its look
// explains: a version, a date, a number with a unit, an option, a variable, a
// file, a package, a call, an ordinary word or name, a digest or an id with its
// name in front. A password that looks like one of these is not seen, but where
// it was hidden once and stands again. First come the
// words that look like a password and those that somebody typed (not a
// program's output); last the words that stand in a crowd: many of one kind in
// lines that are alike, as in the log of an install.

const (
	leftOpen, leftClose = "([{<\"'`_", ",;:.)]}>\"'`_"
	oddSigns            = "!@#$%^&*~?+"
	idText              = `(?:[0-9a-f]{7,}|[0-9A-F]{7,}|[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})`
	idName              = `(?:^|[^a-z])(?:(?:sha[0-9]*|md5|digest|commit|tree|rev|revision)["'` + "`" + `]?[:= -]{1,3}|(?:etag|id|(?:trace|span|request|build|image|job|run)(?:[_-]?id)?)["'` + "`" + `]?[ ]?[:=-][ ]?)["'` + "`" + `(<]?|/[A-Za-z0-9_./-]+@`
	plainName           = `(?:[A-Z]?[a-z]{2,}(?:[A-Z][a-z]{2,})*[0-9]?|[A-Z]{2,}[0-9]?|[A-Za-z]?[0-9]?)`

	mostTold, mostShown, mostLines, aCrowd, examples, mostTyped = 20, 80, 5, 6, 5, 10
)

var (
	leftWordRe   = regexp.MustCompile("[^ \t\u2502\u2551\u2192]+")
	leftStringRe = regexp.MustCompile("[^\"'`]+")
	stringWordRe = regexp.MustCompile("[^ \t\n\"'`]+")
	signedAsRe   = regexp.MustCompile("=|:-?")
	// A word is read in ever smaller parts: Welcome@123, Welcome:123 and Welcome,123 are whole in one of them.
	leftPartRes = []*regexp.Regexp{partRe(""), partRe(",;"), partRe(",;:@")}
	// The signs that part it can be its own: silver&river, Tiger(moon)45. In a=1&b=2 they are not.
	queryRe    = regexp.MustCompile(`[?&][A-Za-z0-9_.-]*=|&[a-z]+;`)
	unpartedRe = regexp.MustCompile(`[^<>|=\\/,;:]+`)
	andRe      = regexp.MustCompile(`[A-Za-z0-9][&?][A-Za-z0-9]|^[A-Za-z]+[&?@]\z`)
	joinedRe   = regexp.MustCompile(`[,;(){}<>|=\[\]\\/:]`)
	anIDRe     = whole(idText)
	leftIDRe   = regexp.MustCompile(`(?:` + idName + `)\z`)
	idInRe     = regexp.MustCompile(`(?:` + idName + `)` + idText)
	namedIDRe  = whole("(?:[a-z_./@-]*(?:" + idName + `))` + idText + `|(?:sha[0-9]+[:-]|h1:)[a-z0-9+/=]+`)
	namedRe    = whole(`map\[[A-Za-z]+\][A-Za-z.*]*|(?:ctrl|alt|shift|cmd)[+][a-z+]+|[a-z0-9_./-]+@(?:latest|next|beta|canary|localhost)|[a-z0-9./-]+[+](?:xml|json|zip)|(?:feat|fix|chore|refactor|docs|build|ci|perf|test)[(][a-z-]+[)]!|[$][{(]*[A-Za-z_][A-Za-z_.]*[0-9]?[A-Za-z_.]*[)}]*|%[A-Za-z_]+%?|--?[A-Za-z][A-Za-z-]*(?:=.*)?|[A-Z]?[a-z]{1,3}:[0-9]+|[<>=~^v]*(?:[0-9]:)?[0-9]+(?:[.][0-9]+)+(?:[-+.~][A-Za-z0-9.+~-]*|[a-z]{0,5}[0-9]*)|[0-9]{4}-[0-9]{2}(?:-[0-9TZ:._+-]*)?|[0-9.,:+-]+[A-Za-z%]{0,4}|[+]?0[xXob][0-9A-Fa-f]{1,16}` +
		`|@?[A-Za-z][A-Za-z0-9_./-]*@[~^v]*[0-9]+(?:[.][0-9]+)+.*|@?[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_./-]*@v?[0-9]{1,2}|[a-z-]+@v[0-9]{1,2}|(?:[a-z0-9]+-)+[a-z0-9]{8,10}-[a-z0-9]{5}` +
		`|` + plainName + `(?:[-_./]` + plainName + `)*`)
	fileRe     = whole(`[A-Za-z0-9_./@+-]*[.][a-z]{1,5}[0-9]?(?:(?::[0-9]+)+(?::[a-z]*)?)?`)
	leftCallRe = atStart(`[A-Za-z_.0-9]*[A-Za-z_]{3}[0-9]*[(\[{]`)
	quotedInRe = regexp.MustCompile("[^\"'`][\"'`]+[^\"'`,;:)\\]}]")
	slashedRe  = whole(`[A-Za-z0-9+/]{16,}`)
	base64Re   = whole(`[A-Za-z0-9+/]{14,}={1,2}`)
	notASCIIRe = regexp.MustCompile(`[^\x00-\x7f]`)
	productRe  = whole(`(?i:[*]?u?int[0-9]+s?|float[0-9]+|(?:id_)?(?:linux|win|arm|amd|node|python|base|rsa|aes|oauth|fips|edwards|curve|macos|(?:ssh-)?ed|x|sha)[-_]?[0-9]+(?:[.][0-9]+)?(?:-(?:arm|x|amd)[0-9]+|[-_]64|-(?:cbc|ctr|gcm))?|ask-[0-9]{3}|#[0-9a-f]{6})`)
	// Words with a number, as people make them: Welcome1, Summer-2024, 2024Silver, winter21monkey, P@ssword.
	byHandRe     = whole(`[A-Z][a-z]{3,}[0-9]|[a-z]{6,}[0-9]|[a-z]{4,}[0-9][a-z]{4,}|[A-Z][a-z]+(?:[-_.][A-Z][a-z]+)+[-_.]?[0-9]|(?:[A-Za-z]{2,}[-_.])*[A-Za-z]{4,}(?:[-_.][A-Za-z]{2,})*[-_.]?[0-9]{2,}(?:[A-Za-z]{3,})?(?:[-_.][A-Za-z]{3,})*|[A-Z][a-z]{2}[0-9]{4}|[0-9]{2,}[A-Za-z]{4,}|[0-9]{4}[-_.][A-Za-z]{4,}|[A-Z][a-z]?[@$!][A-Za-z$]{3,}`)
	codeRe       = whole(`[0-9]{4,8}|[A-Za-z0-9]{3,6}(?:-[A-Za-z0-9]{3,6})+`)
	codeBeforeRe = regexp.MustCompile(`(?:^|[^a-z])(?:pin|otp|passcode|(?:one-time|verification|recovery|backup|security|2fa|mfa|login|your) codes?)[^a-z0-9]{1,4}(?:(?:is|was|of)[^a-z0-9]{1,3})?\z`)
	leftMarkerRe = regexp.MustCompile(markers + `|^removed>`)                                                       // one that was broken over two lines
	withSignRe   = whole(`[A-Z][a-z]{3,}[:;,][0-9]{2,4}`)                                                           // Welcome:123
	oddSignRe    = regexp.MustCompile(`[A-Za-z0-9][!@#$%^&*~?+]+[A-Za-z0-9]|[A-Za-z0-9][!#$%^&~]+\z|^![a-z]{5,}\z`) // silver#river, letmein!
	signFirstRe  = atStart(`[!#%^&~*][A-Za-z0-9]|[A-Za-z0-9_.-]+[@?+*]\z`)                                          // '!letmein', 'letmein?'
	// What can hang in front of a word and is no part of it: the n of \n, the p of -pV, the 0A of %0A, the 32m of [32mV.
	hangsRe     = regexp.MustCompile(`[^A-Za-z0-9 \t\n](?:[A-Za-z]|[A-Za-z0-9]*[0-9][A-Za-z0-9]*)\z`)
	newWordRe   = atStart(`[a-z][A-Z]`) // 'V' and then 'Error: refused', with no line end between
	leftFenceRe = regexp.MustCompile("^`{3,}")
	alikeRe     = regexp.MustCompile(`[A-Za-z0-9_.+~-]+`)
	nameLikeRe  = whole(`[A-Za-z0-9#][A-Za-z0-9_.:+#-]*`)
	digitsRe    = regexp.MustCompile(`[0-9]+`)
	packageRe   = whole(`[a-z][a-z.+]*[0-9-][a-z0-9.+-]*(?::[a-z0-9]+)?`)
	boldSigns   = []string{"**", "~~"}
)

// madeWord: how made a word looks: 0 for one that somebody wrote or that its
// look or its place names.
func madeWord(word, before string) int {
	word = notASCIIRe.ReplaceAllString(word, "z")
	if codeRe.MatchString(word) && codeBeforeRe.MatchString(before) {
		return 3
	}
	if byHandRe.MatchString(word) && !productRe.MatchString(word) {
		return 5
	}
	if withSignRe.MatchString(word) && !strings.Contains(word, "file:") {
		return 1
	}
	if len(word) < 6 || productRe.MatchString(word) || namedRe.MatchString(word) || namedIDRe.MatchString(lowerASCII(word)) {
		return 0
	}
	mixed, size, runs := letterRuns(word)
	low, up := lowerCaseRe.MatchString(word), upperCaseRe.MatchString(word)
	within := func(tenths int) bool { return size*10 <= runs*tenths }
	switch {
	case anIDRe.MatchString(word) && (len(word) < 11 && !(low && up) || leftIDRe.MatchString(before) && !strings.Contains(before, "session")):
		return 0
	case base64Re.MatchString(word) || slashedRe.MatchString(word) && low && up && within(29):
		return 3
	case low && up && (mixed || size >= 12 || size >= 8 && within(16)) && within(23):
		if within(18) {
			return 4
		}
		return 3
	case noCallRe.MatchString(word):
		return 2
	case fileRe.MatchString(word) || leftCallRe.MatchString(word):
		return 0
	case mixed && size > 3 && strings.ContainsAny(word[1:], oddSigns):
		if joinedRe.MatchString(word) {
			return 2
		}
		return 3
	case low && up && (len(word) >= 8 && differentSigns(word) > 1 || (mixed || size >= 12) && within(29)):
		return 2
	case joinedRe.MatchString(word):
		return 0
	case mixed && runs > 2 && (size >= 10 && size <= runs*4 || size >= 8 && within(27) || runs > 3 && size == len(word)):
		return 2
	case mixed || oddSignRe.MatchString(word) || endsWithAny(before, "\"'`/=") && signFirstRe.MatchString(word):
		return 1
	}
	return 0
}

func differentSigns(word string) (n int) {
	for _, sign := range oddSigns {
		if strings.ContainsRune(word, sign) {
			n++
		}
	}
	return n
}

// madeIn are the words that look made in what was taken for a value: V of
// ('app', 'V'), ${X:-V}, s/X=.*/X=V/, app / V, sa;password=V;x=1.
func madeIn(value string) (out []string) {
	for _, text := range stringWordRe.FindAllString(value[:forward(value, 0, 600)], -1) {
		starts := []int{0}
		for _, m := range signedAsRe.FindAllStringIndex(text, 8) {
			starts = append(starts, m[1])
		}
		for _, start := range starts {
			first, _, _ := strings.Cut(text[start:], ";")
			for _, form := range []string{text[start:], first, strings.TrimRight(text[start:], "/|#")} {
				form = strings.TrimRight(strings.TrimLeft(form, leftOpen+"-"), leftClose)
				if !slices.Contains(out, form) && utf8.RuneCountInString(form) <= mostLetters && !strings.Contains(form, "/") && !anIDRe.MatchString(form) { // a path or an id is only named
					if score := madeWord(form, ""); 1 < score && score < 5 {
						out = append(out, form)
					}
				}
			}
		}
	}
	return out
}

type leftWord struct {
	score int
	lines []any
	word  string
	kinds []crowdKind
	crowd int // 0: none
}

// crowdKind is one kind of word in one column of lines that look the same.
type crowdKind struct {
	block         int
	looks         string
	column        int
	up, odd, anID bool
}

func partRe(more string) *regexp.Regexp {
	return regexp.MustCompile(`[^(){}<>|=\[\]\\/&?` + more + `]*[^(){}<>|=\[\]\\/&?@` + more + `]`)
}

// lineLooks is what the line looks like when each word with a digit is taken
// for any other, and where these words begin.
func lineLooks(line string) (string, []int) {
	names, words, others := 0, 0, 0
	for _, word := range strings.Split(line, " ") {
		if word != "" {
			words++
			if !nameLikeRe.MatchString(word) {
				others++
			}
		}
		if packageRe.MatchString(word) {
			names++
		}
	}
	if names >= 4 && names*2 >= words && others == 0 {
		return "a list of packages", nil
	}
	var out strings.Builder
	var starts []int
	last := 0
	for _, m := range alikeRe.FindAllStringIndex(line, -1) {
		if strings.ContainsAny(line[m[0]:m[1]], "0123456789") {
			out.WriteString(line[last:m[0]] + "0")
			last, starts = m[1], append(starts, m[0])
		}
	}
	return out.String() + line[last:], starts
}

// wordsLeft lists them with their lines, the most likely first. hidden is what
// was hidden somewhere; a plain word of these that stands elsewhere is named.
func wordsLeft(text string, hidden []string) (found []leftWord) {
	at := map[string]int{} // where a word is in found
	inCrowd, crowds := map[crowdKind]map[string]bool{}, []crowdKind{}
	typed := map[int]int{0: 0} // the lines of each block that is no output
	told, fence, block, last := 0, "", 0, ""
	for i, line := range strings.Split(text, "\n") {
		if fence != "" {
			if line == fence {
				fence = ""
			} else if _, ok := typed[block]; ok {
				typed[block]++
			}
		} else if fence = leftFenceRe.FindString(line); fence != "" {
			block++
			if last != "Output:" {
				typed[block] = 0
			}
		}
		if line != "" {
			last = line
		}
		line = leftMarkerRe.ReplaceAllStringFunc(line, asBlanks)
		looks, starts := "", []int(nil)
		look := func(start, end, least int) bool {
			for start < end && oneOf(line, start, leftOpen) {
				start++
			}
			for end > start && oneOf(line, end-1, leftClose) {
				end--
			}
			if slices.ContainsFunc(boldSigns, func(b string) bool { return end-start > 4 && strings.HasPrefix(line[start:end], b) }) { // Markdown
				start += 2
			}
			if slices.ContainsFunc(boldSigns, func(b string) bool { return end-start > 4 && strings.HasSuffix(line[start:end], b) }) {
				end -= 2
			}
			word := line[start:end]
			score := madeWord(word, lowerASCII(line[backward(line, start, 60):start]))
			if score < least {
				return false
			}
			k, seen := at[word]
			if !seen {
				k = len(found)
				at[word], found = k, append(found, leftWord{word: word})
			}
			up, odd := upperCaseRe.MatchString(word), strings.ContainsAny(word, "!@#$%^&*?")
			if odd {
				score += 2
			}
			if up {
				score++
			}
			found[k].score = max(found[k].score, score)
			if n := int64(i + 1); !slices.Contains(found[k].lines, any(n)) {
				found[k].lines = append(found[k].lines, n)
				told++
			}
			if looks == "" {
				looks, starts = lineLooks(line)
			}
			column := 0
			for _, at := range starts {
				if at < start {
					column++
				}
			}
			kind := crowdKind{block, looks, column, up, odd, anIDRe.MatchString(word)}
			if inCrowd[kind] == nil {
				inCrowd[kind], crowds = map[string]bool{}, append(crowds, kind)
			}
			inCrowd[kind][word] = true
			if !slices.Contains(found[k].kinds, kind) {
				found[k].kinds = append(found[k].kinds, kind)
			}
			return true
		}
		var parts func(start, end, size int)
		parts = func(start, end, size int) {
			for _, p := range leftPartRes[size].FindAllStringIndex(line[start:end], -1) {
				from, to := start+p[0], start+p[1]
				if last := size == len(leftPartRes)-1; (!last && utf8.RuneCountInString(line[from:to]) > mostShown || !look(from, to, 1)) && !last {
					parts(from, to, size+1)
				}
			}
		}
		for _, w := range leftWordRe.FindAllStringIndex(line, -1) {
			word, count, least := line[w[0]:w[1]], told, 1
			if strings.Contains(word, "://") {
				least = 9 // of an address the parts, of a path mostly too
			} else if strings.Count(word, "/") > 1 {
				least = 3
			}
			if quotedInRe.MatchString(word) && !strings.Contains(word, `":`) && !leftCallRe.MatchString(word) && look(w[0], w[1], 4) {
				continue
			}
			if namedIDRe.MatchString(lowerASCII(strings.Trim(word, leftOpen+leftClose))) {
				continue
			}
			for _, s := range leftStringRe.FindAllStringIndex(word, -1) {
				if utf8.RuneCountInString(word[s[0]:s[1]]) > mostShown || !look(w[0]+s[0], w[0]+s[1], least) {
					parts(w[0]+s[0], w[0]+s[1], 0)
				}
			}
			for _, p := range unpartedRe.FindAllStringIndex(word, -1) {
				if part := word[p[0]:p[1]]; !queryRe.MatchString(word) && utf8.RuneCountInString(part) <= mostShown && (andRe.MatchString(part) || noCallRe.MatchString(strings.Trim(part, leftOpen+leftClose))) {
					look(w[0]+p[0], w[0]+p[1], 1)
				}
			}
			if told == count && quotedInRe.MatchString(word) && !idInRe.MatchString(lowerASCII(word)) {
				look(w[0], w[1], 3)
			}
		}
	}
	line := leftMarkerRe.ReplaceAllStringFunc(text, asBlanks)
	body := max(0, strings.Index(line, "\n\n# ")) // behind the words of our own
	for _, word := range hidden {
		if !strings.HasPrefix(word, plainMark) {
			continue
		}
		named := func(row []string) bool {
			word := strings.Join(row, " ")
			if _, seen := at[word]; seen {
				return true
			}
			var lines []any
			for _, m := range regexp.MustCompile(strings.ReplaceAll(regexp.QuoteMeta(word), " ", "[ \t\n]+")).FindAllStringIndex(line[body:], -1) {
				if n := int64(1 + strings.Count(text[:body+m[0]], "\n")); standsThere(line, body+m[0], body+m[1]) && !slices.Contains(lines, any(n)) {
					lines = append(lines, n)
				}
			}
			if lines != nil {
				at[word], found = len(found), append(found, leftWord{word: word, score: 9, lines: lines, kinds: []crowdKind{{block: -1, looks: word}}})
			}
			return lines != nil
		}
		row := strings.Fields(word[len(plainMark):])
		if !named(row) && len(row) > 8 { // a long one can be cut in the text: what stands first and last of it
			pieces := [][]string{}
			for i := range len(row) - 3 {
				pieces = append(pieces, row[i:i+4])
			}
			if slices.ContainsFunc(pieces, named) {
				slices.Reverse(pieces)
				_ = slices.ContainsFunc(pieces, named)
			}
		}
	}
	crowds = slices.DeleteFunc(crowds, func(kind crowdKind) bool { return len(inCrowd[kind]) < aCrowd })
	stems := map[string]int{} // web11, web12, dragon22: the one that is unlike the others of its crowd comes first
	stem := func(w leftWord) string { return fmt.Sprint(w.crowd, " ", digitsRe.ReplaceAllString(w.word, "")) }
	for k := range found {
		if slices.ContainsFunc(found[k].kinds, func(kind crowdKind) bool {
			lines, ok := typed[kind.block]
			return ok && lines <= mostTyped // a longer one is a log that somebody pasted
		}) {
			found[k].score += 3
		}
		if !slices.ContainsFunc(found[k].kinds, func(kind crowdKind) bool { return !slices.Contains(crowds, kind) }) {
			found[k].crowd = 1 + slices.IndexFunc(crowds, func(kind crowdKind) bool { return slices.Contains(found[k].kinds, kind) })
			stems[stem(found[k])]++
		}
	}
	slices.SortStableFunc(found, func(a, b leftWord) int {
		return cmp.Or(cmp.Compare(a.crowd, b.crowd), cmp.Compare(stems[stem(a)], stems[stem(b)]), cmp.Compare(b.score, a.score))
	})
	return found
}

// standsThere: a hidden word is whole there and no piece of another one, as art
// in start and postgres in postgresql are: no letter goes on behind it but a new
// word's capital, and what touches it in front is no word, or it is too long to
// stand in one by chance.
func standsThere(text string, start, end int) bool {
	if letterAt(text, end) && !newWordRe.MatchString(text[end-1:]) {
		return false
	}
	return utf8.RuneCountInString(text[start:end]) >= 8 || !letterAt(text, start-1) || hangsRe.MatchString(text[backward(text, start, 9):start])
}

func letterAt(text string, at int) bool {
	return oneOf(text, at, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
}

// leftItems is could_be_secret: lines, word, and crowd for a word in a crowd.
func leftItems(text string, hidden []string) []any {
	items := []any{}
	for _, word := range wordsLeft(text, hidden) {
		item := M{"lines": word.lines, "word": word.word}
		if word.crowd > 0 {
			item["crowd"] = int64(word.crowd)
		}
		items = append(items, item)
	}
	return items
}

var hexRowRe = regexp.MustCompile(`[0-9A-Fa-f]{2}(?::[ \t]*[0-9A-Fa-f]{2}){7,}`) // 8 pairs or more: no MAC address, no time

// rowGoesOnRe is a row that is half hidden, or the short last one.
var rowGoesOnRe = regexp.MustCompile(`(?:[0-9A-Fa-f]{2}:){2}<secret removed>|[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2})+[^0-9A-Za-z]*$|^[ \t]*[0-9A-Fa-f]{2}$|^[^0-9A-Za-z]*<secret removed>[^0-9A-Za-z]*$`)

// Eight bytes or more as programs print them. Pairs with a colon: 79:42, 79 :
// 42, 0x79:0x42. With other signs, also in groups of 4 and 8: 79 42, 0x79, 0x42,
// 7942 1f03. After a backslash, with the letters that need none: \x79B\x1f.
var colonsRe, groupsRe, escapesRe, oneEscapeRe = func() (_, _, _, _ *regexp.Regexp) {
	const pair, x, from, sep = `[0-9A-Fa-f]{2}`, `(?:0?[xX]|u00)?`, `(?:^|[^0-9A-Za-z]|\\t)`, `(?:[^0-9A-Za-z:\n-]|\\{1,8}t){1,6}`
	escape := `\\{1,8}(?:(?:x|u00)[0-9A-Fa-f]{2}|[0-3][0-7]{2})`
	groups := x + pair + "(?:" + sep + x + pair + "){7,}(?:-" + pair + `(?:[^0-9A-Za-z:\n-]{1,6}` + pair + ")*)*"
	for _, size := range []string{"4", "8"} {
		groups += "|" + x + "[0-9A-Fa-f]{" + size + `}(?:[^0-9A-Za-z:.#\n-]{1,6}` + x + "[0-9A-Fa-f]{" + size + "}){3,}"
	}
	return regexp.MustCompile(from + "(" + x + pair + `(?:[ \t"']{0,3}(?::|\\{1,8}u003[aA])[^0-9A-Za-z\n]{0,4}` + x + pair + "){7,})"),
		regexp.MustCompile(from + "(" + groups + ")(?:[^0-9A-Za-z]|$)"),
		regexp.MustCompile(escape + `(?:[^\n"\[]{0,8}?` + escape + "){4,}"), regexp.MustCompile(escape)
}()

// od -An -to1: 171 102 037.
var octalsRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z]|\\t)([0-3][0-7]{2}(?:[ ]{1,2}[0-3][0-7]{2}){7,})(?:[^0-9A-Za-z]|$)`)

const hexWord = `(?:0[xX])?([0-9A-Fa-f]{2,22})`

// A row of a dump begins with its place: 00000010: 7942, 0000020 171 102,
// 0010 - 79 42, 0x0010:  7942. od -c has a cell of four signs for each byte.
var dumpRowRe = func() *regexp.Regexp {
	const place = `(?:^|[^0-9A-Za-z.,:_/-]|\\t)(?:0[xX][0-9A-Fa-f]{4,16}:?|0[0-9A-Fa-f]{5,15}:?|0[0-9A-Fa-f]{3,4}(?::| -))`
	const blank = "[ \t|\u2502\u250a]"
	return regexp.MustCompile("(" + place + `)(?:((?: {3}[^\n]| {2}[^ \n]{2}| [^ \n]{3}){2,})|` + blank + "+(?:(" + hexWord + "(?:" + blank + "{1,4}" + hexWord + ")*)|" + markerRe.String() + "))")
}()

var (
	// four bytes or more, beside or below something hidden: only named
	besideHiddenRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z]|\\t)((?:[0-9A-Fa-f]{2}){1,4}(?:[ ]{1,2}(?:[0-9A-Fa-f]{2}){1,4})+)(?:[^0-9A-Za-z_]|$)`)
	hexWordRe      = regexp.MustCompile(hexWord)
	placeDigitsRe  = regexp.MustCompile(`[0-9A-Fa-f]{4,}`)
	hexRunRe       = regexp.MustCompile(`[0-9A-Fa-f]+`)
	pairRe         = regexp.MustCompile(`[0-9A-Fa-f]{2}`)
	onlyBytesRe    = regexp.MustCompile(`^[^0-9A-Za-z]*(?:0?[xX]|u00)?(?:[0-9A-Fa-f]{2}){1,4}(?:[^0-9A-Za-z:.\n-]{1,6}(?:0?[xX]|u00)?(?:[0-9A-Fa-f]{2}){1,4})*[^0-9A-Za-z]*$`)
)

// dumpRow is a row of a dump.
type dumpRow struct {
	line  int    // which one it is, for hideBytes
	end   int    // where its place ends
	place string // the digits of the place
	run   []int  // where its bytes stand, or nil
	size  int    // how many bytes
	sure  bool   // it is surely one
}

func dumpRowOf(line string) *dumpRow {
	m := dumpRowRe.FindStringSubmatchIndex(line)
	if m == nil {
		return nil
	}
	head := line[m[2]:m[3]]
	row := &dumpRow{end: m[3], place: placeDigitsRe.FindString(head)}
	colon := strings.HasSuffix(head, ":") || strings.HasSuffix(head, "-")
	steady := colon || strings.HasSuffix(row.place, "0") || strings.HasSuffix(row.place, "8")
	if m[4] >= 0 {
		cells := line[m[4]:m[5]]
		signs := utf8.RuneCountInString(cells)
		if row.run, row.size = m[4:6], signs/4; signs-strings.Count(cells, " ") < row.size/2 {
			return nil
		}
		row.sure = steady && row.size >= 8
		return row
	}
	if m[6] < 0 {
		return row
	}
	// A number and a word do not make a dump of a table: the words are of one
	// size and eight bytes or more.
	var words [][]int
	for _, word := range hexWordRe.FindAllStringSubmatchIndex(line[m[6]:m[7]], -1) {
		words = append(words, []int{m[6] + word[2], m[6] + word[3]})
	}
	size := func(n int) int { return words[n][1] - words[n][0] }
	same := 1
	for same < len(words) && size(same) == size(0) {
		same++
	}
	if same == len(words) && (letterAt(line, m[7]) || oneOf(line, m[7], ":-./,=") && same*size(0) < 16) { // 10:00:01, 12abx
		same--
	} else if same < len(words) && size(same) < size(0) && !(same == len(words)-1 && letterAt(line, m[7])) { // the short last one
		same++
	}
	if same == 0 {
		return nil
	}
	count := 0
	for n := range same {
		count += size(n)
	}
	small := slices.Contains([]int{2, 3, 4, 6, 8}, size(0))
	row.run, row.size = []int{words[0][0], words[same-1][1]}, count/2
	row.sure = count >= 16 && steady && (small || size(0) == 11 || colon && (size(0) == 16 || size(0) == 22)) || colon && len(row.place) == 8 && size(0) == 4
	return row
}

// nextRow says that after is the place of the row below before in one dump: up
// to 64 bytes on, in hex, octal or decimal, or more behind the * that stands for
// equal rows. The addresses of a table (readelf -S) go on by any number.
func nextRow(before, after string, squeezed bool) bool {
	for _, base := range []int{16, 10, 8} {
		a, errA := strconv.ParseUint(before, base, 64)
		b, errB := strconv.ParseUint(after, base, 64)
		if errA == nil && errB == nil && b > a && (squeezed || b-a <= 64) {
			return true
		}
	}
	return false
}

// byteRuns are the runs of eight bytes or more in a line, from left to right.
func byteRuns(line string) [][]int {
	var runs [][]int
	for _, m := range colonsRe.FindAllStringSubmatchIndex(line, -1) {
		runs = append(runs, m[2:4])
	}
	if runs == nil {
		runs = hexRowRe.FindAllStringIndex(line, -1)
	}
	for _, m := range groupsRe.FindAllStringSubmatchIndex(line, -1) {
		if row := line[m[2]:m[3]]; strings.ContainsAny(row, "ABCDEFabcdefxXu") && strings.ContainsAny(row, "0123456789xXu") { // digits alone are a table of numbers
			runs = append(runs, m[2:4])
		}
	}
	for _, m := range octalsRe.FindAllStringSubmatchIndex(line, -1) {
		runs = append(runs, m[2:4])
	}
	for _, m := range escapesRe.FindAllStringIndex(line, -1) {
		if utf8.RuneCountInString(oneEscapeRe.ReplaceAllString(line[m[0]:m[1]], "x")) >= 8 {
			runs = append(runs, m)
		}
	}
	if len(runs) == 0 {
		if row := dumpRowOf(line); row != nil && row.sure && row.size >= 8 {
			runs = [][]int{row.run}
		}
	}
	slices.SortFunc(runs, slices.Compare)
	var out [][]int
	for _, run := range runs {
		if n := len(out) - 1; n >= 0 && run[0] < out[n][1] { // \x79\x42 is both
			out[n] = []int{out[n][0], max(out[n][1], run[1])}
		} else {
			out = append(out, run)
		}
	}
	return out
}

// rowsLeft are the rows of bytes, as of a key or a dump that a tool printed:
// lines, word (the first signs) and key. Rows below each other are one.
func rowsLeft(text string) []any {
	type short struct {
		line        int
		place, word string
	}
	items := []any{}
	near := false
	last, above, size := 0, []short{}, 0 // above: rows that are too short to be named, or hold digits alone, till they are eight bytes or one follows
	for i, line := range strings.Split(text, "\n") {
		number, runs, hidden, below := i+1, byteRuns(line), strings.Contains(line, secretMarker), last == i && i > 0
		if len(runs) == 0 && (hidden || near) {
			place := dumpRowOf(line)
			for _, m := range besideHiddenRe.FindAllStringSubmatchIndex(line, -1) {
				row := line[m[2]:m[3]]
				if len(strings.ReplaceAll(row, " ", "")) >= 8 && (place != nil && place.size >= 4 || strings.ContainsAny(row, "ABCDEFabcdef") && strings.ContainsAny(row, "0123456789")) {
					runs = append(runs, m[2:4])
				}
			}
		}
		near = hidden || len(runs) > 0
		word, row, only := "", (*dumpRow)(nil), false
		if !hidden && len(runs) == 0 {
			if row = dumpRowOf(line); row != nil && row.run == nil {
				row = nil
			}
			only = row == nil && onlyBytesRe.MatchString(line)
		}
		dumped := row != nil || only
		if len(runs) > 0 {
			word = line[runs[0][0]:runs[0][1]]
		}
		if dumped && !below {
			next := short{line: number, word: strings.TrimSpace(line)}
			if row != nil {
				next.place, next.word = row.place, line[row.run[0]:row.run[1]]
			}
			if n := len(above) - 1; n >= 0 && (above[n].place == "") != only || n >= 0 && !only && !nextRow(above[n].place, next.place, false) {
				above, size = nil, 0
			}
			if row != nil {
				size += row.size
			} else if !slices.ContainsFunc(hexRunRe.FindAllString(line, -1), func(word string) bool { return len(word) > 4 }) {
				size += len(pairRe.FindAllString(line, -1))
			}
			above = append(above, next)
			words := []string{}
			for _, one := range above {
				words = append(words, one.word)
			}
			all := strings.Join(words, " ")
			if size >= 8 && (!only && strings.Trim(above[0].place, "0") == "" || only && strings.ContainsAny(all, "ABCDEFabcdefxXu") && strings.ContainsAny(all, "0123456789")) { // xxd -c 4, one byte in each line
				word = all
			}
		}
		if word != "" && !below {
			lines := []any{}
			for _, one := range above {
				if one.line < number {
					lines = append(lines, int64(one.line))
				}
			}
			signs := []rune(word)
			items = append(items, M{"lines": lines, "word": strings.TrimSpace(string(signs[:min(len(signs), 23)])) + "...", "key": true})
		}
		if word != "" || below && (dumped || rowGoesOnRe.MatchString(line)) {
			item := items[len(items)-1].(M)
			item["lines"], last = append(util.List(item["lines"]), int64(number)), number
			if word == "" && !dumped && !hidden { // below the short one comes no other: 10:00:01 can end each line of a log
				last = -1
			}
		}
		if word != "" || below || !dumped {
			above, size = nil, 0
		}
	}
	return items
}

// lineRange is "lines 5 to 9: ".
func lineRange(item M) string {
	lines := util.List(item["lines"])
	if len(lines) > 1 {
		return fmt.Sprintf("lines %d to %d: ", lines[0], lines[len(lines)-1])
	}
	return fmt.Sprintf("line %d: ", lines[0])
}

// splitLeft parts the words from the rows of hex.
func splitLeft(left []any) (words, keys []any) {
	for _, item := range left {
		if item.(M)["key"] != nil {
			keys = append(keys, item)
		} else {
			words = append(words, item)
		}
	}
	return words, keys
}

func leftLine(item M, most int) string {
	var at []string
	for k, n := range util.List(item["lines"]) {
		if k == most {
			at = append(at, "...")
			break
		}
		at = append(at, fmt.Sprint(n))
	}
	return "line " + strings.Join(at, ", ") + ": "
}

func shortWord(item M) string {
	word := item["word"].(string)
	if utf8.RuneCountInString(word) > mostShown {
		return string([]rune(word)[:mostShown]) + "..."
	}
	return word
}

// LeftLines is the list for the terminal; left is could_be_secret of
// AskIssue's summary.
func LeftLines(left []any, name string) string {
	left, keys := splitLeft(left)
	if len(keys) > 0 {
		var lines []string
		if len(left) > 0 {
			lines = append(lines, LeftLines(left, name))
		}
		lines = append(lines, "In "+name+", each of these rows of bytes could be a key, a password or only a fingerprint. Take out what is a secret before you post, and the rows right above and below that belong to it:")
		for _, item := range keys {
			lines = append(lines, "  "+lineRange(item.(M))+item.(M)["word"].(string))
		}
		return strings.Join(lines, "\n")
	}
	if len(left) == 0 {
		return "AJX names no word in " + name + ". That proves nothing."
	}
	if len(left) <= mostTold {
		lines := []string{"Still in " + name + ", and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post:"}
		for _, item := range left {
			lines = append(lines, "  "+leftLine(item.(M), mostLines)+shortWord(item.(M)))
		}
		return strings.Join(lines, "\n")
	}
	lines := []string{fmt.Sprintf("Still in %s are %d words, and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post. The most likely first:", name, len(left))}
	alone := slices.IndexFunc(left, func(item any) bool { return item.(M)["crowd"] != nil })
	if alone < 0 {
		alone = len(left)
	}
	for _, item := range left[:min(alone, mostTold)] {
		lines = append(lines, "  "+leftLine(item.(M), mostLines)+shortWord(item.(M)))
	}
	if alone > mostTold {
		lines = append(lines, fmt.Sprintf("  and %d more like these", alone-mostTold))
	}
	for i := alone; i < len(left); {
		crowd, first, last, n, some := left[i].(M)["crowd"], int64(0), int64(0), 0, []string{}
		for ; i < len(left) && left[i].(M)["crowd"] == crowd; i, n = i+1, n+1 {
			for _, at := range util.List(left[i].(M)["lines"]) {
				if line := at.(int64); first == 0 || line < first {
					first = line
				}
				last = max(last, at.(int64))
			}
			if n < examples {
				some = append(some, shortWord(left[i].(M)))
			}
		}
		lines = append(lines, fmt.Sprintf("  lines %d to %d: %d words in lines that are alike, such as %s", first, last, n, strings.Join(some, ", ")))
	}
	lines = append(lines, fmt.Sprintf("All %d words are in %s, in the same folder. Look there too before you post.", len(left), leftFile(name)))
	return strings.Join(lines, "\n")
}

func leftFile(name string) string { return strings.Replace(name, "-issue.md", "-words.txt", 1) }

// allLeft is the list for a file beside the text.
func allLeft(left []any, name string) string {
	out := "Words in " + name + " that AJX cannot tell from a secret, the most likely first. Do not post this file.\n\n"
	for _, item := range left {
		out += leftLine(item.(M), -1) + item.(M)["word"].(string) + "\n"
	}
	return out
}
