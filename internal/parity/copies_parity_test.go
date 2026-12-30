package parity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The copies that ajx keeps of reports (docs: "Reports that a later attempt deletes"): one rule, and each test here is a part of it.

// copiesTrial has two attempts. The worker's work is right while `good` is there; the second one waits while `slow` is there; the cleanup fails
// while `bad` is there, and removes what the setup made for this very attempt.
func copiesTrial(t *testing.T) string {
	t.Helper()
	dir := printedTrial(t, `echo x >> NOTES/starts; cp NOTES/good good; n=$(wc -l < NOTES/starts); [ $n -lt 2 ] || [ ! -e NOTES/slow ] || { echo $$ > HERE/worker.pid; exec sleep 300; }`,
		"test -e good", "[ ! -e NOTES/slowclean ] || { echo $$ > HERE/worker.pid; exec sleep 300; }; test ! -e NOTES/bad && rm NOTES/things/$AJX_RUN_TOKEN", "[[setup]]\nrun = 'mkdir -p NOTES/things && touch NOTES/things/$AJX_RUN_TOKEN'\n")
	trial := strings.Replace(readFile(dir+"trial.toml"), `output_dir = "own"`, "output_dir = \"own\"\nrepetitions = 2", 1)
	put(t, dir+"trial.toml", strings.ReplaceAll(trial, "NOTES/", notes(dir)))
	put(t, notes(dir)+"good", "")
	return dir
}

// notes lie beside the trial's folder, so none counts as a changed file.
func notes(dir string) string { return filepath.Clean(dir) + "-notes/" }

func starts(dir string) int { return strings.Count(readFile(notes(dir)+"starts"), "x") }

// passed: both attempts did. The exit code is 1 all the same, as this trial has no journey.
func passed(r result) bool { return strings.Count(r.stdout, "  succeeded") == 2 }

func things(dir string) int { all, _ := os.ReadDir(notes(dir) + "things"); return len(all) }

// killedAtTheSecond: the first attempt is finished, and ajx is killed while the second worker works. That one is dead too.
func killedAtTheSecond(t *testing.T, which, dir string, args ...string) {
	t.Helper()
	put(t, notes(dir)+"slow", "")
	worker := killedCommand(t, dir, append(ajxArgv(which), args...)...)
	_ = syscall.Kill(worker, syscall.SIGKILL)
	if !ended(worker) {
		t.Fatal("the worker runs on")
	}
	if err := os.Remove(notes(dir) + "slow"); err != nil {
		t.Fatal(err)
	}
}

var aCopy = regexp.MustCompile("`(ajx put-back [^`]+/reports[^`]*)`")

// asked: a command starts nothing, ends with 2 and prints the way back.
func asked(t *testing.T, which, dir string, args ...string) (putBack string) {
	t.Helper()
	before := strings.Count(readFile(dir+"starts")+readFile(notes(dir)+"starts"), "x")
	r := runCLI(t, which, dir, args...)
	after := strings.Count(readFile(dir+"starts")+readFile(notes(dir)+"starts"), "x")
	found := aCopy.FindStringSubmatch(r.stdout + r.stderr)
	if r.code != 2 || after != before || found == nil {
		t.Fatalf("%s %v: exit %d, %d workers\n%s%s", which, args, r.code, after-before, r.stdout, r.stderr)
	}
	return found[1]
}

// chosen does what the question names, word for word and in its order: the first way, or the one for who does not need the copy.
func chosen(t *testing.T, which, dir string, needed bool) {
	t.Helper()
	last := ""
	for range 6 {
		r := runCLI(t, which, dir, runTrial...)
		_, said, _ := strings.Cut(r.stdout+r.stderr, " ajx was killed, or")
		if r.code != 2 || said == "" {
			t.Fatal(r.code, r.stdout, r.stderr)
		}
		_, rest, _ := strings.Cut(said, "If you do not need that: ")
		rest, back, _ := strings.Cut(rest, "This puts back")
		if needed {
			rest, _, _ = strings.Cut(back, "Until then")
		}
		for _, command := range regexp.MustCompile("`((?:ajx|rm) [^`]+)`").FindAllStringSubmatch(rest, -1) {
			if last = typed(t, which, dir, command[1]); putBack(t, last) {
				last = typed(t, which, dir, command[1])
			}
			last = command[1] + "\n" + last
		}
		if r := runCLI(t, which, dir, "status", "trial.toml"); !aCopy.MatchString(r.stdout) {
			return
		}
	}
	t.Fatal("it asks on", last)
}

