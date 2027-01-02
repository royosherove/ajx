package runner

// A copied, cloned or renamed trial folder holds a state that names folders, a
// worker and resources by full paths. They stay with the folder the attempt was
// made in. skills/ajx/tests/test_place.py has the same cases for the Python twin.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

var finishStages = []string{"verify", "teardown", "archive"}

const placeRun = "ajx-reports/p/t/runs/s-r1"

// placeTrial makes <tmp>/first with a check that notes where it ran, a setup and a teardown.
func placeTrial(t *testing.T, extra string) (tmp, path string) {
	t.Helper()
	tmp = resolvePath(t.TempDir())
	if err := os.Mkdir(filepath.Join(tmp, "first"), 0o755); err != nil {
		t.Fatal(err)
	}
	path = archiveTrial(t, filepath.Join(tmp, "first"), filepath.Join(tmp, "ws"), "echo top > top.txt")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("[[verify]]\nname = \"top\"\nrun = \"pwd >> " + tmp + "/checked; grep -q top top.txt\"\n" + extra); err != nil {
		t.Fatal(err)
	}
	return tmp, path
}

func copyFolder(t *testing.T, from, to string) {
	t.Helper()
	if err := copyTreeLinks(from, to); err != nil {
		t.Fatal(err)
	}
}

func matrixError(t *testing.T, path string, o MatrixOpts) error {
	t.Helper()
	sp, err := spec.Load(path, spec.LoadOpts{CleanupOnly: CleanupOnly(o.Stages)})
	if err != nil {
		return err
	}
	o.Log = func(string) {}
	_, err = RunMatrix(context.Background(), sp, o)
	return err
}

// putBackAsPrinted runs the command that ajx names instead of running an owed command of the trial in the reports.
func putBackAsPrinted(t *testing.T, err error) {
	t.Helper()
	wantRefusal(t, err, "mkdir -m 700 ")
	for _, line := range strings.Split(err.Error(), "\n") {
		if strings.HasPrefix(line, "  ") {
			if said, err := exec.Command("/bin/sh", "-c", line).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", line, err, said)
			}
		}
	}
}

func wantRefusal(t *testing.T, err error, words string) {
	t.Helper()
	if err == nil || !spec.IsError(err) || !strings.Contains(err.Error(), words) {
		t.Fatalf("want a refusal with %q, got %v", words, err)
	}
}

func TestACopyNeverTakesWhatBelongsToTheFirstFolder(t *testing.T) {
	finish := map[string][]string{"kept": {"archive"}, "executed": {"verify", "teardown", "archive"},
		"prepared": {"execute", "verify", "teardown", "archive"}}
	for name, o := range map[string]MatrixOpts{
		"kept":     {Stages: archiveStages, KeepWorkspace: true},
		"executed": {Stages: []string{"prepare", "execute"}},
		"prepared": {Stages: []string{"prepare"}},
	} {
		for _, older := range []bool{false, true} { // older: a state of an ajx that did not record the place
			tmp, path := placeTrial(t, "[[setup]]\nrun = \"echo x > ../../resource\"\n[[teardown]]\nrun = \"rm ../../resource\"\n")
			if err := matrixError(t, path, o); err != nil {
				t.Fatal(name, err)
			}
			if older {
				file := filepath.Join(tmp, "first", placeRun, "state.json")
				state := readMapT(t, file)
				delete(state, "place")
				if err := util.WriteJSON(file, state); err != nil {
					t.Fatal(err)
				}
			}
			second := filepath.Join(tmp, "second")
			copyFolder(t, filepath.Join(tmp, "first"), second)
			resource := exists(filepath.Join(tmp, "resource"))
			for _, stages := range [][]string{nil, {"verify"}, {"archive"}, {"teardown"}} {
				err := matrixError(t, filepath.Join(second, "trial.toml"), MatrixOpts{Stages: stages})
				if err == nil || !spec.IsError(err) || !strings.Contains(err.Error(), filepath.Join(tmp, "first")) {
					t.Fatalf("%s (older %v): stages %v in the copy: %v", name, older, stages, err)
				}
			}
			if len(dirEntries(t, filepath.Join(tmp, "ws"))) == 0 || exists(filepath.Join(tmp, "resource")) != resource {
				t.Fatalf("%s: the copy took the first folder's workspace or resource", name)
			}
			goMatrix(t, path, finish[name])
			if out := readMapT(t, filepath.Join(tmp, "first", placeRun, "verify.json"))["outcome"]; out != "succeeded" {
				t.Fatalf("%s: the first folder's own run: %v", name, out)
			}
			if !exists(filepath.Join(tmp, "first", placeRun, "workspace", "top.txt")) || exists(filepath.Join(tmp, "resource")) {
				t.Fatalf("%s: the first folder did not finish its attempt", name)
			}
		}
	}
}

