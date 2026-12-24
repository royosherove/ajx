package parity

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

var cleansUp = regexp.MustCompile(`ajx run '[^']+' --runs a-r1 --stages teardown,release,archive`)

// TestParityCleanupAfterTheCellWasEdited: ajx is killed at work, and the person
// edits the cell. The command that status prints works as it stands, whichever
// CLI is asked: it ends that worker and removes what that attempt made, with the
// cell it ran with. A plain run stays refused, and nothing starts.
func TestParityCleanupAfterTheCellWasEdited(t *testing.T) {
	const use, table = "environment = \"e\"\n", "[environments.e]\nbackend = \"local\"\ntools = [{ name = \"sh\", argv = [\"sh\", \"-c\", \"echo 1\"], required = true }]\n"
	const other = "[environments.n]\nbackend = \"local\"\n"
	for _, c := range []struct {
		name, before string
		edit         []string // pairs
	}{
		{"line gone", use, []string{use, ""}},
		{"line and profile gone", use, []string{use, "", table, ""}},
		{"line added", "", []string{"auth = \"z\"\n", "auth = \"z\"\nenvironment = \"n\"\n", table, other}},
		{"another profile", use, []string{use, "environment = \"n\"\n", table, table + other}},
		{"profile renamed", use, []string{use, "environment = \"f\"\n", "[environments.e]", "[environments.f]"}},
		{"profile changed", use, []string{"echo 1", "echo 2"}},
		{"model and effort", use, []string{use, use + "model = \"m\"\neffort = \"high\"\n"}},
		{"cell gone", use, []string{"id = \"a\"", "id = \"b\""}},
		{"harness and sign-in renamed", use, []string{"adapters.sh1", "adapters.sh2", "\"sh1\"", "\"sh2\"", "auth.z", "auth.y", "\"z\"", "\"y\""}},
	} {
		for _, which := range []string{"py", "go"} {
			t.Run(c.name+" "+which, func(t *testing.T) {
				t.Parallel()
				dir := printedTrial(t, `echo x >> HERE/starts; mkdir HERE/made; echo $$ > HERE/worker.pid; sleep 300`, "true", "rmdir HERE/made; echo x >> HERE/cleaned",
					"auth = \"z\"\n"+c.before+"[auth.z]\ntype = \"env\"\nenv = { ZZ = \"some words\" }\n"+table)
				worker := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
				defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
				before := readFile(dir + "trial.toml")
				after := strings.NewReplacer(c.edit...).Replace(before)
				if after == before {
					t.Fatal("no edit")
				}
				put(t, dir+"trial.toml", after)
				said := map[string]string{}
				for _, asked := range []string{"py", "go"} {
					r := runCLI(t, asked, dir, "status", "trial.toml")
					said[asked] = regexp.MustCompile(".*was abandoned.*").FindString(r.stdout)
					if !strings.Contains(r.stdout, "STILL RUNS") || strings.Contains(r.stdout, "put back") || cleansUp.FindString(r.stdout) == "" {
						t.Fatalf("%s status: exit %d\n%s%s", asked, r.code, r.stdout, r.stderr)
					}
				}
				diff(t, "status", said["py"], said["go"])
				if c.name != "cell gone" { // a new cell may start
					if r := runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis"); r.code != 2 || syscall.Kill(worker, 0) != nil {
						t.Errorf("a plain run: exit %d\n%s%s", r.code, r.stdout, r.stderr)
					}
				}
				out := typed(t, which, dir, cleansUp.FindString(said[which]))
				if !ended(worker) || here(dir+"made") || readFile(dir+"cleaned") != "x\n" || readFile(dir+"starts") != "x\n" {
					t.Errorf("made still there: %v, cleaned %q, starts %q\n%s", here(dir+"made"), readFile(dir+"cleaned"), readFile(dir+"starts"), out)
				}
				if r := runCLI(t, which, dir, "status", "trial.toml"); strings.Contains(r.stdout, "NOT CONFIRMED") || strings.Contains(r.stdout, "abandoned") {
					t.Errorf("status after it:\n%s", r.stdout)
				}
			})
		}
	}
}

