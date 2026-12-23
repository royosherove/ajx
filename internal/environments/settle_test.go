package environments

// The exit code of the docker client is not the command's. These tests script
// what Docker's event log and `docker container inspect` say after a client
// ended with a code.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

func execEvent(action, id, code string) string {
	return util.Compact(util.M{"Action": action, "Actor": util.M{"Attributes": util.M{"execID": id, "exitCode": code}}}) + "\n"
}

func shortLostWait(t *testing.T) {
	old := dockerLostWait
	dockerLostWait = 300 * time.Millisecond
	t.Cleanup(func() { dockerLostWait = old })
}

func TestTheCommandsOwnExitCodeCountsNotTheClients(t *testing.T) {
	type world struct {
		f      *containerFixture
		r      *EnvironmentRunner
		handle util.M
		asked  int
	}
	mark := func(w *world) string { return "exec_create: /bin/sh -c x " + w.r.started.mark + " /bin/sh" }
	state := func(w *world, key string, value any) { util.MapOr(w.f.container(w.handle)["State"])[key] = value }
	for _, c := range []struct {
		name           string
		client         int
		stderr         string
		events         func(w *world) string
		exit           any
		problem, extra string
	}{
		{name: "ended as the client says", client: 3, events: func(w *world) string {
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "3")
		}, exit: 3},
		{name: "the stream ended early, the command failed later", client: 0, events: func(w *world) string {
			if w.asked++; w.asked < 8 {
				w.f.container(w.handle)["ExecIDs"] = []any{"mine"}
				return execEvent(mark(w), "mine", "")
			}
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "1")
		}, exit: 1, extra: "waited for the end of the command"},
		{name: "the client lost Docker, the command was right", client: 1, stderr: "error during connect: EOF", events: func(w *world) string {
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "0")
		}, exit: 0},
		{name: "another command of the same container does not count", client: 0, events: func(w *world) string {
			return execEvent("exec_create: sh ajx-env-other", "other", "") + execEvent(mark(w), "mine", "") +
				execEvent("exec_die", "mine", "1") + execEvent("exec_die", "other", "0")
		}, exit: 1},
		{name: "the log no longer names the command", client: 0, events: func(*world) string { return execEvent("exec_die", "mine", "5") }, exit: 5},
		{name: "a failure whose own words sound like Docker, no longer named", client: 1, stderr: "write: broken pipe\nunexpected EOF",
			events: func(*world) string { return execEvent("exec_die", "mine", "1") }, exit: 1},
		{name: "somebody has a shell open in the container", client: 1, events: func(w *world) string {
			w.f.container(w.handle)["ExecIDs"] = []any{"theirs"}
			return execEvent("exec_die", "mine", "1")
		}, exit: 1},
		{name: "the start leaves the log during the wait", client: 0, events: func(w *world) string {
			if w.asked++; w.asked < 4 {
				w.f.container(w.handle)["ExecIDs"] = []any{"mine"}
				return execEvent(mark(w), "mine", "")
			}
			w.f.container(w.handle)["ExecIDs"] = []any{"theirs"}
			return execEvent("exec_die", "mine", "0") + execEvent("exec_die", "other", "9")
		}, exit: 0},
		{name: "two ended and none is named, ours well", client: 0, events: func(*world) string {
			return execEvent("exec_die", "mine", "0") + execEvent("exec_die", "theirs", "7")
		}, exit: 0},
		{name: "two ended and none is named, neither well", client: 0, events: func(*world) string {
			return execEvent("exec_die", "mine", "5") + execEvent("exec_die", "theirs", "7")
		}, problem: "Docker does not say how the command ended"},
		{name: "no log, and something that ajx cannot name runs on", client: 0, events: func(w *world) string {
			w.f.container(w.handle)["ExecIDs"] = []any{"theirs"}
			return ""
		}, problem: "Docker does not say which command still runs"},
		{name: "made, never started", client: 1, stderr: "error during connect: EOF", events: func(w *world) string {
			w.f.container(w.handle)["ExecIDs"] = []any{"mine"}
			return execEvent(mark(w), "mine", "")
		}, problem: "lost before the command was started"},
		{name: "an engine without a log", client: 0, exit: 0},
		{name: "an engine without a log, a failure", client: 7, exit: 7},
		{name: "an engine without a log, a lost client", client: 1, stderr: "Cannot connect to the Docker daemon at unix:///x",
			problem: "Docker does not say how the command ended"},
		{name: "the program was killed, the container lives", client: 137, events: func(w *world) string {
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "137")
		}, exit: 137},
		{name: "the container was removed", client: 137, events: func(w *world) string {
			w.f.engine.remove(util.S(w.handle["name"]))
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "137")
		}, problem: "the container was gone before the end of the command"},
		{name: "the container was stopped", client: 137, events: func(w *world) string {
			state(w, "Running", false)
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "137")
		}, problem: "the container was stopped, restarted or removed"},
		{name: "the container was restarted", client: 137, events: func(w *world) string {
			state(w, "StartedAt", "2026-02-02T00:00:00Z")
			return execEvent(mark(w), "mine", "") + execEvent("exec_die", "mine", "137")
		}, problem: "the container was restarted"},
		{name: "Docker could not start it", client: 126, stderr: "OCI runtime exec failed: exec failed: cannot fork",
			problem: "Docker could not start the command: OCI runtime exec failed"},
		{name: "Docker gives no answer any more", client: 1, stderr: "unexpected EOF", events: func(w *world) string {
			w.f.engine.unreachable = true
			return ""
		}, problem: "Docker gave no answer after the connection to it was lost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			shortLostWait(t)
			f := newContainerFixture(t)
			r, ctx, handle, _ := f.prepared(t, nil)
			w := &world{f: f, r: r, handle: handle}
			f.process.handler = func([]string) util.M {
				out := result("", int64(c.client), false)
				out["stderr"] = c.stderr
				return out
			}
			if c.events != nil {
				f.engine.events = func() string { return c.events(w) }
			}
			res := r.Shell("x", ctx, 3, nil)
			if c.problem != "" {
				if res["exit_code"] != nil || !strings.Contains(util.S(res["error"]), c.problem) {
					t.Fatalf("want the problem %q, got %v", c.problem, res)
				}
				return
			}
			if fmt.Sprint(res["exit_code"]) != fmt.Sprint(c.exit) || res["error"] != nil {
				t.Fatalf("exit %v, want %v: %v", res["exit_code"], c.exit, res)
			}
			if c.extra != "" && !strings.Contains(util.S(res["docker_note"]), c.extra) {
				t.Fatalf("note %v", res["docker_note"])
			}
		})
	}
}

