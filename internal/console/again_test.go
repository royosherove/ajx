package console

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// ranAttempts is what a yes from chat started a worker for: the attempts that have a run record now and had none before.
func (d *demo) again(t *testing.T, mode string) (ran []string, err error) {
	t.Helper()
	before, out := map[string]bool{}, d.out()
	for _, id := range runDirs(out, nil) {
		before[id] = true
	}
	_, err = runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, d.plan(), func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() })
	for _, id := range runDirs(d.out(), nil) {
		if d.out() != out || !before[id] {
			ran = append(ran, id)
		}
	}
	return ran, err
}

func (d *demo) start(t *testing.T) {
	t.Helper()
	if _, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat"}, d.plan(), "", func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() }); err != nil {
		t.Fatal(err)
	}
}

func wantRan(t *testing.T, what string, got []string, err error, want ...string) {
	t.Helper()
	if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s started %v (%v), want %v", what, got, err, want)
	}
}

func TestRunAgainStartsOnlyTheNewAttemptAndLeavesWhatWasLeft(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	d.set("trial", "repetitions", int64(3), 0) // raised by hand: two are left
	start, same, fresh, _ := Starts(d.trial)
	if strings.Join(start, ",") != "demo-r2,demo-r3" || strings.Join(same, ",") != "demo-r4" || len(fresh) != 3 {
		t.Fatalf("starts %v, again %v, fresh %v", start, same, fresh)
	}
	ran, err := d.again(t, "same-folder")
	wantRan(t, "run again", ran, err, "demo-r4")
	if start, _, _, _ = Starts(d.trial); strings.Join(start, ",") != "demo-r2,demo-r3" {
		t.Fatalf("left %v", start)
	}
	entries, _ := readEntries(d.trial, 0)
	if got := describe(last(entries, "run_again")); got != "Run again in this output folder: 1 agent (demo-r4)" {
		t.Fatal(got)
	}
}

func TestANewAttemptTakesANumberNoAttemptHasHad(t *testing.T) {
	d := newDemo(t, "0")
	d.set("trial", "repetitions", int64(3), 0)
	d.start(t)
	d.set("trial", "repetitions", int64(1), 0)
	ran, err := d.again(t, "same-folder")
	wantRan(t, "run again after the number was lowered", ran, err, "demo-r4")
}

// `repetitions` is a count: a number above a gap would plan the gap too, and the next plain run would start it.
func TestRunAgainPlansNoMoreAttemptsThanItNames(t *testing.T) {
	for name, gap := range map[string]func(d *demo) string{
		"stopped before they began, then lowered": func(d *demo) string {
			for _, id := range []string{"demo-r2", "demo-r3", "demo-r4"} {
				_ = os.MkdirAll(filepath.Join(d.out(), "runs", id), 0o755)
			}
			return "demo-r2"
		},
		"a finished one above a deleted one": func(d *demo) string {
			_ = os.Rename(filepath.Join(d.out(), "runs", "demo-r1"), filepath.Join(d.out(), "runs", "demo-r3"))
			_ = os.CopyFS(filepath.Join(d.out(), "runs", "demo-r1"), os.DirFS(filepath.Join(d.out(), "runs", "demo-r3")))
			return "demo-r2"
		},
		"the person's own folder": func(d *demo) string {
			_ = os.MkdirAll(filepath.Join(d.out(), "runs", "demo-r9"), 0o755)
			_ = os.WriteFile(filepath.Join(d.out(), "runs", "demo-r9", "notes.md"), []byte("mine"), 0o600)
			return "demo-r2"
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDemo(t, "0")
			d.start(t)
			want := gap(d)
			if _, same, _, _ := Starts(d.trial); strings.Join(same, ",") != want || Later(d.trial) != "" {
				t.Fatalf("names %v, later %q", same, Later(d.trial))
			}
			if _, err := d.again(t, "same-folder"); err != nil || repetitions(d.spec()) != 2 {
				t.Fatalf("%v, attempts %d", err, repetitions(d.spec()))
			}
			if left, _, _, _ := Starts(d.trial); len(left) != 0 {
				t.Fatalf("the next run starts %v", left)
			}
		})
	}
}

