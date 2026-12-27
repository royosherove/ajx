package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

const boxName = "ajx-synthetic"

// boxRunner is the local environment runner seen as a container backend: the
// stop of its workers is confirmed, and Release answers with releaseResult.
type boxRunner struct{ *spyRunner }

func (b *boxRunner) Abort(*plugin.Ctx) M {
	return M{"status": "workers_stopped", "confirmed": true, "backend": "container"}
}

// inBox makes an attempt of a local environment profile a container attempt.
func inBox(t *testing.T, r *Run, release M) (*spyRunner, *[]string) {
	t.Helper()
	s := spy(t, r)
	s.releaseResult = release
	r.Runner = &boxRunner{s}
	r.EnvironmentProfile = util.Copy(r.EnvironmentProfile)
	r.EnvironmentProfile["backend"] = "container"
	if environment := util.Map(r.State["environment"]); environment != nil {
		environment["name"] = boxName
	}
	logs := &[]string{}
	r.Log = func(m string) { *logs = append(*logs, m) }
	return s, logs
}

// cutTeardown interrupts the run when its [[teardown]] command starts.
func cutTeardown(t *testing.T, r *Run, cancel context.CancelFunc) {
	commandHook = func(r *Run, cmd M) error {
		if r.Status("teardown") != "running" {
			return nil
		}
		commandHook = nil
		util.Map(r.State["environment"])["name"] = boxName
		cancel()
		return util.ErrInterrupted
	}
	t.Cleanup(func() { commandHook = nil })
}

var (
	boxRemoved = M{"status": "released", "confirmed": true, "backend": "container"}
	boxKept    = M{"status": "failed", "confirmed": false, "backend": "container", "error": "Docker container unavailable"}
)

// H70: one Ctrl-C during a [[teardown]] in a container removes that container.
func TestTeardownCutByAnInterruptRemovesItsContainer(t *testing.T) {
	_, r, _ := copiedAuthRun(t, resolvePath(t.TempDir()))
	s, logs := inBox(t, r, boxRemoved)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cutTeardown(t, r, cancel)
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if s.releases != 1 || !r.done("release") || !r.done("archive") || !cleanupConfirmed(r.State) {
		t.Fatalf("releases=%d %v %v", s.releases, statuses(r.State), r.State["environment_cleanup"])
	}
	if r.Status("teardown") != "interrupted" || util.Get(r.State, "teardown", "status") != "unfinished" ||
		util.Get(r.State, "environment_cleanup", "teardown_repeatable") != false {
		t.Fatalf("a cut teardown must not read as clean: %v %v", r.State["teardown"], r.State["environment_cleanup"])
	}
	if text := strings.Join(*logs, "\n"); !strings.Contains(text, "container "+boxName+" is removed") || strings.Contains(text, "--stages teardown") {
		t.Fatal(text)
	}
}

// When the container could not be removed, the person gets its name and the
// command, and a plain rerun does nothing but try the removal again.
func TestRerunAfterAFailedRemovalOnlyRemovesTheContainer(t *testing.T) {
	sp, r, _ := copiedAuthRun(t, resolvePath(t.TempDir()))
	_, logs := inBox(t, r, boxKept)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cutTeardown(t, r, cancel)
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if text := strings.Join(*logs, "\n"); !strings.Contains(text, "`docker rm -f "+boxName+"`") || strings.Contains(text, "is removed") {
		t.Fatal(text)
	}
	for _, step := range []struct {
		release M
		archive string
		says    string
	}{{boxKept, "error", "docker rm -f " + boxName}, {boxRemoved, "done", "container " + boxName + " is removed"}} {
		again := freshRun(t, sp)
		s, logs := inBox(t, again, step.release)
		s.forbidPlan, s.forbidPrepare = true, true
		probeOf(t, again).execute = func(*envProbe, *plugin.Ctx) (M, error) { t.Error("worker started"); return M{}, nil }
		probeOf(t, again).narrate = func(*envProbe, *plugin.Ctx) (M, error) { t.Error("narration started"); return M{}, nil }
		again.Override["extract"] = func(*Run) error { t.Error("reporter called"); return nil }
		if _, err := again.Go(context.Background(), nil, false); err != nil {
			t.Fatal(err)
		}
		if s.releases != 1 || again.Status("archive") != step.archive || again.Status("teardown") != "interrupted" || again.Status("normalize") != "" {
			t.Fatalf("releases=%d %v", s.releases, statuses(again.State))
		}
		if text := strings.Join(*logs, "\n"); !strings.Contains(text, step.says) {
			t.Fatal(text)
		}
	}
}