func TestACommandThatOutlivesItsClientStillHasItsTimeLimit(t *testing.T) {
	f := newContainerFixture(t)
	r, ctx, handle, _ := f.prepared(t, nil)
	f.process.handler = func([]string) util.M { return result("", int64(0), false) }
	f.engine.events = func() string {
		f.container(handle)["ExecIDs"] = []any{"mine"}
		return execEvent("exec_create: sh "+r.started.mark, "mine", "")
	}
	res := r.Shell("x", ctx, 1, nil)
	if res["timed_out"] != true || res["exit_code"] != nil || util.Get(res, "environment_abort", "confirmed") != true {
		t.Fatalf("%v", res)
	}
}

// Docker's log holds the last 256 events of the whole machine, so the id of a
// long command is learned while it runs.
func TestTheIDOfALongCommandIsLearnedWhileItRuns(t *testing.T) {
	dir := t.TempDir()
	e := startedExec{mark: "ajx-env-one", learned: make(chan string, 1)}
	writeFile(t, dir+"/log", execEvent("exec_create: sh ajx-env-one", "mine", ""))
	docker := dir + "/docker"
	writeFile(t, docker, "#!/bin/sh\ncat "+dir+"/log\n")
	if err := os.Chmod(docker, 0o755); err != nil {
		t.Fatal(err)
	}
	learnID(context.Background(), []string{docker}, e)
	select {
	case id := <-e.learned:
		if id != "mine" {
			t.Fatal(id)
		}
	default:
		t.Fatal("not learned")
	}
}

func TestADockerThatIsAwayWhenTheTimeLimitPassesGivesNoVerdict(t *testing.T) {
	f := newContainerFixture(t)
	r, ctx, _, _ := f.prepared(t, nil)
	f.process.handler = func([]string) util.M { return result("", int64(1), false) }
	f.engine.events = func() string { f.engine.unreachable = true; return "" }
	res := r.Shell("x", ctx, 1, nil)
	if res["timed_out"] == true || !strings.Contains(util.S(res["error"]), "Docker gave no answer") {
		t.Fatalf("%v", res)
	}
}

func TestAClientThatWasKilledDoesNotGiveTheCommandItsSignal(t *testing.T) {
	f := newContainerFixture(t)
	r, ctx, _, _ := f.prepared(t, nil)
	f.process.handler = func([]string) util.M { return result("", int64(-9), false) }
	res := r.Shell("x", ctx, 5, nil)
	if res["exit_code"] != nil || !strings.Contains(util.S(res["error"]), "Docker does not say how the command ended") {
		t.Fatalf("%v", res)
	}
	if r.Gone(ctx) {
		t.Fatal("the container is there")
	}
	f.engine.containers, f.engine.order = map[string]util.M{}, nil
	if !r.Gone(ctx) {
		t.Fatal("the container is gone")
	}
}
