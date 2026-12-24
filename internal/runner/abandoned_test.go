package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// A run whose .lock was removed still holds its second lock.
func TestARunWithoutItsLockFileIsNotAbandoned(t *testing.T) {
	out := t.TempDir()
	lock, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(out, "runs", "a-r1")
	state := M{"stages": M{"execute": M{"status": "running", "started_at": util.Now()}}}
	if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"-", "", "{", "{}"} {
		os.Remove(filepath.Join(out, ".lock"))
		if content != "-" {
			os.WriteFile(filepath.Join(out, ".lock"), []byte(content), 0o644)
		}
		if found := AbandonedAttempt(run, state); found != nil {
			t.Errorf(".lock %q: a live run is called abandoned: %+v", content, found)
		}
	}
	lock.Close()
	if AbandonedAttempt(run, state) == nil {
		t.Error("nobody holds the folder, and the attempt still counts as running")
	}
}

// Only a lock that an ajx at work could hold keeps a "running" stage running.
func TestAbandonedAttempt(t *testing.T) {
	const began = "2026-01-02T10:00:00.000Z"
	record := func(host string, pid int, at string) string {
		started, _ := util.ProcessStart(pid)
		return fmt.Sprintf(`{"host": %q, "pid": %d, "at": %q, "started": %q}`, host, pid, at, started)
	}
	plan := M{"cells": []any{M{"id": "a", "harness": "h"}}, "trial": M{"order_seed": int64(0), "repetitions": int64(1)}}
	here, dead := hostname(), 1<<22+7 // above the highest pid of either system
	for _, c := range []struct {
		what, lock string
		gone       bool
	}{
		{"no lock", "-", true},
		{"an empty lock", "", true},
		{"the lock of a dead ajx", record(here, dead, "2026-01-02T09:59:59.000Z"), true},
		{"the ajx that began the stage", record(here, os.Getpid(), "2026-01-02T09:59:59.000Z"), false},
		{"another process that has its pid now", fmt.Sprintf(`{"host": %q, "pid": %d, "at": "2026-01-02T09:59:59.000Z", "started": "1"}`, here, os.Getpid()), true},
		{"an ajx that came later", record(here, os.Getpid(), "2026-01-02T10:00:01.000Z"), true},
		{"a live ajx, no time", record(here, os.Getpid(), ""), false},
		{"another machine", record("elsewhere", dead, "2026-01-02T10:00:01.000Z"), false},
		{"a lock that was cut", "{", true}, // a full disk or a crash: it proves no ajx at work
		{"a lock with no record in it", "{}", true},
	} {
		out := t.TempDir()
		run := filepath.Join(out, "runs", "a-r1")
		if err := os.MkdirAll(run, 0o755); err != nil {
			t.Fatal(err)
		}
		if c.lock != "-" {
			if err := os.WriteFile(filepath.Join(out, ".lock"), []byte(c.lock), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		state := M{"stages": M{"prepare": M{"status": "done"}, "execute": M{"status": "running", "started_at": began}}}
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		found := AbandonedAttempt(run, state)
		if (found != nil) != c.gone {
			t.Errorf("%s: %+v, want gone=%v", c.what, found, c.gone)
		}
		if found != nil && (found.Worker != util.WorkerNotCertain || !strings.Contains(found.Text("a-r1", found.Repair(plan, "t", out, "a-r1", true, "")), "cannot tell whether its worker still runs; its cleanup did not run. Repair it with: ajx run 't' --runs a-r1")) {
			t.Errorf("%s: %+v", c.what, found)
		}
		// it finished between the two reads
		if err := util.WriteJSON(filepath.Join(run, "state.json"), M{"stages": M{"execute": M{"status": "done"}}}); err != nil {
			t.Fatal(err)
		}
		if found := AbandonedAttempt(run, state); found != nil {
			t.Errorf("%s: a stage that has ended since: %+v", c.what, found)
		}
	}
}

// After an edit only a cleanup is named: no repeated teardown when it ended well, the
// whole one when it did not, and "nothing" only when no call and no container is left.
func TestWhatIsLeftOfAJourneyThatWasCut(t *testing.T) {
	plan := M{"cells": []any{M{"id": "a", "harness": "h"}}, "trial": M{"order_seed": int64(0), "repetitions": int64(1)}}
	box := M{"backend": "container"}
	for _, c := range []struct {
		teardown         string
		environment, end any
		call             bool
		want             string
	}{
		{"ok", nil, nil, true, " --stages release,archive"},
		{"ok", nil, nil, false, "nothing of it is left to clean up"},
		{"failed", box, nil, true, " --stages teardown,release,archive"},
		{"failed", nil, nil, false, " --stages teardown,release,archive"},
		{"ok", box, nil, false, " --stages release,archive"},
		{"ok", box, M{"confirmed": true}, false, "nothing of it is left to clean up"},
	} {
		out := t.TempDir()
		run := filepath.Join(out, "runs", "a-r1")
		state := M{"stages": M{"prepare": M{"status": "done"}, "execute": M{"status": "done"}, "teardown": M{"status": "done"}, "narrate": M{"status": "running", "at": "2026-01-02T10:00:00.000Z"}},
			"teardown": M{"status": c.teardown}, "environment": c.environment, "environment_cleanup": c.end, "worker_cleanup": M{"status": "stopped", "confirmed": true}}
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		if c.call {
			if err := util.WriteJSON(filepath.Join(run, "narrate.process.json"), M{}); err != nil {
				t.Fatal(err)
			}
		}
		found := AbandonedAttempt(run, state)
		said := found.Text("a-r1", found.Repair(plan, "t", out, "a-r1", true, "The trial"))
		if !strings.HasSuffix(said, c.want) || strings.Contains(said, "may still run;") != c.call || strings.Contains(said, "its cleanup ran") != (c.teardown == "ok") {
			t.Errorf("%+v: %s", c, said)
		}
	}
}
