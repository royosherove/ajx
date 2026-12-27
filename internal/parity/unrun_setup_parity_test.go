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
// data out of its workspace, or the way comes back later. No [[teardown]] command starts then, and the line's own way on works.
func TestParityACleanupAfterASetupThatNeverRan(t *testing.T) {
	const early, note = "[[setup]]\nrun = \"false\"\n", "[[setup]]\nrun = \"rm -f .pids\"\n"
	for _, c := range []struct{ name, setup, leads string }{
		{"an earlier [[setup]] fails", early + note, ".pids"},
		{"a [[preflight]] fails", "[[preflight]]\nrun = 'false \"$AJX_RUN_TOKEN\"'\n" + note, ".pids"},
		{"the Supabase stack", note + early + renamesStack, "supabase/config.toml"},
		{"it had run, and the file is back", note + "[[setup]]\nrun = \"cp HERE/fixture/.pids .pids\"\n", ".pids"},
		{"a database on this machine", early + "[[setup]]\nrun = \"bash $AJX_TRIAL_DIR/setup.sh\" # .env\n", ".env"},
		{"its .env comes with an earlier one", "[[setup]]\nrun = \"cp .env.example .env\"\n" + early, ".env"},
		{"they had run", note + renamesStack + early, ""},
	} {
		dir := printedTrial(t, "true", "true", `cat .pids supabase/config.toml >> HERE/saw 2>&1; true`, c.setup)
		if strings.Contains(c.setup, "supabase") {
			put(t, dir+"fixture/supabase/config.toml", "project_id = \"shop\"\n")
		} else if name := regexp.MustCompile(`\.env\.example|\.env`).FindString(c.setup); name != "" {
			put(t, dir+"fixture/"+name, "DATABASE_URL=postgres://localhost:5432/shop\n")
		}
		server := exec.Command("sleep", "120")
		server.Dir = dir + "fixture"
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(c.setup, ".pids") {
			put(t, dir+"fixture/.pids", strings.Repeat(strconv.Itoa(server.Process.Pid)+"\n", 2)) // two: no form that the copy starts without
		}
		var said [2]string
		for i, which := range []string{"py", "go"} {
			_ = os.RemoveAll(dir + "own")
			_ = os.Remove(dir + "saw")
			r := runCLI(t, which, dir, "run", dir+"trial.toml")
			out := r.stdout + r.stderr
			saw, _ := os.ReadFile(dir + "saw")
			held := strings.Count(out, "WARNING no [[teardown]] command was started: "+c.leads+" in the workspace still leads to")
			if c.leads == "" && (held != 0 || !strings.Contains(string(saw), `project_id = "ajx-`)) || c.leads != "" && (held != 1 || len(saw) > 0) {
				t.Errorf("%s %s: %s\n%s", which, c.name, saw, out)
			}
			said[i] = regexp.MustCompile(`[(]cd \S+|In \S+|touch -t \d+ \S+|ajx-\w+|\d\d:\d\d:\d\d`).ReplaceAllString(strings.Join(regexp.MustCompile(`.* WARNING no \[\[tear.*`).FindAllString(out, -1), "\n"), "X")
			if c.leads == "" {
				continue
			}
			// What the person edits after the stop changes nothing, and each place says that no command was started.
			trial, _ := os.ReadFile(dir + "trial.toml")
			put(t, dir+"trial.toml", strings.ReplaceAll(strings.Replace(string(trial), c.setup, "", 1), "fixture_dir = \"fixture\"", "fixture_dir = \"other\""))
			put(t, dir+"other/a.txt", "a\n")
			runCLI(t, which, dir, "run", dir+"trial.toml", "--runs", "a-r1", "--stages", "teardown,render")
			if saw, _ := os.ReadFile(dir + "saw"); len(saw) > 0 {
				t.Errorf("%s %s: after an edit: %s", which, c.name, saw)
			}
			for _, command := range []string{"status", "results"} {
				if which == "py" && command == "results" { // only the Go CLI has it
					continue
				}
				if out := runCLI(t, which, dir, command, dir+"trial.toml").stdout; !strings.Contains(out, "ajx started no [[teardown]] command: "+c.leads+" in the") || strings.Contains(out, "a teardown command failed") || strings.Contains(out, "  failed  ") || strings.Contains(out, " FAIL ") {
					t.Errorf("%s %s: %s: %s", which, c.name, command, out)
				}
			}
			put(t, dir+"trial.toml", string(trial))
			if c.leads != ".pids" {
				continue
			}
			way := regexp.MustCompile("Type `([(]cd [^`]*)`, then `ajx run <trial>( [^`]*)`").FindStringSubmatch(out)
			if way == nil {
				t.Fatalf("%s: no way on: %s", which, out)
			}
			after := typed(t, which, dir, way[1]+" && ajx run trial.toml"+way[2])
			if saw, _ := os.ReadFile(dir + "saw"); len(saw) == 0 || strings.Contains(string(saw), strconv.Itoa(server.Process.Pid)) {
				t.Errorf("%s %s: after the way on: %s\n%s", which, c.name, saw, after)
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
