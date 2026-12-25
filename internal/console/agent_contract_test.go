package console

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/advice"
	"github.com/royosherove/ajx/internal/util"
)

func TestAgentViewKeepsTrialErrorsInSinceAndWait(t *testing.T) {
	d := newDemo(t, "0")
	if err := os.WriteFile(d.trial, []byte("[trial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []bool{false, true} {
		var doc M
		var err error
		if wait {
			doc, err = Wait(context.Background(), d.trial, 0, 1)
		} else {
			doc, err = Since(d.trial, 0, false)
		}
		if err != nil {
			t.Fatal(err)
		}
		if !util.Truthy(doc["trial_error"]) || util.Get(doc, "readiness", "status") != "invalid" ||
			len(util.List(util.Get(doc, "readiness", "problems"))) == 0 ||
			util.Get(doc, "output", "blocker_kind") != "invalid_trial" ||
			!strings.Contains(util.S(doc["headline"]), "invalid") {
			t.Fatalf("invalid trial hidden in agent view: %v", doc)
		}
	}
}

func TestAgentViewKeepsStaleRunnerWarning(t *testing.T) {
	d := newDemo(t, "0")
	host, _ := os.Hostname()
	writeJSONFile(t, filepath.Join(d.out(), ".lock"), M{"pid": 2147483647, "host": host})
	doc, err := Since(d.trial, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if util.Get(doc, "process", "stale_lock") != true || !strings.Contains(util.S(doc["headline"]), "no longer active") {
		t.Fatalf("stale runner warning hidden: %v", doc)
	}
}

// plan.complete only says the plan can be fingerprinted. An agent must be able
// to tell that from "ready": plan.ready_to_start, with plan.not_ready saying why not.
func TestAgentViewSaysWhetherTheTrialIsReadyToStart(t *testing.T) {
	d := newDemo(t, "0")
	plan := func() (M, M) {
		t.Helper()
		since, err := Since(d.trial, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		state, err := Snapshot(d.trial, SnapshotOpts{})
		if err != nil {
			t.Fatal(err)
		}
		a, b := util.MapOr(since["plan"]), util.MapOr(state["plan"])
		if util.PyJSON(a["ready_to_start"]) != util.PyJSON(b["ready_to_start"]) || util.PyJSON(a["not_ready"]) != util.PyJSON(b["not_ready"]) {
			t.Fatalf("since %v and state %v disagree", a, b)
		}
		return a, since
	}
	reasons := func(p M) string { return util.PyJSON(p["not_ready"]) }

	// a fresh trial: the plan is complete, but nothing has checked the setup
	p, _ := plan()
	if p["complete"] != true || p["ready_to_start"] != false || !strings.Contains(reasons(p), "has not been checked for this plan") {
		t.Fatalf("unchecked trial: %v", p)
	}
	// no success check: the reason is the advice checklist's own sentence
	text, _ := os.ReadFile(d.trial)
	withChecks := string(text)
	from := strings.Index(withChecks, "[[verify]]")
	to := strings.Index(withChecks, "[reporter]")
	if from < 0 || to < from {
		t.Fatal("the demo trial no longer has [[verify]] right before [reporter]")
	}
	noChecks := withChecks[:from] + withChecks[to:]
	if err := os.WriteFile(d.trial, []byte(noChecks), 0o644); err != nil {
		t.Fatal(err)
	}
	p, _ = plan()
	var want string
	for _, item := range advice.For(d.spec()) {
		if item.ID == "checks" && item.State == advice.Todo {
			want = item.Text
		}
	}
	if want == "" || p["complete"] != true || p["ready_to_start"] != false || !strings.Contains(reasons(p), util.PyJSON(want)) {
		t.Fatalf("no checks: want %q in %v", want, p)
	}
	// checks that all run inside the worker's environment are no reason, and the checklist does not advise to move them
	inside := strings.Replace(withChecks, "[[verify]]\n", "[[verify]]\nlocation = \"environment\"\n", 1)
	if err := os.WriteFile(d.trial, []byte(inside), 0o644); err != nil {
		t.Fatal(err)
	}
	p, _ = plan()
	for _, item := range advice.For(d.spec()) {
		if item.ID == "checks" && (item.State != advice.Done || !strings.Contains(item.Text, "inside its environment")) {
			t.Fatalf("checks inside only: %v", item)
		}
	}
	if strings.Contains(reasons(p), "environment") {
		t.Fatalf("checks inside only: %v", p)
	}
	if err := os.WriteFile(d.trial, []byte(withChecks), 0o644); err != nil {
		t.Fatal(err)
	}

	// a passed check of this plan makes it ready; a warning from that check does not
	sha := planSha(d.trial, d.spec())
	ready := M{"status": "ready", "plan": sha, "checked_at": util.Now(), "problems": []any{}, "warnings": []any{}}
	writeJSONFile(t, readinessPath(d.trial), ready)
	p, _ = plan()
	if p["ready_to_start"] != true || reasons(p) != "[]" {
		t.Fatalf("checked trial: %v", p)
	}
	ready["warnings"], ready["notes"] = []any{"on this machine, not in the container"}, []any{"on this machine, not in the container"}
	writeJSONFile(t, readinessPath(d.trial), ready)
	if p, _ = plan(); p["ready_to_start"] != true || reasons(p) != "[]" {
		t.Fatalf("a note is no reason: %v", p)
	}
	ready["warnings"] = []any{"task prompt still holds the placeholder text from ajx init"}
	writeJSONFile(t, readinessPath(d.trial), ready)
	p, _ = plan()
	if p["ready_to_start"] != false || !strings.Contains(reasons(p), "placeholder text from ajx init") {
		t.Fatalf("warning: %v", p)
	}
	ready["status"], ready["warnings"], ready["problems"] = "not_ready", []any{}, []any{"doctor: NOT READY"}
	writeJSONFile(t, readinessPath(d.trial), ready)
	p, _ = plan()
	if p["ready_to_start"] != false || !strings.Contains(reasons(p), "doctor: NOT READY") {
		t.Fatalf("failed check: %v", p)
	}
	// a check of another plan does not count
	ready["status"], ready["problems"], ready["plan"] = "ready", []any{}, "other"
	writeJSONFile(t, readinessPath(d.trial), ready)
	if p, _ = plan(); p["ready_to_start"] != false {
		t.Fatalf("stale check: %v", p)
	}
	// a broken trial file
	os.WriteFile(d.trial, []byte("[trial\n"), 0o644)
	p, _ = plan()
	if p["ready_to_start"] != false || !strings.Contains(reasons(p), "trial file has an error") {
		t.Fatalf("broken trial: %v", p)
	}
}