func bothWays(t *testing.T, test func(t *testing.T, first, other string)) {
	for _, first := range []string{"py", "go"} {
		t.Run(first, func(t *testing.T) { test(t, first, map[string]string{"py": "go", "go": "py"}[first]) })
	}
}

var runTrial = []string{"run", "trial.toml", "--no-synthesis"}

// TestParityADeletedAttemptNeverCountsAfterAnEnd: its cleanup had failed. It is made anew here, or in another folder that is renamed, and the
// new one counts. The cleanup of the old one is named until it is done from ajx's copy, and that touches nothing of the new one.
func TestParityADeletedAttemptNeverCountsAfterAnEnd(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"here", "renamed"} {
			t.Run(how, func(t *testing.T) {
				dir := copiesTrial(t)
				put(t, notes(dir)+"bad", "")
				if r := runCLI(t, first, dir, runTrial...); r.code != 1 || starts(dir) != 2 {
					t.Fatal(r.code, r.stdout, r.stderr)
				}
				copyTree(t, dir+"own", notes(dir)+"backup") // a look at that says nothing of the cleanup
				runCLI(t, other, dir, "status", notes(dir)+"backup")
				gone := os.RemoveAll(dir + "own")
				if err := errors.Join(gone, os.Remove(notes(dir)+"bad"), os.Remove(notes(dir)+"good")); err != nil { // what is made now is wrong
					t.Fatal(err)
				}
				if first == "go" {
					if r := runCLI(t, other, dir, "status", "trial.toml"); strings.Contains(r.stdout, "succeeded") || !strings.Contains(r.stdout, "a-r2") {
						t.Fatal(r.stdout, r.stderr)
					}
				}
				trial := readFile(dir + "trial.toml")
				if how == "renamed" {
					put(t, dir+"trial.toml", strings.Replace(trial, `"own"`, `"own2"`, 1))
				}
				runCLI(t, other, dir, runTrial...)
				if how == "renamed" {
					put(t, dir+"trial.toml", trial)
					if err := os.Rename(dir+"own2", dir+"own"); err != nil {
						t.Fatal(err)
					}
				}
				r := runCLI(t, first, dir, runTrial...)
				if starts(dir) != 4 || strings.Contains(r.stdout, "succeeded") || here(dir+"own/replaced") {
					t.Fatalf("exit %d, %d workers\n%s%s", r.code, starts(dir), r.stdout, r.stderr)
				}
				if ci := runCLI(t, "go", dir, "ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor"); ci.code != 1 || !strings.Contains(ci.stdout+ci.stderr, "cleanup is not confirmed") {
					t.Fatal(ci.code, ci.stdout, ci.stderr)
				}
				state := readFile(dir + "own/runs/a-r1/state.json")
				for things(dir) > 0 {
					before := things(dir)
					said := runCLI(t, other, dir, "status", "trial.toml").stdout
					command := regexp.MustCompile("`(ajx run [^`]*/ajx/kept/[^`]*--stages [^`]+)`").FindStringSubmatch(said)
					if command == nil {
						t.Fatal(before, said)
					}
					if said = typed(t, first, dir, command[1]); putBack(t, said) {
						said = typed(t, first, dir, command[1])
					}
					if things(dir) != before-1 {
						t.Fatal(command[1], said)
					}
				}
				if last := runCLI(t, first, dir, "status", "trial.toml"); strings.Contains(last.stdout, "not confirmed") || readFile(dir+"own/runs/a-r1/state.json") != state {
					t.Error(last.stdout)
				}
			})
		}
	})
}

