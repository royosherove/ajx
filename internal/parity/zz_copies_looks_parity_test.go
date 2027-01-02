package parity

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// More of copies_parity_test.go. This file is the last one, so that CI, which deals the tests out by their order, gives each part as long as before.

// keptBy is all that ajx has in the store of this output folder: each path with its time.
func keptBy(t *testing.T, copied string) string {
	t.Helper()
	store, _, found := strings.Cut(copied, "/ajx/kept/")
	if !found {
		t.Fatal(copied)
	}
	id, _, _ := strings.Cut(copied[len(store)+len("/ajx/kept/"):], "/")
	all := []string{}
	if err := filepath.WalkDir(store+"/ajx/kept/"+id, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		is, err := e.Info()
		if err == nil {
			all = append(all, path+" "+is.ModTime().String())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, "\n")
}

var apartFolder = regexp.MustCompile("`(/[^`]*/ajx/kept/[^`/]+/apart/[^`/]+)`")

// TestParityALookDeletesNoCopy: a finished attempt lies in a copy apart, beside one that owes its cleanup. No command that looks changes anything in
// the store, also not when it looks at the copy itself. The printed cleanup drops its own attempt only.
func TestParityALookDeletesNoCopy(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"ci", "another trial"} {
			t.Run(how, func(t *testing.T) {
				dir := copiesTrial(t)
				killedAtTheSecond(t, first, dir, runTrial...)
				if err := os.RemoveAll(dir + "own"); err != nil {
					t.Fatal(err)
				}
				trial, r := readFile(dir+"trial.toml"), result{}
				if how == "ci" {
					r = runCLI(t, "go", dir, "ci", "trial.toml", "--no-synthesis", "--skip-doctor")
				} else {
					put(t, dir+"trial.toml", strings.Replace(trial, `id = "t"`, `id = "other"`, 1))
					r = runCLI(t, first, dir, runTrial...)
				}
				found := apartFolder.FindStringSubmatch(r.stdout + r.stderr)
				if found == nil || !here(found[1]+"/runs/a-r1/report.html") {
					t.Fatal(found, r.stdout, r.stderr)
				}
				copied := found[1]
				before := keptBy(t, copied)
				for _, which := range []string{first, other} {
					for _, look := range [][]string{{"status"}, {"status", "--json"}, {"results"}, {"report"}, {"compare", copied}, {"export"}, {"doctor", "--offline"}, {"validate"}, {"console", "since"}} {
						for _, at := range []string{copied, "trial.toml", "own"} {
							args := append(append([]string{}, look...), at)
							runCLI(t, which, dir, args...)
							if keptBy(t, copied) != before {
								t.Fatal(which, args, "changed what ajx keeps")
							}
						}
					}
				}
				today := readFile(dir + "trial.toml")
				said := runCLI(t, other, dir, "status", "trial.toml").stdout
				put(t, dir+"trial.toml", trial) // the cleanup asks for that
				command := regexp.MustCompile("`(ajx run [^`]*/apart/[^`]*--runs a-r2 --stages [^`]+)`").FindStringSubmatch(said)
				if command == nil || things(dir) != 1 {
					t.Fatal(things(dir), said)
				}
				if said = typed(t, first, dir, command[1]); putBack(t, said) {
					said = typed(t, first, dir, command[1])
				}
				if things(dir) != 0 || here(copied+"/runs/a-r2") || !here(copied+"/runs/a-r1/report.html") {
					t.Fatal(command[1], said)
				}
				put(t, dir+"trial.toml", today)
				for _, which := range []string{first, other} {
					if r := runCLI(t, which, dir, "status", "trial.toml"); strings.Contains(r.stdout, "not confirmed") || strings.Count(r.stdout, "for 90 days") != 1 {
						t.Fatal(r.stdout, r.stderr)
					}
				}
			})
		}
	})
}

// TestParityAnotherTrialIDHidesNoCleanup: ajx was killed, its reports are gone, and the trial has another id now. The cleanup is named all the same,
// and nobody is told to delete the only record of it.
func TestParityAnotherTrialIDHidesNoCleanup(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"the same folder", "a folder by the id"} {
			t.Run(how, func(t *testing.T) {
				dir, out := copiesTrial(t), "own"
				trial := readFile(dir + "trial.toml")
				if how != "the same folder" {
					trial = strings.Replace(trial, "output_dir = \"own\"\n", "", 1)
					put(t, dir+"trial.toml", trial)
					out = "ajx-reports"
				}
				killedAtTheSecond(t, first, dir, runTrial...)
				if err := os.RemoveAll(dir + out); err != nil {
					t.Fatal(err)
				}
				put(t, dir+"trial.toml", strings.Replace(trial, `id = "t"`, `id = "other"`, 1))
				named := func(args ...string) {
					t.Helper()
					for _, which := range []string{first, other} {
						r := runCLI(t, which, dir, args...)
						if said := r.stdout + r.stderr; strings.Count(said, "a-r2 --stages ") == 0 || strings.Contains(said, "says no more of this") {
							t.Fatal(which, args, said)
						}
					}
				}
				named("status", "trial.toml")
				named("console", "since", "trial.toml")
				if r := runCLI(t, first, dir, runTrial...); starts(dir) != 4 || !strings.Contains(r.stdout+r.stderr, "its cleanup is not confirmed") {
					t.Fatal(starts(dir), r.stdout, r.stderr)
				}
				named("status", "trial.toml")
			})
		}
	})
}

