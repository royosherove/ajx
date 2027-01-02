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

// TestParityNoAttemptIsPaidAgainInSilence: an ajx was killed, its reports are gone or older ones stand there, and then folders got other names in ways that no rule
// knows. ajx says before the start what it holds. A folder that is not the first one, or a new task, hears nothing.
func TestParityNoAttemptIsPaidAgainInSilence(t *testing.T) {
	const own, healthy = true, false
	edit := func(t *testing.T, trial, from, to string) {
		t.Helper()
		text := readFile(trial)
		if !strings.Contains(text, from) {
			t.Fatal(text)
		}
		put(t, trial, strings.Replace(text, from, to, 1))
	}
	for _, scene := range []struct {
		name string
		told bool
		act  func(t *testing.T, dir, beside string) (today string)
	}{
		{"only the output folder renamed", own, func(t *testing.T, dir, beside string) string {
			moved(t, dir+"own", dir+"old")
			edit(t, dir+"trial.toml", `"own"`, `"old"`)
			return dir
		}},
		{"results beside the trial and both renamed", own, func(t *testing.T, dir, beside string) string {
			moved(t, dir, beside+"/moved")
			moved(t, beside+"/results", beside+"/old")
			edit(t, beside+"/moved/trial.toml", "../results", "../old")
			return beside + "/moved/"
		}},
		{"a link left at the old name", own, func(t *testing.T, dir, beside string) string {
			gone(t, dir+"own")
			moved(t, dir, beside+"/moved")
			if err := os.Symlink("moved", filepath.Clean(dir)); err != nil {
				t.Fatal(err)
			}
			return beside + "/moved/"
		}},
		{"a copy while the first one stands", healthy, func(t *testing.T, dir, beside string) string {
			gone(t, dir+"own")
			if out, err := exec.Command("cp", "-a", filepath.Clean(dir), beside+"/copy").CombinedOutput(); err != nil {
				t.Fatal(string(out))
			}
			return beside + "/copy/"
		}},
		{"copied with all times and the first one deleted", healthy, func(t *testing.T, dir, beside string) string {
			gone(t, dir+"own")
			if out, err := exec.Command("cp", "-a", filepath.Clean(dir), beside+"/moved").CombinedOutput(); err != nil {
				t.Fatal(string(out))
			}
			gone(t, dir)
			return beside + "/moved/"
		}},
		{"made anew from the files and the first one deleted", healthy, func(t *testing.T, dir, beside string) string {
			gone(t, dir+"own")
			copyTree(t, dir, beside+"/anew")
			gone(t, dir)
			return beside + "/anew/"
		}},
		{"another task", healthy, func(t *testing.T, dir, beside string) string {
			gone(t, dir+"own")
			put(t, dir+"task-prompt.md", readFile(dir+"task-prompt.md")+"\nAnd be quick.\n")
			edit(t, dir+"trial.toml", `"own"`, `"new"`)
			return dir
		}},
	} {
		t.Run(scene.name, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir := copiesTrial(t)
				edit(t, dir+"trial.toml", "test ! -e "+notes(dir)+"bad && rm", "rm -f") // no cleanup is owed: that is told anyhow
				beside, out := filepath.Dir(filepath.Clean(dir)), dir+"own"
				if strings.Contains(scene.name, "beside") {
					out = beside + "/results"
					edit(t, dir+"trial.toml", `"own"`, `"../results"`)
				}
				runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
				killedAtTheSecond(t, first, dir, runTrial...)
				gone(t, out+"/runs/a-r2")
				gone(t, out+"/matrix-plan.json") // the token went with it
				today := scene.act(t, dir, beside)
				says := regexp.MustCompile("a-r2 was made [^`]*in `([^`]+)`, and ajx still has its reports: a start here pays for it a second time")
				for _, args := range [][]string{{"status", "trial.toml"}, {"run", "trial.toml", "--dry-run"}, runTrial} {
					r := runCLI(t, other, today, args...)
					if said := r.stdout + r.stderr; says.MatchString(said) != scene.told && !(scene.told && (r.code == 2 || strings.Contains(said, "a-r2: reports of it are gone from") || args[0] == "run" && args[len(args)-1] == "--dry-run" && !here(today+"own/runs"))) || !scene.told && (r.code == 2 || strings.Contains(said, "first move")) || strings.Contains(said, "says no more of this") {
						t.Fatal(args, r.code, said)
					}
				}
			})
		})
	}
}

