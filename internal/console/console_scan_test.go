package console

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cannedPS makes the process table read the given texts, one per look (the
// last one stays), so a test can say what `ps` shows without any process.
func cannedPS(t *testing.T, looks ...string) {
	t.Helper()
	saved, n := listPS, 0
	listPS = func() (string, error) {
		text := looks[min(n, len(looks)-1)]
		n++
		return text, nil
	}
	t.Cleanup(func() { listPS = saved })
}

// onlyPids hides every process but the given ones from the scan, so a test
// with real processes can never list or signal a console it did not start.
func onlyPids(t *testing.T, pids ...int) {
	t.Helper()
	saved := listPS
	listPS = func() (string, error) {
		text, err := saved()
		var kept []string
		for _, line := range strings.Split(text, "\n") {
			for _, pid := range pids {
				if parts := strings.Fields(line); len(parts) > 0 && parts[0] == strconv.Itoa(pid) {
					kept = append(kept, line)
				}
			}
		}
		return strings.Join(kept, "\n"), err
	}
	t.Cleanup(func() { listPS = saved })
}

// recordSignals stands in for the signal: it notes each pid and answers with
// the error given for it, so no test signals a process it does not own.
func recordSignals(t *testing.T, answers map[int]error) *[]int {
	t.Helper()
	saved, sent := terminate, []int{}
	terminate = func(pid int) error {
		sent = append(sent, pid)
		return answers[pid]
	}
	t.Cleanup(func() { terminate = saved })
	return &sent
}

func shortStopWait(t *testing.T) {
	t.Helper()
	saved := stopWait
	stopWait = 300 * time.Millisecond
	t.Cleanup(func() { stopWait = saved })
}

func mustList(t *testing.T) []M {
	t.Helper()
	consoles, err := ListConsoles()
	if err != nil {
		t.Fatal(err)
	}
	return consoles
}

func mustStopAll(t *testing.T, before func([]M)) []StopOutcome {
	t.Helper()
	results, err := StopAll(before)
	if err != nil {
		t.Fatal(err)
	}
	return results
}

// noProc is a system without /proc, as macOS: only `ps` tells.
func noProc(t *testing.T) {
	saved := procRoot
	procRoot = filepath.Join(t.TempDir(), "none")
	t.Cleanup(func() { procRoot = saved })
}

func pidsOf(consoles []M) []int {
	pids := []int{}
	for _, c := range consoles {
		pids = append(pids, c["pid"].(int))
	}
	return pids
}

// deadPids are numbers no process has: children of this test that have ended and were reaped.
func deadPids(t *testing.T, n int) []int {
	t.Helper()
	var pids []int
	for len(pids) < n {
		cmd := exec.Command("/bin/sh", "-c", "exit 0")
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		pids = append(pids, cmd.Process.Pid)
	}
	return pids
}

func TestListTakesOnlyThisUsersRealConsoles(t *testing.T) {
	me, other := os.Geteuid(), os.Geteuid()+1
	long := "/w/" + strings.Repeat("a-very-long-folder-name/", 40) + "trial.toml"
	rows := []string{
		fmt.Sprintf("  101 %5d S    00:10 /usr/local/bin/ajx console serve /w/go/trial.toml --port 0", me),
		fmt.Sprintf("  102 %5d S 1-02:03:04 /usr/bin/python3 /home/u/.claude/skills/ajx/bin/ajx console serve /w/py/trial.toml --port 0", me),
		fmt.Sprintf("  103 %5d S    00:11 /opt/Python.app/Contents/MacOS/Python -I /skills/ajx/bin/ajx console serve /w/mac/trial.toml --port 7001", me),
		fmt.Sprintf("  104 %5d S    00:12 ajx console serve %s --port 0", me, long),
		// Started with `console open --foreground`:
		fmt.Sprintf("  105 %5d S+   00:12 /usr/local/bin/ajx console serve /w/fg/trial.toml --port 0 --foreground", me),
		fmt.Sprintf("  106 %5d S+   00:12 /usr/bin/python3 /s/bin/ajx console serve /w/fg open/trial.toml --port 7002 --foreground --open", me),
		// The Python launcher of a release package:
		fmt.Sprintf("  107 %5d S    00:11 /usr/bin/python3 -B /s/bin/ajx-python console serve /w/packaged/trial.toml --port 0", me),
		// Not consoles of this user:
		fmt.Sprintf("  223 %5d S    00:21 vim /s/bin/ajx-python console serve /w/edited/trial.toml", me),
		fmt.Sprintf("  201 %5d S    00:13 /usr/local/bin/ajx console serve /w/theirs/trial.toml --port 0", other),
		fmt.Sprintf("  202 %5d S    00:14 bash -c ajx console serve /w/wrapped/trial.toml --port 0; echo done", me),
		fmt.Sprintf("  203 %5d S    00:15 /bin/sh -c cd /w && /usr/local/bin/ajx console serve /w/wrapped/trial.toml --port 0", me),
		fmt.Sprintf("  204 %5d S    00:16 vim /notes/ajx console serve ideas.md", me),
		fmt.Sprintf("  205 %5d S    00:17 grep -r ajx console serve /w", me),
		fmt.Sprintf("  206 %5d S    00:18 timeout 60 ajx console serve /w/timed/trial.toml --port 0", me),
		fmt.Sprintf("  207 %5d S    00:19 python3 -c pass /x/ajx console serve /w/c/trial.toml", me),
		fmt.Sprintf("  208 %5d Z    00:00 [ajx] <defunct>", me),
		fmt.Sprintf("  209 %5d Z    00:00 (ajx)", me),
		fmt.Sprintf("  214 %5d Z+   00:00 /usr/local/bin/ajx console serve /w/zombie/trial.toml --port 0", me),
		fmt.Sprintf("  210 %5d S    00:20 ajx console serve", me),
		fmt.Sprintf("  211 %5d S    00:21 ajx console open /w/go --foreground", me),
		fmt.Sprintf("  219 %5d S    00:21 sh -c : ajx console open /w/go --foreground", me),
		fmt.Sprintf("  220 %5d S    00:21 sh -c : ajx console serve /w/go/trial.toml --port 0 --foreground", me),
		fmt.Sprintf("  221 %5d S    00:21 timeout 60 ajx console serve /w/go/trial.toml --port 0 --foreground", me),
		fmt.Sprintf("  222 %5d S    00:21 /usr/local/bin/ajx console serve /w/theirs/trial.toml --port 0 --foreground", other),
		fmt.Sprintf("  212 %5d S    00:22 /usr/bin/python3 /tools/other console serve /w/x/trial.toml", me),
		fmt.Sprintf("    1 %5d S    00:23 ajx console serve /w/init/trial.toml", me),
		fmt.Sprintf("  215 %5d S    00:25 python3 -m ajx console serve /w/module/trial.toml", me),
		fmt.Sprintf("  217 %5d S    00:28 python3 -c /x/ajx console serve /w/code/trial.toml", me),
		fmt.Sprintf("  218 %5d S    00:29 python3 -m /x/ajx console serve /w/code/trial.toml", me),
		fmt.Sprintf("  216 %5d S    00:26 /usr/local/bin/ajx-lint console serve /w/lint/trial.toml", me),
		fmt.Sprintf("  4294967297 %5d S 00:27 /usr/local/bin/ajx console serve /w/big/trial.toml", me),
		"garbage", "", "  x y S z ajx console serve /w/bad/trial.toml",
		"  213 notanumber S 00:24 ajx console serve /w/bad/trial.toml",
	}
	cannedPS(t, strings.Join(rows, "\n")+"\n")
	got := mustList(t)
	if pids := pidsOf(got); !reflect.DeepEqual(pids, []int{101, 102, 103, 104, 105, 106, 107}) {
		t.Fatalf("listed %v", pids)
	}
	if got[4]["trial"] != "/w/fg/trial.toml" || got[5]["trial"] != "/w/fg open/trial.toml" {
		t.Fatalf("foreground rows %v", got[4:])
	}
	if got[0]["trial"] != "/w/go/trial.toml" || got[0]["elapsed"] != "00:10" || got[1]["elapsed"] != "1-02:03:04" ||
		got[2]["trial"] != "/w/mac/trial.toml" || got[3]["trial"] != long {
		t.Fatalf("rows %v", got)
	}
}

func TestListShowsAConsoleWithALongPathWhenTheTerminalIsNarrow(t *testing.T) {
	t.Setenv("COLUMNS", "40")
	t.Setenv("AJX_DEMO_PACE", "0")
	dest := resolvePath(t.TempDir())
	for i := 0; i < 8; i++ {
		dest = filepath.Join(dest, strings.Repeat("long-folder-", 4)+strconv.Itoa(i))
	}
	trial, err := CopyDemo(dest, false)
	if err != nil {
		t.Fatal(err)
	}
	info, err := OpenConsole(trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { StopConsole(trial) })
	pid := info["pid"].(int)
	onlyPids(t, pid)
	got := mustList(t)
	if len(got) != 1 || got[0]["pid"] != pid || got[0]["trial"] != trial || got[0]["url"] != info["url"] {
		t.Fatalf("a %d-character trial path was not listed in full: %v", len(trial), got)
	}
}

func TestStopAllSignalsOnlyWhatIsStillAConsole(t *testing.T) {
	shortStopWait(t)
	me := os.Geteuid()
	pids := deadPids(t, 6)
	row := func(pid, uid int, command string) string {
		return fmt.Sprintf("%7d %5d Ss 00:10 %s\n", pid, uid, command)
	}
	serve := func(name string) string {
		return "/usr/local/bin/ajx console serve /w/" + name + "/trial.toml --port 0"
	}
	first := row(pids[0], me, serve("refused")) + row(pids[1], me, serve("ends")) + row(pids[2], me, serve("reused")) +
		row(pids[3], me, serve("gone-at-signal")) + row(pids[4], me, serve("fine")) +
		row(pids[5], me+1, serve("theirs")) + row(4000001, me, "bash -c ajx console serve /w/wrapped/trial.toml; true")
	// From the second look on: one console has ended and one pid belongs to another program.
	later := row(pids[0], me, serve("refused")) + row(pids[2], me, "sleep 600") +
		row(pids[3], me, serve("gone-at-signal")) + row(pids[4], me, serve("fine")) + row(pids[5], me+1, serve("theirs"))
	cannedPS(t, first, later)
	sent := recordSignals(t, map[int]error{pids[0]: syscall.EPERM, pids[3]: syscall.ESRCH})
	var told []int
	results := mustStopAll(t, func(consoles []M) { told = pidsOf(consoles) })
	if !reflect.DeepEqual(told, pids[:5]) {
		t.Fatalf("told of %v, want %v", told, pids[:5])
	}
	if !reflect.DeepEqual(*sent, []int{pids[0], pids[3], pids[4]}) {
		t.Fatalf("signalled %v, want %v", *sent, []int{pids[0], pids[3], pids[4]})
	}
	want := []string{"failed", "ended", "ended", "ended", "stopped"}
	for i, r := range results {
		if r.Outcome != want[i] || (r.Outcome == "failed") != (r.Why != "") || r.Console["pid"] != pids[i] {
			t.Errorf("console %d: %+v, want %s", i, r, want[i])
		}
	}
	if len(results) != len(want) {
		t.Fatalf("results %+v", results)
	}
}

func TestStopAllLeavesLookAlikesAndSaysWhatKeptRunning(t *testing.T) {
	saved := stopWait
	stopWait = 4 * time.Second // a real console may take seconds to shut down
	t.Cleanup(func() { stopWait = saved })
	d, silent, stubborn := newDemo(t, "0"), newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { StopConsole(d.trial) })
	real := info["pid"].(int)
	// A shell whose command line only shows the words of the real console.
	wrapper, wrapperRuns := standIn(t, "/bin/sh", "-c", "read line; : ajx console serve "+d.trial+" --port 0")
	// A console that does not answer, and one that also ignores the signal.
	quiet, quietRuns := standIn(t, fakeAjx(t), "console", "serve", silent.trial, "--port", "0")
	writeServerFile(t, silent.trial, M{"pid": quiet, "port": deadPort(t), "token": "old", "trial": silent.trial})
	deaf := filepath.Join(resolvePath(t.TempDir()), "ajx")
	if err := os.WriteFile(deaf, []byte("#!/bin/sh\ntrap '' TERM\n: > \"$0.ready\"\nread line\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hung, hungRuns := standIn(t, deaf, "console", "serve", stubborn.trial, "--port", "0")
	writeServerFile(t, stubborn.trial, M{"pid": hung, "port": deadPort(t), "token": "old", "trial": stubborn.trial})
	until(t, 5*time.Second, func() bool {
		return servesTrial(quiet, silent.trial) && servesTrial(hung, stubborn.trial) && exists(deaf+".ready") &&
			strings.Contains(firstOf(psCommand(wrapper)), " console serve ")
	})
	onlyPids(t, real, wrapper, quiet, hung)

	listed := pidsOf(mustList(t))
	if len(listed) != 3 || !has(listed, real) || !has(listed, quiet) || !has(listed, hung) {
		t.Fatalf("listed %v, want the three consoles %d %d %d and not the wrapper %d", listed, real, quiet, hung, wrapper)
	}
	outcome := map[int]string{}
	for _, r := range mustStopAll(t, nil) {
		outcome[r.Console["pid"].(int)] = r.Outcome
	}
	if len(outcome) != 3 || outcome[real] != "stopped" || outcome[quiet] != "stopped" || outcome[hung] != "failed" {
		t.Fatalf("outcomes %v (real %d, quiet %d, hung %d)", outcome, real, quiet, hung)
	}
	if ServerInfo(d.trial) != nil || quietRuns() {
		t.Fatal("a console that was reported stopped still runs")
	}
	if !wrapperRuns() {
		t.Fatal("the look-alike wrapper was signalled")
	}
	if !hungRuns() {
		t.Fatal("the console reported as not stopped has ended")
	}
}

func TestAZombieIsNoConsole(t *testing.T) {
	d := newDemo(t, "0")
	script := filepath.Join(resolvePath(t.TempDir()), "ajx")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, "console", "serve", d.trial, "--port", "0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	until(t, 5*time.Second, func() bool {
		state, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		return strings.HasPrefix(strings.TrimSpace(string(state)), "Z")
	})
	onlyPids(t, pid)
	if got := mustList(t); len(got) != 0 {
		t.Fatalf("a zombie was listed as a console: %v", got)
	}
	if still, known := stillConsole(pid, d.trial, false); still || !known {
		t.Fatal("a zombie counts as a running console")
	}
}