// TestParityAfterAKillAjxAsks: reports are missing, or others stand there. Nothing starts and no verdict is told until the person chose.
func TestParityAfterAKillAjxAsks(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"nothing", "all", "one file", "one file of the killed one", "older"} {
			for _, then := range []string{"put back", "deleted"} {
				if how == "nothing" && then == "deleted" {
					continue
				}
				t.Run(how+" "+then, func(t *testing.T) {
					dir := copiesTrial(t)
					if how == "older" { // one that was right; today's is wrong
						if r := runCLI(t, first, dir, runTrial...); !passed(r) {
							t.Fatal(r.stdout, r.stderr)
						}
						if err := errors.Join(os.Rename(dir+"own", dir+"older"), os.Remove(notes(dir)+"good"), os.Remove(notes(dir)+"starts")); err != nil {
							t.Fatal(err)
						}
					}
					killedAtTheSecond(t, first, dir, runTrial...)
					file := dir + "own/runs/a-r1/events.jsonl"
					if how == "one file of the killed one" { // a run looks at the project for it: it asks before that brings anything back
						file = dir + "own/runs/a-r2/setup.json"
					}
					switch how {
					case "all":
						_ = os.RemoveAll(dir + "own")
					case "one file", "one file of the killed one":
						if err := os.Remove(file); err != nil {
							t.Fatal(err)
						}
					case "older":
						_ = os.RemoveAll(dir + "own/runs/a-r1")
						copyTree(t, dir+"older/runs/a-r1", dir+"own/runs/a-r1")
					case "nothing":
						r := runCLI(t, other, dir, runTrial...)
						if strings.Contains(r.stdout+r.stderr, "put-back") || starts(dir) != 2 {
							t.Fatal(r.stdout, r.stderr)
						}
						return
					}
					asked(t, other, dir, runTrial...)
					if trial := readFile(dir + "trial.toml"); how != "all" { // a slip in the trial file: that run is refused, and the question stands
						put(t, dir+"trial.toml", strings.Replace(trial, `product = "`, `product = "x`, 1))
						if r := runCLI(t, first, dir, runTrial...); r.code != 2 || readFile(dir+"trial.toml") == trial {
							t.Fatal(r.code, r.stdout, r.stderr)
						}
						put(t, dir+"trial.toml", trial)
						asked(t, first, dir, runTrial...)
					}
					asked(t, "go", dir, "ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor")
					asked(t, "go", dir, "results", "trial.toml")
					asked(t, first, dir, "report", "trial.toml")
					if how != "all" {
						asked(t, "go", dir, "compare", "own/runs/a-r1", dir+"fixture/..")
						if err := os.Symlink("own/runs/a-r1", dir+"latest"); err != nil {
							t.Fatal(err)
						}
						asked(t, "go", dir, "compare", "latest", "latest")
						asked(t, "go", dir, "compare", "trial.toml", "trial.toml", "--json")
					}
					for _, which := range []string{first, other} {
						if r := runCLI(t, which, dir, "doctor", "trial.toml", "--offline"); r.code == 0 || !aCopy.MatchString(r.stdout+r.stderr) {
							t.Fatal(which, r.code, r.stdout, r.stderr)
						}
					}
					if r := runCLI(t, first, dir, "status", "trial.toml"); r.code != 1 || !aCopy.MatchString(r.stdout) || how != "all" && !strings.Contains(r.stdout, "in question") || how == "older" && strings.Contains(r.stdout, "succeeded") {
						t.Fatal(r.code, r.stdout, r.stderr)
					}
					for _, which := range []string{first, other} { // the console starts nothing either, and has no verdict for it
						r := runCLI(t, which, dir, "console", "since", "trial.toml")
						var doc struct {
							Output struct{ Blocker string }
							Plan   struct{ Sha string }
							Runs   []map[string]any
						}
						if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil || !aCopy.MatchString(doc.Output.Blocker) {
							t.Fatal(which, err, doc, r.stdout, r.stderr)
						}
						for _, run := range doc.Runs {
							if run["id"] == filepath.Base(filepath.Dir(file)) && run["verified"] != nil {
								t.Fatal(which, run)
							}
						}
						asked(t, which, dir, "console", "again", "trial.toml", "--same-folder", "--plan", doc.Plan.Sha, "--quote", "yes", "--accept-warnings")
					}
					if chosen(t, other, dir, then == "put back"); then == "put back" {
						if !here(file) {
							t.Fatal("it is not back")
						}
						if how == "older" && !here(dir+"own/replaced") {
							t.Error("the others were not kept")
						}
					}
					r := runCLI(t, first, dir, runTrial...)
					want := 2
					if how == "all" && then == "deleted" {
						want = 4
					}
					if starts(dir) != want || strings.Contains(r.stdout+r.stderr, "put-back") || then == "deleted" && here(file) && strings.HasPrefix(how, "one file") {
						t.Fatalf("exit %d, %d workers\n%s%s", r.code, starts(dir), r.stdout, r.stderr)
					}
				})
			}
		}
	})
}

