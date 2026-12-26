package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/render"
	"github.com/royosherove/ajx/internal/spec"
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
// that the person names after they looked does. A plain run after a cut [[setup]] repeats the cleanup too: that proves nothing.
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
	for _, c := range []struct{ name, begins, starts string }{
		{"setup", "[[setup]]\nrun = \"exit 3\"\n", ""},
		{"preflight", "[[preflight]]\nrun = \": $AJX_RUN_TOKEN; exit 3\"\n", "; once that is confirmed, `ajx run <trial> --runs f-r1` starts it."},
	} {
		sp := loadSpec(t, writeTrial(t, t.TempDir(), c.begins+"[[teardown]]\nrun = \"true\"\n", ""))
		go1 := func(byHand bool, stages ...string) M {
			r := newRun(t, sp, nil)
			if r.cleanedByHand = byHand; r.Status("prepare") == "" {
				r.Ctx().Stray(util.Stray{Name: "a container of `docker run`"})
			}
			if _, err := r.Go(context.Background(), stages, true); err != nil {
				t.Fatal(err)
			}
			return util.MapOr(r.State["teardown"])
		}
		for n := range 3 { // the one that cut it, and two plain ones
			if td := go1(false); td["status"] != "failed" || len(util.List(td["still_running"])) != 1 {
				t.Errorf("%s, plain run %d: %v", c.name, n+1, td)
			}
		}
		left := WhyNotStarted(sp, util.Maps(sp["cells"])[0], 1)
		if left == nil || !strings.Contains(left.Way, "`ajx run <trial> --runs f-r1 --stages teardown,render` ") || !strings.Contains(left.Way, c.starts) {
			t.Errorf("%s, the way on: %v", c.name, left)
		}
		if td := go1(false, "render"); td["status"] != "failed" || len(util.List(td["still_running"])) != 1 { // it repeats the cleanup too
			t.Errorf("%s, a call that does not name the teardown: %v", c.name, td)
		}
		cut := newRun(t, sp, nil) // the named one is cut while its commands run: they proved nothing
		cut.cleanupNamed = true
		if beside, open := cut.lookBeside(); len(beside) != 0 || len(open) != 1 || len(util.List(cut.State["still_running"])) != 1 {
			t.Errorf("%s, before the commands: %v %v %v", c.name, beside, open, cut.State["still_running"])
		}
		if td := go1(c.name == "setup", "teardown", "render"); td["status"] != "ok" {
			t.Errorf("%s, by its name: %v", c.name, td)
		}
	}
}

// A cleanup that ended well says nothing about a command inside a container: only docker does, or the person.
func TestAWorkerBehindDockerExecIsToldUntilItsContainerWasEnded(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ps gives no exact words, so no container is named")
	}
	tmp := t.TempDir()
	docker := filepath.Join(tmp, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\ncase $1 in exec) sleep 60;; rm) touch "+tmp+"/gone;; ps) test -e "+tmp+"/gone || echo '1f2e box  ';; esac\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))
	trial := func(teardown string) M {
		path := writeTrial(t, tmp, fmt.Sprintf("[runner]\ntype = \"wrapper\"\nprefix = [%q, \"exec\", \"-i\", \"box\"]\n[[teardown]]\nrun = %q\n", docker, teardown), "")
		text, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte(strings.Replace(string(text), "[trial]\n", "[trial]\ntimeout_seconds = 1\n", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return loadSpec(t, path)
	}
	sp := trial("true")
	if said := strings.Join(spec.RunnerWarnings(sp, []spec.PlanItem{{Cell: util.Maps(sp["cells"])[0], Rep: 1}}), "\n"); strings.Count(said, "starts the worker through docker") != 1 {
		t.Errorf("before the start: %s", said)
	}
	stages, inside := []string{"prepare", "execute", "teardown"}, "a command inside the container box, whose `docker exec` was cut"
	r := newRun(t, sp, nil)
	if _, err := r.Go(context.Background(), stages, true); err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"the first cleanup", "a repeated one"} {
		if td := util.MapOr(r.State["teardown"]); td["status"] != "failed" || !strings.Contains(strings.Join(util.Strings(td["still_running"]), ""), inside) {
			t.Errorf("%s: %v", by, td)
		}
		r = newRun(t, sp, nil)
		if _, err := r.Go(context.Background(), []string{"teardown"}, true); err != nil {
			t.Fatal(err)
		}
	}
	r = newRun(t, sp, nil)
	r.cleanedByHand = true
	if _, err := r.Go(context.Background(), []string{"teardown"}, true); err != nil || util.Get(r.State, "teardown", "status") != "ok" {
		t.Errorf("by hand: %v %v", r.State["teardown"], err)
	}
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(r.RunDir))); err != nil {
		t.Fatal(err)
	}
	r = newRun(t, trial("docker rm -f box"), nil)
	if _, err := r.Go(context.Background(), stages, true); err != nil || util.Get(r.State, "teardown", "status") != "ok" || r.State["still_running"] != nil {
		t.Errorf("a cleanup that ends the container: %v %v", r.State["teardown"], err)
	}
}

