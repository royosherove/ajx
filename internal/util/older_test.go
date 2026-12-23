package util

import (
	"path/filepath"
	"strings"
	"testing"
)

const (
	seenStop   = "execution interrupted; keeping captured evidence"
	unseenStop = "ajx was not running when this run was resumed; the worker may have been killed or finished unobserved"
)

// The same table is in skills/ajx/tests/test_older_ajx.py.
func TestOlderWorkerAsksAboutWhatIsNotOnRecord(t *testing.T) {
	stopped := M{"status": "stopped", "confirmed": true}
	for _, c := range []struct {
		name, runner, status, note string
		execute, extra             M
		asked                      bool
	}{
		{"killed", "local", "running", "", M{}, nil, true},
		{"killed, then resumed by the older ajx", "local", "interrupted", unseenStop, M{}, nil, true},
		{"stopped: the older ajx ended its group", "local", "interrupted", seenStop, M{}, nil, false},
		{"ended", "local", "done", "", M{"pid": int64(7), "exit_code": int64(0), "reaped": true}, nil, false},
		{"did not start", "local", "error", "", M{}, nil, false},
		{"a launch record", "local", "running", "", M{"process_record": "x"}, nil, false},
		{"a container on record elsewhere", "local", "running", "", M{}, M{"environment": M{"backend": "container"}}, false},
		{"docker, stopped", "docker", "interrupted", seenStop, M{"process_record": "x"}, M{"worker_cleanup": stopped}, true},
		{"docker, time limit", "docker", "done", "", M{"timed_out": true, "exit_code": int64(137)}, nil, true},
		{"docker, client killed", "docker", "done", "", M{"timed_out": false, "exit_code": int64(-9)}, nil, true},
		{"docker, ended", "docker", "done", "", M{"timed_out": false, "exit_code": int64(1)}, nil, false},
		{"docker, did not start", "docker", "error", "", M{"process_record": "x"},
			M{"worker_cleanup": M{"status": "not_started", "confirmed": true}}, false},
		{"docker, this ajx", "docker", "interrupted", seenStop, M{"process_record": "x", "runner_stop": nil}, nil, false},
	} {
		dir := t.TempDir()
		if err := WriteJSON(filepath.Join(dir, "environment.json"), M{"runner": M{"type": c.runner}}); err != nil {
			t.Fatal(err)
		}
		c.execute["stop_reason"] = "x"
		state := M{"stages": M{"execute": M{"status": c.status, "note": c.note}}, "execute": c.execute,
			"teardown": M{"status": "ok"}}
		for k, v := range c.extra {
			state[k] = v
		}
		reason := OlderWorker(state, dir)
		if (reason != "") != c.asked {
			t.Errorf("%s: %q", c.name, reason)
		}
		if noted := NoteOlderWorker(state, dir) != ""; noted != (c.asked && c.status != "running") ||
			noted != (Get(state, "teardown", "status") == "skipped") || noted != WorkerMayRun(state) {
			t.Errorf("%s: shown as %v", c.name, state)
		}
		if c.asked && !strings.Contains(reason, OlderWayOut(dir)) {
			t.Errorf("%s: no way out in %q", c.name, reason)
		}
		if err := WriteJSON(filepath.Join(dir, "older-worker.json"), M{"stopped": true}); err != nil {
			t.Fatal(err)
		}
		if reason := OlderWorker(state, dir); reason != "" {
			t.Errorf("%s: a person's word is not taken: %q", c.name, reason)
		}
	}
}
