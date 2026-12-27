package console

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	ajx "github.com/royosherove/ajx"
	"github.com/royosherove/ajx/internal/util"
)

// `console stop <trial>` may say "stopped" or "none running" only when no
// console of the trial is left, whatever server.json says or whether it exists.

// openOwn opens trial's console and ends it with the test if it still runs.
func openOwn(t *testing.T, trial string) int {
	t.Helper()
	info, err := OpenConsole(trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pid := util.Int(info["pid"], 0)
	t.Cleanup(func() { stopOwn(pid) })
	return pid
}

// gitClean is what `git clean -fdx` does to the console's folder.
func gitClean(t *testing.T, trial string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(filepath.Dir(trial), StateDirName)); err != nil {
		t.Fatal(err)
	}
}

func TestStopFindsAConsoleWhoseFolderWasCleaned(t *testing.T) {
	t.Setenv("LC_ALL", "C") // as in ssh or cron, where `ps` garbles the letters below
	t.Setenv("COLUMNS", "40")
	root := resolvePath(t.TempDir())
	trial, err := CopyDemo(filepath.Join(root, "my trials", "x é "+strings.Repeat("long-", 40)), false)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Dir(trial), link); err != nil {
		t.Fatal(err)
	}
	pid := openOwn(t, trial)
	gitClean(t, trial)
	if ok, err := StopConsole(link); !ok || err != nil {
		t.Fatalf("stop said %v, %v", ok, err)
	}
	if util.PidAlive(pid) {
		t.Fatal("the console serves on")
	}
	if ok, err := StopConsole(trial); ok || err != nil {
		t.Fatalf("second stop said %v, %v", ok, err)
	}
}

func TestOpenAfterACleanReplacesTheConsoleThatStillServes(t *testing.T) {
	d := newDemo(t, "0")
	first := openOwn(t, d.trial)
	gitClean(t, d.trial)
	second := openOwn(t, d.trial)
	if util.PidAlive(first) || !util.PidAlive(second) {
		t.Fatalf("after the second open: first serves %v, second serves %v", util.PidAlive(first), util.PidAlive(second))
	}
}

func TestStopStopsEveryConsoleOfTheFolder(t *testing.T) {
	d := newDemo(t, "0")
	// Two consoles, as an older ajx could leave them; server.json names the last one.
	var pids []int
	for i := 0; i < 2; i++ {
		argv := append(ajxCommand(), "console", "serve", d.trial, "--port", "0")
		pid, _ := standIn(t, argv...)
		until(t, 15*time.Second, func() bool { return util.Int(ServerInfo(d.trial)["pid"], 0) == pid })
		pids = append(pids, pid)
	}
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop said %v, %v", ok, err)
	}
	for _, pid := range pids {
		if util.PidAlive(pid) {
			t.Errorf("console %d serves on", pid)
		}
	}
}

func TestOpensAtTheSameMomentShareOneConsole(t *testing.T) {
	d := newDemo(t, "0")
	pids, started := make([]int, 4), make([]bool, 4)
	var wg sync.WaitGroup
	for i := range pids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := OpenConsole(d.trial, OpenOpts{})
			if err != nil {
				t.Error(err)
				return
			}
			pids[i], started[i] = util.Int(info["pid"], 0), info["started"] == true
		}()
	}
	wg.Wait()
	t.Cleanup(func() { stopOwn(pids[0]) })
	n := 0
	for i := range pids {
		if pids[i] != pids[0] {
			t.Errorf("the opens got consoles %v", pids)
		}
		if started[i] {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d consoles were started", n)
	}
	if rows, _ := scanConsoles(0); len(rowsOf(rows, d.trial)) != 1 {
		t.Errorf("the process table shows %v", rowsOf(rows, d.trial))
	}
}

func rowsOf(rows []psConsole, trial string) (found []psConsole) {
	for _, c := range rows {
		if inFolder(c.trial, trial) {
			found = append(found, c)
		}
	}
	return found
}