func TestOwedChecksAfterACopyOrARename(t *testing.T) {
	// A check with a verdict is not asked again after the attempt ended. This one could not sign in at first.
	tmp, path := placeTrial(t, "")
	signIn := filepath.Join(tmp, "signed-in")
	text := strings.Replace(readFile(t, path), "; grep -q top", "; test -e "+signIn+" || { echo ExpiredToken >&2; exit 254; }; grep -q top", 1)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, archiveStages)
	if err := os.WriteFile(signIn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	copyFolder(t, filepath.Join(tmp, "first"), filepath.Join(tmp, "second"))
	if err := os.Rename(filepath.Join(tmp, "first"), filepath.Join(tmp, "renamed")); err != nil {
		t.Fatal(err)
	}
	// A folder of the old name with other files: nobody may look there.
	copyFolder(t, filepath.Join(tmp, "second"), filepath.Join(tmp, "first"))
	if err := os.WriteFile(filepath.Join(tmp, "first", placeRun, "workspace", "top.txt"), []byte("wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(tmp, "checked"))
	verify := MatrixOpts{Stages: []string{"verify", "render"}}
	wantRefusal(t, matrixError(t, filepath.Join(tmp, "second", "trial.toml"), verify), "the first place of the files belongs to the folder it was copied from")
	renamed := filepath.Join(tmp, "renamed")
	putBackAsPrinted(t, matrixError(t, filepath.Join(renamed, "trial.toml"), verify))
	goMatrix(t, filepath.Join(renamed, "trial.toml"), verify.Stages)
	if out := readMapT(t, filepath.Join(renamed, placeRun, "verify.json"))["outcome"]; out != "succeeded" {
		t.Fatal(out)
	}
	if ran := strings.TrimSpace(readFile(t, filepath.Join(tmp, "checked"))); ran != util.S(util.Get(readMapT(t, filepath.Join(renamed, placeRun, "state.json")), "paths", "workspace")) {
		t.Fatalf("the check ran in %s", ran)
	}
	// The copy's teardown would remove what the first folder's setup made; the renamed folder is that folder.
	wantRefusal(t, matrixError(t, filepath.Join(tmp, "second", "trial.toml"), MatrixOpts{Stages: []string{"teardown"}}), "Use that folder")
	if err := matrixError(t, filepath.Join(tmp, "renamed", "trial.toml"), MatrixOpts{Stages: []string{"teardown"}}); err != nil {
		t.Fatal(err)
	}
	// A clone whose ignore rules left the worker's files out has nothing to check.
	for _, name := range []string{"workspace", "verify.json"} {
		if err := os.RemoveAll(filepath.Join(tmp, "second", placeRun, name)); err != nil {
			t.Fatal(err)
		}
	}
	wantRefusal(t, matrixError(t, filepath.Join(tmp, "second", "trial.toml"), MatrixOpts{Stages: []string{"verify"}}), "are not in this folder")
}

func TestARenamedTrialFinishesItsOwnAttempt(t *testing.T) {
	stages := MatrixOpts{Stages: []string{"prepare", "execute"}}
	tmp, path := placeTrial(t, "")
	if err := matrixError(t, path, stages); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(tmp, "first"), filepath.Join(tmp, "renamed")); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, filepath.Join(tmp, "renamed", "trial.toml"), finishStages)
	if out := readMapT(t, filepath.Join(tmp, "renamed", placeRun, "verify.json"))["outcome"]; out != "succeeded" {
		t.Fatal(out)
	}

	// With the workspaces inside the trial folder the recorded path moved away, or leads into a copy of the old name.
	tmp, path = placeTrial(t, "")
	text := strings.ReplaceAll(readFile(t, path), filepath.Join(tmp, "ws"), filepath.Join(tmp, "first", "ws"))
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := matrixError(t, path, stages); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(tmp, "renamed")
	if err := os.Rename(filepath.Join(tmp, "first"), renamed); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, matrixError(t, filepath.Join(renamed, "trial.toml"), MatrixOpts{}), "Move the folder back")
	copyFolder(t, renamed, filepath.Join(tmp, "first"))
	wantRefusal(t, matrixError(t, filepath.Join(renamed, "trial.toml"), MatrixOpts{}), "There is a new folder at the old path")
	if err := os.RemoveAll(filepath.Join(tmp, "first")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(renamed, filepath.Join(tmp, "first")); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, finishStages)
	if out := readMapT(t, filepath.Join(tmp, "first", placeRun, "verify.json"))["outcome"]; out != "succeeded" {
		t.Fatal(out)
	}
}