// TestParityOneCleanupIsNamedOnce: it had failed, then a later run was killed, and the attempt was deleted. The console names it before and after the kill.
func TestParityOneCleanupIsNamedOnce(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"bad", "")
		runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
		if err := os.Rename(dir+"own/runs/a-r1", notes(dir)+"a-r1"); err != nil {
			t.Fatal(err)
		}
		for _, which := range []string{first, other} {
			if _, said := toStart(t, which, dir); !strings.Contains(said, "a-r1 --stages ") {
				t.Fatal(which, said)
			}
		}
		if err := os.Rename(notes(dir)+"a-r1", dir+"own/runs/a-r1"); err != nil {
			t.Fatal(err)
		}
		killedAtTheSecond(t, first, dir, runTrial...)
		if err := errors.Join(os.Remove(notes(dir)+"bad"), os.RemoveAll(dir+"own/runs/a-r1")); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"other", "t"} {
			put(t, dir+"trial.toml", regexp.MustCompile(`id = "(t|other)"`).ReplaceAllString(readFile(dir+"trial.toml"), `id = "`+id+`"`))
			for _, which := range []string{first, other} {
				if r := runCLI(t, which, dir, "status", "own"); strings.Count(r.stdout, "--runs a-r1 --stages ") != 1 {
					t.Fatal(id, which, r.stdout, r.stderr)
				}
			}
		}
		trial := readFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(trial, `"own"`, `"own2"`, 1)) // and from another output folder
		for _, which := range []string{first, other} {
			if _, said := toStart(t, which, dir); strings.Count(said, "a-r1 --stages ") != 2 { // in the headline and in the list
				t.Fatal(which, strings.Count(said, "a-r1 --stages "), said)
			}
		}
		put(t, dir+"trial.toml", trial)
		chosen(t, other, dir, false)
		if r := runCLI(t, first, dir, "status", "trial.toml"); strings.Contains(r.stdout, "--runs a-r1 --stages ") || things(dir) != 1 {
			t.Fatal(things(dir), r.stdout, r.stderr)
		}
	})
}

// TestParityACopyGoesAfterItsCleanupAlsoLater: the run that confirmed the cleanup was killed before it could drop the copy apart. The next run does.
func TestParityACopyGoesAfterItsCleanupAlsoLater(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"bad", "")
		runCLI(t, first, dir, append(runTrial, "--keep-workspace")...)
		if err := os.Rename(dir+"own", notes(dir)+"own"); err != nil { // so that the copies are named
			t.Fatal(err)
		}
		found := regexp.MustCompile("--output (/[^ `]*/ajx/kept/[^ /`]+)/apart/").FindStringSubmatch(runCLI(t, other, dir, "status", "trial.toml").stdout)
		if found == nil {
			t.Fatal("no copy apart")
		}
		copyTree(t, found[1], notes(dir)+"store")
		if err := errors.Join(os.Rename(notes(dir)+"own", dir+"own"), os.Remove(notes(dir)+"bad")); err != nil {
			t.Fatal(err)
		}
		runCLI(t, first, dir, append(runTrial, "--runs", "a-r1,a-r2", "--stages", "teardown,render")...)
		if things(dir) != 0 || here(found[1]+"/apart") {
			t.Fatal(things(dir), found[1])
		}
		_ = os.RemoveAll(found[1])
		copyTree(t, notes(dir)+"store", found[1])
		if runCLI(t, other, dir, append(runTrial, "--dry-run")...); !here(found[1] + "/apart") {
			t.Fatal("a dry run deletes")
		}
		runCLI(t, other, dir, runTrial...)
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		if r := runCLI(t, first, dir, "status", "trial.toml"); strings.Contains(r.stdout, "not confirmed") {
			t.Fatal(r.stdout, r.stderr)
		}
	})
}

// TestParityCompareTellsOneAttemptFromOnePlace: while a healthy run works, git brings an older attempt in the place of a finished one. And a deleted attempt is named.
func TestParityCompareTellsOneAttemptFromOnePlace(t *testing.T) {
	bothWays(t, func(t *testing.T, first, _ string) {
		dir := copiesTrial(t)
		if r := runCLI(t, first, dir, runTrial...); !passed(r) {
			t.Fatal(r.stdout, r.stderr)
		}
		if err := errors.Join(os.Rename(dir+"own", dir+"older"), os.Remove(notes(dir)+"starts")); err != nil {
			t.Fatal(err)
		}
		copyTree(t, dir+"older", dir+"side")
		older := dir + "older/runs/a-r1/run.json"
		put(t, older, regexp.MustCompile(`"version": ("[^"]*"|null)`).ReplaceAllString(readFile(older), `"version": "of-old"`))
		put(t, notes(dir)+"slow", "")
		cmd := startCLI(t, first, dir, runTrial...)
		for i := 0; !here(dir+"worker.pid") && i < 600; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		_ = os.RemoveAll(dir + "own/runs/a-r1")
		copyTree(t, dir+"older/runs/a-r1", dir+"own/runs/a-r1")
		if r := runCLI(t, "go", dir+"own/runs/a-r1", "compare", dir+"side", ".", "--json"); !strings.Contains(r.stdout, `"command": "compare"`) || strings.Contains(r.stdout, "of-old") {
			t.Error(r.code, r.stdout, r.stderr)
		}
		r := runCLI(t, "go", dir, "compare", "side", "own", "--json")
		if !here(dir+"worker.pid") || !strings.Contains(readFile(dir+"own/runs/a-r1/run.json"), "of-old") || !strings.Contains(r.stdout, `"command": "compare"`) || strings.Contains(r.stdout, "of-old") {
			t.Error(r.code, r.stdout, r.stderr)
		}
		worker, _ := strconv.Atoi(strings.TrimSpace(readFile(dir + "worker.pid")))
		_ = os.Remove(notes(dir) + "slow")
		if worker > 1 {
			_ = syscall.Kill(worker, syscall.SIGKILL)
		}
		_ = cmd.Wait()
		_ = os.RemoveAll(dir + "own/runs/a-r1")
		if r := runCLI(t, "go", dir, "compare", "side", "own"); !strings.Contains(r.stdout, "after: planned, but not in this folder: a-r1.") || strings.Contains(r.stdout, "before: planned") {
			t.Error(r.code, r.stdout, r.stderr)
		}
	})
}

var apartCleanup = regexp.MustCompile("`(ajx run [^`]+/apart/[^`]+ --runs a-r1 --stages [^`]+)`")