// Where one worker has the number and another has not, the gap cannot be left out: it is told before the yes, and a restart does not start it.
func TestAGapThatRunAgainPlansIsToldFirst(t *testing.T) {
	d := newDemo(t, "0")
	d.set("trial", "repetitions", int64(2), 0)
	d.start(t)
	d.set("trial", "repetitions", int64(1), 0)
	if err := os.WriteFile(d.trial, []byte(d.text()+"\n[[cells]]\nid = \"two\"\nharness = \"console-demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	says := "Later, the next Resume, `ajx run` or `ajx ci` also starts 1 agent (two-r2), because the plan then goes up to attempt 3."
	view, err := Since(d.trial, 0, false)
	if err != nil || util.Get(view, "output", "run_again", "later") != says || Later(d.trial) != says {
		t.Fatalf("%v: since says %v, again says %q", err, util.Get(view, "output", "run_again"), Later(d.trial))
	}
	if _, err := runAgain(d.trial, AgainOpts{Actor: "user", Via: "console", Mode: "same-folder", left: true}, d.plan(),
		func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runDirs(d.out(), nil), ","); got != "demo-r1,demo-r2,demo-r3,two-r1,two-r3" {
		t.Fatalf("a restart left %s", got)
	}
	entries, _ := readEntries(d.trial, 0)
	if got := describe(last(entries, "attempt_added")); got != "Added one attempt per worker: attempts 1 -> 3. "+says {
		t.Fatal(got)
	}
	if left, _, _, _ := Starts(d.trial); strings.Join(left, ",") != "two-r2" {
		t.Fatalf("left %v", left)
	}
}

func TestAReportThatRunAgainPlansIsToldFirst(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r2", "state.json"), M{"stages": M{"prepare": M{"status": "done"}, "execute": M{"status": "interrupted"}}})
	done := M{"status": "done"} // its report is there, and the next run asks for the asks again
	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r3", "state.json"), M{"journey_provenance": "self-narrated",
		"stages": M{"prepare": done, "execute": done, "normalize": done, "narrate": done, "extract": done, "render": done}})
	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r3", "asks.json"), M{"extraction_status": "failed: no answer"})
	_ = os.WriteFile(filepath.Join(d.out(), "runs", "demo-r3", "journey.md"), []byte("x"), 0o600)
	if got := Later(d.trial); !strings.Contains(got, "also finishes the report for demo-r2, demo-r3, because") {
		t.Fatalf("%q", got)
	}
	_, same, _, _ := Starts(d.trial)
	if err := toldOther(M{"starts": same, "later": ""}, same, Later(d.trial), "Nothing was started: "); err == nil || !strings.Contains(err.Error(), "It is now 1 agent (demo-r4). Later, the next Resume") {
		t.Fatalf("a page that did not say it: %v", err)
	}
	if err := toldOther(M{"starts": same, "later": Later(d.trial)}, same, Later(d.trial), ""); err != nil {
		t.Fatal(err)
	}
}

func TestARefusedRunAgainLeavesTheTrialAsItWas(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	before := d.text()
	for _, mode := range AgainModes {
		for range 2 {
			t.Setenv("AJX_FAKE_DOCTOR", "WARNING NOT CHECKED the sign-in")
			if ran, err := d.again(t, mode); err == nil || len(ran) != 0 {
				t.Fatalf("%s: started %v (%v)", mode, ran, err)
			}
			if d.text() != before {
				t.Fatalf("%s: the trial file changed:\n%s", mode, d.text())
			}
		}
	}
	// What the check found is shown for the plan on disk, so its warnings can be accepted.
	if r := readiness(d.trial, *d.plan()); r["current"] != true || !util.Truthy(r["needs_ack"]) {
		t.Fatalf("readiness %v", r)
	}
	t.Setenv("AJX_FAKE_DOCTOR", "")
	os.Remove(readinessPath(d.trial))
	ran, err := d.again(t, "same-folder")
	wantRan(t, "the same yes after the cure", ran, err, "demo-r2")
}

