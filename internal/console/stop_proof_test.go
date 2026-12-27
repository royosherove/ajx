package console

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// standIn starts a process this test owns and reports whether it is still
// running. argv[0] is run as given, so a script named `ajx` can stand in for
// a console that does not answer.
func standIn(t *testing.T, argv ...string) (int, func() bool) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	hold, err := cmd.StdinPipe() // the stand-in script blocks reading this
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		hold.Close()
		_ = cmd.Process.Kill()
		<-done
	})
	return cmd.Process.Pid, func() bool {
		select {
		case <-done:
			return false
		case <-time.After(300 * time.Millisecond):
			return true
		}
	}
}

// deadPort is a loopback port nothing listens on.
func deadPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeServerFile(t *testing.T, trial string, info M) string {
	t.Helper()
	path := serverPath(trial)
	if err := writePrivate(path, info); err != nil {
		t.Fatal(err)
	}
	return path
}

// mustBeRefused stops trial and expects no signal: a refusal that names pid.
// kept says whether server.json must still be there (pid is some console
// server) or be removed (pid is no console server at all).
func mustBeRefused(t *testing.T, trial string, pid int, kept bool) {
	t.Helper()
	ok, err := StopConsole(trial)
	if ok || err == nil {
		t.Fatalf("stop said %v, %v; want a refusal", ok, err)
	}
	for _, want := range []string{"process " + itoa(pid), "this trial's console", "No signal was sent"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not say %q", err.Error(), want)
		}
	}
	if exists(serverPath(trial)) != kept {
		t.Fatalf("server.json kept: %v, want %v (%s)", !kept, kept, err.Error())
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestStopNeverSignalsAnUnrelatedProcessNamedByAStaleFile(t *testing.T) {
	d := newDemo(t, "0")
	pid, running := standIn(t, "sleep", "60")
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	mustBeRefused(t, d.trial, pid, false)
	if !running() {
		t.Fatal("the unrelated process was signalled")
	}
	if ok, err := StopConsole(d.trial); ok || err != nil {
		t.Fatalf("second stop %v %v", ok, err)
	}
}

func TestStopNeverSignalsWhenTheFileNamesNoUsableProcess(t *testing.T) {
	saved := terminate
	defer func() { terminate = saved }()
	var sent []int
	terminate = func(pid int) error { sent = append(sent, pid); return nil }
	d := newDemo(t, "0")
	path := serverPath(d.trial)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{
		"missing":      "",
		"empty":        "",
		"garbled":      `{"pid": 12`,
		"not text":     "\xff\xfe",
		"a list":       `[1, 2]`,
		"no pid":       `{"port": 1}`,
		"pid zero":     `{"pid": 0, "port": 1, "token": "x"}`,
		"pid one":      `{"pid": 1, "port": 1, "token": "x"}`,
		"pid negative": `{"pid": -1, "port": 1, "token": "x"}`,
		"pid group":    `{"pid": -` + itoa(os.Getpid()) + `, "port": 1, "token": "x"}`,
		"pid huge":     `{"pid": ` + strconv.FormatInt(1<<32+int64(os.Getpid()), 10) + `, "port": 1, "token": "x"}`,
		"pid true":     `{"pid": true, "port": 1, "token": "x"}`,
		"pid marks":    `{"pid": "` + strings.Join(strings.Split(itoa(os.Getpid()), ""), "_") + `", "port": 1, "token": "x"}`,
		"pid text":     `{"pid": "soon", "port": 1, "token": "x"}`,
		"pid gone":     `{"pid": ` + itoa(gone.Process.Pid) + `, "port": 1, "token": "x"}`,
	}
	for name, text := range texts {
		os.Remove(path)
		if name != "missing" {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := StopConsole(d.trial); ok || err != nil {
			t.Fatalf("%s: stop said %v, %v", name, ok, err)
		}
		if exists(path) {
			t.Fatalf("%s: server.json is still there", name)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("signalled %v", sent)
	}
}

func TestStopFindsTheConsoleThroughASymlinkedFolder(t *testing.T) {
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	link := filepath.Join(d.tmp, "link")
	if err := os.Symlink(filepath.Dir(d.trial), link); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(link); !ok || err != nil {
		t.Fatalf("stop through the link %v %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console still runs")
	}
}

// stopOwn ends a console this test started and is still running, and waits
// for it, so the test's temporary folder can be removed after it.
func stopOwn(pid int) {
	spawnedMu.Lock()
	done, ok := spawned[pid]
	delete(spawned, pid)
	spawnedMu.Unlock()
	if !ok {
		return
	}
	select {
	case <-done:
		return // it ended by itself; its process id may belong to another process now
	default:
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

// fakeAjx is a script named `ajx` that waits on its input, so its command line
// reads like a console server's while nothing answers on any port.
func fakeAjx(t *testing.T) string {
	t.Helper()
	path := filepath.Join(resolvePath(t.TempDir()), "ajx")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nread line\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStopStillStopsAConsoleThatDoesNotAnswer(t *testing.T) {
	d := newDemo(t, "0")
	pid, running := standIn(t, fakeAjx(t), "console", "serve", d.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, d.trial) })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop %v %v", ok, err)
	}
	if running() {
		t.Fatal("the silent console still runs")
	}
}

func TestStopLeavesASilentConsoleOfAnotherTrialAlone(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	pid, running := standIn(t, fakeAjx(t), "console", "serve", other.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, other.trial) })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial})
	mustBeRefused(t, d.trial, pid, true)
	if !running() {
		t.Fatal("another trial's console was signalled")
	}
}