// renamedTrial is copiesTrial after a kill, or with a cleanup owed, without its first attempt, in a folder with another name now.
func renamedTrial(t *testing.T, which string, killed bool) (dir, away, putBack string) {
	t.Helper()
	dir = copiesTrial(t)
	if killed {
		killedAtTheSecond(t, which, dir, runTrial...)
	} else {
		put(t, notes(dir)+"bad", "")
		runCLI(t, which, dir, runTrial...)
		if err := os.Remove(notes(dir) + "bad"); err != nil {
			t.Fatal(err)
		}
	}
	away = filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
	moved(t, dir+"own/runs/a-r1", notes(dir)+"a-r1")
	if way := aCopy.FindStringSubmatch(runCLI(t, which, dir, "status", "trial.toml").stdout); way != nil {
		putBack = way[1]
	}
	moved(t, dir, away)
	return dir, away, putBack
}

func moved(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// settleThere: the run in away starts nothing and names the command for the old path. The project goes back there for it.
func settleThere(t *testing.T, which, dir, away string) string {
	t.Helper()
	paid := starts(dir)
	r := runCLI(t, which, away, runTrial...)
	said := r.stdout + r.stderr
	way := regexp.MustCompile("`(ajx status [^`]+)`, do what it says of a-r1,").FindStringSubmatch(said)
	if r.code != 2 || way == nil || starts(dir) != paid || !strings.Contains(said, "first move `"+filepath.Clean(away)+"` to that path") {
		t.Fatal(which, r.code, starts(dir), said)
	}
	return way[1]
}

// TestParityARenamedProjectStartsNothingWhileSomethingWaits: what ajx has goes by the output folder. After a kill, or with a cleanup owed, a deleted
// attempt would be paid again and its cleanup never named. No look and nothing that stands at the old path changes that. A rename alone stops nobody.
func TestParityARenamedProjectStartsNothingWhileSomethingWaits(t *testing.T) {
	for _, killed := range []bool{true, false} {
		bothWays(t, func(t *testing.T, first, other string) {
			dir, away, early := renamedTrial(t, first, killed)
			trial := readFile(away + "trial.toml")
			for _, look := range [][]string{{"run", "trial.toml", "--dry-run"}, {"validate", "trial.toml"}, {"status", "trial.toml"}, {"doctor", "trial.toml", "--offline"}} {
				runCLI(t, other, away, look...)
				if way := settleThere(t, first, dir, away); way != settleThere(t, other, dir, away) {
					t.Fatal(look, way)
				}
			}
			if r := runCLI(t, other, away, "doctor", "trial.toml", "--offline"); r.code == 0 || !strings.Contains(r.stdout+r.stderr, "do what it says of a-r1") {
				t.Fatal("ready", r.stdout, r.stderr)
			}
			if killed { // typed too early: it makes the old folder again
				typed(t, other, away, early)
				settleThere(t, first, dir, away)
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
			copyTree(t, away, dir) // a clone
			if err := os.RemoveAll(dir + "own"); err != nil {
				t.Fatal(err)
			}
			way := settleThere(t, first, dir, away)
			settleThere(t, other, dir, away)
			moved(t, dir, notes(dir)+"clone")
			moved(t, away, dir)
			if r := runCLI(t, other, dir, "status", "trial.toml"); strings.Contains(r.stdout+r.stderr, "different trial") {
				t.Fatal(r.stdout, r.stderr)
			}
			said, command := typed(t, other, dir, way), aCopy
			if !killed {
				command = apartCleanup
			}
			named := command.FindStringSubmatch(said)
			if named == nil {
				t.Fatal(said)
			}
			paid, made := starts(dir), things(dir)
			if putBack(t, typed(t, first, dir, named[1])) {
				typed(t, first, dir, named[1])
			}
			if starts(dir) != paid || !killed && things(dir) != made-1 {
				t.Fatal(named, starts(dir), things(dir))
			}
			moved(t, dir, away)
			if r := runCLI(t, other, away, runTrial...); strings.Contains(r.stdout+r.stderr, "nothing is started") || killed == (starts(dir) != paid) || readFile(away+"trial.toml") != trial {
				t.Fatal(r.code, starts(dir), r.stdout, r.stderr)
			}
		})
	}
}

// TestParityAWholeFolderIsNeverAskedAboutAnother: it was kept elsewhere, and a later run at its old path was killed. Nor is a clone at the old path of
// a renamed project asked about an attempt that was finished under the new name.
func TestParityAWholeFolderIsNeverAskedAboutAnother(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), dir+"ws", notes(dir)+"ws", 1)) // it stays where it is
		runCLI(t, first, dir, runTrial...)
		copyTree(t, dir+"own", notes(dir)+"cache")
		if err := errors.Join(os.RemoveAll(dir+"own"), os.Remove(notes(dir)+"starts")); err != nil {
			t.Fatal(err)
		}
		killedAtTheSecond(t, first, dir, runTrial...)
		moved(t, dir, away)
		moved(t, away+"own", notes(dir)+"killed")
		moved(t, notes(dir)+"cache", away+"own")
		for _, args := range [][]string{runTrial, {"ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor"}} {
			if r := runCLI(t, "go", away, args...); !passed(r) && args[0] == "run" || r.code == 2 || starts(dir) != 2 {
				t.Fatal(args, r.code, starts(dir), r.stdout, r.stderr)
			}
		}
		if r := runCLI(t, "py", away, runTrial...); !passed(r) || starts(dir) != 2 {
			t.Fatal(r.code, r.stdout, r.stderr)
		}

		if err := os.RemoveAll(away + "own"); err != nil {
			t.Fatal(err)
		}
		moved(t, notes(dir)+"killed", away+"own")
		if r := runCLI(t, other, away, runTrial...); r.code == 2 {
			t.Fatal(r.stdout, r.stderr)
		}
		copyTree(t, away, dir)
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		for _, which := range []string{first, other} {
			if r := runCLI(t, which, dir, "status", "trial.toml"); strings.Contains(r.stdout+r.stderr, "still has") {
				t.Fatal(which, r.stdout, r.stderr)
			}
		}
		if r := runCLI(t, first, dir, runTrial...); r.code == 2 {
			t.Fatal(r.stdout, r.stderr)
		}
	})
}

