package parity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// What ajx keeps outside a project belongs to the very folder that holds the trial file, never to its path. Each test here is a way in which two
// folders met at one path.

// twoKilled are two projects of one layout with a killed attempt each, a-r1 finished and a-r2 cut. id: that of the second one.
func twoKilled(t *testing.T, first, id string) (one, two string) {
	t.Helper()
	dirs := []string{"", ""}
	for i := range dirs {
		dirs[i] = copiesTrial(t)
		text := strings.Replace(readFile(dirs[i]+"trial.toml"), dirs[i]+"ws", notes(dirs[i])+"ws", 1)
		if i == 1 {
			text = strings.Replace(text, `id = "t"`, `id = "`+id+`"`, 1)
		}
		put(t, dirs[i]+"trial.toml", text)
		killedAtTheSecond(t, first, dirs[i], runTrial...)
	}
	return dirs[0], dirs[1]
}

// swapped: each has the other one's name now.
func swapped(t *testing.T, one, two string) {
	t.Helper()
	aside := filepath.Clean(one) + "-aside"
	moved(t, one, aside)
	moved(t, two, one)
	moved(t, aside, two)
}

// TestParityATakenNameOverwritesNoCopy: both projects were killed, the one was renamed and lost its reports, and the other one got its name. A run of that one
// wrote its attempt over ajx's only copy, and the first one was paid again without a word.
func TestParityATakenNameOverwritesNoCopy(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		one, two := twoKilled(t, first, "second")
		made := util.S(util.ReadMap(one + "own/runs/a-r1/state.json")["run_token"])
		old := filepath.Clean(one) + "-old/"
		moved(t, one, old)
		gone(t, old+"own")
		moved(t, two, one)
		if r := runCLI(t, other, one, runTrial...); r.code == 2 || starts(two) != 2 {
			t.Error("the other project is held by what is not its own:", r.code, starts(two), says(r))
		}
		back := asked(t, other, old, runTrial...)
		if said := typed(t, first, old, back); !here(old+"own/runs/a-r1/report.html") || starts(one) != 2 || util.S(util.ReadMap(old + "own/runs/a-r1/state.json")["run_token"]) != made {
			t.Fatal(back, said)
		}
		if r := runCLI(t, other, old, "status", "own"); strings.Contains(says(r), "put-back") || !strings.Contains(says(r), "a-r1") {
			t.Fatal(says(r))
		}
	})
}

// TestParityTwoThatSwappedNamesEachGoOn: with one id or two, each one's printed lines lead to the end of its own attempt.
func TestParityTwoThatSwappedNamesEachGoOn(t *testing.T) {
	for _, id := range []string{"t", "second"} {
		t.Run(id, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				one, two := twoKilled(t, first, id)
				swapped(t, one, two)
				for _, at := range [][2]string{{one, two}, {two, one}} { // the folder, and whose notes it has
					dir, paid := at[0], starts(at[1])
					r := runCLI(t, other, dir, runTrial...)
					if r.code == 2 || starts(at[1]) != paid || strings.Contains(says(r), "other settings") || strings.Contains(says(r), "is a copy") {
						t.Fatal(dir == one, r.code, starts(at[1]), says(r))
					}
					if s := runCLI(t, first, dir, "status", "trial.toml"); s.code == 2 || strings.Contains(says(s), "is a copy") {
						t.Fatal(dir == one, s.code, says(s))
					}
				}
			})
		})
	}
}

var theOne = regexp.MustCompile("`(echo [^`]+/here'?)`")

// TestParityACloneGetsNothingOfTheFirstFolder: it stands at the old path of a killed project, with the same id. No line brings the other one's reports in, and none
// deletes them. Only the person can say that the folder is the same one, made anew; then it is.
func TestParityACloneGetsNothingOfTheFirstFolder(t *testing.T) {
	for _, how := range []string{"a clone", "made anew"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir := copiesTrial(t)
				killedAtTheSecond(t, first, dir, runTrial...)
				store := typedStore(t, other, dir)
				away := filepath.Clean(dir) + "-away/"
				moved(t, dir, away)
				copyTree(t, away, dir)
				gone(t, dir+"own")
				if how == "made anew" {
					gone(t, away)
				}
				r := runCLI(t, other, dir, "status", "trial.toml")
				line := theOne.FindStringSubmatch(says(r))
				if strings.Contains(says(r), "ajx put-back") || strings.Contains(says(r), "`rm -r ") || line == nil || !strings.Contains(says(r), "this folder is the one") {
					t.Fatal(says(r))
				}
				if r = runCLI(t, other, dir, "put-back", store); r.code == 0 || here(dir+"own/runs/a-r1") {
					t.Fatal(r.code, says(r))
				}
				if r = runCLI(t, first, dir, runTrial...); r.code != 2 || starts(dir) != 2 {
					t.Fatal(r.code, starts(dir), says(r))
				}
				if how == "a clone" { // the first one has all, and goes on
					if r = runCLI(t, other, away, "status", "own"); r.code == 2 || strings.Contains(says(r), "put-back") {
						t.Fatal(r.code, says(r))
					}
					return
				}
				typed(t, other, dir, line[1])
				typed(t, first, dir, asked(t, other, dir, runTrial...))
				if !here(dir+"own/runs/a-r1/report.html") || here(store+"/../here") {
					t.Fatal("the person said so")
				}
				if r = runCLI(t, other, dir, "status", "trial.toml"); strings.Contains(says(r), "put-back") || strings.Contains(says(r), "is a copy") {
					t.Fatal(says(r))
				}
			})
		})
	}
}

