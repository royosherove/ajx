package environments

import (
	"context"
	"os"
	"path/filepath"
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
	record, err := r.Release(ctx)
	if err != nil || record["confirmed"] != false || record["name"] != handle["name"] {
		t.Fatalf("a container that may still come was called gone: %v %v", record, err)
	}
	if _, err := engine.call(create, handle, 0); err != nil { // Docker wakes up
		t.Fatal(err)
	}
	if record, err = r.Release(ctx); err != nil || record["status"] != "released" || len(engine.containers) != 0 {
		t.Fatalf("%v %v, left %d", record, err, len(engine.containers))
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