// TestParityTwoOwedCleanupsDoNotWaitForEachOther: both reports were deleted, and ajx has a copy of each.
func TestParityTwoOwedCleanupsDoNotWaitForEachOther(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"bad", "")
		for range 2 {
			runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
			if err := os.RemoveAll(dir + "own"); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(notes(dir) + "bad"); err != nil {
			t.Fatal(err)
		}
		r := runCLI(t, other, dir, "status", "trial.toml")
		ways := apartCleanup.FindAllStringSubmatch(r.stdout, -1)
		for _, way := range ways {
			if putBack(t, typed(t, other, dir, way[1])) {
				typed(t, other, dir, way[1])
			}
		}
		if len(ways) != 2 || things(dir) != 0 || starts(dir) != 2 {
			t.Fatal(len(ways), things(dir), starts(dir), r.stdout, r.stderr)
		}
	})
}

// TestParityASecondTrialWithoutStartingFiles: an ajx was killed in the first one, whose starting files are the current folder.
func TestParityASecondTrialWithoutStartingFiles(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		trial := readFile(dir + "trial.toml")
		put(t, dir+"fixture/task-prompt.md", "x\n")
		copyTree(t, dir+"plugins", dir+"fixture/plugins")
		put(t, dir+"fixture/two.toml", strings.NewReplacer(`"own"`, `"own2"`, "fixture_dir = \"fixture\"\n", "").Replace(trial))
		killedAtTheSecond(t, first, dir, runTrial...)
		if r := runCLI(t, other, dir+"fixture/", "run", "two.toml", "--no-synthesis"); !passed(r) || strings.Contains(r.stderr, "panic") {
			t.Fatal(r.code, r.stdout, r.stderr)
		}
	})
}

// TestParityARefusedRunAgainLeavesTheTrial: an attempt more would be paid later.
func TestParityARefusedRunAgainLeavesTheTrial(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		_, away, _ := renamedTrial(t, first, true)
		trial := readFile(away + "trial.toml")
		r := runCLI(t, other, away, "console", "since", "trial.toml")
		plan := regexp.MustCompile(`plan"?:? "?([0-9a-f]{12})`).FindStringSubmatch(r.stdout)
		if plan == nil {
			t.Fatal(r.stdout, r.stderr)
		}
		r = runCLI(t, other, away, "console", "again", "trial.toml", "--same-folder", "--plan", plan[1], "--quote", "again", "--accept-warnings")
		if r.code == 0 || !strings.Contains(r.stdout+r.stderr, "do what it says of a-r1") || readFile(away+"trial.toml") != trial {
			t.Fatal(r.code, r.stdout, r.stderr)
		}
	})
}

// ownFilesLost: the worker deletes files of the person's own in the project, and then it and ajx are killed. twice: the folder was renamed before that.
func ownFilesLost(t *testing.T, first string, twice bool, id ...string) (dir, beside string) {
	t.Helper()
	dir, beside, worker := ownFilesLostAtWork(t, first, twice, id...)
	if _ = syscall.Kill(worker, syscall.SIGKILL); !ended(worker) {
		t.Fatal("the worker runs on")
	}
	return dir, beside
}

// ownFilesLostAtWork is the same, and the worker lives on.
func ownFilesLostAtWork(t *testing.T, first string, twice bool, id ...string) (dir, beside string, worker int) {
	t.Helper()
	dir = copiesTrial(t)
	beside = filepath.Dir(filepath.Clean(dir))
	note := notes(dir)
	trial := strings.NewReplacer("test -e good", "test -e good; [ ! -e "+note+"slow ] || { echo $$ > "+note+"worker.pid; exec sleep 300; }", dir+"ws", note+"ws",
		"cp "+note+"good good", "rm -rf "+note+"project/fixture/.env "+note+"project/fixture/sub; cp "+note+"good good").Replace(readFile(dir + "trial.toml"))
	for _, name := range id {
		trial = strings.Replace(trial, `id = "t"`, `id = "`+name+`"`, 1)
	}
	put(t, dir+"trial.toml", strings.Replace(trial, "repetitions = 2", "repetitions = 1", 1))
	put(t, dir+"fixture/.env", "K=1\n")
	put(t, dir+"fixture/sub/b", "b\n")
	if twice {
		if r := runCLI(t, first, dir, append(runTrial, "--stages", "prepare")...); r.code != 0 {
			t.Fatal(r.stdout, r.stderr)
		}
		moved(t, dir, beside+"/second/")
		dir = beside + "/second/"
	}
	if err := os.Symlink(filepath.Clean(dir), note+"project"); err != nil { // where the worker finds it
		t.Fatal(err)
	}
	put(t, note+"slow", "")
	cmd := exec.Command(ajxArgv(first)[0], append(ajxArgv(first)[1:], runTrial...)...)
	cmd.Dir, cmd.Env = dir, env()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 600 && !here(note+"worker.pid"); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	worker, _ = strconv.Atoi(strings.TrimSpace(readFile(note + "worker.pid")))
	if worker == 0 || here(dir+"fixture/.env") || here(dir+"fixture/sub") || os.Remove(note+"slow") != nil {
		t.Fatal("not killed there, or nothing was deleted", worker)
	}
	t.Cleanup(func() { _ = syscall.Kill(worker, syscall.SIGKILL) })
	return dir, beside, worker
}

// TestParityCopiesAreFoundWhileTheWorkerLives: the reports are deleted, and the printed cleanup goes on in ajx's copy of them. It said that ajx has no
// earlier copy of what the worker deleted, for it asked the store of that copy.
func TestParityCopiesAreFoundWhileTheWorkerLives(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, _, _ := ownFilesLostAtWork(t, first, false)
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		r := runCLI(t, other, dir, "status", "trial.toml")
		line := regexp.MustCompile("`(ajx run [^`]*--output [^`]*/reports[^`]*)`").FindStringSubmatch(r.stdout + r.stderr)
		if line == nil {
			t.Fatal(r.stdout, r.stderr)
		}
		said := typed(t, other, dir, line[1])
		back := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(said)
		if back == nil || strings.Contains(said, "no earlier copy") || strings.Contains(said, "did not look") {
			t.Fatal(line[1], said)
		}
		typed(t, first, dir, back[1])
		if readFile(dir+"fixture/.env") != "K=1\n" || readFile(dir+"fixture/sub/b") != "b\n" {
			t.Fatal(back[1])
		}
	})
}