// Moved to another disk, or put back from a backup: only a person can say that no other folder is left.
func TestAPersonCanSayThatACopyTookThePlace(t *testing.T) {
	tmp, path := placeTrial(t, "")
	if err := matrixError(t, path, MatrixOpts{Stages: []string{"prepare", "execute"}}); err != nil {
		t.Fatal(err)
	}
	copyFolder(t, filepath.Join(tmp, "first"), filepath.Join(tmp, "second"))
	if err := os.Rename(filepath.Join(tmp, "first"), filepath.Join(tmp, "backup")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(tmp, "second"), filepath.Join(tmp, "first")); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, matrixError(t, path, MatrixOpts{}), "in another folder that was at this path")
	if err := os.RemoveAll(filepath.Join(tmp, "backup")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(tmp, "first", placeRun, "state.json")
	state := readMapT(t, file)
	state["place"] = "here"
	if err := util.WriteJSON(file, state); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, finishStages)
	if out := readMapT(t, filepath.Join(tmp, "first", placeRun, "verify.json"))["outcome"]; out != "succeeded" {
		t.Fatal(out)
	}
}

// The .lock goes with a report folder that is removed during a run.
func TestASecondRunIsRefusedAfterTheOutputFolderWasRemoved(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	first, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := LockError(out); err == nil {
		t.Fatal("doctor would call the folder free")
	}
	second, err := AcquireMatrixLock(out)
	if err == nil {
		second.Close()
		t.Fatal("a second run was let in beside the first")
	}
	if !strings.Contains(err.Error(), "removed") || exists(filepath.Join(out, ".lock")) {
		t.Fatalf("%v; .lock left: %v", err, exists(filepath.Join(out, ".lock")))
	}
	_ = first.Close() // its .lock is gone: that is an error, and the second lock goes all the same
	third, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
	if exists(besidePath(resolvePath(out))) {
		t.Fatal("a file was left in the temporary folder")
	}
}

// A .lock that came along in a copy names a run that is not at work here.
func TestTheLockInACopyHoldsNobodyUp(t *testing.T) {
	tmp := t.TempDir()
	first, err := AcquireMatrixLock(filepath.Join(tmp, "first"))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	copyFolder(t, filepath.Join(tmp, "first"), filepath.Join(tmp, "second"))
	if err := LockError(filepath.Join(tmp, "second")); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireMatrixLock(filepath.Join(tmp, "second"))
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

// The report folder, and the launch record in it, go during a run (`git clean
// -fdx`, a rename): a stop and the time limit still end the worker, and nothing
// is called confirmed that was not seen.
func TestAWorkerIsEndedAfterItsRecordsWereRemoved(t *testing.T) {
	for _, limit := range []bool{false, true} {
		tmp := resolvePath(t.TempDir())
		path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), "echo $$ > "+tmp+"/pid.tmp; mv "+tmp+"/pid.tmp "+tmp+"/pid; sleep 50")
		if limit {
			text := strings.Replace(readFile(t, path), "timeout_seconds = 30", "timeout_seconds = 3", 1)
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		go func() {
			for !exists(filepath.Join(tmp, "pid")) {
				time.Sleep(10 * time.Millisecond)
			}
			// Renamed first: the run writes on while the folder is taken away.
			_ = os.Rename(filepath.Join(tmp, "ajx-reports"), filepath.Join(tmp, "gone"))
			if !limit {
				stop()
			}
		}()
		sp := loadSpec(t, path)
		_, err := RunMatrix(ctx, sp, MatrixOpts{Stages: archiveStages, Log: func(string) {}})
		if limit != (err == nil) {
			t.Fatal(err)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(tmp, "pid"))))
		if pid < 2 || PidAlive(pid) {
			t.Fatalf("limit %v: the worker (pid %d) runs on", limit, pid)
		}
		state := readMapT(t, filepath.Join(tmp, placeRun, "state.json"))
		if status := util.Get(state, "worker_cleanup", "status"); status != "stopped" && status != util.WorkerUnproven {
			t.Fatalf("limit %v: %v", limit, state["worker_cleanup"])
		}
	}
}