// A press during a later run must not repeat the teardown that was cut.
func TestAPressInALaterRunDoesNotRepeatACutTeardown(t *testing.T) {
	sp, r, _ := copiedAuthRun(t, resolvePath(t.TempDir()))
	inBox(t, r, boxKept)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cutTeardown(t, r, cancel)
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	again := freshRun(t, sp)
	s, logs := inBox(t, again, boxKept)
	again.Override["teardown"] = func(*Run) error { t.Error("teardown repeated"); return nil }
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	again.Override["release"] = func(r *Run) error { cancel(); return r.stageRelease() }
	if _, err := again.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if s.releases != 1 || !again.containerOwed() || !strings.Contains(strings.Join(*logs, "\n"), "docker rm -f "+boxName) {
		t.Fatalf("releases=%d %v %q", s.releases, statuses(again.State), *logs)
	}
}

// Setup was stopped too: a local environment's cut teardown is repeated by a
// rerun, also with --keep-workspace; a container's only when asked for by name.
func TestCutTeardownAfterAStoppedSetup(t *testing.T) {
	for _, c := range []struct {
		box    bool
		stages []string
		keep   bool
		runs   int
	}{{false, nil, true, 1}, {false, nil, false, 1}, {true, nil, false, 0}, {true, nil, true, 0},
		{true, []string{"teardown", "release", "render", "archive"}, false, 1}} {
		sp := envTrial(t, resolvePath(t.TempDir()), "", "")
		r := freshRun(t, sp)
		if c.box {
			inBox(t, r, boxKept)
		}
		commandHook = func(r *Run, cmd M) error { // the setup, then the teardown
			mayRun(r)
			if c.box {
				util.Map(r.State["environment"])["name"] = boxName
			}
			return util.ErrInterrupted
		}
		if _, err := r.Go(context.Background(), nil, false); !util.Interrupted(err) {
			t.Fatalf("want interruption, got %v", err)
		}
		runs := 0
		commandHook = func(*Run, M) error { runs++; return nil }
		again := freshRun(t, sp)
		if c.box {
			inBox(t, again, boxRemoved)
		}
		if _, err := again.Go(context.Background(), c.stages, c.keep); err != nil && !util.Interrupted(err) {
			t.Fatal(err)
		}
		commandHook = nil
		if runs != c.runs {
			t.Errorf("%+v: teardown ran %d times in the rerun: %v", c, runs, statuses(again.State))
		}
	}
}

// The worker was stopped while Docker was away, so the teardown never ran. The
// rerun runs it, in its own workspace, before it removes and archives anything.
func TestRerunRunsATeardownThatNeverRan(t *testing.T) {
	sp, r, _ := copiedAuthRun(t, resolvePath(t.TempDir()))
	inBox(t, r, boxKept)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Override["verify"] = func(r *Run) error {
		util.Map(r.State["environment"])["name"] = boxName
		cancel()
		return util.ErrInterrupted
	}
	r.Override["teardown"] = func(*Run) error { return runtimeErr("Docker is away") }
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	again := freshRun(t, sp)
	inBox(t, again, boxRemoved)
	if again.containerOwed() {
		t.Fatal("a teardown that never ran comes before the removal")
	}
	stubExtract(again)
	if _, err := again.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if util.Get(again.State, "teardown", "status") != "ok" || !again.done("archive") {
		t.Fatalf("%v %v", statuses(again.State), again.State["teardown"])
	}
}

// Nobody stopped this one: the container stays for the retry that the docs describe.
func TestTeardownThatFailsByItselfKeepsItsContainer(t *testing.T) {
	sp, r, _ := copiedAuthRun(t, resolvePath(t.TempDir()))
	util.Maps(sp["teardown"])[0]["run"] = "exit 4"
	s, _ := inBox(t, r, boxRemoved)
	s.forbidRelease = true
	if _, err := r.Go(context.Background(), []string{"prepare", "execute", "teardown", "release", "archive"}, false); err != nil {
		t.Fatal(err)
	}
	if util.Get(r.State, "environment_cleanup", "status") != "deferred_teardown" || r.containerOwed() {
		t.Fatalf("%v", r.State["environment_cleanup"])
	}
}

func TestTeardownCutAfterAFailedSetupRemovesItsContainer(t *testing.T) {
	for _, first := range []M{boxRemoved, boxKept} { // removed at once, or by the rerun (or by hand before it)
		cutAfterFailedSetup(t, first)
	}
}