// TestParityARenameWhileARunWorksIsRefusedNext: what the attempt still needs is tied to the old path. The look at the project saved the new one in Go, so
// the next run went on, paid for reports and had no verdict.
func TestParityARenameWhileARunWorksIsRefusedNext(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		note, away := notes(dir), filepath.Dir(filepath.Clean(dir))+"/renamed/"
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "echo $$ > "+dir+"worker.pid; exec sleep 300; }", // the file is gone before the rename
			"rm "+dir+"fixture/.env; echo $$ > "+dir+"worker.pid; while [ ! -e "+note+"moved ]; do sleep 0.1; done; sleep 1; }", 1))
		put(t, dir+"fixture/.env", "K=1\n")
		put(t, note+"slow", "")
		cmd := exec.Command(ajxArgv(first)[0], append(ajxArgv(first)[1:], runTrial...)...)
		cmd.Dir, cmd.Env = dir, env()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		appears(t, dir+"worker.pid")
		if here(dir + "fixture/.env") {
			t.Fatal("the worker did not delete it")
		}
		moved(t, dir, away)
		put(t, note+"moved", "")
		_ = cmd.Wait()
		paid := starts(dir)
		for range 2 {
			if r := runCLI(t, other, away, runTrial...); r.code != 2 || !strings.Contains(r.stderr, "was renamed or moved before the attempt was finished") || starts(dir) != paid {
				t.Fatal(r.code, starts(dir), paid, r.stdout, r.stderr)
			}
		}
		// the first ajx put the file aside when it ended, in the folder that it had made again: that is a copy of this attempt too
		if r := runCLI(t, other, away, "status", "own"); strings.Contains(r.stdout, "no earlier copy") || !strings.Contains(r.stdout, "ajx kept what is gone now: .env.") {
			t.Fatal(r.stdout, r.stderr)
		}
	})
}

// TestParityCopiesInAnotherStoreAreNotDenied: ajx was killed, and goes on with another place for its own files. It cannot look, so it says where the copies went.
func TestParityCopiesInAnotherStoreAreNotDenied(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, beside := ownFilesLost(t, first, false)
		cleans := func() string {
			r := runCLIEnv(t, other, dir, []string{"XDG_STATE_HOME=" + beside + "/state"}, append(runTrial, "--stages", "teardown,release,archive")...)
			return r.stdout + r.stderr
		}
		if asks := regexp.MustCompile("`(touch [^`]+)`").FindStringSubmatch(cleans()); asks == nil {
			t.Fatal("it did not ask about the variable")
		} else {
			typed(t, other, dir, asks[1])
		}
		said := cleans()
		in := regexp.MustCompile("ajx did not look for its copies of [^`]*\\.env[^`]*`([^`]+)`").FindStringSubmatch(said)
		if in == nil || strings.Contains(said, "no earlier copy") || strings.HasPrefix(in[1], beside+"/state") {
			t.Fatal(said)
		}
		if found, _ := filepath.Glob(in[1] + "/all-*/f/.env"); len(found) != 1 || readFile(found[0]) != "K=1\n" {
			t.Fatal(in[1], found)
		}
	})
}

// TestParityOwnFilesComeBackIntoARenamedProject: a worker deleted them in the project itself, and ajx was killed before it looked. twice: the attempt
// was begun under one name, killed under the next, and the project has a third one now.
func TestParityOwnFilesComeBackIntoARenamedProject(t *testing.T) {
	for _, twice := range []bool{false, true} {
		bothWays(t, func(t *testing.T, first, other string) {
			dir, beside := ownFilesLost(t, first, twice)
			away := beside + "/renamed/"
			moved(t, dir, away)
			r := runCLI(t, other, away, runTrial...)
			said := r.stdout + r.stderr
			if way := regexp.MustCompile("`(ajx status [^`]+)` says how to bring them back").FindStringSubmatch(said); way != nil {
				said += typed(t, first, away, way[1])
			}
			way := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(said)
			if way == nil || strings.Contains(said, "has no copy") || strings.Contains(said, "no earlier copy") || strings.Contains(said, "the folder itself") {
				t.Fatal(said)
			}
			typed(t, first, away, way[1])
			if readFile(away+"fixture/.env") != "K=1\n" || readFile(away+"fixture/sub/b") != "b\n" || here(dir) {
				t.Fatal(way[1], here(dir))
			}
			// renamed once more: ajx makes no folder at the path that is not there, and the way that it prints works
			moved(t, away, dir)
			if err := errors.Join(os.Remove(dir+"fixture/.env"), os.RemoveAll(dir+"fixture/sub")); err != nil {
				t.Fatal(err)
			}
			if r := runCLI(t, other, dir, strings.Fields(way[1])[1:]...); r.code != 2 || !strings.Contains(r.stderr, "move it back to that path") || here(away) || here(dir+"fixture/.env") {
				t.Fatal(r.code, here(away), r.stdout, r.stderr)
			}
			moved(t, dir, away)
			typed(t, other, away, way[1])
			if readFile(away+"fixture/.env") != "K=1\n" || readFile(away+"fixture/sub/b") != "b\n" || here(dir) {
				t.Fatal(way[1], here(dir))
			}
		})
	}
}