// A frozen console (Ctrl-Z) really ends, and an open replaces it. On macOS one
// that got SIGTERM while it was frozen served on after it was resumed.
func TestAFrozenConsoleIsStoppedOrReplaced(t *testing.T) {
	d := newDemo(t, "0")
	freeze := func() int {
		pid := openOwn(t, d.trial)
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) }) // runs before stopOwn
		// On a busy machine it still answers for a moment after the signal, and an open then rightly reuses it.
		until(t, 60*time.Second, func() bool {
			state, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
			return strings.HasPrefix(string(state), "T")
		})
		return pid
	}
	pid := freeze()
	if ok, err := StopConsole(d.trial); !ok || err != nil || util.PidAlive(pid) {
		t.Fatalf("stop said %v, %v; it runs: %v", ok, err, util.PidAlive(pid))
	}
	pid = freeze()
	if other := openOwn(t, d.trial); other == pid || util.PidAlive(pid) {
		t.Fatalf("open gave %d; the frozen console %d runs: %v", other, pid, util.PidAlive(pid))
	}
}

func TestAConsoleThatIgnoresTheSignalIsNeverCalledStopped(t *testing.T) {
	shortStopWait(t)
	for name, prepare := range map[string]func(*testing.T){"ps or proc": func(*testing.T) {}, "ps alone, as on macOS": noProc} {
		t.Run(name, func(t *testing.T) {
			prepare(t)
			d := newDemo(t, "0")
			deaf := filepath.Join(resolvePath(t.TempDir()), "ajx")
			if err := os.WriteFile(deaf, []byte("#!/bin/sh\ntrap '' TERM\n: > \"$0.ready\"\nread line\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			pid, running := standIn(t, deaf, "console", "serve", d.trial, "--port", "0")
			until(t, 5*time.Second, func() bool { return servesTrial(pid, d.trial) && exists(deaf+".ready") })
			writeServerFile(t, d.trial, M{"pid": pid, "port": deadPort(t), "token": "old", "trial": d.trial, "ajx": ajx.Version})
			want := fmt.Sprintf("not stopped: process %d is a console of this trial and still runs after the signal.", pid)
			if ok, err := StopConsole(d.trial); ok || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("stop said %v, %v", ok, err)
			}
			if info, err := OpenConsole(d.trial, OpenOpts{}); err == nil || !strings.Contains(err.Error(), "no new console was started, because one may still serve this trial: "+want) {
				t.Fatalf("open said %v, %v", info, err)
			}
			if !running() {
				t.Fatal("the console that was called not stopped has ended")
			}
		})
	}
}

func TestStopSignalsOnlyConsolesOfExactlyThisTrial(t *testing.T) {
	shortStopWait(t)
	d := newDemo(t, "0")
	folder, me := filepath.Dir(d.trial), os.Geteuid()
	for _, name := range []string{folder + "2", folder + " b", filepath.Join(folder, "inner")} {
		if err := os.MkdirAll(name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, "second.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pids := deadPids(t, 15)
	var table strings.Builder
	for i, row := range []struct {
		uid     int
		command string
	}{
		{me, "/usr/local/bin/ajx console serve " + d.trial + " --port 0"},
		{me, "/usr/bin/python3 -I /s/bin/ajx console serve " + folder + " --port 7001 --foreground"},
		{me, "/usr/bin/python3 /s/bin/ajx-python console serve " + d.trial + " --port 0 --foreground --open"},
		// No signal for these:
		{me, "/usr/local/bin/ajx console serve " + folder + "2/trial.toml --port 0"},
		{me, "/usr/local/bin/ajx console serve " + folder + " b/trial.toml --port 0"},
		{me, "/usr/local/bin/ajx console serve " + folder + "/inner/trial.toml --port 0"},
		{me + 1, "/usr/local/bin/ajx console serve " + d.trial + " --port 0"},
		{me, "/usr/local/bin/ajx console serve " + folder + "/second.toml --port 0"},
		{me, "bash -c sleep 9; : ajx console serve " + d.trial + " --port 0"},
		{me, "vim " + d.trial},
		{me, "vim /notes/ajx console serve ideas.md"},
		{me, "/usr/local/bin/ajx run " + d.trial},
		{me, "/usr/local/bin/ajx console wait " + d.trial},
		{me, "/usr/local/bin/ajx console serve trial.toml --port 0"},
		{me, "tail -f " + folder + "/.ajx-console/server.log"},
	} {
		fmt.Fprintf(&table, "%7d %5d Ss 00:10 %s\n", pids[i], row.uid, row.command)
	}
	t.Chdir(folder) // a wrong reading of "trial.toml" against this folder would match
	cannedPS(t, table.String())
	sent := recordSignals(t, nil)
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop said %v, %v", ok, err)
	}
	if !reflect.DeepEqual(*sent, pids[:3]) {
		t.Fatalf("signalled %v, want %v", *sent, pids[:3])
	}
}

func TestStopLeavesAPidThatChangedHandsAlone(t *testing.T) {
	d := newDemo(t, "0")
	pid, me := deadPids(t, 1)[0], os.Geteuid()
	cannedPS(t, fmt.Sprintf("%d %d S 00:10 /usr/local/bin/ajx console serve %s --port 0\n", pid, me, d.trial),
		fmt.Sprintf("%d %d S 00:10 sleep 600\n", pid, me))
	sent := recordSignals(t, nil)
	if ok, err := StopConsole(d.trial); ok || err != nil || len(*sent) != 0 {
		t.Fatalf("stop said %v, %v and signalled %v", ok, err, *sent)
	}
}

func TestStopNamesWhatItCouldNotStop(t *testing.T) {
	shortStopWait(t)
	d := newDemo(t, "0")
	pids, me := deadPids(t, 3), os.Geteuid()
	cannedPS(t, fmt.Sprintf("%d %d S 00:10 /usr/local/bin/ajx console serve %s --port 0\n", pids[0], me, d.trial)+
		fmt.Sprintf("%d %d S 00:10 /usr/local/bin/ajx console serve %s --port 0\n", pids[1], me, d.trial)+
		fmt.Sprintf("%d %d S 00:10 /My Tools/ajx console serve %s --port 0\n", pids[2], me, d.trial))
	sent := recordSignals(t, map[int]error{pids[0]: syscall.EPERM})
	ok, err := StopConsole(d.trial)
	want := fmt.Sprintf("not stopped: process %d is a console of this trial, and the signal was refused; process %d names this trial "+
		"as a console does, but could not be proven to be one, so it got no signal. 1 other console(s) of this trial stopped. "+
		"See what is running with: ajx console list", pids[0], pids[2])
	if ok || err == nil || err.Error() != want {
		t.Fatalf("stop said %v, %v\nwant %s", ok, err, want)
	}
	if !reflect.DeepEqual(*sent, pids[:2]) {
		t.Fatalf("signalled %v, want %v", *sent, pids[:2])
	}
}

func TestStopSaysSoWhenTheProcessTableCannotBeRead(t *testing.T) {
	noProc(t)
	d := newDemo(t, "0")
	for name, script := range map[string]string{
		"fails": "exit 1", "is empty": "exit 0", "hides this process": "echo '1 0 S 00:01 /sbin/init'"} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			if ok, err := StopConsole(d.trial); ok || !errors.Is(err, error(errNoTable)) {
				t.Fatalf("stop said %v, %v", ok, err)
			}
			if got, err := ListConsoles(); err == nil {
				t.Fatalf("list said %v", got)
			}
			if got, err := StopAll(func([]M) { t.Error("a list was given") }); err == nil {
				t.Fatalf("stop --all said %v", got)
			}
		})
	}
}