func TestAFreshFolderStartsWhatWasPlannedNotWhatRunAgainAdded(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	for _, want := range []string{"demo-r2", "demo-r3"} {
		ran, err := d.again(t, "same-folder")
		wantRan(t, "run again", ran, err, want)
	}
	ran, err := d.again(t, "fresh-folder")
	wantRan(t, "a fresh folder", ran, err, "demo-r1")
	// A number the person sets after that is theirs.
	ran, err = d.again(t, "same-folder")
	wantRan(t, "run again", ran, err, "demo-r2")
	if _, err := saveSettings(d.trial, M{"repetitions": int64(3)}, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	if _, _, fresh, _ := Starts(d.trial); len(fresh) != 3 {
		t.Fatalf("fresh %v", fresh)
	}
	// Also one set by hand in the new folder that run again had reached in the old one.
	if _, err := saveSettings(d.trial, M{"repetitions": int64(1)}, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	_, _ = addAttempt(d.trial, d.sha(), "user")
	if _, err := freshOutput(d.trial, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	if n := repetitions(d.spec()); n != 1 {
		t.Fatalf("attempts in the fresh folder: %d", n)
	}
	for _, n := range []int64{2, 3} {
		d.set("trial", "repetitions", n, 0)
		if _, _, fresh, _ := Starts(d.trial); len(fresh) != int(n) {
			t.Fatalf("set by hand to %d, a fresh folder starts %v", n, fresh)
		}
	}
}

func TestATrialIsNotTouchedWhileANewAttemptIsChecked(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	before, seen := d.text(), filepath.Join(t.TempDir(), "seen")
	for _, mode := range AgainModes {
		// The check sees the trial as it would be; the file on disk stays as it is, so a kill leaves nothing behind.
		t.Setenv("AJX_FAKE_SEEN", seen)
		t.Setenv("AJX_FAKE_DOCTOR", "WARNING NOT CHECKED x")
		_, _ = d.again(t, mode)
		data, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		on, asked, _ := strings.Cut(string(data), "\n===\n")
		if on != before {
			t.Fatalf("%s: the trial file was changed during the check", mode)
		}
		if mode == "same-folder" && asked != "2 true" || mode == "fresh-folder" && asked != "1 false" {
			t.Fatalf("%s: the check read %q", mode, asked)
		}
		os.Remove(seen)
	}
	if left, _ := filepath.Glob(filepath.Join(StateDir(d.trial), "again-*")); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestAnEditMadeDuringTheCheckIsKeptAndNothingStarts(t *testing.T) {
	d := newDemo(t, "0")
	d.start(t)
	for _, mode := range AgainModes {
		hold := filepath.Join(t.TempDir(), "hold")
		_ = os.WriteFile(hold, nil, 0o600)
		t.Setenv("AJX_FAKE_HOLD", hold)
		n, done := d.count("check_started"), make(chan error, 1)
		plan := d.plan()
		go func() {
			_, err := runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, plan, nil)
			done <- err
		}()
		until(t, 20*time.Second, func() bool { return d.count("check_started") > n })
		edited := d.text() + "# mine\n"
		if err := os.WriteFile(d.trial, []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Remove(hold)
		if err := <-done; !isConflict(err) || d.text() != edited || d.count("job_started") != 1 {
			t.Fatalf("%s: %v %v", mode, err, d.kinds())
		}
	}
}

func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestAStartThatDiedWithItsConsoleIsToldLater(t *testing.T) {
	d := newDemo(t, "0")
	record(d.trial, "user", "start_requested", M{"pid": deadPid(t)})
	view, err := Since(d.trial, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(util.S(view["headline"]), "A start was dropped: the console ended before the run began, so nothing was started.") {
		t.Fatalf("headline %v", view["headline"])
	}
	if snap, _ := snapshot(d.trial, 0, nil); util.Get(snap, "start_dropped", "reason") == nil || d.count("start_blocked") != 1 {
		t.Fatalf("dropped %v %v", snap["start_dropped"], d.kinds())
	}
	record(d.trial, "user", "start_requested", M{"pid": os.Getpid()})
	if snap, _ := snapshot(d.trial, 0, nil); snap["start_dropped"] != nil {
		t.Fatal("told after a new start")
	}
}

func TestClosingTheConsoleDropsAStartOnlyWhenThePageSaidSo(t *testing.T) {
	ts := newTestServer(t, "0")
	before := ts.text()
	// A check that waits until the test lets it go stands in for a slow one.
	hold := filepath.Join(t.TempDir(), "hold")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AJX_FAKE_HOLD", hold)
	if status, _, raw := ts.request("/api/again", M{"mode": "same-folder", "plan": *ts.plan()}, true, nil); status != 202 {
		t.Fatalf("again %d %s", status, raw)
	}
	until(t, 20*time.Second, func() bool { return ts.count("check_started") == 1 })
	if ts.state()["start_waits"] != true {
		t.Fatal("the page does not know that a start waits")
	}
	if status, _, _ := newTestServer(t, "0").request("/api/shutdown", M{"drops_start": true}, true, nil); status != 409 {
		t.Fatalf("closing with a question that is no longer true: %d", status)
	}
	if status, _, _ := ts.request("/api/report", M{}, true, nil); status != 409 {
		t.Fatalf("another command beside a start that is checked: %d", status)
	}
	if status, _, _ := ts.request("/api/shutdown", M{}, true, nil); status != 409 {
		t.Fatalf("shutdown without a word: %d", status)
	}
	status, _, raw := ts.request("/api/shutdown", M{"drops_start": true}, true, nil)
	if status != 200 || decode(t, raw)["dropped"] != true {
		t.Fatalf("shutdown %d %s", status, raw)
	}
	ts.s.finish()
	os.Remove(hold)
	until(t, 30*time.Second, func() bool { return !ts.s.app.checking.Load() })
	if ts.count("job_started")+ts.count("approved") != 0 || ts.count("start_blocked") != 1 || ts.text() != before {
		t.Fatalf("a closed console started, stayed silent, or left its edit: %v", ts.kinds())
	}
}

func TestAFullFolderRefusesBeforeAnythingIsStoppedOrNamed(t *testing.T) {
	d := newDemo(t, "0")
	d.set("trial", "repetitions", int64(maxAttempts), 0)
	if _, same, fresh, _ := Starts(d.trial); len(same) != 0 || len(fresh) != maxAttempts {
		t.Fatalf("same %v, fresh %d", same, len(fresh))
	}
	if err := restartPreflight(d.trial, d.spec(), "same-folder", d.plan()); err == nil || !strings.Contains(err.Error(), "the run goes on: this output folder has no room") {
		t.Fatal(err)
	}
}

func TestAStartThatReachedItsLaunchIsNotCalledDropped(t *testing.T) {
	d := newDemo(t, "0")
	record(d.trial, "user", "start_requested", M{"pid": deadPid(t)})
	record(d.trial, "user", "approved", M{"plan": *d.plan()})
	if snap, _ := snapshot(d.trial, 0, nil); snap["start_dropped"] != nil || d.count("start_blocked") != 0 {
		t.Fatalf("%v", d.kinds())
	}
}

func TestEachProcessOwesItsOwnStart(t *testing.T) {
	d := newDemo(t, "0")
	gone := deadPid(t)
	record(d.trial, "user", "run_again", M{"pid": os.Getpid()})
	record(d.trial, "agent", "run_again", M{"pid": gone})
	stray := filepath.Join(StateDir(d.trial), fmt.Sprintf("again-%d-1-trial.toml", gone))
	_ = os.WriteFile(stray, nil, 0o600)
	entries, _ := readEntries(d.trial, 0)
	if !reconcile(d.trial, entries, nil) || isFile(stray) {
		t.Fatal("the killed command was not told, or left its text")
	}
	if entries, _ = readEntries(d.trial, 0); !ownStart(entries) {
		t.Fatal("the page's own start was forgotten")
	}
	record(d.trial, "user", "start_blocked", M{"reason": "not ready"})
	if entries, _ = readEntries(d.trial, 0); ownStart(entries) || reconcile(d.trial, entries, nil) {
		t.Fatal("a refused start is still owed")
	}
}

func TestAnEditThatWasTakenBackDoesNotCount(t *testing.T) {
	d := newDemo(t, "0")
	sp := withReps(d.spec(), 2)
	added := M{"kind": "attempt_added", "repetitions": 2, "planned": 1}
	for _, undone := range []string{"attempt_added", "fresh_output"} {
		if n := plannedReps(sp, []M{added, {"kind": undone, "repetitions": 3, "planned": 1}, {"kind": "again_undone"}}); n != 1 {
			t.Errorf("%s: %d", undone, n)
		}
	}
}

func TestAnApprovalNeedsWords(t *testing.T) {
	for quote, ok := range map[string]bool{"": false, "  \t\n": false, "\u200b\u00a0": false, "ok": true, "👍": true, "はい": true} {
		if err := CheckQuote(quote); (err == nil) != ok {
			t.Errorf("%q: %v", quote, err)
		}
	}
}
