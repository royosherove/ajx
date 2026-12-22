package environments

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// After an interruption a Docker that does not answer must not hold the person
// up: each command gets a short time, and once one got none the next get less.
func TestDockerCommandsAreShortAfterAnInterruption(t *testing.T) {
	tr := newTemp(t)
	engine := newFakeDocker()
	r := engine.runner(t, containerProfile(t, tr.base, nil))
	ctx := newCtx(t, tr.root, "attempt", true)
	installFakeProcesses(t, engine)
	persist(t, r, ctx)
	if _, err := r.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if r.hurried != 0 {
		t.Fatalf("hurried before an interruption: %v", r.hurried)
	}
	previous := tailProcess
	t.Cleanup(func() { tailProcess = previous })
	tailProcess = func(context.Context, []string, string, float64, map[string]string, io.Writer) (util.M, error) {
		return nil, util.ErrInterrupted
	}
	if _, err := r.ShellChecked("sleep 60", ctx, 60, nil); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if r.hurried != hurriedDocker {
		t.Fatalf("hurried %v", r.hurried)
	}
	silent := filepath.Join(tr.root, "docker")
	if err := os.WriteFile(silent, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.SetDocker(silent, nil)
	r.hurried = 0.3
	begin := time.Now()
	if _, err := r.docker([]string{"info"}, nil, 30); err == nil || time.Since(begin) > 10*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(begin))
	}
	if r.hurried != silentDocker {
		t.Fatalf("hurried after silence %v", r.hurried)
	}
	// Known to be silent: no command waits for it again, and Abort leaves the removal to the caller.
	asked := 0
	r.SetDocker(silent, func([]string, util.M, float64) (DockerResult, error) {
		asked++
		return DockerResult{}, envError("silent")
	})
	if _, err := r.ShellChecked("true", ctx, 60, nil); err == nil || asked != 0 {
		t.Fatalf("err %v, asked %d times", err, asked)
	}
	if record := r.Abort(ctx); record["confirmed"] != false || record["environment_retained"] != true || asked != 1 {
		t.Fatalf("%v, asked %d times", record, asked)
	}
}

// A stop reaches Abort before anything else has said so (a stopped worker).
func TestAbortAfterAStopIsShort(t *testing.T) {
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
	stop()
	if r.Abort(ctx); r.hurried != hurriedDocker {
		t.Fatalf("hurried %v", r.hurried)
	}
}
