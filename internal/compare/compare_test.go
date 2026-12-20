package compare

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func ask(run, id, title, behavior string) Ask {
	return Ask{Run: run, ID: id, Title: title, Behavior: behavior}
}

func titles(groups []Group) string {
	var out []string
	for _, g := range groups {
		out = append(out, g.Ask.Title)
	}
	return strings.Join(out, " | ")
}

var (
	quick    = ask("b", "ASK-001", "Make the quick-start export command executable", "Use the supported --output flag in the quick start, with a copyable CSV example.")
	progress = ask("b", "ASK-002", "Expose progress while a CSV export is running", "Emit bounded progress on stderr and a final structured completion result.")
	choose   = ask("b", "ASK-003", "Explain when to choose export instead of dump", "State the output formats and intended use of both commands in top-level help.")
)

func on(run, id string, a Ask) Ask {
	a.Run, a.ID = run, id
	return a
}

func TestSameWordsAreStillThereWhateverTheIDOrOrder(t *testing.T) {
	r := Match([]Ask{quick, progress, choose}, []Ask{on("a", "ASK-001", choose), on("a", "ASK-002", quick)})
	if len(r.StillThere) != 2 || titles(r.Gone) != progress.Title || len(r.New) != 0 || len(r.MayBeSame) != 0 {
		t.Fatalf("%+v", r)
	}
	if r.StillThere[0].Before.Ask.ID != "ASK-001" || r.StillThere[0].After.Ask.ID != "ASK-002" {
		t.Errorf("pairs follow the before order: %+v", r.StillThere[0])
	}
}

func TestARewordedAskIsNeverCalledGone(t *testing.T) {
	reworded := ask("a", "ASK-001", "Quick-start export command should run as documented", "Document the --output flag in the quick start and give a CSV example that can be copied.")
	r := Match([]Ask{quick, progress}, []Ask{reworded})
	if titles(r.Gone) != progress.Title {
		t.Errorf("gone: %s", titles(r.Gone))
	}
	if len(r.MayBeSame) != 1 || r.MayBeSame[0].Before.Ask.ID != "ASK-001" || r.MayBeSame[0].After.Ask.ID != "ASK-001" {
		t.Fatalf("may be the same: %+v", r.MayBeSame)
	}
	if len(r.New) != 0 || len(r.StillThere) != 0 {
		t.Errorf("a doubtful pair is neither new nor still there: %+v", r)
	}
}

func TestNearEqualTitlesAreNotCalledTheSameAsk(t *testing.T) {
	out := ask("b", "ASK-001", "Document the --out flag", "Say in the help that --out names the target file.")
	format := ask("b", "ASK-002", "Document the --format flag", "List the values --format accepts: csv, json and yaml.")
	r := Match([]Ask{out, format}, []Ask{on("a", "ASK-001", format)})
	if len(r.StillThere) != 1 || r.StillThere[0].Before.Ask.Title != format.Title {
		t.Fatalf("still there: %+v", r.StillThere)
	}
	if len(r.Gone) != 0 || len(r.MayBeSame) != 1 || r.MayBeSame[0].Before.Ask.Title != out.Title || !r.MayBeSame[0].AfterAlsoStillThere {
		t.Errorf("the other flag is a doubt for a person, not gone and not the same: %+v", r)
	}
	// two different asks under one title
	a := ask("b", "ASK-001", "Improve the error message", "Name the missing config file in the error.")
	b := ask("a", "ASK-001", "Improve the error message", "Print the HTTP status when the upload is refused.")
	r = Match([]Ask{a}, []Ask{b})
	if len(r.StillThere) != 0 || len(r.MayBeSame) != 1 {
		t.Errorf("same title, other request: %+v", r)
	}
}