// typedStore is where the reports of this trial lie in the store, after its output folder was deleted and while that is asked. It comes back.
func typedStore(t *testing.T, which, dir string) string {
	t.Helper()
	moved(t, dir+"own", notes(dir)+"own")
	back := strings.Fields(asked(t, which, dir, runTrial...))
	gone(t, dir+"own")
	moved(t, notes(dir)+"own", dir+"own")
	return strings.Trim(back[len(back)-1], "'")
}

// TestParityANumberGivenAgainIsAnotherFolder: a folder number comes again after a delete. What ajx kept of the first one goes into no other.
func TestParityANumberGivenAgainIsAnotherFolder(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, beside := ownFilesLost(t, first, false)
		r := runCLI(t, first, dir, runTrial...)
		way := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(says(r) + says(runCLI(t, first, dir, "status", "trial.toml")))
		if way == nil {
			t.Fatal(says(r))
		}
		moved(t, dir, beside+"/first")
		time.Sleep(20 * time.Millisecond)
		copyTree(t, beside+"/first", dir)
		gone(t, dir+"own")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `id = "t"`, `id = "second"`, 1))
		place := strings.Trim(strings.Fields(way[1])[2], "'") + "/place.json" // the disk does that now and then: here the record says it
		is, _ := os.Stat(place)
		record := util.ReadMap(place)
		record["dev"], record["ino"] = util.FileID(dir + "fixture")
		if err := errors.Join(util.WriteJSON(place, record), os.Chtimes(place, is.ModTime(), is.ModTime())); err != nil {
			t.Fatal(err)
		}
		if r = runCLI(t, other, dir, "status", "trial.toml"); strings.Contains(says(r), "ajx put-back "+strings.Fields(way[1])[2]) {
			t.Error(says(r))
		}
		if said := typed(t, other, dir, way[1]); here(dir + "fixture/.env") {
			t.Fatal(said)
		}
	})
}

// TestParityAFolderMadeAnewWithAllFilesIsNotToldOfThem: killed while the worker had deleted files, then the folder was deleted and cloned anew. All files are there.
func TestParityAFolderMadeAnewWithAllFilesIsNotToldOfThem(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, _ := ownFilesLost(t, first, false)
		for i := 0; i < 20 && here(dir+"own/runs/a-r1/project-files"); i++ {
			runCLI(t, other, dir, runTrial...)
			time.Sleep(100 * time.Millisecond)
		}
		kept := notes(dir) + "git"
		put(t, dir+"fixture/.env", "K=1\n")
		put(t, dir+"fixture/sub/b", "b\n")
		copyTree(t, dir, kept)
		gone(t, kept+"/own")
		put(t, dir+"fixture/.env", "K=2\n") // it is lost for this folder, and told
		gone(t, dir)
		copyTree(t, kept, dir)
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"fresh"`, 1))
		for _, which := range []string{first, other} {
			if r := runCLI(t, which, dir, "status", "trial.toml"); strings.Contains(says(r), "Another folder stands") || strings.Contains(says(r), "ajx kept") {
				t.Fatal(which, says(r))
			}
		}
		gone(t, dir+"fixture/.env")
		if r := runCLI(t, other, dir, "status", "trial.toml"); !strings.Contains(says(r), "Another folder stands") || strings.Contains(says(r), "ajx put-back") {
			t.Fatal(says(r))
		}
	})
}

// TestParityOwnFilesOfARenamedProjectBesideTheTrial: the trial stays, the project is renamed and another folder takes its path, and the worker of the killed ajx
// lives. The cleanup that ajx prints looks at the project where it is now.
func TestParityOwnFilesOfARenamedProjectBesideTheTrial(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		beside, note := filepath.Dir(filepath.Clean(dir)), notes(dir)
		project := beside + "/project"
		text := strings.NewReplacer(`fixture_dir = "fixture"`, `fixture_dir = "../project"`, "repetitions = 2", "repetitions = 1", dir+"ws", note+"ws",
			"cp "+note+"good good", "rm -rf "+project+"/.env; echo $$ > HERE/worker.pid; exec sleep 300").Replace(readFile(dir + "trial.toml"))
		put(t, dir+"trial.toml", strings.ReplaceAll(text, "HERE/", dir))
		put(t, project+"/.env", "K=1\n")
		put(t, project+"/a.txt", "a\n")
		worker := killedCommand(t, dir, append(ajxArgv(first), runTrial...)...)
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		moved(t, project, beside+"/renamed")
		put(t, project+"/a.txt", "of somebody else\n")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"../project"`, `"../renamed"`, 1))
		r := runCLI(t, other, dir, "status", "trial.toml")
		line := regexp.MustCompile("`(ajx run [^`]*--stages teardown[^`]*)`|(ajx run [^\n]*--stages teardown[^\\s;.)]*)").FindStringSubmatch(says(r))
		if line == nil {
			t.Fatal(says(r))
		}
		said := typed(t, other, dir, line[1]+line[2])
		if putBack(t, said) {
			said = typed(t, other, dir, line[1]+line[2])
		}
		back := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(said + says(runCLI(t, first, dir, "status", "trial.toml")))
		if back == nil {
			t.Fatal(line, said)
		}
		typed(t, first, dir, back[1])
		if readFile(beside+"/renamed/.env") != "K=1\n" || here(project+"/.env") {
			t.Fatal(back[1])
		}
	})
}

