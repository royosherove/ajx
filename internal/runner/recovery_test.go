package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// Run by a disposable child test process. Killing the coordinator must leave a
// durable launch identity that another coordinator can recover without replay.
// workerEnded: confirmed on Linux; elsewhere the system gives no proof and ajx says so.
func workerEnded(state M) bool {
	if runtime.GOOS == "linux" {
		return util.Get(state, "worker_cleanup", "confirmed") == true
	}
	return util.S(util.Get(state, "worker_cleanup", "status")) == util.WorkerUnproven
}

func TestCrashWorkerProcess(t *testing.T) {
	path := os.Getenv("AJX_TEST_CRASH_TRIAL")
	if path == "" {
		return
	}
	sp := loadSpec(t, path)
	if _, err := RunMatrix(context.Background(), sp, MatrixOpts{
		Stages: []string{"prepare", "execute"}, Log: func(string) {},
	}); err != nil {
		t.Fatal(err)
	}
}

func startCrashWorker(t *testing.T) (M, string, M) {
	t.Helper()
	root := resolvePath(t.TempDir())
	path := writeTrial(t, root, "[[verify]]\nname = \"made\"\ntype = \"file_exists\"\npath = \"made.txt\"\n",
		"[[cells]]\nid = \"f\"\nharness = \"fake-slow\"\n")
	sp := loadSpec(t, path)
	runDir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", "f-r1")
	record := filepath.Join(runDir, "execute.process.json")
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "-test.run=^TestCrashWorkerProcess$")
	cmd.Dir = root
	cmd.Env = []string{"HOME=" + root, "TMPDIR=" + root, "PATH=" + os.Getenv("PATH"), "AJX_TEST_CRASH_TRIAL=" + path}
	log, err := os.Create(filepath.Join(root, "coordinator.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
		if exists(record) {
			if err := util.StopRecordedProcess(record); err != nil {
				t.Errorf("owned worker cleanup: %v", err)
			}
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	var state M
	for {
		state = util.ReadMap(filepath.Join(runDir, "state.json"))
		workspace := util.S(util.Get(state, "paths", "workspace"))
		if workspace != "" && exists(filepath.Join(workspace, "child.pid")) &&
			len(util.ReadJSONL(filepath.Join(runDir, "execute.raw.jsonl"))) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker never became ready: %s", readFileQuiet(log.Name()))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	return sp, runDir, state
}

func TestCrashRecoveryStopsOriginalWorkerBeforeVerification(t *testing.T) {
	sp, runDir, before := startCrashWorker(t)
	record := util.ReadMap(filepath.Join(runDir, "execute.process.json"))
	owner := util.Int(record["pid"], 0)
	if active, err := util.ProcessGroupActive(owner); err != nil || !active {
		t.Fatalf("crash fixture has no live orphan: %v %v", active, err)
	}
	rawBefore := readFile(t, filepath.Join(runDir, "execute.raw.jsonl"))
	r := newRun(t, sp, nil)
	verified := false
	// The callback below forbids a second task invocation.
	r.Harness.(*fakeHarness).execErr = errors.New("task must not be replayed")
	r.Override["verify"] = func(r *Run) error {
		verified = true
		if active, err := util.ProcessGroupActive(owner); err != nil || active {
			t.Fatalf("verification raced the original worker: active=%v err=%v", active, err)
		}
		if !workerEnded(r.State) || util.Get(r.State, "execute", "reaped") != true {
			t.Fatal("verification preceded durable stop confirmation")
		}
		return r.stageVerify()
	}
	stubExtract(r)
	if _, err := r.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if !verified || r.Status("execute") != "interrupted" || r.Status("teardown") != "done" ||
		r.Status("archive") != "done" || util.Get(r.State, "teardown", "status") != "ok" {
		t.Fatalf("recovery statuses %v cleanup %v", statuses(r.State), r.State["worker_cleanup"])
	}
	if readFile(t, filepath.Join(runDir, "execute.raw.jsonl")) != rawBefore {
		t.Fatal("original raw evidence changed")
	}
	if !PyEqual(r.paths(), before["paths"]) || !exists(filepath.Join(runDir, "report.html")) {
		t.Fatal("original ownership or rendered artifacts missing")
	}
	// Idempotent resume and explicit replay refusal are different operations.
	if _, err := r.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	_, err := r.Go(context.Background(), []string{"execute"}, false)
	requireStageRefusal(t, err)
}

func TestStoppedOwnerRefusesRecoveryUntilItCanStopItsGroup(t *testing.T) {
	sp, runDir, _ := startCrashWorker(t)
	rec := util.ReadMap(filepath.Join(runDir, "execute.process.json"))
	owner, err := os.FindProcess(util.Int(rec["pid"], 0))
	if err != nil {
		t.Fatal(err)
	}
	// This is the fixture's live owner, not a PID obtained from an old run.
	if err := owner.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer owner.Signal(syscall.SIGCONT)
	r := newRun(t, sp, nil)
	r.Override["verify"] = func(*Run) error { t.Error("verified live worker"); return nil }
	_, err = r.Go(context.Background(), []string{"verify", "teardown", "archive"}, false)
	var recovery *ProcessRecoveryError
	if !errors.As(err, &recovery) || util.Get(r.State, "worker_cleanup", "confirmed") != false {
		t.Fatalf("want unconfirmed recovery, got %v state %v", err, r.State["worker_cleanup"])
	}
	if r.State["archived"] != nil || r.Status("execute") != "running" || r.Status("verify") != "" {
		t.Fatalf("unsafe progress: %v", statuses(r.State))
	}
	if err := owner.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	delete(r.Override, "verify")
	if _, err := r.Go(context.Background(), []string{"teardown", "archive"}, false); err != nil {
		t.Fatal(err)
	}
	if r.Status("archive") != "done" || !workerEnded(r.State) {
		t.Fatalf("retry did not finish cleanup: %v", statuses(r.State))
	}
}

func TestLegacyMissingIdentityNeverSignalsOrClaimsCleanup(t *testing.T) {
	root := resolvePath(t.TempDir())
	sp := loadSpec(t, writeTrial(t, root, "", ""))
	r := newRun(t, sp, nil)
	if _, err := r.Go(context.Background(), []string{"prepare"}, true); err != nil {
		t.Fatal(err)
	}
	unrelated := exec.Command("/bin/sleep", "60")
	unrelated.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unrelated.Process.Kill(); _ = unrelated.Wait() }()
	for _, pid := range []int{0, unrelated.Process.Pid} {
		r.State["execute"] = M{"pid": int64(pid), "started_at": util.Now(), "stop_reason": "running"}
		if err := r.mark("execute", "running", nil); err != nil {
			t.Fatal(err)
		}
		_, err := r.Go(context.Background(), []string{"verify", "teardown", "archive"}, false)
		var recovery *ProcessRecoveryError
		if !errors.As(err, &recovery) || util.Get(r.State, "worker_cleanup", "confirmed") != false {
			t.Fatalf("legacy pid %d incorrectly confirmed: %v", pid, err)
		}
		if !util.PidAlive(unrelated.Process.Pid) || r.State["archived"] != nil || r.Status("verify") != "" {
			t.Fatal("legacy recovery signaled a reused PID or progressed")
		}
	}
}

func TestNonemptyRunMissingStateCannotReexecute(t *testing.T) {
	root := resolvePath(t.TempDir())
	sp := loadSpec(t, writeTrial(t, root, "", ""))
	opts := MatrixOpts{Stages: []string{"prepare", "execute", "teardown"}, Log: func(string) {}}
	if _, err := RunMatrix(context.Background(), sp, opts); err != nil {
		t.Fatal(err)
	}
	out := util.S(util.Get(sp, "trial", "output_dir"))
	runDir := filepath.Join(out, "runs", "f-r1")
	statePath := filepath.Join(runDir, "state.json")
	meta := readFile(t, filepath.Join(out, "matrix-plan.json"))
	raw := readFile(t, filepath.Join(runDir, "execute.raw.jsonl"))
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := RunMatrix(context.Background(), sp, opts); err == nil || !strings.Contains(err.Error(), "state.json is missing") {
		t.Fatalf("missing state accepted: %v", err)
	}
	if exists(statePath) || readFile(t, filepath.Join(out, "matrix-plan.json")) != meta ||
		readFile(t, filepath.Join(runDir, "execute.raw.jsonl")) != raw {
		t.Fatal("refusal changed existing evidence")
	}
	if err := os.WriteFile(statePath, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRun(sp, util.Maps(sp["cells"])[0], 1, nil); err == nil {
		t.Fatal("null state accepted as an unstarted run")
	}
}

func TestChangedTaskContractsCannotRelabelExistingVerification(t *testing.T) {
	root := resolvePath(t.TempDir())
	body := `[[preflight]]
run = "true"
[[setup]]
run = "true"
[[verify]]
name = "made"
type = "file_exists"
path = "made.txt"
[[teardown]]
run = "true"
`
	sp := loadSpec(t, writeTrial(t, root, body, ""))
	opts := MatrixOpts{Stages: []string{"prepare", "execute", "verify", "teardown"}, Log: func(string) {}}
	if _, err := RunMatrix(context.Background(), sp, opts); err != nil {
		t.Fatal(err)
	}
	out := util.S(util.Get(sp, "trial", "output_dir"))
	files := []string{filepath.Join(out, "matrix-plan.json"), filepath.Join(out, "runs", "f-r1", "verify.json"),
		filepath.Join(out, "runs", "f-r1", "state.json"), filepath.Join(out, "runs", "f-r1", "execute.raw.jsonl")}
	before := make([]string, len(files))
	for i, file := range files {
		before[i] = readFile(t, file)
	}
	for _, changed := range []string{"verify", "setup", "preflight", "teardown"} {
		next := util.DeepCopy(sp).(M)
		command := util.Maps(next[changed])[0]
		if changed == "verify" {
			command["path"] = "always-missing"
		} else {
			command["run"] = "false"
		}
		if _, err := RunMatrix(context.Background(), next, opts); err == nil ||
			!strings.Contains(err.Error(), "inputs changed") {
			t.Fatalf("%s change accepted: %v", changed, err)
		}
		for i, file := range files {
			if readFile(t, file) != before[i] {
				t.Fatalf("%s changed evidence %s", changed, file)
			}
		}
	}
	_, err := RunMatrix(context.Background(), sp, MatrixOpts{Stages: []string{"execute"}, Log: func(string) {}})
	requireStageRefusal(t, err)
	for i, file := range files {
		if readFile(t, file) != before[i] {
			t.Fatalf("explicit replay refusal changed %s", file)
		}
	}
	next := util.DeepCopy(sp).(M)
	util.Map(next["trial"])["repetitions"] = int64(2)
	if _, err := RunMatrix(context.Background(), next, MatrixOpts{Log: func(string) {}, Stages: []string{"normalize"}}); err != nil {
		t.Fatalf("unchanged task with added repetition refused: %v", err)
	}
}

func TestFailedSetupRunsTeardownAndNeverReplaysSetup(t *testing.T) {
	for _, failCleanup := range []bool{false, true} {
		t.Run(fmt.Sprint("cleanup-fails-", failCleanup), func(t *testing.T) {
			root := resolvePath(t.TempDir())
			resource, count, allow := filepath.Join(root, "resource"), filepath.Join(root, "setup-count"), filepath.Join(root, "allow")
			setup := fmt.Sprintf(touched+"echo x >> %s; touch %s; exit 9", util.ShellQuote(count), util.ShellQuote(resource))
			teardown := "rm -f " + util.ShellQuote(resource)
			if failCleanup {
				teardown = "test -f " + util.ShellQuote(allow) + " && " + teardown
			}
			body := fmt.Sprintf("[[setup]]\nrun = %q\n[[teardown]]\nrun = %q\n", setup, teardown)
			sp := loadSpec(t, writeTrial(t, root, body, ""))
			r := newRun(t, sp, nil)
			if _, err := r.Go(context.Background(), nil, false); err != nil {
				t.Fatal(err)
			}
			if r.Status("prepare") != "error" || r.Status("execute") != "" || !r.setupStarted() {
				t.Fatalf("unexpected setup result: %v", statuses(r.State))
			}
			if failCleanup {
				if !exists(resource) || r.State["archived"] != nil || r.Status("archive") != "error" ||
					util.Get(r.State, "teardown", "status") == "ok" {
					t.Fatal("failed teardown claimed cleanup or discarded retry paths")
				}
				if err := os.WriteFile(allow, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			resumed := newRun(t, sp, nil)
			if _, err := resumed.Go(context.Background(), nil, false); err != nil {
				t.Fatal(err)
			}
			if exists(resource) || util.Get(resumed.State, "teardown", "status") != "ok" || !resumed.done("archive") {
				t.Fatalf("cleanup did not finish: %v", statuses(resumed.State))
			}
			if readFile(t, count) != "x\n" || resumed.Status("execute") != "" {
				t.Fatal("failed setup/task replayed")
			}
		})
	}
}

// One signal during the teardown that follows a failed setup: the cut teardown
// is named, copied credentials are not left behind, and a rerun repeats it.
func TestSignalDuringTeardownAfterFailedSetup(t *testing.T) {
	root := resolvePath(t.TempDir())
	started, fast := filepath.Join(root, "started"), filepath.Join(root, "fast")
	body := fmt.Sprintf("[[setup]]\nrun = \""+touched+"exit 9\"\n[[teardown]]\nrun = %q\n",
		"touch "+util.ShellQuote(started)+"; test -f "+util.ShellQuote(fast)+" || sleep 60")
	sp := loadSpec(t, writeTrial(t, root, body, ""))
	r := newRun(t, sp, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < 600 && !exists(started); i++ {
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("not an interruption: %v", err)
	}
	if r.Status("teardown") != "interrupted" || util.Get(r.State, "teardown", "status") != "unfinished" ||
		util.Get(r.State, "interruption_cleanup", "steps", "credentials", "status") != "done" {
		t.Fatalf("the cut cleanup is not on record: %v", r.State)
	}
	if err := os.WriteFile(fast, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again := newRun(t, sp, nil)
	if _, err := again.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if util.Get(again.State, "teardown", "status") != "ok" || !again.done("archive") || again.Status("execute") != "" {
		t.Fatalf("cleanup did not finish: %v", statuses(again.State))
	}
}

// A teardown asked for after a failed preflight does not answer for what a
// setup that runs later makes.
func TestTeardownBeforeSetupDoesNotAnswerForALaterSetup(t *testing.T) {
	root := resolvePath(t.TempDir())
	ready, made := filepath.Join(root, "ready"), filepath.Join(root, "made")
	body := fmt.Sprintf("[[preflight]]\nname = \"p\"\nrun = %q\n[[setup]]\nrun = %q\n[[teardown]]\nrun = %q\n",
		touched+"test -f "+util.ShellQuote(ready), touched+"touch "+util.ShellQuote(made)+"; exit 9", "rm -f "+util.ShellQuote(made))
	sp := loadSpec(t, writeTrial(t, root, body, ""))
	for step, stages := range [][]string{nil, {"teardown", "render"}, nil, nil} {
		run := newRun(t, sp, nil)
		if step == 1 {
			_, err := run.Go(context.Background(), stages, false)
			putBackAsPrinted(t, err)
		}
		if _, err := run.Go(context.Background(), stages, false); err != nil {
			t.Fatal(err)
		}
		if step == 2 {
			if util.Get(run.State, "teardown", "status") != "ok" {
				t.Fatal("a preflight that failed again dropped the record of the teardown")
			}
			if err := os.WriteFile(ready, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := newRun(t, sp, nil)
	if !r.setupStarted() || util.Get(r.State, "teardown", "status") != "ok" || exists(made) {
		t.Fatalf("setup's resource left: exists %v, %v", exists(made), statuses(r.State))
	}
}

// v1.2.3 keeps the mark, gives the attempt a new token and runs [[setup]]: that is not run a second time.
func TestThePreflightMarkOfAnOlderPrepareCountsForNothing(t *testing.T) {
	state := M{"preflight_made": true, "setup_started": true, "teardown": M{"status": "ok"}, "run_token": "a", "prepare_token": "a"}
	if !preflightGone(state) {
		t.Fatal("its own mark does not count")
	}
	if state["run_token"] = "b"; preflightGone(state) || !SetupMayHaveRun(M{"setup": []any{M{}}}, state) {
		t.Fatal("the attempt would run its setup again")
	}
}

// v1.2.3 was cut after this ajx had tried the attempt: what is on record of that try, a confirmed cleanup too, says nothing.
func TestAnOlderAjxCutWithASetupIsNotTakenForTheTryBefore(t *testing.T) {
	sp := loadSpec(t, writeTrial(t, resolvePath(t.TempDir()), "[[preflight]]\nrun = 'mkdir made-$AJX_RUN_TOKEN'\n[[setup]]\nrun = 'true'\n[[teardown]]\nrun = 'rmdir made-$AJX_RUN_TOKEN'\n", ""))
	cell := util.Maps(sp["cells"])[0]
	dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", util.S(cell["id"])+"-r1")
	state := M{"run_token": "b", "prepare_token": "a", "setup_started": false, "owned_paths": []any{}, "paths": M{}, "teardown": M{"status": "ok"},
		"stages": M{"prepare": M{"status": "interrupted", "at": "2026-12-01T10:00:05.000Z"}, "teardown": M{"status": "done", "at": "2026-12-01T10:00:01.000Z"}}}
	if err := errors.Join(os.MkdirAll(dir, 0o700), util.WriteJSON(filepath.Join(dir, "state.json"), state)); err != nil {
		t.Fatal(err)
	}
	if run := newRun(t, sp, nil); run.State["teardown"] != nil || run.whyNotStarted() == "" {
		t.Fatalf("%v", run.State)
	}
}

// What a [[preflight]] made under its run token is cleaned up under that token before the attempt is prepared
// again with another one. A [[preflight]] that only looks starts no [[teardown]].
func TestAFailedPreflightIsCleanedUpUnderItsOwnToken(t *testing.T) {
	for name, c := range map[string]struct{ preflight, runs string }{ // runs: the teardowns after each run
		"it makes something":          {`touch "ROOT/made/$AJX_RUN_TOKEN"; test -f ROOT/ready`, "1 2"},
		"a script of it does":         {`sh "$AJX_TRIAL_DIR/pre.sh"`, "1 2"},
		"behind a variable":           {`D="$AJX_TRIAL_DIR"; sh "$D/pre.sh"`, "1 2"},
		"an earlier one made it":      {"touch \"ROOT/made/$AJX_RUN_TOKEN\"'\n[[preflight]]\nrun = 'test -f ROOT/ready", "1 2"},
		"it only looks":               {`test -f ROOT/ready`, "0 1"},
		"its cleanup fails once":      {`touch "ROOT/made/$AJX_RUN_TOKEN"; test -f ROOT/ready || { touch ROOT/stuck; false; }`, "0 1 2"},
		"the one that makes is later": {"test -f ROOT/ready'\n[[preflight]]\nrun = 'touch \"ROOT/made/$AJX_RUN_TOKEN\"", "0 1"},
	} {
		t.Run(name, func(t *testing.T) {
			root := resolvePath(t.TempDir())
			at := func(text string) string { return strings.ReplaceAll(text, "ROOT", root) }
			if err := errors.Join(os.Mkdir(at("ROOT/made"), 0o700), os.WriteFile(at("ROOT/pre.sh"), []byte(at("touch \"ROOT/made/$AJX_RUN_TOKEN\"; test -f ROOT/ready\n")), 0o600)); err != nil {
				t.Fatal(err)
			}
			sp := loadSpec(t, writeTrial(t, root, at("[[preflight]]\nrun = '"+c.preflight+"'\n[[teardown]]\n"+
				"run = 'if test -f ROOT/stuck; then exit 1; fi; rm -f \"ROOT/made/$AJX_RUN_TOKEN\"; echo x >> ROOT/cleaned'\n"), ""))
			want := strings.Fields(c.runs)
			for i, cleaned := range want {
				run := newRun(t, sp, nil)
				stubExtract(run)
				if _, err := run.Go(context.Background(), nil, false); err != nil {
					t.Fatal(err)
				}
				left, _ := os.ReadDir(at("ROOT/made"))
				did, _ := os.ReadFile(at("ROOT/cleaned"))
				confirmed := util.Get(run.State, "teardown", "status") == "ok"
				if got := fmt.Sprint(strings.Count(string(did), "x")); got != cleaned || len(left) > 0 && confirmed || len(left) > 0 != (len(want) == 3 && i == 0) {
					t.Fatalf("run %d: %s cleanups, want %s; left %v, confirmed %v", i+1, got, cleaned, left, confirmed)
				}
				if waits := WhyNotStarted(sp, run.Cell, 1); (waits != nil) != (len(left) > 0) || waits != nil && !strings.Contains(waits.Text(), "does not start yet") {
					t.Fatalf("run %d: %v", i+1, waits)
				}
				if ran := run.Status("execute") != ""; ran != (i == len(want)-1) {
					t.Fatalf("run %d: worker started: %v", i+1, ran)
				}
				_ = errors.Join(os.Remove(at("ROOT/stuck")), os.WriteFile(at("ROOT/ready"), nil, 0o600))
			}
		})
	}
}

// v1.2.3 forgot the token under which a failed [[preflight]] had made something when it prepared the attempt again.
// It is on record until then, so that cleanup comes first.
func TestWhatAFailedPreflightOfAnOlderAjxMadeIsCleanedUpFirst(t *testing.T) {
	const makes, looks = "mkdir made-$AJX_RUN_TOKEN", "test -f ready"
	at := func(second int) string { return fmt.Sprintf("2026-12-01T10:00:%02d.000Z", second) }
	for name, c := range map[string]struct {
		prepare, ran, now string // its status, the command on record, the command in the trial file
		cleaned           int    // when a [[teardown]] ended well; 0: never
		owed              bool
	}{
		"preflight a failed":                         {"error", makes, makes, 0, true},
		"preflight a failed, another command by now": {"error", makes, looks, 0, true},
		"cut":                                       {"interrupted", "", makes, 0, true},
		"killed":                                    {"running", "", makes, 0, true},
		"preflight a failed, cleaned up before":     {"error", makes, makes, 1, true},
		"preflight a failed, cleaned up since":      {"error", makes, makes, 9, false},
		"it only looks":                             {"error", looks, looks, 0, false},
		"it failed before any [[preflight]]":        {"error", "", makes, 0, false},
		"no agent program, after a try that failed": {"error", makes, makes, 0, true},
		"prepared":                                  {"done", makes, makes, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			sp := loadSpec(t, writeTrial(t, resolvePath(t.TempDir()), "[[preflight]]\nrun = '"+c.now+"'\n[[teardown]]\nrun = 'rmdir made-$AJX_RUN_TOKEN'\n", ""))
			state := M{"run_token": "0ldt0ken", "prepare_token": "of a try of this ajx before", "setup_started": false, "owned_paths": []any{}, "paths": M{}, "stages": M{"prepare": M{"status": c.prepare, "at": at(5), "error": "RuntimeError: " + name}}}
			if c.cleaned > 0 {
				state["teardown"] = M{"status": "ok"}
				state["stages"].(M)["teardown"] = M{"status": "done", "at": at(c.cleaned)}
			}
			cell := util.Maps(sp["cells"])[0]
			dir := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), "runs", util.S(cell["id"])+"-r1")
			err := errors.Join(os.MkdirAll(dir, 0o700), util.WriteJSON(filepath.Join(dir, "state.json"), state))
			if c.ran != "" {
				err = errors.Join(err, util.WriteJSON(filepath.Join(dir, "preflight.json"), []any{M{"cmd": c.ran, "passed": false}}))
			}
			if err != nil {
				t.Fatal(err)
			}
			waits := WhyNotStarted(sp, cell, 1)
			if owed := waits != nil && strings.Contains(waits.Text(), "does not start yet") && strings.Contains(waits.Text(), "under the token 0ldt0ken"); owed != c.owed {
				t.Fatalf("owed %v: %+v", owed, waits)
			}
			if run := newRun(t, sp, nil); c.owed && (run.detectInterrupted() != nil || !strings.Contains(run.whyNotStarted(), "[[preflight]] that uses")) {
				t.Fatalf("the mark is lost: %v", run.State)
			}
		})
	}
}