func TestStopLeavesAnotherFoldersAnsweringConsoleAlone(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(other.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	copied, err := os.ReadFile(serverPath(other.trial)) // as after `cp -r` of a folder with a live console
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath(d.trial), copied, 0o600); err != nil {
		t.Fatal(err)
	}
	mustBeRefused(t, d.trial, pid, true)
	if ServerInfo(other.trial) == nil {
		t.Fatal("the other folder's console was stopped")
	}
	if ok, err := StopConsole(other.trial); !ok || err != nil {
		t.Fatalf("stop of the real one %v %v", ok, err)
	}
}

func TestStopStopsTheConsoleOfAFolderMovedAfterItStarted(t *testing.T) {
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	moved := filepath.Join(d.tmp, "moved")
	if err := os.Rename(filepath.Dir(d.trial), moved); err != nil {
		t.Fatal(err)
	}
	// A newer folder at the old path with a file for some other process claims nothing.
	old := filepath.Join(filepath.Dir(d.trial), StateDirName)
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "server.json"), []byte(fmt.Sprintf(`{"pid": %d}`, os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(moved); !ok || err != nil {
		t.Fatalf("stop after the move %v %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console still runs")
	}
}

func TestStopNeverTrustsAnAnswerAboutAProcessThatIsNoConsole(t *testing.T) {
	d := newDemo(t, "0")
	pid, running := standIn(t, "sleep", "60")
	liar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok": true, "pid": %d, "trial": "/no/such/trial.toml"}`, pid)
	}))
	defer liar.Close()
	port := liar.Listener.Addr().(*net.TCPAddr).Port
	writeServerFile(t, d.trial, M{"pid": pid, "port": port, "token": "old", "trial": d.trial})
	mustBeRefused(t, d.trial, pid, false)
	if !running() {
		t.Fatal("the unrelated process was signalled")
	}
}

func TestStopChecksTheProcessIdInTheAnswer(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	own := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(own) })
	pid, running := standIn(t, fakeAjx(t), "console", "serve", other.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, other.trial) })
	swapped := util.Copy(info)
	delete(swapped, "started")
	swapped["pid"] = pid // this folder's live console answers, but as another process
	writeServerFile(t, d.trial, swapped)
	mustBeRefused(t, d.trial, pid, true)
	if !running() || !util.PidAlive(own) {
		t.Fatal("a process was signalled")
	}
}