// TestParityStatusOfARenamedOutputFolderNamesNoOther: a clone at the old path has a killed attempt of its own, and its worker lives.
func TestParityStatusOfARenamedOutputFolderNamesNoOther(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, dir+"trial.toml", strings.NewReplacer(dir+"ws", notes(dir)+"ws", dir+"worker.pid", notes(dir)+"worker.pid").Replace(readFile(dir+"trial.toml")))
		killed := func() int {
			put(t, notes(dir)+"slow", "")
			_ = os.Remove(notes(dir) + "starts")
			put(t, notes(dir)+"starts", "x\n")
			if err := os.RemoveAll(dir + "worker.pid"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(notes(dir)+"worker.pid", dir+"worker.pid"); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(notes(dir) + "worker.pid")
			worker := killedCommand(t, dir, append(ajxArgv(first), append(runTrial, "--runs", "a-r1")...)...)
			t.Cleanup(func() { _ = syscall.Kill(worker, syscall.SIGKILL) })
			return worker
		}
		_ = syscall.Kill(killed(), syscall.SIGKILL)
		away := filepath.Clean(dir) + "-away/"
		moved(t, dir, away)
		copyTree(t, away, dir)
		gone(t, dir+"own")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `id = "t"`, `id = "second"`, 1))
		theirs := killed()
		r := runCLI(t, other, away, "status", "own")
		if said := says(r); r.code == 2 || strings.Contains(said, dir+"own") && strings.Contains(said, "An earlier attempt on this project") {
			t.Fatal(r.code, said)
		}
		if syscall.Kill(theirs, 0) != nil {
			t.Fatal("the worker of the other folder was ended")
		}
	})
}

// TestParityACIFolderIsKnownAfterTwoRenames: the reports of `ajx ci --output` went, and the project and the trial's folder were renamed. ajx has them still.
func TestParityACIFolderIsKnownAfterTwoRenames(t *testing.T) {
	dir := copiesTrial(t)
	whole := filepath.Dir(filepath.Clean(dir)) + "/whole"
	copyTree(t, dir, whole+"/one")
	put(t, whole+"/one/trial.toml", strings.Replace(readFile(dir+"trial.toml"), "test ! -e "+notes(dir)+"bad && rm", "rm -f", 1))
	call := func(root, trial string) []string {
		return []string{"ci", root + trial, "--output", root + "/artifacts", "--allow-reuse", "--no-synthesis", "--skip-doctor"}
	}
	moved(t, dir, whole+"/gone")
	put(t, dir+"keep", "") // the worker writes its pid there
	put(t, notes(dir)+"slow", "")
	worker := killedCommand(t, dir, append([]string{goBin}, call(whole, "/one/trial.toml")...)...)
	_ = syscall.Kill(worker, syscall.SIGKILL)
	gone(t, notes(dir)+"slow")
	gone(t, whole+"/artifacts")
	moved(t, whole, whole+"-new")
	moved(t, whole+"-new/one", whole+"-new/two")
	paid := starts(dir)
	if r := runCLI(t, "go", dir, call(whole+"-new", "/two/trial.toml")...); r.code != 2 || starts(dir) != paid || !strings.Contains(says(r), "ajx put-back") {
		t.Fatal(r.code, starts(dir)-paid, says(r))
	}
}

// TestParityACloneEndsNoWorkerThroughASharedFolder: both trials name one output folder outside of the project.
func TestParityACloneEndsNoWorkerThroughASharedFolder(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := printedTrial(t, `echo $$ > HERE/worker.pid; sleep 300`, "true", "true", "")
		beside := filepath.Dir(filepath.Clean(dir))
		put(t, dir+"trial.toml", strings.NewReplacer(`"own"`, `"../results"`, dir+"ws", beside+"/ws").Replace(readFile(dir+"trial.toml")))
		worker := killedCommand(t, dir, append(ajxArgv(first), runTrial...)...)
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		moved(t, dir, beside+"/away")
		copyTree(t, beside+"/away", dir)
		for _, args := range [][]string{{"run", "trial.toml", "--end-left-worker"}, runTrial} {
			if r := runCLI(t, other, dir, args...); syscall.Kill(worker, 0) != nil || r.code == 0 {
				t.Fatal(args, r.code, says(r))
			}
		}
		if r := runCLI(t, other, beside+"/away", "run", "trial.toml", "--end-left-worker"); !ended(worker) {
			t.Fatal(r.code, says(r))
		}
	})
}

