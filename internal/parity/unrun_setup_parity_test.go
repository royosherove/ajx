package parity

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const renamesStack = "[[setup]]\nrun = 'sed -i.bak \"/project_id/s/\\\"shop\\\"/\\\"ajx-$AJX_RUN_TOKEN\\\"/\" supabase/config.toml'\n"

// TestParityACleanupThatAsksFirst: not every [[setup]] ended well, or what they left is not there any more. No [[teardown]] command
// starts then, each place says so, and the printed way on works once: what runs in the workspace later ends it.
func TestParityACleanupThatAsksFirst(t *testing.T) {
	const makes, fails = "[[setup]]\nrun = 'echo URL=db/$AJX_RUN_TOKEN > .env'\n", "[[setup]]\nrun = \"false\"\n"
	for _, c := range []struct{ name, worker, setup, why string }{
		{"the first fails", "true", fails + makes, "[[setup]] 1 of 2 did not end well, so"},
		{"the last fails", "true", makes + fails, "[[setup]] 2 of 2 did not end well, so"},
		{"a [[preflight]] fails", "true", "[[preflight]]\nrun = 'false \"$AJX_RUN_TOKEN\"'\n" + makes, "[[setup]] 1 of 1 did not end well, so"},
		{"the worker removes what one made", "rm .env", makes, "since the last [[setup]], .env is gone, so"},
		{"the README's step", "cp .env.example .env", "", "since the start, .env has lines of .env.example that no [[setup]] had put there, so"},
		{"all is as they left it", "echo A=1 >> .env", makes, ""},
	} {
		dir := printedTrial(t, c.worker, "true", "echo ran >> HERE/saw", c.setup)
		put(t, dir+"fixture/.env.example", "URL=postgres://localhost:5432/shop\n")
		var said [2]string
		for i, which := range []string{"py", "go"} {
			_ = os.RemoveAll(dir + "own")
			_ = os.Remove(dir + "saw")
			r := runCLI(t, which, dir, "run", dir+"trial.toml")
			out := r.stdout + r.stderr
			ran := func() bool { _, err := os.Stat(dir + "saw"); return err == nil }
			held := strings.Count(out, "WARNING no [[teardown]] command was started: "+c.why)
			if c.why == "" && (held != 0 || !ran()) || c.why != "" && (held != 1 || ran() || strings.Contains(out, "5432")) {
				t.Errorf("%s %s: %v\n%s", which, c.name, ran(), out)
			}
			said[i] = regexp.MustCompile(`HERE|from \S+|(?:there|again), in \S+|touch -t \d+ \S+|ajx-\w+|\d\d:\d\d:\d\d`).ReplaceAllString(strings.Join(regexp.MustCompile(`.* WARNING no \[\[tear.*`).FindAllString(out, -1), "\n"), "X")
			if c.why == "" {
				continue
			}
			// What the person edits after the stop changes nothing, and each place says that no command was started.
			trial, _ := os.ReadFile(dir + "trial.toml")
			put(t, dir+"trial.toml", strings.ReplaceAll(strings.Replace(string(trial), c.setup, "", 1), "fixture_dir = \"fixture\"", "fixture_dir = \"other\""))
			put(t, dir+"other/a.txt", "a\n")
			if runCLI(t, which, dir, "run", dir+"trial.toml", "--runs", "a-r1", "--stages", "teardown,render"); ran() {
				t.Errorf("%s %s: after an edit it ran", which, c.name)
			}
			for _, command := range []string{"status", "results"} {
				if which == "py" && command == "results" { // only the Go CLI has it
					continue
				}
				if out := runCLI(t, which, dir, command, dir+"trial.toml").stdout; !strings.Contains(out, "ajx started no [[teardown]] command: "+c.why) || strings.Contains(out, "a teardown command failed") || strings.Contains(out, "  failed  ") || strings.Contains(out, " FAIL ") {
					t.Errorf("%s %s: %s: %s", which, c.name, command, out)
				}
			}
			put(t, dir+"trial.toml", string(trial))
			way, clean := regexp.MustCompile("`(touch -t [^`]*)`").FindStringSubmatch(out), regexp.MustCompile("`ajx run <trial>( [^`]*teardown[^`]*)`").FindStringSubmatch(out)
			if way == nil || clean == nil {
				t.Fatalf("%s: no way on: %s", which, out)
			}
			if after := typed(t, which, dir, way[1]+" && ajx run trial.toml"+clean[1]); !ran() {
				t.Errorf("%s %s: after the way on: %s", which, c.name, after)
			}
		}
		diff(t, c.name, said[0], said[1])
	}
}

