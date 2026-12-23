package environments

import (
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

func TestEndedSaysWhyACommandInTheContainerHasNoAnswer(t *testing.T) {
	f := newContainerFixture(t)
	r, ctx, handle, _ := f.prepared(t, util.M{"limits": util.M{"lifetime_seconds": int64(60)}})
	if got := r.Ended(ctx); got != "" {
		t.Fatalf("a container that runs: %q", got)
	}
	util.MapOr(f.container(handle)["State"])["Running"] = false
	if got := r.Ended(ctx); got != "the container had ended (lifetime_seconds = 60)" {
		t.Fatalf("stopped: %q", got)
	}
	f.engine.remove(util.S(handle["name"]))
	if got := r.Ended(ctx); got != "the container had ended (lifetime_seconds = 60)" {
		t.Fatalf("gone: %q", got)
	}
	r.docker = func([]string, util.M, float64) (DockerResult, error) { return DockerResult{Code: 1}, nil }
	if got := r.Ended(ctx); !strings.HasPrefix(got, "Cannot inspect container") {
		t.Fatalf("Docker gives no answer: %q", got)
	}
}
