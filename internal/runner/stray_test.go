package runner

import (
	"context"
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
	_ = child.Process.Kill()
	_ = child.Wait()
	again := newRun(t, sp, nil)
	if _, err := again.Go(context.Background(), []string{"teardown"}, true); err != nil {
		t.Fatal(err)
	}
	if td := util.MapOr(again.State["teardown"]); td["status"] != "ok" || again.State["still_running"] != nil {
		t.Errorf("after it ended: %v", td)
	}
}