func TestStopStopsTheConsoleOfAnotherTrialFileInTheSameFolder(t *testing.T) {
	d := newDemo(t, "0")
	second := filepath.Join(filepath.Dir(d.trial), "other.toml")
	data, _ := os.ReadFile(d.trial)
	if err := os.WriteFile(second, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := OpenConsole(second, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	if ok, err := StopConsole(filepath.Dir(d.trial)); !ok || err != nil {
		t.Fatalf("stop by folder %v %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console still runs")
	}
}

func TestStopReadsATrialPathThatHoldsThePortWord(t *testing.T) {
	root := resolvePath(t.TempDir())
	trial, err := CopyDemo(filepath.Join(root, "my --portfolio"), false)
	if err != nil {
		t.Fatal(err)
	}
	pid, running := standIn(t, fakeAjx(t), "console", "serve", trial, "--port", "0")
	until(t, 5*time.Second, func() bool { return servesTrial(pid, trial) })
	writeServerFile(t, trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": trial})
	if ok, err := StopConsole(trial); !ok || err != nil {
		t.Fatalf("stop %v %v", ok, err)
	}
	if running() {
		t.Fatal("the silent console still runs")
	}
}

func TestStopLeavesACopiedFoldersOriginalAloneWhenItsTrialFileIsGone(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(other.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	copied, _ := os.ReadFile(serverPath(other.trial))
	if err := os.WriteFile(serverPath(d.trial), copied, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other.trial, other.trial+".bak"); err != nil {
		t.Fatal(err)
	}
	mustBeRefused(t, d.trial, pid, true)
	if !util.PidAlive(pid) {
		t.Fatal("the other folder's console was stopped")
	}
}

func TestStopNeverTrustsAnAnswerAboutAnotherFoldersConsole(t *testing.T) {
	d, other := newDemo(t, "0"), newDemo(t, "0")
	info, err := OpenConsole(other.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	liar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok": true, "pid": %d, "trial": "/no/such/trial.toml"}`, pid)
	}))
	defer liar.Close()
	writeServerFile(t, d.trial, M{"pid": pid, "port": liar.Listener.Addr().(*net.TCPAddr).Port, "token": "x"})
	mustBeRefused(t, d.trial, pid, true)
	if !util.PidAlive(pid) {
		t.Fatal("the other folder's console was stopped")
	}
}

// A foreground console of an ajx up to 1.2.3 has no `console serve` on its command line: only the record names it.
func TestStopEndsAForegroundConsoleOfAnOlderAjxToo(t *testing.T) {
	d := newDemo(t, "0")
	old, running := standIn(t, fakeAjx(t), "console", "open", "trial.toml", "--foreground")
	until(t, 5*time.Second, func() bool { _, kind := servedBy(old); return kind == 1 })
	answers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok": true, "pid": %d, "trial": %q}`, old, d.trial)
	}))
	defer answers.Close()
	record := M{"pid": old, "port": answers.Listener.Addr().(*net.TCPAddr).Port, "token": "old", "trial": d.trial, "started_at": util.Now()}
	writeServerFile(t, d.trial, record)
	own := openOwn(t, d.trial)
	if own == old || !running() || len(OtherAjxSays(d.trial)) != 1 {
		t.Fatalf("open gave %d beside %d (runs: %v): %v", own, old, running(), OtherAjxSays(d.trial))
	}
	answers.Close() // Ctrl-Z: still named, and stopped too
	if len(OtherAjxSays(d.trial)) != 1 {
		t.Error("a silent one is forgotten")
	}
	info := readMap(serverPath(d.trial))
	began := record["started_at"]
	record["started_at"] = "2026-01-02T03:04:05.000Z" // the pid of a dead console went to a later process
	info["other"] = record
	writeServerFile(t, d.trial, info)
	if said := OtherAjxSays(d.trial); len(said) != 0 {
		t.Errorf("another process is named: %v", said)
	}
	if ok, err := StopConsole(d.trial); !ok || err != nil || !running() || util.PidAlive(own) {
		t.Fatalf("stop said %v %v; the other process runs: %v, own runs: %v", ok, err, running(), util.PidAlive(own))
	}
	record["started_at"] = began
	writeServerFile(t, d.trial, M{"pid": own, "other": record}) // today's was killed: neither a stop nor an open of another file loses it
	second := filepath.Join(filepath.Dir(d.trial), "second.toml")
	text, _ := os.ReadFile(d.trial)
	if err := os.WriteFile(second, text, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(second); ok || err != nil || len(OtherAjxSays(d.trial)) != 1 {
		t.Fatalf("a stop of another file said %v %v; named: %v", ok, err, OtherAjxSays(d.trial))
	}
	own = openOwn(t, d.trial)
	if ok, err := StopConsole(filepath.Dir(d.trial)); !ok || err != nil || running() || util.PidAlive(own) || exists(serverPath(d.trial)) {
		t.Fatalf("stop said %v %v; old runs: %v, own runs: %v", ok, err, running(), util.PidAlive(own))
	}
}

func TestStopReadsTheWholeCommandLineInANarrowTerminal(t *testing.T) {
	t.Setenv("COLUMNS", "40")
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop %v %v", ok, err)
	}
}

func TestStopRefusesASilentConsoleNamedByARelativePath(t *testing.T) {
	d := newDemo(t, "0")
	t.Chdir(filepath.Dir(d.trial)) // a wrong reading of "trial.toml" against this folder would match
	pid, running := standIn(t, fakeAjx(t), "console", "serve", "trial.toml", "--port", "0")
	until(t, 5*time.Second, func() bool { _, kind := servedBy(pid); return kind == 1 })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old"})
	mustBeRefused(t, d.trial, pid, true)
	if !running() {
		t.Fatal("the process was signalled")
	}
}

func TestStopRefusesWhenTheProcessTableCannotBeRead(t *testing.T) {
	noProc(t)
	d := newDemo(t, "0")
	pid, running := standIn(t, "sleep", "60")
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old"})
	t.Setenv("PATH", t.TempDir()) // no ps here
	mustBeRefused(t, d.trial, pid, true)
	if !running() {
		t.Fatal("the process was signalled")
	}
}