// Docker that gives no answer is no "gone", and what it never showed can be elsewhere: then a repeated cleanup counts, as for `docker run`.
func TestACutComposeIsGoneOnlyWhenDockerShowedItBefore(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))
	docker := func(script string) {
		if err := os.WriteFile(filepath.Join(tmp, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := newRun(t, loadSpec(t, writeTrial(t, tmp, "[[teardown]]\nrun = \"true\"\n", "")), nil)
	if _, err := r.Go(context.Background(), []string{"prepare"}, true); err != nil {
		t.Fatal(err)
	}
	mine := "echo '1f2e t-1 " + filepath.Base(util.S(r.paths()["workspace"])) + " /x'"
	for _, c := range []struct{ name, before, after, told string }{
		{"run, still there", "echo '1f2e web  '", "echo '1f2e web  '", "1"}, {"run, gone", "echo '1f2e web  '", "true", ""}, {"run, then silent", "echo '1f2e web  '", "exit 1", "1"},
		{"silent", "exit 1", "exit 1", "1"}, {"shown, then gone", mine, "true", ""}, {"shown, then silent", mine, mine + "; exit 1", "1"},
		{"never shown", "true", "true", ""}, {"another stack", "echo '1f2e t-1 other /x'", "true", ""}, {"still there", mine, mine, "1"},
	} {
		r.State["still_running"], r.told, r.cut = []any{M{"pid": int64(0), "id": "", "of": "compose:", "name": "it"}}, nil, nil
		if r.cleanupNamed = strings.HasPrefix(c.name, "run"); r.cleanupNamed { // the retry line does not settle what docker still shows
			r.State["still_running"] = []any{M{"pid": int64(0), "id": "", "of": "", "name": "it", "seen": "1f2e"}}
		}
		delete(r.State, "teardown")
		for n, script := range []string{c.before, c.after} {
			docker(script)
			r.dockerSilent, r.dockerTook, r.told = false, 0, [][]string{{}, {"it"}}[n] // the second: the cleanup before told it
			if left := r.strays(); len(left) != []int{1, len(c.told)}[n] {
				t.Errorf("%s, cleanup %d: %v", c.name, n+1, left)
			}
		}
	}
}

// ajx was killed, so the repair is what cuts the client. It is told by the launch record until a run takes it over.
func TestARepairTellsWhatTheWorkersDockerLeft(t *testing.T) {
	tmp := t.TempDir()
	docker := filepath.Join(tmp, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\nsleep 60\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, loadSpec(t, writeTrial(t, tmp, "[[teardown]]\nrun = \"true\"\n", "")), nil)
	if _, err := r.Go(context.Background(), []string{"prepare"}, true); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	ctx, stop := context.WithCancel(util.WithProcessRecord(context.Background(), r.processRecordPath()))
	defer stop()
	go func() {
		defer close(ended)
		_, _ = util.RunStreaming(ctx, []string{docker, "compose", "up"}, tmp, filepath.Join(tmp, "o"), filepath.Join(tmp, "e"), time.Minute, util.StreamOpts{Stray: func(util.Stray) {}})
	}()
	for i := 0; util.RecordedWorker(r.processRecordPath()) != util.WorkerRuns && i < 200; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := util.StopRecordedProcess(r.processRecordPath()); err != nil { // as --end-left-worker does
		t.Fatal(err)
	}
	<-ended
	if owed := CleanupOwed(r.RunDir, r.State); !strings.Contains(owed, "a container of a `docker compose` command that was cut") {
		t.Errorf("status: %q", owed)
	}
	r.State["execute"] = M{"process_record": "execute.process.json", "stop_reason": "running"}
	r.stages()["execute"] = M{"status": "interrupted"}
	if err := r.ensureWorkerStopped(); err != nil || len(util.List(r.State["still_running"])) != 1 {
		t.Errorf("the run that goes on: %v %v", r.State["still_running"], err)
	}
}
