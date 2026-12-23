package compare

import (
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func imageRuns(names string) (runs []Run) {
	for _, name := range strings.Fields(names) {
		name, id, _ := strings.Cut(name, "=")
		r := Run{Image: "s:" + name}
		if name == "none" {
			r.Image = notSet
		}
		if name == "?" {
			r.Image = ""
		}
		if id != "" {
			r.imageRan = "s:sha256:" + id
		} else if strings.HasPrefix(name, "sha256:") {
			r.imageRan = r.Image
		}
		runs = append(runs, r)
	}
	return runs
}

// A difference that no unknown image can explain is one, in any order of sides and attempts.
func TestImagesOfSeveralAttempts(t *testing.T) {
	for _, c := range []struct {
		before, after string
		want          sameness
	}{
		{"none", "none", same},
		{"none", "img:1 img@d", other},
		{"none", "?", mayBeSame},
		{"img:1 img:1", "img:2 img:2", other},
		{"img:1 img:1", "img:2 img@d", other},
		{"img:1 img:1", "img:1 img@d", mayBeSame},
		{"sha256:d sha256:d", "sha256:e sha256:e img:1", other},
		{"img:1 img:1", "other:1 img@d", other},
		{"mirror/img@d", "img@d img:1", other},
		{"mirror/img@d img@d", "img:1 img:1", other},
		{"a@d", "b@d b@d", same},
		{"a@d a@e", "b@e b@e", other},
		{"img:1=d", "img:1=e img:1", other},
		{"img:1=d img:2=e", "img:3=e img:3=d", same},
		{"img:1=d", "img:1", mayBeSame},
		{"img:1=d", "img:2", other},
		{"reg:5000/img", "reg:5000/img@d", mayBeSame},
	} {
		for range 8 {
			before, after := imageRuns(c.before), imageRuns(c.after)
			rand.Shuffle(len(before), func(i, j int) { before[i], before[j] = before[j], before[i] })
			rand.Shuffle(len(after), func(i, j int) { after[i], after[j] = after[j], after[i] })
			_, there := images(before, after)
			_, back := images(after, before)
			if there != c.want || back != c.want {
				t.Fatalf("%s -> %s: %d, back %d, want %d", c.before, c.after, there, back, c.want)
			}
		}
	}
	show, _ := images(imageRuns("a@d a@e"), imageRuns("b@e b@e"))
	if got := show(imageRuns("b@e")[0]); got != "s:b@e" {
		t.Errorf("shown: %s", got)
	}
}

// pairUp without unknown values is the same as equal shares; with one, no known value may be left over.
func TestPairUpAgreesWithShares(t *testing.T) {
	for range 20000 {
		side := func(values string) (out []Run) {
			for range 1 + rand.Intn(5) {
				out = append(out, Run{Network: string(values[rand.Intn(len(values))])})
			}
			return out
		}
		get := func(r Run) string { return strings.TrimSpace(r.Network) }
		b, a := side("abc"), side("abc")
		if got, want := mayBeAlike(b, a, get), sameShares(tally(b, get), tally(a, get), len(b), len(a)); got != want {
			t.Fatalf("%v %v: %v", b, a, got)
		}
		b, a = side("ab "), side("abc ")
		// Hall's rule by hand: known values that lack a partner need the other side's unknown ones.
		cb, ca := tally(b, get), tally(a, get)
		lackB, lackA := 0, 0
		for _, v := range []string{"a", "b", "c"} {
			lackB += max(0, cb[v]*len(a)-ca[v]*len(b))
			lackA += max(0, ca[v]*len(b)-cb[v]*len(a))
		}
		want := lackB <= ca[""]*len(b) && lackA <= cb[""]*len(a)
		if got := mayBeAlike(b, a, get); got != want {
			t.Fatalf("%v %v: %v, want %v", cb, ca, got, want)
		}
	}
	if mayBeAlike([]Run{{Network: "a"}, {Network: "b"}, {}}, []Run{{Network: "c"}, {Network: "d"}, {}}, func(r Run) string { return r.Network }) {
		t.Error("one unknown attempt cannot be two others")
	}
	if slices.Contains([]bool{true}, pairUp(1, 1, func(_, _ int) bool { return false })) {
		t.Error("no match")
	}
}
