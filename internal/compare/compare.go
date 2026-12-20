// Package compare matches the asks of a "before" set of runs with the asks
// of an "after" set by fixed wording rules. It calls no model and gives the
// same answer for the same input every time. It sees asks, not causes: an
// ask that is not reported again is "gone", never "fixed".
package compare

import (
	"sort"
	"strings"
	"unicode"
)

// Ask is one ask of one run. Its id is only meaningful inside that run.
type Ask struct {
	Run, ID, Title, Behavior, Recheck string
}

// Ref names an ask where it was reported.
type Ref struct{ Run, ID string }

// Group is one ask of a side: the first report of it, and every run of that
// side that reported it in the same words.
type Group struct {
	Ask  Ask
	Seen []Ref
}

// Pair is a before ask beside an after ask, with how alike their words are
// (0 to 1). In a doubtful pair, a partner that is also half of a
// still-there pair is marked.
type Pair struct {
	Before, After                             Group
	Title, Behavior                           float64
	BeforeAlsoStillThere, AfterAlsoStillThere bool
}

// SideCounts counts the distinct asks of one side by group.
type SideCounts struct{ Gone, New, StillThere, MayBeSame int }

// Result holds the four groups. Every distinct ask of a side is counted in
// exactly one group of Counts.
type Result struct {
	Before, After int // distinct asks on each side
	Gone, New     []Group
	StillThere    []Pair
	MayBeSame     []Pair
	Counts        struct{ Before, After SideCounts }
}

// Thresholds on the share of common words (Dice, 0 to 1).
const (
	// Same: the titles have the same words in the same order and the requests
	// share at least SameBehavior of their words, or both title and request
	// share at least SameBoth.
	SameBehavior = 0.5
	SameBoth     = 0.8
	// Doubt: the titles or the requests share at least this much. Below it
	// on both, two asks are different asks.
	Doubt = 0.4
)

// stop words carry no meaning of their own in an ask.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an the and or of to in on at for from with by as is are be it its this that when while " +
		"should must can could would will so not no do does") {
		stop[w] = true
	}
}

// words are the lower-case letter and digit runs of a text, without stop
// words and without a plural "s".
func words(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if stop[w] {
			continue
		}
		if r := []rune(w); len(r) > 3 && r[len(r)-1] == 's' && r[len(r)-2] != 's' {
			w = string(r[:len(r)-1])
		}
		out = append(out, w)
	}
	return out
}

// dice is twice the common distinct words over the distinct words of both.
func dice(a, b []string) float64 {
	as, bs := map[string]bool{}, map[string]bool{}
	for _, w := range a {
		as[w] = true
	}
	for _, w := range b {
		bs[w] = true
	}
	if len(as) == 0 || len(bs) == 0 {
		return 0
	}
	common := 0
	for w := range as {
		if bs[w] {
			common++
		}
	}
	return 2 * float64(common) / float64(len(as)+len(bs))
}

// fold makes text comparable as written: lower case, single spaces.
func fold(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

const (
	different = iota
	doubtful
	same
)

type likeness struct {
	level           int
	title, behavior float64
}

func (l likeness) score() float64 { return l.title + l.behavior }

func alike(a, b Ask) likeness {
	at, bt, ab, bb := words(a.Title), words(b.Title), words(a.Behavior), words(b.Behavior)
	l := likeness{title: dice(at, bt), behavior: dice(ab, bb)}
	if fold(a.Title) == fold(b.Title) && fold(a.Behavior) == fold(b.Behavior) {
		if fold(a.Title)+fold(a.Behavior) == "" {
			return l // two asks without any text are not known to be one ask
		}
		l.level, l.title, l.behavior = same, 1, 1
		return l
	}
	sameTitle := len(at) > 0 && strings.Join(at, " ") == strings.Join(bt, " ")
	switch {
	case sameTitle && (l.behavior >= SameBehavior || len(ab) == 0 || len(bb) == 0):
		l.level = same
	case l.title >= SameBoth && l.behavior >= SameBoth:
		l.level = same
	case sameTitle || l.title >= Doubt || l.behavior >= Doubt:
		l.level = doubtful
	}
	return l
}

// group folds the asks of one side: an ask joins the first earlier ask it
// is the same as.
func group(asks []Ask) []Group {
	var out []Group
next:
	for _, a := range asks {
		for i := range out {
			if alike(out[i].Ask, a).level == same {
				out[i].Seen = append(out[i].Seen, Ref{a.Run, a.ID})
				continue next
			}
		}
		out = append(out, Group{Ask: a, Seen: []Ref{{a.Run, a.ID}}})
	}
	return out
}

// Distinct counts the asks of one side after folding repeats.
func Distinct(asks []Ask) int { return len(group(asks)) }

// Match groups the asks of each side, pairs the groups that are the same
// (best pairs first, one partner each), and sorts the rest: a left-over ask
// with a plausible partner anywhere on the other side is doubtful; only an
// ask with no plausible partner is gone (before) or new (after).
func Match(before, after []Ask) Result {
	bg, ag := group(before), group(after)
	r := Result{Before: len(bg), After: len(ag)}
	like := make([][]likeness, len(bg))
	type cand struct {
		b, a int
		l    likeness
	}
	var sames []cand
	for i := range bg {
		like[i] = make([]likeness, len(ag))
		for j := range ag {
			like[i][j] = alike(bg[i].Ask, ag[j].Ask)
			if like[i][j].level == same {
				sames = append(sames, cand{i, j, like[i][j]})
			}
		}
	}
	sort.SliceStable(sames, func(x, y int) bool { return sames[x].l.score() > sames[y].l.score() })
	bUsed, aUsed := make([]bool, len(bg)), make([]bool, len(ag))
	bPartner := make([]int, len(bg))
	for _, c := range sames {
		if !bUsed[c.b] && !aUsed[c.a] {
			bUsed[c.b], aUsed[c.a] = true, true
			bPartner[c.b] = c.a
		}
	}
	paired := map[[2]int]bool{}
	for i, j := range bPartner { // in before order
		if bUsed[i] {
			r.StillThere = append(r.StillThere, Pair{Before: bg[i], After: ag[j], Title: like[i][j].title, Behavior: like[i][j].behavior})
		}
	}
	doubt := func(i, j int) {
		if paired[[2]int{i, j}] {
			return
		}
		paired[[2]int{i, j}] = true
		r.MayBeSame = append(r.MayBeSame, Pair{Before: bg[i], After: ag[j], Title: like[i][j].title, Behavior: like[i][j].behavior,
			BeforeAlsoStillThere: bUsed[i], AfterAlsoStillThere: aUsed[j]})
	}
	for i := range bg {
		if bUsed[i] {
			continue
		}
		best := -1
		for j := range ag {
			if like[i][j].level != different && (best < 0 || like[i][j].score() > like[i][best].score()) {
				best = j
			}
		}
		if best < 0 {
			r.Gone = append(r.Gone, bg[i])
			r.Counts.Before.Gone++
			continue
		}
		r.Counts.Before.MayBeSame++
		doubt(i, best)
	}
	for j := range ag {
		if aUsed[j] {
			continue
		}
		best := -1
		for i := range bg {
			if like[i][j].level != different && (best < 0 || like[i][j].score() > like[best][j].score()) {
				best = i
			}
		}
		if best < 0 {
			r.New = append(r.New, ag[j])
			r.Counts.After.New++
			continue
		}
		r.Counts.After.MayBeSame++
		doubt(best, j)
	}
	r.Counts.Before.StillThere, r.Counts.After.StillThere = len(r.StillThere), len(r.StillThere)
	return r
}
