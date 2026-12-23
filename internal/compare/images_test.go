package compare

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

func full(c string) string { return "sha256:" + strings.Repeat(c, 64) }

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
			r.imageRan = "s:sha256:" + strings.Repeat(id, 64)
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
		{full("d") + " " + full("d"), full("e") + " " + full("e") + " img:1", other},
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
		{"sha256:aaaaaaaaaaaa=a", "node:20=a", same},
		{"sha256:aaaaaaaaaaaa=a", full("a"), same},
		{"sha256:aaaaaaaaaaaa", full("a"), mayBeSame},
		{"aaaaaaaaaaaa", "node:20=a", mayBeSame},
		{"aaaaaaaaaaaa", "node:20=b", other},
		{"aaaaaaaaaaaa", "node:20", mayBeSame},
		{strings.Repeat("a", 64), full("a"), same},
		{"node", "node:latest", mayBeSame},
		{"node", "node:20", other},
		{"node:20", "docker.io/library/node:20", mayBeSame},
		{"node:20", "docker.io/library/node@d", mayBeSame},
		{"node:20", "ghcr.io/library/node:20", other},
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
	// what differs is shown, also beside names that do not
	show, how := images(imageRuns("img:1=a r1@c"), imageRuns("img:1=b r2@c"))
	if one, two := show(imageRuns("img:1=a")[0]), show(imageRuns("img:1=b")[0]); how != other || one == two || !strings.HasPrefix(one, "s:img:1 = sha256:a") {
		t.Errorf("%d: %s, %s", how, one, two)
	}
	show, _ = images(imageRuns("a@d a@e"), imageRuns("b@e b@e"))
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
	// many attempts, each with a value of its own, take no long time
	var b, a []Run
	for i := range 300 {
		b, a = append(b, Run{Network: strconv.Itoa(i)}), append(a, Run{Network: strconv.Itoa(299 - i)})
	}
	if get := func(r Run) string { return r.Network }; !mayBeAlike(b, a, get) || mayBeAlike(b, a[1:], get) {
		t.Error("300 attempts")
	}
}