// TestParityPlainCIAfterAKillBeginsAnew: the folder is empty and new attempts are ordered. The copy is named once and stays.
func TestParityPlainCIAfterAKillBeginsAnew(t *testing.T) {
	dir := copiesTrial(t)
	ci := []string{"ci", "trial.toml", "--no-synthesis", "--skip-doctor"}
	killedAtTheSecond(t, "go", dir, ci...)
	if r := runCLI(t, "go", dir, ci...); r.code != 2 || starts(dir) != 2 { // it holds attempts
		t.Fatal(r.code, r.stdout, r.stderr)
	}
	if err := os.RemoveAll(dir + "own"); err != nil {
		t.Fatal(err)
	}
	put(t, dir+"own/index.html", "a page of mine\n") // it is refused for that, and the question still stands
	if r := runCLI(t, "go", dir, ci...); r.code != 2 || !strings.Contains(r.stdout+r.stderr, "index.html") {
		t.Fatal(r.code, r.stdout, r.stderr)
	}
	asked(t, "go", dir, runTrial...)
	if err := os.Remove(dir + "own/index.html"); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, "go", dir, ci...)
	kept := regexp.MustCompile("`(/[^`]*/ajx/kept/[^`]+)`").FindStringSubmatch(r.stdout + r.stderr)
	if r.code != 0 || starts(dir) != 4 || kept == nil || !here(kept[1]+"/runs/a-r1/report.html") {
		t.Fatalf("exit %d, %d workers\n%s%s", r.code, starts(dir), r.stdout, r.stderr)
	}
}

// TestParityOldAttemptsAreNeverOfTodaysFiles: a cleanup is owed, and git brings back older attempts, with their record or alone.
func TestParityOldAttemptsAreNeverOfTodaysFiles(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"all", "one attempt"} {
			t.Run(how, func(t *testing.T) {
				dir := copiesTrial(t)
				if r := runCLI(t, first, dir, runTrial...); !passed(r) {
					t.Fatal(r.stdout, r.stderr)
				}
				if err := os.Rename(dir+"own", dir+"older"); err != nil {
					t.Fatal(err)
				}
				put(t, dir+"fixture/a.txt", "another\n")
				put(t, notes(dir)+"bad", "")
				runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
				from, to := dir+"older", dir+"own"
				if how == "one attempt" {
					from, to = from+"/runs/a-r2", to+"/runs/a-r2"
				}
				_ = os.RemoveAll(to)
				copyTree(t, from, to)
				if err := os.Remove(notes(dir) + "bad"); err != nil {
					t.Fatal(err)
				}
				for _, which := range []string{first, other} {
					if r := runCLI(t, which, dir, "status", "trial.toml"); !strings.Contains(r.stdout, map[string]string{"all": "CHANGED SINCE THESE RUNS", "one attempt": "cannot tell from which files these attempts were made: a-r2"}[how]) {
						t.Fatal(r.code, r.stdout, r.stderr)
					}
				}
				before := starts(dir)
				r := runCLI(t, "go", dir, "ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor")
				if (r.code == 0) != (how == "one attempt") || starts(dir) != before {
					t.Fatal(r.code, r.stdout, r.stderr)
				}
				for _, file := range []string{"ci-summary.md", "ci-result.json"} { // a line, no refusal: right work from two machines looks the same
					if text := readFile(dir + "own/" + file); how == "one attempt" && !strings.Contains(text, "cannot tell from which files these attempts were made: a-r2") {
						t.Error(file, text)
					}
				}
			})
		}
	})
}

// TestParityEmptyFoldersAreNoAttempt: a branch switch takes the files of an attempt and leaves its folders, or `rm -rf runs/NAME-r2/*` leaves a file
// of the desktop. A link is no such thing.
func TestParityEmptyFoldersAreNoAttempt(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for how, does := range map[string]string{"branch": "find own/runs/a-r2 ! -type d -delete; mkdir -p own/runs/a-r2/extract.reporter/config",
			"desktop": "rm -rf own/runs/a-r2/*; touch own/runs/a-r2/.DS_Store own/runs/a-r2/.ajx-room", "link": "rm -rf own/runs/a-r2/*; ln -s ../../../fixture own/runs/a-r2/.DS_Store"} {
			t.Run(how, func(t *testing.T) {
				dir := copiesTrial(t)
				if r := runCLI(t, first, dir, runTrial...); !passed(r) {
					t.Fatal(r.stdout, r.stderr)
				}
				typed(t, first, dir, does)
				if how == "link" {
					if r := runCLI(t, other, dir, runTrial...); r.code != 2 || starts(dir) != 2 {
						t.Fatal(r.code, starts(dir), r.stdout, r.stderr)
					}
					return
				}
				for _, args := range [][]string{{"status", "trial.toml"}, {"doctor", "trial.toml"}} {
					if r := runCLI(t, other, dir, args...); r.code == 2 || strings.Contains(r.stdout+r.stderr, "a-r2/state.json") {
						t.Fatal(args, r.stdout, r.stderr)
					}
				}
				if r := runCLI(t, first, dir, runTrial...); !passed(r) || starts(dir) != 3 {
					t.Fatal(r.code, starts(dir), r.stdout, r.stderr)
				}
			})
		}
	})
}

