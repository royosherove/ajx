package runner

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/reporter"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// A command of a later attempt deletes the reports of an earlier one (the Python suite: test_kept.py).

var withArchive = []string{"prepare", "execute", "verify", "teardown", "render", "archive"}

func (k *keptTrial) gone(out string) string {
	var said []string
	for _, part := range NotBack(TrialOnRecord(out), nil, nil, false) {
		said = append(said, ProjectLine(part))
	}
	return strings.Join(said, "\n")
}

func TestReportsThatALaterAttemptDeletesComeBack(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] || { mkdir -p \"$OLDPWD/s\"; echo a > \"$OLDPWD/s/a\"; ln -s a \"$OLDPWD/s/l\"; chmod 555 \"$OLDPWD/s\"; }; "+
		"[ -e n ] && { ls -lR "+out+"/runs/a-r1/workspace | awk '{print $1, $5, $9}' > before; chmod -R u+w "+out+"; rm -rf "+out+"; }; touch n", 2)
	k.run(path, false, withArchive...)
	k.sh("ls -lR " + out + "/runs/a-r1/workspace | awk '{print $1, $5, $9}' | cmp - before && test -L " + out + "/runs/a-r1/workspace/s/l && test -e " + out + "/.gitignore && test -e " + out + "/task-prompt.md && test ! -e state/ajx/kept/*/reports")
	if said := strings.Join(k.said, "\n"); strings.Count(said, "NOTE reports of a-r1, a-r2 were gone: something deleted them") != 1 || !strings.Contains(said, "wrote there meanwhile can be lost") || k.gone(out) != "" {
		t.Fatal(said, k.gone(out))
	}
	k.run(path, true, "teardown", "render")                        // it is no copy of another attempt
	k.sh("chmod -R u+w " + out + "; rm -rf " + out + "/runs/a-r1") // by the person, between two commands
	k.said = nil
	if k.run(path, false, "render"); k.gone(out) != "" || strings.Contains(strings.Join(k.said, "\n"), "were gone") {
		t.Fatal(k.said, k.gone(out))
	}
	k.sh("test ! -e " + out + "/runs/a-r1/verify.json")
}

// Reports of an attempt that is not finished were committed before its checks; then a tool puts these in the place of all.
func TestTheChecksOfAnUnfinishedAttemptComeBack(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && { rm -rf "+out+"/runs/a-r1; cp -r old "+out+"/runs/a-r1; }; touch n", 2)
	one := func(id string, stages ...string) {
		if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: stages, Log: func(string) {}}); err != nil {
			t.Fatal(err)
		}
	}
	one("a-r1", "prepare", "execute")
	k.sh("cp -r " + out + "/runs/a-r1 old")
	one("a-r1", "verify")
	one("a-r2", "prepare", "execute")
	k.sh("grep -q succeeded " + out + "/runs/a-r1/verify.json && test -e " + out + "/runs/a-r1/teardown.json && grep -q '\"verify\"' " + out + "/runs/a-r1/state.json && test ! -e " + out + "/replaced/a-r1-*/verify.json")
}

// `git checkout .` of reports that were committed, and made anew since.
func TestOtherReportsInThePlaceOfTheLastAreMovedAside(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && { cp -r "+out+"/runs/a-r1 old; sed -i.b s/succeeded/failed/ old/verify.json; sed -i.b s/20[2-9][0-9]-/2009-/g old/state.json; rm -rf "+out+"/runs/a-r1; mv old "+out+"/runs/a-r1; }; touch n", 2)
	k.run(path, false, withArchive...)
	k.run(path, false, "render")
	if said := strings.Join(k.said, "\n"); strings.Count(said, "NOTE other reports stood in the place of those of a-r1: ") != 1 {
		t.Fatal(said)
	}
	k.sh("grep -q succeeded " + out + "/runs/a-r1/verify.json && ! grep -q succeeded " + out + "/replaced/a-r1-*/verify.json && test ! -e state/ajx/kept/*/reports")
}

// What ajx wrote last holds until its last word: also right after the archive stage, and while the report of all attempts is made.
func TestWhatAjxWroteLastHoldsUntilTheEnd(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 2)
	k.run(path, false, withArchive...)
	k.sh("sed -i.b s/20[2-9][0-9]-/2009-/g " + out + "/runs/*/state.json " + out + "/*.json; sed -i.b s/succeeded/failed/ " + out + "/runs/*/verify.json; rm " + out + "/*.b " + out + "/runs/*/*.b; mv " + out + " old; mkdir -p " + out)
	comes := "cd old; find . -type f | while read f; do mkdir -p '" + out + "'/$(dirname $f); rm -f '" + out + "'/$f; cp $f '" + out + "'/$f; done"
	run := func(when, does string) string {
		var said []string
		for _, id := range []string{"a-r1", "a-r2"} {
			if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: withArchive, Log: func(line string) {
				if said = append(said, line); strings.HasSuffix(line, when) {
					k.sh(does)
				}
			}}); err != nil {
				t.Fatal(err)
			}
		}
		return strings.Join(said, "\n")
	}
	said := run("[a-r2] stage archive: done", comes)
	k.sh("grep -q succeeded " + out + "/runs/a-r1/verify.json && grep -q succeeded " + out + "/runs/a-r2/verify.json && ! grep -q '\"2009-' " + out + "/matrix-plan.json " + out + "/input-files.json && grep -q '\"2009-' " + out + "/replaced/*/input-files.json")
	if !strings.Contains(said, "NOTE other files stood in the output folder: matrix-plan.json, input-files.json. ") {
		t.Fatal(said)
	}
	k.sh("rm -rf " + out)
	run("[a-r2] stage archive: done", "rm -rf "+out+"/runs")
	k.sh("grep -q succeeded " + out + "/runs/a-r1/verify.json && grep -q succeeded " + out + "/runs/a-r2/verify.json && grep -A3 '\"archive\"' " + out + "/runs/a-r2/state.json | grep -q done")

	r, _ := spec.ReportsOf(out, func(line string) { said += line })
	r.Begin()
	if r.Look(); r.Again {
		t.Fatal("nothing came")
	}
	k.sh(comes)
	if now := StateOf(out, "a-r1"); !strings.Contains(now, "/reports/runs/a-r1/") {
		t.Fatal(now) // what `status` and the console show meanwhile
	}
	k.sh("rm -r " + out + "/runs/a-r2")
	r.Keep("a-r2") // the copy stays when nothing is there
	if r.End(); !r.Again {
		t.Fatal("not seen")
	}
	k.sh("grep -q succeeded " + out + "/runs/a-r1/verify.json && grep -q succeeded " + out + "/runs/a-r2/verify.json && ! grep -q '\"2009-' " + out + "/input-files.json && test ! -e state/ajx/kept/*/reports")
}

