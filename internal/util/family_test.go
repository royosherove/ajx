package util

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Each shape writes the pids it starts to the file "pids" in its folder.
var familyShapes = map[string]string{
	"session":  `python3 -c 'import os,time; os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"stubborn": `python3 -c 'import os,signal,time; signal.signal(15,signal.SIG_IGN); os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"nohup":    `nohup sleep 600 >/dev/null 2>&1 & echo $! >> pids`,
	"bare":     `env -i "$(command -v python3)" -c 'import os,time; os.setsid(); open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)' &`,
	"daemon": `python3 -c '
import os,time
os.setsid()
if os.fork() == 0:
    open("pids","a").write("%d\n"%os.getpid()); time.sleep(600)
time.sleep(1.5)' &`,
}

func notedPids(t *testing.T, root string) (pids []int) {
	t.Helper()
	for _, line := range strings.Fields(readText(filepath.Join(root, "pids"))) {
		pid, err := strconv.Atoi(line)
		if err != nil || pid <= 1 {
			t.Fatalf("not a pid: %q", line)
		}
		pids = append(pids, pid)
	}
	return pids
}

func readText(path string) string { data, _ := os.ReadFile(path); return string(data) }

func running(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func TestNoDescendantOutlivesTheWorker(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	for _, mode := range []string{"1", "follow"} { // follow: as on macOS, by parent links
		t.Run(mode, func(t *testing.T) { // its shapes run side by side and end before the mode changes
			defer func(old string) { guardMode = old }(guardMode)
			guardMode = mode
			t.Run("shapes", func(t *testing.T) { endShapes(t, mode) })
		})
	}
}

func endShapes(t *testing.T, mode string) {
	for name, shape := range familyShapes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, record, opts := recordedFixture(t)
			opts.Env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": root}
			opts.Grace = 100 * time.Millisecond
			alike := exec.Command("sleep", "600") // the person's own, same words
			alike.Dir, alike.SysProcAttr = root, &syscall.SysProcAttr{Setsid: true}
			if err := alike.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = alike.Process.Kill(); _ = alike.Wait() }()
			res, err := RunStreaming(WithProcessRecord(context.Background(), record),
				[]string{"/bin/sh", "-c", shape + "\nwhile ! test -s pids; do sleep 0.1; done; sleep 1.5; exit 7"}, root,
				filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts)
			if err != nil || Int(res["exit_code"], 0) != 7 {
				t.Fatalf("%v %v %s", res, err, readText(filepath.Join(root, "err")))
			}
			pids := notedPids(t, root)
			if len(pids) != 1 || !running(pids[0]) {
				t.Fatalf("what the worker left must stay up for the checks: %v", pids)
			}
			if err := StopRecordedProcess(record); err != nil {
				t.Fatal(err)
			}
			checkFamily(t, record, pids, mode, name == "nohup")
			if !running(alike.Process.Pid) {
				t.Fatal("a process that is not the worker's was ended")
			}
			if want := runtime.GOOS == "linux" && mode == "1"; RecordedFamilyEnded(record) != want {
				t.Fatalf("proof %v, want %v", !want, want)
			}
		})
	}
}

// checkFamily: what the worker noted has ended, or, where ajx may not end it,
// still runs and is named.
func checkFamily(t *testing.T, record string, pids []int, mode string, ends bool) {
	t.Helper()
	var rec ProcessRecord
	if err := readProcessJSON(record, &rec); err != nil {
		t.Fatal(err)
	}
	ends = ends || runtime.GOOS == "linux" && mode == "1"
	for _, pid := range pids {
		named := slices.ContainsFunc(rec.Left, func(one string) bool { return strings.HasPrefix(one, fmt.Sprintf("%d (", pid)) })
		alive := running(pid)
		if alive {
			_ = syscall.Kill(pid, syscall.SIGKILL) // this test's own
		}
		if alive == ends || named == ends {
			t.Fatalf("pid %d runs: %v, named: %v (%v), want it ended: %v", pid, alive, named, rec.Left, ends)
		}
	}
}