// twins are two projects whose files are the same word for word, but for the id, and whose notes are in common.
func twins(t *testing.T, id string) (one, two, note string) {
	t.Helper()
	one = printedTrial(t, `echo $$ > NOTES/worker.pid; [ ! -e NOTES/slow ] || exec sleep 300`, "true", "test ! -e NOTES/bad && rm NOTES/things/$AJX_RUN_TOKEN",
		"[[setup]]\nrun = 'echo $AJX_RUN_TOKEN >> NOTES/starts && touch NOTES/things/$AJX_RUN_TOKEN'\n")
	two, note = filepath.Clean(one)+"-two/", notes(one)
	put(t, one+"trial.toml", strings.NewReplacer("NOTES/", note, one+"ws", note+"ws", `output_dir = "own"`, "output_dir = \"own\"\nrepetitions = 2").Replace(readFile(one+"trial.toml")))
	put(t, note+"things/starts", "")
	copyTree(t, one, two)
	put(t, two+"trial.toml", strings.Replace(readFile(two+"trial.toml"), `id = "t"`, `id = "`+id+`"`, 1))
	return one, two, note
}

// killedTwins: each one's first worker outlived its ajx. Their tokens, by which the notes name them.
func killedTwins(t *testing.T, which, one, two, note string, living bool) (workers []int, tokens []string) {
	t.Helper()
	for _, dir := range []string{one, two} {
		if dir == two && here(one+".ajx-console") { // so that ajx can compare the commands of both
			copyTree(t, one+".ajx-console", two+".ajx-console")
		}
		put(t, note+"slow", "")
		if err := errors.Join(os.RemoveAll(note+"worker.pid"), os.Symlink(note+"worker.pid", dir+"worker.pid")); err != nil {
			t.Fatal(err)
		}
		worker := killedCommand(t, dir, append(ajxArgv(which), runTrial...)...)
		t.Cleanup(func() { _ = syscall.Kill(worker, syscall.SIGKILL) })
		gone(t, note+"slow")
		gone(t, dir+"worker.pid")
		if !living {
			_ = syscall.Kill(worker, syscall.SIGKILL)
			ended(worker)
		}
		workers, tokens = append(workers, worker), append(tokens, util.S(util.ReadMap(dir + "own/runs/a-r1/state.json")["run_token"]))
	}
	return workers, tokens
}

// TestParityANewOutputFolderAfterASwapStillNamesItsOwnWorker: both were killed and their workers live. Each one is told of its own one only, and the printed way ends it.
func TestParityANewOutputFolderAfterASwapStillNamesItsOwnWorker(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		one, two, note := twins(t, "second")
		workers, _ := killedTwins(t, first, one, two, note, true)
		dirs := []string{one, two}
		swapped(t, one, two)
		for i, dir := range []string{two, one} {
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"fresh"`, 1))
			for _, args := range [][]string{{"status", "trial.toml"}, runTrial} {
				r := runCLI(t, other, dir, args...)
				if said := says(r); !strings.Contains(said, "its worker still runs") || strings.Contains(said, "nother folder than this one") || syscall.Kill(workers[1-i], 0) != nil && i == 0 {
					t.Error(args, i, said)
				}
			}
			line := regexp.MustCompile("type `(ajx run [^`]* --stages teardown[^`]*)`").FindStringSubmatch(says(runCLI(t, other, dir, "status", "trial.toml")))
			if line == nil {
				t.Fatal(i, "no way")
			}
			swapped(t, one, two)
			said := typed(t, first, dirs[i], line[1])
			if !ended(workers[i]) || i == 0 && syscall.Kill(workers[1], 0) != nil {
				t.Fatal(workers, i, line[1], said)
			}
			swapped(t, one, two)
		}
	})
}

// TestParityACleanupAfterASwapAndBackIsOfTheOwnAttempt: a run while the names were swapped left nothing behind by which the one cleans up after the other.
func TestParityACleanupAfterASwapAndBackIsOfTheOwnAttempt(t *testing.T) {
	for _, id := range []string{"t", "second"} {
		t.Run(id, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				one, two, note := twins(t, id)
				put(t, two+"fixture/a.txt", "of two\n") // `run` is refused then, and leaves what it laid
				_, tokens := killedTwins(t, first, one, two, note, false)
				swapped(t, one, two)
				if r := runCLI(t, other, one, runTrial...); r.code == 2 {
					t.Error("held by what is not its own:", says(r))
				}
				swapped(t, one, two)
				theirs, all := func() string { // what there is of the other one's attempt: what it made outside, and its worker's files
					state := util.ReadMap(two + "own/runs/a-r1/state.json")
					return fmt.Sprint(here(note+"things/"+tokens[1]), here(util.S(util.Get(state, "paths", "workspace"))), util.Get(state, "teardown", "status"))
				}, ""
				was := theirs()
				for range 3 {
					said := says(runCLI(t, other, one, "status", "trial.toml")) + says(runCLI(t, other, one, runTrial...))
					for _, line := range regexp.MustCompile("`((?:ajx run|touch) [^`]*)`").FindAllStringSubmatch(said, -1) {
						said += typed(t, first, one, line[1])
					}
					all += said
				}
				if theirs() != was || here(note+"things/"+tokens[0]) || strings.Contains(all, tokens[1]) {
					t.Fatal(was, theirs(), tokens, readFile(note+"starts"), all)
				}
				if r := runCLI(t, other, two, runTrial...); r.code == 2 || strings.Contains(says(r), "files are gone") {
					t.Fatal(r.code, says(r))
				}
			})
		})
	}
}