func TestStopStopsTheConsoleWhoseTrialFileWasRenamed(t *testing.T) {
	d := newDemo(t, "0")
	info, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	renamed := filepath.Join(filepath.Dir(d.trial), "renamed.toml")
	if err := os.Rename(d.trial, renamed); err != nil {
		t.Fatal(err)
	}
	if ok, err := StopConsole(renamed); !ok || err != nil {
		t.Fatalf("stop %v %v", ok, err)
	}
}

func TestStopKeepsTheFileOfAConsoleUnderAnotherProgramName(t *testing.T) {
	d := newDemo(t, "0")
	script := filepath.Join(resolvePath(t.TempDir()), "tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nread line\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script+d.trial, "ajx") {
		t.Skip("the temporary folder's path holds the program's name")
	}
	pid, running := standIn(t, script, "console", "serve", d.trial, "--port", "0")
	until(t, 5*time.Second, func() bool { _, kind := servedBy(pid); return kind == -1 })
	writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old"})
	mustBeRefused(t, d.trial, pid, true)
	if !running() {
		t.Fatal("the process was signalled")
	}
}

func TestStopKnowsACopiedFolderWhenThePathHasBytesTheProcessTableGarbles(t *testing.T) {
	d := newDemo(t, "0")
	odd, err := CopyDemo(filepath.Join(d.tmp, "ta\tb é"), false) // `ps` prints the tab as "?"
	if err != nil {
		t.Fatal(err)
	}
	info, err := OpenConsole(odd, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	copied, _ := os.ReadFile(serverPath(odd))
	if err := os.WriteFile(serverPath(d.trial), copied, 0o600); err != nil {
		t.Fatal(err)
	}
	mustBeRefused(t, d.trial, pid, true)
	if !util.PidAlive(pid) {
		t.Fatal("the other folder's console was stopped")
	}
	if ok, err := StopConsole(odd); !ok || err != nil {
		t.Fatalf("stop of the real one %v %v", ok, err)
	}
}

func TestConsoleKindReadsCommandLines(t *testing.T) {
	for text, want := range map[string]int{
		"/usr/local/bin/ajx console serve /w/trial.toml --port 0": 1,
		"/usr/local/bin/ajx console open /w --foreground":         1, // a console in the foreground
		"python3 /s/bin/ajx console /w --foreground":              1,
		"/opt/tool console serve /w/trial.toml --port 0":          -1,
		"sleep 60":                    0,
		"vim /home/me/ajx/console.md": 0,
		"[ajx] <defunct>":             0,
	} {
		if got := consoleKind(text, 1); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
	if consoleKind("", -1) != -1 || consoleKind("", 0) != 0 {
		t.Error("the state of a failed ps is not kept")
	}
	if got := servedPath("/b/ajx console serve /w/my --portfolio/trial.toml --port 0"); got != "/w/my --portfolio/trial.toml" {
		t.Errorf("served path %q", got)
	}
}

func TestStopRefusesAHealthyConsoleWhenTheProcessTableSaysNothing(t *testing.T) {
	noProc(t)
	for name, script := range map[string]string{
		"a ps that knows no -p, as on a small system":  "#!/bin/sh\necho 'ps: unrecognized option: p' >&2\nexit 1\n",
		"a ps that prints nothing and reports success": "#!/bin/sh\nexit 0\n",
	} {
		t.Run(name, func(t *testing.T) {
			d := newDemo(t, "0")
			info, err := OpenConsole(d.trial, OpenOpts{})
			if err != nil {
				t.Fatal(err)
			}
			pid := util.Int(info["pid"], 0)
			t.Cleanup(func() { stopOwn(pid) })
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			mustBeRefused(t, d.trial, pid, true)
			if !util.PidAlive(pid) {
				t.Fatal("the console was signalled")
			}
		})
	}
}

func TestStopNeverTakesARelativePathInAnAnswer(t *testing.T) {
	d := newDemo(t, "0")
	t.Chdir(filepath.Dir(d.trial)) // a wrong reading of "trial.toml" against this folder would match
	pid, running := standIn(t, fakeAjx(t), "console", "serve", "trial.toml", "--port", "0")
	until(t, 5*time.Second, func() bool { _, kind := servedBy(pid); return kind == 1 })
	liar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok": true, "pid": %d, "trial": "trial.toml"}`, pid)
	}))
	defer liar.Close()
	writeServerFile(t, d.trial, M{"pid": pid, "port": liar.Listener.Addr().(*net.TCPAddr).Port, "token": "x"})
	mustBeRefused(t, d.trial, pid, true)
	if !running() {
		t.Fatal("the process was signalled")
	}
}
