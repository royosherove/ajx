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
// data out of its workspace. The [[teardown]] then finds that way gone all the same.
func TestParityACleanupAfterASetupThatNeverRan(t *testing.T) {
	const unset = "[[setup]]\nrun = \"rm -f .pids\"\n"
	for name, before := range map[string]string{"an earlier [[setup]] fails": "[[setup]]\nrun = \"false\"\n", "a [[preflight]] fails": "[[preflight]]\nrun = 'false \"$AJX_RUN_TOKEN\"'\n"} {
		dir := printedTrial(t, "true", "true", `cat .pids supabase/config.toml >> HERE/saw 2>&1; true`, before+unset+renamesStack)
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
			saw, err := os.ReadFile(dir + "saw")
			if err != nil || strings.Contains(string(saw), strconv.Itoa(server.Process.Pid)) || !regexp.MustCompile(`project_id = "ajx-\w+"`).Match(saw) {
				t.Errorf("%s %s: %v %s\n%s", which, name, err, saw, r.stdout+r.stderr)
			}
			said[i] = regexp.MustCompile(`ajx-\w+|\d\d:\d\d:\d\d`).ReplaceAllString(strings.Join(regexp.MustCompile(`.* (?:\.pids was still in the workspace|had your own project_id).*`).FindAllString(r.stdout+r.stderr, -1), "\n"), "X")
			if strings.Count(said[i], "\n") != 1 {
				t.Errorf("%s %s: %q", which, name, said[i])
			}
		}
		_ = server.Process.Kill()
		_ = server.Wait()
		diff(t, name, said[0], said[1])
	}
}

// TestParityACommandThatNamesThePersonsStack: with the printed [[setup]] too, some commands reach the person's own Supabase stack.
func TestParityACommandThatNamesThePersonsStack(t *testing.T) {
	for _, c := range []struct{ before, teardown, told string }{
		{"", "supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN", ""}, {"", "supabase stop --no-backup", ""},
		{"", "supabase stop --all --no-backup", "`supabase stop --all --no-backup` in this trial stops your own"}, {"", "supabase stop --no-backup --project-id=shop", "`supabase stop --no-backup --project-id=shop` in this trial stops your own"},
		{"", "supabase stop --project-id shop2", ""}, {"[[setup]]\nrun = \"npm ci\"\n", "true", ""},
		{"[[setup]]\nrun = \"supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN; echo then: supabase start\"\n", "true", ""},
		{"[[setup]]\nrun = \"supabase db reset\"\n", "true", "Give each attempt another stack: a first [[setup]] with"},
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