// What lies under the second lock's name in /tmp may be anybody's: a pipe must
// not hang status, and a file that a killed run left names no live run.
func TestTheSecondLockIsBelievedOnlyWhileItIsHeld(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	path := besidePath(resolvePath(out))
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := os.WriteFile(path, []byte(`{"pid": 1, "host": "`+hostname()+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LockError(out); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LockError(out); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

// `cp -r out bak; rm -rf out; mv bak out` during a run: the .lock there is a copy,
// but the run goes on and is still named.
func TestARunIsNamedWhenItsFolderWasReplacedByACopy(t *testing.T) {
	tmp := t.TempDir()
	out := filepath.Join(tmp, "out")
	l, err := AcquireMatrixLock(out)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	copyFolder(t, out, filepath.Join(tmp, "bak"))
	if record, _ := LockRecord(filepath.Join(tmp, "bak")); record != nil {
		t.Fatal(record)
	}
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(tmp, "bak"), out); err != nil {
		t.Fatal(err)
	}
	if record, _ := LockRecord(out); util.Int(record["pid"], 0) != os.Getpid() || LockError(out) == nil {
		t.Fatalf("the live run is not named: %v", record)
	}
}

// A link on the way to the output folder is removed or changed during a run: the
// next start comes to another folder, whose .lock is free.
func TestASecondRunIsRefusedAfterALinkToTheOutputFolderWasChanged(t *testing.T) {
	link := func(t *testing.T, target, name string) {
		t.Helper()
		_ = os.RemoveAll(name)
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range map[string]func(t *testing.T, tmp string){
		"removed":   func(t *testing.T, tmp string) { _ = os.Remove(filepath.Join(tmp, "t", "reports")) },
		"elsewhere": func(t *testing.T, tmp string) { link(t, "../other", filepath.Join(tmp, "t", "reports")) },
		"real folder": func(t *testing.T, tmp string) {
			link(t, "x", filepath.Join(tmp, "t", "reports"))
			_ = os.Remove(filepath.Join(tmp, "t", "reports"))
			_ = os.MkdirAll(filepath.Join(tmp, "t", "reports", "p"), 0o755)
		},
		"in a chain": func(t *testing.T, tmp string) { link(t, "other", filepath.Join(tmp, "middle")) },
		"to itself":  func(t *testing.T, tmp string) { link(t, "reports", filepath.Join(tmp, "t", "reports")) },
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			for _, dir := range []string{"t", "real", "other"} {
				if err := os.Mkdir(filepath.Join(tmp, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			link(t, "real", filepath.Join(tmp, "middle"))
			link(t, "../middle", filepath.Join(tmp, "t", "reports"))
			written := filepath.Join(tmp, "t", "reports", "p")
			named := spec.OutputName(filepath.Join(tmp, "t", "trial.toml"), written)
			first, err := AcquireMatrixLock(resolvePath(written), named)
			if err != nil {
				t.Fatal(err)
			}
			was := first.output
			change(t, tmp)
			now := resolvePath(written)
			if now == was {
				t.Fatal("the link still leads to the first folder")
			}
			if record, _ := LockRecord(now, named); util.Int(record["pid"], 0) != os.Getpid() || record["output"] != was {
				t.Fatalf("the live run is not named: %v", record)
			}
			second, err := AcquireMatrixLock(now, named)
			if err == nil {
				second.Close()
				t.Fatal("a second run was let in beside the first")
			}
			if text := err.Error(); !strings.Contains(text, was) || !strings.Contains(text, "link") || LockError(now, named) == nil {
				t.Fatal(text)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			if name != "to itself" {
				if second, err = AcquireMatrixLock(now, named); err != nil {
					t.Fatal(err)
				}
				if err := second.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range outputNames(now, []string{named}) {
				if exists(besidePath(path)) {
					t.Fatal("a file was left in the temporary folder for " + path)
				}
			}
		})
	}
}

// Two trials write by one link. When it is changed, the second one comes to a
// folder of its own. It is not held up, and never shown the run of the first,
// which its page could stop. (A copy of a trial shares such a link too.)
func TestALinkThatTwoTrialsShareHoldsNobodyUp(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	link := filepath.Join(tmp, "current")
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(tmp, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a, b := spec.OutputName("/a/trial.toml", link), spec.OutputName("/b/trial.toml", link)
	if err := os.Symlink("one", link); err != nil {
		t.Fatal(err)
	}
	first, err := AcquireMatrixLock(resolvePath(link), a)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_ = os.Remove(link)
	if err := os.Symlink("two", link); err != nil {
		t.Fatal(err)
	}
	if record, _ := LockRecord(resolvePath(link), b); record != nil {
		t.Fatalf("the second trial is shown the run of the first: %v", record)
	}
	second, err := AcquireMatrixLock(resolvePath(link), b)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

// `ajx status <folder>` knows no trial, so it has no second name to ask by. All
// that have none must not share one lock: each was told of the others' runs.
func TestWithoutATrialsNameOnlyTheFolderCounts(t *testing.T) {
	was := besideDir
	besideDir = t.TempDir() // the runs of other tests on this machine are not asked about
	t.Cleanup(func() { besideDir = was })
	tmp := resolvePath(t.TempDir())
	one, two := filepath.Join(tmp, "one"), filepath.Join(tmp, "two")
	first, err := AcquireMatrixLock(one, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if record, _ := LockRecord(two, ""); record != nil {
		t.Errorf("the run of another folder is shown: %v", record)
	}
	if err := LockError(two, ""); err != nil {
		t.Errorf("a start would be refused: %v", err)
	}
	if second, err := AcquireMatrixLock(two, ""); err != nil {
		t.Errorf("a start was refused: %v", err)
	} else {
		second.Close()
	}
	if err := os.RemoveAll(one); err != nil {
		t.Fatal(err)
	}
	if record, _ := LockRecord(one, ""); record == nil || LockError(one, "") == nil {
		t.Error("the folder's own run is no longer found after the folder was removed")
	}
}

// The path as written goes from the trial file to the lock, and a refused start
// makes no folder where the link was.
func TestARunIsRefusedAfterItsReportsLinkWasRemoved(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	path := archiveTrial(t, tmp, filepath.Join(tmp, "ws"), "true")
	link := filepath.Join(tmp, "ajx-reports")
	if err := os.Mkdir(filepath.Join(tmp, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", link); err != nil {
		t.Fatal(err)
	}
	sp := loadSpec(t, path)
	l, err := AcquireMatrixLock(util.S(util.Get(sp, "trial", "output_dir")), util.S(sp["_output_name"]))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	_, err = RunMatrix(context.Background(), loadSpec(t, path), MatrixOpts{Stages: archiveStages, Log: func(string) {}})
	if err == nil || !strings.Contains(err.Error(), "a link that led there") || lexists(link) {
		t.Fatalf("%v; a folder was made: %v", err, lexists(link))
	}
}

// The folder that a changed link leads to holds the lock of a run that was
// killed, and another program has its number now. That record names nobody: the
// run to name is the one that goes on in the first folder.
func TestAStaleLockBehindAChangedLinkDoesNotHideTheRun(t *testing.T) {
	tmp := resolvePath(t.TempDir())
	link, other := filepath.Join(tmp, "reports"), filepath.Join(tmp, "two")
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(tmp, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("one", link); err != nil {
		t.Fatal(err)
	}
	stranger := exec.Command("sleep", "60")
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()
	stale, err := util.MarshalIndent(M{"pid": stranger.Process.Pid, "started": "another start", "host": hostname(), "at": util.Now(), "owner_token": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, ".lock"), stale, 0o644); err != nil {
		t.Fatal(err)
	}
	named := spec.OutputName(filepath.Join(tmp, "trial.toml"), link)
	first, err := AcquireMatrixLock(resolvePath(link), named)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_ = os.Remove(link)
	if err := os.Symlink("two", link); err != nil {
		t.Fatal(err)
	}
	record, _ := LockRecord(other, named)
	if util.Int(record["pid"], 0) != os.Getpid() || record["output"] != first.output || !RecordRuns(record) {
		t.Fatalf("the live run is not named: %v", record)
	}
	why := LockError(other, named)
	if why == nil || !strings.Contains(why.Error(), "in "+first.output+": a link") {
		t.Fatal(why)
	}
	if second, err := AcquireMatrixLock(other, named); err == nil {
		second.Close()
		t.Fatal("a second run was let in beside the first")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireMatrixLock(other, named)
	if err != nil {
		t.Fatalf("the number of another program holds the trial up: %v", err)
	}
	second.Close()
}

// A run is found by its trial file alone, whatever output folder it works in. A start in another folder is told of it, and is
// refused only when the reports of that run went. A copy of the trial, and an ended run, say nothing.
func TestASecondRunOfATrialIsToldOrRefused(t *testing.T) {
	was := besideDir
	besideDir = t.TempDir()
	t.Cleanup(func() { besideDir = was })
	tmp := resolvePath(t.TempDir())
	trial, one, two := filepath.Join(tmp, "a trial.toml"), filepath.Join(tmp, "one"), filepath.Join(tmp, "two")
	for _, path := range []string{trial, filepath.Join(tmp, "a trial-2.toml")} { // the second name is taken
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names := func(out string) string { return spec.OutputName(trial, out) }
	first, err := AcquireMatrixLock(one, names(one))
	if err != nil {
		t.Fatal(err)
	}
	path, _ := trialPath([]string{names(one)})
	files, _ := filepath.Glob(path + "*")
	if len(files) != 1 {
		t.Fatal(files)
	}
	if len(TrialRuns(two, names(two))) != 0 {
		t.Fatal("a process is told of itself")
	}
	record := util.ReadMap(files[0])
	record["pid"], record["started"] = int64(os.Getppid()), "then" // as if another process held it
	for _, file := range []string{files[0], filepath.Join(one, ".lock")} {
		if err := util.WriteJSON(file, record); err != nil {
			t.Fatal(err)
		}
	}
	// WriteJSON put a new file there: hold that one.
	held, err := lockBesideAs(one, files[0], "")
	if err != nil || held == nil {
		t.Fatal(err)
	}
	defer besideLocks{*held}.release()
	if err := os.WriteFile(files[0], []byte(util.PyJSON(record)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, out, named string }{
		{"the same folder", one, names(one)}, {"no trial", two, ""},
		{"a copy of the trial", two, spec.OutputName(filepath.Join(tmp, "copy", "a trial.toml"), two)},
	} {
		if refused, note := SecondRun(c.out, c.named); refused != nil || note != "" {
			t.Errorf("%s: %v %q", c.name, refused, note)
		}
	}
	if refused, note := SecondRun(two, names(two)); refused != nil || !strings.HasPrefix(note, "NOTE another ajx (pid "+fmt.Sprint(os.Getppid())+") is at work on this trial since ") ||
		!strings.HasSuffix(note, ", in "+one+". This is a second run beside it") {
		t.Errorf("both folders are whole: %v %q", refused, note)
	}
	if err := os.RemoveAll(one); err != nil {
		t.Fatal(err)
	}
	refused, _ := SecondRun(two, names(two))
	var locked *LockedError
	if !errors.As(refused, &locked) || !strings.Contains(locked.Msg, "Stop it with `kill "+fmt.Sprint(os.Getppid())+"`, or wait.") ||
		!strings.Contains(locked.Msg, "`cp '"+trial+"' '"+filepath.Join(tmp, "a trial-3.toml")+"'`") {
		t.Errorf("its reports are gone: %v", refused)
	}
	_ = held.file.Close() // killed: the file stays, and nobody holds it
	if refused, note := SecondRun(two, names(two)); refused != nil || note != "" {
		t.Errorf("a killed run: %v %q", refused, note)
	}
	first.Close()
	besideDir = filepath.Join(tmp, "not there") // or one that cannot be written
	l, err := AcquireMatrixLock(two, names(two))
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}