// A person writes in a page of a report that git tracks, and a command types `git checkout .`.
func TestNotesInAReportAreNotDropped(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && cp p1 p2 && mv p2 '"+out+"/runs/a-r1/asks.md'; touch n", 2)
	if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{"a-r1"}, Stages: withArchive, Log: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	if err := util.WritePage(k.root+"/p1", "asks"); err != nil {
		t.Fatal(err)
	}
	k.sh("cp p1 " + out + "/runs/a-r1/asks.md; echo my note >> " + out + "/runs/a-r1/asks.md")
	var said string
	if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{"a-r2"}, Stages: withArchive, Log: func(line string) { said += line + "\n" }}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(said, "NOTE asks.md of a-r1 changed after ajx had a copy") != 1 {
		t.Fatal(said)
	}
	k.sh("grep -q 'my note' " + out + "/replaced/a-r1-*/asks.md")
}

// Fault S16-1: a person takes a secret out of older reports while a later attempt works, or after a kill. What ajx wrote itself was laid beside them.
func TestASecretTakenOutOfAReportStaysOut(t *testing.T) {
	stages := []string{"prepare", "execute", "verify", "teardown", "normalize", "render", "archive"}
	for _, how := range []string{"at work", "older ajx", "killed"} {
		k := newKeptTrial(t)
		out := k.root + "/trial/ajx-reports/p/t"
		clean := "for f in $(grep -rl river1234 '" + out + "/runs/a-r1'); do sed -i.b s/river1234/x/ $f && rm $f.b; done"
		path := k.trial("[ -e n ] || echo river1234; touch n", 2)
		run := func(id string) string {
			var said []string
			if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: stages, Log: func(line string) { said = append(said, line) }}); err != nil {
				t.Fatal(err)
			}
			return strings.Join(said, "\n")
		}
		run("a-r1")
		k.sh("grep -q river1234 " + out + "/runs/a-r1/digest.md && echo my note >> " + out + "/runs/a-r1/digest.narrator.md")
		if how == "older ajx" {
			state := util.ReadMap(out + "/runs/a-r1/state.json")
			delete(state, "pages")
			_ = util.WriteJSON(out+"/runs/a-r1/state.json", state)
		}
		if how == "killed" {
			r, _ := spec.ReportsOf(out, func(string) {})
			r.Begin() // an ajx that is killed now
			if said := k.gone(out); strings.Contains(said, "still has a copy") {
				t.Fatal(said)
			}
			k.sh(clean)
			if said := k.gone(out); strings.Count(said, "a-r1: ajx still has a copy of these reports in `") != 1 {
				t.Fatal(said)
			}
		} else {
			k.trial(clean, 2)
		}
		said := run("a-r2")
		k.sh("grep -rl river1234 " + out + " state | grep -v /digest.narrator.md$ > left; ! grep . left")
		if how == "older ajx" {
			if k.sh("ls " + out); strings.Count(said, "NOTE digest.md, digest.narrator.md of a-r1 changed after ajx had a copy. An older ajx made that attempt") != 1 {
				t.Fatal(said)
			}
		} else if k.sh("grep -q 'my note' " + out + "/replaced/a-r1-*/digest.narrator.md"); strings.Count(said, "NOTE digest.narrator.md of a-r1 changed after ajx had a copy: ") != 1 {
			t.Fatal(said)
		}
	}
}

// Fault CA16-1: while ajx still ran, git put another verdict in the place of a finished attempt's, and `ajx ci` said "passed" of failed work.
func TestAnotherVerdictInThePlaceOfAFinishedAttempt(t *testing.T) {
	stages := []string{"prepare", "execute", "verify", "teardown", "normalize", "measure", "render", "archive"}
	for _, how := range []string{"verify.json", "report.html", "copied verify.json", "all, newer"} {
		k := newKeptTrial(t)
		out, from := k.root+"/trial/ajx-reports/p/t", k.root+"/old/runs"
		path := k.trial("true", 1)
		work := func(run, does string) string {
			text := strings.Replace(k.sh("cat trial/trial.toml"), "repetitions = 1", "repetitions = 2", 1)
			_ = util.WriteFileAtomic(path, []byte(strings.Replace(text, `run = "true"`, `run = "[ -e '`+k.root+`/good' ]"`, 1)), 0o644)
			_ = util.WriteFileAtomic(k.root+"/work.sh", []byte(does+"\n"), 0o644)
			var said []string
			for _, id := range strings.Fields(run) {
				if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: stages, Log: func(line string) { said = append(said, line) }}); err != nil {
					t.Fatal(err)
				}
			}
			return strings.Join(said, "\n")
		}
		k.sh("touch good")
		work("a-r1", "true")
		k.sh("mv " + out + " old && rm good")
		work("a-r1", "true")
		file := strings.TrimPrefix(how, "copied ")
		comes := "rm " + out + "/runs/a-r1/" + file + "; cp " + from + "/a-r1/" + file + " " + out + "/runs/a-r1/" + file
		if file != how {
			comes = "cp " + from + "/a-r1/" + file + " " + out + "/runs/a-r1/" + file // into the file that is there
		} else if how == "all, newer" { // as `git pull` brings those of somebody else
			k.sh("sed -i.b 's/\"20[2-9][0-9]-/\"2098-/g' old/runs/a-r1/state.json old/*.json; sed -i.b 's#\"output_dir\": \"#&/else#' old/matrix-plan.json; rm old/*.b old/runs/*/*.b")
			comes = "rm -r " + out + "/runs/a-r1; cp -r " + from + "/a-r1 " + out + "/runs/; for f in matrix-plan.json input-files.json; do rm " + out + "/$f; cp " + k.root + "/old/$f " + out + "; done"
		}
		said := work("a-r2", comes)
		if v := util.S(util.ReadMap(out + "/runs/a-r1/verify.json")["outcome"]); v != "failed" || strings.Count(said, "NOTE other reports stood in the place of those of a-r1: ") != 1 {
			t.Error(how, v, said)
		}
		k.sh("! grep -q 'Verified success' " + out + "/runs/a-r1/report.html && ls " + out + "/replaced/a-r1-*/" + map[bool]string{true: "state.json", false: file}[how == "all, newer"] + " && ! grep -q '\"2098-' " + out + "/*.json && test ! -e state/ajx/kept/*/reports")
		k.sh("rm " + out + "/runs/a-r1/run.json; rm -r " + out + "/replaced; echo mine > " + out + "/runs/a-r1/verify.json") // ajx has ended: that is the person's own act
		r, _ := spec.ReportsOf(out, func(line string) { t.Error(line) })
		r.End()
	}
}

