package parity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
	gone := func(t *testing.T, path string) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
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
					if said := r.stdout + r.stderr; says.MatchString(said) != scene.told && !(scene.told && r.code == 2) || !scene.told && (r.code == 2 || strings.Contains(said, "first move")) {
						t.Fatal(args, r.code, said)
					}
				}
			})
		})
	}
}
