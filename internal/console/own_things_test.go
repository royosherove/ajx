package console

import (
	"os"
	"os/exec"
	"path/filepath"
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
	own := func(lines ...string) { // one that says so has the mark
		t.Setenv("AJX_FAKE_DOCTOR", strings.ReplaceAll("WARNING "+strings.Join(lines, "|WARNING "), "WARNING "+ownLine, "ASKS "+ownLine))
	}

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
	old := readMap(readinessPath(d.trial)) // an older ajx marked nothing: its check says nothing about such lines
	delete(old, "asks")
	t.Setenv("AJX_FAKE_DOCTOR", "ASKS "+ownLine)
	old["shell"] = shellID()
	_ = writePrivate(readinessPath(d.trial), old)
	if err := try(true, nil); err == nil || !strings.Contains(err.Error(), ownLine) {
		t.Fatalf("a check of an older ajx: %v", err)
	}
	os.Remove(readinessPath(d.trial))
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

// A plan and a shell stay the same while a stack, a hook or a server of the person's comes up: each start looks anew,
// and repeats doctor only when validate says something else than before.
func TestAStartAsksByWhatIsTrueNowAndNotByAnOldCheck(t *testing.T) {
	d := newDemo(t, "0")
	count := func(kind string) (n int) {
		entries, _ := readEntries(d.trial, 0)
		for _, e := range entries {
			if e["kind"] == kind {
				n++
			}
		}
		return n
	}
	file := filepath.Join(t.TempDir(), "says")
	t.Setenv("AJX_FAKE_VALIDATE", "@"+file)
	try := func(what, says string, accept, refused bool, checks int) {
		t.Helper()
		_ = os.WriteFile(file, []byte(says), 0o600)
		runs, before := count("job_started"), count("checked")
		_, err := start(d.trial, StartOpts{Actor: "user", Via: "console", AcceptWarnings: accept}, d.plan(), "", func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() })
		if (err != nil) != refused || refused && !strings.Contains(err.Error(), ownLine) || count("job_started") == runs != refused || count("checked") != before+checks {
			t.Fatalf("%s: %v, %d runs, %d checks", what, err, count("job_started")-runs, count("checked")-before)
		}
		if ready := readiness(d.trial, *d.plan()); ready["status"] != "ready" || ready["shell"] != shellID() {
			t.Fatalf("%s: what is kept: %v", what, ready)
		}
		_ = os.RemoveAll(d.out()) // the run has ended there, and a folder whose attempts are all finished starts nothing more
	}
	try("the first start checks all", "NOTE a", false, false, 1)
	try("nothing changed", "NOTE b", false, false, 0)
	try("the stack came up", "ASKS "+ownLine, false, true, 1)
	try("it is still up", "ASKS "+ownLine, false, true, 0)
	try("the person said yes", "ASKS "+ownLine, true, false, 0)
	try("the yes holds", "ASKS "+ownLine, false, false, 0)
	try("the stack is gone", "", false, false, 1)
	try("it is back, and was accepted", "ASKS "+ownLine, false, false, 1)
	try("a second one", "ASKS "+ownLine+"|ASKS "+ownLine+", too", true, true, 1)
	try("both are gone, nobody is asked", "", false, false, 1)
}

// None of these lines is cut from a long list, nor lost with the end of a long output.
func TestALineAboutThePersonsOwnThingsIsNeverCut(t *testing.T) {
	d := newDemo(t, "0")
	t.Setenv("AJX_FAKE_DOCTOR", "WARNING 1|WARNING 2|WARNING 3|WARNING 4|WARNING 5|WARNING 6|WARNING 7|WARNING 8|WARNING 9|WARNING 10|WARNING 11|WARNING 12|ASKS "+ownLine)
	res, err := check(nil, d.trial, "user")
	if w := util.Strings(res["warnings"]); err != nil || len(w) != 12 || w[0] != ownLine || res["needs_ack"] != true {
		t.Fatalf("%v %v", res, err)
	}
	if steps := util.Str(res["steps"]); strings.Contains(steps, "AJX-ASKS") {
		t.Fatalf("the marks are not for the page: %s", steps)
	}
	t.Setenv("AJX_FAKE_DOCTOR", "WARNING "+strings.Repeat("x", 40000)+"|ASKS "+ownLine)
	if res, err = check(nil, d.trial, "user"); err != nil || util.Strings(res["warnings"])[0] != ownLine || res["needs_ack"] != true {
		t.Fatalf("%v %v", res, err)
	}
}