// What a person writes below the checks in a digest is theirs, but not the verdict that `ajx report` wrote there anew.
func TestWordsBelowTheChecksInADigest(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 3)
	run := func(id string) (said string) {
		if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{id}, Stages: []string{"prepare", "execute", "verify", "teardown", "normalize", "render", "archive"}, Log: func(line string) { said += line + "\n" }}); err != nil {
			t.Fatal(err)
		}
		return said
	}
	run("a-r1")
	digest := out + "/runs/a-r1/digest.md"
	k.sh("cp " + digest + " was && sed -i.b 's/\"exit_code\": 0/\"exit_code\": 3/; s/exit=0/exit=3/g' " + out + "/runs/a-r1/verify.json && rm " + out + "/runs/a-r1/*.b")
	fresh := spec.AsWritten(k.sh("cat was"), util.ReadMap(out+"/runs/a-r1/verify.json"), util.ReadMap(out+"/runs/a-r1/state.json"))
	if err := os.WriteFile(digest, []byte(fresh), 0o644); err != nil || fresh == k.sh("cat was") { // as `ajx report` writes it
		t.Fatal(err, fresh)
	}
	k.trial("rm '"+digest+"'; cp was '"+digest+"'", 3)
	if said := run("a-r2"); strings.Contains(said, "digest.md") {
		t.Fatal(said)
	}
	k.sh("sed -i.b 's/^Result: /flaky, see ticket 7: &/' " + digest + " && rm " + digest + ".b")
	if said := run("a-r3"); strings.Count(said, "NOTE digest.md of a-r1 changed after ajx had a copy: ") != 1 {
		t.Fatal(said)
	}
	k.sh("grep -q 'see ticket 7' " + out + "/replaced/a-r1-*/digest.md")
}

// Fault H1000: asks.md was kept as asks.earlier.md, and these were written over without a word.
func TestWordsInAPageWithoutAMarkStayWhenAjxWritesItAgain(t *testing.T) {
	k := newKeptTrial(t)
	path := k.trial("true", 1)
	at := k.root + "/trial/ajx-reports/p/t/runs/a-r1"
	k.run(path, false, "prepare", "execute", "verify", "teardown", "normalize", "measure", "render", "archive")
	var said []string
	note := util.PageNote
	util.PageNote = func(line string) { said = append(said, line) }
	t.Cleanup(func() { util.PageNote = note })
	earlier := func(want string, stages ...string) {
		t.Helper()
		said = nil
		if len(stages) > 0 {
			k.run(path, false, stages...)
		} else if err := render.RunReport(at); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, line := range said {
			line, said, _ := strings.Cut(line, ". The new page is made from ")
			if !strings.HasSuffix(said, " what you took out of the old one can be in it again. Clean those first, then type this again") {
				t.Fatal(line, said)
			}
			got = append(got, line[strings.LastIndex(line, " ")+1:])
		}
		if strings.Join(got, " ") != want {
			t.Fatal(said, "want", want)
		}
	}
	earlier("", "normalize", "render")
	for _, nth := range []string{"", "-2"} {
		k.sh("cd " + at + " && for f in digest.md digest.narrator.md; do echo my words" + nth + " >> $f; done")
		earlier("digest.earlier"+nth+".md digest.narrator.earlier"+nth+".md", "normalize", "render")
		k.sh("cd " + at + " && grep -c 'my words" + nth + "$' *.earlier" + nth + ".* && ! grep -l 'my words' digest.md digest.narrator.md")
	}
	verdict := func(n string) { k.sh("cd " + at + " && sed -i.b 's/exit=[0-9]/exit=" + n + "/' verify.json && rm *.b") }
	k.sh("cd " + at + " && sed -i.b 's/^Result: /flaky: &/' digest.md && rm *.b")
	verdict("3")
	earlier("digest.earlier-3.md") // `ajx report` with another verdict
	verdict("4")
	earlier("")
	k.sh("grep -q exit=4 " + at + "/digest.md")
	verdict("5")
	earlier("", "normalize")
	k.sh("cd " + at + " && sed -i.b '/^## Reporter/s/$/ my words/' digest.md && rm *.b") // on the line that ajx looks for
	earlier("")
	earlier("digest.earlier-4.md", "normalize")
	telemetry := util.ReadMap(at + "/telemetry.execute.json")
	telemetry["final_text"] = "done"
	_ = util.WriteJSON(at+"/telemetry.execute.json", telemetry)
	earlier("")
	k.sh("echo my words >> " + at + "/final-message.txt")
	earlier("final-message.earlier.txt")
	k.sh("grep -qx done " + at + "/final-message.txt && ! grep -q words " + at + "/final-message.txt")
	said = nil
	k.sh("echo '# told' > " + at + "/journey.md")
	for _, claim := range []string{"one", "two"} {
		if err := reporter.WriteErrata(at, []M{{"journey_claim": claim, "evidence": "x"}}); err != nil {
			t.Fatal(err)
		}
		k.sh("echo my words >> " + at + "/journey.md")
	}
	k.sh("cd " + at + " && grep -q 'my words' journey.earlier.md && grep -q two journey.md && ! grep -q one journey.md")
	if len(said) != 1 || !strings.Contains(said[0], spec.NoNote) {
		t.Fatal(said)
	}
}

// Fault SC16-2: a stop left a cleanup owed, `git checkout .` put older reports there, and nothing named it any more.
func TestAnOwedCleanupIsKnownAfterAStopAndGit(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("true", 2), false, withArchive...)
	k.sh("cp -r " + out + " old; sed -i.b 's/\"20[2-9][0-9]-/\"2009-/g' old/runs/a-r1/state.json; rm old/runs/*/*.b")
	state := util.ReadMap(out + "/runs/a-r1/state.json")
	util.Map(util.Map(state["stages"])["teardown"])["status"] = "interrupted"
	_ = util.WriteJSON(out+"/runs/a-r1/state.json", state)
	ends := func() {
		r, _ := spec.ReportsOf(out, func(string) {})
		r.Owed = func(id string) bool { return id == "a-r1" }
		r.Begin()
		r.End() // a stop: ajx itself ended
	}
	ends()
	k.sh("rm -r " + out + "/runs/a-r1; cp -r old/runs/a-r1 " + out + "/runs/; test ! -e state/ajx/kept/*/reports/runs/a-r2")
	if now := StateOf(out, "a-r1"); !strings.Contains(now, "/reports/runs/a-r1/") {
		t.Fatal(now) // what status shows, and what says that the cleanup is owed
	}
	_, _ = spec.ReportsOf(out, func(string) {})
	k.sh("grep -q interrupted " + out + "/runs/a-r1/state.json && rm -r " + out + "/runs/a-r1")
	if left := spec.ReportsLeft(out); len(left) != 1 {
		t.Fatal(left)
	}
	_, _ = spec.ReportsOf(out, func(string) {})
	util.Map(util.Map(state["stages"])["teardown"])["status"], state["teardown"] = "done", M{"status": "failed"} // it ran to its end and failed: who deletes it now begins anew
	_ = util.WriteJSON(out+"/runs/a-r1/state.json", state)
	ends()
	k.sh("rm -r " + out + "/runs/a-r1")
	r, back := spec.ReportsOf(out, func(string) {})
	if len(back)+len(spec.ReportsLeft(out)) != 0 {
		t.Fatal(back)
	}
	r.Begin()
	k.sh("test ! -e " + out + "/runs/a-r1 && test ! -e state/ajx/kept/*/reports/runs/a-r1")
}

