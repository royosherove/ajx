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
// a date, a number with a unit, an option, a variable, a file, a package, an
// ordinary word or name, a digest or an id with its name in front. A password
// that looks like one of these is not seen.

const (
	leftOpen, leftClose = "([{<\"'`_", ",;:.)]}>\"'`_"
	oddSigns            = "!@#$%^&*~?+"
	idText              = `(?:[0-9a-f]{7,}|[0-9A-F]{7,}|[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})`
	idName              = `(?:^|[^a-z])(?:(?:sha[0-9]*|md5|digest|commit|tree|rev|revision)["'` + "`" + `]?[:= -]{1,3}|(?:etag|id|trace|span|request|build|image|job|run)["'` + "`" + `]?[ ]?[:=-][ ]?)["'` + "`" + `(<]?|/[A-Za-z0-9_./-]+@`
	plainName           = `(?:[A-Z]?[a-z]{2,}(?:[A-Z][a-z]{2,})*[0-9]?|[A-Z]{2,}[0-9]?|[A-Za-z]?[0-9]?)`

	mostTold, mostShown, mostLines = 20, 80, 5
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
	namedIDRe    = whole("(?:[a-z_./@-]*(?:" + idName + `))` + idText + `|(?:sha[0-9]+[:-]|h1:)[a-z0-9+/=]+`)
	namedRe      = whole(`[$][{(]*[A-Za-z_][A-Za-z_.]*[0-9]?[A-Za-z_.]*[)}]*|%[A-Za-z_]+%?|--?[A-Za-z][A-Za-z-]*(?:=.*)?|[<>=~^v]*[0-9]+(?:[.][0-9]+)+(?:[-+.][A-Za-z0-9.+-]*|[a-z]{0,5}[0-9]*)|[0-9]{4}-[0-9]{2}(?:-[0-9TZ:._+-]*)?|[0-9.,:+-]+[A-Za-z%]{0,4}|0[xXob][0-9A-Fa-f]{1,16}` +
		`|@?[A-Za-z][A-Za-z0-9_./-]*@[~^v]*[0-9]+(?:[.][0-9]+)+.*|@?[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_./-]*@v?[0-9]{1,2}|(?:[a-z0-9]+-)+[a-z0-9]{8,10}-[a-z0-9]{5}` +
		`|` + plainName + `(?:[-_./]` + plainName + `)*`)
	fileRe     = whole(`[A-Za-z0-9_./@+-]*[.][a-z]{1,5}[0-9]?(?:(?::[0-9]+)+(?::[a-z]*)?)?`)
	leftCallRe = atStart(`[A-Za-z_.0-9]*[A-Za-z_]{3}[0-9]*[(\[{]`)
	quotedInRe = regexp.MustCompile("[^\"'`][\"'`]+[^\"'`,;:)\\]}]")
	slashedRe  = whole(`[A-Za-z0-9+/]{16,}`)
	base64Re   = whole(`[A-Za-z0-9+/]{14,}={1,2}`)
	notASCIIRe = regexp.MustCompile(`[^\x00-\x7f]`)
	productRe  = whole(`(?i:u?int[0-9]+|float[0-9]+|(?:linux|win|arm|amd|node|python|base|rsa|aes|oauth|fips|edwards|curve|macos|ssh-ed)-?[0-9]+(?:-(?:arm|x|amd)[0-9]+)?)`)
	// Words with a number, as people make them: Welcome1, Summer-2024, 2024Silver, winter21monkey, P@ssword.
	byHandRe     = whole(`[A-Z][a-z]{3,}[0-9]|[a-z]{6,}[0-9]|[a-z]{4,}[0-9][a-z]{4,}|[A-Z][a-z]+(?:[-_.][A-Z][a-z]+)+[-_.]?[0-9]|(?:[A-Za-z]{2,}[-_.])*[A-Za-z]{4,}(?:[-_.][A-Za-z]{2,})*[-_.]?[0-9]{2,}(?:[A-Za-z]{3,})?(?:[-_.][A-Za-z]{3,})*|[A-Z][a-z]{2}[0-9]{4}|[0-9]{2,}[A-Za-z]{4,}|[0-9]{4}[-_.][A-Za-z]{4,}|[A-Z][a-z]?[@$!][A-Za-z$]{3,}`)
	codeRe       = whole(`[0-9]{4,8}|[A-Za-z0-9]{3,6}(?:-[A-Za-z0-9]{3,6})+`)
	codeBeforeRe = regexp.MustCompile(`(?:^|[^a-z])(?:pin|otp|passcode|(?:one-time|verification|recovery|backup|security|2fa|mfa|login|your) codes?)[^a-z0-9]{1,4}(?:(?:is|was|of)[^a-z0-9]{1,3})?\z`)
	leftMarkerRe = regexp.MustCompile(markers + `|^removed>`) // one that was broken over two lines
	boldSigns    = []string{"**", "~~"}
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
	case mixed && (size >= 16 || byHandRe.MatchString(strings.TrimLeft(word, "$%-!"))):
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
}

// wordsLeft lists them with their lines, the most made first.
func wordsLeft(text string) (found []leftWord) {
	at := map[string]int{} // where a word is in found
	told := 0
	for i, line := range strings.Split(text, "\n") {
		line = leftMarkerRe.ReplaceAllStringFunc(line, asBlanks)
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
			if score >= least {
				k, seen := at[word]
				if !seen {
					k = len(found)
					at[word], found = k, append(found, leftWord{score: score, word: word})
				}
				if n := int64(i + 1); !slices.Contains(found[k].lines, any(n)) {
					found[k].lines = append(found[k].lines, n)
					told++
				}
			}
			return score >= least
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
				if utf8.RuneCountInString(word[s[0]:s[1]]) <= mostShown && look(w[0]+s[0], w[0]+s[1], least) {
					continue
				}
				for _, p := range leftPartRe.FindAllStringIndex(word[s[0]:s[1]], -1) {
					look(w[0]+s[0]+p[0], w[0]+s[0]+p[1], 1)
				}
			}
			if told == count && quotedInRe.MatchString(word) {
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
		return "AJX names no other word in " + name + ". That is no proof: it misses a password that looks like an ordinary word or name."
	}
	lines := []string{"Still in " + name + ", and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post:"}
	for i, item := range left {
		if i == mostTold {
			lines = append(lines, fmt.Sprintf("  and %d more: read all of the text", len(left)-mostTold))
			break
		}
		word := item.(M)["word"].(string)
		if utf8.RuneCountInString(word) > mostShown {
			word = string([]rune(word)[:mostShown]) + "..."
		}
		var at []string
		for k, n := range item.(M)["lines"].([]any) {
			if k == mostLines {
				at = append(at, "...")
				break
			}
			at = append(at, fmt.Sprint(n))
		}
		lines = append(lines, "  line "+strings.Join(at, ", ")+": "+word)
	}
	return strings.Join(lines, "\n")
}