// toStart: the attempts of which the console says that a start makes them, and all else that it knows.
func toStart(t *testing.T, which, dir string) (ids []string, said string) {
	t.Helper()
	r := runCLI(t, which, dir, "console", "since", "trial.toml")
	var doc struct {
		Output struct {
			ToStart []string `json:"to_start"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		t.Fatal(err, r.stdout, r.stderr)
	}
	return doc.Output.ToStart, r.stdout
}

// TestParityTheConsoleNamesEachStart: an attempt whose cleanup had failed is deleted, or another trial is written over the old one. What the console
// says that it starts is what a run starts.
func TestParityTheConsoleNamesEachStart(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, how := range []string{"one of two", "both", "another trial", "another trial after a kill"} {
			t.Run(how, func(t *testing.T) {
				dir := copiesTrial(t)
				if how == "another trial after a kill" {
					killedAtTheSecond(t, first, dir, runTrial...)
				} else {
					put(t, notes(dir)+"bad", "")
					runCLI(t, first, dir, runTrial...)
					if err := os.Remove(notes(dir) + "bad"); err != nil {
						t.Fatal(err)
					}
				}
				want, gone := 2, dir+"own"
				if how == "one of two" {
					want, gone = 1, dir+"own/runs/a-r2"
				}
				if err := os.RemoveAll(gone); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(how, "another") {
					put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `id = "t"`, `id = "other"`, 1))
				}
				for _, which := range []string{first, other} {
					if ids, said := toStart(t, which, dir); len(ids) != want {
						t.Fatal(which, ids, said)
					}
				}
				before := starts(dir)
				r := runCLI(t, other, dir, runTrial...)
				if starts(dir)-before != want || strings.Contains(r.stdout+r.stderr, "put-back") || !strings.Contains(r.stdout+r.stderr, "/ajx/kept/") {
					t.Fatalf("exit %d, %d workers\n%s%s", r.code, starts(dir)-before, r.stdout, r.stderr)
				}
			})
		}
	})
}

// TestParityAFinishedFolderInThePlaceOfAKilledOne: it was made in another folder and renamed. Nothing is paid before the answer, and it stays.
func TestParityAFinishedFolderInThePlaceOfAKilledOne(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		killedAtTheSecond(t, first, dir, runTrial...)
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		trial := readFile(dir + "trial.toml")
		put(t, dir+"trial.toml", strings.Replace(trial, `"own"`, `"own2"`, 1))
		if r := runCLI(t, other, dir, runTrial...); !passed(r) {
			t.Fatal(r.stdout, r.stderr)
		}
		put(t, dir+"trial.toml", trial)
		if err := os.Rename(dir+"own2", dir+"own"); err != nil {
			t.Fatal(err)
		}
		asked(t, first, dir, runTrial...)
		chosen(t, other, dir, false)
		before := starts(dir)
		if r := runCLI(t, first, dir, runTrial...); !passed(r) || starts(dir) != before || here(dir+"own/replaced") {
			t.Fatalf("exit %d, %d workers\n%s%s", r.code, starts(dir)-before, r.stdout, r.stderr)
		}
	})
}

// TestParityAnAttemptWithoutItsStateHasACheapWayOut: git brings hand-picked pages of an attempt that never ran. The line names what costs nothing first.
func TestParityAnAttemptWithoutItsStateHasACheapWayOut(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
		put(t, dir+"own/runs/a-r2/report.html", "an older one\n")
		for _, args := range [][]string{runTrial, {"status", "trial.toml"}} {
			r := runCLI(t, other, dir, args...)
			way := regexp.MustCompile("never ran, or you do not need it: `(rm -r [^`]+/own/runs/a-r2)`").FindStringSubmatch(r.stdout + r.stderr)
			if r.code != 2 || starts(dir) != 1 || way == nil {
				t.Fatal(r.code, r.stdout, r.stderr)
			}
			if args[0] == "status" {
				typed(t, other, dir, way[1])
			}
		}
		if r := runCLI(t, first, dir, runTrial...); !passed(r) || starts(dir) != 2 {
			t.Fatal(starts(dir), r.stdout, r.stderr)
		}
	})
}

// TestParityNoAnswerLosesACleanup: each command that the question prints is typed alone, on a scene of its own. The cleanup can be done after it.
func TestParityNoAnswerLosesACleanup(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for n, done := -2, false; !done; n++ {
			dir := copiesTrial(t)
			killedAtTheSecond(t, first, dir, runTrial...)
			if err := os.RemoveAll(dir + "own"); err != nil {
				t.Fatal(err)
			}
			r := runCLI(t, other, dir, runTrial...)
			answers := regexp.MustCompile("`((?:ajx|rm) [^`]+)`").FindAllStringSubmatch(r.stdout+r.stderr, -1)
			if done = n == len(answers)-1; len(answers) < 3 || !strings.Contains(r.stdout+r.stderr, "Until then the cleanup waits") || things(dir) != 1 {
				t.Fatal(answers, things(dir), r.stdout, r.stderr)
			}
			if n < 0 { // the cleanup does not end well there at first, and the person takes the other answer then
				how, cleanup := map[int]string{-2: "slowclean", -1: "bad"}[n], ""
				for _, answer := range answers {
					if strings.Contains(answer[1], " --stages ") {
						cleanup = answer[1]
					}
				}
				put(t, notes(dir)+how, "")
				if how == "bad" {
					typed(t, other, dir, cleanup)
				} else { // ajx is killed in it
					_ = os.Remove(dir + "worker.pid")
					words := strings.Fields(cleanup)
					if left := killedCommand(t, dir, append(ajxArgv(other), words[1:]...)...); syscall.Kill(left, syscall.SIGKILL) != nil || !ended(left) {
						t.Fatal("the cleanup runs on")
					}
				}
				if err := os.Remove(notes(dir) + how); err != nil {
					t.Fatal(err)
				}
				typed(t, other, dir, answers[len(answers)-1][1])
				if r := runCLI(t, first, dir, "status", "trial.toml"); strings.Contains(r.stdout, "is a copy") {
					t.Fatal(r.stdout)
				}
				if r := runCLI(t, first, dir, runTrial...); aCopy.MatchString(r.stdout + r.stderr) {
					t.Fatal("it asks again", r.stdout, r.stderr)
				}
			} else {
				typed(t, other, dir, answers[n][1])
			}
			for range 4 {
				if things(dir) == 0 {
					break
				}
				said := runCLI(t, first, dir, "status", "trial.toml").stdout
				for _, command := range regexp.MustCompile("`(ajx run [^`]*--stages [^`]+)`").FindAllStringSubmatch(regexp.MustCompile("Repair it with: (.*)").ReplaceAllString(said, "`$1 --stages teardown,release,archive`"), -1) {
					if strings.Contains(command[1], "--cleaned-by-hand") {
						continue
					}
					if out := typed(t, first, dir, strings.ReplaceAll(command[1], "<trial>", "trial.toml")); putBack(t, out) {
						typed(t, first, dir, strings.ReplaceAll(command[1], "<trial>", "trial.toml"))
					}
				}
				if way := "ajx run <trial> --runs <attempt> --stages teardown,render"; strings.Contains(said, way) && strings.Contains(said, "CLEANUP NOT CONFIRMED a-r2") {
					typed(t, first, dir, strings.NewReplacer("<trial>", "trial.toml", "<attempt>", "a-r2").Replace(way))
				}
				putBack(t, said)
			}
			if things(dir) != 0 {
				t.Fatalf("%d of %v: the cleanup is lost\n%s", n, answers, runCLI(t, first, dir, "status", "trial.toml").stdout)
			}
		}
	})
}