// TestParityOwnFilesGoIntoNoOtherFolder: the project was renamed, and a copy or another trial stands at its old path. What ajx keeps is of the renamed one: nothing
// goes into the other, nobody is told that there is no copy or to delete it, and the printed place has the files. No command lays them elsewhere: git can take them there. An older ajx did not note which folder it was.
func TestParityOwnFilesGoIntoNoOtherFolder(t *testing.T) {
	for _, how := range []string{"a copy came after the look", "another trial runs first", "of an older ajx"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir, beside := ownFilesLost(t, first, false)
				away := beside + "/renamed/"
				if how != "another trial runs first" {
					for i := 0; i < 20 && here(dir+"own/runs/a-r1/project-files"); i++ { // it looks; on a Mac what was killed can still be ending
						runCLI(t, other, dir, runTrial...)
						time.Sleep(200 * time.Millisecond)
					}
				}
				moved(t, dir, away)
				copyTree(t, away, dir)
				if err := os.RemoveAll(dir + "own"); err != nil {
					t.Fatal(err)
				}
				if how == "another trial runs first" {
					put(t, dir+"trial.toml", regexp.MustCompile(`(?m)^id = "`).ReplaceAllString(readFile(dir+"trial.toml"), `id = "next-`))
					if r := runCLI(t, first, dir, runTrial...); strings.Contains(r.stdout+r.stderr, "put-back") && strings.Contains(r.stdout+r.stderr, "/runs/a-r1-") {
						t.Fatal(r.stdout, r.stderr)
					}
					runCLI(t, other, away, runTrial...)
				}
				said := runCLI(t, first, away, "status", "own").stdout
				back := regexp.MustCompile("ajx put-back ([^`]+/runs/[^`]+)`").FindStringSubmatch(said)
				if how == "another trial runs first" {
					if back == nil || strings.Contains(said, "no earlier copy") || strings.Contains(said, "has no copy") {
						t.Fatal(said)
					}
					typed(t, other, away, "ajx put-back "+back[1])
				} else {
					real, err := filepath.EvalSymlinks(filepath.Clean(dir))
					if err != nil {
						t.Fatal(err)
					}
					by := regexp.MustCompile("lies in `([^`]+)`, closed to other users and left out by git\\. The files of the project are in `([^`]+)`").FindStringSubmatch(said)
					if by == nil || back != nil || strings.Contains(said, "cp -a") || strings.Contains(said, "mkdir") || !strings.Contains(said, "Another folder stands at `"+real+"/fixture`") || strings.Contains(said, "elete ") {
						t.Fatal(said)
					}
					r := runCLI(t, other, dir, "put-back", by[1])
					if r.code != 2 || !strings.Contains(r.stderr, "puts nothing into it") || here(dir+"fixture/.env") {
						t.Fatal(r.code, r.stdout, r.stderr)
					}
					if how == "of an older ajx" {
						if err := os.Remove(by[1] + "/place.json"); err != nil {
							t.Fatal(err)
						}
						if r = runCLI(t, other, dir, "put-back", by[1]); r.code != 0 || !strings.Contains(r.stderr, "an older ajx made none") || !here(dir+"fixture/.env") {
							t.Fatal(r.code, r.stdout, r.stderr)
						}
						return
					}
					for folder := by[2]; ; folder = filepath.Dir(folder) { // nobody else can open it, and a repository around it does not see it
						if st, err := os.Stat(folder); err != nil {
							t.Fatal(err)
						} else if st.Mode().Perm() == 0o700 && readFile(folder+"/.gitignore") == "*\n" {
							break
						} else if folder == "/" {
							t.Fatal("open to others or to git", by[2])
						}
					}
					if err := os.Mkdir(beside+"/new", 0o755); err != nil {
						t.Fatal(err)
					}
					copyTree(t, by[2], beside+"/new/fixture") // the person takes them from there
					away = beside + "/new/"
				}
				if readFile(away+"fixture/.env") != "K=1\n" || readFile(away+"fixture/sub/b") != "b\n" || here(dir+"fixture/.env") {
					t.Fatal(said)
				}
			})
		})
	}
}

// TestParityAnAttemptUnderABackupIsNamed: an older backup was copied over the output folder, with new change times, and then the project was renamed.
// Nobody can tell that folder from a copy that was made before, so one line tells it and nothing is refused.
func TestParityAnAttemptUnderABackupIsNamed(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
		runCLI(t, first, dir, runTrial...)
		moved(t, dir+"own", notes(dir)+"backup")
		put(t, notes(dir)+"bad", "")
		runCLI(t, first, dir, runTrial...)
		if err := errors.Join(os.Remove(notes(dir)+"bad"), os.RemoveAll(dir+"own")); err != nil {
			t.Fatal(err)
		}
		moved(t, notes(dir)+"backup", dir+"own")
		moved(t, dir, away)
		for _, args := range [][]string{{"status", "own"}, runTrial} {
			if r := runCLI(t, other, away, args...); !passed(r) || !strings.Contains(r.stdout+r.stderr, "a-r1 was made later in `"+dir+"own`") || starts(dir) != 4 {
				t.Fatal(args, r.code, starts(dir), r.stdout, r.stderr)
			}
		}
	})
}

// TestParityAnOlderAttemptFromGitHidesNoNewerOne: the reports are in git, new ones are made, and git brings the older ones back before the rename.
func TestParityAnOlderAttemptFromGitHidesNoNewerOne(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "into", filepath.Base(dir)) + "/" // it keeps its name
		if err := os.Mkdir(filepath.Dir(filepath.Clean(away)), 0o755); err != nil {
			t.Fatal(err)
		}
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
			cmd.Dir, cmd.Env = dir, env()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(args, err, string(out))
			}
		}
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), dir+"ws", notes(dir)+"ws", 1))
		runCLI(t, first, dir, runTrial...)
		git("init", "-q")
		git("add", "-f", "-A")
		git("commit", "-qm", "reports")
		if err := errors.Join(os.RemoveAll(dir+"own"), os.Remove(notes(dir)+"starts")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond) // the times in a state have milliseconds, those of git seconds
		killedAtTheSecond(t, first, dir, runTrial...)
		git("checkout", "-q", ".")
		moved(t, dir, away)
		settleThere(t, other, dir, away)
	})
}