func TestAKilledOwnerIsNotCalledConfirmed(t *testing.T) {
	root, record, opts := recordedFixture(t)
	if _, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/echo", "ok"}, root,
		filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	var rec ProcessRecord
	if err := readProcessJSON(record, &rec); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(rec.PID, syscall.SIGKILL) // this test's own owner process
	if err := StopRecordedProcess(record); err != nil {
		t.Fatal(err)
	}
	if RecordedFamilyEnded(record) {
		t.Fatal("no owner said so")
	}
	_ = os.RemoveAll(filepath.Dir(rec.Socket))
}

func TestTheOwnersLastWordCountsWhateverTheMachineIsCalled(t *testing.T) {
	for _, token := range []string{strings.Repeat("a", 64), strings.Repeat("b", 64)} {
		root := t.TempDir()
		folder := filepath.Join(root, ".ajx-worker-x")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		record := filepath.Join(root, "process.json")
		// The recorded pid now belongs to somebody else: this test itself.
		rec := ProcessRecord{Version: 1, PID: os.Getpid(), Host: "old-name.invalid", Token: strings.Repeat("a", 64),
			Socket: filepath.Join(folder, "control.sock")}
		if err := writeProcessJSON(record, rec); err != nil {
			t.Fatal(err)
		}
		if err := writeProcessJSON(filepath.Join(folder, "ended.json"), M{"descendants": "none", "token": token}); err != nil {
			t.Fatal(err)
		}
		known := token == rec.Token
		if err := StopRecordedProcess(record); (err == nil) != known || RecordedFamilyEnded(record) != known {
			t.Fatalf("token known %v: %v", known, err)
		}
	}
}

// Following looks at the start and then twice a second: here the child starts
// after one look, and the stop comes before the next.
func TestAChildThatJustStartedIsEndedToo(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	for _, mode := range []string{"1", "follow"} {
		t.Run(mode, func(t *testing.T) {
			defer func(old string) { guardMode = old }(guardMode)
			guardMode = mode
			root, record, opts := recordedFixture(t)
			opts.Env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": root}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for i := 0; i < 6000 && readText(filepath.Join(root, "pids")) == ""; i++ {
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
			}()
			if _, err := RunStreaming(WithProcessRecord(ctx, record), []string{"/bin/sh", "-c", "sleep 0.25; " + familyShapes["session"] + "\nsleep 600"},
				root, filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); !Interrupted(err) {
				t.Fatal(err)
			}
			pids := notedPids(t, root)
			if len(pids) != 1 {
				t.Fatalf("noted %v", pids)
			}
			checkFamily(t, record, pids, mode, false)
		})
	}
}

// A helper program that gave the names would be born in the owner's group and
// be hit by this storm.
func TestWhatIsLeftHasItsNameWhileTheWorkerSignalsItsGroup(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	defer func(old string) { guardMode = old }(guardMode)
	guardMode = "follow"
	root, record, opts := recordedFixture(t)
	opts.Env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": root}
	res, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/sh", "-c", "trap '' TERM; " + familyShapes["session"] +
		"\nwhile ! test -s pids; do sleep 0.1; done; sleep 1; python3 -c \"$1\"", "sh",
		"import os, time; end = time.time() + 40\nwhile time.time() < end:\n for _ in range(1000): os.kill(0, 15)"},
		root, filepath.Join(root, "out"), filepath.Join(root, "err"), 8*time.Second, opts)
	pids := notedPids(t, root)
	if err != nil || res["timed_out"] != true || len(pids) != 1 {
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL) // this test's own
		}
		t.Fatal(res, err, pids)
	}
	checkFamily(t, record, pids, "follow", false)
}

// recorded gives a family of this test process with a recorder in place of kill.
func recorded(t *testing.T) (*family, *[]int) {
	sent := &[]int{}
	sendSignal = func(number int, _ syscall.Signal) error { *sent = append(*sent, number); return nil }
	t.Cleanup(func() { sendSignal = syscall.Kill })
	rows, _ := procTable()
	f := &family{me: os.Getpid(), whole: runtime.GOOS == "linux", ended: make(chan int, 1)}
	f.above, f.aboveGroups = aboveOf(os.Getppid(), rows)
	return f, sent
}