// TestParityReportsLostWithoutACopyAreNotThere: a command of attempt 2 deletes attempt 1 and ajx's copies. It counts as one that never ran.
func TestParityReportsLostWithoutACopyAreNotThere(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "cp "+notes(dir)+"good good;",
			"cp "+notes(dir)+"good good; [ ! -e "+notes(dir)+"wipe ] || rm -rf "+dir+"own/runs/a-r1 $(grep -ls "+dir+" $HOME/.local/state/ajx/kept/*/reports/matrix-plan.json | xargs -r dirname);", 1))
		runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
		put(t, notes(dir)+"wipe", "")
		r := runCLI(t, first, dir, append(runTrial, "--runs", "a-r2")...)
		if strings.Count(r.stdout, "NOTE the reports of a-r1 are gone") != 1 || here(dir+"own/runs/a-r1/state.json") {
			t.Fatal(r.stdout, r.stderr)
		}
		if err := os.Remove(notes(dir) + "wipe"); err != nil {
			t.Fatal(err)
		}
		if r := runCLI(t, other, dir, "status", "trial.toml"); strings.Count(r.stdout, "  succeeded") != 1 {
			t.Error(r.stdout, r.stderr)
		}
		if r := runCLI(t, "go", dir, "results", "trial.toml"); strings.Contains(r.stdout, "2 verified") {
			t.Error(r.stdout, r.stderr)
		}
		runCLI(t, other, dir, "report", "trial.toml")
		if page := readFile(dir + "own/matrix.md"); strings.Contains(page, "a-r1") || !strings.Contains(page, " 1 run(s)") {
			t.Error(page)
		}
		if ids, said := toStart(t, other, dir); len(ids) != 1 || ids[0] != "a-r1" {
			t.Error(ids, said)
		}
		before := starts(dir)
		r = runCLI(t, other, dir, runTrial...)
		if starts(dir)-before != 1 {
			t.Fatal(starts(dir)-before, r.stdout, r.stderr)
		}
	})
}

