package console

import (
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
	for _, id := range runDirs(out) {
		before[id] = true
	}
	_, err = runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, d.plan(), func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() })
	for _, id := range runDirs(d.out()) {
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
			if d.text() != before || isFile(againPath(d.trial)) {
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
}

func TestAnAttemptBeingSetUpByAnotherProcessIsLeftAlone(t *testing.T) {
	d := newDemo(t, "0")
	saved := M{"pid": os.Getppid(), "after": d.sha(), "text": "other", "cursor": 0}
	if err := writePrivate(againPath(d.trial), saved); err != nil {
		t.Fatal(err)
	}
	before := d.text()
	if undoAgain(d.trial, "agent") || d.text() != before {
		t.Fatal("another process's edit was taken back")
	}
	if _, err := addAttempt(d.trial, d.sha(), "user"); !isConflict(err) {
		t.Fatalf("the trial was edited under a new attempt: %v", err)
	}
	saved["pid"], saved["text"] = deadPid(t), before+"# as it was\n"
	_ = writePrivate(againPath(d.trial), saved)
	entries, _ := readEntries(d.trial, 0)
	if !reconcile(d.trial, entries, nil) || !strings.HasSuffix(d.text(), "# as it was\n") {
		t.Fatal("a killed process's edit stayed")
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
	if !strings.Contains(util.S(view["headline"]), "A start was dropped: the console ended while the setup was still being checked, so nothing was started.") {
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
	if ts.state()["start_waits"] != true || ts.text() == before {
		t.Fatal("the page does not know that a start waits")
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

func TestAnApprovalNeedsWords(t *testing.T) {
	for quote, ok := range map[string]bool{"": false, "  \t\n": false, "\u200b\u00a0": false, "ok": true, "👍": true, "はい": true} {
		if err := CheckQuote(quote); (err == nil) != ok {
			t.Errorf("%q: %v", quote, err)
		}
	}
}