// What a person does in the reports between two runs is meant so, whatever ajx still has: after a kill, and while a cleanup is owed.
func TestWhatAPersonDidSinceIsMeantSo(t *testing.T) {
	for _, how := range []string{"killed", "owed"} {
		k := newKeptTrial(t)
		out := k.root + "/trial/ajx-reports/p/t"
		k.run(k.trial("echo river1234", 2), false, "prepare", "execute", "verify", "teardown", "normalize", "render", "archive")
		at := out + "/runs/a-r1"
		state := util.ReadMap(at + "/state.json")
		state["teardown"] = M{"status": "failed"}
		_ = util.WriteJSON(at+"/state.json", state)
		k.sh("cp -r " + at + " old && sed -i.b 's/exit=0/exit=9/; s/river1234/y/' old/digest.md && rm old/*.b")
		next := func() *spec.Reports {
			r, _ := spec.ReportsOf(out, func(line string) { k.said = append(k.said, line) })
			r.Owed = func(id string) bool { return id == "a-r1" }
			r.Begin()
			return r
		}
		if r := next(); how == "owed" {
			r.End()
			k.sh("rm " + at + "/execute.raw.jsonl; sed -i.b 's/\"succeeded\"/\"partial\"/' " + at + "/verify.json; rm " + at + "/*.b") // because of what is in it
		}
		k.sh("for f in $(grep -rl river1234 " + at + "); do sed -i.b s/river1234/x/ $f && rm $f.b; done; echo my words >> " + at + "/digest.md; echo mine > " + at + "/mine.txt")
		k.said = nil
		r := next()
		k.sh("rm " + at + "/mine.txt " + at + "/digest.md; cp old/digest.md " + at + "/; ! grep -rl river1234 " + at + " || exit 1")
		r.End()
		k.sh("grep -q 'my words' " + out + "/replaced/a-r1-*/digest.md && grep -q mine " + at + "/mine.txt && rm -r " + at)
		if _, back := spec.ReportsOf(out, func(string) {}); how == "owed" && len(back) != 0 { // its cleanup had run to its end
			t.Fatal(back)
		}
		k.sh("! grep -rl river1234 " + out + " | grep -v /a-r2")
		if n := strings.Count(strings.Join(k.said, "\n"), "NOTE "); n != 1 {
			t.Fatal(how, k.said)
		}
	}
}

// As after --keep-workspace: a change in it while ajx worked on another one was undone.
func TestAPageOfAnAttemptThatIsNotArchivedIsThePersonsToo(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("echo river1234", 2), false, "prepare", "execute", "verify", "teardown", "normalize", "render")
	var said []string
	r, _ := spec.ReportsOf(out, func(line string) { said = append(said, line) })
	r.Begin()
	at := out + "/runs/a-r1"
	said = nil
	k.sh("for f in $(grep -rl river1234 " + at + "); do sed -i.b s/river1234/x/ $f && rm $f.b; done; echo my words >> " + at + "/digest.md")
	r.End()
	k.sh("! grep -rl river1234 " + at + " && grep -q 'my words' " + at + "/digest.md && test ! -e " + out + "/replaced")
	if len(said) != 0 {
		t.Fatal(said)
	}
}

// Fault SC16-5: `git checkout .` in a run of some attempts put an old one of another cell there, and it counted as made from today's files.
func TestAnAttemptThatComesInWhileOthersWorkDoesNotCount(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 4)
	k.run(path, false, withArchive...)
	k.sh("cp -r " + out + "/runs old && rm -r " + out + "/runs/a-r2 " + out + "/runs/a-r3 " + out + "/runs/a-r4")
	k.trial("cp -r old/a-r3 '"+out+"/runs/'", 4)
	var said string
	log := func(line string) { said += line + "\n" }
	if _, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{"a-r2"}, Stages: withArchive, Log: log}); err != nil {
		t.Fatal(err)
	}
	k.sh("test -e " + out + "/runs/a-r1/state.json && test -e " + out + "/runs/a-r2/state.json && test ! -e " + out + "/runs/a-r3 && ls " + out + "/replaced/a-r3-*/state.json")
	if strings.Count(said, "NOTE a-r3 came into the output folder while ajx worked") != 1 || strings.Contains(said, "NOTE other") {
		t.Fatal(said)
	}
	r, _ := spec.ReportsOf(out, log)
	r.Begin()                                // an ajx that is killed now
	k.sh("cp -r old/a-r4 " + out + "/runs/") // it can have been finished elsewhere, and is paid for
	r, _ = spec.ReportsOf(out, log)
	r.Begin()
	k.sh("cp -r old/a-r3 " + out + "/runs/a-r3-mine") // a copy that the person makes is not in the plan
	r.End()
	k.sh("test -e " + out + "/runs/a-r4/state.json && test -e " + out + "/runs/a-r3-mine")
	if strings.Count(said, "NOTE a-r4 came into the output folder after an ajx began there that was killed") != 1 {
		t.Fatal(said)
	}
}

// Fault H976: a .gitignore alone in the folder of an attempt counted as one that began and lost its state.
func TestAGitignoreAloneIsNoAttemptThatBegan(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("echo x >> n", 2)
	k.run(path, false, withArchive...)
	k.sh("rm -rf " + out + "/runs/a-r2/*; printf '%s' '" + util.IgnoreAll + "' > " + out + "/runs/a-r2/.gitignore")
	if why := MarksLost(loadSpec(t, path)); why != "" {
		t.Fatal(why)
	}
	again := func() error {
		_, err := RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{OnlyRuns: []string{"a-r2"}, Stages: withArchive, Log: func(string) {}})
		return err
	}
	if err := again(); err != nil {
		t.Fatal(err)
	}
	k.sh("test $(grep -c x n) = 3 && test -e " + out + "/runs/a-r2/verify.json")
	k.sh("rm " + out + "/runs/a-r2/state.json")
	if err := again(); err == nil || !strings.Contains(err.Error(), "a-r2: state.json is missing") {
		t.Fatal(err)
	}
	k.sh("test $(grep -c x n) = 3")
}

