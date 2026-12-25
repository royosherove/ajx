package runner

import (
	"context"
	"fmt"
	"maps"
	"os/exec"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/util"
)

// A teardown is not "ok" while something a stopped command started still runs.
func TestTeardownIsNotOkWhileAStoppedCommandRuns(t *testing.T) {
	sp := loadSpec(t, writeTrial(t, t.TempDir(), "[[teardown]]\nrun = \"true\"\n", ""))
	var logs []string
	r := newRun(t, sp, func(s string) { logs = append(logs, s) })
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	r.Ctx().Stray(util.Stray{PID: child.Process.Pid, Name: "7 (deploy)"})
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if rec := render.TeardownRecord(r.State, M{}); rec["status"] != "failed" || len(render.CredentialLimitations(M{}, M{}, rec, "redo")) != 1 {
		t.Errorf("a trial without a teardown: %v", rec)
	}
	td := util.MapOr(r.State["teardown"])
	if td["status"] != "failed" || !strings.Contains(render.TeardownProblem("failed", r.State), "7 (deploy)") || !strings.Contains(strings.Join(logs, "\n"), "7 (deploy)") {
		t.Errorf("teardown %v\n%s", td, strings.Join(logs, "\n"))
	}
	byHand := newRun(t, sp, nil)
	byHand.cleanedByHand = true
	_, _ = byHand.Go(context.Background(), []string{"teardown"}, true)
	if td := util.MapOr(byHand.State["teardown"]); td["status"] != "failed" || len(util.List(td["still_running"])) != 1 || td["by_hand"] != nil {
		t.Errorf("by hand while it runs: %v", td)
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	without := maps.Clone(sp)
	without["teardown"] = []any{}
	for range 2 { // it could go on after the command had ended well: that command is owed, also when it left the trial
		other := newRun(t, without, nil)
		if _, err := other.Go(context.Background(), []string{"teardown"}, true); err != nil {
			t.Fatal(err)
		}
		if td := util.MapOr(other.State["teardown"]); td["status"] != "failed" || len(util.List(td["owed"])) != 1 {
			t.Errorf("without its command: %v", td)
		}
	}
	again := newRun(t, sp, nil)
	if _, err := again.Go(context.Background(), []string{"teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(again.State["teardown"]); td["status"] != "ok" || again.State["still_running"] != nil {
		t.Errorf("after it ended: %v", td)
	}
}

func TestAStoppedCommandThatEndsDuringTheTeardownLeavesItInDoubt(t *testing.T) {
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	t.Cleanup(func() { _ = child.Process.Kill() })
	sp := loadSpec(t, writeTrial(t, t.TempDir(), fmt.Sprintf("[[teardown]]\nrun = \"kill %d 2>/dev/null; sleep 0.3\"\n", child.Process.Pid), ""))
	r := newRun(t, sp, nil)
	r.Ctx().Stray(util.Stray{PID: child.Process.Pid, Name: "7 (deploy)"})
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(r.State["teardown"]); td["status"] != "failed" || len(util.List(td["still_running"])) != 1 {
		t.Errorf("it ran beside the cleanup: %v", td)
	}
	<-ended
	again := newRun(t, sp, nil)
	if _, err := again.Go(context.Background(), []string{"teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(again.State["teardown"]); td["status"] != "ok" {
		t.Errorf("after it: %v", td)
	}
}

// Nobody can ask about a container that a cut `docker run` may have left. The run that cut it does not confirm the cleanup; one
// that the person starts after they looked does.
func TestACutDockerRunIsToldUntilTheCleanupIsRepeated(t *testing.T) {
	sp := loadSpec(t, writeTrial(t, t.TempDir(), "[[teardown]]\nrun = \"true\"\n", ""))
	r := newRun(t, sp, nil)
	r.Ctx().Stray(util.Stray{Name: "a container of `docker run`"})
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(r.State["teardown"]); td["status"] != "failed" || !strings.Contains(render.TeardownProblem("failed", r.State), "may still run and can still make things: a container of `docker run`") {
		t.Errorf("teardown %v", td)
	}
	// The same after an ajx that was ended before its cleanup: the first cleanup is what tells it.
	state := util.Map(util.DeepCopy(r.State))
	util.Map(state["teardown"])["status"] = "unfinished"
	for _, left := range []string{"running", "", "no record"} {
		stages := util.Map(state["stages"])
		if stages["teardown"] = (M{"status": left}); left != "running" {
			delete(stages, "teardown")
		}
		if left == "no record" {
			delete(state, "teardown")
		}
		if owed := CleanupOwed(r.RunDir, state); !strings.Contains(owed, "a container of `docker run` may still run") {
			t.Errorf("%s: owed %q", left, owed)
		}
	}
	killed := newRun(t, sp, nil) // in its cleanup: nobody was told
	killed.State["teardown"] = M{"status": "unfinished", "still_running": []any{"a container of `docker run`"}}
	if left := killed.strays(); len(left) != 1 {
		t.Errorf("after a kill in the cleanup: %v", left)
	}
	again := newRun(t, sp, nil)
	if _, err := again.Go(context.Background(), []string{"teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(again.State["teardown"]); td["status"] != "ok" || again.State["still_running"] != nil {
		t.Errorf("after the person looked: %v", td)
	}
}