// TestParityACopyIsNotAskedWhileTheFirstFolderHasAll: nor is a folder asked about attempts that ajx said count nowhere.
func TestParityACopyIsNotAskedWhileTheFirstFolderHasAll(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), dir+"ws", notes(dir)+"ws", 1))
		killedAtTheSecond(t, first, dir, runTrial...)
		copyTree(t, dir, away)
		if err := os.RemoveAll(away + "own/runs"); err != nil {
			t.Fatal(err)
		}
		if r := runCLI(t, other, away, runTrial...); r.code == 2 || starts(dir) != 4 {
			t.Fatal(r.code, starts(dir), r.stdout, r.stderr)
		}
	})
}

// TestParityARunInTheQuestionEndsTheWorkerThatIsLeft: it has no time limit, so it does not wait for the answer. Nothing else starts.
func TestParityARunInTheQuestionEndsTheWorkerThatIsLeft(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"slow", "")
		worker := killedCommand(t, dir, append(ajxArgv(first), runTrial...)...)
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		if err := errors.Join(os.Remove(notes(dir)+"slow"), os.RemoveAll(dir+"own/runs/a-r1")); err != nil {
			t.Fatal(err)
		}
		if asked(t, other, dir, append(runTrial, "--runs", "a-r1")...); syscall.Kill(worker, 0) != nil {
			t.Fatal("it ended the worker of an attempt that was not named")
		}
		if asked(t, other, dir, append(runTrial, "--runs", "a-r2")...); !ended(worker) {
			t.Fatal("the worker runs on")
		}
	})
}

// TestParityWhatWasPrintedComesBackWithTheReports: without that note a cut in the recorded output is not seen after put-back, and what was taken
// out comes again from the agent's own log.
func TestParityWhatWasPrintedComesBackWithTheReports(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		killedAtTheSecond(t, first, dir, runTrial...)
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		chosen(t, other, dir, true)
		for _, id := range []string{"a-r1", "a-r2"} {
			raw := dir + "own/runs/" + id + "/execute.raw.jsonl"
			if note := readFile(util.StreamNote(raw)); !strings.Contains(strings.Split(note, "\n")[0], util.Sha256Bytes([]byte(readFile(raw)))) {
				t.Fatal(id, note)
			}
		}
	})
}

// TestParityWhatWaitsIsFoundByTheFolderAfterARename: the plan with the tokens of the attempts is gone, or an older one stands there, and the project has another
// path. ajx knows the folder of the trial by its number on the disk: nothing is paid again, and what waits is named each time.
func TestParityWhatWaitsIsFoundByTheFolderAfterARename(t *testing.T) {
	for _, how := range []string{"all reports deleted", "cleanup owed and a run", "an older folder put back"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir := copiesTrial(t)
				away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
				switch how {
				case "all reports deleted":
					killedAtTheSecond(t, first, dir, runTrial...)
				case "cleanup owed and a run":
					put(t, notes(dir)+"bad", "")
					runCLI(t, first, dir, runTrial...)
					if err := errors.Join(os.Remove(notes(dir)+"bad"), os.RemoveAll(dir+"own")); err != nil {
						t.Fatal(err)
					}
					runCLI(t, other, dir, runTrial...)
				default:
					runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
					copyTree(t, dir+"own", notes(dir)+"backup")
					killedAtTheSecond(t, first, dir, runTrial...)
				}
				if how != "cleanup owed and a run" {
					if err := os.RemoveAll(dir + "own"); err != nil {
						t.Fatal(err)
					}
				}
				if how == "an older folder put back" {
					moved(t, notes(dir)+"backup", dir+"own")
				}
				moved(t, dir, away)
				paid := starts(dir)
				look := []string{"status", "own"}
				if !here(away + "own") {
					look[1] = "trial.toml"
				}
				for _, args := range [][]string{runTrial, look, runTrial, {"run", "trial.toml", "--dry-run"}, runTrial} {
					r := runCLI(t, other, away, args...)
					said := r.stdout + r.stderr
					if args[len(args)-1] == "--dry-run" {
						continue
					}
					if how == "cleanup owed and a run" { // both attempts are there anew, so nothing would be paid again: it is told, and stops nobody
						if r.code == 2 || starts(dir) != paid || !strings.Contains(said, "a-r1 was made earlier in `"+dir+"own`, and its cleanup is not confirmed") {
							t.Fatal(args, r.code, starts(dir), paid, said)
						}
						continue
					}
					if !strings.Contains(said, "first move `"+filepath.Clean(away)+"` to that path") || !strings.Contains(said, "`ajx status "+dir) || starts(dir) != paid || args[0] == "run" && r.code != 2 {
						t.Fatal(args, r.code, starts(dir), paid, said)
					}
				}
				if how == "cleanup owed and a run" {
					moved(t, away, dir)
					if there := typed(t, other, dir, "ajx status "+dir+"own"); !strings.Contains(there, "its cleanup is not confirmed") {
						t.Fatal(there)
					}
					return
				}
				// the way that it prints, word for word
				said := runCLI(t, first, away, runTrial...).stderr
				way := regexp.MustCompile("Then type `(ajx status [^`]+)`").FindStringSubmatch(said)
				moved(t, away, dir)
				if there := typed(t, other, dir, way[1]); !aCopy.MatchString(there) && !strings.Contains(there, "its cleanup is not confirmed") {
					t.Fatal(way[1], there)
				}
			})
		})
	}
}

