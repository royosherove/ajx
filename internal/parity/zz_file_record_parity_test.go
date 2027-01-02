package parity

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func says(r result) string { return r.stdout + r.stderr }

// TestParityTheFileRecordOfADeletedAttemptCountsNowhere: a finished folder is put aside, a file changes, and the next run is killed. The person deletes that one as
// ajx says, and puts the finished folder back: it was made from other files than those of today.
func TestParityTheFileRecordOfADeletedAttemptCountsNowhere(t *testing.T) {
	for _, how := range []string{"changed", "as it was"} {
		t.Run(how, func(t *testing.T) {
			bothWays(t, func(t *testing.T, first, other string) {
				dir := copiesTrial(t)
				put(t, dir+"trial.toml", strings.NewReplacer("repetitions = 2", "repetitions = 1", "test -e good", "test -e good && test -e "+dir+"expected.txt", "[ $n -lt 2 ] || ", "").Replace(regexp.MustCompile(`(?s)\[\[(?:teardown|setup)\]\]\nrun = '.*?'+\n`).ReplaceAllString(readFile(dir+"trial.toml"), "")))
				put(t, dir+"expected.txt", "7\n")
				if r := runCLI(t, first, dir, runTrial...); !strings.Contains(r.stdout, "  succeeded") {
					t.Fatal(says(r))
				}
				moved(t, dir+"own", notes(dir)+"finished")
				put(t, dir+"expected.txt", "8\n")
				killedAtTheSecond(t, first, dir, runTrial...)
				gone(t, dir+"own")
				if how == "as it was" {
					put(t, dir+"expected.txt", "7\n")
				}
				if out, err := exec.Command("cp", "-a", notes(dir)+"finished", dir+"own").CombinedOutput(); err != nil {
					t.Fatal(string(out))
				}
				for range 3 {
					rm := regexp.MustCompile("`(rm -r [^`]+/reports/[^`]+)`").FindStringSubmatch(says(runCLI(t, other, dir, "status", "trial.toml")))
					if rm == nil {
						break
					}
					typed(t, other, dir, rm[1])
				}
				if r := runCLI(t, other, dir, runTrial...); how == "as it was" {
					if r.code == 2 || strings.Contains(says(r), "CHANGED SINCE") {
						t.Fatal(r.code, says(r))
					}
					return
				}
				if r := runCLI(t, other, dir, "status", "trial.toml"); !strings.Contains(says(r), "CHANGED SINCE THESE RUNS: ") {
					t.Fatal(says(r))
				}
				if r := runCLI(t, "go", dir, "ci", "trial.toml", "--allow-reuse", "--no-synthesis", "--skip-doctor"); r.code == 0 {
					t.Fatal(says(r))
				}
			})
		})
	}
}