// TestParityNoWayBackLeadsToAnotherFoldersAttempt: a clone stands at the old path and has an attempt of its own that waits. The printed way for the cleanup of the
// renamed one ends in its own attempt, and the clone's stays as it was.
func TestParityNoWayBackLeadsToAnotherFoldersAttempt(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		dir := copiesTrial(t)
		beside := filepath.Dir(filepath.Clean(dir))
		put(t, notes(dir)+"bad", "") // its cleanup fails
		runCLI(t, first, dir, append(runTrial, "--runs", "a-r1")...)
		for _, path := range []string{dir + "own", notes(dir) + "starts", notes(dir) + "bad"} {
			gone(t, path)
		}
		moved(t, dir, beside+"/moved")
		copyTree(t, beside+"/moved", dir)
		killedAtTheSecond(t, first, dir, runTrial...)
		gone(t, dir+"own")
		theirs, made := asked(t, first, dir, runTrial...), things(dir)
		r := runCLI(t, other, beside+"/moved/", "status", "trial.toml")
		way := regexp.MustCompile("Move what stands at `([^`]+)` now aside. Move `([^`]+)` back to `([^`]+)`, type `(ajx run [^`]+)`").FindStringSubmatch(says(r))
		if way == nil {
			t.Fatal(says(r))
		}
		moved(t, way[1], beside+"/clone")
		moved(t, way[2], way[3])
		if putBack(t, typed(t, first, dir, way[4])) {
			typed(t, first, dir, way[4])
		}
		moved(t, way[3], way[2])
		moved(t, beside+"/clone", way[1])
		if r = runCLI(t, other, beside+"/moved/", "status", "trial.toml"); things(dir) != made-1 || strings.Contains(says(r), "not confirmed") || asked(t, other, dir, runTrial...) != theirs {
			t.Fatal(made, things(dir), says(r))
		}
	})
}

