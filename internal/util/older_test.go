package util

import (
	"os"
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
		{"stopped in the moment of the launch", "local", "interrupted", seenStop, M{"stopped_at": "2026-01-01T00:00:00.002Z"}, nil, true},
		{"stopped later", "local", "interrupted", seenStop, M{"stopped_at": "2026-01-01T00:00:09.000Z"}, nil, false},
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
		{"docker, cut before its record was saved", "docker", "running", "", M{"started_at": nil}, nil, false},
		{"docker, narrating", "docker", "done", "", M{"exit_code": int64(0)},
			M{"stages": M{"execute": M{"status": "done"}, "narrate": M{"status": "running"}}}, true},
		{"docker, narration at its limit", "docker", "done", "", M{"exit_code": int64(0)},
			M{"narrate": M{"timed_out": true}}, true},
		{"docker, narration rebuilt", "docker", "done", "", M{"exit_code": int64(0)},
			M{"narrate": M{"reconstruction": true}, "narration_failure": M{"category": "resume_error"}}, true},
		{"docker, narrated too little", "docker", "done", "", M{"exit_code": int64(0)},
			M{"narrate": M{"reconstruction": true, "started_at": "2026-01-01T00:10:01.000Z"},
				"narration_failure": M{"category": "empty_or_short", "stop_reason": "success"}}, false},
		{"docker, narrated too little and stayed", "docker", "done", "", M{"exit_code": int64(0)},
			M{"narrate": M{"reconstruction": true, "started_at": "2026-01-01T00:20:00.000Z"},
				"narration_failure": M{"category": "empty_or_short", "stop_reason": "success"}}, true},
		{"docker, never resumed", "docker", "done", "", M{"exit_code": int64(0)},
			M{"narrate": M{"reconstruction": true}, "narration_failure": M{"category": "session_unavailable"}}, false},
		{"docker, this ajx", "docker", "interrupted", seenStop, M{"process_record": "x", "runner_stop": nil}, nil, false},
	} {
		dir := t.TempDir()
		if err := WriteJSON(filepath.Join(dir, "environment.json"), M{"runner": M{"type": c.runner}}); err != nil {
			t.Fatal(err)
		}
		raw := []byte("{\"at\": \"2026-01-01T00:10:00.000Z\", \"line\": \"{}\"}\n")
		if err := os.WriteFile(filepath.Join(dir, "narrate.raw.jsonl"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, given := c.execute["started_at"]; !given {
			c.execute["started_at"] = "2026-01-01T00:00:00.000Z"
		}
		state := M{"stages": M{"execute": M{"status": c.status, "note": c.note}}, "execute": c.execute,
			"teardown": M{"status": "ok"}}
		for k, v := range c.extra {
			state[k] = v
		}
		if live := NoteOlderWorker(state, dir, true) != ""; live != (c.asked && c.status != "running" && c.name != "docker, narrating") {
			t.Errorf("%s: shown as %v while an ajx is at work", c.name, state)
		}
		state["teardown"], state["worker_cleanup"] = M{"status": "ok"}, c.extra["worker_cleanup"]
		reason := OlderWorker(state, dir)
		if (reason != "") != c.asked {
			t.Errorf("%s: %q", c.name, reason)
		}
		if noted := NoteOlderWorker(state, dir, false) != ""; noted != c.asked ||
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

// The same table is in skills/ajx/tests/test_older_ajx.py.
func TestWhetherAnOlderSetupHadBegun(t *testing.T) {
	sp := M{"setup": []any{M{"run": "x"}}, "preflight": []any{M{"run": "y"}}}
	passed, failed, ran := []any{M{"passed": true}}, []any{M{"passed": false}}, []any{M{"cmd": "x", "exit_code": int64(1)}}
	for _, c := range []struct {
		name, status     string
		state            M
		preflight, setup []any
		began            bool
	}{
		{"setup failed", "error", nil, passed, ran, true},
		{"preflight failed", "error", nil, failed, nil, false},
		{"the program is missing", "error", nil, nil, nil, false},
		{"cut in the first setup command", "running", nil, passed, nil, true},
		{"cut in preflight", "running", nil, nil, nil, false},
		{"cut in preflight, after a try that failed there", "interrupted", nil, failed, nil, false},
		{"this ajx, cut before setup", "running", M{"setup_started": false, "prepare_token": "a"}, passed, nil, false},
		{"this ajx, then the older one", "error", M{"setup_started": false, "prepare_token": "b"}, passed, ran, true},
	} {
		dir := t.TempDir()
		for name, content := range map[string][]any{"preflight.json": c.preflight, "setup.json": c.setup} {
			if content != nil {
				if err := WriteJSON(filepath.Join(dir, name), content); err != nil {
					t.Fatal(err)
				}
			}
		}
		state := M{"stages": M{"prepare": M{"status": c.status}}, "owned_paths": []any{}, "run_token": "a"}
		for k, v := range c.state {
			state[k] = v
		}
		if began := OlderSetupBegan(state, sp, dir); began != c.began {
			t.Errorf("%s: %v", c.name, began)
		}
	}
}

func TestAnOlderTeardownDoesNotAnswerForALaterSetup(t *testing.T) {
	for _, c := range []struct {
		status, at, began string
		kept              bool
	}{{"error", "2026-01-01T00:00:05Z", "2026-01-01T00:00:09Z", false}, {"error", "2026-01-01T00:00:12Z", "2026-01-01T00:00:09Z", true},
		{"running", "2026-01-01T00:00:12Z", "2026-01-01T00:00:09Z", false}, {"interrupted", "2026-01-01T00:00:12Z", "2026-01-01T00:00:09Z", false}} {
		dir := t.TempDir()
		if err := WriteJSON(filepath.Join(dir, "setup.json"), []any{M{"cmd": "x", "started_at": c.began}}); err != nil {
			t.Fatal(err)
		}
		state := M{"stages": M{"prepare": M{"status": c.status, "at": "2026-01-01T00:00:20Z"}, "teardown": M{"status": "done", "at": c.at}}, "teardown": M{"status": "ok"}}
		if DropOlderTeardown(state, dir); (state["teardown"] != nil) != c.kept || (Get(state, "stages", "teardown") != nil) != c.kept {
			t.Errorf("teardown at %s, setup at %s: %v", c.at, c.began, state)
		}
	}
}

func TestWhichErrorOfAnOlderArchiveMeansThatItsCopyIsWhole(t *testing.T) {
	for text, whole := range map[string]bool{
		"unlinkat /ws/ab/ro/f: permission denied":                                                   true,
		"PermissionError: [Errno 13] Permission denied: '/ws/ab/ro'":                                true,
		"open /ws/ab/secret: permission denied":                                                     false,
		"Error: [('/ws/ab/f', '/out/runs/a-r1/workspace/f', '[Errno 28] No space left on device')]": false,
		"PermissionError: [Errno 13] Permission denied: '/out/runs/a-r1/workspace/ro'":              false,
		"": false,
	} {
		if OlderCopied(text, "/ws/ab", "/out/runs/a-r1") != whole {
			t.Errorf("%q", text)
		}
	}
}
