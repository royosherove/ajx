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
		if said := ""; found != nil { // the trial file is not where it was: whether it names this folder is not known
			if said = found.Repair(nil, "", out, "a-r1", true, ""); said != "Repair it with: ajx run <trial> --output '"+out+"' --runs a-r1" {
				t.Errorf("%s: %s", c.what, said)
			}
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

// TestOnlyDockerEndsAWorkerInAContainer: whatever the state says, a container on
// record is open until docker says that it has ended. The same table as in
// skills/ajx/tests/test_abandoned.py.
func TestOnlyDockerEndsAWorkerInAContainer(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
[ "$DOCKER_CONTEXT$DOCKER_HOST" = "$WANT" ] || { echo "No such container, for another docker was asked" >&2; exit 1; }
[ -z "$SAID" ] || { echo "$SAID"; exit 0; }
echo "$PROBLEM" >&2; exit 1
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const gone, silent = "Error response from daemon: No such container: x", "Cannot connect to the Docker daemon"
	for i, c := range []struct{ env, host, said, problem, worker, words string }{ // host: what this shell names
		{`,"env":{"DOCKER_CONTEXT":"here"}`, "", "", silent, util.WorkerNotCertain, "end it with `docker --context here rm -f ID` once docker answers"},
		{`,"env":{"DOCKER_CONTEXT":"here"}`, "tcp://other", "", silent, util.WorkerNotCertain, "is gone for good, type `rm "},
		{`,"env":{"DOCKER_CONTEXT":"here"}`, "tcp://other", "true", "", util.WorkerRuns, "still runs: end it with `docker --context here rm -f ID`"},
		{`,"env":{"DOCKER_CONTEXT":"default"}`, "tcp://other", "true", "", util.WorkerRuns, "`env -u DOCKER_HOST docker --context default rm -f ID`"},
		{`,"env":{"DOCKER_HOST":"unix:///a b"}`, "tcp://other", "true", "", util.WorkerRuns, "`docker --host 'unix:///a b' rm -f ID`"},
		{`,"env":{"DOCKER_HOST":"tcp://bob:apw@far:1"}`, "tcp://other", "", silent + " at tcp://bob:apw@far:1", util.WorkerNotCertain, "`docker --host tcp://bob@far:1 rm -f ID`"}, // an older ajx recorded the password
		{`,"env":{"DOCKER_CONTEXT":"here"}`, "tcp://other", "", gone, util.WorkerHasEnded, ""},
		{`,"env":{"DOCKER_CONTEXT":"here"}`, "", "false", "", util.WorkerHasEnded, ""},
		{"", "", "", gone, util.WorkerNotCertain, "which docker made it is not on record"}, // an older ajx
		{"", "", "true", "", util.WorkerRuns, "`docker rm -f ID`"},
		{`,`, "", "", gone, util.WorkerNotCertain, "its container record cannot be read"},
	} {
		dockersSaid.Clear()
		run := filepath.Join(t.TempDir(), "runs", "a-r1")
		mark := M{"status": "running", "at": "2026-01-02T10:00:00.000Z"}
		state := M{"stages": M{"prepare": M{"status": "done"}, "execute": mark}, "execute": M{"started_at": "2026-01-02T10:00:00.000Z", "runner_stop": nil},
			"worker_cleanup": M{"status": "stopped", "confirmed": true}} // as an older ajx left it
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		if err := util.WriteJSON(filepath.Join(run, "execute.process.json"), M{"version": 1, "pid": 99999999, "token": strings.Repeat("a", 64), "socket": "/x/control.sock", "stopped": true}); err != nil {
			t.Fatal(err)
		}
		id, want := fmt.Sprintf("%064x", int64(1)<<60+int64(i)), c.host
		if at := strings.LastIndex(c.env, `":"`); at > 0 {
			want = strings.Replace(strings.TrimSuffix(c.env[at+3:], `"}`), ":apw@", "@", 1)
		}
		if err := os.WriteFile(filepath.Join(run, "runner.container.json"), []byte(`{"id":"`+id+`"`+c.env+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"DOCKER_HOST": c.host, "WANT": want, "SAID": c.said, "PROBLEM": c.problem} {
			t.Setenv(name, value)
		}
		words, found := strings.ReplaceAll(CleanupOwed(run, state), id[:12], "ID"), AbandonedAttempt(run, state)
		if found.Worker != c.worker || !strings.Contains(words, c.words) || (words == "") != (c.words == "") {
			t.Errorf("%+v: %s; %s", c, found.Worker, words)
		}
		var said []string
		ended, failed := EndLeftWorkers(filepath.Dir(filepath.Dir(run)), "", true, func(line string) { said = append(said, line) })
		if ended != 0 || (failed == 0) != (c.words == "") || len(said) != failed || strings.Contains(words+strings.Join(said, ""), "apw") {
			t.Errorf("%+v: --end-left-worker %d %d %v", c, ended, failed, said)
		}
		mark["status"], state["stages"].(M)["narrate"] = "done", M{"status": "running", "at": "2026-01-02T11:00:00.000Z"} // of its journey
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		if found := AbandonedAttempt(run, state); found.Worker != util.WorkerHasEnded || found.Call != (c.words != "") {
			t.Errorf("%+v: in the journey %s %v", c, found.Worker, found.Call)
		}
	}
}

// Each attempt whose container may still run is named, also one of an older ajx
// or of an environment profile. The same in skills/ajx/tests/test_abandoned.py.
func TestEndLeftWorkerNamesEachContainer(t *testing.T) {
	out := t.TempDir()
	began := M{"started_at": "2026-01-02T10:00:00.000Z", "pid": 99999999, "process_record": "x"}
	cut := M{"prepare": M{"status": "done"}, "execute": M{"status": "interrupted"}}
	box := M{"backend": "container", "name": "ajx-box"}
	unsure := M{"status": "unconfirmed", "confirmed": false}
	for name, state := range map[string]M{
		"a-r1": {"stages": cut, "execute": began},
		"b-r1": {"stages": cut, "execute": began, "environment": box, "worker_cleanup": unsure},
		"c-r1": {"stages": cut, "execute": began, "environment": box, "environment_cleanup": M{"status": "failed", "confirmed": false}},
		"d-r1": {"stages": cut, "execute": began, "environment": box, "environment_cleanup": M{"status": "deferred_teardown", "confirmed": false}},
		"e-r1": {"stages": cut, "execute": M{"runner_stop": nil}, "worker_cleanup": unsure},
	} {
		run := filepath.Join(out, "runs", name)
		if err := util.WriteJSON(filepath.Join(run, "state.json"), state); err != nil {
			t.Fatal(err)
		}
		if err := util.WriteJSON(filepath.Join(run, "environment.json"), M{"runner": M{"type": "docker"}}); err != nil {
			t.Fatal(err)
		}
	}
	var said []string
	_, failed := EndLeftWorkers(out, "", true, func(line string) { said = append(said, line) })
	want := []string{"a-r1: an older ajx started this worker in a docker container", "b-r1: the end of its worker is not confirmed", "c-r1: container ajx-box is not confirmed removed"}
	if failed != 3 || len(said) != 3 {
		t.Fatalf("%d %q", failed, said)
	}
	for i := range want {
		if !strings.HasPrefix(said[i], want[i]) {
			t.Errorf("%q, want %q", said[i], want[i])
		}
	}
}
