package export

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// What is left: the words of a finished issue text that could still be a
// secret. Text has no end of forms, so what no rule hides is named to the
// person who posts it. skills/ajx/lib/ajx/issue_left.py gives the same list.
//
// A word counts when it looks made, not written: letters mixed with digits,
// signs or changing case, and nothing that can be named by its look: a version,
// a date, a number with a unit, an option, a variable, a file, a package, a name
// of plain words, a digest or an id with its name in front. A password of plain
// words is not seen.

const (
	leftOpen, leftClose = "([{<\"'`", ",;:.)]}>\"'`"
	oddSigns            = "!@#$%^&*~?+"
	idText              = `(?:[0-9a-f]+|[0-9A-F]+|[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})`
	idName              = `(?:^|[^a-z])(?:(?:sha[0-9]*|md5|digest|commit|tree|rev|revision)["'` + "`" + `]?[:= -]{1,3}|(?:etag|id|trace|span|request|build|image|job|run)["'` + "`" + `]?[ ]?[:=-][ ]?)["'` + "`" + `(<]?|/[A-Za-z0-9_./-]+@`
	plainName           = `(?:[A-Z]?[a-z]{2,}(?:[A-Z][a-z]{2,})*[0-9]?|[A-Z]{2,}[0-9]?|[A-Za-z]?[0-9]?)`

	mostTold, mostShown = 20, 80
)

var (
	leftWordRe   = regexp.MustCompile("[^ \t\u2502\u2551\u2192]+")
	leftStringRe = regexp.MustCompile("[^\"'`]+")
	stringWordRe = regexp.MustCompile("[^ \t\n\"'`]+")
	signedAsRe   = regexp.MustCompile("=|:-?")
	leftPartRe   = regexp.MustCompile(`[^,;(){}<>|=\[\]\\/:&?@]+`)
	joinedRe     = regexp.MustCompile(`[,;(){}<>|=\[\]\\/:&?]`)
	anIDRe       = whole(idText)
	leftIDRe     = regexp.MustCompile(`(?:` + idName + `)\z`)
	namedIDRe    = whole(`(?:.*(?:` + idName + `))` + idText + `|(?:sha[0-9]+[:-]|h1:)[a-z0-9+/=]+`)
	namedRe      = whole(`[$][{(]*[A-Za-z_][A-Za-z_.]*[0-9]?[A-Za-z_.]*[)}]*|%[A-Za-z_]+%?|--?[A-Za-z][A-Za-z-]*(?:=.*)?|[<>=~^v]*[0-9]+(?:[.][0-9]+)+(?:[-+.][A-Za-z0-9.+-]*|[a-z]{0,5}[0-9]*)|[0-9]{4}-[0-9]{2}(?:-[0-9TZ:._+-]*)?|[0-9.,:+-]+[A-Za-z%]{0,4}|0[xX][0-9A-Fa-f]{1,16}` +
		`|@?[A-Za-z][A-Za-z0-9_./-]*@[~^v]*[0-9]+(?:[.][0-9]+)+.*|@?[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_./-]*@v?[0-9]{1,2}|(?:[a-z0-9]+-)+[a-z0-9]{8,10}-[a-z0-9]{5}` +
		`|u?int[0-9]+|float[0-9]+|(?:linux|win|arm|amd|node|python|base|rsa|aes|oauth|fips|edwards|curve|macos|ssh-ed)-?[0-9]+(?:-(?:arm|x|amd)[0-9]+)?|` + plainName + `(?:[-_./]` + plainName + `)*`)
	fileRe       = whole(`[A-Za-z0-9_./@+-]*[.][a-z]{1,5}[0-9]?(?:(?::[0-9]+)+(?::[a-z]*)?)?`)
	leftCallRe   = atStart(`[A-Za-z_.0-9]*[A-Za-z_]{3}[0-9]*[(\[{]`)
	quotedInRe   = regexp.MustCompile("[^\"'`][\"'`]+[^\"'`,;:)\\]}]")
	slashedRe    = whole(`[A-Za-z0-9+/]{16,}`)
	base64Re     = whole(`[A-Za-z0-9+/]{14,}={1,2}`)
	notASCIIRe   = regexp.MustCompile(`[^\x00-\x7f]`)
	nameNumberRe = whole(`[A-Za-z]{4,}[0-9]{2,}`)
)