// The same while an attempt is at work, in each stage: what it reads and what stays is its own.
func TestOtherReportsInThePlaceOfAnAttemptAtWork(t *testing.T) {
	for _, stage := range []string{"worker", "check", "cleanup"} {
		k := newKeptTrial(t)
		out := k.root + "/trial/ajx-reports/p/t"
		comes := func(of string) string { // as git does it: new files, the old ones go
			return "[ ! -e '" + k.root + "/old' ] || [ '" + of + "' != " + stage + " ] || tar -C '" + k.root + "/old' -cf - . | tar -C '" + out + "/runs' -xUf -"
		}
		path := k.trial("echo from worker $(cat '"+k.root+"/n'); "+comes("worker"), 2)
		text := strings.Replace(k.sh("cat trial/trial.toml"), `run = "true"`, `run = "`+comes("check")+`; [ $(cat '`+k.root+`/n') = 1 ]"`, 1) + "\n[[teardown]]\nrun = \"" + comes("cleanup") + "; true\"\n"
		if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		k.sh("echo 1 > n")
		k.run(path, false, "prepare", "execute", "verify", "teardown", "normalize", "render", "archive")
		k.sh("sed -i.b s/20[2-9][0-9]-/2009-/g " + out + "/runs/*/state.json && rm " + out + "/runs/*/*.b && mv " + out + "/runs old && rm -rf trial/ajx-reports && echo 2 > n")
		k.said = nil
		k.run(path, false, "prepare", "execute", "verify", "teardown", "normalize", "render", "archive")
		said := strings.Join(k.said, "\n")
		if n := strings.Count(said, "NOTE other files stood in the place of those of a-r"); n != 2 || strings.Count(said, "NOTE a folder of a-r2 came back before that attempt began") != 1 {
			t.Error(stage, said)
		}
		for _, id := range []string{"a-r1", "a-r2"} {
			if v := util.S(util.ReadMap(out + "/runs/" + id + "/verify.json")["outcome"]); v != "failed" {
				t.Error(stage, id, v)
			}
			k.sh("grep -q 'from worker 2' " + out + "/runs/" + id + "/execute.raw.jsonl && ! grep -q 'from worker 1' " + out + "/runs/" + id + "/events.jsonl " + out + "/runs/" + id + "/digest.md && grep -q 'from worker 1' " + out + "/replaced/" + id + "-*/execute.raw.jsonl")
		}
		k.sh("test ! -e state/ajx/kept/*/reports")
	}
}

// `cp -r` of a backup writes into the files that are there.
func TestOtherReportsWrittenIntoThoseOfAnAttemptAtWork(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 1)
	text := strings.Replace(k.sh("cat trial/trial.toml"), `run = "true"`, `run = "[ ! -e '`+k.root+`/old' ]"`, 1) + "\n[[teardown]]\nrun = \"[ ! -e '" + k.root + "/old' ] || cp -R '" + k.root + "/old/.' '" + out + "/runs/'\"\n"
	if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, withArchive...)
	k.sh("mv " + out + "/runs old")
	k.said = nil
	k.run(path, false, withArchive...)
	said := strings.Join(k.said, "\n")
	if v := util.S(util.ReadMap(out + "/runs/a-r1/verify.json")["outcome"]); v != "failed" || strings.Count(said, "NOTE other files stood in the place of those of a-r1") != 1 {
		t.Fatal(v, said)
	}
	k.sh("grep -q '\"succeeded\"' " + out + "/replaced/a-r1-*/verify.json")
}

// After `kill -9` in the attempt the next ajx tells them apart too.
func TestOtherReportsInThePlaceOfAnAttemptThatAKillCut(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("echo x >> starts", 1)
	k.run(path, false, withArchive...)
	k.sh("sed -i.b s/20[2-9][0-9]-/2009-/g " + out + "/runs/a-r1/state.json; mv " + out + "/runs old")
	k.run(path, false, "prepare", "execute")
	r, _ := spec.ReportsOf(out, func(string) {})
	r.Begin()
	spec.KeptFor(out).Finish()
	k.sh("tar -C old -cf - . | tar -C " + out + "/runs -xUf - ; echo made-up > " + out + "/runs/a-r1/auth.json")
	k.said = nil
	k.run(path, false, withArchive[2:]...)
	k.sh("grep -c x starts | grep -x 2 && ! grep -q 2009- " + out + "/runs/a-r1/state.json && grep -q 2009- " + out + "/replaced/a-r1-*/state.json && test ! -e " + out + "/replaced/a-r1-*/auth.json")
	if said := strings.Join(k.said, "\n"); strings.Count(said, "NOTE other files stood in the place of those of a-r1") != 1 || strings.Contains(said, "were gone") {
		t.Fatal(said)
	}
}

