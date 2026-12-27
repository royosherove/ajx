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

	"github.com/royosherove/ajx/internal/envcheck"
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

// Nobody can ask about a container that a cut `docker run` may have left. No cleanup confirms it, whoever repeats it: only the person does.
func TestACutDockerRunIsToldUntilThePersonConfirms(t *testing.T) {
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
	for _, c := range []struct{ name, begins, starts string }{
		{"setup", "[[setup]]\nrun = \"exit 3\"\n", "For a fresh attempt"},
		{"preflight", "[[preflight]]\nrun = \": $AJX_RUN_TOKEN; exit 3\"\n", "Then `ajx run <trial> --runs f-r1` starts it"},
	} {
		sp := loadSpec(t, writeTrial(t, t.TempDir(), c.begins+"[[teardown]]\nrun = \"true\"\n", ""))
		next := func(byHand bool, stages ...string) *Run {
			r := newRun(t, sp, nil)
			if r.cleanedByHand = byHand; r.Status("prepare") == "" {
				r.Ctx().Stray(util.Stray{Name: "a container of `docker run`"})
			}
			if _, err := r.Go(context.Background(), stages, true); err != nil {
				t.Fatal(err)
			}
			return r
		}
		for n, stages := range [][]string{nil, nil, {"render"}, {"teardown", "render"}, {"teardown", "render"}} { // the one that cut it, then others
			if td := util.MapOr(next(false, stages...).State["teardown"]); td["status"] != "failed" || len(util.List(td["still_running"])) != 1 {
				t.Errorf("%s, call %d: %v", c.name, n+1, td)
			}
		}
		way := "`ajx run <trial> --runs f-r1 --stages teardown,render --cleaned-by-hand`"
		if left := WhyNotStarted(sp, util.Maps(sp["cells"])[0], 1); left == nil || !strings.Contains(left.Way, way) || !strings.Contains(left.Way, c.starts) {
			t.Errorf("%s, the way on: %v", c.name, left)
		}
		if said := CleanupAgain(newRun(t, sp, nil).State, "f-r1"); !strings.HasSuffix(said, way) || strings.Count(said, "`ajx run") != 1 {
			t.Errorf("%s: %s", c.name, said)
		}
		cut := newRun(t, sp, nil) // the cleanup itself was cut: the person who names it confirms it at once
		util.Map(cut.State["teardown"])["status"] = "unfinished"
		if err := cut.save(); err != nil {
			t.Fatal(err)
		}
		if r := next(true, "teardown", "render"); util.Get(r.State, "teardown", "status") != "ok" || r.State["still_running"] != nil {
			t.Errorf("%s, by hand: %v", c.name, r.State["teardown"])
		}
	}
}

// A teardown that failed beside a cut docker client runs again first: the person's word stands for the client only.
func TestAFailedTeardownRunsAgainBeforeThePersonConfirms(t *testing.T) {
	again, hand := "`ajx run <trial> --runs f-r1 --stages teardown,render`", "`ajx run <trial> --runs f-r1 --stages teardown,render --cleaned-by-hand`"
	for _, flagAlone := range []bool{true, false} {
		tmp := t.TempDir()
		free := filepath.Join(tmp, "free")
		sp := loadSpec(t, writeTrial(t, tmp, "[[setup]]\nrun = \""+touched+"exit 3\"\n[[teardown]]\nrun = \"mkdir "+tmp+"/once\"\n[[teardown]]\nrun = \"test -e "+free+"\"\n", ""))
		var logs []string
		next := func(byHand bool, stages ...string) M {
			r := newRun(t, sp, func(s string) { logs = append(logs, s) })
			if r.cleanedByHand = byHand; r.Status("prepare") == "" {
				r.Ctx().Stray(util.Stray{Name: "a container of `docker run`"})
			}
			if _, err := r.Go(context.Background(), stages, true); err != nil {
				t.Fatal(err)
			}
			return r.State
		}
		said := CleanupAgain(next(false), "f-r1")
		if first := strings.Index(said, again); first < 0 || first > strings.Index(said, hand) || !strings.Contains(said, "no teardown runs then") || !strings.Contains(strings.Join(logs, "\n"), said) {
			t.Errorf("the order: %s\n%s", said, strings.Join(logs, "\n"))
		}
		if flagAlone {
			for range 2 { // typed twice
				if td := util.MapOr(next(true, "teardown", "render")["teardown"]); td["status"] != "ok" || len(util.List(td["not_run"])) != 1 ||
					!strings.Contains(envcheck.NotRun(td), "test -e "+free) || !strings.Contains(strings.Join(logs, "\n"), "was not run again") {
					t.Errorf("the flag alone: %v", td)
				}
				sp["teardown"] = []any{} // out of the trial file since: it is still not run
			}
			continue
		}
		if err := os.WriteFile(free, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if said := CleanupAgain(next(false, "teardown", "render"), "f-r1"); strings.Contains(said, again) || !strings.Contains(said, hand) || !strings.Contains(said, "failed when it was repeated") {
			t.Errorf("once it ended well: %s", said)
		}
		later := newRun(t, sp, nil) // it is prepared again: a preflight can have made something since
		later.stages()["prepare"] = M{"status": "interrupted", "at": util.Now()}
		delete(later.State, "teardown")
		if open := later.notEndedWell(util.Maps(sp["teardown"]), nil); len(open) != 2 {
			t.Errorf("of an earlier prepare: %v", open)
		}
		if td := util.MapOr(next(true, "teardown", "render")["teardown"]); td["status"] != "ok" || td["not_run"] != nil {
			t.Errorf("at the end: %v", td)
		}
	}
}

// The preflight of an attempt with an environment was cut before anything was set up.
func TestThePersonConfirmsAlsoWithAnEnvironment(t *testing.T) {
	path := writeTrial(t, t.TempDir(), "[auth.z]\ntype = \"env\"\nenv = { ZZ = \"1\" }\n[environments.e]\nbackend = \"local\"\n[[teardown]]\nrun = \"true\"\n",
		"[[cells]]\nid = \"f\"\nharness = \"fake\"\nauth = \"z\"\nenvironment = \"e\"\n")
	sp := loadSpec(t, path)
	for _, of := range []string{"", "exec box", "looks"} {
		r := newRun(t, sp, nil)
		r.stages()["prepare"] = M{"status": "interrupted"}
		delete(r.stages(), "archive")
		r.State["still_running"], r.State["teardown"] = []any{M{"pid": int64(0), "id": "", "of": of, "name": "it"}}, M{"status": "failed", "still_running": []any{"it"}}
		if err := r.save(); err != nil {
			t.Fatal(err)
		}
		r = newRun(t, sp, nil)
		r.cleanedByHand = true
		if _, err := r.Go(context.Background(), []string{"teardown", "release", "render", "archive"}, false); err != nil || util.Get(r.State, "teardown", "status") != "ok" {
			t.Errorf("%q: %v %v", of, r.State["teardown"], err)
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
		{"silent", "exit 1", "exit 1", "1"}, {"shown, then gone", mine, "true", ""}, {"shown, then silent", mine, mine + "; exit 1", "1"},
		{"never shown", "true", "true", ""}, {"looks", mine, mine, ""}, {"another stack", "echo '1f2e t-1 other /x'", "true", ""}, {"still there", mine, mine, "1"},
	} {
		r.State["still_running"], r.told, r.cut = []any{M{"pid": int64(0), "id": "", "of": map[bool]string{true: "looks", false: "compose:"}[c.name == "looks"], "name": "it"}}, nil, nil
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