func startSleep(t *testing.T, ownSession bool) int {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: ownSession}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// On 2026-12-22 a follower for macOS that signalled what it found took the
// kernel (pid 0) for family, and with it every process of a machine.
func TestTheOwnerSignalsOnlyItsOwnChildren(t *testing.T) {
	f, sent := recorded(t)
	ended := exec.Command("true")
	if err := ended.Run(); err != nil { // collected: its number can belong to anybody now
		t.Fatal(err)
	}
	me, parent := os.Getpid(), os.Getppid()
	refused := []int{0, 1, -1, -me, -parent, me, parent, ended.Process.Pid, 1<<22 + 1}
	for pid := range f.above {
		refused = append(refused, pid)
	}
	for _, number := range refused {
		for _, group := range []bool{false, true} {
			if to := f.signal(number, group, syscall.SIGKILL); to != 0 {
				t.Errorf("%d (group %v) was signalled as %d", number, group, to)
			}
		}
	}
	inside, leader := startSleep(t, false), startSleep(t, true)
	if f.whole {
		if f.signal(inside, false, syscall.SIGTERM) != inside || f.signal(inside, true, syscall.SIGTERM) != 0 ||
			f.signal(leader, true, syscall.SIGTERM) != -leader || !slices.Equal(*sent, []int{inside, -leader}) {
			t.Errorf("sent %v, want %d and %d", *sent, inside, -leader)
		}
	}
	if f.whole { // the group of a live child, which it could leave right now, and then of the ended one
		first := exec.Command("sleep", "600")
		first.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := first.Start(); err != nil {
			t.Fatal(err)
		}
		group := first.Process.Pid
		last := exec.Command("sleep", "600")
		last.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
		if err := last.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = first.Process.Kill(), first.Wait()
		member := last.Process.Pid
		if to := f.signal(member, true, syscall.SIGKILL); to != 0 {
			t.Errorf("a group its last member could leave was signalled: %d", to)
		}
		_ = last.Process.Kill()
		for i := 0; i < 500 && !childEnded(member); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if to := f.signal(member, true, syscall.SIGKILL); to != -group {
			t.Errorf("group of an ended child: %d, want %d", to, -group)
		}
		_ = last.Wait()
	}
	*sent, f.whole = nil, false // as on macOS: no single process
	if f.signal(leader, false, syscall.SIGTERM) != 0 || f.signal(leader, true, syscall.SIGTERM) != 0 || len(*sent) != 0 {
		t.Errorf("without a subreaper %v was signalled", *sent)
	}
	for _, name := range []string{"family.go", "family_linux.go", "family_darwin.go", "family_other.go"} {
		text := readText(name)
		if left := strings.Count(text, "syscall.Kill") - strings.Count(text, "sendSignal = syscall.Kill") - strings.Count(text, "syscall.Kill(-pid, 0)"); left != 0 || text == "" {
			t.Errorf("%s signals in %d more places", name, left)
		}
	}
}

