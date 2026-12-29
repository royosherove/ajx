package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// atWork takes the lock of an output folder as an ajx at work does: without
// it a stage that says "running" is one that a dead ajx left.
func atWork(t *testing.T, out string) {
	t.Helper()
	host, _ := os.Hostname()
	started, _ := util.ProcessStart(os.Getpid())
	if err := util.WriteJSON(filepath.Join(out, ".lock"), util.M{"host": host, "pid": os.Getpid(), "at": "2020-01-01T00:00:00.000Z", "started": started}); err != nil {
		t.Fatal(err)
	}
}

// liveTrialOutput is what a runner leaves while the first of two runs
// executes: every planned run folder exists, only the first has a state.
func liveTrialOutput(t *testing.T) (out, next string) {
	t.Helper()
	out = t.TempDir()
	first := filepath.Join(out, "runs", "demo-r1")
	next = filepath.Join(out, "runs", "demo-r2")
	for _, d := range []string{first, next} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := util.WriteJSON(filepath.Join(first, "state.json"), util.M{"stages": util.M{
		"prepare": util.M{"status": "done"}, "execute": util.M{"status": "running"}}}); err != nil {
		t.Fatal(err)
	}
	atWork(t, out)
	return out, next
}

func TestStatusAndResultsShowAPlannedRunThatHasNotStarted(t *testing.T) {
	offline(t)
	out, next := liveTrialOutput(t)

	code, text, errText := run(t, "status", out)
	if err := os.WriteFile(filepath.Join(next, ".gitignore"), []byte(util.IgnoreAll), 0o644); err != nil { // as after `rm -rf runs/demo-r2/*`
		t.Fatal(err)
	}
	if again, now, _ := run(t, "status", out); again != code || now != text {
		t.Fatalf("a .gitignore alone is no started run: code=%d\n%s", again, now)
	}
	if code != 0 || errText != "" {
		t.Fatalf("a live trial read as damaged: code=%d\n%s\n%s", code, text, errText)
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	last := strings.Fields(lines[len(lines)-1])
	if len(last) != 12 || last[0] != "demo-r2" || strings.Join(last[1:], "") != strings.Repeat("-", 11) {
		t.Fatalf("the run that has not started needs its own row of dashes:\n%s", text)
	}

	code, text, _ = run(t, "status", out, "--json", "--tail", "3")
	doc := decode(t, text)
	rows := util.Maps(doc["runs"])
	if code != 0 || doc["ok"] != true || len(rows) != 2 {
		t.Fatalf("status --json: code=%d %s", code, text)
	}
	if rows[0]["started"] != true || rows[1]["started"] != false || rows[1]["run_id"] != "demo-r2" ||
		util.Get(rows[1], "stages", "prepare") != nil || len(util.List(rows[1]["active_stages"])) != 0 {
		t.Fatalf("status --json must say which run has not started: %s", text)
	}

	code, text, _ = run(t, "results", out, "--json")
	doc = decode(t, text)
	rows = util.Maps(doc["runs"])
	if code != 0 || len(rows) != 2 || rows[0]["state"] != "running" || rows[1]["state"] != "not_started" ||
		rows[1]["problems"] != nil || doc["summary"] != "0 of 2 runs finished; 0 verified; 0 reports ready; 1 needs attention." {
		t.Fatalf("results --json: code=%d %s", code, text)
	}
	code, text, errText = run(t, "results", out)
	if code != 0 || !strings.Contains(text, "not_started") || strings.Count(text, "! missing") != 1 { // only the running one lacks files
		t.Fatalf("results: code=%d\n%s\n%s", code, text, errText)
	}
}

// A run folder that has files but no usable state did start: it is damaged
// evidence, never a run that is still to come.
func TestStatusStillRefusesAStartedRunWithoutUsableState(t *testing.T) {
	offline(t)
	for name, damage := range map[string]func(dir string) error{
		"state deleted, other files left": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "verify.json"), []byte(`{"outcome":"succeeded"}`), 0o644)
		},
		"state deleted, only a folder left": func(dir string) error { return os.Mkdir(filepath.Join(dir, "workspace"), 0o755) },
		"empty state file":                  func(dir string) error { return os.WriteFile(filepath.Join(dir, "state.json"), nil, 0o644) },
		"half-written state file": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"stages": {"prepare": {"sta`), 0o644)
		},
		"state without stages": func(dir string) error { return os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{}`), 0o644) },
		"only the temporary file of a first save": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "state.json.tmp"), []byte(`{"stages": {}}`), 0o644)
		},
		"state that is a folder": func(dir string) error { return os.Mkdir(filepath.Join(dir, "state.json"), 0o755) },
		"state that is a list":   func(dir string) error { return os.WriteFile(filepath.Join(dir, "state.json"), []byte(`[]`), 0o644) },
		"stages that are a list": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"stages": []}`), 0o644)
		},
	} {
		out, next := liveTrialOutput(t)
		if err := damage(next); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"status", out}, {"status", out, "--json"}, {"results", out}, {"results", out, "--json"}} {
			code, text, errText := run(t, args...)
			all := text + errText
			if code != 2 || !strings.Contains(all, "missing or invalid run state") ||
				!strings.Contains(all, filepath.Join("demo-r2", "state.json")) || strings.Contains(all, "recover it") {
				t.Errorf("%s, %v: code=%d\n%s\n%s", name, args[:1], code, text, errText)
			}
		}
	}
}

// A state that records an attempt but no stage is not a planned run: it stays
// "unfinished" and needs attention, as before.
func TestResultsDoesNotCallAnAttemptWithLostStagesNotStarted(t *testing.T) {
	offline(t)
	out, next := liveTrialOutput(t)
	if err := os.WriteFile(filepath.Join(next, "state.json"),
		[]byte(`{"stages": {}, "paths": {"workspace": "/x"}, "execute": {"pid": 1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		code, text, _ := run(t, "results", out, "--json")
		rows := util.Maps(decode(t, text)["runs"])
		if code != 0 || len(rows) != 2 || rows[1]["state"] != "unfinished" || rows[1]["problems"] == nil {
			t.Fatalf("results: code=%d %s", code, text)
		}
	}
	check()
	// the same for states that `ajx run` refuses to replay
	for _, state := range []string{`{"stages": {"prepare": {}}}`, `{"stages": {}, "worker_cleanup": {"confirmed": false}}`} {
		if err := os.WriteFile(filepath.Join(next, "state.json"), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
		check()
	}
	// and for a wiped state beside saved evidence
	if err := os.WriteFile(filepath.Join(next, "state.json"), []byte(`{"stages": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(next, "verify.json"), []byte(`{"outcome": "succeeded"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	check()
	_, text, _ := run(t, "status", out, "--json")
	if util.Maps(decode(t, text)["runs"])[1]["started"] != true {
		t.Fatalf("status --json: %s", text)
	}
}
