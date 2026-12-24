package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// A record names a process by its number. After a restart, or some days, that is
// another program: it is never signalled, and the record blocks nobody for good.
// test_left_worker.py has the same cases.
func TestALeftRecordWithTheNumberOfAStranger(t *testing.T) {
	was := util.LeftDir
	util.LeftDir = t.TempDir()
	t.Cleanup(func() { util.LeftDir = was })
	stranger := exec.Command("sleep", "300")
	stranger.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // as an owner: the leader of its group
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = stranger.Wait(); close(gone) }()
	defer func() { _ = stranger.Process.Kill(); <-gone }()
	host, _ := os.Hostname()
	started, _ := util.ProcessStart(stranger.Process.Pid)
	out := filepath.Join(t.TempDir(), "out")
	name := spec.OutputName("/t/trial.toml", out)
	record := M{"version": 1, "pid": stranger.Process.Pid, "host": host, "started": "another start", "token": strings.Repeat("a", 64),
		"socket": "/nowhere/.ajx-worker-1/control.sock", "stopped": false, "output": out, "trial": "/t/trial.toml", "run": "c-r1", "stage": "execute", "at": "2026-01-01T00:00:00Z"}
	path := ""
	keep := func(more M) {
		t.Helper()
		for key, value := range more {
			record[key] = value
		}
		data, _ := json.Marshal(record)
		path = filepath.Join(util.LeftDir, fmt.Sprintf(".ajx-left-%d", os.Geteuid()), util.LeftName(name, util.S(record["token"])))
		_ = os.Mkdir(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep(nil)
	if left := LeftWorkers(out, name); len(left) != 0 || exists(path) {
		t.Errorf("another start with that number: %v, record there %v", left, exists(path))
	}
	for what, more := range map[string]M{
		"the owner gives no answer": {"started": started},
		"another host":              {"host": "elsewhere", "started": "x"},
	} {
		keep(more)
		text := LeftText(LeftWorkers(out, name), "", true)
		if !strings.Contains(text, " MAY STILL RUN, ") || !strings.Contains(text, "delete "+filepath.Join(filepath.Dir(path), "*-"+path[strings.LastIndex(path, "-")+1:])+" and go on.") ||
			!strings.Contains(text, "ajx run '/t/trial.toml' --end-left-worker") {
			t.Errorf("%s: %s", what, text)
		}
		if other := LeftText(LeftWorkers(out, name), "", false); !strings.Contains(other, "--end-left-worker --output '"+out+"'") {
			t.Errorf("%s: the folder of a CI run is not named: %s", what, other)
		}
		if what == "another host" { // the other one waits for its owner's answer
			var said []string
			if ended, failed := EndLeftWorkers(out, name, true, func(line string) { said = append(said, line) }); ended != 0 || failed != 1 {
				t.Errorf("%s: ended %d, failed %d: %v", what, ended, failed, said)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if left := LeftWorkers(out, name); len(left) != 0 {
			t.Errorf("%s: after the way out: %v", what, left)
		}
		record["host"] = host
	}
	if !util.PidAlive(stranger.Process.Pid) {
		t.Error("the stranger was ended")
	}
	for what, text := range map[string]string{"empty": "", "cut": `{"version": 1, "pi`, "no record": "[1]", "pid 1": `{"version":1,"pid":1}`} {
		keep(nil)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if left := LeftWorkers(out, name); len(left) != 0 {
			t.Errorf("%s: %v", what, left)
		}
	}
}

// ReportCalls says how many model calls a plain start makes at most.
// test_left_worker.py has the same table.
func TestReportCalls(t *testing.T) {
	for _, c := range []struct {
		stages, more, asks string
		toStart, journey   bool
		can, cannot        int // whether the agent can take up its session again
	}{
		{stages: "", toStart: true, can: 3, cannot: 2},
		{stages: "execute=error", can: 0, cannot: 0},
		{stages: "execute=running", can: 3, cannot: 2},
		{stages: "execute=interrupted", can: 2, cannot: 2},
		{stages: "execute=done", more: `"execute":{"session_id":"s"}`, can: 3, cannot: 2},
		{stages: "execute=done narrate=interrupted", more: `"execute":{"session_id":"s"}`, can: 3, cannot: 2},
		{stages: "execute=done normalize=error narrate=done extract=done", more: `"execute":{"session_id":"s"},"journey_provenance":"unavailable"`, asks: "skipped: x", can: 3, cannot: 2},
		{stages: "execute=done narrate=done", more: `"journey_provenance":"EDITORIAL"`, journey: true, can: 1, cannot: 1},
		{stages: "execute=done narrate=done extract=error", more: `"journey_provenance":"EDITORIAL"`, journey: true, can: 1, cannot: 1},
		{stages: "execute=done narrate=done extract=done", more: `"journey_provenance":"EDITORIAL"`, journey: true, asks: "failed: x", can: 1, cannot: 1},
		{stages: "execute=done narrate=done extract=done", more: `"journey_provenance":"EDITORIAL"`, journey: true, asks: "ok", can: 0, cannot: 0},
		{stages: "execute=done narrate=error extract=done", more: `"journey_provenance":"self-narrated: x"`, journey: true, asks: "ok", can: 2, cannot: 0},
		{stages: "execute=done narrate=error extract=done", more: `"journey_provenance":"self-narrated: x","archived":{"workspace":"w"}`, journey: true, asks: "ok"},
	} {
		dir := t.TempDir()
		if c.journey {
			_ = os.WriteFile(filepath.Join(dir, "journey.md"), []byte("x"), 0o644)
		}
		if c.asks != "" {
			_ = os.WriteFile(filepath.Join(dir, "asks.json"), []byte(`{"extraction_status": "`+c.asks+`"}`), 0o644)
		}
		state := M{}
		_ = json.Unmarshal([]byte("{"+c.more+"}"), &state)
		stages := M{}
		for _, one := range strings.Fields(c.stages) {
			name, status, _ := strings.Cut(one, "=")
			stages[name] = M{"status": status}
		}
		state["stages"] = stages
		for harness, want := range map[string]int{"claude-code": c.can, "copilot-cli": c.cannot} {
			h, err := spec.HarnessFor(M{}, harness)
			if err != nil {
				t.Fatal(err)
			}
			if got := ReportCalls(h, state, dir, c.toStart); got != want {
				t.Errorf("%s, %q %s asks %q: %d calls, want %d", harness, c.stages, c.more, c.asks, got, want)
			}
		}
	}
}