// madeWord: how made a word looks: 0 for one that somebody wrote or that its
// look or its place names.
func madeWord(word, before string) int {
	word = notASCIIRe.ReplaceAllString(word, "a")
	if len(word) < 6 || namedRe.MatchString(word) || namedIDRe.MatchString(lowerASCII(word)) {
		return 0
	}
	mixed, size, runs := letterRuns(word)
	low, up := lowerCaseRe.MatchString(word), upperCaseRe.MatchString(word)
	within := func(tenths int) bool { return size*10 <= runs*tenths }
	switch {
	case anIDRe.MatchString(word) && (len(word) < 16 && !(low && up) || leftIDRe.MatchString(before)):
		return 0
	case base64Re.MatchString(word) || slashedRe.MatchString(word) && low && up && within(29):
		return 3
	case low && up && (mixed || size >= 12 || size >= 8 && within(16)) && within(23):
		if within(18) {
			return 4
		}
		return 3
	case fileRe.MatchString(word) || leftCallRe.MatchString(word):
		return 0
	case mixed && size > 3 && strings.ContainsAny(word[1:], oddSigns), low && up && (mixed || size >= 12) && within(29):
		return 2
	case joinedRe.MatchString(word):
		return 0
	case mixed && size >= 10 && runs > 2 && size <= runs*4:
		return 2
	case mixed && (size >= 16 || nameNumberRe.MatchString(strings.TrimLeft(word, "$%-"))):
		return 1
	}
	return 0
}

// madeIn are the words that look made in what was taken for a value: V of
// ('app', 'V'), ${X:-V}, s/X=.*/X=V/, app / V, sa;password=V;x=1.
func madeIn(value string) (out []string) {
	for _, text := range stringWordRe.FindAllString(value[:forward(value, 0, 600)], -1) {
		starts := []int{0}
		for _, m := range signedAsRe.FindAllStringIndex(text, 7) {
			starts = append(starts, m[1])
		}
		for _, start := range starts {
			first, _, _ := strings.Cut(text[start:], ";")
			for _, form := range []string{text[start:], first, strings.TrimRight(text[start:], "/|#")} {
				form = strings.TrimRight(strings.TrimLeft(form, leftOpen+"-"), leftClose)
				if !slices.Contains(out, form) && madeWord(form, "") > 1 {
					out = append(out, form)
				}
			}
		}
	}
	return out
}

type leftWord struct {
	line, score int
	word        string
}

// wordsLeft lists them, the most made first; a word is told once, at its first
// line.
func wordsLeft(text string) (found []leftWord) {
	seen := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		line = markerRe.ReplaceAllStringFunc(line, asBlanks)
		look := func(start, end, least int) bool {
			for start < end && oneOf(line, start, leftOpen) {
				start++
			}
			for end > start && oneOf(line, end-1, leftClose) {
				end--
			}
			word := line[start:end]
			score := madeWord(word, lowerASCII(line[backward(line, start, 60):start]))
			if score >= least && !seen[word] {
				seen[word] = true
				found = append(found, leftWord{i + 1, score, word})
			}
			return score >= least
		}
		for _, w := range leftWordRe.FindAllStringIndex(line, -1) {
			word, count, least := line[w[0]:w[1]], len(found), 1
			if strings.Contains(word, "://") {
				least = 9 // of an address the parts, of a path mostly too
			} else if strings.Count(word, "/") > 1 {
				least = 3
			}
			if quotedInRe.MatchString(word) && !strings.Contains(word, `":`) && !leftCallRe.MatchString(word) && look(w[0], w[1], 4) {
				continue
			}
			for _, s := range leftStringRe.FindAllStringIndex(word, -1) {
				if look(w[0]+s[0], w[0]+s[1], least) {
					continue
				}
				for _, p := range leftPartRe.FindAllStringIndex(word[s[0]:s[1]], -1) {
					look(w[0]+s[0]+p[0], w[0]+s[0]+p[1], 1)
				}
			}
			if len(found) == count && quotedInRe.MatchString(word) {
				look(w[0], w[1], 3)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b leftWord) int { return cmp.Compare(b.score, a.score) })
	return found
}

// LeftLines is the list for the terminal; left is could_be_secret of
// AskIssue's summary.
func LeftLines(left []any, name string) string {
	if len(left) == 0 {
		return "No other word in " + name + " looks like a secret to AJX. It does not see a password made of plain words."
	}
	lines := []string{"Still in " + name + ", and AJX cannot tell what it is. If it is a secret, take it out before you post:"}
	for i, item := range left {
		if i == mostTold {
			lines = append(lines, fmt.Sprintf("  and %d more: read all of the text", len(left)-mostTold))
			break
		}
		word := item.(M)["word"].(string)
		if utf8.RuneCountInString(word) > mostShown {
			word = string([]rune(word)[:mostShown]) + "..."
		}
		lines = append(lines, fmt.Sprintf("  line %d: %s", item.(M)["line"], word))
	}
	return strings.Join(lines, "\n")
}