// TestParityThePrintedStatusOfARenamedProjectWorks: its output folder is gone, and a refused run prints where to look.
func TestParityThePrintedStatusOfARenamedProjectWorks(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		killedAtTheSecond(t, first, dir, runTrial...)
		now := filepath.Clean(dir) + "-two/"
		moved(t, dir, now)
		gone(t, now+"own")
		said := says(runCLI(t, other, now, runTrial...))
		if strings.Contains(said, "first move `") {
			moved(t, now, dir)
			defer moved(t, dir, now)
			now = dir
		}
		for _, line := range regexp.MustCompile("`(ajx (?:status|put-back) [^`]*)`").FindAllStringSubmatch(said, -1) {
			if got := typed(t, other, now, line[1]+`; echo "exit $?"`); strings.Contains(got, "exit 2") {
				t.Fatal(line[1], got)
			}
		}
	})
}

// TestParityThePrintedWayAfterTwoRenamesPaysNothingTwice: the output folder and the project have other names, and ajx alone has the finished attempt.
func TestParityThePrintedWayAfterTwoRenamesPaysNothingTwice(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		killedAtTheSecond(t, first, dir, runTrial...)
		made := util.S(util.ReadMap(dir + "own/runs/a-r1/state.json")["run_token"])
		gone(t, dir+"own/runs")
		now := filepath.Clean(dir) + "-two/"
		name := func(from, to, was, is string) { // the project, and then its output folder with the setting
			moved(t, from, to)
			moved(t, to+was, to+is)
			put(t, to+"trial.toml", strings.Replace(readFile(to+"trial.toml"), `"`+was+`"`, `"`+is+`"`, 1))
		}
		name(dir, now, "own", "fresh")
		r := runCLI(t, other, now, runTrial...)
		if r.code != 2 {
			t.Fatal(says(r))
		}
		if said := says(r); strings.Contains(said, "first move `") {
			moved(t, now, dir) // the way names the old output folder, and not the setting
			for _, line := range regexp.MustCompile("`(ajx (?:put-back|run) [^`]*)`").FindAllStringSubmatch(said+says(runCLI(t, other, dir, "status", dir+"own")), -1) {
				typed(t, first, dir, line[1])
			}
			moved(t, dir, now)
		} else {
			typed(t, first, now, aCopy.FindStringSubmatch(said)[1])
			name(now, dir, "fresh", "own") // a-r2 was cut, and `run` says that it can only be finished there
			runCLI(t, other, dir, runTrial...)
			name(dir, now, "own", "fresh")
		}
		if r := runCLI(t, other, now, runTrial...); r.code == 2 || starts(dir) != 2 || util.S(util.ReadMap(now + "fresh/runs/a-r1/state.json")["run_token"]) != made {
			t.Fatal(r.code, starts(dir), says(r))
		}
	})
}

// TestParityARunWhileTheNamesWereSwappedHoldsNobody: each one goes on then, and after the names are back. living: the workers outlived their ajx.
func TestParityARunWhileTheNamesWereSwappedHoldsNobody(t *testing.T) {
	for _, how := range []string{"ended", "living"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				one, two, note := twins(t, "second")
				_, tokens := killedTwins(t, first, one, two, note, how == "living")
				for _, dirs := range [][]string{{two, one}, {one, two}} {
					swapped(t, one, two)
					for i, dir := range dirs {
						r := runCLI(t, other, dir, runTrial...)
						if said := says(r); r.code == 2 || strings.Contains(said, "somebody changed or deleted") || strings.Contains(said, "other files stood") ||
							util.ReadMap(dir + "own/matrix-plan.json")["trial_id"] != []string{"t", "second"}[i] || util.S(util.ReadMap(dir + "own/runs/a-r1/state.json")["run_token"]) != tokens[i] {
							t.Fatal(i, r.code, readFile(note+"starts"), said)
						}
					}
				}
				if n := strings.Count(readFile(note+"starts"), "\n"); n != 4 {
					t.Fatal(n, readFile(note+"starts"))
				}
			})
		})
	}
}

// TestParityARunWhoseFolderGotAnotherNamePutsNothingIntoTheNextOne: a clone comes to the path while the second worker works. The first attempt's reports are of the other.
func TestParityARunWhoseFolderGotAnotherNamePutsNothingIntoTheNextOne(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"slow", "")
		argv := append(ajxArgv(first), runTrial...)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = dir, env()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 600 && !here(dir+"worker.pid"); i++ {
			time.Sleep(50 * time.Millisecond)
		}
		away := filepath.Clean(dir) + "-away/"
		time.Sleep(200 * time.Millisecond)
		moved(t, dir, away)
		copyTree(t, away, dir)
		gone(t, dir+"own")
		worker, _ := strconv.Atoi(strings.TrimSpace(readFile(away + "worker.pid")))
		if worker > 0 {
			_ = syscall.Kill(worker, syscall.SIGKILL)
		}
		_ = cmd.Wait()
		if here(dir+"own/runs/a-r1") || !here(away+"own/runs/a-r1/report.html") {
			t.Fatal(worker, here(dir+"own/runs/a-r1"))
		}
	})
}