func TestReportsWithoutACopyAreToldAsLost(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && rm -rf "+out+"/runs/a-r1 state; touch n", 2)
	sp := loadSpec(t, path)
	if _, err := RunMatrix(t.Context(), sp, MatrixOpts{Stages: withArchive, Log: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	says := "a-r1: its reports are gone from `" + out + "`: something removed them while `ajx run` was at work, and ajx has no copy."
	if said := k.gone(out); !strings.HasPrefix(said, says) || strings.Contains(said, "No finished cleanup") {
		t.Fatal(said)
	}
	if _, err := RunMatrix(t.Context(), sp, MatrixOpts{Stages: withArchive, OnlyRuns: []string{"a-r1"}, Log: func(string) {}}); err != nil { // it is made again, and then the person removes it
		t.Fatal(err)
	}
	k.sh("rm -rf " + out + "/runs/a-r1")
	if k.gone(out) != "" {
		t.Fatal(k.gone(out))
	}
}

func TestReportsThatAKilledRunStillHas(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 1)
	k.run(path, false, withArchive...)
	kill := func(then string) {
		r, _ := spec.ReportsOf(out, func(string) {})
		r.Begin()
		spec.KeptFor(out).Finish()
		k.sh(then)
	}
	kill("true")
	SeesReports(out) // nothing is missing
	k.sh("test ! -e state/ajx/kept/*/reports")
	kill("mkdir else; rm -rf " + out + "/runs/a-r1; ln -s ../../../../../else " + out + "/runs/a-r1")
	SeesReports(out)
	says := "a-r1: reports of it are gone from `" + out + "`. ajx still has them in `" + spec.KeptFor(out).Reports() + "/runs/a-r1`"
	if said := k.gone(out); !strings.HasPrefix(said, says) {
		t.Fatal(said)
	}
	if _, back := spec.ReportsOf(out, func(string) {}); len(back) > 0 || k.sh("ls else") != "" { // no link is followed
		t.Fatal(back)
	}
	k.sh("rm " + out + "/runs/a-r1; mv trial/trial.toml aside")
	if _, err := spec.Load(path, spec.LoadOpts{}); err == nil || !strings.Contains(err.Error(), "The reports of a-r1 are gone from `"+out+"` too.") {
		t.Fatal(err)
	}
	k.sh("mv aside trial/trial.toml")
	k.run(path, false, "render")
	if said := strings.Join(k.said, "\n"); k.gone(out) != "" || strings.Count(said, "ajx did it now") != 1 || strings.Count(said, "stage execute: running") != 1 {
		t.Fatal(said, k.gone(out))
	}
	k.sh("test ! -e state/ajx/kept/*/reports")
}

func TestReportsThatCannotComeBackStayInTheStore(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && { rm -rf "+out+"/runs/a-r1; echo mine > "+out+"/runs/a-r1; }; touch n", 2)
	for _, sig := range []bool{false, true} {
		k.sh("rm -rf n " + out)
		k.said = nil
		ctx, stop := context.WithCancel(t.Context())
		_, err := RunMatrix(ctx, loadSpec(t, path), MatrixOpts{Stages: withArchive, Log: func(line string) {
			if k.said = append(k.said, line); sig && strings.HasSuffix(line, "[a-r2] stage execute: done") {
				stop()
			}
		}})
		stop()
		says := "a-r1: reports of it are gone from `" + out + "`. ajx still has them in `"
		if util.Interrupted(err) != sig || !strings.HasPrefix(k.gone(out), says) || sig != strings.Contains(strings.Join(k.said, "\n"), says) || k.sh("cat "+out+"/runs/a-r1") != "mine\n" {
			t.Fatal(sig, err, k.said, k.gone(out))
		}
		if _, err := RunMatrix(t.Context(), loadSpec(t, path), MatrixOpts{Log: func(string) {}}); err == nil || !strings.Contains(err.Error(), "cannot put them back: something else stands in their place") {
			t.Fatal(err)
		}
		k.sh("rm " + out + "/runs/a-r1")
		k.run(path, true, "render")
		if k.sh("test -e " + out + "/runs/a-r1/verify.json"); k.gone(out) != "" {
			t.Fatal(k.gone(out))
		}
	}
}

// Another attempt's command deletes the reports in the moment in which ajx renews its copy of them.
func TestTheOldCopyStaysUntilTheNewOneIsWhole(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("true", 2), false, "prepare", "execute", "verify", "teardown")
	r, _ := spec.ReportsOf(out, func(string) {})
	r.Begin()
	k.sh("rm -rf " + out + "/runs/a-r1 " + out + "/runs/a-r2/verify.json")
	r.Keep("a-r1")
	r.Keep("a-r2")
	if back, gone := r.End(); fmt.Sprint(back, gone) != "[a-r1 a-r2] map[]" {
		t.Fatal(back, gone)
	}
	k.sh("test -s " + out + "/runs/a-r1/verify.json && test -s " + out + "/runs/a-r2/verify.json && ls state/ajx/kept/*/reports/whole state/ajx/kept/*/reports/before 2>&1 | grep -c 'No such' | grep -qx 2")
}

func TestAFinishedAttemptKeepsItsFirstCopy(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("true", 2), false, withArchive...)
	r, _ := spec.ReportsOf(out, func(string) {})
	for _, name := range []string{"extract.reporter/config", "host-environment"} { // a killed ajx left a copy of a sign-in there
		k.sh("mkdir -p " + out + "/runs/a-r2/" + name + "; echo x > " + out + "/runs/a-r2/" + name + "/auth.json")
	}
	r.Begin()
	k.sh("test -z \"$(find state -name auth.json)\" && rm -rf " + out + "/runs/a-r2/extract.reporter " + out + "/runs/a-r2/host-environment")
	k.sh("rm -rf " + out + "/runs/a-r1 " + out + "/runs/a-r2/verify.json")
	r.Keep("a-r1") // its turn comes in the plan, and nothing is to do for it
	r.Keep("a-r2")
	if back, gone := r.End(); fmt.Sprint(back, gone) != "[a-r1 a-r2] map[]" {
		t.Fatal(back, gone)
	}
	spec.KeptFor(out).Finish()
	k.sh("test -s " + out + "/runs/a-r1/verify.json && test -s " + out + "/runs/a-r2/verify.json && test ! -e state/ajx/kept/*/reports && test ! -e " + out + "/runs/a-r2/extract.reporter && test ! -e " + out + "/runs/a-r2/host-environment")
}

func TestAReportFileThatCannotComeBackIsTold(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && { chmod -R u+w "+out+"/runs/a-r1; rm -rf "+out+"/runs/a-r1/verify.json "+out+"/runs/a-r1/workspace; echo mine > "+out+"/runs/a-r1/workspace; }; mkdir -p \"$OLDPWD/s\"; echo a > \"$OLDPWD/s/a\"; touch n", 2)
	k.run(path, false, withArchive...)
	if said := k.gone(out); !strings.HasPrefix(said, "a-r1: reports of it are gone from `"+out+"`. ajx still has them in `") {
		t.Fatal(said)
	}
	k.sh("rm " + out + "/runs/a-r1/workspace")
	k.run(path, false, "render")
	if k.sh("test -s " + out + "/runs/a-r1/verify.json && test -e " + out + "/runs/a-r1/workspace/s/a"); k.gone(out) != "" {
		t.Fatal(k.gone(out))
	}
}

func TestAnAttemptThatIsNotPlannedAnyMoreIsNoLoss(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && rm -rf "+out+"/runs/a-r1 state; touch n", 2)
	k.sh("mkdir -p " + out)
	k.run2(path)
	if !strings.HasPrefix(k.gone(out), "a-r1: its reports are gone") {
		t.Fatal(k.gone(out))
	}
	k.sh("sed -i.b 's/^id = \"a\"/id = \"b\"/; s/repetitions = 2/repetitions = 1/' trial/trial.toml")
	k.run2(path)
	if k.gone(out) != "" {
		t.Fatal(k.gone(out))
	}
}

// run2 runs a trial of which attempt 1 may be gone then.
func (k *keptTrial) run2(path string) {
	if _, err := RunMatrix(k.t.Context(), loadSpec(k.t, path), MatrixOpts{Stages: withArchive, Log: func(string) {}}); err != nil {
		k.t.Fatal(err)
	}
}

