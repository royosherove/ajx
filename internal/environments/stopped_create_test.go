package environments

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A stop while Docker never answers the request to make the container: the
// person waits a few seconds, and the container that may still come is named
// until it is gone.
func TestAStopDuringASilentCreateEndsSoonAndOwnsTheContainer(t *testing.T) {
	tr := newTemp(t)
	engine := newFakeDocker()
	r := engine.runner(t, containerProfile(t, tr.base, nil))
	ctx := newCtx(t, tr.root, "attempt", true)
	installFakeProcesses(t, engine)
	handle := persist(t, r, ctx)
	silent := filepath.Join(tr.root, "docker")
	if err := os.WriteFile(silent, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.dockerBinary = silent
	var create []string
	var stop context.CancelFunc
	ctx.Go, stop = context.WithCancel(context.Background())
	defer stop()
	r.docker = func(args []string, handle util.M, timeout float64) (DockerResult, error) {
		if args[0] != "run" {
			return engine.call(args, handle, timeout)
		}
		create = args
		time.AfterFunc(200*time.Millisecond, stop)
		return r.realDocker(args, handle, timeout)
	}
	begin := time.Now()
	if _, err := r.Prepare(ctx); !util.Interrupted(err) || time.Since(begin) > 15*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(begin))
	}
	if r.hurried != silentDocker {
		t.Fatalf("hurried %v", r.hurried)
	}
	engine.unreachable = true
	record, err := r.Release(ctx)
	if err != nil || record["confirmed"] != false || record["unanswered_at"] == nil {
		t.Fatalf("a rerun is not told that the container may still come: %v %v", record, err)
	}
	engine.unreachable = false
	record, err = r.Release(ctx)
	if err != nil || record["confirmed"] != false || record["name"] != handle["name"] {
		t.Fatalf("a container that may still come was called gone: %v %v", record, err)
	}
	if _, err := engine.call(create, handle, 0); err != nil { // Docker wakes up
		t.Fatal(err)
	}
	if record, err = r.Release(ctx); err != nil || record["status"] != "released" || len(engine.containers) != 0 {
		t.Fatalf("%v %v, left %d", record, err, len(engine.containers))
	}
	if record, err = r.Release(ctx); err != nil || record["confirmed"] != true {
		t.Fatalf("it was removed, and is said to come still: %v %v", record, err)
	}
	// A rerun right after the stop: Docker makes the container while it looks.
	ctx.Go = context.Background()
	ctx.State["environment_cleanup"] = util.M{"confirmed": false, "unanswered_at": timeNow()}
	again := engine.runner(t, containerProfile(t, tr.base, nil))
	asked := 0
	again.docker = func(args []string, handle util.M, timeout float64) (DockerResult, error) {
		if asked++; asked == 3 { // after the first look: an inspection and a listing
			if _, err := engine.call(create, handle, 0); err != nil {
				t.Error(err)
			}
		}
		return engine.call(args, handle, timeout)
	}
	if record, err = again.Release(ctx); err != nil || record["status"] != "released" || len(engine.containers) != 0 {
		t.Fatalf("%v %v, left %d", record, err, len(engine.containers))
	}
	ctx.State["environment_cleanup"] = util.M{"confirmed": false, "unanswered_at": timeNow() - lateCreate}
	if record, err = engine.runner(t, containerProfile(t, tr.base, nil)).Release(ctx); err != nil || record["confirmed"] != true {
		t.Fatalf("long gone, and still waited for: %v %v", record, err)
	}
}

