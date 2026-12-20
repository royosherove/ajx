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

// Group is one ask of a side: the first report of it, and every report of
// that side with the same title and the same request, word for word.
type Group struct {
	Ask  Ask
	Seen []Ref
}

// Pair is a before ask beside an after ask, with how alike their words are
// (0 to 1). In a doubtful pair, a partner that is also half of a
// still-there pair is marked.
type Pair struct {
	Before, After Group
	// Title, Behavior and Overall are the share of common words in the
	// titles, in the requests, and in both texts taken together.
	Title, Behavior, Overall                  float64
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

// Doubt is the share of common words (Dice, 0 to 1) from which two asks may
// be the same ask: in their titles, in their requests, or in both texts
// taken together. Below it on all three, two asks are different asks.
const Doubt = 0.4

// stop words carry no meaning of their own in an ask.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an the and or of to in on at for from with by as is are be it its this that when while " +
		"should must can could would will so do does") {
		stop[w] = true
	}
}

// stem is how much of a word is compared: "export" and "exporting",
// "document" and "documentation" count as one word. It only ever widens a
// doubt; it never makes two asks the same.
const stem = 6

// words are the lower-case letter and digit runs of a text, without stop
// words, each cut to its first letters.
func words(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if stop[w] {
			continue
		}
		if r := []rune(w); len(r) > stem {
			w = string(r[:stem])
		}
		out = append(out, w)
	}
	return out
}

// fold is a text as written, with single spaces: the only thing "the same
// words" forgives is spacing.
func fold(s string) string { return strings.Join(strings.Fields(s), " ") }

// prepared is a group with its texts ready to compare: each distinct word
// as a number, sorted.
type prepared struct {
	exact                string // folded title and request; "" when the ask has no text
	title, behavior, all []int32
}

type dictionary map[string]int32

func (d dictionary) set(texts ...string) []int32 {
	seen := map[int32]bool{}
	var out []int32
	for _, text := range texts {
		for _, w := range words(text) {
			id, ok := d[w]
			if !ok {
				id = int32(len(d))
				d[w] = id
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (d dictionary) prepare(a Ask) prepared {
	p := prepared{title: d.set(a.Title), behavior: d.set(a.Behavior), all: d.set(a.Title, a.Behavior)}
	if t, b := fold(a.Title), fold(a.Behavior); t+b != "" {
		p.exact = t + "\x00" + b
	}
	return p
}

// dice is twice the common words over the words of both.
func dice(a, b []int32) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	common := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			common++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return 2 * float64(common) / float64(len(a)+len(b))
}

const (
	different = iota
	doubtful
	same
)

type likeness struct {
	level                    int
	title, behavior, overall float64
}

func (l likeness) score() float64 { return l.title + l.behavior + l.overall }

// alike: two asks are the same only when title and request are the same
// word for word. Any other pair with enough common words is a doubt.
func alike(a, b prepared) likeness {
	if a.exact != "" && a.exact == b.exact {
		return likeness{same, 1, 1, 1}
	}
	l := likeness{title: dice(a.title, b.title), behavior: dice(a.behavior, b.behavior), overall: dice(a.all, b.all)}
	if l.title >= Doubt || l.behavior >= Doubt || l.overall >= Doubt {
		l.level = doubtful
	}
	return l
}

// group folds the asks of one side: an ask joins an earlier ask with the
// same title and request. An ask without any text stays on its own.
func group(asks []Ask) []Group {
	var out []Group
	first := map[string]int{}
	for _, a := range asks {
		key := fold(a.Title) + "\x00" + fold(a.Behavior)
		if i, ok := first[key]; ok && key != "\x00" {
			out[i].Seen = append(out[i].Seen, Ref{a.Run, a.ID})
			continue
		}
		first[key] = len(out)
		out = append(out, Group{Ask: a, Seen: []Ref{{a.Run, a.ID}}})
	}
	return out
}

// Distinct counts the asks of one side after folding repeats.
func Distinct(asks []Ask) int { return len(group(asks)) }

// Match groups the asks of each side, pairs the groups that are the same
// (one partner each), and sorts the rest: a left-over ask with a plausible
// partner anywhere on the other side is doubtful; only an ask with no
// plausible partner is gone (before) or new (after). Doubtful pairs are
// listed most alike first.
func Match(before, after []Ask) Result {
	bg, ag := group(before), group(after)
	r := Result{Before: len(bg), After: len(ag)}
	words := dictionary{}
	bp, ap := make([]prepared, len(bg)), make([]prepared, len(ag))
	for i := range bg {
		bp[i] = words.prepare(bg[i].Ask)
	}
	exact := map[string]int{}
	for j := range ag {
		ap[j] = words.prepare(ag[j].Ask)
		if ap[j].exact != "" {
			exact[ap[j].exact] = j
		}
	}
	bUsed, aUsed := make([]bool, len(bg)), make([]bool, len(ag))
	for i := range bg { // a side holds each exact text once, so a pair has one partner each
		if j, ok := exact[bp[i].exact]; ok && bp[i].exact != "" {
			bUsed[i], aUsed[j] = true, true
			r.StillThere = append(r.StillThere, Pair{Before: bg[i], After: ag[j], Title: 1, Behavior: 1, Overall: 1})
		}
	}
	// the best plausible partner of each left-over ask, among every ask of the other side
	bBest, aBest := make([]int, len(bg)), make([]int, len(ag))
	bLike, aLike := make([]likeness, len(bg)), make([]likeness, len(ag))
	for i := range bBest {
		bBest[i] = -1
	}
	for j := range aBest {
		aBest[j] = -1
	}
	for i := range bg {
		for j := range ag {
			if bUsed[i] && aUsed[j] {
				continue
			}
			l := alike(bp[i], ap[j])
			if l.level == different {
				continue
			}
			if !bUsed[i] && (bBest[i] < 0 || l.score() > bLike[i].score()) {
				bBest[i], bLike[i] = j, l
			}
			if !aUsed[j] && (aBest[j] < 0 || l.score() > aLike[j].score()) {
				aBest[j], aLike[j] = i, l
			}
		}
	}
	paired := map[[2]int]bool{}
	doubt := func(i, j int, l likeness) {
		if paired[[2]int{i, j}] {
			return
		}
		paired[[2]int{i, j}] = true
		r.MayBeSame = append(r.MayBeSame, Pair{Before: bg[i], After: ag[j], Title: l.title, Behavior: l.behavior, Overall: l.overall,
			BeforeAlsoStillThere: bUsed[i], AfterAlsoStillThere: aUsed[j]})
	}
	for i := range bg {
		switch {
		case bUsed[i]:
		case bBest[i] < 0:
			r.Gone = append(r.Gone, bg[i])
			r.Counts.Before.Gone++
		default:
			r.Counts.Before.MayBeSame++
			doubt(i, bBest[i], bLike[i])
		}
	}
	for j := range ag {
		switch {
		case aUsed[j]:
		case aBest[j] < 0:
			r.New = append(r.New, ag[j])
			r.Counts.After.New++
		default:
			r.Counts.After.MayBeSame++
			doubt(aBest[j], j, aLike[j])
		}
	}
	sort.SliceStable(r.MayBeSame, func(x, y int) bool {
		return r.MayBeSame[x].Title+r.MayBeSame[x].Behavior+r.MayBeSame[x].Overall > r.MayBeSame[y].Title+r.MayBeSame[y].Behavior+r.MayBeSame[y].Overall
	})
	r.Counts.Before.StillThere, r.Counts.After.StillThere = len(r.StillThere), len(r.StillThere)
	return r
}
