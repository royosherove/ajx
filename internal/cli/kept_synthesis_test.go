package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

var oneSynthesis = []string{"report-schema synthesis/synthesize.reporter"}

// shownSynthesis is the title the matrix page shows, or "" without a synthesis.
func shownSynthesis(t *testing.T, out string) string {
	t.Helper()
	title := ""
	for _, c := range util.Maps(readJSONFile(t, filepath.Join(out, "matrix.json"))["clusters"]) {
		title = util.S(c["title"])
	}
	for _, page := range []string{"matrix.md", "index.html"} {
		data, err := os.ReadFile(filepath.Join(out, page))
		if err != nil || strings.Contains(string(data), "Shared ask") != (title != "") || !strings.Contains(string(data), title) {
			t.Fatalf("%s does not show the synthesis %q of matrix.json (%v)", page, title, err)
		}
	}
	return title
}

// `ajx report` calls the reporter model for the synthesis only when something
// it is made from has changed, or when the person asks for a new one.
func TestReportKeepsTheSynthesis(t *testing.T) {
	trial, out, record, _ := oneAttemptTrial(t, 1)
	kept := filepath.Join(out, "synthesis", "clusters.json")
	first := shownSynthesis(t, out)
	if first == "" {
		t.Fatal("the full run made no synthesis")
	}
	index, err := filepath.EvalSymlinks(filepath.Join(out, "index.html")) // macOS keeps the temporary folder behind a link
	if err != nil {
		t.Fatal(err)
	}
	var notes string
	report := func(calls []string, args ...string) string {
		t.Helper()
		os.Remove(record)
		code, stdout, stderr := run(t, append([]string{"report", trial}, args...)...)
		if code != 0 || stdout != index+"\n" {
			t.Fatalf("report %v: exit %d, %q\n%s", args, code, stdout, stderr)
		}
		if got := modelCalls(t, record); len(got)+len(calls) > 0 && !reflect.DeepEqual(got, calls) {
			t.Fatalf("report %v made the model calls %v, want %v\n%s", args, got, calls, stderr)
		}
		notes = stderr
		return shownSynthesis(t, out)
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: the page shows %q, want %q", what, got, want)
		}
	}
	edit := func(path string, change func(string) string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err == nil {
			err = os.WriteFile(path, []byte(change(string(data))), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	replace := func(path, old, new string) func() {
		return func() {
			edit(path, func(s string) string {
				if !strings.Contains(s, old) {
					t.Fatalf("%s does not hold %q", path, old)
				}
				return strings.Replace(s, old, new, 1)
			})
		}
	}

	is("unchanged", report(nil), first)
	is("unchanged again", report(nil), first)
	if !strings.Contains(notes, "no model call") {
		t.Fatalf("notes %q", notes)
	}
	os.Remove(record)
	if code, _, stderr := run(t, "run", trial); code != 0 || len(modelCalls(t, record)) != 0 {
		t.Fatalf("`ajx run` on a finished trial: exit %d, calls %v\n%s", code, modelCalls(t, record), stderr)
	}
	is("after ajx run", shownSynthesis(t, out), first)
	is("--no-synthesis", report(nil, "--no-synthesis"), "")
	is("after --no-synthesis", report(nil), first)

	shown := first
	changed := func(what string, change func()) {
		t.Helper()
		change()
		title := report(oneSynthesis)
		if title == "" || title == shown {
			t.Fatalf("%s: the page still shows %q", what, title)
		}
		is(what+", then unchanged", report(nil), title)
		shown = title
	}
	asks := filepath.Join(out, "runs", "a-r2", "asks.json")
	changed("one ask changed", replace(asks, "Fake ask", "Another title"))
	changed("a run removed", func() { os.RemoveAll(filepath.Join(out, "runs", "b-r3")) })
	changed("a run added", func() {
		if err := os.CopyFS(filepath.Join(out, "runs", "b-r4"), os.DirFS(filepath.Join(out, "runs", "b-r2"))); err != nil {
			t.Fatal(err)
		}
	})
	changed("another model", replace(trial, "[reporter]\n", "[reporter]\nmodel = \"other\"\n"))
	changed("another sign-in", func() {
		replace(trial, "[reporter]\n", "[reporter]\nauth = \"gateway\"\n")()
		edit(trial, func(s string) string {
			return s + "[auth.gateway]\ntype = \"env\"\nenv = { ANTHROPIC_BASE_URL = \"http://localhost:1\" }\n"
		})
	})
	changed("the sign-in's values", replace(trial, "localhost:1", "localhost:2"))
	changed("asked for", func() {
		title := report(oneSynthesis, "--new-synthesis")
		if title == shown {
			t.Fatal("--new-synthesis shows the kept one")
		}
		shown = title
		is("after --new-synthesis", report(nil), shown)
		t.Setenv("AJX_FAKE_SYNTHESIS", "fail")
		is("a failed new one", report(oneSynthesis, "--new-synthesis"), shown)
		if !strings.Contains(notes, "the new call failed") {
			t.Fatalf("notes %q", notes)
		}
		// a failed one is not kept, and the outdated one is not shown
		replace(asks, "Another title", "A third title")()
		for range 2 {
			is("a failed one", report(oneSynthesis), "")
		}
		t.Setenv("AJX_FAKE_SYNTHESIS", "")
	})

	good := readJSONFile(t, kept)
	cluster := util.Maps(good["clusters"])[0]
	with := func(changes util.M) string {
		doc := util.Copy(good)
		for k, v := range changes {
			doc[k] = v
		}
		data, _ := json.Marshal(doc)
		return string(data)
	}
	member := func(ms ...any) util.M {
		c := util.Copy(cluster)
		c["members"] = append([]any{}, ms...)
		return util.M{"clusters": []any{c}}
	}
	older := util.Copy(good) // as v1.2.3 wrote it
	delete(older, "inputs_sha256")
	olderText, _ := json.Marshal(older)
	// ajx cannot tell a cut file from one another tool wrote: it names the file and pays for nothing
	for _, bad := range []string{with(nil)[:200], "[]", "null", "\xff", with(util.M{"clusters": nil})} {
		os.WriteFile(kept, []byte(bad), 0o644)
		os.Remove(record)
		if code, _, stderr := run(t, "report", trial); code == 0 || len(modelCalls(t, record)) != 0 || !strings.Contains(stderr, "clusters.json") {
			t.Fatalf("a cut kept file %q: exit %d, calls %v\n%s", bad, code, modelCalls(t, record), stderr)
		}
	}
	for _, bad := range []string{"", with(util.M{"clusters": []any{1}}),
		with(util.M{"clusters": []any{util.M{"id": "AJX-001"}}}), with(member()), with(member(util.M{"run_id": "a-r1", "ask_id": "ASK-009"})),
		with(util.M{"inputs_sha256": nil}), string(olderText)} {
		changed("a damaged kept file "+bad, func() { os.WriteFile(kept, []byte(bad), 0o644) })
	}
}

func TestSynthesisThatCannotBeSavedOrMade(t *testing.T) {
	trial, out, _, _ := oneAttemptTrial(t, 1)
	kept := filepath.Join(out, "synthesis", "clusters.json")
	os.Remove(kept)
	t.Setenv("AJX_FAKE_SYNTHESIS", "taken")
	if code, _, stderr := run(t, "report", trial); code != 0 || !strings.Contains(stderr, "could not be kept") || shownSynthesis(t, out) == "" {
		t.Fatalf("an answer that cannot be saved: exit %d, shown %q\n%s", code, shownSynthesis(t, out), stderr)
	}
	if got, _ := os.ReadFile(kept); string(got) != "mine\n" {
		t.Fatalf("the file that appeared during the call was replaced: %.80s", got)
	}
	os.Remove(kept)
	for _, id := range []string{"a-r2", "a-r3", "b-r1", "b-r2", "b-r3"} {
		os.WriteFile(filepath.Join(out, "runs", id, "asks.json"), []byte(`{"asks": []}`), 0o644)
	}
	if code, _, stderr := run(t, "report", trial, "--new-synthesis"); code != 0 || !strings.Contains(stderr, "nothing to group") || shownSynthesis(t, out) != "" {
		t.Fatalf("one run with asks: exit %d\n%s", code, stderr)
	}
}

// Two reports at once: the second waits and reads what the first one kept.
func TestTwoReportsAtOnceMakeOneCall(t *testing.T) {
	trial, out, record, _ := oneAttemptTrial(t, 1)
	os.Remove(record)
	os.Remove(filepath.Join(out, "synthesis", "clusters.json"))
	t.Setenv("AJX_FAKE_SYNTHESIS", "slow")
	errs := make(chan error, 2) // the kernel lock is per open file, so two reports in one process meet it too
	for range 2 {
		sp, err := spec.Load(trial, spec.LoadOpts{})
		if err != nil {
			t.Fatal(err)
		}
		go func() { errs <- render.MatrixReport(sp, render.MatrixOpts{Synthesize: true, Log: func(string) {}}) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := modelCalls(t, record); !reflect.DeepEqual(got, oneSynthesis) {
		t.Fatalf("model calls %v, want %v", got, oneSynthesis)
	}
	if shownSynthesis(t, out) == "" {
		t.Fatal("no synthesis shown")
	}
}

// One damaged saved file ends the report, and the error says which run it is of and where its files are.
func TestReportNamesTheRunItCannotReport(t *testing.T) {
	trial, out, record, _ := oneAttemptTrial(t, 1)
	os.Remove(record)
	folder, err := filepath.EvalSymlinks(filepath.Join(out, "runs", "a-r2")) // macOS keeps the temporary folder behind a link
	if err != nil {
		t.Fatal(err)
	}
	for _, damaged := range [][2]string{{"run.json", "{}"}, {"run.json", "null"}, {"run.json", "[]"}, {"run.json", `{"agent": "x"}`},
		{"run.json", `{"run_id": "a-r2", `}, {"measurements.json", "{"}} {
		path := filepath.Join(folder, damaged[0])
		saved, _ := os.ReadFile(path)
		os.WriteFile(path, []byte(damaged[1]), 0o644)
		code, stdout, stderr := run(t, "report", trial)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "ajx: error: run a-r2 could not be reported: ") ||
			!strings.Contains(stderr, "(its saved files are in "+folder+")") || len(modelCalls(t, record)) != 0 {
			t.Fatalf("%v: exit %d, %q, calls %v\n%s", damaged, code, stdout, modelCalls(t, record), stderr)
		}
		os.WriteFile(path, saved, 0o644)
	}
	os.Remove(filepath.Join(folder, "run.json")) // no page of its own: the comparison reads it all the same
	os.WriteFile(filepath.Join(folder, "measurements.json"), []byte("{"), 0o644)
	if code, _, stderr := run(t, "report", trial); code != 1 || !strings.Contains(stderr, "ajx: error: run a-r2 could not be reported: ") {
		t.Fatalf("in the comparison: exit %d\n%s", code, stderr)
	}
}