// The turn of a foreground console goes over an exec by a descriptor. A value
// that names another open file of the process must not close that file.
func TestTheInheritedLockIsOnlyTheTrialFolder(t *testing.T) {
	d := newDemo(t, "0")
	reuse, release, err := ReserveForeground(d.trial)
	if reuse || err != nil {
		t.Fatalf("reserve said %v, %v", reuse, err)
	}
	saved := openWait
	openWait = 100 * time.Millisecond
	t.Cleanup(func() { openWait = saved })
	if lock := openLock(d.trial); lock != nil {
		t.Fatal("a second open got the turn too")
	}
	fd := os.Getenv(lockEnv)
	release()
	if fd == "" || os.Getenv(lockEnv) != "" {
		t.Fatalf("descriptor %q, then %q", fd, os.Getenv(lockEnv))
	}
	lock := openLock(d.trial)
	if lock == nil {
		t.Fatal("the turn was not given back")
	}
	lock.Close()
	other, err := os.Open(d.trial)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, value := range []string{"", "x", "1", "-1", "99999", fmt.Sprint(other.Fd())} {
		os.Setenv(lockEnv, value)
		if inheritedLock(d.trial) != nil || os.Getenv(lockEnv) != "" {
			t.Errorf("%q was taken for the lock, or kept", value)
		}
	}
	if _, err := other.Stat(); err != nil {
		t.Fatal(err)
	}
	// It ends with a killed holder.
	holder := exec.Command("/bin/sh", "-c", "read line")
	hold, _ := holder.StdinPipe()
	lock = openLock(d.trial)
	holder.ExtraFiles = []*os.File{lock}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if openLock(d.trial) != nil {
		t.Fatal("the holder's lock did not hold")
	}
	hold.Close()
	_ = holder.Wait()
	if lock = openLock(d.trial); lock == nil {
		t.Fatal("the lock outlived its holder")
	}
	lock.Close()
}