// TestParityTwoThatSwappedNamesKeepTheirOwnFiles: two projects lost own files to a killed attempt each, and then swapped their names. The store goes by the path, so
// what a run of the one looks at and closes is never the other's: ajx has the only copies.
func TestParityTwoThatSwappedNamesKeepTheirOwnFiles(t *testing.T) {
	bothWays(t, func(t *testing.T, first, other string) {
		one, _ := ownFilesLost(t, first, false)
		two, _ := ownFilesLost(t, first, false, "other")
		moved(t, one, filepath.Clean(one)+"-x")
		moved(t, two, one)
		moved(t, filepath.Clean(one)+"-x", two)
		for _, dir := range []string{one, two} {
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"new"`, 1))
			r := runCLI(t, other, dir, runTrial...)
			said := r.stdout + r.stderr
			if way := regexp.MustCompile("`(ajx status [^`]+)` says how to bring them back").FindStringSubmatch(said); way != nil {
				said += typed(t, first, dir, way[1])
			}
			way := regexp.MustCompile("`(ajx put-back [^`]+/runs/[^`]+)`").FindStringSubmatch(said)
			if way == nil {
				t.Fatal(dir == one, said)
			}
			typed(t, first, dir, way[1])
			if readFile(dir+"fixture/.env") != "K=1\n" {
				t.Fatal(dir == one, way[1])
			}
		}
	})
}

// TestParityAnAttemptSetApartIsPaidAgainOnlyWithAWord: another trial worked at the old path of a renamed project, so ajx set its copy apart. The next start of the first
// trial says so, at the new path and back at the old one. No command brings that copy back, so none is named. Another trial of the project hears nothing.
func TestParityAnAttemptSetApartIsPaidAgainOnlyWithAWord(t *testing.T) {
	for _, scene := range []string{"at its new path", "back at its old path", "with starting files outside", "its folder number given again", "its disk has another number", "in a second trial file", "its emptied folder is in use", "another trial of the project"} {
		t.Run(scene, func(t *testing.T) {
			bothWays(t, func(t *testing.T, _, other string) {
				dir := copiesTrial(t)
				whole := filepath.Dir(filepath.Clean(dir)) + "/whole"
				text := strings.Replace(readFile(dir+"trial.toml"), `fixture_dir = "fixture"`, `fixture_dir = ".."`, 1)
				if scene == "with starting files outside" {
					text = strings.Replace(text, `fixture_dir = ".."`, `fixture_dir = "`+dir+`fixture"`, 1)
				}
				plugin := whole + "/one/plugins/console_demo.py"
				for _, name := range []string{"/one", "/two"} {
					copyTree(t, dir, whole+name)
					put(t, whole+name+"/trial.toml", text)
				}
				quick := readFile(plugin) // the cleanup is over when the reporter begins; only the Python CLI runs this file
				put(t, plugin, strings.Replace(quick, "SLEEP = \"", "SLEEP = \"import os, time; open('"+dir+"worker.pid', 'w').write(str(os.getpid())); time.sleep(300); ", 1))
				var printed strings.Builder
				cmd := exec.Command(ajxArgv("py")[0], append(ajxArgv("py")[1:], "run", "trial.toml", "--runs", "a-r1", "--no-synthesis")...)
				cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = whole+"/one", env(), &printed, &printed
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 600 && !here(dir+"worker.pid"); i++ {
					time.Sleep(50 * time.Millisecond)
				}
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				reporter, _ := strconv.Atoi(strings.TrimSpace(readFile(dir + "worker.pid")))
				if reporter == 0 {
					t.Fatal("not killed while the reporter was at work", printed.String())
				}
				_ = syscall.Kill(reporter, syscall.SIGKILL)
				inside, _ := filepath.Glob(whole + "/one/own/*")
				if hidden, _ := filepath.Glob(whole + "/one/own/.*"); scene == "its emptied folder is in use" {
					inside = append(inside, hidden...)
				} else {
					inside = []string{whole + "/one/own"}
				}
				for _, path := range inside {
					gone(t, path)
				}
				put(t, plugin, quick)
				today, file := whole+"-new/one", "trial.toml"
				if scene == "its emptied folder is in use" { // nothing was renamed: this trial goes on in a second file, and the other one works in its output folder
					today, file = whole+"/one", "second.toml"
					put(t, today+"/second.toml", strings.Replace(text, `"own"`, `"own2"`, 1))
				} else {
					moved(t, whole, whole+"-new")
					copyTree(t, whole+"-new", whole)
				}
				put(t, whole+"/one/trial.toml", strings.Replace(text, `id = "t"`, `id = "another"`, 1))
				runCLI(t, other, whole+"/one", "run", "trial.toml", "--runs", "a-r1", "--no-synthesis")
				if strings.Contains(scene, " number") { // the disk does that now and then: here the record says it
					places, _ := filepath.Glob(home + "/.local/state/ajx/kept/*/apart/*/place.json")
					for _, path := range places {
						if place := util.ReadMap(path); util.Get(place, "trial", "path") == whole+"/one" {
							written, _ := os.Stat(path)
							if scene == "its disk has another number" {
								util.Map(place["trial"])["dev"] = "999"
							} else {
								place["dev"], place["ino"] = util.FileID(whole + "/one/own")
							}
							if err := errors.Join(util.WriteJSON(path, place), os.Chtimes(path, written.ModTime(), written.ModTime())); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				if scene == "back at its old path" {
					moved(t, whole, whole+"-clone")
					moved(t, whole+"-new", whole)
					today = whole + "/one"
				} else if scene == "in a second trial file" { // the first one is another trial by now
					file = "second.toml"
					put(t, today+"/second.toml", readFile(today+"/trial.toml"))
					put(t, today+"/trial.toml", strings.Replace(text, `id = "t"`, `id = "third"`, 1))
				} else if scene == "another trial of the project" {
					today = whole + "-new/two"
				}
				r := runCLI(t, other, today, "run", file, "--dry-run")
				said := r.stdout + r.stderr
				asks := strings.Contains(said, "a-r1: reports of it are gone from `"+today+"/own`") // the ordinary question, where the folder is now
				if told := strings.Contains(said, "a-r1 was made in `"+whole+"/one/own`, and ajx still has its reports: a start here pays for it a second time"); (told || asks) == (scene == "another trial of the project") || r.code != 0 ||
					told && (strings.Contains(said, "ove `") || strings.Contains(said, "type `") || !strings.Contains(said, "/apart/")) {
					t.Fatal(r.code, said)
				}
			})
		})
	}
}

func gone(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