// TestParityAStoreOfAnOlderAjxIsFound: it has the name of its path and a record without a birth. Found where it is, and after a rename.
func TestParityAStoreOfAnOlderAjxIsFound(t *testing.T) {
	for _, how := range []string{"there", "renamed"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir := copiesTrial(t)
				killedAtTheSecond(t, first, dir, runTrial...)
				store := filepath.Dir(typedStore(t, other, dir))
				name := sha256.Sum256([]byte(filepath.Clean(dir) + "/own"))
				older := filepath.Dir(store) + "/" + hex.EncodeToString(name[:])[:12]
				record := util.ReadMap(store + "/reports/place.json")
				is, _ := os.Stat(store + "/reports/place.json")
				delete(record, "born")
				delete(util.Map(record["trial"]), "born")
				gone(t, store+"/owner.json")
				if err := errors.Join(util.WriteJSON(store+"/reports/place.json", record), os.Chtimes(store+"/reports/place.json", is.ModTime(), is.ModTime())); err != nil {
					t.Fatal(err)
				}
				moved(t, store, older)
				now := dir
				if how == "renamed" {
					now = filepath.Clean(dir) + "-two/"
					moved(t, dir, now)
				}
				gone(t, now+"own")
				typed(t, first, now, asked(t, other, now, runTrial...))
				if r := runCLI(t, other, now, "status", "own"); !here(now+"own/runs/a-r1/report.html") || strings.Contains(says(r), "put-back") || how == "renamed" && here(older) {
					t.Fatal(says(r))
				}
			})
		})
	}
}

// TestParityARenamedProjectHearsNoNewWord: all ended well. Renamed, or cloned, it says what it would say without that.
func TestParityARenamedProjectHearsNoNewWord(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		if r := runCLI(t, first, dir, runTrial...); !passed(r) {
			t.Fatal(says(r))
		}
		now := filepath.Clean(dir) + "-two/"
		moved(t, dir, now)
		copyTree(t, now, dir) // and the clone stands at the old path
		gone(t, dir+"own")
		for _, at := range []string{now, dir} {
			for _, args := range [][]string{{"status", "trial.toml"}, runTrial} {
				if said := says(runCLI(t, other, at, args...)); strings.Contains(said, "earlier") || strings.Contains(said, "still has") || strings.Contains(said, "nother folder") || strings.Contains(said, "/here") {
					t.Fatal(at, args, said)
				}
			}
		}
		if starts(dir) != 4 {
			t.Fatal(starts(dir))
		}
	})
}

// TestParityANewCheckoutAtTheSamePathRunsInCI: the last job was killed, and the next one gets a checkout of its own there. New attempts are what it orders; with
// --allow-reuse it is asked first.
func TestParityANewCheckoutAtTheSamePathRunsInCI(t *testing.T) {
	dir := copiesTrial(t)
	ci := []string{"ci", "trial.toml", "--no-synthesis", "--skip-doctor"}
	fresh := notes(dir) + "fresh"
	copyTree(t, dir, fresh)
	killedAtTheSecond(t, "go", dir, ci...)
	gone(t, dir)
	copyTree(t, fresh, dir)
	for _, which := range []string{"go", "py"} {
		if r := runCLI(t, which, dir, runTrial...); r.code != 2 || starts(dir) != 2 {
			t.Fatal(which, r.code, starts(dir), says(r))
		}
	}
	if r := runCLI(t, "go", dir, append(ci, "--allow-reuse")...); r.code != 2 || starts(dir) != 2 {
		t.Fatal(r.code, starts(dir), says(r))
	}
	if r := runCLI(t, "go", dir, ci...); r.code == 2 || starts(dir) != 4 {
		t.Fatal(r.code, starts(dir), says(r))
	}
}

// TestParityThePageKnowsAWorkerWhoseReportsWent: they were deleted while it works, and the first reports of this path are of another folder. A stop is offered for it.
func TestParityThePageKnowsAWorkerWhoseReportsWent(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), dir+"worker.pid", notes(dir)+"worker.pid", 2))
		put(t, notes(dir)+"slow", "")
		start := func() *exec.Cmd {
			_ = os.Remove(notes(dir) + "worker.pid")
			cmd := exec.Command(ajxArgv(first)[0], append(ajxArgv(first)[1:], "run", "trial.toml", "--no-synthesis")...)
			cmd.Dir, cmd.Env = dir, env()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			appears(t, notes(dir)+"worker.pid")
			return cmd
		}
		killed := start()
		_ = killed.Process.Kill()
		_ = killed.Wait()
		worker, _ := strconv.Atoi(strings.TrimSpace(readFile(notes(dir) + "worker.pid")))
		_ = syscall.Kill(worker, syscall.SIGKILL)
		away := filepath.Clean(dir) + "-away"
		moved(t, dir, away)
		copyTree(t, away, dir)
		gone(t, dir+"own")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `id = "t"`, `id = "second"`, 1))
		put(t, notes(dir)+"starts", "x\n")
		cmd := start()
		gone(t, dir+"own/runs")
		var state util.M
		if err := json.Unmarshal([]byte(runCLI(t, other, dir, "console", "state", "trial.toml").stdout), &state); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Process.Signal(syscall.SIGINT)
		_ = cmd.Wait()
		if run := util.Maps(state["runs"])[0]; run["current"] != "execute" || run["abandoned"] != nil { // its worker is at work
			t.Fatal(run["id"], run["current"], run["abandoned"])
		}
	})
}