func TestACopiedFolderGetsAConsoleOfItsOwn(t *testing.T) {
	d := newDemo(t, "0")
	first := openOwn(t, d.trial)
	copied := filepath.Join(d.tmp, "copy", "trial.toml")
	if err := os.CopyFS(filepath.Dir(copied), os.DirFS(filepath.Dir(d.trial))); err != nil {
		t.Fatal(err)
	}
	gitClean(t, d.trial) // nothing but the original trial itself says whose console it is
	mustBeRefused(t, copied, first, true)
	second := openOwn(t, copied)
	if second == first || !util.PidAlive(first) || util.S(ServerInfo(copied)["trial"]) != copied {
		t.Fatalf("the copy's console is %d, the original's is %d (alive: %v)", second, first, util.PidAlive(first))
	}
	if ok, err := StopConsole(copied); !ok || err != nil || !util.PidAlive(first) || util.PidAlive(second) {
		t.Fatalf("stop of the copy said %v, %v", ok, err)
	}
}

func TestServedPathOfAHandTypedServe(t *testing.T) {
	for _, tail := range []string{"", " --foreground", " --open --foreground", " --port 7 --open"} {
		if got := servedPath("ajx console serve /w/a b" + tail); got != "/w/a b" {
			t.Errorf("%q: %q", tail, got)
		}
	}
}

func TestStopEndsWhenANewConsoleStartsEachTime(t *testing.T) {
	d := newDemo(t, "0")
	pids, look := deadPids(t, 12), 0
	saved := listPS
	t.Cleanup(func() { listPS = saved })
	listPS = func() (string, error) { // each pair of looks shows the next console
		row := fmt.Sprintf("%d %d S 00:10 /b/ajx console serve %s --port 0\n", pids[look/2], os.Geteuid(), d.trial)
		look++
		return row, nil
	}
	sent := recordSignals(t, nil)
	ok, err := StopConsole(d.trial)
	if ok || err == nil || len(*sent) != 5 || !strings.Contains(err.Error(), fmt.Sprintf("process %d is a console of this trial that started while", pids[5])) {
		t.Fatalf("stop said %v, %v and signalled %v of %v", ok, err, *sent, pids)
	}
}

