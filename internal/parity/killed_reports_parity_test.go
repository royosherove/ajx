package parity

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestParityTheNextRunHasAllItNeeds: a [[setup]] deletes the output folder and a file of the person, then ajx is killed while
// the worker runs. The other CLI goes on with what ajx has, or a fresh output folder says what the first one owes.
func TestParityTheNextRunHasAllItNeeds(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		other := map[string]string{"py": "go", "go": "py"}[first]
		for _, then := range []string{"run", "looked and deleted", "fresh folder"} {
			t.Run(first+" "+then, func(t *testing.T) {
				dir := printedTrial(t, `echo x >> HERE/starts; echo $$ > HERE/worker.pid; [ -e HERE/quick ] || exec sleep 300`, "true", "echo x >> HERE/cleaned",
					"[[setup]]\nrun = 'rm -rf HERE/own HERE/fixture/a.txt'\n")
				worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
				_ = syscall.Kill(worker, syscall.SIGKILL)
				if !ended(worker) {
					t.Fatal("the worker runs on")
				}
				put(t, dir+"quick", "")
				status := runCLI(t, other, dir, "status", "trial.toml") // it only looks
				if text := status.stdout; !strings.Contains(text, "The next `ajx run` of this trial looks") || strings.Contains(text, "an older ajx") || strings.Contains(text, "changed since, so it") {
					t.Error(text)
				}
				if then != "run" {
					if err := os.RemoveAll(dir + "own"); err != nil {
						t.Fatal(err)
					}
				}
				want, back := 1, "a-r1: "
				if then == "fresh folder" {
					put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"fresh"`, 1))
					want, back = 2, "a-r1 in "+dir+"own: "
				}
				if then == "looked and deleted" { // nobody knows who did it: ajx asks
					chosen(t, other, dir, true)
				}
				r := runCLI(t, other, dir, "run", "trial.toml", "--no-synthesis")
				command := regexp.MustCompile(regexp.QuoteMeta(back) + ".*ajx kept what is gone now: a.txt.*over nothing: `(ajx put-back [^`]+)`").FindStringSubmatch(r.stdout)
				if n := strings.Count(readFile(dir+"starts"), "x"); n != want || command == nil || strings.Contains(r.stdout, "could not see") {
					t.Fatalf("exit %d, %d workers\n%s%s", r.code, n, r.stdout, r.stderr)
				}
				if then == "fresh folder" {
					owed := regexp.MustCompile("its cleanup is not confirmed: .*`(ajx run [^`]+ --output [^`]+)`").FindStringSubmatch(r.stdout)
					if owed == nil {
						t.Fatal(r.stdout)
					}
					out := typed(t, other, dir, owed[1])
					if again := runCLI(t, first, dir, "status", "trial.toml"); strings.Count(readFile(dir+"cleaned"), "x") != 2 || strings.Contains(again.stdout, "not confirmed") {
						t.Fatal(out, again.stdout)
					}
				}
				typed(t, first, dir, command[1])
				if readFile(dir+"fixture/a.txt") != "a\n" {
					t.Error("a.txt is not back")
				}
			})
		}
	}
}

// TestParityPlainCIAfterAKillNamesTheCleanup: ci is killed and the folder is emptied. New attempts are ordered; what the killed one owes is named until its
// printed command did it. Only the Go CLI has ci.
func TestParityPlainCIAfterAKillNamesTheCleanup(t *testing.T) {
	dir := printedTrial(t, `echo x >> HERE/starts; echo $$ > HERE/worker.pid; [ -e HERE/quick ] || exec sleep 300`, "true", "echo x >> HERE/cleaned", "")
	ci := []string{"ci", "trial.toml", "--output", "own", "--no-synthesis", "--skip-doctor"}
	worker := killedCommand(t, dir, append(ajxArgv("go"), ci...)...)
	_ = syscall.Kill(worker, syscall.SIGKILL)
	if !ended(worker) {
		t.Fatal("the worker runs on")
	}
	put(t, dir+"quick", "")
	for i := range 3 {
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		r := runCLI(t, "go", dir, ci...)
		said := r.stdout + r.stderr
		owed := regexp.MustCompile("its cleanup is not confirmed: .*`(ajx run [^`]+)`").FindStringSubmatch(said)
		if n := strings.Count(readFile(dir+"starts"), "x"); r.code != 0 || n != i+2 || (owed != nil) != (i < 2) {
			t.Fatalf("%d: exit %d, %d workers\n%s", i, r.code, n, said)
		}
		if i == 1 {
			before := readFile(dir + "cleaned")
			if out := typed(t, "go", dir, owed[1]); readFile(dir+"cleaned") != before+"x\n" {
				t.Fatal("the printed command did not clean up:", out)
			}
		}
	}
}

// TestParityACleanupAloneEndsTheWorkerThatWasLeft: the reports are gone, and the worker of the killed ajx still works. The cleanup
// that ajx names brings the reports back and ends that worker first.
func TestParityACleanupAloneEndsTheWorkerThatWasLeft(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		dir := printedTrial(t, `echo $$ > HERE/worker.pid; exec sleep 300`, "true", "echo x >> HERE/cleaned", "")
		worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
		defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
		if err := os.RemoveAll(dir + "own"); err != nil {
			t.Fatal(err)
		}
		other := map[string]string{"py": "go", "go": "py"}[first]
		asks := runCLI(t, other, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,release,archive")
		command := regexp.MustCompile("If you do not need that: its cleanup is not confirmed: .*`(ajx run [^`]+)`. Until then").FindStringSubmatch(asks.stdout + asks.stderr)
		if asks.code != 2 || command == nil {
			t.Fatal(asks.stdout, asks.stderr)
		}
		r := runCLI(t, other, dir, strings.Fields(command[1])[1:]...)
		if !ended(worker) || readFile(dir+"cleaned") != "x\n" || strings.Contains(r.stdout, "no launch record") {
			t.Fatalf("%s: exit %d\n%s%s", other, r.code, r.stdout, r.stderr)
		}
	}
}

// TestParityACleanupThatFailsIsNotForgotten: after a kill the printed cleanup fails. It is named, also in a new output folder and when
// the first one is gone, until it is done or the person closes it.
func TestParityACleanupThatFailsIsNotForgotten(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		other := map[string]string{"py": "go", "go": "py"}[first]
		for _, end := range []string{"done", "by hand"} {
			t.Run(first+" "+end, func(t *testing.T) {
				dir := printedTrial(t, `echo $$ > HERE/worker.pid; exec sleep 300`, "true", "test -e HERE/fixed", "")
				worker := killedCommand(t, dir, append(ajxArgv(first), "run", "trial.toml", "--no-synthesis")...)
				_ = syscall.Kill(worker, syscall.SIGKILL)
				if !ended(worker) {
					t.Fatal("the worker runs on")
				}
				put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"fresh"`, 1))
				owed := func(which string) string {
					t.Helper()
					found := regexp.MustCompile("a-r1 (?:in " + regexp.QuoteMeta(dir) + "own|of [^,]+, which is not in `" + regexp.QuoteMeta(dir) + "own` any more): its cleanup is not confirmed: .*`(ajx run [^`]+)`").FindStringSubmatch(runCLI(t, which, dir, "status", "trial.toml").stdout)
					if found == nil {
						return ""
					}
					return found[1]
				}
				typed(t, other, dir, owed(first))
				for _, gone := range []bool{false, true} {
					if gone {
						if err := os.RemoveAll(dir + "own"); err != nil {
							t.Fatal(err)
						}
					}
					if a, b := owed(first), owed(other); a == "" || a != b {
						t.Fatalf("gone %v: %q %q", gone, a, b)
					}
				}
				command := owed(first)
				if put(t, dir+"fixed", ""); end == "by hand" {
					if err := os.Remove(dir + "fixed"); err != nil {
						t.Fatal(err)
					}
					command += " --cleaned-by-hand"
				}
				said := typed(t, other, dir, command)
				if putBack(t, said) { // the worker's files lie in the reports by now: that step comes first
					said = typed(t, other, dir, command)
				}
				if owed(first)+owed(other) != "" {
					t.Error(command, said)
				}
			})
		}
	}
}

// TestParityARefusalForgetsNothing: after a kill a run in another shell asks, or is stopped while it ends the worker that was left. The cleanup that is owed stays told, in a
// new output folder too, and no second worker starts when the reports are deleted. Closed by hand, a deletion is meant.
func TestParityARefusalForgetsNothing(t *testing.T) {
	for _, first := range []string{"py", "go"} {
		other := map[string]string{"py": "go", "go": "py"}[first]
		for _, how := range []string{"asks", "stopped"} {
			for _, then := range []string{"deleted", "fresh folder"} {
				t.Run(first+" "+how+" "+then, func(t *testing.T) {
					dir := printedTrial(t, `exec 2>/dev/null; echo x >> HERE/starts; trap "echo x > HERE/ending" TERM; echo $$ > HERE/worker.pid; while [ ! -e HERE/quick ]; do sleep 1; done`,
						"true", "echo x >> HERE/cleaned", "")
					run, db := []string{"run", "trial.toml", "--no-synthesis"}, "SHOP_DB=test"
					worker := killedCommand(t, dir, slices.Concat([]string{"/usr/bin/env", db}, ajxArgv(first), run)...)
					defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
					if how == "asks" {
						_ = syscall.Kill(worker, syscall.SIGKILL)
						db = "SHOP_DB=own"
						for range 2 {
							if r := runCLIEnv(t, other, dir, []string{db}, run...); r.code != 2 || !strings.Contains(r.stdout+r.stderr, "SHOP_DB has another value") {
								t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
							}
						}
					} else {
						argv := append(ajxArgv(other), run...)
						cmd := exec.Command(argv[0], argv[1:]...)
						cmd.Dir, cmd.Env = dir, env(db)
						if err := cmd.Start(); err != nil {
							t.Fatal(err)
						}
						for i := 0; i < 600 && readFile(dir+"ending") == ""; i++ { // dash tells on stderr that its sleep was ended, and dies of that when ajx is gone: so it has none
							time.Sleep(50 * time.Millisecond)
						}
						_ = cmd.Process.Signal(syscall.SIGINT)
						_ = cmd.Wait()
					}
					if !ended(worker) {
						t.Fatal("the worker runs on")
					}
					put(t, dir+"quick", "")
					if readFile(dir+"cleaned") != "" {
						t.Fatal("it was cleaned up, so nothing is owed")
					}
					plans, _ := filepath.Glob(home + "/.local/state/ajx/kept/*/apart/*/matrix-plan.json")
					at := slices.IndexFunc(plans, func(plan string) bool { return strings.Contains(readFile(plan), dir) })
					if at < 0 || strings.Contains(readFile(filepath.Dir(plans[at])+"/runs/a-r1/state.json"), `"running"`) {
						t.Fatal("the copy is gone, or says that the worker still runs: then the copies of finished attempts would stay too")
					}
					workers := 2 // ajx has ended, so the folder is the person's
					if then == "deleted" {
						if err := os.RemoveAll(dir + "own"); err != nil {
							t.Fatal(err)
						}
					} else {
						put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"fresh"`, 1))
					}
					r := runCLIEnv(t, other, dir, []string{db}, run...)
					said := r.stdout + r.stderr
					owed := strings.Contains(said, "a-r1 in "+dir+"own: its cleanup is not confirmed") || strings.Contains(said, "The attempt a-r1 of ") && strings.Contains(said, "its cleanup is not confirmed")
					if n := strings.Count(readFile(dir+"starts"), "x"); n != workers || !owed {
						t.Fatalf("exit %d, %d workers\n%s", r.code, n, said)
					}
					command := regexp.MustCompile("its cleanup is not confirmed: .*`(ajx run [^`]+)`").FindStringSubmatch(said)
					if command == nil {
						t.Fatal(said)
					}
					before := readFile(dir + "cleaned")
					typed(t, other, dir, "export SHOP_DB=test; "+command[1])
					if r := runCLIEnv(t, first, dir, []string{db}, "status", "trial.toml"); readFile(dir+"cleaned") != before+"x\n" || strings.Contains(r.stdout, "not confirmed") {
						t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
					}
				})
			}
		}
	}
}

// TestParityALinkToAFolderThatIsGone: the output folder is, or lies in, a link to a folder that is not there. Nothing starts and
// nothing is made anew: its disk can be away.
func TestParityALinkToAFolderThatIsGone(t *testing.T) {
	for _, how := range []string{"itself", "above", "behind another"} {
		dir := printedTrial(t, "echo x >> HERE/starts", "true", "true", "")
		target := "away/out"
		if how == "behind another" { // data leads nowhere too, and .. counts from where sub leads
			target = "sub/../data/out"
			put(t, dir+"far/deep/x", "")
			if err := errors.Join(os.Symlink("far/deep", dir+"sub"), os.Symlink("../away", dir+"far/data")); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(target, dir+"own"); err != nil {
			t.Fatal(err)
		}
		if how == "above" {
			put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), `"own"`, `"own/deep/er"`, 1))
		}
		says := regexp.MustCompile(regexp.QuoteMeta(dir+"own is a link to "+dir+"away/out, and that folder is not there. Nothing was started. ") + ".*`(mkdir -p [^`]+)`")
		command := ""
		for _, args := range [][]string{{"run", "trial.toml"}, {"status", "trial.toml"}, {"run", "trial.toml", "--stages", "teardown"},
			{"run", "trial.toml", "--runs", "a-r1", "--output", "own"}, {"ci", "trial.toml", "--skip-doctor"}, {"results", "trial.toml"}} {
			var texts []string
			for _, which := range []string{"py", "go"} {
				if which == "py" && (args[0] == "ci" || args[0] == "results") {
					continue
				}
				r := runCLI(t, which, dir, args...)
				found := says.FindStringSubmatch(r.stdout + r.stderr)
				if r.code != 2 || found == nil || here(dir+"away") || here(dir+"starts") {
					t.Fatalf("%s %v: exit %d\n%s%s", which, args, r.code, r.stdout, r.stderr)
				}
				texts, command = append(texts, found[0]), found[1]
			}
			diff(t, strings.Join(args, " "), texts[0], texts[len(texts)-1])
		}
		if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		if r := runCLI(t, "go", dir, "run", "trial.toml", "--no-synthesis"); !here(dir+"starts") || !here(dir+"away/out") {
			t.Fatal(r.stdout, r.stderr)
		}
	}
}

// TestParityWhatWasTakenOutStaysSaid: a file that somebody changed while ajx worked is put back. Whatever a person types next in either CLI says it, in the same words.
func TestParityWhatWasTakenOutStaysSaid(t *testing.T) {
	line := regexp.MustCompile("(?m)^(?:NOTE )?(What was taken out can be back: .*)$")
	for _, first := range []string{"py", "go"} {
		t.Run(first, func(t *testing.T) {
			dir := printedTrial(t, "echo river1234", "cd HERE/own/runs/a-r1; sed s/river1234/x/ execute.raw.jsonl > n; mv n execute.raw.jsonl", "true", "")
			ran := runCLI(t, first, dir, "run", "trial.toml", "--no-synthesis")
			want := line.FindStringSubmatch(ran.stdout)
			if want == nil || strings.Contains(readFile(dir+"own/cut-again.json"), "river1234") {
				t.Fatal(ran.stdout, ran.stderr)
			}
			for _, args := range [][]string{{"status", "trial.toml"}, {"report", "trial.toml", "--no-synthesis"}, {"export", "own", "--run", "a-r1"}, {"run", "trial.toml", "--no-synthesis"}, {"ci", "trial.toml", "--output", "own", "--no-synthesis", "--skip-doctor", "--allow-reuse"}} {
				for _, cli := range []string{"py", "go"} {
					if args[0] == "ci" && cli == "py" {
						continue // only the Go CLI has it
					}
					r := runCLI(t, cli, dir, args...)
					if said := line.FindStringSubmatch(strings.ReplaceAll(r.stdout+r.stderr, "ci: ", "")); said == nil || said[1] != want[1] {
						t.Error(cli, args, said, r.stdout, r.stderr)
					}
				}
			}
		})
	}
}
