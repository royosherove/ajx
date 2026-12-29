package render

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/reportui"
	"github.com/royosherove/ajx/internal/util"
)

func TestTheReportShowsTheEndAndLinksToTheWhole(t *testing.T) {
	const end = "NOT DONE: the deploy step failed"
	dir := t.TempDir()
	file := filepath.Join(dir, "final-message.txt")
	page := func(run M) string { return reportui.RunBody(run, M{}, M{}, "", true) }
	set := func(run, tel M) {
		t.Helper()
		if err := declare(run, dir, tel); err != nil {
			t.Fatal(err)
		}
	}
	told := func(run M) M { // without the digest of the file
		run = util.Copy(run)
		delete(run, "final_message_sha256")
		return run
	}
	run := M{}
	whole := strings.Repeat("- made a resource\n", 100) + end
	set(run, M{"final_text": whole})
	if !jsonEqual(told(run), M{"task_outcome_declared": whole}) || !strings.Contains(page(run), end+"</div>") {
		t.Fatal(run)
	}
	long := strings.Repeat("- made a resource\n", 1000) + end
	set(run, M{"final_text": long, "final_text_lines_before": int64(7)})
	expectIn(t, page(run), end+"</div>", `<a href="final-message.txt">`, "printed 7 lines before this text", "This text has 18,032 characters")
	if read(t, file) != long+"\n" {
		t.Fatal("the file is not the whole text")
	}
	set(run, M{"final_text": "Done."}) // a later one replaces the old text
	if read(t, file) != "Done.\n" || !jsonEqual(told(run), M{"task_outcome_declared": "Done."}) {
		t.Fatal(run)
	}
	set(run, M{"final_text": long})
	set(run, M{"final_text": ""})
	if read(t, file) != "" || run["task_outcome_declared"] != nil {
		t.Fatal(run)
	}
	run = M{"task_outcome_declared": "Done."}
	set(run, M{"events": []any{}}) // the telemetry is gone: the record stays
	if !jsonEqual(run, M{"task_outcome_declared": "Done."}) {
		t.Fatal(run)
	}
	account := reportui.JourneyBody(M{}, M{}, M{}, M{}, "# Journey: x\n\n"+strings.Repeat("I read a line.\n\n", 200_000)+end)
	expectIn(t, account, end, `<a href="journey.md">journey.md</a>`)
	if len(account) > 400_000 {
		t.Fatal(len(account))
	}
}

func TestAnExtractionFromACutJourneyIsALimitation(t *testing.T) {
	p := newProfiles(t)
	rd, _, state := p.makeRun("sample", 1, runOpts{})
	for _, cut := range []bool{false, true} {
		state["extract"] = M{"journey_cut": cut}
		run, err := WriteRunJSON(p.sp, M{"id": "sample", "config": "clean"}, 1, rd, state, fakeHarness("synthetic", true), nil, nil)
		if err != nil || strings.Contains(util.Compact(run["limitations"]), "the journey is very long") != cut {
			t.Fatal(cut, run["limitations"], err)
		}
	}
}