// The only proof of descent is the version a member had. Numbers: pid, id,
// version, starter. The worker is 200, version 2000; its owner 199, version 1990.
func TestOnlyAMembersVersionMakesAMember(t *testing.T) {
	const kernel, launchd, owner, worker = 0, 7, 1990, 2000
	family := func() *family {
		return &family{me: 199, members: map[uint64]bool{200: true}, versions: map[uint64]uint64{worker: 200}}
	}
	base := []relative{{50, 50, 500, launchd, false}, {199, 199, owner, 500, false}, {200, 200, worker, owner, false}}
	for _, c := range []struct {
		name string
		rows []relative
		want []int
	}{
		{"a child", []relative{{300, 300, 3000, worker, false}}, []int{200, 300}},
		{"an orphan that started a program", []relative{{301, 301, 3010, worker, true}, {302, 302, 3999, 3010, false}}, []int{200, 302}},
		{"children in any order", []relative{{304, 304, 3040, 3030, false}, {303, 303, 3030, worker, false}}, []int{200, 303, 304}},
		{"the owner's own helper", []relative{{305, 305, 3050, owner, false}}, []int{200}},
		{"a service, and a child of the kernel", []relative{{306, 306, 3060, launchd, false}, {307, 307, 3070, kernel, false}}, []int{200}},
		{"a sister of ajx", []relative{{308, 308, 3080, 500, false}}, []int{200}},
		{"its parent was never seen", []relative{{309, 309, 3090, 3085, false}}, []int{200}},
		{"older than who should have started it", []relative{{310, 100, 3100, worker, false}}, []int{200}},
	} {
		live, err := family().update(append(slices.Clone(base), c.rows...))
		if got := slices.Sorted(maps.Keys(live)); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, %v, want %v", c.name, got, err, c.want)
		}
	}
	f := family() // a middle one that is gone at the next look, and one that started a program in between
	_, _ = f.update(append(slices.Clone(base), relative{311, 311, 3110, worker, false}))
	_, _ = f.update(append(slices.Clone(base), relative{311, 311, 3111, worker, false}))
	live, err := f.update(append(slices.Clone(base), relative{312, 312, 3120, 3110, false}, relative{313, 313, 3130, 3111, false}))
	if got := slices.Sorted(maps.Keys(live)); err != nil || !slices.Equal(got, []int{200, 312, 313}) {
		t.Errorf("after the middle one ended: %v, %v", got, err)
	}
	live, _ = f.update(append(slices.Clone(base), relative{311, 500, 5000, launchd, false}))
	if got := slices.Sorted(maps.Keys(live)); !slices.Equal(got, []int{200}) {
		t.Errorf("a pid of the family that another process got: %v", got)
	}
	if _, err := f.update(append(slices.Clone(base), relative{400, 400, 3110, launchd, false})); err == nil || !f.blind {
		t.Error("the numbers came round, and ajx went on")
	}
	if _, err := family().update(append(slices.Clone(base), relative{401, 401, worker, launchd, false})); err == nil {
		t.Error("one version twice, and ajx went on")
	}
}

// The kill line is only for numbers the owner gave a moment ago.
func TestTheWayToEndWhatIsLeft(t *testing.T) {
	record := filepath.Join(t.TempDir(), "r.json")
	now := time.Now().Unix()
	for _, c := range []struct {
		at      int64
		command bool
	}{{now, true}, {now - 3600, false}, {now + 3600, false}, {0, false}} {
		if err := writeProcessJSON(record, ProcessRecord{Version: 1, Stopped: true, Left: []string{"123 (my prog)", "456"}, LeftAt: c.at}); err != nil {
			t.Fatal(err)
		}
		text := UnprovenReason(record)
		if strings.Contains(text, "`ps -p 123,456`") != c.command || strings.Contains(text, "`kill 123 456`") != c.command ||
			!strings.Contains(text, "123 (my prog), 456. ") || strings.Contains(text, "UTC") != (c.at > 0) {
			t.Errorf("at %d: %s", c.at-now, text)
		}
	}
}

// On a Mac the system call that reads about processes also sends signals, with
// another first number. Only 1 (list) and 2 (tell) may ever be used.
func TestTheMacReaderOnlyReads(t *testing.T) {
	text := readText("family_darwin.go")
	for _, one := range []string{"const listPids = 1\n", "syscall.Syscall6(syscall.SYS_PROC_INFO, listPids, uintptr(kind), uintptr(number), 0, ",
		"const pidInfo = 2\n", "syscall.Syscall6(syscall.SYS_PROC_INFO, pidInfo, uintptr(pid), flavor, argument,\n"} {
		if strings.Count(text, one) != 1 {
			t.Errorf("want once: %s", one)
		}
	}
	files, _ := filepath.Glob("../*/*.go")
	files = slices.DeleteFunc(files, func(file string) bool { return strings.HasSuffix(file, "_test.go") })
	for _, file := range files {
		if n := strings.Count(readText(file), "SYS_PROC_INFO"); n != map[bool]int{true: 2}[strings.HasSuffix(file, "family_darwin.go")] {
			t.Errorf("%s uses the call %d times", file, n)
		}
	}
	if len(files) < 50 || strings.Count(text, "Syscall") != 2 {
		t.Errorf("%d files, %d raw calls", len(files), strings.Count(text, "Syscall"))
	}
}