func firstOf(text string, _ int) string { return text }

func has(pids []int, pid int) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}

func TestStopAllSendsNoSignalWhenTheSecondLookFails(t *testing.T) {
	shortStopWait(t)
	pid := deadPids(t, 1)[0]
	row := fmt.Sprintf("%7d %5d Ss 00:10 /usr/local/bin/ajx console serve /w/a/trial.toml --port 0\n", pid, os.Geteuid())
	saved, looks := listPS, 0
	listPS = func() (string, error) {
		looks++
		if looks > 1 {
			return "", fmt.Errorf("ps: cannot run")
		}
		return row, nil
	}
	t.Cleanup(func() { listPS = saved })
	sent := recordSignals(t, nil)
	results := mustStopAll(t, nil)
	if len(*sent) != 0 || len(results) != 1 || results[0].Outcome != "failed" ||
		results[0].Why != "the process table could not be read, so no signal was sent" {
		t.Fatalf("signalled %v, results %+v", *sent, results)
	}
}

// `console open --foreground` goes on as ForegroundArgv: a console in a
// terminal is in the list with its folder and link, and stop --all stops it.
func TestAForegroundConsoleIsListedAndStoppedAsAnyOther(t *testing.T) {
	saved := stopWait
	stopWait = 4 * time.Second // a real console may take seconds to shut down
	t.Cleanup(func() { stopWait = saved })
	d := newDemo(t, "0")
	argv := ForegroundArgv(d.trial, 0, false)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = t.TempDir() // a terminal that stands in another folder
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	pid := cmd.Process.Pid
	var info M
	until(t, 15*time.Second, func() bool { info = ServerInfo(d.trial); return info != nil })
	if info["pid"] != pid || info["foreground"] != true {
		t.Fatalf("server.json has pid %v, foreground %v; want pid %d in the foreground", info["pid"], info["foreground"], pid)
	}
	onlyPids(t, pid)
	got := mustList(t)
	if len(got) != 1 || got[0]["pid"] != pid || got[0]["trial"] != d.trial || got[0]["url"] != info["url"] ||
		got[0]["started_at"] != info["started_at"] || got[0]["short"] != Short(filepath.Dir(d.trial)) {
		t.Fatalf("listed %v, want the foreground console %d of %s", got, pid, d.trial)
	}
	results := mustStopAll(t, nil)
	if len(results) != 1 || results[0].Outcome != "stopped" || results[0].Console["pid"] != pid {
		t.Fatalf("stop --all: %+v", results)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the foreground console still runs")
	}
	if !cmd.ProcessState.Success() {
		t.Fatalf("it ended with %v", cmd.ProcessState)
	}
}

// A console is there for others as soon as server.json is: a stop that comes at once ends it in order. A stop sends
// its signal twice, and the second one can come when the console has cleaned up and only exits.
func TestAStopAtTheFirstAndAtTheLastMomentEndsAConsoleInOrder(t *testing.T) {
	d := newDemo(t, "0")
	argv := ForegroundArgv(d.trial, 0, false)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "AJX_FAKE_LINGER=1s")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	ended := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	for end := time.Now().Add(15 * time.Second); !exists(serverPath(d.trial)) && !ended() && time.Now().Before(end); {
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	until(t, 15*time.Second, func() bool {
		k := d.kinds()
		return ended() || !exists(serverPath(d.trial)) && len(k) > 0 && k[len(k)-1] == "console_stopped"
	})
	time.Sleep(100 * time.Millisecond) // Serve has returned
	_ = cmd.Process.Signal(syscall.SIGTERM)
	<-done
	if !cmd.ProcessState.Success() {
		t.Fatalf("it ended with %v; server.json left: %v; journal %v", cmd.ProcessState, exists(serverPath(d.trial)), d.kinds())
	}
}