func TestAReportFileThatALaterAttemptDeletesComesBack(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("[ -e n ] && rm "+out+"/runs/a-r1/verify.json; touch n", 2)
	k.run(path, false, withArchive...)
	if k.sh("test -s " + out + "/runs/a-r1/verify.json"); strings.Count(strings.Join(k.said, "\n"), "NOTE reports of a-r1 were gone") != 1 {
		t.Fatal(k.said)
	}
}

func TestATrialFileThatIsGoneHasAWayBack(t *testing.T) {
	k := newKeptTrial(t)
	k.sh("echo a > p/a")
	path := k.trial("rm -f p/a p/t.toml", 1)
	k.sh("cp trial/trial.toml p/t.toml")
	k.run(path, false, withArchive...)
	if _, err := spec.Load(k.root+"/p/t.toml", spec.LoadOpts{}); err == nil || !strings.Contains(err.Error(), "ajx kept what is gone now: a, t.toml. This brings it back") {
		t.Fatal(err)
	}
	if _, err := spec.Load(k.root+"/p/other.toml", spec.LoadOpts{}); err == nil || err.Error() != "trial file not found: "+k.root+"/p/other.toml" {
		t.Fatal(err)
	}
	if plan := util.ReadMap(k.root + "/trial/ajx-reports/p/t/matrix-plan.json"); plan["reports_gone"] != nil {
		t.Fatal(plan)
	}
}