// TestParityACheckNeverRunsWithoutTheValuesOfAGoneCell: ajx is killed in a check,
// and the cell is renamed. Its env is on no record, so the check is not asked
// again: right work would read failed for good.
func TestParityACheckNeverRunsWithoutTheValuesOfAGoneCell(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", `echo "$WHAT" >> HERE/checked; [ -e HERE/quick ] || { echo $$ > HERE/worker.pid; sleep 300; }; [ "$WHAT" = one ]`, "true", "env = { WHAT = \"one\" }\n")
		trial := strings.Replace(readFile(dir+"trial.toml"), "[[teardown]]\nrun = '''true'''\n", "", 1)
		put(t, dir+"trial.toml", trial)
		check := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
		_ = syscall.Kill(-check, syscall.SIGKILL)
		_ = syscall.Kill(check, syscall.SIGKILL)
		put(t, dir+"quick", "")
		put(t, dir+"trial.toml", strings.Replace(trial, "id = \"a\"", "id = \"b\"", 1))
		command := cleansUp.FindString(runCLI(t, which, dir, "status", "trial.toml").stdout)
		out := typed(t, which, dir, command)
		if !strings.Contains(out, "cleaned up without its checks, so it gets no verdict: its cell is gone from trial.toml, and without it its variables are not the same") || readFile(dir+"checked") != "one\n" {
			t.Errorf("%s %q: the check saw %q\n%s", which, command, readFile(dir+"checked"), out)
		}
	}
}

// TestParityAKilledJourneyCanBeEndedAfterAnEdit: the cleanup ran already, but the
// agent that told its journey goes on. The command for it repeats no cleanup, so
// other values do not hold it up.
func TestParityAKilledJourneyCanBeEndedAfterAnEdit(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		for _, edit := range [][2]string{{"harness = \"sh1\"", "harness = \"sh1\"\nmodel = \"m\""}, {"\"one\"", "\"two\""}, {"id = \"a\"", "id = \"b\""}} {
			dir := printedTrial(t, "echo session: abc123", "true", "echo x >> HERE/cleaned", "env = { WHAT = \"one\" }\n")
			trial := strings.Replace(readFile(dir+"trial.toml"), "[[verify]]", strings.ReplaceAll(`session_id_regex = "session: ([a-z0-9]+)"
resume = ["/bin/sh", "-c", '''echo "{session_id}" > /dev/null; echo $$ > HERE/worker.pid; sleep 300''']
[[verify]]`, "HERE/", dir), 1)
			put(t, dir+"trial.toml", trial)
			teller := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
			put(t, dir+"trial.toml", strings.Replace(trial, edit[0], edit[1], 1))
			said := runCLI(t, which, dir, "status", "trial.toml").stdout
			command := regexp.MustCompile(`ajx run '[^']+' --runs a-r1 --stages release,archive`).FindString(said)
			out := typed(t, which, dir, command)
			if command == "" || !ended(teller) || readFile(dir+"cleaned") != "x\n" {
				_ = syscall.Kill(teller, syscall.SIGKILL)
				t.Errorf("%s %v: cleaned %q\n%s\n%s", which, edit, readFile(dir+"cleaned"), said, out)
			}
		}
	}
}

// TestParityTheSignInOfTheAttemptIsUsed: the cell names another sign-in now, and
// the one the attempt ran with is still in the file as it was. A cleanup that is
// owed runs with that one, not with today's, and is not refused.
func TestParityTheSignInOfTheAttemptIsUsed(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "true", "true", "[ -e HERE/online ] && rm HERE/res-$WHO",
			"auth = \"gw\"\n[auth.gw]\ntype = \"env\"\nenv = { WHO = \"me\" }\n[auth.other]\ntype = \"env\"\nenv = { WHO = \"you\" }\n")
		put(t, dir+"res-me", "")
		put(t, dir+"res-you", "")
		runCLI(t, which, dir, "run", "trial.toml", "--no-synthesis")
		put(t, dir+"online", "")
		put(t, dir+"trial.toml", strings.Replace(readFile(dir+"trial.toml"), "auth = \"gw\"", "auth = \"other\"", 1))
		if first := runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render"); !putBack(t, first.stderr) {
			t.Fatalf("%s: %+v", which, first)
		}
		r := runCLI(t, which, dir, "run", "trial.toml", "--runs", "a-r1", "--stages", "teardown,render")
		if here(dir+"res-me") || !here(dir+"res-you") || strings.Contains(r.stdout, "NOT CONFIRMED") {
			t.Errorf("%s: mine there %v, the other there %v\n%s%s", which, here(dir+"res-me"), here(dir+"res-you"), r.stdout, r.stderr)
		}
	}
}