// TestParityTheWordOfAPersonHoldsForOddNames: a blank, a quote and an umlaut in the path (ajx takes no trial with a dollar there). Said in a clone by mistake, the file is the way back.
func TestParityTheWordOfAPersonHoldsForOddNames(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		odd := filepath.Dir(filepath.Clean(dir)) + "/a 'b' \u00fc/"
		put(t, dir+"trial.toml", strings.NewReplacer(dir+"ws", notes(dir)+"ws", dir+"worker.pid", notes(dir)+"worker.pid").Replace(readFile(dir+"trial.toml")))
		moved(t, dir, odd)
		put(t, notes(dir)+"slow", "")
		put(t, notes(dir)+"starts", "x\n")
		if err := os.Symlink(notes(dir)+"worker.pid", odd+"worker.pid"); err != nil {
			t.Fatal(err)
		}
		worker := killedCommand(t, odd, append(ajxArgv(first), runTrial...)...)
		_ = syscall.Kill(worker, syscall.SIGKILL)
		ended(worker)
		gone(t, notes(dir)+"slow")
		gone(t, odd+"worker.pid")
		copyTree(t, odd, notes(dir)+"anew")
		gone(t, odd)
		moved(t, notes(dir)+"anew", odd)
		gone(t, odd+"own")
		said := says(runCLI(t, other, odd, runTrial...))
		line, back := theOne.FindStringSubmatch(said), regexp.MustCompile("`(rm [^`]+/here'?)` takes it back").FindStringSubmatch(said)
		if line == nil || back == nil {
			t.Fatal(said)
		}
		typed(t, other, odd, line[1]+"; "+back[1])
		if r := runCLI(t, first, odd, runTrial...); r.code != 2 || !theOne.MatchString(says(r)) {
			t.Fatal(r.code, says(r))
		}
		typed(t, other, odd, line[1])
		if said = typed(t, first, odd, asked(t, other, odd, runTrial...)); !here(odd + "own/runs/a-r1/state.json") {
			t.Fatal(line[1], said)
		}
	})
}

// TestParityFilesOfARenamedFolderOutliveACloneThatFinishesItsAttempt: the worker deleted files of the project, ajx was killed, the project was renamed, and a clone took
// its path and the results. It finishes the attempt there. The first folder still hears where its files are.
func TestParityFilesOfARenamedFolderOutliveACloneThatFinishesItsAttempt(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir, beside := ownFilesLost(t, first, false)
		kept := regexp.MustCompile(`lie in .([^ ]+/all-[0-9a-f]+/f)`)
		moved(t, dir, beside+"/before")
		copyTree(t, beside+"/before", beside+"/clone")
		moved(t, beside+"/clone", dir)
		gone(t, dir+"own")
		moved(t, beside+"/before/own", dir+"own")
		for range 2 { // the commands of both are the same
			for _, line := range regexp.MustCompile("`(touch [^`]+)`").FindAllStringSubmatch(says(runCLI(t, other, dir, runTrial...)), -1) {
				typed(t, other, dir, line[1])
			}
		}
		if state := util.ReadMap(dir + "own/runs/a-r1/state.json"); util.Get(state, "stages", "archive", "status") != "done" {
			t.Fatal(state["stages"])
		}
		if said := says(runCLI(t, first, dir, "status", "trial.toml")); !strings.Contains(said, "another folder went on with it") || !strings.Contains(said, "/all-") {
			t.Fatal("the clone: ", said)
		}
		said := says(runCLI(t, first, beside+"/before/", "status", "trial.toml"))
		if way := kept.FindStringSubmatch(said); way == nil || readFile(way[1]+"/fixture/.env")+readFile(way[1]+"/.env") != "K=1\n" {
			t.Fatal(way, said)
		}
	})
}

// bytesOf: the sums of all files in these folders, each with one of its names.
func bytesOf(folders ...string) map[string]string {
	sums := map[string]string{}
	for _, folder := range folders {
		_ = filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				sums[util.Sha256Bytes([]byte(readFile(path)))] = path
			}
			return nil
		})
	}
	return sums
}

