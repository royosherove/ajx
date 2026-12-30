package parity

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// The copies that ajx keeps of reports (docs: "Reports that a later attempt deletes"): one rule, and each test here is a part of it.

// copiesTrial has two attempts. The worker's work is right while `good` is there; the second one waits while `slow` is there; the cleanup fails
// while `bad` is there, and removes what the setup made for this very attempt.
func copiesTrial(t *testing.T) string {
	t.Helper()
	dir := printedTrial(t, `echo x >> NOTES/starts; cp NOTES/good good; n=$(wc -l < NOTES/starts); [ $n -lt 2 ] || [ ! -e NOTES/slow ] || { echo $$ > HERE/worker.pid; exec sleep 300; }`,
		"test -e good", "test ! -e NOTES/bad && rm NOTES/things/$AJX_RUN_TOKEN", "[[setup]]\nrun = 'mkdir -p NOTES/things && touch NOTES/things/$AJX_RUN_TOKEN'\n")
	trial := strings.Replace(readFile(dir+"trial.toml"), `output_dir = "own"`, "output_dir = \"own\"\nrepetitions = 2", 1)
	put(t, dir+"trial.toml", strings.ReplaceAll(trial, "NOTES/", notes(dir)))
	put(t, notes(dir)+"good", "")
	return dir
}

// notes lie beside the trial's folder, so none counts as a changed file.
func notes(dir string) string { return filepath.Dir(filepath.Clean(dir)) + "/notes/" }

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
	before := starts(dir)
	r := runCLI(t, which, dir, args...)
	found := aCopy.FindStringSubmatch(r.stdout + r.stderr)
	if r.code != 2 || starts(dir) != before || found == nil {
		t.Fatalf("%s %v: exit %d, %d workers\n%s%s", which, args, r.code, starts(dir)-before, r.stdout, r.stderr)
	}
	return found[1]
}

// chosen does what the question names, word for word and in its order: the first way, or the one for who does not need the copy.
func chosen(t *testing.T, which, dir string, needed bool) {
	t.Helper()
	for range 20 {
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
			if out := typed(t, which, dir, command[1]); putBack(t, out) {
				typed(t, which, dir, command[1])
			}
		}
		if r := runCLI(t, which, dir, "status", "trial.toml"); !aCopy.MatchString(r.stdout) {
			return
		}
	}
	t.Fatal("it asks on")
}

func bothWays(t *testing.T, test func(t *testing.T, first, other string)) {
	for _, first := range []string{"py", "go"} {
		if only := os.Getenv("AJX_ONLY"); only != "" { // while one CLI is not written yet
			t.Run(only, func(t *testing.T) { test(t, only, only) })
			return
		}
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
		for _, how := range []string{"nothing", "all", "one file", "older"} {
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
					switch how {
					case "all":
						_ = os.RemoveAll(dir + "own")
					case "one file":
						_ = os.Remove(file)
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
					asked(t, "go", dir, "ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor")
					asked(t, "go", dir, "results", "trial.toml")
					asked(t, first, dir, "report", "trial.toml")
					if r := runCLI(t, first, dir, "status", "trial.toml"); r.code != 1 || !aCopy.MatchString(r.stdout) || how == "older" && strings.Contains(r.stdout, "succeeded") {
						t.Fatal(r.code, r.stdout, r.stderr)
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
					if starts(dir) != want || strings.Contains(r.stdout+r.stderr, "put-back") || then == "deleted" && here(file) && how == "one file" {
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

// TestParityEmptyFoldersAreNoAttempt: a branch switch takes the files of an attempt and leaves its folders.
func TestParityEmptyFoldersAreNoAttempt(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		if r := runCLI(t, first, dir, runTrial...); !passed(r) {
			t.Fatal(r.stdout, r.stderr)
		}
		if out, err := exec.Command("find", filepath.Join(dir, "own/runs/a-r2"), "-not", "-type", "d", "-delete").CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		if err := os.MkdirAll(dir+"own/runs/a-r2/workspace/src", 0o755); err != nil {
			t.Fatal(err)
		}
		if r := runCLI(t, other, dir, "status", "trial.toml"); r.code == 2 {
			t.Fatal(r.stdout, r.stderr)
		}
		if r := runCLI(t, first, dir, runTrial...); !passed(r) || starts(dir) != 3 {
			t.Fatal(r.code, starts(dir), r.stdout, r.stderr)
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