func TestTheProgramName(t *testing.T) {
	sleeper := startSleep(t, true)
	ended := exec.Command("true")
	_ = ended.Run()
	for pid, want := range map[int]string{sleeper: fmt.Sprintf("%d (sleep)", sleeper), ended.Process.Pid: strconv.Itoa(ended.Process.Pid)} {
		if got := processName(pid); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if name := programName(1); name == "" {
		t.Error("a process of another user has no name")
	}
}

// The narrator and the reporter have no owner: a KILL five seconds after the
// time limit would hit whoever has the number then.
func TestNoSignalAfterAProcessAtItsTimeLimitIsGone(t *testing.T) {
	root, before := t.TempDir(), runtime.NumGoroutine()
	res, err := RunStreaming(context.Background(), []string{"sleep", "600"}, root, filepath.Join(root, "o"), filepath.Join(root, "e"),
		200*time.Millisecond, StreamOpts{ReapAfterExit: true, Grace: 100 * time.Millisecond})
	if err != nil || res["timed_out"] != true {
		t.Fatal(res, err)
	}
	for i := 0; i < 100 && runtime.NumGoroutine() > before; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if now := runtime.NumGoroutine(); now > before {
		t.Fatalf("%d goroutines still wait to act", now-before)
	}
}

// `rm -rf "$TMPDIR"` at the end of a task: the control socket is in that folder.
func TestAWorkerThatRemovesItsTempFolderKeepsItsResultAndCanBeStopped(t *testing.T) {
	for _, mode := range []string{"1", "follow"} {
		t.Run(mode, func(t *testing.T) {
			defer func(old string) { guardMode = old }(guardMode)
			guardMode = mode
			for _, c := range []struct {
				name, then string
				limit      time.Duration
			}{{"result", "exit 7", time.Minute}, {"stop", "sleep 600", time.Minute}, {"limit", "sleep 600", 2 * time.Second}} {
				root, record, opts := recordedFixture(t)
				shared := filepath.Join(root, "tmp")
				if err := os.Mkdir(shared, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("TMPDIR", shared)
				opts.Env["TMPDIR"] = shared
				ctx, cancel := context.WithCancel(context.Background())
				gone := filepath.Join(root, "gone")
				if c.name == "stop" {
					go func() {
						for i := 0; i < 6000 && readText(gone) == ""; i++ {
							time.Sleep(5 * time.Millisecond)
						}
						cancel()
					}()
				}
				began := time.Now()
				res, err := RunStreaming(WithProcessRecord(ctx, record), []string{"/bin/sh", "-c", `rm -rf "$TMPDIR"; echo x > gone; ` + c.then},
					root, filepath.Join(root, "out"), filepath.Join(root, "err"), c.limit, opts)
				cancel()
				if exists := readText(gone) != ""; !exists || Interrupted(err) != (c.name == "stop") || err != nil && !Interrupted(err) {
					t.Fatalf("%s: %v %v", c.name, res, err)
				}
				if c.name == "result" && Int(res["exit_code"], 0) != 7 || res["timed_out"] != (c.name == "limit") || time.Since(began) > 20*time.Second {
					t.Fatalf("%s: %v after %s", c.name, res, time.Since(began))
				}
				if err := StopRecordedProcess(record); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				assertRecordedStopped(t, record)
				if want := runtime.GOOS == "linux" && mode == "1"; RecordedFamilyEnded(record) != want {
					t.Fatalf("%s: proof %v, want %v", c.name, !want, want)
				}
			}
		})
	}
}

// A worker removes the temporary folder while others start beside it.
func TestWorkersStartWithoutATempFolder(t *testing.T) {
	for _, dir := range []string{"gone", "relative"} {
		root, record, opts := recordedFixture(t)
		t.Chdir(root)
		_ = os.Mkdir("relative", 0o755)
		t.Setenv("TMPDIR", map[string]string{"gone": filepath.Join(root, "gone"), "relative": "relative"}[dir])
		_ = os.Mkdir("elsewhere", 0o755)
		res, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/sh", "-c", "exit 7"}, filepath.Join(root, "elsewhere"),
			filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts)
		if err != nil || Int(res["exit_code"], 0) != 7 {
			t.Fatalf("%s: %v %v", dir, res, err)
		}
		// A later ajx has only the record: the socket must lead to the owner.
		var rec ProcessRecord
		if err := readProcessJSON(record, &rec); err != nil || !filepath.IsAbs(rec.Socket) {
			t.Fatalf("%s: %+v %v", dir, rec, err)
		}
		workerLines.Delete(rec.Socket)
		launches.Delete(record)
		if err := StopRecordedProcess(record); err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		assertRecordedStopped(t, record)
	}
}

// The ajx that has the line is gone (`kill -9`, `--stages prepare,execute`) and
// the worker removed the folder of the socket: a later ajx reaches the owner all the same.
func TestTheSocketComesBackForALaterAjx(t *testing.T) {
	root, record, opts := recordedFixture(t)
	shared := filepath.Join(root, "tmp")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", shared)
	if _, err := RunStreaming(WithProcessRecord(context.Background(), record), []string{"/bin/sh", "-c", "sleep 600 & rm -rf " + shared},
		root, filepath.Join(root, "out"), filepath.Join(root, "err"), time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	rec, _ := readLaunch(record)
	lineTo(rec).conn.Close()
	workerLines.Delete(rec.Socket)
	launches.Delete(record)
	if err := StopRecordedProcess(record); err != nil {
		t.Fatal(err)
	}
	if want := runtime.GOOS == "linux"; RecordedFamilyEnded(record) != want {
		t.Fatalf("proof %v, want %v", !want, want)
	}
}

func TestAProcessIsKnownByItsStart(t *testing.T) {
	child := exec.Command("/bin/sleep", "600")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	since, at := ProcessStart(pid)
	const other = "another boot:1"
	if since == "" || time.Since(at).Abs() > 5*time.Second {
		t.Fatalf("child %q %s", since, at)
	}
	now, before := Now(), FormatTS(time.Now().Add(-time.Hour))
	if !SameProcess(pid, since, before) || SameProcess(pid, other, now) || !SameProcess(pid, "", now) || SameProcess(pid, "", before) {
		t.Fatal("told apart wrongly")
	}
	_ = child.Process.Kill()
	for i := 0; runtime.GOOS == "linux" && SameProcess(pid, since, now); i++ { // ended, not collected
		if i > 500 {
			t.Fatal("an ended process still counts")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = child.Wait()
	if SameProcess(pid, since, now) {
		t.Fatal("a collected process still counts")
	}
	past, far := int64(1)<<31, int64(1)<<62 // no constants: they do not fit an int of 32 bits
	if PidAlive(int(past)) || PidAlive(int(far)) {
		t.Fatal("a number that no system gives counts as alive")
	}
	// The owner's number belongs to a stranger: its whole group has ended.
	rec := ProcessRecord{PID: os.Getpid(), Started: other}
	if active, err := rec.active(); active || err != nil {
		t.Fatal(active, err)
	}
}

// The result was said before ajx, frozen until then, looks at the time limit.
func TestAResultThatWaitsOnTheLineCounts(t *testing.T) {
	for i := 0; i < 50; i++ {
		mine, its, err := socketPair()
		if err != nil {
			t.Fatal(err)
		}
		owner, err := net.FileConn(its)
		its.Close()
		if err != nil {
			t.Fatal(err)
		}
		rec := ProcessRecord{PID: 4711, Token: "t", Socket: filepath.Join(t.TempDir(), "control.sock")}
		_ = json.NewEncoder(owner).Encode(lineMessage{Result: &processResult{ExitCode: 7}})
		go func() {
			var asked map[string]string
			_ = json.NewDecoder(owner).Decode(&asked)
			_ = json.NewEncoder(owner).Encode(processReply{PID: 4711, N: asked["n"]})
		}()
		line := newWorkerLine(mine)
		workerLines.Store(rec.Socket, line)
		go line.read()
		result, ok := line.endedBefore(rec)
		workerLines.Delete(rec.Socket)
		mine.Close()
		owner.Close()
		if !ok || result.ExitCode != 7 {
			t.Fatalf("round %d: lost: %v %v", i, result, ok)
		}
	}
}