func cutAfterFailedSetup(t *testing.T, first M) {
	t.Helper()
	sp := envTrial(t, resolvePath(t.TempDir()), touched+"exit 9", "")
	r := freshRun(t, sp)
	s, _ := inBox(t, r, first)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cutTeardown(t, r, cancel)
	if _, err := r.Go(ctx, nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if s.releases != 1 || cleanupConfirmed(r.State) != (first["confirmed"] == true) || r.Status("teardown") != "interrupted" || r.Status("execute") != "" {
		t.Fatalf("releases=%d %v", s.releases, statuses(r.State))
	}
	// Its commands cannot run again: a rerun does not try, and nothing holds the folders back.
	again := freshRun(t, sp)
	inBox(t, again, boxRemoved)
	again.Override["teardown"] = func(*Run) error { t.Error("teardown repeated without its container"); return nil }
	if _, err := again.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if util.Get(again.State, "teardown", "status") != "unfinished" || !again.done("archive") {
		t.Fatalf("%v %v", statuses(again.State), again.State["teardown"])
	}
}

// mutedBox is a container whose Docker gives no answer any more.
type mutedBox struct{ *boxRunner }

func (m *mutedBox) Abort(*plugin.Ctx) M { return M{"status": "failed", "confirmed": false} }

func (m *mutedBox) ShellChecked(string, *plugin.Ctx, float64, map[string]string) (M, error) {
	return nil, runtimeErr("Docker gave no answer")
}

// Docker went silent while setup ran, and the run is stopped: the teardown
// cannot run, so the container is named, and a rerun runs it and removes it.
func TestAStopInSetupWithASilentDockerNamesTheContainer(t *testing.T) {
	sp := envTrial(t, resolvePath(t.TempDir()), "", "")
	here := filepath.Join(t.TempDir(), "here")
	sp["teardown"] = append(util.List(sp["teardown"]), M{"run": "touch " + here, "location": "host"})
	r := freshRun(t, sp)
	_, logs := inBox(t, r, boxKept)
	r.Runner = &mutedBox{r.Runner.(*boxRunner)}
	commandHook = func(r *Run, cmd M) error { // the setup; the teardown goes to Docker
		mayRun(r)
		util.Map(r.State["environment"])["name"] = boxName
		commandHook = nil
		return util.ErrInterrupted
	}
	t.Cleanup(func() { commandHook = nil })
	if _, err := r.Go(context.Background(), nil, false); !util.Interrupted(err) {
		t.Fatalf("want interruption, got %v", err)
	}
	if text := strings.Join(*logs, "\n"); r.Status("teardown") != "error" || !strings.Contains(text, "`docker rm -f "+boxName+"`") {
		t.Fatalf("%v\n%s", statuses(r.State), text)
	}
	if _, err := os.Stat(here); err != nil {
		t.Fatalf("the teardown command on this machine did not run: %v", err)
	}
	if text := strings.Join(*logs, "\n"); !strings.Contains(text, "resources the task created may still exist") {
		t.Fatal(text)
	}
	again := freshRun(t, sp)
	s, _ := inBox(t, again, boxRemoved)
	if _, err := again.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if util.Get(again.State, "teardown", "status") != "ok" || s.releases != 1 || !cleanupConfirmed(again.State) {
		t.Fatalf("releases=%d %v %v", s.releases, statuses(again.State), again.State["teardown"])
	}
}

// A stop while ajx looks at the workspace before the teardown: no command starts after it.
func TestAStopInTheLookBeforeTheTeardownStartsNothing(t *testing.T) {
	tmp := t.TempDir()
	sp := loadSpec(t, writeTrial(t, tmp, "[[teardown]]\nrun = \"touch "+tmp+"/ran\"\n", ""))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newRun(t, sp, func(line string) {
		if strings.Contains(line, "stage teardown: running") {
			cancel()
		}
	})
	if _, err := r.Go(ctx, []string{"prepare", "teardown"}, true); !util.Interrupted(err) {
		t.Fatalf("not an interruption: %v", err)
	}
	if exists(tmp+"/ran") || r.Status("teardown") != "interrupted" {
		t.Fatalf("it ran: %v %v", exists(tmp+"/ran"), statuses(r.State))
	}
}

// A stop in the look after a [[setup]] that had ended well: that one counts, also in the cleanup that follows at once. After the
// last one all ended well, and its teardown runs; after another one it asks.
func TestAStopInTheLookAfterASetup(t *testing.T) {
	for _, c := range []struct {
		setups int
		ran    bool
	}{{1, true}, {2, false}} {
		tmp := t.TempDir()
		sp := loadSpec(t, writeTrial(t, tmp, strings.Repeat("[[setup]]\nrun = \"mkdir -p d; for i in $(seq 3000); do echo a: $i > d/$i.yml; done\"\n", c.setups)+"[[teardown]]\nrun = \"touch "+tmp+"/ran\"\n", ""))
		ctx, cancel := context.WithCancel(context.Background())
		r := newRun(t, sp, nil)
		go func() { // the first [[setup]] is on record when it has ended, and then ajx looks
			for range 6000 {
				if exists(filepath.Join(r.RunDir, "setup.json")) {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
		}()
		_, err := r.Go(ctx, nil, true)
		if !util.Interrupted(err) || exists(tmp+"/ran") != c.ran || util.Int(util.Get(r.State, "setups", "ended"), 0) != 1 || exists(filepath.Join(r.RunDir, "setup-left.json")) != c.ran {
			t.Errorf("%d: %v, ran %v, %v", c.setups, err, exists(tmp+"/ran"), r.State["setups"])
		}
		if why := util.S(r.heldBack["why"]); !c.ran && !strings.HasPrefix(why, "[[setup]] 2 of 2 did not end well") {
			t.Errorf("%d: %q", c.setups, why)
		}
	}
}