// TestParityAFailedCleanupBeforeTheJourneyIsRepeated: the same after a cleanup that
// failed. Then the command runs it again; and once nothing is left, status says so.
func TestParityAFailedCleanupBeforeTheJourneyIsRepeated(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, "echo session: abc123", "true", "[ -e HERE/ok ]", "")
		trial := strings.Replace(readFile(dir+"trial.toml"), "[[verify]]", strings.ReplaceAll(`session_id_regex = "session: ([a-z0-9]+)"
resume = ["/bin/sh", "-c", '''echo "{session_id}" > /dev/null; echo $$ > HERE/worker.pid; sleep 300''']
[[verify]]`, "HERE/", dir), 1)
		put(t, dir+"trial.toml", trial)
		teller := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
		put(t, dir+"trial.toml", strings.Replace(trial, "harness = \"sh1\"", "harness = \"sh1\"\nmodel = \"m\"", 1))
		put(t, dir+"ok", "")
		said := runCLI(t, which, dir, "status", "trial.toml").stdout
		if strings.Contains(said, "--stages release,archive") || strings.Contains(said, "its cleanup ran") {
			t.Errorf("%s:\n%s", which, said)
		}
		out := typed(t, which, dir, cleansUp.FindString(said))
		if after := runCLI(t, which, dir, "status", "trial.toml").stdout; !ended(teller) || strings.Contains(after, "NOT CONFIRMED") ||
			!strings.Contains(after, "nothing of it is left to clean up") || strings.Contains(after, "may still run") {
			_ = syscall.Kill(teller, syscall.SIGKILL)
			t.Errorf("%s:\n%s\n%s", which, out, after)
		}
	}
}

// TestParityCleanupAfterAPluginIsGone: the runner that a cell named was a plugin,
// and both are gone. Its worker is ended and cleaned up after all the same.
func TestParityCleanupAfterAPluginIsGone(t *testing.T) {
	for _, which := range []string{"py", "go"} {
		dir := printedTrial(t, `mkdir HERE/made; echo $$ > HERE/worker.pid; sleep 300`, "true", "rmdir HERE/made", "")
		worker := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
		state := dir + "own/runs/a-r1/state.json"
		put(t, state, strings.Replace(readFile(state), `"runner": null`, `"runner": "mine"`, 1))
		out := typed(t, which, dir, "ajx run trial.toml --runs a-r1 --stages teardown,release,archive")
		if !ended(worker) || here(dir+"made") || strings.Contains(out, "Traceback") {
			_ = syscall.Kill(worker, syscall.SIGKILL)
			t.Errorf("%s\n%s", which, out)
		}
	}
}

// TestParityCleanupWithOtherValuesStaysRefused: the values are kept nowhere, so
// no command of the trial runs with other ones. The worker is ended, and the
// way that is named works, also when the cell is gone.
func TestParityCleanupWithOtherValuesStaysRefused(t *testing.T) {
	for _, gone := range []bool{false, true} {
		for _, which := range []string{"py", "go"} {
			t.Run(fmt.Sprintf("%s cell gone %v", which, gone), func(t *testing.T) {
				t.Parallel()
				dir := printedTrial(t, `mkdir HERE/one; echo $$ > HERE/worker.pid; sleep 300`, "true", "rmdir HERE/$WHAT", "env = { WHAT = \"one\" }\n")
				put(t, dir+"two/keep", "")
				worker := killedCommand(t, dir, append(ajxArgv(which), "run", "trial.toml", "--no-synthesis")...)
				defer func() { _ = syscall.Kill(worker, syscall.SIGKILL) }()
				before := readFile(dir + "trial.toml")
				after := strings.Replace(before, "WHAT = \"one\"", "WHAT = \"two\"", 1)
				if gone {
					after = strings.Replace(before, "id = \"a\"", "id = \"b\"", 1)
				}
				put(t, dir+"trial.toml", after)
				command := cleansUp.FindString(runCLI(t, which, dir, "status", "trial.toml").stdout)
				out := typed(t, which, dir, command)
				if !ended(worker) || !here(dir+"one") || !strings.Contains(out, "its cleanup was not run: ") || !strings.Contains(out, "back") {
					t.Fatalf("%q\n%s", command, out)
				}
				if r := runCLI(t, which, dir, "status", "own"); !strings.Contains(r.stdout, "--runs a-r1 --stages teardown,release,archive`") {
					t.Errorf("status names a command that is refused:\n%s", r.stdout)
				}
				put(t, dir+"trial.toml", before)
				if out = typed(t, which, dir, command); here(dir + "one") {
					t.Errorf("with the values back:\n%s", out)
				}
				if _, err := os.Stat(dir + "two/keep"); err != nil {
					t.Error("another thing was removed")
				}
			})
		}
	}
}
