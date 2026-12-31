package parity

import (
	"errors"
	"os"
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
				t.Fatal(which, said)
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

// TestParityARenamedProjectStartsNothingWhileSomethingWaits: what ajx has goes by the output folder. After a kill, or with a cleanup owed, a deleted
// attempt would be paid again and its cleanup never named. Moved back, all is as before. A rename alone stops nobody, nor does a copy.
func TestParityARenamedProjectStartsNothingWhileSomethingWaits(t *testing.T) {
	for _, killed := range []bool{true, false} {
		bothWays(t, func(t *testing.T, first, other string) {
			dir := copiesTrial(t)
			away := filepath.Join(filepath.Dir(filepath.Clean(dir)), "renamed") + "/"
			move := func(from, to string) {
				t.Helper()
				if err := os.Rename(from, to); err != nil {
					t.Fatal(err)
				}
			}
			if killed {
				killedAtTheSecond(t, first, dir, runTrial...)
			} else {
				put(t, notes(dir)+"bad", "")
				runCLI(t, first, dir, runTrial...)
				if err := os.Remove(notes(dir) + "bad"); err != nil {
					t.Fatal(err)
				}
			}
			paid := starts(dir)
			move(dir+"own/runs/a-r1", notes(dir)+"a-r1")
			move(dir, away)
			var said []string
			for _, which := range []string{first, other} {
				r := runCLI(t, which, away, runTrial...)
				if said = append(said, r.stdout+r.stderr); r.code != 2 || !strings.Contains(said[len(said)-1], "an owed cleanup of a-r1 from there") || starts(dir) != paid {
					t.Fatal(which, r.code, r.stdout, r.stderr)
				}
			}
			diff(t, "refusal", said[0], said[1])
			move(away, dir)
			if killed {
				asked(t, other, dir, runTrial...)
			} else if r := runCLI(t, other, dir, "status", "trial.toml"); !regexp.MustCompile("/apart/[^ ]+ --runs a-r1 --stages ").MatchString(r.stdout) {
				t.Fatal(r.stdout, r.stderr)
			}
			move(notes(dir)+"a-r1", dir+"own/runs/a-r1")
			move(dir, away)
			if r := runCLI(t, other, away, runTrial...); strings.Contains(r.stdout+r.stderr, "Nothing was started") || starts(dir) != paid {
				t.Fatal(r.code, r.stdout, r.stderr)
			}
		})
	}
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