func TestProcStandsInForAMissingPs(t *testing.T) {
	if _, whole := procTable(); !whole {
		t.Skip("no /proc on this system")
	}
	d := newDemo(t, "0")
	pid := openOwn(t, d.trial)
	wrapper, _ := standIn(t, "/bin/sh", "-c", "read line; : ajx console serve "+d.trial+" --port 0")
	theirs, _, uid := procRow(1)
	t.Setenv("PATH", t.TempDir()) // no ps here
	onlyPids(t, pid, wrapper)
	got := mustList(t)
	if len(got) != 1 || got[0]["pid"] != pid || got[0]["trial"] != d.trial || !strings.HasPrefix(util.S(got[0]["elapsed"]), "00:") {
		t.Fatalf("listed %v", got)
	}
	if text, state := psCommand(1); state != 1 || text != theirs || uid == "" {
		t.Fatalf("process 1: %q, %d, user %q", text, state, uid)
	}
	gitClean(t, d.trial)
	if ok, err := StopConsole(d.trial); !ok || err != nil || util.PidAlive(pid) {
		t.Fatalf("stop said %v, %v", ok, err)
	}
	if text, state := psCommand(pid); state != 0 {
		t.Fatalf("after its end: %q, %d", text, state)
	}
}

// A branch switch or a rename takes the served file away. Its console must not
// be handed out for another file: its page starts the old one when it is back.
func TestOpenNeverReusesAConsoleWhoseTrialFileIsGone(t *testing.T) {
	d := newDemo(t, "0")
	pid := openOwn(t, d.trial)
	second := filepath.Join(filepath.Dir(d.trial), "b.toml")
	if err := os.Rename(d.trial, second); err != nil {
		t.Fatal(err)
	}
	other := openOwn(t, second)
	if other == pid || util.PidAlive(pid) || util.S(pingIdentity(ServerInfo(second), 2*time.Second)["trial"]) != second {
		t.Fatalf("the open of the other file got console %d, the old one was %d (alive: %v)", other, pid, util.PidAlive(pid))
	}
}

func TestAnotherTrialFileOfTheFolderIsAnotherTrial(t *testing.T) {
	d := newDemo(t, "0")
	second := filepath.Join(filepath.Dir(d.trial), "b.toml")
	data, _ := os.ReadFile(d.trial)
	if err := os.WriteFile(second, data, 0o644); err != nil {
		t.Fatal(err)
	}
	pid := openOwn(t, d.trial)
	refused := func() {
		t.Helper()
		want := fmt.Sprintf("process %d serves %s. A folder has one console at a time", pid, d.trial)
		if info, err := OpenConsole(second, OpenOpts{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("open said %v, %v", info, err)
		}
		if reuse, _, err := ReserveForeground(second); reuse || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("open --foreground said %v, %v", reuse, err)
		}
		if ok, err := StopConsole(second); ok || err != nil || !util.PidAlive(pid) {
			t.Fatalf("stop said %v, %v", ok, err)
		}
	}
	if ServerInfo(second) != nil {
		t.Fatal("the other file's console was taken for this one's")
	}
	refused()
	if util.Int(ServerInfo(d.trial)["pid"], 0) != pid {
		t.Fatal("the console lost its server.json")
	}
	gitClean(t, d.trial)
	refused()
	if ok, err := StopConsole(d.trial); !ok || err != nil {
		t.Fatalf("stop said %v, %v", ok, err)
	}
	other := openOwn(t, second)
	if data, err := Since(second, 0, false); err != nil || !strings.Contains(fmt.Sprint(data["do_not"]), "ajx console start "+Short(second)+" --plan") {
		t.Fatalf("since names another trial: %v %v", data["do_not"], err)
	}
	onlyPids(t, other)
	if got := mustList(t); len(got) != 1 || got[0]["short"] != Short(second) {
		t.Fatalf("listed %v", got)
	}
	if ok, err := StopConsole(d.trial); ok || err != nil {
		t.Fatalf("stop of the file that has none said %v, %v", ok, err)
	}
	if ok, err := StopConsole(filepath.Dir(d.trial)); !ok || err != nil || util.PidAlive(other) {
		t.Fatalf("stop of the folder said %v, %v", ok, err)
	}
}
