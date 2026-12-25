package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// owedCleanup is an attempt whose cleanup failed, with its files in the reports.
func owedCleanup(t *testing.T) (root string, sp M, home, saved string) {
	t.Helper()
	root = resolvePath(t.TempDir())
	sp = loadSpec(t, writeTrial(t, root, "[[setup]]\nrun = \"echo a > ids.txt; mkdir d; echo b > d/b\"\n[[teardown]]\nrun = \"test -e "+root+"/online && pwd >> "+root+"/ran && rm ids.txt && echo dump > dump.sql\"\n", ""))
	r := newRun(t, sp, nil)
	stubExtract(r)
	if _, err := r.Go(context.Background(), nil, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/online", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return root, sp, util.S(r.paths()["workspace"]), filepath.Join(r.RunDir, "workspace")
}

func cleanUp(t *testing.T, sp M) (M, error) {
	return newRun(t, sp, nil).Go(context.Background(), []string{"teardown", "render"}, false)
}

// What the commands left is found by the next ones, no archive takes the folder, and the
// saved files stay as they were.
func TestThePutBackFolderIsThePersons(t *testing.T) {
	root, sp, home, saved := owedCleanup(t)
	_, err := cleanUp(t, sp)
	if exists(root+"/ran") || exists(home) {
		t.Fatal("a command ran, or ajx made the folder itself")
	}
	putBackAsPrinted(t, err)
	for _, stages := range [][]string{{"teardown", "render"}, {"archive"}, {"teardown", "render"}, nil} {
		state, err := newRun(t, sp, nil).Go(context.Background(), stages, false)
		if err != nil {
			t.Fatal(stages, err)
		}
		if state["archived"].(M)["workspace"] != saved || !exists(home+"/dump.sql") || !exists(saved+"/ids.txt") || exists(saved+"/dump.sql") {
			t.Fatalf("%v: %v", stages, state["archived"])
		}
	}
	if ran := strings.Fields(readFile(t, root+"/ran")); len(ran) != 2 || ran[0] != home || ran[1] != home {
		t.Fatal(ran)
	}
	if err := os.Remove(home + "/dump.sql"); err != nil { // a cleaner of temporary folders
		t.Fatal(err)
	}
	_, err = cleanUp(t, sp)
	wantRefusal(t, err, "mv "+home+" "+home+".old-1 && mkdir")
}

func TestAFolderThatIsNotWholeIsNotUsed(t *testing.T) {
	root, sp, home, saved := owedCleanup(t)
	inode := func() uint64 {
		st, err := os.Lstat(home)
		if err != nil {
			t.Fatal(err)
		}
		return st.Sys().(*syscall.Stat_t).Ino
	}
	for name, spoil := range map[string]func() error{
		"nothing in it":  func() error { return os.MkdirAll(home, 0o700) },
		"a file missing": func() error { copyFolder(t, saved, home); return os.Remove(home + "/d/b") },
		"a file cut":     func() error { copyFolder(t, saved, home); return os.Truncate(home+"/ids.txt", 1) },
		"a link":         func() error { return os.Symlink(saved, home) },
	} {
		if err := spoil(); err != nil {
			t.Fatal(name, err)
		}
		was := inode()
		_, err := cleanUp(t, sp)
		wantRefusal(t, err, "its cleanup was not run")
		if exists(root+"/ran") || inode() != was {
			t.Fatal(name)
		}
		if err := os.RemoveAll(home); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := cleanUp(t, sp)
	putBackAsPrinted(t, err) // what was there is moved aside
	if state, err := cleanUp(t, sp); err != nil || util.Get(state, "teardown", "status") != "ok" || !exists(home+".old-1") {
		t.Fatal(err, state["teardown"])
	}
}

// One stop names every attempt that waits, so that one paste does.
func TestEachWaitingAttemptIsNamedAtOnce(t *testing.T) {
	root := resolvePath(t.TempDir())
	path := writeTrial(t, root, "[[verify]]\nname = \"c\"\nrun = \"test -e "+root+"/in || { echo ExpiredToken >&2; exit 254; }; test -e made\"\n[[setup]]\nrun = \"touch made\"\n", "")
	if err := os.WriteFile(path, []byte(strings.Replace(readFile(t, path), "[trial]\n", "[trial]\nrepetitions = 2\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	goMatrix(t, path, archiveStages)
	if err := os.WriteFile(root+"/in", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again := MatrixOpts{Stages: []string{"verify", "render"}}
	err := matrixError(t, path, again)
	if err == nil || strings.Count(err.Error(), "its checks were not asked") != 2 {
		t.Fatal(err)
	}
	putBackAsPrinted(t, err)
	goMatrix(t, path, again.Stages)
	files, _ := filepath.Glob(root + "/ajx-reports/p/t/runs/*/verify.json")
	for _, file := range files {
		if readMapT(t, file)["outcome"] != "succeeded" {
			t.Error(file)
		}
	}
	if len(files) != 2 {
		t.Fatal(files)
	}
}

// With the saved files gone, an empty folder at the first place serves the cleanup and gives no
// verdict. A confirmed cleanup is not "not run", and needs no folder.
func TestAnEmptyFolderServesOnlyTheCleanup(t *testing.T) {
	root := resolvePath(t.TempDir())
	const auth = "test -e @/in || { echo ExpiredToken >&2; exit 254; }; "
	path := writeTrial(t, root, strings.ReplaceAll("[[verify]]\nname = \"nothing is left\"\nrun = \""+auth+"test $(ls | wc -l) = 0\"\n[[setup]]\nrun = \"touch made\"\n[[teardown]]\nrun = \""+auth+"echo x >> @/cleaned\"\n", "@", root), "")
	goMatrix(t, path, archiveStages)
	run := root + "/ajx-reports/p/t/runs/f-r1/"
	if err := os.RemoveAll(run + "workspace"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/in", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	all := MatrixOpts{Stages: []string{"verify", "teardown", "render"}}
	putBackAsPrinted(t, matrixError(t, path, all))
	for range 2 {
		if err := matrixError(t, path, all); err != nil && !strings.Contains(err.Error(), "its [[teardown]] ran") {
			t.Fatal(err)
		}
		state := readMapT(t, run+"state.json")
		if readMapT(t, run+"verify.json")["outcome"] == "succeeded" || util.Get(state, "teardown", "status") != "ok" || readFile(t, root+"/cleaned") != "x\n" {
			t.Fatal(readFile(t, run+"verify.json"), state["teardown"])
		}
	}
	if err := os.RemoveAll(util.S(util.Get(readMapT(t, run+"state.json"), "paths", "workspace"))); err != nil {
		t.Fatal(err)
	}
	if goMatrix(t, path, []string{"teardown", "render"}); readFile(t, root+"/cleaned") != "x\n" {
		t.Error("a confirmed cleanup ran again")
	}
}

// The way by hand works as printed, also beside checks that wait and after a cleanup that was cut
// before its last command: it stays confirmed.
func TestByHandNeedsNoFolder(t *testing.T) {
	root := resolvePath(t.TempDir())
	const denied = "echo ExpiredToken >&2; exit 254"
	path := writeTrial(t, root, "[[verify]]\nname = \"c\"\nrun = \""+denied+"\"\n[[teardown]]\nrun = \""+denied+"\"\n[[teardown]]\nrun = \"echo x >> "+root+"/ran; "+denied+"\"\n", "")
	goMatrix(t, path, archiveStages)
	run := root + "/ajx-reports/p/t/runs/f-r1/"
	if err := os.WriteFile(run+"teardown.json", []byte("[]"), 0o600); err != nil { // cut before the first ended
		t.Fatal(err)
	}
	before := readFile(t, root+"/ran")
	wantRefusal(t, matrixError(t, path, MatrixOpts{Stages: []string{"teardown", "render"}}), "--stages teardown,render --cleaned-by-hand`")
	for _, byHand := range []bool{true, false} {
		if err := matrixError(t, path, MatrixOpts{Stages: []string{"teardown", "render"}, OnlyRuns: []string{"f-r1"}, CleanedByHand: byHand}); err != nil {
			t.Fatal(byHand, err)
		}
		if util.Get(readMapT(t, run+"state.json"), "teardown", "status") != "ok" || readFile(t, root+"/ran") != before {
			t.Fatal(byHand, readFile(t, root+"/ran"))
		}
	}
}

// A preflight that ran again after a confirmed cleanup can have made something again.
func TestAConfirmedCleanupDoesNotSpeakForALaterPreflight(t *testing.T) {
	root := resolvePath(t.TempDir())
	sp := loadSpec(t, writeTrial(t, root, "[[preflight]]\nname = \"p\"\nrun = \"touch "+root+"/made; false\"\n[[teardown]]\nrun = \"rm -f "+root+"/made\"\n", ""))
	for range 2 {
		if _, err := newRun(t, sp, nil).Go(context.Background(), nil, false); err != nil {
			t.Fatal(err)
		}
		_, err := cleanUp(t, sp)
		putBackAsPrinted(t, err)
		if state, err := cleanUp(t, sp); err != nil || exists(root+"/made") || util.Get(state, "teardown", "status") != "ok" {
			t.Fatal(err, exists(root+"/made"), state["teardown"])
		}
	}
}
