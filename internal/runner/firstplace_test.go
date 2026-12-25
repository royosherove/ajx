package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func() error{
		"nothing in it":  func() error { return os.Mkdir(home, 0o700) },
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

// Nobody else can open the new folder while the printed command copies, nor afterwards, and
// it copies nothing into a folder that somebody made first.
func TestThePutBackFolderIsClosedAllTheTime(t *testing.T) {
	top := resolvePath(t.TempDir())
	real, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(filepath.Dir(top), 0o755), os.Chmod(top, 0o755), os.Mkdir(top+"/spies", 0o700)); err != nil {
		t.Fatal(err)
	}
	spy := "#!/bin/sh\nfor to; do :; done\nls -ld \"$to\" > '" + top + "/during'\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(top+"/spies/cp", []byte(spy), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		saved         os.FileMode
		parent        bool
		before, after func(root string) error // before the line is made, and between that and its use
		stops         bool
	}{
		"a profile":            {saved: 0o700},
		"an older ajx":         {saved: 0o755},
		"a closed parent":      {saved: 0o755, parent: true},
		"the parent is there":  {saved: 0o700, parent: true, before: func(root string) error { return os.MkdirAll(root+"/p", 0o700) }},
		"no root":              {saved: 0o700, parent: true, before: os.RemoveAll},
		"a parent in between":  {saved: 0o700, parent: true, stops: true, after: func(root string) error { return os.Mkdir(root+"/p", 0o777) }},
		"a parent of others":   {saved: 0o700, parent: true, stops: true, before: func(root string) error { return os.Symlink(top, root+"/p") }},
		"the place in between": {saved: 0o700, stops: true, after: func(root string) error { return os.Mkdir(root+"/w s", 0o777) }},
		"a root in between": {saved: 0o700, stops: true, before: os.RemoveAll,
			after: func(root string) error { return os.Mkdir(root, 0o777) }},
	} {
		root, saved := filepath.Join(top, name, "root"), filepath.Join(top, name, "it's saved")
		home, parent := root+"/w s", ""
		if c.parent {
			parent = root + "/p"
			home = parent + "/w s"
		}
		do := func(act func(string) error) {
			if act == nil {
				return
			}
			if err := act(root); err != nil {
				t.Fatal(name, err)
			}
		}
		do(func(root string) error { return os.MkdirAll(root, 0o755) })
		do(func(string) error { return os.MkdirAll(saved+"/open", 0o755) })
		do(func(string) error { return os.WriteFile(saved+"/open/.env", []byte("x"), 0o644) })
		do(func(string) error {
			return errors.Join(os.Chmod(saved+"/open/.env", 0o664), os.Chmod(saved+"/open", 0o775), os.Chmod(saved, c.saved))
		})
		do(c.before)
		line := backCommand(saved, home, parent)
		do(c.after)
		_ = os.Remove(top + "/during")
		cmd := exec.Command("/bin/sh", "-c", "umask 0; "+line)
		cmd.Env = append(os.Environ(), "PATH="+top+"/spies:"+os.Getenv("PATH"))
		said, err := cmd.CombinedOutput()
		if c.stops {
			if err == nil || exists(home+"/open") || exists(top+"/during") {
				t.Errorf("%s: %v %s\n%s", name, err, said, line)
			}
			continue
		}
		if err != nil || !strings.HasPrefix(readFile(t, top+"/during"), "drwx------") {
			t.Errorf("%s: %v %s\n%s\n%s", name, err, said, line, readFile(t, top+"/during"))
		}
		want := c.saved // in a folder that others cannot get to, a container of another user can need it
		if _, more := util.Admits(root); more && !c.parent {
			want = 0o700
		}
		for path, mode := range map[string]os.FileMode{home: want, saved: c.saved, home + "/open": 0o775, home + "/open/.env": 0o664, filepath.Dir(home): map[bool]os.FileMode{true: 0o700, false: 0o755}[c.parent]} {
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
				t.Errorf("%s: %s is %v (%v), want %o\n%s", name, path, st.Mode(), err, mode, line)
			}
		}
	}
}