// TestParityANewOutputFolderAfterARenameHidesNothing: the worker of a killed ajx lives, its cleanup is owed, its reports are deleted or stand there, and the project is renamed.
func TestParityANewOutputFolderAfterARenameHidesNothing(t *testing.T) {
	for _, deleted := range []bool{true, false} {
		bothWays(t, func(t *testing.T, first, other string) {
			dir := copiesTrial(t)
			away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
			put(t, notes(dir)+"slow", "")
			worker := killedCommand(t, dir, append(ajxArgv(first), runTrial...)...)
			defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
			if err := os.Remove(notes(dir) + "slow"); err != nil {
				t.Fatal(err)
			}
			if deleted {
				if err := os.RemoveAll(dir + "own/runs/a-r2"); err != nil {
					t.Fatal(err)
				}
			}
			moved(t, dir, away)
			put(t, away+"trial.toml", strings.Replace(readFile(away+"trial.toml"), `"own"`, `"fresh"`, 1))
			for _, args := range [][]string{runTrial, {"status", "trial.toml"}} {
				r := runCLI(t, other, away, args...)
				said := r.stdout + r.stderr
				if !passed(r) || strings.Contains(said, "Errno") || strings.Contains(said, "the cleanup of a-r2 is not confirmed") != deleted || strings.Contains(said, "--end-left-worker") != deleted ||
					!deleted && (!strings.Contains(said, "a-r2 in "+away+"own: its cleanup is not confirmed") || !strings.Contains(said, "back to `"+filepath.Clean(dir)+"`, type `ajx ")) || strings.Contains(said, "nothing is started") {
					t.Fatal(args, r.code, said)
				}
			}
		})
	}
}

// TestParityOwnFilesAreNamedAfterARename: they were lost in a run that ended, and then the project got another path and the trial another output folder.
func TestParityOwnFilesAreNamedAfterARename(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, beside := ownFilesLost(t, first, false)
		for i := 0; i < 20 && here(dir+"own/runs/a-r1/project-files"); i++ {
			runCLI(t, other, dir, runTrial...)
			time.Sleep(200 * time.Millisecond)
		}
		away := beside + "/renamed/"
		moved(t, dir, away)
		put(t, away+"trial.toml", strings.Replace(readFile(away+"trial.toml"), `"own"`, `"fresh"`, 1))
		named := regexp.MustCompile("ajx kept what is gone now: \\.env, sub/b\\. Your project had another path then[^`]*`ajx put-back`[^`]*`[^`]+`[^`]*`([^`]+/0)`")
		for _, which := range []string{first, other} {
			r := runCLI(t, which, away, "status", "trial.toml")
			in := named.FindStringSubmatch(r.stdout + r.stderr)
			if in == nil || readFile(in[1]+"/.env") != "K=1\n" {
				t.Fatal(which, r.stdout, r.stderr)
			}
			if which == other { // the person takes them from there: then it is silent
				put(t, away+"fixture/.env", "K=1\n")
				put(t, away+"fixture/sub/b", readFile(in[1]+"/sub/b"))
			}
		}
		if r := runCLI(t, first, away, "status", "trial.toml"); strings.Contains(r.stdout+r.stderr, "ajx kept") {
			t.Fatal(r.stdout, r.stderr)
		}
	})
}

// TestParityARunInANewFolderLooksAfterARename: killed before ajx looked, all reports there, then a rename and a new output folder. That run looks, as it does
// without the rename, and the cleanup that is owed is named with a way that works.
func TestParityARunInANewFolderLooksAfterARename(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, beside := ownFilesLost(t, first, false)
		away := beside + "/renamed/"
		moved(t, dir, away)
		if r := runCLI(t, other, away, "status", "own"); r.code == 2 || !strings.Contains(r.stdout, "a-r1") || strings.Contains(r.stderr, "error") {
			t.Fatal(r.code, r.stdout, r.stderr)
		}
		put(t, away+"trial.toml", strings.Replace(readFile(away+"trial.toml"), `"own"`, `"fresh"`, 1))
		if r := runCLI(t, first, away, "status", "trial.toml"); !strings.Contains(r.stdout, "it was stopped before it looked again") || strings.Contains(r.stderr, "error") {
			t.Fatal(r.code, r.stdout, r.stderr)
		}
		r := runCLI(t, other, away, runTrial...)
		said := r.stdout + r.stderr
		back := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(said)
		way := regexp.MustCompile("back to `([^`]+)`, type `(ajx run [^`]+)`").FindStringSubmatch(said)
		if back == nil || way == nil || strings.Contains(said, "no earlier copy") || strings.Contains(said, "did not look") {
			t.Fatal(said)
		}
		typed(t, first, away, back[1])
		if readFile(away+"fixture/.env") != "K=1\n" || readFile(away+"fixture/sub/b") != "b\n" {
			t.Fatal(back[1])
		}
		moved(t, away, way[1])
		there := typed(t, first, dir, way[2])
		if touch := regexp.MustCompile("`(touch [^`]+)`").FindStringSubmatch(there); touch != nil {
			typed(t, first, dir, touch[1])
			there = typed(t, first, dir, way[2])
		}
		if s := runCLI(t, other, dir, "status", "trial.toml"); strings.Contains(s.stdout, "its cleanup is not confirmed") {
			t.Fatal(way[2], there, s.stdout)
		}
	})
}

// TestParityAHealthyRenameOrCopyHearsNothing: a copy has another number and starts; a folder that holds its attempts is not told that they are gone.
func TestParityAHealthyRenameOrCopyHearsNothing(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		beside := filepath.Dir(filepath.Clean(dir))
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), dir+"ws", notes(dir)+"ws", 1))
		put(t, notes(dir)+"bad", "")
		runCLI(t, first, dir, runTrial...)
		if err := errors.Join(os.Remove(notes(dir)+"bad"), os.RemoveAll(dir+"own")); err != nil {
			t.Fatal(err)
		}
		runCLI(t, first, dir, runTrial...)
		copyTree(t, dir, beside+"/copy/") // while a cleanup is owed in the first folder
		if r := runCLI(t, other, beside+"/copy/", runTrial...); r.code == 2 {
			t.Fatal(r.stdout, r.stderr)
		}
		// killed, all reports there, renamed
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"again"`, 1))
		killedAtTheSecond(t, first, dir, runTrial...)
		moved(t, dir, beside+"/moved/")
		if r := runCLI(t, other, beside+"/moved/", "status", "again"); strings.Contains(r.stdout+r.stderr, "its reports are not there") || strings.Contains(r.stdout+r.stderr, "first move") {
			t.Fatal(r.stdout, r.stderr)
		}
	})
}