func TestNoAsksOnOneSideOrBoth(t *testing.T) {
	r := Match([]Ask{quick}, nil)
	if titles(r.Gone) != quick.Title || len(r.New)+len(r.StillThere)+len(r.MayBeSame) != 0 {
		t.Errorf("%+v", r)
	}
	r = Match(nil, []Ask{quick})
	if titles(r.New) != quick.Title || len(r.Gone)+len(r.StillThere)+len(r.MayBeSame) != 0 {
		t.Errorf("%+v", r)
	}
	r = Match(nil, nil)
	if len(r.Gone)+len(r.New)+len(r.StillThere)+len(r.MayBeSame) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestAnAskSeenInSeveralAttemptsIsOneAsk(t *testing.T) {
	r := Match([]Ask{on("r1", "ASK-001", quick), on("r1", "ASK-002", progress), on("r2", "ASK-001", progress), on("r3", "ASK-004", quick)},
		[]Ask{on("x1", "ASK-001", progress)})
	if len(r.Gone) != 1 || len(r.Gone[0].Seen) != 2 || r.Gone[0].Seen[1] != (Ref{Run: "r3", ID: "ASK-004"}) {
		t.Fatalf("gone: %+v", r.Gone)
	}
	if len(r.StillThere) != 1 || len(r.StillThere[0].Before.Seen) != 2 || len(r.StillThere[0].After.Seen) != 1 {
		t.Errorf("still there: %+v", r.StillThere)
	}
	if r.Before != 2 || r.After != 1 {
		t.Errorf("distinct asks: %d and %d", r.Before, r.After)
	}
}

func TestTwoAsksMergedIntoOneLeaveADoubtNotAGoneAsk(t *testing.T) {
	// both before asks match the one after ask word for word in the title
	a := ask("b", "ASK-001", "Report export progress", "Print a progress line every five seconds on stderr.")
	b := ask("b", "ASK-002", "Report export progress", "Print a final line with the row count when the export ends.")
	merged := ask("a", "ASK-001", "Report export progress", "Print a progress line every five seconds on stderr and a final line with the row count.")
	r := Match([]Ask{a, b}, []Ask{merged})
	if len(r.Gone) != 0 || len(r.StillThere)+len(r.MayBeSame) != 2 {
		t.Errorf("%+v", r)
	}
}

func TestEveryAskLandsInExactlyOneGroupAndTheAnswerNeverChanges(t *testing.T) {
	before := []Ask{quick, progress, choose, ask("b", "ASK-004", "", ""), ask("b", "ASK-005", "???", "!!!"),
		ask("b", "ASK-006", "Document the --out flag", "x"), ask("b", "ASK-007", "Document the --format flag", "y")}
	after := []Ask{on("a", "ASK-001", progress), ask("a", "ASK-002", "Document the --format option", "y"),
		ask("a", "ASK-003", "???", "!!!"), ask("a", "ASK-004", "Export quick-start command: make it executable", "")}
	first := Match(before, after)
	for i := 0; i < 20; i++ {
		if got := Match(before, after); !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, got, first)
		}
	}
	still := map[Ref]bool{}
	for _, p := range first.StillThere {
		still[p.Before.Seen[0]] = true
	}
	doubtBefore := 0
	for ref := range refs(first.MayBeSame, func(p Pair) Group { return p.Before }) {
		if !still[ref] {
			doubtBefore++
		}
	}
	if got := len(first.Gone) + len(first.StillThere) + doubtBefore; got != first.Before {
		t.Errorf("before asks: %d in groups, %d in all: %+v", got, first.Before, first)
	}
	if first.Counts.Before.Gone+first.Counts.Before.StillThere+first.Counts.Before.MayBeSame != first.Before ||
		first.Counts.After.New+first.Counts.After.StillThere+first.Counts.After.MayBeSame != first.After {
		t.Errorf("counts do not add up: %+v of %d and %d", first.Counts, first.Before, first.After)
	}
	// an ask with identical odd text on both sides is the same ask
	found := false
	for _, p := range first.StillThere {
		found = found || p.Before.Ask.Title == "???"
	}
	if !found {
		t.Errorf("identical text must match: %+v", first.StillThere)
	}
}

func refs(pairs []Pair, side func(Pair) Group) map[Ref]bool {
	out := map[Ref]bool{}
	for _, p := range pairs {
		out[side(p).Seen[0]] = true
	}
	return out
}

func TestSwappingTheSidesSwapsGoneAndNew(t *testing.T) {
	before, after := []Ask{quick, progress, choose}, []Ask{on("a", "ASK-001", progress), ask("a", "ASK-002", "Check authorization before an export", "Provide a preflight.")}
	r, s := Match(before, after), Match(after, before)
	if titles(r.Gone) != titles(s.New) || titles(r.New) != titles(s.Gone) || len(r.StillThere) != len(s.StillThere) {
		t.Errorf("%+v\n%+v", r, s)
	}
}