// TestParityAFileOfThePersonIsNamedAfterEachAnswer: a command of the trial deleted it in the project, ajx was killed, and the output folder is gone.
func TestParityAFileOfThePersonIsNamedAfterEachAnswer(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		for _, answer := range []string{"cleanup", "ci"} {
			dir := copiesTrial(t)
			put(t, dir+"fixture/mine.txt", "mine\n")
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "run = 'mkdir -p ", "run = 'rm -f "+dir+"fixture/mine.txt; mkdir -p ", 1))
			killedAtTheSecond(t, first, dir, runTrial...)
			if err := os.RemoveAll(dir + "own"); err != nil || here(dir+"fixture/mine.txt") {
				t.Fatal(err)
			}
			if answer == "ci" {
				runCLI(t, "go", dir, "ci", "trial.toml", "--no-synthesis", "--skip-doctor")
			} else {
				r := runCLI(t, other, dir, runTrial...)
				command := regexp.MustCompile("`(ajx run [^`]*/ajx/kept/[^`]*--stages [^`]+)`").FindStringSubmatch(r.stdout + r.stderr)
				if command == nil {
					t.Fatal(r.stdout, r.stderr)
				}
				typed(t, other, dir, command[1])
			}
			said := runCLI(t, first, dir, "status", "trial.toml").stdout
			back := regexp.MustCompile("mine.txt[^`]*`(ajx put-back [^`]+)`").FindStringSubmatch(said)
			if back == nil {
				t.Fatal(answer, said)
			}
			if typed(t, other, dir, back[1]); readFile(dir+"fixture/mine.txt") != "mine\n" {
				t.Error(answer, back[1])
			}
		}
	})
}

// TestParityTheCleanupOfOneAttemptWaitsForNoOther: both owe theirs, and one of them was deleted.
func TestParityTheCleanupOfOneAttemptWaitsForNoOther(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		put(t, notes(dir)+"bad", "")
		runCLI(t, first, dir, append(runTrial, "--keep-workspace")...)
		if err := errors.Join(os.Remove(notes(dir)+"bad"), os.RemoveAll(dir+"own/runs/a-r1")); err != nil {
			t.Fatal(err)
		}
		said := runCLI(t, other, dir, "status", "trial.toml").stdout
		command := regexp.MustCompile("`(ajx run [^`]*/ajx/kept/[^`]*--runs a-r1 --stages [^`]+)`").FindStringSubmatch(said)
		if command == nil || things(dir) != 2 {
			t.Fatal(things(dir), said)
		}
		if said = typed(t, other, dir, command[1]); things(dir) != 1 {
			t.Fatal(command[1], said)
		}
	})
}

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
