package console

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

const ownLine = "cell demo: the local Supabase stack has one name in every folder (supabase/config.toml), so `supabase db reset` in an attempt empties your own local database"

// A line that an attempt can change the person's own things is seen before anything starts, by each way to start.
func TestNothingStartsPastAnUnseenLineAboutThePersonsOwnThings(t *testing.T) {
	d := newDemo(t, "0")
	runs := func() (n int) {
		entries, _ := readEntries(d.trial, 0)
		for _, e := range entries {
			if e["kind"] == "job_started" && e["job"] == "run" {
				n++
			}
		}
		return n
	}
	ends := func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() }
	try := func(what, mode, via string, accept bool, want string) {
		t.Helper()
		var err error
		before, had := d.text(), runs()
		if mode == "" {
			_, err = start(d.trial, StartOpts{Actor: "user", Via: via, AcceptWarnings: accept}, d.plan(), "", ends)
		} else {
			_, err = runAgain(d.trial, AgainOpts{Actor: "user", Via: via, Mode: mode, AcceptWarnings: accept}, d.plan(), ends)
		}
		if want == "" {
			if err != nil || runs() != had+1 {
				t.Fatalf("%s: %v", what, err)
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), want) || runs() != had || d.text() != before {
			t.Fatalf("%s: %v, %d runs more", what, err, runs()-had)
		}
		if how := strings.HasSuffix(err.Error(), "with --accept-warnings"); how != (via == "chat") {
			t.Fatalf("%s: how to accept: %v", what, err)
		}
	}
	own := func(lines ...string) { t.Setenv("AJX_FAKE_DOCTOR", "WARNING "+strings.Join(lines, "|WARNING ")) }

	own("a port is used twice", ownLine)
	try("a yes before the line was seen", "", "chat", true, "empties your own local database")
	if ready := readiness(d.trial, *d.plan()); ready["needs_ack"] != true || util.Strings(ready["warnings"])[0] != ownLine {
		t.Fatalf("what the page gets: %v", ready)
	}
	try("the first press", "", "console", false, "The check also said: a port is used twice")
	try("the person said yes", "", "chat", true, "")
	if ready := readiness(d.trial, *d.plan()); ready["needs_ack"] != false {
		t.Fatalf("accepted for this plan: %v", ready)
	}
	for _, mode := range []string{"same-folder", "same-folder", "fresh-folder"} { // each changes the plan by itself
		try("accepted before, "+mode, mode, "console", false, "")
	}
	d.set("trial", "timeout_seconds", int64(77), 0)
	try("the plan changed", "fresh-folder", "console", false, "empties your own")
	try("the plan changed, accepted", "fresh-folder", "console", true, "")

	own(ownLine + ". Also, docker")
	for _, mode := range AgainModes {
		os.Remove(readinessPath(d.trial))
		try("a line that is new, "+mode, mode, "chat", true, "Also, docker")
	}
	try("the new line was seen", "same-folder", "chat", true, "")
	own("a port is used twice")
	try("a warning that is only to know", "same-folder", "console", false, "")
}

// A check that another shell or an older ajx made says nothing about the variables of this one, and a tick is no yes
// to a line that the page did not show.
func TestAStartTrustsOnlyACheckOfItsOwnShellAndATickWhatThePageShowed(t *testing.T) {
	d := newDemo(t, "0")
	try := func(accept bool, seen []string) (err error) {
		_, err = start(d.trial, StartOpts{Actor: "user", Via: "console", AcceptWarnings: accept, seen: seen}, d.plan(), "", func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() })
		return err
	}
	if res, err := check(nil, d.trial, "user"); err != nil || res["needs_ack"] != false {
		t.Fatal(res, err)
	}
	t.Setenv("AJX_FAKE_DOCTOR", "WARNING "+ownLine)
	if err := try(false, nil); err == nil || !strings.Contains(err.Error(), ownLine) {
		t.Fatalf("a check of another shell: %v", err)
	}
	if err := try(true, ownSeen(M{"own_things": []any{}})); err == nil || !strings.Contains(err.Error(), ownLine) {
		t.Fatalf("the page did not show it: %v", err)
	}
	if err := try(true, []string{ownLine}); err != nil {
		t.Fatal(err)
	}
}

// ajx gives a compose project a name of its own. Only a script or a command can use the fixed one all the same.
func TestAComposeProjectWithANameAsksOnlyWhenAScriptHasIt(t *testing.T) {
	for places, want := range map[string]bool{"compose.yaml": false, "a/docker-compose.yml, .env, b/compose.yaml": false, "ops/docker-compose.prod.yml": false,
		"Makefile": true, "compose.yaml, Makefile": true, "a b/reset.sh, compose.yaml": true, "bin/dev": true, "a command of the trial": true, "package.json, a/x.yml": true} {
		line := "cell a: the name of a docker compose project is fixed in " + places + ". Every command gets another name. A command that drops that (a script or Makefile, -p) reaches your own stack of the fixed name"
		if got := len(ownLines(M{"warnings": []any{line}})) > 0; got != want {
			t.Errorf("%s: asks %v", places, got)
		}
	}
}

// None of these lines is cut from a long list. The record on disk is as an older ajx writes it: what stands in one counts too.
func TestALineAboutThePersonsOwnThingsIsNeverCut(t *testing.T) {
	d := newDemo(t, "0")
	t.Setenv("AJX_FAKE_DOCTOR", "WARNING 1|WARNING 2|WARNING 3|WARNING 4|WARNING 5|WARNING 6|WARNING 7|WARNING 8|WARNING 9|WARNING 10|WARNING 11|WARNING 12|WARNING "+ownLine)
	res, err := check(nil, d.trial, "user")
	if w := util.Strings(res["warnings"]); err != nil || len(w) != 12 || w[0] != ownLine || res["needs_ack"] != true {
		t.Fatalf("%v %v", res, err)
	}
	if raw := readMap(readinessPath(d.trial)); raw["needs_ack"] != false || raw["own_things"] != nil {
		t.Fatalf("the record %v", raw)
	}
}

// The words by which the page knows these lines are those of the warnings, and Python has the same.
func TestTheWordsForThePersonsOwnThingsAreThoseOfTheWarnings(t *testing.T) {
	var source strings.Builder
	for _, glob := range []string{"../spec/*.go", "../runner/*.go", "../envcheck/*.go"} {
		files, _ := filepath.Glob(glob)
		for _, f := range files {
			if data, _ := os.ReadFile(f); !strings.HasSuffix(f, "_test.go") {
				source.Write(data)
			}
		}
	}
	text := regexp.MustCompile("[\"`]\\s*\\+\\s*[\"`]").ReplaceAllString(source.String(), "")
	for _, words := range strings.Split(strings.NewReplacer(`(?:it|that|them)\b`, "them", composeScript, "the name of a docker compose project is fixed in ").Replace(ownThings.String()), "|") {
		if !strings.Contains(text, words) {
			t.Errorf("no warning says %q", words)
		}
	}
	if got := python(t, `print(json.dumps(console._OWN_THINGS.pattern))`, nil); got != ownThings.String() {
		t.Errorf("Go     %s\nPython %v", ownThings, got)
	}
}