// TestParityACloneThatSharesTheResultsIsNotPaidInSilence: both trial files name one folder beside them. One was killed and the results are gone: the clone hears whose
// attempts ajx still has, and that it needs a folder of its own. There it runs.
func TestParityACloneThatSharesTheResultsIsNotPaidInSilence(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		out, clone := filepath.Clean(dir)+"-results", notes(dir)+"clone/"
		put(t, dir+"trial.toml", strings.NewReplacer(`"own"`, `"`+out+`"`, dir+"ws", notes(dir)+"ws").Replace(readFile(dir+"trial.toml")))
		copyTree(t, dir, clone)
		killedAtTheSecond(t, first, dir, runTrial...)
		gone(t, out)
		paid := starts(dir)
		r := runCLI(t, other, clone, runTrial...)
		way := regexp.MustCompile("`(ajx status [^`]*trial.toml'?)`").FindStringSubmatch(says(r))
		if r.code != 2 || starts(dir) != paid || way == nil || !strings.Contains(says(r), "the same output_dir") || strings.Contains(says(r), "put-back") {
			t.Fatal(r.code, starts(dir), paid, says(r))
		}
		if said := typed(t, first, clone, way[1]); !strings.Contains(said, "put-back") {
			t.Fatal(said)
		}
		put(t, clone+"trial.toml", strings.Replace(readFile(clone+"trial.toml"), out, out+"2", 1))
		if r := runCLI(t, other, clone, runTrial...); r.code == 2 || starts(dir) != paid+2 {
			t.Fatal(r.code, starts(dir), paid, says(r))
		}
	})
}

// TestParityAnAttemptInThePathOfARunningOneIsMovedAside: while the worker of the one works, another project with a finished attempt takes its path. That run goes on
// writing there, and nothing of the finished attempt is lost.
func TestParityAnAttemptInThePathOfARunningOneIsMovedAside(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		one, two, note := twins(t, "second")
		if r := runCLI(t, other, two, runTrial...); r.code == 2 {
			t.Fatal(says(r))
		}
		was := bytesOf(two + "own/")
		put(t, note+"slow", "")
		gone(t, note+"worker.pid")
		cmd := exec.Command(ajxArgv(first)[0], append(ajxArgv(first)[1:], runTrial...)...)
		cmd.Dir, cmd.Env = one, env()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		appears(t, note+"worker.pid")
		gone(t, note+"slow")
		time.Sleep(200 * time.Millisecond)
		swapped(t, one, two)
		worker, _ := strconv.Atoi(strings.TrimSpace(readFile(note + "worker.pid")))
		_ = syscall.Kill(worker, syscall.SIGKILL)
		_ = cmd.Wait()
		now := bytesOf(one, two)
		for sum, file := range was {
			if now[sum] == "" {
				t.Error("lost:", file)
			}
		}
	})
}

// TestParityAnAttemptFinishedInAFolderMadeAnewIsNotAskedForAgain: results beside the project, killed, the trial's folder made anew, and the attempt finished there as
// printed. Later the results are deleted for a fresh start: nothing is owed and nothing is asked.
func TestParityAnAttemptFinishedInAFolderMadeAnewIsNotAskedForAgain(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		out := filepath.Clean(dir) + "-results"
		put(t, dir+"trial.toml", strings.NewReplacer(`"own"`, `"`+out+`"`, dir+"ws", notes(dir)+"ws").Replace(readFile(dir+"trial.toml")))
		killedAtTheSecond(t, first, dir, runTrial...)
		gone(t, dir+"worker.pid")
		copyTree(t, dir, notes(dir)+"anew")
		gone(t, dir)
		moved(t, notes(dir)+"anew", dir)
		for range 3 {
			for _, line := range regexp.MustCompile("`(touch [^`]+)`").FindAllStringSubmatch(says(runCLI(t, other, dir, runTrial...)), -1) {
				typed(t, other, dir, line[1])
			}
		}
		if r := runCLI(t, first, dir, "status", "trial.toml"); strings.Contains(says(r), "not confirmed") || strings.Contains(says(r), "nother folder than this one") {
			t.Fatal(says(r))
		}
		paid := starts(dir)
		gone(t, out)
		if r := runCLI(t, other, dir, runTrial...); r.code == 2 || starts(dir) != paid+2 || strings.Contains(says(r), "a second time") {
			t.Fatal(r.code, starts(dir), paid, says(r))
		}
	})
}

// TestParityARecordOfTheFutureTellsNothing: the clock was set back after ajx was killed. The folder is not taken for another one, and nothing is paid in silence.
func TestParityARecordOfTheFutureTellsNothing(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		killedAtTheSecond(t, first, dir, runTrial...)
		store := filepath.Dir(typedStore(t, other, dir))
		for _, file := range []string{"/owner.json", "/reports/place.json"} {
			record, later := util.ReadMap(store+file), time.Now().Add(time.Hour)
			delete(record, "born")
			delete(util.Map(record["trial"]), "born")
			if err := errors.Join(util.WriteJSON(store+file, record), os.Chtimes(store+file, later, later)); err != nil {
				t.Fatal(err)
			}
		}
		gone(t, dir+"own")
		if r := runCLI(t, other, dir, runTrial...); r.code != 2 || starts(dir) != 2 {
			t.Fatal(r.code, starts(dir), says(r))
		}
	})
}
