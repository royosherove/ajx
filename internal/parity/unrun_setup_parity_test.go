package parity

import (
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const renamesStack = "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"ajx-$AJX_RUN_TOKEN\\\"/\" supabase/config.toml'\n"

// TestParityACleanupAfterASetupThatNeverRan: an attempt ends before the [[setup]] that takes the way to the person's servers and
// data out of its workspace. ajx runs that first when it only touches files; else no [[teardown]] command starts.
func TestParityACleanupAfterASetupThatNeverRan(t *testing.T) {
	const early, note = "[[setup]]\nrun = \"false\"\n", "[[setup]]\nrun = \"rm -f .pids\"\n"
	for _, c := range []struct {
		name, setup string
		ran         int // of the protecting commands; -1: no teardown
	}{
		{"an earlier [[setup]] fails", early + note + renamesStack, 2},
		{"a [[preflight]] fails", "[[preflight]]\nrun = 'false \"$AJX_RUN_TOKEN\"'\n" + note + renamesStack, 2},
		{"they had run", note + renamesStack + early, 0},
		{"one does more", early + renamesStack + "[[setup]]\nrun = \"touch HERE/more; ./x; rm -f .pids\"\n", -1},
	} {
		dir := printedTrial(t, "true", "true", `cat .pids supabase/config.toml >> HERE/saw 2>&1; true`, c.setup)
		put(t, dir+"fixture/supabase/config.toml", "project_id = \"shop\"\n")
		server := exec.Command("sleep", "120")
		server.Dir = dir + "fixture"
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		put(t, dir+"fixture/.pids", strings.Repeat(strconv.Itoa(server.Process.Pid)+"\n", 2)) // two: no form that the copy starts without
		var said [2]string
		for i, which := range []string{"py", "go"} {
			_ = os.RemoveAll(dir + "own")
			_ = os.Remove(dir + "saw")
			r := runCLI(t, which, dir, "run", dir+"trial.toml")
			out := r.stdout + r.stderr
			saw, _ := os.ReadFile(dir + "saw")
			held := strings.Count(out, "WARNING no [[teardown]] command was started: .pids in the workspace still leads")
			if c.ran < 0 && (held != 1 || len(saw) > 0) || c.ran >= 0 && (held != 0 || strings.Count(out, "before the cleanup ajx runs the [[setup]]") != c.ran ||
				strings.Contains(string(saw), strconv.Itoa(server.Process.Pid)) || !regexp.MustCompile(`project_id = "ajx-\w+"`).Match(saw)) {
				t.Errorf("%s %s: %s\n%s", which, c.name, saw, out)
			}
			if _, err := os.Stat(dir + "more"); err == nil {
				t.Errorf("%s %s: a [[setup]] that does more ran in a cleanup", which, c.name)
			}
			said[i] = regexp.MustCompile(`cd \S+|\d\d:\d\d:\d\d`).ReplaceAllString(strings.Join(regexp.MustCompile(`.* (?:before the cleanup ajx|WARNING no \[\[tear).*`).FindAllString(out, -1), "\n"), "X")
			if c.ran >= 0 {
				continue
			}
			// The line's own way on: typed as it stands, the teardown runs and finds the note gone.
			way := regexp.MustCompile("Type `([(]cd [^`]*)`, then `ajx run <trial>( [^`]*)`").FindStringSubmatch(out)
			if way == nil {
				t.Fatalf("%s: no way on: %s", which, out)
			}
			typed(t, which, dir, way[1]+" && cd "+dir+" && ajx run trial.toml"+way[2])
			if saw, _ := os.ReadFile(dir + "saw"); len(saw) == 0 || strings.Contains(string(saw), strconv.Itoa(server.Process.Pid)) {
				t.Errorf("%s: after the way on: %s", which, saw)
			}
		}
		_ = server.Process.Kill()
		_ = server.Wait()
		diff(t, c.name, said[0], said[1])
	}
}

// TestParityACommandThatNamesThePersonsStack: with the printed [[setup]] too, some commands reach the person's own Supabase stack.
func TestParityACommandThatNamesThePersonsStack(t *testing.T) {
	for _, c := range []struct{ before, teardown, told string }{
		{"", "supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN", ""}, {"", "supabase stop --no-backup", ""},
		{"", "supabase stop --all --no-backup", "`supabase stop --all --no-backup` in this trial stops your own"}, {"", "supabase stop --no-backup --project-id=shop", "`supabase stop --no-backup --project-id=shop` in this trial stops your own"},
		{"", "supabase stop --project-id shop2", ""}, {"[[setup]]\nrun = \"npm ci\"\n", "true", ""},
		{"[[setup]]\nrun = \"supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN; echo then: supabase start\"\n", "true", ""},
		{"[[setup]]\nrun = \"supabase db reset\"\n", "true", "Give each attempt another stack: a first [[setup]] of its own with"},
	} {
		dir := printedTrial(t, "true", "true", c.teardown, c.before+renamesStack)
		put(t, dir+"fixture/supabase/config.toml", "project_id = \"shop\"\n")
		var said [2]string
		for i, which := range []string{"py", "go"} {
			r := runCLI(t, which, dir, "validate", dir+"trial.toml")
			said[i] = strings.Join(regexp.MustCompile(`cell a: .*(?i:supabase).*`).FindAllString(r.stdout+r.stderr, -1), "\n")
			if r.code != 0 || (said[i] != "") != (c.told != "") || !strings.Contains(said[i], c.told) {
				t.Errorf("%s %q: %q\n%s", which, c.teardown, said[i], r.stderr)
			}
		}
		diff(t, c.teardown, said[0], said[1])
	}
}