// "Still there" is said only for the same words: a pair that differs in any
// word is a doubt for a person, whatever the word is.
func TestOnlyTheSameWordsAreStillThere(t *testing.T) {
	for _, c := range [][4]string{
		{"Export should not print progress", "Print nothing while exporting.", "Export should print progress", "Print nothing while exporting."},
		{"Retry on failure", "Do retry the upload after a failure.", "Retry on failure", "Do not retry the upload after a failure."},
		{"Improve the docs", "", "Improve the docs", "Delete the telemetry endpoint and rotate all keys."},
		{"Copy files from host to container", "x y z", "Copy files from container to host", "x y z"},
		{"Fix the export flag", "Accept --out as the flag.", "Fix the export flag", "Accept --output as the flag."},
		{"Support C", "Add a C target.", "Support C++", "Add a C target."},
		{"Explain the -v flag", "Say what it does.", "Explain the -V flag", "Say what it does."},
		{"Enable telemetry by default in the CLI", "Turn it on for new installs.", "Disable telemetry by default in the CLI", "Turn it on for new installs."},
	} {
		r := Match([]Ask{ask("b", "ASK-001", c[0], c[1])}, []Ask{ask("a", "ASK-001", c[2], c[3])})
		if len(r.StillThere) != 0 || len(r.MayBeSame) != 1 || len(r.Gone)+len(r.New) != 0 {
			t.Errorf("%q / %q against %q / %q: %+v", c[0], c[1], c[2], c[3], r)
		}
	}
	// spacing alone is not a difference
	r := Match([]Ask{ask("b", "ASK-001", "Report  export progress ", "Print a\nline.")}, []Ask{ask("a", "ASK-009", "Report export progress", "Print a line.")})
	if len(r.StillThere) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestTwoDifferentAsksOfOneRunStayTwo(t *testing.T) {
	if n := Distinct([]Ask{ask("b", "ASK-001", "Export should print progress", "x"), ask("b", "ASK-002", "Export should not print progress", "x")}); n != 2 {
		t.Errorf("distinct: %d", n)
	}
}

// Words that moved between the title and the request, or changed their ending, are still a doubt, not a gone ask.
func TestMovedOrInflectedWordsAreADoubt(t *testing.T) {
	for _, c := range [][4]string{
		{"Document the retry flag", "Explain when uploads are retried.", "Explain when uploads are retried", "Document the retry flag."},
		{"Document exporting", "", "Documentation for export", ""},
	} {
		r := Match([]Ask{ask("b", "ASK-001", c[0], c[1])}, []Ask{ask("a", "ASK-001", c[2], c[3])})
		if len(r.MayBeSame) != 1 || len(r.Gone) != 0 {
			t.Errorf("%q against %q: %+v", c[0], c[2], r)
		}
	}
}

// The most alike doubtful pairs come first.
func TestDoubtfulPairsAreListedMostAlikeFirst(t *testing.T) {
	r := Match([]Ask{ask("b", "ASK-001", "Check authorization before an export starts", "p"), ask("b", "ASK-002", "Document the --out flag", "q")},
		[]Ask{ask("a", "ASK-001", "Document the --out flag in help", "q"), ask("a", "ASK-002", "Check login before an export", "r")})
	if len(r.MayBeSame) != 2 || r.MayBeSame[0].Before.Ask.ID != "ASK-002" {
		t.Errorf("%+v", r.MayBeSame)
	}
}

func TestManyAsksAreMatchedQuickly(t *testing.T) {
	var before, after []Ask
	for i := 0; i < 3000; i++ {
		before = append(before, ask("b", "ASK", strings.Repeat("word ", i%7)+"alpha "+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)), "request number "+strings.Repeat("x", i%50)))
		after = append(after, ask("a", "ASK", strings.Repeat("word ", i%5)+"beta "+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)), "other "+strings.Repeat("y", i%50)))
	}
	done := make(chan Result, 1)
	go func() { done <- Match(before, after) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("3000 asks a side took more than 20 seconds")
	}
}

// The texts are compared as two texts: no character in one can stand for the border between them.
func TestTitleAndRequestAreNeverRunTogether(t *testing.T) {
	r := Match([]Ask{ask("b", "ASK-001", "a\x00b", "c")}, []Ask{ask("a", "ASK-001", "a", "b\x00c")})
	if len(r.StillThere) != 0 {
		t.Errorf("%+v", r)
	}
	if n := Distinct([]Ask{ask("b", "ASK-001", "a\x00b", ""), ask("b", "ASK-002", "a", "b\x00")}); n != 2 {
		t.Errorf("distinct: %d", n)
	}
}

func TestAShortPluralIsTheSameWord(t *testing.T) {
	r := Match([]Ask{ask("b", "ASK-001", "Document the retry limit", "State the limit for logs.")}, []Ask{ask("a", "ASK-001", "Retry limits lack documentation", "Say what the log limits are.")})
	if len(r.MayBeSame) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestMedianOfAnEvenCountAndOfHugeValues(t *testing.T) {
	if m, ok := Median([]float64{4, 1, 3, 2}); !ok || m != 2.5 {
		t.Errorf("median: %v", m)
	}
	if m, _ := Median([]float64{1.7e308, 1.7e308}); m != 1.7e308 {
		t.Errorf("median: %v", m)
	}
	if _, ok := Median(nil); ok {
		t.Error("no values, no median")
	}
}

func TestAPluralOrALongerEndingAloneIsADoubt(t *testing.T) {
	for _, c := range [][2]string{{"Logs", "Log"}, {"Exporting", "Export"}} {
		if r := Match([]Ask{ask("b", "ASK-001", c[0], "")}, []Ask{ask("a", "ASK-001", c[1], "")}); len(r.MayBeSame) != 1 {
			t.Errorf("%v: %+v", c, r)
		}
	}
}