// TestParityACheckThatWaits: the worker took the setup back, so a check that could reach the person's own is not started. The printed
// steps give its verdict, also a bad one, before the cleanup.
func TestParityACheckThatWaits(t *testing.T) {
	for _, c := range []struct{ suite, outcome string }{{"cat .env >> HERE/asked", "succeeded"}, {"cat .env >> HERE/asked; false", "partial"}} {
		dir := printedTrial(t, "cp .env.example .env", "true", "echo ran >> HERE/saw", "[[setup]]\nrun = 'echo URL=db/$AJX_RUN_TOKEN > .env'\n[[verify]]\nname = \"suite\"\nrun = '"+c.suite+"'\n")
		put(t, dir+"fixture/.env.example", "URL=postgres://localhost:5432/shop\n")
		var said [2]string
		for i, which := range []string{"py", "go"} {
			for _, name := range []string{"own", "saw", "asked"} {
				_ = os.RemoveAll(dir + name)
			}
			there := func(name string) bool { _, err := os.Stat(dir + name); return err == nil }
			outcome := func() string {
				return regexp.MustCompile(`"outcome": "(\w+)"`).FindString(readFile(dir + "own/runs/a-r1/verify.json"))
			}
			r := runCLI(t, which, dir, "run", dir+"trial.toml")
			line := regexp.MustCompile(`could not check 'suite': .*`).FindString(r.stdout + r.stderr)
			said[i] = regexp.MustCompile(`in \S+, then|touch -t \d+ [^\x60]+`).ReplaceAllString(line, "X")
			if line == "" || there("asked") || there("saw") || outcome() != `"outcome": "not_run"` {
				t.Fatalf("%s %s: %v %v %s\n%s%s", which, c.suite, there("asked"), there("saw"), outcome(), r.stdout, r.stderr)
			}
			way, again := regexp.MustCompile("`(touch -t [^`]*)`").FindStringSubmatch(line), regexp.MustCompile("`ajx run <trial>( [^`]*)`").FindStringSubmatch(line)
			if way == nil || again == nil || !strings.Contains(again[1], "--stages verify,teardown,render") {
				t.Fatalf("%s: no way on: %s", which, line)
			}
			after := typed(t, which, dir, way[1]+" && ajx run trial.toml"+again[1])
			if !there("asked") || !there("saw") || outcome() != `"outcome": "`+c.outcome+`"` {
				t.Errorf("%s %s: after the way on: %s %s", which, c.suite, outcome(), after)
			}
		}
		diff(t, c.suite, said[0], said[1])
	}
}

// TestParityACheckThatWaitsLater: the cleanup of a failed [[preflight]] is not the one after the worker, so the check is asked all the same.
// After a cleanup by hand no way to the check is named any more.
func TestParityACheckThatWaitsLater(t *testing.T) {
	dir := printedTrial(t, "cp .env.example .env", "true", "dropdb shop_$AJX_RUN_TOKEN || true", "[[setup]]\nrun = 'echo URL=db/$AJX_RUN_TOKEN > .env'\n"+
		"[[preflight]]\nname = \"p\"\nrun = 'echo $AJX_RUN_TOKEN; test -e HERE/ready'\n[[verify]]\nname = \"suite\"\nrun = 'cat .env >> HERE/asked'\n")
	put(t, dir+"fixture/.env.example", "URL=postgres://localhost:5432/shop\n")
	for _, which := range []string{"py", "go"} {
		for _, byHand := range []bool{false, true} {
			for _, name := range []string{"own", "asked", "ready"} {
				_ = os.RemoveAll(dir + name)
			}
			_ = runCLI(t, which, dir, "run", dir+"trial.toml")
			put(t, dir+"ready", "")
			r := runCLI(t, which, dir, "run", dir+"trial.toml")
			touch := regexp.MustCompile("`(touch -t [^`]*)`").FindStringSubmatch(r.stdout + r.stderr)
			if touch == nil || !strings.Contains(readFile(dir+"own/runs/a-r1/state.json"), "checks_wait") {
				t.Fatalf("%s: no check waits:\n%s%s", which, r.stdout, r.stderr)
			}
			if byHand {
				typed(t, which, dir, "ajx run trial.toml --runs a-r1 --stages teardown,render --cleaned-by-hand")
				if said := runCLI(t, which, dir, "status", dir+"trial.toml").stdout; strings.Contains(said, "verify,") || strings.Contains(said, "CHECK WAITS") {
					t.Errorf("%s: a way that is refused is still named:\n%s", which, said)
				}
				continue
			}
			after := typed(t, which, dir, touch[1]+" && ajx run trial.toml --runs a-r1 --stages verify,teardown,render")
			if !strings.Contains(readFile(dir+"own/runs/a-r1/verify.json"), `"outcome": "succeeded"`) {
				t.Errorf("%s: the check was not asked: %s", which, after)
			}
		}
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
