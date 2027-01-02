package runner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
	folder := t.TempDir()
	out, trial := filepath.Join(folder, "out"), filepath.Join(folder, "trial.toml")
	name := spec.OutputName(trial, out)
	dev, ino := util.FileID(folder)
	time.Sleep(50 * time.Millisecond) // a disk counts time in steps
	record := M{"version": 1, "pid": stranger.Process.Pid, "host": host, "started": "another start", "token": strings.Repeat("a", 64),
		"socket": "/nowhere/.ajx-worker-1/control.sock", "stopped": false, "output": out, "trial": trial, "trial_folder": M{"dev": dev, "ino": ino}, "run": "c-r1", "stage": "execute", "at": "2026-01-01T00:00:00Z"}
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
			!strings.Contains(text, "ajx run '"+trial+"' --end-left-worker") {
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
	control, err := os.MkdirTemp("/tmp", ".ajx-worker-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(control)
	server, err := net.Listen("unix", filepath.Join(control, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	go func() { // an owner that ends after it answered: it gives no answer while it ends, and that is no doubt
		defer close(over)
		for until := time.Now().Add(800 * time.Millisecond); time.Now().Before(until); {
			client, err := server.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(client).ReadString('\n')
			_, _ = fmt.Fprintf(client, `{"pid": %d, "ended": true}`+"\n", stranger.Process.Pid)
			client.Close()
		}
		server.Close()
		time.Sleep(400 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(control, "ended.json"), []byte(`{"token": "`+strings.Repeat("a", 64)+`"}`), 0o600)
	}()
	keep(M{"started": started, "socket": filepath.Join(control, "control.sock")})
	if left := LeftWorkers(out, name); len(left) != 0 || exists(path) {
		t.Errorf("an owner that ended just now: %v, record there %v", left, exists(path))
	}
	server.Close() // also when nobody asked it often enough
	<-over
	record["socket"] = "/nowhere/.ajx-worker-1/control.sock"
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

// The record of a comparison in the output folder is told of only when the ajx that
// started it is gone, and when it is of this folder and this machine.
// test_left_worker.py has the same cases.
func TestAComparisonOnRecord(t *testing.T) {
	was := util.LeftDir
	util.LeftDir = t.TempDir()
	t.Cleanup(func() { util.LeftDir = was })
	owner := exec.Command("sleep", "300") // it gives no answer
	owner.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Process.Kill(); _ = owner.Wait() }()
	host, _ := os.Hostname()
	started, _ := util.ProcessStart(owner.Process.Pid)
	own, _ := util.ProcessStart(os.Getpid())
	gone, runs := M{"pid": os.Getpid(), "started": "another start", "at": "2026-01-01T00:00:00Z"}, M{"pid": os.Getpid(), "started": own, "at": util.Now()}
	for what, c := range map[string]struct {
		more M
		told bool
	}{
		"its ajx is gone":      {M{"by": gone}, true},
		"its ajx is at work":   {M{"by": runs}, false},
		"of another machine":   {M{"by": gone, "host": "elsewhere"}, false},
		"a copy":               {M{"by": gone, "record": "FIRST"}, false},
		"of an older ajx":      {M{}, true},
		"an older ajx at work": {M{"lock": true}, false},
		"in another container": {M{"by": gone, "lock": true}, false}, // its number says nothing here
		"it has ended":         {M{"by": gone, "stopped": true}, false},
		"beside another run":   {M{"by": gone, "beside": true}, true},
	} {
		out := filepath.Join(t.TempDir(), "out")
		record := M{"version": 1, "pid": owner.Process.Pid, "host": host, "started": started, "token": strings.Repeat("b", 64),
			"socket": "/nowhere/.ajx-worker-1/control.sock", "stopped": false}
		for key, value := range c.more {
			record[key] = value
		}
		path := filepath.Join(out, "synthesis", "synthesize.process.json")
		first := filepath.Join(filepath.Dir(out), "first", "synthesize.process.json")
		if record["record"] == "FIRST" {
			record["record"] = first
		}
		data, _ := json.Marshal(record)
		for _, file := range []string{path, first} {
			_ = os.MkdirAll(filepath.Dir(file), 0o755)
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if record["lock"] == true {
			lock, err := os.Create(filepath.Join(out, ".report.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
		}
		if record["beside"] == true { // the parent stands for another ajx
			text, _ := json.Marshal(M{"pid": os.Getppid(), "host": host, "at": util.Now()})
			_ = os.WriteFile(filepath.Join(out, ".lock"), text, 0o644)
		}
		problem, call := LeftTexts(out, "", "/t/trial.toml", true)
		if problem != "" || c.told != strings.HasPrefix(call, comparisonCall+", started ") {
			t.Errorf("%s: %q %q", what, problem, call)
		}
		if c.told && !strings.Contains(call, "delete "+path+" and go on.") {
			t.Errorf("%s: %q", what, call)
		}
	}
	if !util.PidAlive(owner.Process.Pid) {
		t.Error("a process that did not prove itself was ended")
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

// A path is no proof of whose worker it is. The same table in skills/ajx/tests/test_left_worker.py.
func TestOnlyTheFolderThatStartedAWorkerEndsIt(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "left.json")
	mine, other := filepath.Join(root, "mine"), filepath.Join(root, "other")
	for _, dir := range []string{mine, other} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(50 * time.Millisecond) // a disk counts time in steps
	if err := os.WriteFile(record, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := filepath.Join(root, "later")
	for util.Born(later).IsZero() || !util.Born(later).After(modTime(t, record)) { // one that was made after the start
		_ = os.Remove(later)
		if err := os.Mkdir(later, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	number := func(dir string) M { dev, ino := util.FileID(dir); return M{"dev": dev, "ino": ino} }
	disk := number(mine)
	disk["dev"] = "another"
	defer func() { bornAt = util.Born }()
	for what, c := range map[string]struct {
		folder      any
		at, trial   string
		silent      bool // the disk does not tell when a folder was made
		own, proven bool
	}{
		"the folder itself":                        {number(mine), mine, mine, false, true, true},
		"renamed since":                            {number(mine), filepath.Join(root, "gone"), mine, false, true, true},
		"renamed since, no trial named":            {number(mine), other, "", false, false, true},
		"no trial named, it stands":                {number(mine), mine, "", false, true, true},
		"another folder at its path":               {number(other), mine, mine, false, false, true},
		"a later one with the number of a deleted": {number(later), later, later, false, false, true},
		"another disk":                             {disk, mine, mine, false, false, true},
		"a disk that does not tell":                {number(mine), mine, mine, true, false, false},
		"an older ajx":                             {nil, mine, mine, false, false, false},
		"a damaged note":                           {[]any{1}, mine, mine, false, false, false},
	} {
		bornAt = util.Born
		if c.silent {
			bornAt = func(string) time.Time { return time.Time{} }
		}
		trial := c.trial
		if trial != "" {
			trial = filepath.Join(trial, "trial.toml")
		}
		own, proven := LeftWorker{LeftRecord: util.LeftRecord{Trial: filepath.Join(c.at, "trial.toml"), TrialFolder: c.folder}, Path: record}.startedBy(trial)
		if own != c.own || proven != c.proven {
			t.Errorf("%s: own %v, proven %v", what, own, proven)
		}
	}
}

func modTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}