// Stopped before Docker was asked to make anything, a silent Docker has
// nothing to answer.
func TestAStopBeforeTheCreateAsksDockerNothingMore(t *testing.T) {
	tr := newTemp(t)
	engine := newFakeDocker()
	r := engine.runner(t, containerProfile(t, tr.base, nil))
	ctx := newCtx(t, tr.root, "attempt", true)
	persist(t, r, ctx)
	var stop context.CancelFunc
	ctx.Go, stop = context.WithCancel(context.Background())
	r.docker = func([]string, util.M, float64) (DockerResult, error) {
		stop()
		return DockerResult{}, util.ErrInterrupted
	}
	if _, err := r.Prepare(ctx); !util.Interrupted(err) {
		t.Fatal(err)
	}
	r.docker = func(args []string, _ util.M, _ float64) (DockerResult, error) {
		t.Fatalf("asked docker %v", args)
		return DockerResult{}, nil
	}
	if record, err := r.Release(ctx); err != nil || record["confirmed"] != true {
		t.Fatalf("%v %v", record, err)
	}
}

// A stop reaches the Docker command that Plan or Wrap waits for.
func TestAStopEndsTheDockerCommandThatPlanAndWrapWaitFor(t *testing.T) {
	tr := newTemp(t)
	engine := newFakeDocker()
	r := engine.runner(t, containerProfile(t, tr.base, nil))
	ctx := newCtx(t, tr.root, "attempt", true)
	installFakeProcesses(t, engine)
	silent := filepath.Join(tr.root, "docker")
	if err := os.WriteFile(silent, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ends := func(what string, call func() error) {
		t.Helper()
		var stop context.CancelFunc
		ctx.Go, stop = context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, stop)
		r.SetDocker(silent, nil)
		begin := time.Now()
		if err := call(); !util.Interrupted(err) || time.Since(begin) > 10*time.Second {
			t.Fatalf("%s: err %v after %s", what, err, time.Since(begin))
		}
		ctx.Go = context.Background()
		r.SetDocker(silent, engine.call)
	}
	ends("plan", func() error { _, err := r.Plan(ctx); return err })
	persist(t, r, ctx)
	if _, err := r.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	ends("wrap", func() error { _, err := r.Wrap([]string{"true"}, ctx, nil); return err })
	ends("abort", func() error {
		if record := r.Abort(ctx); record["confirmed"] != false || r.hurried != silentDocker {
			t.Fatalf("%v, hurried %v", record, r.hurried)
		}
		return util.ErrInterrupted
	})
}

func TestAskToolEndsWhatTheToolLeavesBehind(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	begin := time.Now()
	res, err := AskTool(context.Background(), []string{"sh", "-c", "sleep 60 & echo $! > " + pid + "; echo 1.0"}, t.TempDir(),
		map[string]string{"PATH": os.Getenv("PATH")})
	if err != nil || !isZero(res["exit_code"]) || time.Since(begin) > 10*time.Second {
		t.Fatalf("%v %v after %s", res, err, time.Since(begin))
	}
	left, err := strconv.Atoi(strings.TrimSpace(readFile(t, pid)))
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); syscall.Kill(left, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the tool's background program is still there")
		}
	}
}

// A stop never cuts the command that ends the workers: it would go on in the
// container, and the environment would look as if it could not be cleaned up.
func TestAStopDoesNotCutTheCommandThatEndsTheWorkers(t *testing.T) {
	tr := newTemp(t)
	engine := newFakeDocker()
	r := engine.runner(t, containerProfile(t, tr.base, nil))
	ctx := newCtx(t, tr.root, "attempt", true)
	installFakeProcesses(t, engine)
	persist(t, r, ctx)
	if _, err := r.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	var stop context.CancelFunc
	ctx.Go, stop = context.WithCancel(context.Background())
	r.docker = func(args []string, handle util.M, timeout float64) (DockerResult, error) {
		if args[0] == "exec" {
			stop()
			if r.stop != nil || !r.shielded {
				t.Error("a stop can cut it")
			}
		}
		if r.stop != nil && r.stop.Err() != nil {
			return DockerResult{}, util.ErrInterrupted
		}
		return engine.call(args, handle, timeout)
	}
	if record := r.Abort(ctx); record["confirmed"] != true || record["environment_retained"] != true || len(engine.containers) != 1 {
		t.Fatalf("%v, %d containers", record, len(engine.containers))
	}
}