func TestOutputOfAnUnfinishedAttemptComesBack(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("echo from the worker $$; echo x >> starts; rm -rf "+out+"/runs", 2) // each worker deletes what it prints itself
	text := k.sh("cat trial/trial.toml")
	if err := util.WriteFileAtomic(path, []byte(strings.Replace(text, `run = "true"`, `run = "! grep -rl 'made-up-sign-i[n]' '`+k.root+`/state' && rm -rf '`+out+`/runs'"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, "prepare", "execute")
	k.sh("cat " + out + "/runs/*/execute.raw.jsonl | tee all | grep -c 'from the worker' | grep -x 2")
	for _, name := range []string{"auth.json", "harness-config/auth.json", "extract.reporter/config/auth.json", "host-environment/.env"} { // only what ajx wrote itself gets a second name
		k.sh("mkdir -p $(dirname " + out + "/runs/a-r1/" + name + "); echo made-up-sign-in > " + out + "/runs/a-r1/" + name)
	}
	k.said = nil
	k.run(path, false, "verify", "teardown", "render", "archive")
	k.sh("cat " + out + "/runs/*/execute.raw.jsonl | cmp - all && grep -c x starts | grep -x 2 && test ! -e state/ajx/kept/*/reports && grep -q '\"status\": \"succeeded\"\\|\"outcome\": \"succeeded\"' " + out + "/runs/a-r1/verify.json")
	if said := strings.Join(k.said, "\n"); strings.Count(said, "NOTE reports of a-r1, a-r2 were gone") != 1 || k.gone(out) != "" {
		t.Fatal(said, k.gone(out))
	}
}

func TestTheVerdictOfAnUnfinishedAttemptComesBack(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 2)
	check := fmt.Sprintf(`run = "[ -e '%s/n' ] && rm -rf '%s/runs' || { touch '%s/n'; exit 1; }"`, k.root, out, k.root) // the first attempt fails, and the check of the second deletes that
	if err := util.WriteFileAtomic(path, []byte(strings.Replace(k.sh("cat trial/trial.toml"), `run = "true"`, check, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, "prepare", "execute", "verify", "teardown") // not archived, as with --keep-workspace
	if said := util.S(util.ReadMap(out + "/runs/a-r1/verify.json")["outcome"]) + " " + util.S(util.ReadMap(out + "/runs/a-r2/verify.json")["outcome"]); said != "failed succeeded" {
		t.Fatal(said)
	}
}

// The folder was there before, so each attempt has a .gitignore of its own; the person changed that of the first.
func TestReportsThatComeBackStayOutOfGit(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/reports"
	path := k.trial("true", 2)
	text := strings.Replace(k.sh("mkdir trial/reports; cat trial/trial.toml"), "[trial]\n", "[trial]\noutput_dir = \"reports\"\n", 1) +
		fmt.Sprintf("\n[[teardown]]\nrun = \"echo '# mine' >> '%s/runs/a-r1/.gitignore'; rm -rf '%s'\"\n[[teardown]]\nrun = \"ls -A '%s'/runs/* >> '%s/seen'\"\n", out, out, out, k.root)
	if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, withArchive...)
	k.sh("head -1 seen | grep -Fx .gitignore && test ! -e " + out + "/.gitignore") // before the first record
	for _, id := range []string{"a-r1", "a-r2"} {
		got, _ := os.ReadFile(out + "/runs/" + id + "/.gitignore")
		if !strings.HasPrefix(string(got), util.IgnoreAll) || strings.HasSuffix(string(got), "# mine\n") != (id == "a-r1") {
			t.Errorf("%s: %q", id, got)
		}
	}
	k.sh("rm -rf " + out + " seen state; mkdir " + out + "; touch state") // nobody can write there, so there are no second names
	k.run(path, false, withArchive...)
	k.sh("head -1 seen | grep -Fx .gitignore && test -e " + out + "/runs/a-r2/.gitignore")
}

// `git checkout` puts older reports back, with the .gitignore that a person changed: that one is nobody's to move, and what is moved stays out of git.
func TestAGitignoreIsNeverTakenForAnotherReport(t *testing.T) {
	for _, store := range []string{"", "; rm -rf state; touch state"} { // or nobody can write there, so there are no second names
		k := newKeptTrial(t)
		out := k.root + "/trial/reports"
		path := k.trial("true", 3)
		text := strings.Replace(k.sh("git init -q trial; mkdir trial/reports; cat trial/trial.toml"), "[trial]\n", "[trial]\noutput_dir = \"reports\"\n", 1) +
			fmt.Sprintf("\n[[teardown]]\nrun = \"[ ! -e '%s/old' ] || tar -C '%s/old' -cf - . | tar -C '%s/runs' -xUf -; rm -rf '%s/old'\"\n", k.root, k.root, out, k.root)
		if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		k.run(path, false, withArchive...)
		k.sh("for i in 1 2 3; do echo '# theirs' >> " + out + "/runs/a-r$i/.gitignore; done; sed -i.b s/20[2-9][0-9]-/2009-/g " + out + "/runs/*/state.json; rm " + out + "/runs/*/*.b; mv " + out + "/runs old; rm -rf old/a-r3/[a-z]*; rm -rf " + out + "; mkdir " + out + store)
		k.said = nil
		k.run(path, false, withArchive...)
		k.sh("grep -c theirs " + out + "/runs/*/.gitignore | grep -c ':1$' | grep -Fx 3 && test ! -e " + out + "/replaced/.gitignore && test -e " + out + "/replaced/a-r1-*/state.json && test -e " + out + "/replaced/a-r1-*/.gitignore && ! grep theirs " + out + "/replaced/a-r1-*/.gitignore")
		if left := k.sh("git -C trial add -An . | grep reports/r || true"); left != "" {
			t.Error(left)
		}
		if said := strings.Join(k.said, "\n"); strings.Count(said, "NOTE a folder of a-r2 came back") != 1 || strings.Contains(said, "a folder of a-r3") {
			t.Error(said)
		}
	}
}

// After a kill in the cleanup and a deletion this copy comes back: without the cleanup in it the checks would judge what the cleanup left.
func TestTheSecondNameOfTheStateKnowsOfTheCleanupThatBegan(t *testing.T) {
	k := newKeptTrial(t)
	path := k.trial("true", 1)
	text := k.sh("cat trial/trial.toml") + fmt.Sprintf("\n[[teardown]]\nrun = \"cp '%s'/state/ajx/kept/*/reports/runs/a-r1/state.json '%s/seen'\"\n", k.root, k.root)
	if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	k.run(path, false, "prepare", "execute", "verify", "teardown")
	if state := util.ReadMap(k.root + "/seen"); util.Get(state, "teardown", "status") != "unfinished" {
		t.Fatal(state["teardown"])
	}
}

func TestOutputWithoutACopyIsTold(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("rm -rf "+out+"/runs state", 1)
	k.run(path, false, withArchive...)
	if said := k.gone(out); !strings.HasPrefix(said, "a-r1: what its worker printed is gone from `"+out+"/runs/a-r1`") {
		t.Fatal(said)
	}
}

func TestAnUnfinishedAttemptThatAKilledRunStillHas(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("echo x >> starts", 1)
	k.run(path, false, "prepare", "execute")
	r, _ := spec.ReportsOf(out, func(string) {})
	r.Begin()
	spec.KeptFor(out).Finish()
	k.sh("rm -rf " + out + "/runs/a-r1")
	if said := k.gone(out); !strings.HasPrefix(said, "a-r1: reports of it are gone from") || !strings.Contains(StateOf(out, "a-r1"), "/reports/runs/a-r1/") {
		t.Fatal(said, StateOf(out, "a-r1"))
	}
	k.run(path, false, withArchive[2:]...)
	k.sh("grep -c x starts | grep -x 1 && test -e " + out + "/runs/a-r1/execute.raw.jsonl")
	if k.gone(out) != "" {
		t.Fatal(k.gone(out))
	}
}

func TestACleanupThatDeletesTheReportsOfItsOwnAttempt(t *testing.T) {
	for more, want := range map[string]string{"": "1/1 ajx checks passed; c", "state": "the results of its checks are gone: something deleted them"} { // state: ajx's own copies too
		k := newKeptTrial(t)
		out := k.root + "/trial/ajx-reports/p/t"
		path := k.trial("true", 1)
		if err := util.WriteFileAtomic(path, []byte(k.sh("cat trial/trial.toml")+fmt.Sprintf("\n[[teardown]]\nrun = \"cd '%s' && rm -rf '%s/runs' %s\"\n", k.root, out, more)), 0o644); err != nil {
			t.Fatal(err)
		}
		k.run(path, false, "prepare", "execute", "verify", "teardown", "normalize", "measure", "render")
		if said := util.ReadMap(out + "/runs/a-r1/run.json")["verification_scope"]; said != want || (k.gone(out) == "") != (more == "") {
			t.Error(said, k.gone(out))
		}
		if has := util.ReadMap(out + "/runs/a-r1/environment.json")["harness"] != nil; has != (more == "") {
			t.Error("environment.json has the harness:", has)
		}
	}
}

// A look alone lets nothing go that the next run needs, and what comes back never says more than the checks did.
func TestSecondNamesOfAnAttemptThatIsNotFinished(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	path := k.trial("true", 1)
	text := strings.Replace(k.sh("cat trial/trial.toml"), `run = "true"`, `run = "[ ! -e '`+k.root+`/bad' ]"`, 1) +
		fmt.Sprintf("\n[[teardown]]\nrun = \"rm -rf '%s/seen'; cp -r '%s'/state/ajx/kept/*/reports '%s/seen'\"\n", k.root, k.root, k.root)
	if err := util.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	k.sh("touch bad")
	k.run(path, false, "prepare", "execute", "verify", "teardown")
	if seen := util.ReadMap(k.root + "/seen/runs/a-r1/verify.json"); seen["outcome"] != "failed" {
		t.Fatal(seen)
	}
	k.sh("test -s seen/matrix-plan.json && test -s seen/input-files.json && test -s seen/task-prompt.md && test -s seen/runs/a-r1/project-files && test ! -e " + out + "/runs/a-r1/project-files && test ! -e state/ajx/kept/*/reports")
	r, _ := spec.ReportsOf(out, func(string) {})
	r.Begin()
	spec.KeptFor(out).Finish()
	SeesReports(out) // its archive stage is not done
	k.sh("test -e state/ajx/kept/*/reports/runs/a-r1/state.json && rm " + out + "/matrix-plan.json")
	spec.ReportsOf(out, func(string) {})
	k.sh("test -s " + out + "/matrix-plan.json && test -e state/ajx/kept/*/reports")
}

func TestSecondNamesStayWhileAPlannedAttemptIsNotFinished(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("true", 2), false, withArchive...)
	k.sh("rm -rf " + out + "/runs/a-r2") // as if ajx was killed before it began
	r, _ := spec.ReportsOf(out, func(string) {})
	r.Begin()
	spec.KeptFor(out).Finish()
	SeesReports(out)
	k.sh("test -e state/ajx/kept/*/reports/runs/a-r1/state.json")
}

func TestOnlyTheAttemptThatOwesACleanupKeepsItsSecondNames(t *testing.T) {
	k := newKeptTrial(t)
	out := k.root + "/trial/ajx-reports/p/t"
	k.run(k.trial("true", 2), false, withArchive...)
	kill := func() *spec.Reports {
		r, _ := spec.ReportsOf(out, func(string) {})
		r.Begin()
		return r
	}
	kill() // an ajx that is killed now
	r := kill()
	r.Owed = func(id string) bool { return id == "a-r2" }
	r.End()
	k.sh("test -e state/ajx/kept/*/reports/runs/a-r2/state.json && test ! -e state/ajx/kept/*/reports/runs/a-r1")
	r = kill()
	r.Owed = func(string) bool { return false } // it is done
	r.End()
	k.sh("test ! -e state/ajx/kept/*/reports")
}
